package llm

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestCustomToolWireFormats(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{ProtocolResponses, ProtocolCompletions} {
		t.Run(protocol, func(t *testing.T) {
			for _, syntax := range []string{"", "lark", "regex"} {
				format := &ToolFormat{Type: "text"}
				if syntax != "" {
					format = &ToolFormat{Type: "grammar", Syntax: syntax, Definition: "fixture"}
				}
				r := Request{Model: ResolvedModel{Protocol: protocol, CustomTools: true}, Tools: []Tool{{Name: "fs_apply_patch", Kind: ToolCustom, Format: format}}}
				raw, err := RequestBody(r)
				if err != nil {
					t.Fatal(err)
				}
				var body struct {
					Tools []map[string]any `json:"tools"`
				}
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Fatal(err)
				}
				tool := body.Tools[0]
				if tool["type"] != "custom" {
					t.Fatalf("custom declaration missing: %s", raw)
				}
				if protocol == ProtocolCompletions {
					tool = tool["custom"].(map[string]any)
				}
				if tool["name"] != "fs_apply_patch" {
					t.Fatalf("semantic name was not mapped: %s", raw)
				}
				f := tool["format"].(map[string]any)
				wantType := "text"
				if syntax != "" {
					wantType = "grammar"
				}
				if f["type"] != wantType {
					t.Fatalf("wrong format discriminator: %s", raw)
				}
				if syntax != "" {
					if protocol == ProtocolCompletions {
						f = f["grammar"].(map[string]any)
					}
					if f["syntax"] != syntax || f["definition"] != "fixture" {
						t.Fatalf("wrong grammar wrapper: %s", raw)
					}
				}
			}
		})
	}
}

func TestToolNamesPreserveLengthAndIdentity(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"current_time", "fs_apply_patch", "a" + strings.Repeat("_", 63)} {
		request, err := prepareTools(Request{Tools: []Tool{{Name: name}}})
		if err != nil || request.Tools[0].Name != name {
			t.Fatalf("declaration %q: %v", name, err)
		}
	}
	for _, name := range []string{"fs.read", "fsZread", "fs-read", "a" + strings.Repeat("_", 64)} {
		if _, err := prepareTools(Request{Tools: []Tool{{Name: name}}}); err == nil {
			t.Fatalf("accepted invalid declaration %q", name)
		}
	}
}

func TestFunctionAndCustomInputsSurviveRecording(t *testing.T) {
	t.Parallel()
	for _, call := range []ToolCall{{ID: "function", Name: "current_time", Arguments: []byte(`{}`)}, {ID: "custom", Name: "fs_apply_patch", Kind: ToolCustom, Input: "", Transport: ProtocolResponses}} {
		m := Message{Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, ToolCall: &call}}}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeMessage(raw)
		if err != nil {
			t.Fatalf("recording cannot replay %s: %v", raw, err)
		}
		actual := decoded.Parts[0].ToolCall
		if string(actual.Arguments) != string(call.Arguments) || actual.Kind != call.Kind || actual.Input != call.Input {
			t.Fatalf("recorded input changed: %s", raw)
		}
	}
}

func TestCustomCapabilitiesRequireExplicitProviderModelDeclaration(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{ProtocolResponses, ProtocolCompletions, ProtocolAnthropic, ProtocolGemini} {
		for _, enabled := range []bool{false, true} {
			resolved, err := (ModelsConfig{}).ProviderModel(ProviderConfig{ID: "compatible", Protocol: protocol, BaseURL: "https://compatible.invalid"}, ModelConfig{ID: "fixture", CustomTools: enabled})
			openAI := protocol == ProtocolResponses || protocol == ProtocolCompletions
			if enabled && !openAI {
				if err == nil {
					t.Fatalf("%s accepted native custom capability", protocol)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if resolved.SupportsCustomTools() != enabled {
				t.Fatalf("%s enabled=%v resolved=%+v", protocol, enabled, resolved)
			}
		}
	}
}
