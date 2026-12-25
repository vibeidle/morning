package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestParseChannelUIManifestAcceptsTheContract(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 64)
	bundleSHA := strings.Repeat("c", 64)
	docRef := "media://" + string(base.NewFileID())
	assetRef := "media://" + string(base.NewFileID()) + "/model.wasm"
	for _, raw := range []string{
		`{}`,
		`{"builtinView":"conversation"}`,
		`{"builtinView":"agent-turn"}`,
		`{"futureTopField":true,"builtinView":"conversation"}`,
		`{"ui":{"document":"` + docRef + `","sha256":"` + sha + `","bridge":1}}`,
		`{"ui":{"document":"` + docRef + `","sha256":"` + sha + `","bridge":1,"header":"view"}}`,
		`{"ui":{"document":"` + docRef + `","sha256":"` + sha + `","bridge":1,"futureField":"ignored","capabilities":{"media":true,"futureCap":true}}}`,
		`{"builtinView":"conversation","ui":{"document":"` + docRef + `","sha256":"` + sha + `","bundle":true,"bundleSHA256":"` + bundleSHA + `","bridge":1,"title":"Board","icon":"chart","header":"view","assets":{"assets/app.js":{"ref":"` + assetRef + `","sha256":"` + sha + `"}},"capabilities":{"worker":true,"wasm":true,"media":true}}}`,
	} {
		manifest, err := ParseChannelUIManifest(jsontext.Value(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if strings.Contains(raw, `"ui"`) && (manifest.UI == nil || manifest.UI.SHA256 != sha) {
			t.Fatalf("%s decoded as %+v", raw, manifest)
		}
	}
}

func TestParseChannelUIManifestRejectsInvalidDeclarations(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 64)
	docRef := "media://" + string(base.NewFileID())
	assetRef := "media://" + string(base.NewFileID())
	ui := func(member string) string {
		return `{"ui":{"document":"` + docRef + `","sha256":"` + sha + `","bridge":1` + member + `}}`
	}
	var manyAssets strings.Builder
	for index := range 257 {
		if index > 0 {
			manyAssets.WriteByte(',')
		}
		fmt.Fprintf(&manyAssets, `"a%d":{"ref":"%s","sha256":"%s"}`, index, assetRef, sha)
	}
	for name, raw := range map[string]string{
		"builtin view":             `{"builtinView":"chat"}`,
		"bridge version":           `{"ui":{"document":"` + docRef + `","sha256":"` + sha + `","bridge":2}}`,
		"missing bridge":           `{"ui":{"document":"` + docRef + `","sha256":"` + sha + `"}}`,
		"bundle missing bundleSHA": ui(`,"bundle":true`),
		"bundle invalid bundleSHA": ui(`,"bundle":true,"bundleSHA256":"short"`),
		"bundle traversal asset":   ui(`,"bundle":true,"bundleSHA256":"` + sha + `","assets":{"../evil.js":{"ref":"` + assetRef + `","sha256":"` + sha + `"}}`),
		"http document":            `{"ui":{"document":"https://example.com/a.html","sha256":"` + sha + `","bridge":1}}`,
		"files document":           `{"ui":{"document":"/files/file_1","sha256":"` + sha + `","bridge":1}}`,
		"empty media":              `{"ui":{"document":"media://","sha256":"` + sha + `","bridge":1}}`,
		"non-uuid file ref":        `{"ui":{"document":"media://file_1","sha256":"` + sha + `","bridge":1}}`,
		"bare name ref":            `{"ui":{"document":"media://doc","sha256":"` + sha + `","bridge":1}}`,
		"non-uuid asset ref":       ui(`,"assets":{"a":{"ref":"media://asset","sha256":"` + sha + `"}}`),
		"uppercase digest":         `{"ui":{"document":"` + docRef + `","sha256":"` + strings.ToUpper(sha) + `","bridge":1}}`,
		"short digest":             `{"ui":{"document":"` + docRef + `","sha256":"` + sha[:63] + `","bridge":1}}`,
		"non-hex digest":           `{"ui":{"document":"` + docRef + `","sha256":"` + strings.Repeat("g", 64) + `","bridge":1}}`,
		"long title":               ui(`,"title":"` + strings.Repeat("t", 257) + `"`),
		"asset without hash":       ui(`,"assets":{"a":{"ref":"` + assetRef + `"}}`),
		"asset http ref":           ui(`,"assets":{"a":{"ref":"http://x","sha256":"` + sha + `"}}`),
		"empty asset name":         ui(`,"assets":{"":{"ref":"` + assetRef + `","sha256":"` + sha + `"}}`),
		"too many assets":          ui(`,"assets":{` + manyAssets.String() + `}`),
		"invalid header":           ui(`,"header":"host"`),
		"not an object":            `[]`,
		"document with space":      `{"ui":{"document":"media://file 1","sha256":"` + sha + `","bridge":1}}`,
	} {
		if manifest, err := ParseChannelUIManifest(jsontext.Value(raw)); err == nil || !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("%s accepted: %+v %v", name, manifest, err)
		}
	}
}

