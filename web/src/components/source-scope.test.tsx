import { QueryClient, QueryClientProvider, type QueryKey } from "@tanstack/react-query";
import { createMemoryHistory, Outlet, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, render, renderHook, waitFor } from "@testing-library/react";
import type { ClientOptions } from "openapi-fetch";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api";
import { meKey } from "@/lib/auth";
import { useChannels } from "@/lib/channels";
import { readSessionPage } from "@/lib/chat-history";
import { readAllPages } from "@/lib/query";
import { createAppRouter } from "@/router";
import { SourceScope } from "./source-scope";

const fetch = vi.hoisted(() => vi.fn<(request: Request) => Promise<Response>>());
vi.mock("openapi-fetch", async original => {
  const api = await original<typeof import("openapi-fetch")>();
  return { ...api, default: (options: ClientOptions) => api.default({ ...options, baseUrl: "http://localhost", fetch }) };
});
vi.mock("@/components/layout/app-layout", async () => ({ ...await import("@/components/layout/page"), AppLayout: Outlet }));
vi.mock("@/lib/events", async original => ({ ...await original<typeof import("@/lib/events")>(), useEvents: () => {} }));
beforeEach(() => {
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("matchMedia", (query: string) => ({ media: query, matches: false, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
});
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

const channels = "/api/v1/channels";
const first = `${channels}?limit=500`;
const next = `${channels}?after=next&limit=500`;
const detail = `${channels}/lab`;
const sessions = `${detail}/sessions?limit=100`;
const moreSessions = `${detail}/sessions?after=next&limit=100`;
const session = `${detail}/sessions/first`;
const channel = (alias: string, id = "lab", online = true) => ({ id, type: "example", alias, displayName: "account", online });
const room = (id: string, name: string, channelID = "lab") => ({ id, channelID, name, content: "" });
const page = (items: unknown[], pagination = {}) => ({ items, pagination });
const partial = { has_more_after: true, after_cursor: "next" };
const previous = { has_more_before: true, before_cursor: "prev" };
const principal = { kind: "apikey", apiKeyID: "key_a", admin: true, channelPermissions: [] };

function setup(retry = false) {
  const cache = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retryDelay: 0,
    retry: (count, error) => retry && error instanceof ApiError && error.status === 503 && count < 1 } } });
  cache.setQueryData(meKey, principal);
  const router = createAppRouter(cache);
  const pending: { path: string; resolve: (value: Response) => void; reject: (error: Error) => void }[] = [];
  let onRequest: (() => void) | undefined;
  fetch.mockReset().mockImplementation(request => {
    const { pathname, search } = new URL(request.url);
    if (/\/tools$/.test(pathname)) return Promise.resolve(Response.json({ code: "ok", data: { online: true, items: [{ name: "session.list", readOnly: true }] } }));
    if (/\/(contacts|tasks|messages)$/.test(pathname)) return Promise.resolve(Response.json({ code: "ok", data: page([]) }));
    return new Promise<Response>((resolve, reject) => {
      pending.push({ path: pathname + search, resolve, reject });
      onRequest?.();
    });
  });
  function wrapper({ children }: React.PropsWithChildren) { return <QueryClientProvider client={cache}>{children}</QueryClientProvider>; }
  return {
    cache, fetch,
    open(path: string) {
      router.update({ ...router.options, history: createMemoryHistory({ initialEntries: [path] }) });
      return render(<RouterProvider router={router} />, { wrapper });
    },
    directory: () => renderHook(useChannels, { wrapper }),
    summary: (ids?: string[]) => render(<SourceScope channelID="lab" sessionIDs={ids} />, { wrapper }),
    refetch: (queryKey: QueryKey) => { void cache.refetchQueries({ queryKey, exact: true }); },
    async reply(path: string | RegExp, data: unknown, status = 200) {
      let request;
      while (!(request = pending.find(item => typeof path === "string" ? item.path === path : path.test(item.path)))) {
        await new Promise<void>(resolve => { onRequest = resolve; });
      }
      pending.splice(pending.indexOf(request), 1);
      await act(async () => {
        if (data instanceof Error) request.reject(data);
        else request.resolve(Response.json(status === 200 ? { code: "ok", data } : { code: status, message: `Read ${status}` }, { status }));
      });
      return request.path;
    },
  };
}

it.each([200, 404])("keeps the newer Channel detail %i when the directory finishes with a different ID", async status => {
  const read = setup();
  const scope = read.summary(["first"]);
  read.open("/channels/lab");
  read.directory();
  await read.reply(first, page([channel("Directory name")], partial));
  await read.reply(detail, channel("Latest detail"), status);
  const latest = status === 200 ? "Latest detail · account · 1 个会话" : "不可用的账号 · 不可用的会话";
  expect(scope.container.textContent).toBe(latest);
  await read.reply(next, page([channel("Final channel", "last")], previous));
  expect(scope.container.textContent).toBe(latest);
});

