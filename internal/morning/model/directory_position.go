package model

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// DirectoryPosition preserves the source sort value even after a row is renamed or removed.
func DirectoryPosition(sortName, id string) string {
	raw, _ := json.Marshal([2]string{sortName, id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// ParseDirectoryPosition decodes a local directory position, not a Channel cursor.
func ParseDirectoryPosition(raw string) (string, string, error) {
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	var v []string
	if err != nil || json.Unmarshal(data, &v) != nil || len(v) != 2 || !validText(v[0]) || !base.ValidKey(v[1]) {
		return "", "", errors.ErrInvalidArgument.New("Invalid directory position.")
	}
	return v[0], v[1], nil
}

// ValidDirectoryPosition validates the decoded fields without mistaking the compound position for an ID.
func ValidDirectoryPosition(raw string) bool {
	_, _, err := ParseDirectoryPosition(raw)
	return err == nil
}

type crossDirectoryCursorV1 struct {
	Tier             int            `json:"t"`
	InvActivityScore int64          `json:"s"`
	SortName         string         `json:"n"`
	ChannelID        base.ChannelID `json:"c"`
	Kind             string         `json:"k"`
	SourceID         string         `json:"i"`
}

// CrossDirectoryCursorV2Key holds the all-ASC keyset components for all 4 directory sort modes.
type CrossDirectoryCursorV2Key struct {
	Tier             int            `json:"t,omitempty"`
	InvActivityScore int64          `json:"s,omitempty"`
	ActNull          int            `json:"an,omitempty"`
	ActUnixMicro     int64          `json:"au,omitempty"`
	HasAct           bool           `json:"ha,omitempty"`
	RefCount         int64          `json:"rc,omitempty"`
	SortName         string         `json:"n"`
	ChannelID        base.ChannelID `json:"c"`
	Kind             string         `json:"k"`
	SourceID         string         `json:"i"`
}

type crossDirectoryCursorV2 struct {
	Version  int                       `json:"v"`
	Sort     string                    `json:"sort"`
	Collapse bool                      `json:"collapse"`
	Scope    string                    `json:"scope"`
	Keys     CrossDirectoryCursorV2Key `json:"keys"`
}

// DecodedCrossDirectoryCursor holds a validated v1 or v2 cross-directory cursor.
type DecodedCrossDirectoryCursor struct {
	Version  int
	Sort     string
	Collapse bool
	Scope    string
	Key      CrossDirectoryCursorV2Key
}

// DirectoryCursorScopeHash computes the deterministic 16-hex-char SHA-256 scope binding for a v2 cursor.
func DirectoryCursorScopeHash(f DirectoryFilter) string {
	local := slices.Clone(f.LocalChannelIDs)
	slices.Sort(local)
	local = slices.Compact(local)

	orphan := slices.Clone(f.OrphanChannelIDs)
	slices.Sort(orphan)
	orphan = slices.Compact(orphan)

	labels := slices.Clone(f.Labels)
	slices.Sort(labels)
	labels = slices.Compact(labels)

	payload := struct {
		MatchNote      bool             `json:"a"`
		Local          []base.ChannelID `json:"lc"`
		Orphan         []base.ChannelID `json:"oc"`
		Kind           string           `json:"k"`
		Keyword        string           `json:"q"`
		Labels         []string         `json:"l"`
		IncludeMembers bool             `json:"im"`
		StrangersOnly  bool             `json:"so"`
		FriendsOnly    bool             `json:"fo,omitzero"`
		Recorded       bool             `json:"rc"`
		Archived       bool             `json:"ar"`
		Pinned         bool             `json:"pn"`
		Collapse       bool             `json:"cp"`
		Sort           string           `json:"st"`
		MorningID      base.MorningID   `json:"mi,omitzero"`
		ArchiveReason  string           `json:"ar2,omitzero"`
	}{
		MatchNote:      f.MatchNote,
		Local:          local,
		Orphan:         orphan,
		Kind:           f.Kind,
		Keyword:        strings.TrimSpace(f.Keyword),
		Labels:         labels,
		IncludeMembers: f.IncludeMembers,
		StrangersOnly:  f.StrangersOnly,
		FriendsOnly:    f.FriendsOnly,
		Recorded:       f.Recorded,
		Archived:       f.Archived,
		Pinned:         f.Pinned,
		Collapse:       f.CollapsePersons,
		Sort:           NormalizeDirectorySort(f.Sort),
		MorningID:      f.MorningID,
		ArchiveReason:  f.ArchiveReason,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// CrossDirectoryPosition encodes a legacy v1 6-tuple cursor (used for backward-compatible default uncollapsed tests/clients).
func CrossDirectoryPosition(tier int, invActivityScore int64, sortName string, channelID base.ChannelID, kind, sourceID string) string {
	raw, _ := json.Marshal(crossDirectoryCursorV1{
		Tier:             tier,
		InvActivityScore: invActivityScore,
		SortName:         sortName,
		ChannelID:        channelID,
		Kind:             kind,
		SourceID:         sourceID,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// CrossDirectoryPositionV2 encodes a scope-bound v2 cursor for any sort and collapse mode.
func CrossDirectoryPositionV2(f DirectoryFilter, entry DirectoryEntry) string {
	key := CrossDirectoryCursorV2Key{
		Tier:             entry.Tier,
		InvActivityScore: entry.InvActivityScore,
		RefCount:         entry.RefCount,
		SortName:         entry.SortName,
		ChannelID:        entry.ChannelID,
		Kind:             entry.Kind,
		SourceID:         entry.SourceID,
	}
	if entry.LastActivityAt == nil || entry.LastActivityAt.IsZero() {
		key.ActNull = 1
		key.HasAct = false
	} else {
		key.ActNull = 0
		key.HasAct = true
		key.ActUnixMicro = entry.LastActivityAt.UTC().UnixMicro()
	}
	raw, _ := json.Marshal(crossDirectoryCursorV2{
		Version:  2,
		Sort:     NormalizeDirectorySort(f.Sort),
		Collapse: f.CollapsePersons,
		Scope:    DirectoryCursorScopeHash(f),
		Keys:     key,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// ParseCrossDirectoryPosition decodes a legacy v1 6-tuple cross-channel directory keyset position.
func ParseCrossDirectoryPosition(raw string) (int, int64, string, base.ChannelID, string, string, error) {
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	var v crossDirectoryCursorV1
	if err != nil || json.Unmarshal(data, &v) != nil ||
		v.Tier < 0 || v.Tier > 3 ||
		v.InvActivityScore > 0 ||
		!validText(v.SortName) ||
		v.ChannelID.Validate() != nil ||
		(v.Kind != IdentityKindContact && v.Kind != IdentityKindGroup) ||
		!base.ValidKey(v.SourceID) {
		return 0, 0, "", "", "", "", errors.ErrInvalidArgument.New("Invalid cross-channel directory position.")
	}
	return v.Tier, v.InvActivityScore, v.SortName, v.ChannelID, v.Kind, v.SourceID, nil
}

// DecodeCrossDirectoryCursor decodes either a v2 scope-bound cursor or a legacy v1 cursor (strictly for sort=default && !collapse).
// Shared by HTTP handlers, directory storage, and Agent tools.
func DecodeCrossDirectoryCursor(raw string, expectedFilter DirectoryFilter) (DecodedCrossDirectoryCursor, error) {
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(data) == 0 {
		return DecodedCrossDirectoryCursor{}, errors.ErrInvalidArgument.New("Invalid cross-channel directory position.")
	}
	var probe struct {
		Version int `json:"v"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return DecodedCrossDirectoryCursor{}, errors.ErrInvalidArgument.New("Invalid cross-channel directory position.")
	}
	expectedSort := NormalizeDirectorySort(expectedFilter.Sort)
	if probe.Version == 2 {
		var v2 crossDirectoryCursorV2
		if err := json.Unmarshal(data, &v2); err != nil ||
			v2.Version != 2 ||
			!ValidDirectorySort(v2.Sort) ||
			v2.Sort != expectedSort ||
			v2.Collapse != expectedFilter.CollapsePersons ||
			v2.Scope == "" ||
			v2.Scope != DirectoryCursorScopeHash(expectedFilter) ||
			v2.Keys.Tier < 0 || v2.Keys.Tier > 3 ||
			v2.Keys.InvActivityScore > 0 ||
			!validText(v2.Keys.SortName) ||
			v2.Keys.ChannelID.Validate() != nil ||
			(v2.Keys.Kind != IdentityKindContact && v2.Keys.Kind != IdentityKindGroup) ||
			!base.ValidKey(v2.Keys.SourceID) {
			return DecodedCrossDirectoryCursor{}, errors.ErrInvalidArgument.New("Invalid or expired cross-channel directory cursor.")
		}
		if v2.Keys.ActNull != 0 && v2.Keys.ActNull != 1 {
			return DecodedCrossDirectoryCursor{}, errors.ErrInvalidArgument.New("Invalid cross-channel directory position.")
		}
		return DecodedCrossDirectoryCursor{
			Version:  2,
			Sort:     v2.Sort,
			Collapse: v2.Collapse,
			Scope:    v2.Scope,
			Key:      v2.Keys,
		}, nil
	}
	if probe.Version != 0 {
		return DecodedCrossDirectoryCursor{}, errors.ErrInvalidArgument.New("Unsupported cross-channel directory cursor version.")
	}
	if expectedSort != DirectorySortDefault || expectedFilter.CollapsePersons || expectedFilter.FriendsOnly {
		return DecodedCrossDirectoryCursor{}, errors.ErrInvalidArgument.New("Legacy directory cursor is incompatible with current sort, collapse, or friendsOnly mode.")
	}
	tier, invScore, sortName, chID, kind, sourceID, err := ParseCrossDirectoryPosition(raw)
	if err != nil {
		return DecodedCrossDirectoryCursor{}, err
	}
	return DecodedCrossDirectoryCursor{
		Version:  1,
		Sort:     DirectorySortDefault,
		Collapse: false,
		Key: CrossDirectoryCursorV2Key{
			Tier:             tier,
			InvActivityScore: invScore,
			SortName:         sortName,
			ChannelID:        chID,
			Kind:             kind,
			SourceID:         sourceID,
		},
	}, nil
}

// ValidCrossDirectoryPosition reports whether raw is a syntactically valid v1 or v2 cross-channel directory cursor.
func ValidCrossDirectoryPosition(raw string) bool {
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(data) == 0 {
		return false
	}
	var probe struct {
		Version int `json:"v"`
	}
	if json.Unmarshal(data, &probe) != nil {
		return false
	}
	if probe.Version == 2 {
		var v2 crossDirectoryCursorV2
		return json.Unmarshal(data, &v2) == nil &&
			v2.Version == 2 &&
			ValidDirectorySort(v2.Sort) &&
			v2.Sort != "" &&
			v2.Scope != "" &&
			v2.Keys.Tier >= 0 && v2.Keys.Tier <= 3 &&
			v2.Keys.InvActivityScore <= 0 &&
			(v2.Keys.ActNull == 0 || v2.Keys.ActNull == 1) &&
			validText(v2.Keys.SortName) &&
			v2.Keys.ChannelID.Validate() == nil &&
			(v2.Keys.Kind == IdentityKindContact || v2.Keys.Kind == IdentityKindGroup) &&
			base.ValidKey(v2.Keys.SourceID)
	}
	if probe.Version != 0 {
		return false
	}
	_, _, _, _, _, _, err = ParseCrossDirectoryPosition(raw)
	return err == nil
}

// CursorLastActivity returns the UTC time encoded in a v2 cursor key (zero time when ActNull==1).
func (k CrossDirectoryCursorV2Key) CursorLastActivity() time.Time {
	if k.ActNull == 1 || !k.HasAct {
		return time.Time{}
	}
	return time.UnixMicro(k.ActUnixMicro).UTC()
}
