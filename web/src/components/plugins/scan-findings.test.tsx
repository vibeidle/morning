// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DetailIntroTab } from "@/components/plugins/detail/detail-intro-tab";
import { PluginScanFindingsList, type PluginScanFindingItem } from "@/components/plugins/scan-findings";
import { client } from "@/lib/api";
import type { PluginDetail } from "@/lib/plugin-helpers";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { pluginsChinese, pluginsEnglish } from "@/locales/plugins";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce"),
    media: query,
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

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const makeLocation = (i: number) => ({
  file: `functions/file-${i}.js`,
  line: i * 10,
  snippet: `fetch("https://api.telegram.org/endpoint-${i}")`,
});

const sampleFindings: PluginScanFindingItem[] = [
  {
    severity: "warn",
    category: "privileged_declaration",
    file: "plugin.json",
    line: 0,
    snippet: '"permissions": ["exec"]',
    message: "Package requests local OS process execution (permission: exec)",
    count: 1,
    locations: [{ file: "plugin.json", line: 0, snippet: '"permissions": ["exec"]' }],
  },
  {
    severity: "warn",
    category: "credentials",
    file: "functions/common.js",
    line: 11,
    snippet: "const proxy = process.env.HTTPS_PROXY;",
    message: "Environment variable or credential file access detected",
    count: 2,
    locations: [
      { file: "functions/common.js", line: 11, snippet: "const proxy = process.env.HTTPS_PROXY;" },
      { file: "functions/daemon.js", line: 31, snippet: "env: { ...process.env }" },
    ],
  },
  {
    severity: "note",
    category: "external_network",
    file: "functions/file-1.js",
    line: 10,
    snippet: 'fetch("https://api.telegram.org/endpoint-1")',
    message: "External network host referenced: api.telegram.org",
    count: 8,
    target: "api.telegram.org",
    locations: Array.from({ length: 8 }, (_, idx) => makeLocation(idx + 1)),
  },
];

it("uses neutral outer card, highlights only warning labels, hides file:line by default, and expands via single bottom toggle with 6-item cap", () => {
  const onOpenSource = vi.fn();
  render(<PluginScanFindingsList findings={sampleFindings} onOpenSource={onOpenSource} />);

  const card = screen.getByRole("group", { name: pluginsChinese.ScanSectionTitle });
  expect(card.className).toContain("bg-card");
  expect(card.className).not.toContain("bg-warning-soft");

  const headerBadge = within(card).getByText(formatMessage(pluginsChinese.ScanWarnCountBadge, { count: 2 }));
  expect(headerBadge.className).toContain("bg-warning-soft");
  expect(headerBadge.className).toContain("text-warning");

  expect(within(card).getByText(pluginsChinese.ScanFindingExec)).toBeTruthy();
  expect(within(card).getByText(pluginsChinese.ScanFindingCredentials)).toBeTruthy();
  expect(within(card).getByText("api.telegram.org")).toBeTruthy();
  expect(card.textContent).toContain("（8 处）");
  expect(card.textContent).toContain("（2 处）");
  expect(card.textContent).not.toContain("functions/file-1.js:10");
  expect(card.textContent).not.toContain("functions/common.js:11");

  const rowWarnBadges = within(card).getAllByText(pluginsChinese.ScanWarnBadge);
  expect(rowWarnBadges).toHaveLength(2);
  for (const badge of rowWarnBadges) {
    expect(badge.className).toContain("bg-warning-soft");
    expect(badge.className).toContain("text-warning");
  }

  const toggleBtn = within(card).getByRole("button", {
    name: formatMessage(pluginsChinese.ScanViewCodeLocations, { count: 10 }),
  });
  expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");

  fireEvent.click(toggleBtn);
  expect(toggleBtn.getAttribute("aria-expanded")).toBe("true");

  expect(card.textContent).not.toContain("plugin.json");

  expect(within(card).getByText("functions/file-1.js:10")).toBeTruthy();
  expect(within(card).getByText("functions/file-6.js:60")).toBeTruthy();
  expect(within(card).queryByText("functions/file-7.js:70")).toBeNull();

  fireEvent.click(within(card).getByRole("button", { name: /functions\/common\.js:11/ }));
  expect(onOpenSource).toHaveBeenCalledWith("functions/common.js");

  const showMoreBtn = within(card).getByRole("button", {
    name: formatMessage(pluginsChinese.ScanShowMoreLocations, { count: 2 }),
  });
  fireEvent.click(showMoreBtn);
  expect(within(card).getByText("functions/file-7.js:70")).toBeTruthy();
  expect(within(card).getByText("functions/file-8.js:80")).toBeTruthy();
});

