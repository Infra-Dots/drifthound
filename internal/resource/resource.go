package resource

import "strings"

type Origin string

const (
	OriginCode  Origin = "code"
	OriginCloud Origin = "cloud"
)

const (
	ProviderAWS   = "aws"
	ProviderAzure = "azure"
	ProviderGCP   = "gcp"
)

type Resource struct {
	Provider string            `json:"provider"`
	ARN      string            `json:"arn,omitempty"`
	ID       string            `json:"id,omitempty"`
	Type     string            `json:"type,omitempty"`
	Service  string            `json:"service,omitempty"`
	Region   string            `json:"region,omitempty"`
	Account  string            `json:"account,omitempty"`
	Tags     map[string]string `json:"tags,omitempty"`
	Origin   Origin            `json:"origin"`
}

// Key is the canonical identity used for diffing. AWS keys on the ARN; Azure
// on the ARM resource ID, lowercased because ARM IDs are case-insensitive and
// segment casing ("resourceGroups" vs "resourcegroups") varies between the
// Resource Graph and Terraform state; GCP on the asset path (case-sensitive).
// Provider key spaces are structurally disjoint ("arn:" vs "/subscriptions/"
// vs "projects/").
func (r Resource) Key() string {
	if r.Provider == ProviderAzure {
		return strings.ToLower(r.ID)
	}
	if r.Provider == ProviderGCP {
		return r.ID
	}
	if r.ARN != "" {
		return r.ARN
	}
	return r.Service + ":" + r.Region + ":" + r.Account + ":" + r.Type + ":" + r.ID
}

// ParseARNScope extracts (service, region, account) from a standard AWS ARN.
// Returns zero values for malformed input rather than erroring — callers treat
// missing fields as "unknown".
func ParseARNScope(arn string) (service, region, account string) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 || parts[0] != "arn" {
		return "", "", ""
	}
	return parts[2], parts[3], parts[4]
}

// ParseARMIDScope extracts (service, subscription) from an ARM resource ID
// like /subscriptions/<sub>/resourceGroups/<rg>/providers/<Namespace>/<type>/<name>.
// service is the lowercased provider namespace. Zero values for malformed input.
func ParseARMIDScope(id string) (service, subscription string) {
	segs := strings.Split(strings.TrimPrefix(id, "/"), "/")
	for i := 0; i+1 < len(segs); i++ {
		switch strings.ToLower(segs[i]) {
		case "subscriptions":
			if subscription == "" {
				subscription = segs[i+1]
			}
		case "providers":
			// The last /providers/ segment names the resource's own namespace.
			service = strings.ToLower(segs[i+1])
		}
	}
	return service, subscription
}

// NormalizeLocation canonicalizes an Azure location: "West Europe" and
// "westeurope" are the same place.
func NormalizeLocation(loc string) string {
	return strings.ToLower(strings.ReplaceAll(loc, " ", ""))
}
