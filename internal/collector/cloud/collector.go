package cloud

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"

	"drifthound/internal/resource"
)

type Scope int

const (
	ScopeRegional Scope = iota
	ScopeGlobal
)

// Collector enumerates live AWS resources. Implementations stream results so
// the differ can start processing before enumeration finishes.
type Collector interface {
	Name() string
	Scope() Scope
	Enumerate(ctx context.Context, cfg aws.Config) (<-chan resource.Resource, <-chan error)
}
