package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPluginCommandsUseCatalogBundle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := `{"name":"local-todo","version":"1.0.0","description":"Todo","tools":{"add":{"description":"Add","script":"add.js","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"readOnly":false}}}`
	code := []byte("export default input => input\n")
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "add.js"), code, 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
			Args struct {
				Op     string             `json:"op"`
				Bundle model.PluginBundle `json:"bundle"`
			} `json:"args"`
		}
		if err := json.UnmarshalRead(r.Body, &in, json.RejectUnknownMembers(true)); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/api/v1/call" || in.Name != "plugin.install" || in.Args.Op != "install" || in.Args.Bundle.Manifest.Name != "local-todo" || !bytes.Equal(in.Args.Bundle.Files["add.js"], code) {
			t.Errorf("CLI changed installation input: %+v", in)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, struct {
			Code string `json:"code"`
			Data struct {
				Output jsontext.Value `json:"output"`
			} `json:"data"`
		}{Code: "ok", Data: struct {
			Output jsontext.Value `json:"output"`
		}{Output: jsontext.Value(`"installed"`)}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	command := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
	var out bytes.Buffer
	command.SetOut(&out)
	command.SetArgs([]string{"install", dir})
	if err := command.ExecuteContext(t.Context()); err != nil || strings.TrimSpace(out.String()) != "installed" {
		t.Fatalf("CLI: %s %v", out.String(), err)
	}
}

func TestPluginSourceCommands(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		args []string
		name string
		body string
	}{
		{[]string{"install", "github:acme/tools#main"}, "plugin.install", `{"op":"install","source":"github:acme/tools#main"}`},
		{[]string{"install", "npm:@acme/sample"}, "plugin.install", `{"op":"install","source":"npm:@acme/sample"}`},
		{[]string{"install", "https://github.com/acme/tools"}, "plugin.install", `{"op":"install","source":"https://github.com/acme/tools"}`},
		{[]string{"validate", "npm:@acme/sample"}, "plugin.install", `{"op":"validate","source":"npm:@acme/sample"}`},
		{[]string{"list"}, "plugin.list", `{"kind":"plugins"}`},
		{[]string{"check-updates"}, "plugin.list", `{"kind":"updates"}`},
		{[]string{"update", "local-sample"}, "plugin.install", `{"op":"update","names":["local-sample"]}`},
		{[]string{"update", "local-sample", "local-other"}, "plugin.install", `{"op":"update","names":["local-sample","local-other"]}`},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in struct {
					Name string         `json:"name"`
					Args jsontext.Value `json:"args"`
				}
				if err := json.UnmarshalRead(r.Body, &in); err != nil || r.Method != "POST" || r.URL.Path != "/api/v1/call" || in.Name != test.name || string(in.Args) != test.body {
					t.Errorf("catalog request: %s %s %+v %v", r.Method, r.URL.Path, in, err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"confirmed response"}}`))
			}))
			defer server.Close()
			var out bytes.Buffer
			command := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
			command.SetOut(&out)
			command.SetArgs(test.args)
			if err := command.ExecuteContext(t.Context()); err != nil || strings.TrimSpace(out.String()) != "confirmed response" {
				t.Fatalf("CLI: %s %v", out.String(), err)
			}
		})
	}
	for _, args := range [][]string{{"update"}, {"update", "local-sample=" + strings.Repeat("a", 64)}} {
		command := pluginCommands(func() (*platform.Client, error) { t.Fatal("invalid update connected"); return nil, nil })
		command.SetArgs(args)
		if err := command.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("invalid update accepted: %v", args)
		}
	}
}

func TestPluginConfigCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		name string
		body string
	}{
		{[]string{"config", "local-sample"}, "plugin.list", `{"kind":"config","name":"local-sample"}`},
		{[]string{"config", "local-sample", `{"endpoint":"http://custom"}`}, "plugin.configure", `{"name":"local-sample","config":{"endpoint":"http://custom"}}`},
		{[]string{"config", "local-sample", "--reset"}, "plugin.configure", `{"name":"local-sample","reset":true}`},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in struct {
					Name string         `json:"name"`
					Args jsontext.Value `json:"args"`
				}
				if err := json.UnmarshalRead(r.Body, &in); err != nil || r.Method != "POST" || r.URL.Path != "/api/v1/call" || in.Name != tc.name || string(in.Args) != tc.body {
					t.Errorf("catalog request: %s %s %+v %v", r.Method, r.URL.Path, in, err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"name\":\"local-sample\"}"}}`))
			}))
			defer server.Close()
			var out bytes.Buffer
			command := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
			command.SetOut(&out)
			command.SetArgs(tc.args)
			if err := command.ExecuteContext(t.Context()); err != nil || strings.TrimSpace(out.String()) != `{"name":"local-sample"}` {
				t.Fatalf("CLI: %s %v", out.String(), err)
			}
		})
	}
	for _, invalidArgs := range [][]string{
		{"config", "local-sample", `not-json`},
		{"config", "local-sample", `[]`},
		{"config", "local-sample", `{"a":1}`, "--reset"},
	} {
		command := pluginCommands(func() (*platform.Client, error) { t.Fatal("invalid config command connected"); return nil, nil })
		command.SetArgs(invalidArgs)
		if err := command.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("invalid config args %v accepted", invalidArgs)
		}
	}
}

