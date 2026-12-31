import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DetailIntroTab } from "@/components/plugins/detail/detail-intro-tab";
import { DetailVersionsTab, type VersionSwitchRequest } from "@/components/plugins/detail/detail-versions-tab";
import { localizeScanFindingMessage, sourceAndTrackLabel } from "@/components/plugins/plugin-ui-meta";
import { PluginArchiveUpdateDialog, PluginSwitchVersionDialog } from "@/components/plugins/plugin-dialogs";
import PluginsInstalledView from "@/components/plugins/plugins-installed-view";
import { client, type Schemas } from "@/lib/api";
import {
  buildSpecForTarget,
  canonicalPluginSourceKey,
  parseGitHubSpec,
  RELEASE_SEMVER_RE,
  sameCanonicalPluginSource,
  trackInfoOf,
  type PluginDetail,
} from "@/lib/plugin-helpers";
import {
  isRootLocalizedReadmePath,
  localeFallbackChain,
  localizePluginText,
  localizePluginTitle,
  parseLocalizedReadmeLocale,
  selectLocalizedReadme,
} from "@/lib/plugins";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese, pluginsEnglish } from "@/locales/plugins";
import PluginDetailPage from "@/pages/plugin-detail";
import PluginReviewPage from "@/pages/plugins-review";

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

vi.mock("@/components/markdown", () => ({
  default: ({ text }: { text: string }) => <div data-testid="markdown">{text}</div>,
}));

function ok<T>(data: T) {
  return {
    data: { code: "ok", data },
    error: undefined,
    response: new Response(JSON.stringify({ code: "ok", data }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
  };
}

function makeQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function makeBaseDetail(overrides: Partial<PluginDetail> = {}): PluginDetail {
  return {
    name: "telegram",
    title: "Telegram",
    titles: { "zh-Hans": "电报" },
    description: "Connect your Telegram account and manage local engine supervision with full diagnostic controls.",
    descriptions: { "zh-Hans": "连接你的 Telegram 账号并托管本地引擎生命周期，支持完整的状态诊断与一键升级。" },
    version: "0.1.0",
    origin: "installed",
    enabled: true,
    builtin: false,
    riskLevel: "elevated",
    permissions: ["exec"],
    documents: ["README.md", "CHANGELOG.md"],
    tools: [],
    skills: [],
    automationGroups: [],
    standaloneRules: [],
    source: {
      spec: "github:vibeidle/morning-plugin-telegram",
      revision: "v0.1.0",
      installedAt: "2026-12-28T00:00:00Z",
    },
    ...overrides,
  };
}

function renderWithRouter(initialEntry: string) {
  const qc = makeQueryClient();
  const root = createRootRoute({ component: () => <Outlet /> });
  const installedRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins",
    component: PluginsInstalledView,
  });
  const discoverRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/discover",
    component: () => <div>Discover</div>,
  });
  const reviewRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/review",
    validateSearch: (s: Record<string, unknown>): { source?: string; name?: string } => ({
      source: typeof s.source === "string" ? s.source : undefined,
      name: typeof s.name === "string" ? s.name : undefined,
    }),
    component: PluginReviewPage,
  });
  const detailRoute = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>): { tab?: string; doc?: string } => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
      doc: typeof s.doc === "string" ? s.doc : undefined,
    }),
    component: PluginDetailPage,
  });
  const router = createRouter({
    routeTree: root.addChildren([installedRoute, discoverRoute, reviewRoute, detailRoute]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  });
  const rendered = render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { ...rendered, router, qc };
}

beforeEach(() => {
  chooseLocale("en");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  chooseLocale("zh-Hans");
});

