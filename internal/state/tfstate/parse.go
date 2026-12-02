package tfstate

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"drifthound/internal/resource"
)

type fileFormat struct {
	Version          int             `json:"version"`
	TerraformVersion string          `json:"terraform_version"`
	Resources        []resourceEntry `json:"resources"`
}

type resourceEntry struct {
	Mode      string         `json:"mode"`
	Type      string         `json:"type"`
	Name      string         `json:"name"`
	Provider  string         `json:"provider"`
	Instances []resourceInst `json:"instances"`
}

type resourceInst struct {
	Attributes map[string]any `json:"attributes"`
}

// Parse reads a Terraform state JSON document and returns the managed
// resources of every cloud provider drifthound knows (aws, azurerm, google).
// Other providers and data sources are skipped; callers filter by enabled
// provider.
func Parse(r io.Reader, sourceName string) ([]resource.Resource, error) {
	var f fileFormat
	if err := json.NewDecoder(r).Decode(&f); err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}

	var out []resource.Resource
	for _, e := range f.Resources {
		if e.Mode != "managed" {
			continue
		}
		provider := providerOf(e.Provider)
		if provider == "" {
			continue
		}
		for _, inst := range e.Instances {
			out = append(out, toResource(provider, e.Type, inst.Attributes))
		}
	}
	return out, nil
}

func providerOf(tfProvider string) string {
	switch {
	case strings.Contains(tfProvider, "hashicorp/aws") || strings.Contains(tfProvider, "\"aws\""):
		return resource.ProviderAWS
	case strings.Contains(tfProvider, "hashicorp/azurerm") || strings.Contains(tfProvider, "\"azurerm\""):
		return resource.ProviderAzure
	case strings.Contains(tfProvider, "hashicorp/google") || strings.Contains(tfProvider, "\"google\""):
		return resource.ProviderGCP // also matches google-beta
	}
	return ""
}

func toResource(provider, tfType string, attrs map[string]any) resource.Resource {
	r := resource.Resource{
		Provider: provider,
		Type:     tfType,
		Origin:   resource.OriginCode,
	}
	if v, ok := attrs["arn"].(string); ok {
		r.ARN = v
	}
	if v, ok := attrs["id"].(string); ok {
		r.ID = v
	}
	if tags, ok := attrs["tags"].(map[string]any); ok {
		r.Tags = make(map[string]string, len(tags))
		for k, v := range tags {
			if s, ok := v.(string); ok {
				r.Tags[k] = s
			}
		}
	}
	switch provider {
	case resource.ProviderAWS:
		if r.ARN != "" {
			r.Service, r.Region, r.Account = resource.ParseARNScope(r.ARN)
		}
	case resource.ProviderAzure:
		r.Service, r.Account = resource.ParseARMIDScope(r.ID)
		if loc, ok := attrs["location"].(string); ok {
			r.Region = resource.NormalizeLocation(loc)
		}
	case resource.ProviderGCP:
		r.ID = gcpAssetPath(tfType, r.ID)
		r.Service = gcpService(tfType)
		r.Account = gcpProject(r.ID, attrs)
		for _, k := range []string{"location", "region", "zone"} {
			if v, ok := attrs[k].(string); ok && v != "" {
				r.Region = resource.NormalizeLocation(v)
				break
			}
		}
	}
	return r
}

// gcpAssetPath turns a terraform google id into the path Cloud Asset Inventory
// publishes after //<service>.googleapis.com/. Most modern ids already are
// that path; a legacy self_link URL is cut at /projects/.
// shortcut: override map covers storage buckets only, extend as real scans surface divergent types
func gcpAssetPath(tfType, id string) string {
	if id == "" {
		return ""
	}
	if tfType == "google_storage_bucket" {
		return "projects/_/buckets/" + id
	}
	if i := strings.Index(id, "/projects/"); i > 0 && strings.Contains(id[:i], "://") {
		return id[i+1:]
	}
	return id
}

// gcpService guesses the service from the resource type (google_compute_instance
// → compute), lining up with the cloud side's //<service>.googleapis.com host.
func gcpService(tfType string) string {
	parts := strings.SplitN(tfType, "_", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

func gcpProject(path string, attrs map[string]any) string {
	segs := strings.Split(path, "/")
	for i := 0; i+1 < len(segs); i++ {
		if segs[i] == "projects" && segs[i+1] != "_" {
			return segs[i+1]
		}
	}
	if v, ok := attrs["project"].(string); ok {
		return v
	}
	return ""
}
