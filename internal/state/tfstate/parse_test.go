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
      "instances": [{"attributes": {"id": "gcs"}}]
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
	// google is unknown, data mode skipped.
	if len(rs) != 2 {
		t.Fatalf("parsed %d resources, want 2: %+v", len(rs), rs)
	}
	aws, az := rs[0], rs[1]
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
}
