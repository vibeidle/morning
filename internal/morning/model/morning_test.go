package model

import (
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestInstanceAliasRules(t *testing.T) {
	t.Parallel()
	for _, alias := range []string{"", "nas", "实例一", strings.Repeat("x", 1024)} {
		if !ValidAlias(alias) {
			t.Fatalf("alias rejected: %q", alias)
		}
	}
	for _, alias := range []string{" ", "a/b", "a\x00b", string(base.NewMorningID()), string(base.NewChannelID()), strings.Repeat("x", 1025), string([]byte{0xff})} {
		if ValidAlias(alias) {
			t.Fatalf("alias accepted: %q", alias)
		}
	}
	if ValidReferenceName("") || !ValidReferenceName("laptop") {
		t.Fatal("instance name rules changed")
	}
}
