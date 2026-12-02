// Package gcpasset enumerates live Google Cloud resources via Cloud Asset
// Inventory SearchAllResources — one indexed inventory API, the GCP analogue
// of AWS Resource Explorer.
package gcpasset

import (
	"context"
	"fmt"
	"os"
	"strings"

	"golang.org/x/oauth2/google"
	cloudasset "google.golang.org/api/cloudasset/v1"
	"google.golang.org/api/option"

	"drifthound/internal/resource"
)

type Collector struct {
	// Projects to search, one SearchAllResources scope each.
	Projects []string

	svc *cloudasset.Service
}

// New builds the client from an explicit service-account JSON, or Application
// Default Credentials (GOOGLE_APPLICATION_CREDENTIALS, gcloud login, metadata
// server). With no explicit projects it falls back to the terraform-convention
// env vars, then the credential's own project.
func New(ctx context.Context, projects []string, serviceAccountJSON string) (*Collector, error) {
	var creds *google.Credentials
	var err error
	if serviceAccountJSON != "" {
		// The JSON arrives in an API request body: accept only the
		// service-account type, never other credential configurations.
		creds, err = google.CredentialsFromJSONWithType(ctx, []byte(serviceAccountJSON),
			google.ServiceAccount, cloudasset.CloudPlatformScope)
	} else {
		creds, err = google.FindDefaultCredentials(ctx, cloudasset.CloudPlatformScope)
	}
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		p := envFirst("GOOGLE_PROJECT", "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT")
		if p == "" {
			p = creds.ProjectID
		}
		if p == "" {
			return nil, fmt.Errorf("no gcp project: pass --accounts <project-id> or set GOOGLE_PROJECT")
		}
		projects = []string{p}
	}
	svc, err := cloudasset.NewService(ctx, option.WithCredentials(creds))
	if err != nil {
		return nil, err
	}
	return &Collector{Projects: projects, svc: svc}, nil
}

func envFirst(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// Probe runs a one-row search per project so a disabled Cloud Asset API or a
// missing role surfaces before any state download.
func (c *Collector) Probe(ctx context.Context) error {
	for _, p := range c.Projects {
		_, err := c.svc.V1.SearchAllResources("projects/" + p).PageSize(1).Context(ctx).Do()
		if err != nil {
			return fmt.Errorf("cloud asset probe %s: %w", p, err)
		}
	}
	return nil
}

func (c *Collector) Enumerate(ctx context.Context) (<-chan resource.Resource, <-chan error) {
	out := make(chan resource.Resource)
	errs := make(chan error, 1)
	go c.run(ctx, out, errs)
	return out, errs
}

func (c *Collector) run(ctx context.Context, out chan<- resource.Resource, errs chan<- error) {
	defer close(out)
	defer close(errs)

	for _, project := range c.Projects {
		call := c.svc.V1.SearchAllResources("projects/" + project).PageSize(500)
		err := call.Pages(ctx, func(page *cloudasset.SearchAllResourcesResponse) error {
			for _, row := range page.Results {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case out <- toResource(project, row):
				}
			}
			return nil
		})
		if err != nil {
			errs <- fmt.Errorf("cloud asset search %s: %w", project, err)
			return
		}
	}
}

// toResource maps a search result. The asset Name is
// //<service>.googleapis.com/<path>; the path is the matching key, since the
// terraform google provider's id is (usually) that same path.
func toResource(project string, r *cloudasset.ResourceSearchResult) resource.Resource {
	res := resource.Resource{
		Provider: resource.ProviderGCP,
		Origin:   resource.OriginCloud,
		Account:  project,
		Type:     r.AssetType,
		Region:   resource.NormalizeLocation(r.Location),
	}
	if host, path, ok := strings.Cut(strings.TrimPrefix(r.Name, "//"), "/"); ok {
		res.ID = path
		res.Service = strings.TrimSuffix(host, ".googleapis.com")
	}
	if len(r.Labels) > 0 {
		res.Tags = r.Labels
	}
	return res
}
