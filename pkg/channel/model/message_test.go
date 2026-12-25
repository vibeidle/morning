package model

import (
	json "encoding/json/v2"
	"strings"
	"testing"
	"time"
)

func TestMessageSubsessionsWire(t *testing.T) {
	t.Parallel()
	empty := &Message{}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "subsessions") {
		t.Fatalf("nil subsessions must be omitted: %s", raw)
	}

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	message := &Message{Subsessions: []SubsessionSummary{{ID: "t1", Name: "Thread", ReplyCount: 2, LastReplyTime: at, CreatedAt: at}}}
	raw, err = json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"subsessions":[`, `"id":"t1"`, `"replyCount":2`, `"createdAt":"2026-01-02T03:04:05Z"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("wire is missing %s: %s", want, raw)
		}
	}

	message.Subsessions = []SubsessionSummary{}
	raw, err = json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"subsessions":[]`) {
		t.Fatalf("empty subsessions must clear the collection: %s", raw)
	}
}
