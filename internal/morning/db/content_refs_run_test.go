package db_test

import (
	stderrors "errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChatContentRefsFourWriteEntriesAndBackfill(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "chat-refs-ch")
		if err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "org/alice")
		bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "bob")
		sessURI := uri.FormatSessionURI(string(ch.ID), "room/1")
		msgURI := uri.FormatMessageURI(string(ch.ID), "room/1", "m1")

		now := time.Now().UTC().Truncate(time.Second)
		if err := store.CreateChatSession(ctx, model.ChatSession{
			ID:              "chat_s1",
			Name:            "Planning",
			LastMessageTime: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID: "chat_s1",
			ID:        "cm_1",
			SenderID:  "user",
			Time:      now,
			Content:   "Discuss @[Alice](" + aliceURI + ") and " + msgURI,
			Status:    model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}
		refs, err := store.ContentRefsByTargets(ctx, model.ContentRefKindChat, []string{aliceURI, sessURI})
		if err != nil || len(refs) != 2 {
			t.Fatalf("after AppendChatMessage refs = %+v, err=%v (want 2)", refs, err)
		}

		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID:    "chat_s1",
			SubsessionID: "sub_1",
			ID:           "cm_sub",
			SenderID:     "assistant",
			Time:         now.Add(time.Second),
			Content:      "Initial @[Alice](" + aliceURI + ")",
			Status:       model.MessageStatusRunning,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateChatMessage(ctx, model.ChatMessage{
			SessionID:    "chat_s1",
			SubsessionID: "sub_1",
			ID:           "cm_sub",
			SenderID:     "assistant",
			Time:         now.Add(2 * time.Second),
			Content:      "Updated @[Bob](" + bobURI + ")",
			Status:       model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}
		bobRefs, err := store.ContentRefsByTargets(ctx, model.ContentRefKindChat, []string{bobURI})
		if err != nil || len(bobRefs) != 1 || bobRefs[0].ItemID != "cm_sub" {
			t.Fatalf("subsession UpdateChatMessage must replace content_refs before early return: %+v err=%v", bobRefs, err)
		}
		if err := store.UpdateChatMessage(ctx, model.ChatMessage{
			SessionID:    "chat_s1",
			SubsessionID: "sub_1",
			ID:           "cm_sub",
			SenderID:     "assistant",
			Time:         now.Add(3 * time.Second),
			Content:      "",
			Status:       model.MessageStatusCanceled,
		}); err != nil {
			t.Fatal(err)
		}
		bobRefs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindChat, []string{bobURI})
		if err != nil || len(bobRefs) != 0 {
			t.Fatalf("empty subsession UpdateChatMessage must clear old content_refs: %+v err=%v", bobRefs, err)
		}

		if err := store.DeleteChatMessage(ctx, "chat_s1", "cm_1"); err != nil {
			t.Fatal(err)
		}
		refs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindChat, []string{aliceURI, sessURI})
		if err != nil || len(refs) != 0 {
			t.Fatalf("after DeleteChatMessage refs = %+v err=%v (want 0)", refs, err)
		}

		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID: "chat_s1",
			ID:        "cm_2",
			SenderID:  "user",
			Time:      now.Add(4 * time.Second),
			Content:   "Follow up @[Bob](" + bobURI + ")",
			Status:    model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}
		if err := handle.Write().Where("kind = ?", model.ContentRefKindChat).Delete(&model.ContentRef{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteMigrationMarker(ctx, "people_groups_chat_refs_v1"); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		bobRefs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindChat, []string{bobURI})
		if err != nil || len(bobRefs) != 1 || bobRefs[0].SourceID != "chat_s1" || bobRefs[0].ItemID != "cm_2" {
			t.Fatalf("backfill after Migrate = %+v err=%v", bobRefs, err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		if err := store.DeleteChatSession(ctx, "chat_s1"); err != nil {
			t.Fatal(err)
		}
		bobRefs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindChat, []string{bobURI})
		if err != nil || len(bobRefs) != 0 {
			t.Fatalf("after DeleteChatSession refs = %+v err=%v (want 0)", bobRefs, err)
		}
	})
}

