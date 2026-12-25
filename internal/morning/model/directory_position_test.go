package model_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func legacyScopeHashWithoutFriendsOnly(f model.DirectoryFilter) string {
	local := slices.Clone(f.LocalChannelIDs)
	slices.Sort(local)
	orphan := slices.Clone(f.OrphanChannelIDs)
	slices.Sort(orphan)
	labels := slices.Clone(f.Labels)
	slices.Sort(labels)
	payload := struct {
		MatchNote      bool             `json:"a"`
		Local          []base.ChannelID `json:"lc"`
		Orphan         []base.ChannelID `json:"oc"`
		Kind           string           `json:"k"`
		Keyword        string           `json:"q"`
		Labels         []string         `json:"l"`
		IncludeMembers bool             `json:"im"`
		StrangersOnly  bool             `json:"so"`
		Recorded       bool             `json:"rc"`
		Archived       bool             `json:"ar"`
		Pinned         bool             `json:"pn"`
		Collapse       bool             `json:"cp"`
		Sort           string           `json:"st"`
	}{
		MatchNote:      f.MatchNote,
		Local:          local,
		Orphan:         orphan,
		Kind:           f.Kind,
		Keyword:        strings.TrimSpace(f.Keyword),
		Labels:         labels,
		IncludeMembers: f.IncludeMembers,
		StrangersOnly:  f.StrangersOnly,
		Recorded:       f.Recorded,
		Archived:       f.Archived,
		Pinned:         f.Pinned,
		Collapse:       f.CollapsePersons,
		Sort:           model.NormalizeDirectorySort(f.Sort),
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func TestDirectoryCursorFriendsOnlyBackwardCompatibility(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("ch_0000000000e008000000000001")
	baseFilter := model.DirectoryFilter{
		LocalChannelIDs:  []base.ChannelID{chID},
		OrphanChannelIDs: []base.ChannelID{chID},
		Kind:             model.IdentityKindContact,
		IncludeMembers:   true,
		CollapsePersons:  true,
		MatchNote:        true,
		Sort:             model.DirectorySortActivity,
	}

	wantLegacyHash := legacyScopeHashWithoutFriendsOnly(baseFilter)
	gotHash := model.DirectoryCursorScopeHash(baseFilter)
	if gotHash != wantLegacyHash {
		t.Fatalf("DirectoryCursorScopeHash(friendsOnly=false) = %q, want legacy hash %q", gotHash, wantLegacyHash)
	}

	preUpgradeV2Payload, err := json.Marshal(struct {
		Version  int                             `json:"v"`
		Sort     string                          `json:"sort"`
		Collapse bool                            `json:"collapse"`
		Scope    string                          `json:"scope"`
		Keys     model.CrossDirectoryCursorV2Key `json:"keys"`
	}{
		Version:  2,
		Sort:     model.DirectorySortActivity,
		Collapse: true,
		Scope:    wantLegacyHash,
		Keys: model.CrossDirectoryCursorV2Key{
			Tier:      1,
			SortName:  "alice",
			ChannelID: chID,
			Kind:      model.IdentityKindContact,
			SourceID:  "alice_1",
			ActNull:   1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	preUpgradeV2 := base64.RawURLEncoding.EncodeToString(preUpgradeV2Payload)

	dec, err := model.DecodeCrossDirectoryCursor(preUpgradeV2, baseFilter)
	if err != nil {
		t.Fatalf("expected pre-upgrade v2 cursor to decode when friendsOnly=false, got %v", err)
	}
	if dec.Version != 2 || dec.Key.SourceID != "alice_1" {
		t.Fatalf("unexpected decoded v2 cursor: %+v", dec)
	}

	friendsFilter := baseFilter
	friendsFilter.FriendsOnly = true
	if model.DirectoryCursorScopeHash(friendsFilter) == wantLegacyHash {
		t.Fatalf("expected friendsOnly=true to produce distinct scope hash")
	}
	if _, err := model.DecodeCrossDirectoryCursor(preUpgradeV2, friendsFilter); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected friendsOnly=true to reject pre-upgrade v2 cursor, got %v", err)
	}

	legacyV1 := model.CrossDirectoryPosition(1, -10, "alice", chID, model.IdentityKindContact, "alice_1")
	defaultUncollapsed := model.DirectoryFilter{
		LocalChannelIDs: []base.ChannelID{chID},
		Sort:            model.DirectorySortDefault,
		CollapsePersons: false,
	}
	if _, err := model.DecodeCrossDirectoryCursor(legacyV1, defaultUncollapsed); err != nil {
		t.Fatalf("expected legacy v1 cursor to decode for default uncollapsed non-friends filter, got %v", err)
	}
	friendsDefaultUncollapsed := defaultUncollapsed
	friendsDefaultUncollapsed.FriendsOnly = true
	if _, err := model.DecodeCrossDirectoryCursor(legacyV1, friendsDefaultUncollapsed); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected friendsOnly=true to reject legacy v1 cursor, got %v", err)
	}
}
