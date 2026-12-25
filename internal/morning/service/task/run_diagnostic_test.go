package task

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRunOwnedInternalDiagnostic(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		service, packages, ctx := installedFixture(t, handle, store, windowSource{}, pauseEntry(func(context.Context) (string, error) {
			panic(fmt.Errorf("private-credential: %w", io.ErrUnexpectedEOF))
		}))
		var log bytes.Buffer
		logger := zerolog.New(&log)
		engine, err := workflow.New(logger.WithContext(t.Context()), service.records, 4, 2, func(err error) { t.Error(err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)
		service.engine = engine
		bundle := installedBundle(`export default () => morning.call('text.pause_read',{content:"private-message"})`, "none")
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		job, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Ordinary failure"), Action: &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		completed, err := service.records.Run(ctx, run.ID)
		if err != nil || completed.Status != "failed" || completed.Error != errors.ErrInternal.Error() {
			t.Fatalf("Run status=%s error=%q lookup=%v", completed.Status, completed.Error, err)
		}
		var count int
		for line := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
			if !strings.Contains(line, "Run-owned script failed") {
				continue
			}
			var event struct{ RunID, ReceiptID, RequestID, Operation, Cause string }
			if err := json.Unmarshal([]byte(line), &event, json.MatchCaseInsensitiveNames(true)); err != nil {
				t.Fatal(err)
			}
			if event.RunID != string(run.ID) || event.ReceiptID == "" || event.RequestID == "" || event.Operation == "" || event.Cause != io.ErrUnexpectedEOF.Error() {
				t.Fatalf("wrong diagnostic: %s", line)
			}
			count++
		}
		if count != 1 || strings.Contains(log.String(), "private-") {
			t.Fatalf("Run diagnostics=%d, private content=%t", count, strings.Contains(log.String(), "private-"))
		}
	})
}
