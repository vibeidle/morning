package db

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// initSearch publishes a new analyzer version only after rebuilding all current search projections successfully.
func (s *Store) initSearch(ctx context.Context) error {
	if err := s.handle.AutoMigrate(ctx, &model.SearchObject{}, &model.SearchFragment{}, &model.SearchGeneration{}); err != nil {
		return err
	}
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		statements := []string{}
		if tx.Dialector.Name() == "postgres" {
			statements = append(statements, "ALTER TABLE search_fragments ADD COLUMN IF NOT EXISTS vector tsvector GENERATED ALWAYS AS (to_tsvector('simple'::regconfig,tokens)) STORED", "CREATE INDEX IF NOT EXISTS idx_search_vector ON search_fragments USING gin(vector)")
		} else {
			statements = append(statements,
				"CREATE VIRTUAL TABLE IF NOT EXISTS search_fts USING fts5(tokens, content='search_fragments', content_rowid='id', tokenize='ascii')",
				"CREATE TRIGGER IF NOT EXISTS search_fragment_insert AFTER INSERT ON search_fragments BEGIN INSERT INTO search_fts(rowid,tokens) VALUES(new.id,new.tokens); END",
				"CREATE TRIGGER IF NOT EXISTS search_fragment_delete AFTER DELETE ON search_fragments BEGIN INSERT INTO search_fts(search_fts,rowid,tokens) VALUES('delete',old.id,old.tokens); END",
				"CREATE TRIGGER IF NOT EXISTS search_fragment_update AFTER UPDATE ON search_fragments BEGIN INSERT INTO search_fts(search_fts,rowid,tokens) VALUES('delete',old.id,old.tokens); INSERT INTO search_fts(rowid,tokens) VALUES(new.id,new.tokens); END")
		}
		for _, statement := range statements {
			if err := tx.Exec(statement).Error; err != nil {
				return err
			}
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.SearchGeneration{ID: 1, Analyzer: lexical.Version, Revision: 1}).Error; err != nil {
			return err
		}
		w := &WorkspaceTx{tx: tx}
		g, err := w.SearchGeneration()
		if err != nil || g.Analyzer == lexical.Version {
			return err
		}
		after := ""
		for {
			objects := []model.SearchObject{}
			if err := tx.Where("key > ?", after).Order("key").Limit(100).Find(&objects).Error; err != nil {
				return err
			}
			if len(objects) == 0 {
				break
			}
			for _, object := range objects {
				if err := w.replaceSearchFragments(object); err != nil {
					return err
				}
				after = object.Key
			}
		}
		return tx.Model(&model.SearchGeneration{}).Where("id = 1").Updates(map[string]any{"analyzer": lexical.Version, "revision": gorm.Expr("revision + 1")}).Error
	})
}

// SearchGeneration reads the generation within the query's database snapshot.
func (w *WorkspaceTx) SearchGeneration() (model.SearchGeneration, error) {
	var g model.SearchGeneration
	err := w.tx.First(&g, "id = 1").Error
	return g, err
}

// TouchSearch invalidates relevance positions in the same transaction as a corpus change.
func (w *WorkspaceTx) TouchSearch() error {
	return w.tx.Model(&model.SearchGeneration{}).Where("id = 1").UpdateColumn("revision", gorm.Expr("revision + 1")).Error
}

// PutSearchObject replaces a sanitized object and all fragments atomically, preserving no stale fields.
func (w *WorkspaceTx) PutSearchObject(object model.SearchObject) error {
	object.Digest = ""
	fields, err := object.Fields.Decode[map[string]string]()
	if err != nil {
		return err
	}
	raw, err := json.Marshal([]any{object.Key, object.Kind, object.NodeID, object.RowID, object.Title, object.Reference, fields}, json.Deterministic(true))
	if err != nil {
		return err
	}
	object.Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	var old model.SearchObject
	err = w.tx.Where("key = ?", object.Key).First(&old).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return err
	}
	if err == nil && old.Digest == object.Digest {
		return nil
	}
	if err := w.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, UpdateAll: true}).Create(&object).Error; err != nil {
		return err
	}
	if err := w.replaceSearchFragments(object); err != nil {
		return err
	}
	return w.TouchSearch()
}

