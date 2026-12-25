package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var releaseVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func parseVersion(tag string) ([]string, error) {
	v := releaseVersion.FindStringSubmatch(tag)
	if v != nil {
		return v[1:], nil
	}
	return nil, fmt.Errorf("%q must be a vX.Y.Z release tag without suffixes", tag)
}

// Numeric identifiers have no leading zeroes; length avoids fixed-width overflow.
func compareNumber(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

func compareVersion(a, b []string) int {
	for i := range 3 {
		if n := compareNumber(a[i], b[i]); n != 0 {
			return n
		}
	}
	return 0
}

func (o *operation) checkDirection() error {
	if o.target == "" || o.target == o.rec.OldVersion {
		return errors.New("target is empty or already installed; use rollback with the original upgrade's -record for a version rollback")
	}
	if o.localArtifacts == "" {
		current, err := parseVersion(o.rec.OldVersion)
		if err != nil {
			return err
		}
		target, err := parseVersion(o.target)
		if err != nil {
			return err
		}
		if compareVersion(target, current) <= 0 {
			return errors.New("upgrade requires a newer vX.Y.Z version; use rollback with the original upgrade's -record for a version rollback")
		}
		return nil
	}
	entries, err := os.ReadDir(o.cfg.State)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "upgrade-") {
			continue
		}
		path := filepath.Join(o.cfg.State, entry.Name(), "record.json")
		var previous record
		if err := readJSON(path, &previous); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("read drill history: %w", err)
		}
		if previous.ConfigHash == o.rec.ConfigHash && previous.NewVersion == o.rec.OldVersion && previous.OldVersion == o.target {
			return fmt.Errorf("known drill downgrade refused; use rollback with a matching -record (history: %q)", path)
		}
	}
	return nil
}
