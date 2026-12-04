// Package scan holds the orchestration shared by the CLI and (later) the HTTP
// server: probe the cloud providers first, then load states, then diff.
package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"drifthound/internal/awsclient"
	"drifthound/internal/collector/cloud/azgraph"
	"drifthound/internal/collector/cloud/explorer"
	"drifthound/internal/collector/cloud/gcpasset"
	"drifthound/internal/diff"
	"drifthound/internal/resource"
	"drifthound/internal/state"
	"drifthound/internal/state/idpsource"
	"drifthound/internal/state/local"
	"drifthound/internal/state/s3source"
	"drifthound/internal/state/tfcsource"
	"drifthound/internal/state/tfstate"
)

type Options struct {
	// Providers lists the clouds to enumerate (aws, azure, gcp). UseExplorer is the
	// historical shorthand for including aws. Empty means no cloud side: the
	// diff then lists every state resource as a ghost.
	Providers   []string
	UseExplorer bool

	// CheckOnly stops after the per-provider enablement probes: the report
	// carries only Providers and Errors, no state is downloaded.
	CheckOnly bool

	// Creds carries per-scan cloud credentials (the serve path, where each
	// request may belong to a different org). Zero values fall back to each
	// SDK's default chain (env, shared config, metadata) — the CLI path.
	Creds Credentials

	Globs     []string
	S3URIs    []string
	AWSRegion string

	TFCOrg        string
	TFCToken      string // falls back to TFC_TOKEN, then TFE_TOKEN env
	TFCHost       string
	TFCWorkspaces []string
	TFCPrefixes   []string

	IDPOrg        string
	IDPToken      string // falls back to IDP_TOKEN env
	IDPHost       string
	IDPWorkspaces []string
	IDPPrefixes   []string

	Regions         []string
	Accounts        []string
	ExcludeServices []string
	ExplorerView    string

	Logf   func(format string, args ...any)
	Debugf func(format string, args ...any)
}

// Credentials are explicit per-scan cloud credentials. JSON tags match the
// serve request body; values are never logged.
type Credentials struct {
	AWSAccessKeyID     string `json:"aws_access_key_id,omitempty"`
	AWSSecretAccessKey string `json:"aws_secret_access_key,omitempty"`
	AWSSessionToken    string `json:"aws_session_token,omitempty"`

	AzureTenantID     string `json:"azure_tenant_id,omitempty"`
	AzureClientID     string `json:"azure_client_id,omitempty"`
	AzureClientSecret string `json:"azure_client_secret,omitempty"`

	GCPServiceAccountJSON string `json:"gcp_service_account_json,omitempty"`
}

// collector is what every cloud provider's enumerator implements.
type collector interface {
	Probe(ctx context.Context) error
	Enumerate(ctx context.Context) (<-chan resource.Resource, <-chan error)
}

type providerRun struct {
	name     string
	coll     collector
	classify func(error) Error
}

