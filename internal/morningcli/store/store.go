// Package store maintains morning-cli's two local SQLite databases using pure database/sql + modernc.org/sqlite:
// meta.db (non-rebuildable 3-table identity & event baseline store) and sessions.db (rebuildable v1-clean index).
package store

import (
	"context"
	"database/sql"
	stderrors "errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/pkg/database/sqlite"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	metaFile      = "meta.db"
	sessionsFile  = "sessions.db"
	generationKey = "generation"
	schemaKey     = "schema"
	agentKey      = "agent"
	// SchemaVersion combines DDL version and projection version; any mismatch triggers a silent drop-and-rebuild.
	SchemaVersion = "v1-clean/p3"

	defaultBusyTimeoutMS = 5000
	readerPoolMaxOpen    = 4
)

const metaDDL = `
CREATE TABLE IF NOT EXISTS install_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS identities (
	kind        TEXT    NOT NULL,
	agent       TEXT    NOT NULL,
	native_key  TEXT    NOT NULL,
	scope       TEXT    NOT NULL,
	native_text TEXT    NOT NULL DEFAULT '',
	visible_id  TEXT    NOT NULL,
	assigned_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, agent, native_key, scope),
	UNIQUE (kind, scope, visible_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS event_baselines (
	source         TEXT    PRIMARY KEY,
	generation     INTEGER NOT NULL,
	established_at INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
`

const sessionsDDL = `
CREATE TABLE index_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE sessions (
	pk                INTEGER PRIMARY KEY AUTOINCREMENT,
	scope             TEXT    NOT NULL,
	id                TEXT    NOT NULL UNIQUE,
	native_id         TEXT    NOT NULL DEFAULT '',
	cwd               TEXT    NOT NULL DEFAULT '',
	indexing_state    TEXT    NOT NULL DEFAULT 'indexed',
	last_message_time INTEGER NOT NULL DEFAULT 0,
	content           TEXT    NOT NULL DEFAULT '',
	payload           BLOB    NOT NULL,
	source_refs       BLOB    NOT NULL
);

CREATE INDEX idx_sessions_scope_time
	ON sessions (scope, last_message_time DESC, id ASC);

CREATE INDEX idx_sessions_scope_cwd_time
	ON sessions (scope, cwd, last_message_time DESC, id ASC);

CREATE TABLE messages (
	session_pk       INTEGER NOT NULL,
	id               TEXT    NOT NULL,
	subsession_id    TEXT    NOT NULL DEFAULT '',
	source_time      INTEGER NOT NULL DEFAULT 0,
	sender_id        TEXT    NOT NULL DEFAULT '',
	sender_name      TEXT    NOT NULL DEFAULT '',
	is_self          INTEGER NOT NULL DEFAULT 0,
	type             TEXT    NOT NULL DEFAULT '',
	text_bytes       INTEGER NOT NULL DEFAULT 0,
	status           TEXT    NOT NULL DEFAULT '',
	reply_to         TEXT    NOT NULL DEFAULT '',
	submessage_count INTEGER NOT NULL DEFAULT 0,
	content_version  BLOB    NOT NULL DEFAULT x'',
	turn_info        BLOB    NOT NULL DEFAULT x'',
	media            BLOB    NOT NULL DEFAULT x'',
	subsessions      BLOB    NOT NULL DEFAULT x'',
	block_refs       BLOB    NOT NULL DEFAULT x'',
	UNIQUE (session_pk, id)
);

CREATE INDEX idx_messages_thread_time
	ON messages (session_pk, subsession_id, source_time ASC, id ASC);

CREATE TABLE subsessions (
	session_pk        INTEGER NOT NULL,
	id                TEXT    NOT NULL,
	native_id         TEXT    NOT NULL DEFAULT '',
	parent_id         TEXT    NOT NULL DEFAULT '',
	anchor_message_id TEXT    NOT NULL DEFAULT '',
	name              TEXT    NOT NULL DEFAULT '',
	reply_count       INTEGER NOT NULL DEFAULT 0,
	last_reply_time   INTEGER NOT NULL DEFAULT 0,
	depth             INTEGER NOT NULL DEFAULT 0,
	evidence          TEXT    NOT NULL DEFAULT '',
	orphan_reason     TEXT    NOT NULL DEFAULT '',
	payload           BLOB    NOT NULL DEFAULT x'',
	source_refs       BLOB    NOT NULL DEFAULT x'',
	UNIQUE (session_pk, id)
);

CREATE TABLE source_files (
	logical_id      TEXT    PRIMARY KEY,
	path            TEXT    NOT NULL,
	format          TEXT    NOT NULL,
	native_id       TEXT    NOT NULL DEFAULT '',
	generation      INTEGER NOT NULL,
	revision        INTEGER NOT NULL DEFAULT 1,
	identity        TEXT    NOT NULL DEFAULT '',
	size            INTEGER NOT NULL DEFAULT 0,
	modified_ns     INTEGER NOT NULL DEFAULT 0,
	accepted_offset INTEGER NOT NULL DEFAULT 0,
	head_tail_hash  BLOB    NOT NULL DEFAULT x'',
	fingerprint     TEXT    NOT NULL DEFAULT '',
	skipped_records INTEGER NOT NULL DEFAULT 0,
	parse_error     TEXT    NOT NULL DEFAULT ''
);
`

