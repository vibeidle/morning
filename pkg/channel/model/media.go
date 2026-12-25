package model

const (
	// MediaTypeImage denotes the image category.
	MediaTypeImage = "image"
	// MediaTypeVoice denotes the voice category.
	MediaTypeVoice = "voice"
	// MediaTypeVideo denotes the video category.
	MediaTypeVideo = "video"
	// MediaTypeFile denotes the file category.
	MediaTypeFile = "file"
	// MediaTypeSticker denotes the sticker category.
	MediaTypeSticker = "sticker"
)

// Media is a media item in a message; URL is a media:// reference or stable public HTTP(S) URL. A zero Size means unspecified size or an empty file.
type Media struct {
	// URL is a stable media reference: media://<fileID>[.ext][/name.ext][?extra],
	// or a stable, anonymously accessible public absolute http(s) URL without credentials or a fragment. Temporary signed URLs, private network addresses, and local paths are forbidden.
	// Storing a reference alone does not guarantee attachment content can be read offline.
	URL string `json:"url"`

	// Type is the media category, using a MediaType constant defined in this file.
	Type string `json:"type"`

	// Name is the source filename or display name; empty when absent.
	Name string `json:"name"`

	// MIMEType is the MIME type supplied by the source; empty when absent.
	MIMEType string `json:"mimeType"`

	// Size is the known file size in bytes; zero does not distinguish unspecified size from an empty file.
	Size int64 `json:"size"`

	// Width is the known pixel width, used only for images and videos; zero means absent.
	Width int `json:"width,omitzero"`

	// Height is the known pixel height, used only for images and videos; zero means absent.
	Height int `json:"height,omitzero"`

	// DurationMilliseconds is the known duration in milliseconds, used only for voice and video; zero means absent.
	DurationMilliseconds int64 `json:"durationMs,omitzero"`

	// Thumbnail is the video's cover image, a stable media reference with the same constraints as URL; empty means no cover image.
	// The cover image is a separate media item, downloaded and backed up on its own without occupying the video's resource slot.
	Thumbnail string `json:"thumbnail,omitempty"`
}
