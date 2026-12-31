package db

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"hash/fnv"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// LibraryTx exposes only library data access on the business transaction.
type LibraryTx struct {
	tx                  *gorm.DB
	readOnly            bool
	touchedIdentityURIs map[string]struct{}
}

func (w *LibraryTx) recordTouchedIdentityURI(uri string) {
	if uri == "" {
		return
	}
	if w.touchedIdentityURIs == nil {
		w.touchedIdentityURIs = make(map[string]struct{})
	}
	w.touchedIdentityURIs[uri] = struct{}{}
}

func (s *Store) initLibrary(ctx context.Context) error {
	if err := s.handle.AutoMigrate(ctx, &model.LibraryNode{}, &model.LibraryDefinition{}, &model.LibraryTableView{}, &model.LibraryRow{}, &model.LibraryMember{}, &model.LibraryRelation{}, &model.LibraryIdentityRef{}, &model.LibraryReceipt{}, &model.LibraryAutoIndex{}); err != nil {
		return err
	}
	if s.handle.Write().WithContext(ctx).Migrator().HasColumn("library_rows", "knowledge_key") {
		if err := s.handle.Write().WithContext(ctx).Exec("ALTER TABLE library_rows DROP COLUMN knowledge_key").Error; err != nil {
			return err
		}
	}
	if s.handle.Write().WithContext(ctx).Migrator().HasColumn("library_rows", "provenance") {
		if err := s.handle.Write().WithContext(ctx).Exec("ALTER TABLE library_rows DROP COLUMN provenance").Error; err != nil {
			return err
		}
	}
	if s.handle.Write().WithContext(ctx).Migrator().HasColumn("library_receipts", "details") {
		if err := s.handle.Write().WithContext(ctx).Exec("ALTER TABLE library_receipts DROP COLUMN details").Error; err != nil {
			return err
		}
	}
	if err := s.handle.Write().WithContext(ctx).Exec("UPDATE library_views SET query_revision = 1 WHERE query_revision <= 0").Error; err != nil {
		return err
	}
	now := sqltype.NormalizeTime(time.Now())
	emptyTags, _ := sqltype.ParseJSON([]byte("[]"))
	root := model.LibraryNode{ID: base.NewLibraryNodeID(), Name: "", NameDigest: libraryNameDigest(""), Kind: "directory", Tags: emptyTags, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "parent_id"}, {Name: "name_digest"}}, DoNothing: true}).Create(&root).Error; err != nil {
		return err
	}
	if err := s.migrateSuffixlessLibraryNodes(ctx); err != nil {
		return err
	}
	if err := s.backfillLibraryTableUpdatedAt(ctx); err != nil {
		return err
	}
	if s.handle.Backend() == database.SQLite {
		return s.migrateSQLiteLibraryRowsJSONB(ctx)
	}
	return nil
}

const settingLibraryTableUpdatedAtV6 = "v6_table_updated_at_backfilled"

// backfillLibraryTableUpdatedAt runs once per database (guarded by kv_store) to align legacy table nodes'
// updated_at with their latest row update without touching revision.
func (s *Store) backfillLibraryTableUpdatedAt(ctx context.Context) error {
	done, err := s.migrationDone(ctx, settingLibraryTableUpdatedAtV6)
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	if err := s.handle.Write().WithContext(ctx).Exec(
		`UPDATE library_nodes
		 SET updated_at = (SELECT MAX(r.updated_at) FROM library_rows r WHERE r.table_id = library_nodes.id)
		 WHERE kind = 'table'
		   AND EXISTS (
		     SELECT 1 FROM library_rows r
		     WHERE r.table_id = library_nodes.id AND r.updated_at > library_nodes.updated_at
		   )`,
	).Error; err != nil {
		return err
	}
	return s.markMigrationDone(ctx, settingLibraryTableUpdatedAtV6)
}

// migrateSQLiteLibraryRowsJSONB idempotently converts legacy SQLite TEXT library_rows.values to binary JSONB in 5,000-row chunks.
// Rollback SQL: UPDATE library_rows SET "values" = json("values")
func (s *Store) migrateSQLiteLibraryRowsJSONB(ctx context.Context) error {
	for {
		res := s.handle.Write().WithContext(ctx).Exec(
			`UPDATE library_rows SET "values" = jsonb("values") WHERE id IN (SELECT id FROM library_rows WHERE typeof("values") = 'text' LIMIT 5000)`,
		)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
	}
}

// migrateSuffixlessLibraryNodes idempotently strips legacy .md / .data suffixes from document and table nodes,
// skipping any node whose suffixless name would collide with an existing sibling in the same directory.
func (s *Store) migrateSuffixlessLibraryNodes(ctx context.Context) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var candidates []model.LibraryNode
		if err := tx.Where("(kind = 'document' AND name LIKE '%.md') OR (kind = 'table' AND name LIKE '%.data')").Order("id ASC").Find(&candidates).Error; err != nil {
			return err
		}
		if len(candidates) == 0 {
			return nil
		}
		now := sqltype.NormalizeTime(time.Now())
		renamed := 0
		for _, node := range candidates {
			var stripped string
			switch node.Kind {
			case "document":
				if !strings.HasSuffix(node.Name, ".md") {
					continue
				}
				stripped = strings.TrimSuffix(node.Name, ".md")
			case "table":
				if !strings.HasSuffix(node.Name, ".data") {
					continue
				}
				stripped = strings.TrimSuffix(node.Name, ".data")
			default:
				continue
			}
			if stripped == "" {
				continue
			}
			newDigest := libraryNameDigest(stripped)
			var conflict []int
			if err := tx.Model(&model.LibraryNode{}).Select("1").Where("parent_id = ? AND name_digest = ? AND id <> ?", node.ParentID, newDigest, node.ID).Limit(1).Scan(&conflict).Error; err != nil {
				return err
			}
			if len(conflict) > 0 {
				continue
			}
			if err := tx.Model(&model.LibraryNode{}).Where("id = ?", node.ID).Updates(map[string]any{
				"name":        stripped,
				"name_digest": newDigest,
				"revision":    gorm.Expr("revision + 1"),
				"updated_at":  now,
			}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.SearchObject{}).Where("key = ? AND kind IN ?", string(node.ID), []string{"document", "table"}).Update("title", stripped).Error; err != nil {
				return err
			}
			renamed++
		}
		if renamed > 0 {
			w := &LibraryTx{tx: tx}
			if err := w.TouchSearch(); err != nil {
				return err
			}
		}
		return nil
	})
}

