//go:build windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vibeidle/morning/internal/update"
)

func TestWindowsUpgradePrimitives(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	lockPath := filepath.Join(dir, "upgrade.lock")
	first, err := lock(lockPath)
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	if second, err := lock(lockPath); err == nil {
		second.Close()
		first.Close()
		t.Fatal("concurrent Windows upgrade lock accepted")
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first lock: %v", err)
	}
	third, err := lock(lockPath)
	if err != nil {
		t.Fatalf("reacquire Windows lock after close: %v", err)
	}
	_ = third.Close()

	if err := freeSpace(dir, 1); err != nil {
		t.Fatalf("freeSpace(1): %v", err)
	}
	if err := freeSpace(dir, ^uint64(0)); err == nil {
		t.Fatal("freeSpace accepted impossibly large requirement")
	}

	assetName := update.AssetName(runtime.GOOS, runtime.GOARCH)
	if filepath.Ext(assetName) != ".exe" {
		t.Fatalf("Windows asset name %q missing .exe extension", assetName)
	}

	opDir := filepath.Join(dir, "op")
	if err := os.MkdirAll(opDir, 0755); err != nil {
		t.Fatal(err)
	}
	targetBin := filepath.Join(dir, "morning.exe")
	writeTest(t, targetBin, "old-exe")
	writeTest(t, filepath.Join(opDir, assetName), "new-exe")
	writeTest(t, filepath.Join(opDir, "previous-binary"), "old-exe")

	op := &operation{
		cfg: config{Mode: "binary", Binary: targetBin},
		dir: opDir,
	}
	if err := op.install(false); err != nil {
		t.Fatalf("install(false): %v", err)
	}
	if got := readEntryFile(t, targetBin); got != "new-exe" {
		t.Fatalf("installed binary = %q, want new-exe", got)
	}
	if err := op.install(true); err != nil {
		t.Fatalf("install(true): %v", err)
	}
	if got := readEntryFile(t, targetBin); got != "old-exe" {
		t.Fatalf("rolled back binary = %q, want old-exe", got)
	}
}
