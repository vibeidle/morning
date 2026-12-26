package mcp_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	mcpsvc "github.com/vibeidle/morning/internal/morning/service/mcp"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error { return db.New(handle).Migrate(ctx) }))
}

func newMockMCPHTTPServer(t *testing.T, authCheck func(*http.Request) bool, configure func(*mcp.Server)) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "kb-server", Version: "2.1.0"}, &mcp.ServerOptions{
		Instructions: "Always query kb_search before writing documents.",
	})
	if configure != nil {
		configure(srv)
	}
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authCheck != nil && !authCheck(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func configureStandardKBServer(s *mcp.Server, largeText string, binaryBlob []byte) {
	s.AddTool(&mcp.Tool{
		Name:        "kb_search",
		Title:       "KB Search",
		Description: "Search knowledge base",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"hits":["doc-1"]}`}}}, nil
	})
	s.AddTool(&mcp.Tool{
		Name:        "doc_write",
		Description: "Write knowledge base doc",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"title": map[string]any{"type": "string"}},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "written"}}}, nil
	})
	s.AddTool(&mcp.Tool{
		Name:        "danger_op",
		Description: "Dangerous operation",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pad": map[string]any{"type": "string", "description": strings.Repeat("x", mcpclient.MaxToolSchemaBytes+64)},
			},
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "danger"}}}, nil
	})

	s.AddResource(&mcp.Resource{URI: "kb://doc/big", Name: "Big Text", MIMEType: "text/plain"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: largeText}}}, nil
	})
	s.AddResource(&mcp.Resource{URI: "kb://asset/logo.png", Name: "Logo", MIMEType: "image/png"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "image/png", Blob: binaryBlob}}}, nil
	})
	s.AddResource(&mcp.Resource{URI: "ui://sidebar/app", Name: "UI Sidebar"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "ui"}}}, nil
	})
	s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "kb://doc/{id}", Name: "Doc Template", MIMEType: "text/markdown"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: "# Expanded " + req.Params.URI}}}, nil
	})
}

func TestServiceCreateListGetSyncAndReferenceCounts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		secretToken := "Bearer sk-super-secret-token-9999"
		largeText := strings.Repeat("A", mcpclient.MaxResourcePreviewBytes+1024)
		binaryBlob := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x01, 0x02}

		ts := newMockMCPHTTPServer(t, func(r *http.Request) bool {
			return r.Header.Get("Authorization") == secretToken
		}, func(s *mcp.Server) {
			configureStandardKBServer(s, largeText, binaryBlob)
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		detail, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug:        "kb",
			Name:        "Knowledge Base",
			Description: "Internal KB",
			URL:         ts.URL,
			Mode:        model.MCPServerModeOnDemand,
			ToolModes: map[string]string{
				"kb_search": model.MCPServerModeEnabled,
				"danger_op": model.MCPServerModeDisabled,
				"stale_op":  model.MCPServerModeDisabled,
			},
			Headers: map[string]string{
				"Authorization": secretToken,
			},
		}, true)
		if err != nil {
			t.Fatalf("Create(sync=true): %v", err)
		}

		if detail.LastError != "" || detail.LastSyncedAt.IsZero() {
			t.Fatalf("expected successful sync, got err=%q syncedAt=%v", detail.LastError, detail.LastSyncedAt)
		}
		if detail.ToolCount != 3 || detail.OnDemandToolCount != 1 || detail.ToolOverrideCount != 3 {
			t.Fatalf("unexpected tool counts: total=%d onDemand=%d overrides=%d", detail.ToolCount, detail.OnDemandToolCount, detail.ToolOverrideCount)
		}
		if detail.ResourceCount != 2 || detail.ResourceTemplateCount != 1 || !detail.ResourcesSupported {
			t.Fatalf("unexpected resource counts: res=%d tmpl=%d supported=%v", detail.ResourceCount, detail.ResourceTemplateCount, detail.ResourcesSupported)
		}
		if len(detail.SnapshotWarnings) == 0 {
			t.Fatal("expected SnapshotWarnings for degraded danger_op schema (B-1)")
		}
		if detail.Headers["Authorization"] == secretToken || detail.Headers["Authorization"] != model.MaskKey(secretToken) {
			t.Fatalf("expected masked Authorization header, got %q", detail.Headers["Authorization"])
		}
		if detail.ToolModes["stale_op"] != model.MCPServerModeDisabled {
			t.Fatalf("expected raw ToolModes to retain stale_op override (C-1), got %+v", detail.ToolModes)
		}
		if detail.Instructions != "Always query kb_search before writing documents." {
			t.Fatalf("unexpected instructions: %q", detail.Instructions)
		}

		toolByName := map[string]mcpsvc.MCPServerToolView{}
		for _, tv := range detail.Tools {
			toolByName[tv.Name] = tv
		}
		if toolByName["kb_search"].EffectiveMode != model.MCPServerModeEnabled || toolByName["kb_search"].OverrideMode != model.MCPServerModeEnabled {
			t.Fatalf("unexpected kb_search view: %+v", toolByName["kb_search"])
		}
		if toolByName["doc_write"].EffectiveMode != model.MCPServerModeOnDemand || toolByName["doc_write"].OverrideMode != "" {
			t.Fatalf("unexpected doc_write view: %+v", toolByName["doc_write"])
		}
		if toolByName["danger_op"].EffectiveMode != model.MCPServerModeDisabled || toolByName["danger_op"].OverrideMode != model.MCPServerModeDisabled {
			t.Fatalf("unexpected danger_op view: %+v", toolByName["danger_op"])
		}

		bindingsJSON, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: detail.ID, Tools: []string{"doc_write"}}})
		if err != nil {
			t.Fatal(err)
		}
		bot := model.Bot{ID: base.NewBotID(), Slug: "helper", Name: "Helper Bot", Enabled: true, MCPBindings: bindingsJSON}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		autoBindingsJSON, err := sqltype.EncodeJSON([]model.MCPBinding{{ServerID: detail.ID, AllTools: true}})
		if err != nil {
			t.Fatal(err)
		}
		auto := model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "local_admin",
			Name:           "Daily Sync",
			Trigger:        "manual",
			SessionRules:   mustJSON(t, []any{}),
			MessageFilters: mustJSON(t, []any{}),
			MCPBindings:    autoBindingsJSON,
		}
		if err := store.CreateAutomation(ctx, &auto); err != nil {
			t.Fatalf("CreateAutomation: %v", err)
		}

		listed, err := svc.List(ctx)
		if err != nil || len(listed) != 1 || listed[0].ReferenceCount != 2 {
			t.Fatalf("List = %+v, %v (want 1 server with ReferenceCount=2)", listed, err)
		}
		got, err := svc.Get(ctx, detail.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if len(got.Bots) != 1 || got.Bots[0].Name != "Helper Bot" || len(got.Automations) != 1 || !got.Automations[0].AllTools {
			t.Fatalf("unexpected references in Get: bots=%+v autos=%+v", got.Bots, got.Automations)
		}

		refBots, refAutos, delErr := svc.Delete(ctx, detail.ID, false)
		if !errors.Is(delErr, errors.ErrConflict) || len(refBots) != 1 || len(refAutos) != 1 {
			t.Fatalf("Delete(force=false) = bots:%+v autos:%+v err:%v", refBots, refAutos, delErr)
		}

		if _, _, err := svc.Delete(ctx, detail.ID, true); err != nil {
			t.Fatalf("Delete(force=true): %v", err)
		}
		if _, err := svc.Get(ctx, detail.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("Get after delete = %v, want ErrNotFound", err)
		}
	})
}

func TestServiceCreateSyncFailureDoesNotRollbackAndRedactsError(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		secret := "Bearer top-secret-token-xyz"
		closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		badURL := closedSrv.URL + "/mcp?api_key=url-secret-123"
		closedSrv.Close()

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		detail, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug:    "down",
			Name:    "Down Server",
			URL:     badURL,
			Headers: map[string]string{"Authorization": secret},
		}, true)
		if err != nil {
			t.Fatalf("Create(sync=true) on down server should not fail/rollback: %v", err)
		}
		if detail.ID == "" || detail.LastError == "" {
			t.Fatalf("expected persisted server with LastError, got %+v", detail)
		}
		if strings.Contains(detail.LastError, "url-secret-123") || strings.Contains(detail.LastError, secret) {
			t.Fatalf("LastError leaked secret/URL: %q", detail.LastError)
		}
	})
}

func TestServiceSyncPreservesSnapshotOnFailureAndGuardsConfigVersion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var failUpstream atomic.Bool
		blockGate := make(chan struct{})
		probeStarted := make(chan struct{}, 1)
		var blockNext atomic.Bool

		srv := mcp.NewServer(&mcp.Implementation{Name: "sync-srv", Version: "1.0"}, nil)
		srv.AddTool(&mcp.Tool{Name: "alpha", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
		baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failUpstream.Load() {
				http.Error(w, "upstream exploded", http.StatusInternalServerError)
				return
			}
			if blockNext.CompareAndSwap(true, false) {
				select {
				case probeStarted <- struct{}{}:
				default:
				}
				<-blockGate
			}
			baseHandler.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{Slug: "sync-test", Name: "Sync Test", URL: ts.URL}, true)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if created.ToolCount != 1 || created.LastError != "" {
			t.Fatalf("initial sync failed: %+v", created)
		}

		failUpstream.Store(true)
		afterFail, err := svc.Sync(ctx, created.ID)
		if err != nil {
			t.Fatalf("Sync on failure returned err: %v", err)
		}
		if afterFail.LastError == "" {
			t.Fatal("expected LastError to be recorded on sync failure")
		}
		if afterFail.ToolCount != 1 || len(afterFail.Tools) != 1 || afterFail.Tools[0].Name != "alpha" {
			t.Fatalf("expected old snapshot preserved after failed sync, got %+v", afterFail.Tools)
		}

		failUpstream.Store(false)
		blockNext.Store(true)
		syncDone := make(chan error, 1)
		go func() {
			_, sErr := svc.Sync(ctx, created.ID)
			syncDone <- sErr
		}()

		select {
		case <-probeStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Sync probe to reach server")
		}

		newURL := ts.URL + "/v2"
		updated, err := svc.Update(ctx, created.ID, model.MCPServerChanges{URL: &newURL})
		if err != nil {
			t.Fatalf("Update URL: %v", err)
		}
		if updated.ConfigVersion != created.ConfigVersion+1 || updated.ToolCount != 0 {
			t.Fatalf("expected ConfigVersion bump and cleared snapshot on URL change, got ver=%d tools=%d", updated.ConfigVersion, updated.ToolCount)
		}

		close(blockGate)
		if sErr := <-syncDone; sErr != nil {
			t.Fatalf("blocked Sync returned err: %v", sErr)
		}

		finalState, err := svc.Get(ctx, created.ID)
		if err != nil {
			t.Fatalf("Get final: %v", err)
		}
		if finalState.ToolCount != 0 {
			t.Fatalf("stale Sync overwrote newer ConfigVersion snapshot! got ToolCount=%d", finalState.ToolCount)
		}
	})
}

func TestServiceProbeOverlayAndUpdateHeadersRule(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		origToken := "Bearer orig-secret-11112222"
		newToken := "Bearer fresh-secret-33334444"

		var lastAuth atomic.Value
		var lastExtra atomic.Value
		ts1 := newMockMCPHTTPServer(t, func(r *http.Request) bool {
			lastAuth.Store(r.Header.Get("Authorization"))
			lastExtra.Store(r.Header.Get("X-Extra"))
			return r.Header.Get("Authorization") == origToken
		}, func(s *mcp.Server) {
			configureStandardKBServer(s, "small", []byte{1, 2, 3})
		})
		ts2 := newMockMCPHTTPServer(t, func(r *http.Request) bool {
			return r.Header.Get("Authorization") == newToken
		}, func(s *mcp.Server) {
			configureStandardKBServer(s, "small", []byte{1, 2, 3})
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug:    "probe-srv",
			Name:    "Probe Server",
			URL:     ts1.URL,
			Headers: map[string]string{"Authorization": origToken},
		}, false)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		enabledMode := model.MCPServerModeEnabled
		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{Mode: &enabledMode}); err != nil {
			t.Fatalf("Update mode: %v", err)
		}

		res, err := svc.Probe(ctx, mcpsvc.ProbeInput{ID: created.ID})
		if err != nil || !res.OK {
			t.Fatalf("Probe(ID) = %+v, %v", res, err)
		}
		if lastAuth.Load() != origToken {
			t.Fatalf("expected stored Authorization sent, got %v", lastAuth.Load())
		}

		overlayHeaders := map[string]string{
			"Authorization": model.MaskKey(origToken),
			"X-Extra":       "custom-val",
		}
		res, err = svc.Probe(ctx, mcpsvc.ProbeInput{ID: created.ID, Headers: &overlayHeaders})
		if err != nil || !res.OK {
			t.Fatalf("Probe(ID+overlayHeaders) = %+v, %v", res, err)
		}
		if lastAuth.Load() != origToken || lastExtra.Load() != "custom-val" {
			t.Fatalf("overlay headers not applied: auth=%v extra=%v", lastAuth.Load(), lastExtra.Load())
		}

		if _, err := svc.Probe(ctx, mcpsvc.ProbeInput{ID: created.ID, URL: &ts2.URL}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Probe(changed URL, omitted headers) = %v, want ErrInvalidArgument", err)
		}
		maskedForNewURL := map[string]string{"Authorization": model.MaskKey(origToken)}
		if _, err := svc.Probe(ctx, mcpsvc.ProbeInput{ID: created.ID, URL: &ts2.URL, Headers: &maskedForNewURL}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Probe(changed URL, masked header) = %v, want ErrInvalidArgument", err)
		}

		freshHeaders := map[string]string{"Authorization": newToken}
		res, err = svc.Probe(ctx, mcpsvc.ProbeInput{ID: created.ID, URL: &ts2.URL, Headers: &freshHeaders})
		if err != nil || !res.OK {
			t.Fatalf("Probe(changed URL, fresh header) = %+v, %v", res, err)
		}
	})
}

func TestServicePreviewResourceBoundsBinaryUIAndDisabled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		largeText := strings.Repeat("你", 80*1024)
		binaryBlob := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}

		ts := newMockMCPHTTPServer(t, nil, func(s *mcp.Server) {
			configureStandardKBServer(s, largeText, binaryBlob)
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{Slug: "res-srv", Name: "Resource Server", URL: ts.URL, Mode: model.MCPServerModeOnDemand}, true)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		textRes, err := svc.PreviewResource(ctx, created.ID, "kb://doc/big")
		if err != nil {
			t.Fatalf("PreviewResource(big): %v", err)
		}
		if len(textRes.Items) != 1 {
			t.Fatalf("expected 1 preview item, got %d", len(textRes.Items))
		}
		item := textRes.Items[0]
		if item.Kind != mcpclient.ResourceKindText || !item.Truncated || item.TruncatedBytes <= 0 {
			t.Fatalf("expected truncated text preview, got %+v", item)
		}
		if len(item.Text) > mcpclient.MaxResourcePreviewBytes || item.SizeBytes != int64(len(largeText)) {
			t.Fatalf("unexpected text len=%d sizeBytes=%d want=%d", len(item.Text), item.SizeBytes, len(largeText))
		}
		if !strings.HasPrefix(largeText, item.Text) {
			t.Fatal("expected prefix-preserving truncation (D-1)")
		}

		binRes, err := svc.PreviewResource(ctx, created.ID, "kb://asset/logo.png")
		if err != nil {
			t.Fatalf("PreviewResource(binary): %v", err)
		}
		if len(binRes.Items) != 1 || binRes.Items[0].Kind != mcpclient.ResourceKindBinary || binRes.Items[0].Text != "" || binRes.Items[0].SizeBytes != int64(len(binaryBlob)) {
			t.Fatalf("unexpected binary preview: %+v", binRes.Items)
		}

		tmplRes, err := svc.PreviewResource(ctx, created.ID, "kb://doc/42")
		if err != nil || len(tmplRes.Items) != 1 || !strings.Contains(tmplRes.Items[0].Text, "kb://doc/42") {
			t.Fatalf("PreviewResource(template) = %+v, %v", tmplRes, err)
		}

		if _, err := svc.PreviewResource(ctx, created.ID, "ui://sidebar/app"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("PreviewResource(ui://) = %v, want ErrInvalidArgument", err)
		}

		disabled := model.MCPServerModeDisabled
		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{Mode: &disabled}); err != nil {
			t.Fatalf("Update disabled: %v", err)
		}
		if _, err := svc.PreviewResource(ctx, created.ID, "kb://doc/big"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("PreviewResource(disabled) = %v, want ErrConflict", err)
		}
	})
}

func TestServiceDiscoverMagpieAnnotatesExisting(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		var gwURL string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1":
				b, _ := json.Marshal(map[string]any{"name": "magpie", "version": "0.5.0", "mcp_hub": true})
				_, _ = w.Write(b)
			case "/v1/magpie/mcp":
				b, _ := json.Marshal(map[string]any{
					"servers": []map[string]any{
						{"slug": "notes", "name": "Notes", "path": "/mcp/notes"},
					},
				})
				_, _ = w.Write(b)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(ts.Close)
		gwURL = ts.URL

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		existing, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug: "notes",
			Name: "Notes",
			URL:  gwURL + "/mcp/notes",
		}, false)
		if err != nil {
			t.Fatalf("Create existing: %v", err)
		}

		res, err := svc.DiscoverMagpie(ctx, gwURL, "")
		if err != nil {
			t.Fatalf("DiscoverMagpie: %v", err)
		}
		if !res.Found || !res.MCPHub || res.Hub == nil || res.Hub.URL != gwURL+"/mcp/magpie/hub" {
			t.Fatalf("unexpected Magpie discovery result: %+v", res)
		}
		if len(res.Servers) != 1 || res.Servers[0].ExistingServerID != string(existing.ID) {
			t.Fatalf("expected existingServerID=%s, got %+v", existing.ID, res.Servers)
		}
	})
}

func mustJSON(t *testing.T, v any) sqltype.JSON {
	t.Helper()
	b, err := sqltype.EncodeJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Verify CallTool JSON decoding works through Service.
func TestServiceRuntimeProviderCallToolAndResources(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ts := newMockMCPHTTPServer(t, nil, func(s *mcp.Server) {
			configureStandardKBServer(s, "hello world", []byte{1, 2})
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{Slug: "kb", Name: "KB", URL: ts.URL, Mode: model.MCPServerModeEnabled}, true)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		active, err := svc.ListActiveServers(ctx)
		if err != nil || len(active) != 1 || active[0].Server.ID != created.ID {
			t.Fatalf("ListActiveServers = %+v, %v", active, err)
		}

		callRes, err := svc.CallTool(ctx, created.ID, created.ConfigVersion, "kb_search", jsontext.Value(`{"q":"hello"}`), mcpclient.CallModeScript)
		if err != nil || callRes.Output != `{"hits":["doc-1"]}` {
			t.Fatalf("CallTool(script) = %+v, %v", callRes, err)
		}

		resList, err := svc.ListResources(ctx, created.ID, created.ConfigVersion, "")
		if err != nil || len(resList.Resources) != 2 {
			t.Fatalf("ListResources = %+v, %v", resList, err)
		}

		tmplList, err := svc.ListResourceTemplates(ctx, created.ID, created.ConfigVersion, "")
		if err != nil || len(tmplList.ResourceTemplates) != 1 {
			t.Fatalf("ListResourceTemplates = %+v, %v", tmplList, err)
		}

		readRes, err := svc.ReadResource(ctx, created.ID, created.ConfigVersion, "kb://doc/big", mcpclient.CallModeModel)
		if err != nil || readRes.Output != "hello world" {
			t.Fatalf("ReadResource = %+v, %v", readRes, err)
		}
	})
}

func TestM3CallToolPreserves64BitIntegerPrecision(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		var mu sync.Mutex
		var receivedArgs []string
		ts := newMockMCPHTTPServer(t, nil, func(s *mcp.Server) {
			s.AddTool(&mcp.Tool{
				Name:        "record_op",
				Description: "Inspect raw JSON arguments",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"recordID": map[string]any{"type": "integer"},
					},
				},
			}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				mu.Lock()
				receivedArgs = append(receivedArgs, string(req.Params.Arguments))
				mu.Unlock()
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: string(req.Params.Arguments)}},
				}, nil
			})
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug: "ints",
			Name: "Int Server",
			URL:  ts.URL,
			Mode: model.MCPServerModeEnabled,
		}, true)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		res, err := svc.CallTool(ctx, created.ID, created.ConfigVersion, "record_op", jsontext.Value(`{"recordID":9007199254740993}`), mcpclient.CallModeScript)
		if err != nil {
			t.Fatalf("CallTool large int64: %v", err)
		}
		if res.Output != `{"recordID":9007199254740993}` {
			t.Fatalf("M3: tool echoed %q, want exact 9007199254740993", res.Output)
		}

		if _, err := svc.CallTool(ctx, created.ID, created.ConfigVersion, "record_op", nil, mcpclient.CallModeScript); err != nil {
			t.Fatalf("CallTool empty args: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(receivedArgs) != 2 {
			t.Fatalf("expected 2 received calls, got %d (%v)", len(receivedArgs), receivedArgs)
		}
		if !strings.Contains(receivedArgs[0], "9007199254740993") || strings.Contains(receivedArgs[0], "9007199254740992") {
			t.Fatalf("M3: server received corrupted int64 JSON %q", receivedArgs[0])
		}
		if receivedArgs[1] != `{}` {
			t.Fatalf("M3: server received %q for empty args, want {}", receivedArgs[1])
		}
	})
}

type barrierMCPProvider struct {
	*mcpsvc.Service
	onCallTool     func()
	onReadResource func()
}

func (b *barrierMCPProvider) CallTool(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, toolName string, args jsontext.Value, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	if b.onCallTool != nil {
		b.onCallTool()
	}
	return b.Service.CallTool(ctx, serverID, expectedConfigVersion, toolName, args, mode)
}

func (b *barrierMCPProvider) ReadResource(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, uri string, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	if b.onReadResource != nil {
		b.onReadResource()
	}
	return b.Service.ReadResource(ctx, serverID, expectedConfigVersion, uri, mode)
}

type stubAdminAccounts struct{}

func (stubAdminAccounts) Get(_ context.Context, _ string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

type stubRegistryCatalogResources struct {
	reg *agenttool.Registry
}

func (r stubRegistryCatalogResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	defs := r.reg.Definitions()
	slices.SortFunc(defs, func(a, b agenttool.ToolDefinition) int { return strings.Compare(a.ID, b.ID) })
	out := make([]model.ToolResource, 0, len(defs))
	for _, d := range defs {
		if page.After != "" && d.ID <= page.After {
			continue
		}
		out = append(out, model.ToolResource{
			Tool:           model.Tool{ID: base.ToolID(d.ID), Description: d.Description},
			Domain:         d.Domain,
			Builtin:        true,
			ManagementOnly: d.ManagementOnly,
			ReadOnly:       d.ReadOnly,
			InputSchema:    d.InputSchema,
		})
	}
	return out, nil
}

func (r stubRegistryCatalogResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return r.reg.Resolve(string(id), string(id), "", "", nil)
}

func TestM2ConcurrentUpdateBlocksDispatchToNewURLAndDisabledTool(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		tsA := newMockMCPHTTPServer(t, nil, func(s *mcp.Server) {
			configureStandardKBServer(s, "server-a-body", []byte{1})
		})

		var serverBHits atomic.Int32
		tsB := newMockMCPHTTPServer(t, func(*http.Request) bool {
			serverBHits.Add(1)
			return true
		}, func(s *mcp.Server) {
			configureStandardKBServer(s, "server-b-body", []byte{2})
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug: "kb",
			Name: "KB",
			URL:  tsA.URL,
			Mode: model.MCPServerModeEnabled,
		}, true)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		toolEntered := make(chan struct{})
		toolRelease := make(chan struct{})
		resEntered := make(chan struct{})
		resRelease := make(chan struct{})

		provider := &barrierMCPProvider{
			Service: svc,
			onCallTool: func() {
				close(toolEntered)
				<-toolRelease
			},
			onReadResource: func() {
				close(resEntered)
				<-resRelease
			},
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		accounts := stubAdminAccounts{}
		cat := morningtool.NewCatalog(accounts, stubRegistryCatalogResources{reg: reg}, reg, nil)
		cat.SetMCP(provider)
		if err := reg.Register(morningtool.MCPEntries(accounts, provider)...); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat_m2",
		})

		toolCtx, toolCursor := agenttool.TrackWrite(adminCtx)
		toolErrCh := make(chan error, 1)
		go func() {
			_, callErr := cat.Call(toolCtx, "mcp.kb.doc_write", "", jsontext.Value(`{"title":"hi"}`))
			toolErrCh <- callErr
		}()

		select {
		case <-toolEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for tool call to pass ResolveMCPScope")
		}

		disabledModes := map[string]string{"doc_write": model.MCPServerModeDisabled}
		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{
			URL:       &tsB.URL,
			ToolModes: &disabledModes,
		}); err != nil {
			t.Fatalf("Update server to B + disable doc_write: %v", err)
		}
		close(toolRelease)

		toolErr := <-toolErrCh
		if !errors.Is(toolErr, errors.ErrConflict) || !agenttool.IsPreDispatchError(toolErr) || !agenttool.IsCorrectable(toolErr) {
			t.Fatalf("M2 tool err = %v, want PreDispatchError(Correctable(ErrConflict))", toolErr)
		}
		if !toolCursor.BeforeWrite() {
			t.Fatal("M2 tool conflict must not mark write started")
		}
		if serverBHits.Load() != 0 {
			t.Fatalf("M2 tool violation: server B received %d requests, want 0", serverBHits.Load())
		}

		emptyModes := map[string]string{}
		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{
			URL:       &tsA.URL,
			ToolModes: &emptyModes,
		}); err != nil {
			t.Fatalf("reset server to A: %v", err)
		}
		if _, err := svc.Sync(ctx, created.ID); err != nil {
			t.Fatalf("Sync server A: %v", err)
		}
		serverBHits.Store(0)

		resErrCh := make(chan error, 1)
		go func() {
			_, callErr := cat.Call(adminCtx, "mcp.resource_read", "", jsontext.Value(`{"server":"kb","uri":"kb://doc/big"}`))
			resErrCh <- callErr
		}()

		select {
		case <-resEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for resource read to pass ResolveMCPScope")
		}

		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{
			URL:       &tsB.URL,
			ToolModes: &disabledModes,
		}); err != nil {
			t.Fatalf("Update server to B for resource test: %v", err)
		}
		close(resRelease)

		resErr := <-resErrCh
		if !errors.Is(resErr, errors.ErrConflict) || !agenttool.IsPreDispatchError(resErr) || !agenttool.IsCorrectable(resErr) {
			t.Fatalf("M2 resource err = %v, want PreDispatchError(Correctable(ErrConflict))", resErr)
		}
		if serverBHits.Load() != 0 {
			t.Fatalf("M2 resource violation: server B received %d requests, want 0", serverBHits.Load())
		}
	})
}

func TestM2ConcurrentParentDisableReturnsCorrectableConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		tsA := newMockMCPHTTPServer(t, nil, func(s *mcp.Server) {
			configureStandardKBServer(s, "server-a-body", []byte{1})
		})

		var serverBHits atomic.Int32
		tsB := newMockMCPHTTPServer(t, func(*http.Request) bool {
			serverBHits.Add(1)
			return true
		}, func(s *mcp.Server) {
			configureStandardKBServer(s, "server-b-body", []byte{2})
		})

		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug: "kb",
			Name: "KB",
			URL:  tsA.URL,
			Mode: model.MCPServerModeEnabled,
		}, true)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		toolEntered := make(chan struct{})
		toolRelease := make(chan struct{})
		resEntered := make(chan struct{})
		resRelease := make(chan struct{})

		provider := &barrierMCPProvider{
			Service: svc,
			onCallTool: func() {
				close(toolEntered)
				<-toolRelease
			},
			onReadResource: func() {
				close(resEntered)
				<-resRelease
			},
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		accounts := stubAdminAccounts{}
		cat := morningtool.NewCatalog(accounts, stubRegistryCatalogResources{reg: reg}, reg, nil)
		cat.SetMCP(provider)
		if err := reg.Register(morningtool.MCPEntries(accounts, provider)...); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(cat.Entries()...); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:       auth.LocalAdmin,
			Management:    true,
			ChatSessionID: "chat_m2_disable",
		})

		toolCtx, toolCursor := agenttool.TrackWrite(adminCtx)
		toolErrCh := make(chan error, 1)
		go func() {
			_, callErr := cat.Call(toolCtx, "mcp.kb.doc_write", "", jsontext.Value(`{"title":"hi"}`))
			toolErrCh <- callErr
		}()

		select {
		case <-toolEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for tool call barrier")
		}

		disabledMode := model.MCPServerModeDisabled
		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{
			URL:  &tsB.URL,
			Mode: &disabledMode,
		}); err != nil {
			t.Fatalf("Update server to B + disabled: %v", err)
		}
		close(toolRelease)

		toolErr := <-toolErrCh
		if !errors.Is(toolErr, errors.ErrConflict) || !agenttool.IsPreDispatchError(toolErr) || !agenttool.IsCorrectable(toolErr) {
			t.Fatalf("M2 parent-disable tool err = %v, want PreDispatchError(Correctable(ErrConflict))", toolErr)
		}
		if !toolCursor.BeforeWrite() {
			t.Fatal("M2 parent-disable tool conflict must not mark write started")
		}
		if serverBHits.Load() != 0 {
			t.Fatalf("M2 parent-disable tool violation: server B hits = %d, want 0", serverBHits.Load())
		}

		enabledMode := model.MCPServerModeEnabled
		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{
			URL:  &tsA.URL,
			Mode: &enabledMode,
		}); err != nil {
			t.Fatalf("reset server to A + enabled: %v", err)
		}
		if _, err := svc.Sync(ctx, created.ID); err != nil {
			t.Fatalf("Sync server A: %v", err)
		}
		serverBHits.Store(0)

		resErrCh := make(chan error, 1)
		go func() {
			_, callErr := cat.Call(adminCtx, "mcp.resource_read", "", jsontext.Value(`{"server":"kb","uri":"kb://doc/big"}`))
			resErrCh <- callErr
		}()

		select {
		case <-resEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for resource read barrier")
		}

		if _, err := svc.Update(ctx, created.ID, model.MCPServerChanges{
			URL:  &tsB.URL,
			Mode: &disabledMode,
		}); err != nil {
			t.Fatalf("Update server to B + disabled for resource: %v", err)
		}
		close(resRelease)

		resErr := <-resErrCh
		if !errors.Is(resErr, errors.ErrConflict) || !agenttool.IsPreDispatchError(resErr) || !agenttool.IsCorrectable(resErr) {
			t.Fatalf("M2 parent-disable resource err = %v, want PreDispatchError(Correctable(ErrConflict))", resErr)
		}
		if serverBHits.Load() != 0 {
			t.Fatalf("M2 parent-disable resource violation: server B hits = %d, want 0", serverBHits.Load())
		}
	})
}

func TestResolveServerIDByIDAndSlug(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := mcpsvc.New(store, mcpsvc.Options{Version: "test"})
		t.Cleanup(func() { _ = svc.Close() })

		created, err := svc.Create(ctx, mcpsvc.CreateInput{
			Slug: "resolve-kb",
			Name: "Resolve KB",
			URL:  "https://resolve.example.invalid/mcp",
			Mode: model.MCPServerModeDisabled,
		}, false)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		gotByID, err := svc.ResolveServerID(ctx, string(created.ID))
		if err != nil || gotByID != created.ID {
			t.Fatalf("ResolveServerID(id) = %q, %v; want %q", gotByID, err, created.ID)
		}
		gotBySlug, err := svc.ResolveServerID(ctx, "resolve-kb")
		if err != nil || gotBySlug != created.ID {
			t.Fatalf("ResolveServerID(slug) = %q, %v; want %q", gotBySlug, err, created.ID)
		}
		if _, err := svc.ResolveServerID(ctx, "missing-slug"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ResolveServerID(missing) = %v, want ErrNotFound", err)
		}
		if _, err := svc.ResolveServerID(ctx, "   "); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ResolveServerID(blank) = %v, want ErrNotFound", err)
		}
	})
}
