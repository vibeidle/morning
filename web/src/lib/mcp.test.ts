import { describe, expect, it } from "vitest";
import { ApiError, type MCPServer, type MCPServerDetail } from "./api";
import {
  classifyBoundToolStatus,
  effectiveMCPToolMode,
  expandMCPURITemplate,
  extractMCPDeleteConflict,
  FORBIDDEN_MCP_HEADERS,
  formatMaskedHeaderDisplay,
  formatMCPBytes,
  formatMCPHostPath,
  isBindableMCPServer,
  isDisallowedResourceURI,
  isForbiddenMCPHeaderName,
  isValidMCPHeaderName,
  isValidMCPServerURL,
  isValidMCPSlug,
  mcpKeys,
  parseMCPImportJSON,
  parseMCPURITemplate,
  serverAllowsResourceBinding,
  suggestMCPSlug,
} from "./mcp";
import { mcpChinese, mcpEnglish } from "@/locales/mcp";

function makeServer(overrides: Partial<MCPServer> = {}): MCPServer {
  return {
    id: "mcp_01",
    slug: "kb",
    name: "Knowledge Base",
    url: "https://mcp.example.com/mcp",
    mode: "on_demand",
    headers: {},
    timeoutSeconds: 60,
    configVersion: 1,
    toolCount: 2,
    onDemandToolCount: 2,
    toolOverrideCount: 0,
    resourceCount: 0,
    resourceTemplateCount: 0,
    resourcesSupported: false,
    referenceCount: 0,
    lastSyncedAt: "2026-12-26T00:00:00Z",
    createdAt: "2026-12-26T00:00:00Z",
    updatedAt: "2026-12-26T00:00:00Z",
    ...overrides,
  };
}

function makeDetail(overrides: Partial<MCPServerDetail> = {}): MCPServerDetail {
  return {
    ...makeServer(),
    toolModes: {},
    tools: [
      { name: "kb_search", effectiveMode: "on_demand" },
      { name: "doc_write", effectiveMode: "on_demand" },
    ],
    resources: [],
    resourceTemplates: [],
    bots: [],
    automations: [],
    ...overrides,
  };
}

describe("mcp keys and scope helpers", () => {
  it("builds stable query keys", () => {
    expect(mcpKeys.all()).toEqual(["mcp-servers"]);
    expect(mcpKeys.list()).toEqual(["mcp-servers", "list"]);
    expect(mcpKeys.detail("mcp_123")).toEqual(["mcp-servers", "detail", "mcp_123"]);
  });

  it("enforces server disabled veto in effectiveMCPToolMode", () => {
    expect(effectiveMCPToolMode("disabled", "enabled")).toBe("disabled");
    expect(effectiveMCPToolMode("disabled", "on_demand")).toBe("disabled");
    expect(effectiveMCPToolMode("on_demand", "enabled")).toBe("enabled");
    expect(effectiveMCPToolMode("on_demand", "disabled")).toBe("disabled");
    expect(effectiveMCPToolMode("on_demand", undefined)).toBe("on_demand");
    expect(effectiveMCPToolMode("enabled", "on_demand")).toBe("on_demand");
    expect(effectiveMCPToolMode("enabled", "")).toBe("enabled");
  });

  it("identifies bindable servers and resource binding capability", () => {
    expect(isBindableMCPServer(makeServer({ mode: "on_demand", onDemandToolCount: 2 }))).toBe(true);
    expect(isBindableMCPServer(makeServer({ mode: "enabled", onDemandToolCount: 1 }))).toBe(true);
    expect(isBindableMCPServer(makeServer({ mode: "enabled", onDemandToolCount: 0, resourcesSupported: true }))).toBe(false);
    expect(isBindableMCPServer(makeServer({ mode: "on_demand", onDemandToolCount: 0, resourcesSupported: true }))).toBe(true);
    expect(isBindableMCPServer(makeServer({ mode: "on_demand", onDemandToolCount: 0, resourcesSupported: false }))).toBe(false);
    expect(isBindableMCPServer(makeServer({ mode: "disabled", onDemandToolCount: 3 }))).toBe(false);
    expect(isBindableMCPServer(makeServer({ lastSyncedAt: undefined, onDemandToolCount: 3 }))).toBe(false);

    expect(serverAllowsResourceBinding({ mode: "on_demand", resourcesSupported: true })).toBe(true);
    expect(serverAllowsResourceBinding({ mode: "enabled", resourcesSupported: true })).toBe(false);
    expect(serverAllowsResourceBinding({ mode: "on_demand", resourcesSupported: false })).toBe(false);
  });

  it("classifies bound tool status accurately without false stale on unsynced servers (U-6)", () => {
    expect(classifyBoundToolStatus(undefined, "kb_search")).toBe("missing_server");
    expect(classifyBoundToolStatus(makeDetail({ lastSyncedAt: undefined, tools: [] }), "kb_search")).toBe("unsynced");
    expect(classifyBoundToolStatus(makeDetail(), "kb_search")).toBe("on_demand");
    expect(
      classifyBoundToolStatus(
        makeDetail({
          tools: [{ name: "kb_search", overrideMode: "disabled" }],
          toolModes: { kb_search: "disabled" },
        }),
        "kb_search",
      ),
    ).toBe("disabled");
    expect(
      classifyBoundToolStatus(
        makeDetail({
          mode: "disabled",
          tools: [{ name: "kb_search", overrideMode: "enabled" }],
        }),
        "kb_search",
      ),
    ).toBe("disabled");
    expect(
      classifyBoundToolStatus(
        makeDetail({
          tools: [{ name: "kb_search" }],
          toolModes: { kb_search: "enabled" },
        }),
        "kb_search",
      ),
    ).toBe("enabled");
    expect(classifyBoundToolStatus(makeDetail(), "removed_tool")).toBe("stale");

    const fiveHundredTools = Array.from({ length: 500 }, (_, i) => ({ name: `tool_${i}` }));
    expect(classifyBoundToolStatus(makeDetail({ tools: fiveHundredTools }), "tool_501")).toBe("maybe_stale");
  });
});

