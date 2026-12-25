package model

import (
	"testing"

	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestDeriveRequestIDIsDistinctPerWriteAndStablePerInvocation(t *testing.T) {
	t.Parallel()
	entry := string(base.NewAgentEntryID())
	origin := RequestOrigin{EntryID: entry, ToolCallID: "call-1"}
	seen := map[string]int64{}
	for k := range int64(64) {
		value := DeriveRequestID(origin, k)
		if previous, ok := seen[value]; ok {
			t.Fatalf("writes %d and %d share request ID %s", previous, k, value)
		}
		seen[value] = k
		parsed, err := uuid.Parse(value)
		if err != nil || parsed[6]>>4 != 7 || parsed[8]>>6 != 2 || parsed.String() != value {
			t.Fatalf("%s is not a canonical UUIDv7: %v", value, err)
		}
		if DeriveRequestID(origin, k) != value {
			t.Fatalf("write %d derived a different ID on replay", k)
		}
	}
	if DeriveRequestID(RequestOrigin{EntryID: entry, ToolCallID: "call-2"}, 0) == DeriveRequestID(origin, 0) {
		t.Fatal("different provider calls share a request ID")
	}
	if DeriveRequestID(RequestOrigin{EntryID: string(base.NewAgentEntryID()), ToolCallID: "call-1"}, 0) == DeriveRequestID(origin, 0) {
		t.Fatal("different entries share a request ID")
	}
}
