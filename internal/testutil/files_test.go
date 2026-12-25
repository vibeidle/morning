package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDenyReadRestoresFixture(t *testing.T) {
	t.Parallel()
	for _, directory := range []bool{false, true} {
		root := t.TempDir()
		path := filepath.Join(root, "source")
		if directory {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "child"), []byte("retained child"), 0600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte("retained bytes"), 0600); err != nil {
			t.Fatal(err)
		}
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		restore := DenyRead(t, path)
		if directory {
			if _, err := os.ReadDir(path); !os.IsPermission(err) {
				t.Fatalf("directory denial = %v, want permission error", err)
			}
			if _, err := os.ReadFile(filepath.Join(path, "child")); !os.IsPermission(err) {
				t.Fatalf("child denial = %v, want permission error", err)
			}
		} else if _, err := os.ReadFile(path); !os.IsPermission(err) {
			t.Fatalf("file denial = %v, want permission error", err)
		}
		restore()
		after, err := os.Stat(path)
		if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || before.Mode() != after.Mode() {
			t.Fatalf("read denial changed source metadata: %v %v", after, err)
		}
		if directory {
			if _, err := os.ReadDir(path); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(path, "child")); err != nil || string(data) != "retained child" {
				t.Fatalf("restore lost child: %q %v", data, err)
			}
		} else if data, err := os.ReadFile(path); err != nil || string(data) != "retained bytes" {
			t.Fatalf("restore lost source: %q %v", data, err)
		}
	}
}

func TestDenyWriteRestoresFixture(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	restore := DenyWrite(t, dir)
	probe, err := os.CreateTemp(dir, ".probe-*")
	if err == nil {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		t.Fatal("directory remained writable after DenyWrite")
	}
	restore()
	probe, err = os.CreateTemp(dir, ".probe-*")
	if err != nil {
		t.Fatalf("directory not writable after restore: %v", err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
}
