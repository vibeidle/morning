package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"strconv"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	IdentityContentKindAll        = "all"
	IdentityContentKindDocument   = "document"
	IdentityContentKindTableRow   = "table_row"
	IdentityContentKindChat       = "chat"
	IdentityContentKindRun        = "run"
	IdentityContentKindAutomation = "automation"
	IdentityContentKindFile       = "file"
)

// ValidIdentityContentKind reports whether kind is empty or a valid /identities/content kind filter.
func ValidIdentityContentKind(kind string) bool {
	switch strings.TrimSpace(kind) {
	case "", IdentityContentKindAll, IdentityContentKindDocument, IdentityContentKindTableRow,
		IdentityContentKindChat, IdentityContentKindRun, IdentityContentKindAutomation, IdentityContentKindFile:
		return true
	default:
		return false
	}
}

// IdentityContentQuery specifies parameters for GET /api/v1/identities/content.
type IdentityContentQuery struct {
	URI     string
	Scope   string
	Kind    string
	Keyword string
	After   string
	Limit   int
}

// IdentityContentCounts reports per-category deduplicated counts across the 6 content sources.
type IdentityContentCounts struct {
	All        int
	Document   int
	TableRow   int
	Chat       int
	Run        int
	Automation int
	File       int
}

// IdentityContentCoverage discloses backup and index blind spots affecting /identities/content.
type IdentityContentCoverage struct {
	IndexPending           []base.ChannelID
	UnbackedChannels       []base.ChannelID
	UnknownSessionBindings []base.ChannelID
}

// IdentityContentItem is one unified, deduplicated cross-module content entry linked to an identity.
type IdentityContentItem struct {
	Kind              string
	ResourceKey       string
	Title             string
	Subtitle          string
	Summary           string
	UpdatedAt         time.Time
	ViaAccountURIs    []string
	NodeID            base.WorkspaceNodeID
	Path              string
	RowID             base.WorkspaceRowID
	FieldNames        []string
	PreviewFields     []IdentityReferencePreviewField
	SourceMessageURI  string
	ChatSessionID     string
	RunID             base.RunID
	RunStatus         string
	AutomationID      base.TaskID
	AutomationTrigger string
	AutomationEnabled *bool
	FileURL           string
	FileName          string
	FileMIMEType      string
	FileSize          int64
	ChannelID         base.ChannelID
	Reference         string
}

// IdentityContentResult wraps one page of cross-module content items with counts and coverage disclosure.
type IdentityContentResult struct {
	Scope         string
	Items         []IdentityContentItem
	Counts        IdentityContentCounts
	UnscopedCount int
	HasMoreAfter  bool
	AfterCursor   string
	Coverage      IdentityContentCoverage
}

// IdentityContentCursor binds a descending content keyset anchor to the caller's visible member set and filter scope.
type IdentityContentCursor struct {
	Version        int    `json:"v"`
	TargetURI      string `json:"u"`
	Scope          string `json:"s"`
	Kind           string `json:"k"`
	KeywordHash    string `json:"kw"`
	MemberSetHash  string `json:"m"`
	IsAdmin        bool   `json:"a"`
	CanWorkspace   bool   `json:"w"`
	UpdatedUnixMic *int64 `json:"t"`
	ItemKind       string `json:"ik"`
	ResourceKey    string `json:"rk"`
	Sig            string `json:"sig"`
}

func contentKeywordHash(keyword string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(keyword))))
	return hex.EncodeToString(sum[:8])
}

func contentCursorMAC(secret []byte, targetURI, scope, kind, kwHash, memberHash string, isAdmin, canWorkspace bool, updatedUs int64, itemKind, resourceKey string) string {
	mac := hmac.New(sha256.New, secret)
	for _, part := range []string{
		"1", targetURI, scope, kind, kwHash, memberHash,
		strconv.FormatBool(isAdmin), strconv.FormatBool(canWorkspace),
		strconv.FormatInt(updatedUs, 10), itemKind, resourceKey,
	} {
		_, _ = mac.Write([]byte(part))
		_, _ = mac.Write([]byte{0})
	}
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// EncodeIdentityContentCursor serializes a signed, scope-bound descending content cursor.
func EncodeIdentityContentCursor(secret []byte, targetURI, scope, kind, keyword, memberHash string, isAdmin, canWorkspace bool, updatedAt time.Time, itemKind, resourceKey string) string {
	us := updatedAt.UTC().UnixMicro()
	kwHash := contentKeywordHash(keyword)
	sig := contentCursorMAC(secret, targetURI, scope, kind, kwHash, memberHash, isAdmin, canWorkspace, us, itemKind, resourceKey)
	raw, _ := json.Marshal(IdentityContentCursor{
		Version:        1,
		TargetURI:      targetURI,
		Scope:          scope,
		Kind:           kind,
		KeywordHash:    kwHash,
		MemberSetHash:  memberHash,
		IsAdmin:        isAdmin,
		CanWorkspace:   canWorkspace,
		UpdatedUnixMic: &us,
		ItemKind:       itemKind,
		ResourceKey:    resourceKey,
		Sig:            sig,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeIdentityContentCursor validates and decodes a content cursor against the current query scope and permissions.
func DecodeIdentityContentCursor(secret []byte, token, targetURI, scope, kind, keyword, memberHash string, isAdmin, canWorkspace bool) (IdentityContentCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return IdentityContentCursor{}, errors.ErrInvalidArgument.New("Invalid content cursor")
	}
	var c IdentityContentCursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return IdentityContentCursor{}, errors.ErrInvalidArgument.New("Invalid content cursor")
	}
	kwHash := contentKeywordHash(keyword)
	if c.Version != 1 || c.TargetURI != targetURI || c.Scope != scope || c.Kind != kind ||
		c.KeywordHash != kwHash || c.MemberSetHash != memberHash ||
		c.IsAdmin != isAdmin || c.CanWorkspace != canWorkspace ||
		c.UpdatedUnixMic == nil || c.ItemKind == "" || c.ResourceKey == "" {
		return IdentityContentCursor{}, errors.ErrInvalidArgument.New("Invalid content cursor")
	}
	expected := contentCursorMAC(secret, targetURI, scope, kind, kwHash, memberHash, isAdmin, canWorkspace, *c.UpdatedUnixMic, c.ItemKind, c.ResourceKey)
	if !hmac.Equal([]byte(c.Sig), []byte(expected)) {
		return IdentityContentCursor{}, errors.ErrInvalidArgument.New("Invalid content cursor")
	}
	return c, nil
}
