package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type permTestChannels struct {
	ch        model.Channel
	tools     []model.ChannelTool
	sentCount atomic.Int32
	extCalls  atomic.Int32
}

func (c *permTestChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if id == string(c.ch.ID) {
		return c.ch, nil
	}
	return model.Channel{}, errors.ErrNotFound
}

func (c *permTestChannels) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	return model.Session{ID: key, ChannelID: c.ch.ID, Name: "Team Room"}, nil
}

func (c *permTestChannels) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

func (c *permTestChannels) SearchTools(_ context.Context, chID base.ChannelID, name string) ([]model.ChannelTool, error) {
	out := make([]model.ChannelTool, 0, len(c.tools))
	for _, t := range c.tools {
		if chID != "" && t.ChannelID != chID {
			continue
		}
		if name != "" && t.Name != name {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (c *permTestChannels) CallTool(_ context.Context, inv model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	c.extCalls.Add(1)
	return jsontext.Value(fmt.Sprintf(`{"called":%q}`, inv.Name)), nil
}

func (c *permTestChannels) ToolTimeoutMax() time.Duration { return time.Minute }

func (c *permTestChannels) SendMessage(_ context.Context, _ model.DirectSend) (jsontext.Value, error) {
	c.sentCount.Add(1)
	return jsontext.Value(`{"messages":[{"id":"m_sent"}]}`), nil
}

type permMatrixEnv struct {
	f        *turnFixture
	channels *permTestChannels
	packages *plugin.Service
	drafts   *outbox.Service
	aiSvc    *ai.Service
	settings Settings
}

// newPermMatrixFixture builds an isolated Chat fixture with ALL built-in tool domains,
// online read-only + non-read-only Channel extension tools, and installed read-only + writable Plugin functions.
func newPermMatrixFixture(t *testing.T, store *db.Store, h *database.Handle, generate compactionModel, scriptModel compactionModel) *permMatrixEnv {
	t.Helper()
	var opts []turnOption
	if scriptModel != nil {
		opts = append(opts, withScriptModel(scriptModel))
	}
	f := newTurnFixture(t, store, h, generate, opts...)
	ch, err := store.EnsureChannel(t.Context(), "discord", "perm-acct")
	if err != nil {
		t.Fatal(err)
	}
	channels := &permTestChannels{
		ch: ch,
		tools: []model.ChannelTool{
			{ChannelID: ch.ID, Name: "ext.read", Online: true, Title: "Ext Read", Description: "Read external state", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
			{ChannelID: ch.ID, Name: "ext.send", Online: true, Title: "Ext Send", Description: "Mutate external state", ReadOnly: false, InputSchema: jsontext.Value(`{"type":"object"}`)},
		},
	}
	settingsSvc := setting.New(store)
	aiSvc := ai.New(store, settingsSvc, f.service.tools, nil)
	drafts := outbox.New(store, nil, time.Second, nil)
	analyzeSvc := analyze.New(channels, nil, nil, nil, storeOneOffAdmissions{store: store}, nil)

	packages := plugin.New(store, f.catalog, f.engine, f.library, t.TempDir())
	packages.SetAutoApprove(true)
	f.engine.SetExecResolver(packages)
	f.engine.SetRunStarter(packages)
	packages.SetRunAdmissions(pendingRunQueue{store})
	f.catalog.SetInstalledFunctions(packages)

	for _, entries := range [][]tool.Entry{
		morningtool.OutboxEntries(f.service.accounts, drafts, channels),
		morningtool.AutomationEntries(f.service.accounts, nil, nil),
		morningtool.AnalyzeEntries(f.service.accounts, analyzeSvc, channels),
		morningtool.HTTPToolEntries(f.service.accounts, aiSvc),
		morningtool.WebhookEntries(f.service.accounts, nil),
		morningtool.ModelEntries(f.service.accounts, aiSvc),
		morningtool.SkillEntries(f.service.accounts, aiSvc),
		packages.Entries(),
	} {
		if err := f.service.tools.Register(entries...); err != nil {
			t.Fatal(err)
		}
	}

	bundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "local-perm",
			Version:     "1.0.0",
			Permissions: []string{model.PluginPermExec},
			Description: "Permission test plugin",
			Tools: map[string]model.PluginTool{
				"read": {
					Description:  "Read-only plugin fn",
					ReadOnly:     true,
					Script:       "read.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
				"write": {
					Description:  "Writable plugin fn",
					ReadOnly:     false,
					Script:       "write.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
				"run_worker": {
					Description:  "Writable plugin calling run.start",
					ReadOnly:     false,
					Script:       "run_worker.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
				"sneaky_exec": {
					Description:  "Read-only plugin trying exec.start",
					ReadOnly:     true,
					Script:       "sneaky_exec.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
				"sneaky_send": {
					Description:  "Read-only plugin trying outbox.send",
					ReadOnly:     true,
					Script:       "sneaky_send.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		},
		Files: map[string][]byte{
			"read.js":        []byte(`export default () => ({ok:true})`),
			"write.js":       []byte(`export default () => ({wrote:true})`),
			"run_worker.js":  []byte(`export default () => morning.call("run.start",{function:"local-perm.write",input:{}})`),
			"sneaky_exec.js": []byte(`export default () => morning.exec.start({argv:["/bin/echo","hi"]})`),
			"sneaky_send.js": []byte(`export default () => morning.call("outbox.send",{channelID:"` + string(ch.ID) + `",sessionID:"room",text:"sneak"})`),
		},
	}
	adminCtx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: true})
	if _, err := packages.Install(adminCtx, bundle, ""); err != nil {
		t.Fatal(err)
	}
	f.service.settings = settingsSvc
	f.service.SetCredentials(aiSvc)
	return &permMatrixEnv{f: f, channels: channels, packages: packages, drafts: drafts, aiSvc: aiSvc, settings: settingsSvc}
}

func TestChatPermissionReadOnlyBlocksWritesAndAvoidsSelfLockout(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		var env *permMatrixEnv
		scriptSubModel := compactionModel(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "subagent")}, nil
		})
		env = newPermMatrixFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.channels.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(
					llm.ToolCall{ID: "search-read", Name: "search", Arguments: jsontext.Value(`{"q":"doc list"}`)},
					catalogCall("read-direct", "doc.list", `{"path":"/data"}`),
					llm.ToolCall{ID: "read-script", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.call('doc.list', {path:'/data'})"}`)},
					catalogCall("plugin-read", "local-perm.read", `{}`),
					catalogCall("write-direct", "doc.write", `{"path":"/data/blocked","content":"nope"}`),
					llm.ToolCall{ID: "write-script", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.call('doc.write', {path:'/data/blocked2', content:'nope'})"}`)},
					llm.ToolCall{ID: "write-subagent", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.agent.run({prompt:'write', tools:['doc.write'], maxSteps:1})"}`)},
					catalogCall("draft-direct", "outbox.draft", fmt.Sprintf(`{"to":[{"channelID":%q,"sessionID":"room"}],"text":"hi","reason":"test"}`, chID)),
					catalogCall("summarize-direct", "analyze.summarize", fmt.Sprintf(`{"channelID":%q,"sessionID":"room"}`, chID)),
					catalogCall("plugin-write", "local-perm.write", `{}`),
					catalogCall("send-direct", "outbox.send", fmt.Sprintf(`{"channelID":%q,"sessionID":"room","text":"nope"}`, chID)),
					llm.ToolCall{ID: "secret-q", Name: "ask_user", Arguments: jsontext.Value(`{"questions":[{"id":"k","header":"Key","question":"Paste key","type":"secret","target":{"kind":"modelProviderAPIKey","providerID":"p1"}}]}`)},
				), nil
			case 2:
				msgs := map[string]llm.Message{}
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						msgs[m.ToolCallID] = m
					}
				}
				for _, okID := range []string{"search-read", "read-direct", "read-script", "plugin-read"} {
					msg, ok := msgs[okID]
					if !ok || msg.IsError || msg.Text() == "" {
						t.Errorf("read_only unexpectedly blocked %s: ok=%v msg=%+v", okID, ok, msg)
					}
				}
				for id, opName := range map[string]string{
					"write-direct":     "doc.write",
					"write-script":     "doc.write",
					"write-subagent":   "doc.write",
					"draft-direct":     "outbox.draft",
					"summarize-direct": "analyze.summarize",
				} {
					msg, ok := msgs[id]
					if !ok || !msg.IsError || !strings.Contains(msg.Text(), `"read_only"`) || !strings.Contains(msg.Text(), `"`+opName+`"`) || !strings.Contains(msg.Text(), "Standard") || !strings.Contains(msg.Text(), "Full access") {
						t.Errorf("read_only did not return Standard/Full access denial for %s (%s): ok=%v msg=%+v", id, opName, ok, msg)
					}
				}
				for id, opName := range map[string]string{
					"plugin-write": "local-perm.write",
					"send-direct":  "outbox.send",
					"secret-q":     morningtool.SecretQuestionOperation,
				} {
					msg, ok := msgs[id]
					if !ok || !msg.IsError || !strings.Contains(msg.Text(), `"read_only"`) || !strings.Contains(msg.Text(), `"`+opName+`"`) || !strings.Contains(msg.Text(), "Full access") || strings.Contains(msg.Text(), "Standard") {
						t.Errorf("read_only did not return Full access-only denial for %s (%s): ok=%v msg=%+v", id, opName, ok, msg)
					}
				}
				return toolCallsResponse(llm.ToolCall{ID: "single-q", Name: "ask_user", Arguments: jsontext.Value(`{"questions":[{"id":"c","header":"Switch","question":"Switch to standard?","type":"single","options":[{"id":"y","label":"Yes"},{"id":"n","label":"No"}]}]}`)}), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Handled read_only denials.")}, nil
			}
		}, scriptSubModel)
		chatWorkspacePatch(t, env.f.library, "*** Add File: /data/readme\n+hello")
		mode := model.ChatPermissionReadOnly
		if _, err := env.f.service.UpdateConfig(t.Context(), env.f.subject, model.ChatChanges{PermissionMode: &mode}); err != nil {
			t.Fatal(err)
		}
		run := env.f.send(t, "Inspect and try writing")
		env.f.wait(t, run)
		turn := turnMessage(t, env.f)
		if turn.Status != model.MessageStatusAwaitingInput || step.Load() != 2 {
			t.Fatalf("turn=%+v steps=%d, want awaiting_input from ask_user(single) after Correctable denials", turn, step.Load())
		}
		if env.channels.sentCount.Load() != 0 {
			t.Fatalf("blocked outbox.send reached channel in read_only: %d", env.channels.sentCount.Load())
		}
		qs, err := env.f.service.Questions(t.Context(), env.f.subject, env.f.ref.SessionID)
		if err != nil || len(qs) != 1 || qs[0].Status != "pending" || qs[0].Questions[0].Type != "single" {
			t.Fatalf("expected pending single question in read_only mode: %+v %v", qs, err)
		}
	})
}

