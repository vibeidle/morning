package model

import (
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestNormalizeChatPermissionMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"", ChatPermissionStandard, false},
		{ChatPermissionReadOnly, ChatPermissionReadOnly, false},
		{ChatPermissionStandard, ChatPermissionStandard, false},
		{ChatPermissionFullAccess, ChatPermissionFullAccess, false},
		{"STANDARD", "", true},
		{"admin", "", true},
		{"read-only", "", true},
	} {
		got, err := NormalizeChatPermissionMode(tc.raw)
		if tc.wantErr {
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Errorf("NormalizeChatPermissionMode(%q) err = %v, want ErrInvalidArgument", tc.raw, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("NormalizeChatPermissionMode(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}
}
