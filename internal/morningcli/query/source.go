package query

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	stderrors "errors"
	"os"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SourceReaders assembles shared projection renderers for providers that support body reads.
func SourceReaders(providers []scan.Provider) map[string]SourceReader {
	readers := make(map[string]SourceReader)
	for _, source := range providers {
		if bodies, ok := source.(provider.BodyReader); ok {
			readers[source.Agent()] = &provider.Reader{Bodies: bodies}
		}
	}
	return readers
}

type sourceReadError struct {
	agent   string
	ownerID string
	cause   error
}

func (e *sourceReadError) Error() string { return "Cannot read the agent source" }
func (e *sourceReadError) Unwrap() error { return e.cause }

type refreshedOwnerKey struct{}

// readWithRefresh executes a read in one read-only SQLite snapshot transaction per attempt.
// On ErrSourceChanged, it closes the snapshot and refreshes ONLY the target single session group (Section 0.3 #6), then retries once.
func (r *Reader) readWithRefresh[T any](ctx context.Context, read func(context.Context, *sql.Tx) (T, error)) (T, error) {
	attempt := func(ctx context.Context) (T, error) {
		tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			var zero T
			return zero, errors.ErrInternal.Wrap(err, "Cannot begin local read transaction")
		}
		defer func() { _ = tx.Rollback() }()
		return read(ctx, tx)
	}

	value, err := attempt(ctx)
	problem, sourceFailure := stderrors.AsType[*sourceReadError](err)
	if !sourceFailure {
		return value, err
	}
	if r.refresh != nil && ctx.Err() == nil {
		if err := r.refresh(ctx, problem.agent, problem.ownerID); err != nil {
			var zero T
			if errors.Is(err, errors.ErrUnavailable) {
				return zero, err
			}
			if r.isUnavailableUNCPathError(err) {
				return zero, errors.ErrUnavailable.Wrap(err, "WSL source is currently unavailable")
			}
			return zero, errors.ErrUpstream.Wrap(err, "The agent source could not be rebuilt; its index was kept")
		}
		refreshedCtx := context.WithValue(ctx, refreshedOwnerKey{}, problem.ownerID)
		value, err = attempt(refreshedCtx)
		if _, stillFailed := stderrors.AsType[*sourceReadError](err); !stillFailed {
			return value, err
		}
	}
	var zero T
	return zero, errors.ErrUpstream.Wrap(err, "The agent source could not be read; its index was kept")
}

func (r *Reader) checkSourceGate(ctx context.Context) error {
	gate := r.getSourceGate()
	if gate == nil {
		return nil
	}
	err := gate(ctx)
	if err == nil {
		return nil
	}
	if errors.Is(err, errors.ErrUnavailable) {
		return err
	}
	return errors.ErrUnavailable.Wrap(err, err.Error())
}

func (r *Reader) isUnavailableUNCPathError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errors.ErrUnavailable) {
		return true
	}
	isUnavailableUNC := wsl.IsUnavailableUNCError
	if r != nil && r.isUnavailableUNC != nil {
		isUnavailableUNC = r.isUnavailableUNC
	}
	if pathErr, ok := stderrors.AsType[*os.PathError](err); ok {
		return isUnavailableUNC(pathErr.Path, err)
	}
	return false
}

