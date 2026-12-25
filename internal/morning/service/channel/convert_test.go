package channel

import (
	"fmt"
	"strings"
	"testing"
	"time"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSourceConversionPersistenceDomain(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	for _, session := range []channelclient.SessionResp{{ID: "s", Name: "bad\x00name"}, {ID: "s", AvatarURL: "https://example.test/bad\x00.png"}, {ID: "s", Content: "bad\x00content"}} {
		if _, err := SessionValue(session, id); err == nil {
			t.Errorf("accepted incompatible session text: %#v", session)
		}
	}
	for _, message := range []channelclient.MessageResp{
		{SessionID: "s", Type: "text"},
		{ID: "m", Type: "text"},
		{ID: "m", SessionID: "s", Type: "unknown"},
		{ID: "m", SessionID: "s", Type: "text", Time: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "m", SessionID: "s", Type: "text", SessionName: "bad\x00name"},
		{ID: "m", SessionID: "s", Type: "text", SenderName: "bad\x00name"},
		{ID: "m", SessionID: "s", Type: "text", Content: "bad\x00content"},
		{ID: "m", SessionID: "s", Type: "image", Media: []base.Media{{Type: "image", URL: "invalid"}}},
		{ID: "m", SessionID: "s", Type: "text", Mentions: []base.Mention{{}}},
		{ID: "m", SessionID: "s", Type: "text", Mentions: []base.Mention{{Name: "bad\x00name"}}},
	} {
		if _, err := MessageValue(message, id, ""); err == nil {
			t.Errorf("accepted incompatible message text: %#v", message)
		}
	}
	instant := time.Date(2026, 1, 1, 1, 1, 1, 123456789, time.FixedZone("source", 3600))
	session, err := SessionValue(channelclient.SessionResp{ID: "s", AvatarURL: "media://file_01960000-0000-7000-8000-000000000001", LastMessageTime: instant}, id)
	want := time.Date(2026, 1, 1, 0, 1, 1, 123456000, time.UTC)
	if err != nil || session.LastMessageTime != want || session.AvatarURL != "media://file_01960000-0000-7000-8000-000000000001" {
		t.Fatal("session time/avatarURL must use the storage value domain", session.LastMessageTime, session.AvatarURL, err)
	}
}

func TestSourceMessageMediaReference(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	file := base.NewFileID()
	ref := "media://" + string(file) + "/clip.mp4"
	media := []base.Media{{Type: "video", URL: ref, Thumbnail: "media://invalid"}}
	message, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "video", Media: media}, id, "")
	if err != nil {
		t.Fatal("invalid thumbnail must not reject the message:", err)
	}
	got, err := message.Media.Decode[[]base.Media]()
	if err != nil || len(got) != 1 || got[0].URL != ref || got[0].Thumbnail != "" {
		t.Fatalf("stored media = %#v, %v; want reference kept and thumbnail dropped", got, err)
	}
	if media[0].Thumbnail == "" {
		t.Fatal("conversion must not modify the caller's media")
	}

	_, err = MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "image", Media: []base.Media{{Type: "image", URL: "media://channel/legacy"}}}, id, "")
	detail := errors.Describe(err).Detail
	if !errors.Is(err, errors.ErrUpstream) || !strings.Contains(detail, "media") || strings.Contains(detail, "legacy") {
		t.Fatalf("legacy reference error = %v, detail %q", err, detail)
	}
	if detail := errors.Describe(sourceError(err)).Detail; !strings.Contains(detail, "media") {
		t.Fatalf("sourceError must keep the field detail, got %q", detail)
	}
}

func TestSourcePayloadValidation(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	for _, raw := range []string{`[]`, `null`, `{"a":1,"a":2}`, `{"a":`, `{"a":"\u0000"}`, `{"a":"\ud800"}`, `{"a":1e131072}`} {
		t.Run(raw, func(t *testing.T) {
			if _, err := ContactValue(channelclient.ContactResp{ID: "c", Payload: []byte(raw)}, id); err == nil {
				t.Fatal("contact accepted invalid source payload")
			}
			if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", Payload: []byte(raw)}, id, ""); err == nil {
				t.Fatal("message accepted invalid source payload")
			}
		})
	}
}

