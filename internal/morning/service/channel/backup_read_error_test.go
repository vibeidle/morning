package channel

import (
	"fmt"
	"os"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestBackupReadErrorKeepsOfflineCause(t *testing.T) {
	t.Parallel()
	cause := errors.ErrUnavailable.New("Source disconnected.")
	for _, missing := range []error{errors.ErrNotFound, gorm.ErrRecordNotFound, fmt.Errorf("open copy: %w", os.ErrNotExist)} {
		got := backupReadError(missing, cause)
		if !errors.Is(got, errors.ErrUnavailable) || !errors.Is(got, cause) || errors.Is(got, errors.ErrNotFound) {
			t.Fatalf("missing %v: %v", missing, got)
		}
	}
	for _, failure := range []error{nil, errors.ErrInternal.New("Backup read failed."), errors.ErrPermissionDenied, errors.ErrConflict} {
		if got := backupReadError(failure, cause); got != failure {
			t.Fatalf("changed backup failure %v to %v", failure, got)
		}
	}
}