// Options controls connections and startup rebuilding for both SQLite databases.
type Options struct {
	Agent        string
	ForceRebuild bool
	BusyTimeout  time.Duration
}

// writerStmts caches prepared statements on the single pinned writer connection (< 15 prepares total).
type writerStmts struct {
	selectSessionPK       *sql.Stmt
	selectMessageVersions *sql.Stmt
	selectSourceState     *sql.Stmt
	upsertSession         *sql.Stmt
	insertPlaceholder     *sql.Stmt
	deleteSessionByPK     *sql.Stmt
	deleteMessagesByPK    *sql.Stmt
	deleteMessageByID     *sql.Stmt
	deleteSubsessionsByPK *sql.Stmt
	insertMessage         *sql.Stmt
	insertSubsession      *sql.Stmt
	upsertSourceFile      *sql.Stmt
	deleteSourceFile      *sql.Stmt
}

func (ws *writerStmts) close() error {
	var err error
	for _, stmt := range []*sql.Stmt{
		ws.selectSessionPK, ws.selectMessageVersions, ws.selectSourceState, ws.upsertSession, ws.insertPlaceholder,
		ws.deleteSessionByPK, ws.deleteMessagesByPK, ws.deleteMessageByID, ws.deleteSubsessionsByPK,
		ws.insertMessage, ws.insertSubsession, ws.upsertSourceFile, ws.deleteSourceFile,
	} {
		if stmt != nil {
			err = stderrors.Join(err, stmt.Close())
		}
	}
	*ws = writerStmts{}
	return err
}

// Store owns morning-cli's meta.db and sessions.db connections.
type Store struct {
	home         string
	channelScope string
	agent        string
	logger       zerolog.Logger
	options      Options
	generation   int64
	freshInstall bool

	metaMu        sync.Mutex
	meta          *sql.DB
	identityCache map[string]string

	writeMu      sync.Mutex
	writerDB     *sql.DB
	writerConn   *sql.Conn
	stmts        writerStmts
	prepareCount atomic.Int64

	readerDB *sql.DB

	closeOnce sync.Once
	closeErr  error
}

// MetaPath returns the fixed path of the non-rebuildable metadata database.
func MetaPath(home string) string { return filepath.Join(home, "db", metaFile) }

// SessionsPath returns the fixed path of the rebuildable index database.
func SessionsPath(home string) string { return filepath.Join(home, "db", sessionsFile) }

