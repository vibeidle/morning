package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
)

func TestResponsesPromptCacheKey(t *testing.T) {
	t.Parallel()

	t.Run("included_when_set", func(t *testing.T) {
		t.Parallel()
		m := testModel("https://api.openai.com/v1")
		raw, err := RequestBody(Request{
			Model:        m,
			Instructions: "Be concise.",
			Messages:     []Message{TextMessage(RoleUser, "hello")},
			CacheKey:     "automation:aut_123",
		})
		if err != nil {
			t.Fatalf("RequestBody: %v", err)
		}
		var body map[string]jsontext.Value
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got := string(body["prompt_cache_key"]); got != `"automation:aut_123"` {
			t.Fatalf("prompt_cache_key = %s, want %q", got, "automation:aut_123")
		}
	})

	t.Run("omitted_when_empty", func(t *testing.T) {
		t.Parallel()
		m := testModel("https://api.openai.com/v1")
		raw, err := RequestBody(Request{
			Model:        m,
			Instructions: "Be concise.",
			Messages:     []Message{TextMessage(RoleUser, "hello")},
		})
		if err != nil {
			t.Fatalf("RequestBody: %v", err)
		}
		var body map[string]jsontext.Value
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, exists := body["prompt_cache_key"]; exists {
			t.Fatalf("prompt_cache_key should be omitted when CacheKey is empty: %s", raw)
		}
	})

	t.Run("omitted_when_compat_disables_or_ark_preset", func(t *testing.T) {
		t.Parallel()
		mDisabled := testModel("https://example.test/v1")
		mDisabled.Compat.DisablePromptCacheKey = true
		rawDisabled, err := RequestBody(Request{
			Model:    mDisabled,
			Messages: []Message{TextMessage(RoleUser, "hello")},
			CacheKey: "chat:cht_1",
		})
		if err != nil {
			t.Fatalf("RequestBody disabled compat: %v", err)
		}
		var bodyDisabled map[string]jsontext.Value
		if err := json.Unmarshal(rawDisabled, &bodyDisabled); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, exists := bodyDisabled["prompt_cache_key"]; exists {
			t.Fatalf("prompt_cache_key should be omitted when DisablePromptCacheKey is true: %s", rawDisabled)
		}

		arkCfg := ModelsConfig{Providers: []ProviderConfig{
			testProvider("ark", "volcengine", "https://ark.cn-beijing.volces.com/api/v3", ModelConfig{ID: "doubao", Kind: KindLLM, ContextWindow: 128000}),
		}}
		arkResolved, err := arkCfg.Resolve("ark/doubao")
		if err != nil {
			t.Fatalf("resolve ark: %v", err)
		}
		rawArk, err := RequestBody(Request{
			Model:    arkResolved,
			Messages: []Message{TextMessage(RoleUser, "hello")},
			CacheKey: "chat:cht_1",
		})
		if err != nil {
			t.Fatalf("RequestBody ark: %v", err)
		}
		var bodyArk map[string]jsontext.Value
		if err := json.Unmarshal(rawArk, &bodyArk); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, exists := bodyArk["prompt_cache_key"]; exists {
			t.Fatalf("prompt_cache_key should be omitted for Volcengine Ark compat: %s", rawArk)
		}
	})
}

func countCacheControlBlocks(t *testing.T, v any) (total int, thinkingTagged bool) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["cache_control"]; ok {
			total++
			kind, _ := x["type"].(string)
			if kind == "thinking" || kind == "redacted_thinking" {
				thinkingTagged = true
			}
		}
		for _, child := range x {
			cTotal, cThink := countCacheControlBlocks(t, child)
			total += cTotal
			thinkingTagged = thinkingTagged || cThink
		}
	case []any:
		for _, item := range x {
			cTotal, cThink := countCacheControlBlocks(t, item)
			total += cTotal
			thinkingTagged = thinkingTagged || cThink
		}
	}
	return total, thinkingTagged
}

