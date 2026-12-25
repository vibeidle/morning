package workspace

import (
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/xlog"
)

// ApplyPatch executes the same parsed grammar for HTTP text, native raw tools and programmatic strings.
// On an uncertain commit it checks the durable receipt with a separate, bounded context rather than reporting committed sections as failed.
func (s *Service) ApplyPatch(ctx context.Context, raw string) (model.WorkspaceWriteResult, error) {
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	patch, e := model.ParseWorkspacePatch(raw)
	if e != nil {
		return model.WorkspaceWriteResult{}, e
	}
	for _, section := range patch.Sections {
		if err := db.CheckWorkspaceWritable(section.Path); err != nil {
			return model.WorkspaceWriteResult{}, err
		}
		if section.MoveTo != "" {
			if err := db.CheckWorkspaceWritable(section.MoveTo); err != nil {
				return model.WorkspaceWriteResult{}, err
			}
		}
	}
	items := make([]model.WorkspaceWriteItem, len(patch.Sections))
	for i, section := range patch.Sections {
		items[i] = patchItem(section, i)
	}
	initial := model.WorkspaceWriteResult{RequestID: patch.RequestID, Status: "in_progress", Atomicity: patch.Atomic, Items: items}
	if err := patchReceiptPreflight(patch.RequestID, items); err != nil {
		rejected := model.WorkspaceWriteResult{RequestID: patch.RequestID, Status: "failed", Atomicity: patch.Atomic, Committed: new(false), Items: items, Error: business(err)}
		return rejected, err
	}
	if patch.Atomic == "patch" {
		return s.atomic(ctx, "fs_apply_patch", patch.RequestID, patch, items, func(w *db.WorkspaceTx, _ model.WorkspaceActor, result *model.WorkspaceWriteResult) error {
			result.Atomicity = "patch"
			if err := patchPreflight(w, patch); err != nil {
				return err
			}
			state := newPatchExecState(s.observer)
			if err := applySections(w, patch.Sections, result.Items, state); err != nil {
				return err
			}
			return finalizeDocumentsWithState(w, result, state)
		})
	}
	expiry, err := expiration(patch.RequestID)
	if err != nil {
		return initial, err
	}
	dg, err := digest(patch)
	if err != nil {
		return initial, err
	}
	result := initial
	syncItems := slices.Clone(items)
	replayedTerminal := false
	request := model.WorkspaceReceipt{Principal: actor.Principal, RequestID: patch.RequestID, Operation: "fs_apply_patch", Digest: dg, ExpiresAt: expiry}
	inputDigest := func() (string, error) { return dg, nil }
	err = s.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
		r, ok, err := w.Receipt(actor.Principal, patch.RequestID)
		if err != nil {
			return err
		}
		if ok {
			if err := checkReplay(r, request.Operation, inputDigest); err != nil {
				return err
			}
			result, err = receiptResult(w, r)
			hydratePatchItems(&result, patch.Sections)
			if result.Status != "in_progress" {
				replayedTerminal = true
			} else if len(result.Items) == len(syncItems) {
				syncItems = slices.Clone(result.Items)
			}
			return err
		}
		if !time.Now().Before(expiry) {
			return model.WorkspaceFailure("expired_request", "Request admission window has expired")
		}
		if err := s.maybePruneReceipts(w); err != nil {
			return err
		}
		if err := patchPreflight(w, patch); err != nil {
			return err
		}
		r = request
		return saveReceipt(w, &r, &result)
	})
	if err != nil {
		return s.recoverReceipt(ctx, result, request, inputDigest, err)
	}
	collector := model.RunCollectorFrom(ctx)
	for i, section := range patch.Sections {
		if result.Status != "in_progress" {
			break
		}
		var sectionObs []model.RunWriteObservation
		var obsErr error
		err = s.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			sectionObs = nil
			obsErr = nil
			r, ok, err := w.Receipt(actor.Principal, patch.RequestID)
			if err != nil {
				return err
			}
			if !ok {
				return model.WorkspaceFailure("expired_request", "Receipt expired before unfinished work resumed")
			}
			stored, err := receiptResult(w, r)
			if err != nil {
				return err
			}
			hydratePatchItems(&stored, patch.Sections)
			if stored.Status != "in_progress" {
				result = stored
				return nil
			}
			if stored.Items[i].Status != "not_executed" {
				syncItems[i] = stored.Items[i]
				result = stored
				return nil
			}
			result = stored
			if !time.Now().Before(expiry) {
				result.Error = model.WorkspaceFailure("expired_request", "Request expired; committed sections remain applied")
				finishPatch(&result)
				return saveReceipt(w, &r, &result)
			}
			savedReceipt := r
			err = w.Attempt(func(unit *db.WorkspaceTx) error {
				state := newPatchExecState(s.observer)
				if err := applySection(unit, section, &result.Items[i], state); err != nil {
					return err
				}
				if err := finalizeDocumentsWithState(unit, &model.WorkspaceWriteResult{Items: result.Items[i : i+1]}, state); err != nil {
					return err
				}
				if !time.Now().Before(expiry) {
					return model.WorkspaceFailure("expired_request", "Request expired before section commit")
				}
				if i == len(patch.Sections)-1 {
					finishPatch(&result)
				}
				if err := saveReceipt(unit, &r, &result); err != nil {
					return err
				}
				if collector != nil {
					sectionObs, obsErr = observeCommittedItems(unit, result.Items[i:i+1])
				}
				return nil
			})
			if err == nil {
				syncItems[i] = result.Items[i]
				return nil
			}
			r = savedReceipt
			failure := business(err)
			if failure == nil {
				return err
			}
			result.Items[i] = patchItem(section, i)
			result.Items[i].Status = "failed"
			result.Items[i].Error = failure
			syncItems[i] = result.Items[i]
			if i == len(patch.Sections)-1 || failure.Code == "permission_denied" || failure.Code == "limit_exceeded" || failure.Code == "expired_request" {
				result.Error = failure
				finishPatch(&result)
			}
			return saveReceipt(w, &r, &result)
		})
		if err != nil {
			recovered, recErr := s.recoverReceipt(ctx, result, request, inputDigest, err)
			hydratePatchItems(&recovered, patch.Sections)
			return recovered, recErr
		}
		if obsErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("requestID", request.RequestID), obsErr).Msg("Failed to resolve committed patch outputs for RunCollector")
		}
		if collector != nil && len(sectionObs) > 0 {
			collector.Record(sectionObs)
		}
	}
	if !replayedTerminal && len(syncItems) == len(patch.Sections) {
		result.Items = syncItems
	}
	result.Persisted = true
	return result, nil
}

