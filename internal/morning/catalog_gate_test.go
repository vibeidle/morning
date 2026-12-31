package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type gateTool struct {
	ID             string         `json:"id"`
	Domain         string         `json:"domain"`
	ReadOnly       bool           `json:"readOnly"`
	Builtin        bool           `json:"builtin"`
	InputSchema    jsontext.Value `json:"inputSchema"`
	TimeoutSeconds int64          `json:"timeoutSeconds"`
}

// assembledBuiltins pages the administrator tool directory of a fully assembled instance.
func assembledBuiltins(t *testing.T, app *Service) []gateTool {
	t.Helper()
	var out []gateTool
	after := ""
	for {
		req := httptest.NewRequest("GET", "/api/v1/tools?limit=100&after="+url.QueryEscape(after), nil)
		req = req.WithContext(auth.LocalContext(req.Context()))
		rec := httptest.NewRecorder()
		app.http.Handler().ServeHTTP(rec, req)
		var page struct {
			Data struct {
				Items      []gateTool `json:"items"`
				Pagination struct {
					HasMoreAfter bool    `json:"has_more_after"`
					AfterCursor  *string `json:"after_cursor"`
				} `json:"pagination"`
			} `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
			t.Fatalf("tool directory: %d %s", rec.Code, rec.Body)
		}
		for _, item := range page.Data.Items {
			if item.Builtin {
				out = append(out, item)
			}
		}
		if !page.Data.Pagination.HasMoreAfter || page.Data.Pagination.AfterCursor == nil {
			return out
		}
		after = *page.Data.Pagination.AfterCursor
	}
}

func searchCatalog(t *testing.T, app *Service, query url.Values) model.ToolSearch {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/toolcatalog?"+query.Encode(), nil)
	req = req.WithContext(auth.LocalContext(req.Context()))
	rec := httptest.NewRecorder()
	app.http.Handler().ServeHTTP(rec, req)
	var envelope struct {
		Data model.ToolSearch `json:"data"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &envelope) != nil {
		t.Fatalf("search %v: %d %s", query, rec.Code, rec.Body)
	}
	return envelope.Data
}

// TestBuiltinCatalogGate pins the built-in surface: four flat direct tools, every other built-in named
// <domain>.<action> in the 22 domains with the agreed counts, and each schema within the compact budget.
// The frozen Chat map lists every domain within 1,100 bytes regardless of registration order, and an exact
// names lookup returns every registered domain built-in.
func TestBuiltinCatalogGate(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		want := map[string]int{"doc": 7, "table": 9, "inbox": 1, "channel": 5, "local_agent": 2, "message": 3, "identity": 6, "directory": 1, "person": 2, "outbox": 4, "file": 3, "plugin": 9, "bot": 4, "automation": 3, "run": 2, "attention": 1, "pending_action": 1, "analyze": 3, "model": 3, "skill": 2, "httptool": 2, "storage": 2, "apikey": 2, "remote": 2, "webhook": 2, "system": 3, "chat": 3, "mcp": 5}
		got := map[string]int{}
		var direct []string
		byID := map[string]gateTool{}
		largest, largestID := 0, ""
		for _, tool := range assembledBuiltins(t, app) {
			byID[tool.ID] = tool
			domain, action, dotted := strings.Cut(tool.ID, ".")
			if !dotted {
				direct = append(direct, tool.ID)
				continue
			}
			if action == "" || !slices.Contains(model.BuiltinDomains, domain) || tool.Domain != domain {
				t.Errorf("%s: built-in outside the domain namespace (domain %q)", tool.ID, tool.Domain)
			}
			compact := append(jsontext.Value(nil), tool.InputSchema...)
			if err := compact.Compact(); err != nil {
				t.Fatalf("%s: schema %v", tool.ID, err)
			}
			if strings.Contains(string(compact), "$defs") {
				t.Errorf("%s: compact schema (%d bytes) must not contain $defs", tool.ID, len(compact))
			}
			if len(compact) > largest {
				largest, largestID = len(compact), tool.ID
			}
			got[domain]++
		}
		slices.Sort(direct)
		if wantDirect := slices.Sorted(slices.Values(model.DirectTools)); !slices.Equal(direct, wantDirect) {
			t.Errorf("flat built-ins = %v, want only %v", direct, wantDirect)
		}
		if !maps.Equal(got, want) {
			t.Errorf("domain counts = %v, want %v", got, want)
		}
		total := 0
		for _, n := range got {
			total += n
		}
		if total != 92 {
			t.Errorf("domain tools = %d, want 92", total)
		}
		if once, ok := byID["automation.once"]; ok {
			t.Errorf("removed legacy plugin follow-up tool automation.once must not be registered: %+v", once)
		}
		if check := byID["model.check"]; !check.ReadOnly || check.TimeoutSeconds != 35 {
			t.Errorf("model.check = %+v, want read-only with a 35 second timeout", check)
		}

		var definitions []agenttool.ToolDefinition
		for _, tool := range byID {
			definitions = append(definitions, agenttool.ToolDefinition{ID: tool.ID, ReadOnly: tool.ReadOnly})
		}
		builtinMap := morningtool.BuiltinCapabilityText(definitions)
		slices.Reverse(definitions)
		if again := morningtool.BuiltinCapabilityText(definitions); again != builtinMap || len(builtinMap) > 1100 {
			t.Errorf("built-in map is %d bytes (want at most 1100) or order dependent:\n%s", len(builtinMap), builtinMap)
		}
		for _, domain := range model.BuiltinDomains {
			if !strings.Contains(builtinMap, "\n"+domain+": ") {
				t.Errorf("built-in map lacks domain %s", domain)
			}
		}
		if !strings.Contains(builtinMap, " list* ") && !strings.Contains(builtinMap, "list*\n") || strings.Contains(builtinMap, "once") {
			t.Errorf("built-in map must mark read-only actions and omit removed follow-up tool:\n%s", builtinMap)
		}
		t.Logf("built-in map: %d bytes; largest domain schema: %s at %d bytes", len(builtinMap), largestID, largest)

		conditionalMCPResources := map[string]bool{
			"mcp.resource_list":      true,
			"mcp.resource_templates": true,
			"mcp.resource_read":      true,
		}
		var names []string
		for id := range byID {
			if strings.Contains(id, ".") && !conditionalMCPResources[id] {
				names = append(names, id)
			}
		}
		slices.Sort(names)
		for batch := range slices.Chunk(names, 5) {
			result := searchCatalog(t, app, url.Values{"names": batch})
			found := []string{}
			for _, item := range result.Items {
				found = append(found, item.Name)
			}
			if len(result.Missing) > 0 || !slices.Equal(slices.Sorted(slices.Values(found)), batch) {
				t.Errorf("names %v returned %v, missing %v", batch, found, result.Missing)
			}
		}
		resResult := searchCatalog(t, app, url.Values{"names": {"mcp.resource_list", "mcp.resource_templates", "mcp.resource_read"}})
		if len(resResult.Items) != 0 || len(resResult.Missing) != 3 {
			t.Errorf("mcp resource tools without resource-capable server: items=%v missing=%v, want 0 items and 3 missing", resResult.Items, resResult.Missing)
		}
	})
}

