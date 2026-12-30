package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	sdk "github.com/vibeidle/morning/pkg/channel"
	sdkmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type catalogAccounts struct {
	principal atomic.Pointer[auth.Principal]
}

func (a *catalogAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	p := a.principal.Load()
	if p == nil || p.Subject != subject {
		return nil, errors.ErrUnauthenticated
	}
	return p, nil
}

func TestCatalogCLIClientMatchesDirectInternalAndChannelCalls(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		const rawInput = "中文\n引号\"反斜杠\\结尾\n"
		var rawWrites atomic.Int64
		if err := registry.Register(agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "fs_apply_patch", Kind: llm.ToolCustom, TimeoutSeconds: 1}, ParseInput: func(text string) error {
			if text != rawInput {
				return errors.ErrInvalidArgument
			}
			return nil
		}, Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
			rawWrites.Add(1)
			return "partial raw receipt", nil
		}}); err != nil {
			t.Fatal(err)
		}
		resources := aiservice.New(store, nil, registry, nil)
		if err := registry.Register(management.SkillEntries(accounts, resources)...); err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, resources, registry, channels)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "catalog-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "fixture-key") }})
		if err != nil {
			t.Fatal(err)
		}
		service := &Service{channels: channels, catalog: catalog, callTimeout: time.Second}
		router := gin.New()
		service.initChannelRouter(router)
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		api.GET("/toolcatalog", service.requireAdmin, service.handleSearchTools)
		api.POST("/call", service.requireAdmin, service.handleCallFunction)
		api.POST("/channels/:channelID/call", service.handleCallTool)
		channels.SetHandler(router)
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)
		client, err := platform.New(server.URL, "synthetic")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true, ExecutionID: "catalog-agent"})
		invoke := func(name string, args jsontext.Value) (string, error) {
			t.Helper()
			target, err := resources.ResolveTool(ctx, base.ToolID(name))
			if err != nil {
				return "", err
			}
			return registry.Execute(ctx, target, args, true, false)
		}
		found, err := client.SearchTools(t.Context(), "save skill", "")
		if err != nil || !strings.Contains(string(found), `"name":"skill.save"`) {
			t.Fatal(string(found), err)
		}
		rawArgs, _ := json.Marshal(rawInput)
		if output, err := client.CallFunction(t.Context(), "fs_apply_patch", rawArgs); err != nil || output != "partial raw receipt" || rawWrites.Load() != 1 {
			t.Fatal(output, err, rawWrites.Load())
		}
		if _, err := client.CallFunction(t.Context(), "fs_apply_patch", jsontext.Value(`{}`)); err == nil || rawWrites.Load() != 1 {
			t.Fatal("invalid raw input executed", err)
		}
		writeArgs := jsontext.Value(`{"op":"create","skillID":"cli_fixture","name":"CLI fixture","content":"Quotes: \"receipt\"\nNew line; $(literal)."}`)
		written, err := client.CallFunction(t.Context(), "skill.save", writeArgs)
		if err != nil {
			t.Fatal(err)
		}
		readArgs := jsontext.Value(`{"skillID":"cli_fixture"}`)
		direct, err := invoke("skill.list", readArgs)
		if err != nil {
			t.Fatal(err)
		}
		read, err := client.CallFunction(t.Context(), "skill.list", readArgs)
		if err != nil || read != direct || written != direct {
			t.Fatalf("internal output mismatch: write=%s read=%s direct=%s err=%v", written, read, direct, err)
		}
		_, directErr := invoke("skill.save", writeArgs)
		_, cliErr := client.CallFunction(t.Context(), "skill.save", writeArgs)
		if !errors.Is(directErr, errors.ErrConflict) || !errors.Is(cliErr, platform.ErrConflict) {
			t.Fatal("duplicate write errors differ", directErr, cliErr)
		}
		source, err := sdk.New(sdk.Config{MorningURL: server.URL, Key: "synthetic", Info: sdkmodel.Info{ChannelType: "catalog", AccountID: "fixture"}})
		if err != nil {
			t.Fatal(err)
		}
		var value atomic.Int64
		for _, readOnly := range []bool{true, false} {
			name, schema := "fixture.read", `{"type":"object","additionalProperties":false}`
			if !readOnly {
				name, schema = "fixture.write", `{"type":"object","properties":{"value":{"type":"integer"}},"required":["value"],"additionalProperties":false}`
			}
			if err := source.Tool(sdkmodel.ToolSpec{Name: name, ReadOnly: readOnly, InputSchema: jsontext.Value(schema), OutputSchema: jsontext.Value(`{"type":"object","properties":{"value":{"type":"integer"}},"required":["value"]}`)}, func(_ context.Context, call *sdk.Call) error {
				if !readOnly {
					var in struct {
						Value int64 `json:"value"`
					}
					if err := json.Unmarshal(call.Arguments, &in); err != nil {
						return err
					}
					value.Store(in.Value)
				}
				return call.JSON(struct {
					Value int64 `json:"value"`
				}{value.Load()})
			}); err != nil {
				t.Fatal(err)
			}
		}
		runTaskSource(t, channels, source)
		channelID := source.ChannelID()
		for _, op := range []struct {
			name string
			args jsontext.Value
		}{{"fixture.write", jsontext.Value(`{"value":17}`)}, {"fixture.read", jsontext.Value(`{}`)}} {
			found, err := client.SearchTools(t.Context(), op.name, channelID)
			if err != nil || !strings.Contains(string(found), `"name":"`+op.name+`","channel":"`+channelID+`"`) || !strings.Contains(string(found), `"outputSchema"`) {
				t.Fatal("Channel discovery", string(found), err)
			}
			viaCLI, err := client.CallChannelFunction(t.Context(), op.name, channelID, op.args)
			if err != nil || viaCLI != `{"value":17}` {
				t.Fatal(viaCLI, err)
			}
			viaAgent, err := catalog.Call(ctx, op.name, channelID, op.args)
			if err != nil || viaAgent != viaCLI {
				t.Fatal("Agent and CLI differ", viaAgent, viaCLI, err)
			}
			body, err := json.Marshal(CallToolReq{Name: op.name, Arguments: op.args})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest("POST", "/api/v1/channels/"+channelID+"/call", strings.NewReader(string(body)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer synthetic")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var envelope struct {
				Data jsontext.Value `json:"data"`
			}
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &envelope) != nil || string(envelope.Data) != viaCLI {
				t.Fatal("direct Channel result differs", response.Code, response.Body.String(), viaCLI)
			}
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", ChannelPermissions: []base.ChannelPermission{{ChannelID: channelID, ReadOnly: true}}})
		if _, err := client.CallFunction(t.Context(), "fs_apply_patch", rawArgs); !errors.Is(err, platform.ErrForbidden) || rawWrites.Load() != 1 {
			t.Fatal("raw permissions not rechecked", err, rawWrites.Load())
		}
		if _, err := client.CallFunction(t.Context(), "channel."+channelID+".fixture.read", jsontext.Value(`{}`)); !errors.Is(err, platform.ErrForbidden) {
			t.Fatal("shared key reached generic call", err)
		}
		if _, err := client.SearchTools(t.Context(), "fixture", ""); !errors.Is(err, platform.ErrForbidden) {
			t.Fatal("shared key reached generic search", err)
		}
		if _, err := client.CallFunction(t.Context(), "execute", jsontext.Value(`{"code":"export default ()=>1"}`)); !errors.Is(err, platform.ErrForbidden) {
			t.Fatal("shared key reached script execution", err)
		}
		if _, err := client.CallFunction(t.Context(), "channel."+channelID+".fixture.write", jsontext.Value(`{"value":99}`)); !errors.Is(err, platform.ErrForbidden) || value.Load() != 17 {
			t.Fatal("revoked write reached source", value.Load(), err)
		}
		if _, err := catalog.Call(ctx, "fixture.write", channelID, jsontext.Value(`{"value":99}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatal("Agent reused revoked grant", err)
		}
		request := httptest.NewRequest("POST", "/api/v1/channels/"+channelID+"/call", strings.NewReader(`{"name":"fixture.write","arguments":{"value":99}}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer synthetic")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != 403 || value.Load() != 17 {
			t.Fatal("direct authority failure differs", response.Code, response.Body.String())
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		for _, raw := range []string{`{"name":"skill.list","args":{"skillID":"cli_fixture"},"management":true}`, `{"name":"skill.list","args":{"skillID":"cli_fixture"},"subject":"local_admin"}`, `{"name":"skill.list","args":{}} {}`} {
			req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer synthetic")
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != 400 {
				t.Fatal("forged or trailing input accepted", res.Code, res.Body.String())
			}
			if got := base.ToolCallID(res.Header().Get("X-Call-ID")); got.Validate() != nil {
				t.Fatalf("expected valid X-Call-ID header on 400 response, got %q", got)
			}
		}

		okReq := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(`{"name":"skill.list","args":{}}`))
		okReq.Header.Set("Content-Type", "application/json")
		okReq.Header.Set("Authorization", "Bearer synthetic")
		okRes := httptest.NewRecorder()
		router.ServeHTTP(okRes, okReq)
		if okRes.Code != 200 {
			t.Fatalf("expected 200 for skill.list, got %d body=%s", okRes.Code, okRes.Body.String())
		}
		if got := base.ToolCallID(okRes.Header().Get("X-Call-ID")); got.Validate() != nil {
			t.Fatalf("expected valid generated X-Call-ID header on 200 response, got %q", got)
		}

		customCallID := base.NewToolCallID()
		echoReq := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(`{"name":"skill.list","args":{}}`))
		echoReq.Header.Set("Content-Type", "application/json")
		echoReq.Header.Set("Authorization", "Bearer synthetic")
		echoReq.Header.Set("X-Call-ID", string(customCallID))
		echoRes := httptest.NewRecorder()
		router.ServeHTTP(echoRes, echoReq)
		if echoRes.Code != 200 || echoRes.Header().Get("X-Call-ID") != string(customCallID) {
			t.Fatalf("expected echoed X-Call-ID=%s on 200, got status=%d header=%q", customCallID, echoRes.Code, echoRes.Header().Get("X-Call-ID"))
		}

		badCallIDReq := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(`{"name":"skill.list","args":{}}`))
		badCallIDReq.Header.Set("Content-Type", "application/json")
		badCallIDReq.Header.Set("Authorization", "Bearer synthetic")
		badCallIDReq.Header.Set("X-Call-ID", "not-a-valid-call-id")
		badCallIDRes := httptest.NewRecorder()
		router.ServeHTTP(badCallIDRes, badCallIDReq)
		if badCallIDRes.Code != 400 {
			t.Fatalf("expected 400 for invalid X-Call-ID, got %d body=%s", badCallIDRes.Code, badCallIDRes.Body.String())
		}
	})
}

