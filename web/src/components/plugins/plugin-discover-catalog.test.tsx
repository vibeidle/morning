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
import { client, type Schemas } from "@/lib/api";
import {
  buildSpecForTarget,
  classifyCatalogInstallMatch,
  parseGitHubSpec,
  parsePluginSourceInput,
  sameCanonicalPluginSource,
  sourceKindOf,
} from "@/lib/plugin-helpers";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese, pluginsEnglish } from "@/locales/plugins";
import PluginsDiscoverPage from "@/pages/plugins-discover";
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

function renderWithRouter(initialPath: string, queryClient = makeQueryClient()) {
  const root = createRootRoute({ component: () => <Outlet /> });
  const discover = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/discover",
    component: PluginsDiscoverPage,
  });
  const review = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/review",
    validateSearch: (s: Record<string, unknown>) => ({
      source: typeof s.source === "string" ? s.source : undefined,
      name: typeof s.name === "string" ? s.name : undefined,
    }),
    component: PluginReviewPage,
  });
  const detail = createRoute({
    getParentRoute: () => root,
    path: "/settings/plugins/installed/$name",
    validateSearch: (s: Record<string, unknown>) => ({
      tab: typeof s.tab === "string" ? s.tab : undefined,
    }),
    component: () => <div data-testid="installed-detail">Installed Plugin Detail</div>,
  });

  const routeTree = root.addChildren([discover, review, detail]);
  const router = createRouter({
    routeTree,
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router as never} />
    </QueryClientProvider>,
  );
  return { ...view, router, queryClient };
}

const TELEGRAM_SVG_PATH = "M12 2L2 7l10 5 10-5-10-5z";

const SAMPLE_CATALOG: Schemas["http.PluginCatalogEntryResp"][] = [
  {
    name: "telegram",
    repo: "vibeidle/morning-plugin-telegram",
    spec: "github:vibeidle/morning-plugin-telegram",
    title: "Telegram",
    titles: { "zh-Hans": "Telegram 个人号" },
    description: "Connect personal Telegram accounts.",
    descriptions: { "zh-Hans": "接入 Telegram 个人号与群聊消息。" },
    icon: { path: TELEGRAM_SVG_PATH, viewBox: "0 0 24 24", mode: "fill" },
    author: "vibeidle",
    official: true,
    version: "0.1.0",
    category: "channels",
    keywords: ["messaging", "im"],
    updatedAt: "2026-12-30T10:00:00Z",
    stars: 50,
  },
  {
    name: "analytics-extra",
    spec: "github:community/analytics-extra",
    title: "Analytics Extra",
    description: "Unknown category plugin",
    category: "analytics",
    version: "0.2.0",
  },
  {
    name: "uncategorized-tool",
    spec: "github:community/uncategorized-tool",
    title: "Uncategorized Tool",
    description: "Empty category plugin",
    category: "",
    version: "0.1.0",
  },
];