// recallChannel is an online Channel whose extension tools sit beside the standard protocol set.
type recallChannel struct{}

func (recallChannel) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "recall", AccountID: "recall-fixture"}, nil
}
func (recallChannel) ToolNames() []string { return []string{channelclient.ToolSessionList} }
func (recallChannel) ToolSpecs() []channelclient.ToolSpec {
	object := jsontext.Value(`{"type":"object"}`)
	return []channelclient.ToolSpec{
		{Name: "moments.list", Description: "List the moments feed: posts friends shared with photos, likes and comments", ReadOnly: true, InputSchema: object},
		{Name: "moments.post", Description: "Publish a new moments post with text and photos to friends", InputSchema: object},
		{Name: "ticket.list", Description: "List customer support tickets with status and assignee", ReadOnly: true, InputSchema: object},
		{Name: "ticket.create", Description: "Open a customer support ticket describing an issue", InputSchema: object},
	}
}

// installRecallPlugin installs one package whose functions take an empty object.
func installRecallPlugin(t *testing.T, app *Service, name string, functions map[string]model.PluginTool) {
	t.Helper()
	files := map[string][]byte{}
	for function, declaration := range functions {
		declaration.Script = function + ".js"
		declaration.InputSchema = jsontext.Value(`{"type":"object"}`)
		declaration.OutputSchema = jsontext.Value(`{"type":"object"}`)
		functions[function] = declaration
		files[declaration.Script] = []byte(`export default () => ({})`)
	}
	bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: name, Version: "1.0.0", Description: "Fictional recall package", Tools: functions}, Files: files}
	ctx := morningtool.WithAccess(auth.LocalContext(t.Context()), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	if _, err := app.plugins.Install(ctx, bundle, ""); err != nil {
		t.Fatal(err)
	}
}

