// Package workspace implements virtual library documents, typed tables, lexical search, and write receipts.
package workspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Service shares identity, authorization and write semantics across HTTP and catalog callers.
type Service struct {
	store               *db.Store
	catalog             Catalog
	redactionKey        []byte
	observer            *patchWriteObserver
	receiptPruneCounter atomic.Int64
	autoIndexMu         sync.Mutex
	autoIndexPolicy     AutoIndexPolicy
	autoIndexClock      time.Time
	sessionExpander     func(context.Context, *auth.Principal, []string) ([]string, error)
	backlinkBatchSize   int
}

// SetSessionExpander injects a read-only helper that expands authorized account identity URIs
// to include their current backed-up session URIs for /identities/references compatibility.
func (s *Service) SetSessionExpander(fn func(context.Context, *auth.Principal, []string) ([]string, error)) {
	if s != nil {
		s.sessionExpander = fn
	}
}

const receiptPruneSampleInterval = 64

func (s *Service) maybePruneReceipts(w *db.WorkspaceTx) error {
	if s.receiptPruneCounter.Add(1)%receiptPruneSampleInterval != 1 {
		return nil
	}
	return w.PruneExpiredReceipts(time.Now())
}

// Catalog supplies live authorized function documentation without source messages.
type Catalog interface {
	SearchDocuments(context.Context) ([]model.SearchObject, error)
	PluginSearchKeys(context.Context) ([]string, error)
}

// New injects business persistence; it neither creates nodes nor starts execution.
func New(store *db.Store, catalog Catalog) *Service {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return &Service{store: store, catalog: catalog, redactionKey: key, autoIndexPolicy: DefaultAutoIndexPolicy()}
}

// WithAtomicApprovalLock acquires the workspace write semaphore before an outer morning.db write
// transaction begins for atomic doc.*/table.* pending-action approvals.
func (s *Service) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.store == nil {
		return fn(ctx)
	}
	return s.store.WithWorkspaceAtomicLock(ctx, fn)
}

// SetRedactionKey sets the instance-level HMAC key used to redact unauthorized Channel URIs in WorkspaceRead responses.
func (s *Service) SetRedactionKey(key []byte) {
	if len(key) == 0 {
		return
	}
	s.redactionKey = append([]byte(nil), key...)
}

func digest(value any) (string, error) {
	raw, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	canonical, err := sqltype.ParseJSON(raw)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(canonical.Bytes())), nil
}

func (plan *ApplyItems) digest() (string, error) {
	raw, err := json.Marshal([]any{plan.metadata, plan.intent})
	if err != nil {
		return "", err
	}
	canonical, err := sqltype.CanonicalJSON(raw)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(canonical)), nil
}

// EffectiveRequestID binds an optional body/header pair; an omitted ID uses the host-derived default of an Agent invocation, else a random UUIDv7.
func EffectiveRequestID(ctx context.Context, body, header string) (string, error) {
	if body != "" && header != "" && body != header {
		return "", model.WorkspaceFailure("invalid_field", "Body and header request IDs differ")
	}
	if body == "" {
		body = header
	}
	if body == "" {
		body = model.DefaultRequestIDFrom(ctx)
	}
	if body == "" {
		body = uuid.NewV7().String()
	}
	_, err := expiration(body)
	return body, err
}

func authorizeRead(ctx context.Context) (*auth.Principal, error) {
	p := auth.FromContext(ctx)
	if p == nil || p.Subject == "" {
		return nil, errors.ErrUnauthenticated
	}
	if !p.CanReadWorkspace() {
		return nil, errors.ErrPermissionDenied
	}
	return p, nil
}

func authorizeWrite(ctx context.Context) (model.WorkspaceActor, error) {
	p := auth.FromContext(ctx)
	if p == nil || p.Subject == "" {
		return model.WorkspaceActor{}, errors.ErrUnauthenticated
	}
	if !p.IsAdmin() {
		return model.WorkspaceActor{}, errors.ErrPermissionDenied
	}
	return model.WorkspaceActor{Principal: p.Subject}, nil
}