describe("Wave M-2: i18n helpers and plugin-helpers", () => {
  it("computes localeFallbackChain and matches keys case-insensitively without truncating descriptions", () => {
    expect(localeFallbackChain("zh-Hans")).toEqual(["zh-Hans", "zh-CN", "zh"]);
    expect(localeFallbackChain("zh-CN")).toEqual(["zh-Hans", "zh-CN", "zh"]);
    expect(localeFallbackChain("zh-SG")).toEqual(["zh-Hans", "zh-CN", "zh"]);
    expect(localeFallbackChain("zh-Hant")).toEqual(["zh-Hant", "zh-TW", "zh-HK", "zh"]);
    expect(localeFallbackChain("zh-TW")).toEqual(["zh-Hant", "zh-TW", "zh-HK", "zh"]);
    expect(localeFallbackChain("zh-HK")).toEqual(["zh-Hant", "zh-TW", "zh-HK", "zh"]);
    expect(localeFallbackChain("fr-CA")).toEqual(["fr-CA", "fr"]);
    expect(localeFallbackChain("en")).toEqual(["en"]);
    expect(localeFallbackChain("")).toEqual([]);

    const longZhDesc = "这是一段超过六十四个字符的完整中文插件简介内容，用来验证 localizePluginText 绝对不会把描述信息截断到六十四个字符以内。";
    expect(Array.from(longZhDesc).length).toBeGreaterThan(64);
    expect(localizePluginText("English fallback", { "zh-cn": longZhDesc }, "zh-Hans")).toBe(longZhDesc);
    expect(localizePluginText("English fallback", { "zh-cn": longZhDesc }, "en")).toBe("English fallback");

    const longTitle = "A".repeat(80);
    expect(Array.from(localizePluginTitle("Fallback", { "zh-cn": longTitle }, "zh-Hans")).length).toBe(64);

    expect(
      selectLocalizedReadme("# Default EN", { "zh-cn": "# 中文文档" }, "zh-Hans"),
    ).toBe("# 中文文档");
    expect(
      selectLocalizedReadme("# Default EN", { "zh-cn": "# 中文文档" }, "en"),
    ).toBe("# Default EN");

    expect(parseLocalizedReadmeLocale("README.zh-CN.md")).toBe("zh-CN");
    expect(parseLocalizedReadmeLocale("README.ja.md")).toBe("ja");
    expect(parseLocalizedReadmeLocale("README.dev.md")).toBeNull();
    expect(parseLocalizedReadmeLocale("README.old.md")).toBeNull();
    expect(parseLocalizedReadmeLocale("docs/README.zh-CN.md")).toBeNull();
    expect(isRootLocalizedReadmePath("README.md")).toBe(true);
    expect(isRootLocalizedReadmePath("README.zh-CN.md")).toBe(true);
    expect(isRootLocalizedReadmePath("README.dev.md")).toBe(false);
  });

  it("handles SemVer tag pinning, latest tracking derivation, buildSpecForTarget, and canonicalPluginSourceKey", () => {
    expect(RELEASE_SEMVER_RE.test("v0.1.0")).toBe(true);
    expect(RELEASE_SEMVER_RE.test("1.0.0-rc.1+build")).toBe(true);
    expect(RELEASE_SEMVER_RE.test("v1.0.0-RC1")).toBe(true);
    expect(RELEASE_SEMVER_RE.test("engine/v0.1.0")).toBe(false);
    expect(RELEASE_SEMVER_RE.test("develop")).toBe(false);

    expect(
      trackInfoOf({
        origin: "installed",
        builtin: false,
        source: { spec: "github:vibeidle/demo#v0.1.0", revision: "v0.1.0", installedAt: "" },
      }),
    ).toEqual({ mode: "pinned", ref: "v0.1.0" });

    expect(
      trackInfoOf({
        origin: "installed",
        builtin: false,
        source: { spec: "github:vibeidle/demo#1.0.0-rc.1+build", revision: "1.0.0-rc.1+build", installedAt: "" },
      }),
    ).toEqual({ mode: "pinned", ref: "1.0.0-rc.1+build" });

    expect(
      trackInfoOf({
        origin: "installed",
        builtin: false,
        source: { spec: "github:vibeidle/demo", revision: "v0.1.0", installedAt: "" },
      }),
    ).toEqual({ mode: "channel", channel: "latest" });

    expect(
      trackInfoOf({
        origin: "installed",
        builtin: false,
        source: { spec: "github:vibeidle/demo", revision: "a".repeat(40), installedAt: "" },
      }),
    ).toEqual({ mode: "channel", channel: "" });

    expect(
      trackInfoOf({
        origin: "installed",
        builtin: false,
        source: { spec: "github:vibeidle/demo#develop", revision: "b".repeat(40), installedAt: "" },
      }),
    ).toEqual({ mode: "channel", channel: "develop" });

    expect(buildSpecForTarget("github:vibeidle/demo#v0.1.0", "latest")).toBe("vibeidle/demo");
    expect(buildSpecForTarget("github:vibeidle/demo/plugins/a#v0.1.0", "latest")).toBe("vibeidle/demo/plugins/a");
    expect(buildSpecForTarget("github:vibeidle/demo", "v0.1.0-RC1")).toBe("vibeidle/demo#v0.1.0-RC1");

    expect(canonicalPluginSourceKey("github:VibeIdle/Demo.git/plugins/a#v1.0.0")).toBe("github:vibeidle/demo");
    expect(
      sameCanonicalPluginSource(
        "github:VibeIdle/Demo/plugins/a#v1.0.0",
        "https://github.com/vibeidle/demo/tree/main/plugins/b",
      ),
    ).toBe(true);
    expect(
      sameCanonicalPluginSource(
        "https://CDN.Example.COM/p/manifest.json?cache=1#beta",
        "https://cdn.example.com/p/manifest.json",
      ),
    ).toBe(true);
    expect(sameCanonicalPluginSource("npm:@Scope/Pkg@1.0.0", "npm:@scope/pkg@latest")).toBe(true);
    expect(sameCanonicalPluginSource("", "")).toBe(true);
    expect(sameCanonicalPluginSource("", "github:vibeidle/demo")).toBe(false);
  });
});