// TestCatalogRecall100Intents measures keyword search over 100 plain user intents against one instance holding every
// built-in domain, an online Channel's extension tools and installed plugin functions: the expected tool must be in
// the top 5. Intents that narrow by domain, kind or channel also check that every returned candidate obeys the filter,
// and exact names resolve plugin functions and Channel extension tools.
func TestCatalogRecall100Intents(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		channeltest.Connect(t, app.channels, recallChannel{}, nil)
		channels, err := app.channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		channelID := ""
		for _, channel := range channels {
			if channel.AccountID == "recall-fixture" {
				channelID = string(channel.ID)
			}
		}
		if channelID == "" {
			t.Fatalf("recall Channel is not listed: %+v", channels)
		}
		installRecallPlugin(t, app, "crm", map[string]model.PluginTool{
			"score_lead":    {Description: "Score a sales lead from 0 to 100 by company fit and engagement", ReadOnly: true},
			"sync_contacts": {Description: "Push changed contacts to the CRM and record the sync"},
		})
		installRecallPlugin(t, app, "digest", map[string]model.PluginTool{
			"summarize": {Description: "Summarize the day's conversations into a short daily digest", ReadOnly: true},
		})
		extensions := []string{"moments.list", "moments.post", "ticket.list", "ticket.create"}
		functions := []string{"crm.score_lead", "crm.sync_contacts", "digest.summarize"}

		intents := []struct{ q, want, domain, kind, channel string }{
			{q: "read the notes document", want: "doc.read"},
			{q: "save a markdown file in the workspace", want: "doc.write"},
			{q: "replace a sentence in a document", want: "doc.edit"},
			{q: "list documents in a folder", want: "doc.list"},
			{q: "move a document to another folder", want: "doc.manage"},
			{q: "delete a document", want: "doc.manage"},
			{q: "search my notes for a word", want: "doc.search"},
			{q: "query rows in a table", want: "table.query"},
			{q: "add a row to the tasks table", want: "table.upsert"},
			{q: "delete rows from a table", want: "table.delete"},
			{q: "describe table columns", want: "table.schema"},
			{q: "create a new table", want: "table.create"},
			{q: "add a column to a table", want: "table.column"},
			{q: "count rows grouped by status", want: "table.aggregate"},
			{q: "apply several row changes atomically", want: "table.batch"},
			{q: "create a filtered view of a table", want: "table.view"},
			{q: "show person merge suggestions for duplicate contacts", want: "person.suggestions"},
			{q: "link two contact accounts into one person", want: "person.mutate"},
			{q: "edit text inside an existing document", want: "doc.edit"},
			{q: "search chat messages by keyword", want: "message.search"},
			{q: "list connected accounts", want: "channel.list"},
			{q: "find a contact by name", want: "channel.directory"},
			{q: "list group members", want: "channel.directory"},
			{q: "find recent chat sessions", want: "channel.sessions"},
			{q: "rename a connected account alias", want: "channel.manage"},
			{q: "start a new conversation session", want: "channel.session_act"},
			{q: "list local coding agents", want: "local_agent.list"},
			{q: "enable codex as a local agent", want: "local_agent.set"},
			{q: "read messages from a chat", want: "message.read"},
			{q: "read replies in a thread", want: "message.read"},
			{q: "how many messages were sent yesterday", want: "message.estimate"},
			{q: "read identity details and note by uri", want: "identity.get"},
			{q: "list known people and groups across channels", want: "directory.search"},
			{q: "annotate an identity with a summary note", want: "identity.annotate"},
			{q: "draft a reply for approval", want: "outbox.draft"},
			{q: "send a message now", want: "outbox.send"},
			{q: "approve a pending draft", want: "outbox.act"},
			{q: "discard a draft reply", want: "outbox.act"},
			{q: "show queued outgoing messages", want: "outbox.list"},
			{q: "list uploaded files", want: "file.list"},
			{q: "read an uploaded attachment", want: "file.read"},
			{q: "upload a file from a url", want: "file.save"},
			{q: "install a plugin from github", want: "plugin.install"},
			{q: "list installed plugins", want: "plugin.list"},
			{q: "disable a plugin", want: "plugin.control"},
			{q: "change plugin settings", want: "plugin.configure"},
			{q: "schedule a daily automation", want: "automation.save"},
			{q: "run an automation now", want: "automation.save"},
			{q: "pause an automation", want: "automation.save"},
			{q: "list my automations", want: "automation.list", kind: "read"},
			{q: "dry run trial test an automation rule", want: "automation.trial"},
			{q: "list bots and check bot budget", want: "bot.list"},
			{q: "create or update a bot persona", want: "bot.save"},
			{q: "disable or pause a bot immediately", want: "bot.lifecycle"},
			{q: "list pending confirmations and attention alerts", want: "attention.list"},
			{q: "approve or reject a background pending action", want: "pending_action.act"},
			{q: "check the result of a run", want: "run.list"},
			{q: "list recent runs", want: "run.list"},
			{q: "cancel a running job", want: "run.manage"},
			{q: "delete a run", want: "run.manage", domain: "run"},
			{q: "chunk and extract records from a session", want: "analyze.map"},
			{q: "reduce and synthesize a large table", want: "analyze.reduce"},
			{q: "start a one-off session analysis summary report", want: "analyze.summarize"},
			{q: "list available models", want: "model.list"},
			{q: "test model connectivity", want: "model.check"},
			{q: "add an openai provider", want: "model.provider"},
			{q: "update model provider base url", want: "model.provider"},
			{q: "save this as a skill", want: "skill.save"},
			{q: "list skills", want: "skill.list"},
			{q: "read a skill", want: "skill.list"},
			{q: "configure an http api tool", want: "httptool.save"},
			{q: "list configured http tools", want: "httptool.list"},
			{q: "list file storages", want: "storage.list"},
			{q: "add an s3 storage", want: "storage.manage"},
			{q: "create an api key", want: "apikey.manage"},
			{q: "revoke an api key", want: "apikey.manage", kind: "write"},
			{q: "list api keys", want: "apikey.list"},
			{q: "list linked morning instances", want: "remote.list"},
			{q: "link another instance", want: "remote.manage"},
			{q: "list webhooks", want: "webhook.list"},
			{q: "show webhook delivery history", want: "webhook.list"},
			{q: "create a webhook for new messages", want: "webhook.manage"},
			{q: "delete a webhook", want: "webhook.manage"},
			{q: "instance status and version", want: "system.info"},
			{q: "rename this instance", want: "system.set"},
			{q: "set the default model", want: "system.set"},
			{q: "enable lan sharing", want: "system.set"},
			{q: "reset the signing key", want: "system.set"},
			{q: "read a write receipt", want: "system.audit"},
			{q: "show tool call history", want: "system.audit"},
			{q: "list built-in chat sessions", want: "chat.list"},
			{q: "list external mcp servers", want: "mcp.list"},
			{q: "add an external MCP server with API key", want: "mcp.manage"},
			{q: "discover Magpie MCP servers", want: "mcp.manage"},
			{q: "disable one tool on an MCP server", want: "mcp.manage"},
			{q: "probe an external MCP server endpoint", want: "mcp.manage"},
			{q: "find unanswered mentions", want: "inbox.unanswered_mentions"},
			{q: "change chat max steps", want: "chat.config"},
			{q: "create a new chat session", want: "chat.session"},
			{q: "delete a chat session", want: "chat.session", domain: "chat"},
			{q: "browse friends moments feed", want: "moments.list"},
			{q: "publish a moments post with photos", want: "moments.post"},
			{q: "open a support ticket for a customer", want: "ticket.create"},
			{q: "list open support tickets", want: "ticket.list"},
			{q: "list", want: "ticket.list", channel: channelID},
			{q: "ticket", want: "ticket.create", kind: "write"},
			{q: "score a sales lead", want: "crm.score_lead"},
			{q: "push changed contacts to the crm", want: "crm.sync_contacts"},
			{q: "summarize the daily digest", want: "digest.summarize"},
			{q: "summarize", want: "digest.summarize", domain: "digest"},
			{q: "lead", want: "crm.score_lead", domain: "crm", kind: "read"},
			{q: "sync contacts", want: "crm.sync_contacts", kind: "write"},
		}
		if len(intents) != 112 {
			t.Fatalf("intent set has %d entries, want 112", len(intents))
		}
		covered := map[string]bool{}
		for _, intent := range intents {
			domain, _, _ := strings.Cut(intent.want, ".")
			covered[domain] = true
			covered[intent.want] = true
		}
		for _, want := range slices.Concat(model.BuiltinDomains, extensions, functions) {
			if !covered[want] {
				t.Fatalf("intent set does not cover %s", want)
			}
		}

		hits := 0
		for _, intent := range intents {
			query := url.Values{"q": {intent.q}}
			for key, value := range map[string]string{"domain": intent.domain, "kind": intent.kind, "channel": intent.channel} {
				if value != "" {
					query.Set(key, value)
				}
			}
			result := searchCatalog(t, app, query)
			top := []string{}
			for _, item := range result.Items {
				top = append(top, item.Name)
				if intent.domain != "" && item.Domain != intent.domain || intent.kind == "read" && !item.ReadOnly || intent.kind == "write" && item.ReadOnly || intent.channel != "" && item.Channel != intent.channel {
					t.Errorf("%v returned %s (domain %q, readOnly %v, channel %q) outside the filter", query, item.Name, item.Domain, item.ReadOnly, item.Channel)
				}
			}
			for _, item := range result.More {
				if intent.kind == "read" && !item.ReadOnly || intent.kind == "write" && item.ReadOnly || intent.channel != "" && item.Channel != intent.channel {
					t.Errorf("%v listed %s (readOnly %v, channel %q) outside the filter", query, item.Name, item.ReadOnly, item.Channel)
				}
			}
			if slices.Contains(top, intent.want) {
				hits++
			} else {
				t.Logf("miss: %v want %s, top 5 %v", query, intent.want, top)
			}
		}
		t.Logf("catalog recall: %d/%d intents with the expected tool in the top 5", hits, len(intents))
		if hits < 106 {
			t.Errorf("catalog recall %d/%d, want at least 106", hits, len(intents))
		}

		for _, batch := range [][]string{functions, extensions} {
			result := searchCatalog(t, app, url.Values{"names": batch})
			found := []string{}
			for _, item := range result.Items {
				found = append(found, item.Name)
				_, isExtension := slices.BinarySearch(slices.Sorted(slices.Values(extensions)), item.Name)
				if isExtension && (item.Channel != channelID || item.Builtin) || !isExtension && (item.Builtin || item.Domain != strings.SplitN(item.Name, ".", 2)[0]) {
					t.Errorf("names %s = %+v, want its own Channel or plugin package", item.Name, item)
				}
			}
			if len(result.Missing) > 0 || !slices.Equal(slices.Sorted(slices.Values(found)), slices.Sorted(slices.Values(batch))) {
				t.Errorf("names %v returned %v, missing %v", batch, found, result.Missing)
			}
		}
	})
}

