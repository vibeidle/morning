// Package sqlite is a modernc dialect maintained from GORM's official SQLite v1.6.0 adapter.
// It retains upstream clauses, types, and Migrator capabilities, adding error propagation, foreign key restoration on pinned connections,
// and index/trigger preservation during table rebuilds. See LICENSE for upstream copyright and licensing.
// This package configures neither application filenames nor connection pools; ordinary applications use database.Open above it.
// SQLite provides no row locks; omitting FOR UPDATE does not implement row-lock semantics.
package sqlite
