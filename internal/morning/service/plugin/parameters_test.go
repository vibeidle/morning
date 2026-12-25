package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"strings"
	"testing"
	"uuid"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestFunctionWorkspaceBindingAdmission(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		for _, tc := range []struct {
			name   string
			target any
		}{
			{"relative", model.WorkspaceTarget{Path: "relative.md"}},
			{"malformed", model.WorkspaceTarget{Path: "/data/../input.md"}},
			{"missing_ref", model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: base.NewWorkspaceNodeID(), AdmissionPath: "/data/missing.md"}}},
			{"invalid_ref", map[string]any{"ref": map[string]string{"nodeID": "invalid"}}},
			{"target_shape", "invalid"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := todoBundle()
				fn := b.Manifest.Tools["add"]
				fn.Parameters = map[string]string{"source": "file"}
				fn.InputSchema = jsontext.Value(`{"type":"object"}`)
				b.Manifest.Tools["add"] = fn
				install(t, f, b)
				_, err := f.service.Accept(f.ctx, "local-todo.add", raw(t, map[string]any{"source": tc.target}))
				if !agenttool.IsCorrectable(err) || errors.Describe(err).Kind != errors.InvalidArgument || !strings.Contains(errors.Describe(err).Text(), "source") || !strings.Contains(errors.Describe(err).Text(), "document") {
					t.Fatalf("binding admission: %v", err)
				}
			})
		}
	})
}

func TestFunctionWorkspaceStorageFaultIsFatal(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		installDirectoryFunction(t, f)
		if err := h.Read().Callback().Query().Before("gorm:query").Register("test:binding-storage", func(tx *gorm.DB) {
			if tx.Statement.Table == "workspace_nodes" {
				_ = tx.AddError(stderrors.New("injected storage fault"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Read().Callback().Query().Remove("test:binding-storage"); err != nil {
				t.Error(err)
			}
		})
		input := jsontext.Value(`{"outputDir":{"path":"/data"}}`)
		_, err := f.catalog.Call(f.ctx, "local-todo.add", "", input)
		if err == nil || errors.Describe(err).Kind != errors.Internal || agenttool.IsCorrectable(err) {
			t.Fatalf("storage fault became caller error: %v", err)
		}
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default input => morning.call("local-todo.add",input)`, Input: input})
		if err == nil || errors.Describe(err).Kind != errors.Internal || agenttool.IsCorrectable(err) || !result.WriteAttempted {
			t.Fatalf("storage failure lost fatal write uncertainty: %+v %v", result, err)
		}
	})
}

func TestFailedFunctionRecoversOnlyOriginalReceipt(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		bundle.Manifest.Name = "notes"
		function := bundle.Manifest.Tools["add"]
		function.Script = "save.js"
		function.InputSchema = jsontext.Value(`{"type":"object"}`)
		function.OutputSchema = jsontext.Value(`true`)
		function.ReadOnly = false
		bundle.Manifest.Tools = map[string]model.PluginTool{"ordinary": function}
		function.RecoverWriteReceipt = true
		bundle.Manifest.Tools["recover"] = function
		bundle.Files["save.js"] = []byte(`export default input=>{if(input.write)morning.call('doc.write',{requestID:morning.context.requestID,path:'/data/'+morning.context.function+'.md',content:'persisted before failure'});throw Error('stopped after selection')}`)
		install(t, fixture, bundle)
		for _, sample := range []struct {
			name         string
			write, proof bool
		}{{"recover", false, false}, {"ordinary", true, false}, {"recover", true, true}} {
			name := "notes." + sample.name
			out, err := fixture.catalog.Call(fixture.ctx, name, "", raw(t, map[string]bool{"write": sample.write}))
			if err == nil {
				t.Fatalf("%s became success: %s", name, out)
			}
			if !sample.proof {
				if out != "" && out != "null" {
					t.Fatal("claimed a receipt", name, out)
				}
				continue
			}
			var recovered model.WorkspaceWriteResult
			if err := json.Unmarshal([]byte(out), &recovered); err != nil || recovered.Status != "committed" || len(recovered.Items) != 1 || recovered.Items[0].NodeID == "" {
				t.Fatal(out, err)
			}
			original, err := fixture.workspace.Receipt(fixtureAdmin(t), recovered.RequestID)
			if err != nil || original.Items[0].NodeID != recovered.Items[0].NodeID {
				t.Fatal(original, err)
			}
		}
	})
}

func TestFunctionWorkspaceErrorAfterWriteKeepsReceipt(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		installDirectoryFunction(t, f)
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default () => { morning.call("doc.write",{path:"/data/kept.md",content:"committed before invalid arguments",requestID:morning.requestID()}); return morning.call("local-todo.add",{outputDir:{path:"reports/x"}}); }`})
		if err == nil || agenttool.IsCorrectable(err) || !result.WriteAttempted {
			t.Fatalf("actual write became correctable: %+v %v", result, err)
		}
		output, readErr := f.catalog.Call(f.ctx, "doc.read", "", jsontext.Value(`{"path":"/data/kept.md"}`))
		if readErr != nil || !strings.Contains(output, "committed before invalid arguments") {
			t.Fatalf("write observer: %s %v", output, readErr)
		}
		var records []scriptmodel.Record
		if err := h.Read().Where("root_id = ?", result.ReceiptID).Find(&records).Error; err != nil {
			t.Fatal(err)
		}
		sawWrite, sawReject, sawRoot := false, false, false
		for _, row := range records {
			switch row.Name {
			case "doc.write":
				sawWrite = row.Status == "succeeded" && row.WriteAttempted
			case "local-todo.add":
				sawReject = row.Status == "failed" && !row.WriteAttempted
			case "execute":
				sawRoot = row.Status == "failed" && row.WriteAttempted
			}
		}
		if !sawWrite || !sawReject || !sawRoot {
			t.Fatalf("write/rejection/root receipts: %+v", records)
		}
	})
}

