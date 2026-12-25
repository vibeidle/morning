package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	stderrors "errors"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/pkg/id"
)

type lazyIdentityBatch struct {
	store *Store
	tx    *sql.Tx
}

type identityBatchKey struct{ store *Store }

// WithIdentityBatch lazily batches KindFile identity allocations into a single meta.db transaction.
// When no new KindFile identities are allocated (99%+ of sessions), ZERO meta.db transactions or fsyncs occur (C4).
func (s *Store) WithIdentityBatch(ctx context.Context, fn func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := identityBatchKey{store: s}
	if ctx.Value(key) != nil {
		return fn(ctx)
	}
	batch := &lazyIdentityBatch{store: s}
	fnErr := fn(context.WithValue(ctx, key, batch))
	var commitErr error
	if batch.tx != nil {
		commitErr = batch.tx.Commit()
		s.metaMu.Unlock()
	}
	return stderrors.Join(fnErr, commitErr)
}

func (b *lazyIdentityBatch) ensureTx(ctx context.Context) (*sql.Tx, error) {
	if b.tx != nil {
		return b.tx, nil
	}
	b.store.metaMu.Lock()
	tx, err := b.store.meta.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		b.store.metaMu.Unlock()
		return nil, err
	}
	b.tx = tx
	return tx, nil
}