// PutSearchObjectsBatch upserts and deletes search objects in set-based chunks, touching search_generation at most once.
func (w *WorkspaceTx) PutSearchObjectsBatch(objects []model.SearchObject, deleteKeys []string, isNewInsert bool) error {
	if len(objects) == 0 && len(deleteKeys) == 0 {
		return nil
	}
	touched := false
	if len(deleteKeys) > 0 {
		for chunk := range slices.Chunk(deleteKeys, 500) {
			if err := w.tx.Where("object_key IN ?", chunk).Delete(&model.SearchFragment{}).Error; err != nil {
				return err
			}
			res := w.tx.Where("key IN ?", chunk).Delete(&model.SearchObject{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				touched = true
			}
		}
	}
	if len(objects) > 0 {
		decodedFields := make([]map[string]string, len(objects))
		for i := range objects {
			objects[i].Digest = ""
			fields, err := objects[i].Fields.Decode[map[string]string]()
			if err != nil {
				return err
			}
			decodedFields[i] = fields
			raw, err := json.Marshal([]any{objects[i].Key, objects[i].Kind, objects[i].NodeID, objects[i].RowID, objects[i].Title, objects[i].Reference, fields}, json.Deterministic(true))
			if err != nil {
				return err
			}
			objects[i].Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		existingDigests := map[string]string{}
		if !isNewInsert {
			keys := make([]string, len(objects))
			for i, o := range objects {
				keys[i] = o.Key
			}
			for chunk := range slices.Chunk(keys, 500) {
				var rows []struct {
					Key    string `gorm:"column:key"`
					Digest string `gorm:"column:digest"`
				}
				if err := w.tx.Model(&model.SearchObject{}).Select("key, digest").Where("key IN ?", chunk).Find(&rows).Error; err != nil {
					return err
				}
				for _, r := range rows {
					existingDigests[r.Key] = r.Digest
				}
			}
		}
		changed := make([]model.SearchObject, 0, len(objects))
		changedKeys := make([]string, 0, len(objects))
		allFragments := make([]model.SearchFragment, 0, len(objects))
		for i, obj := range objects {
			if oldDigest, ok := existingDigests[obj.Key]; ok && oldDigest == obj.Digest {
				continue
			}
			changed = append(changed, obj)
			changedKeys = append(changedKeys, obj.Key)
			fields := decodedFields[i]
			for _, field := range slices.Sorted(maps.Keys(fields)) {
				frags, err := lexical.Fragments(fields[field])
				if err != nil {
					return err
				}
				for _, f := range frags {
					if f.Tokens != "" {
						allFragments = append(allFragments, model.SearchFragment{ObjectKey: obj.Key, Field: field, Text: f.Text, Tokens: f.Tokens})
					}
				}
			}
		}
		if len(changed) > 0 {
			touched = true
			if err := w.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, UpdateAll: true}).CreateInBatches(changed, 500).Error; err != nil {
				return err
			}
			if !isNewInsert {
				for chunk := range slices.Chunk(changedKeys, 500) {
					if err := w.tx.Where("object_key IN ?", chunk).Delete(&model.SearchFragment{}).Error; err != nil {
						return err
					}
				}
			}
			if len(allFragments) > 0 {
				if err := w.tx.CreateInBatches(allFragments, 500).Error; err != nil {
					return err
				}
			}
		}
	}
	if !touched {
		return nil
	}
	return w.TouchSearch()
}

