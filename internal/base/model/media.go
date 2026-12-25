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

// Media is a media item in a message, with a media:// reference or stable public HTTP(S) URL; zero Size means an unspecified size or an empty file.
type Media struct {
	// URL is a stable media reference: media://<fileID>[.ext][/name.ext][?extra],
	// or a stable, anonymously accessible public http(s) absolute URL without credentials or a fragment; temporary signed URLs, private network addresses, and local paths are prohibited.
	// Saving only the reference does not guarantee that attachment content can be read offline.
	URL string `json:"url"`

	// Type is the media category, using the MediaType constants defined in this file.
	Type string `json:"type"`

	// Name is the source filename or display name; empty if not provided.
	Name string `json:"name"`

	// MIMEType is the MIME type provided by the source; empty if not provided.
	MIMEType string `json:"mimeType"`

	// Size is the known file size in bytes; zero does not distinguish an unspecified size from an empty file.
	Size int64 `json:"size"`

	// Width is the known width in pixels, used only for images and videos; zero means unspecified.
	Width int `json:"width,omitzero"`

	// Height is the known height in pixels, used only for images and videos; zero means unspecified.
	Height int `json:"height,omitzero"`

	// DurationMilliseconds is the known duration in milliseconds, used only for voice and video; zero means unspecified.
	DurationMilliseconds int64 `json:"durationMs,omitzero"`

	// Thumbnail is this video's cover, a stable media reference with the same constraints as URL; empty means no cover.
	// The cover is a separate media item, downloaded and backed up as its own item without occupying the video's resource slot.
	Thumbnail string `json:"thumbnail,omitempty"`
}