// AssignIdentity returns an existing or newly allocated durable KindFile TypeID in meta.db.
func (s *Store) AssignIdentity(ctx context.Context, key IdentityKey) (string, error) {
	if err := validateIdentityKey(key); err != nil {
		return "", err
	}
	nativeHex := hex.EncodeToString(key.NativeKey)
	cacheKey := string(key.Kind) + "\x00" + key.Agent + "\x00" + key.Scope + "\x00" + nativeHex

	if batch, ok := ctx.Value(identityBatchKey{store: s}).(*lazyIdentityBatch); ok {
		if batch.tx == nil {
			s.metaMu.Lock()
			if cached, found := s.identityCache[cacheKey]; found {
				s.metaMu.Unlock()
				return cached, nil
			}
			var existing string
			err := s.meta.QueryRowContext(ctx,
				`SELECT visible_id FROM identities WHERE kind = ? AND agent = ? AND native_key = ? AND scope = ?`,
				string(key.Kind), key.Agent, nativeHex, key.Scope,
			).Scan(&existing)
			if err == nil {
				s.identityCache[cacheKey] = existing
				s.metaMu.Unlock()
				return existing, nil
			}
			s.metaMu.Unlock()
			if !stderrors.Is(err, sql.ErrNoRows) {
				return "", err
			}
		} else if cached, found := s.identityCache[cacheKey]; found {
			return cached, nil
		}
		tx, err := batch.ensureTx(ctx)
		if err != nil {
			return "", err
		}
		visible, err := s.assignIdentityTx(ctx, tx, key, nativeHex)
		if err != nil {
			return "", err
		}
		s.identityCache[cacheKey] = visible
		return visible, nil
	}

	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if cached, found := s.identityCache[cacheKey]; found {
		return cached, nil
	}
	var existing string
	err := s.meta.QueryRowContext(ctx,
		`SELECT visible_id FROM identities WHERE kind = ? AND agent = ? AND native_key = ? AND scope = ?`,
		string(key.Kind), key.Agent, nativeHex, key.Scope,
	).Scan(&existing)
	if err == nil {
		s.identityCache[cacheKey] = existing
		return existing, nil
	}
	if !stderrors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	tx, err := s.meta.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	visible, err := s.assignIdentityTx(ctx, tx, key, nativeHex)
	if err != nil {
		_ = tx.Rollback()
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.identityCache[cacheKey] = visible
	return visible, nil
}

func (s *Store) assignIdentityTx(ctx context.Context, tx *sql.Tx, key IdentityKey, nativeHex string) (string, error) {
	var existing string
	err := tx.QueryRowContext(ctx,
		`SELECT visible_id FROM identities WHERE kind = ? AND agent = ? AND native_key = ? AND scope = ?`,
		string(key.Kind), key.Agent, nativeHex, key.Scope,
	).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !stderrors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	visible, err := allocateVisibleID(ctx, tx, key.Scope)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO identities (kind, agent, native_key, scope, native_text, visible_id, assigned_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(key.Kind), key.Agent, nativeHex, key.Scope, displayText(key.NativeText), visible, TimeToUnixNano(s.now()),
	); err != nil {
		return "", err
	}
	return visible, nil
}

func allocateVisibleID(ctx context.Context, tx *sql.Tx, scope string) (string, error) {
	for {
		candidate, err := id.NewTypeIDSafe(id.Prefix("file"))
		if err != nil {
			return "", err
		}
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM identities WHERE kind = ? AND scope = ? AND visible_id = ?`,
			string(KindFile), scope, candidate,
		).Scan(&count); err != nil {
			return "", err
		}
		if count == 0 {
			return candidate, nil
		}
	}
}

func validateIdentityKey(key IdentityKey) error {
	if key.Kind != KindFile || key.Agent == "" || len(key.NativeKey) == 0 || key.Scope == "" {
		return errInvalidIdentity.New("Identity kind, agent, native key and scope are required")
	}
	return nil
}

func displayText(value string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(value, "\uFFFD"), "\x00", "\uFFFD")
}

// Baseline reads the source event baseline from meta.db.
func (s *Store) Baseline(ctx context.Context, source string) (EventBaseline, bool, error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	var row EventBaseline
	var establishedNS int64
	err := s.meta.QueryRowContext(ctx,
		`SELECT source, generation, established_at FROM event_baselines WHERE source = ?`,
		source,
	).Scan(&row.Source, &row.Generation, &establishedNS)
	if stderrors.Is(err, sql.ErrNoRows) {
		return EventBaseline{}, false, nil
	}
	if err != nil {
		return EventBaseline{}, false, err
	}
	row.EstablishedAt = UnixNanoToTime(establishedNS)
	return row, true, nil
}

// EnsureBaseline establishes or updates the source baseline to the current index generation.
func (s *Store) EnsureBaseline(ctx context.Context, source string) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	var gen int64
	err := s.meta.QueryRowContext(ctx, `SELECT generation FROM event_baselines WHERE source = ?`, source).Scan(&gen)
	if err == nil && gen == s.generation {
		return nil
	}
	if err != nil && !stderrors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = s.meta.ExecContext(ctx,
		`INSERT INTO event_baselines (source, generation, established_at) VALUES (?, ?, ?)
ON CONFLICT(source) DO UPDATE SET generation = excluded.generation, established_at = excluded.established_at`,
		source, s.generation, TimeToUnixNano(s.now()),
	)
	return err
}

func (s *Store) metaGeneration(ctx context.Context) (int64, error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.metaGenerationLocked(ctx)
}

func (s *Store) metaGenerationLocked(ctx context.Context) (int64, error) {
	var raw string
	err := s.meta.QueryRowContext(ctx, `SELECT value FROM install_meta WHERE key = ?`, generationKey).Scan(&raw)
	if err == nil {
		val, parseErr := strconv.ParseInt(raw, 10, 64)
		if parseErr != nil {
			return 0, errCorrupt.Wrap(parseErr, "The install generation is not a number")
		}
		return val, nil
	}
	if !stderrors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if _, err := s.meta.ExecContext(ctx, `INSERT INTO install_meta (key, value) VALUES (?, '1')`, generationKey); err != nil {
		return 0, err
	}
	return 1, nil
}

func (s *Store) nextGeneration(ctx context.Context) (int64, error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	current, err := s.metaGenerationLocked(ctx)
	if err != nil {
		return 0, err
	}
	next := current + 1
	_, err = s.meta.ExecContext(ctx,
		`INSERT INTO install_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		generationKey, strconv.FormatInt(next, 10),
	)
	if err != nil {
		return 0, err
	}
	return next, nil
}