func TestWorkspaceToolWriteThenMissingKeepsReceipt(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default () => { morning.call('doc.write',{path:"/data/kept.md",content:"committed",requestID:morning.requestID()}); return morning.call('doc.read',{path:"/topic/nope"}); }`})
		if errors.Describe(err).Kind != errors.NotFound || agenttool.IsCorrectable(err) || !result.WriteAttempted || len(result.Limitations) != 1 || !strings.Contains(result.Limitations[0], "inspect the original receiptID") {
			t.Fatalf("write then missing: %+v %v", result, err)
		}
		out, err := f.catalog.Call(f.ctx, "doc.read", "", jsontext.Value(`{"path":"/data/kept.md"}`))
		if err != nil || !strings.Contains(out, "committed") {
			t.Fatalf("committed document: %s %v", out, err)
		}
		var records []scriptmodel.Record
		if err := handle.Read().Where("root_id = ?", result.ReceiptID).Find(&records).Error; err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{"execute": true, "doc.write": true, "doc.read": false}
		for _, row := range records {
			write, ok := want[row.Name]
			if !ok || row.WriteAttempted != write {
				t.Fatalf("incorrect write accounting: %+v", row)
			}
			delete(want, row.Name)
		}
		if len(want) != 0 {
			t.Fatalf("missing audit rows: %v", want)
		}
	})
}

func TestWorkspaceToolPreExecutionConflict(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		id := uuid.NewV7().String()
		args := fmt.Sprintf(`{"requestID":%q,"path":"/data/kept.md","content":"first"}`, id)
		if _, err := f.catalog.Call(f.ctx, "doc.write", "", jsontext.Value(args)); err != nil {
			t.Fatal(err)
		}
		updated := strings.Replace(args, "first", "second", 1)
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default input => morning.call('doc.write',input)`, Input: jsontext.Value(updated)})
		out, readErr := f.catalog.Call(f.ctx, "doc.read", "", jsontext.Value(`{"path":"/data/kept.md"}`))
		if readErr != nil || !strings.Contains(out, `"content":"first"`) {
			t.Fatalf("first write not retained: %s %v", out, readErr)
		}
		if err == nil || errors.Describe(err).Kind != errors.Conflict || !strings.Contains(err.Error(), "Request ID already identifies different parameters") || !agenttool.IsCorrectable(err) || result.WriteAttempted {
			t.Fatalf("pre-execution conflict: %v correctable=%t writeAttempted=%t", err, agenttool.IsCorrectable(err), result.WriteAttempted)
		}
		var child scriptmodel.Record
		if err := handle.Read().Where("root_id = ? AND name = ?", result.ReceiptID, "doc.write").First(&child).Error; err != nil {
			t.Fatal(err)
		}
		var output model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(child.Output), &output); err != nil || child.WriteAttempted || output.RequestID != id || output.Status != "in_progress" || len(output.Items) != 1 || output.Items[0].Status != "not_executed" {
			t.Fatalf("conflict output: %+v %v", child, err)
		}
	})
}

func TestWorkspaceToolUnknownWriteOutcome(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		creates := handle.Write().Callback().Create()
		if err := creates.Before("gorm:create").Register("test:receipt-failure", func(tx *gorm.DB) {
			if tx.Statement.Table == (model.WorkspaceReceipt{}).TableName() {
				tx.AddError(stderrors.New("synthetic receipt failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := creates.Remove("test:receipt-failure"); err != nil {
				t.Error(err)
			}
		})
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default () => morning.call('doc.write',{requestID:morning.requestID(),path:"/data/uncertain.md",content:"uncertain"})`})
		if err == nil || errors.Describe(err).Kind != errors.Internal || agenttool.IsCorrectable(err) || !result.WriteAttempted {
			t.Fatalf("unknown write outcome: %+v %v", result, err)
		}
		var child scriptmodel.Record
		if err := handle.Read().Where("root_id = ? AND name = ?", result.ReceiptID, "doc.write").First(&child).Error; err != nil {
			t.Fatal(err)
		}
		if !child.WriteAttempted || !strings.Contains(child.Output, `"status":"outcome_unknown"`) {
			t.Fatalf("uncertain receipt: %+v", child)
		}
	})
}

func installDirectoryFunction(t *testing.T, f fixture) {
	t.Helper()
	bundle := todoBundle()
	function := bundle.Manifest.Tools["add"]
	function.Parameters = map[string]string{"outputDir": "outputDir"}
	function.InputSchema = jsontext.Value(`{"type":"object"}`)
	bundle.Manifest.Tools["add"] = function
	install(t, f, bundle)
}
