package store

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	stderrors "errors"
	"slices"
	"time"
)

// DiscoverPlaceholders inserts Stage 1 'indexing' placeholder rows for undiscovered sessions in one short transaction.
func (s *Store) DiscoverPlaceholders(ctx context.Context, items []SessionPlaceholder) error {
	if len(items) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.beginImmediateLocked(ctx); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	for _, item := range items {
		if item.ID == "" {
			continue
		}
		payload := item.Payload
		if len(payload) == 0 {
			payload = []byte("{}")
		}
		refs := []byte("[]")
		if len(item.SourceRefs) > 0 {
			var err error
			refs, err = json.Marshal(item.SourceRefs)
			if err != nil {
				return err
			}
		}
		if _, err := s.stmts.insertPlaceholder.ExecContext(ctx,
			s.channelScope, item.ID, item.NativeID, item.CWD, TimeToUnixNano(item.LastMessageTime), payload, refs,
		); err != nil {
			return err
		}
	}
	if _, err := s.writerConn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// CommitBatch atomically commits a batch of owner SessionWrites in one short SQLite transaction.
// When collectDiffs is true, it reads each owner's previous message content_version inside the same transaction
// before replacing the owner's rows, returning MessageDiff entries for the M2 event safety engine.
// Empty-message writes explicitly delete any Stage 1 'indexing' placeholder row (Section 0.3 #3).
func (s *Store) CommitBatch(ctx context.Context, writes []*SessionWrite, collectDiffs bool) ([]MessageDiff, error) {
	if len(writes) == 0 {
		return nil, nil
	}
	preEncodeBlobs := len(writes) > 1
	type preparedMsg struct {
		msg       *MessageWrite
		blockBlob []byte
	}
	type preparedSub struct {
		sub  *SubsessionWrite
		refs []byte
	}
	type preparedWrite struct {
		w           *SessionWrite
		sessionRefs []byte
		msgs        []preparedMsg
		subs        []preparedSub
	}
	prepared := make([]preparedWrite, 0, len(writes))
	for _, w := range writes {
		if w == nil || w.OwnerID == "" {
			continue
		}
		pw := preparedWrite{w: w}
		if !w.RemoveOwner && len(w.Messages) > 0 {
			var err error
			if len(w.SourceRefs) > 0 {
				pw.sessionRefs, err = json.Marshal(w.SourceRefs)
				if err != nil {
					return nil, err
				}
			} else {
				pw.sessionRefs = []byte("[]")
			}
			pw.msgs = make([]preparedMsg, len(w.Messages))
			for i := range w.Messages {
				m := &w.Messages[i]
				var blob []byte
				if preEncodeBlobs {
					blob, err = EncodeBlockRefs(m.ID, m.SenderID, m.SenderName, m.SourceRefs, m.Blocks)
					if err != nil {
						return nil, err
					}
				}
				pw.msgs[i] = preparedMsg{msg: m, blockBlob: blob}
			}
			pw.subs = make([]preparedSub, len(w.Subsessions))
			for i := range w.Subsessions {
				sub := &w.Subsessions[i]
				refs := []byte("[]")
				if len(sub.SourceRefs) > 0 {
					refs, err = json.Marshal(sub.SourceRefs)
					if err != nil {
						return nil, err
					}
				}
				pw.subs[i] = preparedSub{sub: sub, refs: refs}
			}
		}
		prepared = append(prepared, pw)
	}
	if len(prepared) == 0 {
		return nil, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.beginImmediateLocked(ctx); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	var diffs []MessageDiff
	var prevVersionsByOwner map[string]map[string][8]byte
	var activeSources map[string]bool
	var pendingRemovedSources []string
	for _, pw := range prepared {
		for _, sf := range pw.w.Sources {
			if sf.LogicalID != "" {
				if activeSources == nil {
					activeSources = make(map[string]bool, len(prepared))
				}
				activeSources[sf.LogicalID] = true
			}
		}
	}
	for _, pw := range prepared {
		w := pw.w
		var existingPK int64
		err := s.stmts.selectSessionPK.QueryRowContext(ctx, w.OwnerID).Scan(&existingPK)
		hasExisting := err == nil
		if err != nil && !stderrors.Is(err, sql.ErrNoRows) {
			return nil, err
		}

		if w.RemoveOwner || len(w.Messages) == 0 {
			if hasExisting {
				if collectDiffs && w.RemoveOwner {
					vers, err := s.readMessageVersionsLocked(ctx, existingPK)
					if err != nil {
						return nil, err
					}
					if prevVersionsByOwner == nil {
						prevVersionsByOwner = make(map[string]map[string][8]byte, 2)
					}
					prevVersionsByOwner[w.OwnerID] = vers
				}
				if _, err := s.stmts.deleteMessagesByPK.ExecContext(ctx, existingPK); err != nil {
					return nil, err
				}
				if _, err := s.stmts.deleteSubsessionsByPK.ExecContext(ctx, existingPK); err != nil {
					return nil, err
				}
				if _, err := s.stmts.deleteSessionByPK.ExecContext(ctx, existingPK); err != nil {
					return nil, err
				}
			}
			for _, sf := range w.Sources {
				if err := s.upsertSourceLocked(ctx, sf); err != nil {
					return nil, err
				}
			}
			pendingRemovedSources = append(pendingRemovedSources, w.RemovedSources...)
			continue
		}

		incrementalMsgUpdate := false
		if hasExisting && !preEncodeBlobs && w.Incremental && len(w.Sources) > 0 && len(w.RemovedSources) == 0 && len(w.AbsorbedOwners) == 0 && len(w.BaseRevisions) == len(w.Sources) {
			incrementalMsgUpdate = s.sourcesMatchBaseLocked(ctx, w.Sources, w.BaseRevisions)
		}

		var oldVersions map[string][8]byte
		if (collectDiffs || incrementalMsgUpdate) && hasExisting {
			oldVersions, err = s.readMessageVersionsLocked(ctx, existingPK)
			if err != nil {
				return nil, err
			}
			if collectDiffs {
				if prevVersionsByOwner == nil {
					prevVersionsByOwner = make(map[string]map[string][8]byte, 2)
				}
				if _, exists := prevVersionsByOwner[w.OwnerID]; !exists {
					prevVersionsByOwner[w.OwnerID] = oldVersions
				}
			}
		}
		diffVersions := oldVersions
		if collectDiffs && len(w.AbsorbedOwners) > 0 {
			if diffVersions == nil {
				diffVersions = make(map[string][8]byte)
			}
			for _, oldOwner := range w.AbsorbedOwners {
				if oldOwner == "" || oldOwner == w.OwnerID {
					continue
				}
				absorbed, ok := prevVersionsByOwner[oldOwner]
				if !ok {
					var absorbedPK int64
					if err := s.stmts.selectSessionPK.QueryRowContext(ctx, oldOwner).Scan(&absorbedPK); err == nil {
						absorbed, err = s.readMessageVersionsLocked(ctx, absorbedPK)
						if err != nil {
							return nil, err
						}
					} else if !stderrors.Is(err, sql.ErrNoRows) {
						return nil, err
					}
				}
				for mid, ver := range absorbed {
					if _, exists := diffVersions[mid]; !exists {
						diffVersions[mid] = ver
					}
				}
			}
		}

		state := w.IndexingState
		if state == "" {
			state = "indexed"
		}
		payload := w.Payload
		if len(payload) == 0 {
			payload = []byte("{}")
		}
		var pk int64
		if err := s.stmts.upsertSession.QueryRowContext(ctx,
			s.channelScope, w.OwnerID, w.NativeID, w.CWD, state,
			TimeToUnixNano(w.LastMessageTime), w.Content, payload, pw.sessionRefs,
		).Scan(&pk); err != nil {
			return nil, err
		}

		if hasExisting {
			if !incrementalMsgUpdate {
				if _, err := s.stmts.deleteMessagesByPK.ExecContext(ctx, pk); err != nil {
					return nil, err
				}
			}
			if _, err := s.stmts.deleteSubsessionsByPK.ExecContext(ctx, pk); err != nil {
				return nil, err
			}
		}

		var keptIDs map[string]struct{}
		if incrementalMsgUpdate {
			keptIDs = make(map[string]struct{}, len(pw.msgs))
		}
		for _, pm := range pw.msgs {
			m := pm.msg
			oldVer, existed := oldVersions[m.ID]
			if incrementalMsgUpdate {
				keptIDs[m.ID] = struct{}{}
				if existed && oldVer == m.ContentVersion {
					if collectDiffs {
						diffs = append(diffs, MessageDiff{
							OwnerID:           w.OwnerID,
							MessageID:         m.ID,
							SourceTime:        m.SourceTime,
							OldExists:         true,
							OldVersion:        oldVer,
							NewVersion:        m.ContentVersion,
							OldArchive:        w.OldArchive || m.OldArchive,
							Orphan:            m.Orphan,
							TransientSnapshot: m.TransientSnapshot,
						})
					}
					continue
				}
				if existed {
					if _, err := s.stmts.deleteMessageByID.ExecContext(ctx, pk, m.ID); err != nil {
						return nil, err
					}
				}
			}
			blockBlob := pm.blockBlob
			if !preEncodeBlobs {
				blockBlob, err = EncodeBlockRefs(m.ID, m.SenderID, m.SenderName, m.SourceRefs, m.Blocks)
				if err != nil {
					return nil, err
				}
			}
			isSelf := 0
			if m.IsSelf {
				isSelf = 1
			}
			if _, err := s.stmts.insertMessage.ExecContext(ctx,
				pk, m.ID, m.SubsessionID, TimeToUnixNano(m.SourceTime),
				m.SenderID, m.SenderName, isSelf, m.Type, m.TextBytes,
				m.Status, m.ReplyTo, m.SubmessageCount,
				m.ContentVersion[:], nonNilBytes(m.TurnInfo), nonNilBytes(m.Media),
				nonNilBytes(m.Subsessions), nonNilBytes(blockBlob),
			); err != nil {
				return nil, err
			}
			if collectDiffs {
				diffOldVer, diffExisted := diffVersions[m.ID]
				diffs = append(diffs, MessageDiff{
					OwnerID:           w.OwnerID,
					MessageID:         m.ID,
					SourceTime:        m.SourceTime,
					OldExists:         diffExisted,
					OldVersion:        diffOldVer,
					NewVersion:        m.ContentVersion,
					OldArchive:        w.OldArchive || m.OldArchive,
					Orphan:            m.Orphan,
					TransientSnapshot: m.TransientSnapshot,
				})
			}
		}
		if incrementalMsgUpdate {
			for oldID := range oldVersions {
				if _, ok := keptIDs[oldID]; !ok {
					if _, err := s.stmts.deleteMessageByID.ExecContext(ctx, pk, oldID); err != nil {
						return nil, err
					}
				}
			}
		}

		for _, ps := range pw.subs {
			sub := ps.sub
			if _, err := s.stmts.insertSubsession.ExecContext(ctx,
				pk, sub.ID, sub.NativeID, sub.ParentID, sub.AnchorMessageID,
				sub.Name, sub.ReplyCount, TimeToUnixNano(sub.LastReplyTime),
				sub.Depth, sub.Evidence, sub.OrphanReason,
				nonNilBytes(sub.Payload), ps.refs,
			); err != nil {
				return nil, err
			}
		}

		for _, sf := range w.Sources {
			if err := s.upsertSourceLocked(ctx, sf); err != nil {
				return nil, err
			}
		}
		pendingRemovedSources = append(pendingRemovedSources, w.RemovedSources...)
	}
	if len(pendingRemovedSources) > 0 {
		var toCheck []string
		seen := make(map[string]bool, len(pendingRemovedSources))
		for _, lid := range pendingRemovedSources {
			if lid == "" || seen[lid] || activeSources[lid] {
				continue
			}
			seen[lid] = true
			toCheck = append(toCheck, lid)
		}
		if len(toCheck) > 0 {
			referenced, err := s.referencedSourceIDsLocked(ctx)
			if err != nil {
				return nil, err
			}
			for _, lid := range toCheck {
				if referenced[lid] {
					continue
				}
				if _, err := s.stmts.deleteSourceFile.ExecContext(ctx, lid); err != nil {
					return nil, err
				}
			}
		}
	}

	if _, err := s.writerConn.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, err
	}
	committed = true
	return diffs, nil
}

func (s *Store) beginImmediateLocked(ctx context.Context) error {
	if s.writerConn == nil {
		return sql.ErrConnDone
	}
	_, err := s.writerConn.ExecContext(ctx, "BEGIN IMMEDIATE")
	return err
}

func (s *Store) sourcesMatchBaseLocked(ctx context.Context, sources []SourceFile, base map[string]SourceBase) bool {
	for _, sf := range sources {
		expected, ok := base[sf.LogicalID]
		if !ok || expected.Generation != sf.Generation || expected.Revision < 1 {
			return false
		}
		var gen, rev int64
		if err := s.stmts.selectSourceState.QueryRowContext(ctx, sf.LogicalID).Scan(&gen, &rev); err != nil {
			return false
		}
		if gen != expected.Generation || rev != expected.Revision {
			return false
		}
	}
	return true
}

func (s *Store) upsertSourceLocked(ctx context.Context, sf SourceFile) error {
	if sf.LogicalID == "" || sf.Path == "" || sf.Generation < 1 {
		return errProjection.New("A source file requires a logical_id, path, and generation >= 1")
	}
	_, err := s.stmts.upsertSourceFile.ExecContext(ctx,
		sf.LogicalID, sf.Path, sf.Format, sf.NativeID, sf.Generation,
		sf.Identity, sf.Size, sf.ModifiedNS, sf.AcceptedOffset,
		nonNilBytes(sf.HeadTailHash), sf.Fingerprint, sf.SkippedRecords, sf.ParseError,
	)
	return err
}

// SyncDirErrors replaces unreadable-directory diagnostic markers in source_files so Diagnostics reports them accurately.
func (s *Store) SyncDirErrors(ctx context.Context, dirs []string, msg string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.beginImmediateLocked(ctx); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if _, err := s.writerConn.ExecContext(ctx, `DELETE FROM source_files WHERE format = 'dir'`); err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := s.upsertSourceLocked(ctx, SourceFile{
			LogicalID:  "__dir__:" + dir,
			Path:       dir,
			Format:     "dir",
			Generation: 1,
			ParseError: msg,
		}); err != nil {
			return err
		}
	}
	if _, err := s.writerConn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

func (s *Store) readMessageVersionsLocked(ctx context.Context, pk int64) (map[string][8]byte, error) {
	rows, err := s.stmts.selectMessageVersions.QueryContext(ctx, pk)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := make(map[string][8]byte)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var v [8]byte
		copy(v[:], raw)
		versions[id] = v
	}
	return versions, rows.Err()
}