it.each([503, 200])("uses a Channel directory hit after a 404 even when the final page returns %i", async status => {
  const read = setup(true);
  const scope = read.summary(["first"]);
  read.open("/channels/lab");
  await read.reply(detail, null, 404);
  expect(scope.container.textContent).toBe("不可用的账号 · 不可用的会话");
  const directory = read.directory();
  await read.reply(first, page([channel("Directory name")], partial));
  const beforeCompletion = scope.container.textContent;
  await read.reply(next, page([channel("Final channel", "last")], previous), status);
  if (status === 503) {
    await read.reply(first, page([channel("Directory name")], partial));
    await read.reply(next, null, 503);
  }
  await waitFor(() => expect(directory.result.current.status).toBe(status === 503 ? "error" : "success"));
  expect(scope.container.textContent).toBe("Directory name · account · 1 个会话");
  expect(beforeCompletion).toBe("Directory name · account · 1 个会话");
});

it.each([
  { detailFirst: false, detailStatus: 200, lastPage: 200 },
  { detailFirst: false, detailStatus: 404, lastPage: 200 },
  { detailFirst: true, detailStatus: 404, lastPage: 503 },
  { detailFirst: true, detailStatus: 404, lastPage: 200 },
])("uses each received session page, not the directory's final result ($detailFirst, $detailStatus, $lastPage)", async ({ detailFirst, detailStatus, lastPage }) => {
  const read = setup(true);
  const scope = read.summary(["first", "second"]);
  const listKey = ["sessions", "lab"];
  read.cache.setQueryDefaults(listKey, {
    persister: async (_readPage, context) => ({
      pages: [page(await readAllPages(async after => await readSessionPage({ ...context, pageParam: after })))],
      pageParams: [undefined],
    }),
  });
  read.open("/chat/lab/first");
  await read.reply(detail, channel("Lab"));
  await read.reply(first, page([channel("Lab")]));
  if (detailFirst) await read.reply(session, null, detailStatus);
  await read.reply(sessions, page([room("first", "Directory session")], partial));
  const beforeCompletion = scope.container.textContent;
  if (!detailFirst) await read.reply(session, room("first", "Latest detail"), detailStatus);
  const directoryPage = /^\/api\/v1\/channels\/lab\/sessions\?/;
  const continuations = [await read.reply(directoryPage, page([room("second", "Second session")], previous), lastPage)];
  if (lastPage === 503) {
    await read.reply(sessions, page([room("first", "Directory session")], partial));
    continuations.push(await read.reply(directoryPage, null, 503));
  }
  await waitFor(() => expect(read.cache.getQueryState(listKey)?.status).toBe(lastPage === 503 ? "error" : "success"));
  const known = detailFirst ? "Directory session" : "Latest detail";
  expect(scope.container.textContent).toBe(detailStatus === 404 && !detailFirst ? "Lab · account · Second session · 不可用的会话"
    : `Lab · account · ${known} · ${lastPage === 503 ? "1 个会话" : "Second session"}`);
  expect(beforeCompletion).toBe("Lab · account · Directory session · 1 个会话");
  expect(continuations).toEqual(lastPage === 503 ? [moreSessions, moreSessions] : [moreSessions]);
});

it.each([200, 403, 404])("keeps the last confirmed session through partial pages, 503s and directory misses after a single %i", async status => {
  const read = setup();
  const scope = read.summary(["first", "second"]);
  const listKey = ["sessions", "lab"];
  const sessionKey = ["session", "lab", "first"];
  read.open("/chat/lab/first");
  expect(scope.container.textContent).toBe("1 个账号 · 2 个会话");
  await read.reply(detail, channel("Lab"));
  await read.reply(first, page([channel("Lab")]));
  expect(scope.container.textContent).toBe("Lab · account · 2 个会话");
  await read.reply(session, null, 503);
  await read.reply(sessions, null, 503);
  expect(scope.container.textContent).toBe("Lab · account · 2 个会话");
  read.refetch(sessionKey);
  await read.reply(session, room("first", "Quarterly review"), status);
  const known = status === 200 ? "Quarterly review" : "不可用的会话";
  expect(scope.container.textContent).toBe(`Lab · account · ${known} · 1 个会话`);
  scope.unmount();
  read.refetch(sessionKey);
  await read.reply(session, null, 503);
  read.refetch(listKey);
  await read.reply(sessions, page([room("other", "Unrelated")], partial));
  const reopened = read.summary(["first", "second"]);
  expect(reopened.container.textContent).toBe(`Lab · account · ${known} · 1 个会话`);
  for (const pagination of [partial, previous]) {
    read.refetch(listKey);
    await read.reply(sessions, page([room("second", "Annual review")], pagination));
    expect(reopened.container.textContent).toBe(status === 200 ? "Lab · account · Quarterly review · Annual review" : "Lab · account · Annual review · 不可用的会话");
  }
  read.refetch(listKey);
  await read.reply(sessions, page([room("first", "Renamed")], partial));
  for (const [items, status] of [[[room("other", "Other")], 200], [[], 200], [[], 403], [[], 503]] as const) {
    read.refetch(listKey);
    await read.reply(sessions, page([...items]), status);
    expect(reopened.container.textContent).toBe("Lab · account · Renamed · Annual review");
  }
  act(() => read.cache.setQueryData(sessionKey, room("first", "Cached copy")));
  expect(reopened.container.textContent).toBe("Lab · account · Renamed · Annual review");
  read.refetch(sessionKey);
  await read.reply(session, room("first", "Latest detail"));
  expect(reopened.container.textContent).toBe("Lab · account · Latest detail · Annual review");
});

