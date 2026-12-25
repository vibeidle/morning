package codex

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type fakeDirEntry struct {
	name string
}

func (f fakeDirEntry) Name() string               { return f.name }
func (f fakeDirEntry) IsDir() bool                { return false }
func (f fakeDirEntry) Type() fs.FileMode          { return 0 }
func (f fakeDirEntry) Info() (fs.FileInfo, error) { return nil, nil }

func TestDiscoverDatabasesSkipsWSLUNC(t *testing.T) {
	t.Parallel()
	var readDirCalls atomic.Int32
	wslProvider := NewAt(`\\wsl.localhost\Ubuntu\home\u\.codex`, nil)
	wslProvider.readDir = func(string) ([]os.DirEntry, error) {
		readDirCalls.Add(1)
		return []os.DirEntry{fakeDirEntry{name: "state_5.sqlite"}}, nil
	}
	dbs, err := wslProvider.discoverDatabases()
	if err != nil || dbs != nil {
		t.Fatalf("WSL UNC discoverDatabases() = (%v, %v), want (nil, nil)", dbs, err)
	}
	if readDirCalls.Load() != 0 {
		t.Fatalf("WSL UNC discoverDatabases() invoked readDir %d times, want 0", readDirCalls.Load())
	}

	localRoot := t.TempDir()
	dbPath := filepath.Join(localRoot, "state_5.sqlite")
	if err := os.WriteFile(dbPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	localProvider := NewAt(localRoot, nil)
	localDBs, err := localProvider.discoverDatabases()
	if err != nil || len(localDBs) != 1 || localDBs[0] != dbPath {
		t.Fatalf("local discoverDatabases() = (%v, %v), want [%s]", localDBs, err, dbPath)
	}
}
