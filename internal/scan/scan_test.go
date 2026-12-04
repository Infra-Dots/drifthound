package scan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"google.golang.org/api/googleapi"

	"drifthound/internal/collector/cloud/explorer"
	"drifthound/internal/resource"
)

const stateFixture = `{
  "version": 4,
  "terraform_version": "1.9.0",
  "resources": [
    {
      "mode": "managed", "type": "aws_s3_bucket", "name": "b", "provider": "provider[\"registry.terraform.io/hashicorp/aws\"]",
      "instances": [{"attributes": {"arn": "arn:aws:s3:::zzz-bucket", "id": "zzz-bucket"}}]
    },
    {
      "mode": "managed", "type": "aws_iam_role", "name": "r", "provider": "provider[\"registry.terraform.io/hashicorp/aws\"]",
      "instances": [{"attributes": {"arn": "arn:aws:iam::123456789012:role/aaa", "id": "aaa"}}]
    },
    {
      "mode": "managed", "type": "aws_route_table_association", "name": "a", "provider": "provider[\"registry.terraform.io/hashicorp/aws\"]",
      "instances": [{"attributes": {"id": "rtbassoc-1"}}]
    },
    {
      "mode": "managed", "type": "google_storage_bucket", "name": "g", "provider": "provider[\"registry.terraform.io/hashicorp/google\"]",
      "instances": [{"attributes": {"id": "gcs"}}]
    },
    {
      "mode": "data", "type": "aws_caller_identity", "name": "me", "provider": "provider[\"registry.terraform.io/hashicorp/aws\"]",
      "instances": [{"attributes": {"id": "123456789012"}}]
    }
  ]
}`

func TestScanReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.tfstate")
	if err := os.WriteFile(path, []byte(stateFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := Scan(context.Background(), Options{Globs: []string{path}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	if rep.SchemaVersion != "1" {
		t.Errorf("schema_version = %q", rep.SchemaVersion)
	}
	if rep.ScannedAt.IsZero() {
		t.Error("scanned_at is zero")
	}
	// No cloud scan: the two ARN-bearing resources are ghosts, sorted by key.
	if got := len(rep.Ghost); got != 2 {
		t.Fatalf("ghost = %d, want 2", got)
	}
	if rep.Ghost[0].ARN != "arn:aws:iam::123456789012:role/aaa" || rep.Ghost[1].ARN != "arn:aws:s3:::zzz-bucket" {
		t.Errorf("ghost order = %q, %q", rep.Ghost[0].ARN, rep.Ghost[1].ARN)
	}
	// The no-ARN aws resource is unverifiable, never a ghost. The google
	// resource is filtered out (gcp not enabled) and data mode is skipped.
	if rep.Summary.Unverifiable != 1 {
		t.Errorf("unverifiable = %d, want 1", rep.Summary.Unverifiable)
	}
	if rep.Summary.Ghost != 2 || rep.Summary.States != 1 {
		t.Errorf("summary = %+v", rep.Summary)
	}
	if len(rep.States) != 1 || rep.States[0].Name != path {
		t.Errorf("states = %+v", rep.States)
	}
	if rep.Ghost[0].Provider != "aws" {
		t.Errorf("provider = %q", rep.Ghost[0].Provider)
	}

	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"schema_version":"1"`, `"drift":[]`, `"unscoped":[]`, `"errors":[]`, `"arn":"arn:aws:s3:::zzz-bucket"`} {
		if !strings.Contains(s, want) {
			t.Errorf("JSON missing %s in: %s", want, s)
		}
	}
	if strings.Contains(s, "null") {
		t.Errorf("JSON contains null: %s", s)
	}
}

func TestNormalizeProviders(t *testing.T) {
	ps, err := normalizeProviders([]string{"Azure", "aws", "azure"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 || ps[0] != "aws" || ps[1] != "azure" {
		t.Errorf("providers = %v", ps)
	}
	if _, err := normalizeProviders([]string{"digitalocean"}, false); err == nil {
		t.Error("unknown provider accepted")
	}
}

func TestAzureStateIgnoredWithoutAzureProvider(t *testing.T) {
	// An azure resource in state must not become a ghost when only the
	// historical aws-only diff runs.
	dir := t.TempDir()
	path := filepath.Join(dir, "az.tfstate")
	st := `{"version":4,"resources":[{"mode":"managed","type":"azurerm_storage_account","name":"sa","provider":"provider[\"registry.terraform.io/hashicorp/azurerm\"]","instances":[{"attributes":{"id":"/subscriptions/s/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/a","location":"westeurope"}}]}]}`
	if err := os.WriteFile(path, []byte(st), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := Scan(context.Background(), Options{Globs: []string{path}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Ghost) != 0 || rep.Summary.Unverifiable != 0 {
		t.Errorf("ghost=%d unverifiable=%d, want 0/0", len(rep.Ghost), rep.Summary.Unverifiable)
	}
}

func TestClassifyAzure(t *testing.T) {
	e := classifyAzure(&azcore.ResponseError{StatusCode: 403, ErrorCode: "AuthorizationFailed"})
	if e.Code != CodeInsufficientPermissions || e.Remediation == "" {
		t.Errorf("classify 403 = %+v", e)
	}
	e = classifyAzure(os.ErrDeadlineExceeded)
	if e.Code != CodeSourceFailed {
		t.Errorf("fallback = %+v", e)
	}
}

func TestClassifyGCP(t *testing.T) {
	disabled := &googleapi.Error{
		Code:    403,
		Message: "Cloud Asset API has not been used",
		Details: []any{map[string]any{
			"@type":    "type.googleapis.com/google.rpc.ErrorInfo",
			"reason":   "SERVICE_DISABLED",
			"metadata": map[string]any{"activationUrl": "https://console.developers.google.com/apis/api/cloudasset.googleapis.com/overview?project=p"},
		}},
	}
	e := classifyGCP(disabled)
	if e.Code != CodeInventoryAPIDisabled || !strings.Contains(e.Remediation, "console.developers.google.com") {
		t.Errorf("service disabled = %+v", e)
	}
	e = classifyGCP(&googleapi.Error{Code: 403, Message: "forbidden"})
	if e.Code != CodeInsufficientPermissions {
		t.Errorf("403 = %+v", e)
	}
	e = classifyGCP(os.ErrDeadlineExceeded)
	if e.Code != CodeSourceFailed {
		t.Errorf("fallback = %+v", e)
	}
}

func TestKeylessGCP(t *testing.T) {
	iam := resource.Resource{Provider: resource.ProviderGCP, ID: "my-proj roles/viewer user:a@b.c"}
	if !keyless(iam) {
		t.Error("IAM member id should be unverifiable")
	}
	vm := resource.Resource{Provider: resource.ProviderGCP, ID: "projects/p/zones/z/instances/i"}
	if keyless(vm) {
		t.Error("asset path should be verifiable")
	}
}

func TestGCPProjects(t *testing.T) {
	got := gcpProjects([]string{"123456789012", "00000000-0000-0000-0000-000000000000", "my-proj"})
	if len(got) != 1 || got[0] != "my-proj" {
		t.Errorf("gcpProjects = %v", got)
	}
}

func TestClassifyAWS(t *testing.T) {
	e := classifyAWS(explorer.ErrNoAggregatorIndex)
	if e.Code != CodeNoAggregatorIndex {
		t.Errorf("code = %q", e.Code)
	}
	if e.Remediation == "" {
		t.Error("remediation empty")
	}
	e = classifyAWS(os.ErrPermission)
	if e.Code != CodeSourceFailed {
		t.Errorf("fallback code = %q", e.Code)
	}
}

func TestBadStateSkippedWithError(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "a.tfstate")
	bad := filepath.Join(dir, "b.tfstate")
	if err := os.WriteFile(good, []byte(stateFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte(`{"version": 4, "resources": [`), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := Scan(context.Background(), Options{Globs: []string{good, bad}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(rep.States) != 1 || rep.States[0].Name != good {
		t.Errorf("states = %+v, want only the good one", rep.States)
	}
	if len(rep.Errors) != 1 || rep.Errors[0].Code != CodeStateUnreadable || rep.Errors[0].Source != bad {
		t.Fatalf("errors = %+v, want one state_unreadable for %s", rep.Errors, bad)
	}
	if rep.Errors[0].Remediation == "" {
		t.Error("remediation is empty")
	}
	if got := len(rep.Ghost); got != 2 {
		t.Errorf("ghost = %d, want 2 (good state still loaded)", got)
	}
}