func (r *Reader) requireSource(ctx context.Context, tx *sql.Tx, row store.SessionRow) error {
	if err := r.checkSourceGate(ctx); err != nil {
		return err
	}
	agent := r.agentForSession(row.ID)
	var refs []store.SourceRef
	if len(row.SourceRefs) > 0 {
		if err := json.Unmarshal(row.SourceRefs, &refs); err != nil {
			return &sourceReadError{agent: agent, ownerID: row.ID, cause: err}
		}
	}
	if len(refs) == 0 && row.IndexingState == "indexing" {
		return nil
	}
	if len(refs) == 0 {
		return &sourceReadError{agent: agent, ownerID: row.ID, cause: errors.ErrUpstream.New("The session has no source reference")}
	}
	files := make([]store.SourceFile, 0, len(refs))
	var authoritative []store.SourceRef
	currentGeneration := true
	for _, ref := range refs {
		if ref.Role == "metadata" {
			continue
		}
		file, found, err := querySourceFile(ctx, tx, ref.FileID)
		if err != nil {
			return &sourceReadError{agent: agent, ownerID: row.ID, cause: err}
		}
		if !found {
			return &sourceReadError{agent: agent, ownerID: row.ID, cause: provider.ErrSourceChanged.New("The root source locator has changed")}
		}
		currentGeneration = currentGeneration && file.Generation == ref.Generation
		files = append(files, file)
		authoritative = append(authoritative, ref)
	}
	missing, err := r.missingSources(ctx, files, authoritative)
	if err != nil {
		if errors.Is(err, errors.ErrUnavailable) {
			return err
		}
		return &sourceReadError{agent: agent, ownerID: row.ID, cause: err}
	}
	if !missing {
		if !currentGeneration {
			return &sourceReadError{agent: agent, ownerID: row.ID, cause: provider.ErrSourceChanged.New("The root source generation changed")}
		}
		return nil
	}
	if refreshed, ok := ctx.Value(refreshedOwnerKey{}).(string); !ok || refreshed != row.ID {
		return &sourceReadError{agent: agent, ownerID: row.ID, cause: os.ErrNotExist}
	}
	removed, err := r.store.RemoveMissingSession(ctx, row, files, func() (bool, error) { return r.missingSources(ctx, files, authoritative) })
	if err != nil {
		if errors.Is(err, errors.ErrUnavailable) {
			return err
		}
		return &sourceReadError{agent: agent, ownerID: row.ID, cause: err}
	}
	if !removed {
		return &sourceReadError{agent: agent, ownerID: row.ID, cause: provider.ErrSourceChanged.New("A newer source snapshot replaced the missing source")}
	}
	return ErrNotFound.New("The original session source no longer exists.")
}

func (r *Reader) missingSources(ctx context.Context, files []store.SourceFile, refs []store.SourceRef) (bool, error) {
	if len(files) == 0 {
		return false, errors.ErrUpstream.New("No authoritative message source is available")
	}
	stat := os.Stat
	isUnavailableUNC := wsl.IsUnavailableUNCError
	if r != nil {
		if r.stat != nil {
			stat = r.stat
		}
		if r.isUnavailableUNC != nil {
			isUnavailableUNC = r.isUnavailableUNC
		}
	}
	var unavailable error
	present := false
	for idx, file := range files {
		info, err := stat(file.Path)
		if isUnavailableUNC(file.Path, err) {
			return false, errors.ErrUnavailable.Wrap(err, "WSL source is currently unavailable")
		}
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			unavailable = err
			continue
		}
		if !info.Mode().IsRegular() || (file.Identity != "" && scan.FileIdentity(info) != file.Identity) || (file.Format == "jsonl" && info.Size() < file.AcceptedOffset) {
			unavailable = provider.ErrSourceChanged.New("An indexed source file was replaced or truncated")
			continue
		}
		exists, err := provider.SourceContainsRoot(ctx, file, refs[idx])
		if err != nil {
			unavailable = err
			continue
		}
		if !exists {
			continue
		}
		present = true
	}
	if present {
		return false, nil
	}
	return unavailable == nil, unavailable
}