beforeEach(() => {
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Plugin Discover Catalog & Review Icon", () => {
  it("renders exact 6 category pills without local/dev, buckets unknown/empty into Other, renders icon/i18n/official badge, and supports multilingual search", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "0.1.0" });
      if (path === "/api/v1/plugins") return ok({ items: [] });
      if (path === "/api/v1/plugins/catalog") {
        return ok({ version: 1, plugins: SAMPLE_CATALOG });
      }
      return ok({});
    }) as never);

    const { container } = renderWithRouter("/settings/plugins/discover");

    expect(await screen.findByText("Telegram 个人号")).toBeTruthy();
    expect(screen.getByText("接入 Telegram 个人号与群聊消息。")).toBeTruthy();
    expect(screen.getByText("官方")).toBeTruthy();
    expect(container.querySelector(`svg path[d="${TELEGRAM_SVG_PATH}"]`)).toBeTruthy();

    const categoryGroup = screen.getByRole("group", { name: pluginsChinese.DiscoverCatAll });
    const pillLabels = within(categoryGroup)
      .getAllByRole("button")
      .map((btn) => btn.textContent?.trim());
    expect(pillLabels).toEqual(["全部", "通道", "技能", "工作流", "集成", "其他"]);
    expect(pillLabels).not.toContain("本机工具");
    expect(pillLabels).not.toContain("开发");

    fireEvent.click(within(categoryGroup).getByRole("button", { name: "通道" }));
    expect(screen.getByText("Telegram 个人号")).toBeTruthy();
    expect(screen.queryByText("Analytics Extra")).toBeNull();
    expect(screen.queryByText("Uncategorized Tool")).toBeNull();

    fireEvent.click(within(categoryGroup).getByRole("button", { name: "其他" }));
    expect(screen.queryByText("Telegram 个人号")).toBeNull();
    expect(screen.getByText("Analytics Extra")).toBeTruthy();
    expect(screen.getByText("Uncategorized Tool")).toBeTruthy();

    fireEvent.click(within(categoryGroup).getByRole("button", { name: "全部" }));
    const searchInput = screen.getByRole("textbox", { name: pluginsChinese.DiscoverInputLabel });

    fireEvent.change(searchInput, { target: { value: "telegram" } });
    expect(screen.getByText("Telegram 个人号")).toBeTruthy();
    expect(screen.queryByText("Analytics Extra")).toBeNull();

    fireEvent.change(searchInput, { target: { value: "个人号" } });
    expect(screen.getByText("Telegram 个人号")).toBeTruthy();
    expect(screen.queryByText("Analytics Extra")).toBeNull();

    cleanup();
    chooseLocale("en");
    renderWithRouter("/settings/plugins/discover");
    expect(await screen.findByText("Telegram")).toBeTruthy();
    expect(screen.getByText("Official")).toBeTruthy();
    const enGroup = screen.getByRole("group", { name: pluginsEnglish.DiscoverCatAll });
    expect(
      within(enGroup)
        .getAllByRole("button")
        .map((btn) => btn.textContent?.trim()),
    ).toEqual(["All", "Channels", "Skills", "Workflow", "Integrations", "Other"]);
  });

  it("distinguishes same-source installed plugins from cross-source name conflicts on Discover cards", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "0.1.0" });
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            {
              name: "telegram",
              title: "Local Telegram Fork",
              description: "Installed locally",
              version: "0.0.1",
              origin: "installed",
              enabled: true,
              builtin: false,
              source: {
                spec: "/tmp/local-telegram",
                revision: "abc123",
                installedAt: "2026-12-20T00:00:00Z",
              },
            },
            {
              name: "analytics-extra",
              title: "Analytics Extra",
              description: "Same source installed",
              version: "0.2.0",
              origin: "installed",
              enabled: true,
              builtin: false,
              source: {
                spec: "github:community/analytics-extra",
                revision: "v0.2.0",
                installedAt: "2026-12-20T00:00:00Z",
              },
            },
          ],
        });
      }
      if (path === "/api/v1/plugins/catalog") {
        return ok({ version: 1, plugins: SAMPLE_CATALOG });
      }
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "telegram",
            title: "Telegram",
            description: "Connect personal Telegram accounts.",
            icon: { path: TELEGRAM_SVG_PATH, viewBox: "0 0 24 24", mode: "fill" },
          },
        });
      }
      return ok({});
    }) as never);

    const { router } = renderWithRouter("/settings/plugins/discover");

    const telegramCard = (await screen.findByText("Telegram 个人号")).closest("button");
    expect(telegramCard).toBeTruthy();
    expect(within(telegramCard!).queryByText(pluginsChinese.DiscoverInstalledBadge)).toBeNull();
    expect(within(telegramCard!).getByText(pluginsChinese.ReviewCollectionConflictBadge)).toBeTruthy();

    const sameSourceCard = screen.getByText("Analytics Extra").closest("button");
    expect(sameSourceCard).toBeTruthy();
    expect(within(sameSourceCard!).getByText(pluginsChinese.DiscoverInstalledBadge)).toBeTruthy();
    expect(within(sameSourceCard!).queryByText(pluginsChinese.ReviewCollectionConflictBadge)).toBeNull();

    fireEvent.click(telegramCard!);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/review");
      expect(router.state.location.search).toMatchObject({
        source: "github:vibeidle/morning-plugin-telegram",
        name: "telegram",
      });
    });

    cleanup();
    const sameView = renderWithRouter("/settings/plugins/discover");
    const sameCard2 = (await screen.findByText("Analytics Extra")).closest("button");
    fireEvent.click(sameCard2!);
    await waitFor(() => {
      expect(sameView.router.state.location.pathname).toBe("/settings/plugins/installed/analytics-extra");
    });
  });

  it("renders preview.icon inside PluginIconTile on PluginReviewPage", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugin-settings") {
        return ok({
          checkUpdatesEnabled: true,
          defaultAutoUpdate: "manual",
          pinNewPagesDefault: true,
          sidebarOrder: [],
          replacementOrder: {},
        });
      }
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: [] });
      if (path === "/api/v1/system-settings") return ok({ version: "0.1.0" });
      return ok({});
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/plugins/resolve-source") {
        return ok({
          kind: "plugin",
          plugin: {
            name: "telegram",
            version: "0.1.0",
            title: "Telegram",
            titles: { "zh-Hans": "Telegram 个人号" },
            description: "Connect personal Telegram accounts.",
            descriptions: { "zh-Hans": "接入 Telegram 个人号与群聊消息。" },
            icon: { path: TELEGRAM_SVG_PATH, viewBox: "0 0 24 24", mode: "fill" },
            digest: "a".repeat(64),
          },
        });
      }
      return ok({});
    }) as never);

    const { container } = renderWithRouter(
      "/settings/plugins/review?source=github:vibeidle/morning-plugin-telegram&name=telegram",
    );
    expect(await screen.findByText("Telegram 个人号")).toBeTruthy();
    expect(container.querySelector(`svg path[d="${TELEGRAM_SVG_PATH}"]`)).toBeTruthy();
  });

  it("supports bare owner/repo as canonical GitHub spec, rejects npm:// and bare @scope/pkg, and handles Discover paste and legacy conflict equivalence", async () => {
    expect(parsePluginSourceInput("vibeidle/morning-plugin-telegram")).toMatchObject({
      state: "source",
      kind: "github",
      base: "vibeidle/morning-plugin-telegram",
      wanted: "",
    });
    expect(parsePluginSourceInput("vibeidle/morning-plugins/plugins/weather#v1.2.3")).toMatchObject({
      state: "source",
      kind: "github",
      base: "vibeidle/morning-plugins/plugins/weather",
      wanted: "v1.2.3",
    });
    expect(parsePluginSourceInput("github:vibeidle/morning-plugin-telegram#main")).toMatchObject({
      state: "source",
      kind: "github",
      wanted: "main",
    });
    expect(parsePluginSourceInput("npm:@scope/demo@1.0.0")).toMatchObject({
      state: "source",
      kind: "npm",
      wanted: "1.0.0",
    });

    for (const nonSource of [
      "npm://foo",
      "npm://@scope/foo",
      "@scope/pkg",
      "pkg",
      "./rel",
      "../rel",
      "owner/repo/",
      "owner/repo#",
      "owner/.",
      "owner/..",
      "owner/repo/../escape",
      "owner/repo with space",
      "owner//repo",
    ]) {
      expect(parsePluginSourceInput(nonSource).state, `input ${nonSource} must not be installable`).toBe("search");
    }

    expect(parseGitHubSpec("vibeidle/morning-plugins/plugins/weather#v1.2.3")).toEqual({
      ownerRepo: "vibeidle/morning-plugins",
      subdir: "plugins/weather",
      ref: "v1.2.3",
      isTreeUrl: false,
      isPinnedTreeRef: false,
    });
    expect(
      sourceKindOf({
        origin: "installed",
        builtin: false,
        source: { spec: "vibeidle/morning-plugin-telegram", revision: "v0.1.0", installedAt: "" },
      }),
    ).toBe("github");
    expect(buildSpecForTarget("github:vibeidle/demo#v0.1.0", "latest")).toBe("vibeidle/demo");
    expect(buildSpecForTarget("vibeidle/demo/plugins/a#v0.1.0", "latest")).toBe("vibeidle/demo/plugins/a");
    expect(buildSpecForTarget("vibeidle/demo", "v0.2.0")).toBe("vibeidle/demo#v0.2.0");
    expect(sameCanonicalPluginSource("vibeidle/morning-plugin-telegram", "github:VibeIdle/morning-plugin-telegram.git")).toBe(true);
    expect(sameCanonicalPluginSource("vibeidle/morning-plugin-telegram", "https://github.com/vibeidle/morning-plugin-telegram")).toBe(true);

    const sha40 = "a".repeat(40);
    const spacedPrefixed = `github:acme/demo/plugins/My Plugin#${sha40}`;
    const spacedEncodedURL = `https://github.com/acme/demo/tree/${sha40}/plugins/My%20Plugin`;
    expect(parsePluginSourceInput(`acme/demo/plugins/My Plugin#${sha40}`).state).toBe("search");
    expect(parsePluginSourceInput(spacedPrefixed)).toMatchObject({ state: "source", kind: "github", wanted: sha40 });
    expect(parseGitHubSpec(spacedPrefixed)).toEqual({
      ownerRepo: "acme/demo",
      subdir: "plugins/My Plugin",
      ref: sha40,
      isTreeUrl: false,
      isPinnedTreeRef: false,
    });
    expect(
      sourceKindOf({
        origin: "installed",
        builtin: false,
        source: { spec: spacedPrefixed, revision: sha40, installedAt: "" },
      }),
    ).toBe("github");
    expect(sameCanonicalPluginSource(spacedPrefixed, spacedEncodedURL)).toBe(true);
    const switchedSpaced = buildSpecForTarget(spacedEncodedURL, "v1.0.0");
    expect(switchedSpaced).toBe("github:acme/demo/plugins/My Plugin#v1.0.0");
    expect(parsePluginSourceInput(switchedSpaced)).toMatchObject({ state: "source", kind: "github", wanted: "v1.0.0" });
    expect(parseGitHubSpec(switchedSpaced)).toEqual({
      ownerRepo: "acme/demo",
      subdir: "plugins/My Plugin",
      ref: "v1.0.0",
      isTreeUrl: false,
      isPinnedTreeRef: false,
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "0.1.0" });
      if (path === "/api/v1/plugins") {
        return ok({
          items: [
            {
              name: "telegram",
              title: "Telegram",
              description: "Legacy github: stored source",
              version: "0.1.0",
              origin: "installed",
              enabled: true,
              builtin: false,
              source: {
                spec: "github:vibeidle/morning-plugin-telegram",
                revision: "v0.1.0",
                installedAt: "2026-12-20T00:00:00Z",
              },
            },
          ],
        });
      }
      if (path === "/api/v1/plugins/catalog") {
        return ok({
          version: 1,
          plugins: [
            {
              ...SAMPLE_CATALOG[0]!,
              spec: "vibeidle/morning-plugin-telegram",
            },
          ],
        });
      }
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockResolvedValue(
      ok({
        kind: "plugin",
        plugin: {
          name: "telegram",
          title: "Telegram",
          description: "Connect personal Telegram accounts.",
        },
      }) as never,
    );

    const { router } = renderWithRouter("/settings/plugins/discover");
    const telegramCard = (await screen.findByText("Telegram 个人号")).closest("button");
    expect(telegramCard).toBeTruthy();
    expect(within(telegramCard!).getByText(pluginsChinese.DiscoverInstalledBadge)).toBeTruthy();
    expect(within(telegramCard!).queryByText(pluginsChinese.ReviewCollectionConflictBadge)).toBeNull();

    const input = screen.getByRole("textbox", { name: pluginsChinese.DiscoverInputLabel });
    fireEvent.change(input, { target: { value: "npm://foo" } });
    expect(screen.getByRole("button", { name: pluginsChinese.SearchAction })).toBeTruthy();
    fireEvent.change(input, { target: { value: "@scope/pkg" } });
    expect(screen.getByRole("button", { name: pluginsChinese.SearchAction })).toBeTruthy();

    fireEvent.change(input, { target: { value: "vibeidle/morning-plugin-telegram#v0.0.1" } });
    const installBtn = screen.getByRole("button", { name: pluginsChinese.Install });
    fireEvent.click(installBtn);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/review");
      expect(router.state.location.search).toMatchObject({
        source: "vibeidle/morning-plugin-telegram#v0.0.1",
      });
    });
  });

  it("classifies Discover cards into four states (installed, local/dev/builtin/no-source, conflict) in zh-Hans and en", async () => {
    expect(classifyCatalogInstallMatch(undefined, "vibeidle/morning-plugin-telegram")).toBe("none");
    expect(
      classifyCatalogInstallMatch(
        { origin: "installed", builtin: false, source: { spec: "github:vibeidle/morning-plugin-telegram", revision: "v0.1.0", installedAt: "" } },
        "vibeidle/morning-plugin-telegram",
      ),
    ).toBe("installed");
    expect(
      classifyCatalogInstallMatch(
        { origin: "installed", builtin: false, source: { spec: "", revision: "", installedAt: "" } },
        "",
      ),
    ).toBe("local_or_dev");
    expect(classifyCatalogInstallMatch({ origin: "installed", builtin: false }, "vibeidle/morning-plugin-telegram")).toBe("local_or_dev");
    expect(classifyCatalogInstallMatch({ origin: "local", builtin: false }, "vibeidle/morning-plugin-telegram")).toBe("local_or_dev");
    expect(classifyCatalogInstallMatch({ origin: "dev", builtin: false }, "vibeidle/morning-plugin-telegram")).toBe("local_or_dev");
    expect(classifyCatalogInstallMatch({ origin: "builtin", builtin: true }, "vibeidle/morning-plugin-telegram")).toBe("local_or_dev");
    expect(
      classifyCatalogInstallMatch(
        { origin: "installed", builtin: false, source: { spec: "other/telegram", revision: "v0.1.0", installedAt: "" } },
        "vibeidle/morning-plugin-telegram",
      ),
    ).toBe("source_conflict");

    const catalogSix: Schemas["http.PluginCatalogEntryResp"][] = [
      { ...SAMPLE_CATALOG[0]!, name: "p-same", spec: "vibeidle/morning-plugin-telegram", title: "Same Source", titles: undefined, description: "Catalog desc same", descriptions: undefined },
      { ...SAMPLE_CATALOG[0]!, name: "p-local", spec: "vibeidle/p-local", title: "Catalog Local", titles: undefined, description: "Catalog desc local", descriptions: undefined },
      { ...SAMPLE_CATALOG[0]!, name: "p-dev", spec: "vibeidle/p-dev", title: "Catalog Dev", titles: undefined, description: "Catalog desc dev", descriptions: undefined },
      { ...SAMPLE_CATALOG[0]!, name: "p-nosrc", spec: "vibeidle/p-nosrc", title: "Catalog NoSource", titles: undefined, description: "Catalog desc nosrc", descriptions: undefined },
      { ...SAMPLE_CATALOG[0]!, name: "p-builtin", spec: "vibeidle/p-builtin", title: "Catalog Builtin", titles: undefined, description: "Catalog desc builtin", descriptions: undefined },
      { ...SAMPLE_CATALOG[0]!, name: "p-conflict", spec: "vibeidle/p-conflict", title: "Catalog Conflict", titles: undefined, description: "Catalog desc conflict", descriptions: undefined },
    ];
    const installedSix = [
      {
        name: "p-same",
        title: "Local Title Should Not Override",
        version: "0.1.0",
        origin: "installed",
        enabled: true,
        builtin: false,
        source: { spec: "github:vibeidle/morning-plugin-telegram", revision: "v0.1.0", installedAt: "2026-12-20T00:00:00Z" },
      },
      {
        name: "p-local",
        title: "Secret Local Title",
        description: "Secret Local Desc",
        version: "0.0.1",
        origin: "local",
        enabled: true,
        builtin: false,
      },
      {
        name: "p-dev",
        title: "Secret Dev Title",
        version: "0.0.1",
        origin: "dev",
        devDirectory: "/tmp/p-dev",
        enabled: true,
        builtin: false,
      },
      {
        name: "p-nosrc",
        title: "Secret Inline Title",
        version: "0.0.1",
        origin: "installed",
        enabled: true,
        builtin: false,
      },
      {
        name: "p-builtin",
        title: "Secret Builtin Title",
        version: "0.1.0",
        origin: "builtin",
        enabled: true,
        builtin: true,
      },
      {
        name: "p-conflict",
        title: "Other Repo Plugin",
        version: "0.1.0",
        origin: "installed",
        enabled: true,
        builtin: false,
        source: { spec: "other/p-conflict", revision: "v0.1.0", installedAt: "2026-12-20T00:00:00Z" },
      },
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/system-settings") return ok({ version: "0.1.0" });
      if (path === "/api/v1/plugins") return ok({ items: installedSix });
      if (path === "/api/v1/plugins/catalog") return ok({ version: 1, plugins: catalogSix });
      return ok({});
    }) as never);
    vi.spyOn(client, "POST").mockResolvedValue(ok({ kind: "plugin", plugin: { name: "p-conflict", title: "Catalog Conflict" } }) as never);

    chooseLocale("zh-Hans");
    const { router } = renderWithRouter("/settings/plugins/discover");

    const sameCard = (await screen.findByText("Same Source")).closest("button")!;
    const sameBadge = within(sameCard).getByText("已安装");
    expect(sameBadge.className).toContain("bg-success-soft");
    expect(sameBadge.className).toContain("text-success");
    expect(within(sameCard).queryByText("同名冲突")).toBeNull();

    const localCard = screen.getByText("Catalog Local").closest("button")!;
    const localBadge = within(localCard).getByText("本地已安装");
    expect(localBadge.className).toContain("bg-muted");
    expect(localBadge.className).toContain("text-muted-foreground");
    expect(localBadge.className).not.toContain("bg-warning-soft");
    expect(localBadge.className).not.toContain("text-warning");
    expect(within(localCard).queryByText("同名冲突")).toBeNull();
    expect(within(localCard).queryByText("Secret Local Title")).toBeNull();

    const devCard = screen.getByText("Catalog Dev").closest("button")!;
    const devBadge = within(devCard).getByText("开发目录");
    expect(devBadge.className).toContain("bg-muted");
    expect(devBadge.className).not.toContain("bg-warning-soft");
    expect(within(devCard).queryByText("同名冲突")).toBeNull();

    const nosrcCard = screen.getByText("Catalog NoSource").closest("button")!;
    const nosrcBadge = within(nosrcCard).getByText("本地已安装");
    expect(nosrcBadge.className).toContain("bg-muted");
    expect(nosrcBadge.className).not.toContain("bg-warning-soft");
    expect(within(nosrcCard).queryByText("同名冲突")).toBeNull();

    const builtinCard = screen.getByText("Catalog Builtin").closest("button")!;
    const builtinBadge = within(builtinCard).getByText("内置");
    expect(builtinBadge.className).toContain("bg-muted");
    expect(builtinBadge.className).not.toContain("bg-warning-soft");
    expect(within(builtinCard).queryByText("同名冲突")).toBeNull();

    const conflictCard = screen.getByText("Catalog Conflict").closest("button")!;
    const conflictBadge = within(conflictCard).getByText("同名冲突");
    expect(conflictBadge.className).toContain("bg-warning-soft");
    expect(conflictBadge.className).toContain("text-warning");

    fireEvent.click(localCard);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/installed/p-local");
    });

    cleanup();
    chooseLocale("en");
    const enView = renderWithRouter("/settings/plugins/discover");
    expect(within((await screen.findByText("Same Source")).closest("button")!).getByText("Installed")).toBeTruthy();
    expect(within(screen.getByText("Catalog Local").closest("button")!).getByText("Installed locally")).toBeTruthy();
    expect(within(screen.getByText("Catalog Dev").closest("button")!).getByText("Dev folder")).toBeTruthy();
    expect(within(screen.getByText("Catalog NoSource").closest("button")!).getByText("Installed locally")).toBeTruthy();
    expect(within(screen.getByText("Catalog Builtin").closest("button")!).getByText("Built-in")).toBeTruthy();
    expect(within(screen.getByText("Catalog Conflict").closest("button")!).getByText("Name conflict")).toBeTruthy();

    fireEvent.click(screen.getByText("Catalog Conflict").closest("button")!);
    await waitFor(() => {
      expect(enView.router.state.location.pathname).toBe("/settings/plugins/review");
      expect(enView.router.state.location.search).toMatchObject({
        source: "vibeidle/p-conflict",
        name: "p-conflict",
      });
    });
  });
});
