import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { DetailActivityTab } from "@/components/plugins/detail/detail-activity-tab";
import { DetailIntroTab } from "@/components/plugins/detail/detail-intro-tab";
import { DetailSettingsTab } from "@/components/plugins/detail/detail-settings-tab";
import { DetailSkillsTab } from "@/components/plugins/detail/detail-skills-tab";
import { DetailToolsTab } from "@/components/plugins/detail/detail-tools-tab";
import { DetailVersionsTab } from "@/components/plugins/detail/detail-versions-tab";
import {
  PluginArchiveUpdateDialog,
  PluginDetachBotDialog,
  PluginForkDialog,
  PluginSwitchVersionDialog,
} from "@/components/plugins/plugin-dialogs";
import PluginsInstalledView from "@/components/plugins/plugins-installed-view";
import { PluginSourceDialog } from "@/components/plugins/plugin-source-dialog";
import { SkillsPanel } from "@/components/settings/skills-panel";
import { SkillDetailPage } from "@/pages/skill-detail";
import { outboxSenderDisplay } from "@/components/automations/outbox-detail-view";
import { client, type Principal, type Schemas } from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { isArchiveSpec, isIncompatibleMorningVersion, sourceKindOf, updateSwitchTargetOf } from "@/lib/plugin-helpers";
import { resolveReplacement } from "@/lib/plugin-replacements";
import { pluginKeys, usePluginSidebarOrder, useVisiblePluginCatalog } from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese, pt } from "@/locales/plugins";
import BotDetailPage from "@/pages/bot-detail";
import BotsPage from "@/pages/bots";
import OutboxPage from "@/pages/outbox";
import PluginDetailPage from "@/pages/plugin-detail";
import PluginsDiscoverPage from "@/pages/plugins-discover";
import PluginsGlobalSettingsPage from "@/pages/plugins-global-settings";
import PluginsReviewPage from "@/pages/plugins-review";

vi.hoisted(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    } as never;
  }
});

vi.mock("@/lib/auth", () => ({
  useSession: () => ({
    user: { subject: "admin", admin: true, kind: "local_admin" },
    isAdmin: true,
    loading: false,
  }),
}));

vi.mock("@/lib/events", () => ({
  useEvents: () => {},
}));

const ok = <T,>(data: T) => ({
  data: { code: "ok", data },
  response: new Response(JSON.stringify({ code: "ok", data }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  }),
});

function makeQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function makeBaseDetail(overrides: Partial<Schemas["http.PluginDetailResp"]> = {}): Schemas["http.PluginDetailResp"] {
  return {
    name: "daily-chat-analyst",
    title: "每日聊天洞察",
    description: "短描述",
    version: "0.2.0",
    epoch: "ep-1",
    digest: "a".repeat(64),
    origin: "installed",
    enabled: true,
    builtin: false,
    configurable: true,
    documents: ["README.md"],
    permissions: ["channels.read"],
    riskLevel: "standard",
    visibility: "admin",
    source: {
      spec: "https://plugins.example.com/daily-chat-analyst/manifest.json",
      revision: "0.2.0",
      installedAt: "2026-12-20T09:00:00Z",
    },
    tools: [],
    hooks: [],
    skills: [],
    automationGroups: [],
    standaloneRules: [],
    scanFindings: [],
    ...overrides,
  };
}