func (w *WorkspaceTx) replaceSearchFragments(object model.SearchObject) error {
	if err := w.tx.Delete(&model.SearchFragment{}, "object_key = ?", object.Key).Error; err != nil {
		return err
	}
	fields, err := object.Fields.Decode[map[string]string]()
	if err != nil {
		return err
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		fragments, err := lexical.Fragments(fields[field])
		if err != nil {
			return err
		}
		rows := []model.SearchFragment{}
		for _, f := range fragments {
			if f.Tokens != "" {
				rows = append(rows, model.SearchFragment{ObjectKey: object.Key, Field: field, Text: f.Text, Tokens: f.Tokens})
			}
		}
		if len(rows) > 0 {
			if err := w.tx.CreateInBatches(rows, 100).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// DeleteSearchObjects removes selected projections and all their native postings in one transaction.
func (w *WorkspaceTx) DeleteSearchObjects(where string, args ...any) error {
	sub := w.tx.Model(&model.SearchObject{}).Select("key").Where(where, args...)
	result := w.tx.Where("object_key IN (?)", sub).Delete(&model.SearchFragment{})
	if result.Error != nil {
		return result.Error
	}
	result = w.tx.Where(where, args...).Delete(&model.SearchObject{})
	if result.Error != nil || result.RowsAffected == 0 {
		return result.Error
	}
	return w.TouchSearch()
}

// DeleteSearchFieldFragments removes all search fragments for one dropped or non-fulltext table field in one set-based query,
// cleans up any row search_objects left without fragments, and touches search_generation if anything changed.
func (w *WorkspaceTx) DeleteSearchFieldFragments(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID) error {
	sub := w.tx.Model(&model.SearchObject{}).Select("key").Where("node_id = ? AND kind = 'row'", tableID)
	res := w.tx.Where("field = ? AND object_key IN (?)", string(fieldID), sub).Delete(&model.SearchFragment{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	if err := w.tx.Exec(
		`DELETE FROM search_objects WHERE node_id = ? AND kind = 'row' AND NOT EXISTS (SELECT 1 FROM search_fragments f WHERE f.object_key = search_objects.key)`,
		tableID,
	).Error; err != nil {
		return err
	}
	return w.TouchSearch()
}

// SearchRankedObject contains the internal native rank and strict-side positions.
type SearchRankedObject struct {
	Key       string
	Score     float64
	HasBefore bool
	HasAfter  bool
}

// SearchObjects ranks once, reusing the complete object ordering for the page and its strict-side probes.
// On SQLite, AND preserves the OR query's BM25 score when all terms match a candidate's sole fragment.
func (w *WorkspaceTx) SearchObjects(where string, args []any, terms []string, anchor *SearchRankedObject, backward bool, limit int) ([]SearchRankedObject, bool, bool, error) {
	encoded := make([]string, len(terms))
	for i, t := range terms {
		encoded[i] = lexical.Encode(t)
	}
	native := ""
	nativeArgs := slices.Clone(args)
	if w.SQL().postgres() {
		query := strings.Join(encoded, " | ")
		native = "SELECT f.id AS fragment_id,f.object_key, -ts_rank_cd(f.vector,to_tsquery('simple',?))::double precision AS score FROM candidates c JOIN search_fragments f ON f.object_key=c.key"
		nativeArgs = append(nativeArgs, query)
	} else {
		query := "?"
		if len(terms) > 1 {
			query = "(SELECT CASE WHEN EXISTS (SELECT 1 FROM candidates c JOIN search_fragments f ON f.object_key=c.key GROUP BY c.key HAVING COUNT(*)>1) THEN ? ELSE ? END)"
			nativeArgs = append(nativeArgs, strings.Join(encoded, " OR "), strings.Join(encoded, " AND "))
		} else {
			nativeArgs = append(nativeArgs, encoded[0])
		}
		native = "SELECT f.id AS fragment_id,f.object_key, bm25(search_fts) AS score FROM search_fts CROSS JOIN search_fragments f ON f.id=search_fts.rowid JOIN candidates c ON c.key=f.object_key WHERE search_fts MATCH " + query
	}
	sql := "WITH candidates AS MATERIALIZED (SELECT o.key FROM search_objects o WHERE " + where + "), matched AS MATERIALIZED (" + native + "), ranked AS MATERIALIZED (SELECT object_key AS key,SUM(score ORDER BY fragment_id) AS score FROM matched GROUP BY object_key), ordered AS (SELECT key,score,ROW_NUMBER() OVER (ORDER BY score,key) AS ordinal,COUNT(*) OVER () AS total FROM ranked), page AS (SELECT * FROM ordered"
	op, order := ">", "ASC"
	if backward {
		op, order = "<", "DESC"
	}
	if anchor != nil {
		sql += " WHERE (score " + op + " ? OR (score = ? AND key " + op + " ?))"
		nativeArgs = append(nativeArgs, anchor.Score, anchor.Score, anchor.Key)
	}
	sql += " ORDER BY score " + order + ",key " + order + " LIMIT ?), bounds AS (SELECT "
	nativeArgs = append(nativeArgs, limit)
	if anchor == nil {
		sql += "false AS has_before,false AS has_after"
	} else {
		sql += "EXISTS (SELECT 1 FROM ranked WHERE score < ? OR (score = ? AND key < ?)) AS has_before,EXISTS (SELECT 1 FROM ranked WHERE score > ? OR (score = ? AND key > ?)) AS has_after"
		nativeArgs = append(nativeArgs, anchor.Score, anchor.Score, anchor.Key, anchor.Score, anchor.Score, anchor.Key)
	}
	sql += ") SELECT p.key,COALESCE(p.score,0) AS score,CASE WHEN p.key IS NULL THEN b.has_before ELSE p.ordinal>1 END AS has_before,CASE WHEN p.key IS NULL THEN b.has_after ELSE p.ordinal<p.total END AS has_after FROM bounds b LEFT JOIN page p ON true ORDER BY p.score " + order + ",p.key " + order
	var rows []struct {
		Key                 *string
		Score               float64
		HasBefore, HasAfter bool
	}
	if err := w.tx.Raw(sql, nativeArgs...).Scan(&rows).Error; err != nil {
		return nil, false, false, err
	}
	out := []SearchRankedObject{}
	for _, row := range rows {
		if row.Key == nil {
			return out, row.HasBefore, row.HasAfter, nil
		}
		out = append(out, SearchRankedObject{Key: *row.Key, Score: row.Score, HasBefore: row.HasBefore, HasAfter: row.HasAfter})
	}
	return out, false, false, nil
}

// SearchPreviews loads the selected sanitized objects and one matching fragment per field and term.
func (w *WorkspaceTx) SearchPreviews(keys []string, terms []string) ([]model.SearchObject, []model.SearchFragment, error) {
	objects := []model.SearchObject{}
	fragments := []model.SearchFragment{}
	if len(keys) == 0 {
		return objects, fragments, nil
	}
	if err := w.tx.Where("key IN ?", keys).Find(&objects).Error; err != nil {
		return nil, nil, err
	}
	match := w.SQL().SubstringPos("' ' || tokens || ' '") + " > 0"
	parts := []string{}
	args := []any{}
	for _, term := range terms {
		parts = append(parts, "SELECT MIN(id) AS id FROM search_fragments WHERE object_key IN ? AND "+match+" GROUP BY object_key,field")
		args = append(args, keys, " "+lexical.Encode(term)+" ")
	}
	err := w.tx.Where("id IN ("+strings.Join(parts, " UNION ")+")", args...).Order("id").Find(&fragments).Error
	return objects, fragments, err
}

// SearchBacklinkCandidate identifies a Library search object whose fragments matched a target token.
type SearchBacklinkCandidate struct {
	Key    string               `gorm:"column:key"`
	Kind   string               `gorm:"column:kind"`
	NodeID base.WorkspaceNodeID `gorm:"column:node_id"`
	RowID  base.WorkspaceRowID  `gorm:"column:row_id"`
}

// FindBacklinkSearchCandidates recalls one key-ordered batch of Library search objects matching all encoded lexical terms via FTS5 or GIN tsvector.
func (w *WorkspaceTx) FindBacklinkSearchCandidates(terms []string, afterKey string, limit int) ([]SearchBacklinkCandidate, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	encoded := make([]string, len(terms))
	for i, t := range terms {
		encoded[i] = lexical.Encode(t)
	}
	if limit <= 0 {
		limit = 2000
	}
	var sql string
	var args []any
	if w.SQL().postgres() {
		sql = `SELECT DISTINCT o.key, o.kind, o.node_id, o.row_id
FROM search_objects o
JOIN search_fragments f ON f.object_key = o.key
WHERE o.kind IN ('document', 'dashboard', 'row', 'table')
  AND (? = '' OR o.key > ?)
  AND f.vector @@ to_tsquery('simple', ?)
ORDER BY o.key
LIMIT ?`
		args = []any{afterKey, afterKey, strings.Join(encoded, " & "), limit}
	} else {
		sql = `SELECT DISTINCT o.key, o.kind, o.node_id, o.row_id
FROM search_fts
JOIN search_fragments f ON f.id = search_fts.rowid
JOIN search_objects o ON o.key = f.object_key
WHERE o.kind IN ('document', 'dashboard', 'row', 'table')
  AND (? = '' OR o.key > ?)
  AND search_fts MATCH ?
ORDER BY o.key
LIMIT ?`
		args = []any{afterKey, afterKey, strings.Join(encoded, " AND "), limit}
	}
	rows := []SearchBacklinkCandidate{}
	err := w.tx.Raw(sql, args...).Scan(&rows).Error
	return rows, err
}

// IndexDocument refreshes the lexical search index for a document or dashboard node, including description and tags.
func (w *WorkspaceTx) IndexDocument(node model.WorkspaceNode) error {
	return w.indexDocument(node)
}

func (w *WorkspaceTx) indexDocument(node model.WorkspaceNode) error {
	tagsText := strings.Join(model.DecodeWorkspaceTags(node.Tags), " ")
	switch node.Kind {
	case "document":
		docFields := map[string]string{"name": node.Name, "body": node.Content}
		if node.Description != "" {
			docFields["description"] = node.Description
		}
		if tagsText != "" {
			docFields["tags"] = tagsText
		}
		fields, err := sqltype.EncodeJSON(docFields)
		if err != nil {
			return err
		}
		return w.PutSearchObject(model.SearchObject{Key: string(node.ID), Kind: "document", NodeID: node.ID, Title: node.Name, Reference: "morning://files/" + string(node.ID), Fields: fields})
	case "dashboard":
		dashFields := model.DashboardSearchFields(node.Name, node.Content)
		if node.Description != "" {
			dashFields["description"] = node.Description
		}
		if tagsText != "" {
			dashFields["tags"] = tagsText
		}
		fields, err := sqltype.EncodeJSON(dashFields)
		if err != nil {
			return err
		}
		return w.PutSearchObject(model.SearchObject{Key: string(node.ID), Kind: "dashboard", NodeID: node.ID, Title: node.Name, Reference: "morning://files/" + string(node.ID), Fields: fields})
	default:
		return nil
	}
}