func expiration(id string) (time.Time, error) {
	u, e := uuid.Parse(id)
	if e != nil || u[6]>>4 != 7 || u[8]>>6 != 2 || u.String() != id {
		return time.Time{}, model.WorkspaceFailure("invalid_field", "Request ID must be canonical UUIDv7")
	}
	ms := int64(0)
	for _, b := range u[:6] {
		ms = ms<<8 | int64(b)
	}
	at := time.UnixMilli(ms)
	if at.After(time.Now().Add(5 * time.Minute)) {
		return time.Time{}, model.WorkspaceFailure("expired_request", "Request time is more than five minutes in the future")
	}
	return at.Add(7 * 24 * time.Hour), nil
}

func business(err error) *model.WorkspaceError {
	return model.WorkspaceBusinessError(err)
}

func trimReceiptError(f *model.WorkspaceError, maxMsg int) *model.WorkspaceError {
	if f == nil {
		return nil
	}
	small := *f
	small.Current = nil
	small.CurrentMissing = nil
	small.ValidOptions = nil
	small.OptionsPage = nil
	small.Candidates = nil
	small.Impact = nil
	if maxMsg > 0 && len(small.Message) > maxMsg {
		cut := maxMsg
		for cut > 0 && !utf8.RuneStart(small.Message[cut]) {
			cut--
		}
		small.Message = small.Message[:cut]
	}
	return &small
}

func buildReceiptSummary(operation string, result model.WorkspaceWriteResult) model.WorkspaceWriteResult {
	summary := &model.WorkspaceWriteSummary{
		Operation: operation,
		Total:     len(result.Items),
	}
	seenRow := make(map[base.WorkspaceRowID]bool, 32)
	for _, item := range result.Items {
		switch item.Status {
		case "applied":
			summary.Applied++
		case "unchanged":
			summary.Unchanged++
		case "failed":
			summary.Failed++
		}
		if item.RowID != "" && len(summary.FirstRowIDs) < 32 && !seenRow[item.RowID] {
			seenRow[item.RowID] = true
			summary.FirstRowIDs = append(summary.FirstRowIDs, item.RowID)
		}
	}
	return model.WorkspaceWriteResult{
		RequestID: result.RequestID,
		Status:    result.Status,
		Atomicity: result.Atomicity,
		Committed: result.Committed,
		Items:     []model.WorkspaceWriteItem{},
		Error:     trimReceiptError(result.Error, 512),
		Summary:   summary,
	}
}

// compactInProgressReceipt keeps transient file-atomic patch progress bounded by MaxWorkspaceReceiptBytes (64 KiB)
// so 100-section default file-atomic patches remain resumable while terminal receipts stay strictly <4 KiB.
func compactInProgressReceipt(result model.WorkspaceWriteResult) ([]byte, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(raw) <= model.MaxWorkspaceReceiptBytes {
		return raw, nil
	}
	trimmed := result
	trimmed.Items = slices.Clone(result.Items)
	for i := range trimmed.Items {
		brief := &trimmed.Items[i]
		brief.Old = nil
		brief.OldMissing = nil
		brief.Values = nil
		brief.NormalizedLinks = nil
		brief.Ranges = nil
		brief.RowIDs = nil
		brief.CreatedOptions = nil
		brief.OptionIDs = nil
		brief.Error = trimReceiptError(brief.Error, 512)
	}
	trimmed.Error = trimReceiptError(trimmed.Error, 512)
	raw, err = json.Marshal(trimmed)
	if err != nil {
		return nil, err
	}
	if len(raw) > model.MaxWorkspaceReceiptBytes {
		return nil, model.WorkspaceLimit("receipt", "bytes", len(raw), model.MaxWorkspaceReceiptBytes)
	}
	return raw, nil
}