var dottedToolRefPattern = regexp.MustCompile(`\b[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*\b`)

func extractReferencedToolIDs(text string) []string {
	seen := map[string]bool{}
	var ids []string
	for _, loc := range dottedToolRefPattern.FindAllStringIndex(text, -1) {
		if loc[0] > 0 && (text[loc[0]-1] == '.' || text[loc[0]-1] == '$') {
			continue
		}
		if loc[1] < len(text) && text[loc[1]] == '.' {
			continue
		}
		id := text[loc[0]:loc[1]]
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// TestAnalyzeSummarySkillToolReferencesExistInCatalog ensures every tool ID mentioned in the built-in
// analyze-summary Skill body is a real registered built-in tool in the assembled catalog.
func TestAnalyzeSummarySkillToolReferencesExistInCatalog(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		catalogIDs := map[string]bool{}
		for _, tool := range assembledBuiltins(t, app) {
			catalogIDs[tool.ID] = true
		}

		req := httptest.NewRequest("GET", "/api/v1/skills/"+url.PathEscape(string(model.SkillAnalyzeSummaryID)), nil)
		req = req.WithContext(auth.LocalContext(req.Context()))
		rec := httptest.NewRecorder()
		app.http.Handler().ServeHTTP(rec, req)
		var skillResp struct {
			Data model.Skill `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &skillResp) != nil {
			t.Fatalf("GET /api/v1/skills/%s: %d %s", model.SkillAnalyzeSummaryID, rec.Code, rec.Body)
		}
		skill := skillResp.Data
		refs := extractReferencedToolIDs(skill.Content)
		if len(refs) == 0 {
			t.Fatalf("expected tool references in %s skill body, found none", model.SkillAnalyzeSummaryID)
		}
		for _, ref := range refs {
			if !catalogIDs[ref] {
				t.Errorf("built-in skill %s references unregistered tool %q", model.SkillAnalyzeSummaryID, ref)
			}
		}
		for _, required := range []string{"directory.search", "identity.get", "doc.search", "analyze.map", "analyze.reduce"} {
			if !slices.Contains(refs, required) {
				t.Errorf("built-in skill %s missing expected tool reference %q (found: %v)", model.SkillAnalyzeSummaryID, required, refs)
			}
		}
	})
}
