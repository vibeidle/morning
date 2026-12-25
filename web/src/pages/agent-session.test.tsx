// @vitest-environment jsdom
import { agentSessionText } from "@/locales/agent-session";
import { shellText } from "@/locales/workspace";
import { shared } from "@/locales/shared";
import { chooseLocale } from "@/locales/locale-state";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { formatRelative } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import AgentSessionPage, { AgentSessionsPage } from "./agent-session";
import RunsPage from "./runs";

beforeEach(() => chooseLocale("zh-Hans"));

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({ matches: true, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
const page = (items: unknown[], pagination = {}) => ok({ items, pagination });
type Options = { params?: { path?: Record<string, string>; query?: Record<string, unknown> } };
let query: QueryClient;

function setup(initial: string) {
  query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const runs = createRoute({ getParentRoute: () => app, path: "/runs", component: RunsPage });
  const list = createRoute({ getParentRoute: () => app, path: "/agent-sessions", component: AgentSessionsPage });
  const detail = createRoute({ getParentRoute: () => app, path: "/agent-sessions/$agentSessionID", component: AgentSessionPage });
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([runs, list, detail])]), history: createMemoryHistory({ initialEntries: [initial] }) });
  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  return router;
}

afterEach(() => {
  cleanup();
  query?.clear();
  vi.restoreAllMocks();
});

it("uses the previous-page cursor for entries, retains both pages, and navigates from a Run", async () => {
  const cursors: unknown[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: Options) => {
    if (path !== "/api/v1/agentsessions") return page([]);
    const cursor = opts.params?.query?.before;
    cursors.push(cursor);
    const first = cursor === "END";
    return page([{ id: first ? "as_newer" : "as_older", lastSeq: first ? 2 : 1, createdAt: first ? "2026-10-15T02:00:00Z" : "2026-10-14T02:00:00Z" }], {
      has_more_before: first, has_more_after: false, ...(first ? { before_cursor: "older-page" } : {}),
    });
  }) as never);
  const router = setup("/runs");
  fireEvent.keyDown(await screen.findByRole("button", { name: shellText("ShellPageActions") }), { key: "ArrowDown" });
  fireEvent.click(await screen.findByRole("menuitem", { name: agentSessionText.agentRecords }));
  const newerTitle = shared.recordAt(formatRelative("2026-10-15T02:00:00Z"));
  expect((await screen.findByRole("link", { name: newerTitle })).getAttribute("href")).toBe("/agent-sessions/as_newer");
  expect(router.state.location.pathname).toBe("/agent-sessions");
  fireEvent.click(screen.getByRole("button", { name: shared.loadMore }));
  expect((await screen.findByRole("link", { name: shared.recordAt(formatRelative("2026-10-14T02:00:00Z")) })).getAttribute("href")).toBe("/agent-sessions/as_older");
  expect(screen.getByRole("link", { name: newerTitle }).getAttribute("href")).toBe("/agent-sessions/as_newer");
  expect(screen.getAllByRole("listitem")).toHaveLength(2);
  expect(cursors).toEqual(["END", "older-page"]);
  expect(screen.queryByRole("button", { name: shared.loadMore })).toBeNull();
});