func compactPersistedReceipt(operation string, result model.WorkspaceWriteResult) ([]byte, error) {
	if result.Status == "in_progress" {
		return compactInProgressReceipt(result)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(raw) < model.MaxWorkspaceReceiptSummaryBytes {
		return raw, nil
	}
	trimmed := result
	trimmed.Items = slices.Clone(result.Items)
	for i := range trimmed.Items {
		brief := &trimmed.Items[i]
		brief.Old = nil
		brief.OldMissing = nil
		brief.Values = nil
		brief.NormalizedLinks = nil
		brief.Ranges = nil
		brief.RowIDs = nil
		brief.CreatedOptions = nil
		brief.OptionIDs = nil
		brief.Error = trimReceiptError(brief.Error, 512)
	}
	trimmed.Error = trimReceiptError(trimmed.Error, 512)
	raw, err = json.Marshal(trimmed)
	if err != nil {
		return nil, err
	}
	if len(raw) < model.MaxWorkspaceReceiptSummaryBytes {
		return raw, nil
	}
	return json.Marshal(buildReceiptSummary(operation, result))
}

// saveReceipt persists a bounded (<4 KiB) idempotency summary while leaving the caller's synchronous result intact.
func saveReceipt(w *db.WorkspaceTx, r *model.WorkspaceReceipt, result *model.WorkspaceWriteResult) error {
	raw, err := compactPersistedReceipt(r.Operation, *result)
	if err != nil {
		return err
	}
	r.Result, err = sqltype.ParseJSON(raw)
	if err != nil {
		return err
	}
	r.Bytes = int64(len(r.Result.Bytes()))
	return w.SaveReceipt(*r)
}

func admitReceipt(ctx context.Context, operation, id string) (model.WorkspaceActor, model.WorkspaceReceipt, error) {
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return actor, model.WorkspaceReceipt{}, err
	}
	expiry, err := expiration(id)
	return actor, model.WorkspaceReceipt{Principal: actor.Principal, RequestID: id, Operation: operation, ExpiresAt: expiry}, err
}

func (s *Service) atomic(ctx context.Context, operation, id string, input any, items []model.WorkspaceWriteItem, execute func(*db.WorkspaceTx, model.WorkspaceActor, *model.WorkspaceWriteResult) error) (model.WorkspaceWriteResult, error) {
	actor, request, err := admitReceipt(ctx, operation, id)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	sum, err := digest(input)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	return s.commitReceipt(ctx, request, func() (string, error) { return sum, nil }, items, func(tx *db.WorkspaceTx, result *model.WorkspaceWriteResult) error {
		return execute(tx, actor, result)
	})
}

// commitReceipt commits content and the terminal receipt together, recording known failures only after rollback.
func (s *Service) commitReceipt(ctx context.Context, request model.WorkspaceReceipt, inputDigest func() (string, error), items []model.WorkspaceWriteItem, execute func(*db.WorkspaceTx, *model.WorkspaceWriteResult) error) (model.WorkspaceWriteResult, error) {
	return s.commitReceiptOnTable(ctx, "", request, inputDigest, items, execute)
}

func (s *Service) commitReceiptOnTable(ctx context.Context, tableID base.WorkspaceNodeID, request model.WorkspaceReceipt, inputDigest func() (string, error), items []model.WorkspaceWriteItem, execute func(*db.WorkspaceTx, *model.WorkspaceWriteResult) error) (model.WorkspaceWriteResult, error) {
	result := model.WorkspaceWriteResult{RequestID: request.RequestID, Status: "in_progress", Atomicity: "batch", Items: items}
	collector := model.RunCollectorFrom(ctx)
	var observations []model.RunWriteObservation
	var obsErr error
	replayed := false
	runTx := func(fn func(*db.WorkspaceTx) error) error {
		if tableID != "" {
			return s.store.WorkspaceTableWrite(ctx, tableID, fn)
		}
		return s.store.WorkspaceWrite(ctx, fn)
	}
	err := runTx(func(w *db.WorkspaceTx) error {
		observations = nil
		obsErr = nil
		replayed = false
		r, exists, err := w.Receipt(request.Principal, request.RequestID)
		if err != nil {
			return err
		}
		if exists {
			replayed = true
			if err := checkReplay(r, request.Operation, inputDigest); err != nil {
				return err
			}
			result, err = receiptResult(w, r)
			return err
		}
		if !time.Now().Before(request.ExpiresAt) {
			return model.WorkspaceFailure("expired_request", "Request admission window has expired")
		}
		if err := s.maybePruneReceipts(w); err != nil {
			return err
		}
		r = request
		persist := func(tx *db.WorkspaceTx) error {
			if r.Digest == "" {
				sum, err := inputDigest()
				if err != nil {
					return err
				}
				r.Digest = sum
			}
			return saveReceipt(tx, &r, &result)
		}
		err = w.Attempt(func(unit *db.WorkspaceTx) error {
			err := execute(unit, &result)
			if err == nil {
				if !time.Now().Before(request.ExpiresAt) {
					return model.WorkspaceFailure("expired_request", "Request expired before commit")
				}
				result.Status = "committed"
				result.Committed = new(true)
				err = persist(unit)
				if err == nil && collector != nil {
					observations, obsErr = observeCommittedItems(unit, result.Items)
				}
			}
			if err == nil {
				return nil
			}
			if failure := business(err); failure != nil {
				return failure
			}
			return model.WorkspaceFault("storage_error", "Workspace changes were rolled back", err)
		})
		if err == nil {
			return nil
		}
		failure := business(err)
		if failure == nil {
			return err
		}
		result.Status = "failed"
		result.Committed = new(false)
		result.Error = failure
		r.Bytes = 0
		clearUncommitted(result.Items)
		return persist(w)
	})
	if err != nil {
		return s.recoverReceipt(ctx, result, request, inputDigest, err)
	}
	if obsErr != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("requestID", request.RequestID), obsErr).Msg("Failed to resolve committed workspace outputs for RunCollector")
	}
	if collector != nil && !replayed && result.Status == "committed" && len(observations) > 0 {
		collector.Record(observations)
	}
	result.Persisted = true
	return result, nil
}