describe("header, URL, slug, and conflict validation helpers", () => {
  it("validates header names and blocks forbidden headers", () => {
    expect(FORBIDDEN_MCP_HEADERS.has("host")).toBe(true);
    expect(FORBIDDEN_MCP_HEADERS.has("mcp-session-id")).toBe(true);
    expect(isValidMCPHeaderName("Authorization")).toBe(true);
    expect(isValidMCPHeaderName("X-Api-Key")).toBe(true);
    expect(isValidMCPHeaderName("Bad Header")).toBe(false);
    expect(isValidMCPHeaderName("")).toBe(false);

    expect(isForbiddenMCPHeaderName("Host")).toBe(true);
    expect(isForbiddenMCPHeaderName("Content-Length")).toBe(true);
    expect(isForbiddenMCPHeaderName("Mcp-Session-Id")).toBe(true);
    expect(isForbiddenMCPHeaderName("Mcp-Protocol-Version")).toBe(true);
    expect(isForbiddenMCPHeaderName("Origin")).toBe(true);
    expect(isForbiddenMCPHeaderName("Sec-Fetch-Site")).toBe(true);
    expect(isForbiddenMCPHeaderName("Authorization")).toBe(false);
  });

  it("validates MCP server URLs", () => {
    expect(isValidMCPServerURL("https://mcp.example.com/mcp")).toBe(true);
    expect(isValidMCPServerURL("http://127.0.0.1:3425/mcp/kb")).toBe(true);
    expect(isValidMCPServerURL("ftp://mcp.example.com/mcp")).toBe(false);
    expect(isValidMCPServerURL("https://user:pass@mcp.example.com/mcp")).toBe(false);
    expect(isValidMCPServerURL("https://user@mcp.example.com/mcp")).toBe(false);
    expect(isValidMCPServerURL("https://@mcp.example.com/mcp")).toBe(false);
    expect(isValidMCPServerURL(" https://mcp.example.com/mcp ")).toBe(false);
    expect(isValidMCPServerURL("not a url")).toBe(false);
  });

  it("validates and suggests MCP slugs", () => {
    expect(isValidMCPSlug("kb-1_a")).toBe(true);
    expect(isValidMCPSlug("KB")).toBe(false);
    expect(isValidMCPSlug("kb.dots")).toBe(false);
    expect(isValidMCPSlug("-leading")).toBe(false);
    expect(isValidMCPSlug("a".repeat(33))).toBe(false);

    expect(suggestMCPSlug("Feishu Bitable", "https://example.com")).toBe("feishu-bitable");
    expect(suggestMCPSlug("知识库", "https://docs.example.com/mcp")).toBe("docs-example-com");
    expect(suggestMCPSlug("本地服务", "http://127.0.0.1:3425/mcp/notion")).toBe("notion");
  });

  it("extracts 409 delete conflict payload", () => {
    const conflictErr = new ApiError(409, "in use", "req_1", {
      botIDs: ["bot_1"],
      automationIDs: ["auto_1"],
      bots: [{ id: "bot_1", name: "Customer Support", allTools: true }],
      automations: [{ id: "auto_1", name: "Daily Triage", tools: ["kb_search"] }],
    });
    expect(extractMCPDeleteConflict(conflictErr)).toEqual({
      botIDs: ["bot_1"],
      automationIDs: ["auto_1"],
      bots: [{ id: "bot_1", name: "Customer Support", allTools: true, tools: undefined }],
      automations: [{ id: "auto_1", name: "Daily Triage", allTools: undefined, tools: ["kb_search"] }],
    });
    expect(extractMCPDeleteConflict(new ApiError(400, "bad"))).toBeNull();
    expect(extractMCPDeleteConflict(new Error("boom"))).toBeNull();
  });
});

