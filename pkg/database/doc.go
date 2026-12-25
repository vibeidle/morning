// Package database provides reusable GORM connections, lifecycle management, and SQLite/PostgreSQL compatibility.
// API behavior is defined by package comments, runnable examples, and the database contract checks in scripts/test-runner.
//
// # Responsibilities and startup order
//
// Application assembly chooses the backend, data directory, and database count, converts environment configuration to [Config],
// overrides options starting from [DefaultConfig], then calls [Open]. Open only opens and validates connections;
// it does not create parent directories, migrate models, initialize business resources, or switch to SQLite on PostgreSQL failure.
// Each module's db package owns its current model list and sequentially calls [Handle.AutoMigrate] before accepting business work,
// creates custom indexes, collations, and constraints required by current models, then initializes the domain. Any failure stops startup and closes opened Handles.
// On shutdown, stop database consumers before calling [Handle.Close].
//
// Persistence models own TableName, fields, and standard GORM tags without performing I/O.
// Module db packages own queries, parameterized SQL, transactions, domain error interpretation, and PostgreSQL optimizations,
// which require SQLite implementations with equivalent business semantics. This library owns no business tables, global DB,
// Repository registration, per-table routing, or cross-file transactions; application assembly separates workflow and business files.
// See sqltype for JSON Scanner/Valuer and type mapping, and sqlite for driver adaptation.
//
// # Sessions and transactions
//
// Stores may retain root sessions returned by [Handle.Read] and [Handle.Write].
// Prefer gorm.G[T] with context for new queries; use WithContext with the traditional API.
// Do not cache chained sessions containing request conditions such as Where/Order or pass GORM handles into generic execution cores.
// Use native GORM Transaction; all reads and writes in a transaction and its downstream calls must use the same tx,
// never the Read/Write root pools. With SQLite's default single connection, mixing them waits for the connection already held by the same operation.
// Read shares Write's pool by default; a separate SQLite reader sees only committed data and does not provide read-after-write inside a transaction.
//
// # Errors and logs
//
// [Classify] classifies database causes while retaining the original chain; it decides neither business NotFound semantics nor automatic retries.
// Callers must still inspect results such as RowsAffected. Raw errors may contain sensitive driver diagnostic values and must not be
// sent directly to clients or logged unconditionally. This package's GORM logs record only duration, row counts, and safe error categories/codes,
// never SQL, bound parameters, or driver diagnostic text. Scan's internal recorder may interpolate early, so parameter filtering alone is insufficient.
// When diagnosing queries, correlate business operations through request context log fields. Business Raw SQL must be parameterized to prevent injection.
package database