describe("Wave M-2: PluginReviewPage collection, conflicts, fallback, and i18n", () => {
  it("renders collection items with invalid/duplicate disabled, installed/conflict states, and navigates to individual review", async () => {
    const resolvedSpecs: string[] = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            makeBaseDetail({
              name: "same-src",
              origin: "installed",
              source: {
                spec: "github:org/suite/plugins/same-src",
                revision: "v2.0.0",
                installedAt: "2026-12-20T00:00:00Z",
              },
            }),
            makeBaseDetail({
              name: "other-src",
              origin: "installed",
              source: {
                spec: "github:other-org/other-repo",
                revision: "v1.0.0",
                installedAt: "2026-12-20T00:00:00Z",
              },
            }),
          ],
        });
      }
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.0.4" });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: { source?: string } }) => {
      if (path === "/api/v1/plugins/resolve-source") {
        const src = opts?.body?.source ?? "";
        resolvedSpecs.push(src);
        if (src === "github:org/suite") {
          return ok({
            kind: "collection",
            collection: {
              source: { spec: "github:org/suite", revision: "v2.0.0" },
              truncated: true,
              items: [
                {
                  subdir: "plugins/weather",
                  spec: "github:org/suite/plugins/weather",
                  name: "weather",
                  version: "0.3.1",
                  title: "Weather Forecast",
                  titles: { "zh-Hans": "天气预报" },
                  description: "Displays multi-day weather telemetry without truncating long descriptions in collection cards.",
                  descriptions: { "zh-Hans": "展示多日天气遥测数据，用于验证集合仓库卡片不会截断长描述文本。" },
                  riskLevel: "standard",
                },
                {
                  subdir: "plugins/same-src",
                  spec: "github:org/suite/plugins/same-src",
                  name: "same-src",
                  version: "1.0.0",
                  title: "Already Installed",
                  description: "Same repository plugin",
                  riskLevel: "declarative",
                },
                {
                  subdir: "plugins/other-src",
                  spec: "github:org/suite/plugins/other-src",
                  name: "other-src",
                  version: "1.0.0",
                  title: "Conflicting Plugin",
                  description: "Installed from another repo",
                  riskLevel: "declarative",
                },
                {
                  subdir: "plugins/broken",
                  spec: "github:org/suite/plugins/broken",
                  invalidError: "plugin.json: invalid JSON syntax",
                },
                {
                  subdir: "plugins/dup",
                  spec: "github:org/suite/plugins/dup",
                  name: "dup-pkg",
                  version: "1.0.0",
                  title: "Duplicate Plugin",
                  description: "Duplicate name inside repository",
                  duplicateName: true,
                },
              ],
            },
          });
        }
        return ok({
          kind: "plugin",
          plugin: {
            name: "weather",
            version: "0.3.1",
            title: "Weather Forecast",
            titles: { "zh-Hans": "天气预报" },
            description: "Weather plugin detail",
            readme: "# Weather EN README",
            readmes: { "zh-CN": "# 天气中文 README" },
            digest: "a".repeat(64),
            permissions: ["net"],
            source: { spec: src, revision: "v2.0.0", subdir: "plugins/weather" },
          },
        });
      }
      return ok({});
    }) as never);

    const { router } = renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent("github:org/suite")}`);

    expect(await screen.findByText("Weather Forecast")).toBeTruthy();
    expect(screen.getByText(/Displays multi-day weather telemetry/)).toBeTruthy();
    expect(screen.getByText("plugin.json: invalid JSON syntax")).toBeTruthy();
    expect(screen.getByText(pluginsEnglish.ReviewCollectionDuplicateName)).toBeTruthy();
    expect(await screen.findByText(pluginsEnglish.ReviewCollectionConflictBadge)).toBeTruthy();

    const disabledBtns = screen.getAllByRole("button", { name: pluginsEnglish.ReviewCollectionUnavailable }) as HTMLButtonElement[];
    expect(disabledBtns).toHaveLength(2);
    for (const btn of disabledBtns) {
      expect(btn.disabled).toBe(true);
    }
    expect(screen.getByRole("button", { name: pluginsEnglish.ReviewCollectionViewInstalled })).toBeTruthy();
    expect(screen.getByRole("button", { name: pluginsEnglish.ReviewCollectionViewConflict })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: pluginsEnglish.ReviewCollectionReviewAndInstall }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/plugins/review"));
    expect(await screen.findByText("# Weather EN README")).toBeTruthy();
    expect(resolvedSpecs).toContain("github:org/suite/plugins/weather");

    act(() => {
      chooseLocale("zh-Hans");
    });
    expect(await screen.findByText("天气预报")).toBeTruthy();
    expect(screen.getByText("# 天气中文 README")).toBeTruthy();
  });

  it("classifies collection preview cards consistently across installed, local, dev, builtin, no-source, and cross-source conflict", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            makeBaseDetail({
              name: "c-same",
              origin: "installed",
              source: { spec: "org/suite/plugins/c-same", revision: "v1.0.0", installedAt: "2026-12-20T00:00:00Z" },
            }),
            makeBaseDetail({ name: "c-local", origin: "local", source: undefined }),
            makeBaseDetail({ name: "c-dev", origin: "dev", devDirectory: "/tmp/c-dev", source: undefined }),
            makeBaseDetail({ name: "c-nosrc", origin: "installed", source: undefined }),
            makeBaseDetail({ name: "c-builtin", origin: "builtin", builtin: true, source: undefined }),
            makeBaseDetail({
              name: "c-conflict",
              origin: "installed",
              source: { spec: "other/repo", revision: "v1.0.0", installedAt: "2026-12-20T00:00:00Z" },
            }),
          ],
        });
      }
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: true, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.0.4" });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "collection",
          collection: {
            source: { spec: "github:org/suite", revision: "v1.0.0" },
            items: [
              { subdir: "plugins/c-same", spec: "github:org/suite/plugins/c-same", name: "c-same", title: "Card Same", riskLevel: "declarative" },
              { subdir: "plugins/c-local", spec: "github:org/suite/plugins/c-local", name: "c-local", title: "Card Local", riskLevel: "declarative" },
              { subdir: "plugins/c-dev", spec: "github:org/suite/plugins/c-dev", name: "c-dev", title: "Card Dev", riskLevel: "declarative" },
              { subdir: "plugins/c-nosrc", spec: "github:org/suite/plugins/c-nosrc", name: "c-nosrc", title: "Card NoSource", riskLevel: "declarative" },
              { subdir: "plugins/c-builtin", spec: "github:org/suite/plugins/c-builtin", name: "c-builtin", title: "Card Builtin", riskLevel: "declarative" },
              { subdir: "plugins/c-conflict", spec: "github:org/suite/plugins/c-conflict", name: "c-conflict", title: "Card Conflict", riskLevel: "declarative" },
            ],
          },
        });
      }
      return ok({});
    }) as never);

    chooseLocale("en");
    const { router } = renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent("github:org/suite")}`);

    const sameCard = (await screen.findByText("Card Same")).closest("article")!;
    const sameBadge = await within(sameCard).findByText("Installed");
    expect(sameBadge.className).toContain("bg-success-soft");
    expect(sameBadge.className).toContain("text-success");
    expect(within(sameCard).getByRole("button", { name: pluginsEnglish.ReviewCollectionViewInstalled })).toBeTruthy();

    const localCard = screen.getByText("Card Local").closest("article")!;
    const localBadge = within(localCard).getByText("Installed locally");
    expect(localBadge.className).toContain("bg-muted");
    expect(localBadge.className).toContain("text-muted-foreground");
    expect(localBadge.className).not.toContain("bg-warning-soft");
    expect(localBadge.className).not.toContain("text-warning");
    expect(within(localCard).queryByText(pluginsEnglish.ReviewCollectionConflictBadge)).toBeNull();
    expect(within(localCard).getByRole("button", { name: pluginsEnglish.ReviewCollectionViewInstalled })).toBeTruthy();

    const devCard = screen.getByText("Card Dev").closest("article")!;
    const devBadge = within(devCard).getByText("Dev folder");
    expect(devBadge.className).toContain("bg-muted");
    expect(devBadge.className).not.toContain("bg-warning-soft");
    expect(within(devCard).queryByText(pluginsEnglish.ReviewCollectionConflictBadge)).toBeNull();
    expect(within(devCard).getByRole("button", { name: pluginsEnglish.ReviewCollectionViewInstalled })).toBeTruthy();

    const nosrcCard = screen.getByText("Card NoSource").closest("article")!;
    const nosrcBadge = within(nosrcCard).getByText("Installed locally");
    expect(nosrcBadge.className).toContain("bg-muted");
    expect(nosrcBadge.className).not.toContain("bg-warning-soft");
    expect(within(nosrcCard).queryByText(pluginsEnglish.ReviewCollectionConflictBadge)).toBeNull();
    expect(within(nosrcCard).getByRole("button", { name: pluginsEnglish.ReviewCollectionViewInstalled })).toBeTruthy();

    const builtinCard = screen.getByText("Card Builtin").closest("article")!;
    const builtinBadge = within(builtinCard).getByText("Built-in");
    expect(builtinBadge.className).toContain("bg-muted");
    expect(builtinBadge.className).not.toContain("bg-warning-soft");
    expect(within(builtinCard).queryByText(pluginsEnglish.ReviewCollectionConflictBadge)).toBeNull();
    expect(within(builtinCard).getByRole("button", { name: pluginsEnglish.ReviewCollectionViewInstalled })).toBeTruthy();

    const conflictCard = screen.getByText("Card Conflict").closest("article")!;
    const conflictBadge = within(conflictCard).getByText(pluginsEnglish.ReviewCollectionConflictBadge);
    expect(conflictBadge.className).toContain("bg-warning-soft");
    expect(conflictBadge.className).toContain("text-warning");
    expect(within(conflictCard).getByRole("button", { name: pluginsEnglish.ReviewCollectionViewConflict })).toBeTruthy();

    act(() => {
      chooseLocale("zh-Hans");
    });
    expect(within(sameCard).getByText(pluginsChinese.DiscoverInstalledBadge)).toBeTruthy();
    expect(within(localCard).getByText(pluginsChinese.DiscoverInstalledLocalBadge)).toBeTruthy();
    expect(within(devCard).getByText(pluginsChinese.OriginDev)).toBeTruthy();
    expect(within(nosrcCard).getByText(pluginsChinese.DiscoverInstalledLocalBadge)).toBeTruthy();
    expect(within(builtinCard).getByText(pluginsChinese.OriginBuiltin)).toBeTruthy();
    expect(within(conflictCard).getByText(pluginsChinese.ReviewCollectionConflictBadge)).toBeTruthy();

    fireEvent.click(within(localCard).getByRole("button", { name: pluginsChinese.ReviewCollectionViewInstalled }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/installed/c-local");
    });

    cleanup();
    chooseLocale("en");
    const conflictView = renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent("github:org/suite")}`);
    const conflictCard2 = (await screen.findByText("Card Conflict")).closest("article")!;
    const conflictBtn = await within(conflictCard2).findByRole("button", {
      name: pluginsEnglish.ReviewCollectionViewConflict,
    });
    fireEvent.click(conflictBtn);
    await waitFor(() => {
      expect(conflictView.router.state.location.pathname).toBe("/settings/plugins/installed/c-conflict");
    });
  });

  it("renders cross-source conflict card with disabled install button and retention details", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: false, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.0.4" });
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "telegram",
            version: "0.2.0",
            description: "Forked Telegram plugin",
            readme: "# Forked",
            digest: "c".repeat(64),
            permissions: ["exec"],
            source: { spec: "github:fork/morning-plugin-telegram", revision: "v0.2.0" },
            conflict: {
              kind: "registered",
              existingOrigin: "installed",
              existingSourceSpec: "github:vibeidle/morning-plugin-telegram",
              existingVersion: "0.1.0",
              sameSource: false,
              overwriteBlocked: true,
            },
          },
        });
      }
      return ok({});
    }) as never);

    renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent("github:fork/morning-plugin-telegram")}`);

    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText(pluginsEnglish.ReviewConflictCrossSourceTitle)).toBeTruthy();
    expect(within(alert).getByText("github:vibeidle/morning-plugin-telegram")).toBeTruthy();
    expect(alert.textContent).toContain("/Plugins/telegram");
    expect(alert.textContent).toContain("data/plugins/telegram");

    const installBtn = screen.getByRole("button", { name: pluginsEnglish.Install }) as HTMLButtonElement;
    expect(installBtn.disabled).toBe(true);
    expect(screen.getByRole("button", { name: pluginsEnglish.ReviewConflictCrossSourceView })).toBeTruthy();
  });

  it("shows source_archive_fallback notice and never writes discoveredSubdir into buildSpecForTarget", async () => {
    const resolvedSpecs: string[] = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugin-settings") {
        return ok({ checkUpdatesEnabled: true, defaultAutoUpdate: "manual", pinNewPagesDefault: false, sidebarOrder: [], replacementOrder: {} });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.0.4" });
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: { source?: string } }) => {
      if (path === "/api/v1/plugins/resolve-source") {
        const src = opts?.body?.source ?? "";
        resolvedSpecs.push(src);
        return ok({
          kind: "plugin",
          plugin: {
            name: "telegram",
            version: src.includes("#v0.0.2") ? "0.0.2" : "0.0.1",
            description: "Telegram plugin",
            readme: "# Telegram",
            digest: "d".repeat(64),
            permissions: [],
            channels: { latest: "v0.0.2" },
            availableVersions: [
              { version: "v0.0.2", publishedAt: "2026-12-28T00:00:00Z", channels: ["latest"] },
              { version: "v0.0.1", publishedAt: "2026-12-20T00:00:00Z" },
            ],
            source: {
              spec: src,
              revision: src.includes("#v0.0.2") ? "v0.0.2" : "v0.0.1",
              discoveredSubdir: "plugin",
              resolvedFrom: "source_archive_fallback",
            },
          },
        });
      }
      return ok({});
    }) as never);

    renderWithRouter(`/settings/plugins/review?source=${encodeURIComponent("github:vibeidle/morning-plugin-telegram")}`);

    expect(await screen.findByText(pluginsEnglish.ReviewSourceArchiveFallbackWarning)).toBeTruthy();
    expect(screen.getByText(/Detected plugin directory: plugin/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /latest/i }));
    fireEvent.click(screen.getByRole("option", { name: /^v0\.0\.2/ }));

    await waitFor(() => expect(resolvedSpecs).toContain("vibeidle/morning-plugin-telegram#v0.0.2"));
    expect(resolvedSpecs.some((s) => s.includes("/plugin#"))).toBe(false);
  });
});

