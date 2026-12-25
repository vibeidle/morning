package llm

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestTextWeightsAndAnalysisLimits(t *testing.T) {
	t.Parallel()
	if EstimateTokens("") != 0 || EstimateTokens("你好世界") < 4 || EstimateTokens("你好世界") > 7 || EstimateTokens("hello world") > 6 {
		t.Fatal("text estimate lost language weights")
	}
	if EstimateTokens(strings.Repeat(" ", 100)) >= EstimateTokens(strings.Repeat("a", 100)) || EstimateTokens("😀😀😀😀") <= EstimateTokens("abcd") {
		t.Fatal("whitespace or non-CJK weights lost")
	}
	for _, tc := range []struct{ window, want int64 }{{32000, 25600}, {127999, 102399}, {128000, 102400}, {131072, 104857}, {131073, 78643}, {262144, 157286}, {1000000, 600000}} {
		if got := (ModelInfo{ContextWindow: tc.window}).AnalysisInputLimit(); got != tc.want {
			t.Fatalf("window %d: got %d, want %d", tc.window, got, tc.want)
		}
	}
}

func TestSingleCallOutputLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		protocol                        string
		contextWindow, configured, want int64
	}{
		{ProtocolAnthropic, 8000, 0, 1024},
		{ProtocolAnthropic, 32000, 0, 3200},
		{ProtocolAnthropic, 128000, 0, 8192},
		{ProtocolAnthropic, 128000, 30000, 30000},
		{ProtocolResponses, 128000, 0, 0},
		{ProtocolCompletions, 128000, 0, 0},
		{ProtocolGemini, 128000, 0, 0},
	} {
		model := ResolvedModel{Protocol: test.protocol, Info: ModelInfo{ContextWindow: test.contextWindow, MaxOutputTokens: test.configured}}
		if got := model.OutputLimit(); got != test.want {
			t.Errorf("%s context=%d maxOutputTokens=%d: got %d, want %d", test.protocol, test.contextWindow, test.configured, got, test.want)
		}
	}
}

// Request object key order may vary; identical characters must not get different budgets due to floating-point accumulation order.
func TestTokenEstimateIsIndependentOfCharacterOrder(t *testing.T) {
	t.Parallel()
	whitespace, text := strings.Repeat(" ", 100), strings.Repeat("a", 80)
	first, second := EstimateTokens(whitespace+text), EstimateTokens(text+whitespace)
	if first != 52 || second != 52 {
		t.Fatalf("same characters produced different token estimates: %d, %d; want 52", first, second)
	}
}

