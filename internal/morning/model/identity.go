package model

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Identity kinds classify a deterministic identity URI as a contact or group.
const (
	IdentityKindContact = "contact"
	IdentityKindGroup   = "group"

	IdentityNoteSourceHuman = "human"
	IdentityNoteSourceAI    = "ai"

	// MaxIdentityNoteRunes bounds the summary note stored on an identity.
	MaxIdentityNoteRunes = 4000

	// MaxIdentityLabelRunes bounds each normalized label attached to an identity.
	MaxIdentityLabelRunes = 64

	// MaxIdentityAnnotateBatch bounds the number of identity URIs annotated in a single batch call.
	MaxIdentityAnnotateBatch = 200

	// IdentityAnnotateScopeAccount applies annotation mutations only to the target URI(s).
	IdentityAnnotateScopeAccount = "account"
	// IdentityAnnotateScopeAll applies label/pin mutations across the target Person's member accounts.
	IdentityAnnotateScopeAll = "all"
)

// CleanChannelLabels filters and deduplicates raw channel-synced contact labels without failing sync on malformed values.
func CleanChannelLabels(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		norm, err := NormalizeIdentityLabel(item)
		if err != nil || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// ComputeEffectiveLabels computes the sorted unified label set: manual ∪ (cleaned(rawChannel) \ suppressed).
func ComputeEffectiveLabels(manual []string, rawChannel []string, suppressed map[string]bool) []string {
	if len(manual) == 0 && len(rawChannel) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(manual)+len(rawChannel))
	for _, l := range manual {
		if l != "" {
			set[l] = struct{}{}
		}
	}
	for _, raw := range rawChannel {
		norm, err := NormalizeIdentityLabel(raw)
		if err != nil {
			continue
		}
		if suppressed[norm] {
			continue
		}
		set[norm] = struct{}{}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for l := range set {
		out = append(out, l)
	}
	slices.Sort(out)
	return out
}

// NormalizeIdentityLabel trims whitespace and validates a single identity label.
func NormalizeIdentityLabel(raw string) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", errors.ErrInvalidArgument.New("Label must be valid UTF-8 without NUL bytes")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.ErrInvalidArgument.New("Label must not be empty")
	}
	if utf8.RuneCountInString(trimmed) > MaxIdentityLabelRunes {
		return "", errors.ErrInvalidArgument.New("Label exceeds maximum length")
	}
	return trimmed, nil
}

// NormalizeIdentityLabels validates, trims, and deduplicates a list of identity labels preserving order.
func NormalizeIdentityLabels(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		norm, err := NormalizeIdentityLabel(item)
		if err != nil {
			return nil, err
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out, nil
}

// ValidIdentityKind reports whether kind is empty or a supported identity kind filter.
func ValidIdentityKind(kind string) bool {
	return kind == "" || kind == IdentityKindContact || kind == IdentityKindGroup
}

// ValidateIdentityNote checks that an identity summary note is valid UTF-8 without NUL bytes and within MaxIdentityNoteRunes.
func ValidateIdentityNote(note string) error {
	if !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return errors.ErrInvalidArgument.New("Note must be valid UTF-8 without NUL bytes")
	}
	if utf8.RuneCountInString(note) > MaxIdentityNoteRunes {
		return errors.ErrInvalidArgument.New("Note exceeds maximum length")
	}
	return nil
}

// ComputeIdentityActivity computes the materialized epoch-day bucket and non-positive ASC sort score.
// Higher-value or more recently active identities receive more negative invActivityScore values so ORDER BY inv_activity_score ASC ranks them first.
func ComputeIdentityActivity(note string, refCount int64, lastDirect *time.Time, lastGroup *time.Time, noteUpdatedAt *time.Time) (int64, int64) {
	return ComputeIdentityActivityWithOptions(note, refCount, lastDirect, lastGroup, noteUpdatedAt, true)
}

// ComputeIdentityActivityWithOptions computes activityDay and invActivityScore; non-admin callers pass includeNote=false
// so administrator notes never perturb non-admin ordering.
func ComputeIdentityActivityWithOptions(note string, refCount int64, lastDirect *time.Time, lastGroup *time.Time, noteUpdatedAt *time.Time, includeNote bool) (int64, int64) {
	var directDay, groupDay, noteDay int64
	if lastDirect != nil && !lastDirect.IsZero() {
		directDay = lastDirect.UTC().Unix() / 86400
	}
	if lastGroup != nil && !lastGroup.IsZero() {
		groupDay = lastGroup.UTC().Unix() / 86400
	}
	if includeNote && note != "" && noteUpdatedAt != nil && !noteUpdatedAt.IsZero() {
		noteDay = noteUpdatedAt.UTC().Unix() / 86400
	}
	activityDay := max(directDay, noteDay)
	if activityDay == 0 {
		activityDay = groupDay
	}

	var score int64
	if directDay > 0 {
		score = directDay * 10000
	} else if groupDay > 0 {
		score = groupDay
	}
	if includeNote && note != "" {
		score += 1000
	}
	if refCount > 0 {
		score += min(refCount, 999) * 10
	}
	return activityDay, -score
}

