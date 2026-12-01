package resource

import "strings"

type Origin string

const (
	OriginCode  Origin = "code"
	OriginCloud Origin = "cloud"
)

// ProviderAWS is the only cloud provider today; GCP/Azure arrive in phase 1.
const ProviderAWS = "aws"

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

// Key is the canonical identity used for diffing. ARN when available,
// otherwise a composite that mirrors the same scope (service/region/account).
func (r Resource) Key() string {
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
