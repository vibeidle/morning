package plugin

import (
	"fmt"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestPluginLogRingBufferBoundedAndIncremental(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		for i := 1; i <= maxPluginLogEntriesPerPackage+25; i++ {
			f.service.RecordLog("demo-plugin", model.PluginLogEntry{
				Source:  "function",
				Level:   "error",
				Frame:   "run",
				Message: fmt.Sprintf("src/run.ts:%d:3: boom #%d", i, i),
			})
		}

		all, err := f.service.ListLogs(f.ctx, "demo-plugin", 0, maxPluginLogEntriesPerPackage)
		if err != nil {
			t.Fatalf("ListLogs failed: %v", err)
		}
		if len(all) != maxPluginLogEntriesPerPackage {
			t.Fatalf("expected bounded %d entries, got %d", maxPluginLogEntriesPerPackage, len(all))
		}
		if all[0].Seq != 26 || all[len(all)-1].Seq != int64(maxPluginLogEntriesPerPackage+25) {
			t.Fatalf("unexpected ring seq window: first=%d last=%d", all[0].Seq, all[len(all)-1].Seq)
		}
		if all[0].Location != "src/run.ts:26:3" {
			t.Fatalf("expected extracted file:line:col location, got %q", all[0].Location)
		}

		since := all[len(all)-3].Seq
		tail, err := f.service.ListLogs(f.ctx, "demo-plugin", since, 50)
		if err != nil {
			t.Fatalf("ListLogs since failed: %v", err)
		}
		if len(tail) != 2 || tail[0].Seq != since+1 || tail[1].Seq != since+2 {
			t.Fatalf("unexpected incremental tail: %+v", tail)
		}

		f.service.RecordViewLog("demo-plugin", "main", "error", "src/app.tsx:9:2", "ReferenceError: x is not defined")
		afterView, err := f.service.ListLogs(f.ctx, "demo-plugin", tail[1].Seq, 10)
		if err != nil {
			t.Fatalf("ListLogs after view log failed: %v", err)
		}
		if len(afterView) != 1 || afterView[0].Source != "view" || afterView[0].Frame != "main" || afterView[0].Location != "src/app.tsx:9:2" {
			t.Fatalf("unexpected view log entry: %+v", afterView)
		}
	})
}