// Open opens meta.db and sessions.db with pure database/sql, validating schema & generation on startup.
func Open(ctx context.Context, home, channelScope string, logger zerolog.Logger, options Options) (*Store, error) {
	if channelScope == "" {
		return nil, errInvalidIdentity.New("Channel scope is required")
	}
	if err := os.MkdirAll(filepath.Join(home, "db"), 0o755); err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot create the database directory")
	}
	metaPath, sessionsPath := MetaPath(home), SessionsPath(home)
	metaPresent, err := presentFile(metaPath)
	if err != nil {
		return nil, errCorrupt.Wrap(err, "Cannot inspect HOME/db/meta.db")
	}
	sessionsPresent, err := presentFile(sessionsPath)
	if err != nil {
		return nil, errCorrupt.Wrap(err, "Cannot inspect HOME/db/sessions.db")
	}
	freshInstall := !metaPresent && !sessionsPresent
	if !freshInstall && !metaPresent {
		return nil, errCorrupt.New("HOME/db/meta.db is missing or empty; an existing install cannot be reinitialised")
	}

	metaDB, err := openMetaSQLite(ctx, metaPath, options.busyTimeoutMS())
	if err != nil {
		return nil, errCorrupt.Wrap(err, "Cannot open HOME/db/meta.db")
	}
	if err := quickCheckDB(ctx, metaDB); err != nil {
		_ = metaDB.Close()
		return nil, errCorrupt.Wrap(err, "HOME/db/meta.db failed its integrity check")
	}
	if !freshInstall {
		if err := requireMetaTables(ctx, metaDB); err != nil {
			_ = metaDB.Close()
			return nil, errCorrupt.Wrap(err, "HOME/db/meta.db is missing its install tables")
		}
		if err := migrateLegacyMeta(ctx, metaDB); err != nil {
			_ = metaDB.Close()
			return nil, errCorrupt.Wrap(err, "Cannot upgrade HOME/db/meta.db")
		}
	}
	if _, err := metaDB.ExecContext(ctx, metaDDL); err != nil {
		_ = metaDB.Close()
		return nil, errCorrupt.Wrap(err, "Cannot initialise HOME/db/meta.db")
	}

	s := &Store{
		home:          home,
		channelScope:  channelScope,
		agent:         options.Agent,
		logger:        logger,
		options:       options,
		freshInstall:  freshInstall,
		meta:          metaDB,
		identityCache: make(map[string]string),
	}
	if err := s.openSessions(ctx); err != nil {
		_ = metaDB.Close()
		return nil, err
	}
	return s, nil
}

func (o Options) busyTimeoutMS() int64 {
	if o.BusyTimeout > 0 {
		return max(int64(1), o.BusyTimeout.Milliseconds())
	}
	return defaultBusyTimeoutMS
}

func openSQLitePool(ctx context.Context, path string, maxOpen int, pragmas []string) (*sql.DB, error) {
	dsn, err := sqlite.FileURI(path, url.Values{"_pragma": pragmas})
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func openMetaSQLite(ctx context.Context, path string, busyMS int64) (*sql.DB, error) {
	return openSQLitePool(ctx, path, 1, []string{
		"journal_mode(WAL)", "synchronous(FULL)", fmt.Sprintf("busy_timeout(%d)", busyMS), "temp_store(MEMORY)", "mmap_size(0)",
	})
}

// OpenSessionsReadOnly opens a read-only pool to sessions.db with default SQLite cache_size (M16: never 64 MiB on readers).
func OpenSessionsReadOnly(ctx context.Context, path string, busyMS int64) (*sql.DB, error) {
	if busyMS <= 0 {
		busyMS = defaultBusyTimeoutMS
	}
	return openSQLitePool(ctx, path, readerPoolMaxOpen, []string{
		"query_only(1)", "journal_mode(WAL)", fmt.Sprintf("busy_timeout(%d)", busyMS), "temp_store(MEMORY)", "mmap_size(0)", "foreign_keys(OFF)",
	})
}

func openSessionsWriter(ctx context.Context, path string, busyMS int64) (*sql.DB, error) {
	return openSQLitePool(ctx, path, 1, []string{
		"journal_mode(WAL)", "synchronous(NORMAL)", "cache_size(-65536)", "temp_store(MEMORY)",
		fmt.Sprintf("busy_timeout(%d)", busyMS), "mmap_size(0)", "foreign_keys(OFF)",
	})
}

func (s *Store) openSessions(ctx context.Context) error {
	if s.options.ForceRebuild {
		return s.rebuildSessions(ctx)
	}
	path := SessionsPath(s.home)
	exists, err := presentFile(path)
	if err != nil {
		return s.rebuildSessions(ctx)
	}
	if !exists {
		if s.freshInstall {
			return s.createFreshSessions(ctx)
		}
		return s.rebuildSessions(ctx)
	}

	writerDB, err := openSessionsWriter(ctx, path, s.options.busyTimeoutMS())
	if err == nil {
		err = quickCheckDB(ctx, writerDB)
	}
	if err == nil {
		err = s.validateExistingSessions(ctx, writerDB)
	}
	if err != nil {
		if writerDB != nil {
			_ = writerDB.Close()
		}
		s.logger.Warn().Str("event", "index_rebuild").Msg("Rebuilding HOME/db/sessions.db")
		return s.rebuildSessions(ctx)
	}
	if err := s.attachSessionsDB(ctx, writerDB); err != nil {
		_ = writerDB.Close()
		return err
	}
	return nil
}

func (s *Store) validateExistingSessions(ctx context.Context, db *sql.DB) error {
	var schemaVal string
	if err := db.QueryRowContext(ctx, "SELECT value FROM index_meta WHERE key = ?", schemaKey).Scan(&schemaVal); err != nil {
		return err
	}
	if schemaVal != SchemaVersion {
		return errProjection.New("The index schema must be rebuilt")
	}
	var genStr string
	if err := db.QueryRowContext(ctx, "SELECT value FROM index_meta WHERE key = ?", generationKey).Scan(&genStr); err != nil {
		return err
	}
	gen, err := strconv.ParseInt(genStr, 10, 64)
	if err != nil {
		return err
	}
	current, err := s.metaGeneration(ctx)
	if err != nil {
		return err
	}
	if gen != current {
		return errProjection.New("Index generation does not match install metadata")
	}
	if s.agent != "" {
		var storedAgent string
		if err := db.QueryRowContext(ctx, "SELECT value FROM index_meta WHERE key = ?", agentKey).Scan(&storedAgent); err != nil {
			return err
		}
		if storedAgent != "" && storedAgent != s.agent {
			return errProjection.New("Index agent mismatch")
		}
	}
	for _, table := range []string{"index_meta", "sessions", "messages", "subsessions", "source_files"} {
		var name string
		if err := db.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name); err != nil {
			return err
		}
	}
	// Verify all stored block_refs BLOBs use a known version byte (M10 / SPEC Acceptance #5).
	var badBlob int
	err = db.QueryRowContext(ctx,
		`SELECT 1 FROM messages WHERE length(block_refs) > 0 AND substr(block_refs, 1, 1) NOT IN (x'01', x'81') LIMIT 1`,
	).Scan(&badBlob)
	if err == nil {
		return ErrUnknownBlobVersion.New("Stored block_refs uses an unrecognized binary blob version")
	}
	if !stderrors.Is(err, sql.ErrNoRows) {
		return err
	}
	s.generation = gen
	return nil
}