func TestDeleteChatSessionConcurrentUpdateLeavesZeroOrphanRefs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "chat-race-ch")
		if err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")
		bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "bob")

		scenarios := []struct {
			name        string
			initContent string
			nextContent string
		}{
			{
				name:        "no_prior_ref_to_new_ref",
				initContent: "plain text before terminal update",
				nextContent: "final reply mentioning @[Bob](" + bobURI + ")",
			},
			{
				name:        "old_ref_replaced_with_new_ref",
				initContent: "initial draft mentioning @[Alice](" + aliceURI + ")",
				nextContent: "final reply mentioning @[Bob](" + bobURI + ")",
			},
		}

		now := time.Now().UTC().Truncate(time.Second)
		for _, sc := range scenarios {
			for iter := range 12 {
				sessID := fmt.Sprintf("chat_race_%s_%d", sc.name, iter)
				msgID := fmt.Sprintf("cm_race_%d", iter)
				if err := store.CreateChatSession(ctx, model.ChatSession{
					ID:              sessID,
					Name:            "Race",
					LastMessageTime: now,
				}); err != nil {
					t.Fatal(err)
				}
				if err := store.AppendChatMessage(ctx, model.ChatMessage{
					SessionID: sessID,
					ID:        msgID,
					SenderID:  "assistant",
					Time:      now,
					Content:   sc.initContent,
					Status:    model.MessageStatusRunning,
				}); err != nil {
					t.Fatal(err)
				}

				start := make(chan struct{})
				var wg sync.WaitGroup
				var delErr, updErr error
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					delErr = store.DeleteChatSession(ctx, sessID)
				}()
				go func() {
					defer wg.Done()
					<-start
					updErr = store.UpdateChatMessage(ctx, model.ChatMessage{
						SessionID: sessID,
						ID:        msgID,
						SenderID:  "assistant",
						Time:      now.Add(time.Second),
						Content:   sc.nextContent,
						Status:    model.MessageStatusSucceeded,
					})
				}()
				close(start)
				wg.Wait()

				if delErr != nil {
					t.Fatalf("%s iter %d: DeleteChatSession failed: %v", sc.name, iter, delErr)
				}
				if updErr != nil && !errors.Is(updErr, errors.ErrNotFound) {
					t.Fatalf("%s iter %d: UpdateChatMessage unexpected error: %v", sc.name, iter, updErr)
				}

				var sessCount, msgCount, refCount int64
				if err := handle.Read().Model(&model.ChatSession{}).Where("id = ?", sessID).Count(&sessCount).Error; err != nil {
					t.Fatal(err)
				}
				if err := handle.Read().Model(&model.ChatMessage{}).Where("session_id = ?", sessID).Count(&msgCount).Error; err != nil {
					t.Fatal(err)
				}
				if err := handle.Read().Model(&model.ContentRef{}).Where("kind = ? AND source_id = ?", model.ContentRefKindChat, sessID).Count(&refCount).Error; err != nil {
					t.Fatal(err)
				}
				if sessCount != 0 || msgCount != 0 || refCount != 0 {
					t.Fatalf("%s iter %d: orphan rows remained after delete (sessions=%d, messages=%d, content_refs=%d)", sc.name, iter, sessCount, msgCount, refCount)
				}
			}
		}
	})
}

