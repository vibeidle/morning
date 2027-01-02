package model

import "time"

// Setting is the system configuration model.
type Setting struct {
	// Key is the configuration name and globally unique primary key.
	Key string `json:"key" gorm:"column:key;type:varchar(100);primaryKey"`
	// Value is the string configuration value; an empty string is allowed.
	Value string `json:"value" gorm:"column:value;type:text;not null;default:''"`
	// Description describes the configuration; an empty string means not provided.
	Description string `json:"description" gorm:"column:description;type:varchar(500);not null;default:''"`
	// IsDisabled is the disabled flag, defaulting to false; configuration reads do not filter on this field.
	IsDisabled bool `json:"isDisabled" gorm:"column:is_disabled;type:boolean;not null;default:false"`
	// UpdatedAt is the last modification time.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the configuration table name.
func (Setting) TableName() string { return "settings" }

const (
	// SettingJWTPrivateKey is the private signing key for administrator sessions and local upload authorization.
	SettingJWTPrivateKey = "jwtPrivateKey"
	// SettingActiveStorageID is the write storage ID for new files.
	SettingActiveStorageID = "activeStorageID"
	// SettingStorageEnvDefault records the last injected MORNING_STORAGE_DEFAULT.
	SettingStorageEnvDefault = "storageEnvDefault"
	// SettingFileCleanupPendingHours is the retention period in hours for pending files, after which they are deleted; 0 disables cleanup.
	SettingFileCleanupPendingHours = "fileCleanupPendingHours"
	// SettingLinkOwnerTimestamp is the RFC3339Nano stamp of the newest local owner generation advertised over instance links.
	SettingLinkOwnerTimestamp = "linkOwnerTimestamp"
	// SettingFileCleanupFailedDays is the retention period in days for failed files, after which they are deleted; 0 disables cleanup.
	SettingFileCleanupFailedDays = "fileCleanupFailedDays"
	// SettingPluginSettings stores instance-wide plugin preferences JSON.
	SettingPluginSettings = "plugin.settings"
	// SettingNotificationsConfig stores desktop and IM notification consumer configuration JSON.
	SettingNotificationsConfig = "notifications.config"
	// SettingNotificationsAlertConfig stores built-in alert condition configuration JSON.
	SettingNotificationsAlertConfig = "notifications.alert_config"
	// SettingNotificationsClearWatermarks stores cleared automation failure watermarks JSON.
	SettingNotificationsClearWatermarks = "notifications.clear_watermarks"
	// PluginReplacementNative is the explicit replacementOrder sentinel selecting the native Morning page.
	PluginReplacementNative = "$native"
)

// PluginSettings stores host-wide plugin management preferences in settings["plugin.settings"].
type PluginSettings struct {
	CheckUpdatesEnabled *bool               `json:"checkUpdatesEnabled,omitempty"`
	DefaultAutoUpdate   string              `json:"defaultAutoUpdate,omitempty"`
	PinNewPagesDefault  *bool               `json:"pinNewPagesDefault,omitempty"`
	SidebarOrder        []string            `json:"sidebarOrder,omitempty"`
	ReplacementOrder    map[string][]string `json:"replacementOrder,omitempty"`
}

// EffectiveCheckUpdatesEnabled returns CheckUpdatesEnabled defaulting to true when nil.
func (s PluginSettings) EffectiveCheckUpdatesEnabled() bool {
	return s.CheckUpdatesEnabled == nil || *s.CheckUpdatesEnabled
}

// EffectiveDefaultAutoUpdate returns DefaultAutoUpdate defaulting to "manual".
func (s PluginSettings) EffectiveDefaultAutoUpdate() string {
	if s.DefaultAutoUpdate == "auto" {
		return "auto"
	}
	return "manual"
}

// EffectivePinNewPagesDefault returns PinNewPagesDefault defaulting to true when nil.
func (s PluginSettings) EffectivePinNewPagesDefault() bool {
	return s.PinNewPagesDefault == nil || *s.PinNewPagesDefault
}

// SystemSettings contains persistent instance keys; HTTP uses named responses to control field visibility.
type SystemSettings struct {
	// JWTPrivateKey is a Base64-encoded Ed25519 PKCS#8 PEM loaded at startup.
	JWTPrivateKey string
}