func TestPluginTypesOutputAndBridgeParity(t *testing.T) {
	t.Parallel()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("plugin types must run offline")
		return nil, nil
	}

	var stdoutOut bytes.Buffer
	cmd := pluginCommands(neverConnect)
	cmd.SetOut(&stdoutOut)
	cmd.SetArgs([]string{"types"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin types stdout failed: %v", err)
	}
	dts := stdoutOut.String()
	if !strings.Contains(dts, "interface MorningViewBridge") || !strings.Contains(dts, "interface MorningScriptRuntime") {
		t.Fatalf("generated d.ts missing core interfaces:\n%s", dts)
	}

	var dashOut bytes.Buffer
	dashCmd := pluginCommands(neverConnect)
	dashCmd.SetOut(&dashOut)
	dashCmd.SetArgs([]string{"types", "-"})
	if err := dashCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin types - failed: %v", err)
	}
	if dashOut.String() != dts {
		t.Fatal("plugin types - differed from plugin types stdout")
	}

	outFile := filepath.Join(t.TempDir(), "nested", "morning.d.ts")
	fileCmd := pluginCommands(neverConnect)
	fileCmd.SetArgs([]string{"types", outFile})
	if err := fileCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin types file failed: %v", err)
	}
	written, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read written types file: %v", err)
	}
	if string(written) != dts {
		t.Fatal("written morning.d.ts differed from stdout output")
	}

	topMethods, nestedMethods := extractBridgePublicAPI(t, pluginview.Script)
	if len(topMethods) == 0 || len(nestedMethods) == 0 {
		t.Fatalf("failed to parse bridge.js API: top=%v nested=%v", topMethods, nestedMethods)
	}
	for _, member := range topMethods {
		pattern := regexp.MustCompile(`(?m)^\s+(?:readonly\s+)?` + regexp.QuoteMeta(member) + `\b`)
		if !pattern.MatchString(dts) {
			t.Errorf("bridge.js top-level window.morning.%s missing from generated morning.d.ts", member)
		}
	}
	for namespace, members := range nestedMethods {
		interfaceName := map[string]string{
			"api":      "MorningViewAPI",
			"entities": "MorningViewEntities",
			"files":    "MorningViewFiles",
			"ui":       "MorningViewUI",
			"kv":       "MorningViewKV",
			"table":    "MorningViewTable",
		}[namespace]
		if interfaceName == "" {
			t.Fatalf("unmapped bridge.js namespace %q", namespace)
		}
		block := extractTSInterfaceBlock(t, dts, interfaceName)
		for _, member := range members {
			pattern := regexp.MustCompile(`(?m)^\s+(?:readonly\s+)?` + regexp.QuoteMeta(member) + `\b`)
			if !pattern.MatchString(block) {
				t.Errorf("bridge.js window.morning.%s.%s missing from %s in morning.d.ts", namespace, member, interfaceName)
			}
		}
	}

	for _, requiredToken := range []string{
		"contextRevision",
		"actions",
		`slot: "page"`,
		`slot: "channel.aside"`,
		`slot: "entity.detail"`,
		`slot: "table.view"`,
		`slot: "dashboard.widget"`,
		`slot: "record.detail"`,
		"MorningBridgeError",
		"MorningViewBridgeOp",
		"MorningHostShortcut",
		"onDraftInsert(fn: (text: string) => boolean | void): () => void;",
		"MorningScriptContext",
		"MorningExecStartServiceInput",
		"MorningExecStopServiceInput",
		"MorningExecService",
		"startService(input: MorningExecStartServiceInput): MorningExecService;",
		"stopService(input: MorningExecStopServiceInput): MorningExecService;",
		"listServices(): MorningExecService[];",
		"views:",
		"exec:",
		"llm:",
		"agent:",
		"log(message: unknown, data?: unknown): void;",
		"MorningAgentPrepareHookInput",
		"MorningAgentPrepareHookResult",
		"MorningToolBeforeHookInput",
		"MorningToolBeforeHookResult",
		"MorningToolAfterHookInput",
		"MorningToolAfterHookResult",
		"MorningMessageBeforeSendHookInput",
		"MorningMessageBeforeSendHookResult",
	} {
		if !strings.Contains(dts, requiredToken) {
			t.Errorf("generated morning.d.ts missing required declaration token %q", requiredToken)
		}
	}
	for _, forbiddenToken := range []string{
		"MorningOnceRequest",
		"MorningOnceResult",
		"automation.once",
	} {
		if strings.Contains(dts, forbiddenToken) {
			t.Errorf("generated morning.d.ts must not contain removed declaration token %q", forbiddenToken)
		}
	}
	if !strings.HasSuffix(dts, pluginview.MorningTypesDTS) {
		t.Fatal("morning plugin types output must wrap embedded pluginview.MorningTypesDTS verbatim")
	}
}

func TestPluginTypesClientAndCheck(t *testing.T) {
	t.Parallel()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("plugin types must run offline")
		return nil, nil
	}

	var clientOut bytes.Buffer
	clientCmd := pluginCommands(neverConnect)
	clientCmd.SetOut(&clientOut)
	clientCmd.SetArgs([]string{"types", "--client"})
	if err := clientCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin types --client stdout failed: %v", err)
	}
	clientTS := clientOut.String()
	if !strings.HasPrefix(clientTS, clientHeaderPrefix) {
		t.Fatalf("expected --client generated header, got:\n%s", clientTS)
	}
	if !strings.HasSuffix(clientTS, pluginview.MorningClientTS) {
		t.Fatal("morning plugin types --client output must wrap embedded pluginview.MorningClientTS verbatim")
	}

	var dashClientOut bytes.Buffer
	dashClientCmd := pluginCommands(neverConnect)
	dashClientCmd.SetOut(&dashClientOut)
	dashClientCmd.SetArgs([]string{"types", "--client", "-"})
	if err := dashClientCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin types --client - failed: %v", err)
	}
	if dashClientOut.String() != clientTS {
		t.Fatal("plugin types --client - differed from stdout")
	}

	dir := t.TempDir()
	dtsPath := filepath.Join(dir, "morning.d.ts")
	clientPath := filepath.Join(dir, "morning-client.ts")

	writeDTS := pluginCommands(neverConnect)
	writeDTS.SetArgs([]string{"types", dtsPath})
	if err := writeDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("write morning.d.ts: %v", err)
	}

	writeClient := pluginCommands(neverConnect)
	writeClient.SetArgs([]string{"types", "--client", clientPath})
	if err := writeClient.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("write morning-client.ts: %v", err)
	}

	checkDTS := pluginCommands(neverConnect)
	checkDTS.SetArgs([]string{"types", "--check", dtsPath})
	if err := checkDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --check on fresh d.ts failed: %v", err)
	}

	checkClient := pluginCommands(neverConnect)
	checkClient.SetArgs([]string{"types", "--client", "--check", clientPath})
	if err := checkClient.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --client --check on fresh client failed: %v", err)
	}

	otherVerDTS := renderGeneratedPluginArtifact(false, "v9.9.9-test")
	if err := os.WriteFile(dtsPath, []byte(otherVerDTS), 0o644); err != nil {
		t.Fatal(err)
	}
	checkOtherVerDTS := pluginCommands(neverConnect)
	checkOtherVerDTS.SetArgs([]string{"types", "--check", dtsPath})
	if err := checkOtherVerDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --check must tolerate version-only header differences: %v", err)
	}

	otherVerClient := renderGeneratedPluginArtifact(true, "v9.9.9-test")
	if err := os.WriteFile(clientPath, []byte(otherVerClient), 0o644); err != nil {
		t.Fatal(err)
	}
	checkOtherVerClient := pluginCommands(neverConnect)
	checkOtherVerClient.SetArgs([]string{"types", "--client", "--check", clientPath})
	if err := checkOtherVerClient.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --client --check must tolerate version-only header differences: %v", err)
	}

	stdinCheck := pluginCommands(neverConnect)
	stdinCheck.SetIn(strings.NewReader(otherVerClient))
	stdinCheck.SetArgs([]string{"types", "--client", "--check", "-"})
	if err := stdinCheck.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --client --check - failed: %v", err)
	}

	wrongMode := pluginCommands(neverConnect)
	wrongMode.SetArgs([]string{"types", "--check", clientPath})
	if err := wrongMode.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "morning plugin types ") {
		t.Fatalf("expected drift error when checking client file without --client, got: %v", err)
	}

	missingPath := filepath.Join(dir, "missing.d.ts")
	missingCheck := pluginCommands(neverConnect)
	missingCheck.SetArgs([]string{"types", "--check", missingPath})
	if err := missingCheck.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected missing file error, got: %v", err)
	}

	drifted := strings.Replace(otherVerDTS, `slot: "page"`, `slot: "drifted"`, 1)
	if err := os.WriteFile(dtsPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	driftCheck := pluginCommands(neverConnect)
	driftCheck.SetArgs([]string{"types", "--check", dtsPath})
	if err := driftCheck.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "out of date at line") {
		t.Fatalf("expected line-numbered drift error, got: %v", err)
	}

	rawNoHeaderPath := filepath.Join(dir, "raw.d.ts")
	if err := os.WriteFile(rawNoHeaderPath, []byte(pluginview.MorningTypesDTS), 0o644); err != nil {
		t.Fatal(err)
	}
	noHeaderCheck := pluginCommands(neverConnect)
	noHeaderCheck.SetArgs([]string{"types", "--check", rawNoHeaderPath})
	if err := noHeaderCheck.ExecuteContext(t.Context()); err == nil {
		t.Fatal("expected check to fail when generated header is missing")
	}

	jsxPath := filepath.Join(dir, "morning-jsx-react.d.ts")
	genJSX := pluginCommands(neverConnect)
	genJSX.SetArgs([]string{"types", "--jsx", "react", jsxPath})
	if err := genJSX.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --jsx react failed: %v", err)
	}
	jsxRaw, err := os.ReadFile(jsxPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(jsxRaw), pluginview.MorningJSXReactDTS) {
		t.Fatal("morning plugin types --jsx react must wrap embedded pluginview.MorningJSXReactDTS verbatim")
	}
	checkJSX := pluginCommands(neverConnect)
	checkJSX.SetArgs([]string{"types", "--jsx", "react", "--check", jsxPath})
	if err := checkJSX.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --jsx react --check failed: %v", err)
	}
	preactJSXPath := filepath.Join(dir, "morning-jsx-preact.d.ts")
	genPreactJSX := pluginCommands(neverConnect)
	genPreactJSX.SetArgs([]string{"types", "--jsx", "preact", preactJSXPath})
	if err := genPreactJSX.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --jsx preact failed: %v", err)
	}
	preactJSXRaw, err := os.ReadFile(preactJSXPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(preactJSXRaw), pluginview.MorningJSXPreactDTS) {
		t.Fatal("morning plugin types --jsx preact must wrap embedded pluginview.MorningJSXPreactDTS verbatim")
	}
	checkPreactJSX := pluginCommands(neverConnect)
	checkPreactJSX.SetArgs([]string{"types", "--jsx", "preact", "--check", preactJSXPath})
	if err := checkPreactJSX.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --jsx preact --check failed: %v", err)
	}
	badJSX := pluginCommands(neverConnect)
	badJSX.SetArgs([]string{"types", "--jsx", "unknown"})
	if err := badJSX.ExecuteContext(t.Context()); err == nil {
		t.Fatal("expected unsupported --jsx value to fail")
	}
	combined := pluginCommands(neverConnect)
	combined.SetArgs([]string{"types", "--client", "--jsx", "react"})
	if err := combined.ExecuteContext(t.Context()); err == nil {
		t.Fatal("expected combining --client and --jsx to fail")
	}
	harnessPath := filepath.Join(dir, "morning-dev-harness.js")
	genHarness := pluginCommands(neverConnect)
	genHarness.SetArgs([]string{"types", "--harness", harnessPath})
	if err := genHarness.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --harness failed: %v", err)
	}
	harnessRaw, err := os.ReadFile(harnessPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(harnessRaw), pluginview.MorningDevHarnessJS) {
		t.Fatal("morning plugin types --harness must wrap embedded pluginview.MorningDevHarnessJS verbatim")
	}
	checkHarness := pluginCommands(neverConnect)
	checkHarness.SetArgs([]string{"types", "--harness", "--check", harnessPath})
	if err := checkHarness.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --harness --check failed: %v", err)
	}
	harnessDTSPath := filepath.Join(dir, "morning-dev-harness.d.ts")
	genHarnessDTS := pluginCommands(neverConnect)
	genHarnessDTS.SetArgs([]string{"types", "--harness-types", harnessDTSPath})
	if err := genHarnessDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --harness-types failed: %v", err)
	}
	harnessDTSRaw, err := os.ReadFile(harnessDTSPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(harnessDTSRaw), pluginview.MorningDevHarnessDTS) {
		t.Fatal("morning plugin types --harness-types must wrap embedded pluginview.MorningDevHarnessDTS verbatim")
	}
	checkHarnessDTS := pluginCommands(neverConnect)
	checkHarnessDTS.SetArgs([]string{"types", "--harness-types", "--check", harnessDTSPath})
	if err := checkHarnessDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --harness-types --check failed: %v", err)
	}
}

