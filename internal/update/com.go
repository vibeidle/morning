package update

import (
	"bytes"
	"os"
	"path/filepath"
)

func ensureCompanionWithLauncher(exe string, launcher []byte, restrictedDirs []string) error {
	if len(launcher) == 0 || exe == "" {
		return nil
	}
	if _, managed := ManagedMarker(exe); managed {
		return nil
	}
	dir := filepath.Dir(exe)
	comPath := filepath.Join(dir, "morning.com")
	existing, readErr := os.ReadFile(comPath)
	if readErr != nil && dirInList(dir, restrictedDirs) {
		return nil
	}
	want := companionPayload(launcher, filepath.Base(exe))
	if readErr == nil && bytes.Equal(existing, want) {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".morning-com-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(want); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ReplaceFile(tmpName, comPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
