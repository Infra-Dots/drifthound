package scan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drifthound/internal/collector/cloud/explorer"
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
	// The no-ARN aws resource is unverifiable, never a ghost. The google and
	// data resources are skipped by the parser entirely.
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
