package tfstate

import (
	"strings"
	"testing"

	"drifthound/internal/resource"
)

const mixedState = `{
  "version": 4,
  "resources": [
    {
      "mode": "managed", "type": "aws_s3_bucket", "name": "b", "provider": "provider[\"registry.terraform.io/hashicorp/aws\"]",
      "instances": [{"attributes": {"arn": "arn:aws:s3:::demo", "id": "demo"}}]
    },
    {
      "mode": "managed", "type": "azurerm_storage_account", "name": "sa", "provider": "provider[\"registry.terraform.io/hashicorp/azurerm\"]",
      "instances": [{"attributes": {"id": "/subscriptions/0000-sub/resourceGroups/RG/providers/Microsoft.Storage/storageAccounts/acct", "location": "West Europe"}}]
    },
    {
      "mode": "managed", "type": "google_storage_bucket", "name": "g", "provider": "provider[\"registry.terraform.io/hashicorp/google\"]",
      "instances": [{"attributes": {"id": "my-bucket", "project": "my-proj", "location": "US"}}]
    },
    {
      "mode": "managed", "type": "google_compute_instance", "name": "vm", "provider": "provider[\"registry.terraform.io/hashicorp/google\"]",
      "instances": [{"attributes": {"id": "https://www.googleapis.com/compute/v1/projects/my-proj/zones/us-central1-a/instances/vm1", "zone": "us-central1-a"}}]
    },
    {
      "mode": "managed", "type": "unsupported_thing", "name": "x", "provider": "provider[\"registry.terraform.io/digitalocean/digitalocean\"]",
      "instances": [{"attributes": {"id": "d"}}]
    },
    {
      "mode": "data", "type": "azurerm_client_config", "name": "me", "provider": "provider[\"registry.terraform.io/hashicorp/azurerm\"]",
      "instances": [{"attributes": {"id": "x"}}]
    }
  ]
}`

func TestParseMultiProvider(t *testing.T) {
	rs, err := Parse(strings.NewReader(mixedState), "test")
	if err != nil {
		t.Fatal(err)
	}
	// digitalocean is unknown, data mode skipped.
	if len(rs) != 4 {
		t.Fatalf("parsed %d resources, want 4: %+v", len(rs), rs)
	}
	aws, az, bucket, vm := rs[0], rs[1], rs[2], rs[3]
	if aws.Provider != resource.ProviderAWS || aws.ARN != "arn:aws:s3:::demo" {
		t.Errorf("aws = %+v", aws)
	}
	if az.Provider != resource.ProviderAzure {
		t.Errorf("azure provider = %q", az.Provider)
	}
	if az.Account != "0000-sub" || az.Service != "microsoft.storage" || az.Region != "westeurope" {
		t.Errorf("azure scope = account %q service %q region %q", az.Account, az.Service, az.Region)
	}
	// Same key as the Resource Graph side despite casing differences.
	want := "/subscriptions/0000-sub/resourcegroups/rg/providers/microsoft.storage/storageaccounts/acct"
	if az.Key() != want {
		t.Errorf("azure key = %q", az.Key())
	}

	// Storage bucket ids diverge from the asset path: the override maps them.
	if bucket.Provider != resource.ProviderGCP || bucket.Key() != "projects/_/buckets/my-bucket" {
		t.Errorf("bucket = %+v", bucket)
	}
	if bucket.Account != "my-proj" || bucket.Service != "storage" || bucket.Region != "us" {
		t.Errorf("bucket scope = account %q service %q region %q", bucket.Account, bucket.Service, bucket.Region)
	}
	// A legacy self_link id is cut down to the asset path.
	if vm.Key() != "projects/my-proj/zones/us-central1-a/instances/vm1" {
		t.Errorf("vm key = %q", vm.Key())
	}
	if vm.Account != "my-proj" || vm.Service != "compute" || vm.Region != "us-central1-a" {
		t.Errorf("vm scope = account %q service %q region %q", vm.Account, vm.Service, vm.Region)
	}
}