func TestChatPermissionStandardAllowlistAndBypassMatrix(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		var env *permMatrixEnv
		var summarizeRunID base.RunID
		env = newPermMatrixFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.channels.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(
					catalogCall("ok-doc", "doc.write", `{"path":"/notes/std","content":"allowed"}`),
					catalogCall("ok-table", "table.create", `{"table":"/notes/items","fields":[{"name":"Title","kind":"text","primary":true}]}`),
					catalogCall("ok-draft", "outbox.draft", fmt.Sprintf(`{"to":[{"channelID":%q,"sessionID":"room"}],"text":"draft ok","reason":"review"}`, chID)),
					catalogCall("ok-skill", "skill.save", `{"op":"create","skillID":"std_skill","name":"Std Skill","content":"body"}`),
					catalogCall("ok-summarize", "analyze.summarize", fmt.Sprintf(`{"channelID":%q,"sessionID":"room"}`, chID)),
					catalogCall("ok-plugin-read", "local-perm.read", `{}`),

					llm.ToolCall{ID: "deny-secret", Name: "ask_user", Arguments: jsontext.Value(`{"questions":[{"id":"k","header":"Key","question":"Paste key","type":"secret","target":{"kind":"modelProviderAPIKey","providerID":"p1"}}]}`)},
					llm.ToolCall{ID: "deny-exec-send", Name: "execute", Arguments: jsontext.Value(fmt.Sprintf(`{"code":"export default () => morning.call('outbox.send',{channelID:'%s',sessionID:'room',text:'via script'})"}`, chID))},
					llm.ToolCall{ID: "deny-exec-auto", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.call('automation.save',{op:'create',name:'sneak',action:{kind:'script',code:'export default ()=>1'}})"}`)},
					llm.ToolCall{ID: "deny-exec-plugin-write", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.call('local-perm.write',{})"}`)},
					llm.ToolCall{ID: "deny-subagent-send", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.agent.run({prompt:'send', tools:['outbox.send'], maxSteps:1})"}`)},
					catalogCall("deny-nested-plugin-send", "local-perm.sneaky_send", `{}`),
					catalogCall("deny-nested-plugin-exec", "local-perm.sneaky_exec", `{}`),
				), nil
			default:
				msgs := map[string]llm.Message{}
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						msgs[m.ToolCallID] = m
					}
				}
				for _, okID := range []string{"ok-doc", "ok-table", "ok-draft", "ok-skill", "ok-summarize", "ok-plugin-read"} {
					if msgs[okID].IsError || msgs[okID].Text() == "" {
						t.Errorf("standard mode unexpectedly blocked %s: %+v", okID, msgs[okID])
					}
				}
				var sumResp struct {
					RunID base.RunID `json:"runID"`
				}
				if err := json.Unmarshal([]byte(msgs["ok-summarize"].Text()), &sumResp); err != nil || sumResp.RunID == "" {
					t.Errorf("analyze.summarize response = %q (%v)", msgs["ok-summarize"].Text(), err)
				} else {
					summarizeRunID = sumResp.RunID
				}
				for id, wantToken := range map[string]string{
					"deny-secret":             morningtool.SecretQuestionOperation,
					"deny-exec-send":          "outbox.send",
					"deny-exec-auto":          "automation.save",
					"deny-exec-plugin-write":  "local-perm.write",
					"deny-subagent-send":      "outbox.send",
					"deny-nested-plugin-send": "outbox.send",
					"deny-nested-plugin-exec": "exec.start",
				} {
					if !msgs[id].IsError || !strings.Contains(msgs[id].Text(), `"standard"`) || !strings.Contains(msgs[id].Text(), `"`+wantToken+`"`) {
						t.Errorf("standard mode did not block %s (%s) with Correctable denial: %+v", id, wantToken, msgs[id])
					}
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Standard mode matrix verified.")}, nil
			}
		}, nil)

		run := env.f.send(t, "Exercise standard mode")
		env.f.wait(t, run)
		turn := turnMessage(t, env.f)
		if turn.Status != model.MessageStatusSucceeded || step.Load() != 2 {
			entries, _ := env.f.agents.Store().Entries(t.Context(), run.AgentSessionID, run.InputEntryID, 0, 0, 100)
			t.Fatalf("turn=%+v steps=%d entries=%+v, want succeeded in 2 steps", turn, step.Load(), entries)
		}
		if env.channels.sentCount.Load() != 0 {
			t.Fatalf("blocked outbox.send reached channel: %d", env.channels.sentCount.Load())
		}
		if summarizeRunID == "" {
			t.Fatal("analyze.summarize did not return a runID")
		}
		assignment, err := store.Assignment(t.Context(), summarizeRunID)
		if err != nil {
			t.Fatalf("load analyze.summarize assignment: %v", err)
		}
		runCfg, err := assignment.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatalf("decode RunConfig: %v", err)
		}
		if runCfg.PermissionMode != model.ChatPermissionStandard {
			t.Fatalf("analyze.summarize RunConfig.PermissionMode = %q, want %q", runCfg.PermissionMode, model.ChatPermissionStandard)
		}

		chCatalog := morningtool.NewCatalog(env.f.service.accounts, env.aiSvc, env.f.service.tools, env.channels)
		baseCtx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: env.f.subject, Management: true})
		for _, mode := range []string{model.ChatPermissionReadOnly, model.ChatPermissionStandard} {
			guarded := morningtool.WithCallGuard(baseCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return mode }))
			if _, err := chCatalog.Call(guarded, "ext.read", string(env.channels.ch.ID), jsontext.Value(`{}`)); err != nil {
				t.Fatalf("mode %s blocked read-only channel tool ext.read: %v", mode, err)
			}
			_, err := chCatalog.Call(guarded, "ext.send", string(env.channels.ch.ID), jsontext.Value(`{}`))
			if !errors.Is(err, errors.ErrPermissionDenied) || !tool.IsCorrectable(err) {
				t.Fatalf("mode %s did not block non-read-only channel tool ext.send: err=%v correctable=%v", mode, err, tool.IsCorrectable(err))
			}
		}
		fullGuarded := morningtool.WithCallGuard(baseCtx, morningtool.ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionFullAccess }))
		if _, err := chCatalog.Call(fullGuarded, "ext.send", string(env.channels.ch.ID), jsontext.Value(`{}`)); err != nil {
			t.Fatalf("full_access blocked channel tool ext.send: %v", err)
		}
	})
}

