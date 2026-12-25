package channelclient

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSubsessionsNilVersusEmpty(t *testing.T) {
	t.Parallel()
	base := MessageResp{ID: "m", SessionID: "s", Type: "text"}
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "subsessions") {
		t.Fatalf("nil subsessions must be omitted: %s", raw)
	}
	base.Subsessions = []SubsessionSummary{}
	raw, err = json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"subsessions":[]`) {
		t.Fatalf("empty authoritative array was not preserved: %s", raw)
	}
}

// Fixed protocol samples keep runtime limits aligned with the independently checked specification.
func TestSubsessionProtocolLimits(t *testing.T) {
	t.Parallel()
	for _, count := range []int{1, 64, 65} {
		items := make([]SubsessionSummary, count)
		for i := range items {
			items[i].ID = fmt.Sprintf("thread-%d", i)
		}
		err := ValidateSubsessions(items, "")
		if count <= 64 && err != nil {
			t.Fatalf("%d summaries rejected: %v", count, err)
		}
		if count == 65 && !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("65 summaries: error=%v, want upstream error", err)
		}
	}
	for _, size := range []int{1, 256, 257} {
		err := ValidateSubsessions([]SubsessionSummary{{ID: "thread", Name: strings.Repeat("a", size)}}, "")
		if size <= 256 && err != nil {
			t.Fatalf("%d-byte name rejected: %v", size, err)
		}
		if size == 257 && !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("257-byte name: error=%v, want upstream error", err)
		}
	}
}

// TestWireDTOAliasAndCompatibility locks pkg/channel/model as the single wire DTO source of truth
// for aliased types and verifies JSON round-trip compatibility for server-specific wrapper types.
func TestWireDTOAliasAndCompatibility(t *testing.T) {
	t.Parallel()

	aliases := []struct {
		name      string
		clientTyp reflect.Type
		sdkTyp    reflect.Type
	}{
		{"ContactResp", reflect.TypeFor[ContactResp](), reflect.TypeFor[channelmodel.Contact]()},
		{"GroupResp", reflect.TypeFor[GroupResp](), reflect.TypeFor[channelmodel.Group]()},
		{"GroupMemberResp", reflect.TypeFor[GroupMemberResp](), reflect.TypeFor[channelmodel.GroupMember]()},
		{"InfoResp", reflect.TypeFor[InfoResp](), reflect.TypeFor[channelmodel.ChannelInfo]()},
		{"SessionResp", reflect.TypeFor[SessionResp](), reflect.TypeFor[channelmodel.Session]()},
		{"CancelSessionResp", reflect.TypeFor[CancelSessionResp](), reflect.TypeFor[channelmodel.SessionCanceled]()},
		{"PageQuery", reflect.TypeFor[PageQuery](), reflect.TypeFor[channelmodel.PageQuery]()},
		{"MessageRemoved", reflect.TypeFor[MessageRemoved](), reflect.TypeFor[channelmodel.MessageRemoved]()},
		{"MessageQuery", reflect.TypeFor[MessageQuery](), reflect.TypeFor[channelmodel.MessageQuery]()},
		{"MessageSearchQuery", reflect.TypeFor[MessageSearchQuery](), reflect.TypeFor[channelmodel.MessageSearchQuery]()},
		{"SendMedia", reflect.TypeFor[SendMedia](), reflect.TypeFor[channelmodel.SendMedia]()},
		{"MessageEstimateQuery", reflect.TypeFor[MessageEstimateQuery](), reflect.TypeFor[channelmodel.MessageEstimateQuery]()},
		{"MessageEstimateCounts", reflect.TypeFor[MessageEstimateCounts](), reflect.TypeFor[channelmodel.MessageEstimateCounts]()},
		{"MessageEstimateItem", reflect.TypeFor[MessageEstimateItem](), reflect.TypeFor[channelmodel.MessageEstimateItem]()},
		{"MessageEstimate", reflect.TypeFor[MessageEstimate](), reflect.TypeFor[channelmodel.MessageEstimate]()},
		{"SubsessionResp", reflect.TypeFor[SubsessionResp](), reflect.TypeFor[channelmodel.Subsession]()},
		{"SubsessionSummary", reflect.TypeFor[SubsessionSummary](), reflect.TypeFor[channelmodel.SubsessionSummary]()},
		{"SyncResult", reflect.TypeFor[SyncResult](), reflect.TypeFor[channelmodel.SyncTrailer]()},
		{"SyncDelta", reflect.TypeFor[SyncDelta](), reflect.TypeFor[channelmodel.SyncDelta]()},
		{"FileResolveReq", reflect.TypeFor[FileResolveReq](), reflect.TypeFor[channelmodel.FileResolveRequest]()},
		{"ToolSpec", reflect.TypeFor[ToolSpec](), reflect.TypeFor[channelmodel.ToolSpec]()},
		{"ResourceSpec", reflect.TypeFor[ResourceSpec](), reflect.TypeFor[channelmodel.ResourceSpec]()},
		{"ResourceListResult", reflect.TypeFor[ResourceListResult](), reflect.TypeFor[channelmodel.ResourceListResult]()},
		{"ResourceContent", reflect.TypeFor[ResourceContent](), reflect.TypeFor[channelmodel.ResourceContent]()},
		{"ResourceReadResult", reflect.TypeFor[ResourceReadResult](), reflect.TypeFor[channelmodel.ResourceReadResult]()},
	}
	for _, tc := range aliases {
		if tc.clientTyp != tc.sdkTyp {
			t.Fatalf("%s is not an alias of pkg/channel/model: got %v, want %v", tc.name, tc.clientTyp, tc.sdkTyp)
		}
	}

	at := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)

	pageQueryRaw, err := json.Marshal(PageQuery{})
	if err != nil || string(pageQueryRaw) != `{}` {
		t.Fatalf("empty PageQuery marshaled as %s (err=%v), want {}", pageQueryRaw, err)
	}
	deltaRaw, err := json.Marshal(SyncDelta{Seq: 3})
	if err != nil || string(deltaRaw) != `{"seq":3}` {
		t.Fatalf("SyncDelta zero FullSyncRequired marshaled as %s (err=%v)", deltaRaw, err)
	}
	infoRaw, err := json.Marshal(InfoResp{Payload: jsontext.Value(`{}`)})
	if err != nil || string(infoRaw) != `{"payload":{}}` {
		t.Fatalf("InfoResp explicit empty payload marshaled as %s (err=%v)", infoRaw, err)
	}

	sdkMsg := channelmodel.Message{
		ID:          "m1",
		SessionID:   "s1",
		SenderID:    "u1",
		Time:        at,
		Type:        channelmodel.MessageTypeText,
		Content:     "hello",
		Media:       []channelmodel.Media{{URL: "media://file_1", Type: channelmodel.MediaTypeImage, Width: 100, Height: 80}},
		Mentions:    []channelmodel.Mention{{ContactID: "u2", Name: "Bob", IsSelf: true}},
		Subsessions: []channelmodel.SubsessionSummary{{ID: "t1", Name: "Thread", ReplyCount: 1, CreatedAt: at}},
		Submessages: []channelmodel.Submessage{{ID: "b1", Position: 0, Type: "text", Content: "child"}},
		Payload:     jsontext.Value(`{"k":"v"}`),
	}
	rawMsg, err := json.Marshal(sdkMsg)
	if err != nil {
		t.Fatal(err)
	}
	var gotMsg MessageResp
	if err := json.Unmarshal(rawMsg, &gotMsg); err != nil {
		t.Fatal(err)
	}
	if gotMsg.ID != "m1" || len(gotMsg.Media) != 1 || gotMsg.Media[0].Width != 100 || len(gotMsg.Mentions) != 1 || !gotMsg.Mentions[0].IsSelf || len(gotMsg.Subsessions) != 1 || len(gotMsg.Submessages) != 1 || gotMsg.Submessages[0].Content != "child" {
		t.Fatalf("MessageResp wire decode mismatch: %+v", gotMsg)
	}

	total := int64(1)
	sdkSessionPage := channelmodel.SessionPage{
		Items:      []channelmodel.Session{{ID: "s1", Name: "Room", LastMessageTime: at}},
		Pagination: channelmodel.Pagination{HasMoreAfter: true, AfterCursor: "c1"},
		Total:      &total,
	}
	rawSessionPage, err := json.Marshal(sdkSessionPage)
	if err != nil {
		t.Fatal(err)
	}
	var gotSessionPage SessionPage
	if err := json.Unmarshal(rawSessionPage, &gotSessionPage); err != nil {
		t.Fatal(err)
	}
	if len(gotSessionPage.Items) != 1 || !gotSessionPage.Pagination.HasMoreAfter || gotSessionPage.Pagination.AfterCursor != "c1" || gotSessionPage.Total == nil || *gotSessionPage.Total != 1 {
		t.Fatalf("SessionPage wire decode mismatch: %+v", gotSessionPage)
	}

	sendReq := SendReq{
		SessionID: "s1",
		Contents: []SendContent{{
			Type:     base.MessageTypeText,
			Content:  "hi",
			Media:    []SendMedia{{URL: "https://example.com/a.png", Type: base.MediaTypeImage}},
			Mentions: []base.Mention{{ContactID: "u2", Name: "Bob"}},
		}},
	}
	rawSend, err := json.Marshal(sendReq)
	if err != nil {
		t.Fatal(err)
	}
	var sdkSend channelmodel.SendRequest
	if err := json.Unmarshal(rawSend, &sdkSend); err != nil {
		t.Fatal(err)
	}
	if sdkSend.SessionID != "s1" || len(sdkSend.Contents) != 1 || len(sdkSend.Contents[0].Media) != 1 || len(sdkSend.Contents[0].Mentions) != 1 {
		t.Fatalf("SendReq -> channelmodel.SendRequest wire mismatch: %+v", sdkSend)
	}

	sdkFileResp := channelmodel.FileResolveResponse{
		Items: []channelmodel.FileResolveItem{{Ref: "media://file_1", URL: "https://cdn.example.com/f", ExpiresAt: at}},
	}
	rawFileResp, err := json.Marshal(sdkFileResp)
	if err != nil {
		t.Fatal(err)
	}
	var gotFileResp FileResolveResp
	if err := json.Unmarshal(rawFileResp, &gotFileResp); err != nil {
		t.Fatal(err)
	}
	if len(gotFileResp.Items) != 1 || gotFileResp.Items[0].ExpiresAt != at.Format(time.RFC3339) || gotFileResp.Items[0].Probed {
		t.Fatalf("FileResolveResp wire decode mismatch: %+v", gotFileResp)
	}

	for name := range standardTools {
		gotSpec, gotOK := StandardTool(name)
		sdkSpec, sdkOK := channelmodel.StandardTool(name)
		if !gotOK || !sdkOK {
			t.Fatalf("StandardTool(%q) availability drift: internal=%v sdk=%v", name, gotOK, sdkOK)
		}
		if gotSpec.Name != sdkSpec.Name || gotSpec.Title != sdkSpec.Title || gotSpec.Description != sdkSpec.Description || gotSpec.TimeoutSeconds != sdkSpec.TimeoutSeconds || gotSpec.ReadOnly != sdkSpec.ReadOnly || gotSpec.Stream != sdkSpec.Stream {
			t.Fatalf("StandardTool(%q) metadata drift: internal=%+v sdk=%+v", name, gotSpec, sdkSpec)
		}
		for _, pair := range []struct {
			field string
			a, b  jsontext.Value
		}{
			{"InputSchema", gotSpec.InputSchema, sdkSpec.InputSchema},
			{"OutputSchema", gotSpec.OutputSchema, sdkSpec.OutputSchema},
		} {
			var decodedA, decodedB any
			if err := json.Unmarshal(pair.a, &decodedA); err != nil {
				t.Fatalf("StandardTool(%q) %s invalid internal JSON: %v", name, pair.field, err)
			}
			if err := json.Unmarshal(pair.b, &decodedB); err != nil {
				t.Fatalf("StandardTool(%q) %s invalid sdk JSON: %v", name, pair.field, err)
			}
			if !reflect.DeepEqual(decodedA, decodedB) {
				t.Fatalf("StandardTool(%q) %s drift: internal=%s sdk=%s", name, pair.field, pair.a, pair.b)
			}
		}
	}
}