func (r *Reader) requireThreadSource(ctx context.Context, tx *sql.Tx, sess store.SessionRow, row store.SubsessionRow) error {
	if err := r.checkSourceGate(ctx); err != nil {
		return err
	}
	agent := r.agentForSession(sess.ID)
	var refs []store.SourceRef
	if len(row.SourceRefs) > 0 {
		if err := json.Unmarshal(row.SourceRefs, &refs); err != nil {
			return &sourceReadError{agent: agent, ownerID: sess.ID, cause: err}
		}
	}
	var files []store.SourceFile
	var authoritative []store.SourceRef
	for _, ref := range refs {
		if ref.Role == "metadata" {
			continue
		}
		file, found, err := querySourceFile(ctx, tx, ref.FileID)
		if err != nil || !found {
			return &sourceReadError{agent: agent, ownerID: sess.ID, cause: provider.ErrSourceChanged.New("The thread source locator is missing")}
		}
		if file.Generation != ref.Generation {
			return &sourceReadError{agent: agent, ownerID: sess.ID, cause: provider.ErrSourceChanged.New("The thread source locator has changed")}
		}
		files = append(files, file)
		authoritative = append(authoritative, ref)
	}
	missing, err := r.missingSources(ctx, files, authoritative)
	if err != nil {
		if errors.Is(err, errors.ErrUnavailable) {
			return err
		}
		return &sourceReadError{agent: agent, ownerID: sess.ID, cause: err}
	}
	if missing {
		return &sourceReadError{agent: agent, ownerID: sess.ID, cause: os.ErrNotExist}
	}
	return nil
}

func (r *Reader) sourceMessages(ctx context.Context, tx *sql.Tx, rows []store.MessageRow) ([]channelmodel.Message, error) {
	if len(rows) == 0 {
		return []channelmodel.Message{}, nil
	}
	if err := r.checkSourceGate(ctx); err != nil {
		return nil, err
	}
	ownerID := rows[0].OwnerID
	agent := r.agentForSession(ownerID)
	source := r.sources[agent]
	if source == nil {
		return nil, errors.ErrUpstream.New("The agent source reader is unavailable")
	}

	decoded := make([]store.MessageRefs, len(rows))
	var fileIDs []string
	for i, row := range rows {
		mr, err := store.DecodeBlockRefs(row.BlockRefs, row.ID, row.SenderID, row.SenderName)
		if err != nil {
			if stderrors.Is(err, store.ErrUnknownBlobVersion) {
				return nil, err
			}
			return nil, errors.ErrInternal.Wrap(err, "Cannot decode message block references")
		}
		decoded[i] = mr
		for _, ref := range mr.MessageRefs {
			fileIDs = append(fileIDs, ref.FileID)
		}
		for _, b := range mr.Blocks {
			if b.Type == "text" {
				for _, ref := range b.SourceRefs {
					fileIDs = append(fileIDs, ref.FileID)
				}
			}
		}
	}

	ctx, err := r.sourceSnapshot(ctx, tx, fileIDs)
	if err != nil {
		return nil, err
	}
	items, err := source.Messages(ctx, rows, decoded)
	if err != nil {
		if r.isUnavailableUNCPathError(err) {
			return nil, errors.ErrUnavailable.Wrap(err, "WSL source is currently unavailable")
		}
		return nil, &sourceReadError{agent: agent, ownerID: ownerID, cause: err}
	}
	if len(items) != len(rows) {
		return nil, errors.ErrInternal.New("The source returned a different message count")
	}
	hasRunning := false
	for i, row := range rows {
		msg := &items[i]
		msg.ID, msg.SessionID, msg.SubsessionID = row.ID, row.OwnerID, row.SubsessionID
		msg.Time = row.SourceTime
		if msg.Media == nil {
			msg.Media = []channelmodel.Media{}
		}
		if msg.Mentions == nil {
			msg.Mentions = []channelmodel.Mention{}
		}
		if msg.Status == provider.StatusRunning {
			hasRunning = true
		}
		LocalMessage(msg)
	}
	if hasRunning {
		ownerAct, _ := r.ownerLastActivity(ctx, tx, ownerID, fileIDs)
		now := r.nowTime()
		window := r.staleWindow()
		for i, row := range rows {
			if items[i].Status != provider.StatusRunning {
				continue
			}
			lastAct := maxActivityTime(ownerAct, row.SourceTime, turnEndTime(row.TurnInfo))
			if !lastAct.IsZero() && now.Sub(lastAct) > window {
				items[i].Status = provider.StatusInterrupted
				normalizeStaleSubmessages(items[i].Submessages)
			}
		}
	}
	return items, nil
}

