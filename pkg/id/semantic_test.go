package id_test

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/id"
)

func TestValidPackageNameAndKey(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{"a", "alpha", "local-todo", "local_todo", "todo2"} {
		if !id.ValidPackageName(valid) {
			t.Errorf("ValidPackageName(%q) = false, want true", valid)
		}
		if !id.ValidPackageKey(valid) {
			t.Errorf("ValidPackageKey(%q) = false, want true", valid)
		}
	}
	for _, invalidPkg := range []string{"", "a.b", "local.todo", ".a", "a.", "A", "1a", "a/b", strings.Repeat("a", 65)} {
		if id.ValidPackageName(invalidPkg) {
			t.Errorf("ValidPackageName(%q) = true, want false", invalidPkg)
		}
	}
	for _, validKey := range []string{"sub.action", "read.todo-list", "a.b.c"} {
		if !id.ValidPackageKey(validKey) {
			t.Errorf("ValidPackageKey(%q) = false, want true", validKey)
		}
		if id.ValidPackageName(validKey) {
			t.Errorf("ValidPackageName(%q) = true, want false", validKey)
		}
	}
	for _, invalidKey := range []string{"", ".a", "A.b", "a/b", strings.Repeat("a", 65)} {
		if id.ValidPackageKey(invalidKey) {
			t.Errorf("ValidPackageKey(%q) = true, want false", invalidKey)
		}
	}
}