func TestAnthropicPromptCacheBreakpoints(t *testing.T) {
	t.Parallel()

	m := adapterModel(ProtocolAnthropic, "https://api.anthropic.com/v1")
	origin := OriginOf(m)
	tools := []Tool{
		{Name: "doc_read", Description: "Read doc", Parameters: jsontext.Value(`{"type":"object"}`)},
		{Name: "doc_write", Description: "Write doc", Parameters: jsontext.Value(`{"type":"object"}`)},
	}

	call1 := ToolCall{ID: "call_1", Name: "doc_read", Arguments: jsontext.Value(`{"path":"/a"}`)}
	call2 := ToolCall{ID: "call_2", Name: "doc_read", Arguments: jsontext.Value(`{"path":"/b"}`)}
	call3 := ToolCall{ID: "call_3", Name: "doc_write", Arguments: jsontext.Value(`{"path":"/c"}`)}

	history := []Message{
		TextMessage(RoleUser, "turn 1 prompt"),
		{
			Role:   RoleAssistant,
			Origin: &origin,
			Parts: []Part{
				{Type: PartReasoning, Text: "step 1 thought", Native: jsontext.Value(`{"type":"thinking","thinking":"step 1 thought","signature":"sig1"}`)},
				{Type: PartToolCall, ToolCall: &call1, Native: jsontext.Value(`{"type":"tool_use","id":"call_1","name":"doc_read","input":{"path":"/a"}}`)},
			},
		},
		ToolMessage(call1, "doc a content", nil),
		{
			Role:   RoleAssistant,
			Origin: &origin,
			Parts: []Part{
				{Type: PartReasoning, Native: jsontext.Value(`{"type":"redacted_thinking","data":"opaque"}`)},
				{Type: PartToolCall, ToolCall: &call2, Native: jsontext.Value(`{"type":"tool_use","id":"call_2","name":"doc_read","input":{"path":"/b"}}`)},
			},
		},
		ToolMessage(call2, "doc b content", nil),
		{
			Role:   RoleAssistant,
			Origin: &origin,
			Parts: []Part{
				{Type: PartReasoning, Text: "step 3 thought", Native: jsontext.Value(`{"type":"thinking","thinking":"step 3 thought","signature":"sig3"}`)},
				{Type: PartToolCall, ToolCall: &call3, Native: jsontext.Value(`{"type":"tool_use","id":"call_3","name":"doc_write","input":{"path":"/c"}}`)},
			},
		},
		ToolMessage(call3, "ok written", nil),
	}

	raw, err := RequestBody(Request{
		Model:        m,
		Instructions: "System policy instructions",
		Messages:     history,
		Tools:        tools,
		CacheKey:     "automation:aut_1",
	})
	if err != nil {
		t.Fatalf("RequestBody: %v", err)
	}

	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	systemBlocks, ok := body["system"].([]any)
	if !ok || len(systemBlocks) != 1 {
		t.Fatalf("expected system block array of length 1, got %T %v", body["system"], body["system"])
	}
	sys0, _ := systemBlocks[0].(map[string]any)
	if sys0["type"] != "text" || sys0["text"] != "System policy instructions" {
		t.Fatalf("unexpected system block: %v", sys0)
	}
	if cc, _ := sys0["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("system block missing ephemeral cache_control: %v", sys0)
	}

	wireTools, ok := body["tools"].([]any)
	if !ok || len(wireTools) != 2 {
		t.Fatalf("expected 2 tools, got %v", body["tools"])
	}
	if _, has := wireTools[0].(map[string]any)["cache_control"]; has {
		t.Fatalf("non-last tool should not have cache_control: %v", wireTools[0])
	}
	lastTool, _ := wireTools[1].(map[string]any)
	if cc, _ := lastTool["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("last tool missing ephemeral cache_control: %v", lastTool)
	}

	wireMsgs, ok := body["messages"].([]any)
	if !ok || len(wireMsgs) != 7 {
		t.Fatalf("expected 7 alternating turns, got %d", len(wireMsgs))
	}
	hasBreakpoint := func(turnIdx int) bool {
		turn, _ := wireMsgs[turnIdx].(map[string]any)
		blocks, _ := turn["content"].([]any)
		for _, blk := range blocks {
			if mBlk, ok := blk.(map[string]any); ok {
				if cc, _ := mBlk["cache_control"].(map[string]any); cc["type"] == "ephemeral" {
					return true
				}
			}
		}
		return false
	}
	if !hasBreakpoint(6) {
		t.Fatalf("latest user/tool-result turn (index 6) missing cache_control: %v", wireMsgs[6])
	}
	if !hasBreakpoint(4) {
		t.Fatalf("prior user/tool-result turn (index 4) missing cache_control: %v", wireMsgs[4])
	}
	if hasBreakpoint(2) || hasBreakpoint(0) {
		t.Fatalf("older turns should not receive extra breakpoints beyond budget: turn0=%v turn2=%v", hasBreakpoint(0), hasBreakpoint(2))
	}

	total, thinkingTagged := countCacheControlBlocks(t, body)
	if total != 4 {
		t.Fatalf("total cache_control breakpoints = %d, want 4", total)
	}
	if thinkingTagged {
		t.Fatalf("cache_control must never be placed on thinking or redacted_thinking blocks: %s", raw)
	}
}

