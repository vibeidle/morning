package model

// ChannelPermission grants access to one Channel; the zero ReadOnly value allows all its tools.
type ChannelPermission struct {
	// ChannelID identifies the selected Channel.
	ChannelID string `json:"channelID" binding:"required"`
	// ReadOnly limits access to read-only tools when true.
	ReadOnly bool `json:"readOnly"`
}
