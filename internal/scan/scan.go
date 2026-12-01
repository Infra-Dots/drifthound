// Package scan holds the orchestration shared by the CLI and (later) the HTTP
// server: probe the cloud provider first, then load states, then diff.
package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"

	"drifthound/internal/awsclient"
	"drifthound/internal/collector/cloud/explorer"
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
	UseExplorer     bool
	ExplorerView    string

	Logf   func(format string, args ...any)
	Debugf func(format string, args ...any)
}

// Scan runs probe → load states → enumerate → diff. Provider-side failures
// (API not enabled, missing permissions) come back as Report.Errors with
// remediations; infrastructure failures (bad flags, unreadable state) error.
func Scan(ctx context.Context, o Options) (*Report, error) {
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	rep := newReport()

	// Resource Explorer's own resources (indexes, views) can never live in
	// Terraform code — exclude them unconditionally so they don't pollute the
	// unscoped bucket whenever UseExplorer is on.
	exclude := append(append([]string{}, o.ExcludeServices...), "resource-explorer-2")

	// Step 1: enablement probe, before any state download.
	var coll *explorer.Collector
	var awsCfg aws.Config
	if o.UseExplorer {
		var err error
		awsCfg, err = awsclient.LoadDefault(ctx, o.AWSRegion)
		if err != nil {
			return nil, err
		}
		coll = explorer.New()
		coll.ViewARN = o.ExplorerView
		coll.Regions = o.Regions
		coll.ExcludeServices = exclude
		if err := coll.Probe(ctx, awsCfg); err != nil {
			rep.Errors = append(rep.Errors, classifyAWS(err))
			rep.finalize()
			return rep, nil
		}
	}

	// Step 2: states.
	sources, err := buildStateSources(ctx, o, logf)
	if err != nil {
		return nil, err
	}
	states, unverifiable, err := loadStates(ctx, sources, o.Accounts, o.Regions)
	if err != nil {
		return nil, err
	}
	rep.Summary.Unverifiable = unverifiable
	for _, st := range states {
		rep.States = append(rep.States, StateInfo{
			Name:     st.Name,
			Accounts: sorted(st.Scope.Accounts),
			Regions:  sorted(st.Scope.Regions),
		})
	}

	// Step 3: enumerate + diff.
	var cloudRes []resource.Resource
	if coll != nil {
		cloudRes, err = collect(ctx, coll, awsCfg)
		if err != nil {
			// No cloud side: computing the diff would report every tracked
			// resource as a ghost, so return states + the error instead.
			rep.Errors = append(rep.Errors, classifyAWS(err))
			rep.finalize()
			return rep, nil
		}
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

// buildStateSources constructs every configured state source. AWS config is
// only loaded if at least one S3 URI is supplied, so pure-local mode still
// works without AWS creds.
func buildStateSources(ctx context.Context, o Options, logf func(format string, args ...any)) ([]state.Source, error) {
	var sources []state.Source

	if len(o.Globs) > 0 {
		sources = append(sources, &local.Source{Patterns: o.Globs})
	}

	if len(o.S3URIs) > 0 {
		cfg, err := awsclient.LoadDefault(ctx, o.AWSRegion)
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

func collect(ctx context.Context, coll *explorer.Collector, cfg aws.Config) ([]resource.Resource, error) {
	resCh, errCh := coll.Enumerate(ctx, cfg)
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

// loadStates parses every discovered state, resolves each one's scope, and
// strips state resources without an ARN: they can never match a Resource
// Explorer ARN, so keeping them would report them as ghosts forever. They are
// returned as a count instead.
func loadStates(ctx context.Context, sources []state.Source, accounts, regions []string) ([]diff.ScopedState, int, error) {
	var out []diff.ScopedState
	unverifiable := 0
	for _, src := range sources {
		refs, err := src.Discover(ctx)
		if err != nil {
			return nil, 0, err
		}
		for _, ref := range refs {
			rc, err := ref.Loader.Load(ctx)
			if err != nil {
				if errors.Is(err, state.ErrSkip) {
					// Source already logged via its Logf; nothing else to do.
					continue
				}
				return nil, 0, fmt.Errorf("load %s: %w", ref.Name, err)
			}
			resources, err := tfstate.Parse(rc, ref.Name)
			_ = rc.Close()
			if err != nil {
				return nil, 0, fmt.Errorf("parse %s: %w", ref.Name, err)
			}

			verifiable := resources[:0]
			for _, r := range resources {
				if r.ARN == "" {
					unverifiable++
					continue
				}
				verifiable = append(verifiable, r)
			}
			resources = verifiable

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
	return out, unverifiable, nil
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