func countAnthropicWireCacheBreakpoints(t *testing.T, body map[string]any) (total int, thinkingTagged bool) {
	t.Helper()
	checkBlock := func(blk any) {
		m, ok := blk.(map[string]any)
		if !ok {
			return
		}
		if _, has := m["cache_control"]; has {
			total++
			kind, _ := m["type"].(string)
			if kind == "thinking" || kind == "redacted_thinking" {
				thinkingTagged = true
			}
		}
		if kind, _ := m["type"].(string); kind == "tool_result" {
			if sub, ok := m["content"].([]any); ok {
				for _, child := range sub {
					if cm, ok := child.(map[string]any); ok {
						if _, has := cm["cache_control"]; has {
							total++
						}
					}
				}
			}
		}
	}
	if sys, ok := body["system"].([]any); ok {
		for _, blk := range sys {
			checkBlock(blk)
		}
	}
	if tools, ok := body["tools"].([]any); ok {
		for _, tool := range tools {
			if tm, ok := tool.(map[string]any); ok {
				if _, has := tm["cache_control"]; has {
					total++
				}
			}
		}
	}
	if msgs, ok := body["messages"].([]any); ok {
		for _, msg := range msgs {
			mm, ok := msg.(map[string]any)
			if !ok {
				continue
			}
			if blocks, ok := mm["content"].([]any); ok {
				for _, blk := range blocks {
					checkBlock(blk)
				}
			}
		}
	}
	return total, thinkingTagged
}