it("loads model details on demand with retries and only for the current entry", async () => {
  const reads: string[] = [];
  const modelID = "provider-a/logical-fast";
  let fail = true;
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: Options) => {
    if (path === "/api/v1/agentsessions/{agentSessionID}") return ok({ id: "as_own" });
    if (path === "/api/v1/agentsessions/{agentSessionID}/entries") return page([
      { id: "ae_foreign", seq: 1, role: "assistant", modelID: "foreign" },
      { id: "ae_own", seq: 2, role: "assistant", modelID },
    ]);
    if (path === "/api/v1/agententries/{entryID}") {
      reads.push(opts.params!.path!.entryID);
      if (fail) return { response: new Response(null, { status: 503 }), error: { code: "common.unavailable", message: "详情暂时不可用" } };
      return ok({ id: "ae_own", seq: 2, role: "assistant", modelID, usage: { input: 10, output: 5 }, content: [{ role: "assistant", parts: [{ type: "text", text: "自己的回复" }] }], request: { messages: [{ role: "user", parts: [{ type: "text", text: "自己的问题" }] }] } });
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  setup("/agent-sessions/as_own");
  const model = await screen.findByRole("button", { name: /^#\s*2\b/ });
  expect(model.textContent).toBe(`#2${agentSessionText.model}`);
  expect(screen.getByRole("button", { name: /^#\s*1\b/ }).textContent).toBe(`#1${agentSessionText.model}`);
  await waitFor(() => expect(query.isFetching()).toBe(0));
  expect(reads).toEqual([]);
  fireEvent.click(model);
  await screen.findByText("详情暂时不可用");
  expect(screen.queryByText("自己的回复")).toBeNull();
  fail = false;
  fireEvent.click(screen.getByRole("button", { name: shared.retry }));
  await screen.findByText("自己的回复");
  expect(screen.getByText(formatMessage(agentSessionText.tokenUsage, { input: 10, output: 5, cached: "", reasoning: "" }))).toBeTruthy();
  const request = screen.getByText(agentSessionText.actualModelRequest.trimEnd(), { exact: false }).closest("details")!;
  fireEvent.click(within(request).getByText(agentSessionText.actualModelRequest.trimEnd(), { exact: false }));
  expect(within(request).getByText("自己的问题")).toBeTruthy();
  expect(reads).toEqual(["ae_own", "ae_own"]);
});

it("shows custom input as raw text and distinguishes host validation feedback", async () => {
  const input = '*** Begin Patch\n*** Request ID: fixture\n+中文"\\\n*** End Patch';
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/agentsessions/{agentSessionID}") return ok({ id: "as_raw" });
    if (path === "/api/v1/agentsessions/{agentSessionID}/entries") return page([{ id: "ae_raw", seq: 1, role: "assistant", modelID: "raw" }]);
    return ok({ id: "ae_raw", role: "assistant", content: [
      { role: "assistant", parts: [{ type: "tool_call", toolCall: { id: "host_call", name: "fs_apply_patch", kind: "custom", input, transport: "assistant_text" } }] },
      { role: "host", parts: [{ type: "text", text: "No write was attempted." }] },
    ] });
  }) as never);
  setup("/agent-sessions/as_raw");
  fireEvent.click(await screen.findByRole("button", { name: /^#\s*1\b/ }));
  const raw = await screen.findByText((_, element) => element?.tagName === "PRE" && element.textContent === input);
  expect(raw.textContent).toBe(input);
  expect(screen.getByText(agentSessionText.hostValidationFeedback)).toBeTruthy();
});

it.each([
  { kind: "compaction", role: "", label: "上下文压缩" },
  { kind: "notice", role: "", label: "通知" },
  { kind: "message", role: "tool", label: "工具调用" },
  { kind: "custom-kind", role: "custom-role", label: "条目" },
])("labels a $kind entry without exposing its raw kind or role", async ({ kind, role, label }) => {
  const entry = { id: "ae_one", seq: 1, kind, role };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/agentsessions/{agentSessionID}") return ok({ id: "as_one" });
    return path === "/api/v1/agentsessions/{agentSessionID}/entries" ? page([entry]) : ok(entry);
  }) as never);
  setup("/agent-sessions/as_one");
  const row = await screen.findByRole("button", { name: /^#1/ });
  expect(row.textContent).toBe(`#1${label}`);
  fireEvent.click(row);
  const info = (await screen.findByText(shared.entryKind)).closest("details")!;
  fireEvent.click(within(info).getByText(shared.techInfo));
  expect(within(info).getByRole("button", { name: shared.copyValue(shared.entryKind) })).toBeTruthy();
  expect(within(info).getByText(kind)).toBeTruthy();
  if (role) expect(within(info).getByText(role)).toBeTruthy();
});
