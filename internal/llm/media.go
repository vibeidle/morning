package llm

import (
	"context"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// MediaRef is a stable media identity resolvable by the host; base64 is not stored in the database.
type MediaRef struct {
	// ChannelID identifies the Channel owning source media; empty for shared File values.
	ChannelID base.ChannelID `json:"channelID,omitempty"`
	// Media contains attachment metadata.
	Media base.Media `json:"media"`
}

// MediaData is the content for one send; URL and Data are alternatives, with URL preferred.
type MediaData struct {
	// URL is an HTTP address accessible to the model.
	URL string
	// Data is the complete data URI when no public URL is available.
	Data string
}

// MediaTransfer records the actual transport method without duplicating binary data or temporary signed URLs.
type MediaTransfer struct {
	// Ref is the stable source reference.
	Ref MediaRef `json:"ref"`
	// Transport is url, base64, or unread.
	Transport string `json:"transport"`
	// Reason is the stable reason for unread media; empty on successful transfer.
	Reason string `json:"reason,omitempty"`
}

// mediaKinds lists available media block categories.
const (
	mediaKindImage = "input_image"
	mediaKindFile  = "input_file"
	mediaKindAudio = "input_audio"
	mediaKindVideo = "input_video"
)

// Input categories form the shared model capability vocabulary, matching OpenRouter input_modalities.
// Built-in data, provider overrides, and Requirements all use these values without derived switches such as vision.
const (
	// ModalityText is plain text, accepted by all models.
	ModalityText = "text"
	// ModalityImage is image input.
	ModalityImage = "image"
	// ModalityFile is document input, currently PDF.
	ModalityFile = "file"
	// ModalityAudio is audio input.
	ModalityAudio = "audio"
	// ModalityVideo is video input.
	ModalityVideo = "video"
)

// SupportedInputModality reports whether a value is a known input category.
func SupportedInputModality(modality string) bool {
	switch modality {
	case ModalityText, ModalityImage, ModalityFile, ModalityAudio, ModalityVideo:
		return true
	}
	return false
}

// inputModalitiesOf reads explicit category declarations; nil means undeclared.
func inputModalitiesOf(value *[]string) []string {
	if value == nil {
		return nil
	}
	return *value
}

// Accepts reports whether the model accepts the input category.
//
// It checks only InputModalities: nil means missing data and is treated as text only, without guessing capabilities. Text is
// the base category for all models and is always accepted; otherwise, the text-only fallback would contradict the nil result.
// Media block categories are protocol implementation details mapped by mediaKindFor, not capability declarations.
func (m ModelInfo) Accepts(modality string) bool {
	if modality == ModalityText {
		return true
	}
	return slices.Contains(m.InputModalities, modality)
}

// modalityFor maps attachment categories to model input capabilities; returns empty when no category corresponds.
func modalityFor(ref MediaRef) string {
	switch ref.Media.Type {
	case base.MediaTypeImage, base.MediaTypeSticker:
		return ModalityImage
	case base.MediaTypeFile:
		if ref.Media.MIMEType == "application/pdf" {
			return ModalityFile
		}
	case base.MediaTypeVoice:
		return ModalityAudio
	case base.MediaTypeVideo:
		return ModalityVideo
	}
	return ""
}

// mediaBlockType shares capability checks with transport output; budgets must not count attachments the model will not read.
func (m ModelInfo) mediaBlockType(ref MediaRef) string {
	modality := modalityFor(ref)
	if modality == "" || !m.Accepts(modality) {
		return ""
	}
	return mediaKindFor(ref)
}

// mediaKindTokens is a rough media block token estimate, fixed when dimensions, duration, or page count are missing.
func mediaKindTokens(kind string) int64 {
	switch kind {
	case mediaKindImage:
		return 1000
	case mediaKindFile, mediaKindAudio:
		return 3000
	case mediaKindVideo:
		return 6000
	}
	return 0
}

// mediaKindFor maps attachment categories to protocol media blocks; attachments without a corresponding block type return empty.
func mediaKindFor(ref MediaRef) string {
	switch ref.Media.Type {
	case base.MediaTypeImage, base.MediaTypeSticker:
		return mediaKindImage
	case base.MediaTypeFile:
		if ref.Media.MIMEType == "application/pdf" {
			return mediaKindFile
		}
	case base.MediaTypeVoice:
		return mediaKindAudio
	case base.MediaTypeVideo:
		return mediaKindVideo
	}
	return ""
}

// mediaBlockField returns the protocol block type and content field name. Images, audio, and video use *_url
// for URLs or data URIs; files distinguish file_url from file_data by content form.
func mediaBlockField(mediaType, target string) (string, string) {
	switch mediaType {
	case base.MediaTypeFile:
		if strings.HasPrefix(target, "data:") {
			return mediaKindFile, "file_data"
		}
		return mediaKindFile, "file_url"
	case base.MediaTypeVoice:
		return mediaKindAudio, "audio_url"
	case base.MediaTypeVideo:
		return mediaKindVideo, "video_url"
	default:
		return mediaKindImage, "image_url"
	}
}

const unsupportedMediaText = "[Attachment unread: the model or current protocol does not support this media type.]"

// protocolSupportsMedia reports whether the wire protocol can encode the attachment's media type.
func protocolSupportsMedia(protocol, mediaType string) bool {
	return protocol != ProtocolAnthropic || mediaType != base.MediaTypeVoice && mediaType != base.MediaTypeVideo
}

// MediaUnread is a single-line unread explanation from the resolver; PrepareMedia replaces the generic explanation with Note without failing the entire round.
type MediaUnread struct {
	// Note is a single-line explanation written to model input.
	Note string
}

func (e *MediaUnread) Error() string { return e.Note }

// PrepareMedia resolves media references in messages and tool results; wire carries this transmission's content, while record retains only stable references.
// Unsupported or unavailable attachments explicitly become unread explanations, without guessing, retrying, or implicit OCR.
func PrepareMedia(ctx context.Context, req Request, resolve func(context.Context, MediaRef) (MediaData, error)) (Request, Request, error) {
	wire, record := req, req
	wire.Messages = slices.Clone(req.Messages)
	record.Messages = slices.Clone(req.Messages)
	record.Media = []MediaTransfer{}
	for i, m := range req.Messages {
		if !slices.ContainsFunc(m.Parts, func(p Part) bool { return p.Type == PartMedia }) {
			continue
		}
		wireParts, recordParts := slices.Clone(m.Parts), slices.Clone(m.Parts)
		for j, part := range m.Parts {
			if part.Type != PartMedia || part.Media == nil {
				continue
			}
			ref := *part.Media
			reason, unread := mediaCapabilityFailure(req.Model.Info, ref)
			if unread == "" && !protocolSupportsMedia(req.Model.Protocol, ref.Media.Type) {
				reason, unread = "unsupported_type", unsupportedMediaText
			}
			transfer := MediaTransfer{Ref: ref, Transport: "unread", Reason: reason}
			if unread == "" {
				data, err := resolve(ctx, ref)
				if ctx.Err() != nil {
					return wire, record, ctx.Err()
				}
				if err == nil && (data.URL != "" || data.Data != "") {
					unread = ""
					transfer.Reason = ""
					transfer.Transport = "url"
					if data.URL == "" {
						transfer.Transport = "base64"
					}
					wireParts[j].data = &data
					if req.Model.Protocol == ProtocolCompletions && (ref.Media.Type == base.MediaTypeFile || ref.Media.Type == base.MediaTypeVoice) && data.Data == "" {
						transfer.Transport, transfer.Reason = "unread", "unsupported_transport"
						unread = transportUnreadText
					}
				} else if note, ok := errors.AsType[*MediaUnread](err); ok && note.Note != "" {
					unread = note.Note
					transfer.Reason = "unavailable"
				} else {
					unread = "[Attachment unread: media content is currently unavailable.]"
					transfer.Reason = "unavailable"
				}
			}
			wireParts[j].Unread, recordParts[j].Unread = unread, unread
			record.Media = append(record.Media, transfer)
		}
		wire.Messages[i].Parts, record.Messages[i].Parts = wireParts, recordParts
	}
	wire.Media = slices.Clone(record.Media)
	return wire, record, nil
}

// mediaCapabilityFailure shares unread explanations with budgets and protocol output, keeping estimates consistent with actual requests.
func mediaCapabilityFailure(info ModelInfo, ref MediaRef) (string, string) {
	if modalityFor(ref) == "" {
		return "unsupported_type", unsupportedMediaText
	}
	if info.mediaBlockType(ref) != "" {
		return "", ""
	}
	if info.InputModalities == nil || slices.Contains(info.Assumed, "inputModalities") {
		return "capability_unconfigured", "[Attachment unread: model input capabilities are not configured; treating input as plain text.]"
	}
	return "unsupported_modality", unsupportedMediaText
}