func TestPluginTypesCheckDefaultPaths(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("plugin types must run offline")
		return nil, nil
	}

	writeDTS := pluginCommands(neverConnect)
	writeDTS.SetArgs([]string{"types", defaultPluginTypesOut})
	if err := writeDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("write default morning.d.ts: %v", err)
	}
	checkDefaultDTS := pluginCommands(neverConnect)
	checkDefaultDTS.SetArgs([]string{"types", "--check"})
	if err := checkDefaultDTS.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --check default path failed: %v", err)
	}

	writeClient := pluginCommands(neverConnect)
	writeClient.SetArgs([]string{"types", "--client", defaultPluginClientOut})
	if err := writeClient.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("write default morning-client.ts: %v", err)
	}
	checkDefaultClient := pluginCommands(neverConnect)
	checkDefaultClient.SetArgs([]string{"types", "--client", "--check"})
	if err := checkDefaultClient.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types --client --check default path failed: %v", err)
	}
}

func extractBridgePublicAPI(t *testing.T, script string) ([]string, map[string][]string) {
	t.Helper()
	start := strings.Index(script, "const api = {")
	if start < 0 {
		t.Fatal("bridge.js missing const api = {")
	}
	end := strings.Index(script[start:], "Object.defineProperty(window, \"morning\"")
	if end < 0 {
		t.Fatal("bridge.js missing Object.defineProperty(window, \"morning\"")
	}
	body := script[start : start+end]
	lines := strings.Split(body, "\n")

	top := []string{}
	nested := map[string][]string{}
	currentNamespace := ""
	topMethodRe := regexp.MustCompile(`^    (?:get\s+)?([a-zA-Z_$][a-zA-Z0-9_$]*)\s*\(`)
	namespaceStartRe := regexp.MustCompile(`^    ([a-zA-Z_$][a-zA-Z0-9_$]*):\s*Object\.freeze\(\{`)
	nestedMethodRe := regexp.MustCompile(`^      ([a-zA-Z_$][a-zA-Z0-9_$]*)\s*\(`)

	for _, line := range lines {
		if currentNamespace != "" {
			if strings.HasPrefix(line, "    }),") {
				currentNamespace = ""
				continue
			}
			if m := nestedMethodRe.FindStringSubmatch(line); m != nil {
				nested[currentNamespace] = append(nested[currentNamespace], m[1])
			}
			continue
		}
		if m := namespaceStartRe.FindStringSubmatch(line); m != nil {
			currentNamespace = m[1]
			top = append(top, m[1])
			continue
		}
		if m := topMethodRe.FindStringSubmatch(line); m != nil {
			top = append(top, m[1])
		}
	}
	return top, nested
}

func extractTSInterfaceBlock(t *testing.T, dts, name string) string {
	t.Helper()
	needle := "interface " + name + " {"
	start := strings.Index(dts, needle)
	if start < 0 {
		t.Fatalf("missing interface %s in morning.d.ts", name)
	}
	rest := dts[start:]
	end := strings.Index(rest, "\n}")
	if end < 0 {
		t.Fatalf("unterminated interface %s in morning.d.ts", name)
	}
	return rest[:end+2]
}