func (r *Reader) isStaleRunningMessage(ctx context.Context, tx *sql.Tx, row store.MessageRow, extraFileIDs []string) bool {
	if row.Status != provider.StatusRunning {
		return false
	}
	ownerAct, _ := r.ownerLastActivity(ctx, tx, row.OwnerID, extraFileIDs)
	lastAct := maxActivityTime(ownerAct, row.SourceTime, turnEndTime(row.TurnInfo))
	return !lastAct.IsZero() && r.nowTime().Sub(lastAct) > r.staleWindow()
}

func (r *Reader) ownerLastActivity(ctx context.Context, tx *sql.Tx, ownerID string, extraFileIDs []string) (time.Time, error) {
	var pk int64
	var lastNS int64
	var sessRefsRaw []byte
	err := tx.QueryRowContext(ctx,
		`SELECT pk, last_message_time, source_refs FROM sessions WHERE scope = ? AND id = ?`,
		r.scope, ownerID,
	).Scan(&pk, &lastNS, &sessRefsRaw)
	if err != nil && !stderrors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	latest := store.UnixNanoToTime(lastNS)

	seen := make(map[string]bool, len(extraFileIDs)+4)
	var fileIDs []string
	addID := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			fileIDs = append(fileIDs, id)
		}
	}
	for _, id := range extraFileIDs {
		addID(id)
	}
	collectRefs := func(raw []byte) {
		if len(raw) <= 2 {
			return
		}
		var refs []store.SourceRef
		if json.Unmarshal(raw, &refs) != nil {
			return
		}
		for _, ref := range refs {
			addID(ref.FileID)
		}
	}
	collectRefs(sessRefsRaw)
	if pk > 0 {
		if subRows, qerr := tx.QueryContext(ctx,
			`SELECT source_refs FROM subsessions WHERE session_pk = ? AND length(source_refs) > 2`, pk,
		); qerr == nil {
			for subRows.Next() {
				var raw []byte
				if subRows.Scan(&raw) == nil {
					collectRefs(raw)
				}
			}
			_ = subRows.Close()
		}
	}
	if len(fileIDs) > 0 {
		placeholders := strings.Repeat("?,", len(fileIDs))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(fileIDs))
		for i, id := range fileIDs {
			args[i] = id
		}
		var maxModNS sql.NullInt64
		if qerr := tx.QueryRowContext(ctx,
			`SELECT MAX(modified_ns) FROM source_files WHERE logical_id IN (`+placeholders+`)`,
			args...,
		).Scan(&maxModNS); qerr == nil && maxModNS.Valid && maxModNS.Int64 > 0 {
			latest = maxActivityTime(latest, store.UnixNanoToTime(maxModNS.Int64))
		}
	}
	return latest, nil
}

func turnEndTime(turnInfo []byte) time.Time {
	if len(turnInfo) == 0 {
		return time.Time{}
	}
	var payload struct {
		Turn *struct {
			StartedAt  string `json:"startedAt"`
			DurationMS int64  `json:"durationMs"`
		} `json:"turn"`
	}
	if json.Unmarshal(turnInfo, &payload) != nil || payload.Turn == nil {
		return time.Time{}
	}
	started := parseTime(payload.Turn.StartedAt)
	if started.IsZero() {
		return time.Time{}
	}
	if payload.Turn.DurationMS > 0 {
		return started.Add(time.Duration(payload.Turn.DurationMS) * time.Millisecond)
	}
	return started
}

func maxActivityTime(times ...time.Time) time.Time {
	var best time.Time
	for _, t := range times {
		if !t.IsZero() && (best.IsZero() || t.After(best)) {
			best = t
		}
	}
	return best
}

func normalizeStaleSubmessages(items []channelmodel.Submessage) {
	for i := range items {
		if items[i].Status == provider.StatusRunning || items[i].Status == "pending" {
			items[i].Status = provider.StatusInterrupted
		}
		if len(items[i].Submessages) > 0 {
			normalizeStaleSubmessages(items[i].Submessages)
		}
	}
}

