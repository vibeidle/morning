package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type w2cMessageSource struct {
	submessageSource
	pageMsgs      []model.Message
	singleMsg     model.Message
	contextRes    model.MessageContext
	submessagesBy map[string][]model.Submessage
	searchRes     model.MessageSearchResult
}

func (s *w2cMessageSource) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	items := s.pageMsgs
	if q.Limit > 0 && len(items) > q.Limit {
		if q.Before == "END" {
			items = items[len(items)-q.Limit:]
		} else {
			items = items[:q.Limit]
		}
	}
	return model.MessagePage{
		Items: items,
		Pagination: base.Pagination{
			HasMoreBefore: false,
			HasMoreAfter:  false,
		},
	}, nil
}

func (s *w2cMessageSource) GetMessage(_ context.Context, _ base.ChannelID, _ string, id string) (model.Message, error) {
	if s.singleMsg.ID == id {
		return s.singleMsg, nil
	}
	for _, m := range s.pageMsgs {
		if m.ID == id {
			return m, nil
		}
	}
	return model.Message{}, errors.ErrNotFound
}

func (s *w2cMessageSource) ListSubmessages(_ context.Context, _ base.ChannelID, q model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{Items: s.submessagesBy[q.MessageID]}, nil
}

func (s *w2cMessageSource) GetMessageContext(_ context.Context, _, _, _ string, _, _ int) (model.MessageContext, error) {
	return s.contextRes, nil
}

func (s *w2cMessageSource) SearchMessages(_ context.Context, _ model.MessageSearchQuery) (model.MessageSearchResult, error) {
	return s.searchRes, nil
}

func w2cMustJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	val, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseJSON(%q): %v", raw, err)
	}
	return val
}

