package db

import (
	"bufio"
	"context"
	stderrors "errors"
	"os"
	"slices"
	"testing"
)

// TestSyncDiskSort uses small chunks to force more than one merge round.
func TestSyncDiskSort(t *testing.T) {
	t.Parallel()
	sorter := newNDJSONExternalSorter(t.Context(), "morning-sort-test-", 16)
	defer sorter.Abort()
	keys := []string{"中", "a", "A", "ä", "01", "a", "groups\x00room/a\x00member%"}
	for _, key := range keys {
		if err := sorter.Add(key, struct {
			ID string `json:"id"`
		}{key}); err != nil {
			t.Fatal(err)
		}
	}
	runs := slices.Clone(sorter.runs)
	path, err := sorter.Finish()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	for _, p := range runs {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal("temporary run not removed", p, err)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	var got []string
	for {
		row, err := readNDJSONRunRecord(reader)
		if err != nil {
			t.Fatal(err)
		}
		if !row.ok {
			break
		}
		got = append(got, row.key)
	}
	slices.Sort(keys)
	if !slices.Equal(got, keys) {
		t.Fatal(got, keys)
	}
}

func TestSyncDiskSortCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sorter := newNDJSONExternalSorter(ctx, "morning-sort-test-", 1)
	defer sorter.Abort()
	for _, id := range []string{"b", "a"} {
		if err := sorter.Add(id, struct {
			ID string `json:"id"`
		}{id}); err != nil {
			t.Fatal(err)
		}
	}
	paths := slices.Clone(sorter.runs)
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("run absent before cancellation: %v", err)
		}
	}
	cancel()
	if _, err := sorter.Finish(); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("canceled merge error = %v, want context.Canceled", err)
	}
	for _, p := range paths {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal("canceled merge leaked run", p, err)
		}
	}
}