it.each([403, 404])("keeps the confirmed %i through a 503 before any summary opens, without resurrecting the old single name", async unavailable => {
  const read = setup();
  read.open("/chat/lab/first");
  await read.reply(detail, channel("Lab"));
  await read.reply(first, page([channel("Lab")]));
  await read.reply(sessions, page([]));
  await read.reply(session, room("first", "Quarterly review"));
  for (const status of [unavailable, 503]) {
    read.refetch(["session", "lab", "first"]);
    await read.reply(session, null, status);
  }
  expect(read.summary(["first", "second"]).container.textContent).toBe("Lab · account · 不可用的会话 · 1 个会话");
});

it("uses only existing single-page reads, and keeps namesakes bound to their Channel and session ID", async () => {
  const read = setup();
  const scope = read.summary(["first", "second", "third"]);
  expect(scope.container.textContent).toBe("1 个账号 · 3 个会话");
  expect(read.fetch).not.toHaveBeenCalled();
  expect(read.cache.getQueryCache().getAll().map(query => query.queryKey)).toEqual([meKey]);
  read.open("/chat");
  await read.reply(first, null, 503);
  expect(scope.container.textContent).toBe("1 个账号 · 3 个会话");
  read.refetch(["channels"]);
  await read.reply(first, page([channel("Lab"), channel("Other", "other")]));
  await read.reply(`${channels}/other/sessions?limit=100`, page([room("third", "Unrelated", "other")]));
  await read.reply(sessions, page([room("first", "Review"), room("second", "Review")]));
  expect(scope.container.textContent).toBe("Lab · account · Review · Review · 1 个会话");
  read.refetch(["channels"]);
  await read.reply(first, page([channel("Lab", "lab", false)]));
  expect(scope.container.textContent).toBe("不可用的账号 · 不可用的会话 (3)");
});

it("keeps a Channel through network failures and misses, but ignores old in-flight responses after a principal change", async () => {
  const read = setup();
  const scope = read.summary();
  read.open("/channels/lab");
  await read.reply(detail, channel("Original"));
  expect(scope.container.textContent).toBe("Original · account · 全部会话");
  read.refetch(["channel", "lab"]);
  await read.reply(detail, null, 403);
  read.refetch(["channel", "lab"]);
  await read.reply(detail, new TypeError("Failed to fetch"));
  expect(scope.container.textContent).toBe("不可用的账号 · 全部会话");
  read.directory();
  await read.reply(first, page([channel("Renamed")]));
  read.refetch(["channels"]);
  await read.reply(first, page([channel("Other", "other")]));
  expect(scope.container.textContent).toBe("Renamed · account · 全部会话");
  read.refetch(["channel", "lab"]);
  read.refetch(["channels"]);
  await read.reply(first, page([channel("Before switch")], partial));
  act(() => read.cache.setQueryData(meKey, { ...principal, apiKeyID: "key_b" }));
  expect(scope.container.textContent).toBe("1 个账号 · 全部会话");
  await read.reply(detail, channel("Late detail"));
  await read.reply(next, page([channel("Late page")], previous));
  expect(scope.container.textContent).toBe("1 个账号 · 全部会话");
  read.refetch(["channel", "lab"]);
  await read.reply(detail, channel("New principal"));
  expect(scope.container.textContent).toBe("New principal · account · 全部会话");
  act(() => read.cache.setQueryData(meKey, null));
  expect(scope.container.textContent).toBe("1 个账号 · 全部会话");
});
