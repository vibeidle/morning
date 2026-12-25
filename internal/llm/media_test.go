package llm

import (
	"context"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestMediaCoverageMatchesProtocolBlocks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, protocol, kind, mime, transport, reason string
		modalities                                    []string
	}{
		{"unconfigured", ProtocolResponses, "image", "image/png", "unread", "capability_unconfigured", nil},
		{"text only", ProtocolResponses, "image", "image/png", "unread", "unsupported_modality", []string{ModalityText}},
		{"image", ProtocolResponses, "image", "image/png", "url", "", []string{ModalityText, ModalityImage}},
		{"plain file", ProtocolResponses, "file", "text/plain", "unread", "unsupported_type", []string{ModalityText, ModalityFile}},
		{"anthropic audio", ProtocolAnthropic, "voice", "audio/wav", "unread", "unsupported_type", []string{ModalityText, ModalityAudio}},
		{"anthropic video", ProtocolAnthropic, "video", "video/mp4", "unread", "unsupported_type", []string{ModalityText, ModalityVideo}},
		{"completions URL audio", ProtocolCompletions, "voice", "audio/wav", "unread", "unsupported_transport", []string{ModalityText, ModalityAudio}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := MediaRef{Media: base.Media{URL: "https://example.test/attachment", Type: tc.kind, MIMEType: tc.mime}}
			m := testModel("https://example.test")
			m.Protocol, m.Info.InputModalities = tc.protocol, tc.modalities
			request := Request{Model: m, Messages: []Message{UserMessage("Read", []MediaRef{ref})}}
			resolved := 0
			wire, record, err := PrepareMedia(t.Context(), request, func(context.Context, MediaRef) (MediaData, error) {
				resolved++
				return MediaData{URL: ref.Media.URL}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(wire.Media) != 1 || wire.Media[0] != record.Media[0] || record.Media[0].Transport != tc.transport || record.Media[0].Reason != tc.reason {
				t.Fatal("snapshot does not describe transmission", record.Media, wire.Media)
			}
			if tc.reason != "" && tc.reason != "unsupported_transport" && resolved != 0 {
				t.Fatal("unsupported media was fetched")
			}
			if tc.reason != "unsupported_transport" {
				before, _, err := request.InputBudget()
				if err != nil {
					t.Fatal(err)
				}
				after, _, err := wire.InputBudget()
				if err != nil || before != after {
					t.Fatal("protocol budget differs after media preparation", before, after, err)
				}
			}
			body, err := RequestBody(wire)
			if err != nil {
				t.Fatal(err)
			}
			if tc.transport == "unread" && !strings.Contains(string(body), record.Messages[0].Parts[1].Unread) {
				t.Fatal("missing unread explanation", string(body))
			}
			if tc.transport == "url" && !strings.Contains(string(body), `"type":"input_image"`) {
				t.Fatal("image did not become a model media block", string(body))
			}
		})
	}
}

// TestAcceptsNarrowsToOneModality verifies that declaring only one category disables the others.
func TestAcceptsNarrowsToOneModality(t *testing.T) {
	t.Parallel()
	image := ModelInfo{InputModalities: []string{ModalityText, ModalityImage}}
	if !image.Accepts(ModalityImage) {
		t.Fatal("declared modality rejected")
	}
	for _, modality := range []string{ModalityFile, ModalityAudio, ModalityVideo} {
		if image.Accepts(modality) {
			t.Errorf("undeclared modality %q accepted", modality)
		}
	}
	// Text is the base category accepted by all models.
	var textOnly ModelInfo
	if !textOnly.Accepts(ModalityText) {
		t.Error("text must be accepted even without a catalog entry")
	}
}

// TestModelModalityValidated verifies that declared model input categories are validated before saving,
// rather than failing at the point of use during execution.
func TestModelModalityValidated(t *testing.T) {
	t.Parallel()
	config := func(modalities []string) ModelsConfig {
		return ModelsConfig{Providers: []ProviderConfig{testProvider("p", "openai", "https://example.test", ModelConfig{ID: "m1", InputModalities: &modalities})}}
	}
	if err := config([]string{ModalityText, ModalityImage}).Validate(); err != nil {
		t.Fatalf("valid modalities rejected: %v", err)
	}
	for _, bad := range [][]string{{"bogus"}, {ModalityText, "bogus"}} {
		if err := config(bad).Validate(); err == nil {
			t.Errorf("invalid modalities %v accepted", bad)
		}
	}
}
