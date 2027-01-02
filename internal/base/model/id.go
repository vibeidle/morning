package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	// ChannelPrefix identifies a Channel; the source account key is stored separately in AccountID.
	ChannelPrefix id.Prefix = "ch"
	// OutboxPrefix identifies an outbound execution record, not a platform idempotency key.
	OutboxPrefix id.Prefix = "ob"
	// FilePrefix identifies a file resource managed by morning; Channel files also use a file UUIDv7 TypeID, with the provider's ChannelID in the reference.
	FilePrefix   id.Prefix = "file"
	APIKeyPrefix id.Prefix = "key"
	// BotPrefix identifies a reusable Bot environment aggregate.
	BotPrefix id.Prefix = "bot"
	// PendingActionPrefix identifies a background Run pending write action awaiting approval.
	PendingActionPrefix id.Prefix = "act"
	// MCPServerPrefix identifies a configured external MCP Server.
	MCPServerPrefix id.Prefix = "mcp"
	// NotificationDeliveryPrefix identifies a notification delivery receipt record.
	NotificationDeliveryPrefix id.Prefix = "ntf"
)

// NotificationDeliveryID is the TypeID of a notification delivery receipt.
type NotificationDeliveryID string

// NewNotificationDeliveryID generates a UUIDv7 NotificationDelivery TypeID.
func NewNotificationDeliveryID() NotificationDeliveryID {
	return NotificationDeliveryID(id.NewTypeID(NotificationDeliveryPrefix))
}

// Validate checks the NotificationDelivery ID prefix, canonical encoding, and UUIDv7 bits.
func (v NotificationDeliveryID) Validate() error {
	if !id.ValidTypeID(string(v), NotificationDeliveryPrefix) {
		return errors.ErrInvalidArgument.New("Invalid notification delivery ID.")
	}
	return nil
}

// PendingActionID is the TypeID of a background Run pending action.
type PendingActionID string

// NewPendingActionID generates a UUIDv7 PendingAction TypeID.
func NewPendingActionID() PendingActionID { return PendingActionID(id.NewTypeID(PendingActionPrefix)) }

// Validate checks the PendingAction ID prefix, canonical encoding, and UUIDv7 bits.
func (v PendingActionID) Validate() error {
	if !id.ValidTypeID(string(v), PendingActionPrefix) {
		return errors.ErrInvalidArgument.New("Invalid pending action ID.")
	}
	return nil
}

// BotID is the TypeID of a Bot resource.
type BotID string

// NewBotID generates a UUIDv7 Bot TypeID.
func NewBotID() BotID { return BotID(id.NewTypeID(BotPrefix)) }

// Validate checks the Bot ID prefix, canonical encoding, and UUIDv7 bits.
func (v BotID) Validate() error {
	if !id.ValidTypeID(string(v), BotPrefix) {
		return errors.ErrInvalidArgument.New("Invalid bot ID.")
	}
	return nil
}

// MCPServerID is the TypeID of an external MCP Server.
type MCPServerID string

// NewMCPServerID generates a UUIDv7 MCPServer TypeID.
func NewMCPServerID() MCPServerID { return MCPServerID(id.NewTypeID(MCPServerPrefix)) }

// Validate checks the MCPServer ID prefix, canonical encoding, and UUIDv7 bits.
func (v MCPServerID) Validate() error {
	if !id.ValidTypeID(string(v), MCPServerPrefix) {
		return errors.ErrInvalidArgument.New("Invalid MCP server ID.")
	}
	return nil
}

// APIKeyID identifies a stored API credential.
type APIKeyID string

// NewAPIKeyID allocates a credential identifier.
func NewAPIKeyID() APIKeyID { return APIKeyID(id.New(APIKeyPrefix)) }

// Validate checks the credential identifier format.
func (v APIKeyID) Validate() error {
	if !id.ValidShort(string(v), APIKeyPrefix) {
		return errors.ErrInvalidArgument.New("Invalid API key ID.")
	}
	return nil
}

// ChannelID length bounds for variable-length Crockford Base32 identifiers.
const (
	ChannelIDMinLength     = 6
	ChannelIDDefaultLength = 6
	ChannelIDMaxLength     = 26
)

// ChannelID is a globally unique Channel ID.
type ChannelID string

// NewChannelID generates a short 6-character lowercase Crockford Base32 Channel ID.
func NewChannelID() ChannelID { return NewChannelIDWithLength(ChannelIDDefaultLength) }

// NewChannelIDWithLength generates a Channel ID with the specified suffix length within [ChannelIDMinLength, ChannelIDMaxLength].
func NewChannelIDWithLength(length int) ChannelID {
	if length < ChannelIDMinLength {
		length = ChannelIDMinLength
	}
	if length > ChannelIDMaxLength {
		length = ChannelIDMaxLength
	}
	return ChannelID(id.NewRandom(ChannelPrefix, length))
}

// Validate checks the Channel ID prefix and canonical 6..26 lowercase Crockford Base32 encoding.
func (v ChannelID) Validate() error {
	if !id.ValidCrockford(string(v), ChannelPrefix, ChannelIDMinLength, ChannelIDMaxLength) {
		return errors.ErrInvalidArgument.New("Invalid channel ID.")
	}
	return nil
}

// OutboxID is the TypeID of an outbound execution.
type OutboxID string

// NewOutboxID generates an execution record ID based on UUIDv7.
func NewOutboxID() OutboxID { return OutboxID(id.NewTypeID(OutboxPrefix)) }

// Validate checks the execution ID prefix, encoding, and UUIDv7 bits.
func (v OutboxID) Validate() error {
	if !id.ValidTypeID(string(v), OutboxPrefix) {
		return errors.ErrInvalidArgument.New("Invalid outbox ID.")
	}
	return nil
}

// FileID is the TypeID of a file resource managed by morning. Media references use media://file_ID.
type FileID string

// NewFileID generates a file resource ID based on UUIDv7.
func NewFileID() FileID { return FileID(id.NewTypeID(FilePrefix)) }

// Validate checks the file ID prefix, encoding, and UUIDv7 bits.
func (v FileID) Validate() error {
	if !id.ValidTypeID(string(v), FilePrefix) {
		return errors.ErrInvalidArgument.New("Invalid file ID.")
	}
	return nil
}

// MorningID identifies a morning instance globally.
type MorningID string

// NewMorningID generates a UUIDv7 instance TypeID.
func NewMorningID() MorningID { return MorningID(id.NewTypeID("mo")) }

// Validate checks the instance prefix and UUIDv7 encoding.
func (v MorningID) Validate() error {
	if !id.ValidTypeID(string(v), "mo") {
		return errors.ErrInvalidArgument.New("Invalid morning ID.")
	}
	return nil
}
