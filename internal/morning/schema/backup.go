package schema

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	stderrors "errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database/sqlite"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	// ManifestFormat identifies the JSON schema of pre-migration backup manifests.
	ManifestFormat = "morning-schema-backup/v1"

	backupTimeLayout = "20060102T150405.000Z"
	maxRetainedGroup = 3
)

var backupDirPattern = regexp.MustCompile(`^schema-v(\d+)-to-v(\d+)-(\d{8}T\d{6}\.\d{3}Z)$`)

// vacuumSQLite executes VACUUM INTO; tests may override it to simulate mid-backup failures.
var vacuumSQLite = func(ctx context.Context, conn *sql.DB, destPath string) error {
	_, err := conn.ExecContext(ctx, "VACUUM INTO ?", destPath)
	return err
}

// Manifest describes a pre-migration SQLite backup directory.
type Manifest struct {
	Format         string         `json:"format"`
	FromVersion    int64          `json:"fromVersion"`
	ToVersion      int64          `json:"toVersion"`
	FromAppVersion string         `json:"fromAppVersion"`
	AppVersion     string         `json:"appVersion"`
	CreatedAt      string         `json:"createdAt"`
	Files          []ManifestFile `json:"files"`
}

// ManifestFile records metadata for one backed-up SQLite database file.
type ManifestFile struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Bytes   int64  `json:"bytes"`
	Version int64  `json:"version"`
}

// BackupResult summarizes a completed pre-migration backup, if one was created.
type BackupResult struct {
	Created     bool
	Path        string
	FromVersion int64
	ToVersion   int64
	TotalBytes  int64
	Duration    time.Duration
}

// PrepareSQLite inspects all SQLite targets read-only, refuses downgrades, logs same-version hash
// drift, and creates an atomic pre-migration backup before any writable database connection opens.
func PrepareSQLite(
	ctx context.Context,
	home string,
	targets []SQLiteTarget,
	targetVersion int64,
	appVersion string,
	expectedHash string,
	logger zerolog.Logger,
) (BackupResult, error) {
	return prepareSQLiteWithClock(ctx, home, targets, targetVersion, appVersion, expectedHash, logger, time.Now)
}

func prepareSQLiteWithClock(
	ctx context.Context,
	home string,
	targets []SQLiteTarget,
	targetVersion int64,
	appVersion string,
	expectedHash string,
	logger zerolog.Logger,
	now func() time.Time,
) (BackupResult, error) {
	states := make([]State, len(targets))
	conns := make([]*sql.DB, len(targets))
	defer func() {
		for _, conn := range conns {
			if conn != nil {
				_ = conn.Close()
			}
		}
	}()
	for i, target := range targets {
		st, conn, err := openAndInspectSQLite(ctx, target)
		if err != nil {
			return BackupResult{}, err
		}
		states[i] = st
		conns[i] = conn
	}
	if err := CheckDowngrade(states, targetVersion, appVersion); err != nil {
		return BackupResult{}, err
	}
	WarnHashMismatch(states, targetVersion, expectedHash, logger)
	fromVersion := EffectiveFromVersion(states)
	if fromVersion < 1 || fromVersion >= targetVersion {
		return BackupResult{FromVersion: fromVersion, ToVersion: targetVersion}, nil
	}
	return backupSQLite(ctx, home, states, conns, fromVersion, targetVersion, appVersion, logger, now)
}

func backupSQLite(
	ctx context.Context,
	home string,
	states []State,
	conns []*sql.DB,
	fromVersion, targetVersion int64,
	appVersion string,
	logger zerolog.Logger,
	now func() time.Time,
) (BackupResult, error) {
	started := time.Now()
	backupsDir := filepath.Join(home, "backups")
	fail := func(err error) (BackupResult, error) {
		return BackupResult{}, ErrBackupFailed.Wrap(
			err,
			fmt.Sprintf("Failed to create pre-migration backup in %s: %v. No database changes were made.", backupsDir, err),
		)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err := sqlite.RegisterScalarFunctions(); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return fail(err)
	}
	if err := removeStaleTempDirs(backupsDir); err != nil {
		return fail(err)
	}
	tmpDir, err := os.MkdirTemp(backupsDir, ".tmp-")
	if err != nil {
		return fail(err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return fail(err)
	}

	var files []ManifestFile
	var totalBytes int64
	fromAppVersion := pickFromAppVersion(states, fromVersion)
	for i, st := range states {
		if st.Version < 1 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		conn := conns[i]
		if conn == nil {
			var openErr error
			conn, openErr = openSQLiteRO(st.Path)
			if openErr != nil {
				return fail(openErr)
			}
			defer conn.Close()
		}
		destPath := filepath.Join(tmpDir, st.Name)
		if err := vacuumSQLite(ctx, conn, destPath); err != nil {
			return fail(err)
		}
		info, err := os.Stat(destPath)
		if err != nil {
			return fail(err)
		}
		copyState, err := InspectSQLite(ctx, SQLiteTarget{Name: st.Name, Path: destPath})
		if err != nil {
			return fail(err)
		}
		if copyState.Version != st.Version || copyState.ObjectCount != st.ObjectCount {
			return fail(fmt.Errorf(
				"backup verification mismatch for %s: got version=%d objects=%d, want version=%d objects=%d",
				st.Name, copyState.Version, copyState.ObjectCount, st.Version, st.ObjectCount,
			))
		}
		totalBytes += info.Size()
		files = append(files, ManifestFile{
			Name:    st.Name,
			Source:  st.Path,
			Bytes:   info.Size(),
			Version: st.Version,
		})
	}

	ts := now().UTC()
	finalDir, finalName, finalTS, err := reserveBackupDirName(backupsDir, fromVersion, targetVersion, ts)
	if err != nil {
		return fail(err)
	}
	manifest := Manifest{
		Format:         ManifestFormat,
		FromVersion:    fromVersion,
		ToVersion:      targetVersion,
		FromAppVersion: fromAppVersion,
		AppVersion:     appVersion,
		CreatedAt:      finalTS.Format("2006-01-02T15:04:05.000Z"),
		Files:          files,
	}
	if err := writeManifest(filepath.Join(tmpDir, "manifest.json"), manifest); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		return fail(err)
	}
	committed = true
	if runtime.GOOS != "windows" {
		if err := syncDir(backupsDir); err != nil {
			xlog.WithError(logger.Warn(), err).Str("path", backupsDir).Msg("Failed to sync backups directory after pre-migration backup")
		}
	}
	if err := pruneBackups(backupsDir, finalName); err != nil {
		xlog.WithError(logger.Warn(), err).Str("path", backupsDir).Msg("Failed to prune old schema backups")
	}
	duration := time.Since(started)
	logger.Info().
		Int64("from", fromVersion).
		Int64("to", targetVersion).
		Str("path", finalDir).
		Int64("bytes", totalBytes).
		Int64("durationMs", duration.Milliseconds()).
		Msg("Created pre-migration SQLite backup")
	return BackupResult{
		Created:     true,
		Path:        finalDir,
		FromVersion: fromVersion,
		ToVersion:   targetVersion,
		TotalBytes:  totalBytes,
		Duration:    duration,
	}, nil
}

