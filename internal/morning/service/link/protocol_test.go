package link

import (
	"encoding/base64"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestIdentityBoundary(t *testing.T) {
	t.Parallel()
	raw := `{"id":"mo_01jpw64m90e9zvd2h3x8x2g9h7","name":"测试实例","version":"morning-link/1"}`
	got, err := DecodeIdentity(base64.RawURLEncoding.EncodeToString([]byte(raw)))
	if err != nil || string(got.ID) != "mo_01jpw64m90e9zvd2h3x8x2g9h7" || got.Name != "测试实例" || got.Version != Version {
		t.Fatalf("identity: %+v %v", got, err)
	}
	for _, raw := range []string{`{}`, `{"id":"invalid","name":"a","version":"morning-link/1"}`, `{"id":"mo_01jpw64m90e9zvd2h3x8x2g9h7","name":"a/b","version":"morning-link/1"}`, `{"id":"mo_01jpw64m90e9zvd2h3x8x2g9h7","name":"a","version":"v","extra":1}`} {
		if _, err := DecodeIdentity(base64.RawURLEncoding.EncodeToString([]byte(raw))); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid identity accepted: %s", raw)
		}
	}
	local := Identity{ID: base.NewMorningID(), Name: "local", Version: Version}
	if err := checkIdentity(local, local); !errors.Is(err, errors.ErrConflict) {
		t.Fatal("self link accepted")
	}
	for _, origin := range []string{"ftp://example.com", "http://user:key@example.com", "http://example.com/path", "http://example.com?secret=x", "http://example.com#x"} {
		if _, err := normalizeURL(origin); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("origin accepted: %s", origin)
		}
	}
}