func (s *Store) createFreshSessions(ctx context.Context) error {
	gen, err := s.metaGeneration(ctx)
	if err != nil {
		return err
	}
	return s.initSessionsFile(ctx, gen)
}

func (s *Store) rebuildSessions(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.closeSessionsLocked(); err != nil {
		return err
	}
	path := SessionsPath(s.home)
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(candidate); err != nil && !stderrors.Is(err, os.ErrNotExist) {
			return errors.ErrInternal.Wrap(err, "Cannot remove HOME/db/sessions.db")
		}
	}
	gen, err := s.nextGeneration(ctx)
	if err != nil {
		return err
	}
	return s.initSessionsFileLocked(ctx, gen)
}

func (s *Store) initSessionsFile(ctx context.Context, gen int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.initSessionsFileLocked(ctx, gen)
}

func (s *Store) initSessionsFileLocked(ctx context.Context, gen int64) error {
	path := SessionsPath(s.home)
	writerDB, err := openSessionsWriter(ctx, path, s.options.busyTimeoutMS())
	if err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot recreate HOME/db/sessions.db")
	}
	fail := func(cause error) error {
		_ = writerDB.Close()
		return errors.ErrInternal.Wrap(cause, "Cannot initialise HOME/db/sessions.db")
	}
	if _, err := writerDB.ExecContext(ctx, sessionsDDL); err != nil {
		return fail(err)
	}
	if _, err := writerDB.ExecContext(ctx,
		"INSERT INTO index_meta (key, value) VALUES (?, ?), (?, ?), (?, ?)",
		schemaKey, SchemaVersion,
		generationKey, strconv.FormatInt(gen, 10),
		agentKey, s.agent,
	); err != nil {
		return fail(err)
	}
	s.generation = gen
	if err := s.attachSessionsDBLocked(ctx, writerDB); err != nil {
		_ = writerDB.Close()
		return err
	}
	return nil
}

func (s *Store) attachSessionsDB(ctx context.Context, writerDB *sql.DB) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.attachSessionsDBLocked(ctx, writerDB)
}

