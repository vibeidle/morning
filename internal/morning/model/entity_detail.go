package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// GroupMemberView enriches a GroupMember with resolved identity URI, avatar, friend flag, and group role.
type GroupMemberView struct {
	Member      GroupMember
	IdentityURI string
	AvatarURL   string
	IsFriend    bool
	Role        string
}

// ProfileSourceValues preserves the raw source fields of an account before local profileOverrides are applied.
type ProfileSourceValues struct {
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

// IdentityAccountProfile holds the complete effective profile and source metadata for one channel account.
type IdentityAccountProfile struct {
	IdentityURI       string
	ChannelID         base.ChannelID
	ChannelType       string
	ChannelName       string
	Kind              string
	SourceID          string
	Name              string
	NickName          string
	Remark            string
	AvatarURL         string
	Gender            string
	Phones            []string
	Emails            []string
	Company           string
	Department        string
	Job               string
	Country           string
	Province          string
	City              string
	Signature         string
	RemarkDescription string
	Alias             string
	EnterpriseName    string
	Labels            []string
	IsFriend          bool
	Orphaned          bool
	Pinned            bool
	PinnedAt          *time.Time
	LastActivityAt    *time.Time
	RefCount          int64
	OverriddenFields  []string
	SourceValues      ProfileSourceValues
	ProfileOverrides  *ProfileOverrides
}

// IdentityAggregatedProfile aggregates complete profile attributes across all visible linked accounts for the Overview tab.
type IdentityAggregatedProfile struct {
	Gender            string
	Phones            []string
	Emails            []string
	Company           string
	Department        string
	Job               string
	Country           string
	Province          string
	City              string
	Signature         string
	Remark            string
	RemarkDescription string
	Aliases           []string
	EnterpriseNames   []string
}

// IdentityGroupProfile holds group-specific metadata including the full announcement (rendered in Overview, never in Hero).
type IdentityGroupProfile struct {
	OwnerID                 string
	OwnerName               string
	OwnerURI                string
	MemberCount             int
	Announcement            string
	AnnouncementEditor      string
	AnnouncementPublishTime *time.Time
	Remark                  string
}

// IdentityDetailStats holds the 5 overview metrics displayed in the detail page metric strip.
type IdentityDetailStats struct {
	MessageCount30d        *int64
	MessageCount30dApprox  bool
	MessageCount30dPending bool
	LastActivityAt         *time.Time
	GroupCount             int
	RefCount               int64
	RelationCount          int
}

// IdentityStatsResult wraps lightweight asynchronous 30-day message stats for GET /api/v1/identities/stats.
type IdentityStatsResult struct {
	MessageCount30d       *int64
	MessageCount30dApprox bool
	Coverage              IdentityDetailCoverage
}

// SessionTargetQuery identifies a contact or group target for batch online session resolution.
type SessionTargetQuery struct {
	Kind     string
	SourceID string
}

// SessionTargetKey uniquely indexes a resolved contact or group target within one Channel.
type SessionTargetKey struct {
	Kind     string
	SourceID string
}

// IdentityDetailCoverage reports blind spots such as pending backup indexes, unbacked, live-only, unavailable, or incomplete channels.
type IdentityDetailCoverage struct {
	IndexPending        []base.ChannelID
	UnbackedChannels    []base.ChannelID
	LiveChannels        []base.ChannelID
	UnavailableChannels []base.ChannelID
	IncompleteChannels  []base.ChannelID
}

// IdentityRichDetail is the complete response payload for GET /api/v1/identities/detail.
type IdentityRichDetail struct {
	Details            IdentityDetails
	IsAdmin            bool
	Scope              string
	Person             *PersonView
	Accounts           []IdentityAccountProfile
	AggregatedProfile  *IdentityAggregatedProfile
	GroupProfile       *IdentityGroupProfile
	Stats              IdentityDetailStats
	PendingSuggestions []PersonMergeSuggestion
	DismissedPairs     []PersonLinkExclusion
	Coverage           IdentityDetailCoverage
}

// IdentityGroupItem describes one group membership for a contact identity (friend or group-member stranger).
type IdentityGroupItem struct {
	GroupURI       string
	ChannelID      base.ChannelID
	ChannelType    string
	GroupID        string
	GroupName      string
	AvatarURL      string
	Role           string
	MemberNickName string
	MemberCount    int
	LastActivityAt *time.Time
	ViaAccountURI  string
}

// IdentityGroupsResult wraps paginated group memberships for an identity.
type IdentityGroupsResult struct {
	Items []IdentityGroupItem
	Total int
}

// IdentityMessageItem describes one message returned by cross-session GET /api/v1/identities/messages.
type IdentityMessageItem struct {
	MessageURI    string
	ChannelID     base.ChannelID
	ChannelType   string
	SessionID     string
	SessionName   string
	SessionKind   string
	MessageID     string
	SenderID      string
	SenderName    string
	IsSelf        bool
	Time          time.Time
	Type          string
	Content       string
	SubsessionID  string
	ViaAccountURI string
	HasMedia      bool
}

// IdentityMessagesResult wraps one page of cross-session messages with coverage disclosure.
type IdentityMessagesResult struct {
	Items        []IdentityMessageItem
	HasMoreAfter bool
	AfterCursor  string
	Coverage     IdentityDetailCoverage
}

// IdentitySessionItem describes one direct or group session belonging to an identity.
type IdentitySessionItem struct {
	SessionURI      string
	ChannelID       base.ChannelID
	ChannelType     string
	SessionID       string
	Name            string
	AvatarURL       string
	Kind            string
	LastMessageTime *time.Time
	Content         string
	FromBackup      bool
	ViaAccountURI   string
}

// IdentitySessionsResult wraps sessions for an identity with coverage disclosure.
type IdentitySessionsResult struct {
	Items    []IdentitySessionItem
	Coverage IdentityDetailCoverage
}

// IdentityMessageCursor binds a descending message keyset anchor to the caller's visible member set and filter scope.
type IdentityMessageCursor struct {
	Version       int            `json:"v"`
	TargetURI     string         `json:"u"`
	Scope         string         `json:"s"`
	SessionKind   string         `json:"k"`
	MemberSetHash string         `json:"m"`
	TimeUnixMicro *int64         `json:"t"`
	ChannelID     base.ChannelID `json:"c"`
	ID            string         `json:"i"`
	SessionID     string         `json:"sid"`
	Sig           string         `json:"sig"`
}

// MemberSetHash computes a deterministic 16-hex-char SHA-256 digest of a caller's visible identity URI set.
func MemberSetHash(visibleURIs []string) string {
	sorted := slices.Clone(visibleURIs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\x00")))
	return hex.EncodeToString(sum[:8])
}

func messageCursorMAC(secret []byte, targetURI, scope, sessionKind, memberHash string, timeUnixMicro int64, channelID base.ChannelID, msgID, sessionID string) string {
	mac := hmac.New(sha256.New, secret)
	for _, part := range []string{"1", targetURI, scope, sessionKind, memberHash, strconv.FormatInt(timeUnixMicro, 10), string(channelID), msgID, sessionID} {
		_, _ = mac.Write([]byte(part))
		_, _ = mac.Write([]byte{0})
	}
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// EncodeIdentityMessageCursor serializes a signed, scope-bound descending message cursor.
func EncodeIdentityMessageCursor(secret []byte, targetURI, scope, sessionKind, memberHash string, t time.Time, channelID base.ChannelID, msgID, sessionID string) string {
	us := t.UTC().UnixMicro()
	sig := messageCursorMAC(secret, targetURI, scope, sessionKind, memberHash, us, channelID, msgID, sessionID)
	raw, _ := json.Marshal(IdentityMessageCursor{
		Version:       1,
		TargetURI:     targetURI,
		Scope:         scope,
		SessionKind:   sessionKind,
		MemberSetHash: memberHash,
		TimeUnixMicro: &us,
		ChannelID:     channelID,
		ID:            msgID,
		SessionID:     sessionID,
		Sig:           sig,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeIdentityMessageCursor validates signature, visible-channel membership, and scope bindings on a message cursor.
func DecodeIdentityMessageCursor(secret []byte, raw, targetURI, scope, sessionKind, memberHash string, visibleChannels map[base.ChannelID]bool) (IdentityMessageCursor, error) {
	if len(raw) > 8192 {
		return IdentityMessageCursor{}, errors.ErrInvalidArgument.New("Message cursor exceeds size limit")
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(data) == 0 {
		return IdentityMessageCursor{}, errors.ErrInvalidArgument.New("Invalid message cursor")
	}
	var cur IdentityMessageCursor
	if err := json.Unmarshal(data, &cur, json.RejectUnknownMembers(true)); err != nil ||
		cur.Version != 1 ||
		cur.TargetURI != targetURI ||
		cur.Scope != scope ||
		cur.SessionKind != sessionKind ||
		cur.MemberSetHash != memberHash ||
		cur.TimeUnixMicro == nil ||
		cur.ChannelID.Validate() != nil ||
		!visibleChannels[cur.ChannelID] ||
		!base.ValidKey(cur.ID) ||
		!base.ValidKey(cur.SessionID) ||
		cur.Sig == "" {
		return IdentityMessageCursor{}, errors.ErrInvalidArgument.New("Invalid or mismatched message cursor")
	}
	expected := messageCursorMAC(secret, cur.TargetURI, cur.Scope, cur.SessionKind, cur.MemberSetHash, *cur.TimeUnixMicro, cur.ChannelID, cur.ID, cur.SessionID)
	if !hmac.Equal([]byte(cur.Sig), []byte(expected)) {
		return IdentityMessageCursor{}, errors.ErrInvalidArgument.New("Invalid or mismatched message cursor")
	}
	return cur, nil
}