// Identity stores durable observations, materialized activity ranking keys, Library reference counts, and notes
// keyed by deterministic identity URI morning://channels/{channelID}/(contacts|groups)/{sourceID}.
// UNIQUE (channel_id, source_id) freezes kind on first observation so one source never spawns two identities.
type Identity struct {
	IdentityURI         string         `json:"identityURI" gorm:"column:identity_uri;type:text;primaryKey"`
	ChannelID           base.ChannelID `json:"channelID" gorm:"column:channel_id;type:text;not null;index:idx_identities_channel;uniqueIndex:ux_identities_channel_source,priority:1"`
	Kind                string         `json:"kind" gorm:"column:kind;type:text;not null"`
	SourceID            string         `json:"sourceID" gorm:"column:source_id;type:text;not null;uniqueIndex:ux_identities_channel_source,priority:2"`
	LastName            string         `json:"-" gorm:"column:last_name;type:text;not null;default:''"`
	LastAvatar          string         `json:"-" gorm:"column:last_avatar;type:text;not null;default:''"`
	FirstSeen           time.Time      `json:"firstSeen" gorm:"column:first_seen;type:time;not null"`
	LastDirectSessionAt *time.Time     `json:"lastDirectSessionAt,omitempty" gorm:"column:last_direct_session_at;type:time"`
	LastGroupMsgAt      *time.Time     `json:"lastGroupMsgAt,omitempty" gorm:"column:last_group_msg_at;type:time"`
	ActivityDay         int64          `json:"activityDay" gorm:"column:activity_day;type:bigint;not null;default:0"`
	InvActivityScore    int64          `json:"invActivityScore" gorm:"column:inv_activity_score;type:bigint;not null;default:0"`
	RefCount            int64          `json:"refCount" gorm:"column:ref_count;type:bigint;not null;default:0"`
	Note                string         `json:"note" gorm:"column:note;type:text;not null;default:''"`
	NoteSource          string         `json:"noteSource" gorm:"column:note_source;type:text;not null;default:''"`
	NoteUpdatedAt       *time.Time     `json:"noteUpdatedAt,omitempty" gorm:"column:note_updated_at;type:time"`
	PinnedAt            *time.Time     `json:"pinnedAt,omitempty" gorm:"column:pinned_at;type:time"`
	ProfileOverrides    sqltype.JSON   `json:"profileOverrides" gorm:"column:profile_overrides;type:json"`
	CreatedAt           time.Time      `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt           time.Time      `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the identities table name.
func (Identity) TableName() string { return "identities" }

// IdentityLabelSuppression records an explicit removal of a channel-synced label so future syncs never resurrect it.
type IdentityLabelSuppression struct {
	IdentityURI  string    `json:"identityURI" gorm:"column:identity_uri;type:text;primaryKey;not null"`
	Label        string    `json:"label" gorm:"column:label;type:text;primaryKey;not null"`
	SuppressedBy string    `json:"suppressedBy" gorm:"column:suppressed_by;type:text;not null;default:'human'"`
	CreatedAt    time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the identity_label_suppressions table name.
func (IdentityLabelSuppression) TableName() string { return "identity_label_suppressions" }

// ProfileOverrides stores user- or agent-authored local overrides for a single account's profile fields.
type ProfileOverrides struct {
	Remark            string   `json:"remark,omitempty"`
	Gender            string   `json:"gender,omitempty"`
	Phones            []string `json:"phones,omitempty"`
	Emails            []string `json:"emails,omitempty"`
	Company           string   `json:"company,omitempty"`
	Department        string   `json:"department,omitempty"`
	Job               string   `json:"job,omitempty"`
	Country           string   `json:"country,omitempty"`
	Province          string   `json:"province,omitempty"`
	City              string   `json:"city,omitempty"`
	Signature         string   `json:"signature,omitempty"`
	RemarkDescription string   `json:"remarkDescription,omitempty"`
}

// Empty reports whether no override fields are currently set.
func (p *ProfileOverrides) Empty() bool {
	if p == nil {
		return true
	}
	return p.Remark == "" && p.Gender == "" && len(p.Phones) == 0 && len(p.Emails) == 0 &&
		p.Company == "" && p.Department == "" && p.Job == "" &&
		p.Country == "" && p.Province == "" && p.City == "" &&
		p.Signature == "" && p.RemarkDescription == ""
}

// OverriddenFields returns the sorted list of field names currently overridden.
func (p *ProfileOverrides) OverriddenFields() []string {
	if p == nil {
		return nil
	}
	var out []string
	if p.Remark != "" {
		out = append(out, "remark")
	}
	if p.Gender != "" {
		out = append(out, "gender")
	}
	if len(p.Phones) > 0 {
		out = append(out, "phones")
	}
	if len(p.Emails) > 0 {
		out = append(out, "emails")
	}
	if p.Company != "" {
		out = append(out, "company")
	}
	if p.Department != "" {
		out = append(out, "department")
	}
	if p.Job != "" {
		out = append(out, "job")
	}
	if p.Country != "" {
		out = append(out, "country")
	}
	if p.Province != "" {
		out = append(out, "province")
	}
	if p.City != "" {
		out = append(out, "city")
	}
	if p.Signature != "" {
		out = append(out, "signature")
	}
	if p.RemarkDescription != "" {
		out = append(out, "remarkDescription")
	}
	return out
}

// DecodeProfileOverrides parses a stored sqltype.JSON column into *ProfileOverrides (nil when empty/null).
func DecodeProfileOverrides(raw sqltype.JSON) *ProfileOverrides {
	if raw.IsSQLNull() {
		return nil
	}
	var out ProfileOverrides
	if err := json.Unmarshal(raw.Bytes(), &out); err != nil || out.Empty() {
		return nil
	}
	return &out
}

// EncodeProfileOverrides encodes non-empty overrides into sqltype.JSON, or SQL NULL (zero sqltype.JSON) when empty.
func EncodeProfileOverrides(p *ProfileOverrides) (sqltype.JSON, error) {
	if p == nil || p.Empty() {
		return sqltype.JSON{}, nil
	}
	return sqltype.EncodeJSON(p)
}

// ProfileOverridesPatch represents a tri-state patch: nil field = keep existing, empty string/slice = clear override, non-empty = set.
type ProfileOverridesPatch struct {
	Remark            *string   `json:"remark,omitempty"`
	Gender            *string   `json:"gender,omitempty"`
	Phones            *[]string `json:"phones,omitempty"`
	Emails            *[]string `json:"emails,omitempty"`
	Company           *string   `json:"company,omitempty"`
	Department        *string   `json:"department,omitempty"`
	Job               *string   `json:"job,omitempty"`
	Country           *string   `json:"country,omitempty"`
	Province          *string   `json:"province,omitempty"`
	City              *string   `json:"city,omitempty"`
	Signature         *string   `json:"signature,omitempty"`
	RemarkDescription *string   `json:"remarkDescription,omitempty"`
}

// Empty reports whether no patch field is specified.
func (p *ProfileOverridesPatch) Empty() bool {
	if p == nil {
		return true
	}
	return p.Remark == nil && p.Gender == nil && p.Phones == nil && p.Emails == nil &&
		p.Company == nil && p.Department == nil && p.Job == nil &&
		p.Country == nil && p.Province == nil && p.City == nil &&
		p.Signature == nil && p.RemarkDescription == nil
}

// Apply merges patch onto existing overrides (returning nil when the resulting overrides are empty) and validates bounds.
func (p *ProfileOverridesPatch) Apply(existing *ProfileOverrides) (*ProfileOverrides, error) {
	if p == nil || p.Empty() {
		return existing, nil
	}
	var next ProfileOverrides
	if existing != nil {
		next = *existing
		next.Phones = slices.Clone(existing.Phones)
		next.Emails = slices.Clone(existing.Emails)
	}
	applyStr := func(dst *string, src *string, maxRunes int, field string) error {
		if src == nil {
			return nil
		}
		if !utf8.ValidString(*src) || strings.ContainsRune(*src, 0) {
			return errors.ErrInvalidArgument.Newf("%s must be valid UTF-8 without NUL bytes", field)
		}
		trimmed := strings.TrimSpace(*src)
		if utf8.RuneCountInString(trimmed) > maxRunes {
			return errors.ErrInvalidArgument.Newf("%s exceeds maximum length", field)
		}
		*dst = trimmed
		return nil
	}
	applyList := func(dst *[]string, src *[]string, maxItems, maxRunes int, field string) error {
		if src == nil {
			return nil
		}
		if len(*src) > maxItems {
			return errors.ErrInvalidArgument.Newf("%s exceeds maximum item count", field)
		}
		out := make([]string, 0, len(*src))
		seen := make(map[string]bool, len(*src))
		for _, item := range *src {
			if !utf8.ValidString(item) || strings.ContainsRune(item, 0) {
				return errors.ErrInvalidArgument.Newf("%s must be valid UTF-8 without NUL bytes", field)
			}
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			if utf8.RuneCountInString(trimmed) > maxRunes {
				return errors.ErrInvalidArgument.Newf("%s item exceeds maximum length", field)
			}
			if !seen[trimmed] {
				seen[trimmed] = true
				out = append(out, trimmed)
			}
		}
		if len(out) == 0 {
			*dst = nil
		} else {
			*dst = out
		}
		return nil
	}

	if err := applyStr(&next.Remark, p.Remark, 128, "remark"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Gender, p.Gender, 32, "gender"); err != nil {
		return nil, err
	}
	if err := applyList(&next.Phones, p.Phones, 20, 64, "phones"); err != nil {
		return nil, err
	}
	if err := applyList(&next.Emails, p.Emails, 20, 128, "emails"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Company, p.Company, 128, "company"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Department, p.Department, 128, "department"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Job, p.Job, 128, "job"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Country, p.Country, 64, "country"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Province, p.Province, 64, "province"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.City, p.City, 64, "city"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.Signature, p.Signature, 512, "signature"); err != nil {
		return nil, err
	}
	if err := applyStr(&next.RemarkDescription, p.RemarkDescription, 1000, "remarkDescription"); err != nil {
		return nil, err
	}
	if next.Empty() {
		return nil, nil
	}
	return &next, nil
}

// IdentityLabel attaches a normalized string label to a canonical deterministic identity URI.
type IdentityLabel struct {
	IdentityURI string    `json:"identityURI" gorm:"column:identity_uri;type:text;primaryKey;not null;index:idx_identity_labels_label_uri,priority:2"`
	Label       string    `json:"label" gorm:"column:label;type:text;primaryKey;not null;index:idx_identity_labels_label_uri,priority:1"`
	Source      string    `json:"source" gorm:"column:source;type:text;not null;default:''"`
	CreatedAt   time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the identity_labels table name.
func (IdentityLabel) TableName() string { return "identity_labels" }

// IdentityLabelSummary aggregates one distinct label and the number of identities carrying it.
type IdentityLabelSummary struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}

// IdentityAnnotateInput updates note, labels, pin state, and/or profile overrides for one or more deterministic identity URIs.
type IdentityAnnotateInput struct {
	URIs             []string
	Scope            string // "" or "account" (default) | "all"
	Note             *string
	AddLabels        []string
	RemoveLabels     []string
	Pinned           *bool
	ProfileOverrides *ProfileOverridesPatch
	Source           string
}

// HasEffectiveMutation reports whether the input contains at least one effective annotation mutation.
// Shared across HTTP, service, and Agent tool entry points.
func (in IdentityAnnotateInput) HasEffectiveMutation() bool {
	return in.Note != nil ||
		len(in.AddLabels) > 0 ||
		len(in.RemoveLabels) > 0 ||
		in.Pinned != nil ||
		(in.ProfileOverrides != nil && !in.ProfileOverrides.Empty())
}

// IdentityAnnotateResult returns updated details plus the canonical URIs that received label writes (useful for scope=all).
type IdentityAnnotateResult struct {
	Details     []IdentityDetails
	WrittenURIs []string
}

// IdentityActivity describes a batch activity observation from synced sessions or group messages.
type IdentityActivity struct {
	Kind            string
	SourceID        string
	LastName        string
	LastAvatar      string
	DirectSessionAt *time.Time
	GroupMsgAt      *time.Time
}

// IdentityDetails merges live directory metadata with any persisted Identity observation.
type IdentityDetails struct {
	IdentityURI       string
	ChannelID         base.ChannelID
	ChannelName       string
	Kind              string
	SourceID          string
	Name              string
	AvatarURL         string
	Summary           string
	Note              string
	NoteSource        string
	NoteUpdatedAt     *time.Time
	Pinned            bool
	PinnedAt          *time.Time
	ProfileOverrides  *ProfileOverrides
	Labels            []string
	RefCount          int64
	LastActivityAt    *time.Time
	Orphaned          bool
	ArchiveReason     string
	ChannelRemote     bool
	OriginMorningName string
	ChannelOnline     bool
	ConnectionState   string
	HistoryReadable   bool
	FirstSeen         *time.Time
	UpdatedAt         *time.Time
}