// Scan runs probe → load states → enumerate → diff. Provider-side failures
// (API not enabled, missing credentials or permissions) and unparseable state
// objects come back as Report.Errors with remediations; infrastructure
// failures (bad flags, unreachable state source) error.
func Scan(ctx context.Context, o Options) (*Report, error) {
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}

	requested, err := normalizeProviders(o.Providers, o.UseExplorer)
	if err != nil {
		return nil, err
	}
	rep := newReport(requested)

	// parseSet is which providers' state resources take part in the diff. With
	// no cloud side at all, keep the historical aws ghost-listing behaviour.
	parseSet := map[string]bool{}
	for _, p := range requested {
		parseSet[p] = true
	}
	if len(requested) == 0 {
		parseSet[resource.ProviderAWS] = true
	}

	exclude := append(append([]string{}, o.ExcludeServices...), "resource-explorer-2")

	// Step 1: build + probe each provider before any state download.
	var active []providerRun
	for _, p := range requested {
		run, err := buildCollector(ctx, p, o, exclude)
		if err == nil {
			err = run.coll.Probe(ctx)
		}
		if err != nil {
			rep.Errors = append(rep.Errors, run.classify(err))
			delete(parseSet, p)
			continue
		}
		active = append(active, run)
	}
	if o.CheckOnly || (len(requested) > 0 && len(active) == 0) {
		rep.finalize()
		return rep, nil
	}

	// Step 2: states.
	sources, err := buildStateSources(ctx, o, logf)
	if err != nil {
		return nil, err
	}
	states, unverifiable, stateErrs, err := loadStates(ctx, sources, o.Accounts, o.Regions, parseSet, logf)
	if err != nil {
		return nil, err
	}
	rep.Errors = append(rep.Errors, stateErrs...)
	rep.Summary.Unverifiable = unverifiable

	// Step 3: enumerate. A provider failing mid-enumeration is dropped from
	// both sides of the diff — a partial cloud side would fake ghosts.
	var cloudRes []resource.Resource
	failed := map[string]bool{}
	for _, run := range active {
		res, err := collect(ctx, run.coll)
		if err != nil {
			rep.Errors = append(rep.Errors, run.classify(err))
			failed[run.name] = true
			continue
		}
		cloudRes = append(cloudRes, res...)
	}
	if len(failed) > 0 {
		for i := range states {
			states[i].Resources = dropProviders(states[i].Resources, failed)
		}
	}

	for _, st := range states {
		rep.States = append(rep.States, StateInfo{
			Name:     st.Name,
			Accounts: sorted(st.Scope.Accounts),
			Regions:  sorted(st.Scope.Regions),
		})
	}

	excludeSet := make(map[string]struct{}, len(exclude))
	for _, s := range exclude {
		excludeSet[strings.ToLower(s)] = struct{}{}
	}
	cloudRes = filterOutServices(cloudRes, excludeSet)
	for i := range states {
		states[i].Resources = filterOutServices(states[i].Resources, excludeSet)
	}

	result := diff.Compute(cloudRes, states)
	rep.Drift = append(rep.Drift, result.Drift...)
	rep.Unscoped = append(rep.Unscoped, result.Unscoped...)
	rep.Ghost = append(rep.Ghost, result.Ghost...)
	rep.Summary.CloudResources = len(cloudRes)
	rep.finalize()
	return rep, nil
}

