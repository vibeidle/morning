package task

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type pluginFixture struct {
	registry *agenttool.Registry
	scripts  *scriptservice.Service
	s        *Service
	p        *plugin.Service
	catalog  *morningtool.Catalog
	store    *db.Store
	ctx      context.Context
	source   *testsource.Source
	channel  base.ChannelID
	anchor   time.Time
	bundle   model.PluginBundle
	keys     *apikey.Service
}

func newPluginFixture(t *testing.T, store *db.Store, h *database.Handle) *pluginFixture {
	t.Helper()
	return pluginFixtureWithRuntime(t, store, h, nil)
}

func pluginFixtureWithRuntime(t *testing.T, store *db.Store, h *database.Handle, wrap func(plugin.Runtime) plugin.Runtime) *pluginFixture {
	return pluginServices(t, store, h, wrap, nil)
}

func pluginServices(t *testing.T, store *db.Store, h *database.Handle, wrap func(plugin.Runtime) plugin.Runtime, provider historyModelFunc) *pluginFixture {
	t.Helper()
	f := &pluginFixture{store: store, anchor: sqltype.NormalizeTime(time.Now().Add(-time.Minute)), source: testsource.New()}
	manager, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 30 * time.Second}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})
	peer, err := sdk.New(sdk.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "plugin-fixture", SelfID: testsource.SelfID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.source.Register(peer); err != nil {
		t.Fatal(err)
	}
	f.source.AppendMessages(channelmodel.Message{ID: "anchor", SessionID: testsource.SessionID, SenderID: testsource.SelfID, Type: "text", Content: "Please respond", Time: f.anchor})
	srv := &http.Server{Handler: peer}
	var connected <-chan error
	f.channel, _, connected = channeltest.StartPeer(t, t.Context(), manager, model.Channel{ChannelType: "mock", AccountID: "plugin-fixture", Finger: "fixture", SelfID: testsource.SelfID}, srv)
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	f.keys = apikey.New(store)
	accounts, err := admin.New(t.Context(), store, nil, f.keys, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.s = windowFixture(t, h, store, manager, nil, &recordingPublisher{})
	f.s.accounts = accounts
	w := workspace.New(store, nil)
	registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, w))
	if err != nil {
		t.Fatal(err)
	}
	f.catalog = morningtool.NewCatalog(accounts, ai.New(store, nil, registry, nil), registry, manager)
	f.registry = registry
	runtime := scriptservice.New(f.catalog, fixedResources{model: llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{ContextWindow: 32000}}}, provider, fixtureAgents(t, h), scriptdb.New(h))
	t.Cleanup(runtime.Close)
	f.scripts = runtime
	var scripts plugin.Runtime = runtime
	if wrap != nil {
		scripts = wrap(scripts)
	}
	f.p = plugin.New(store, f.catalog, scripts, w, t.TempDir())
	f.p.SetAutoApprove(true)
	runtime.SetTables(w)
	runtime.SetRunStarter(f.p)
	f.p.SetRunAdmissions(f.s)
	f.catalog.SetInstalledFunctions(f.p)
	f.s.SetInstalledFunctions(f.p)
	if err := registry.Register(runtime.Entries()...); err != nil {
		t.Fatal(err)
	}
	receipts := &morningtool.Late[morningtool.ScriptReceipts]{}
	receipts.Set(runtime)
	if err := registry.Register(morningtool.SystemEntries(accounts, morningtool.SystemServices{Workspace: w, Scripts: receipts})...); err != nil {
		t.Fatal(err)
	}
	f.ctx = morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	f.bundle = model.PluginBundle{Manifest: model.PluginManifest{Name: "local-followup", Version: "1.0.0", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermChannelsRead, model.PluginPermChannelsWrite, model.PluginPermPeopleRead, model.PluginPermPeopleWrite, model.PluginPermLLM}, Description: "Plugin contract", Tools: map[string]model.PluginTool{
		"create": {Description: "Create", Script: "create.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
		"check":  {Description: "Check", Script: "check.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)},
	}}, Files: map[string][]byte{"create.js": []byte(`export default input => input`), "check.js": []byte(`export default input => input`)}}
	f.install(t)
	return f
}

func (f *pluginFixture) install(t *testing.T) {
	t.Helper()
	if _, err := f.p.Install(morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true}), f.bundle, ""); err != nil {
		t.Fatal(err)
	}
}