func TestChannelDecodeUIManifestTreatsNullAsNone(t *testing.T) {
	t.Parallel()
	if manifest, err := (Channel{}).DecodeUIManifest(); manifest != nil || err != nil {
		t.Fatalf("NULL column decoded as %+v %v", manifest, err)
	}
}

func TestChannelUIManifestMatchesSDKContract(t *testing.T) {
	t.Parallel()
	if ChannelUIHeaderView != channelmodel.CustomUIHeaderView {
		t.Fatalf("ChannelUIHeaderView = %q, want SDK CustomUIHeaderView %q", ChannelUIHeaderView, channelmodel.CustomUIHeaderView)
	}
	sha := strings.Repeat("b", 64)
	bundleSHA := strings.Repeat("d", 64)
	docRef := "media://" + string(base.NewFileID())
	assetRef := "media://" + string(base.NewFileID()) + "/worker.wasm"
	sdkManifest := channelmodel.UIManifest{
		BuiltinView: BuiltinViewConversation,
		UI: &channelmodel.CustomUI{
			Document:     docRef,
			SHA256:       sha,
			Bundle:       true,
			BundleSHA256: bundleSHA,
			Bridge:       1,
			Title:        "Board",
			Icon:         "chart",
			Header:       channelmodel.CustomUIHeaderView,
			Assets: map[string]channelmodel.UIAsset{
				"worker.wasm": {Ref: assetRef, SHA256: sha},
			},
			Capabilities: &channelmodel.UICapabilities{Worker: true, WASM: true, Media: true},
		},
	}
	raw, err := json.Marshal(sdkManifest)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseChannelUIManifest(raw)
	if err != nil {
		t.Fatalf("ParseChannelUIManifest(SDK wire JSON) failed: %v", err)
	}
	if got.BuiltinView != sdkManifest.BuiltinView ||
		got.UI == nil ||
		got.UI.Document != docRef ||
		got.UI.SHA256 != sha ||
		!got.UI.Bundle ||
		got.UI.BundleSHA256 != bundleSHA ||
		got.UI.ViewSHA256() != bundleSHA ||
		got.UI.Bridge != 1 ||
		got.UI.Title != "Board" ||
		got.UI.Icon != "chart" ||
		got.UI.Header != ChannelUIHeaderView ||
		got.UI.Assets["worker.wasm"] != (ChannelUIAsset{Ref: assetRef, SHA256: sha}) ||
		got.UI.Capabilities == nil || !got.UI.Capabilities.Worker || !got.UI.Capabilities.WASM || !got.UI.Capabilities.Media {
		t.Fatalf("SDK UIManifest wire round-trip mismatch: %+v", got)
	}
}