function renderWithRouter(initialPath: string, queryClient = makeQueryClient()) {
  const root = createRootRoute({ component: () => <Outlet /> });
  const installed = createRoute({ getParentRoute: () => root, path: "/settings/plugins", component: () => <div>Installed List</div> });
  const discover = createRoute({ getParentRoute: () => root, path: "/settings/plugins/discover", component: PluginsDiscoverPage });
  const review = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/review",
    validateSearch: (s: Record<string, unknown>) => ({
      source: typeof s.source === "string" ? s.source : undefined,
      name: typeof s.name === "string" ? s.name : undefined,
    }),
    component: PluginsReviewPage,
  });
  const settings = createRoute({ getParentRoute: () => root, path: "/settings/plugins/settings", component: PluginsGlobalSettingsPage });
  const detail = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
      view: typeof s.view === "string" ? s.view : undefined,
      doc: typeof s.doc === "string" ? s.doc : undefined,
      at: typeof s.at === "string" ? s.at : undefined,
      tool: typeof s.tool === "string" ? s.tool : undefined,
    }),
    component: PluginDetailPage,
  });
  const skills = createRoute({
    getParentRoute: () => root,
    path: "/ai/skills",
    validateSearch: (s: Record<string, unknown>) => ({
      edit: typeof s.edit === "string" ? s.edit : undefined,
      channel: typeof s.channel === "string" ? s.channel : undefined,
    }),
    component: SkillsPanel,
  });
  const skillDetail = createRoute({
    getParentRoute: () => root,
    path: "/ai/skills/$skillID",
    component: SkillDetailPage,
  });
  const app = createRoute({ getParentRoute: () => root, id: "app", component: () => <Outlet /> });
  const bots = createRoute({
    getParentRoute: () => app,
    path: "/bots",
    validateSearch: (s: Record<string, unknown>) => ({
      filter: typeof s.filter === "string" ? s.filter : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: BotsPage,
  });
  const botDetail = createRoute({
    getParentRoute: () => app,
    path: "/bots/$botID",
    validateSearch: (s: Record<string, unknown>) => ({
      filter: typeof s.filter === "string" ? s.filter : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: BotDetailPage,
  });
  const outbox = createRoute({
    getParentRoute: () => app,
    path: "/outbox",
    validateSearch: (s: Record<string, unknown>) => ({
      status: typeof s.status === "string" ? s.status : undefined,
      channelID: typeof s.channelID === "string" ? s.channelID : undefined,
      botID: typeof s.botID === "string" ? s.botID : undefined,
      authorKind: typeof s.authorKind === "string" ? s.authorKind : undefined,
      requested: typeof s.requested === "string" ? s.requested : undefined,
      q: typeof s.q === "string" ? s.q : undefined,
    }),
    component: OutboxPage,
  });
  const outboxDetail = createRoute({
    getParentRoute: () => app,
    path: "/outbox/$outboxID",
    component: () => <div>Outbox Detail</div>,
  });

  const routeTree = root.addChildren([
    installed,
    discover,
    review,
    settings,
    detail,
    skills,
    skillDetail,
    app.addChildren([bots, botDetail, outbox, outboxDetail]),
  ]);
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [initialPath] }) });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router as never} />
    </QueryClientProvider>,
  );
  return { ...view, router, queryClient };
}

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Wave F plugin UX review fixes (M1-M18 + polish)", () => {
  it("M1: calls tool with single full name, resolves custom script path, redacts form/JSON/history, and retries after error", async () => {
    const postCalls: unknown[] = [];
    let attempt = 0;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/files") {
        return ok({
          name: "daily-chat-analyst",
          path: "plugin.json",
          size: 120,
          previewable: true,
          content: JSON.stringify({
            name: "daily-chat-analyst",
            tools: {
              "analyze-range": { script: "scripts/custom-range.ts", redactInput: true },
              "ping": { script: "scripts/ping.ts" },
            },
          }),
        });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      attempt += 1;
      if (attempt === 1) {
        return {
          error: { code: "tool.failed", message: "temporary upstream failure" },
          response: new Response(JSON.stringify({ code: "tool.failed", message: "temporary upstream failure" }), { status: 500 }),
        };
      }
      return ok({ output: JSON.stringify({ ok: true }) });
    }) as never);

    const detail = makeBaseDetail({
      tools: [
        {
          name: "daily-chat-analyst.ping",
          description: "Ping",
          readOnly: true,
          agentVisible: true,
          inputSchema: { type: "object", properties: {} },
        },
        {
          name: "daily-chat-analyst.analyze-range",
          description: "分析范围",
          readOnly: true,
          agentVisible: true,
          inputSchema: {
            type: "object",
            required: ["days"],
            properties: {
              days: { type: "number", description: "天数" },
            },
          },
        },
      ],
    });

    const qc = makeQueryClient();
    render(
      <QueryClientProvider client={qc}>
        <DetailToolsTab
          detail={detail}
          initialTool="daily-chat-analyst.analyze-range"
          onOpenSource={vi.fn()}
          onViewLogs={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByRole("button", { name: "scripts/custom-range.ts" })).toBeTruthy();
    const daysInput = screen.getByLabelText("days") as HTMLInputElement;
    expect(daysInput.type).toBe("password");
    fireEvent.change(daysInput, { target: { value: "7" } });

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ConfigModeJson }));
    const jsonBox = screen.getByLabelText(`${pluginsChinese.ToolsInputTitle} JSON`) as HTMLTextAreaElement;
    expect(jsonBox.value).toContain("••••••••");
    expect(jsonBox.value).not.toContain("7");

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ToolsRun }));
    expect(await screen.findByText("temporary upstream failure")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ToolsRun }));
    expect(await screen.findByText(pluginsChinese.ToolsSuccess)).toBeTruthy();

    expect(postCalls).toHaveLength(2);
    expect(postCalls[0]).toEqual({
      path: "/api/v1/call",
      body: { name: "daily-chat-analyst.analyze-range", args: { days: 7 } },
    });
    expect(screen.getAllByText(/••••••••/).length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByText(/"days":7/)).toBeNull();
  });

  it("M3 + M4: preserves unsaved form and invalid JSON drafts across tabs, redacts writeOnly secrets in JSON, and preserves them on save", async () => {
    const putCalls: Array<{ path: string; body: unknown }> = [];
    const detail = makeBaseDetail();
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(detail);
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: detail.name, documents: [{ package: detail.name, path: "README.md", name: "README.md", description: "", content: "# Hello" }] });
      if (path === "/api/v1/plugin-settings") return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      if (path === "/api/v1/plugins") return ok({ items: [detail] });
      if (path === "/api/v1/plugins/{name}/config") {
        return ok({
          name: detail.name,
          config: { webhook: "https://old.example", apiKey: "" },
          defaults: { webhook: "", apiKey: "" },
          schema: {
            type: "object",
            properties: {
              webhook: { type: "string", title: "Webhook" },
              apiKey: { type: "string", title: "API Key", writeOnly: true },
            },
          },
          overridden: false,
        });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      putCalls.push({ path, body: opts?.body });
      return ok({});
    }) as never);

    const { router } = renderWithRouter("/settings/plugins/installed/daily-chat-analyst?tab=settings");
    const secretInput = (await screen.findByLabelText(/API Key/)) as HTMLInputElement;
    fireEvent.change(secretInput, { target: { value: "sk-fresh-secret-999" } });
    expect(await screen.findByText("1 处未保存")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ConfigModeJson }));
    const jsonArea = screen.getByLabelText(`${pluginsChinese.SettingsConfigCard} JSON`) as HTMLTextAreaElement;
    expect(jsonArea.value).not.toContain("sk-fresh-secret-999");
    expect(jsonArea.value).toContain("••••••••");

    fireEvent.change(jsonArea, {
      target: { value: JSON.stringify({ webhook: "https://new.example", apiKey: "••••••••" }, null, 2) },
    });

    const tablist = within(screen.getByRole("tablist"));
    fireEvent.click(tablist.getByRole("tab", { name: "介绍" }));
    expect(await screen.findByText("Hello")).toBeTruthy();
    fireEvent.click(tablist.getByRole("tab", { name: "设置" }));
    const jsonAreaAfter = (await screen.findByLabelText(`${pluginsChinese.SettingsConfigCard} JSON`)) as HTMLTextAreaElement;
    expect(jsonAreaAfter.value).toContain("https://new.example");
    expect(jsonAreaAfter.value).not.toContain("sk-fresh-secret-999");

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ConfigSave }));
    await waitFor(() =>
      expect(putCalls).toContainEqual({
        path: "/api/v1/plugins/{name}/config",
        body: { config: { webhook: "https://new.example", apiKey: "sk-fresh-secret-999" } },
      }),
    );

    fireEvent.change(screen.getByLabelText(`${pluginsChinese.SettingsConfigCard} JSON`), {
      target: { value: "{ broken json" },
    });
    expect(await screen.findByText(pluginsChinese.ConfigInvalidJson)).toBeTruthy();
    fireEvent.click(tablist.getByRole("tab", { name: "介绍" }));
    expect(await screen.findByText("Hello")).toBeTruthy();
    fireEvent.click(tablist.getByRole("tab", { name: "设置" }));
    expect(((await screen.findByLabelText(`${pluginsChinese.SettingsConfigCard} JSON`)) as HTMLTextAreaElement).value).toBe("{ broken json");

    void router.navigate({ to: "/settings/plugins" });
    const leaveDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(leaveDlg).getByRole("button", { name: pluginsChinese.SettingsLeaveCancel }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(router.state.location.pathname).toBe("/settings/plugins/installed/daily-chat-analyst");
    expect((screen.getByLabelText(`${pluginsChinese.SettingsConfigCard} JSON`) as HTMLTextAreaElement).value).toBe("{ broken json");

    void router.navigate({ to: "/settings/plugins" });
    const leaveDlg2 = await screen.findByRole("alertdialog");
    fireEvent.click(within(leaveDlg2).getByRole("button", { name: pluginsChinese.SettingsLeaveConfirm }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/plugins"));
  });

  it("M5: waits for plugin impact detail before enabling Copy/Disable on BotDetailPage and blocks silent fallback on BotsPage error", async () => {
    let resolveDetail!: (val: unknown) => void;
    const detailPromise = new Promise((r) => {
      resolveDetail = r;
    });
    const pluginBot: Schemas["http.BotResp"] = {
      id: "bot_1",
      slug: "insight",
      name: "洞察 Bot",
      enabled: true,
      suspended: false,
      ownerPlugin: "daily-chat-analyst",
      automationCount: 2,
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-20T00:00:00Z",
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return ok({ items: [pluginBot] });
      if (path === "/api/v1/bots/{botID}") return ok(pluginBot);
      if (path === "/api/v1/automations") return ok({ items: [] });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}") return detailPromise as never;
      return ok({});
    }) as never);

    renderWithRouter("/bots/bot_1");
    const copyBtn = (await screen.findByRole("button", { name: pluginsChinese.Copy })) as HTMLButtonElement;
    expect(copyBtn.disabled).toBe(true);
    const disableSwitch = screen.getByRole("switch") as HTMLButtonElement;
    expect(disableSwitch.disabled).toBe(true);

    resolveDetail(
      ok(
        makeBaseDetail({
          automationGroups: [
            {
              bot: pluginBot,
              enabledRuleCount: 1,
              totalRuleCount: 1,
              hasScriptRules: true,
              inCurrentManifest: true,
              referencingUserRuleCount: 1,
              referencingChatCount: 2,
              rules: [{ id: "auto_1", name: "脚本规则", trigger: "manual", enabled: true, inCurrentManifest: true, actionKind: "script" }],
            },
          ],
        }),
      ),
    );

    await waitFor(() => expect(copyBtn.disabled).toBe(false));
    fireEvent.click(copyBtn);
    const forkGuide = await screen.findByRole("dialog");
    expect(forkGuide.textContent).toContain(pluginsChinese.DetachForkWholePlugin);

    cleanup();
    const errToast = vi.spyOn(toast, "error");
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return ok({ items: [pluginBot] });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}") {
        return {
          error: { code: "internal", message: "plugin detail unavailable" },
          response: new Response(JSON.stringify({ code: "internal", message: "plugin detail unavailable" }), { status: 500 }),
        };
      }
      return ok({});
    }) as never);

    renderWithRouter("/bots");
    const listSwitch = await screen.findByRole("switch");
    fireEvent.click(listSwitch);
    await waitFor(() => expect(errToast).toHaveBeenCalled());
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("M6: renders real scanFindings (auto-expanded) and engines.morning, and never claims clean when scanFindings is missing", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "pkg", documents: [] });
      return ok({});
    }) as never);

    const detailWithFindings = makeBaseDetail({
      configurable: false,
      viewError: "",
      engines: { morning: ">=0.2.0" },
      scanFindings: [
        { severity: "warn", category: "hook", file: "hooks/prepare.js", line: 12, message: "Intercepts agent.prepare lifecycle" },
      ],
    });
    const { rerender } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailIntroTab detail={detailWithFindings} onNavigateTab={vi.fn()} onOpenTable={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(screen.getByText("morning >=0.2.0")).toBeTruthy();
    expect(screen.getByText("Intercepts agent.prepare lifecycle")).toBeTruthy();
    expect(screen.queryByText("hooks/prepare.js:12")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: formatMessage(pluginsChinese.ScanViewCodeLocations, { count: 1 }) }));
    expect(screen.getByText("hooks/prepare.js:12")).toBeTruthy();
    expect(screen.queryByText(pluginsChinese.IntroTechScanClean)).toBeNull();

    const detailMissingScan = makeBaseDetail({ configurable: false, scanFindings: undefined });
    rerender(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailIntroTab detail={detailMissingScan} onNavigateTab={vi.fn()} onOpenTable={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(screen.getByText(pluginsChinese.IntroTechScanUnavailable)).toBeTruthy();
    expect(screen.queryByText(pluginsChinese.IntroTechScanClean)).toBeNull();
  });

  it("M7 + M14: preserves tracked channel on banner update, sends track changes through dryRun dialog, and reports real per-plugin check-updates state", async () => {
    const switchCalls: unknown[] = [];
    const detail = makeBaseDetail({
      update: { state: "available", current: "0.2.0", revision: "0.2.1", approvalRequired: false },
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(detail);
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: detail.name, documents: [] });
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: detail.name,
          sourceKind: "http",
          sourceSpec: detail.source!.spec,
          currentVersion: "0.2.0",
          tracking: "latest",
          pinned: false,
          channels: { latest: "0.2.1", beta: "0.3.0-beta.1" },
          versions: [
            { version: "0.2.1", channels: ["latest"], publishedAt: "2026-12-24" },
            { version: "0.2.0", current: true, publishedAt: "2026-12-20" },
          ],
        });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/api/v1/plugins/{name}/switch-version") {
        switchCalls.push(opts?.body);
        const b = opts?.body as { target?: string; dryRun?: boolean };
        return ok({
          name: detail.name,
          dryRun: Boolean(b?.dryRun),
          switched: !b?.dryRun,
          fromVersion: "0.2.0",
          toVersion: "0.2.1",
          target: b?.target ?? "latest",
          sourceSpec: detail.source!.spec,
          revision: "0.2.1",
          digest: "b".repeat(64),
          approvalRequired: false,
        });
      }
      if (path === "/api/v1/plugins/check-updates") {
        return ok({
          items: {
            [detail.name]: { state: "error", current: "0.2.0", message: "upstream 502" },
          },
        });
      }
      return ok({});
    }) as never);

    const errToast = vi.spyOn(toast, "error");
    renderWithRouter("/settings/plugins/installed/daily-chat-analyst");

    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.Update }));
    const dlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(switchCalls).toContainEqual({ target: "latest", dryRun: true }),
    );
    fireEvent.click(within(dlg).getByRole("button", { name: pluginsChinese.Update }));
    await waitFor(() =>
      expect(switchCalls).toContainEqual({ target: "latest", dryRun: false }),
    );

    const onReqSwitch = vi.fn();
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab detail={{ ...detail, update: { state: "current", current: "0.2.0" } }} onRequestSwitch={onReqSwitch} />
      </QueryClientProvider>,
    );
    const select = await screen.findByLabelText(pluginsChinese.TrackSelectLabel);
    expect(within(select).queryByRole("option", { name: /固定/ })).toBeNull();

    const qc = makeQueryClient();
    cleanup();
    render(
      <QueryClientProvider client={qc}>
        <DetailVersionsTab
          detail={makeBaseDetail({
            source: { spec: "https://cdn.example/pkg.zip", revision: "1.0.0", installedAt: "2026-12-20T00:00:00Z" },
            update: { state: "current", current: "1.0.0" },
          })}
          onRequestSwitch={vi.fn()}
        />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.CheckUpdates }));
    await waitFor(() => expect(errToast).toHaveBeenCalledWith("upstream 502"));
  });

  it("M8: direct archive version tab skips /versions and completes escalated update via validate + approvedDigests", async () => {
    const getSpy = vi.spyOn(client, "GET");
    const postCalls: Array<{ path: string; body: unknown }> = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "zip-tool",
          version: "2.0.0",
          description: "Archive v2",
          digest: "e".repeat(64),
          permissions: ["channels.read", "net"],
          findings: [],
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: true });
      return ok({});
    }) as never);

    const archivePkg = makeBaseDetail({
      name: "zip-tool",
      version: "1.0.0",
      permissions: ["channels.read"],
      source: {
        spec: "https://cdn.example/zip-tool.zip",
        revision: "1.0.0",
        integrity: "sha256-abc",
        installedAt: "2026-12-20T00:00:00Z",
      },
      update: { state: "available", current: "1.0.0", revision: "2.0.0", approvalRequired: true },
    });

    const onArchiveUpdate = vi.fn();
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab detail={archivePkg} onRequestSwitch={vi.fn()} onRequestArchiveUpdate={onArchiveUpdate} />
      </QueryClientProvider>,
    );
    expect(screen.getByText(pluginsChinese.VersionsArchiveNote)).toBeTruthy();
    expect(getSpy).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ReviewAndUpdate }));
    expect(onArchiveUpdate).toHaveBeenCalledTimes(1);

    const onUpdated = vi.fn();
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginArchiveUpdateDialog pkg={archivePkg} onClose={vi.fn()} onUpdated={onUpdated} />
      </QueryClientProvider>,
    );
    const approveCheck = await screen.findByRole("checkbox");
    const updateBtn = screen.getByRole("button", { name: pluginsChinese.Update }) as HTMLButtonElement;
    expect(updateBtn.disabled).toBe(true);
    fireEvent.click(approveCheck);
    expect(updateBtn.disabled).toBe(false);
    fireEvent.click(updateBtn);
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["zip-tool"], approvedDigests: { "zip-tool": "e".repeat(64) } },
      }),
    );
    expect(onUpdated).toHaveBeenCalledWith("zip-tool", "2.0.0");
  });

  it("M9: review page shows real channels/versions, renders real README/CHANGELOG, and resets exec checkbox on version switch", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugin-settings") return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.2.0" });
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: { source?: string } }) => {
      if (path === "/api/v1/plugins/resolve-source") {
        const isBeta = opts?.body?.source?.includes("#beta");
        return ok({
          kind: "plugin",
          plugin: {
            name: "multi-ver",
            version: isBeta ? "2.0.0-beta.1" : "1.0.0",
            description: "简短介绍",
            readme: isBeta ? "# Beta Readme正文" : "# Stable Readme正文",
            changelog: isBeta ? "## Beta 变更日志" : "## Stable 变更日志",
            digest: isBeta ? "2".repeat(64) : "1".repeat(64),
            permissions: ["exec"],
            channels: { latest: "1.0.0", beta: "2.0.0-beta.1" },
            availableVersions: [
              { version: "2.0.0-beta.1", publishedAt: "2026-12-24", channels: ["beta"] },
              { version: "1.0.0", publishedAt: "2026-12-20", channels: ["latest"], current: !isBeta },
              { version: "0.9.0", publishedAt: "2026-12-10" },
            ],
          },
        });
      }
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/review?source=https%3A%2F%2Fplugins.example%2Fmulti%2Fmanifest.json");
    expect(await screen.findByText("Stable Readme正文")).toBeTruthy();

    const execCheck = screen.getByRole("checkbox", { name: pluginsChinese.ReviewAgreeExec });
    fireEvent.click(execCheck);
    expect(execCheck.getAttribute("data-state")).toBe("checked");

    fireEvent.click(screen.getByRole("button", { name: /latest/i }));
    expect(screen.getByRole("option", { name: /0\.9\.0/ })).toBeTruthy();
    fireEvent.click(screen.getByRole("option", { name: /^beta/ }));

    expect(await screen.findByText("Beta Readme正文")).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: pluginsChinese.ReviewAgreeExec }).getAttribute("data-state")).toBe("unchecked");
  });

  it("M10: discover page filters by real category, sorts recently updated by updatedAt, and displays engines compatibility badge", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "0.2.0" });
      if (path === "/api/v1/plugins") return ok({ items: [] });
      if (path === "/api/v1/plugins/catalog") {
        return ok({
          version: 1,
          plugins: [
            {
              name: "old-high-ver",
              spec: "https://plugins.example/old/manifest.json",
              description: "Contains skill keyword but real category is dev",
              version: "9.0.0",
              category: "dev",
              updatedAt: "2026-12-20T00:00:00Z",
            },
            {
              name: "new-low-ver",
              spec: "https://plugins.example/new/manifest.json",
              description: "Fresh release needing newer Morning",
              version: "1.0.0",
              category: "workflow",
              updatedAt: "2026-12-25T00:00:00Z",
              engines: { morning: ">=2.0.0" },
            },
          ],
        });
      }
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/discover");
    expect(await screen.findByText("需要 morning 2.0.0")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.DiscoverSortNew }));
    const buttons = screen.getAllByRole("button").filter((b) => b.textContent?.includes("-ver"));
    expect(buttons[0]?.textContent).toContain("new-low-ver");
    expect(buttons[1]?.textContent).toContain("old-high-ver");

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.DiscoverCatSkills }));
    expect(screen.getByText(pluginsChinese.DiscoverNoMatches)).toBeTruthy();
  });

  it("M11: toggling off sole replacement persists [\"$native\"] and restores native host page", async () => {
    const patchCalls: unknown[] = [];
    const replPkg = makeBaseDetail({
      name: "lib-pro",
      configurable: false,
      ui: {
        digest: "c".repeat(64),
        pages: [{ id: "main", title: "超级资料库", replaces: "workspace" }],
      },
    });
    let currentOrder: Record<string, string[]> = {};
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [replPkg] });
      if (path === "/api/v1/plugin-settings") {
        return ok({
          checkUpdatesEnabled: true,
          defaultAutoUpdate: "manual",
          pinNewPagesDefault: true,
          sidebarOrder: [],
          replacementOrder: currentOrder,
        });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "PATCH").mockImplementation((async (path: string, opts?: { body?: { replacementOrder?: Record<string, string[] | null> } }) => {
      patchCalls.push({ path, body: opts?.body });
      if (opts?.body?.replacementOrder?.workspace) {
        currentOrder = { workspace: opts.body.replacementOrder.workspace };
      } else {
        currentOrder = {};
      }
      return ok({
        checkUpdatesEnabled: true,
        defaultAutoUpdate: "manual",
        pinNewPagesDefault: true,
        sidebarOrder: [],
        replacementOrder: currentOrder,
      });
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailSettingsTab detail={replPkg} onDirtyChange={vi.fn()} />
      </QueryClientProvider>,
    );
    const sw = await screen.findByRole("switch", { name: "超级资料库" });
    await waitFor(() => expect(sw.getAttribute("data-state")).toBe("checked"));
    fireEvent.click(sw);

    await waitFor(() =>
      expect(patchCalls).toContainEqual({
        path: "/api/v1/plugin-settings",
        body: { replacementOrder: { workspace: ["$native"] } },
      }),
    );
    await waitFor(() => expect(sw.getAttribute("data-state")).toBe("unchecked"));
    expect(resolveReplacement([replPkg], "workspace", "zh-Hans", true, { workspace: ["$native"] })).toBeNull();
  });

  it("M12: hook cards filter logs by source === 'hook' && frame === hook.point without cross-talk", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/logs") {
        return ok({
          name: "hook-pkg",
          items: [
            { seq: 1, timestamp: "2026-12-24T09:00:00Z", level: "error", source: "hook", frame: "agent.prepare", message: "prepare-only failure" },
            { seq: 2, timestamp: "2026-12-24T09:01:00Z", level: "warn", source: "hook", frame: "tool.before", message: "tool-before-only warning" },
          ],
        });
      }
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/runtime") return ok({ name: "hook-pkg", events: [], http: [], kv: [] });
      return ok({});
    }) as never);

    const detail = makeBaseDetail({
      name: "hook-pkg",
      hooks: [
        { point: "agent.prepare", script: "hooks/prepare.ts", calls: 3, avgMs: 5, maxMs: 9, failures: 1, timeoutMs: 1000 },
        { point: "tool.before", script: "hooks/tool.ts", calls: 2, avgMs: 4, maxMs: 7, failures: 0, timeoutMs: 1000 },
      ],
    });

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailActivityTab
          detail={detail}
          initialView="hooks"
          onOpenSource={vi.fn()}
          onReload={vi.fn()}
          onUndo={vi.fn()}
          onRequestKillJob={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const prepareHeading = await screen.findByText("对话前准备");
    const prepareCard = prepareHeading.closest("section")!;
    const toolHeading = screen.getByText("调用工具前");
    const toolCard = toolHeading.closest("section")!;

    await waitFor(() => {
      expect(prepareCard.textContent).toContain("prepare-only failure");
      expect(prepareCard.textContent).not.toContain("tool-before-only warning");
      expect(toolCard.textContent).toContain("tool-before-only warning");
      expect(toolCard.textContent).not.toContain("prepare-only failure");
    });
  });

  it("M13: navigating to /ai/skills?edit=<id> redirects to the full-page skill editor", async () => {
    const copiedSkill: Schemas["http.SkillResp"] = {
      id: "summary_2",
      name: "对话摘要副本",
      description: "副本描述",
      content: "# 副本正文",
      source: "user",
      readOnly: false,
      disabled: false,
      overridden: false,
      createdAt: "2026-12-24T00:00:00Z",
      updatedAt: "2026-12-24T00:00:00Z",
    };
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/skills") return ok({ items: [copiedSkill], pagination: {} });
      if (path === "/api/v1/skills/{id}") return ok(copiedSkill);
      return ok({});
    }) as never);

    const { router } = renderWithRouter("/ai/skills?edit=summary_2");
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/summary_2"));
    expect(await screen.findByDisplayValue("对话摘要副本")).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("M4: detaching a plugin skill on PluginDetailPage and clicking toast Edit navigates to /ai/skills/<id>?edit=1 in edit mode", async () => {
    const pkg = makeBaseDetail({
      name: "acme",
      title: "Acme",
      skills: [{ id: "acme.triage", name: "Triage", description: "Sort issues", disabled: false, pluginReferenceCount: 0 }],
    });
    const copiedSkill: Schemas["http.SkillResp"] = {
      id: "triage_copy",
      name: "Triage Copy",
      description: "Sort issues",
      content: "# Triage",
      source: "user",
      readOnly: false,
      disabled: false,
      overridden: false,
    };
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(pkg);
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "acme", documents: [] });
      if (path === "/api/v1/skills/{id}") return ok(copiedSkill);
      return ok({ items: [], pagination: {} });
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/skills/{id}/detach") {
        return ok({ skill: copiedSkill, disabledOriginalID: "acme.triage" });
      }
      return ok({});
    }) as never);
    let capturedAction: (() => void) | undefined;
    vi.spyOn(toast, "success").mockImplementation(((_msg: unknown, opts?: { action?: { onClick?: () => void } }) => {
      capturedAction = opts?.action?.onClick;
      return "toast-id";
    }) as never);

    const { router } = renderWithRouter("/settings/plugins/installed/acme?tab=skills");
    fireEvent.click(await screen.findByRole("button", { name: "复制" }));
    const confirmDlg = await screen.findByRole("dialog");
    fireEvent.click(within(confirmDlg).getByRole("button", { name: "复制" }));
    await waitFor(() => expect(capturedAction).toBeDefined());

    capturedAction!();
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/skills/triage_copy"));
    expect((router.state.location.search as { edit?: string }).edit).toBe("1");
    expect(await screen.findByDisplayValue("Triage Copy")).toBeTruthy();
  });

  it("M15: package names 'discover', 'review', and 'settings' route to PluginDetailPage without colliding with static routes", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { name?: string } } }) => {
      if (path === "/api/v1/plugins/{name}") {
        const n = opts?.params?.path?.name ?? "discover";
        return ok(makeBaseDetail({ name: n, title: `Pkg ${n}` }));
      }
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "x", documents: [] });
      return ok({});
    }) as never);

    for (const pkgName of ["discover", "review", "settings"]) {
      cleanup();
      renderWithRouter(`/settings/plugins/installed/${pkgName}`);
      expect(await screen.findByText(`Pkg ${pkgName}`)).toBeTruthy();
    }
  });

  it("M16: outboxSenderDisplay attributes standalone plugin rules and separates Bot origin from user rule origin", () => {
    const standaloneRes = outboxSenderDisplay(
      { id: "ob_1", authorKind: "run", automationID: "auto_solo", status: "draft", requested: "draft" } as Schemas["http.OutboxTaskResp"],
      { automation: { id: "auto_solo", name: "晚报汇总", ownerPlugin: "daily-chat-analyst" } },
    );
    expect(standaloneRes.name).toBe("晚报汇总");
    expect(standaloneRes.pluginBadge).toBe("daily-chat-analyst");
    expect(standaloneRes.ruleOwnerPlugin).toBe("daily-chat-analyst");

    const userRuleWithPluginBot = outboxSenderDisplay(
      { id: "ob_2", authorKind: "run", botID: "bot_1", botName: "洞察助手", automationID: "auto_user", status: "draft", requested: "draft" } as Schemas["http.OutboxTaskResp"],
      {
        bot: { id: "bot_1", name: "洞察助手", ownerPlugin: "daily-chat-analyst" },
        automation: { id: "auto_user", name: "我的自建规则", ownerPlugin: "" },
      },
    );
    expect(userRuleWithPluginBot.name).toBe("洞察助手");
    expect(userRuleWithPluginBot.botOwnerPlugin).toBe("daily-chat-analyst");
    expect(userRuleWithPluginBot.ruleOwnerPlugin).toBeUndefined();
    expect(userRuleWithPluginBot.ruleNote).toBe("我的自建规则");
  });

  it("M17: rolled-back suspended historical Bot group and standalone rule remain visible in Automation tab with Copy disabled", async () => {
    const detail = makeBaseDetail({
      version: "1.0.0",
      automationGroups: [
        {
          bot: {
            id: "bot_hist",
            slug: "hist-bot",
            name: "历史 Bot",
            enabled: true,
            suspended: true,
            ownerPlugin: "daily-chat-analyst",
            createdAt: "2026-12-20T00:00:00Z",
            updatedAt: "2026-12-20T00:00:00Z",
          },
          enabledRuleCount: 0,
          totalRuleCount: 1,
          hasScriptRules: false,
          inCurrentManifest: false,
          referencingUserRuleCount: 0,
          referencingChatCount: 0,
          rules: [{ id: "auto_h1", name: "历史组规则", trigger: "manual", enabled: true, suspended: true, inCurrentManifest: false, actionKind: "agent" }],
        },
      ],
      standaloneRules: [
        { id: "auto_h2", name: "历史独立规则", trigger: "manual", enabled: true, suspended: true, inCurrentManifest: false, actionKind: "agent" },
      ],
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(detail);
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: detail.name, documents: [] });
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/installed/daily-chat-analyst?tab=automation");
    expect(await screen.findByText("历史 Bot")).toBeTruthy();
    expect(screen.getByText("历史独立规则")).toBeTruthy();
    expect(screen.getAllByText(pluginsChinese.AutoStatusSuspended).length).toBeGreaterThanOrEqual(2);
    for (const btn of screen.getAllByRole("button", { name: pluginsChinese.Copy })) {
      expect((btn as HTMLButtonElement).disabled).toBe(true);
    }
    for (const sw of screen.getAllByRole("switch")) {
      if (sw.getAttribute("aria-label")?.includes("历史")) {
        expect(sw.getAttribute("data-state")).toBe("checked");
        expect((sw as HTMLButtonElement).disabled).toBe(true);
      }
    }
  });

  it("M18: plugin-files query refetches fresh content immediately when versionKey (digest/epoch) changes", async () => {
    let version = "v2";
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: { path?: string } } }) => {
      if (path === "/api/v1/plugins/{name}/files") {
        const rel = opts?.params?.query?.path;
        if (!rel) return ok({ name: "pkg", files: [{ path: "skills/a.md", size: 20, previewable: true }] });
        return ok({ name: "pkg", path: rel, size: 20, previewable: true, content: `CONTENT_${version}` });
      }
      return ok({});
    }) as never);

    const qc = makeQueryClient();
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <PluginSourceDialog open onOpenChange={vi.fn()} pluginName="pkg" initialFile="skills/a.md" versionKey="d2:e2" />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("CONTENT_v2")).toBeTruthy();

    version = "v1";
    rerender(
      <QueryClientProvider client={qc}>
        <PluginSourceDialog open onOpenChange={vi.fn()} pluginName="pkg" initialFile="skills/a.md" versionKey="d1:e1" />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("CONTENT_v1")).toBeTruthy();

    cleanup();
    version = "v2";
    const qc2 = makeQueryClient();
    const skDetailV2 = makeBaseDetail({
      name: "pkg",
      digest: "2".repeat(64),
      epoch: "e2",
      skills: [{ id: "a", name: "Skill A", description: "", file: "skills/a.md", disabled: false, pluginReferenceCount: 0 }],
    });
    const r2 = render(
      <QueryClientProvider client={qc2}>
        <DetailSkillsTab detail={skDetailV2} onCopySkill={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("CONTENT_v2")).toBeTruthy();
    version = "v1";
    r2.rerender(
      <QueryClientProvider client={qc2}>
        <DetailSkillsTab detail={{ ...skDetailV2, digest: "1".repeat(64), epoch: "e1" }} onCopySkill={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("CONTENT_v1")).toBeTruthy();
  });

  it("Polish: aligns fork name validation with pkg/id/semantic.go and shares single /api/v1/views/plugins query for non-admins", async () => {
    const onFork = vi.fn().mockResolvedValue(undefined);
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginForkDialog pluginName="demo" onClose={vi.fn()} onFork={onFork} />
      </QueryClientProvider>,
    );
    const input = screen.getByRole("textbox");
    fireEvent.change(input, { target: { value: "1bad-start" } });
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ForkConfirm }));
    expect(await screen.findByText(pluginsChinese.ForkNameInvalid)).toBeTruthy();
    expect(onFork).not.toHaveBeenCalled();

    fireEvent.change(input, { target: { value: "valid_underscore_2" } });
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ForkConfirm }));
    await waitFor(() => expect(onFork).toHaveBeenCalledWith("valid_underscore_2"));

    cleanup();
    let viewsCalls = 0;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/views/plugins") {
        viewsCalls += 1;
        return ok({
          items: [{ name: "ws-app", title: "WS App", visibility: "workspace", ui: { pages: [{ id: "main", title: "Main" }] } }],
          sidebarOrder: ["ws-app/main"],
        });
      }
      return ok({});
    }) as never);

    const viewer: Principal = {
      kind: "apikey",
      admin: false,
      allChannels: false,
      allChannelsReadOnly: false,
      channelAccess: false,
      channelPermissions: [],
      morningAccess: true,
      workspaceRead: true,
    };
    function Probe() {
      const cat = useVisiblePluginCatalog({ isAdmin: false, user: viewer });
      const order = usePluginSidebarOrder({ isAdmin: false, user: viewer });
      return <div>{cat.data?.[0]?.name ?? ""}|{order.join(",")}</div>;
    }
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <Probe />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("ws-app|ws-app/main")).toBeTruthy();
    expect(viewsCalls).toBe(1);
  });

  it("R2 M1: uses backend script/redactInput directly and conservatively redacts when manifest is slow or fails", async () => {
    let filesFetches = 0;
    const detailFromBackend = makeBaseDetail({
      name: "sec-pkg",
      tools: [
        {
          name: "sec-pkg.run_secret",
          description: "Secret tool",
          script: "custom/secret.ts",
          redactInput: true,
          inputSchema: { type: "object", properties: { token: { type: "string", title: "Token" } } },
        },
      ],
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/files") {
        filesFetches += 1;
        return new Promise(() => {});
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/call") return ok({ output: JSON.stringify({ ok: true }) });
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailToolsTab detail={detailFromBackend} onOpenSource={vi.fn()} onViewLogs={vi.fn()} />
      </QueryClientProvider>,
    );
    const input = (await screen.findByLabelText("token")) as HTMLInputElement;
    expect(input.type).toBe("password");
    expect(filesFetches).toBe(0);
    fireEvent.change(input, { target: { value: "top-secret-val" } });
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ToolsRun }));
    await screen.findByLabelText(pluginsChinese.ToolsResultTitle);
    const details = screen.getByText(pluginsChinese.ToolsDetailsSummary).closest("details")!;
    expect(details.textContent).not.toContain("top-secret-val");
    expect(details.textContent).toContain("••••••••");

    cleanup();
    const detailWithoutMeta = makeBaseDetail({
      name: "slow-pkg",
      tools: [
        {
          name: "slow-pkg.run_unknown",
          description: "Slow manifest tool",
          inputSchema: { type: "object", properties: { key: { type: "string", title: "API Secret" } } },
        } as Schemas["http.PluginToolResp"],
      ],
    });
    let resolveManifest!: (v: unknown) => void;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/files") {
        return new Promise((resolve) => {
          resolveManifest = resolve;
        });
      }
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailToolsTab detail={detailWithoutMeta} onOpenSource={vi.fn()} onViewLogs={vi.fn()} />
      </QueryClientProvider>,
    );
    const slowInput = (await screen.findByLabelText("key")) as HTMLInputElement;
    expect(slowInput.type).toBe("password");
    fireEvent.change(slowInput, { target: { value: "late-secret-value" } });
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ToolsRun }));
    await screen.findByLabelText(pluginsChinese.ToolsResultTitle);
    resolveManifest(
      ok({
        name: "slow-pkg",
        path: "plugin.json",
        content: JSON.stringify({ tools: { run_unknown: { script: "tools/u.ts", redactInput: true } } }),
      }),
    );
    const slowDetails = screen.getByText(pluginsChinese.ToolsDetailsSummary).closest("details")!;
    expect(slowDetails.textContent).not.toContain("late-secret-value");
    expect(slowDetails.textContent).toContain("••••••••");

    cleanup();
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/files") {
        return {
          error: { code: "internal", message: "disk error" },
          response: new Response("{}", { status: 500 }),
        };
      }
      return ok({});
    }) as never);
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailToolsTab detail={detailWithoutMeta} onOpenSource={vi.fn()} onViewLogs={vi.fn()} />
      </QueryClientProvider>,
    );
    const failedInput = (await screen.findByLabelText("key")) as HTMLInputElement;
    await waitFor(() => expect(failedInput.type).toBe("password"));
    fireEvent.change(failedInput, { target: { value: "failed-manifest-secret" } });
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.ConfigModeJson }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).not.toContain("failed-manifest-secret");
  });

  it("R2 M5: disables Bot disable/copy on stale-cache refetch error and uses fresh impact after retry", async () => {
    const pluginBot: Schemas["http.BotResp"] = {
      id: "bot_stale",
      slug: "sample-bot",
      name: "Sample Bot",
      description: "",
      avatar: "",
      soul: "",
      model: "",
      enabled: true,
      ownerPlugin: "sample-pkg",
      ownerKey: "sample",
      suspended: false,
      automationCount: 1,
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-20T00:00:00Z",
    };
    const staleDetail = makeBaseDetail({
      name: "sample-pkg",
      automationGroups: [
        {
          bot: pluginBot,
          rules: [],
          enabledRuleCount: 0,
          totalRuleCount: 0,
          hasScriptRules: false,
          inCurrentManifest: true,
          referencingUserRuleCount: 0,
          referencingChatCount: 0,
        },
      ],
    });
    const freshDetail = makeBaseDetail({
      name: "sample-pkg",
      automationGroups: [
        {
          bot: pluginBot,
          rules: [],
          enabledRuleCount: 0,
          totalRuleCount: 0,
          hasScriptRules: false,
          inCurrentManifest: true,
          referencingUserRuleCount: 2,
          referencingChatCount: 1,
        },
      ],
    });

    const qc = makeQueryClient();
    qc.setQueryData(pluginKeys.detail("sample-pkg"), staleDetail);
    let detailAttempts = 0;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return ok({ items: [pluginBot] });
      if (path === "/api/v1/bots/{botID}") return ok(pluginBot);
      if (path === "/api/v1/automations") return ok({ items: [], pagination: {} });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}") {
        detailAttempts += 1;
        if (detailAttempts === 1) {
          return {
            error: { code: "unavailable", message: "refetch failed" },
            response: new Response(JSON.stringify({ code: "unavailable", message: "refetch failed" }), { status: 503 }),
          };
        }
        return ok(freshDetail);
      }
      return ok({});
    }) as never);

    renderWithRouter("/bots/bot_stale", qc);
    const retryBtn = await screen.findByRole("button", { name: pluginsChinese.AutoImpactRetry });
    const sw = screen.getByRole("switch") as HTMLButtonElement;
    const copyBtn = screen.getByRole("button", { name: pluginsChinese.Copy }) as HTMLButtonElement;
    expect(sw.disabled).toBe(true);
    expect(copyBtn.disabled).toBe(true);

    fireEvent.click(retryBtn);
    await waitFor(() => expect(sw.disabled).toBe(false));
    fireEvent.click(sw);
    const impactDlg = await screen.findByRole("dialog");
    expect(impactDlg.textContent).toContain("2");
  });

  it("R2 M7: preserves GitHub default branch and slash-branch subdir on banner and list updates without target latest", async () => {
    const shaNew = "b".repeat(40);
    const defaultPkg = makeBaseDetail({
      name: "gh-default",
      title: "GH Default",
      source: { spec: "github:acme/tree", revision: "a".repeat(40), installedAt: "2026-12-20T00:00:00Z" },
      update: { state: "available", current: "a".repeat(40), revision: shaNew, approvalRequired: false },
    });
    const slashPkg = makeBaseDetail({
      name: "gh-slash",
      title: "GH Slash",
      source: {
        spec: "https://github.com/acme/tree/tree/release/v2/plugins/sub",
        revision: "a".repeat(40),
        installedAt: "2026-12-20T00:00:00Z",
      },
      update: { state: "available", current: "a".repeat(40), revision: shaNew, approvalRequired: false },
    });

    expect(updateSwitchTargetOf(defaultPkg)).toMatchObject({ preserveSource: true, sourceSpec: "github:acme/tree" });
    expect(updateSwitchTargetOf(slashPkg)).toMatchObject({
      preserveSource: true,
      sourceSpec: "https://github.com/acme/tree/tree/release/v2/plugins/sub",
    });

    const postCalls: Array<{ path: string; body: unknown }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { name?: string } } }) => {
      if (path === "/api/v1/plugins/{name}") {
        return ok(opts?.params?.path?.name === "gh-slash" ? slashPkg : defaultPkg);
      }
      if (path === "/api/v1/plugins") return ok({ items: [defaultPkg, slashPkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "gh", documents: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        const src = (opts?.body as { source?: string })?.source ?? "";
        return ok({
          name: src.includes("release/v2") ? "gh-slash" : "gh-default",
          version: "0.3.0",
          digest: "c".repeat(64),
          permissions: ["channels.read"],
          source: { spec: src, revision: shaNew },
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["gh-slash"] });
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/installed/gh-slash");
    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.Update }));
    const bannerDlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/validate",
        body: { source: "https://github.com/acme/tree/tree/release/v2/plugins/sub", pluginName: "gh-slash" },
      }),
    );
    fireEvent.click(within(bannerDlg).getByRole("button", { name: pluginsChinese.Update }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["gh-slash"] },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);

    cleanup();
    postCalls.length = 0;
    const root = createRootRoute({ component: () => <PluginsInstalledView /> });
    const router = createRouter({ routeTree: root, history: createMemoryHistory({ initialEntries: ["/"] }) });
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    const updateBtns = await screen.findAllByRole("button", { name: "可更新到 bbbbbbbb" });
    fireEvent.click(updateBtns[0]!);
    const listDlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/validate",
        body: { source: "github:acme/tree", pluginName: "gh-default" },
      }),
    );
    fireEvent.click(within(listDlg).getByRole("button", { name: pluginsChinese.Update }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["gh-default"] },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
  });

  it("R2 M8: handles query-string and extensionless direct archives gracefully in versions tab and banner", async () => {
    expect(isArchiveSpec("https://cdn.example/file.zip?build=stable")).toBe(true);
    expect(isArchiveSpec("https://cdn.example/download/42")).toBe(false);

    const extlessDetail = makeBaseDetail({
      name: "extless-arch",
      source: {
        spec: "https://cdn.example/download/42",
        revision: "1.0.0",
        integrity: "sha256-aaa",
        installedAt: "2026-12-20T00:00:00Z",
      },
      update: { state: "available", current: "1.0.0", revision: "1.1.0", approvalRequired: true, directArchive: true },
    });
    const postCalls: Array<{ path: string; body: unknown }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(extlessDetail);
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "extless-arch", documents: [] });
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: "extless-arch",
          sourceKind: "http",
          sourceSpec: "https://cdn.example/download/42",
          supportsVersions: false,
          directArchive: true,
          currentVersion: "1.0.0",
          pinned: false,
          channels: {},
          versions: [],
        });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "extless-arch",
          version: "1.1.0",
          digest: "e".repeat(64),
          permissions: ["channels.read", "net"],
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["extless-arch"] });
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab
          detail={{ ...extlessDetail, update: { state: "current", current: "1.0.0" } }}
          onRequestSwitch={vi.fn()}
          onRequestArchiveUpdate={vi.fn()}
        />
      </QueryClientProvider>,
    );
    expect(await screen.findByText(pluginsChinese.VersionsArchiveNote)).toBeTruthy();
    expect(screen.getByText("https://cdn.example/download/42")).toBeTruthy();

    cleanup();
    renderWithRouter("/settings/plugins/installed/extless-arch");
    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.ReviewAndUpdate }));
    const dlg = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/validate",
        body: { source: "https://cdn.example/download/42", pluginName: "extless-arch" },
      }),
    );
    fireEvent.click(within(dlg).getByRole("checkbox"));
    fireEvent.click(within(dlg).getByRole("button", { name: pluginsChinese.Update }));
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["extless-arch"], approvedDigests: { "extless-arch": "e".repeat(64) } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
  });

  it("R2 M9: selecting a GitHub release from repo URL or shorthand previews and installs readable owner/repo#tag", async () => {
    const relSha = "f".repeat(40);
    for (const startSource of ["https://github.com/acme/demo", "github:acme/demo", "acme/demo"]) {
      cleanup();
      const validateSpecs: string[] = [];
      const installBodies: unknown[] = [];
      vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
        if (path === "/api/v1/plugin-settings") {
          return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: false, sidebarOrder: [], replacementOrder: {} });
        }
        if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
        if (path === "/api/v1/system-settings") return ok({ version: "0.2.0" });
        return ok({});
      }) as never);
      vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
        if (path === "/api/v1/plugins/resolve-source") {
          const src = (opts?.body as { source?: string })?.source ?? "";
          validateSpecs.push(src);
          const isRel = src === "acme/demo#v1.0.0";
          return ok({
            kind: "plugin",
            plugin: {
              name: "demo",
              version: isRel ? "1.0.0" : "1.1.0",
              description: "Demo",
              readme: isRel ? "# Release v1.0.0" : "# Main",
              digest: isRel ? "1".repeat(64) : "2".repeat(64),
              permissions: [],
              source: { spec: src, revision: isRel ? relSha : "9".repeat(40) },
              availableVersions: [
                { version: "v1.0.0", publishedAt: "2026-12-20T00:00:00Z" },
              ],
            },
          });
        }
        if (path === "/api/v1/plugins/install") {
          installBodies.push(opts?.body);
          return ok({ name: "demo" });
        }
        return ok({});
      }) as never);

      renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent(startSource)}`);
      expect(await screen.findByText("Main")).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: new RegExp(pluginsChinese.TrackDefaultBranch) }));
      fireEvent.click(screen.getByRole("option", { name: /v1\.0\.0/ }));
      expect(await screen.findByText("Release v1.0.0")).toBeTruthy();
      expect(validateSpecs).toContain("acme/demo#v1.0.0");
      expect(validateSpecs.some((s) => s.startsWith("https://github.com/acme/demo#"))).toBe(false);

      fireEvent.click(screen.getByRole("button", { name: pluginsChinese.Install }));
      await waitFor(() =>
        expect(installBodies).toContainEqual({
          source: "acme/demo#v1.0.0",
          approvedDigest: "1".repeat(64),
        }),
      );
    }
  });

  it("R2 M11: package literally named 'native' coexists cleanly with '$native' sentinel", () => {
    const pkgNative = makeBaseDetail({
      name: "native",
      configurable: false,
      ui: {
        digest: "a".repeat(64),
        pages: [{ id: "lib", title: "Native Named Plugin", replaces: "workspace" }],
      },
    });
    const pkgOther = makeBaseDetail({
      name: "other",
      configurable: false,
      ui: {
        digest: "b".repeat(64),
        pages: [{ id: "lib", title: "Other Plugin", replaces: "workspace" }],
      },
    });

    expect(resolveReplacement([pkgNative, pkgOther], "workspace", "zh-Hans", true, { workspace: ["$native"] })).toBeNull();
    expect(resolveReplacement([pkgNative, pkgOther], "workspace", "zh-Hans", true, { workspace: ["native"] })?.pluginName).toBe("native");
    expect(resolveReplacement([pkgNative, pkgOther], "workspace", "zh-Hans", true, { workspace: ["native", "other"] })?.pluginName).toBe("native");
    expect(resolveReplacement([pkgNative, pkgOther], "workspace", "zh-Hans", true, { workspace: ["other", "native"] })?.pluginName).toBe("other");
    expect(resolveReplacement([pkgNative, pkgOther], "workspace", "zh-Hans", true, {})?.pluginName).toBe("native");
  });

  it("R2 M16: Outbox paginates past 200 automations via readAllPages and shares complete cache with BotDetailPage", async () => {
    const page1Items: Schemas["http.AutomationResp"][] = Array.from({ length: 200 }, (_, i) => ({
      id: `auto_${i + 1}`,
      name: `Rule ${i + 1}`,
      trigger: "manual",
      action: { kind: "agent", prompt: "hi" },
      enabled: true,
      messageFilters: [],
      permissionMode: "standard",
      senders: {},
      sessionRules: [],
      subject: "admin",
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-20T00:00:00Z",
    }));
    const rule201: Schemas["http.AutomationResp"] = {
      id: "auto_201",
      name: "Standalone Plugin Rule 201",
      trigger: "manual",
      action: { kind: "agent", prompt: "draft" },
      enabled: true,
      ownerPlugin: "draft-kit",
      messageFilters: [],
      permissionMode: "standard",
      senders: {},
      sessionRules: [],
      subject: "admin",
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-20T00:00:00Z",
    };
    const draftTask: Schemas["http.OutboxTaskResp"] = {
      id: "out_201",
      authorKind: "run",
      automationID: "auto_201",
      requested: "draft",
      status: "draft",
      totalCount: 1,
      doneCount: 0,
      failedCount: 0,
      canceledCount: 0,
      targets: [{ channelID: "ch_1", sessionID: "sess_1", status: "pending" }],
      candidates: [{ contents: [{ type: "text", content: "hello" }] }],
      createdAt: "2026-12-24T00:00:00Z",
      updatedAt: "2026-12-24T00:00:00Z",
    };

    const automationCursors: Array<string | undefined> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: { after?: string; status?: string } } }) => {
      if (path === "/api/v1/channels") return ok({ items: [] });
      if (path === "/api/v1/bots") return ok({ items: [] });
      if (path === "/api/v1/automations") {
        const after = opts?.params?.query?.after;
        automationCursors.push(after);
        if (!after) {
          return ok({ items: page1Items, pagination: { has_more_after: true, after_cursor: "cur_200" } });
        }
        return ok({ items: [rule201], pagination: { has_more_after: false } });
      }
      if (path === "/api/v1/outbox") {
        const st = opts?.params?.query?.status;
        return ok({
          items: st === "draft" ? [draftTask] : [],
          pagination: { has_more_after: false },
          total: st === "draft" ? 1 : 0,
        });
      }
      return ok({});
    }) as never);

    const qc = makeQueryClient();
    renderWithRouter("/outbox", qc);
    expect(await screen.findByText("Standalone Plugin Rule 201")).toBeTruthy();
    expect(screen.getByText("draft-kit")).toBeTruthy();
    expect(automationCursors).toEqual([undefined, "cur_200"]);
    const cachedAutos = qc.getQueryData<Schemas["http.AutomationResp"][]>(automationKeys.flatList());
    expect(cachedAutos?.length).toBe(201);
    expect(cachedAutos?.[200]?.id).toBe("auto_201");
    expect(outboxSenderDisplay(draftTask, { automation: rule201 })).toMatchObject({
      name: "Standalone Plugin Rule 201",
      pluginBadge: "draft-kit",
    });

    cleanup();
    const userBot: Schemas["http.BotResp"] = {
      id: "bot_after_outbox",
      slug: "followup-bot",
      name: "Followup Bot",
      description: "",
      avatar: "",
      soul: "",
      model: "",
      enabled: true,
      ownerPlugin: "",
      ownerKey: "",
      suspended: false,
      automationCount: 0,
      createdAt: "2026-12-20T00:00:00Z",
      updatedAt: "2026-12-20T00:00:00Z",
    };
    const prevAutoCalls = automationCursors.length;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/bots") return ok({ items: [userBot] });
      if (path === "/api/v1/bots/{botID}") return ok(userBot);
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/automations") {
        automationCursors.push("unexpected");
        return ok({ items: [], pagination: { has_more_after: false } });
      }
      return ok({});
    }) as never);
    renderWithRouter("/bots/bot_after_outbox", qc);
    expect(await screen.findByRole("heading", { name: "Followup Bot" })).toBeTruthy();
    expect(automationCursors.length).toBe(prevAutoCalls);
    expect(qc.getQueryData<Schemas["http.AutomationResp"][]>(automationKeys.flatList())?.length).toBe(201);
  });

  it("R2 M17: PluginDetachBotDialog ignores historical suspended script/agent rules when gating copy and counting rules", async () => {
    const mixedGroup = {
      bot: { id: "bot_m17", name: "Analyst", enabled: true },
      totalRuleCount: 1,
      hasScriptRules: true,
      referencingUserRuleCount: 0,
      referencingChatCount: 0,
      rules: [
        { actionKind: "agent", inCurrentManifest: true, suspended: false },
        { actionKind: "script", inCurrentManifest: false, suspended: true },
        { actionKind: "agent", inCurrentManifest: false, suspended: true },
      ],
    };
    const onConfirm = vi.fn().mockResolvedValue(undefined);
    const onForkWholePlugin = vi.fn();
    render(
      <PluginDetachBotDialog
        group={mixedGroup}
        onClose={vi.fn()}
        onConfirm={onConfirm}
        onForkWholePlugin={onForkWholePlugin}
      />,
    );
    const dlg = await screen.findByRole("dialog");
    expect(dlg.textContent).not.toContain(pluginsChinese.DetachForkWholePlugin);
    expect(dlg.textContent).toContain("1 条关联规则");
    fireEvent.click(within(dlg).getByRole("button", { name: pluginsChinese.Copy }));
    await waitFor(() => expect(onConfirm).toHaveBeenCalledTimes(1));
  });

  it("R3 M7: GitHub tracked update respects backend update.approvalRequired even with unchanged permissions and sends approvedDigests", async () => {
    const shaNew = "d".repeat(40);
    const candDigest = "e".repeat(64);
    const treePkg = makeBaseDetail({
      name: "tree-pkg",
      title: "Tree Pkg",
      permissions: ["channels.read"],
      source: {
        spec: "https://github.com/acme/tree/tree/release/v2/plugins/sub",
        revision: "a".repeat(40),
        installedAt: "2026-12-20T00:00:00Z",
      },
      update: {
        state: "available",
        current: "a".repeat(40),
        revision: shaNew,
        candidateDigest: candDigest,
        approvalRequired: true,
      },
    });

    const postCalls: Array<{ path: string; body: unknown }> = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(treePkg);
      if (path === "/api/v1/plugins") return ok({ items: [treePkg] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "tree-pkg", documents: [] });
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      postCalls.push({ path, body: opts?.body });
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "tree-pkg",
          version: "2.0.0",
          digest: candDigest,
          permissions: ["channels.read"],
          skills: ["new_skill"],
          source: {
            spec: "https://github.com/acme/tree/tree/release/v2/plugins/sub",
            revision: shaNew,
            subdir: "plugins/sub",
          },
        });
      }
      if (path === "/api/v1/plugins/update") return ok({ updated: ["tree-pkg"] });
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/installed/tree-pkg");
    fireEvent.click(await screen.findByRole("button", { name: pluginsChinese.ReviewAndUpdate }));
    const bannerDlg = await screen.findByRole("dialog");
    const confirmBtn = within(bannerDlg).getByRole("button", { name: pluginsChinese.Update }) as HTMLButtonElement;
    const agreeCheckbox = await within(bannerDlg).findByRole("checkbox");
    expect(confirmBtn.disabled).toBe(true);
    fireEvent.click(agreeCheckbox);
    expect(confirmBtn.disabled).toBe(false);
    fireEvent.click(confirmBtn);
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["tree-pkg"], approvedDigests: { "tree-pkg": candDigest } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);

    cleanup();
    postCalls.length = 0;
    const root = createRootRoute({ component: () => <PluginsInstalledView /> });
    const router = createRouter({ routeTree: root, history: createMemoryHistory({ initialEntries: ["/"] }) });
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    fireEvent.click(await screen.findByRole("button", { name: "可更新到 dddddddd" }));
    const listDlg = await screen.findByRole("dialog");
    const listAgree = await within(listDlg).findByRole("checkbox");
    const listConfirm = within(listDlg).getByRole("button", { name: pluginsChinese.Update }) as HTMLButtonElement;
    expect(listConfirm.disabled).toBe(true);
    fireEvent.click(listAgree);
    fireEvent.click(listConfirm);
    await waitFor(() =>
      expect(postCalls).toContainEqual({
        path: "/api/v1/plugins/update",
        body: { names: ["tree-pkg"], approvedDigests: { "tree-pkg": candDigest } },
      }),
    );
    expect(postCalls.some((c) => c.path === "/api/v1/plugins/{name}/switch-version")).toBe(false);
  });

  it("R3 M9 & M1 lock: preserves backend GitHub subdir on release pick, keeps version-prefixed branch tracking, and shows sidebar redact lock", async () => {
    const relSha = "4".repeat(40);
    const validateSpecs: string[] = [];
    const installBodies: unknown[] = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: false, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.2.0" });
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/api/v1/plugins/resolve-source") {
        const src = (opts?.body as { source?: string })?.source ?? "";
        validateSpecs.push(src);
        const isRel = src === "acme/tree/plugins/sub#2.0.0";
        return ok({
          kind: "plugin",
          plugin: {
            name: "tree-pkg",
            version: isRel ? "2.0.0" : "1.9.0",
            description: "Tree sub pkg",
            readme: isRel ? "# Release 2.0.0" : "# Branch tip",
            digest: isRel ? "5".repeat(64) : "6".repeat(64),
            permissions: [],
            source: { spec: src, revision: isRel ? relSha : "7".repeat(40), subdir: "plugins/sub" },
            availableVersions: [{ version: "2.0.0", publishedAt: "2026-12-20T00:00:00Z" }],
          },
        });
      }
      if (path === "/api/v1/plugins/install") {
        installBodies.push(opts?.body);
        return ok({ name: "tree-pkg" });
      }
      return ok({});
    }) as never);

    renderWithRouter(
      `/settings/plugins/review?source=${encodeURIComponent("https://github.com/acme/tree/tree/release/v2/plugins/sub")}`,
    );
    expect(await screen.findByText("Branch tip")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /release\/v2/ }));
    fireEvent.click(screen.getByRole("option", { name: /2\.0\.0/ }));
    expect(await screen.findByText("Release 2.0.0")).toBeTruthy();
    expect(validateSpecs).toContain("acme/tree/plugins/sub#2.0.0");
    expect(validateSpecs).not.toContain("acme/tree#2.0.0");

    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.Install }));
    await waitFor(() =>
      expect(installBodies).toContainEqual({
        source: "acme/tree/plugins/sub#2.0.0",
        approvedDigest: "5".repeat(64),
      }),
    );

    cleanup();
    installBodies.length = 0;
    renderWithRouter(
      `/settings/plugins/review?source=${encodeURIComponent("github:acme/tree/plugins/sub#v1.2.x")}`,
    );
    expect(await screen.findByText("Branch tip")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: pluginsChinese.Install }));
    await waitFor(() =>
      expect(installBodies).toContainEqual({
        source: "github:acme/tree/plugins/sub#v1.2.x",
        approvedDigest: "6".repeat(64),
      }),
    );

    cleanup();
    const redactedDetail = makeBaseDetail({
      name: "lock-pkg",
      tools: [
        {
          name: "lock-pkg.secret_fn",
          description: "Secret",
          script: "tools/secret.ts",
          redactInput: true,
          inputSchema: { type: "object", properties: { key: { type: "string" } } },
        },
      ],
    });
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailToolsTab detail={redactedDetail} onOpenSource={vi.fn()} onViewLogs={vi.fn()} />
      </QueryClientProvider>,
    );
    const sidebar = screen.getByLabelText(pluginsChinese.TabTools);
    expect(within(sidebar).getByTitle(pluginsChinese.ToolsRedactChip)).toBeTruthy();
  });

  it("Gatekeeper C2: loadError fallback displays relative plugins/<name> without hardcoded ~/.morning/plugins/", async () => {
    const brokenDetail = makeBaseDetail({
      name: "broken-local",
      devDirectory: "",
      source: undefined,
      loadError: "invalid plugin.json syntax",
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") return ok(brokenDetail);
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/settings") return ok({ catalogEnabled: true, autoUpdateMode: "manual" });
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/installed/broken-local");
    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText("plugins/broken-local")).toBeTruthy();
    expect(alert.textContent).not.toContain("~/.morning/plugins/broken-local");
  });

  it("Gatekeeper C3: note-level scan findings stay neutral and collapsed while warn/error findings highlight and auto-expand", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "pkg", documents: [] });
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.2.0" });
      return ok({});
    }) as never);

    const detailNoteOnly = makeBaseDetail({
      configurable: false,
      scanFindings: [
        { severity: "note", category: "skills", file: "skills/helper.md", message: "Package bundles agent skills" },
      ],
    });
    const { container, rerender } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailIntroTab detail={detailNoteOnly} onNavigateTab={vi.fn()} onOpenTable={vi.fn()} />
      </QueryClientProvider>,
    );
    const detailsEl = container.querySelector("details");
    expect(detailsEl).toBeTruthy();
    expect(detailsEl?.hasAttribute("open")).toBe(false);
    const noteCard = screen.getByRole("group", { name: pluginsChinese.ScanSectionTitle });
    expect(noteCard.className).toContain("bg-card");
    expect(noteCard.className).not.toContain("bg-warning-soft");
    expect(within(noteCard).getByText(pluginsChinese.ScanNoWarningsNote)).toBeTruthy();
    expect(within(noteCard).queryByText(pluginsChinese.ScanWarnBadge)).toBeNull();

    const detailWithWarn = makeBaseDetail({
      configurable: false,
      scanFindings: [
        { severity: "note", category: "skills", file: "skills/helper.md", message: "Package bundles agent skills" },
        { severity: "warn", category: "exec", file: "tools/run.js", line: 4, message: "Spawns child process" },
      ],
    });
    rerender(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailIntroTab detail={detailWithWarn} onNavigateTab={vi.fn()} onOpenTable={vi.fn()} />
      </QueryClientProvider>,
    );
    const warnCard = screen.getByRole("group", { name: pluginsChinese.ScanSectionTitle });
    expect(warnCard.className).toContain("bg-card");
    expect(warnCard.className).not.toContain("bg-warning-soft");
    const warnHeaderBadge = within(warnCard).getByText(formatMessage(pluginsChinese.ScanWarnCountBadge, { count: 1 }));
    expect(warnHeaderBadge.className).toContain("bg-warning-soft");
    expect(warnHeaderBadge.className).toContain("text-warning");

    cleanup();
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "note-vs-warn",
            version: "1.0.0",
            description: "Review findings styling",
            readme: "# Hello",
            digest: "8".repeat(64),
            permissions: [],
            findings: [
              { severity: "note", category: "skills", file: "skills/a.md", message: "Package bundles agent skills" },
              { severity: "warn", category: "exec", file: "tools/b.js", line: 7, message: "Executes binary helper" },
            ],
          },
        });
      }
      return ok({});
    }) as never);

    renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent("https://example.com/pkg/manifest.json")}`);
    const reviewScanCard = await screen.findByRole("group", { name: pluginsChinese.ScanSectionTitle });
    expect(reviewScanCard.className).toContain("bg-card");
    expect(reviewScanCard.className).not.toContain("bg-warning-soft");
    const noteText = within(reviewScanCard).getByText(pluginsChinese.ScanFindingSkills);
    const warnText = within(reviewScanCard).getByText("Executes binary helper");
    const noteLi = noteText.closest("li");
    const warnLi = warnText.closest("li");
    expect(noteLi).toBeTruthy();
    expect(warnLi).toBeTruthy();
    expect(within(noteLi!).queryByText(pluginsChinese.ScanWarnBadge)).toBeNull();
    expect(within(warnLi!).getByText(pluginsChinese.ScanWarnBadge).className).toContain("bg-warning-soft");
  });

  it("Gatekeeper R1/C4/C5: update confirm shows note findings neutrally, loadError renders numbered snippet, and standard risk says 标准插件", async () => {
    const brokenJSON = `{\n  "name": "broken-local",\n  "description": "bad",\n  "skills": [,\n}\n`;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}") {
        return ok(
          makeBaseDetail({
            name: "broken-local",
            origin: "local",
            enabled: false,
            loadError: "Invalid plugin.json (plugin.json:4:14): invalid character ','",
            devDirectory: "",
            source: undefined,
          }),
        );
      }
      if (path === "/api/v1/plugins/{name}/files") {
        return ok({
          name: "broken-local",
          path: "plugin.json",
          size: brokenJSON.length,
          previewable: true,
          content: brokenJSON,
        });
      }
      if (path === "/api/v1/plugins/jobs") return ok({ jobs: [] });
      if (path === "/api/v1/plugins") return ok({ plugins: [] });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/switch-version") {
        return ok({
          switched: false,
          fromVersion: "1.0.0",
          toVersion: "1.1.0",
          approvalRequired: true,
          digest: "b".repeat(64),
          preview: {
            name: "demo",
            version: "1.1.0",
            permissions: [],
            findings: [
              { severity: "note", category: "skills", file: "skills/new.md", message: "Package bundles agent skills" },
            ],
          },
        });
      }
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/installed/broken-local");
    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText("plugin.json:4:14")).toBeTruthy();
    expect(await within(alert).findByText(/"skills": \[/)).toBeTruthy();
    expect(alert.textContent).toContain("^");
    expect(pt("RiskStandard")).toBe("标准插件");

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginSwitchVersionDialog
          request={{
            pluginName: "demo",
            pluginTitle: "Demo",
            target: "latest",
            targetVersion: "1.1.0",
            fromVersion: "1.0.0",
            isUpgrade: true,
            approvalRequired: true,
          }}
          onClose={vi.fn()}
          onSwitched={vi.fn()}
        />
      </QueryClientProvider>,
    );
    const noteInDialog = await screen.findByText(pluginsChinese.ScanFindingSkills);
    expect(noteInDialog).toBeTruthy();
    const noteRow = noteInDialog.closest("li");
    expect(noteRow).toBeTruthy();
    expect(within(noteRow!).queryByText(pluginsChinese.ScanWarnBadge)).toBeNull();
    expect(noteRow?.querySelector("svg")?.getAttribute("class")).not.toContain("text-warning");
  });

  it("skips Go pseudo-versions in isIncompatibleMorningVersion, classifies local installed paths as local, shows empty Discover state, and keeps table overflow relative", async () => {
    expect(isIncompatibleMorningVersion(">=0.1.0", "v0.0.5-0.20261225084853-ff68e95b76f9")).toBe(false);
    expect(isIncompatibleMorningVersion(">=0.1.0", "0.0.0")).toBe(false);
    expect(isIncompatibleMorningVersion(">=0.1.0", "v0.0.5-dirty")).toBe(false);
    expect(isIncompatibleMorningVersion(">=0.1.0", "dev")).toBe(false);
    expect(isIncompatibleMorningVersion(">=0.1.0", "v0.0.5")).toBe(true);
    expect(isIncompatibleMorningVersion(">=0.1.0", "0.1.0")).toBe(false);

    expect(
      sourceKindOf({
        origin: "installed",
        builtin: false,
        source: {
          spec: "/Users/dev/workspace/sample-plugin",
          revision: "abc123",
          installedAt: "2026-12-25T00:00:00Z",
        },
      }),
    ).toBe("local");
    expect(
      sourceKindOf({
        origin: "installed",
        builtin: false,
        source: {
          spec: "https://plugins.example.com/demo/manifest.json",
          revision: "abc123",
          installedAt: "2026-12-25T00:00:00Z",
        },
      }),
    ).toBe("https");

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "v0.0.5-0.20261225084853-ff68e95b76f9" });
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            makeBaseDetail({
              name: "sample-plugin",
              title: "sample-plugin",
              version: "0.0.1",
              origin: "installed",
              source: {
                spec: "/Users/dev/workspace/sample-plugin",
                revision: "abc123",
                installedAt: "2026-12-25T00:00:00Z",
              },
            }),
          ],
        });
      }
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins/discover");
    expect(await screen.findByText(pluginsChinese.DiscoverEmptyCatalog)).toBeTruthy();

    cleanup();
    const installedRoot = createRootRoute({ component: () => <PluginsInstalledView /> });
    const installedRouter = createRouter({
      routeTree: installedRoot,
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <RouterProvider router={installedRouter} />
      </QueryClientProvider>,
    );
    const table = await screen.findByRole("table");
    expect(table.parentElement?.className).toContain("relative");
    expect(table.parentElement?.className).toContain("overflow-x-auto");
    expect(within(table).queryByText(/HTTPS/)).toBeNull();
    expect(within(table).getByText(pluginsChinese.OriginLocal)).toBeTruthy();
  });
});