// LibraryRead provides a read transaction without initializing objects.
func (s *Store) LibraryRead(ctx context.Context, fn func(*LibraryTx) error) error {
	if tx, ok := ctx.Value(txContextKey{}).(*gorm.DB); ok && tx != nil {
		return fn(&LibraryTx{tx: tx.WithContext(ctx), readOnly: true})
	}
	return s.handle.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error { return fn(&LibraryTx{tx: tx, readOnly: true}) })
}

const pgLibraryGlobalLockKey int64 = 0x57535f474c4f4241 // "WS_GLOBA"

func pgLibraryTableLockKey(tableID base.LibraryNodeID) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("ws:table:"))
	_, _ = h.Write([]byte(tableID))
	key := int64(h.Sum64())
	if key == pgLibraryGlobalLockKey {
		key++
	}
	return key
}

type libraryWriteHeldKey struct{}

// WithLibraryAtomicLock acquires the library write semaphore before opening an outer morning.db
// write transaction (global lock order: libraryWrites -> morning.db WriteTx) so nested LibraryWrite
// or LibraryTableWrite calls inside atomic approval never AB-BA deadlock against concurrent writers.
func (s *Store) WithLibraryAtomicLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || ctx.Value(libraryWriteHeldKey{}) == s {
		return fn(ctx)
	}
	if s.handle.Backend() != database.PostgreSQL {
		select {
		case s.libraryWrites <- struct{}{}:
			defer func() { <-s.libraryWrites }()
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		select {
		case s.pgLibraryWrites <- struct{}{}:
			defer func() { <-s.pgLibraryWrites }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fn(context.WithValue(ctx, libraryWriteHeldKey{}, s))
}

// LibraryWrite serializes shared identity, capacity and cross-table transactions on the root row.
// Updating before reading also obtains SQLite's writer reservation; PostgreSQL acquires the global advisory lock.
func (s *Store) LibraryWrite(ctx context.Context, fn func(*LibraryTx) error) error {
	if ctx.Value(libraryWriteHeldKey{}) != s {
		if s.handle.Backend() != database.PostgreSQL {
			select {
			case s.libraryWrites <- struct{}{}:
				defer func() { <-s.libraryWrites }()
			case <-ctx.Done():
				return ctx.Err()
			}
		} else {
			select {
			case s.pgLibraryWrites <- struct{}{}:
				defer func() { <-s.pgLibraryWrites }()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	var touched []string
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if tx.Dialector.Name() == "postgres" {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", pgLibraryGlobalLockKey).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&model.LibraryNode{}).Where("parent_id = ? AND name = ?", "", "").UpdateColumn("revision", gorm.Expr("revision")).Error; err != nil {
			return err
		}
		wtx := &LibraryTx{tx: tx.Session(&gorm.Session{SkipDefaultTransaction: true})}
		if err := fn(wtx); err != nil {
			return err
		}
		if len(wtx.touchedIdentityURIs) > 0 {
			touched = slices.Collect(maps.Keys(wtx.touchedIdentityURIs))
		}
		return nil
	})
	if err == nil && len(touched) > 0 {
		s.runAfterUnlock(ctx, func() {
			s.dirIndex.patchIdentities(WithoutTx(context.WithoutCancel(ctx)), touched)
		})
	}
	return err
}

// LibraryTableWrite serializes single-table row mutations per table on PostgreSQL using a two-level
// advisory lock hierarchy (shared global lock + exclusive per-table lock) bounded by an in-process pool
// semaphore (capacity 4) so writes to different tables execute concurrently without starving readers or
// deadlocking against tree/schema operations. On SQLite, it falls back to LibraryWrite.
func (s *Store) LibraryTableWrite(ctx context.Context, tableID base.LibraryNodeID, fn func(*LibraryTx) error) error {
	if s.handle.Backend() != database.PostgreSQL || tableID == "" {
		return s.LibraryWrite(ctx, fn)
	}
	if ctx.Value(libraryWriteHeldKey{}) != s {
		select {
		case s.pgLibraryWrites <- struct{}{}:
			defer func() { <-s.pgLibraryWrites }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var touched []string
	err := s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock_shared(?)", pgLibraryGlobalLockKey).Error; err != nil {
			return err
		}
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", pgLibraryTableLockKey(tableID)).Error; err != nil {
			return err
		}
		wtx := &LibraryTx{tx: tx.Session(&gorm.Session{SkipDefaultTransaction: true})}
		if err := fn(wtx); err != nil {
			return err
		}
		if len(wtx.touchedIdentityURIs) > 0 {
			touched = slices.Collect(maps.Keys(wtx.touchedIdentityURIs))
		}
		return nil
	})
	if err == nil && len(touched) > 0 {
		s.runAfterUnlock(ctx, func() {
			s.dirIndex.patchIdentities(WithoutTx(context.WithoutCancel(ctx)), touched)
		})
	}
	return err
}

func (s *Store) LibrarySnapshot(ctx context.Context, fn func(*LibraryTx) error) error {
	return s.handle.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error { return fn(&LibraryTx{tx: tx, readOnly: true}) }, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

// Node resolves a path or a stable binding; when a suffixed .md/.data path misses, it falls back to the suffixless node of matching kind.
func (w *LibraryTx) Node(target model.LibraryTarget) (model.LibraryNode, error) {
	var node model.LibraryNode
	if (target.Path == "") == (target.Ref == nil) {
		return node, model.LibraryFailure("invalid_field", "Specify exactly one path or ref")
	}
	if target.Ref != nil {
		if err := target.Ref.NodeID.Validate(); err != nil {
			return node, model.LibraryFailure("invalid_field", "Invalid bound node identity")
		}
		err := w.tx.Where("id = ?", target.Ref.NodeID).First(&node).Error
		if err == gorm.ErrRecordNotFound {
			return node, model.LibraryFailure("not_found", "Bound target is missing")
		}
		return node, err
	}
	p, e := model.LibraryPath(target.Path)
	if e != nil {
		return node, e
	}
	node, err := w.resolveExactPath(p)
	if err == nil {
		return node, nil
	}
	if failure, ok := errors.AsType[*model.LibraryError](err); !ok || failure.Code != "not_found" {
		return node, err
	}
	var stripped, expectedKind string
	switch {
	case strings.HasSuffix(p, ".md"):
		stripped, expectedKind = strings.TrimSuffix(p, ".md"), "document"
	case strings.HasSuffix(p, ".data"):
		stripped, expectedKind = strings.TrimSuffix(p, ".data"), "table"
	default:
		return node, err
	}
	if stripped == "" || stripped == "/" || strings.HasSuffix(stripped, "/") {
		return node, err
	}
	if _, invalid := model.LibraryPath(stripped); invalid != nil {
		return node, err
	}
	candidate, fallbackErr := w.resolveExactPath(stripped)
	if fallbackErr == nil && candidate.Kind == expectedKind {
		return candidate, nil
	}
	return node, err
}

func (w *LibraryTx) resolveExactPath(p string) (model.LibraryNode, error) {
	var node model.LibraryNode
	relative := strings.TrimPrefix(p, "/")
	if err := w.tx.Where("parent_id = ? AND name = ?", "", "").First(&node).Error; err != nil {
		return node, err
	}
	if relative == "" {
		return node, nil
	}
	for segment := range strings.SplitSeq(relative, "/") {
		var child model.LibraryNode
		err := w.tx.Where("parent_id = ? AND name = ?", node.ID, segment).First(&child).Error
		if err == gorm.ErrRecordNotFound {
			return child, model.LibraryFailure("not_found", "Target path is missing")
		}
		if err != nil {
			return child, err
		}
		node = child
	}
	return node, nil
}

// LibraryPathExists reports whether an exact Library path currently exists in library_nodes.
func (s *Store) LibraryPathExists(ctx context.Context, p string) (bool, error) {
	var exists bool
	err := s.LibraryRead(ctx, func(w *LibraryTx) error {
		_, rErr := w.resolveExactPath(p)
		if rErr == nil {
			exists = true
			return nil
		}
		if errors.Is(rErr, gorm.ErrRecordNotFound) {
			return nil
		}
		if wsErr, ok := errors.AsType[*model.LibraryError](rErr); ok && wsErr.Code == "not_found" {
			return nil
		}
		return rErr
	})
	return exists, err
}

// Path returns the current path for stable identity.
func (w *LibraryTx) Path(node model.LibraryNode) (string, error) {
	parts := []string{}
	for node.ParentID != "" {
		parts = append(parts, node.Name)
		var parent model.LibraryNode
		if err := w.tx.Where("id = ?", node.ParentID).First(&parent).Error; err != nil {
			return "", err
		}
		node = parent
	}
	p := ""
	for _, part := range slices.Backward(parts) {
		p += "/" + part
	}
	if p == "" {
		p = "/"
	}
	return p, nil
}

// LibraryNodeListRow carries node metadata and SQL-computed content byte length without loading content blobs.
type LibraryNodeListRow struct {
	ID          base.LibraryNodeID `gorm:"column:id"`
	ParentID    base.LibraryNodeID `gorm:"column:parent_id"`
	Name        string             `gorm:"column:name"`
	NameDigest  string             `gorm:"column:name_digest"`
	Kind        string             `gorm:"column:kind"`
	Description string             `gorm:"column:description"`
	Tags        sqltype.JSON       `gorm:"column:tags"`
	Revision    int64              `gorm:"column:revision"`
	CreatedAt   time.Time          `gorm:"column:created_at"`
	UpdatedAt   time.Time          `gorm:"column:updated_at"`
	SizeBytes   int64              `gorm:"column:size_bytes"`
}

func (r LibraryNodeListRow) Node() model.LibraryNode {
	return model.LibraryNode{
		ID:          r.ID,
		ParentID:    r.ParentID,
		Name:        r.Name,
		NameDigest:  r.NameDigest,
		Kind:        r.Kind,
		Description: r.Description,
		Tags:        r.Tags,
		Revision:    r.Revision,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

// ChildrenWithSize lists a bounded page of direct children with SQL octet_length(content) without loading content blobs.
func (w *LibraryTx) ChildrenWithSize(parent base.LibraryNodeID, after string, limit int) ([]LibraryNodeListRow, error) {
	if limit < 1 || limit > 100 {
		return nil, model.LibraryFailure("limit_exceeded", "List limit must be 1..100")
	}
	rows := []LibraryNodeListRow{}
	err := w.tx.Table("library_nodes").
		Select("id, parent_id, name, name_digest, kind, description, tags, revision, created_at, updated_at, octet_length(content) AS size_bytes").
		Where("parent_id = ? AND name > ?", parent, after).
		Order("name").
		Limit(limit).
		Scan(&rows).Error
	return rows, err
}

// LibraryNodeItemCounts batch-counts direct children for directories and rows for tables with GROUP BY (zero N+1).
func (w *LibraryTx) LibraryNodeItemCounts(dirIDs, tableIDs []base.LibraryNodeID) (map[base.LibraryNodeID]int64, error) {
	out := make(map[base.LibraryNodeID]int64, len(dirIDs)+len(tableIDs))
	type countRow struct {
		ID  base.LibraryNodeID `gorm:"column:id"`
		Cnt int64              `gorm:"column:cnt"`
	}
	if len(dirIDs) > 0 {
		sorted := slices.Clone(dirIDs)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
		for _, id := range sorted {
			out[id] = 0
		}
		for chunk := range slices.Chunk(sorted, 500) {
			var rows []countRow
			if err := w.tx.Table("library_nodes").
				Select("parent_id AS id, COUNT(*) AS cnt").
				Where("parent_id IN ?", chunk).
				Group("parent_id").
				Scan(&rows).Error; err != nil {
				return nil, err
			}
			for _, r := range rows {
				out[r.ID] = r.Cnt
			}
		}
	}
	if len(tableIDs) > 0 {
		sorted := slices.Clone(tableIDs)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
		for _, id := range sorted {
			out[id] = 0
		}
		for chunk := range slices.Chunk(sorted, 500) {
			var rows []countRow
			if err := w.tx.Table("library_rows").
				Select("table_id AS id, COUNT(*) AS cnt").
				Where("table_id IN ?", chunk).
				Group("table_id").
				Scan(&rows).Error; err != nil {
				return nil, err
			}
			for _, r := range rows {
				out[r.ID] = r.Cnt
			}
		}
	}
	return out, nil
}

func (w *LibraryTx) FindNodes(nameContains string, limit int) ([]model.LibraryNodeMatch, error) {
	return w.FindNodesByKind("", nameContains, limit)
}

func (w *LibraryTx) FindNodesByKind(kind, nameContains string, limit int) ([]model.LibraryNodeMatch, error) {
	return w.FindNodesQuery(model.LibraryNodeQuery{
		Kind:         kind,
		NameContains: nameContains,
		Limit:        limit,
	})
}

func (w *LibraryTx) FindNodesQuery(q model.LibraryNodeQuery) ([]model.LibraryNodeMatch, error) {
	var pattern *regexp.Regexp
	if q.NameContains != "" {
		var err error
		pattern, err = regexp.Compile("(?i)" + regexp.QuoteMeta(q.NameContains))
		if err != nil {
			return nil, model.LibraryFailure("invalid_field", "Name search query is too long")
		}
	}
	var nodes []LibraryNodeListRow
	query := w.tx.Table("library_nodes").
		Select("id, parent_id, name, kind, description, tags, created_at, updated_at, octet_length(content) AS size_bytes").
		Where("parent_id <> ''")
	if q.Kind != "" {
		query = query.Where("kind = ?", q.Kind)
	}
	if err := query.Scan(&nodes).Error; err != nil {
		return nil, err
	}
	type match struct {
		node   LibraryNodeListRow
		name   string
		tags   []string
		folded string
		prefix bool
	}
	matches := make([]match, 0, len(nodes))
	for _, node := range nodes {
		tags := model.DecodeLibraryTags(node.Tags)
		if len(q.Tags) > 0 {
			hasAll := true
			for _, required := range q.Tags {
				if !slices.Contains(tags, required) {
					hasAll = false
					break
				}
			}
			if !hasAll {
				continue
			}
		}
		name := node.Name
		switch node.Kind {
		case "document":
			name = strings.TrimSuffix(name, ".md")
		case "table":
			name = strings.TrimSuffix(name, ".data")
		}
		if pattern == nil {
			matches = append(matches, match{node: node, name: name, tags: tags, folded: strings.ToLower(name)})
			continue
		}
		if indices := pattern.FindStringIndex(name); indices != nil {
			matches = append(matches, match{node: node, name: name, tags: tags, folded: strings.ToLower(name), prefix: indices[0] == 0})
		}
	}
	sortMode := q.Sort
	if sortMode == "" {
		if q.NameContains != "" {
			sortMode = "relevance"
		} else {
			sortMode = "updated_desc"
		}
	}
	slices.SortFunc(matches, func(left, right match) int {
		switch sortMode {
		case "updated_desc":
			if c := right.node.UpdatedAt.Compare(left.node.UpdatedAt); c != 0 {
				return c
			}
			return cmp.Compare(right.node.ID, left.node.ID)
		case "name_asc":
			return cmp.Or(cmp.Compare(left.folded, right.folded), cmp.Compare(left.node.ID, right.node.ID))
		default:
			if left.prefix != right.prefix {
				if left.prefix {
					return -1
				}
				return 1
			}
			return cmp.Or(cmp.Compare(left.folded, right.folded), cmp.Compare(left.node.ID, right.node.ID))
		}
	})
	if q.After != "" {
		idx := slices.IndexFunc(matches, func(m match) bool { return m.node.ID == q.After })
		if idx < 0 || idx+1 >= len(matches) {
			return []model.LibraryNodeMatch{}, nil
		}
		matches = matches[idx+1:]
	}
	if q.Limit <= 0 || len(matches) == 0 {
		return []model.LibraryNodeMatch{}, nil
	}
	out := make([]model.LibraryNodeMatch, 0, min(q.Limit, len(matches)))
	for offset := 0; offset < len(matches) && len(out) < q.Limit; {
		need := q.Limit - len(out)
		end := min(offset+need, len(matches))
		chunk := matches[offset:end]
		offset = end
		chunkIDs := make([]base.LibraryNodeID, 0, len(chunk))
		var dirIDs, tableIDs []base.LibraryNodeID
		for _, m := range chunk {
			chunkIDs = append(chunkIDs, m.node.ID)
			switch m.node.Kind {
			case "directory":
				dirIDs = append(dirIDs, m.node.ID)
			case "table":
				tableIDs = append(tableIDs, m.node.ID)
			}
		}
		summaries, err := w.LibraryNodesWithPaths(chunkIDs)
		if err != nil {
			return nil, err
		}
		counts, err := w.LibraryNodeItemCounts(dirIDs, tableIDs)
		if err != nil {
			return nil, err
		}
		for _, m := range chunk {
			summary, ok := summaries[m.node.ID]
			if !ok {
				continue
			}
			item := model.LibraryNodeMatch{
				NodeID:      m.node.ID,
				ParentID:    m.node.ParentID,
				Path:        summary.Path,
				Kind:        m.node.Kind,
				Name:        m.name,
				Description: m.node.Description,
				Tags:        m.tags,
				CreatedAt:   m.node.CreatedAt,
				UpdatedAt:   m.node.UpdatedAt,
			}
			switch m.node.Kind {
			case "document", "dashboard":
				item.SizeBytes = new(m.node.SizeBytes)
			case "directory", "table":
				item.ItemCount = new(counts[m.node.ID])
			}
			out = append(out, item)
		}
	}
	return out, nil
}

func (w *LibraryTx) TableAutoIndexes(tableID base.LibraryNodeID) ([]model.LibraryAutoIndex, error) {
	var rows []model.LibraryAutoIndex
	err := w.tx.Where("table_id = ?", tableID).Order("priority DESC, last_used_at DESC, name ASC").Find(&rows).Error
	return rows, err
}

// ETag guards node identity and changes, including direct-child membership for directories.
func LibraryETag(node model.LibraryNode) string {
	return fmt.Sprintf("%s-%d", node.ID, node.Revision)
}

// CheckLibraryWritable rejects writes to the Library root itself.
func CheckLibraryWritable(p string) error {
	if _, e := model.LibraryPath(p); e != nil {
		return e
	}
	if p == "/" {
		return model.LibraryFailure("permission_denied", "The Library itself cannot be changed")
	}
	return nil
}

// CreateNode creates only under an existing directory, without overwriting a sibling.
func (w *LibraryTx) CreateNode(p, kind, content string) (model.LibraryNode, error) {
	var node model.LibraryNode
	if err := CheckLibraryWritable(p); err != nil {
		return node, err
	}
	parent, err := w.Node(model.LibraryTarget{Path: path.Dir(p)})
	if err != nil {
		return node, err
	}
	if parent.Kind != "directory" {
		return node, model.LibraryFailure("invalid_field", "Parent is not a directory")
	}
	now := sqltype.NormalizeTime(time.Now())
	emptyTags, _ := sqltype.ParseJSON([]byte("[]"))
	node = model.LibraryNode{ID: base.NewLibraryNodeID(), ParentID: parent.ID, Name: path.Base(p), NameDigest: libraryNameDigest(path.Base(p)), Kind: kind, Content: content, Tags: emptyTags, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := w.tx.Create(&node).Error; err != nil {
		if database.Classify(err) == database.Unique {
			return node, model.LibraryFailure("key_conflict", "Destination already exists")
		}
		return node, err
	}
	if err := w.indexDocument(node); err != nil {
		return node, err
	}
	return node, w.touch(parent.ID)
}
func (w *LibraryTx) touch(id base.LibraryNodeID) error {
	return w.tx.Model(&model.LibraryNode{}).Where("id = ?", id).Updates(map[string]any{"revision": gorm.Expr("revision + 1"), "updated_at": sqltype.NormalizeTime(time.Now())}).Error
}

// UpdateNodeMeta updates description and tags without modifying revision or updated_at.
func (w *LibraryTx) UpdateNodeMeta(id base.LibraryNodeID, description string, tags sqltype.JSON) error {
	return w.tx.Model(&model.LibraryNode{}).Where("id = ?", id).UpdateColumns(map[string]any{
		"description": description,
		"tags":        tags,
	}).Error
}

// TouchNodeUpdatedAt updates updated_at for one or more nodes without modifying revision.
func (w *LibraryTx) TouchNodeUpdatedAt(ids []base.LibraryNodeID, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	return w.tx.Model(&model.LibraryNode{}).Where("id IN ?", ids).UpdateColumn("updated_at", sqltype.NormalizeTime(at)).Error
}

// LibrarySummary returns document/table counts and sorted tag counts across Library nodes.
func (w *LibraryTx) LibrarySummary() (model.LibrarySummary, error) {
	var rows []struct {
		Kind string       `gorm:"column:kind"`
		Tags sqltype.JSON `gorm:"column:tags"`
	}
	if err := w.tx.Table("library_nodes").
		Select("kind, tags").
		Where("parent_id <> ''").
		Scan(&rows).Error; err != nil {
		return model.LibrarySummary{}, err
	}
	out := model.LibrarySummary{Tags: []model.LibraryTagCount{}}
	tagCounts := map[string]int64{}
	for _, r := range rows {
		switch r.Kind {
		case "document":
			out.Counts.Document++
			out.Counts.All++
		case "table":
			out.Counts.Table++
			out.Counts.All++
		}
		if r.Kind == "directory" || r.Kind == "document" || r.Kind == "table" {
			for _, tag := range model.DecodeLibraryTags(r.Tags) {
				tagCounts[tag]++
			}
		}
	}
	if len(tagCounts) > 0 {
		out.Tags = make([]model.LibraryTagCount, 0, len(tagCounts))
		for name, count := range tagCounts {
			out.Tags = append(out.Tags, model.LibraryTagCount{Name: name, Count: count})
		}
		slices.SortFunc(out.Tags, func(a, b model.LibraryTagCount) int {
			if c := cmp.Compare(b.Count, a.Count); c != 0 {
				return c
			}
			return cmp.Compare(a.Name, b.Name)
		})
	}
	return out, nil
}

// Guard checks the current node representation.
func (w *LibraryTx) Guard(node model.LibraryNode, etag string) error {
	if etag == "" || etag != LibraryETag(node) {
		return &model.LibraryError{Code: "etag_conflict", Message: "Read the current node before writing", CurrentETag: LibraryETag(node)}
	}
	return nil
}

// SaveNode commits complete content and optional metadata move after guards are checked.
func (w *LibraryTx) SaveNode(node model.LibraryNode, content, destination string) (model.LibraryNode, error) {
	return w.saveNode(node, content, destination, nil)
}

// MoveInto retains the selected parent from the location check in this write transaction.
func (w *LibraryTx) MoveInto(node model.LibraryNode, destination string, parent model.LibraryNode) (model.LibraryNode, error) {
	return w.saveNode(node, node.Content, destination, &parent)
}

func (w *LibraryTx) saveNode(node model.LibraryNode, content, destination string, parent *model.LibraryNode) (model.LibraryNode, error) {
	oldParent := node.ParentID
	if destination != "" {
		if err := CheckLibraryWritable(destination); err != nil {
			return node, err
		}
		current, err := w.Path(node)
		if err != nil {
			return node, err
		}
		if destination == current || strings.HasPrefix(destination, current+"/") {
			return node, model.LibraryFailure("invalid_field", "Invalid move cycle")
		}
		if parent == nil {
			resolved, err := w.Node(model.LibraryTarget{Path: path.Dir(destination)})
			if err != nil {
				return node, err
			}
			parent = &resolved
		}
		if parent.Kind != "directory" {
			return node, model.LibraryFailure("invalid_field", "Move parent is not a directory")
		}
		node.ParentID, node.Name = parent.ID, path.Base(destination)
		node.NameDigest = libraryNameDigest(node.Name)
	}
	if node.Content == content && destination == "" {
		return node, nil
	}
	node.Content = content
	node.Revision++
	node.UpdatedAt = sqltype.NormalizeTime(time.Now())
	if err := w.tx.Model(&model.LibraryNode{}).Where("id = ?", node.ID).Select("parent_id", "name", "name_digest", "content", "revision", "updated_at").Updates(&node).Error; err != nil {
		if database.Classify(err) == database.Unique {
			return node, model.LibraryFailure("key_conflict", "Destination already exists")
		}
		return node, err
	}
	if destination != "" {
		if node.Kind == "directory" {
			if err := w.tx.Exec(`WITH RECURSIVE descendants(id) AS (SELECT id FROM library_nodes WHERE parent_id = ? UNION ALL SELECT n.id FROM library_nodes n JOIN descendants d ON n.parent_id = d.id) UPDATE library_nodes SET revision = revision + 1 WHERE kind = 'table' AND id IN (SELECT id FROM descendants)`, node.ID).Error; err != nil {
				return node, err
			}
		}
		if err := w.touch(oldParent); err != nil {
			return node, err
		}
		if oldParent != node.ParentID {
			if err := w.touch(node.ParentID); err != nil {
				return node, err
			}
		}
	}
	if err := w.indexDocument(node); err != nil {
		return node, err
	}
	if destination != "" {
		if err := w.TouchSearch(); err != nil {
			return node, err
		}
	}
	return node, nil
}

// DeleteNode requires an empty directory and no incoming restrictive relation.
func (w *LibraryTx) DeleteNode(node model.LibraryNode) error {
	var count int64
	if err := w.tx.Model(&model.LibraryNode{}).Where("parent_id = ?", node.ID).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return model.LibraryFailure("key_conflict", "Directory is not empty")
	}
	if err := w.tx.Model(&model.LibraryRelation{}).Where("node_id = ?", node.ID).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return model.LibraryFailure("reference_in_use", "Unlink structured references before deleting their target")
	}
	if err := w.tx.Delete(&model.LibraryRelation{}, "source_id = ?", node.ID).Error; err != nil {
		return err
	}
	if err := w.deleteLibraryNodeIdentityRefs(" = ?", node.ID); err != nil {
		return err
	}
	if err := w.DeleteSearchObjects("node_id = ?", node.ID); err != nil {
		return err
	}
	if err := w.tx.Delete(&model.LibraryNode{}, "id = ?", node.ID).Error; err != nil {
		return err
	}
	return w.touch(node.ParentID)
}

// Definition reads table metadata without touching row data.
func (w *LibraryTx) Definition(id base.LibraryNodeID) (model.LibraryDefinition, error) {
	var d model.LibraryDefinition
	err := w.tx.Where("node_id = ?", id).First(&d).Error
	return d, lookupError(err)
}

// CreateDefinition persists a validated initial definition.
func (w *LibraryTx) CreateDefinition(d model.LibraryDefinition) error {
	if err := w.tx.Create(&d).Error; err != nil {
		return err
	}
	return w.definitionRelations(d)
}

func (w *LibraryTx) definitionRelations(d model.LibraryDefinition) error {
	spec, err := d.Definition.Decode[model.TableDefinition]()
	if err != nil {
		return err
	}
	var edges []model.LibraryRelation
	for _, field := range spec.Fields {
		if field.Kind == "relation" {
			edges = append(edges, model.LibraryRelation{FieldID: field.ID, NodeID: field.Config.Table, SourceTableID: d.NodeID})
		}
	}
	return w.ReplaceRelations(string(d.NodeID), edges)
}

// Receipt reads durable request state before any target lookup.
func (w *LibraryTx) Receipt(principal, id string) (model.LibraryReceipt, bool, error) {
	var r model.LibraryReceipt
	err := w.tx.Where("principal = ? AND request_id = ?", principal, id).First(&r).Error
	if err == gorm.ErrRecordNotFound {
		return r, false, nil
	}
	return r, err == nil, err
}

// SaveReceipt joins atomic-unit status with its content changes.
func (w *LibraryTx) SaveReceipt(r model.LibraryReceipt) error { return w.tx.Save(&r).Error }

// ReceiptCapacity removes expired receipts without full-table SUM(bytes) scans.
func (w *LibraryTx) ReceiptCapacity(now time.Time, _ int64) error {
	return w.PruneExpiredReceipts(now)
}

// PruneExpiredReceipts deletes receipts whose 7-day retention window has elapsed.
func (w *LibraryTx) PruneExpiredReceipts(now time.Time) error {
	return w.tx.Delete(&model.LibraryReceipt{}, "expires_at < ?", now).Error
}

// Attempt reports a constraint rejection as a known failure only after rollback and release succeed.
func (w *LibraryTx) Attempt(fn func(*LibraryTx) error) error {
	if err := w.tx.Exec("SAVEPOINT library_unit").Error; err != nil {
		return err
	}
	err := fn(w)
	if err != nil {
		if rollback := w.tx.Exec("ROLLBACK TO SAVEPOINT library_unit").Error; rollback != nil {
			return rollback
		}
	}
	if release := w.tx.Exec("RELEASE SAVEPOINT library_unit").Error; release != nil {
		return release
	}
	switch database.Classify(err) {
	case database.Unique, database.ForeignKey, database.NotNull, database.Check:
		return model.LibraryFault("storage_error", "Library changes were rolled back", err)
	}
	return err
}

func (w *LibraryTx) libraryRowSelect(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	valuesExpr := prefix + `"values"`
	if !w.SQL().postgres() {
		valuesExpr = `json(` + valuesExpr + `) AS "values"`
	}
	return fmt.Sprintf(`%sid, %stable_id, %s, %sposition, %srevision, %screated_at, %supdated_at, %screated_by, %supdated_by`,
		prefix, prefix, valuesExpr, prefix, prefix, prefix, prefix, prefix, prefix)
}

// Row reads an exact row identity within one table.
func (w *LibraryTx) Row(table base.LibraryNodeID, id base.LibraryRowID) (model.LibraryRow, bool, error) {
	var row model.LibraryRow
	err := w.tx.Select(w.libraryRowSelect("")).Where("table_id = ? AND id = ?", table, id).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return row, false, nil
	}
	return row, err == nil, err
}

// SaveRow inserts or updates the complete validated values with every zero value retained.
func (w *LibraryTx) SaveRow(row model.LibraryRow, insert bool) error {
	if !w.SQL().postgres() {
		if insert {
			return w.tx.Exec(
				`INSERT INTO library_rows (id, table_id, "values", position, revision, created_at, updated_at, created_by, updated_by) VALUES (?, ?, jsonb(?), ?, ?, ?, ?, ?, ?)`,
				row.ID, row.TableID, row.Values, row.Position, row.Revision, row.CreatedAt, row.UpdatedAt, row.CreatedBy, row.UpdatedBy,
			).Error
		}
		return w.tx.Exec(
			`UPDATE library_rows SET "values" = jsonb(?), revision = ?, updated_at = ?, updated_by = ? WHERE id = ? AND table_id = ?`,
			row.Values, row.Revision, row.UpdatedAt, row.UpdatedBy, row.ID, row.TableID,
		).Error
	}
	if insert {
		return w.tx.Create(&row).Error
	}
	return w.tx.Model(&model.LibraryRow{}).Where("id = ? AND table_id = ?", row.ID, row.TableID).Select("values", "revision", "updated_at", "updated_by").Updates(&row).Error
}

// InsertRowsBatch inserts rows in set-based chunks of 500.
func (w *LibraryTx) InsertRowsBatch(rows []model.LibraryRow) error {
	if len(rows) == 0 {
		return nil
	}
	if w.SQL().postgres() {
		return w.tx.CreateInBatches(rows, 500).Error
	}
	for chunk := range slices.Chunk(rows, 500) {
		var sb strings.Builder
		args := make([]any, 0, len(chunk)*9)
		sb.WriteString(`INSERT INTO library_rows (id, table_id, "values", position, revision, created_at, updated_at, created_by, updated_by) VALUES `)
		for i, row := range chunk {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?,?,jsonb(?),?,?,?,?,?,?)`)
			args = append(args, row.ID, row.TableID, row.Values, row.Position, row.Revision, row.CreatedAt, row.UpdatedAt, row.CreatedBy, row.UpdatedBy)
		}
		if err := w.tx.Exec(sb.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}

// UpdateRowsBatch updates rows in set-based chunks of 500 using a CTE VALUES join.
func (w *LibraryTx) UpdateRowsBatch(tableID base.LibraryNodeID, rows []model.LibraryRow) error {
	if len(rows) == 0 {
		return nil
	}
	if len(rows) == 1 {
		return w.SaveRow(rows[0], false)
	}
	pg := w.SQL().postgres()
	for chunk := range slices.Chunk(rows, 500) {
		var sb strings.Builder
		args := make([]any, 0, len(chunk)*5+1)
		sb.WriteString(`WITH v(id, vals, rev, upd_at, upd_by) AS (VALUES `)
		for i, row := range chunk {
			if i > 0 {
				sb.WriteByte(',')
			}
			if pg && i == 0 {
				sb.WriteString("(CAST(? AS text),CAST(? AS jsonb),CAST(? AS bigint),CAST(? AS timestamptz),CAST(? AS text))")
			} else {
				sb.WriteString("(?,?,?,?,?)")
			}
			args = append(args, row.ID, row.Values, row.Revision, row.UpdatedAt, row.UpdatedBy)
		}
		if pg {
			sb.WriteString(`) UPDATE library_rows AS r SET "values" = v.vals, revision = v.rev, updated_at = v.upd_at, updated_by = v.upd_by FROM v WHERE r.table_id = ? AND r.id = v.id`)
		} else {
			sb.WriteString(`) UPDATE library_rows SET "values" = jsonb(v.vals), revision = v.rev, updated_at = v.upd_at, updated_by = v.upd_by FROM v WHERE library_rows.table_id = ? AND library_rows.id = v.id`)
		}
		args = append(args, tableID)
		if err := w.tx.Exec(sb.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}

// DeleteRows locks target rows in deterministic order on PostgreSQL, then checks every target before removing any outgoing edge.
func (w *LibraryTx) DeleteRows(tableID base.LibraryNodeID, rowIDs ...base.LibraryRowID) error {
	if len(rowIDs) == 0 {
		return nil
	}
	sorted := slices.Clone(rowIDs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	if w.SQL().postgres() {
		for chunk := range slices.Chunk(sorted, 500) {
			var locked []base.LibraryRowID
			if err := w.tx.Raw(`SELECT id FROM library_rows WHERE table_id = ? AND id IN ? ORDER BY id FOR UPDATE`, tableID, chunk).Scan(&locked).Error; err != nil {
				return err
			}
		}
	}
	for chunk := range slices.Chunk(sorted, 500) {
		var references []int
		if err := w.tx.Model(&model.LibraryRelation{}).Select("1").Where("node_id = ? AND row_id IN ?", tableID, chunk).Limit(1).Scan(&references).Error; err != nil {
			return err
		}
		if len(references) > 0 {
			return model.LibraryFailure("reference_in_use", "Unlink structured references before deleting this row")
		}
	}
	for chunk := range slices.Chunk(sorted, 500) {
		sourceIDs := make([]string, len(chunk))
		for i, id := range chunk {
			sourceIDs[i] = string(id)
		}
		if err := w.tx.Delete(&model.LibraryRelation{}, "source_id IN ?", sourceIDs).Error; err != nil {
			return err
		}
		if err := w.ReplaceLibraryRowIdentityRefsBatch(tableID, chunk, nil, false); err != nil {
			return err
		}
		if err := w.ReplaceLibraryMembersBatch(chunk, nil); err != nil {
			return err
		}
		if err := w.DeleteSearchObjects("key IN ?", sourceIDs); err != nil {
			return err
		}
		if err := w.tx.Delete(&model.LibraryRow{}, "table_id = ? AND id IN ?", tableID, chunk).Error; err != nil {
			return err
		}
	}
	return nil
}

// ReplaceRelationsBatch validates stable targets in bulk and replaces outgoing structured references for sourceIDs.
func (w *LibraryTx) ReplaceRelationsBatch(sourceIDs []string, relations []model.LibraryRelation, isNewInsert bool) error {
	if len(sourceIDs) == 0 && len(relations) == 0 {
		return nil
	}
	type edge struct {
		source string
		field  base.LibraryFieldID
		node   base.LibraryNodeID
		row    base.LibraryRowID
	}
	retained := map[edge]string{}
	if !isNewInsert && len(sourceIDs) > 0 {
		for chunk := range slices.Chunk(sourceIDs, 500) {
			var previous []model.LibraryRelation
			if err := w.tx.Where("source_id IN ?", chunk).Find(&previous).Error; err != nil {
				return err
			}
			for _, prior := range previous {
				retained[edge{prior.SourceID, prior.FieldID, prior.NodeID, prior.RowID}] = prior.AdmissionPath
			}
			if err := w.tx.Delete(&model.LibraryRelation{}, "source_id IN ?", chunk).Error; err != nil {
				return err
			}
		}
	}
	if len(relations) == 0 {
		return nil
	}
	needNodes := map[base.LibraryNodeID]bool{}
	needRowsByNode := map[base.LibraryNodeID]map[base.LibraryRowID]bool{}
	for i := range relations {
		r := &relations[i]
		if r.FieldID.Validate() != nil {
			return model.LibraryFailure("invalid_field", "Invalid relation field")
		}
		if p, ok := retained[edge{r.SourceID, r.FieldID, r.NodeID, r.RowID}]; ok {
			r.AdmissionPath = p
			continue
		}
		needNodes[r.NodeID] = true
		if r.RowID != "" {
			if needRowsByNode[r.NodeID] == nil {
				needRowsByNode[r.NodeID] = map[base.LibraryRowID]bool{}
			}
			needRowsByNode[r.NodeID][r.RowID] = true
		}
	}
	var nodeSummaries map[base.LibraryNodeID]LibraryNodeSummary
	if len(needNodes) > 0 {
		nodeIDs := make([]base.LibraryNodeID, 0, len(needNodes))
		for id := range needNodes {
			nodeIDs = append(nodeIDs, id)
		}
		var err error
		nodeSummaries, err = w.LibraryNodesWithPaths(nodeIDs)
		if err != nil {
			return err
		}
	}
	rowExistsByNode := make(map[base.LibraryNodeID]map[base.LibraryRowID]bool, len(needRowsByNode))
	for _, nodeID := range slices.Sorted(maps.Keys(needRowsByNode)) {
		rowIDs := slices.Sorted(maps.Keys(needRowsByNode[nodeID]))
		found, err := w.LibraryRowsExistByID(nodeID, rowIDs)
		if err != nil {
			return err
		}
		rowExistsByNode[nodeID] = found
	}
	for i := range relations {
		r := &relations[i]
		if r.AdmissionPath != "" {
			continue
		}
		summary, ok := nodeSummaries[r.NodeID]
		if !ok {
			return model.LibraryFailure("not_found", "Bound target is missing")
		}
		if (r.RowID != "" || r.SourceID == string(r.SourceTableID)) && summary.Kind != "table" {
			return model.LibraryFailure("invalid_field", "Row reference or relation declaration requires a table")
		}
		if r.RowID != "" && !rowExistsByNode[r.NodeID][r.RowID] {
			return model.LibraryFailure("not_found", "Referenced row does not exist")
		}
		r.AdmissionPath = summary.Path
	}
	return w.tx.CreateInBatches(relations, 500).Error
}

// ReplaceRelations validates stable targets and replaces outgoing structured references atomically.
func (w *LibraryTx) ReplaceRelations(source string, relations []model.LibraryRelation) error {
	previous := []model.LibraryRelation{}
	if err := w.tx.Where("source_id = ?", source).Find(&previous).Error; err != nil {
		return err
	}
	type edge struct {
		field base.LibraryFieldID
		node  base.LibraryNodeID
		row   base.LibraryRowID
	}
	retained := make(map[edge]string, len(previous))
	for _, prior := range previous {
		retained[edge{prior.FieldID, prior.NodeID, prior.RowID}] = prior.AdmissionPath
	}
	if err := w.tx.Delete(&model.LibraryRelation{}, "source_id = ?", source).Error; err != nil {
		return err
	}
	for i := range relations {
		r := &relations[i]
		r.SourceID = source
		if r.FieldID.Validate() != nil {
			return model.LibraryFailure("invalid_field", "Invalid relation field")
		}
		if path, ok := retained[edge{r.FieldID, r.NodeID, r.RowID}]; ok {
			r.AdmissionPath = path
			continue
		}
		node, err := w.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: r.NodeID}})
		if err != nil {
			return err
		}
		if (r.RowID != "" || source == string(r.SourceTableID)) && node.Kind != "table" {
			return model.LibraryFailure("invalid_field", "Row reference or relation declaration requires a table")
		}
		if r.RowID != "" {
			found, e := w.LibraryRowsExistByID(node.ID, []base.LibraryRowID{r.RowID})
			if e != nil {
				return e
			}
			if !found[r.RowID] {
				return model.LibraryFailure("not_found", "Referenced row does not exist")
			}
		}
		r.AdmissionPath, err = w.Path(node)
		if err != nil {
			return err
		}
	}
	if len(relations) == 0 {
		return nil
	}
	return w.tx.CreateInBatches(relations, 100).Error
}

func libraryNameDigest(name string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(name))) }