func (r *Reader) sourceSubmessages(ctx context.Context, sessionID string, blocks []store.BlockRef) ([]channelmodel.Submessage, error) {
	if len(blocks) == 0 {
		return []channelmodel.Submessage{}, nil
	}
	if err := r.checkSourceGate(ctx); err != nil {
		return nil, err
	}
	agent := r.agentForSession(sessionID)
	source := r.sources[agent]
	if source == nil {
		return nil, errors.ErrUpstream.New("The agent source reader is unavailable")
	}
	items, err := source.Submessages(ctx, blocks)
	if err != nil {
		if r.isUnavailableUNCPathError(err) {
			return nil, errors.ErrUnavailable.Wrap(err, "WSL source is currently unavailable")
		}
		return nil, &sourceReadError{agent: agent, ownerID: sessionID, cause: err}
	}
	if len(items) != len(blocks) {
		return nil, errors.ErrInternal.New("The source returned a different submessage count")
	}
	for i, b := range blocks {
		items[i].ID, items[i].Position = b.ID, b.Position
		if items[i].Media == nil {
			items[i].Media = []channelmodel.Media{}
		}
		if items[i].Mentions == nil {
			items[i].Mentions = []channelmodel.Mention{}
		}
		localSubmessage(&items[i])
	}
	return items, nil
}

func (r *Reader) sourceSnapshot(ctx context.Context, tx *sql.Tx, fileIDs []string) (context.Context, error) {
	if len(fileIDs) == 0 {
		return provider.SourceFiles(ctx, map[string]store.SourceFile{}), nil
	}
	seen := make(map[string]bool, len(fileIDs))
	unique := make([]string, 0, len(fileIDs))
	for _, id := range fileIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	files := make(map[string]store.SourceFile, len(unique))
	if len(unique) > 0 {
		placeholders := strings.Repeat("?,", len(unique))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(unique))
		for i, id := range unique {
			args[i] = id
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT logical_id, path, format, native_id, generation, revision, identity, size, modified_ns, accepted_offset, head_tail_hash, fingerprint, skipped_records, parse_error FROM source_files WHERE logical_id IN (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			return ctx, err
		}
		defer rows.Close()
		for rows.Next() {
			var sf store.SourceFile
			if err := rows.Scan(
				&sf.LogicalID, &sf.Path, &sf.Format, &sf.NativeID, &sf.Generation, &sf.Revision,
				&sf.Identity, &sf.Size, &sf.ModifiedNS, &sf.AcceptedOffset,
				&sf.HeadTailHash, &sf.Fingerprint, &sf.SkippedRecords, &sf.ParseError,
			); err != nil {
				return ctx, err
			}
			files[sf.LogicalID] = sf
		}
		if err := rows.Err(); err != nil {
			return ctx, err
		}
	}
	return provider.SourceFiles(ctx, files), nil
}

func querySourceFile(ctx context.Context, tx *sql.Tx, logicalID string) (store.SourceFile, bool, error) {
	var sf store.SourceFile
	err := tx.QueryRowContext(ctx,
		`SELECT logical_id, path, format, native_id, generation, revision, identity, size, modified_ns, accepted_offset, head_tail_hash, fingerprint, skipped_records, parse_error FROM source_files WHERE logical_id = ?`,
		logicalID,
	).Scan(
		&sf.LogicalID, &sf.Path, &sf.Format, &sf.NativeID, &sf.Generation, &sf.Revision,
		&sf.Identity, &sf.Size, &sf.ModifiedNS, &sf.AcceptedOffset,
		&sf.HeadTailHash, &sf.Fingerprint, &sf.SkippedRecords, &sf.ParseError,
	)
	if stderrors.Is(err, sql.ErrNoRows) {
		return store.SourceFile{}, false, nil
	}
	return sf, err == nil, err
}