func TestPluginCreateAllTemplatesAndOfflineValidate(t *testing.T) {
	t.Parallel()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("offline command must not connect to server")
		return nil, nil
	}

	var typesOut bytes.Buffer
	typesCmd := pluginCommands(neverConnect)
	typesCmd.SetOut(&typesOut)
	typesCmd.SetArgs([]string{"types"})
	if err := typesCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("types failed: %v", err)
	}
	expectedTypes := typesOut.String()

	templates := []struct {
		name         string
		wantPages    []string
		wantPanels   []string
		wantActions  []string
		wantFuncs    []string
		wantHooks    []string
		wantUIDigest bool
	}{
		{
			name:         "page",
			wantPages:    []string{"main"},
			wantUIDigest: true,
		},
		{
			name:         "channel-aside",
			wantPanels:   []string{"assistant"},
			wantActions:  []string{"open-assistant"},
			wantUIDigest: true,
		},
		{
			name:      "hook",
			wantHooks: []string{"message.before_send"},
		},
		{
			name:         "full",
			wantPages:    []string{"main"},
			wantPanels:   []string{"assistant"},
			wantActions:  []string{"open-assistant", "inspect-session"},
			wantHooks:    []string{"message.before_send"},
			wantUIDigest: true,
		},
	}

	for _, tc := range templates {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "demo-"+tc.name)
			var createOut bytes.Buffer
			createCmd := pluginCommands(neverConnect)
			createCmd.SetOut(&createOut)
			createCmd.SetArgs([]string{"create", "demo-" + tc.name, "--template", tc.name, "--dir", dir})
			if err := createCmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("create %s failed: %v", tc.name, err)
			}

			gotDTS, err := os.ReadFile(filepath.Join(dir, "morning.d.ts"))
			if err != nil {
				t.Fatalf("read generated morning.d.ts: %v", err)
			}
			if string(gotDTS) != expectedTypes {
				t.Fatalf("template %s morning.d.ts drifted from morning plugin types", tc.name)
			}

			checkCmd := pluginCommands(neverConnect)
			checkCmd.SetArgs([]string{"types", "--check", filepath.Join(dir, "morning.d.ts")})
			if err := checkCmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("template %s morning.d.ts failed types --check: %v", tc.name, err)
			}

			var validateOut bytes.Buffer
			validateCmd := pluginCommands(neverConnect)
			validateCmd.SetOut(&validateOut)
			validateCmd.SetArgs([]string{"validate", "--offline", dir})
			if err := validateCmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("validate --offline %s failed: %v", tc.name, err)
			}

			var summary plugin.LocalValidationResult
			if err := json.Unmarshal(validateOut.Bytes(), &summary); err != nil {
				t.Fatalf("unmarshal validate summary: %v\nraw: %s", err, validateOut.String())
			}
			if !summary.Valid || summary.Name != "demo-"+tc.name || summary.Version != "0.1.0" {
				t.Fatalf("unexpected summary header: %+v", summary)
			}
			if !slices.Equal(summary.Pages, tc.wantPages) || !slices.Equal(summary.Panels, tc.wantPanels) || !slices.Equal(summary.Actions, tc.wantActions) {
				t.Fatalf("unexpected UI summary: pages=%v panels=%v actions=%v", summary.Pages, summary.Panels, summary.Actions)
			}
			if !slices.Equal(summary.Tools, tc.wantFuncs) || !slices.Equal(summary.Hooks, tc.wantHooks) {
				t.Fatalf("unexpected backend summary: tools=%v hooks=%v", summary.Tools, summary.Hooks)
			}
			if tc.wantUIDigest && len(summary.UIDigest) != 64 {
				t.Fatalf("expected 64-hex uiDigest, got %q", summary.UIDigest)
			}
			if !tc.wantUIDigest && summary.UIDigest != "" {
				t.Fatalf("expected empty uiDigest, got %q", summary.UIDigest)
			}
		})
	}
}

func TestPluginCreateValidationAndForce(t *testing.T) {
	t.Parallel()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("plugin create must run offline")
		return nil, nil
	}

	for _, badArgs := range [][]string{
		{"create", "BadName"},
		{"create", "has.dot"},
		{"create", "1starts-digit"},
		{"create", "channel"},
		{"create", "valid-pkg", "--template", "unknown"},
	} {
		cmd := pluginCommands(neverConnect)
		cmd.SetArgs(badArgs)
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("expected failure for args %v", badArgs)
		}
	}

	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "existing.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := pluginCommands(neverConnect)
	cmd.SetArgs([]string{"create", "force-demo", "--dir", target})
	if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected non-empty dir error mentioning --force, got: %v", err)
	}

	forceCmd := pluginCommands(neverConnect)
	forceCmd.SetArgs([]string{"create", "force-demo", "--dir", target, "--force"})
	if err := forceCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("create with --force failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "plugin.json")); err != nil {
		t.Fatalf("plugin.json missing after --force: %v", err)
	}
}

func TestPluginCreateRejectsSymlinks(t *testing.T) {
	t.Parallel()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("plugin create must run offline")
		return nil, nil
	}

	t.Run("target dir is symlink to empty outside dir", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(base, "link-target")
		if err := os.Symlink(outside, linkDir); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}

		cmd := pluginCommands(neverConnect)
		cmd.SetArgs([]string{"create", "symlink-demo", "--dir", linkDir})
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatal("expected symlink target dir to be rejected")
		}
		entries, err := os.ReadDir(outside)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("outside dir must remain empty, got %d entries", len(entries))
		}
	})

	t.Run("ancestor dir is symlink", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		outsideParent := filepath.Join(base, "outside-parent")
		if err := os.MkdirAll(outsideParent, 0o755); err != nil {
			t.Fatal(err)
		}
		linkParent := filepath.Join(base, "link-parent")
		if err := os.Symlink(outsideParent, linkParent); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}

		cmd := pluginCommands(neverConnect)
		cmd.SetArgs([]string{"create", "ancestor-demo", "--dir", filepath.Join(linkParent, "sub-plugin")})
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatal("expected symlinked ancestor dir to be rejected")
		}
		entries, err := os.ReadDir(outsideParent)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("outside parent must remain empty, got %d entries", len(entries))
		}

		existingSub := filepath.Join(outsideParent, "existing-sub")
		if err := os.MkdirAll(existingSub, 0o755); err != nil {
			t.Fatal(err)
		}
		existingCmd := pluginCommands(neverConnect)
		existingCmd.SetArgs([]string{"create", "ancestor-existing", "--dir", filepath.Join(linkParent, "existing-sub")})
		if err := existingCmd.ExecuteContext(t.Context()); err == nil {
			t.Fatal("expected existing subdir under symlinked ancestor to be rejected")
		}
		subEntries, err := os.ReadDir(existingSub)
		if err != nil {
			t.Fatal(err)
		}
		if len(subEntries) != 0 {
			t.Fatalf("existing subdir under symlinked ancestor must remain empty, got %d entries", len(subEntries))
		}
	})

	t.Run("force with symlinked subdir or file inside target", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		outsideView := filepath.Join(base, "outside-view")
		if err := os.MkdirAll(outsideView, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(base, "plugin-dir")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideView, filepath.Join(target, "view")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}

		cmd := pluginCommands(neverConnect)
		cmd.SetArgs([]string{"create", "force-symlink-sub", "--template", "page", "--dir", target, "--force"})
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatal("expected --force with symlinked view subdir to be rejected")
		}
		entries, err := os.ReadDir(outsideView)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("outside view dir must remain empty, got %d entries", len(entries))
		}
		if _, err := os.Lstat(filepath.Join(target, "plugin.json")); !os.IsNotExist(err) {
			t.Fatalf("failed --force must not write partial files into target: %v", err)
		}

		outsideFile := filepath.Join(base, "outside.json")
		if err := os.WriteFile(outsideFile, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		targetFileDir := filepath.Join(base, "plugin-file-dir")
		if err := os.MkdirAll(targetFileDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, filepath.Join(targetFileDir, "plugin.json")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		fileCmd := pluginCommands(neverConnect)
		fileCmd.SetArgs([]string{"create", "force-symlink-file", "--template", "hook", "--dir", targetFileDir, "--force"})
		if err := fileCmd.ExecuteContext(t.Context()); err == nil {
			t.Fatal("expected --force with symlinked plugin.json to be rejected")
		}
		got, err := os.ReadFile(outsideFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "original" {
			t.Fatalf("outside file was modified: %q", string(got))
		}
	})
}

