package scan

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/aws/smithy-go"
	"google.golang.org/api/googleapi"

	"drifthound/internal/collector/cloud/explorer"
	"drifthound/internal/resource"
)

// SchemaVersion identifies the report envelope; bump on breaking changes.
const SchemaVersion = "1"

// Error codes consumers (CLI, idp) switch on.
const (
	CodeInventoryAPIDisabled    = "inventory_api_disabled"
	CodeNoAggregatorIndex       = "no_aggregator_index"
	CodeInsufficientPermissions = "insufficient_permissions"
	CodeSourceFailed            = "source_failed"
	CodeStateUnreadable         = "state_unreadable"
)

// Report is the structured scan result, stable across CLI and HTTP consumers.
type Report struct {
	SchemaVersion string              `json:"schema_version"`
	ScannedAt     time.Time           `json:"scanned_at"`
	Providers     []string            `json:"providers"`
	States        []StateInfo         `json:"states"`
	Summary       Summary             `json:"summary"`
	Drift         []resource.Resource `json:"drift"`
	Unscoped      []resource.Resource `json:"unscoped"`
	Ghost         []resource.Resource `json:"ghost"`
	Errors        []Error             `json:"errors"`
}

// StateInfo records each loaded state and the scope it claims.
type StateInfo struct {
	Name     string   `json:"name"`
	Accounts []string `json:"accounts"`
	Regions  []string `json:"regions"`
}

type Summary struct {
	Drift          int `json:"drift"`
	Unscoped       int `json:"unscoped"`
	Ghost          int `json:"ghost"`
	Unverifiable   int `json:"unverifiable"`
	States         int `json:"states"`
	CloudResources int `json:"cloud_resources"`
}

// Error is a per-provider or per-source failure carried as data, with a
// human remediation (enable URL / CLI one-liner) rendered verbatim by callers.
type Error struct {
	Source      string `json:"source"`
	Code        string `json:"code"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

func newReport(providers []string) *Report {
	if len(providers) == 0 {
		// No cloud side: the diff still parses aws state (historical behaviour).
		providers = []string{resource.ProviderAWS}
	}
	return &Report{
		SchemaVersion: SchemaVersion,
		ScannedAt:     time.Now().UTC(),
		Providers:     providers,
		States:        []StateInfo{},
		Drift:         []resource.Resource{},
		Unscoped:      []resource.Resource{},
		Ghost:         []resource.Resource{},
		Errors:        []Error{},
	}
}

// finalize makes the report deterministic and fills the bucket counts.
func (r *Report) finalize() {
	sortResources(r.Drift)
	sortResources(r.Unscoped)
	sortResources(r.Ghost)
	sort.Slice(r.States, func(i, j int) bool { return r.States[i].Name < r.States[j].Name })
	r.Summary.Drift = len(r.Drift)
	r.Summary.Unscoped = len(r.Unscoped)
	r.Summary.Ghost = len(r.Ghost)
	r.Summary.States = len(r.States)
}

func sortResources(rs []resource.Resource) {
	sort.Slice(rs, func(i, j int) bool { return rs[i].Key() < rs[j].Key() })
}

// classifyAWS maps an AWS-side failure to a report error with remediation.
func classifyAWS(err error) Error {
	e := Error{Source: resource.ProviderAWS, Code: CodeSourceFailed, Message: err.Error()}
	if errors.Is(err, explorer.ErrNoAggregatorIndex) || errors.Is(err, explorer.ErrNoDefaultView) {
		e.Code = CodeNoAggregatorIndex
		e.Remediation = "enable Resource Explorer with multi-region aggregation (aws resource-explorer-2 create-index, then create a default aggregator view), or pass an existing view with --explorer-view"
		return e
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && strings.Contains(ae.ErrorCode(), "AccessDenied") {
		e.Code = CodeInsufficientPermissions
		e.Remediation = "grant the scanning credentials the AWSResourceExplorerReadOnlyAccess managed policy"
	}
	return e
}

// classifyAzure maps an Azure-side failure to a report error with remediation.
// Resource Graph is always enabled; the real failure mode is missing RBAC.
func classifyAzure(err error) Error {
	e := Error{Source: resource.ProviderAzure, Code: CodeSourceFailed, Message: err.Error()}
	var re *azcore.ResponseError
	if errors.As(err, &re) && (re.StatusCode == 401 || re.StatusCode == 403) {
		e.Code = CodeInsufficientPermissions
		e.Remediation = "grant the scanning credentials the Reader role: az role assignment create --assignee <client-id> --role Reader --scope /subscriptions/<subscription-id>"
	}
	return e
}

// classifyGCP maps a GCP-side failure. A disabled Cloud Asset API comes back
// as a 403 carrying a SERVICE_DISABLED ErrorInfo with Google's activation URL.
func classifyGCP(err error) Error {
	e := Error{Source: resource.ProviderGCP, Code: CodeSourceFailed, Message: err.Error()}
	var ge *googleapi.Error
	if !errors.As(err, &ge) {
		return e
	}
	for _, d := range ge.Details {
		m, ok := d.(map[string]any)
		if !ok || m["reason"] != "SERVICE_DISABLED" {
			continue
		}
		e.Code = CodeInventoryAPIDisabled
		e.Remediation = "enable the Cloud Asset API: gcloud services enable cloudasset.googleapis.com"
		if md, ok := m["metadata"].(map[string]any); ok {
			if url, _ := md["activationUrl"].(string); url != "" {
				e.Remediation = "enable the Cloud Asset API: " + url
			}
		}
		return e
	}
	if ge.Code == 401 || ge.Code == 403 {
		e.Code = CodeInsufficientPermissions
		e.Remediation = "grant the scanning credentials roles/cloudasset.viewer on the project"
	}
	return e
}