func normalizeProviders(list []string, useExplorer bool) ([]string, error) {
	set := map[string]bool{}
	for _, p := range list {
		p = strings.ToLower(strings.TrimSpace(p))
		switch p {
		case resource.ProviderAWS, resource.ProviderAzure, resource.ProviderGCP:
			set[p] = true
		case "":
		default:
			return nil, fmt.Errorf("unknown provider %q (supported: aws, azure, gcp)", p)
		}
	}
	if useExplorer {
		set[resource.ProviderAWS] = true
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

func buildCollector(ctx context.Context, provider string, o Options, exclude []string) (providerRun, error) {
	switch provider {
	case resource.ProviderAWS:
		run := providerRun{name: provider, classify: classifyAWS}
		cfg, err := awsConfig(ctx, o)
		if err != nil {
			return run, err
		}
		coll := explorer.New(cfg)
		coll.ViewARN = o.ExplorerView
		coll.Regions = o.Regions
		coll.ExcludeServices = exclude
		run.coll = coll
		return run, nil
	case resource.ProviderAzure:
		run := providerRun{name: provider, classify: classifyAzure}
		cred, err := azgraph.Credential(o.Creds.AzureTenantID, o.Creds.AzureClientID, o.Creds.AzureClientSecret)
		if err != nil {
			return run, err
		}
		coll := azgraph.New(cred)
		coll.Subscriptions = azureSubscriptions(o.Accounts)
		coll.Endpoint = os.Getenv("ARM_ENDPOINT")
		run.coll = coll
		return run, nil
	case resource.ProviderGCP:
		run := providerRun{name: provider, classify: classifyGCP}
		coll, err := gcpasset.New(ctx, gcpProjects(o.Accounts), o.Creds.GCPServiceAccountJSON)
		if err != nil {
			return run, err
		}
		run.coll = coll
		return run, nil
	}
	return providerRun{name: provider, classify: classifyAWS}, fmt.Errorf("no collector for provider %q", provider)
}

// azureSubscriptions keeps only UUID-shaped entries of --accounts, so a mixed
// multi-cloud scan doesn't send AWS account or GCP project IDs to Resource Graph.
func azureSubscriptions(accounts []string) []string {
	var out []string
	for _, a := range accounts {
		if isAzureSubscription(a) {
			out = append(out, a)
		}
	}
	return out
}

// gcpProjects keeps the --accounts entries that are neither 12-digit AWS
// account IDs nor Azure subscription UUIDs.
func gcpProjects(accounts []string) []string {
	var out []string
	for _, a := range accounts {
		if !isAzureSubscription(a) && !isAWSAccountID(a) {
			out = append(out, a)
		}
	}
	return out
}

func isAzureSubscription(a string) bool {
	return len(a) == 36 && strings.Count(a, "-") == 4
}

func isAWSAccountID(a string) bool {
	if len(a) != 12 {
		return false
	}
	for _, c := range a {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// awsConfig is the default chain, overridden by explicit per-scan credentials.
func awsConfig(ctx context.Context, o Options) (aws.Config, error) {
	cfg, err := awsclient.LoadDefault(ctx, o.AWSRegion)
	if err != nil {
		return cfg, err
	}
	if o.Creds.AWSAccessKeyID != "" {
		cfg.Credentials = aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(
			o.Creds.AWSAccessKeyID, o.Creds.AWSSecretAccessKey, o.Creds.AWSSessionToken))
	}
	return cfg, nil
}

func dropProviders(rs []resource.Resource, drop map[string]bool) []resource.Resource {
	out := rs[:0]
	for _, r := range rs {
		if !drop[r.Provider] {
			out = append(out, r)
		}
	}
	return out
}

// buildStateSources constructs every configured state source. AWS config is
// only loaded if at least one S3 URI is supplied, so pure-local mode still
// works without AWS creds.
func buildStateSources(ctx context.Context, o Options, logf func(format string, args ...any)) ([]state.Source, error) {
	var sources []state.Source

	if len(o.Globs) > 0 {
		sources = append(sources, &local.Source{Patterns: o.Globs})
	}

	if len(o.S3URIs) > 0 {
		cfg, err := awsConfig(ctx, o)
		if err != nil {
			return nil, err
		}
		for _, uri := range o.S3URIs {
			bucket, prefix, err := s3source.ParseURI(uri)
			if err != nil {
				return nil, err
			}
			s3src := s3source.New(cfg, bucket, prefix)
			s3src.Debugf = o.Debugf
			sources = append(sources, s3src)
		}
	}

	if o.TFCOrg != "" {
		token := o.TFCToken
		if token == "" {
			token = os.Getenv("TFC_TOKEN")
		}
		if token == "" {
			token = os.Getenv("TFE_TOKEN")
		}
		tfc, err := tfcsource.New(tfcsource.Config{
			Host:         o.TFCHost,
			Token:        token,
			Organization: o.TFCOrg,
			Workspaces:   o.TFCWorkspaces,
			Prefixes:     o.TFCPrefixes,
			Logf:         logf,
			Debugf:       o.Debugf,
		})
		if err != nil {
			return nil, err
		}
		sources = append(sources, tfc)
	}

	if o.IDPOrg != "" {
		token := o.IDPToken
		if token == "" {
			token = os.Getenv("IDP_TOKEN")
		}
		idp, err := idpsource.New(idpsource.Config{
			Host:         o.IDPHost,
			Token:        token,
			Organization: o.IDPOrg,
			Workspaces:   o.IDPWorkspaces,
			Prefixes:     o.IDPPrefixes,
			Logf:         logf,
			Debugf:       o.Debugf,
		})
		if err != nil {
			return nil, err
		}
		sources = append(sources, idp)
	}

	return sources, nil
}

func collect(ctx context.Context, coll collector) ([]resource.Resource, error) {
	resCh, errCh := coll.Enumerate(ctx)
	var out []resource.Resource
	for r := range resCh {
		out = append(out, r)
	}
	for err := range errCh {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// loadStates parses every discovered state, keeps only the providers in
// parseSet, resolves each state's scope, and strips resources without key
// material (no ARN on aws, no id on azure): they can never match a cloud-side
// key, so keeping them would report them as ghosts forever. They are returned
// as a count instead. A state that fails to parse (malformed, truncated) is
// skipped and reported as a state_unreadable Error rather than failing the scan.
func loadStates(ctx context.Context, sources []state.Source, accounts, regions []string, parseSet map[string]bool, logf func(format string, args ...any)) ([]diff.ScopedState, int, []Error, error) {
	var out []diff.ScopedState
	var bad []Error
	unverifiable := 0
	for _, src := range sources {
		refs, err := src.Discover(ctx)
		if err != nil {
			return nil, 0, nil, err
		}
		for _, ref := range refs {
			rc, err := ref.Loader.Load(ctx)
			if err != nil {
				if errors.Is(err, state.ErrSkip) {
					// Source already logged via its Logf; nothing else to do.
					continue
				}
				return nil, 0, nil, fmt.Errorf("load %s: %w", ref.Name, err)
			}
			resources, err := tfstate.Parse(rc, ref.Name)
			_ = rc.Close()
			if err != nil {
				logf("state %s: %v — skipped", ref.Name, err)
				bad = append(bad, Error{
					Source:      ref.Name,
					Code:        CodeStateUnreadable,
					Message:     fmt.Sprintf("parse %s: %v", ref.Name, err),
					Remediation: "The object is not valid Terraform state JSON (malformed or truncated). Fix or remove it, or narrow the scan prefix; until then its resources are reported as untracked.",
				})
				continue
			}

			kept := resources[:0]
			for _, r := range resources {
				if !parseSet[r.Provider] {
					continue
				}
				if keyless(r) {
					unverifiable++
					continue
				}
				kept = append(kept, r)
			}
			resources = kept

			sc := ref.Scope
			if len(accounts) > 0 {
				sc.Accounts = accounts
			}
			if len(regions) > 0 {
				sc.Regions = regions
			}
			if len(sc.Accounts) == 0 || len(sc.Regions) == 0 {
				inferred := inferScope(resources)
				if len(sc.Accounts) == 0 {
					sc.Accounts = inferred.Accounts
				}
				if len(sc.Regions) == 0 {
					sc.Regions = inferred.Regions
				}
			}

			out = append(out, diff.ScopedState{
				Name:      ref.Name,
				Scope:     sc,
				Resources: resources,
			})
		}
	}
	return out, unverifiable, bad, nil
}

func keyless(r resource.Resource) bool {
	switch r.Provider {
	case resource.ProviderAzure:
		return r.ID == ""
	case resource.ProviderGCP:
		// Non-asset ids (IAM members, project services, …) never match an
		// asset path, so they would be false ghosts.
		return !strings.HasPrefix(r.ID, "projects/") &&
			!strings.HasPrefix(r.ID, "organizations/") &&
			!strings.HasPrefix(r.ID, "folders/")
	}
	return r.ARN == ""
}

func inferScope(rs []resource.Resource) state.Scope {
	accSet := map[string]struct{}{}
	regSet := map[string]struct{}{}
	for _, r := range rs {
		if r.Account != "" {
			accSet[r.Account] = struct{}{}
		}
		if r.Region != "" {
			regSet[r.Region] = struct{}{}
		}
	}
	return state.Scope{
		Accounts: keys(accSet),
		Regions:  keys(regSet),
	}
}

func filterOutServices(rs []resource.Resource, exclude map[string]struct{}) []resource.Resource {
	out := make([]resource.Resource, 0, len(rs))
	for _, r := range rs {
		if _, blocked := exclude[strings.ToLower(r.Service)]; blocked {
			continue
		}
		out = append(out, r)
	}
	return out
}

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sorted(ss []string) []string {
	out := append([]string{}, ss...)
	sort.Strings(out)
	return out
}