func TestPluginCreateDefaultDir(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("plugin create must run offline")
		return nil, nil
	}
	cmd := pluginCommands(neverConnect)
	cmd.SetArgs([]string{"create", "default-dir-plugin"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("create default dir failed: %v", err)
	}
	if _, err := plugin.ValidateLocalPackage(t.Context(), filepath.Join(work, "default-dir-plugin")); err != nil {
		t.Fatalf("default dir plugin invalid: %v", err)
	}
}

func TestPluginValidateOfflineRejectsRemoteAndPrintsRealCLIError(t *testing.T) {
	t.Parallel()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("validate --offline must not connect")
		return nil, nil
	}
	for _, remote := range []string{"github:acme/tools#main", "npm:@acme/sample", "https://github.com/acme/tools"} {
		cmd := pluginCommands(neverConnect)
		cmd.SetArgs([]string{"validate", "--offline", remote})
		if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(strings.ToLower(err.Error()), "offline") {
			t.Fatalf("expected offline remote rejection for %q, got %v", remote, err)
		}
	}

	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "plugin.json"), []byte(`{"name":"broken-pkg","version":"0.1.0","description":"Broken","hooks":{"message.before_send":{"script":"hooks/before-send.js"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := execute(t.Context(), []string{"plugin", "validate", "--offline", badDir}, nil, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "onError") {
		t.Fatalf("expected exit 2 (plugin_invalid) with real validation error, got code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestPluginDevWatchLifecycleAndRecovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("create must run offline")
		return nil, nil
	}
	createCmd := pluginCommands(neverConnect)
	createCmd.SetArgs([]string{"create", "watch-demo", "--template", "page", "--dir", dir})
	if err := createCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("create fixture failed: %v", err)
	}

	var mu sync.Mutex
	var registerDirs []string
	registeredCh := make(chan int, 10)
	var stdout, stderr syncBuffer

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- runDevWatch(ctx, devWatchOptions{
			Directory: dir,
			Interval:  15 * time.Millisecond,
			Debounce:  25 * time.Millisecond,
			Stdout:    &stdout,
			Stderr:    &stderr,
			Validate:  plugin.ValidateLocalPackage,
			RegisterDev: func(_ context.Context, d string) (string, error) {
				mu.Lock()
				registerDirs = append(registerDirs, d)
				n := len(registerDirs)
				mu.Unlock()
				registeredCh <- n
				return `{"name":"watch-demo"}`, nil
			},
		})
	}()

	waitForRegister := func(want int) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case n := <-registeredCh:
				if n >= want {
					return
				}
			case err := <-done:
				t.Fatalf("watcher exited early (%v); stdout=%s stderr=%s", err, stdout.String(), stderr.String())
			case <-deadline:
				t.Fatalf("timed out waiting for register #%d; stdout=%s stderr=%s", want, stdout.String(), stderr.String())
			}
		}
	}

	waitForRegister(1)

	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "ignored"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules", "ignored", "index.js"), []byte("export {};\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(70 * time.Millisecond)
	mu.Lock()
	afterIgnored := len(registerDirs)
	mu.Unlock()
	if afterIgnored != 1 {
		t.Fatalf("hidden/.git/node_modules edits must be ignored; register count=%d", afterIgnored)
	}

	stylePath := filepath.Join(dir, "view", "style.css")
	origStyle, err := os.ReadFile(stylePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stylePath, append(origStyle, []byte("\n.updated { opacity: 0.9; }\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForRegister(2)
	stdoutDeadline := time.After(5 * time.Second)
	for !strings.Contains(stdout.String(), "reloaded watch-demo@0.1.0 uiDigest=") {
		select {
		case err := <-done:
			t.Fatalf("watcher exited early (%v); stdout=%s stderr=%s", err, stdout.String(), stderr.String())
		case <-stdoutDeadline:
			t.Fatalf("expected reload line in stdout, got: %s", stdout.String())
		case <-time.After(10 * time.Millisecond):
		}
	}

	appPath := filepath.Join(dir, "view", "app.ts")
	origApp, err := os.ReadFile(appPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appPath, []byte(`import { broken } from "./missing-module"; console.log(broken);`), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for !strings.Contains(stderr.String(), "validation failed") {
		select {
		case err := <-done:
			t.Fatalf("watcher crashed on validation error: %v", err)
		case <-deadline:
			t.Fatalf("timed out waiting for validation failure log; stderr=%s", stderr.String())
		case <-time.After(15 * time.Millisecond):
		}
	}

	mu.Lock()
	countDuringErr := len(registerDirs)
	mu.Unlock()
	if countDuringErr != 2 {
		t.Fatalf("invalid edit must not re-register dev mount; count=%d", countDuringErr)
	}

	if err := os.WriteFile(appPath, append(origApp, []byte("\nvoid 0;\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForRegister(3)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher returned error on context cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not exit after context cancellation")
	}
}

func TestPluginDevWatchCLIIntegration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("create must run offline")
		return nil, nil
	}
	createCmd := pluginCommands(neverConnect)
	createCmd.SetArgs([]string{"create", "cli-watch", "--template", "hook", "--dir", dir})
	if err := createCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("create failed: %v", err)
	}

	devCalls := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
			Args struct {
				Op        string `json:"op"`
				Directory string `json:"directory"`
			} `json:"args"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			w.WriteHeader(400)
			return
		}
		if in.Name == "plugin.install" && in.Args.Op == "dev" {
			devCalls <- in.Args.Directory
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"name\":\"cli-watch\"}"}}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var stdout, stderr syncBuffer
	cmd := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"dev", dir, "--watch", "--interval", "20ms"})

	done := make(chan error, 1)
	go func() {
		done <- cmd.ExecuteContext(ctx)
	}()

	select {
	case gotDir := <-devCalls:
		absDir, _ := filepath.Abs(dir)
		if gotDir != absDir {
			t.Fatalf("dev registered %q, want %q", gotDir, absDir)
		}
	case err := <-done:
		t.Fatalf("dev --watch exited early: %v stderr=%s", err, stderr.String())
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial dev call")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dev --watch returned error on cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dev --watch did not stop after cancel")
	}
}