func observeCommittedItems(tx *db.WorkspaceTx, items []model.WorkspaceWriteItem) ([]model.RunWriteObservation, error) {
	if len(items) == 0 {
		return nil, nil
	}
	uniqueIDs := make([]base.WorkspaceNodeID, 0, len(items))
	seen := make(map[base.WorkspaceNodeID]bool, len(items))
	for _, item := range items {
		if item.NodeID == "" || (item.Status != "applied" && item.Status != "unchanged") || isNodeDeleteAction(item) {
			continue
		}
		if !seen[item.NodeID] {
			seen[item.NodeID] = true
			uniqueIDs = append(uniqueIDs, item.NodeID)
		}
	}
	var (
		summaries map[base.WorkspaceNodeID]db.WorkspaceNodeSummary
		firstErr  error
	)
	if len(uniqueIDs) > 0 {
		var err error
		summaries, err = tx.WorkspaceNodesWithPaths(uniqueIDs)
		if err != nil {
			firstErr = err
		}
	}
	obs := make([]model.RunWriteObservation, 0, len(items))
	for _, item := range items {
		if item.NodeID == "" || (item.Status != "applied" && item.Status != "unchanged") {
			continue
		}
		if isNodeDeleteAction(item) {
			obs = append(obs, model.RunWriteObservation{
				NodeID:  item.NodeID,
				Path:    item.Path,
				Action:  item.Action,
				Status:  item.Status,
				Deleted: true,
			})
			continue
		}
		summary, ok := summaries[item.NodeID]
		if !ok {
			continue
		}
		if summary.Kind == "directory" && (item.Action == "move" || item.Action == "movedir") && item.Status == "applied" {
			relocated, err := observeMovedDirectoryChildren(tx, item.NodeID)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			obs = append(obs, relocated...)
			continue
		}
		obs = append(obs, model.RunWriteObservation{
			NodeID: item.NodeID,
			Kind:   summary.Kind,
			Path:   summary.Path,
			Action: item.Action,
			Status: item.Status,
			RowID:  item.RowID,
		})
	}
	return obs, firstErr
}

func observeMovedDirectoryChildren(tx *db.WorkspaceTx, dirID base.WorkspaceNodeID) ([]model.RunWriteObservation, error) {
	root, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: dirID}})
	if err != nil {
		return nil, err
	}
	nodes, err := tx.WorkspaceSubtree(root)
	if err != nil {
		return nil, err
	}
	childIDs := make([]base.WorkspaceNodeID, 0, len(nodes))
	for _, node := range nodes {
		if node.Kind == "document" || node.Kind == "table" || node.Kind == "dashboard" {
			childIDs = append(childIDs, node.ID)
		}
	}
	if len(childIDs) == 0 {
		return nil, nil
	}
	summaries, err := tx.WorkspaceNodesWithPaths(childIDs)
	if err != nil {
		return nil, err
	}
	out := make([]model.RunWriteObservation, 0, len(childIDs))
	for _, id := range childIDs {
		summary, ok := summaries[id]
		if !ok || summary.Path == "" {
			continue
		}
		out = append(out, model.RunWriteObservation{
			NodeID: id,
			Kind:   summary.Kind,
			Path:   summary.Path,
			Action: "relocate",
			Status: "applied",
		})
	}
	return out, nil
}