func pickFromAppVersion(states []State, fromVersion int64) string {
	for _, st := range states {
		if st.Version == fromVersion && st.AppVersion != "" {
			return st.AppVersion
		}
	}
	for _, st := range states {
		if st.Version >= 1 && st.AppVersion != "" {
			return st.AppVersion
		}
	}
	return ""
}

func removeStaleTempDirs(backupsDir string) error {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".tmp-") {
			continue
		}
		full := filepath.Join(backupsDir, entry.Name())
		info, err := os.Lstat(full)
		if stderrors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if err := os.RemoveAll(full); err != nil {
			return err
		}
	}
	return nil
}

func reserveBackupDirName(backupsDir string, fromVersion, targetVersion int64, ts time.Time) (string, string, time.Time, error) {
	for offset := range 1000 {
		candidateTS := ts.Add(time.Duration(offset) * time.Millisecond)
		name := fmt.Sprintf("schema-v%d-to-v%d-%s", fromVersion, targetVersion, candidateTS.UTC().Format(backupTimeLayout))
		full := filepath.Join(backupsDir, name)
		_, err := os.Lstat(full)
		if stderrors.Is(err, os.ErrNotExist) {
			return full, name, candidateTS, nil
		}
		if err != nil {
			return "", "", time.Time{}, err
		}
	}
	return "", "", time.Time{}, fmt.Errorf("backup directory name collision at %s", ts.UTC().Format(backupTimeLayout))
}

func writeManifest(path string, manifest Manifest) error {
	raw, err := json.Marshal(manifest, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

type backupEntry struct {
	name      string
	path      string
	group     string
	timestamp string
}

type backupGroup struct {
	key     string
	latest  string
	entries []backupEntry
}

// pruneBackups keeps the earliest and latest backups in each of the 3 most recent from->to groups,
// never deleting keepName, symlinks, non-matching directories, or directories without manifest.json.
func pruneBackups(backupsDir, keepName string) error {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return err
	}
	byGroup := map[string][]backupEntry{}
	var keepGroup string
	for _, entry := range entries {
		name := entry.Name()
		match := backupDirPattern.FindStringSubmatch(name)
		if match == nil {
			continue
		}
		full := filepath.Join(backupsDir, name)
		info, err := os.Lstat(full)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		manifestInfo, err := os.Lstat(filepath.Join(full, "manifest.json"))
		if err != nil || manifestInfo.Mode()&os.ModeSymlink != 0 || !manifestInfo.Mode().IsRegular() {
			continue
		}
		group := match[1] + "->" + match[2]
		if name == keepName {
			keepGroup = group
		}
		byGroup[group] = append(byGroup[group], backupEntry{
			name:      name,
			path:      full,
			group:     group,
			timestamp: match[3],
		})
	}

	groups := make([]backupGroup, 0, len(byGroup))
	for key, items := range byGroup {
		slices.SortFunc(items, func(a, b backupEntry) int {
			if a.timestamp != b.timestamp {
				return strings.Compare(a.timestamp, b.timestamp)
			}
			return strings.Compare(a.name, b.name)
		})
		groups = append(groups, backupGroup{
			key:     key,
			latest:  items[len(items)-1].timestamp,
			entries: items,
		})
	}
	slices.SortFunc(groups, func(a, b backupGroup) int {
		if a.latest != b.latest {
			return strings.Compare(b.latest, a.latest)
		}
		return strings.Compare(b.key, a.key)
	})

	keptGroups := map[string]bool{}
	if keepGroup != "" {
		keptGroups[keepGroup] = true
	}
	for _, g := range groups {
		if len(keptGroups) >= maxRetainedGroup {
			break
		}
		keptGroups[g.key] = true
	}

	var pruneErrs []error
	for _, g := range groups {
		keep := keptGroups[g.key]
		for idx, item := range g.entries {
			if item.name == keepName {
				continue
			}
			if keep && (idx == 0 || idx == len(g.entries)-1) {
				continue
			}
			if err := os.RemoveAll(item.path); err != nil {
				pruneErrs = append(pruneErrs, err)
			}
		}
	}
	return stderrors.Join(pruneErrs...)
}