// hydratePatchItems restores deterministic section path and action fields when resuming from a compacted <4 KiB in_progress receipt.
func hydratePatchItems(result *model.WorkspaceWriteResult, sections []model.WorkspacePatchSection) {
	if len(result.Items) != len(sections) {
		return
	}
	for i, section := range sections {
		if result.Items[i].Path == "" {
			result.Items[i].SectionIndex = new(i)
			result.Items[i].Path = section.Path
			result.Items[i].Action = section.Action
		}
	}
}

func finishPatch(result *model.WorkspaceWriteResult) {
	successes, failures := 0, 0
	for _, item := range result.Items {
		if item.Status == "applied" || item.Status == "unchanged" {
			successes++
		} else {
			failures++
		}
	}
	result.Committed = nil
	switch {
	case failures == 0:
		result.Status = "committed"
		result.Committed = new(true)
	case successes == 0:
		result.Status = "failed"
		result.Committed = new(false)
	default:
		result.Status = "partial"
	}
}

// applySections guards directories against external membership changes, not child edits admitted in the same transaction.
func applySections(w *db.WorkspaceTx, sections []model.WorkspacePatchSection, items []model.WorkspaceWriteItem, state *patchExecState) error {
	guarded := map[string]bool{}
	for i, section := range sections {
		if section.Action != "rmdir" && section.Action != "movedir" {
			continue
		}
		node, err := w.Node(model.WorkspaceTarget{Path: section.Path})
		if err == nil {
			_, err = guardNode(w, node, section.IfMatch)
		}
		if err != nil {
			items[i].Status = "failed"
			items[i].Error = business(err)
			return err
		}
		guarded[section.Path] = true
	}
	for i, section := range sections {
		if guarded[section.Path] {
			node, err := w.Node(model.WorkspaceTarget{Path: section.Path})
			if err != nil {
				return err
			}
			section.IfMatch = db.WorkspaceETag(node)
		}
		if err := applySection(w, section, &items[i], state); err != nil {
			return err
		}
	}
	return nil
}
