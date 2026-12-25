package model

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Phase-1 domain error definitions exposed in public HTTP envelopes and localized in the Web console.
var (
	ErrAuthInvalidCredentials       = errors.Define("auth.invalid_credentials", errors.Unauthenticated, "Invalid API key.", "")
	ErrAuthKeyDisabled              = errors.Define("auth.key_disabled", errors.Unauthenticated, "API key is disabled.", "")
	ErrAuthSessionExpired           = errors.Define("auth.session_expired", errors.Unauthenticated, "Session expired.", "")
	ErrAuthAdminRequired            = errors.Define("auth.admin_required", errors.PermissionDenied, "Administrator permission required.", "")
	ErrFileTooLarge                 = errors.Define("file.too_large", errors.ContentTooLarge, "File exceeds the size limit.", "")
	ErrChannelOffline               = base.ErrChannelOffline
	ErrChannelIDConflict            = errors.Define("channel.id_conflict", errors.Conflict, "Requested channel ID is already in use.", "")
	ErrChannelOwnershipClaimPending = errors.Define("channel.ownership_claim_pending", errors.Conflict, "Requested channel ID belongs to another device and requires ownership confirmation.", "")
	ErrLinkPaused                   = errors.Define("link.paused", errors.Unavailable, "The remote device has paused this connection.", "")
	ErrLinkIdentityChanged          = errors.Define("link.identity_changed", errors.Conflict, "The URL now identifies a different instance.", "")
	ErrLinkDuplicate                = errors.Define("link.duplicate", errors.Conflict, "This remote device is already connected.", "")
	ErrLinkProtocolMismatch         = errors.Define("link.protocol_mismatch", errors.Conflict, "Link protocol version mismatch.", "")
	ErrLinkSelf                     = errors.Define("link.self", errors.Conflict, "An instance cannot link to itself.", "")
	ErrLinkKeyNotEditable           = errors.Define("link.key_not_editable", errors.Conflict, "The API key used by this device cannot be edited in place.", "")
	ErrDirectoryStaleSnapshot       = errors.Define("directory.stale_snapshot", errors.Conflict, "Incoming directory snapshot is older than the local baseline.", "")
	ErrDirectorySyncAborted         = errors.Define("directory.sync_aborted", errors.Conflict, "Channel was disabled or directory cache was purged during sync.", "")
)

// FileTooLarge constructs an ErrFileTooLarge occurrence with a rendered maxBytes detail and scalar param.
func FileTooLarge(limit int64) error {
	return ErrFileTooLarge.NewParams("File exceeds {maxBytes} bytes.", map[string]any{"maxBytes": limit})
}
