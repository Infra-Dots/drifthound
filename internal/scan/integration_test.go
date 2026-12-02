//go:build integration

package scan

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"

	"drifthound/internal/awsclient"
	"drifthound/internal/resource"
)

// TestFlociAWSScan runs the real AWS path — Resource Explorer probe, Search,
// diff — against a floci container (https://floci.io), which auto-provisions
// an aggregator index and default view.
//
// Run: docker run -d -p 4566:4566 floci/floci:2.6.0
//
//	go test -tags integration -run Floci ./internal/scan
//
// Needs floci >= 2.6.0 — 1.x has no Resource Explorer.
func TestFlociAWSScan(t *testing.T) {
	endpoint := os.Getenv("FLOCI_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://localhost:4566"
	}
	waitReachable(t, endpoint)

	t.Setenv("AWS_ENDPOINT_URL", endpoint)
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "us-east-1")

	ctx := context.Background()
	cfg, err := awsclient.LoadDefault(ctx, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	s3c := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	for _, b := range []string{"dh-tracked", "dh-orphan"} {
		if _, err := s3c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &b}); err != nil &&
			!strings.Contains(err.Error(), "BucketAlready") { // rerun against a live container
			t.Fatalf("create bucket %s: %v", b, err)
		}
	}

	// dh-tracked is owned by state, dh-ghost exists only in state.
	state := `{"version":4,"resources":[
	 {"mode":"managed","type":"aws_s3_bucket","name":"t","provider":"provider[\"registry.terraform.io/hashicorp/aws\"]","instances":[{"attributes":{"arn":"arn:aws:s3:::dh-tracked","id":"dh-tracked"}}]},
	 {"mode":"managed","type":"aws_s3_bucket","name":"g","provider":"provider[\"registry.terraform.io/hashicorp/aws\"]","instances":[{"attributes":{"arn":"arn:aws:s3:::dh-ghost","id":"dh-ghost"}}]}
	]}`
	path := filepath.Join(t.TempDir(), "s.tfstate")
	if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := Scan(ctx, Options{
		UseExplorer: true,
		Globs:       []string{path},
		Accounts:    []string{"000000000000"},
		Regions:     []string{"us-east-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("errors = %+v", rep.Errors)
	}
	if !hasKey(rep.Drift, "arn:aws:s3:::dh-orphan") {
		t.Errorf("orphan bucket not in drift: %+v", rep.Drift)
	}
	for _, bucket := range [][]resource.Resource{rep.Drift, rep.Unscoped, rep.Ghost} {
		if hasKey(bucket, "arn:aws:s3:::dh-tracked") {
			t.Errorf("tracked bucket reported untracked: %+v", bucket)
		}
	}
	if !hasKey(rep.Ghost, "arn:aws:s3:::dh-ghost") {
		t.Errorf("ghost bucket missing: %+v", rep.Ghost)
	}
	if rep.Summary.CloudResources < 2 {
		t.Errorf("cloud_resources = %d, want >= 2", rep.Summary.CloudResources)
	}
}

// TestFlociAzureScan runs the real Azure path — Resource Graph probe, paginated
// query, diff — against a floci-az container (https://floci.io/floci-az/),
// seeding storage accounts through its ARM management plane. ARM_ENDPOINT
// points the collector (and a static bearer credential) at the emulator.
//
// Run: docker run -d -p 4577:4577 floci/floci-az:0.18.0
//
//	go test -tags integration -run FlociAzure ./internal/scan
func TestFlociAzureScan(t *testing.T) {
	endpoint := os.Getenv("FLOCI_AZ_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://localhost:4577"
	}
	waitReachable(t, endpoint)
	t.Setenv("ARM_ENDPOINT", endpoint)

	const sub = "00000000-0000-0000-0000-000000000001" // floci-az default subscription
	rg := "/subscriptions/" + sub + "/resourceGroups/dh-rg"
	armPut(t, endpoint, rg+"?api-version=2021-04-01", `{"location":"westeurope"}`)
	for _, sa := range []string{"dhtracked", "dhorphan"} {
		armPut(t, endpoint,
			rg+"/providers/Microsoft.Storage/storageAccounts/"+sa+"?api-version=2023-01-01",
			`{"location":"westeurope","sku":{"name":"Standard_LRS"},"kind":"StorageV2"}`)
	}

	tracked := rg + "/providers/Microsoft.Storage/storageAccounts/dhtracked"
	ghost := rg + "/providers/Microsoft.Storage/storageAccounts/dhghost"
	state := fmt.Sprintf(`{"version":4,"resources":[
	 {"mode":"managed","type":"azurerm_storage_account","name":"t","provider":"provider[\"registry.terraform.io/hashicorp/azurerm\"]","instances":[{"attributes":{"id":%q,"location":"westeurope"}}]},
	 {"mode":"managed","type":"azurerm_storage_account","name":"g","provider":"provider[\"registry.terraform.io/hashicorp/azurerm\"]","instances":[{"attributes":{"id":%q,"location":"westeurope"}}]}
	]}`, tracked, ghost)
	path := filepath.Join(t.TempDir(), "s.tfstate")
	if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := Scan(context.Background(), Options{
		Providers: []string{"azure"},
		Globs:     []string{path},
		Accounts:  []string{sub},
		Regions:   []string{"westeurope"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("errors = %+v", rep.Errors)
	}
	orphanKey := strings.ToLower(rg + "/providers/Microsoft.Storage/storageAccounts/dhorphan")
	if !hasKey(rep.Drift, orphanKey) {
		t.Errorf("orphan storage account not in drift: %+v", rep.Drift)
	}
	for _, bucket := range [][]resource.Resource{rep.Drift, rep.Unscoped, rep.Ghost} {
		if hasKey(bucket, strings.ToLower(tracked)) {
			t.Errorf("tracked storage account reported untracked: %+v", bucket)
		}
	}
	if !hasKey(rep.Ghost, strings.ToLower(ghost)) {
		t.Errorf("ghost storage account missing: %+v", rep.Ghost)
	}
}

// armPut upserts a resource through the emulator's ARM plane; any bearer
// token is accepted.
func armPut(t *testing.T, base, path, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer drifthound")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT %s: %d %s", path, resp.StatusCode, b)
	}
}

func hasKey(rs []resource.Resource, key string) bool {
	for _, r := range rs {
		if r.Key() == key {
			return true
		}
	}
	return false
}

func waitReachable(t *testing.T, endpoint string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get(endpoint) //nolint:noctx // bounded retry loop
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(fmt.Errorf("floci not reachable at %s (docker run -d -p 4566:4566 floci/floci:2.6.0): %w", endpoint, err))
		}
		time.Sleep(time.Second)
	}
}
