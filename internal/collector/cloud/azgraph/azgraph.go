// Package azgraph enumerates live Azure resources via Azure Resource Graph —
// one indexed inventory API, the Azure analogue of AWS Resource Explorer.
package azgraph

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resourcegraph/armresourcegraph"

	"drifthound/internal/resource"
)

const query = "Resources | project id, type, location, subscriptionId, tags"

type Collector struct {
	// Subscriptions, if non-empty, limits the query; otherwise Resource Graph
	// searches every subscription the credential can read.
	Subscriptions []string

	// Endpoint points the client at a non-public ARM endpoint (an emulator, a
	// private cloud), usually from the ARM_ENDPOINT env. Empty = public Azure.
	Endpoint string

	cred   azcore.TokenCredential
	client *armresourcegraph.Client
}

func New(cred azcore.TokenCredential) *Collector { return &Collector{cred: cred} }

// Credential builds the Azure token credential: the explicit service principal
// when complete, else one from env — AZURE_* (SDK convention) or ARM_*
// (Terraform convention, what InfraDots stores) — else the SDK default chain
// (az CLI, managed identity, …).
func Credential(tenant, client, secret string) (azcore.TokenCredential, error) {
	if os.Getenv("ARM_ENDPOINT") != "" {
		// A non-public endpoint can't mint real Entra tokens; emulators accept
		// any bearer token.
		return staticCredential{}, nil
	}
	if tenant == "" {
		tenant = envFirst("AZURE_TENANT_ID", "ARM_TENANT_ID")
	}
	if client == "" {
		client = envFirst("AZURE_CLIENT_ID", "ARM_CLIENT_ID")
	}
	if secret == "" {
		secret = envFirst("AZURE_CLIENT_SECRET", "ARM_CLIENT_SECRET")
	}
	if tenant != "" && client != "" && secret != "" {
		return azidentity.NewClientSecretCredential(tenant, client, secret, nil)
	}
	return azidentity.NewDefaultAzureCredential(nil)
}

func envFirst(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// Probe runs a one-row query so a credential or permission problem (Resource
// Graph needs the Reader role) surfaces before any state download.
func (c *Collector) Probe(ctx context.Context) error {
	client, err := c.newClient()
	if err != nil {
		return err
	}
	_, err = client.Resources(ctx, c.request("Resources | project id | limit 1", nil), nil)
	if err != nil {
		return fmt.Errorf("resource graph probe: %w", err)
	}
	c.client = client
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

	client := c.client
	if client == nil {
		var err error
		client, err = c.newClient()
		if err != nil {
			errs <- err
			return
		}
	}

	var skipToken *string
	for {
		resp, err := client.Resources(ctx, c.request(query, skipToken), nil)
		if err != nil {
			errs <- fmt.Errorf("resource graph query: %w", err)
			return
		}
		rows, _ := resp.Data.([]any)
		for _, row := range rows {
			m, ok := row.(map[string]any)
			if !ok {
				continue
			}
			select {
			case <-ctx.Done():
				errs <- ctx.Err()
				return
			case out <- toResource(m):
			}
		}
		if resp.SkipToken == nil || *resp.SkipToken == "" {
			return
		}
		skipToken = resp.SkipToken
	}
}

func (c *Collector) newClient() (*armresourcegraph.Client, error) {
	var opts *arm.ClientOptions
	if c.Endpoint != "" {
		opts = &arm.ClientOptions{ClientOptions: azcore.ClientOptions{
			InsecureAllowCredentialWithHTTP: true,
			Cloud: cloud.Configuration{
				Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
					cloud.ResourceManager: {Endpoint: c.Endpoint, Audience: c.Endpoint},
				},
			},
		}}
	}
	return armresourcegraph.NewClient(c.cred, opts)
}

type staticCredential struct{}

func (staticCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "drifthound", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func (c *Collector) request(q string, skipToken *string) armresourcegraph.QueryRequest {
	req := armresourcegraph.QueryRequest{
		Query: to.Ptr(q),
		Options: &armresourcegraph.QueryRequestOptions{
			ResultFormat: to.Ptr(armresourcegraph.ResultFormatObjectArray),
			Top:          to.Ptr[int32](1000),
			SkipToken:    skipToken,
		},
	}
	for _, s := range c.Subscriptions {
		req.Subscriptions = append(req.Subscriptions, to.Ptr(s))
	}
	return req
}

func toResource(row map[string]any) resource.Resource {
	res := resource.Resource{Provider: resource.ProviderAzure, Origin: resource.OriginCloud}
	if v, ok := row["id"].(string); ok {
		res.ID = v
		res.Service, res.Account = resource.ParseARMIDScope(v)
	}
	if v, ok := row["type"].(string); ok {
		res.Type = v
	}
	if v, ok := row["location"].(string); ok {
		res.Region = resource.NormalizeLocation(v)
	}
	if v, ok := row["subscriptionId"].(string); ok && v != "" {
		res.Account = v
	}
	if tags, ok := row["tags"].(map[string]any); ok {
		res.Tags = make(map[string]string, len(tags))
		for k, v := range tags {
			if s, ok := v.(string); ok {
				res.Tags[k] = s
			}
		}
	}
	return res
}
