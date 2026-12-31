// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client, type Schemas } from "@/lib/api";
import { computePluginAttention } from "@/lib/plugin-helpers";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese } from "@/locales/plugins";
import { createAppRouter } from "@/router";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({
    matches: media.includes("min-width: 720px") || media.includes("min-width: 960px"),
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const ok = <T,>(data: T) => ({
  data: { code: "ok", data },
  response: new Response(null, { status: 200 }),
});

function renderApp(initialPath: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  const router = createAppRouter(qc, createMemoryHistory({ initialEntries: [initialPath] }));
  const rendered = render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { qc, router, ...rendered };
}

const fullDetailPlugin: Schemas["http.PluginDetailResp"] = {
  name: "daily-chat-analyst",
  title: "每日聊天洞察",
  description: "每日自动分析聊天记录并沉淀关键结论。",
  version: "0.2.0",
  author: "vibeidle",
  license: "MIT",
  repository: "https://github.com/example-org/daily-chat-analyst",
  origin: "installed",
  enabled: true,
  builtin: false,
  configurable: true,
  needsConfig: false,
  visibility: "workspace",
  visibilityOverride: "",
  autoUpdatePolicy: "",
  riskLevel: "standard",
  permissions: ["channels.read", "library.write", "events.write", "llm"],
  documents: ["README.md", "CHANGELOG.md"],
  pinnedPages: ["overview"],
  acceptedMounts: {
    panels: [{ panelID: "aside", slot: "channel.aside", channelTypes: ["discord"] }],
    actions: [],
  },
  source: {
    spec: "https://plugins.example.com/daily-chat-analyst/manifest.json",
    revision: "0.2.0",
    installedAt: "2026-12-20T09:00:00Z",
  },
  ui: {
    digest: "d".repeat(64),
    pages: [{ id: "overview", title: "每日洞察" }],
    panels: [{ id: "aside", title: "洞察侧栏", slot: "channel.aside", channelTypes: ["discord"] }],
    actions: [{ id: "summarize", title: "生成摘要", placement: "message.menu", channelTypes: ["discord"], open: "aside" }],
  },
  tools: [
    {
      name: "daily-chat-analyst.analyze-range",
      description: "分析指定天数内的群聊记录",
      readOnly: true,
      agentVisible: true,
      inputSchema: {
        type: "object",
        required: ["days"],
        properties: {
          days: { type: "number", description: "天数" },
          token: { type: "string", writeOnly: true },
        },
      },
    },
    {
      name: "daily-chat-analyst.internal-sync",
      description: "后台同步",
      readOnly: false,
      agentVisible: false,
      inputSchema: { type: "object", properties: {} },
    },
  ],
  hooks: [
    {
      point: "agent.prepare",
      script: "hooks/prepare.ts",
      calls: 12,
      avgMs: 14,
      maxMs: 42,
      failures: 1,
      lastError: "context quota exceeded",
      timeoutMs: 1000,
    },
    {
      point: "message.before_send",
      script: "hooks/before-send.ts",
      calls: 4,
      avgMs: 5,
      maxMs: 9,
      failures: 0,
      timeoutMs: 1000,
    },
  ],
  skills: [
    {
      id: "summary",
      name: "对话摘要",
      description: "提炼群聊关键决策",
      file: "skills/summary/SKILL.md",
      disabled: false,
      pluginReferenceCount: 2,
    },
  ],
  automationGroups: [
    {
      bot: {
        id: "bot_insight",
        slug: "daily-insight",
        name: "洞察助手",
        enabled: true,
        suspended: false,
        ownerPlugin: "daily-chat-analyst",
        createdAt: "2026-12-20T09:00:00Z",
        updatedAt: "2026-12-20T09:00:00Z",
      },
      enabledRuleCount: 2,
      totalRuleCount: 3,
      hasScriptRules: false,
      inCurrentManifest: true,
      referencingUserRuleCount: 1,
      referencingChatCount: 2,
      rules: [
        { id: "auto_1", name: "每日汇总", trigger: "cron", cron: "0 9 * * *", enabled: true, inCurrentManifest: true, actionKind: "agent" },
        { id: "auto_2", name: "每周回顾", trigger: "cron", cron: "0 18 * * 5", enabled: true, inCurrentManifest: true, actionKind: "tool" },
        { id: "auto_3", name: "节假日跳过", trigger: "manual", enabled: false, inCurrentManifest: true, actionKind: "agent" },
      ],
    },
    {
      bot: {
        id: "bot_script",
        slug: "risk-scanner",
        name: "脚本巡检 Bot",
        enabled: true,
        suspended: false,
        ownerPlugin: "daily-chat-analyst",
        createdAt: "2026-12-20T09:00:00Z",
        updatedAt: "2026-12-20T09:00:00Z",
      },
      enabledRuleCount: 1,
      totalRuleCount: 1,
      hasScriptRules: true,
      inCurrentManifest: true,
      referencingUserRuleCount: 0,
      referencingChatCount: 0,
      rules: [
        { id: "auto_s1", name: "脚本清理", trigger: "manual", enabled: true, inCurrentManifest: true, actionKind: "script", actionScript: "scripts/clean.ts" },
      ],
    },
  ],
  standaloneRules: [
    { id: "auto_solo_agent", name: "月度复盘", trigger: "manual", enabled: true, inCurrentManifest: true, actionKind: "agent" },
    { id: "auto_solo_script", name: "数据脚本", trigger: "manual", enabled: true, inCurrentManifest: true, actionKind: "script", actionScript: "scripts/metrics.ts" },
  ],
};

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Wave F1: Settings -> Plugins & Standalone Detail", () => {
  it("renders Installed list with attention badge, local-without-version chip, loadError, and 3-state uninstall dialogs", async () => {
    const gitLocalPkg: Schemas["http.PluginResp"] = {
      name: "expense-log",
      title: "报销记录",
      description: "本地自建记账",
      version: "",
      origin: "local",
      hasGit: true,
      enabled: true,
      builtin: false,
      documents: [],
      tools: [],
      riskLevel: "sandboxed",
    };
    const devPkg: Schemas["http.PluginResp"] = {
      name: "dev-helper",
      description: "开发中插件",
      version: "",
      origin: "dev",
      devDirectory: "/Users/dev/helper",
      enabled: false,
      builtin: false,
      documents: [],
      tools: [],
      riskLevel: "standard",
    };
    const brokenPkg: Schemas["http.PluginResp"] = {
      name: "broken-pkg",
      description: "",
      version: "",
      origin: "local",
      dirMissing: true,
      loadError: "plugin.json:3: unexpected token",
      enabled: false,
      builtin: false,
      documents: [],
      tools: [],
    };
    const pendingPkg: Schemas["http.PluginResp"] = {
      name: "fresh-local",
      description: "磁盘新发现待确认",
      version: "",
      origin: "local",
      enabled: false,
      approvalRequired: true,
      permissions: ["channels.read"],
      builtin: false,
      documents: [],
      tools: [],
    };

    const byName = new Map([gitLocalPkg, devPkg, brokenPkg, pendingPkg].map((p) => [p.name, p]));
    const deleteSpy = vi.spyOn(client, "DELETE").mockResolvedValue(ok({ name: "expense-log", uninstalled: true }) as never);
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { name?: string } } }) => {
      if (path === "/api/v1/plugins") return ok({ items: [gitLocalPkg, devPkg, brokenPkg, pendingPkg] });
      if (path === "/api/v1/plugins/{name}") {
        const target = byName.get(opts?.params?.path?.name ?? "");
        return ok(target ? { ...target, automationGroups: [], standaloneRules: [], skills: [] } : {});
      }
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: opts?.params?.path?.name ?? "", documents: [] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return ok({ items: [] });
      if (path === "/api/v1/views/plugins") return ok({ items: [], sidebarOrder: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/{name}/in-use") {
        return ok({ acceptedMounts: 0, activeAutomations: 0, ownTables: 1, pinnedPages: 0 });
      }
      return ok({ items: [] });
    }) as never);

    const { router } = renderApp("/settings/plugins");

    expect(await screen.findByText("报销记录")).toBeTruthy();
    const settingsNav = within(screen.getByRole("navigation", { name: "设置" }));
    expect(settingsNav.getByTitle("2 个插件需要处理").textContent).toBe("2");

    expect(screen.getAllByText(pluginsChinese.OriginLocal).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText(pluginsChinese.StatusLoadFailed)).toBeTruthy();
    expect(screen.getByText(pluginsChinese.StatusPendingApproval)).toBeTruthy();

    await router.navigate({ to: "/settings/plugins/installed/$name", params: { name: "expense-log" }, search: {} });
    fireEvent.keyDown(await screen.findByRole("button", { name: pluginsChinese.MoreActions }), { key: "ArrowDown" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: pluginsChinese.Uninstall }));
    let dlg = within(await screen.findByRole("dialog"));
    expect(dlg.getByRole("alert").textContent).toContain("包含 Git 仓库");
    expect(dlg.getByRole("button", { name: pluginsChinese.SwitchToDisable })).toBeTruthy();
    fireEvent.click(dlg.getByRole("checkbox"));
    fireEvent.click(dlg.getByRole("button", { name: pluginsChinese.Uninstall }));
    await waitFor(() =>
      expect(deleteSpy).toHaveBeenCalledWith("/api/v1/plugins/{name}", {
        params: { path: { name: "expense-log" }, query: { deleteData: true } },
      }),
    );

    await router.navigate({ to: "/settings/plugins/installed/$name", params: { name: "dev-helper" }, search: {} });
    fireEvent.keyDown(await screen.findByRole("button", { name: pluginsChinese.MoreActions }), { key: "ArrowDown" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: pluginsChinese.Uninstall }));
    dlg = within(await screen.findByRole("dialog"));
    expect(dlg.getByText(/仅解除挂载，不删除外部源码目录 \/Users\/dev\/helper/)).toBeTruthy();
    fireEvent.click(dlg.getByRole("button", { name: "取消" }));

    await router.navigate({ to: "/settings/plugins/installed/$name", params: { name: "broken-pkg" }, search: {} });
    fireEvent.keyDown(await screen.findByRole("button", { name: pluginsChinese.MoreActions }), { key: "ArrowDown" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: pluginsChinese.Uninstall }));
    dlg = within(await screen.findByRole("dialog"));
    expect(dlg.getByText(pluginsChinese.UninstallDirMissingLead)).toBeTruthy();
  });

  it("switches Discover action button between Search and Install, catches invalid source URLs, and handles local conflict in Review", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [] });
      if (path === "/api/v1/views/plugins") return ok({ items: [], sidebarOrder: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/catalog") {
        return ok({
          version: 1,
          plugins: [
            { name: "feishu-doc-sync", description: "同步飞书文档到资料库", version: "0.9.4", spec: "https://plugins.example.com/feishu-doc-sync/manifest.json", stars: 120 },
          ],
        });
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "expense-log",
            title: "报销记录",
            description: "同步报销单",
            version: "1.0.0",
            permissions: ["exec"],
            riskLevel: "elevated",
            digest: "f".repeat(64),
            conflict: {
              kind: "registered",
              existingOrigin: "local",
              existingPath: "~/.morning/plugins/expense-log",
              overwriteBlocked: true,
            },
          },
        });
      }
      return ok({});
    }) as never);

    const { router } = renderApp("/settings/plugins/discover");
    const input = await screen.findByRole("textbox", { name: pluginsChinese.DiscoverInputLabel });

    expect(screen.getByRole("button", { name: pluginsChinese.SearchAction })).toBeTruthy();

    fireEvent.change(input, { target: { value: "https://example.com/pkg/plugin.json" } });
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect((screen.getByRole("button", { name: pluginsChinese.Install }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.change(input, { target: { value: "https://plugins.example.com/expense-log/manifest.json" } });
    const installBtn = screen.getByRole("button", { name: pluginsChinese.Install }) as HTMLButtonElement;
    expect(installBtn.disabled).toBe(false);
    fireEvent.click(installBtn);

    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/plugins/review"));
    expect(await screen.findByText(pluginsChinese.ReviewConflictLocalTitle)).toBeTruthy();
    expect(screen.getByText(pluginsChinese.ReviewConflictLocalBody)).toBeTruthy();
    expect(screen.queryByRole("button", { name: pluginsChinese.Install })).toBeNull();
  });

  it("persists Global Settings (sidebarOrder, replacementOrder + null reset, update toggles) without any unregistered directory section", async () => {
    const patches: Record<string, unknown>[] = [];
    let currentSettings: Schemas["http.PluginSettingsResp"] = {
      checkUpdatesEnabled: true,
      defaultAutoUpdate: "manual",
      pinNewPagesDefault: true,
      sidebarOrder: ["alpha/main", "beta/main"],
      replacementOrder: { workspace: ["board-a", "board-b"] },
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugin-settings") return ok(currentSettings);
      if (path === "/api/v1/views/plugins") return ok({ items: [], sidebarOrder: currentSettings.sidebarOrder });
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            { name: "alpha", enabled: true, builtin: false, description: "A", documents: [], tools: [], pinnedPages: ["main"], ui: { digest: "a".repeat(64), pages: [{ id: "main", title: "Alpha Page" }] } },
            { name: "beta", enabled: true, builtin: false, description: "B", documents: [], tools: [], pinnedPages: ["main"], ui: { digest: "b".repeat(64), pages: [{ id: "main", title: "Beta Page" }] } },
            { name: "board-a", enabled: true, builtin: false, description: "BA", documents: [], tools: [], ui: { digest: "c".repeat(64), pages: [{ id: "ws", title: "看板 A", replaces: "workspace" }] } },
            { name: "board-b", enabled: true, builtin: false, description: "BB", documents: [], tools: [], ui: { digest: "d".repeat(64), pages: [{ id: "ws", title: "看板 B", replaces: "workspace" }] } },
          ],
        });
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "PATCH").mockImplementation((async (_path: string, opts?: { body?: Record<string, unknown> }) => {
      const body = opts?.body ?? {};
      patches.push(body);
      currentSettings = {
        ...currentSettings,
        ...(body.checkUpdatesEnabled !== undefined ? { checkUpdatesEnabled: Boolean(body.checkUpdatesEnabled) } : {}),
        ...(body.defaultAutoUpdate !== undefined ? { defaultAutoUpdate: body.defaultAutoUpdate as "manual" | "auto" } : {}),
        ...(body.pinNewPagesDefault !== undefined ? { pinNewPagesDefault: Boolean(body.pinNewPagesDefault) } : {}),
        ...(Array.isArray(body.sidebarOrder) ? { sidebarOrder: body.sidebarOrder as string[] } : {}),
      };
      return ok(currentSettings);
    }) as never);

    renderApp("/settings/plugins/settings");
    expect(await screen.findByText("Alpha Page")).toBeTruthy();
    expect(screen.queryByText(/未纳管/)).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "上移 Beta Page" }));
    await waitFor(() =>
      expect(patches).toContainEqual({ sidebarOrder: ["beta/main", "alpha/main"] }),
    );

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.GlobalResetOrder }));
    await waitFor(() =>
      expect(patches).toContainEqual({ replacementOrder: { workspace: null } }),
    );

    fireEvent.click(screen.getByRole("switch", { name: pluginsChinese.GlobalAutoInstallUpdates }));
    await waitFor(() =>
      expect(patches).toContainEqual({ defaultAutoUpdate: "auto" }),
    );
  });

  it("renders standalone Plugin Detail with 7 on-demand tabs, inline hooks, source viewer, tool playground, 3 detach dialogs, and version switch dryRun", async () => {
    const postCalls: { path: string; body?: unknown; params?: unknown }[] = [];
    const putCalls: { path: string; body?: unknown; params?: unknown }[] = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: { path?: string } } }) => {
      if (path === "/api/v1/plugins/{name}") return ok(fullDetailPlugin);
      if (path === "/api/v1/plugins") return ok({ items: [fullDetailPlugin] });
      if (path === "/api/v1/views/plugins") return ok({ items: [], sidebarOrder: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") {
        return ok({
          name: fullDetailPlugin.name,
          documents: [{ package: fullDetailPlugin.name, name: "README.md", path: "README.md", content: "# 每日聊天洞察\n\n真实文档正文" }],
        });
      }
      if (path === "/api/v1/plugins/{name}/config") {
        return ok({
          name: fullDetailPlugin.name,
          config: { webhook: "https://example.com" },
          defaults: { webhook: "" },
          schema: { type: "object", properties: { webhook: { type: "string", title: "Webhook" } } },
          overridden: true,
        });
      }
      if (path === "/api/v1/plugins/{name}/files") {
        const rel = opts?.params?.query?.path;
        if (!rel) {
          return ok({
            name: fullDetailPlugin.name,
            files: [
              { path: "plugin.json", size: 240, previewable: true },
              { path: "hooks/prepare.ts", size: 128, previewable: true },
              { path: "tools/analyze-range.ts", size: 160, previewable: true },
              { path: "skills/summary/SKILL.md", size: 90, previewable: true },
              { path: "assets/large.bin", size: 300000, previewable: false },
            ],
          });
        }
        if (rel === "plugin.json") {
          return ok({
            name: fullDetailPlugin.name,
            path: rel,
            size: 240,
            previewable: true,
            content: JSON.stringify({
              name: fullDetailPlugin.name,
              tools: { "analyze-range": { script: "tools/analyze-range.ts", redactInput: true } },
            }),
          });
        }
        if (rel === "assets/large.bin") {
          return ok({ name: fullDetailPlugin.name, path: rel, size: 300000, previewable: false, reason: "too_large" });
        }
        return ok({
          name: fullDetailPlugin.name,
          path: rel,
          size: 128,
          previewable: true,
          content: `// ${rel}\nexport default function run() { return true; }\n`,
        });
      }
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: fullDetailPlugin.name,
          sourceKind: "http",
          sourceSpec: fullDetailPlugin.source!.spec,
          currentVersion: "0.2.0",
          tracking: "latest",
          pinned: false,
          channels: { latest: "0.2.0" },
          versions: [
            { version: "0.2.0", current: true, channels: ["latest"], publishedAt: "2026-12-20", changelog: "- 新增指标" },
            { version: "0.1.0", current: false, publishedAt: "2026-12-10", changelog: "- 初始版本" },
          ],
        });
      }
      if (path === "/api/v1/plugins/{name}/logs") {
        return ok({ name: fullDetailPlugin.name, items: [{ seq: 1, timestamp: "2026-12-24T09:00:00Z", level: "error", source: "hook", frame: "agent.prepare", message: "context quota exceeded" }] });
      }
      if (path === "/api/v1/plugins/{name}/runtime") {
        return ok({
          name: fullDetailPlugin.name,
          events: [{ sequence: 1, type: "plugin.daily-chat-analyst.digest_ready", depth: 1, time: "2026-12-24T09:00:00Z", data: { count: 3 } }],
          http: [],
          kv: [{ key: "last_run", revision: 2, updatedAt: "2026-12-24T09:00:00Z", valueBytes: 32, valuePreview: "2026-12-24" }],
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown; params?: unknown }) => {
      postCalls.push({ path, body: opts?.body, params: opts?.params });
      if (path === "/api/v1/call") return ok({ output: JSON.stringify({ topics: 3 }) });
      if (path === "/api/v1/skills/{id}/detach") return ok({ disabledOriginalID: "daily-chat-analyst.summary", skill: { id: "summary_copy" } });
      if (path === "/api/v1/bots/{botID}/detach") return ok({ bot: { id: "bot_copy" }, automations: [], hasAgentRules: true, referencingChatCount: 2, referencingUserRuleCount: 1 });
      if (path === "/api/v1/automations/{automationID}/detach") return ok({ automation: { id: "auto_copy" }, permissionMode: "standard" });
      if (path === "/api/v1/plugins/{name}/switch-version") {
        const body = opts?.body as { dryRun?: boolean; target?: string };
        return ok({
          name: fullDetailPlugin.name,
          dryRun: Boolean(body?.dryRun),
          switched: !body?.dryRun,
          fromVersion: "0.2.0",
          toVersion: "0.1.0",
          target: "0.1.0",
          sourceSpec: "https://plugins.example.com/daily-chat-analyst/manifest.json#0.1.0",
          revision: "0.1.0",
          digest: "9".repeat(64),
          approvalRequired: false,
          removedBots: ["risk-scanner"],
          removedAutomations: ["clean-metrics"],
          unknownConfigKeys: ["webhook"],
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts?: { body?: unknown; params?: unknown }) => {
      putCalls.push({ path, body: opts?.body, params: opts?.params });
      return ok({});
    }) as never);

    renderApp("/settings/plugins/installed/daily-chat-analyst");

    expect(await screen.findByText("真实文档正文")).toBeTruthy();
    const hooksBtn = screen.getByRole("button", { name: /钩子：对话前准备、发送消息前/ });
    expect(hooksBtn).toBeTruthy();

    const tablist = within(screen.getByRole("tablist"));
    expect(tablist.getAllByRole("tab").map((t) => t.textContent?.trim())).toEqual([
      "介绍", "设置", "工具", "技能", "自动化", "版本", "运行",
    ]);
    const settingsTab = tablist.getByRole("tab", { name: "设置" });
    expect(settingsTab.querySelector(".bg-warning")).toBeNull();
    expect(screen.queryByText(/待确认/)).toBeNull();
    expect(screen.queryByRole("button", { name: "去确认" })).toBeNull();

    fireEvent.click(hooksBtn);
    const hookScriptBtn = await screen.findByRole("button", { name: "hooks/prepare.ts" });
    fireEvent.click(hookScriptBtn);

    const srcDialog = within(await screen.findByRole("dialog"));
    expect(srcDialog.getByText(pluginsChinese.ReadOnly)).toBeTruthy();
    const codeRegion = await srcDialog.findByRole("region", { name: "hooks/prepare.ts" });
    expect(codeRegion.textContent).toContain("export default function run()");
    fireEvent.click(srcDialog.getByRole("button", { name: "large.bin" }));
    expect(await srcDialog.findByText(pluginsChinese.SourceTooLarge)).toBeTruthy();
    expect((srcDialog.getByRole("button", { name: pluginsChinese.Copy }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(srcDialog.getByRole("button", { name: pluginsChinese.Close }));

    fireEvent.click(tablist.getByRole("tab", { name: "设置" }));
    expect(await screen.findByText(pluginsChinese.SettingsConfigCard)).toBeTruthy();
    expect(screen.getByText(pluginsChinese.SettingsPlacesCard)).toBeTruthy();
    const summarizeSwitch = screen.getByRole("switch", { name: "生成摘要" });
    expect(summarizeSwitch.getAttribute("aria-checked")).toBe("false");
    expect(screen.queryByRole("button", { name: "启用" })).toBeNull();
    fireEvent.click(summarizeSwitch);
    await waitFor(() =>
      expect(putCalls).toContainEqual(
        expect.objectContaining({
          path: "/api/v1/plugins/{name}/mounts",
          body: expect.objectContaining({
            actions: [{ actionID: "summarize", placement: "message.menu", channelTypes: ["discord"] }],
          }),
        }),
      ),
    );

    fireEvent.click(tablist.getByRole("tab", { name: "工具" }));
    expect(await screen.findByRole("button", { name: "tools/analyze-range.ts" })).toBeTruthy();
    expect(screen.queryByText(/Agent 工具/)).toBeNull();
    const daysInput = screen.getByLabelText("days");
    fireEvent.change(daysInput, { target: { value: "7" } });
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ToolsRun }));
    await waitFor(() =>
      expect(postCalls).toContainEqual(
        expect.objectContaining({
          path: "/api/v1/call",
          body: { name: "daily-chat-analyst.analyze-range", args: { days: 7 } },
        }),
      ),
    );
    expect(await screen.findByText(pluginsChinese.ToolsSuccess)).toBeTruthy();

    fireEvent.click(tablist.getByRole("tab", { name: "技能" }));
    expect(await screen.findByText("/daily-chat-analyst.summary")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.Copy }));
    let confirmDlg = within(await screen.findByRole("dialog"));
    expect(confirmDlg.getByText(/停用插件原版/)).toBeTruthy();
    fireEvent.click(confirmDlg.getByRole("button", { name: pluginsChinese.Copy }));
    await waitFor(() =>
      expect(postCalls).toContainEqual(
        expect.objectContaining({
          path: "/api/v1/skills/{id}/detach",
          params: { path: { id: "daily-chat-analyst.summary" } },
        }),
      ),
    );

    fireEvent.click(tablist.getByRole("tab", { name: "自动化" }));
    expect(await screen.findByText("已启用 · 2/3 条规则运行中")).toBeTruthy();
    const copyBtns = screen.getAllByRole("button", { name: pluginsChinese.Copy });
    fireEvent.click(copyBtns[0]!);
    confirmDlg = within(await screen.findByRole("dialog"));
    expect(confirmDlg.getByText(pluginsChinese.DetachAgentPermFact)).toBeTruthy();
    fireEvent.click(confirmDlg.getByRole("button", { name: pluginsChinese.Copy }));
    await waitFor(() =>
      expect(postCalls).toContainEqual(
        expect.objectContaining({
          path: "/api/v1/bots/{botID}/detach",
          params: { path: { botID: "bot_insight" } },
        }),
      ),
    );

    fireEvent.click(copyBtns[1]!);
    confirmDlg = within(await screen.findByRole("dialog"));
    expect(confirmDlg.getByText(/需要复刻整个插件/)).toBeTruthy();
    fireEvent.click(confirmDlg.getByRole("button", { name: "取消" }));

    fireEvent.click(copyBtns[2]!);
    confirmDlg = within(await screen.findByRole("dialog"));
    fireEvent.click(confirmDlg.getByRole("button", { name: pluginsChinese.Copy }));
    await waitFor(() =>
      expect(postCalls).toContainEqual(
        expect.objectContaining({
          path: "/api/v1/automations/{automationID}/detach",
          params: { path: { automationID: "auto_solo_agent" } },
        }),
      ),
    );

    fireEvent.click(tablist.getByRole("tab", { name: "版本" }));
    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.Rollback }));
    confirmDlg = within(await screen.findByRole("dialog"));
    expect(await confirmDlg.findByText(/1 个 Bot 会挂起/)).toBeTruthy();
    expect(confirmDlg.getByText(/1 条规则会挂起/)).toBeTruthy();
    expect(confirmDlg.getByText(/1 项配置在目标版本暂不生效/)).toBeTruthy();
    fireEvent.click(confirmDlg.getByRole("button", { name: pluginsChinese.Rollback }));
    await waitFor(() =>
      expect(postCalls).toContainEqual(
        expect.objectContaining({
          path: "/api/v1/plugins/{name}/switch-version",
          body: { target: "0.1.0", dryRun: false },
        }),
      ),
    );
  });

  it("Goal A & B: suppresses attention badges/banners for unmounted slots, renders switches for off slots, and hides deprecated channel.header placements", async () => {
    const headerOnlyDetail: Schemas["http.PluginDetailResp"] = {
      ...fullDetailPlugin,
      name: "legacy-header-pkg",
      title: "旧顶栏插件",
      configurable: false,
      needsConfig: false,
      hooks: [],
      tools: [],
      skills: [],
      automationGroups: [],
      standaloneRules: [],
      acceptedMounts: { panels: [], actions: [] },
      ui: {
        digest: "e".repeat(64),
        pages: [],
        panels: [],
        actions: [{ id: "open-legacy", title: "管理旧插件", placement: "channel.header", channelTypes: ["telegram"], open: "main" }],
      },
    };
    const unmountedPanelPkg: Schemas["http.PluginResp"] = {
      name: "calm-panel-pkg",
      title: "安静面板插件",
      description: "关闭显示位置不应出现告警",
      version: "1.0.0",
      origin: "installed",
      enabled: true,
      builtin: false,
      needsConfig: false,
      approvalRequired: false,
      riskLevel: "sandboxed",
      permissions: [],
      documents: [],
      tools: [],
      acceptedMounts: { panels: [], actions: [] },
      ui: {
        digest: "f".repeat(64),
        pages: [],
        panels: [{ id: "aside", title: "账号侧栏", slot: "channel.aside", channelTypes: ["telegram"] }],
        actions: [
          { id: "hdr", title: "管理 Telegram", placement: "channel.header", channelTypes: ["telegram"], open: "aside" },
          { id: "msg", title: "转存资料库", placement: "message.menu", channelTypes: ["telegram"], open: "aside" },
        ],
      },
    };
    const unmountedPanelDetail: Schemas["http.PluginDetailResp"] = {
      ...fullDetailPlugin,
      name: "calm-panel-pkg",
      title: "安静面板插件",
      configurable: false,
      needsConfig: false,
      hooks: [],
      tools: [],
      skills: [],
      automationGroups: [],
      standaloneRules: [],
      acceptedMounts: unmountedPanelPkg.acceptedMounts,
      ui: unmountedPanelPkg.ui,
    };

    expect(computePluginAttention(unmountedPanelPkg)).toEqual([]);

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { name?: string } } }) => {
      if (path === "/api/v1/plugins") return ok({ items: [unmountedPanelPkg] });
      if (path === "/api/v1/plugins/{name}") {
        const name = opts?.params?.path?.name;
        return ok(name === "legacy-header-pkg" ? headerOnlyDetail : unmountedPanelDetail);
      }
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: opts?.params?.path?.name ?? "", documents: [] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return ok({ items: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/remotes") return ok({ items: [] });
      return ok({});
    }) as never);

    const { router } = renderApp("/settings/plugins");
    expect(await screen.findByText("安静面板插件")).toBeTruthy();

    const settingsNav = screen.getByRole("navigation", { name: "设置" });
    const installedLink = within(settingsNav).getByRole("link", { name: pluginsChinese.NavInstalled });
    expect(installedLink.textContent?.trim()).toBe(pluginsChinese.NavInstalled);

    const needBtn = screen.getByRole("button", { name: new RegExp(pluginsChinese.NeedsAttention) });
    expect(needBtn.textContent).toContain("0");

    await router.navigate({ to: "/settings/plugins/installed/$name", params: { name: "calm-panel-pkg" }, search: { tab: "settings" } });
    expect(await screen.findByText(pluginsChinese.SettingsPlacesCard)).toBeTruthy();
    expect(screen.queryByText("管理 Telegram")).toBeNull();
    const panelSwitch = screen.getByRole("switch", { name: "账号侧栏" });
    const actionSwitch = screen.getByRole("switch", { name: "转存资料库" });
    expect(panelSwitch.getAttribute("aria-checked")).toBe("false");
    expect(actionSwitch.getAttribute("aria-checked")).toBe("false");
    expect(screen.queryByRole("button", { name: "启用" })).toBeNull();

    await router.navigate({ to: "/settings/plugins/installed/$name", params: { name: "legacy-header-pkg" }, search: { tab: "settings" } });
    expect(await screen.findByText(pluginsChinese.SettingsAccessUpdatesCard)).toBeTruthy();
    expect(screen.queryByText(pluginsChinese.SettingsPlacesCard)).toBeNull();
    expect(screen.queryByText("管理旧插件")).toBeNull();
  });
});
