package gcpasset

import (
	"testing"

	cloudasset "google.golang.org/api/cloudasset/v1"

	"drifthound/internal/resource"
)

func TestToResource(t *testing.T) {
	r := toResource("my-proj", &cloudasset.ResourceSearchResult{
		Name:      "//compute.googleapis.com/projects/my-proj/zones/us-central1-a/instances/vm1",
		AssetType: "compute.googleapis.com/Instance",
		Location:  "us-central1-a",
		Labels:    map[string]string{"env": "prod"},
	})
	if r.Provider != resource.ProviderGCP || r.Origin != resource.OriginCloud {
		t.Errorf("provider/origin = %q/%q", r.Provider, r.Origin)
	}
	if r.Service != "compute" || r.Account != "my-proj" || r.Region != "us-central1-a" {
		t.Errorf("scope = service %q account %q region %q", r.Service, r.Account, r.Region)
	}
	if r.Tags["env"] != "prod" {
		t.Errorf("tags = %v", r.Tags)
	}
	// Key is the asset path, matching the terraform google state id.
	if r.Key() != "projects/my-proj/zones/us-central1-a/instances/vm1" {
		t.Errorf("key = %q", r.Key())
	}
}

func TestToResourceBadName(t *testing.T) {
	r := toResource("p", &cloudasset.ResourceSearchResult{Name: "nonsense"})
	if r.Key() != "" || r.Provider != resource.ProviderGCP {
		t.Errorf("bad name key=%q provider=%q", r.Key(), r.Provider)
	}
}