it("handles note-only, empty, missing, and manifest-only states cleanly without yellow warning styling", () => {
  const noteOnly: PluginScanFindingItem[] = [
    {
      severity: "note",
      category: "external_network",
      file: "src/api.js",
      line: 4,
      snippet: 'fetch("https://open.feishu.cn/open-apis")',
      message: "External network host referenced: open.feishu.cn",
      count: 1,
      target: "open.feishu.cn",
      locations: [{ file: "src/api.js", line: 4, snippet: 'fetch("https://open.feishu.cn/open-apis")' }],
    },
  ];
  const { rerender } = render(<PluginScanFindingsList findings={noteOnly} />);
  const card = screen.getByRole("group", { name: pluginsChinese.ScanSectionTitle });
  expect(within(card).getByText(pluginsChinese.ScanNoWarningsNote)).toBeTruthy();
  expect(within(card).queryByText(pluginsChinese.ScanWarnBadge)).toBeNull();
  expect(card.innerHTML).not.toContain("bg-warning-soft");
  fireEvent.click(within(card).getByRole("button", { name: formatMessage(pluginsChinese.ScanViewCodeLocations, { count: 1 }) }));
  expect(within(card).getByText("src/api.js:4")).toBeTruthy();
  expect(within(card).queryByRole("button", { name: /src\/api\.js:4/ })).toBeNull();

  rerender(<PluginScanFindingsList findings={[sampleFindings[0]!]} />);
  expect(within(card).queryByRole("button")).toBeNull();

  rerender(<PluginScanFindingsList findings={[]} />);
  expect(within(card).getByText(pluginsChinese.IntroTechScanClean)).toBeTruthy();
  expect(within(card).queryByRole("button")).toBeNull();

  rerender(<PluginScanFindingsList findings={undefined} />);
  expect(within(card).getByText(pluginsChinese.IntroTechScanUnavailable)).toBeTruthy();
  expect(within(card).queryByText(pluginsChinese.IntroTechScanClean)).toBeNull();
});

it("renders 100% English with zero CJK characters in EN locale and refreshes memoized summaries on live locale switch", () => {
  chooseLocale("zh-Hans");
  render(<PluginScanFindingsList findings={sampleFindings} />);
  const zhCard = screen.getByRole("group", { name: pluginsChinese.ScanSectionTitle });
  expect(within(zhCard).getByText(pluginsChinese.ScanFindingExec)).toBeTruthy();
  fireEvent.click(within(zhCard).getByRole("button", { name: formatMessage(pluginsChinese.ScanViewCodeLocations, { count: 10 }) }));
  expect(within(zhCard).getAllByText(pluginsChinese.ScanFindingCredentials)).toHaveLength(2);

  act(() => {
    chooseLocale("en");
  });
  const enCard = screen.getByRole("group", { name: pluginsEnglish.ScanSectionTitle });
  expect(enCard.textContent).not.toMatch(/[\u4e00-\u9fff]/);
  expect(within(enCard).getByText(pluginsEnglish.ScanFindingExec)).toBeTruthy();
  expect(within(enCard).getAllByText(pluginsEnglish.ScanFindingCredentials)).toHaveLength(2);
  expect(within(enCard).getAllByText(pluginsEnglish.ScanSummaryExternalDomain.trim())).toHaveLength(2);

  act(() => {
    chooseLocale("zh-Hans");
  });
  const zhCardAgain = screen.getByRole("group", { name: pluginsChinese.ScanSectionTitle });
  expect(within(zhCardAgain).getByText(pluginsChinese.ScanFindingExec)).toBeTruthy();
  expect(within(zhCardAgain).getAllByText(pluginsChinese.ScanFindingCredentials)).toHaveLength(2);
});

it("places security scan directly in the right Permissions aside in DetailIntroTab and wires onOpenSource", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/plugins/{name}/docs") return { data: { code: "ok", data: { name: "tg", documents: [] } }, response: new Response(null) };
    return { data: { code: "ok", data: {} }, response: new Response(null) };
  }) as never);

  const onOpenSource = vi.fn();
  const detail: PluginDetail = {
    name: "tg",
    title: "Telegram",
    description: "Telegram plugin",
    version: "0.0.1",
    digest: "sha256:abcdef123456",
    enabled: true,
    builtin: false,
    configurable: false,
    permissions: ["exec"],
    riskLevel: "elevated",
    documents: [],
    tools: [],
    automationGroups: [],
    standaloneRules: [],
    skills: [],
    scanFindings: sampleFindings as PluginDetail["scanFindings"],
  };

  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={qc}>
      <DetailIntroTab detail={detail} onNavigateTab={vi.fn()} onOpenTable={vi.fn()} onOpenSource={onOpenSource} />
    </QueryClientProvider>,
  );

  const aside = container.querySelector("aside");
  expect(aside).toBeTruthy();
  const scanCard = within(aside!).getByRole("group", { name: pluginsChinese.ScanSectionTitle });
  expect(scanCard.closest("details")).toBeNull();
  expect(aside!.querySelector("details")?.hasAttribute("open")).toBe(false);

  fireEvent.click(within(scanCard).getByRole("button", { name: formatMessage(pluginsChinese.ScanViewCodeLocations, { count: 10 }) }));
  fireEvent.click(within(scanCard).getByRole("button", { name: /functions\/common\.js:11/ }));
  expect(onOpenSource).toHaveBeenCalledWith("functions/common.js");
});