func TestMediaBudgetCountsContentNotTransportEncoding(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{base.MediaTypeImage, base.MediaTypeFile, base.MediaTypeVoice, base.MediaTypeVideo} {
		t.Run(kind, func(t *testing.T) {
			m := testModel("https://example.test")
			m.Info.ContextWindow = 1000000
			m.Info.InputModalities = []string{ModalityText, ModalityImage, ModalityFile, ModalityAudio, ModalityVideo}
			ref := MediaRef{Media: base.Media{Type: kind, MIMEType: "application/pdf", URL: "media://file/a"}}
			request := func(n int) Request {
				refs := make([]MediaRef, n)
				for i := range refs {
					refs[i] = ref
				}
				return Request{Model: m, Messages: []Message{UserMessage("Describe this media", refs)}}
			}
			resolve := func(data MediaData) func(context.Context, MediaRef) (MediaData, error) {
				return func(context.Context, MediaRef) (MediaData, error) { return data, nil }
			}
			url, _, err := PrepareMedia(t.Context(), request(1), resolve(MediaData{URL: "https://example.test/media"}))
			if err != nil {
				t.Fatal(err)
			}
			inline, record, err := PrepareMedia(t.Context(), request(1), resolve(MediaData{Data: "data:image/png;base64," + strings.Repeat("A", 1000000)}))
			if err != nil {
				t.Fatal(err)
			}
			u, _, err := url.InputBudget()
			if err != nil {
				t.Fatal(err)
			}
			v, _, err := inline.InputBudget()
			r, _, recordErr := record.InputBudget()
			if err != nil || recordErr != nil || u != v || v != r || v < 1000 {
				t.Fatal("media counted as URL/base64 text", u, v, r, err)
			}
			for _, req := range []Request{url, inline, record} {
				estimate, err := req.EstimateInput()
				if err != nil || estimate.Total != v || estimate.Media != map[string]int64{"image": 1000, "file": 3000, "voice": 3000, "video": 6000}[kind] || estimate.Conversation <= 0 || estimate.Structure <= 0 || estimate.Conversation+estimate.Structure+estimate.Media != estimate.Total {
					t.Fatal("invalid outbound estimate", estimate, v, err)
				}
			}
			saved, err := json.Marshal(record.Messages)
			if err != nil || strings.Contains(string(saved), "base64") {
				t.Fatal("record copy carries transport data", err)
			}
			if _, err := RequestBody(request(1)); err == nil {
				t.Fatal("unprepared media reached the wire")
			}
			double, _, err := request(2).InputBudget()
			if err != nil || double-v < 1000 {
				t.Fatal("second media item ignored", double, v, err)
			}
			tool := Request{Model: m, Messages: []Message{ToolMessage(ToolCall{ID: "call", Name: "read"}, "", []Part{{Type: PartMedia, Media: &ref}})}}
			used, _, err := tool.InputBudget()
			if err != nil || used < 1000 {
				t.Fatal("tool media ignored", used, err)
			}
		})
	}
	r := Request{Model: testModel("https://example.test"), Messages: []Message{TextMessage(RoleUser, strings.Repeat(`{"type":"input_image","image_url":"media://file"}`, 1000))}}
	used, _, err := r.InputBudget()
	if err != nil || used < 10000 {
		t.Fatal("text references mistaken for media", used, err)
	}
}

// Window budgets and output use the same media capability checks; unread attachments consume only explanatory text.
func TestMediaBudgetMatchesPreparedRequest(t *testing.T) {
	t.Parallel()
	for _, modalities := range [][]string{nil, {ModalityText, ModalityImage, ModalityFile}} {
		for _, kind := range []string{base.MediaTypeImage, base.MediaTypeSticker, base.MediaTypeFile, base.MediaTypeVideo, base.MediaTypeVoice} {
			for _, mime := range []string{"application/pdf", "text/plain"} {
				t.Run(fmt.Sprintf("%v/%s/%s", modalities, kind, mime), func(t *testing.T) {
					ref := MediaRef{Media: base.Media{Type: kind, MIMEType: mime, URL: "https://example.test/media"}}
					input := UserMessage("Read the attachment", []MediaRef{ref})
					m := testModel("https://example.test")
					m.Info.InputModalities = modalities
					req := Request{Model: m, Messages: []Message{input}}
					before, _ := json.Marshal(input)
					used, _, err := req.InputBudget()
					if err != nil {
						t.Fatal(err)
					}
					wire, _, err := PrepareMedia(t.Context(), req, func(context.Context, MediaRef) (MediaData, error) { return MediaData{URL: ref.Media.URL}, nil })
					if err != nil {
						t.Fatal(err)
					}
					want, _, err := wire.InputBudget()
					after, _ := json.Marshal(req.Messages[0])
					if err != nil || used != want || !bytes.Equal(before, after) {
						t.Fatalf("budget %d != prepared %d, mutated=%t: %v", used, want, !bytes.Equal(before, after), err)
					}
					estimate, err := wire.EstimateInput()
					if err != nil || estimate.Total != want {
						t.Fatal("outbound estimate mismatch", estimate, want, err)
					}
					if len(modalities) == 0 && estimate.Media != 0 {
						t.Fatal("unread media charged", estimate)
					}
					if len(modalities) > 0 && (kind == base.MediaTypeImage || kind == base.MediaTypeSticker || kind == base.MediaTypeFile && mime == "application/pdf") && used < 1000 {
						t.Fatal("supported media not counted", used)
					}
				})
			}
		}
	}
}