describe("Wave M-2: DetailIntroTab single logical README tab and locale switching", () => {
  it("merges root README.md and README.<locale>.md into one README tab, keeps README.dev.md separate, and respects ?doc", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/docs") {
        return ok({
          name: "telegram",
          documents: [
            { name: "plugin.json", path: "plugin.json", package: "telegram", content: "{}" },
            { name: "README.md", path: "README.md", package: "telegram", content: "# English Guide" },
            { name: "README.zh-CN.md", path: "README.zh-CN.md", package: "telegram", content: "# 中文指南" },
            { name: "CHANGELOG.md", path: "CHANGELOG.md", package: "telegram", content: "## 0.1.0" },
            { name: "README.dev.md", path: "README.dev.md", package: "telegram", content: "# Dev Notes" },
          ],
        });
      }
      return ok({});
    }) as never);

    const detail = makeBaseDetail();
    const { rerender } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailIntroTab detail={detail} initialDoc="README.md" onNavigateTab={vi.fn()} onOpenTable={vi.fn()} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("# English Guide")).toBeTruthy();
    const docGroup = screen.getByRole("group", { name: "Documents" });
    const buttons = within(docGroup).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["README", "CHANGELOG", "README.dev"]);

    act(() => {
      chooseLocale("zh-Hans");
    });
    expect(await screen.findByText("# 中文指南")).toBeTruthy();

    act(() => {
      chooseLocale("en");
    });
    expect(await screen.findByText("# English Guide")).toBeTruthy();

    rerender(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailIntroTab detail={detail} initialDoc="README.zh-CN.md" onNavigateTab={vi.fn()} onOpenTable={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("# 中文指南")).toBeTruthy();
  });
});