describe("parseMCPImportJSON", () => {
  it("reports empty, invalid JSON with line number, and missing mcpServers", () => {
    expect(parseMCPImportJSON("   ", new Set())).toEqual({ ok: false, errorCode: "empty" });

    const invalid = parseMCPImportJSON('{\n  "mcpServers": {\n    "kb": {\n      "url": "https://a.com"\n    },\n  }\n}', new Set());
    expect(invalid.ok).toBe(false);
    if (!invalid.ok) {
      expect(invalid.errorCode).toBe("invalid_json");
      expect(invalid.errorLine).toBe(6);
    }

    expect(parseMCPImportJSON('{"servers":{}}', new Set())).toEqual({
      ok: false,
      errorCode: "missing_mcp_servers",
    });
  });

  it("classifies importable HTTP entries, skipped entries, and env var headers without substituting", () => {
    const raw = JSON.stringify({
      mcpServers: {
        "Knowledge Base": {
          type: "streamable-http",
          url: "https://kb.example.com/mcp",
          headers: {
            Authorization: "Bearer ${KB_TOKEN}",
            "X-Tenant": "acme",
          },
        },
        "Local Stdio": {
          command: "npx",
          args: ["-y", "mcp-server-fs"],
        },
        "Old SSE": {
          type: "sse",
          url: "https://old.example.com/sse",
        },
        "Weird Proto": {
          type: "websocket",
          url: "https://ws.example.com",
        },
        "Missing URL": {
          type: "http",
        },
        "Bad URL": {
          url: "https://user:pass@bad.example.com/mcp",
        },
        "中文名称": {
          url: "https://cn.example.com/mcp",
        },
        "Existing": {
          url: "https://existing.example.com/mcp",
        },
        "Knowledge-Base": {
          url: "https://dup.example.com/mcp",
        },
      },
    });

    const result = parseMCPImportJSON(raw, new Set(["existing"]));
    expect(result.ok).toBe(true);
    if (!result.ok) return;

    expect(result.importable).toEqual([
      {
        key: "Knowledge Base",
        slug: "knowledge-base",
        name: "Knowledge Base",
        url: "https://kb.example.com/mcp",
        headers: {
          Authorization: "Bearer ${KB_TOKEN}",
          "X-Tenant": "acme",
        },
        envVarHeaders: ["Authorization"],
      },
    ]);

    expect(result.skipped).toEqual([
      { key: "Local Stdio", reason: "stdio" },
      { key: "Old SSE", reason: "sse" },
      { key: "Weird Proto", reason: "unsupported_type" },
      { key: "Missing URL", reason: "missing_url" },
      { key: "Bad URL", reason: "invalid_url" },
      { key: "中文名称", reason: "invalid_slug" },
      { key: "Existing", slug: "existing", reason: "existing_slug" },
      { key: "Knowledge-Base", slug: "knowledge-base", reason: "duplicate_slug" },
    ]);
  });
});