func TestMessagePayloadByteLimit(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	for _, tc := range []struct {
		name    string
		size    int
		wantErr bool
	}{
		{"at limit", 512 << 10, false},
		{"over limit", 512<<10 + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"x":"` + strings.Repeat("x", tc.size-8) + `"}`)
			if len(raw) != tc.size {
				t.Fatalf("payload length = %d, want %d", len(raw), tc.size)
			}
			message, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", Payload: raw}, id, "")
			if tc.wantErr {
				if !errors.Is(err, errors.ErrUpstream) {
					t.Fatalf("payload over the limit returned %v, want ErrUpstream", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(message.Payload.Bytes()) != string(raw) {
				t.Fatalf("payload = %q, want %q", message.Payload.Bytes(), raw)
			}
		})
	}
}

func TestMessageProtocolFieldConversion(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	instant := time.Date(2026, 10, 17, 0, 17, 45, 0, time.FixedZone("source", 8*3600))
	message, err := MessageValue(channelclient.MessageResp{
		ID: "m", SessionID: "s", Type: "forward", Content: "[合并转发|记录]",
		ReplyTo: "m0", Status: model.MessageStatusSucceeded, SubsessionID: "parent",
		Subsessions:     []channelclient.SubsessionSummary{{ID: "t1", Name: "thread", ReplyCount: 2, LastReplyTime: instant, CreatedAt: instant}},
		SubmessageCount: 1,
		Submessages:     []channelclient.SubmessageResp{{SenderName: "甲", Time: instant, Type: "text", Content: "hi"}},
	}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if message.ReplyTo != "m0" || message.Status != model.MessageStatusSucceeded || message.SubsessionID != "parent" || message.SubmessageCount != 1 {
		t.Fatalf("protocol fields = %+v", message)
	}
	summaries, err := message.DecodeSubsessions()
	if err != nil || len(summaries) != 1 || summaries[0].ID != "t1" || summaries[0].ReplyCount != 2 || !summaries[0].LastReplyTime.Equal(instant) || !summaries[0].CreatedAt.Equal(instant) {
		t.Fatalf("subsessions = %+v %v", summaries, err)
	}
	nodes, err := message.Submessages.Decode[[]channelclient.SubmessageResp]()
	if err != nil || len(nodes) != 1 || nodes[0].Content != "hi" || !nodes[0].Time.Equal(instant) {
		t.Fatalf("submessages = %+v %v", nodes, err)
	}
	for _, invalid := range []channelclient.MessageResp{
		{ID: "m", SessionID: "s", Type: "text", Status: "bogus"},
		{ID: "m", SessionID: "s", Type: "text", ReplyTo: "bad\x00id"},
		{ID: "m", SessionID: "s", Type: "text", SubsessionID: strings.Repeat("a", 513)},
		{ID: "m", SessionID: "s", Type: "text", SubmessageCount: -1},
		{ID: "m", SessionID: "s", Type: "text", Subsessions: []channelclient.SubsessionSummary{{}}},
		{ID: "m", SessionID: "s", Type: "text", SubsessionID: "t1", Subsessions: []channelclient.SubsessionSummary{{ID: "t1"}}},
		{ID: "m", SessionID: "s", Type: "text", Submessages: []channelclient.SubmessageResp{{Type: "text", Content: "hi", Status: "bogus"}}},
		{ID: "m", SessionID: "s", Type: "text", Submessages: []channelclient.SubmessageResp{{Type: "text", Content: "hi", Submessages: []channelclient.SubmessageResp{{Type: "text", Content: "x"}}}}},
	} {
		if _, err := MessageValue(invalid, id, ""); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("accepted invalid protocol fields: %+v %v", invalid, err)
		}
	}
}

func TestInlineSubmessageLimits(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	nest := func(levels int) []channelclient.SubmessageResp {
		nodes := []channelclient.SubmessageResp{{Type: "text", Content: "leaf"}}
		for range levels - 1 {
			nodes = []channelclient.SubmessageResp{{Type: "forward", Submessages: nodes}}
		}
		return nodes
	}
	valid := channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Submessages: nest(7), SubmessageCount: 1}
	if _, err := MessageValue(valid, id, ""); err != nil {
		t.Fatal("7 nested levels must be accepted:", err)
	}
	tooDeep := channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Submessages: nest(8), SubmessageCount: 1}
	if _, err := MessageValue(tooDeep, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("8 nested levels must be rejected:", err)
	}
	tooMany := make([]channelclient.SubmessageResp, 1001)
	for i := range tooMany {
		tooMany[i] = channelclient.SubmessageResp{Type: "text", Content: "x"}
	}
	if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Submessages: tooMany}, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("1001 nodes must be rejected:", err)
	}
	large := make([]channelclient.SubmessageResp, 5)
	for i := range large {
		large[i] = channelclient.SubmessageResp{Type: "text", Content: strings.Repeat("x", 250<<10)}
	}
	if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Submessages: large}, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("inline message over 1 MiB must be rejected:", err)
	}
	indexed := "media://" + string(base.NewFileID())
	orphan := "media://" + string(base.NewFileID())
	missing := channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Media: []base.Media{{URL: indexed, Type: "image"}}, Submessages: []channelclient.SubmessageResp{{Type: "image", Media: []base.Media{{URL: orphan, Type: "image"}}}}}
	if _, err := MessageValue(missing, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("submessage media missing from the top-level index must be rejected:", err)
	}
	if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Media: []base.Media{{URL: indexed, Type: "image"}}, Submessages: []channelclient.SubmessageResp{{Type: "image", Media: []base.Media{{URL: indexed, Type: "image"}}}}}, id, ""); err != nil {
		t.Fatal("indexed submessage media must be accepted:", err)
	}
	full := make([]base.Media, 100)
	for i := range full {
		full[i] = base.Media{URL: "media://" + string(base.NewFileID()), Type: "image"}
	}
	nodes := make([]channelclient.SubmessageResp, 101)
	for i := range nodes {
		url := "media://" + string(base.NewFileID())
		if i < len(full) {
			url = full[i].URL
		}
		nodes[i] = channelclient.SubmessageResp{Type: "image", Media: []base.Media{{URL: url, Type: "image"}}}
	}
	if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Media: full, SubmessageCount: len(nodes), Submessages: nodes}, id, ""); err != nil {
		t.Fatal("101 nodes with a full media union must be accepted:", err)
	}
	half := full[:50]
	if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "forward", Media: half, SubmessageCount: 1, Submessages: []channelclient.SubmessageResp{{Type: "image", Media: []base.Media{{URL: orphan, Type: "image"}}}}}, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("missing media must still be rejected below the 100-item union limit:", err)
	}
}

func TestMessageValueSubsessionArray(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	at := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	message, err := MessageValue(channelclient.MessageResp{
		ID: "m", SessionID: "s", Type: "text", SubsessionID: "parent",
		Subsessions: []channelclient.SubsessionSummary{
			{ID: "b", CreatedAt: at.Add(2 * time.Second)},
			{ID: "c", CreatedAt: at.Add(time.Second)},
			{ID: "a", CreatedAt: at.Add(time.Second)},
			{ID: "z"},
		},
	}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := message.DecodeSubsessions()
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, summary := range summaries {
		order = append(order, summary.ID)
	}
	if strings.Join(order, ",") != "a,c,b,z" {
		t.Fatalf("order = %v", order)
	}

	for _, invalid := range []channelclient.MessageResp{
		{ID: "m", SessionID: "s", Type: "text", Subsessions: []channelclient.SubsessionSummary{{ID: "a"}, {ID: "a"}}},
		{ID: "m", SessionID: "s", Type: "text", Subsessions: []channelclient.SubsessionSummary{{ID: "a", Name: strings.Repeat("a", 257)}}},
		{ID: "m", SessionID: "s", Type: "text", SubsessionID: "a", Subsessions: []channelclient.SubsessionSummary{{ID: "a"}}},
	} {
		_, err := MessageValue(invalid, id, "")
		if !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("accepted invalid subsessions: %+v %v", invalid, err)
		}
		if data := SourceData(err); data["reason"] != "invalid_subsession_graph" {
			t.Fatalf("reason = %v", data)
		}
	}

	tooMany := make([]channelclient.SubsessionSummary, 65)
	for index := range tooMany {
		tooMany[index] = channelclient.SubsessionSummary{ID: fmt.Sprintf("t%02d", index)}
	}
	if _, err := MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", Subsessions: tooMany}, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("65 summaries must be a source violation")
	}
}

// TestConvertMessageUsesTrustedEnvelopeAndValidation verifies this contract: ConvertMessage is the domain entry point for consumers: it preserves trusted Channel ownership and uses the same field validation.
func TestConvertMessageUsesTrustedEnvelopeAndValidation(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	at := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	var service Service
	message, err := service.ConvertMessage(channelclient.MessageResp{ID: "m", SessionID: "s", SenderID: "alice", SenderName: "Alice", Type: "text", Content: "hello", Time: at, Mentions: []base.Mention{{ContactID: "self-account"}}}, id, "self-account")
	if err != nil {
		t.Fatal(err)
	}
	if message.ChannelID != id || message.SessionID != "s" || message.SenderID != "alice" || !message.Time.Equal(at) || !message.IsMentionSelf || message.IsSelf {
		t.Fatalf("converted message lost the trusted envelope: %+v", message)
	}
	if _, err := service.ConvertMessage(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", Content: "hello"}, "", ""); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("invalid channel identity error = %v, want invalid argument", err)
	}
	if _, err := service.ConvertMessage(channelclient.MessageResp{ID: "", SessionID: "s", Type: "text", Content: "hello"}, id, ""); !errors.Is(err, errors.ErrUpstream) {
		t.Fatalf("invalid message identity error = %v, want upstream validation error", err)
	}
}

func TestSessionIndexingStateConversion(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	for _, state := range []string{"", "indexing", "indexed"} {
		value, err := SessionValue(channelclient.SessionResp{ID: "s", IndexingState: state}, id)
		if err != nil || value.IndexingState != state {
			t.Fatalf("indexing state %q: %+v %v", state, value, err)
		}
	}
	if _, err := SessionValue(channelclient.SessionResp{ID: "s", IndexingState: "complete"}, id); err == nil {
		t.Fatal("accepted an unknown indexing state")
	}
}
