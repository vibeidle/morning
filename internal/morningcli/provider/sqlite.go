package provider

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/database/sqlite"
)

// OpenReadOnly opens a source SQLite database with strict zero-write guarantees in the source directory (M4):
//  1. No accompanying -wal file: opens with mode=ro&immutable=1 and checks (size, mtime, identity) before/after
//     probing, retrying if a concurrent writer appeared.
//  2. Orphan -wal (exists -wal without -shm): copies .db and .db-wal into a private temp dir, opens read-only,
//     and deletes the temp dir on cleanup.
//  3. Active WAL (both -wal and -shm present): opens via the morning_source_readonly VFS (sqlite_vfs.go) using
//     modernc's valid _pragma=busy_timeout(3000) syntax.
func OpenReadOnly(ctx context.Context, path string) (*sql.DB, func(), error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, func() {}, err
	}
	if info.Mode().Perm()&0444 == 0 {
		return nil, func() {}, os.ErrPermission
	}

	for attempt := range 3 {
		_ = attempt
		_, walFound, err := databaseStamp(path + "-wal")
		if err != nil {
			return nil, func() {}, err
		}
		_, shmFound, err := databaseStamp(path + "-shm")
		if err != nil {
			return nil, func() {}, err
		}

		switch {
		case !walFound:
			db, cleanup, retry, err := openImmutable(ctx, path)
			if retry {
				continue
			}
			return db, cleanup, err
		case !shmFound:
			return openOrphanWALCopy(ctx, path)
		default:
			return openActiveWALVFS(ctx, path)
		}
	}
	return openActiveWALVFS(ctx, path)
}

func openImmutable(ctx context.Context, path string) (*sql.DB, func(), bool, error) {
	before, found, err := databaseStamp(path)
	if err != nil || !found {
		return nil, func() {}, false, err
	}
	dsn, err := sqlite.FileURI(path, url.Values{
		"mode":      {"ro"},
		"immutable": {"1"},
		"_pragma":   {"query_only(1)", "temp_store(MEMORY)"},
	})
	if err != nil {
		return nil, func() {}, false, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, func() {}, false, err
	}
	db.SetMaxOpenConns(1)
	cleanup := func() { _ = db.Close() }
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&count); err != nil {
		cleanup()
		return nil, func() {}, false, err
	}
	after, afterFound, afterErr := databaseStamp(path)
	_, walNow, _ := databaseStamp(path + "-wal")
	if afterErr != nil || !afterFound || after != before || walNow {
		cleanup()
		return nil, func() {}, true, nil
	}
	return db, cleanup, false, nil
}

func openOrphanWALCopy(ctx context.Context, path string) (*sql.DB, func(), error) {
	tmpDir, err := os.MkdirTemp("", "morning-ro-wal-*")
	if err != nil {
		return nil, func() {}, err
	}
	removeTmp := func() { _ = os.RemoveAll(tmpDir) }
	base := filepath.Base(path)
	dstDB := filepath.Join(tmpDir, base)
	if err := copyFileReadOnly(path, dstDB); err != nil {
		removeTmp()
		return nil, func() {}, err
	}
	if err := copyFileReadOnly(path+"-wal", dstDB+"-wal"); err != nil && !IsNotExist(path+"-wal", err) {
		removeTmp()
		return nil, func() {}, err
	}
	dsn, err := sqlite.FileURI(dstDB, url.Values{
		"_pragma": {"busy_timeout(3000)", "temp_store(MEMORY)"},
	})
	if err != nil {
		removeTmp()
		return nil, func() {}, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		removeTmp()
		return nil, func() {}, err
	}
	db.SetMaxOpenConns(1)
	cleanup := func() {
		_ = db.Close()
		removeTmp()
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&count); err != nil {
		cleanup()
		return nil, func() {}, err
	}
	_, _ = db.ExecContext(ctx, "PRAGMA query_only=1")
	return db, cleanup, nil
}

func openActiveWALVFS(ctx context.Context, path string) (*sql.DB, func(), error) {
	name, err := sourceVFS()
	if err != nil {
		return nil, func() {}, err
	}
	dsn, err := readOnlyURI(path, name)
	if err != nil {
		return nil, func() {}, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, func() {}, err
	}
	db.SetMaxOpenConns(1)
	cleanup := func() { _ = db.Close() }
	var count int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&count); err != nil {
		cleanup()
		return nil, func() {}, err
	}
	return db, cleanup, nil
}

func readOnlyURI(path, vfs string) (string, error) {
	return sqlite.FileURI(path, url.Values{
		"vfs":          {vfs},
		"mode":         {"ro"},
		"readonly_shm": {"1"},
		"_pragma":      {"query_only(1)", "busy_timeout(3000)", "temp_store(MEMORY)"},
	})
}

func copyFileReadOnly(src, dst string) error {
	in, err := scan.OpenSharedRead(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

type fileStamp struct {
	Size     int64
	Mtime    int64
	Identity string
	Mode     uint32
}

func databaseStamp(path string) (fileStamp, bool, error) {
	info, err := os.Stat(path)
	if IsNotExist(path, err) {
		return fileStamp{}, false, nil
	}
	if err != nil {
		return fileStamp{}, false, err
	}
	return fileStamp{info.Size(), store.TimeToUnixNano(info.ModTime()), scan.FileIdentity(info), uint32(info.Mode())}, true, nil
}

// TableColumns returns a set of lowercase column names, or an empty set when the table does not exist.
func TableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var (
			cid      int
			name     string
			kind     string
			notNull  int
			defaultV any
			primary  int
		)
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultV, &primary); err != nil {
			return nil, err
		}
		columns[strings.ToLower(name)] = true
	}
	return columns, rows.Err()
}

// QueryRowsEach consumes query results row by row without first materializing the whole table.
func QueryRowsEach(ctx context.Context, db *sql.DB, query string, fn func(map[string]string) error, args ...any) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		values := make([]any, len(names))
		pointers := make([]any, len(names))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			return err
		}
		item := make(map[string]string, len(names))
		for index, name := range names {
			item[name] = stringValue(values[index])
		}
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case []byte:
		return string(typed)
	case string:
		return typed
	case int64:
		return fmt.Sprintf("%d", typed)
	case float64:
		return fmt.Sprintf("%v", typed)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", typed)
	}
}
