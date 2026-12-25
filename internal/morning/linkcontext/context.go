// Package linkcontext carries trusted link ancestry across Channel and file operations.
// Only the authenticated link boundary imports wire metadata; public headers never set it.
package linkcontext

import (
	"context"
	"slices"

	base "github.com/vibeidle/morning/internal/base/model"
)

type visitedKey struct{}

// WithVisited retains a private copy of the instances traversed by an operation.
func WithVisited(ctx context.Context, ids []base.MorningID) context.Context {
	return context.WithValue(ctx, visitedKey{}, slices.Clone(ids))
}

// Visited returns a copy so appending at one hop cannot change a sibling operation.
func Visited(ctx context.Context) []base.MorningID {
	ids, _ := ctx.Value(visitedKey{}).([]base.MorningID)
	return slices.Clone(ids)
}