// referencedSourceIDsLocked collects all source_files logical_ids still referenced by active sessions or subsessions.
func (s *Store) referencedSourceIDsLocked(ctx context.Context) (map[string]bool, error) {
	referenced := make(map[string]bool)
	collect := func(query string) error {
		rows, err := s.writerConn.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			if len(raw) == 0 {
				continue
			}
			var refs []SourceRef
			if json.Unmarshal(raw, &refs) != nil {
				continue
			}
			for _, ref := range refs {
				if ref.FileID != "" {
					referenced[ref.FileID] = true
				}
			}
		}
		return rows.Err()
	}
	if err := collect(`SELECT source_refs FROM sessions WHERE length(source_refs) > 2`); err != nil {
		return nil, err
	}
	if err := collect(`SELECT source_refs FROM subsessions WHERE length(source_refs) > 2`); err != nil {
		return nil, err
	}
	return referenced, nil
}

// DeleteOwners removes disappeared owner sessions and their messages/subsessions atomically.
// Source files still referenced by any remaining active session or subsession are never deleted.
func (s *Store) DeleteOwners(ctx context.Context, ownerIDs []string, sourceLogicalIDs []string) error {
	if len(ownerIDs) == 0 && len(sourceLogicalIDs) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.beginImmediateLocked(ctx); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	candidateSources := make(map[string]bool, len(sourceLogicalIDs))
	for _, lid := range sourceLogicalIDs {
		if lid != "" {
			candidateSources[lid] = true
		}
	}
	collectRawRefs := func(raw []byte) {
		if len(raw) <= 2 {
			return
		}
		var refs []SourceRef
		if json.Unmarshal(raw, &refs) != nil {
			return
		}
		for _, ref := range refs {
			if ref.FileID != "" {
				candidateSources[ref.FileID] = true
			}
		}
	}
	for _, ownerID := range ownerIDs {
		var pk int64
		var sessRefs []byte
		err := s.writerConn.QueryRowContext(ctx, `SELECT pk, source_refs FROM sessions WHERE id = ?`, ownerID).Scan(&pk, &sessRefs)
		if stderrors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		collectRawRefs(sessRefs)
		if subRows, qerr := s.writerConn.QueryContext(ctx, `SELECT source_refs FROM subsessions WHERE session_pk = ? AND length(source_refs) > 2`, pk); qerr == nil {
			for subRows.Next() {
				var subRefs []byte
				if subRows.Scan(&subRefs) == nil {
					collectRawRefs(subRefs)
				}
			}
			_ = subRows.Close()
		}
		if _, err := s.stmts.deleteMessagesByPK.ExecContext(ctx, pk); err != nil {
			return err
		}
		if _, err := s.stmts.deleteSubsessionsByPK.ExecContext(ctx, pk); err != nil {
			return err
		}
		if _, err := s.stmts.deleteSessionByPK.ExecContext(ctx, pk); err != nil {
			return err
		}
	}
	if len(candidateSources) > 0 {
		referenced, err := s.referencedSourceIDsLocked(ctx)
		if err != nil {
			return err
		}
		for lid := range candidateSources {
			if referenced[lid] {
				continue
			}
			if _, err := s.stmts.deleteSourceFile.ExecContext(ctx, lid); err != nil {
				return err
			}
		}
	}
	if _, err := s.writerConn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// RemoveMissingSession deletes a session only if its recorded source revisions are still current and confirm() still says missing.
// Source files reassigned to another remaining active session or subsession are preserved.
func (s *Store) RemoveMissingSession(ctx context.Context, row SessionRow, files []SourceFile, confirm func() (bool, error)) (bool, error) {
	if row.ID == "" || len(files) == 0 || confirm == nil {
		return false, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.beginImmediateLocked(ctx); err != nil {
		return false, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = s.writerConn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	for _, file := range files {
		var rev int64
		err := s.writerConn.QueryRowContext(ctx, `SELECT revision FROM source_files WHERE logical_id = ?`, file.LogicalID).Scan(&rev)
		if err != nil || rev != file.Revision {
			return false, nil
		}
	}
	missing, err := confirm()
	if err != nil || !missing {
		return false, err
	}
	var pk int64
	err = s.stmts.selectSessionPK.QueryRowContext(ctx, row.ID).Scan(&pk)
	if stderrors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := s.stmts.deleteMessagesByPK.ExecContext(ctx, pk); err != nil {
		return false, err
	}
	if _, err := s.stmts.deleteSubsessionsByPK.ExecContext(ctx, pk); err != nil {
		return false, err
	}
	if _, err := s.stmts.deleteSessionByPK.ExecContext(ctx, pk); err != nil {
		return false, err
	}
	referenced, err := s.referencedSourceIDsLocked(ctx)
	if err != nil {
		return false, err
	}
	for _, file := range files {
		if file.LogicalID == "" || referenced[file.LogicalID] {
			continue
		}
		if _, err := s.stmts.deleteSourceFile.ExecContext(ctx, file.LogicalID); err != nil {
			return false, err
		}
	}
	if _, err := s.writerConn.ExecContext(ctx, "COMMIT"); err != nil {
		return false, err
	}
	committed = true
	return true, nil
}

// Source looks up one confirmed source_files row by logical_id.
func (s *Store) Source(ctx context.Context, logicalID string) (SourceFile, bool, error) {
	var sf SourceFile
	err := s.readerDB.QueryRowContext(ctx,
		`SELECT logical_id, path, format, native_id, generation, revision, identity, size, modified_ns, accepted_offset, head_tail_hash, fingerprint, skipped_records, parse_error
FROM source_files WHERE logical_id = ?`, logicalID,
	).Scan(
		&sf.LogicalID, &sf.Path, &sf.Format, &sf.NativeID, &sf.Generation, &sf.Revision,
		&sf.Identity, &sf.Size, &sf.ModifiedNS, &sf.AcceptedOffset,
		&sf.HeadTailHash, &sf.Fingerprint, &sf.SkippedRecords, &sf.ParseError,
	)
	if stderrors.Is(err, sql.ErrNoRows) {
		return SourceFile{}, false, nil
	}
	return sf, err == nil, err
}

// SourcesByPrefix returns the root source_files row (logical_id == rootLogicalID) plus all child member rows
// whose logical_id starts with rootLogicalID+"/" using the primary key B-tree index (M8-2).
func (s *Store) SourcesByPrefix(ctx context.Context, rootLogicalID string) ([]SourceFile, error) {
	rows, err := s.readerDB.QueryContext(ctx,
		`SELECT logical_id, path, format, native_id, generation, revision, identity, size, modified_ns, accepted_offset, head_tail_hash, fingerprint, skipped_records, parse_error
FROM source_files WHERE logical_id = ? OR (logical_id >= ? AND logical_id < ?)`,
		rootLogicalID, rootLogicalID+"/", rootLogicalID+"0",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceFile
	for rows.Next() {
		var sf SourceFile
		if err := rows.Scan(
			&sf.LogicalID, &sf.Path, &sf.Format, &sf.NativeID, &sf.Generation, &sf.Revision,
			&sf.Identity, &sf.Size, &sf.ModifiedNS, &sf.AcceptedOffset,
			&sf.HeadTailHash, &sf.Fingerprint, &sf.SkippedRecords, &sf.ParseError,
		); err != nil {
			return nil, err
		}
		out = append(out, sf)
	}
	return out, rows.Err()
}

// SourcePaths returns the set of all non-dir source paths already committed in source_files (M8-1).
func (s *Store) SourcePaths(ctx context.Context) (map[string]bool, error) {
	rows, err := s.readerDB.QueryContext(ctx, `SELECT path FROM source_files WHERE format <> 'dir'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paths := make(map[string]bool)
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths[p] = true
	}
	return paths, rows.Err()
}

// WalkSources visits all rows in source_files.
func (s *Store) WalkSources(ctx context.Context, consume func(SourceFile) error) error {
	rows, err := s.readerDB.QueryContext(ctx,
		`SELECT logical_id, path, format, native_id, generation, revision, identity, size, modified_ns, accepted_offset, head_tail_hash, fingerprint, skipped_records, parse_error FROM source_files`,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sf SourceFile
		if err := rows.Scan(
			&sf.LogicalID, &sf.Path, &sf.Format, &sf.NativeID, &sf.Generation, &sf.Revision,
			&sf.Identity, &sf.Size, &sf.ModifiedNS, &sf.AcceptedOffset,
			&sf.HeadTailHash, &sf.Fingerprint, &sf.SkippedRecords, &sf.ParseError,
		); err != nil {
			return err
		}
		if err := consume(sf); err != nil {
			return err
		}
	}
	return rows.Err()
}

// OwnerExists reports whether ownerID currently exists in sessions.db.
func (s *Store) OwnerExists(ctx context.Context, ownerID string) bool {
	var pk int64
	return s.readerDB.QueryRowContext(ctx, `SELECT pk FROM sessions WHERE id = ?`, ownerID).Scan(&pk) == nil
}

// OwnerIndexed reports whether ownerID currently exists in sessions.db with indexing_state = 'indexed'.
func (s *Store) OwnerIndexed(ctx context.Context, ownerID string) bool {
	var pk int64
	return s.readerDB.QueryRowContext(ctx, `SELECT pk FROM sessions WHERE id = ? AND indexing_state = 'indexed'`, ownerID).Scan(&pk) == nil
}

// SessionSourceFileIDs returns the sorted unique source file logical IDs referenced by the committed session row
// for ownerID, along with whether the session is currently in indexing_state = 'indexed'.
func (s *Store) SessionSourceFileIDs(ctx context.Context, ownerID string) ([]string, bool, error) {
	var state string
	var raw []byte
	err := s.readerDB.QueryRowContext(ctx, `SELECT indexing_state, source_refs FROM sessions WHERE id = ?`, ownerID).Scan(&state, &raw)
	if stderrors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var refs []SourceRef
	if len(raw) > 2 {
		if uerr := json.Unmarshal(raw, &refs); uerr != nil {
			return nil, state == "indexed", nil
		}
	}
	seen := make(map[string]bool, len(refs))
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.FileID != "" && !seen[ref.FileID] {
			seen[ref.FileID] = true
			out = append(out, ref.FileID)
		}
	}
	slices.Sort(out)
	return out, state == "indexed", nil
}

// SubsessionOwner finds the owning session (id, native_id) currently holding a subsession with nativeID.
func (s *Store) SubsessionOwner(ctx context.Context, nativeID string) (ownerID, ownerNativeID string, found bool, err error) {
	err = s.readerDB.QueryRowContext(ctx,
		`SELECT s.id, s.native_id FROM subsessions sub JOIN sessions s ON s.pk = sub.session_pk WHERE sub.native_id = ? LIMIT 1`,
		nativeID,
	).Scan(&ownerID, &ownerNativeID)
	if stderrors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return ownerID, ownerNativeID, err == nil, err
}

// SessionSubsessionNativeIDs returns the native IDs of subsessions currently committed under ownerID.
func (s *Store) SessionSubsessionNativeIDs(ctx context.Context, ownerID string) ([]string, error) {
	rows, err := s.readerDB.QueryContext(ctx,
		`SELECT sub.native_id FROM subsessions sub JOIN sessions s ON s.pk = sub.session_pk WHERE s.id = ?`,
		ownerID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, rows.Err()
}

// SubsessionOwnerNatives returns a map from committed subsession native_id to its owning session's native_id.
func (s *Store) SubsessionOwnerNatives(ctx context.Context) (map[string]string, error) {
	rows, err := s.readerDB.QueryContext(ctx,
		`SELECT sub.native_id, s.native_id FROM subsessions sub JOIN sessions s ON s.pk = sub.session_pk`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var subID, ownerNativeID string
		if err := rows.Scan(&subID, &ownerNativeID); err != nil {
			return nil, err
		}
		if subID != "" && ownerNativeID != "" {
			out[subID] = ownerNativeID
		}
	}
	return out, rows.Err()
}

// SessionNativeID returns the stored native_id for ownerID when present.
func (s *Store) SessionNativeID(ctx context.Context, ownerID string) (string, bool, error) {
	var nativeID string
	err := s.readerDB.QueryRowContext(ctx, `SELECT native_id FROM sessions WHERE id = ?`, ownerID).Scan(&nativeID)
	if stderrors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return nativeID, err == nil, err
}

// OldestIndexedAt returns the earliest non-zero last_message_time across all indexed sessions in this scope.
func (s *Store) OldestIndexedAt(ctx context.Context) (time.Time, error) {
	if s.readerDB == nil {
		return time.Time{}, nil
	}
	var minNS sql.NullInt64
	err := s.readerDB.QueryRowContext(ctx,
		`SELECT MIN(last_message_time) FROM sessions WHERE scope = ? AND indexing_state = 'indexed' AND last_message_time > 0`,
		s.channelScope,
	).Scan(&minNS)
	if err != nil {
		return time.Time{}, err
	}
	if !minNS.Valid || minNS.Int64 <= 0 {
		return time.Time{}, nil
	}
	return UnixNanoToTime(minNS.Int64), nil
}

// SessionOwnerIDs returns all session IDs currently indexed in sessions.db for this scope.
func (s *Store) SessionOwnerIDs(ctx context.Context) ([]string, error) {
	rows, err := s.readerDB.QueryContext(ctx, `SELECT id FROM sessions WHERE scope = ?`, s.channelScope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, rows.Err()
}

// Diagnostics reads diagnostic counts from source_files and subsessions.
func (s *Store) Diagnostics(ctx context.Context) (Diagnostics, error) {
	var d Diagnostics
	if err := s.readerDB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(skipped_records), 0), COALESCE(SUM(CASE WHEN parse_error <> '' THEN 1 ELSE 0 END), 0) FROM source_files`,
	).Scan(&d.SkippedRecords, &d.ParseFailures); err != nil {
		return Diagnostics{}, err
	}
	if err := s.readerDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM subsessions WHERE orphan_reason <> ''`,
	).Scan(&d.Orphans); err != nil {
		return Diagnostics{}, err
	}
	rows, err := s.readerDB.QueryContext(ctx,
		`SELECT orphan_reason, COUNT(*) FROM subsessions WHERE orphan_reason <> '' GROUP BY orphan_reason`,
	)
	if err != nil {
		return Diagnostics{}, err
	}
	defer rows.Close()
	d.OrphanReasons = make(map[string]int)
	for rows.Next() {
		var reason string
		var count int
		if err := rows.Scan(&reason, &count); err != nil {
			return Diagnostics{}, err
		}
		d.OrphanReasons[reason] = count
	}
	return d, rows.Err()
}

func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}