func TestRunContentRefsDualHandleSixStates(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, business *database.Handle) {
		ctx := t.Context()
		wfHandle := business
		if business.Backend() == database.SQLite {
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(t.TempDir(), "workflow.db")
			var err error
			wfHandle, err = database.Open(ctx, cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = wfHandle.Close() })
		}
		runStore := workflowdb.New(wfHandle)
		if err := runStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, runStore, 2, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, runStore, engine, nil)

		ch, err := store.EnsureChannel(ctx, "discord", "run-refs-ch")
		if err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")
		sessURI := uri.FormatSessionURI(string(ch.ID), "sess-1")
		cfgJSON, err := sqltype.EncodeJSON(model.RunConfig{
			Name:     "Sync Run",
			Prompt:   "Analyze @[Alice](" + aliceURI + ")",
			Sessions: []model.SessionRef{{ChannelID: ch.ID, SessionID: "sess-1"}},
		})
		if err != nil {
			t.Fatal(err)
		}

		unrecID := base.NewRunID()
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:         unrecID,
			Lane:       "lane-unrec",
			OriginKind: model.RunOriginAPI,
			Config:     cfgJSON,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := execSvc.Delete(ctx, unrecID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("delete queued run = %v, want ErrConflict", err)
		}
		refs, err := store.ContentRefsByTargets(ctx, model.ContentRefKindRun, []string{aliceURI, sessURI})
		if err != nil || len(refs) != 2 {
			t.Fatalf("queued run refs = %+v err=%v, want 2", refs, err)
		}
		if _, err := store.CancelQueuedRun(ctx, unrecID); err != nil {
			t.Fatal(err)
		}
		if err := execSvc.Delete(ctx, unrecID); err != nil {
			t.Fatalf("delete terminal unrecorded run failed: %v", err)
		}
		refs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindRun, []string{aliceURI, sessURI})
		if err != nil || len(refs) != 0 {
			t.Fatalf("after unrecorded delete refs = %+v err=%v, want 0", refs, err)
		}

		recFailID := base.NewRunID()
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         recFailID,
			Lane:       "lane-rec-fail",
			OriginKind: model.RunOriginAPI,
			Config:     cfgJSON,
		}, nil); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		if err := runStore.CreateRun(ctx, workflowmodel.Run{
			ID:         recFailID,
			OriginKind: model.RunOriginAPI,
			Title:      "Recorded Surviving",
			Status:     "running",
			Config:     cfgJSON,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := runStore.FinishRun(ctx, recFailID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleAssignment(ctx, recFailID, "succeeded", "", now, "", true); err != nil {
			t.Fatal(err)
		}

		fault := stderrors.New("injected workflow delete failure")
		cb := wfHandle.Write().Callback().Delete()
		if err := cb.Before("gorm:delete").Register("test:fail-run-delete", func(tx *gorm.DB) {
			if tx.Statement.Table == "runs" {
				tx.AddError(fault)
			}
		}); err != nil {
			t.Fatal(err)
		}
		delErr := execSvc.Delete(ctx, recFailID)
		_ = cb.Remove("test:fail-run-delete")
		if !stderrors.Is(delErr, fault) {
			t.Fatalf("expected injected delete error, got %v", delErr)
		}
		live, err := execSvc.LiveRunsByIDs(ctx, []base.RunID{recFailID})
		if err != nil || len(live) != 1 {
			t.Fatalf("surviving run must remain live after workflow DeleteRun error: %+v err=%v", live, err)
		}
		refs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindRun, []string{aliceURI})
		if err != nil || len(refs) != 1 || refs[0].SourceID != string(recFailID) {
			t.Fatalf("content_refs must stay intact when DeleteRun fails: %+v err=%v", refs, err)
		}

		crashID := base.NewRunID()
		if err := runStore.CreateRun(ctx, workflowmodel.Run{
			ID:         crashID,
			OriginKind: model.RunOriginAPI,
			Title:      "Crash After Delete",
			Status:     "running",
			Config:     cfgJSON,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := runStore.FinishRun(ctx, crashID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := store.ReconcileRunContentRefs(ctx, runStore); err != nil {
			t.Fatal(err)
		}
		if err := runStore.DeleteRun(ctx, crashID); err != nil {
			t.Fatal(err)
		}
		live, err = execSvc.LiveRunsByIDs(ctx, []base.RunID{crashID})
		if err != nil || len(live) != 0 {
			t.Fatalf("deleted workflow run must be dead in LiveRunsByIDs: %+v err=%v", live, err)
		}

		orphanRecID := base.NewRunID()
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         orphanRecID,
			Lane:       "lane-orphan-rec",
			OriginKind: model.RunOriginAPI,
			Config:     cfgJSON,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleAssignment(ctx, orphanRecID, "succeeded", "", now, "", true); err != nil {
			t.Fatal(err)
		}
		live, err = execSvc.LiveRunsByIDs(ctx, []base.RunID{orphanRecID})
		if err != nil || len(live) != 0 {
			t.Fatalf("orphan recorded=true assignment without workflow row must be dead: %+v err=%v", live, err)
		}

		badCfgID := base.NewRunID()
		badCfg, _ := sqltype.ParseJSON([]byte(`{"sessions":"not-an-array"}`))
		if err := runStore.CreateRun(ctx, workflowmodel.Run{
			ID:         badCfgID,
			OriginKind: model.RunOriginAPI,
			Title:      "Malformed Config Run",
			Status:     "running",
			Config:     badCfg,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.ReconcileRunContentRefs(ctx, runStore); err != nil {
			t.Fatalf("ReconcileRunContentRefs #1 failed: %v", err)
		}
		if err := store.ReconcileRunContentRefs(ctx, runStore); err != nil {
			t.Fatalf("ReconcileRunContentRefs #2 (idempotent) failed: %v", err)
		}
		refs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindRun, []string{aliceURI})
		if err != nil || len(refs) != 1 || refs[0].SourceID != string(recFailID) {
			t.Fatalf("after ReconcileRunContentRefs expected only surviving recFailID, got %+v err=%v", refs, err)
		}

		readFault := stderrors.New("injected workflow read failure")
		qcb := wfHandle.Read().Callback().Query()
		if err := qcb.Before("gorm:query").Register("test:fail-run-query", func(tx *gorm.DB) {
			if tx.Statement.Table == "runs" {
				tx.AddError(readFault)
			}
		}); err != nil {
			t.Fatal(err)
		}
		reconcileErr := store.ReconcileRunContentRefs(ctx, runStore)
		_ = qcb.Remove("test:fail-run-query")
		if !stderrors.Is(reconcileErr, readFault) {
			t.Fatalf("expected readFault from ReconcileRunContentRefs, got %v", reconcileErr)
		}
		refs, err = store.ContentRefsByTargets(ctx, model.ContentRefKindRun, []string{aliceURI})
		if err != nil || len(refs) != 1 || refs[0].SourceID != string(recFailID) {
			t.Fatalf("ReconcileRunContentRefs DB error must NOT delete live content_refs: %+v err=%v", refs, err)
		}
	})
}