func (s *Store) attachSessionsDBLocked(ctx context.Context, writerDB *sql.DB) error {
	conn, err := writerDB.Conn(ctx)
	if err != nil {
		return err
	}
	stmts, err := s.prepareWriterStmts(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return err
	}
	readerDB, err := OpenSessionsReadOnly(ctx, SessionsPath(s.home), s.options.busyTimeoutMS())
	if err != nil {
		_ = stmts.close()
		_ = conn.Close()
		return err
	}
	s.writerDB = writerDB
	s.writerConn = conn
	s.stmts = stmts
	s.readerDB = readerDB
	return nil
}

func (s *Store) prepareWriterStmts(ctx context.Context, conn *sql.Conn) (writerStmts, error) {
	var ws writerStmts
	var firstErr error
	prep := func(dst **sql.Stmt, query string) {
		if firstErr != nil {
			return
		}
		stmt, err := conn.PrepareContext(ctx, query)
		if err != nil {
			firstErr = err
			return
		}
		s.prepareCount.Add(1)
		*dst = stmt
	}
	prep(&ws.selectSessionPK, `SELECT pk FROM sessions WHERE id = ?`)
	prep(&ws.selectMessageVersions, `SELECT id, content_version FROM messages WHERE session_pk = ?`)
	prep(&ws.selectSourceState, `SELECT generation, revision FROM source_files WHERE logical_id = ?`)
	prep(&ws.upsertSession, `INSERT INTO sessions (scope, id, native_id, cwd, indexing_state, last_message_time, content, payload, source_refs)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET scope=excluded.scope, native_id=excluded.native_id, cwd=excluded.cwd, indexing_state=excluded.indexing_state,
last_message_time=excluded.last_message_time, content=excluded.content, payload=excluded.payload, source_refs=excluded.source_refs RETURNING pk`)
	prep(&ws.insertPlaceholder, `INSERT OR IGNORE INTO sessions (scope, id, native_id, cwd, indexing_state, last_message_time, content, payload, source_refs)
VALUES (?, ?, ?, ?, 'indexing', ?, '', ?, ?)`)
	prep(&ws.deleteSessionByPK, `DELETE FROM sessions WHERE pk = ?`)
	prep(&ws.deleteMessagesByPK, `DELETE FROM messages WHERE session_pk = ?`)
	prep(&ws.deleteMessageByID, `DELETE FROM messages WHERE session_pk = ? AND id = ?`)
	prep(&ws.deleteSubsessionsByPK, `DELETE FROM subsessions WHERE session_pk = ?`)
	prep(&ws.insertMessage, `INSERT INTO messages (session_pk, id, subsession_id, source_time, sender_id, sender_name, is_self, type, text_bytes, status, reply_to, submessage_count, content_version, turn_info, media, subsessions, block_refs)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	prep(&ws.insertSubsession, `INSERT INTO subsessions (session_pk, id, native_id, parent_id, anchor_message_id, name, reply_count, last_reply_time, depth, evidence, orphan_reason, payload, source_refs)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	prep(&ws.upsertSourceFile, `INSERT INTO source_files (logical_id, path, format, native_id, generation, revision, identity, size, modified_ns, accepted_offset, head_tail_hash, fingerprint, skipped_records, parse_error)
VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(logical_id) DO UPDATE SET path=excluded.path, format=excluded.format, native_id=excluded.native_id, generation=excluded.generation,
revision=source_files.revision+1, identity=excluded.identity, size=excluded.size, modified_ns=excluded.modified_ns,
accepted_offset=excluded.accepted_offset, head_tail_hash=excluded.head_tail_hash, fingerprint=excluded.fingerprint,
skipped_records=excluded.skipped_records, parse_error=excluded.parse_error`)
	prep(&ws.deleteSourceFile, `DELETE FROM source_files WHERE logical_id = ?`)
	if firstErr != nil {
		_ = ws.close()
		return writerStmts{}, firstErr
	}
	return ws, nil
}

func (s *Store) closeSessionsLocked() error {
	var err error
	if s.readerDB != nil {
		err = stderrors.Join(err, s.readerDB.Close())
		s.readerDB = nil
	}
	err = stderrors.Join(err, s.stmts.close())
	if s.writerConn != nil {
		err = stderrors.Join(err, s.writerConn.Close())
		s.writerConn = nil
	}
	if s.writerDB != nil {
		err = stderrors.Join(err, s.writerDB.Close())
		s.writerDB = nil
	}
	return err
}

// Rebuild explicitly rebuilds sessions.db, incrementing generation by 1.
func (s *Store) Rebuild(ctx context.Context) error { return s.rebuildSessions(ctx) }

// BeginBulkLoad disables WAL auto-checkpointing during cold-build batch writes (M13).
func (s *Store) BeginBulkLoad(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writerConn == nil {
		return nil
	}
	_, err := s.writerConn.ExecContext(ctx, "PRAGMA wal_autocheckpoint=0")
	return err
}

// EndBulkLoad truncates the WAL and restores default auto-checkpointing after cold build (M13).
func (s *Store) EndBulkLoad(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writerConn == nil {
		return nil
	}
	_, err1 := s.writerConn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	_, err2 := s.writerConn.ExecContext(ctx, "PRAGMA wal_autocheckpoint=1000")
	return stderrors.Join(err1, err2)
}

// IdleMaintenance runs passive WAL checkpoint and shrinks the writer's 64 MiB page cache when idle (M16).
func (s *Store) IdleMaintenance(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writerConn == nil {
		return nil
	}
	_, err1 := s.writerConn.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)")
	_, err2 := s.writerConn.ExecContext(ctx, "PRAGMA shrink_memory")
	return stderrors.Join(err1, err2)
}

