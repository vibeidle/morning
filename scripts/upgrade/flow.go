package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/update"
)

func (o *operation) save(phase string) error {
	o.rec.Phase = phase
	return writeJSON(filepath.Join(o.dir, "record.json"), o.rec)
}

func (o *operation) hint(err error) error {
	return fmt.Errorf("%w\nNo data has been restored. Inspect backup/record at %s.\nRollback command (schema checked automatically):\n  go run ./scripts/upgrade -config %q -record %q rollback", err, o.dir, o.configPath, filepath.Join(o.dir, "record.json"))
}

// disk checks for enough space for two cold copies, a restore copy, and the next schema capture.
func (o *operation) disk(ctx context.Context) error {
	var size uint64
	if o.cfg.Mode == "compose" {
		b, err := command(ctx, o.compose("exec", "-T", o.cfg.Service, "du", "-sk", o.cfg.Home)...)
		if err != nil {
			return err
		}
		f := strings.Fields(string(b))
		if len(f) < 1 {
			return errors.New("cannot determine data size")
		}
		n, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return err
		}
		size = n * 1024
	} else {
		if err := filepath.WalkDir(o.cfg.Home, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			i, err := d.Info()
			if err != nil {
				return err
			}
			size += uint64(i.Size())
			return nil
		}); err != nil {
			return err
		}
	}
	if o.cfg.Backend == "postgres" {
		db, err := sql.Open("pgx", os.Getenv(o.cfg.PostgresEnv))
		if err != nil {
			return errorsSafePG(err)
		}
		defer db.Close()
		var n uint64
		if err := db.QueryRowContext(ctx, "SELECT pg_database_size(current_database())").Scan(&n); err != nil {
			return errorsSafePG(err)
		}
		size += n
	}
	if err := freeSpace(o.cfg.State, 4*size+o.cfg.MinFreeBytes); err != nil {
		return err
	}
	if o.cfg.Mode == "binary" {
		return freeSpace(filepath.Dir(o.cfg.Binary), o.cfg.MinFreeBytes)
	}
	return nil
}

func (o *operation) restartOnPreFailure() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(o.cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	if err := o.lifecycle(ctx, true); err != nil {
		fmt.Fprintln(os.Stderr, "Old service restart failed:", err)
	}
}

func (o *operation) upgrade(ctx context.Context) (err error) {
	o.rec.OldVersion, err = o.runningVersion(ctx)
	if err != nil {
		return err
	}
	o.rec.NewVersion = o.target
	for _, check := range []func() error{
		func() error { return o.api.spec(ctx, o.rec.OldVersion) },
		func() error { return o.api.login(ctx) },
		func() error { return o.api.quiet(ctx) },
		func() error { return o.api.testSource(ctx) },
		func() error { return o.api.cli(ctx) },
		func() error { return o.disk(ctx) },
		func() error { return o.liveQuiet(ctx) },
		func() error { return o.prepare(ctx) },
		func() error { return o.checkPreparedCLI(ctx) },
	} {
		if err := check(); err != nil {
			return err
		}
	}
	if o.cfg.Mode == "compose" {
		id, err := command(ctx, o.compose("ps", "-q", o.cfg.Service)...)
		if err != nil {
			return err
		}
		image, err := command(ctx, "docker", "inspect", "--format", "{{.Image}}", strings.TrimSpace(string(id)))
		if err != nil {
			return err
		}
		o.rec.OldImage = strings.TrimSpace(string(image))
	} else {
		if err := copyFile(o.cfg.Binary, filepath.Join(o.dir, "previous-binary"), 0755); err != nil {
			return err
		}
		o.rec.OldBinaryHash, err = fileHash(filepath.Join(o.dir, "previous-binary"))
		if err != nil {
			return err
		}
	}
	if err := o.save("prepared"); err != nil {
		return err
	}
	if err := o.api.quiet(ctx); err != nil {
		return err
	}
	if err := o.liveQuiet(ctx); err != nil {
		return err
	}
	fmt.Println("PASS preflight; stopping only the configured service")
	if err := o.lifecycle(ctx, false); err != nil {
		return err
	}
	changed := false
	defer func() {
		if err != nil && !changed {
			o.restartOnPreFailure()
		}
	}()
	home, err := o.capture(ctx, "backup")
	if err != nil {
		return err
	}
	o.rec.Before, err = o.snapshot(ctx, home)
	if err != nil {
		return err
	}
	if err := o.rec.Before.quiet(); err != nil {
		return err
	}
	if err := o.backupVerify(ctx, home); err != nil {
		return err
	}
	if err := o.save("backup-verified"); err != nil {
		return err
	}
	fmt.Printf("PASS backup and restore verification: %s\n", o.dir)
	if err := o.save("installing"); err != nil {
		return err
	}
	if err := o.install(false); err != nil {
		return err
	}
	changed = true
	defer func() {
		if err != nil {
			err = o.hint(err)
		}
	}()
	if err := o.save("installed"); err != nil {
		return err
	}
	if err := o.lifecycle(ctx, true); err != nil {
		return err
	}
	if err := o.lifecycle(ctx, false); err != nil {
		return err
	}
	home, err = o.capture(ctx, "after")
	if err != nil {
		return err
	}
	o.rec.After, err = o.snapshot(ctx, home)
	if err != nil {
		return err
	}
	if err := o.save("schema-captured"); err != nil {
		return err
	}
	if err := preservedCounts(o.rec.Before, o.rec.After); err != nil {
		return err
	}
	if err := o.lifecycle(ctx, true); err != nil {
		return err
	}
	if err := o.postChecks(ctx, o.target); err != nil {
		return err
	}
	if err := o.save("upgraded"); err != nil {
		return err
	}
	fmt.Printf("PASS upgrade %s -> %s; record=%s\n", o.rec.OldVersion, o.rec.NewVersion, filepath.Join(o.dir, "record.json"))
	return nil
}

func sameBinaryPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	cleanA, cleanB := filepath.Clean(a), filepath.Clean(b)
	if absA, err := filepath.Abs(cleanA); err == nil {
		cleanA = absA
	}
	if absB, err := filepath.Abs(cleanB); err == nil {
		cleanB = absB
	}
	if cleanA == cleanB {
		return true
	}
	resolvedA, errA := filepath.EvalSymlinks(cleanA)
	resolvedB, errB := filepath.EvalSymlinks(cleanB)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

func (o *operation) checkPreparedCLI(ctx context.Context) error {
	if o.cfg.Mode != "binary" || len(o.cfg.CLI) == 0 {
		return nil
	}
	cliBin := o.cfg.CLI[0]
	if !filepath.IsAbs(cliBin) {
		if looked, err := exec.LookPath(cliBin); err == nil {
			cliBin = looked
		}
		if abs, err := filepath.Abs(cliBin); err == nil {
			cliBin = abs
		}
	}
	if !sameBinaryPath(cliBin, o.cfg.Binary) {
		return nil
	}
	prepared := filepath.Join(o.dir, update.AssetName(runtime.GOOS, runtime.GOARCH))
	targetCLI := append([]string{prepared}, o.cfg.CLI[1:]...)
	_, err := cliStatusArgsFor(ctx, targetCLI, o.cfg.CLIAgent)
	return err
}

// preservedCounts allows startup status changes while requiring the persisted message and outbox inventory to match.
func preservedCounts(before, after snapshot) error {
	for key, n := range before.Counts {
		_, table, _ := strings.Cut(strings.TrimPrefix(key, "postgres:"), ":")
		if table == "messages" || table == "outbox" || table == "outbox_targets" || table == "outbox_candidates" {
			if got, ok := after.Counts[key]; !ok || got != n {
				return fmt.Errorf("persisted inventory changed: %s before=%d after=%d", key, n, got)
			}
		}
	}
	return nil
}

func hashes(root string) (map[string]string, error) {
	result := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		result[rel] = fmt.Sprintf("%x", h.Sum(nil))
		return nil
	})
	return result, err
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// pgCommand passes the connection string through --dbname so libpq expands its options.
func pgCommand(ctx context.Context, dsn string, args ...string) error {
	cmd := exec.CommandContext(ctx, args[0], append([]string{"--dbname", dsn}, args[1:]...)...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed (DSN and stderr withheld): %w", args[0], err)
	}
	return nil
}

