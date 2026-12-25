package http

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"

	"github.com/vibeidle/morning/pkg/errors"
)

// SettingsResp contains system state and global settings for administrators, without raw signing keys.
type SettingsResp struct {
	// LANSharing is the effective network exposure and console address.
	LANSharing LANSharingResp `json:"lanSharing" binding:"required"`
	// Version is the current server version.
	Version string `json:"version" binding:"required"`
	// JWTConfigured indicates whether the user session signing key has been persisted.
	JWTConfigured bool `json:"jwtConfigured" binding:"required"`
	// RestartRequired indicates that signing keys have changed but are not yet effective in the current process.
	RestartRequired bool `json:"restartRequired" binding:"required"`
}

// UpdateSettingsReq is a partial update preserving omitted fields; null is rejected.
type UpdateSettingsReq struct {
	// JWTPrivateKey is a Base64-encoded Ed25519 PKCS#8 PEM and takes effect after saving and restarting.
	JWTPrivateKey jsontext.Value `json:"jwtPrivateKey,omitempty" swaggertype:"string"`
}

// UnmarshalJSON requires an object update body so null cannot decode into a valid update with no fields.
func (r *UpdateSettingsReq) UnmarshalJSON(data []byte) error {
	if jsontext.Value(data).Kind() != '{' {
		return errors.ErrInvalidArgument.New("Settings update must be an object.")
	}
	type fields UpdateSettingsReq
	return json.Unmarshal(data, (*fields)(r), json.RejectUnknownMembers(true))
}

// SettingURI identifies one configuration item or its operation by setting name.
type SettingURI struct {
	// Key uses the configuration field name; other internal settings cannot be operated on.
	Key string `uri:"key" binding:"required"`
}
