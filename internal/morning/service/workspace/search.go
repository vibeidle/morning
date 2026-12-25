package workspace

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type searchCursor struct {
	Version int
	Digest  string
	Key     string
	Score   float64
}

type catalogSearchEntry struct {
	key   string
	score float64
	item  model.ContentSearchItem
}

func searchRebuildRequired() *model.WorkspaceError {
	return model.WorkspaceFault("unsupported_operation", "Search index rebuild is required before serving queries", errors.ErrInternal)
}

func compareSearchRank(scoreA float64, keyA string, scoreB float64, keyB string) int {
	return cmp.Or(cmp.Compare(scoreA, scoreB), cmp.Compare(keyA, keyB))
}

func matchCatalogObjects(objects []model.SearchObject, terms []string) ([]catalogSearchEntry, error) {
	if len(objects) == 0 || len(terms) == 0 {
		return nil, nil
	}
	encodedTerms := make([]string, len(terms))
	for i, term := range terms {
		encodedTerms[i] = " " + lexical.Encode(term) + " "
	}
	entries := make([]catalogSearchEntry, 0)
	for _, object := range objects {
		fields, err := object.Fields.Decode[map[string]string]()
		if err != nil {
			return nil, err
		}
		matchedAll := make([]bool, len(terms))
		seenFieldTerm := map[string]bool{}
		hits := []model.SearchHit{}
		totalHits := 0
		for _, field := range slices.Sorted(maps.Keys(fields)) {
			fragments, err := lexical.Fragments(fields[field])
			if err != nil {
				return nil, err
			}
			for _, fragment := range fragments {
				if fragment.Tokens == "" {
					continue
				}
				padded := " " + fragment.Tokens + " "
				hitTerms := []string{}
				for i, encoded := range encodedTerms {
					if !strings.Contains(padded, encoded) {
						continue
					}
					matchedAll[i] = true
					totalHits++
					key := field + "\x00" + terms[i]
					if !seenFieldTerm[key] {
						seenFieldTerm[key] = true
						hitTerms = append(hitTerms, terms[i])
					}
				}
				if len(hitTerms) > 0 {
					hits = append(hits, model.SearchHit{
						Field:   field,
						Terms:   hitTerms,
						Snippet: searchSnippet(fragment.Text, hitTerms[0]),
					})
				}
			}
		}
		if slices.Contains(matchedAll, false) {
			continue
		}
		entries = append(entries, catalogSearchEntry{
			key:   object.Key,
			score: -float64(totalHits),
			item: model.ContentSearchItem{
				Kind:      "catalog",
				Title:     object.Title,
				Reference: object.Reference,
				Hits:      hits,
			},
		})
	}
	slices.SortFunc(entries, func(a, b catalogSearchEntry) int {
		return compareSearchRank(a.score, a.key, b.score, b.key)
	})
	return entries, nil
}