func TestPluginDevOneShotAndOnlineLocalValidate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("offline command must not connect")
		return nil, nil
	}
	createCmd := pluginCommands(neverConnect)
	createCmd.SetArgs([]string{"create", "oneshot-demo", "--template", "hook", "--dir", dir})
	if err := createCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("create failed: %v", err)
	}

	var gotOp, gotDir, gotBundleName string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
			Args struct {
				Op        string              `json:"op"`
				Directory string              `json:"directory"`
				Bundle    *model.PluginBundle `json:"bundle"`
			} `json:"args"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			w.WriteHeader(400)
			return
		}
		gotOp = in.Args.Op
		gotDir = in.Args.Directory
		if in.Args.Bundle != nil {
			gotBundleName = in.Args.Bundle.Manifest.Name
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"ok"}}`))
	}))
	defer server.Close()

	var out bytes.Buffer
	devCmd := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
	devCmd.SetOut(&out)
	devCmd.SetArgs([]string{"dev", dir})
	if err := devCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("one-shot dev failed: %v", err)
	}
	absDir, _ := filepath.Abs(dir)
	if gotOp != "dev" || gotDir != absDir || strings.TrimSpace(out.String()) != "ok" {
		t.Fatalf("one-shot dev sent op=%q dir=%q out=%q", gotOp, gotDir, out.String())
	}

	out.Reset()
	validateCmd := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
	validateCmd.SetOut(&out)
	validateCmd.SetArgs([]string{"validate", dir})
	if err := validateCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("online local validate failed: %v", err)
	}
	if gotOp != "validate" || gotBundleName != "oneshot-demo" {
		t.Fatalf("online local validate sent op=%q bundle=%q", gotOp, gotBundleName)
	}

	badIntervalCmd := pluginCommands(neverConnect)
	badIntervalCmd.SetArgs([]string{"dev", dir, "--watch", "--interval", "0s"})
	if err := badIntervalCmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("expected error for non-positive watch interval")
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func extractTSInterfaceFields(t *testing.T, dts, name string) (fields []string, rawBody string) {
	t.Helper()
	re := regexp.MustCompile(`(?s)interface\s+` + regexp.QuoteMeta(name) + `\s*\{(.*?)\n\}`)
	m := re.FindStringSubmatch(dts)
	if len(m) != 2 {
		t.Fatalf("interface %s not found in generated types", name)
	}
	rawBody = m[1]
	propRe := regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\??\s*:`)
	for line := range strings.SplitSeq(rawBody, "\n") {
		if pm := propRe.FindStringSubmatch(line); len(pm) == 2 {
			fields = append(fields, pm[1])
		}
	}
	return fields, rawBody
}

func structJSONTags(typ reflect.Type) []string {
	var tags []string
	for field := range typ.Fields() {
		tag := field.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name != "" && name != "-" {
			tags = append(tags, name)
		}
	}
	return tags
}

func TestPluginTypesSendContentMatchesChannelClientContract(t *testing.T) {
	t.Parallel()
	dts := generatePluginTypes()

	checks := []struct {
		iface string
		typ   reflect.Type
	}{
		{"MorningSendContentPart", reflect.TypeFor[channelclient.SendContent]()},
		{"MorningSendMedia", reflect.TypeFor[channelclient.SendMedia]()},
		{"MorningSendMention", reflect.TypeFor[base.Mention]()},
	}

	for _, tc := range checks {
		gotFields, rawBody := extractTSInterfaceFields(t, dts, tc.iface)
		if strings.Contains(rawBody, "[key: string]") {
			t.Fatalf("%s must not include an index signature because hooks reject unknown members:\n%s", tc.iface, rawBody)
		}
		wantTags := structJSONTags(tc.typ)
		slices.Sort(gotFields)
		slices.Sort(wantTags)
		if !slices.Equal(gotFields, wantTags) {
			t.Fatalf("%s fields = %v, want exact JSON tags of %s = %v", tc.iface, gotFields, tc.typ.Name(), wantTags)
		}
	}
}

type localAdminAccounts struct{}

func (localAdminAccounts) Get(_ context.Context, _ string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

func TestPluginCreateHookTemplateRoundTripThroughBeforeSend(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	neverConnect := func() (*platform.Client, error) {
		t.Fatal("offline command must not connect")
		return nil, nil
	}

	var createOut bytes.Buffer
	createCmd := pluginCommands(neverConnect)
	createCmd.SetOut(&createOut)
	createCmd.SetArgs([]string{"create", "hook-roundtrip", "--template", "hook", "--dir", dir})
	if err := createCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin create --template hook failed: %v", err)
	}

	var validateOut bytes.Buffer
	validateCmd := pluginCommands(neverConnect)
	validateCmd.SetOut(&validateOut)
	validateCmd.SetArgs([]string{"validate", "--offline", dir})
	if err := validateCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin validate --offline failed: %v", err)
	}

	bundle, err := plugin.ReadDirectory(dir)
	if err != nil {
		t.Fatalf("plugin.ReadDirectory failed: %v", err)
	}

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		catalog := morningtool.NewCatalog(localAdminAccounts{}, nil, nil, nil)
		ws := workspace.New(store, catalog)
		r := scriptservice.New(catalog, nil, nil, nil, scriptdb.New(h))
		r.SetTables(ws)
		t.Cleanup(r.Close)
		svc := plugin.New(store, catalog, r, ws, t.TempDir())
		svc.SetAutoApprove(true)
		t.Cleanup(svc.Close)

		adminCtx := morningtool.WithAccess(
			auth.LocalContext(t.Context()),
			morningtool.Access{Subject: auth.LocalAdmin, Management: true},
		)
		if _, err := svc.Install(adminCtx, bundle, ""); err != nil {
			t.Fatalf("svc.Install failed: %v", err)
		}

		res1, err := svc.BeforeSend(adminCtx, model.BeforeSendInput{
			ChannelID:   "ch_demo",
			ChannelType: "discord",
			SessionID:   "s1",
			Contents:    jsontext.Value(`[{"type":"text","content":"hello world   "}]`),
			CallerKind:  "direct_send",
			CallerID:    "admin",
		})
		if err != nil {
			t.Fatalf("BeforeSend on scaffolded hook failed: %v", err)
		}
		if !res1.Replaced {
			t.Fatalf("expected scaffolded hook to rewrite trailing whitespace, got replaced=false contents=%s", res1.Contents)
		}
		if res1.HookRevision == "" {
			t.Fatalf("expected non-empty HookRevision when scaffolded before_send hook ran")
		}
		var parts []channelclient.SendContent
		if err := json.Unmarshal(res1.Contents, &parts); err != nil || len(parts) != 1 || parts[0].Content != "hello world" {
			t.Fatalf("rewritten contents = %s (%v), want content=\"hello world\"", res1.Contents, err)
		}

		res2, err := svc.BeforeSend(adminCtx, model.BeforeSendInput{
			ChannelID:   "ch_demo",
			ChannelType: "discord",
			SessionID:   "s1",
			Contents:    jsontext.Value(`[{"type":"text","content":"hello world"}]`),
			CallerKind:  "direct_send",
			CallerID:    "admin",
		})
		if err != nil || res2.Replaced {
			t.Fatalf("BeforeSend on clean message: replaced=%v err=%v contents=%s", res2.Replaced, err, res2.Contents)
		}
	})
}

func TestPluginInspectLocalRemoteInstalledAndMissing(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "inspect-demo")
	if _, err := createPlugin(pluginCreateOptions{Name: "inspect-demo", Template: "full", Dir: dir}); err != nil {
		t.Fatalf("createPlugin failed: %v", err)
	}
	manifestPath := filepath.Join(dir, "plugin.json")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var m model.PluginManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	m.Permissions = append(m.Permissions, model.PluginPermExec)
	m.UI.Pages[0].Replaces = "workspace"
	updatedManifest, err := json.Marshal(m, jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updatedManifest, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"inspect", dir}, {"inspect", "--offline", dir}} {
		var out bytes.Buffer
		cmd := pluginCommands(func() (*platform.Client, error) {
			t.Fatalf("local dir inspect must not connect to daemon")
			return nil, nil
		})
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("inspect %v failed: %v", args, err)
		}
		var preview model.PluginPreview
		if err := json.Unmarshal(out.Bytes(), &preview); err != nil {
			t.Fatalf("inspect %v invalid JSON: %v\n%s", args, err, out.String())
		}
		if preview.Name != "inspect-demo" || !slices.Contains(preview.Permissions, model.PluginPermExec) || preview.UIDigest == "" {
			t.Fatalf("unexpected preview: %+v", preview)
		}
		for _, wantCap := range []string{"exec", "hooks", "replaces", "view"} {
			if !slices.Contains(preview.Capabilities, wantCap) {
				t.Fatalf("missing capability %q in %v", wantCap, preview.Capabilities)
			}
		}
		if len(preview.Hooks) == 0 || preview.Hooks[0].OnError == "" {
			t.Fatalf("expected hooks with onError, got %+v", preview.Hooks)
		}
		if len(preview.Pages) == 0 || preview.Pages[0].Replaces != "workspace" {
			t.Fatalf("expected page with replaces=workspace, got %+v", preview.Pages)
		}
		if len(preview.Panels) == 0 || len(preview.Actions) == 0 {
			t.Fatalf("expected panels and actions, got panels=%+v actions=%+v", preview.Panels, preview.Actions)
		}
	}

	{
		cmd := pluginCommands(func() (*platform.Client, error) {
			t.Fatalf("--offline inspect must not connect")
			return nil, nil
		})
		cmd.SetArgs([]string{"inspect", "--offline", "github:acme/tools#main"})
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("expected error for --offline with remote source")
		}
	}

	{
		var sawTool string
		var sawArgs string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Name string         `json:"name"`
				Args jsontext.Value `json:"args"`
			}
			if err := json.UnmarshalRead(r.Body, &in); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			sawTool = in.Name
			sawArgs = string(in.Args)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"valid\":true,\"name\":\"remote-demo\",\"version\":\"1.0.0\",\"capabilities\":[\"exec\",\"view\"],\"exec\":true}"}}`))
		}))
		defer server.Close()

		var out bytes.Buffer
		cmd := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"inspect", "github:acme/tools#main"})
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("remote inspect failed: %v", err)
		}
		if sawTool != "plugin.install" || sawArgs != `{"op":"validate","source":"github:acme/tools#main"}` {
			t.Fatalf("remote inspect called (%q, %s)", sawTool, sawArgs)
		}
		if !strings.Contains(out.String(), `"remote-demo"`) || !strings.Contains(out.String(), `"exec": true`) {
			t.Fatalf("unexpected remote inspect output: %s", out.String())
		}
	}

	{
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Name string         `json:"name"`
				Args jsontext.Value `json:"args"`
			}
			if err := json.UnmarshalRead(r.Body, &in); err != nil || in.Name != "plugin.list" || string(in.Args) != `{"kind":"plugins"}` {
				t.Errorf("unexpected inspect daemon call: %+v %v", in, err)
				w.WriteHeader(400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"[{\"name\":\"alpha\",\"version\":\"1.0.0\",\"riskLevel\":\"sandboxed\",\"enabled\":true,\"capabilities\":[\"view\"]},{\"name\":\"beta\",\"version\":\"2.0.0\",\"riskLevel\":\"elevated\",\"enabled\":false,\"capabilities\":[\"exec\",\"hooks\"],\"permissions\":[\"exec\"]}]"}}`))
		}))
		defer server.Close()

		var out bytes.Buffer
		cmd := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"inspect", "beta"})
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("installed inspect failed: %v", err)
		}
		var item map[string]any
		if err := json.Unmarshal(out.Bytes(), &item); err != nil {
			t.Fatalf("installed inspect output not JSON: %v\n%s", err, out.String())
		}
		if item["name"] != "beta" || item["version"] != "2.0.0" || item["riskLevel"] != "elevated" {
			t.Fatalf("unexpected installed inspect item: %+v", item)
		}

		cmdMissing := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
		cmdMissing.SetOut(&bytes.Buffer{})
		cmdMissing.SetErr(&bytes.Buffer{})
		cmdMissing.SetArgs([]string{"inspect", "does-not-exist"})
		if err := cmdMissing.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "Plugin not found: does-not-exist") {
			t.Fatalf("missing package inspect = %v, want Plugin not found error", err)
		}
	}
}

func TestDevWatchSameLengthOverwriteWithRestoredMtime(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "index.js")
	const contentA = "export default () => ({v:'aaaa'});\n"
	const contentB = "export default () => ({v:'bbbb'});\n"
	const contentC = "export default () => ({v:'cccc'});\n"
	if len(contentA) != len(contentB) || len(contentB) != len(contentC) {
		t.Fatalf("fixtures must have equal length")
	}
	if err := os.WriteFile(scriptPath, []byte(contentA), 0o600); err != nil {
		t.Fatal(err)
	}
	origInfo, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatal(err)
	}

	scanner := &watchTreeScanner{}
	now := time.Now()
	fpA1, err := scanner.snapshot(dir, now)
	if err != nil {
		t.Fatal(err)
	}

	steadyNow := now.Add(10 * time.Second)
	fpA2, err := scanner.snapshot(dir, steadyNow)
	if err != nil {
		t.Fatal(err)
	}
	fpA3, err := scanner.snapshot(dir, steadyNow.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if fpA1 != fpA2 || fpA2 != fpA3 {
		t.Fatalf("unchanged directory fingerprint drifted: %s / %s / %s", fpA1, fpA2, fpA3)
	}

	if err := os.WriteFile(scriptPath, []byte(contentB), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(scriptPath, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	fpB, err := scanner.snapshot(dir, steadyNow.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if fpB == fpA3 {
		t.Fatalf("same-length overwrite with restored mtime was missed after steady-state")
	}

	if err := os.WriteFile(scriptPath, []byte(contentC), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(scriptPath, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	fpC, err := scanner.snapshot(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if fpC == fpB || fpC == fpA3 {
		t.Fatalf("same-length overwrite inside racy-clean window was missed: fpA=%s fpB=%s fpC=%s", fpA3, fpB, fpC)
	}
}

func TestDevWatchFallbackWithoutCtimeOrInode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "index.js")
	const contentA = "export default () => ({v:'aaaa'});\n"
	const contentB = "export default () => ({v:'bbbb'});\n"
	if len(contentA) != len(contentB) {
		t.Fatalf("fixtures must have equal length")
	}
	if err := os.WriteFile(scriptPath, []byte(contentA), 0o600); err != nil {
		t.Fatal(err)
	}
	origInfo, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatal(err)
	}

	scanner := &watchTreeScanner{
		statMeta: func(os.FileInfo) (int64, uint64, bool) { return 0, 0, false },
	}
	now := time.Now()
	fpA1, err := scanner.snapshot(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	steadyNow := now.Add(10 * time.Second)
	fpA2, err := scanner.snapshot(dir, steadyNow)
	if err != nil {
		t.Fatal(err)
	}
	if fpA1 != fpA2 {
		t.Fatalf("unchanged fallback fingerprint drifted: %s vs %s", fpA1, fpA2)
	}
	if err := os.WriteFile(scriptPath, []byte(contentB), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(scriptPath, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	fpB, err := scanner.snapshot(dir, steadyNow.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if fpB == fpA2 {
		t.Fatalf("fallback platform without ctime/inode missed same-length overwrite with restored mtime")
	}
}

func TestPhase3AM9CLIApprovalRequiredExitCode3(t *testing.T) {
	home, err := os.MkdirTemp("", "m3a-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	sockDir := filepath.Join(home, "run")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(sockDir, "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"plugin.approval_required","message":"Plugin capability change requires administrator approval"}`))
	}))
	server.Listener = ln
	server.Start()
	defer server.Close()

	t.Setenv("MORNING_HOME", home)

	var out, errOut bytes.Buffer
	code := execute(t.Context(), []string{"plugin", "enable", "local-priv"}, strings.NewReader(""), &out, &errOut)
	if code != 3 {
		t.Fatalf("plugin enable approval_required exit code = %d, want 3 (stderr=%q)", code, errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = execute(t.Context(), []string{"plugin", "update", "local-priv"}, strings.NewReader(""), &out, &errOut)
	if code != 3 {
		t.Fatalf("plugin update approval_required exit code = %d, want 3 (stderr=%q)", code, errOut.String())
	}
}

func TestPluginBareGitHubAndLocalPrecedence(t *testing.T) {
	work := t.TempDir()
	localRel := filepath.Join("plugins", "demo")
	localFull := filepath.Join(work, localRel)
	if err := os.MkdirAll(localFull, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localFull, "plugin.json"), []byte(`{"name":"local-demo","version":"0.1.0","description":"Local relative plugin","skills":[{"id":"help","name":"Help","file":"SKILL.md"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localFull, "SKILL.md"), []byte("# Help\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)

	var lastTool string
	var lastArgs string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string         `json:"name"`
			Args jsontext.Value `json:"args"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		lastTool = in.Name
		lastArgs = string(in.Args)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"ok\":true}"}}`))
	}))
	defer server.Close()

	run := func(args ...string) (string, error) {
		lastTool = ""
		lastArgs = ""
		var out bytes.Buffer
		cmd := pluginCommands(func() (*platform.Client, error) { return platform.New(server.URL, "test") })
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(t.Context())
		return out.String(), err
	}

	if _, err := run("install", "vibeidle/morning-plugin-telegram"); err != nil {
		t.Fatalf("bare GitHub install failed: %v", err)
	}
	if lastTool != "plugin.install" || lastArgs != `{"op":"install","source":"vibeidle/morning-plugin-telegram"}` {
		t.Fatalf("bare GitHub install sent (%q, %s)", lastTool, lastArgs)
	}

	if _, err := run("validate", "vibeidle/morning-plugins/plugins/weather#v1.0.0"); err != nil {
		t.Fatalf("bare GitHub validate failed: %v", err)
	}
	if lastTool != "plugin.install" || lastArgs != `{"op":"validate","source":"vibeidle/morning-plugins/plugins/weather#v1.0.0"}` {
		t.Fatalf("bare GitHub validate sent (%q, %s)", lastTool, lastArgs)
	}

	if _, err := run("inspect", "vibeidle/morning-plugin-telegram"); err != nil {
		t.Fatalf("bare GitHub inspect failed: %v", err)
	}
	if lastTool != "plugin.install" || lastArgs != `{"op":"validate","source":"vibeidle/morning-plugin-telegram"}` {
		t.Fatalf("bare GitHub inspect sent (%q, %s)", lastTool, lastArgs)
	}

	if _, err := run("install", localRel); err != nil {
		t.Fatalf("existing local relative dir install failed: %v", err)
	}
	if lastTool != "plugin.install" || strings.Contains(lastArgs, `"source"`) || !strings.Contains(lastArgs, `"bundle"`) {
		t.Fatalf("existing local relative dir must upload local bundle, not remote source: tool=%q args=%s", lastTool, lastArgs)
	}

	if _, err := run("validate", localRel); err != nil {
		t.Fatalf("existing local relative dir validate failed: %v", err)
	}
	if lastTool != "plugin.install" || strings.Contains(lastArgs, `"source"`) || !strings.Contains(lastArgs, `"bundle"`) {
		t.Fatalf("existing local relative dir validate must send bundle, not remote source: tool=%q args=%s", lastTool, lastArgs)
	}

	neverConnect := func() (*platform.Client, error) {
		t.Fatal("command should not connect to daemon")
		return nil, nil
	}
	{
		var out bytes.Buffer
		cmd := pluginCommands(neverConnect)
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"validate", "--offline", localRel})
		if err := cmd.ExecuteContext(t.Context()); err != nil || !strings.Contains(out.String(), `"local-demo"`) {
			t.Fatalf("validate --offline existing local relative dir failed: out=%q err=%v", out.String(), err)
		}
	}
	{
		cmd := pluginCommands(neverConnect)
		cmd.SetArgs([]string{"validate", "--offline", "vibeidle/morning-plugin-telegram"})
		if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(strings.ToLower(err.Error()), "offline") {
			t.Fatalf("validate --offline bare GitHub must reject remote source, got %v", err)
		}
	}
	{
		var out bytes.Buffer
		cmd := pluginCommands(neverConnect)
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"inspect", localRel})
		if err := cmd.ExecuteContext(t.Context()); err != nil || !strings.Contains(out.String(), `"local-demo"`) {
			t.Fatalf("inspect existing local relative dir failed: out=%q err=%v", out.String(), err)
		}
	}
	{
		cmd := pluginCommands(neverConnect)
		cmd.SetArgs([]string{"inspect", "--offline", "vibeidle/morning-plugin-telegram"})
		if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(strings.ToLower(err.Error()), "offline") {
			t.Fatalf("inspect --offline bare GitHub must reject remote source, got %v", err)
		}
	}

	for _, args := range [][]string{
		{"install", "npm://foo"},
		{"install", "npm://@scope/foo"},
		{"validate", "npm://foo"},
		{"inspect", "npm://foo"},
		{"install", "@scope/pkg"},
		{"install", "pkg"},
	} {
		cmd := pluginCommands(neverConnect)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("expected CLI rejection for %v", args)
		}
	}
}