// PrepareCount returns total prepared SQL statements created on the writer connection.
func (s *Store) PrepareCount() int64 { return s.prepareCount.Load() }

// Generation returns the current index generation.
func (s *Store) Generation() int64 { return s.generation }

// ChannelScope returns the visible session ID scope.
func (s *Store) ChannelScope() string { return s.channelScope }

// Home returns morning-cli's HOME directory.
func (s *Store) Home() string { return s.home }

// Agent returns the configured agent name, if set.
func (s *Store) Agent() string { return s.agent }

// SetAgent records the agent name in index_meta if not already set.
func (s *Store) SetAgent(ctx context.Context, agent string) error {
	if agent == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.agent = agent
	if s.writerConn == nil {
		return nil
	}
	_, err := s.writerConn.ExecContext(ctx, "INSERT INTO index_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", agentKey, agent)
	return err
}

// Close closes both databases and is safe to call repeatedly.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		s.writeMu.Lock()
		s.closeErr = stderrors.Join(s.closeErr, s.closeSessionsLocked())
		s.writeMu.Unlock()

		s.metaMu.Lock()
		if s.meta != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.meta.Close())
			s.meta = nil
		}
		s.metaMu.Unlock()
	})
	return s.closeErr
}

func (s *Store) now() time.Time { return time.Now().UTC() }

func presentFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if stderrors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() > 0, nil
}

func quickCheckDB(ctx context.Context, db *sql.DB) error {
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errCorrupt.New("SQLite integrity check did not return ok")
	}
	return nil
}

func requireMetaTables(ctx context.Context, db *sql.DB) error {
	for _, table := range []string{"install_meta", "identities", "event_baselines"} {
		var name string
		err := db.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name)
		if err != nil {
			return errCorrupt.New("An install table is missing: " + table)
		}
	}
	return nil
}

// migrateLegacyMeta upgrades legacy meta.db in-place while preserving install_meta and identities:
// drops the obsolete published_messages table (reclaiming freelist pages via one-time VACUUM) and
// recreates event_baselines if established_at uses non-integer storage.
func migrateLegacyMeta(ctx context.Context, db *sql.DB) error {
	var publishedName string
	err := db.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='published_messages'`,
	).Scan(&publishedName)
	if err != nil && !stderrors.Is(err, sql.ErrNoRows) {
		return err
	}
	hadPublished := err == nil
	if hadPublished {
		if _, err := db.ExecContext(ctx, `DROP TABLE published_messages`); err != nil {
			return err
		}
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(event_baselines)`)
	if err != nil {
		return err
	}
	recreateBaselines := false
	foundCol := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "established_at" {
			foundCol = true
			if !strings.EqualFold(strings.TrimSpace(colType), "INTEGER") {
				recreateBaselines = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if !foundCol {
		recreateBaselines = true
	}
	if !recreateBaselines {
		var nonInt int
		err := db.QueryRowContext(ctx, `SELECT 1 FROM event_baselines WHERE typeof(established_at) <> 'integer' LIMIT 1`).Scan(&nonInt)
		if err == nil {
			recreateBaselines = true
		} else if !stderrors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if recreateBaselines {
		if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS event_baselines`); err != nil {
			return err
		}
	}
	if hadPublished {
		if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
			return err
		}
		_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	return nil
}