func TestChannelDomainErrorPassthroughAndChatRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &catalogAccounts{}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		resources := aiservice.New(store, nil, registry, nil)
		catalog := management.NewCatalog(accounts, resources, registry, channels)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "err-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) { return accounts.Get(ctx, "fixture-key") }})
		if err != nil {
			t.Fatal(err)
		}
		service := &Service{channels: channels, catalog: catalog, callTimeout: time.Second}
		router := gin.New()
		service.initChannelRouter(router)
		api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
		api.POST("/call", service.requireAdmin, service.handleCallFunction)
		api.POST("/channels/:channelID/call", service.handleCallTool)
		channels.SetHandler(router)
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)

		source, err := sdk.New(sdk.Config{MorningURL: server.URL, Key: "synthetic", Info: sdkmodel.Info{ChannelType: "errproto", AccountID: "fixture"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Tool(sdkmodel.ToolSpec{Name: "media.inspect", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object","properties":{"mode":{"type":"string"}},"required":["mode"],"additionalProperties":false}`)}, func(_ context.Context, call *sdk.Call) error {
			var in struct {
				Mode string `json:"mode"`
			}
			if err := json.Unmarshal(call.Arguments, &in); err != nil {
				return err
			}
			switch in.Mode {
			case "403":
				return sdk.WithErrorMeta(errors.ErrPermissionDenied.New("需要特权模式才能在线获取媒体"), "source.privilege_required", "请以提权模式重启后重试。")
			case "404":
				return sdk.WithErrorMeta(errors.ErrNotFound.New("未找到对应清晰度"), "source.spec_not_found", "请先查询可用清晰度列表。")
			case "503":
				return sdk.WithErrorMeta(sdk.ActionRequired("账号已离线，请扫码登录"), "source.login_required", "打开客户端完成扫码验证。")
			case "500":
				return call.Fail(errors.ErrInternal.New("secret internal db password"), map[string]any{"secret": "leak", "errorCode": "internal.leak"})
			case "1404":
				return call.Fail(sdk.ToolNotFound(), map[string]any{"secret": "leak"})
			default:
				return call.JSON(map[string]any{"ok": true})
			}
		}); err != nil {
			t.Fatal(err)
		}
		runTaskSource(t, channels, source)
		channelID := source.ChannelID()
		const toolName = "media.inspect"

		post := func(path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer synthetic")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}

		for _, tc := range []struct {
			mode     string
			status   int
			wantMsg  string
			wantCode string
			wantHint string
			wantRsn  string
		}{
			{"403", 403, "需要特权模式才能在线获取媒体", "source.privilege_required", "请以提权模式重启后重试。", ""},
			{"404", 404, "未找到对应清晰度", "source.spec_not_found", "请先查询可用清晰度列表。", ""},
			{"503", 503, "账号已离线，请扫码登录", "source.login_required", "打开客户端完成扫码验证。", "action_required"},
		} {
			rec := post("/api/v1/channels/"+channelID+"/call", `{"name":"media.inspect","arguments":{"mode":"`+tc.mode+`"}}`)
			if rec.Code != tc.status {
				t.Fatalf("mode=%s direct status=%d body=%s", tc.mode, rec.Code, rec.Body.String())
			}
			var env struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Data    map[string]any `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if env.Message != tc.wantMsg || env.Data["errorCode"] != tc.wantCode || env.Data["hint"] != tc.wantHint {
				t.Fatalf("mode=%s envelope=%+v", tc.mode, env)
			}
			if tc.wantRsn != "" && env.Data["reason"] != tc.wantRsn {
				t.Fatalf("mode=%s reason=%v want %s", tc.mode, env.Data["reason"], tc.wantRsn)
			}
			callRec := post("/api/v1/call", `{"name":"`+toolName+`","channel":"`+channelID+`","args":{"mode":"`+tc.mode+`"}}`)
			if callRec.Code != tc.status || !strings.Contains(callRec.Body.String(), tc.wantMsg) || strings.Contains(callRec.Body.String(), `"errorCode"`) {
				t.Fatalf("mode=%s /api/v1/call status=%d body=%s", tc.mode, callRec.Code, callRec.Body.String())
			}
		}

		for _, mode := range []string{"500", "1404"} {
			rec := post("/api/v1/channels/"+channelID+"/call", `{"name":"media.inspect","arguments":{"mode":"`+mode+`"}}`)
			if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "leak") {
				t.Fatalf("mode=%s leaked secret: %s", mode, rec.Body.String())
			}
		}

		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true, ExecutionID: "chat-session"})
		for _, mode := range []string{"403", "404", "503"} {
			out, callErr := catalog.Call(ctx, toolName, channelID, jsontext.Value(`{"mode":"`+mode+`"}`))
			if out != "" || !agenttool.IsCorrectable(callErr) {
				t.Fatalf("mode=%s read-only remote error not correctable: out=%q err=%v", mode, out, callErr)
			}
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: false})
		_, localErr := catalog.Call(ctx, toolName, channelID, jsontext.Value(`{"mode":"403"}`))
		if !errors.Is(localErr, errors.ErrPermissionDenied) || agenttool.IsCorrectable(localErr) {
			t.Fatalf("local permission denial became correctable: %v", localErr)
		}
	})
}

func TestCallFunctionWriteTimeout(t *testing.T) {
	t.Parallel()
	service := &Service{}
	if got := service.callFunctionWriteTimeout("execute", ""); got != executeCallWriteTimeout {
		t.Fatalf("execute write timeout = %v, want %v", got, executeCallWriteTimeout)
	}
	if got := service.callFunctionWriteTimeout("local-sample.add", ""); got != executeCallWriteTimeout {
		t.Fatalf("plugin tool write timeout = %v, want %v", got, executeCallWriteTimeout)
	}
	if got := service.callFunctionWriteTimeout("mcp.kb.slow_op", ""); got < 615*time.Second {
		t.Fatalf("mcp tool write timeout = %v, want >= %v", got, 615*time.Second)
	}
	if got := service.callFunctionWriteTimeout("mcp.kb.nested.op", ""); got < 615*time.Second {
		t.Fatalf("nested mcp tool write timeout = %v, want >= %v", got, 615*time.Second)
	}
	if got := service.callFunctionWriteTimeout("mcp.list", ""); got >= 615*time.Second {
		t.Fatalf("builtin mcp.list write timeout = %v, want < %v", got, 615*time.Second)
	}
}