func TestW2CMessageReadDefaultTranscriptSavingsAndSubmessages(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	bigTGBlob := strings.Repeat("raw_telegram_update_metadata_", 40)
	groupMsgs := make([]model.Message, 0, 20)
	for i := range 20 {
		replyTo := ""
		if i == 0 {
			replyTo = "m_old"
		}
		groupMsgs = append(groupMsgs, model.Message{
			ChannelID:   chID,
			SessionID:   "grp_tg",
			SessionName: "Engineering Group",
			ID:          fmt.Sprintf("m_%02d", i+1),
			SenderID:    fmt.Sprintf("u_%d", (i%3)+1),
			SenderName:  fmt.Sprintf("User%d", (i%3)+1),
			Time:        t0.Add(time.Duration(i) * time.Minute),
			Type:        base.MessageTypeText,
			Content:     fmt.Sprintf("Message %d: status update on rollout", i+1),
			ReplyTo:     replyTo,
			Payload: w2cMustJSON(t, fmt.Sprintf(
				`{"forward":{"title":"Release Channel"},"telegram":{"chat_id":-100123456,"blob":%q}}`,
				bigTGBlob,
			)),
		})
	}

	longArgs := `{"cmd":"` + strings.Repeat("a", 800) + `"}`
	longOut := "HEAD_MARKER\n" + strings.Repeat("log line output\n", 300) + "\nTAIL_MARKER: build failed"
	toolData, err := model.EncodeSubmessageData(model.SubmessageData{
		Name:      "bash",
		Arguments: jsontext.Value(longArgs),
		Output:    longOut,
		Error:     "exit status 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	agentMsg := model.Message{
		ChannelID:       chID,
		SessionID:       "agent_sess",
		SessionName:     "Coding Agent",
		ID:              "a_1",
		SenderID:        "assistant",
		SenderName:      "Claude",
		Time:            t0.Add(30 * time.Minute),
		Type:            base.MessageTypeText,
		Content:         "I investigated the test failure and found a missing import.",
		SubmessageCount: 2,
	}

	accounts := &testAccounts{user: auth.Principal{
		Subject:            "key",
		Kind:               auth.APIKey,
		APIKeyID:           "key",
		ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
	}}

	t.Run("paginated_list_default_transcript_vs_json", func(t *testing.T) {
		src := &w2cMessageSource{
			channel:  model.Channel{ID: chID, Name: "TG"},
			pageMsgs: groupMsgs,
		}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")
		ctx := WithAccess(t.Context(), Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "grp_tg"}},
		})

		trOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"grp_tg","limit":20}`))
		if err != nil {
			t.Fatalf("default message.read page failed: %v", err)
		}
		jsonOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"grp_tg","limit":20,"format":"json"}`))
		if err != nil {
			t.Fatalf("format=json message.read page failed: %v", err)
		}

		var env struct {
			Transcript string          `json:"transcript"`
			Count      int             `json:"count"`
			Pagination base.Pagination `json:"pagination"`
			Items      jsontext.Value  `json:"items"`
		}
		if err := json.Unmarshal([]byte(trOut), &env); err != nil {
			t.Fatalf("unmarshal transcript page: %v (%s)", err, trOut)
		}
		if env.Count != 20 || len(env.Items) != 0 {
			t.Fatalf("expected count=20 and no items in default transcript mode, got count=%d items=%s", env.Count, env.Items)
		}
		if !strings.Contains(env.Transcript, "<transcript v=2>") {
			t.Fatalf("expected <transcript v=2> header, got:\n%s", env.Transcript)
		}
		if !strings.Contains(env.Transcript, "↩m_old") {
			t.Fatalf("out-of-page ReplyTo m_old must render ↩m_old, got:\n%s", env.Transcript)
		}
		if strings.Contains(trOut, "raw_telegram_update_metadata_") || strings.Contains(trOut, `"telegram"`) {
			t.Fatalf("default transcript must not leak private payload.telegram: %s", trOut)
		}
		legacyItems := make([]messageOutput, 0, len(groupMsgs))
		for _, m := range groupMsgs {
			legacyItems = append(legacyItems, messageValue(m))
		}
		fullRaw, err := json.Marshal(messagePage{Items: legacyItems})
		if err != nil {
			t.Fatal(err)
		}
		if len(trOut) >= len(fullRaw)/4 {
			t.Fatalf("expected transcript (%d bytes) to be drastically smaller than legacy full JSON (%d bytes)", len(trOut), len(fullRaw))
		}
		if len(trOut) >= len(jsonOut) {
			t.Fatalf("expected transcript (%d bytes) smaller than sanitized json (%d bytes)", len(trOut), len(jsonOut))
		}
	})

	t.Run("recent_material_preserves_coding_agent_submessages_with_truncation", func(t *testing.T) {
		src := &w2cMessageSource{
			channel:  model.Channel{ID: chID, Name: "Agent"},
			pageMsgs: []model.Message{agentMsg},
			submessagesBy: map[string][]model.Submessage{
				"a_1": {
					{ID: "sub_1", Position: 0, Type: "reasoning", Content: "Inspecting failing unit test logs"},
					{ID: "sub_2", Position: 1, Type: "tool", Status: "failed", Data: toolData},
				},
			},
		}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")
		ctx := WithAccess(t.Context(), Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "agent_sess"}},
		})

		trOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"agent_sess","recent":5}`))
		if err != nil {
			t.Fatalf("recent message.read failed: %v", err)
		}
		var env struct {
			Status      string               `json:"status"`
			Transcript  string               `json:"transcript"`
			Count       int                  `json:"count"`
			Limitations []string             `json:"limitations"`
			Coverage    *model.RangeCoverage `json:"coverage"`
			Messages    jsontext.Value       `json:"messages"`
		}
		if err := json.Unmarshal([]byte(trOut), &env); err != nil {
			t.Fatalf("unmarshal material transcript: %v (%s)", err, trOut)
		}
		if env.Status != "read" || env.Count != 1 || len(env.Messages) != 0 {
			t.Fatalf("expected status=read count=1 no messages array, got %+v", env)
		}
		for _, want := range []string{
			"<transcript v=2>",
			"Inspecting failing unit test logs",
			"bash",
			"HEAD_MARKER",
			"TAIL_MARKER: build failed",
			"exit status 1",
			"[tool body folded]",
		} {
			if !strings.Contains(env.Transcript, want) {
				t.Fatalf("material transcript missing %q:\n%s", want, env.Transcript)
			}
		}
		if strings.Contains(env.Transcript, strings.Repeat("a", 600)) {
			t.Fatalf("submessage arguments exceeded 512 truncation:\n%s", env.Transcript)
		}
		if strings.Count(env.Transcript, "log line output") >= 250 {
			t.Fatalf("submessage output was not truncated to 3072 bytes (count=%d)", strings.Count(env.Transcript, "log line output"))
		}
	})
}

func TestW2CMessageSearchDefaultTranscriptMultiSessionMetadata(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	backupTime := t0.Add(-5 * time.Minute)
	src := &w2cMessageSource{
		channel: model.Channel{ID: chID, Name: "TG"},
		searchRes: model.MessageSearchResult{
			Groups: []model.MessageSearchGroup{{
				ChannelID:      chID,
				Mode:           model.MessageSearchModeBackup,
				MatchSemantics: model.MessageSearchMatchLiteralSubstring,
				BackupAsOf:     &backupTime,
				DegradedFrom:   model.MessageSearchModeLive,
				Items: []model.Message{
					{
						ChannelID: chID, SessionID: "sess_alpha", SessionName: "Alpha Room",
						ID: "m_a1", SenderID: "u1", SenderName: "Alice", Time: t0.Add(2 * time.Minute),
						Type: base.MessageTypeText, Content: "deployment milestone approved",
						Payload: w2cMustJSON(t, `{"link":{"title":"Deploy Doc"},"telegram":{"secret":"private_alpha"}}`),
					},
					{
						ChannelID: chID, SessionID: "sess_beta", SessionName: "Beta Room",
						ID: "m_b1", SenderID: "u2", SenderName: "Bob", Time: t0.Add(1 * time.Minute),
						Type: base.MessageTypeText, Content: "deployment rollback plan", ReplyTo: "m_prev_beta",
						Payload: w2cMustJSON(t, `{"telegram":{"secret":"private_beta"}}`),
					},
				},
				Pagination: model.MessageSearchPagination{
					AfterCursor: "cur_next_1",
					HasMore:     true,
				},
			}},
			Coverage: model.MessageSearchCoverage{
				LiveSearchedChannels:   []base.ChannelID{},
				BackupSearchedChannels: []base.ChannelID{chID},
				UnsearchedChannels: []model.UnsearchedChannel{{
					ChannelID: base.NewChannelID(),
					Reason:    "offline_without_backup",
				}},
			},
		},
	}

	accounts := &testAccounts{user: auth.Principal{
		Subject: "key",
		Kind:    auth.LocalAdmin,
		Admin:   true,
	}}
	op := entryByID(t, MessageEntries(accounts, src), "message.search")
	ctx := WithAccess(t.Context(), Access{Subject: "key", Management: true})

	out, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"keyword":"deployment"}`))
	if err != nil {
		t.Fatalf("message.search default failed: %v", err)
	}
	var env struct {
		Groups []struct {
			ChannelID      base.ChannelID                `json:"channelID"`
			Mode           string                        `json:"mode"`
			MatchSemantics string                        `json:"matchSemantics"`
			BackupAsOf     *time.Time                    `json:"backupAsOf"`
			DegradedFrom   string                        `json:"degradedFrom"`
			Transcript     string                        `json:"transcript"`
			Count          int                           `json:"count"`
			Items          jsontext.Value                `json:"items"`
			Pagination     messageSearchPaginationOutput `json:"pagination"`
		} `json:"groups"`
		Coverage messageSearchCoverageOutput `json:"coverage"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal search transcript: %v (%s)", err, out)
	}
	if len(env.Groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(env.Groups))
	}
	g := env.Groups[0]
	if g.ChannelID != chID || g.Mode != model.MessageSearchModeBackup || g.MatchSemantics != model.MessageSearchMatchLiteralSubstring {
		t.Fatalf("group metadata lost: %+v", g)
	}
	if g.BackupAsOf == nil || !g.BackupAsOf.Equal(backupTime) || g.DegradedFrom != model.MessageSearchModeLive {
		t.Fatalf("backupAsOf/degradedFrom lost: %+v", g)
	}
	if g.Count != 2 || len(g.Items) != 0 || !g.Pagination.HasMore || g.Pagination.AfterCursor != "cur_next_1" {
		t.Fatalf("group count/pagination/items mismatch: %+v", g)
	}
	if len(env.Coverage.BackupSearchedChannels) != 1 || len(env.Coverage.UnsearchedChannels) != 1 {
		t.Fatalf("coverage lost: %+v", env.Coverage)
	}

	alphaBase := uri.FormatMessageURI(string(chID), "sess_alpha", "")
	betaBase := uri.FormatMessageURI(string(chID), "sess_beta", "")
	for _, want := range []string{
		"<transcript v=2>",
		"sess_alpha", "Alpha Room", alphaBase, "m_a1",
		"sess_beta", "Beta Room", betaBase, "m_b1", "↩m_prev_beta",
	} {
		if !strings.Contains(g.Transcript, want) {
			t.Fatalf("multi-session search transcript missing %q:\n%s", want, g.Transcript)
		}
	}
	if strings.Contains(out, "private_alpha") || strings.Contains(out, "private_beta") {
		t.Fatalf("search transcript leaked private telegram payload: %s", out)
	}
}

func TestW2CSingleMessageAndExplicitJSONPayloadSanitization(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	richPayload := `{"quote":{"content":"quoted line"},"link":{"url":"https://example.com","title":"Example"},"location":{"name":"HQ"},"contact":{"name":"Alice"},"forward":{"title":"News"},"transcript":"voice text","turn":{"id":"t1"},"telegram":{"raw_id":9999,"secret":"strip_me"},"customPrivate":"drop_me"}`
	msg := model.Message{
		ChannelID:  chID,
		SessionID:  "room",
		ID:         "m_rich",
		SenderID:   "u1",
		SenderName: "Alice",
		Time:       t0,
		Type:       base.MessageTypeText,
		Content:    "hello rich payload",
		Payload:    w2cMustJSON(t, richPayload),
	}

	src := &w2cMessageSource{
		channel:    model.Channel{ID: chID, Name: "TG"},
		block:      model.Submessage{ID: "blk_1", Type: "text", Content: "block body", Status: "succeeded"},
		singleMsg:  msg,
		pageMsgs:   []model.Message{msg},
		contextRes: model.MessageContext{Target: msg, Items: []model.Message{msg}, BeforeCursor: "b1", AfterCursor: "a1"},
		searchRes: model.MessageSearchResult{
			Groups: []model.MessageSearchGroup{{
				ChannelID:      chID,
				Mode:           model.MessageSearchModeLive,
				MatchSemantics: model.MessageSearchMatchLiteralSubstring,
				Items:          []model.Message{msg},
			}},
			Coverage: model.MessageSearchCoverage{LiveSearchedChannels: []base.ChannelID{chID}},
		},
	}

	accounts := &testAccounts{user: auth.Principal{
		Subject: "key",
		Kind:    auth.LocalAdmin,
		Admin:   true,
	}}
	readOp := entryByID(t, MessageEntries(accounts, src), "message.read")
	searchOp := entryByID(t, MessageEntries(accounts, src), "message.search")
	ctx := WithAccess(t.Context(), Access{
		Subject:    "key",
		Management: true,
		Sessions:   []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
	})

	for _, tc := range []struct {
		name string
		op   agenttool.Entry
		in   string
	}{
		{"read_invalid_format", readOp, `{"channelID":"` + string(chID) + `","sessionID":"room","format":"xml"}`},
		{"search_invalid_format", searchOp, `{"keyword":"hello","format":"yaml"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.op.Execute(ctx, agenttool.ResolvedTool{}, []byte(tc.in))
			if !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) {
				t.Fatalf("expected correctable ArgumentFailure, got %v", err)
			}
		})
	}

	for _, fmtArg := range []string{"", `,"format":"transcript"`, `,"format":"json"`} {
		singleOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","messageID":"m_rich"`+fmtArg+`}`))
		if err != nil {
			t.Fatalf("single messageID (fmt=%s): %v", fmtArg, err)
		}
		var single map[string]jsontext.Value
		if err := json.Unmarshal([]byte(singleOut), &single); err != nil {
			t.Fatal(err)
		}
		if _, hasTranscript := single["transcript"]; hasTranscript {
			t.Fatalf("single messageID must return structured object, not transcript envelope: %s", singleOut)
		}
		if string(single["id"]) != `"m_rich"` || string(single["content"]) != `"hello rich payload"` {
			t.Fatalf("single messageID lost fields: %s", singleOut)
		}

		subOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","messageID":"m_rich","submessages":true`+fmtArg+`}`))
		if err != nil {
			t.Fatalf("submessages:true (fmt=%s): %v", fmtArg, err)
		}
		var sub map[string]jsontext.Value
		if err := json.Unmarshal([]byte(subOut), &sub); err != nil {
			t.Fatal(err)
		}
		if _, hasItems := sub["items"]; !hasItems {
			t.Fatalf("submessages:true must return structured items: %s", subOut)
		}
	}

	checkSanitizedPayload := func(t *testing.T, label string, rawPayload jsontext.Value) {
		t.Helper()
		var p map[string]jsontext.Value
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			t.Fatalf("%s: unmarshal payload %s: %v", label, rawPayload, err)
		}
		for _, wantKey := range []string{"quote", "link", "location", "contact", "forward", "transcript", "turn"} {
			if _, ok := p[wantKey]; !ok {
				t.Fatalf("%s: standard payload key %q missing: %s", label, wantKey, rawPayload)
			}
		}
		for _, forbidden := range []string{"telegram", "customPrivate"} {
			if _, ok := p[forbidden]; ok {
				t.Fatalf("%s: private payload key %q must be stripped: %s", label, forbidden, rawPayload)
			}
		}
	}

	t.Run("page_json", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var page messagePage
		if err := json.Unmarshal([]byte(out), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 {
			t.Fatalf("expected 1 item, got %d", len(page.Items))
		}
		checkSanitizedPayload(t, "page_json", page.Items[0].Payload)
	})

	t.Run("context_default_and_json", func(t *testing.T) {
		trOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","messageID":"m_rich","contextBefore":1,"contextAfter":1}`))
		if err != nil {
			t.Fatal(err)
		}
		var trEnv struct {
			TargetID     string         `json:"targetID"`
			Transcript   string         `json:"transcript"`
			Count        int            `json:"count"`
			BeforeCursor string         `json:"beforeCursor"`
			AfterCursor  string         `json:"afterCursor"`
			Items        jsontext.Value `json:"items"`
		}
		if err := json.Unmarshal([]byte(trOut), &trEnv); err != nil {
			t.Fatal(err)
		}
		if trEnv.TargetID != "m_rich" || trEnv.Count != 1 || trEnv.BeforeCursor != "b1" || trEnv.AfterCursor != "a1" || len(trEnv.Items) != 0 || !strings.Contains(trEnv.Transcript, "<transcript v=2>") {
			t.Fatalf("unexpected default context transcript envelope: %+v (%s)", trEnv, trOut)
		}

		jsonOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","messageID":"m_rich","contextBefore":1,"contextAfter":1,"format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var jEnv struct {
			Target messageOutput   `json:"target"`
			Items  []messageOutput `json:"items"`
		}
		if err := json.Unmarshal([]byte(jsonOut), &jEnv); err != nil {
			t.Fatal(err)
		}
		checkSanitizedPayload(t, "context_json_target", jEnv.Target.Payload)
		checkSanitizedPayload(t, "context_json_item", jEnv.Items[0].Payload)
	})

	t.Run("material_json", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","recent":5,"format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var mat struct {
			Status   string               `json:"status"`
			Messages []model.MessageInput `json:"messages"`
		}
		if err := json.Unmarshal([]byte(out), &mat); err != nil {
			t.Fatal(err)
		}
		if mat.Status != "read" || len(mat.Messages) != 1 {
			t.Fatalf("unexpected material json: %s", out)
		}
		if strings.Contains(out, "strip_me") || strings.Contains(out, "drop_me") {
			t.Fatalf("material json leaked private payload keys: %s", out)
		}
		var rawMsg struct {
			Messages []struct {
				Payload jsontext.Value `json:"payload"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(out), &rawMsg); err != nil {
			t.Fatal(err)
		}
		checkSanitizedPayload(t, "material_json", rawMsg.Messages[0].Payload)
	})

	t.Run("material_messageIDs_default_and_json", func(t *testing.T) {
		trOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","messageIDs":["m_rich"]}`))
		if err != nil {
			t.Fatal(err)
		}
		var trEnv struct {
			Status     string `json:"status"`
			Transcript string `json:"transcript"`
			Count      int    `json:"count"`
		}
		if err := json.Unmarshal([]byte(trOut), &trEnv); err != nil {
			t.Fatal(err)
		}
		if trEnv.Status != "read" || trEnv.Count != 1 || !strings.Contains(trEnv.Transcript, "<transcript v=2>") || !strings.Contains(trEnv.Transcript, "m_rich") {
			t.Fatalf("unexpected messageIDs default transcript: %+v (%s)", trEnv, trOut)
		}
		if strings.Contains(trOut, "strip_me") || strings.Contains(trOut, "drop_me") {
			t.Fatalf("messageIDs transcript leaked private payload: %s", trOut)
		}

		jsonOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room","messageIDs":["m_rich"],"format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var rawMsg struct {
			Status   string `json:"status"`
			Messages []struct {
				ID      string         `json:"id"`
				Payload jsontext.Value `json:"payload"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(jsonOut), &rawMsg); err != nil {
			t.Fatal(err)
		}
		if rawMsg.Status != "read" || len(rawMsg.Messages) != 1 || rawMsg.Messages[0].ID != "m_rich" {
			t.Fatalf("unexpected messageIDs json: %s", jsonOut)
		}
		checkSanitizedPayload(t, "messageIDs_json", rawMsg.Messages[0].Payload)
	})

	t.Run("search_json", func(t *testing.T) {
		out, err := searchOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"keyword":"hello","format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var sEnv messageSearchOutput
		if err := json.Unmarshal([]byte(out), &sEnv); err != nil {
			t.Fatal(err)
		}
		if len(sEnv.Groups) != 1 || len(sEnv.Groups[0].Items) != 1 {
			t.Fatalf("unexpected search json: %s", out)
		}
		if sEnv.Groups[0].Items[0].URI != uri.FormatMessageURI(string(chID), "room", "m_rich") {
			t.Fatalf("search json missing uri: %+v", sEnv.Groups[0].Items[0])
		}
		checkSanitizedPayload(t, "search_json", sEnv.Groups[0].Items[0].Payload)
	})
}

func TestW2CM1RecursiveSubmessagesPayloadSanitization(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)

	nestedSubmessages := w2cMustJSON(t, `[
		{
			"id": "sub_lvl1",
			"position": 0,
			"senderID": "u_fwd",
			"senderName": "Forwarder",
			"type": "forward",
			"content": "level 1 forward",
			"payload": {"telegram": {"raw": "inner_private"}},
			"submessages": [
				{
					"id": "sub_lvl2_a",
					"position": 0,
					"senderID": "u_leaf",
					"senderName": "LeafAuthor",
					"type": "text",
					"content": "level 2 leaf text",
					"payload": {"telegram": {"raw": "nested_private"}, "link": {"title": "allowed", "url": "https://example.com"}}
				},
				{
					"id": "sub_lvl2_b",
					"position": 1,
					"type": "text",
					"content": "second leaf keeps order"
				}
			]
		}
	]`)

	rootMsg := model.Message{
		ChannelID:       chID,
		SessionID:       "room_m1",
		ID:              "m_fwd_root",
		SenderID:        "u_root",
		SenderName:      "RootSender",
		Time:            t0,
		Type:            "forward",
		Content:         "forwarded bundle",
		SubmessageCount: 1,
		Submessages:     nestedSubmessages,
		Payload:         w2cMustJSON(t, `{"forward":{"title":"root_fwd"},"telegram":{"raw":"outer_private"}}`),
	}

	src := &w2cMessageSource{
		channel:    model.Channel{ID: chID, Name: "TG"},
		singleMsg:  rootMsg,
		pageMsgs:   []model.Message{rootMsg},
		contextRes: model.MessageContext{Target: rootMsg, Items: []model.Message{rootMsg}, BeforeCursor: "bc1", AfterCursor: "ac1"},
		submessagesBy: map[string][]model.Submessage{
			"m_fwd_root": {{
				ID:      "blk_raw",
				Type:    "text",
				Content: "raw block",
				Status:  "succeeded",
				Payload: w2cMustJSON(t, `{"telegram":{"raw":"submessage_list_kept"}}`),
			}},
		},
		searchRes: model.MessageSearchResult{
			Groups: []model.MessageSearchGroup{{
				ChannelID:      chID,
				Mode:           model.MessageSearchModeLive,
				MatchSemantics: model.MessageSearchMatchLiteralSubstring,
				Items:          []model.Message{rootMsg},
			}},
			Coverage: model.MessageSearchCoverage{LiveSearchedChannels: []base.ChannelID{chID}},
		},
	}

	accounts := &testAccounts{user: auth.Principal{
		Subject: "key",
		Kind:    auth.LocalAdmin,
		Admin:   true,
	}}
	readOp := entryByID(t, MessageEntries(accounts, src), "message.read")
	searchOp := entryByID(t, MessageEntries(accounts, src), "message.search")
	ctx := WithAccess(t.Context(), Access{
		Subject:    "key",
		Management: true,
		Sessions:   []model.SessionRef{{ChannelID: chID, SessionID: "room_m1"}},
	})

	assertRecursiveSanitized := func(t *testing.T, label, rawOut string, msg messageOutput) {
		t.Helper()
		for _, sentinel := range []string{"outer_private", "inner_private", "nested_private"} {
			if strings.Contains(rawOut, sentinel) {
				t.Fatalf("%s leaked private payload sentinel %q:\n%s", label, sentinel, rawOut)
			}
		}
		if !strings.Contains(string(msg.Payload), `"root_fwd"`) {
			t.Fatalf("%s lost root standard forward payload: %s", label, msg.Payload)
		}
		var tree []struct {
			ID          string         `json:"id"`
			Type        string         `json:"type"`
			SenderName  string         `json:"senderName"`
			Content     string         `json:"content"`
			Payload     jsontext.Value `json:"payload"`
			Submessages []struct {
				ID      string         `json:"id"`
				Type    string         `json:"type"`
				Content string         `json:"content"`
				Payload jsontext.Value `json:"payload"`
			} `json:"submessages"`
		}
		if err := json.Unmarshal(msg.Submessages, &tree); err != nil {
			t.Fatalf("%s unmarshal submessages (%s): %v", label, msg.Submessages, err)
		}
		if len(tree) != 1 || tree[0].ID != "sub_lvl1" || tree[0].SenderName != "Forwarder" || len(tree[0].Payload) != 0 {
			t.Fatalf("%s unexpected level-1 node: %+v (raw=%s)", label, tree, msg.Submessages)
		}
		if len(tree[0].Submessages) != 2 || tree[0].Submessages[0].ID != "sub_lvl2_a" || tree[0].Submessages[1].ID != "sub_lvl2_b" {
			t.Fatalf("%s lost level-2 order/nodes: %+v", label, tree[0].Submessages)
		}
		var leafPayload map[string]jsontext.Value
		if err := json.Unmarshal(tree[0].Submessages[0].Payload, &leafPayload); err != nil {
			t.Fatalf("%s unmarshal leaf payload (%s): %v", label, tree[0].Submessages[0].Payload, err)
		}
		if _, hasTG := leafPayload["telegram"]; hasTG {
			t.Fatalf("%s leaf still has telegram key: %s", label, tree[0].Submessages[0].Payload)
		}
		if !strings.Contains(string(leafPayload["link"]), `"allowed"`) {
			t.Fatalf("%s leaf lost standard link.title=allowed: %s", label, tree[0].Submessages[0].Payload)
		}
	}

	t.Run("page_json", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_m1","format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var page messagePage
		if err := json.Unmarshal([]byte(out), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 {
			t.Fatalf("expected 1 page item, got %d", len(page.Items))
		}
		assertRecursiveSanitized(t, "page_json", out, page.Items[0])
	})

	t.Run("context_json", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_m1","messageID":"m_fwd_root","contextBefore":1,"contextAfter":1,"format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Target messageOutput   `json:"target"`
			Items  []messageOutput `json:"items"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatal(err)
		}
		assertRecursiveSanitized(t, "context_json_target", out, env.Target)
		assertRecursiveSanitized(t, "context_json_item", out, env.Items[0])
	})

	t.Run("search_json", func(t *testing.T) {
		out, err := searchOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"keyword":"forwarded","format":"json"}`))
		if err != nil {
			t.Fatal(err)
		}
		var env messageSearchOutput
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatal(err)
		}
		if len(env.Groups) != 1 || len(env.Groups[0].Items) != 1 {
			t.Fatalf("unexpected search groups: %s", out)
		}
		assertRecursiveSanitized(t, "search_json", out, env.Groups[0].Items[0].messageOutput)
	})

	t.Run("single_and_submessages_true_unchanged", func(t *testing.T) {
		singleOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_m1","messageID":"m_fwd_root"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(singleOut, "outer_private") || !strings.Contains(singleOut, "inner_private") || !strings.Contains(singleOut, "nested_private") {
			t.Fatalf("single messageID must preserve original payload structure: %s", singleOut)
		}
		subOut, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_m1","messageID":"m_fwd_root","submessages":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(subOut, "submessage_list_kept") {
			t.Fatalf("submessages:true must preserve original block payload structure: %s", subOut)
		}
	})
}

func TestW2CCrossYearSameMonthDayPreservesYearInMessageSearchAndRead(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	msgs := []model.Message{
		{
			ChannelID: chID, SessionID: "room_annual", SessionName: "Annual Review",
			ID: "m_2026", SenderID: "u1", SenderName: "Alice",
			Time: time.Date(2026, 3, 15, 12, 0, 0, 0, time.Local),
			Type: base.MessageTypeText, Content: "annual milestone 2026",
		},
		{
			ChannelID: chID, SessionID: "room_annual", SessionName: "Annual Review",
			ID: "m_2025", SenderID: "u1", SenderName: "Alice",
			Time: time.Date(2025, 3, 15, 12, 0, 0, 0, time.Local),
			Type: base.MessageTypeText, Content: "annual milestone 2025",
		},
		{
			ChannelID: chID, SessionID: "room_annual", SessionName: "Annual Review",
			ID: "m_2023", SenderID: "u1", SenderName: "Alice",
			Time: time.Date(2023, 3, 15, 12, 0, 0, 0, time.Local),
			Type: base.MessageTypeText, Content: "annual milestone 2023",
		},
	}

	src := &w2cMessageSource{
		channel:    model.Channel{ID: chID, Name: "TG"},
		pageMsgs:   msgs,
		contextRes: model.MessageContext{Target: msgs[1], Items: msgs},
		searchRes: model.MessageSearchResult{
			Groups: []model.MessageSearchGroup{{
				ChannelID:      chID,
				Mode:           model.MessageSearchModeLive,
				MatchSemantics: model.MessageSearchMatchLiteralSubstring,
				Items:          msgs,
			}},
			Coverage: model.MessageSearchCoverage{LiveSearchedChannels: []base.ChannelID{chID}},
		},
	}

	accounts := &testAccounts{user: auth.Principal{
		Subject: "key",
		Kind:    auth.LocalAdmin,
		Admin:   true,
	}}
	entries := MessageEntries(accounts, src)
	readOp := entryByID(t, entries, "message.read")
	searchOp := entryByID(t, entries, "message.search")
	ctx := WithAccess(t.Context(), Access{
		Subject:    "key",
		Management: true,
		Sessions:   []model.SessionRef{{ChannelID: chID, SessionID: "room_annual"}},
	})

	assertYearDividers := func(t *testing.T, label, tr string) {
		t.Helper()
		if strings.Contains(tr, "-- 03-15 --") {
			t.Fatalf("%s merged cross-year messages into -- 03-15 --:\n%s", label, tr)
		}
		for _, want := range []string{
			"-- 2026-03-15 --\n",
			"-- 2025-03-15 --\n",
			"-- 2023-03-15 --\n",
			"annual milestone 2026",
			"annual milestone 2025",
			"annual milestone 2023",
		} {
			if !strings.Contains(tr, want) {
				t.Fatalf("%s missing %q:\n%s", label, want, tr)
			}
		}
		d2026 := strings.Index(tr, "-- 2026-03-15 --\n")
		m2026 := strings.Index(tr, "annual milestone 2026")
		d2025 := strings.Index(tr, "-- 2025-03-15 --\n")
		m2025 := strings.Index(tr, "annual milestone 2025")
		d2023 := strings.Index(tr, "-- 2023-03-15 --\n")
		m2023 := strings.Index(tr, "annual milestone 2023")
		if !(d2026 < m2026 && d2025 < m2025 && d2023 < m2023) {
			t.Fatalf("%s messages are not grouped under their respective year dividers:\n%s", label, tr)
		}
		if m2026 > d2025 && m2025 > d2026 {
			t.Fatalf("%s 2026 and 2025 sections overlapped:\n%s", label, tr)
		}
		if m2025 > d2023 && m2023 > d2025 {
			t.Fatalf("%s 2025 and 2023 sections overlapped:\n%s", label, tr)
		}
	}

	t.Run("message_search_default_transcript", func(t *testing.T) {
		out, err := searchOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"keyword":"annual milestone"}`))
		if err != nil {
			t.Fatalf("message.search failed: %v", err)
		}
		var env struct {
			Groups []struct {
				Transcript string `json:"transcript"`
			} `json:"groups"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("unmarshal message.search: %v (%s)", err, out)
		}
		if len(env.Groups) != 1 {
			t.Fatalf("expected 1 search group, got %d", len(env.Groups))
		}
		assertYearDividers(t, "message.search", env.Groups[0].Transcript)
	})

	t.Run("message_read_page_default_transcript", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_annual","limit":10}`))
		if err != nil {
			t.Fatalf("message.read page failed: %v", err)
		}
		var env struct {
			Transcript string `json:"transcript"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("unmarshal message.read page: %v (%s)", err, out)
		}
		assertYearDividers(t, "message.read page", env.Transcript)
	})

	t.Run("message_read_context_default_transcript", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_annual","messageID":"m_2025","contextBefore":1,"contextAfter":1}`))
		if err != nil {
			t.Fatalf("message.read context failed: %v", err)
		}
		var env struct {
			Transcript string `json:"transcript"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("unmarshal message.read context: %v (%s)", err, out)
		}
		assertYearDividers(t, "message.read context", env.Transcript)
	})

	t.Run("message_read_material_default_transcript", func(t *testing.T) {
		out, err := readOp.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(chID)+`","sessionID":"room_annual","recent":10}`))
		if err != nil {
			t.Fatalf("message.read material failed: %v", err)
		}
		var env struct {
			Transcript string `json:"transcript"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("unmarshal message.read material: %v (%s)", err, out)
		}
		assertYearDividers(t, "message.read material", env.Transcript)
	})
}
