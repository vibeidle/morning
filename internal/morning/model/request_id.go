package model

import (
	"context"
	"crypto/sha256"
	"strconv"
	"strings"
	"time"

	"uuid"

	"github.com/vibeidle/morning/pkg/id"
)

type requestOriginKey struct{}

type defaultRequestIDKey struct{}

// RequestOrigin identifies the Agent tool invocation whose writes derive default request IDs.
type RequestOrigin struct {
	// EntryID is the persisted tool entry of the invocation.
	EntryID string
	// ToolCallID is the provider call ID inside that entry's response.
	ToolCallID string
}

// WithRequestOrigin binds the invocation that owns writes issued below it.
func WithRequestOrigin(ctx context.Context, entryID, toolCallID string) context.Context {
	return context.WithValue(ctx, requestOriginKey{}, RequestOrigin{EntryID: entryID, ToolCallID: toolCallID})
}

// RequestOriginFrom returns the bound invocation; the zero value means a non-Agent caller.
func RequestOriginFrom(ctx context.Context) RequestOrigin {
	value, _ := ctx.Value(requestOriginKey{}).(RequestOrigin)
	return value
}

// WithDefaultRequestID binds the request ID a write uses when its caller omits one.
func WithDefaultRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, defaultRequestIDKey{}, requestID)
}

// DefaultRequestIDFrom returns the bound default; empty means the write generates a random UUIDv7.
func DefaultRequestIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(defaultRequestIDKey{}).(string)
	return value
}

// DeriveRequestID returns the canonical UUIDv7 for the k-th host write of one Agent tool invocation.
// The timestamp comes from the entry's own UUIDv7 so receipt retention follows the invocation; the remaining
// bits hash (entryID, toolCallID, k), so distinct writes never share an ID and a replay derives the same IDs.
func DeriveRequestID(origin RequestOrigin, k int64) string {
	sum := sha256.Sum256([]byte(origin.EntryID + "\x00" + origin.ToolCallID + "\x00" + strconv.FormatInt(k, 10)))
	var value [16]byte
	copy(value[:], sum[:16])
	stamp := uuid.NewV7()
	if _, suffix, ok := strings.Cut(origin.EntryID, "_"); ok {
		if bits, err := id.Decode128(suffix); err == nil && bits[6]>>4 == 7 && time.UnixMilli(int64(bits[0])<<40|int64(bits[1])<<32|int64(bits[2])<<24|int64(bits[3])<<16|int64(bits[4])<<8|int64(bits[5])).Before(time.Now().Add(time.Minute)) {
			stamp = uuid.UUID(bits)
		}
	}
	copy(value[:6], stamp[:6])
	value[6] = 0x70 | value[6]&0x0f
	value[8] = 0x80 | value[8]&0x3f
	return uuid.UUID(value).String()
}