// backupVerify restores PostgreSQL dumps only into a verified empty target, where a public-schema dump must recreate the existing public schema.
func (o *operation) backupVerify(ctx context.Context, home string) error {
	verify := filepath.Join(o.dir, "restore-check")
	if err := copyTree(home, verify); err != nil {
		return err
	}
	before, err := hashes(home)
	if err != nil {
		return err
	}
	after, err := hashes(verify)
	if err != nil {
		return err
	}
	if !maps.Equal(before, after) {
		return errors.New("backup restore file checksums differ")
	}
	paths, err := o.sqlitePaths(ctx, home)
	if err != nil {
		return err
	}
	s, err := sqliteSnapshot(ctx, verify, paths...)
	if err != nil {
		return err
	}
	local, err := sqliteSnapshot(ctx, home, paths...)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(local, s) {
		return errors.New("restored SQLite schema/counts differ")
	}
	if o.cfg.Backend == "postgres" {
		dsn, scratch := os.Getenv(o.cfg.PostgresEnv), os.Getenv(o.cfg.RestoreEnv)
		if dsn == scratch {
			return errors.New("restore DSN must not be the production DSN")
		}
		if err := emptyPostgres(ctx, scratch); err != nil {
			return err
		}
		namespace, err := postgresCurrentSchema(ctx, dsn)
		if err != nil {
			return err
		}
		original, err := postgresSchemaSnapshot(ctx, dsn, namespace)
		if err != nil {
			return err
		}
		dump := filepath.Join(o.dir, "postgres.dump")
		if err := pgCommand(ctx, dsn, "pg_dump", "--schema", quoteID(namespace), "--format=custom", "--file", dump); err != nil {
			return err
		}
		if err := pgCommand(ctx, scratch, "pg_restore", "--clean", "--if-exists", "--exit-on-error", "--no-owner", "--no-privileges", dump); err != nil {
			return err
		}
		restored, err := postgresSchemaSnapshot(ctx, scratch, namespace)
		if err != nil {
			return err
		}
		if err := compatible(original, restored); err != nil {
			return fmt.Errorf("PostgreSQL restore verification: %w", err)
		}
		if !maps.Equal(original.Counts, restored.Counts) {
			return errors.New("restored PostgreSQL row counts differ")
		}
		fmt.Println("PASS PostgreSQL dump restored into explicit scratch database; scratch retained for inspection")
	}
	return nil
}

func (o *operation) rollback(ctx context.Context) (err error) {
	if o.rec.Phase != "installing" && o.rec.Phase != "installed" && o.rec.Phase != "schema-captured" && o.rec.Phase != "upgraded" {
		return errors.New("record does not describe an installed upgrade")
	}
	if len(o.rec.Before.Schema) == 0 {
		return errors.New("rollback refused: missing before schema")
	}
	if o.cfg.Mode == "binary" {
		v, err := o.runningVersion(ctx)
		if err != nil {
			return err
		}
		if v != o.rec.NewVersion {
			return errors.New("rollback record does not match installed version")
		}
		h, err := fileHash(filepath.Join(o.dir, "previous-binary"))
		if err != nil {
			return err
		}
		if h != o.rec.OldBinaryHash {
			return errors.New("previous binary checksum changed; rollback refused")
		}
	} else {
		id, err := command(ctx, o.compose("ps", "-a", "-q", o.cfg.Service)...)
		if err != nil {
			return err
		}
		image, err := command(ctx, "docker", "inspect", "--format", "{{.Image}}", strings.TrimSpace(string(id)))
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(image)) != o.rec.NewImage {
			return errors.New("rollback record does not match installed image")
		}
	}
	if len(o.rec.After.Schema) > 0 {
		if err := compatible(o.rec.Before, o.rec.After); err != nil {
			return err
		}
	}
	if err := o.api.login(ctx); err == nil {
		if err := o.api.quiet(ctx); err != nil {
			return err
		}
		if err := o.liveQuiet(ctx); err != nil {
			return err
		}
	}
	if err := o.lifecycle(ctx, false); err != nil {
		return err
	}
	installed := false
	defer func() {
		if err != nil && !installed {
			o.restartOnPreFailure()
		}
	}()
	home, err := o.capture(ctx, fmt.Sprintf("rollback-%d", time.Now().UnixNano()))
	if err != nil {
		return err
	}
	current, err := o.snapshot(ctx, home)
	if err != nil {
		return err
	}
	if err := current.quiet(); err != nil {
		return err
	}
	if err := compatible(o.rec.Before, current); err != nil {
		return err
	}
	o.rec.RollbackBefore = current
	if err := o.install(true); err != nil {
		return err
	}
	installed = true
	if err := o.lifecycle(ctx, true); err != nil {
		return err
	}
	if err := o.lifecycle(ctx, false); err != nil {
		return err
	}
	home, err = o.capture(ctx, fmt.Sprintf("rolled-back-%d", time.Now().UnixNano()))
	if err != nil {
		return err
	}
	o.rec.RollbackAfter, err = o.snapshot(ctx, home)
	if err != nil {
		return err
	}
	if err := compatible(current, o.rec.RollbackAfter); err != nil {
		return err
	}
	if err := preservedCounts(current, o.rec.RollbackAfter); err != nil {
		return err
	}
	if err := o.lifecycle(ctx, true); err != nil {
		return err
	}
	if err := o.postChecks(ctx, o.rec.OldVersion); err != nil {
		return err
	}
	if err := o.save("rolled-back"); err != nil {
		return err
	}
	fmt.Printf("PASS version rollback %s -> %s (no data restored)\n", o.rec.NewVersion, o.rec.OldVersion)
	return nil
}