func isNodeDeleteAction(item model.WorkspaceWriteItem) bool {
	if item.RowID != "" {
		return false
	}
	switch item.Action {
	case "delete", "rmdir", "dropTable", "deleteSubtree":
		return true
	default:
		return false
	}
}

func checkReplay(stored model.WorkspaceReceipt, operation string, inputDigest func() (string, error)) error {
	if !time.Now().Before(stored.ExpiresAt) {
		return model.WorkspaceFailure("expired_request", "Receipt expired")
	}
	sum, err := inputDigest()
	if err != nil {
		return err
	}
	return stored.CheckReplay(operation, sum)
}

func (s *Service) recoverReceipt(ctx context.Context, result model.WorkspaceWriteResult, request model.WorkspaceReceipt, inputDigest func() (string, error), cause error) (model.WorkspaceWriteResult, error) {
	if business(cause) != nil {
		return result, cause
	}
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	known, err := s.receipt(check, request.RequestID, func(stored model.WorkspaceReceipt) error {
		return checkReplay(stored, request.Operation, inputDigest)
	})
	if err == nil {
		switch known.Status {
		case "committed", "failed", "partial":
			return known, nil
		default:
			return known, cause
		}
	}
	if failure := business(err); failure != nil && (failure.Code == "idempotency_conflict" || failure.Code == "expired_request") {
		return model.WorkspaceWriteResult{}, err
	}
	return model.WorkspaceWriteResult{RequestID: request.RequestID, Atomicity: result.Atomicity, Status: "outcome_unknown"}, cause
}

func clearUncommitted(items []model.WorkspaceWriteItem) {
	for index, item := range items {
		status := item.Status
		if status == "applied" || status == "unchanged" {
			status = "rolled_back"
		}
		items[index] = model.WorkspaceWriteItem{Action: item.Action, Status: status, ItemIndex: item.ItemIndex, OperationIndex: item.OperationIndex, SectionIndex: item.SectionIndex, Path: item.Path, Error: item.Error}
	}
}

// List reads a bounded direct-child page without creating missing folders or reading document bodies.
func (s *Service) List(ctx context.Context, target model.WorkspaceTarget, after string, limit int) ([]model.WorkspaceNodeView, error) {
	principal, err := authorizeRead(ctx)
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = 100
	}
	out := []model.WorkspaceNodeView{}
	err = s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
		node, e := w.Node(target)
		if e != nil {
			return e
		}
		if node.Kind != "directory" {
			return model.WorkspaceFailure("invalid_field", "Listing requires a directory")
		}
		parentPath, e := w.Path(node)
		if e != nil {
			return e
		}
		rows, e := w.ChildrenWithSize(node.ID, after, limit)
		if e != nil {
			return e
		}
		var dirIDs, tableIDs []base.WorkspaceNodeID
		for _, r := range rows {
			switch r.Kind {
			case "directory":
				dirIDs = append(dirIDs, r.ID)
			case "table":
				tableIDs = append(tableIDs, r.ID)
			}
		}
		counts, e := w.WorkspaceNodeItemCounts(dirIDs, tableIDs)
		if e != nil {
			return e
		}
		for _, r := range rows {
			childPath := "/" + r.Name
			if parentPath != "/" {
				childPath = parentPath + "/" + r.Name
			}
			childNode := r.Node()
			view := model.WorkspaceNodeView{
				Node: childNode,
				Path: childPath,
			}
			switch r.Kind {
			case "directory", "table":
				view.ETag = db.WorkspaceETag(childNode)
				view.ItemCount = new(counts[r.ID])
			case "document", "dashboard":
				view.SizeBytes = new(r.SizeBytes)
			}
			s.redactNodeView(principal, &view)
			out = append(out, view)
		}
		return nil
	})
	return out, err
}

func (s *Service) FindNodes(ctx context.Context, nameContains string, limit int) ([]model.WorkspaceNodeMatch, error) {
	return s.FindNodesByKind(ctx, "", nameContains, limit)
}

