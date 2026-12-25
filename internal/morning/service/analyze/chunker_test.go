package analyze

import (
	"encoding/json/jsontext"
	"slices"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestPartitionMessagesSplitsByBudgetAndSilenceGap(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ID: "m1", Time: t0, SenderID: "u1", Content: strings.Repeat("a", 120)},
		{ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", Content: strings.Repeat("b", 120)},
		{ID: "m3", Time: t0.Add(45 * time.Minute), SenderID: "u1", Content: strings.Repeat("c", 120)},
		{ID: "m4", Time: t0.Add(46 * time.Minute), SenderID: "u2", Content: strings.Repeat("d", 120)},
	}
	chunks := PartitionMessages(msgs, 200, false)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks across silence gap, got %d", len(chunks))
	}
	if chunks[0].StartMsgID != "m1" || chunks[0].EndMsgID != "m2" || len(chunks[0].Messages) != 2 {
		t.Fatalf("unexpected chunk 0: %+v", chunks[0])
	}
	if chunks[1].StartMsgID != "m3" || chunks[1].EndMsgID != "m4" || len(chunks[1].Messages) != 2 {
		t.Fatalf("unexpected chunk 1: %+v", chunks[1])
	}
	if chunks[0].ContentHash == "" || chunks[0].ContentHash == chunks[1].ContentHash {
		t.Fatalf("expected distinct non-empty content hashes: %q vs %q", chunks[0].ContentHash, chunks[1].ContentHash)
	}
}

func TestBuildChunkTranscriptV2Formatting(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("CST", 8*3600)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, loc)
	overlap := []model.Message{
		{ID: "m0", Time: t0.Add(-5 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Content: "Earlier context"},
	}
	msgs := []model.Message{
		{ID: "m1", Time: t0, SenderID: "u_alice", SenderName: "Alice", Content: "First line"},
		{ID: "m2", Time: t0.Add(30 * time.Second), SenderID: "u_alice", SenderName: "Alice", Content: "Burst follow-up"},
		{ID: "m3", Time: t0.Add(time.Minute), SenderID: "u_me", SenderName: "Me", IsSelf: true, ReplyTo: "m0", Content: "Replying to overlap"},
		{ID: "m4", Time: t0.Add(2 * time.Minute), SenderID: "u_alice_2", SenderName: "Alice", ReplyTo: "m1", Content: "Second Alice"},
	}

	transcript, meta := BuildChunkTranscript(TranscriptInput{
		ChannelID:    base.ChannelID("ch_1"),
		SessionID:    "grp_1",
		ChannelLabel: "discord",
		SessionName:  "Product Team",
		Messages:     msgs,
		Overlap:      overlap,
		Location:     loc,
	})

	if !strings.Contains(transcript, "<transcript v=2>") || !strings.Contains(transcript, "source: discord · Product Team") {
		t.Fatalf("missing v2 header in transcript:\n%s", transcript)
	}
	if strings.Contains(transcript, "morning://") {
		t.Fatalf("transcript must not contain morning:// URIs:\n%s", transcript)
	}
	if strings.Contains(transcript, "m0 ") {
		t.Fatalf("overlap context must not emit citable msgID:\n%s", transcript)
	}
	if !strings.Contains(transcript, "m2 ·· Burst follow-up") {
		t.Fatalf("expected 2-minute burst folding for m2:\n%s", transcript)
	}
	if !strings.Contains(transcript, "↩m1") {
		t.Fatalf("expected in-chunk reply cue ↩m1:\n%s", transcript)
	}
	if !strings.Contains(transcript, "↩(Alice~lice") {
		t.Fatalf("expected disambiguated external reply cue:\n%s", transcript)
	}
	if meta.SelfID != "u_me" || meta.Roster["u_alice"] == meta.Roster["u_alice_2"] {
		t.Fatalf("expected disambiguated duplicate names and SelfID, got meta=%+v", meta)
	}
}

func TestDecodeStringOrSlice(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{name: "single string", raw: `"morning://channels/ch/sessions/s/messages/1"`, want: []string{"morning://channels/ch/sessions/s/messages/1"}},
		{name: "string array", raw: `["a","","b"]`, want: []string{"a", "b"}},
		{name: "empty string", raw: `""`, want: nil},
		{name: "empty array", raw: `[]`, want: nil},
		{name: "null", raw: `null`, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DecodeStringOrSlice(jsontext.Value(tc.raw))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("DecodeStringOrSlice(%s) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}