// Search reads complete object matches under current workspace authority and bounded query work.
// Table cursors include the table version: edits to non-indexed fields can change which rows match a filter.
// Dynamic catalog declarations are matched in memory per caller without opening a database write transaction.
func (s *Service) Search(ctx context.Context, in model.ContentSearch) (model.ContentSearchResult, error) {
	out := model.ContentSearchResult{Items: []model.ContentSearchItem{}}
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	terms, err := lexical.Query(in.Query)
	if err != nil {
		return out, err
	}
	if in.Limit == 0 {
		in.Limit = 100
	}
	if in.Limit < 1 || in.Limit > 500 || in.After != "" && in.Before != "" || in.After == "END" || len(in.After) > 8192 || len(in.Before) > 8192 {
		return out, model.WorkspaceFailure("invalid_field", "Invalid search page or cursor")
	}
	for _, kind := range in.Kinds {
		if !slices.Contains([]string{"document", "row", "table", "dashboard", "catalog", "plugin"}, kind) {
			return out, model.WorkspaceFailure("invalid_field", "Unknown search category")
		}
		if !principal.IsAdmin() && slices.Contains([]string{"catalog", "plugin"}, kind) {
			return out, errors.ErrPermissionDenied
		}
	}
	vs := model.ViewScopeFromContext(ctx)
	if vs != nil && !vs.CanReadDocuments() {
		if in.Table == nil {
			return out, errors.ErrPermissionDenied.New("View workspace search requires a target table within view scope")
		}
		if in.Path != "" {
			return out, errors.ErrPermissionDenied.New("View workspace search cannot specify arbitrary workspace paths")
		}
		if len(in.Kinds) == 0 {
			in.Kinds = []string{"row"}
		} else {
			for _, kind := range in.Kinds {
				if kind != "row" {
					return out, errors.ErrPermissionDenied.New("View workspace search is restricted to bound table rows")
				}
			}
		}
	}
	if !principal.IsAdmin() && len(in.Kinds) == 0 {
		in.Kinds = []string{"document", "row", "table", "dashboard"}
	}
	if in.Filter != nil && in.Table == nil {
		return out, model.WorkspaceFailure("invalid_field", "Typed search restrictions require a table")
	}
	var catalogEntries []catalogSearchEntry
	var catalogSignature []any
	if principal.IsAdmin() && s.catalog != nil && in.Table == nil && in.Path == "" && (len(in.Kinds) == 0 || slices.Contains(in.Kinds, "catalog")) {
		objects, err := s.catalog.SearchDocuments(ctx)
		if err != nil {
			return out, err
		}
		catalogEntries, err = matchCatalogObjects(objects, terms)
		if err != nil {
			return out, err
		}
		if len(catalogEntries) > 0 {
			catalogSignature = make([]any, 0, len(catalogEntries)*2)
			for _, entry := range catalogEntries {
				catalogSignature = append(catalogSignature, entry.key, entry.score)
			}
		}
	}
	pluginKeys := []string{}
	if principal.IsAdmin() && s.catalog != nil && in.Table == nil && in.Path == "" && (len(in.Kinds) == 0 || slices.Contains(in.Kinds, "plugin")) {
		pluginKeys, err = s.catalog.PluginSearchKeys(ctx)
		if err != nil {
			return out, err
		}
	}
	boardKeys := []string{}
	if s.catalog != nil && in.Table == nil && in.Path == "" && (len(in.Kinds) == 0 || slices.Contains(in.Kinds, "dashboard")) {
		if boardCatalog, ok := s.catalog.(interface {
			PluginBoardSearchKeys(context.Context) ([]string, error)
		}); ok {
			boardKeys, err = boardCatalog.PluginBoardSearchKeys(ctx)
			if err != nil {
				return out, err
			}
		}
	}
	onlyCatalog := len(in.Kinds) == 1 && in.Kinds[0] == "catalog"
	err = s.store.WorkspaceSnapshot(ctx, func(w *db.WorkspaceTx) error {
		where, args := w.SQL().SearchMatch("o.key", terms, "")
		where += " AND o.kind <> 'catalog'"
		if len(pluginKeys) == 0 {
			where += " AND o.kind <> 'plugin'"
		} else {
			where += " AND (o.kind <> 'plugin' OR o.key IN ?)"
			args = append(args, pluginKeys)
		}
		if len(boardKeys) == 0 {
			where += " AND (o.kind <> 'dashboard' OR o.node_id <> '')"
		} else {
			where += " AND (o.kind <> 'dashboard' OR o.node_id <> '' OR o.key IN ?)"
			args = append(args, boardKeys)
		}
		if len(in.Kinds) > 0 {
			where += " AND o.kind IN ?"
			args = append(args, in.Kinds)
		}
		if in.Path != "" {
			node, err := w.Node(model.WorkspaceTarget{Path: in.Path})
			if err != nil {
				return err
			}
			where += " AND o.node_id IN (WITH RECURSIVE subtree(id) AS (SELECT id FROM workspace_nodes WHERE id = ? UNION ALL SELECT n.id FROM workspace_nodes n JOIN subtree s ON n.parent_id=s.id) SELECT id FROM subtree)"
			args = append(args, node.ID)
		}
		schema, tableVersion := "", ""
		u := transactionTables(w)
		if in.Table != nil {
			node, err := w.Node(*in.Table)
			if err != nil {
				return err
			}
			if node.Kind != "table" {
				return model.WorkspaceFailure("unsupported_operation", "Search restrictions require a business table")
			}
			if vs != nil && !vs.CanReadTable(node.ID) {
				return model.BindingRequiredError(node.ID)
			}
			t, err := u.load(node.ID)
			if err != nil {
				return err
			}
			where += " AND o.kind = 'row' AND o.node_id = ?"
			args = append(args, node.ID)
			if in.Filter != nil {
				filter, values, err := compilePredicate(in.Filter, t.Snapshot, u, w.SQL(), false, nil, principal)
				if err != nil {
					return err
				}
				where += " AND o.row_id IN (SELECT r.id FROM workspace_rows r WHERE r.table_id = ? AND (" + filter + "))"
				args = append(args, node.ID)
				args = append(args, values...)
			}
			schema = t.ETag()
			rowSig, err := w.WorkspaceTableRowsSignature(node.ID)
			if err != nil {
				return err
			}
			tableVersion = db.WorkspaceETag(node) + "/" + rowSig
		}
		generation, err := w.SearchGeneration()
		if err != nil {
			return err
		}
		if generation.Analyzer != lexical.Version {
			return searchRebuildRequired()
		}
		semantics := in
		semantics.After = ""
		semantics.Before = ""
		semantics.Limit = 0
		dg, err := digest([]any{semantics, generation, schema, tableVersion, pluginKeys, boardKeys, catalogSignature})
		if err != nil {
			return err
		}
		backwards := in.Before != ""
		anchor := in.After
		if backwards {
			anchor = in.Before
		}
		var cursor *searchCursor
		if anchor != "" && anchor != "END" {
			raw, err := base64.RawURLEncoding.DecodeString(anchor)
			v := searchCursor{}
			if err != nil || json.Unmarshal(raw, &v, json.RejectUnknownMembers(true)) != nil || v.Version != 1 || v.Digest != dg || v.Key == "" || math.IsNaN(v.Score) || math.IsInf(v.Score, 0) {
				return model.WorkspaceFailure("invalid_field", "Search cursor is stale or does not match this query; restart the search")
			}
			cursor = &v
		}
		var rankAnchor *db.SearchRankedObject
		if cursor != nil {
			rankAnchor = &db.SearchRankedObject{Key: cursor.Key, Score: cursor.Score}
		}

		var ranked []db.SearchRankedObject
		var emptyBefore, emptyAfter bool
		objectMap := map[string]model.SearchObject{}
		fragmentMap := map[string][]model.SearchFragment{}
		if !onlyCatalog {
			ranked, emptyBefore, emptyAfter, err = w.SearchObjects(where, args, terms, rankAnchor, backwards, in.Limit)
			if err != nil {
				return err
			}
			keys := make([]string, len(ranked))
			for i, row := range ranked {
				keys[i] = row.Key
			}
			objects, fragments, err := w.SearchPreviews(keys, terms)
			if err != nil {
				return err
			}
			for _, object := range objects {
				objectMap[object.Key] = object
			}
			for _, fragment := range fragments {
				fragmentMap[fragment.ObjectKey] = append(fragmentMap[fragment.ObjectKey], fragment)
			}
		}

		catCandidates := []catalogSearchEntry{}
		catBeforeAnchor, catAfterAnchor := false, false
		for _, entry := range catalogEntries {
			if rankAnchor == nil {
				catCandidates = append(catCandidates, entry)
				continue
			}
			c := compareSearchRank(entry.score, entry.key, rankAnchor.Score, rankAnchor.Key)
			if c < 0 {
				catBeforeAnchor = true
				if backwards {
					catCandidates = append(catCandidates, entry)
				}
			} else if c > 0 {
				catAfterAnchor = true
				if !backwards {
					catCandidates = append(catCandidates, entry)
				}
			}
		}
		if backwards {
			slices.Reverse(catCandidates)
		}

		paths := map[string]string{}
		selected := []db.SearchRankedObject{}
		dbIdx, catIdx := 0, 0
		for len(out.Items) < in.Limit && (dbIdx < len(ranked) || catIdx < len(catCandidates)) {
			pickCatalog := false
			switch {
			case dbIdx >= len(ranked):
				pickCatalog = true
			case catIdx >= len(catCandidates):
				pickCatalog = false
			default:
				c := compareSearchRank(catCandidates[catIdx].score, catCandidates[catIdx].key, ranked[dbIdx].Score, ranked[dbIdx].Key)
				if backwards {
					pickCatalog = c > 0
				} else {
					pickCatalog = c < 0
				}
			}
			var item model.ContentSearchItem
			var rank db.SearchRankedObject
			if pickCatalog {
				entry := catCandidates[catIdx]
				item = entry.item
				rank = db.SearchRankedObject{Key: entry.key, Score: entry.score}
			} else {
				rank = ranked[dbIdx]
				var matched bool
				item, matched, err = searchPreview(u, objectMap[rank.Key], fragmentMap[rank.Key], terms, paths, principal, s.redactionKey)
				if err != nil {
					return err
				}
				if !matched {
					dbIdx++
					continue
				}
			}
			proposed := append(slices.Clone(out.Items), item)
			raw, err := json.Marshal(proposed)
			if err != nil {
				return err
			}
			if len(raw) > 230<<10 {
				if len(out.Items) == 0 {
					return model.WorkspaceFailure("limit_exceeded", "A search preview exceeds the result budget; narrow the query")
				}
				break
			}
			out.Items = proposed
			selected = append(selected, rank)
			if pickCatalog {
				catIdx++
			} else {
				dbIdx++
			}
		}
		if backwards {
			slices.Reverse(out.Items)
			slices.Reverse(selected)
		}
		first, last := cursor, cursor
		if len(selected) > 0 {
			first = &searchCursor{Version: 1, Digest: dg, Key: selected[0].Key, Score: selected[0].Score}
			v := selected[len(selected)-1]
			last = &searchCursor{Version: 1, Digest: dg, Key: v.Key, Score: v.Score}
		}
		anyCatBefore := func(c *searchCursor) bool {
			return c != nil && len(catalogEntries) > 0 && compareSearchRank(catalogEntries[0].score, catalogEntries[0].key, c.Score, c.Key) < 0
		}
		anyCatAfter := func(c *searchCursor) bool {
			return c != nil && len(catalogEntries) > 0 && compareSearchRank(catalogEntries[len(catalogEntries)-1].score, catalogEntries[len(catalogEntries)-1].key, c.Score, c.Key) > 0
		}

		var hasBefore, hasAfter bool
		switch {
		case len(selected) == 0:
			hasBefore = emptyBefore || catBeforeAnchor
			hasAfter = emptyAfter || catAfterAnchor
		case !backwards:
			dbHasBefore := (len(ranked) > 0 && ranked[0].HasBefore) || (len(ranked) == 0 && emptyBefore)
			if !dbHasBefore && !onlyCatalog && len(ranked) == 0 && first != nil && !anyCatBefore(first) {
				probeRows, _, _, probeErr := w.SearchObjects(where, args, terms, &db.SearchRankedObject{Key: first.Key, Score: first.Score}, true, 1)
				if probeErr != nil {
					return probeErr
				}
				dbHasBefore = len(probeRows) > 0
			}
			dbHasAfter := dbIdx < len(ranked) || (len(ranked) > 0 && ranked[len(ranked)-1].HasAfter) || (len(ranked) == 0 && emptyAfter)
			hasBefore = dbHasBefore || anyCatBefore(first)
			hasAfter = dbHasAfter || catIdx < len(catCandidates)
		default:
			dbHasAfter := (len(ranked) > 0 && ranked[0].HasAfter) || (len(ranked) == 0 && emptyAfter)
			if !dbHasAfter && !onlyCatalog && len(ranked) == 0 && last != nil && !anyCatAfter(last) {
				probeRows, _, _, probeErr := w.SearchObjects(where, args, terms, &db.SearchRankedObject{Key: last.Key, Score: last.Score}, false, 1)
				if probeErr != nil {
					return probeErr
				}
				dbHasAfter = len(probeRows) > 0
			}
			dbHasBefore := dbIdx < len(ranked) || (len(ranked) > 0 && ranked[len(ranked)-1].HasBefore) || (len(ranked) == 0 && emptyBefore)
			hasBefore = dbHasBefore || catIdx < len(catCandidates)
			hasAfter = dbHasAfter || anyCatAfter(last)
		}
		probe := func(c *searchCursor, exists bool) (bool, string, error) {
			if c == nil || !exists {
				return false, "", nil
			}
			raw, err := json.Marshal(c)
			if err != nil {
				return false, "", err
			}
			encoded := base64.RawURLEncoding.EncodeToString(raw)
			if len(encoded) > 8192 {
				return false, "", model.WorkspaceFailure("limit_exceeded", "Search cursor exceeds its budget")
			}
			return true, encoded, nil
		}
		out.Pagination.HasMoreBefore, out.Pagination.BeforeCursor, err = probe(first, hasBefore)
		if err != nil {
			return err
		}
		out.Pagination.HasMoreAfter, out.Pagination.AfterCursor, err = probe(last, hasAfter)
		return err
	})
	if ctx.Err() != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return model.ContentSearchResult{}, ctx.Err()
		}
		return model.ContentSearchResult{}, model.WorkspaceFault("canceled", "Search deadline or cancellation stopped the read", ctx.Err())
	}
	if err != nil {
		return model.ContentSearchResult{}, err
	}
	return out, nil
}