func (s *Service) FindNodesByKind(ctx context.Context, kind, nameContains string, limit int) ([]model.WorkspaceNodeMatch, error) {
	return s.FindNodesQuery(ctx, model.WorkspaceNodeQuery{
		Kind:         kind,
		NameContains: nameContains,
		Limit:        limit,
	})
}

func (s *Service) FindNodesQuery(ctx context.Context, q model.WorkspaceNodeQuery) ([]model.WorkspaceNodeMatch, error) {
	principal, err := authorizeRead(ctx)
	if err != nil {
		return nil, err
	}
	if q.Kind != "" && !slices.Contains([]string{"directory", "document", "table", "dashboard"}, q.Kind) {
		return nil, model.WorkspaceFailure("invalid_field", "Expected directory, document, table, or dashboard for kind")
	}
	if !utf8.ValidString(q.NameContains) || strings.ContainsRune(q.NameContains, 0) {
		return nil, model.WorkspaceFailure("invalid_field", "Expected a valid UTF-8 name substring")
	}
	if len(q.Tags) > 0 {
		normalized, _, normErr := NormalizeNodeTags(q.Tags)
		if normErr != nil {
			return nil, normErr
		}
		q.Tags = normalized
	}
	if q.Sort != "" && q.Sort != "updated_desc" && q.Sort != "name_asc" {
		return nil, model.WorkspaceFailure("invalid_field", "Expected updated_desc or name_asc for sort")
	}
	if q.After != "" {
		if err := q.After.Validate(); err != nil {
			return nil, model.WorkspaceFailure("invalid_field", "Invalid after cursor nodeID")
		}
	}
	if q.Limit < 1 || q.Limit > 200 {
		return nil, model.WorkspaceFailure("invalid_field", "Node list limit must be 1..200")
	}
	var matches []model.WorkspaceNodeMatch
	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		var err error
		matches, err = tx.FindNodesQuery(q)
		return err
	})
	if err == nil && (principal == nil || !principal.IsAdmin()) {
		for i := range matches {
			if matches[i].Description != "" {
				matches[i].Description = redactChannelText(s.redactionKey, principal, matches[i].Description)
			}
		}
	}
	return matches, err
}

// Receipt reads the durable result under current principal authority, before resolving old admission paths.
func (s *Service) Receipt(ctx context.Context, id string) (model.WorkspaceWriteResult, error) {
	return s.receipt(ctx, id, nil)
}

func (s *Service) receipt(ctx context.Context, id string, verify func(model.WorkspaceReceipt) error) (model.WorkspaceWriteResult, error) {
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	var out model.WorkspaceWriteResult
	err = s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
		r, ok, e := w.Receipt(actor.Principal, id)
		if e != nil {
			return e
		}
		if !ok {
			return model.WorkspaceFailure("not_found", "Receipt not found; do not assume the write failed")
		}
		if verify != nil {
			if err := verify(r); err != nil {
				return err
			}
		}
		out, e = receiptResult(w, r)
		return e
	})
	out.Persisted = err == nil
	return out, err
}

func receiptResult(w *db.WorkspaceTx, r model.WorkspaceReceipt) (model.WorkspaceWriteResult, error) {
	if !time.Now().Before(r.ExpiresAt) {
		return model.WorkspaceWriteResult{}, model.WorkspaceFailure("expired_request", "Receipt expired")
	}
	out, e := r.Result.Decode[model.WorkspaceWriteResult]()
	if e != nil {
		return out, e
	}
	for _, item := range out.Items {
		if item.NodeID == "" || item.Action == "delete" || item.Action == "rmdir" || item.Action == "dropTable" || item.Action == "deleteSubtree" || item.Status != "applied" && item.Status != "unchanged" {
			continue
		}
		_, e := w.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: item.NodeID}})
		if e != nil {
			if b := business(e); b != nil && b.Code == "not_found" {
				out.CurrentResourceMissing = true
				continue
			}
			return out, e
		}
		if item.RowID != "" {
			_, exists, e := w.Row(item.NodeID, item.RowID)
			if e != nil {
				return out, e
			}
			if !exists {
				out.CurrentResourceMissing = true
			}
		}
	}
	return out, nil
}

