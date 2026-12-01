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
// resources of every cloud provider drifthound knows (aws, azurerm). Other
// providers and data sources are skipped; callers filter by enabled provider.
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
	}
	return r
}
