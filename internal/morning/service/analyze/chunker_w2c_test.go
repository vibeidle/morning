package analyze

import (
	"fmt"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestW2COutOfPageReplyPreservesID(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	tr, _ := BuildChunkTranscript(TranscriptInput{
		ChannelID: base.ChannelID("ch_1"),
		SessionID: "sess_1",
		Messages: []model.Message{
			{
				ID:         "m_10",
				SenderID:   "u1",
				SenderName: "Alice",
				Time:       t0,
				Type:       "text",
				ReplyTo:    "m_old",
				Content:    "Following up on earlier thread",
			},
		},
		Location: time.UTC,
	})
	if !strings.Contains(tr, "↩m_old") {
		t.Fatalf("expected out-of-page ReplyTo to render ↩m_old, got:\n%s", tr)
	}
}

func TestW2CPartitionMessagesWithAnchorsUsesLookupContactRemark(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	longRemark := strings.Repeat("客户备注名称非常长", 12) // ~108 CJK chars -> significant token delta
	parent := model.Message{
		ID:         "m_parent",
		SenderID:   "u_vip",
		SenderName: "A",
		Time:       t0.Add(-time.Hour),
		Type:       "text",
		Content:    "hi",
	}
	anchors := map[string]model.Message{"m_parent": parent}
	msgs := make([]model.Message, 0, 6)
	for i := range 6 {
		msgs = append(msgs, model.Message{
			ID:         fmt.Sprintf("m_%d", i+1),
			SenderID:   "u_bob",
			SenderName: "Bob",
			Time:       t0.Add(time.Duration(i) * time.Minute),
			Type:       "text",
			ReplyTo:    "m_parent",
			Content:    "ok",
		})
	}

	// Without lookupContact, short senderName "A" fits in one small budget chunk.
	withoutLookup := partitionMessagesWithAnchors(msgs, 450, false, time.UTC, anchors, nil)
	// With long contact remark via lookupContact, the repeated cue + roster line must push partitioning into more chunks.
	withLookup := partitionMessagesWithAnchors(msgs, 450, false, time.UTC, anchors, func(senderID string) string {
		if senderID == "u_vip" {
			return longRemark
		}
		return ""
	})
	if len(withLookup) <= len(withoutLookup) {
		t.Fatalf("expected lookupContact long remark to increase chunk splits: without=%d with=%d", len(withoutLookup), len(withLookup))
	}
}
