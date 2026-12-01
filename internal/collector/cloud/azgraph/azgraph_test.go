package azgraph

import (
	"testing"

	"drifthound/internal/resource"
)

func TestToResource(t *testing.T) {
	row := map[string]any{
		"id":             "/subscriptions/0000-sub/resourceGroups/RG-One/providers/Microsoft.Storage/storageAccounts/acct",
		"type":           "microsoft.storage/storageaccounts",
		"location":       "West Europe",
		"subscriptionId": "0000-sub",
		"tags":           map[string]any{"env": "prod", "n": 1},
	}
	r := toResource(row)
	if r.Provider != resource.ProviderAzure || r.Origin != resource.OriginCloud {
		t.Errorf("provider/origin = %q/%q", r.Provider, r.Origin)
	}
	if r.Account != "0000-sub" || r.Service != "microsoft.storage" {
		t.Errorf("account=%q service=%q", r.Account, r.Service)
	}
	if r.Region != "westeurope" {
		t.Errorf("region = %q", r.Region)
	}
	if r.Tags["env"] != "prod" || len(r.Tags) != 1 {
		t.Errorf("tags = %v", r.Tags)
	}
	// Key is the lowercased ARM ID so Resource Graph and state casing match.
	want := "/subscriptions/0000-sub/resourcegroups/rg-one/providers/microsoft.storage/storageaccounts/acct"
	if r.Key() != want {
		t.Errorf("key = %q", r.Key())
	}
}

func TestToResourceEmptyRow(t *testing.T) {
	r := toResource(map[string]any{})
	if r.Key() != "" || r.Provider != resource.ProviderAzure {
		t.Errorf("empty row key=%q provider=%q", r.Key(), r.Provider)
	}
}
