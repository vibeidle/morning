package empty

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestEmptyStorageSentinelCompatibility(t *testing.T) {
	t.Parallel()
	s, err := New("empty-id", "empty-info")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ops := []struct {
		name string
		call func() error
	}{
		{"Upload", func() error { return s.Upload(ctx, "obj", "text/plain", strings.NewReader("x")) }},
		{"Delete", func() error { return s.Delete(ctx, "obj") }},
		{"Exist", func() error { _, err := s.Exist(ctx, "obj"); return err }},
		{"DownloadURL", func() error { _, err := s.DownloadURL(ctx, "obj", 60); return err }},
		{"UploadPresignURL", func() error { _, err := s.UploadPresignURL(ctx, "obj", 60); return err }},
		{"Stat", func() error { _, _, err := s.Stat(ctx, "obj"); return err }},
	}
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			got := op.call()
			for _, tc := range []struct {
				label string
				err   error
			}{
				{"direct", got},
				{"wrapped", errors.Wrap(got, "storage op")},
			} {
				if !errors.Is(tc.err, errors.ErrUnavailable) {
					t.Errorf("%s: errors.Is(ErrUnavailable) = false, got %v", tc.label, tc.err)
				}
				if !errors.Is(tc.err, errNotConfigured) {
					t.Errorf("%s: errors.Is(errNotConfigured) = false, got %v", tc.label, tc.err)
				}
				report := errors.Describe(tc.err)
				if report.Code != "common.unavailable" || report.Kind != errors.Unavailable || report.Message != "Service is unavailable" || report.Detail != "storage not configured" {
					t.Errorf("%s: unexpected report: %+v", tc.label, report)
				}
				stack := errors.Stack(tc.err)
				if len(stack) == 0 {
					t.Errorf("%s: expected runtime stack for Unavailable error", tc.label)
				}
				for _, frame := range stack {
					if strings.Contains(frame, ".init") {
						t.Errorf("%s: captured init() stack frame: %s", tc.label, frame)
					}
				}
			}
		})
	}
}