func writableTarget(w *db.WorkspaceTx, target model.WorkspaceTarget) (model.WorkspaceNode, error) {
	node, err := w.Node(target)
	if err != nil {
		return node, err
	}
	p, err := w.Path(node)
	if err != nil {
		return node, err
	}
	return node, db.CheckWorkspaceWritable(p)
}

func patchItem(s model.WorkspacePatchSection, i int) model.WorkspaceWriteItem {
	return model.WorkspaceWriteItem{SectionIndex: new(i), Path: s.Path, Action: s.Action, Status: "not_executed"}
}

func applySection(w *db.WorkspaceTx, section model.WorkspacePatchSection, item *model.WorkspaceWriteItem, state *patchExecState) error {
	item.Status = "failed"
	fail := func(err error) error {
		item.Error = business(err)
		if item.Error != nil && item.Error.PatchLine == 0 {
			item.Error.PatchLine = section.Line
		}
		return err
	}
	if section.Action == "add" || section.Action == "mkdir" {
		kind := "document"
		content := ""
		if section.Action == "mkdir" {
			kind = "directory"
		} else if !hasMarkdownLinks(section.Added) {
			content = section.Added
		}
		node, err := w.CreateNode(section.Path, kind, content)
		if err != nil {
			return fail(err)
		}
		item.NodeID = node.ID
		item.ETag = db.WorkspaceETag(node)
		item.Status = "applied"
		item.Added = strings.Count(section.Added, "\n")
		if kind == "document" && state != nil {
			state.pending[node.ID] = pendingDocument{
				docPath:    section.Path,
				rawContent: section.Added,
				patchLine:  section.Line,
				isCreate:   true,
				item:       item,
			}
		}
		return nil
	}
	node, err := writableTarget(w, model.WorkspaceTarget{Path: section.Path})
	if err != nil {
		return fail(err)
	}
	item.NodeID = node.ID
	if state != nil {
		if pd, ok := state.pending[node.ID]; ok && !pd.unchanged {
			if err := finalizePendingDocument(w, node, pd, state); err != nil {
				return fail(err)
			}
			node, err = w.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: node.ID}})
			if err != nil {
				return fail(err)
			}
		}
	}
	view, guardErr := guardNode(w, node, section.IfMatch)
	if err := guardErr; err != nil {
		return fail(err)
	}
	if (section.Action == "rmdir" || section.Action == "movedir") && node.Kind != "directory" ||
		section.Action == "update" && node.Kind != "document" ||
		section.Action == "delete" && node.Kind != "document" && node.Kind != "dashboard" {
		return fail(model.WorkspaceFailure("invalid_field", "Patch section does not match node kind"))
	}
	if section.Action == "delete" || section.Action == "rmdir" {
		if err := w.DeleteNode(node); err != nil {
			return fail(err)
		}
		if state != nil {
			delete(state.pending, node.ID)
		}
		item.Status = "applied"
		return nil
	}
	if node.Kind == "directory" {
		updated, err := w.SaveNode(node, node.Content, section.MoveTo)
		if err != nil {
			return fail(err)
		}
		item.ETag = db.WorkspaceETag(updated)
		item.Status = "applied"
		if updated.Revision == node.Revision {
			item.Status = "unchanged"
		}
		return nil
	}
	edit, e := section.Apply(view.Node.Content)
	if e != nil {
		e.CurrentETag = view.ETag
		return fail(e)
	}
	unchanged := edit.Content == view.Node.Content && section.MoveTo == ""
	docPath := section.Path
	if section.MoveTo != "" {
		docPath = section.MoveTo
	}
	if state != nil {
		state.pending[node.ID] = pendingDocument{
			docPath:         docPath,
			oldPath:         section.Path,
			rawContent:      edit.Content,
			previousContent: node.Content,
			moveTo:          section.MoveTo,
			patchLine:       section.Line,
			unchanged:       unchanged,
			item:            item,
		}
	}
	item.MatchLevel = edit.MatchLevel
	item.Added = edit.Added
	item.Deleted = edit.Deleted
	item.Ranges = edit.Ranges
	item.Status = "applied"
	if unchanged {
		item.Status = "unchanged"
	}
	return nil
}
