package transcript

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type source struct {
	pages map[string]model.SubmessagePage
}

func (s source) ListSubmessages(_ context.Context, _ base.ChannelID, q model.SubmessageQuery) (model.SubmessagePage, error) {
	return s.pages[q.After], nil
}

func TestProjectionRetainsLaterBlocksAndTrailingFailure(t *testing.T) {
	data, err := model.EncodeSubmessageData(model.SubmessageData{Name: "build", Output: "begin\n\n" + strings.Repeat("routine output\n", 1000) + "\nfinal: compilation failed", Error: "exit status 1"})
	if err != nil {
		t.Fatal(err)
	}
	reader := source{pages: map[string]model.SubmessagePage{
		"":     {Items: []model.Submessage{{ID: "first", Position: 0, Type: "text", Content: "initial answer"}}, Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "next"}},
		"next": {Items: []model.Submessage{{ID: "later", Position: 1, Type: "text", Content: "Important later decision: do not deploy"}, {ID: "tool", Position: 2, Type: "tool", Status: "failed", Data: data}}},
	}}
	projected, limits, err := Read(t.Context(), reader, model.Message{ID: "m", ChannelID: "ch", SessionID: "room", Content: "initial answer", SubmessageCount: 3}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(limits) != 0 {
		t.Fatal(limits)
	}
	raw, err := json.Marshal(projected)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Important later decision: do not deploy", "final: compilation failed", "exit status 1", `"status":"failed"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %q: %s", want, raw)
		}
	}
	if strings.Count(string(raw), "initial answer") != 1 {
		t.Fatalf("parent duplicated: %s", raw)
	}
}

func TestProjectionFoldsRepeatedQuotesAndCode(t *testing.T) {
	text := "Decision one\n\n> quoted text\n\n```go\nwork()\n```\n\nDecision two\n\n> quoted text\n\n```go\nwork()\n```\n\nFinal decision"
	got := Fold(text)
	for _, want := range []string{"Decision one", "Decision two", "Final decision"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lost %s: %s", want, got)
		}
	}
	if strings.Count(got, "quoted text") != 1 || strings.Count(got, "work()") != 1 {
		t.Fatalf("not folded: %s", got)
	}
}

func TestProjectionInlineMediaAndIncompleteSource(t *testing.T) {
	inline, err := sqltype.EncodeJSON([]map[string]any{{"id": "forward", "position": 0, "type": "text", "content": "forwarded decision", "media": []base.Media{{Type: "image", URL: "image.png"}}}})
	if err != nil {
		t.Fatal(err)
	}
	got, limits, err := Read(t.Context(), source{}, model.Message{ID: "m", ChannelID: "ch", SessionID: "room", Submessages: inline}, false)
	if err != nil || len(limits) != 0 {
		t.Fatal(limits, err)
	}
	if !strings.Contains(string(got.Media), "image.png") || len(got.Submessages) != 1 || got.Submessages[0].Content != "forwarded decision" {
		t.Fatalf("inline material lost: %+v", got)
	}
	_, limits, err = Read(t.Context(), source{}, model.Message{ID: "m", SubmessageCount: 1}, true)
	if err != nil || len(limits) == 0 {
		t.Fatal("backup incompleteness hidden", limits, err)
	}
}

func TestProjectionRejectsRepeatedCursor(t *testing.T) {
	reader := source{pages: map[string]model.SubmessagePage{"": {Items: []model.Submessage{{ID: "a"}}, Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "same"}}, "same": {Items: []model.Submessage{{ID: "b"}}, Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "same"}}}}
	_, _, err := Read(t.Context(), reader, model.Message{ID: "m", SubmessageCount: 3}, false)
	if err == nil {
		t.Fatal("repeating source cursor accepted")
	}
}

func TestProjectionPreservesNestedAttributionAndDetectsMissingBlocks(t *testing.T) {
	inline, err := sqltype.EncodeJSON([]map[string]any{{"id": "one", "senderID": "alice", "senderName": "Alice", "position": 0, "type": "text", "content": "agreed", "submessages": []map[string]any{{"id": "one", "senderID": "bob", "senderName": "Bob", "position": 0, "type": "text", "content": "later correction"}}}})
	if err != nil {
		t.Fatal(err)
	}
	got, limits, err := Read(t.Context(), source{}, model.Message{ID: "m", SenderID: "carol", Content: "agreed", Submessages: inline, SubmessageCount: 2}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Submessages) != 2 || got.Submessages[0].SenderID != "alice" || got.Submessages[1].SenderID != "bob" || got.Submessages[1].Content != "later correction" {
		t.Fatalf("lost forwarded attribution: %+v", got)
	}
	if len(limits) == 0 || !got.SubmessagesTruncated {
		t.Fatal("missing inline block was treated as complete")
	}
	duplicate := source{pages: map[string]model.SubmessagePage{"": {Items: []model.Submessage{{ID: "one", Type: "text", Content: "first"}, {ID: "one", Type: "text", Content: "first"}}}}}
	got, limits, err = Read(t.Context(), duplicate, model.Message{ID: "m", SubmessageCount: 2}, false)
	if err != nil || len(limits) == 0 || len(got.Submessages) != 1 {
		t.Fatalf("duplicate blocks proved false completeness: %+v %v %v", got, limits, err)
	}
}

func TestProjectionFoldsQuotesAcrossLaterSegments(t *testing.T) {
	reader := source{pages: map[string]model.SubmessagePage{"": {Items: []model.Submessage{{ID: "later", Type: "text", Content: "> repeated quotation\n\nLater decision"}}}}}
	got, _, err := Read(t.Context(), reader, model.Message{ID: "m", Content: "> repeated quotation\n\nFirst decision", SubmessageCount: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "repeated quotation") != 1 || !strings.Contains(string(raw), "Later decision") {
		t.Fatalf("cross-segment projection: %s", raw)
	}
}

func TestEmptyInlineArrayStillLoadsDeclaredOnDemandBlocks(t *testing.T) {
	empty, err := sqltype.ParseJSON([]byte(`[]`))
	if err != nil {
		t.Fatal(err)
	}
	reader := source{pages: map[string]model.SubmessagePage{"": {Items: []model.Submessage{{ID: "late", Type: "text", Content: "Later important block"}}}}}
	got, limits, err := Read(t.Context(), reader, model.Message{ID: "m", Submessages: empty, SubmessageCount: 1}, false)
	if err != nil || len(limits) != 0 || len(got.Submessages) != 1 || got.Submessages[0].Content != "Later important block" {
		t.Fatalf("empty inline marker hid declared blocks: %+v %v %v", got, limits, err)
	}
}
