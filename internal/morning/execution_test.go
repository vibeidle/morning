package morning

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestExecutionHTTP covers the application lifecycle, real model/tool HTTP protocols, and execution queries, cancellation, and cleanup.
func TestExecutionHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(); err != nil {
				t.Error(err)
			}
		}()
		server := httptest.NewServer(app.http.Handler())
		defer func() { server.Close() }()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar}
		var bearer string
		call := func(method, path, body string, want int) jsontext.Value {
			t.Helper()
			req, err := http.NewRequestWithContext(testutil.Context(t), method, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", server.URL)
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != want {
				t.Fatalf("%s %s: status=%d body=%s err=%v", method, path, resp.StatusCode, raw, err)
			}
			var envelope struct {
				Code *string        `json:"code"`
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || (want < 400) != (*envelope.Code == "ok") {
				t.Fatalf("invalid response %s: %v", raw, err)
			}
			return envelope.Data
		}
		decode := func(raw jsontext.Value, target any) {
			t.Helper()
			if err := json.Unmarshal(raw, target); err != nil {
				t.Fatal(err)
			}
		}
		call("GET", "/api/v1/runs", "", 401)
		call("POST", "/api/v1/login", `{"key":"test-admin-key"}`, 200)
		var fixtureKey morninghttp.APIKeyResp
		decode(call("POST", "/api/v1/apikeys", `{"name":"execution-reader"}`, 201), &fixtureKey)
		apiCall(t, server.URL, fixtureKey.Key, "GET", "/api/v1/runs", "", 403)

		var modelCalls atomic.Int32
		toolServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var args struct {
				Number int `json:"number"`
			}
			if err := json.UnmarshalRead(r.Body, &args); err != nil || args.Number != 7 {
				t.Error("incorrect tool arguments", err)
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, "code-731")
		}))
		defer toolServer.Close()
		modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := modelCalls.Add(1)
			var body struct {
				Input      []jsontext.Value `json:"input"`
				ToolChoice string           `json:"tool_choice"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				fmt.Fprint(w, `{"id":"first","model":"actual-model","status":"completed","output":[{"type":"reasoning","encrypted_content":"opaque-signature"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{\"number\":7}"}],"usage":{"input_tokens":11,"output_tokens":5}}`)
			} else {
				if body.ToolChoice != "none" {
					t.Error("final model round still allows tools")
				}
				if len(body.Input) != 4 || !bytes.Contains(body.Input[1], []byte("opaque-signature")) || !bytes.Contains(body.Input[3], []byte("code-731")) {
					t.Error("lost tool roundtrip context")
				}
				fmt.Fprint(w, `{"id":"second","model":"actual-model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"code-731"}]}],"usage":{"input_tokens":31,"output_tokens":3}}`)
			}
		}))
		defer modelServer.Close()
		resolved, err := tool.ResolveHTTP("lookup", "Lookup", "Get code", tool.HTTPToolConfig{URL: toolServer.URL, Method: "POST", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object","properties":{"number":{"type":"integer"}},"required":["number"],"additionalProperties":false}`)})
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := sqltype.ParseJSON([]byte(`{"goal":"look up 7","toolIDs":["lookup"]}`))
		if err != nil {
			t.Fatal(err)
		}
		run, err := app.runs.Start(t.Context(), executionmodel.Run{AutomationID: "test-task", OriginKind: model.RunOriginAPI, Config: snapshot, DeadlineAt: time.Now().Add(time.Minute)}, func(ctx context.Context, run executionmodel.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			input := workflowdb.NewContent(run.ID, "text", "lookup 7")
			if err := app.runStore.SetStage(ctx, run.ID, "analysis", 0, 1); err != nil {
				return workflow.Outcome{}, err
			}
			result, runErr := flow.Call(ctx, workflow.StepSpec{Name: "agent", Input: &input}, func(ctx context.Context, step *workflow.Step) (agent.Result, error) {
				result, err := app.agents.Run(ctx, agent.Call{RunID: run.ID, StepRunID: step.ID, Model: llm.New(modelServer.Client(), nil), Tools: &tool.HTTP{Client: toolServer.Client()}, Request: agent.Request{MaxSteps: 2, TimeoutSeconds: 20, Tools: []tool.ResolvedTool{resolved}, Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", ProviderID: "test", ModelID: "logical", ForwardID: "actual-model", BaseURL: modelServer.URL, Info: llm.ModelInfo{Kind: "llm", ContextWindow: 1000, ToolCalling: true}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "lookup 7")}}}})
				output := workflowdb.NewContent(run.ID, "text", result.Response.Text)
				return result, step.Result(err, &output)
			})
			if runErr != nil {
				return workflow.Outcome{}, runErr
			}
			if err := app.runStore.SetStage(ctx, run.ID, "analysis", 1, 1); err != nil {
				return workflow.Outcome{}, err
			}
			report, err := json.Marshal(struct {
				Text string `json:"text"`
			}{result.Response.Text})
			return workflow.Outcome{Status: "succeeded", Result: report}, err
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		root := "/api/v1/runs/" + string(run.ID)
		wait := func(id base.RunID, want string) morninghttp.RunDetailResp {
			t.Helper()
			ctx := testutil.Context(t)
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				var detail morninghttp.RunDetailResp
				raw := call("GET", "/api/v1/runs/"+string(id), "", 200)
				decode(raw, &detail)
				if detail.Status != "running" {
					if detail.Status != want {
						t.Fatalf("unexpected terminal state %+v", detail)
					}
					return detail
				}
				select {
				case <-ctx.Done():
					t.Fatalf("run %s did not finish: %v", id, ctx.Err())
				case <-tick.C:
				}
			}
		}
		detail := wait(run.ID, "succeeded")
		if detail.CompletedSteps != 1 || detail.TotalSteps != 1 || len(detail.Result) == 0 || !bytes.Contains(detail.Config, []byte("look up 7")) {
			t.Fatal("incomplete execution", detail)
		}
		_, offset := detail.StartedAt.Zone()
		_, localOffset := detail.StartedAt.Local().Zone()
		if offset != localOffset {
			t.Fatal("timestamp not in service TZ")
		}
		raw := call("GET", "/api/v1/runs?automationID=test-task&originKind=api&limit=1", "", 200)
		var runs morninghttp.RunsResp
		decode(raw, &runs)
		if len(runs.Items) != 1 || runs.Items[0].ID != string(run.ID) || bytes.Contains(raw, []byte(`"config"`)) {
			t.Fatal("run list identity or projection", string(raw))
		}
		if runs.Pagination.HasMoreBefore || runs.Pagination.HasMoreAfter || runs.Pagination.BeforeCursor != nil || runs.Pagination.AfterCursor != nil {
			t.Fatal("single run page has a continuation", runs.Pagination)
		}
		if detail.StepsPagination.HasMoreBefore || detail.StepsPagination.HasMoreAfter || detail.StepsPagination.BeforeCursor != nil || detail.StepsPagination.AfterCursor != nil {
			t.Fatal("complete embedded steps have a continuation", detail.StepsPagination)
		}
		var steps morninghttp.StepRunsResp
		decode(call("GET", root+"/steps?limit=1", "", 200), &steps)
		if len(steps.Items) != 1 || steps.Items[0].Status != "succeeded" {
			t.Fatal("missing step", steps)
		}
		if len(steps.Items[0].AgentSessions) != 1 {
			t.Fatal("missing agent association", steps)
		}
		ref := steps.Items[0].AgentSessions[0]
		sessionRoot := "/api/v1/agentsessions/" + ref.SessionID
		get := func(path string) []byte { return call("GET", path, "", 200) }
		calls := readAgentEntries(t, get, steps.Items[0].AgentSessions, "assistant")
		if len(calls) != 2 || calls[0].ProviderID != "test" || calls[1].ReportedModel != "actual-model" {
			t.Fatal("model identity lost", calls)
		}
		for i, expected := range []int64{11, 31} {
			if calls[i].Usage == nil || calls[i].Usage.Input != expected || !bytes.Contains(calls[i].Metadata, []byte("input_tokens")) {
				t.Fatal("per-model usage lost", calls)
			}
		}
		var page morninghttp.AgentEntriesResp
		decode(get(sessionRoot+"/entries?before=END&limit=500"), &page)
		want := page.Items[len(page.Items)-2].ID
		decode(get(sessionRoot+"/entries?limit=1"), &page)
		cursor := page.Pagination.BeforeCursor
		decode(get(fmt.Sprintf("%s/entries?before=%s&limit=1", sessionRoot, *cursor)), &page)
		if len(page.Items) != 1 || page.Items[0].ID != want || page.Pagination.AfterCursor == nil {
			t.Fatal("entry cursor", page)
		}

		tools := readAgentEntries(t, get, steps.Items[0].AgentSessions, "tool")
		if len(tools) != 1 || tools[0].AssistantEntryID != calls[0].ID || tools[0].ProviderCallID != "call-1" || !strings.Contains(agentText(tools[0].Content), "code-731") {
			t.Fatal("tool association or result", tools)
		}
		var last morninghttp.AgentEntryResp
		decode(get("/api/v1/agententries/"+calls[1].ID), &last)
		request, _ := json.Marshal(last.Request)
		if !bytes.Contains(request, []byte("opaque-signature")) || !bytes.Contains(request, []byte("code-731")) {
			t.Fatal("actual input lost", last)
		}
		report := bytes.Clone(detail.Result)
		if !bytes.Contains(report, []byte("code-731")) {
			t.Fatal("report missing")
		}
		for _, path := range []string{"/api/v1/runs?limit=501", root + "/steps?after=bad", sessionRoot + "/entries?after=-1"} {
			call("GET", path, "", 400)
		}
		for _, path := range []string{root + "/contents/old", root + "/model-calls", root + "/tool-calls"} {
			call("GET", path, "", 404)
		}

		call("POST", root+"/cancel", "", 409)

		blocked := func(ctx context.Context, run executionmodel.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			<-ctx.Done()
			return workflow.Outcome{}, ctx.Err()
		}
		stepReady := make(chan struct{})
		another, err := app.runs.Start(t.Context(), executionmodel.Run{Config: snapshot, DeadlineAt: time.Now().Add(time.Minute)}, func(ctx context.Context, run executionmodel.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			input := workflowdb.NewContent(run.ID, "text", "another run input")
			err := flow.Do(ctx, workflow.StepSpec{Name: "keep", Input: &input}, func(ctx context.Context, step *workflow.Step) error {
				output := workflowdb.NewContent(run.ID, "text", "another run output")
				return step.Result(nil, &output)
			})
			close(stepReady)
			if err != nil {
				return workflow.Outcome{}, err
			}
			return blocked(ctx, run, flow)
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		anotherRoot := "/api/v1/runs/" + string(another.ID)
		<-stepReady
		call("GET", "/api/v1/stepruns/"+string(base.NewStepRunID()), "", 404)
		call("GET", "/api/v1/agententries/"+string(base.NewAgentEntryID()), "", 404)
		call("DELETE", anotherRoot, "", 409)
		call("POST", anotherRoot+"/cancel", "", 200)
		anotherDetail := wait(another.ID, "canceled")
		if len(anotherDetail.Steps) != 1 || anotherDetail.Steps[0].Name != "keep" || anotherDetail.Steps[0].Status != "succeeded" {
			t.Fatal("another run missing completed step", anotherDetail)
		}
		anotherStepPath := "/api/v1/stepruns/" + anotherDetail.Steps[0].ID
		anotherStepBefore := get(anotherStepPath)
		var anotherStep morninghttp.StepRunResp
		decode(anotherStepBefore, &anotherStep)
		if string(anotherStep.Input) != `"another run input"` || string(anotherStep.Output) != `"another run output"` {
			t.Fatal("another run missing step content", anotherStep)
		}

		bearer = fixtureKey.Key
		for _, path := range []string{root, sessionRoot, sessionRoot + "/entries"} {
			call("GET", path, "", 403)
		}
		call("POST", root+"/cancel", "", 403)
		bearer = ""
		decode(call("GET", root, "", 200), &detail)
		if !bytes.Equal(detail.Result, report) || detail.Status != "succeeded" || !bytes.Contains(detail.Config, []byte("look up 7")) {
			t.Fatal("denied cancellation changed result/config")
		}
		call("GET", "/api/v1/agententries/"+tools[0].ID, "", 200)
		handle := app.database
		if connection.Backend == database.SQLite {
			handle = app.workflowDatabase
			if app.database.Read().Migrator().HasTable(&executionmodel.Run{}) || !handle.Read().Migrator().HasTable(&executionmodel.Run{}) {
				t.Fatal("execution tables in wrong SQLite database")
			}
		}
		// A large embedded step page must continue at the same boundary as /steps.
		var added []executionmodel.StepRun
		for range 200 {
			added = append(added, executionmodel.StepRun{ID: base.NewStepRunID(), RunID: run.ID, Name: "Pagination", Status: "succeeded", Needs: []string{}})
		}
		if err := handle.Write().Create(&added).Error; err != nil {
			t.Fatal(err)
		}
		decode(get(root), &detail)
		if len(detail.Steps) != 200 || detail.StepsPagination.BeforeCursor != nil || detail.StepsPagination.HasMoreBefore || !detail.StepsPagination.HasMoreAfter || detail.StepsPagination.AfterCursor == nil {
			t.Fatal("embedded step pagination", detail.StepsPagination)
		}
		decode(get(root+"/steps?after="+*detail.StepsPagination.AfterCursor), &steps)
		if len(steps.Items) != 1 || steps.Items[0].ID != string(added[len(added)-1].ID) || steps.Pagination.AfterCursor != nil || steps.Pagination.HasMoreAfter || !steps.Pagination.HasMoreBefore || steps.Pagination.BeforeCursor == nil {
			t.Fatal("embedded step continuation", steps)
		}
		call("DELETE", root, "", 200)
		call("GET", root, "", 404)
		if after := wait(another.ID, "canceled"); !reflect.DeepEqual(anotherDetail.Steps, after.Steps) {
			t.Fatalf("run deletion changed another run's steps: before=%+v after=%+v", anotherDetail.Steps, after.Steps)
		}
		if after := get(anotherStepPath); !bytes.Equal(anotherStepBefore, after) {
			t.Fatalf("run deletion changed another step: before=%s after=%s", anotherStepBefore, after)
		}
		call("GET", "/api/v1/agententries/"+tools[0].ID, "", 200)
		for _, row := range []any{&executionmodel.StepRun{}} {
			var count int64
			if err := handle.Read().Model(row).Where("run_id = ?", run.ID).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("cleanup left %T: %d %v", row, count, err)
			}
		}

		var count int64
		if err := handle.Read().Model(&trace.Content{}).Where("run_id = ?", run.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("run delete retained content", count, err)
		}

		closing, err := app.runs.Start(t.Context(), executionmodel.Run{Config: snapshot, DeadlineAt: time.Now().Add(time.Minute)}, blocked, nil)
		if err != nil {
			t.Fatal(err)
		}
		orphan := executionmodel.Run{ID: base.NewRunID(), Config: snapshot, Status: "running", StartedAt: time.Now(), DeadlineAt: time.Now().Add(time.Minute)}
		if err := app.runStore.CreateRun(t.Context(), orphan); err != nil {
			t.Fatal(err)
		}
		orphanInput := workflowdb.NewContent(orphan.ID, "text", "reply input before interruption")
		orphanStep := executionmodel.StepRun{ID: base.NewStepRunID(), RunID: orphan.ID, Name: "reply", Status: "running"}
		if err := app.runStore.CreateStep(t.Context(), orphanStep, &orphanInput); err != nil {
			t.Fatal(err)
		}
		server.Close()
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		app, err = New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		server = httptest.NewServer(app.http.Handler())
		wait(closing.ID, "canceled")
		interrupted := wait(orphan.ID, "failed")
		var interruptedStep morninghttp.StepRunResp
		decode(get("/api/v1/stepruns/"+string(orphanStep.ID)), &interruptedStep)
		if interruptedStep.Status != "failed" || !strings.Contains(interruptedStep.Error, "interrupted") || !bytes.Contains(interruptedStep.Input, []byte("reply input before interruption")) {
			t.Fatalf("interrupted step lost error/input: %+v", interruptedStep)
		}
		if !strings.Contains(interrupted.Error, "interrupted") {
			t.Fatal("startup restored work instead of marking interrupted", interrupted)
		}
	})
}