func TestAnthropicPromptCacheNeverExceedsFourWithReplayedNativeCacheControl(t *testing.T) {
	t.Parallel()

	m := adapterModel(ProtocolAnthropic, "https://api.anthropic.com/v1")
	origin := OriginOf(m)

	upstreamRaw := jsontext.Value(`{
		"id": "msg_upstream_1",
		"model": "claude-sonnet",
		"stop_reason": "tool_use",
		"content": [
			{"type": "thinking", "thinking": "signed reasoning", "signature": "sig_keep_exact"},
			{"type": "text", "text": "Checking settings.", "cache_control": {"type": "ephemeral"}},
			{"type": "tool_use", "id": "call_cfg", "name": "update_config", "input": {"cache_control": "public, max-age=60"}, "cache_control": {"type": "ephemeral"}}
		],
		"usage": {"input_tokens": 100, "output_tokens": 20}
	}`)
	decoded, err := (anthropicProtocol{}).decode(upstreamRaw)
	if err != nil {
		t.Fatalf("decode synthetic upstream response: %v", err)
	}
	assistantMsg := decoded.Message
	assistantMsg.Origin = &origin
	if len(assistantMsg.Parts) != 3 {
		t.Fatalf("expected 3 decoded assistant parts, got %d", len(assistantMsg.Parts))
	}

	origNatives := make([]string, len(assistantMsg.Parts))
	for i, p := range assistantMsg.Parts {
		origNatives[i] = string(p.Native)
	}

	tools := []Tool{
		{
			Name:        "update_config",
			Description: "Update HTTP cache_control header setting",
			Parameters:  jsontext.Value(`{"type":"object","properties":{"cache_control":{"type":"string"}}}`),
		},
	}

	raw, err := RequestBody(Request{
		Model:        m,
		Instructions: "System instructions",
		Tools:        tools,
		Messages: []Message{
			TextMessage(RoleUser, "Set cache_control header"),
			assistantMsg,
			ToolMessage(decoded.ToolCalls[0], "updated", nil),
			TextMessage(RoleUser, "Confirm result"),
		},
	})
	if err != nil {
		t.Fatalf("RequestBody: %v", err)
	}

	for i, p := range assistantMsg.Parts {
		if string(p.Native) != origNatives[i] {
			t.Fatalf("caller Part[%d].Native mutated: got %s, want %s", i, p.Native, origNatives[i])
		}
	}

	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	total, thinkingTagged := countAnthropicWireCacheBreakpoints(t, body)
	if total > 4 {
		t.Fatalf("wire cache_control breakpoints = %d, exceeds Anthropic limit 4: %s", total, raw)
	}
	if total != 4 {
		t.Fatalf("wire cache_control breakpoints = %d, want 4: %s", total, raw)
	}
	if thinkingTagged {
		t.Fatalf("thinking block must not be tagged with cache_control: %s", raw)
	}

	wireMsgs := body["messages"].([]any)
	wireAssistant := wireMsgs[1].(map[string]any)["content"].([]any)
	thinkBlk := wireAssistant[0].(map[string]any)
	if thinkBlk["type"] != "thinking" || thinkBlk["signature"] != "sig_keep_exact" {
		t.Fatalf("signed thinking block altered: %v", thinkBlk)
	}
	textBlk := wireAssistant[1].(map[string]any)
	if _, hasCC := textBlk["cache_control"]; hasCC {
		t.Fatalf("stale top-level cache_control should be stripped from replayed text block: %v", textBlk)
	}
	toolBlk := wireAssistant[2].(map[string]any)
	if _, hasCC := toolBlk["cache_control"]; hasCC {
		t.Fatalf("stale top-level cache_control should be stripped from replayed tool_use block: %v", toolBlk)
	}
	toolInput := toolBlk["input"].(map[string]any)
	if toolInput["cache_control"] != "public, max-age=60" {
		t.Fatalf("business tool input field cache_control was lost or altered: %v", toolInput)
	}

	textOnlyResp, err := (anthropicProtocol{}).decode(jsontext.Value(`{
		"id": "msg_upstream_2",
		"model": "claude-sonnet",
		"stop_reason": "end_turn",
		"content": [
			{"type": "text", "text": "Plain reply.", "cache_control": {"type": "ephemeral"}}
		],
		"usage": {"input_tokens": 50, "output_tokens": 10}
	}`))
	if err != nil {
		t.Fatalf("decode text-only upstream response: %v", err)
	}
	textOnlyMsg := textOnlyResp.Message
	textOnlyMsg.Origin = &origin
	origTextNative := string(textOnlyMsg.Parts[0].Native)
	raw2, err := RequestBody(Request{
		Model:        m,
		Instructions: "System instructions",
		Tools:        tools,
		Messages: []Message{
			TextMessage(RoleUser, "turn 1"),
			textOnlyMsg,
			TextMessage(RoleUser, "turn 2"),
		},
	})
	if err != nil {
		t.Fatalf("RequestBody user->assistant->user: %v", err)
	}
	if string(textOnlyMsg.Parts[0].Native) != origTextNative {
		t.Fatalf("caller Native mutated on plain text replay")
	}
	var body2 map[string]any
	if err := json.Unmarshal(raw2, &body2); err != nil {
		t.Fatalf("unmarshal body2: %v", err)
	}
	if total2, think2 := countAnthropicWireCacheBreakpoints(t, body2); total2 > 4 || think2 {
		t.Fatalf("user->assistant->user breakpoints=%d thinkingTagged=%v (limit 4): %s", total2, think2, raw2)
	}

	opaqueNative := jsontext.Value(`{"type":"redacted_thinking","data":"opaque_sig","cache_control":{"type":"ephemeral"}}`)
	opaqueMsg := Message{
		Role:   RoleAssistant,
		Origin: &origin,
		Parts:  []Part{{Type: PartReasoning, Native: opaqueNative}},
	}
	raw3, err := RequestBody(Request{
		Model:        m,
		Instructions: "System instructions",
		Tools:        tools,
		Messages: []Message{
			TextMessage(RoleUser, "turn 1"),
			opaqueMsg,
			TextMessage(RoleUser, "turn 2"),
		},
	})
	if err != nil {
		t.Fatalf("RequestBody opaque thinking: %v", err)
	}
	var body3 map[string]any
	if err := json.Unmarshal(raw3, &body3); err != nil {
		t.Fatalf("unmarshal body3: %v", err)
	}
	if total3, _ := countAnthropicWireCacheBreakpoints(t, body3); total3 > 4 {
		t.Fatalf("opaque thinking with upstream cache_control exceeded 4 breakpoints (%d): %s", total3, raw3)
	}
	wireOpaque := body3["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if wireOpaque["type"] != "redacted_thinking" || wireOpaque["data"] != "opaque_sig" {
		t.Fatalf("opaque redacted_thinking block altered: %v", wireOpaque)
	}
}

func TestAnthropicPromptCacheSkipsEmptyAndNeverExceedsFour(t *testing.T) {
	t.Parallel()

	m := adapterModel(ProtocolAnthropic, "https://api.anthropic.com/v1")
	raw, err := RequestBody(Request{
		Model:        m,
		Instructions: "   ",
		Messages: []Message{
			TextMessage(RoleUser, "first"),
			TextMessage(RoleAssistant, "reply 1"),
			TextMessage(RoleUser, "second"),
			TextMessage(RoleAssistant, "reply 2"),
			TextMessage(RoleUser, "   "),
		},
	})
	if err != nil {
		t.Fatalf("RequestBody: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	total, thinkingTagged := countCacheControlBlocks(t, body)
	if total > 4 {
		t.Fatalf("total breakpoints = %d, exceeds 4", total)
	}
	if total != 2 {
		t.Fatalf("expected 2 breakpoints on non-empty user turns (first & second), got %d: %s", total, raw)
	}
	if thinkingTagged {
		t.Fatalf("unexpected thinking block tagged: %s", raw)
	}
}