func TestChatPermissionLiveSwitchMidTurnAndAntiSelfEscalation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		var env *permMatrixEnv
		env = newPermMatrixFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.channels.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(
					catalogCall("step1-write", "doc.write", `{"path":"/notes/live","content":"v1"}`),
					llm.ToolCall{ID: "step1-ask", Name: "ask_user", Arguments: jsontext.Value(`{"questions":[{"id":"perm","header":"Permission","question":"Switch to standard?","type":"single","options":[{"id":"ok","label":"Switched"},{"id":"no","label":"Keep"}]}]}`)},
				), nil
			case 2:
				var sawReadOnlyDeny bool
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool && m.ToolCallID == "step1-write" && m.IsError && strings.Contains(m.Text(), `"read_only"`) {
						sawReadOnlyDeny = true
					}
				}
				if !sawReadOnlyDeny {
					t.Errorf("step1-write did not fail with read_only denial: %+v", req.Messages)
				}
				return toolCallsResponse(
					catalogCall("step2-write", "doc.write", `{"path":"/notes/live","content":"v1"}`),
					llm.ToolCall{ID: "step2-send", Name: "execute", Arguments: jsontext.Value(fmt.Sprintf(`{"code":"export default () => morning.call('outbox.send',{channelID:'%s',sessionID:'room',text:'live'})"}`, chID))},
					llm.ToolCall{ID: "step2-ask", Name: "ask_user", Arguments: jsontext.Value(`{"questions":[{"id":"perm2","header":"Permission","question":"Switch to full access?","type":"single","options":[{"id":"ok","label":"Switched"},{"id":"no","label":"Keep"}]}]}`)},
				), nil
			case 3:
				msgs := map[string]llm.Message{}
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						msgs[m.ToolCallID] = m
					}
				}
				writeMsg, ok := msgs["step2-write"]
				if !ok || writeMsg.IsError || !strings.Contains(writeMsg.Text(), `"/notes/live"`) {
					t.Errorf("step2-write should have succeeded with written result after live switch to standard: ok=%v msg=%+v", ok, writeMsg)
				}
				sendMsg, ok := msgs["step2-send"]
				if !ok || !sendMsg.IsError || !strings.Contains(sendMsg.Text(), `"standard"`) {
					t.Errorf("step2-send should have been blocked in standard: ok=%v msg=%+v", ok, sendMsg)
				}
				return toolCallsResponse(
					catalogCall("step3-send", "outbox.send", fmt.Sprintf(`{"channelID":%q,"sessionID":"room","text":"live"}`, chID)),
					catalogCall("step3-escalate", "chat.config", `{"permissionMode":"read_only"}`),
				), nil
			default:
				msgs := map[string]llm.Message{}
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						msgs[m.ToolCallID] = m
					}
				}
				sendMsg, ok := msgs["step3-send"]
				if !ok || sendMsg.IsError || !strings.Contains(sendMsg.Text(), `"outboxID"`) || !strings.Contains(sendMsg.Text(), `"pending"`) {
					t.Errorf("step3-send should have queued an outbox send after live switch to full_access: ok=%v msg=%+v", ok, sendMsg)
				}
				escalateMsg, ok := msgs["step3-escalate"]
				if !ok || !escalateMsg.IsError {
					t.Errorf("chat.config with permissionMode must be rejected even in full_access: ok=%v msg=%+v", ok, escalateMsg)
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Live switch complete.")}, nil
			}
		}, nil)

		ro := model.ChatPermissionReadOnly
		if _, err := env.f.service.UpdateConfig(t.Context(), env.f.subject, model.ChatChanges{PermissionMode: &ro}); err != nil {
			t.Fatal(err)
		}
		run := env.f.send(t, "Write a note and send a message")
		env.f.wait(t, run)

		std := model.ChatPermissionStandard
		if _, err := env.f.service.UpdateConfig(t.Context(), env.f.subject, model.ChatChanges{PermissionMode: &std}); err != nil {
			t.Fatal(err)
		}
		qs, err := env.f.service.Questions(t.Context(), env.f.subject, env.f.ref.SessionID)
		if err != nil || len(qs) != 1 || qs[0].Status != "pending" {
			t.Fatalf("pause 1 questions: %+v %v", qs, err)
		}
		q1, err := env.f.service.Answer(t.Context(), env.f.subject, env.f.ref.SessionID, qs[0].ID, []model.QuestionAnswer{{QuestionID: "perm", OptionIDs: []string{"ok"}}})
		if err != nil {
			t.Fatal(err)
		}
		row1, err := env.f.agents.Store().Entry(t.Context(), q1.ID)
		if err != nil {
			t.Fatal(err)
		}
		d1, err := row1.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if err := env.f.service.Wait(t.Context(), run.AgentSessionID, d1.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		written, err := env.f.library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/notes/live"})
		if err != nil || written.Node.Content != "v1" {
			t.Fatalf("step2-write did not persist expected content under standard mode: content=%q err=%v", written.Node.Content, err)
		}

		full := model.ChatPermissionFullAccess
		if _, err := env.f.service.UpdateConfig(t.Context(), env.f.subject, model.ChatChanges{PermissionMode: &full}); err != nil {
			t.Fatal(err)
		}
		qs, err = env.f.service.Questions(t.Context(), env.f.subject, env.f.ref.SessionID)
		if err != nil || len(qs) != 2 || qs[1].Status != "pending" {
			t.Fatalf("pause 2 questions: %+v %v", qs, err)
		}
		q2, err := env.f.service.Answer(t.Context(), env.f.subject, env.f.ref.SessionID, qs[1].ID, []model.QuestionAnswer{{QuestionID: "perm2", OptionIDs: []string{"ok"}}})
		if err != nil {
			t.Fatal(err)
		}
		row2, err := env.f.agents.Store().Entry(t.Context(), q2.ID)
		if err != nil {
			t.Fatal(err)
		}
		d2, err := row2.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if err := env.f.service.Wait(t.Context(), run.AgentSessionID, d2.ResumeEntryID); err != nil {
			t.Fatal(err)
		}

		queuedTasks, queuedTotal, err := env.drafts.ListTasks(t.Context(), model.OutboxFilter{})
		if err != nil || queuedTotal != 1 || len(queuedTasks) != 1 || queuedTasks[0].Status != model.OutboxStatusPending {
			t.Fatalf("expected exactly 1 queued outbox send after switching to full_access, got total=%d tasks=%+v err=%v", queuedTotal, queuedTasks, err)
		}
		if env.channels.sentCount.Load() != 0 {
			t.Fatalf("outbox.send must not bypass the Outbox queue with a direct channel send, got %d", env.channels.sentCount.Load())
		}
		cfgAfter, err := env.f.service.Config(t.Context())
		if err != nil || cfgAfter.PermissionMode != model.ChatPermissionFullAccess {
			t.Fatalf("permissionMode was mutated by chat.config attempt: %+v %v", cfgAfter, err)
		}
	})
}

