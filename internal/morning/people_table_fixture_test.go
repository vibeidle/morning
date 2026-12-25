package morning

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	api "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type planDMockChannel struct {
	account  string
	messages map[string]channelclient.MessageResp
}

func (c *planDMockChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/tools" {
		infoSpec, _ := channelclient.StandardTool(channelclient.ToolChannelInfo)
		contactSpec, _ := channelclient.StandardTool(channelclient.ToolContactGet)
		msgGetSpec, _ := channelclient.StandardTool(channelclient.ToolMessageGet)
		raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"items": []channelclient.ToolSpec{infoSpec, contactSpec, msgGetSpec}}})
		_, _ = w.Write(raw)
		return
	}
	var req channelclient.ToolRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch req.Name {
	case channelclient.ToolChannelInfo:
		raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"displayName": c.account, "selfID": "self"}})
		_, _ = w.Write(raw)
	case channelclient.ToolMessageGet:
		var args struct {
			SessionID string `json:"sessionID"`
			MessageID string `json:"messageID"`
		}
		_ = json.Unmarshal(req.Arguments, &args)
		msg, ok := c.messages[args.MessageID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"common.not_found","message":"missing"}`))
			return
		}
		raw, _ := json.Marshal(map[string]any{"code": "ok", "data": msg})
		_, _ = w.Write(raw)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestPlanDPeopleTablePluginFixtureMergeSplitAndAuthZeroDrift(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		ctx := t.Context()
		app := startAssembledApp(t, connection)
		store := db.New(app.database)
		listenCtx, cancelListen := context.WithCancel(ctx)
		t.Cleanup(cancelListen)
		if err := app.tasks.Listen(listenCtx, app.events); err != nil {
			t.Fatal(err)
		}

		request := func(method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			var reader *strings.Reader
			if body != nil {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				reader = strings.NewReader(string(raw))
			} else {
				reader = strings.NewReader("")
			}
			req := httptest.NewRequest(method, path, reader)
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			req = req.WithContext(auth.LocalContext(req.Context()))
			rec := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(rec, req)
			return rec
		}

		call := func(name string, args any) string {
			t.Helper()
			out := request(http.MethodPost, "/api/v1/call", map[string]any{"name": name, "args": args})
			if out.Code != http.StatusOK {
				t.Fatalf("call %s: status=%d body=%s", name, out.Code, out.Body.String())
			}
			var wire struct {
				Data api.CallFunctionResp `json:"data"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			return wire.Data.Output
		}

		peopleBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "people-directory",
				Version:     "1.0.0",
				Description: "Reference Plan D People directory plugin",
				Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermPeopleRead, model.PluginPermChannelsRead},
				Templates:   []string{"People.data"},
				Tools: map[string]model.PluginTool{
					"noop": {
						Description:  "No-op action for automation fixture",
						Script:       "noop.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object","additionalProperties":false}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				UI: &model.PluginUI{
					Panels: []model.PluginUIPanel{
						{ID: "person-card", Slot: "entity.detail", Entry: "panel.html", Title: "Person Profile"},
					},
				},
			},
			Files: map[string][]byte{
				"People.data": []byte(`{"name":"People","fields":[{"name":"Name","kind":"text","primary":true},{"name":"accounts","kind":"identity","config":{"multiple":true}},{"name":"notes","kind":"text"}]}`),
				"noop.js":     []byte(`export default async function() { return { ok: true }; }`),
				"panel.html":  []byte(`<!doctype html><html><body>People Detail Panel</body></html>`),
			},
		}
		call("plugin.install", map[string]any{"op": "install", "bundle": peopleBundle})

		pluginsRec := request(http.MethodGet, "/api/v1/plugins?management=true", nil)
		if pluginsRec.Code != http.StatusOK {
			t.Fatalf("list plugins: %d %s", pluginsRec.Code, pluginsRec.Body.String())
		}
		var pluginList struct {
			Data api.PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(pluginsRec.Body.Bytes(), &pluginList); err != nil {
			t.Fatal(err)
		}
		digest := ""
		hasEntityDetailPanel := false
		for _, item := range pluginList.Data.Items {
			if item.Name != "people-directory" || item.UI == nil {
				continue
			}
			digest = item.UI.Digest
			for _, panel := range item.UI.Panels {
				if panel.ID == "person-card" && panel.Slot == "entity.detail" {
					hasEntityDetailPanel = true
				}
			}
		}
		if !hasEntityDetailPanel || len(digest) != 64 {
			t.Fatalf("expected entity.detail panel and digest, got hasPanel=%v digest=%q", hasEntityDetailPanel, digest)
		}
		panelDocRec := request(http.MethodGet, "/api/v1/views/plugin/people-directory/person-card/"+digest, nil)
		if panelDocRec.Code != http.StatusOK || !strings.Contains(panelDocRec.Body.String(), "People Detail Panel") {
			t.Fatalf("entity.detail panel view doc = %d %s", panelDocRec.Code, panelDocRec.Body.String())
		}

		t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		dcSrc := &planDMockChannel{
			account: "dc-acct",
			messages: map[string]channelclient.MessageResp{
				"dc_m1": {ID: "dc_m1", SessionID: "s_dc", SenderID: "dc_zhang", SenderName: "张三(Discord)", Type: "text", Content: "ping 1", Time: t0},
				"dc_m2": {ID: "dc_m2", SessionID: "s_dc", SenderID: "dc_zhang", SenderName: "张三(Discord)", Type: "text", Content: "ping 2", Time: t0.Add(2 * time.Minute)},
			},
		}
		fsSrc := &planDMockChannel{
			account: "fs-acct",
			messages: map[string]channelclient.MessageResp{
				"fs_m1": {ID: "fs_m1", SessionID: "s_fs", SenderID: "fs_zhang", SenderName: "张三(飞书)", Type: "text", Content: "ping fs 1", Time: t0.Add(time.Minute)},
				"fs_m2": {ID: "fs_m2", SessionID: "s_fs", SenderID: "fs_zhang", SenderName: "张三(飞书)", Type: "text", Content: "ping fs 2", Time: t0.Add(3 * time.Minute)},
			},
		}
		chDC, _, dcConn := channeltest.StartPeer(t, ctx, app.channels, model.Channel{ChannelType: "discord", AccountID: "dc-acct", Finger: "dc-f"}, &http.Server{Handler: dcSrc})
		if err := <-dcConn; err != nil {
			t.Fatal(err)
		}
		chFs, _, fsConn := channeltest.StartPeer(t, ctx, app.channels, model.Channel{ChannelType: "feishu", AccountID: "fs-acct", Finger: "fs-f"}, &http.Server{Handler: fsSrc})
		if err := <-fsConn; err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{ChannelID: chDC, ID: "dc_zhang", Name: "张三(Discord)"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chFs, ID: "fs_zhang", Name: "张三(飞书)"}); err != nil {
			t.Fatal(err)
		}
		dcURI := uri.FormatIdentityURI(string(chDC), model.IdentityKindContact, "dc_zhang")
		fsURI := uri.FormatIdentityURI(string(chFs), model.IdentityKindContact, "fs_zhang")

		auto, err := app.tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("DC Zhang Whitelist"),
			Trigger: new("message"),
			Action: &model.AutomationAction{
				Kind:  "tool",
				Tool:  "people-directory.noop",
				Input: jsontext.Value(`{}`),
			},
			SessionRules: new([]model.SessionRules{
				{ChannelID: chDC, SessionIDs: []string{"s_dc"}},
				{ChannelID: chFs, SessionIDs: []string{"s_fs"}},
			}),
			Senders: &model.SenderSelection{Allow: []string{dcURI}},
		})
		if err != nil {
			t.Fatal(err)
		}

		const peopleTable = "/Plugins/people-directory/People.data"
		insertOut := call("table.upsert", map[string]any{
			"table":     peopleTable,
			"requestID": uuid.NewV7().String(),
			"rows": []map[string]any{{
				"Name":     "张三",
				"accounts": []string{dcURI, fsURI},
				"notes":    "Discord与飞书同一自然人",
			}},
		})
		var insertReceipt model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(insertOut), &insertReceipt); err != nil || insertReceipt.Status != "committed" {
			t.Fatalf("insert People row = %s %v", insertOut, err)
		}
		var personRowID base.WorkspaceRowID
		for _, item := range insertReceipt.Items {
			if item.RowID != "" {
				personRowID = item.RowID
			}
		}
		if personRowID == "" {
			t.Fatalf("missing inserted rowID in %+v", insertReceipt)
		}

		getRefs := func(idURI string) []api.IdentityReferenceResp {
			t.Helper()
			rec := request(http.MethodGet, "/api/v1/identities/references?uri="+url.QueryEscape(idURI), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET references %s: %d %s", idURI, rec.Code, rec.Body.String())
			}
			var env struct {
				Data api.IdentityReferencesResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			return env.Data.Items
		}

		queryHasAny := func(idURI string) []string {
			t.Helper()
			raw := call("table.query", map[string]any{
				"table": peopleTable,
				"filter": map[string]any{
					"op":     "hasAny",
					"field":  "accounts",
					"values": []string{idURI},
				},
			})
			var page struct {
				Items []struct {
					RowID string `json:"rowID"`
				} `json:"items"`
			}
			if err := json.Unmarshal([]byte(raw), &page); err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(page.Items))
			for _, item := range page.Items {
				ids = append(ids, item.RowID)
			}
			return ids
		}

		dcRefs := getRefs(dcURI)
		fsRefs := getRefs(fsURI)
		if len(dcRefs) != 1 || dcRefs[0].Path != peopleTable || dcRefs[0].RowID != string(personRowID) {
			t.Fatalf("merged dcURI refs = %+v", dcRefs)
		}
		if len(fsRefs) != 1 || fsRefs[0].Path != peopleTable || fsRefs[0].RowID != string(personRowID) {
			t.Fatalf("merged fsURI refs = %+v", fsRefs)
		}
		if got := queryHasAny(dcURI); !slices.Equal(got, []string{string(personRowID)}) {
			t.Fatalf("merged query hasAny(dcURI) = %v, want [%s]", got, personRowID)
		}
		if got := queryHasAny(fsURI); !slices.Equal(got, []string{string(personRowID)}) {
			t.Fatalf("merged query hasAny(fsURI) = %v, want [%s]", got, personRowID)
		}

		deliverAndWait := func(chID base.ChannelID, chType, accountID, finger string, msg channelclient.MessageResp, wantStatuses ...string) {
			t.Helper()
			payload, err := json.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			ev := base.ChannelEvent{
				ChannelType: chType,
				AccountID:   accountID,
				Type:        "message.created",
				Data:        payload,
			}
			if err := app.channels.WithRequest(ctx, "", true, chID, finger, func(chCtx context.Context, _ model.Channel) error {
				_, reportErr := app.channels.ReportEventBatch(chCtx, []base.ChannelEvent{ev})
				return reportErr
			}); err != nil {
				t.Fatal(err)
			}
			var lastAdmissions []model.EventLog
			var lastResults []model.EventExecution
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				admissions, err := store.ListEventAdmissions(ctx, chID, model.Page{Limit: 20})
				if err != nil {
					t.Fatal(err)
				}
				lastAdmissions = admissions
				for _, adm := range admissions {
					if adm.MessageID != msg.ID {
						continue
					}
					results, err := store.EventExecutionResults(ctx, chID, adm.Sequence)
					if err != nil {
						t.Fatal(err)
					}
					if len(results) == 0 {
						_, consumerSeq, dErr := store.EventDiagnosticState(ctx, "tasks")
						if dErr == nil && consumerSeq >= adm.Sequence && slices.Contains(wantStatuses, "not_recorded") {
							return
						}
					}
					lastResults = results
					for _, r := range results {
						if r.AutomationID == auto.ID && slices.Contains(wantStatuses, r.Status) {
							return
						}
					}
				}
				time.Sleep(15 * time.Millisecond)
			}
			t.Fatalf("message %s on %s did not produce automation status %v (admissions=%+v results=%+v)", msg.ID, chID, wantStatuses, lastAdmissions, lastResults)
		}

		deliverAndWait(chDC, "discord", "dc-acct", "dc-f", dcSrc.messages["dc_m1"], "queued", "running", "succeeded")
		deliverAndWait(chFs, "feishu", "fs-acct", "fs-f", fsSrc.messages["fs_m1"], "not_recorded")

		splitOut := call("table.upsert", map[string]any{
			"table":     peopleTable,
			"requestID": uuid.NewV7().String(),
			"updates": []map[string]any{{
				"row": string(personRowID),
				"set": map[string]any{"accounts": []string{dcURI}},
			}},
		})
		var splitReceipt model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(splitOut), &splitReceipt); err != nil || splitReceipt.Status != "committed" {
			t.Fatalf("split People row = %s %v", splitOut, err)
		}

		if afterFsRefs := getRefs(fsURI); len(afterFsRefs) != 0 {
			t.Fatalf("split fsURI refs = %+v, want empty", afterFsRefs)
		}
		if afterDcRefs := getRefs(dcURI); len(afterDcRefs) != 1 || afterDcRefs[0].RowID != string(personRowID) {
			t.Fatalf("split dcURI refs = %+v, want [%s]", afterDcRefs, personRowID)
		}
		if got := queryHasAny(fsURI); len(got) != 0 {
			t.Fatalf("split query hasAny(fsURI) = %v, want empty", got)
		}
		if got := queryHasAny(dcURI); !slices.Equal(got, []string{string(personRowID)}) {
			t.Fatalf("split query hasAny(dcURI) = %v, want [%s]", got, personRowID)
		}

		savedAuto, err := app.tasks.Get(ctx, auth.LocalAdmin, auto.ID)
		if err != nil {
			t.Fatal(err)
		}
		senders, err := savedAuto.Senders.Decode[model.SenderSelection]()
		if err != nil || !slices.Equal(senders.Allow, []string{dcURI}) || len(senders.Deny) != 0 {
			t.Fatalf("Automation.Senders drifted: %+v %v", senders, err)
		}
		deliverAndWait(chDC, "discord", "dc-acct", "dc-f", dcSrc.messages["dc_m2"], "queued", "running", "succeeded")
		deliverAndWait(chFs, "feishu", "fs-acct", "fs-f", fsSrc.messages["fs_m2"], "not_recorded")
	})
}
