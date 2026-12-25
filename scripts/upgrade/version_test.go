package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUpgradeDirection runs serially because it sets PATH.
func TestUpgradeDirection(t *testing.T) {
	requireUpgrade(t)
	requireIntegration(t)
	for _, tc := range []struct {
		current, target string
		allowed         bool
	}{
		{"v0.0.1", "v0.0.2", true},
		{"v0.0.2", "v0.0.1", false},
		{"v0.0.1", "v0.0.1", false},
		{"v0.0.9", "v0.0.10", true},
		{"v0.10.0", "v0.2.0", false},
		{"v9.9.9", "v10.0.0", true},
		{"v999999999999999999999.0.0", "v1000000000000000000000.0.0", true},
		{"v0.0.1", "v0.0.2-rc.1", false},
		{"v0.0.1", "v0.0.02", false},
		{"v0.0.1", "v0.0.2.1", false},
		{"v0.0.1", "v0.0.2+build.1", false},
		{"v0.0.1", "latest", false},
		{"drill-commit", "v0.0.2", false},
	} {
		t.Run(tc.current+"_to_"+tc.target, func(t *testing.T) {
			assets := releaseFixtureFor(t, tc.target, "windows", "amd64")
			bin := t.TempDir()
			boundary := filepath.Join(t.TempDir(), "downloads")
			writeTest(t, filepath.Join(bin, "curl"), `#!/bin/sh
set -eu
echo download >> "$DOWNLOAD_LOG"
while [ "$1" != '--output' ]; do shift; done
cp "$RELEASE_FIXTURE/${3##*/}" "$2"
`)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("DOWNLOAD_LOG", boundary)
			t.Setenv("RELEASE_FIXTURE", assets)
			o := operation{cfg: config{Mode: "binary"}, dir: t.TempDir(), target: tc.target, goos: "windows", goarch: "amd64", rec: record{OldVersion: tc.current}}
			err := o.prepare(t.Context())
			if (err == nil) != tc.allowed {
				t.Fatalf("upgrade direction allowed=%v: %v", tc.allowed, err)
			}
			_, statErr := os.Stat(boundary)
			if tc.allowed && statErr != nil || !tc.allowed && !os.IsNotExist(statErr) {
				t.Fatalf("download boundary allowed=%v: %v", tc.allowed, statErr)
			}
			if tc.current == "v0.0.2" && !strings.Contains(err.Error(), "-record") {
				t.Fatalf("downgrade missing rollback guidance: %v", err)
			}
		})
	}
}

func TestDrillUpgradeDirection(t *testing.T) {
	requireUpgrade(t)
	t.Parallel()
	requireIntegration(t)
	for _, tc := range []struct {
		name, current, target, hash string
		allowed                     bool
	}{
		{"forward", "drill-old", "drill-new", "this-config", true},
		{"known-reverse", "drill-new", "drill-old", "this-config", false},
		{"unrelated-config", "drill-new", "drill-old", "another-config", true},
		{"new-commit", "drill-new", "drill-next", "this-config", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			history := filepath.Join(state, "upgrade-previous")
			if err := os.Mkdir(history, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(history, "record.json")
			if err := writeJSON(path, record{ConfigHash: tc.hash, OldVersion: "drill-old", NewVersion: "drill-new", Phase: "rolled-back"}); err != nil {
				t.Fatal(err)
			}
			o := operation{cfg: config{Mode: "binary", State: state}, dir: t.TempDir(), target: tc.target, localArtifacts: releaseFixture(t, tc.target), rec: record{ConfigHash: "this-config", OldVersion: tc.current}}
			err := o.prepare(t.Context())
			if (err == nil) != tc.allowed {
				t.Fatalf("drill direction allowed=%v: %v", tc.allowed, err)
			}
			if !tc.allowed && (!strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "rollback")) {
				t.Fatalf("missing recorded rollback guidance: %v", err)
			}
		})
	}
}