// searchPreview derives the current plugin URI from its stable index identity and redacts unauthorized channel URIs for non-admin readers.
func searchPreview(w *writeUnit, object model.SearchObject, fragments []model.SearchFragment, terms []string, paths map[string]string, principal *auth.Principal, redactionKey []byte) (model.ContentSearchItem, bool, error) {
	item := model.ContentSearchItem{Kind: object.Kind, Title: object.Title, RowID: object.RowID, Reference: object.Reference, Hits: []model.SearchHit{}}
	if object.NodeID != "" {
		p, ok := paths[string(object.NodeID)]
		if !ok {
			node, err := w.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: object.NodeID}})
			if err != nil {
				return item, false, err
			}
			p, err = w.Path(node)
			if err != nil {
				return item, false, err
			}
			paths[string(object.NodeID)] = p
		}
		item.Path = p
	}
	if object.Kind == "plugin" {
		pkg, versioned, _ := strings.Cut(strings.TrimPrefix(object.Key, "plugin:"), ":")
		_, document, _ := strings.Cut(versioned, "/")
		item.Reference = model.PluginDocumentReference(pkg, document)
	}
	redact := principal == nil || !principal.IsAdmin()
	seen := map[string]bool{}
	matchedTerms := map[string]bool{}
	for _, fragment := range fragments {
		hit := model.SearchHit{Field: fragment.Field, Terms: []string{}}
		if (object.Kind == "row" || object.Kind == "table") && base.WorkspaceFieldID(fragment.Field).Validate() == nil {
			t, err := w.load(object.NodeID)
			if err != nil {
				return item, false, err
			}
			f, err := t.Field(fragment.Field, "")
			if err != nil {
				return item, false, err
			}
			hit.FieldID, hit.Field = f.ID, f.Name
		}
		text := fragment.Text
		tokens := " " + fragment.Tokens + " "
		if redact {
			redacted := redactChannelText(redactionKey, principal, text)
			if redacted != text {
				text = redacted
				reindexed, err := lexical.Fragments(text)
				if err != nil {
					return item, false, err
				}
				var tb strings.Builder
				tb.WriteByte(' ')
				for _, rf := range reindexed {
					tb.WriteString(rf.Tokens)
					tb.WriteByte(' ')
				}
				tokens = tb.String()
			}
		}
		for _, term := range terms {
			if strings.Contains(tokens, " "+lexical.Encode(term)+" ") && !seen[fragment.Field+"\x00"+term] {
				seen[fragment.Field+"\x00"+term] = true
				matchedTerms[term] = true
				hit.Terms = append(hit.Terms, term)
			}
		}
		if len(hit.Terms) == 0 {
			continue
		}
		hit.Snippet = searchSnippet(text, hit.Terms[0])
		item.Hits = append(item.Hits, hit)
	}
	if redact && len(matchedTerms) < len(terms) {
		return item, false, nil
	}
	return item, true, nil
}

// searchSnippet locates the match by rune so a byte-length change during case folding does not shift the excerpt in the original text.
func searchSnippet(text, term string) string {
	lower := strings.ToLower(text)
	at := max(strings.Index(lower, term), 0)
	n := utf8.RuneCountInString(lower[:at])
	runes := []rune(text)
	start := max(0, n-60)
	end := min(len(runes), start+240)
	return string(runes[start:end])
}