describe("RFC 6570 URI template helpers and byte formatting", () => {
  it("parses simple and reserved parameters and expands them accurately", () => {
    expect(parseMCPURITemplate("ticket://issues/{issue_id}")).toEqual({
      mode: "params",
      params: [{ name: "issue_id", reserved: false }],
    });
    expect(expandMCPURITemplate("ticket://issues/{issue_id}", { issue_id: "a/b 1" })).toBe(
      "ticket://issues/a%2Fb%201",
    );

    expect(parseMCPURITemplate("file:///{+path}")).toEqual({
      mode: "params",
      params: [{ name: "path", reserved: true }],
    });
    expect(expandMCPURITemplate("file:///{+path}", { path: "docs/my file%20#1?a=b&c=d" })).toBe(
      "file:///docs/my%20file%2520#1?a=b&c=d",
    );

    expect(parseMCPURITemplate("kb://{org}/{id}/ref/{id}")).toEqual({
      mode: "params",
      params: [
        { name: "org", reserved: false },
        { name: "id", reserved: false },
      ],
    });
  });

  it("falls back to raw mode for unsupported RFC 6570 operators or unmatched braces", () => {
    for (const tpl of [
      "kb://search{?q,page}",
      "kb://search{&page}",
      "kb://docs{/path*}",
      "kb://docs{.ext}",
      "kb://docs{;v}",
      "kb://docs{#frag}",
      "kb://docs/{a,b}",
      "kb://docs/{a:3}",
      "kb://docs/{unclosed",
      "kb://docs/extra}",
    ]) {
      expect(parseMCPURITemplate(tpl), tpl).toEqual({ mode: "raw", params: [] });
    }
  });

  it("rejects ui:// resource URIs and formats bytes in IEC units", () => {
    expect(isDisallowedResourceURI("ui://panel/1")).toBe(true);
    expect(isDisallowedResourceURI("UI://panel/1")).toBe(true);
    expect(isDisallowedResourceURI("kb://doc/1")).toBe(false);

    expect(formatMCPBytes(0)).toBe("0 B");
    expect(formatMCPBytes(512)).toBe("512 B");
    expect(formatMCPBytes(200 * 1024)).toBe("200 KiB");
    expect(formatMCPBytes(1024 * 1024)).toBe("1.0 MiB");
    expect(formatMCPBytes(Math.round(2.5 * 1024 * 1024 * 1024))).toBe("2.5 GiB");
  });

  it("formats masked header values safely for display without exceeding 20 chars on long tokens", () => {
    expect(formatMaskedHeaderDisplay("")).toBe("");
    expect(formatMaskedHeaderDisplay("Bearer ****1234")).toBe("Bearer ****1234");
    expect(formatMaskedHeaderDisplay("Bear****************9c1f")).toBe("Bear****************9c1f");

    const feishuJWTMask = `eyJh${"*".repeat(7859)}9c1f`;
    expect(feishuJWTMask.length).toBe(7867);
    const formatted = formatMaskedHeaderDisplay(feishuJWTMask);
    expect(formatted).toBe("eyJh••••9c1f");
    expect(formatted.length).toBeLessThanOrEqual(20);

    expect(formatMaskedHeaderDisplay("*".repeat(64))).toBe("••••");
    expect(formatMaskedHeaderDisplay(`ab${"*".repeat(40)}`)).toBe("ab••••");
    expect(formatMaskedHeaderDisplay(`${"*".repeat(40)}xy`)).toBe("••••xy");
  });

  it("extracts compact host and pathname from server URLs", () => {
    expect(formatMCPHostPath("https://bitable-mcp.example.com/mcp")).toBe(
      "bitable-mcp.example.com/mcp",
    );
    expect(formatMCPHostPath("http://127.0.0.1:27123/mcp")).toBe("127.0.0.1:27123/mcp");
    expect(formatMCPHostPath("https://kb.example.com/")).toBe("kb.example.com");
    expect(formatMCPHostPath("not-a-url")).toBe("not-a-url");
  });
});

describe("mcp locale catalog parity and form-spec hygiene", () => {
  it("keeps mcpEnglish and mcpChinese keys and placeholder slots synchronized without emojis or forbidden copy", () => {
    const enKeys = Object.keys(mcpEnglish).sort();
    const zhKeys = Object.keys(mcpChinese).sort();
    expect(zhKeys).toEqual(enKeys);

    const placeholders = (text: string) => [...text.matchAll(/\{([^{}]+)\}/g)].map((m) => m[1]).sort();
    const emojiRe = /\p{Extended_Pictographic}/u;
    const forbiddenNamesRe = /小灵|小助手|哨兵|小秘|宝宝|support-ling/i;
    const spatialRe = /左侧|右侧|上方|下方/;

    for (const key of enKeys as Array<keyof typeof mcpEnglish>) {
      const en = mcpEnglish[key];
      const zh = mcpChinese[key];
      expect(placeholders(zh), `placeholder mismatch for ${key}`).toEqual(placeholders(en));
      expect(emojiRe.test(en), `emoji in mcpEnglish.${key}`).toBe(false);
      expect(emojiRe.test(zh), `emoji in mcpChinese.${key}`).toBe(false);
      expect(forbiddenNamesRe.test(en), `pet name in mcpEnglish.${key}`).toBe(false);
      expect(forbiddenNamesRe.test(zh), `pet name in mcpChinese.${key}`).toBe(false);
      expect(spatialRe.test(zh), `spatial word in mcpChinese.${key}`).toBe(false);
    }
  });
});