describe("Wave M-2: DetailVersionsTab GitHub release pin/unlock, explicit branch, and validate pluginName", () => {
  it("uses raw GitHub tag when pinning, keeps latest option when pinned, and shows explicit branch tracking", async () => {
    const detail = makeBaseDetail({
      version: "0.1.0",
      source: {
        spec: "github:vibeidle/morning-plugin-telegram#v0.1.0",
        revision: "v0.1.0",
        installedAt: "2026-12-20T00:00:00Z",
      },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: "telegram",
          sourceKind: "github",
          sourceSpec: "github:vibeidle/morning-plugin-telegram#v0.1.0",
          supportsVersions: true,
          currentVersion: "0.1.0",
          currentRevision: "v0.1.0",
          pinned: true,
          tracking: "",
          channels: { latest: "v0.2.0" },
          versions: [
            { version: "v0.2.0", publishedAt: "2026-12-28T00:00:00Z", channels: ["latest"] },
            { version: "v0.1.0", publishedAt: "2026-12-20T00:00:00Z", current: true },
          ],
        });
      }
      return ok({});
    }) as never);

    const onRequestSwitch = vi.fn();
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab detail={detail} onRequestSwitch={onRequestSwitch} />
      </QueryClientProvider>,
    );

    const select = (await screen.findByLabelText(pluginsEnglish.TrackSelectLabel)) as HTMLSelectElement;
    expect(within(select).queryByRole("option", { name: /Pin/i })).toBeNull();
    expect(within(select).getByRole("option", { name: "Follow latest" })).toBeTruthy();
    expect(screen.queryByText(/Pinned/i)).toBeNull();
    expect(sourceAndTrackLabel(detail)).toBe("GitHub");

    fireEvent.change(select, { target: { value: "latest" } });
    expect(onRequestSwitch).toHaveBeenCalledWith(
      expect.objectContaining({
        pluginName: "telegram",
        target: "latest",
        targetChannel: "latest",
      }),
    );

    cleanup();
    onRequestSwitch.mockReset();

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: "telegram",
          sourceKind: "github",
          sourceSpec: "github:vibeidle/morning-plugin-telegram#develop",
          supportsVersions: true,
          currentVersion: "0.1.0",
          currentRevision: "a".repeat(40),
          pinned: false,
          tracking: "develop",
          channels: { develop: "a".repeat(40), latest: "v0.1.0" },
          versions: [
            { version: "0.1.0", publishedAt: "2026-12-20T00:00:00Z", channels: ["latest"], current: false },
          ],
        });
      }
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab
          detail={{
            ...detail,
            source: {
              spec: "github:vibeidle/morning-plugin-telegram#develop",
              revision: "a".repeat(40),
              installedAt: "2026-12-20T00:00:00Z",
            },
          }}
          onRequestSwitch={onRequestSwitch}
        />
      </QueryClientProvider>,
    );

    const branchSelect = (await screen.findByLabelText(pluginsEnglish.TrackSelectLabel)) as HTMLSelectElement;
    expect(branchSelect.value).toBe("develop");
    expect(within(branchSelect).getByRole("option", { name: "Follow develop" })).toBeTruthy();
    expect(within(branchSelect).getByRole("option", { name: "Follow latest" })).toBeTruthy();
    expect(screen.queryByText(pluginsEnglish.VersionsCurrentChip)).toBeNull();
  });

  it("passes pluginName to POST /api/v1/plugins/validate from PluginSwitchVersionDialog", async () => {
    const validateBodies: unknown[] = [];
    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/api/v1/plugins/validate") {
        validateBodies.push(opts?.body);
        return ok({
          name: "telegram",
          version: "0.2.0",
          description: "Telegram",
          digest: "e".repeat(64),
          permissions: ["exec"],
        });
      }
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginSwitchVersionDialog
          request={{
            pluginName: "telegram",
            pluginTitle: "Telegram",
            fromVersion: "0.1.0",
            target: "v0.2.0",
            targetVersion: "v0.2.0",
            targetChannel: "latest",
            preserveSource: true,
            sourceSpec: "github:vibeidle/morning-plugin-telegram",
            isUpgrade: true,
          }}
          onClose={vi.fn()}
          onSwitched={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await waitFor(() =>
      expect(validateBodies).toContainEqual({
        source: "github:vibeidle/morning-plugin-telegram",
        pluginName: "telegram",
      }),
    );
    expect(screen.queryByRole("checkbox", { name: /Pin at/i })).toBeNull();
  });

  it("localizes installed plugin list and detail header titles and full descriptions when toggling locale", async () => {
    const detail = makeBaseDetail();
    const listItem: Schemas["http.PluginResp"] = {
      name: detail.name,
      title: detail.title,
      titles: detail.titles,
      description: detail.description,
      descriptions: detail.descriptions,
      version: detail.version,
      origin: detail.origin,
      enabled: true,
      builtin: false,
      riskLevel: "elevated",
      permissions: ["exec"],
      documents: ["README.md"],
      tools: [],
      source: detail.source,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [listItem] });
      if (path === "/api/v1/plugins/{name}") return ok(detail);
      if (path === "/api/v1/plugins/{name}/docs") return ok({ name: "telegram", documents: [] });
      if (path === "/api/v1/plugins/jobs") return ok({ items: [] });
      if (path === "/api/v1/plugin-services") return ok({ items: [] });
      return ok({});
    }) as never);

    renderWithRouter("/settings/plugins");
    expect(await screen.findByText("Telegram")).toBeTruthy();

    act(() => {
      chooseLocale("zh-Hans");
    });
    expect(await screen.findByText("电报")).toBeTruthy();
    expect(screen.getByText(pluginsChinese.NavInstalled)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "电报" }));
    expect(await screen.findByText(detail.descriptions!["zh-Hans"]!)).toBeTruthy();

    act(() => {
      chooseLocale("en");
    });
    expect(await screen.findByText(detail.description)).toBeTruthy();
  });

  it("M5: preserves slash branch ref from collection item spec through review and install", async () => {
    const resolveCalls: string[] = [];
    const installCalls: unknown[] = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins") return ok({ items: [] });
      if (path === "/api/v1/plugins/settings") return ok({ pinNewPagesDefault: true });
      if (path === "/api/v1/plugins/catalog") return ok({ enabled: false, plugins: [] });
      if (path === "/api/v1/settings") return ok({ version: "0.9.0" });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/plugins/resolve-source") {
        const src = String(opts?.body?.source ?? "");
        resolveCalls.push(src);
        if (src === "https://github.com/org/demo/tree/feature/one") {
          return ok({
            kind: "collection",
            collection: {
              source: { revision: "c".repeat(40), resolvedFrom: "source_archive" },
              items: [
                {
                  subdir: "plugins/p001",
                  spec: "github:org/demo/plugins/p001#feature/one",
                  name: "p001",
                  version: "1.0.0",
                  title: "Plugin 001",
                  description: "Second plugin",
                  riskLevel: "declarative",
                },
              ],
            },
          });
        }
        return ok({
          kind: "plugin",
          plugin: {
            name: "p001",
            version: "1.0.0",
            title: "Plugin 001",
            description: "Second plugin",
            digest: "d".repeat(64),
            riskLevel: "declarative",
            permissions: [],
            source: {
              spec: src,
              revision: "c".repeat(40),
              subdir: "plugins/p001",
              resolvedFrom: "source_archive",
            },
          },
        });
      }
      if (path === "/api/v1/plugins/install") {
        installCalls.push(opts?.body);
        return ok({ name: "p001" });
      }
      return ok({});
    }) as never);

    renderWithRouter(
      `/settings/plugins/review?source=${encodeURIComponent("https://github.com/org/demo/tree/feature/one")}`,
    );

    const reviewBtn = await screen.findByRole("button", { name: pluginsEnglish.ReviewCollectionReviewAndInstall });
    fireEvent.click(reviewBtn);

    const installBtn = await screen.findByRole("button", { name: pluginsEnglish.Install });
    expect(resolveCalls).toContain("github:org/demo/plugins/p001#feature/one");
    fireEvent.click(installBtn);

    await waitFor(() =>
      expect(installCalls).toContainEqual({
        source: "github:org/demo/plugins/p001#feature/one",
        approvedDigest: "d".repeat(64),
      }),
    );
  });

  it("M6: shows source_archive_fallback warning and submits approvedDigest in switch and archive update dialogs", async () => {
    const switchCalls: unknown[] = [];
    const updateCalls: unknown[] = [];
    const digest = "a".repeat(64);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/plugins/{name}/switch-version") {
        switchCalls.push(opts?.body);
        return ok({
          name: "example",
          dryRun: Boolean(opts?.body?.dryRun),
          switched: !opts?.body?.dryRun,
          fromVersion: "1.0.0",
          toVersion: "1.0.0",
          target: "v1.0.0",
          sourceSpec: "github:org/demo#v1.0.0",
          revision: "v1.0.0",
          digest,
          approvalRequired: false,
          preview: {
            name: "example",
            version: "1.0.0",
            description: "Example",
            digest,
            permissions: [],
            source: {
              spec: "github:org/demo#v1.0.0",
              revision: "v1.0.0",
              resolvedFrom: "source_archive_fallback",
            },
          },
        });
      }
      if (path === "/api/v1/plugins/validate") {
        return ok({
          name: "example",
          version: "2.0.0",
          description: "Example",
          digest,
          permissions: [],
          source: {
            spec: "github:org/demo",
            revision: "v2.0.0",
            resolvedFrom: "source_archive_fallback",
          },
        });
      }
      if (path === "/api/v1/plugins/update") {
        updateCalls.push(opts?.body);
        return ok({ updated: true });
      }
      return ok({});
    }) as never);

    const { unmount } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginSwitchVersionDialog
          request={{
            pluginName: "example",
            pluginTitle: "Example",
            fromVersion: "1.0.0",
            target: "v1.0.0",
            targetVersion: "v1.0.0",
            isUpgrade: true,
          }}
          onClose={vi.fn()}
          onSwitched={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(pluginsEnglish.ReviewSourceArchiveFallbackWarning)).toBeTruthy();
    expect(screen.queryByRole("checkbox", { name: /Pin at/i })).toBeNull();
    expect(screen.queryByText(/Pinned/i)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: pluginsEnglish.SwitchVersionFollowAction }));
    await waitFor(() =>
      expect(switchCalls).toContainEqual({
        target: "v1.0.0",
        dryRun: false,
        approvedDigest: digest,
      }),
    );
    unmount();

    const { unmount: unmountPreserve } = render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginSwitchVersionDialog
          request={{
            pluginName: "example",
            pluginTitle: "Example",
            fromVersion: "1.0.0",
            target: "v2.0.0",
            targetVersion: "v2.0.0",
            targetChannel: "latest",
            preserveSource: true,
            sourceSpec: "github:org/demo",
            isUpgrade: true,
          }}
          onClose={vi.fn()}
          onSwitched={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(pluginsEnglish.ReviewSourceArchiveFallbackWarning)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: pluginsEnglish.Update }));
    await waitFor(() =>
      expect(updateCalls).toContainEqual({
        names: ["example"],
        approvedDigests: { example: digest },
      }),
    );
    unmountPreserve();

    updateCalls.length = 0;
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginArchiveUpdateDialog
          pkg={{
            name: "example",
            title: "Example",
            version: "1.0.0",
            origin: "installed",
            builtin: false,
            permissions: [],
            source: { spec: "github:org/demo", revision: "v1.0.0", installedAt: "2026-12-28T00:00:00Z" },
          }}
          onClose={vi.fn()}
          onUpdated={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(pluginsEnglish.ReviewSourceArchiveFallbackWarning)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: pluginsEnglish.Update }));
    await waitFor(() =>
      expect(updateCalls).toContainEqual({
        names: ["example"],
        approvedDigests: { example: digest },
      }),
    );
  });

  it("M7: DetailVersionsTab preserves current version and latest tracking while showing probeError alert", async () => {
    const detail = makeBaseDetail({
      name: "example",
      version: "1.0.0",
      source: { spec: "github:org/demo", revision: "v1.0.0", installedAt: "2026-12-28T00:00:00Z" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: "example",
          sourceKind: "github",
          sourceSpec: "github:org/demo",
          supportsVersions: true,
          currentVersion: "1.0.0",
          currentRevision: "v1.0.0",
          tracking: "latest",
          pinned: false,
          channels: {},
          versions: [],
          probeError: "Plugin source returned HTTP 503",
        });
      }
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <DetailVersionsTab detail={detail} onRequestSwitch={vi.fn()} />
      </QueryClientProvider>,
    );

    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText(pluginsEnglish.VersionsProbeFailedTitle)).toBeTruthy();
    expect(within(alert).getByText("Plugin source returned HTTP 503")).toBeTruthy();
    expect(screen.getByText("1.0.0")).toBeTruthy();
    expect(screen.queryByText(pluginsEnglish.StatusUpToDate)).toBeNull();
    const select = screen.getByLabelText(pluginsEnglish.TrackSelectLabel) as HTMLSelectElement;
    expect(select.value).toBe("latest");
    expect(within(select).getByRole("option", { name: "Follow latest" })).toBeTruthy();
    expect(within(select).queryByRole("option", { name: /Pin/i })).toBeNull();
  });

  it("M8: recognizes pinned SemVer tag and 40-char SHA tree URLs on review page without overriding with latest", async () => {
    const sha40 = "0123456789abcdef0123456789abcdef01234567";
    expect(parseGitHubSpec("https://github.com/org/demo/tree/v1.0.0/plugin")).toEqual({
      ownerRepo: "org/demo",
      subdir: "plugin",
      ref: "v1.0.0",
      isTreeUrl: true,
      isPinnedTreeRef: true,
    });
    expect(parseGitHubSpec(`https://github.com/org/demo/tree/${sha40}/plugin`)).toEqual({
      ownerRepo: "org/demo",
      subdir: "plugin",
      ref: sha40,
      isTreeUrl: true,
      isPinnedTreeRef: true,
    });
    expect(parseGitHubSpec("https://github.com/org/demo/tree/feature/one")).toEqual({
      ownerRepo: "org/demo",
      subdir: "",
      ref: "feature/one",
      isTreeUrl: true,
      isPinnedTreeRef: false,
    });
    expect(
      trackInfoOf({
        origin: "installed",
        builtin: false,
        source: { spec: "https://github.com/org/demo/tree/v1.0.0/plugin", revision: "v1.0.0", installedAt: "2026-12-28T00:00:00Z" },
      }),
    ).toEqual({ mode: "pinned", ref: "v1.0.0" });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/settings") return ok({ pinNewPagesDefault: true });
      if (path === "/api/v1/plugins/catalog") return ok({ enabled: false, plugins: [] });
      if (path === "/api/v1/settings") return ok({ version: "0.9.0" });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/plugins/resolve-source") {
        const src = String(opts?.body?.source ?? "");
        const isSha = src.includes(sha40);
        const isBranch = src.includes("feature/one");
        return ok({
          kind: "plugin",
          plugin: {
            name: "example",
            version: "1.0.0",
            title: "Example",
            description: "Tree pinned plugin",
            digest: "b".repeat(64),
            riskLevel: "declarative",
            permissions: [],
            channels: { latest: "v2.0.0" },
            availableVersions: [
              { version: "v2.0.0", channels: ["latest"], current: false },
              { version: "v1.0.0", current: !isSha && !isBranch },
            ],
            source: {
              spec: src,
              revision: isSha ? sha40 : "v1.0.0",
              subdir: isBranch ? "plugin" : "plugin",
              resolvedFrom: "source_archive",
            },
          },
        });
      }
      return ok({});
    }) as never);

    const { unmount } = renderWithRouter(
      `/settings/plugins/review?source=${encodeURIComponent("https://github.com/org/demo/tree/v1.0.0/plugin")}`,
    );
    const tagPickerBtn = await screen.findByRole("button", { name: /v1\.0\.0/ });
    expect(tagPickerBtn.textContent).toContain("v1.0.0");
    expect(tagPickerBtn.textContent).not.toContain("Pinned");
    expect(tagPickerBtn.textContent).not.toContain("latest");
    fireEvent.click(tagPickerBtn);
    const listbox = await screen.findByRole("listbox");
    expect(within(listbox).queryByText("Pin version")).toBeNull();
    expect(within(listbox).queryByText("Pinned")).toBeNull();
    unmount();

    const { unmount: unmountSha } = renderWithRouter(
      `/settings/plugins/review?source=${encodeURIComponent(`https://github.com/org/demo/tree/${sha40}/plugin`)}`,
    );
    const shaPickerBtn = await screen.findByRole("button", { name: /01234567/ });
    expect(shaPickerBtn.textContent).toContain("01234567");
    expect(shaPickerBtn.textContent).not.toContain("Pinned");
    expect(shaPickerBtn.textContent).not.toContain("latest");
    unmountSha();

    renderWithRouter(
      `/settings/plugins/review?source=${encodeURIComponent("https://github.com/org/demo/tree/feature/one/plugin")}`,
    );
    const branchPickerBtn = await screen.findByRole("button", {
      name: /feature\/one/,
    });
    expect(branchPickerBtn.textContent).toContain("feature/one");
    expect(branchPickerBtn.textContent).not.toContain("latest");
  });

  it("UI polish: localizes static scan findings in zh-Hans and distinguishes same-version pin/follow dialogs", async () => {
    chooseLocale("zh-Hans");
    expect(localizeScanFindingMessage("Package requests local OS process execution (permission: exec)")).toBe(
      "插件申请了本机命令执行权限（exec）",
    );
    expect(localizeScanFindingMessage("External network host referenced: api.telegram.org")).toBe(
      "引用了外部网络域名：api.telegram.org",
    );
    expect(localizeScanFindingMessage("Custom unknown finding")).toBe("Custom unknown finding");

    chooseLocale("en");
    expect(localizeScanFindingMessage("Package requests local OS process execution (permission: exec)")).toBe(
      "Package requests local OS process execution (permission: exec)",
    );

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/switch-version") {
        return ok({
          name: "telegram",
          dryRun: true,
          switched: false,
          fromVersion: "0.0.1",
          toVersion: "0.0.1",
          target: "latest",
          sourceSpec: "github:vibeidle/morning-plugin-telegram",
          revision: "v0.0.1",
          digest: "c".repeat(64),
          approvalRequired: false,
          preview: {
            name: "telegram",
            version: "0.0.1",
            description: "Telegram plugin",
            digest: "c".repeat(64),
            permissions: ["exec"],
          },
        });
      }
      return ok({});
    }) as never);

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <PluginSwitchVersionDialog
          request={{
            pluginName: "telegram",
            pluginTitle: "Telegram",
            fromVersion: "0.0.1",
            target: "latest",
            targetVersion: "0.0.1",
            targetChannel: "latest",
            isUpgrade: true,
          }}
          onClose={vi.fn()}
          onSwitched={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByRole("heading", { name: "Switch Telegram tracking" })).toBeTruthy();
    const confirmBtn = screen.getByRole("button", { name: pluginsEnglish.SwitchVersionFollowAction });
    await waitFor(() => expect((confirmBtn as HTMLButtonElement).disabled).toBe(false));
  });

  it("M1: omits pinned npm/HTTP version from channel dropdown and sends target=latest for both preview and submit", async () => {
    for (const tc of [
      {
        sourceKind: "npm" as const,
        sourceSpec: "npm:exact@1.0.0",
        latestVersion: "1.2.0",
        confirmLabel: pluginsEnglish.Update,
      },
      {
        sourceKind: "http" as const,
        sourceSpec: "https://cdn.example.com/plugins/exact/manifest.json#1.0.0",
        latestVersion: "1.0.0",
        confirmLabel: pluginsEnglish.SwitchVersionFollowAction,
      },
    ]) {
      const switchCalls: unknown[] = [];
      const detail = makeBaseDetail({
        name: "exact",
        title: "Exact Plugin",
        version: "1.0.0",
        permissions: [],
        riskLevel: "declarative",
        source: {
          spec: tc.sourceSpec,
          revision: "1.0.0",
          installedAt: "2026-12-20T00:00:00Z",
        },
      });

      vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
        if (path === "/api/v1/plugins/{name}/versions") {
          return ok({
            name: "exact",
            sourceKind: tc.sourceKind,
            sourceSpec: tc.sourceSpec,
            supportsVersions: true,
            currentVersion: "1.0.0",
            currentRevision: "1.0.0",
            pinned: true,
            tracking: "1.0.0",
            channels: { latest: tc.latestVersion, beta: "1.3.0-beta.1" },
            versions: [
              ...(tc.latestVersion !== "1.0.0"
                ? [{ version: tc.latestVersion, publishedAt: "2026-12-28T00:00:00Z", channels: ["latest"] }]
                : []),
              {
                version: "1.0.0",
                publishedAt: "2026-12-20T00:00:00Z",
                current: true,
                ...(tc.latestVersion === "1.0.0" ? { channels: ["latest"] } : {}),
              },
            ],
          });
        }
        return ok({});
      }) as never);

      vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: { target?: string; dryRun?: boolean } }) => {
        if (path === "/api/v1/plugins/{name}/switch-version") {
          switchCalls.push(opts?.body);
          return ok({
            name: "exact",
            dryRun: Boolean(opts?.body?.dryRun),
            switched: !opts?.body?.dryRun,
            fromVersion: "1.0.0",
            toVersion: tc.latestVersion,
            target: opts?.body?.target ?? "",
            sourceSpec: tc.sourceSpec.replace(/[@#]1\.0\.0$/, ""),
            revision: tc.latestVersion,
            digest: "d".repeat(64),
            approvalRequired: false,
            preview: {
              name: "exact",
              version: tc.latestVersion,
              description: "Exact plugin",
              digest: "d".repeat(64),
              permissions: [],
              findings: [],
            },
          });
        }
        return ok({});
      }) as never);

      function Harness() {
        const [req, setReq] = useState<VersionSwitchRequest | null>(null);
        return (
          <>
            <DetailVersionsTab detail={detail} onRequestSwitch={setReq} />
            <PluginSwitchVersionDialog request={req} onClose={() => setReq(null)} onSwitched={vi.fn()} />
          </>
        );
      }

      render(
        <QueryClientProvider client={makeQueryClient()}>
          <Harness />
        </QueryClientProvider>,
      );

      const select = (await screen.findByLabelText(pluginsEnglish.TrackSelectLabel)) as HTMLSelectElement;
      expect(select.value).toBe("");
      expect(within(select).queryByRole("option", { name: /1\.0\.0/ })).toBeNull();
      expect(within(select).getByRole("option", { name: "Follow latest" })).toBeTruthy();
      expect(within(select).getByRole("option", { name: "Follow beta" })).toBeTruthy();

      fireEvent.change(select, { target: { value: "latest" } });
      const dlg = await screen.findByRole("dialog");
      await waitFor(() =>
        expect(switchCalls).toContainEqual({
          target: "latest",
          dryRun: true,
        }),
      );
      const confirmBtn = within(dlg).getByRole("button", { name: tc.confirmLabel }) as HTMLButtonElement;
      await waitFor(() => expect(confirmBtn.disabled).toBe(false));
      fireEvent.click(confirmBtn);
      await waitFor(() =>
        expect(switchCalls).toContainEqual({
          target: "latest",
          dryRun: false,
        }),
      );

      cleanup();
      vi.restoreAllMocks();
    }
  });

  it("C2: shows auto-update pause notice in rollback confirmation dialog and omits it on tracking channel upgrade", async () => {
    chooseLocale("zh-Hans");
    const detail = makeBaseDetail({
      name: "acme-plugin",
      title: "Acme",
      version: "2.0.0",
      permissions: [],
      riskLevel: "declarative",
      source: { spec: "npm:acme-plugin@latest", revision: "2.0.0", installedAt: "2026-12-20T00:00:00Z" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/{name}/versions") {
        return ok({
          name: "acme-plugin",
          supportsVersions: true,
          currentVersion: "2.0.0",
          currentRevision: "2.0.0",
          tracking: "latest",
          pinned: false,
          sourceKind: "npm",
          channels: { latest: "2.1.0" },
          versions: [
            { version: "2.1.0", current: false, channels: ["latest"], publishedAt: "2026-12-30T00:00:00Z" },
            { version: "2.0.0", current: true, publishedAt: "2026-12-20T00:00:00Z" },
            { version: "1.9.0", current: false, publishedAt: "2026-12-10T00:00:00Z" },
          ],
        });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: { target?: string } }) => {
      if (path === "/api/v1/plugins/{name}/switch-version") {
        const target = opts?.body?.target ?? "";
        return ok({
          name: "acme-plugin",
          dryRun: true,
          switched: false,
          fromVersion: "2.0.0",
          toVersion: target === "latest" ? "2.1.0" : target,
          target,
          digest: "e".repeat(64),
          approvalRequired: false,
          preview: { name: "acme-plugin", version: target, digest: "e".repeat(64), permissions: [], findings: [] },
        });
      }
      return ok({});
    }) as never);

    function Harness() {
      const [req, setReq] = useState<VersionSwitchRequest | null>(null);
      return (
        <>
          <DetailVersionsTab detail={detail} onRequestSwitch={setReq} />
          <PluginSwitchVersionDialog request={req} onClose={() => setReq(null)} onSwitched={vi.fn()} />
        </>
      );
    }

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <Harness />
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "回滚" }));
    const rollbackDlg = await screen.findByRole("dialog");
    expect(within(rollbackDlg).getByText("回滚到历史版本后不会自动更新，可在版本页重新选择跟踪渠道。")).toBeTruthy();

    fireEvent.click(within(rollbackDlg).getByRole("button", { name: "取消" }));
    fireEvent.click(await screen.findByRole("button", { name: "更新" }));
    const updateDlg = await screen.findByRole("dialog");
    expect(within(updateDlg).queryByText("回滚到历史版本后不会自动更新，可在版本页重新选择跟踪渠道。")).toBeNull();
  });
});