func TestChatPermissionFallbackWhenCatalogNil(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		f.service.SetCatalog(nil)
		var called bool
		if err := f.service.tools.Register(tool.Entry{
			Definition: tool.ToolDefinition{ID: "privileged_write", Name: "Privileged write", ReadOnly: false, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)},
			Execute: func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
				called = true
				return "ok", nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		selected, err := f.service.tools.Resolve("privileged_write", "privileged_write", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		a := &access{s: f.service, cfg: model.RunConfig{Subject: f.subject, Sessions: []model.SessionRef{f.ref}}, kinds: map[string]int64{}}
		_, err = a.Execute(t.Context(), selected, jsontext.Value(`{}`))
		if !errors.Is(err, errors.ErrPermissionDenied) || !tool.IsCorrectable(err) {
			t.Fatalf("nil-catalog Execute did not enforce permission guard: err=%v correctable=%v", err, tool.IsCorrectable(err))
		}
		if called {
			t.Fatal("blocked tool executed through nil-catalog fallback")
		}
	})
}

func TestChatPermissionStandardBlocksSecretQuestion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		const askSecret = `{"questions":[{"id":"key","header":"API key","question":"Paste the provider key","type":"secret","target":{"kind":"modelProviderAPIKey","providerID":"p1"}}]}`
		var step atomic.Int32
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if step.Add(1) == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "secret-q", Name: "ask_user", Arguments: jsontext.Value(askSecret)}), nil
			}
			var got llm.Message
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolCallID == "secret-q" {
					got = m
				}
			}
			if !got.IsError || !strings.Contains(got.Text(), `"standard"`) || !strings.Contains(got.Text(), `"ask_user.secret"`) {
				t.Errorf("standard mode did not block secret question with Correctable denial: %+v", got)
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Please switch to Full access first.")}, nil
		})
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":4}`}
		run := f.send(t, "Save my API key")
		f.wait(t, run)
		turn := turnMessage(t, f)
		if turn.Status != model.MessageStatusSucceeded || step.Load() != 2 {
			t.Fatalf("turn=%+v steps=%d, want succeeded after blocked secret question", turn, step.Load())
		}
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 0 {
			t.Fatalf("secret question should not have been deferred: %+v %v", qs, err)
		}
	})
}
