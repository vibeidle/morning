// @vitest-environment jsdom
import { assistantText } from "@/locales/assistant";
import { shared } from "@/locales/shared";
import { formatMessage } from "@/locales/format-message";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterContextProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { meKey } from "@/lib/auth";
import { events, type CloudEvent } from "@/lib/events";
import type { Row } from "@/lib/turn";
import { chooseLocale } from "@/locales/locale-state";
import { SubsessionNav, TurnView, UserBubble } from "./assistant-turn";
import { CallHistory } from "./chat-workspace-result";
import { originalCall } from "@/lib/chat-workspace-history";
import { tableText, wt } from "@/locales/workspace";
import { AgentTranscript } from "./agent-transcript";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";

beforeEach(() => chooseLocale("zh-Hans"));

afterEach(() => {
  cleanup();
  chooseLocale("zh-Hans");
  vi.restoreAllMocks();
});

it("opens a direct child thread with subsessionID", async () => {
  const get = vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [{ id: "r1", channelID: "ch_1", sessionID: "s1", type: "text", content: "线程回复", isSelf: false }],
        pagination: {},
      },
    },
    response: new Response(null),
  } as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <SubsessionNav channelID="ch_1" sessionID="s1" subsessions={[{ id: "t1", name: "探索", replyCount: 2 }]} />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: /探索/ }));
  await waitFor(() => expect(screen.getByText("线程回复")).toBeTruthy());
  const [path, options] = (get.mock.calls as unknown as [string, { params: { query: { subsessionID: string; limit: number } } }][])[0];
  expect(path).toBe("/api/v1/channels/{channelID}/sessions/{sessionID}/messages");
  expect(options.params.query).toEqual({ subsessionID: "t1", limit: 500 });
  expect(screen.getByText(`2 ${assistantText.replies}`)).toBeTruthy();
});

it("navigates from a child thread into a grandchild thread", async () => {
  const get = vi.spyOn(client, "GET").mockImplementation((async (_path: string, options: { params: { query: { subsessionID?: string } } }) => {
    const subsessionID = options.params.query.subsessionID;
    if (subsessionID === "c1") {
      return {
        data: {
          code: "ok",
          data: {
            items: [{ id: "m1", channelID: "ch_1", sessionID: "s1", subsessionID: "c1", type: "text", content: "子线程回复", isSelf: false, subsessions: [{ id: "g1", name: "深入", replyCount: 1 }] }],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    return {
      data: {
        code: "ok",
        data: {
          items: [{ id: "m2", channelID: "ch_1", sessionID: "s1", subsessionID: "g1", type: "text", content: "孙线程回复", isSelf: false }],
          pagination: {},
        },
      },
      response: new Response(null),
    };
  }) as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <SubsessionNav channelID="ch_1" sessionID="s1" subsessions={[{ id: "c1", name: "探索", replyCount: 2 }]} />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: /探索/ }));
  await waitFor(() => expect(screen.getByText("子线程回复")).toBeTruthy());
  fireEvent.click(screen.getByRole("button", { name: /深入/ }));
  await waitFor(() => expect(screen.getByText("孙线程回复")).toBeTruthy());
  const calls = get.mock.calls as unknown as [string, { params: { path: { channelID: string; sessionID: string }; query: { subsessionID: string; limit: number } } }][];
  expect(calls.map(([, options]) => options.params.path)).toEqual([
    { channelID: "ch_1", sessionID: "s1" },
    { channelID: "ch_1", sessionID: "s1" },
  ]);
  expect(calls.map(([, options]) => options.params.query)).toEqual([
    { subsessionID: "c1", limit: 500 },
    { subsessionID: "g1", limit: 500 },
  ]);
  expect(screen.getByText("子线程回复")).toBeTruthy();
});

it("renders nothing without child threads", () => {
  const { container } = render(<SubsessionNav channelID="ch_1" sessionID="s1" subsessions={[]} />);
  expect(container.textContent).toBe("");
});

const turnRow = {
  type: "turn" as const,
  id: "m1",
  message: { id: "m1", channelID: "ch_1", sessionID: "s1", type: "text", status: "succeeded", content: "最终回答", isSelf: false },
  turn: { durationMs: 1200, changedFileCount: 0 },
  steers: [],
};

function renderTurn() {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={query}>
      <TurnView row={turnRow} channelID="ch_1" last />
    </QueryClientProvider>,
  );
}

it("shows the denying package and reason in the failed tool row", async () => {
  const reason = "Tool failed: denied by local.glossary: archive is locked";
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: [{ id: "guarded", position: 0, type: "tool", status: "failed", data: { name: "doc.write", kind: "edit", error: reason } }], pagination: {} } },
    response: new Response(null),
  } as never);
  renderTurn();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  const toolButton = await screen.findByRole("button", { name: `doc.write，${assistantText.failed}` });
  expect(screen.getByText("denied by local.glossary: archive is locked")).toBeTruthy();
  fireEvent.click(toolButton);
  expect(screen.getByText(reason)).toBeTruthy();
});

it("loads short submessage pages until has_more_after is false", async () => {
  const get = vi
    .spyOn(client, "GET")
    .mockResolvedValueOnce({
      data: { code: "ok", data: { items: [{ id: "b1", position: 0, type: "text", content: "第一段" }], pagination: { has_more_before: false, has_more_after: true, after_cursor: "next" } } },
      response: new Response(null),
    } as never)
    .mockResolvedValueOnce({
      data: { code: "ok", data: { items: [{ id: "b2", position: 1, type: "text", content: "第二段" }], pagination: { has_more_before: true, has_more_after: false } } },
      response: new Response(null),
    } as never);
  renderTurn();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await waitFor(() => expect(screen.getByText("第一段")).toBeTruthy());
  expect(screen.getByText(assistantText.moreStepsNotLoaded)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: assistantText.loadMore }));
  await waitFor(() => expect(screen.getByText("第二段")).toBeTruthy());
  expect(screen.queryByRole("button", { name: assistantText.loadMore })).toBeNull();
  const first = get.mock.calls[0] as unknown as [string, { params: { query: { after?: string; limit: number } } }];
  expect(first[1].params.query).toEqual({ after: undefined, limit: 100 });
  const second = get.mock.calls[1] as unknown as [string, { params: { query: { after?: string; limit: number } } }];
  expect(second[1].params.query).toEqual({ after: "next", limit: 100 });
});

it("rejects an empty continuation instead of claiming there are no steps", async () => {
  const get = vi.spyOn(client, "GET").mockResolvedValueOnce({
    data: { code: "ok", data: { items: [], pagination: { has_more_before: false, has_more_after: true, after_cursor: "next" } } },
    response: new Response(null),
  } as never);
  renderTurn();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await screen.findByText(shared.loadErrorTitle(shared.resources.agentEntry));
  expect(screen.queryByText(assistantText.noRecordedSteps)).toBeNull();
  expect(get).toHaveBeenCalledTimes(1);
});

it("shows a failure instead of an empty steps message", async () => {
  vi.spyOn(client, "GET").mockRejectedValue(new Error("boom"));
  renderTurn();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await screen.findByText(shared.loadErrorTitle(shared.resources.agentEntry));
  expect(screen.queryByText(assistantText.noRecordedSteps)).toBeNull();
});

it("stops a looping submessage cursor and keeps loaded blocks", async () => {
  const get = vi
    .spyOn(client, "GET")
    .mockResolvedValueOnce({
      data: { code: "ok", data: { items: [{ id: "b1", position: 0, type: "text", content: "第一段" }], pagination: { has_more_before: false, has_more_after: true, after_cursor: "next" } } },
      response: new Response(null),
    } as never)
    .mockResolvedValueOnce({
      data: { code: "ok", data: { items: [{ id: "b2", position: 1, type: "text", content: "第二段" }], pagination: { has_more_before: true, has_more_after: true, after_cursor: "next" } } },
      response: new Response(null),
    } as never);
  renderTurn();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await waitFor(() => expect(screen.getByText("第一段")).toBeTruthy());
  fireEvent.click(screen.getByRole("button", { name: assistantText.loadMore }));
  await screen.findByText(shared.loadErrorTitle(shared.resources.agentEntry));
  expect(screen.getByText("第一段")).toBeTruthy();
  expect(screen.queryByText("第二段")).toBeNull();
  expect(screen.queryByRole("button", { name: assistantText.loadMore })).toBeNull();
  expect(get).toHaveBeenCalledTimes(2);
});

const RUN_PATH = "/api/v1/runs/{runID}";
const RUN_ID = "run_abcdef123456";

it.each([
  ["direct tool", "unknown", "en", "Refresh"], ["Run result", "unknown", "zh-Hans", "刷新"],
  ["direct tool", "committed", "en", "Refresh"], ["Run result", "committed", "zh-Hans", "刷新"],
  ["direct tool", "checked", "en", "Refresh"], ["Run result", "checked", "zh-Hans", "刷新"],
] as const)("keeps an in-flight table edit when the Chat reply finishes (%s, %s, %s)", async (kind, result, locale, refresh) => {
  chooseLocale(locale);
  let finished = false;
  let deliverBlocks!: () => void, loseReply!: () => void;
  const finalBlocks = new Promise<void>(resolve => { deliverBlocks = resolve; });
  const lostReply = new Promise<void>(resolve => { loseReply = resolve; });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
  const original = { requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: "orders", rowID: "order" }] };
  const run = { id: RUN_ID, status: "succeeded", targets: [{ ref: { nodeID: "orders", admissionPath: tableFixture.path }, rowID: "order" }] };
  const call = kind === "direct tool" ? { name: "table.upsert", output: JSON.stringify(original) } : { name: "run.list", output: JSON.stringify(run) };
  const block = { id: "write-block", position: 0, type: "tool", status: "succeeded", data: call };
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      if (finished) await finalBlocks;
      return ok({ items: [block, ...(finished ? [{ id: "final", position: 1, type: "notice", content: "Final blocks delivered" }] : [])], pagination: {} });
    }
    if (path === "/api/v1/workspace/files") return ok(gridNode);
    if (path === "/api/v1/workspace/tables/{id}") return ok(tableFixture);
    if (path === RUN_PATH) return ok(run);
    if (path === "/api/v1/workspace/writes/{requestID}") return ok(committed());
    throw Error(path);
  });
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows/query" && path !== "/api/v1/workspace/tables/{id}/rows/window") throw Error(path);
    const { fields, rows } = (options as { body: { fields: string[]; rows?: string[] } }).body;
    if (!rows) rowReads++;
    const row = { rowID: "order", etag: "observed", values: { name: "Before edit" } };
    const read = { tableID: "orders", definitionETag: tableFixture.definitionETag, fields: fieldHeaders(tableFixture, fields) };
    return ok(rows ? { ...read, kind: "exact", items: [{ row }] } : {
      ...read, kind: "rows", viewID: "default", viewETag: tableFixture.defaultView.viewETag, queryRev: tableFixture.defaultView.queryRev, items: [row], pagination: { has_more_after: false, has_more_before: false },
    });
  });
  const writes: string[] = [];
  const expects: unknown[] = [];
  const committed = () => ({ requestID: writes[0], status: "committed", items: [{ action: "update", status: "applied", rowID: "order", etag: "saved", values: { name: "Stored value" } }] });
  let rowReads = 0;
  vi.spyOn(client, "PATCH").mockImplementation((async (path: string, options: { headers?: Record<string, string>; body?: unknown }) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows") throw Error(path);
    const { headers } = options as { headers: Record<string, string> };
    writes.push(headers["Idempotency-Key"]);
    expects.push((options.body as { updates: { expect?: unknown }[] }).updates[0].expect);
    if (writes.length > 1) return ok({ ...committed(), requestID: writes.at(-1), items: [{ rowID: "order", values: { name: "Next value" } }] });
    await lostReply;
    if (result === "committed") return ok(committed());
    throw Error("lost reply");
  }) as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const parsedCall = originalCall({ ...call }, "succeeded")!;
  const callHistory = (withFinal = false) => (
    <QueryClientProvider client={query}>
      {withFinal && <p>Final blocks delivered</p>}
      <CallHistory sessionID="chat" call={parsedCall} />
    </QueryClientProvider>
  );
  const { rerender } = render(callHistory(false));
  if (kind === "Run result") {
    const current = (await screen.findAllByText(shared.currentTable, { selector: "summary" }))[0].closest("details")!;
    current.open = true;
    fireEvent(current, new Event("toggle"));
  }
  await screen.findByText("Before edit");
  fireEvent.doubleClick(screen.getByRole("gridcell", { name: "Name · order" }));
  const input = screen.getByRole("textbox", { name: "Name" });
  fireEvent.change(input, { target: { value: "Unresolved draft" } });
  fireEvent.keyDown(input, { key: "Enter" });
  expect(writes).toEqual([expect.stringMatching(/^[0-9a-f-]{36}$/)]);
  expect(screen.getByRole("gridcell", { name: "Name · order" }).textContent).toContain("Unresolved draft");
  fireEvent.click(screen.getByRole("button", { name: refresh }));
  await waitFor(() => expect(rowReads).toBe(2));
  expect(screen.getByRole("gridcell", { name: "Name · order" }).textContent).toContain("Unresolved draft");
  expect(writes).toHaveLength(1);
  finished = true;
  rerender(callHistory(false));
  expect.soft(screen.queryByRole("gridcell", { name: "Name · order" })?.textContent ?? "").toContain("Unresolved draft");
  await act(async () => { deliverBlocks(); });
  rerender(callHistory(true));
  await screen.findByText("Final blocks delivered");
  expect.soft((await screen.findByRole("gridcell", { name: "Name · order" })).textContent).toContain("Unresolved draft");
  await act(async () => { loseReply(); });
  if (result !== "committed") expect(screen.queryByText(writes[0], { exact: true })).not.toBeNull();
  if (result === "checked") fireEvent.click(within(screen.getByRole("dialog", { name: tableText("WriteStatus") })).getByRole("button", { name: tableText("CheckReceipt") }));
  expect(writes).toHaveLength(1);
  if (result === "unknown") return;
  const cell = screen.getByRole("gridcell", { name: "Name · order" });
  await waitFor(() => expect(cell.textContent).toContain("Stored value"));
  fireEvent.doubleClick(cell);
  const next = screen.getByRole("textbox", { name: "Name" });
  fireEvent.change(next, { target: { value: "Next value" } });
  fireEvent.keyDown(next, { key: "Enter" });
  await waitFor(() => expect(expects).toEqual([{ name: "Before edit" }, { name: "Stored value" }]));
  await waitFor(() => expect(cell.textContent).toContain("Next value"));
});

it("switches the Chat preview's saved view without writing the view", async () => {
  const user = userEvent.setup();
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
  const table = structuredClone(tableFixture);
  const nameOnly = { ...table.defaultView, view: { ...table.defaultView.view, id: "name-only", name: "Name only", hidden: ["amount"] }, viewETag: "v2", queryRev: "q2", isDefault: false };
  table.views.push({ id: "name-only", name: "Name only", status: "ready", isDefault: false, viewETag: "v2", queryRev: "q2" });
  const get = vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") return ok({
      items: [{ id: "block", position: 0, type: "tool", status: "succeeded", data: { name: "table.upsert", output: JSON.stringify({ requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: table.id, rowID: "order" }] }) } }], pagination: {},
    });
    if (path === "/api/v1/workspace/files") return ok(gridNode);
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") {
      const { vid } = (options as { params: { path: { vid: string } } }).params.path;
      return ok(vid === "name-only" ? nameOnly : table.defaultView);
    }
    throw Error(path);
  });
  const rowQueries: string[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows/query" && path !== "/api/v1/workspace/tables/{id}/rows/window") throw Error(path);
    const body = (options as { body: { view: string; fields: string[]; rows?: string[] } }).body;
    rowQueries.push(body.view);
    const values = { name: "Before edit", amount: 42 };
    const row = { rowID: "order", etag: "observed", values: Object.fromEntries(Object.entries(values).filter(([key]) => body.fields.includes(key))) };
    return ok({ tableID: table.id, definitionETag: table.definitionETag, viewID: body.view, viewETag: body.view === "name-only" ? "v2" : "dv1", queryRev: body.view === "name-only" ? "q2" : "dq1", fields: fieldHeaders(table, body.fields), kind: body.rows ? "exact" : "rows", items: body.rows ? [{ row }] : [row], pagination: { has_more_after: false, has_more_before: false } });
  });
  const ids: string[] = [];
  const patch = vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
    expect(path).toBe("/api/v1/workspace/tables/{id}/rows");
    ids.push((options as { headers: Record<string, string> }).headers["Idempotency-Key"]);
    throw new TypeError("response lost");
  });
  const projectedCard = {
    blockID: "block",
    status: "succeeded",
    name: "table.upsert",
    output: JSON.stringify({ requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: table.id, rowID: "order" }] }),
  };
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <CallHistory sessionID="chat" call={originalCall(projectedCard, "succeeded")!} />
  </QueryClientProvider>);
  const grid = await screen.findByRole("grid", { name: "Orders" });
  expect(within(grid).getByRole("columnheader", { name: /Amount/ })).toBeTruthy();
  const preview = screen.getByRole("region", { name: "Orders" });
  await user.click(within(preview).getByRole("button", { name: tableText("ViewSettings") }));
  expect(screen.getByRole("menuitem", { name: tableText("CopyViewLink") })).toBeTruthy();
  expect(screen.queryByRole("menuitem", { name: tableText("TableSettings") })).toBeNull();
  await user.keyboard("{Escape}");
  expect(within(grid).queryByRole("button", { name: /Field settings|字段设置/ })).toBeNull();
  expect(within(grid).queryByRole("separator", { name: tableText("ResizeColumn") })).toBeNull();
  expect(within(preview).queryByRole("button", { name: tableText("Sort") })).toBeNull();
  expect(within(preview).queryByRole("button", { name: tableText("Filter") })).toBeNull();
  const nameOnlyTab = screen.getByRole("tab", { name: "Name only" });
  fireEvent.doubleClick(await screen.findByRole("gridcell", { name: "Name · order" }));
  const editor = screen.getByRole("textbox", { name: "Name" });
  fireEvent.change(editor, { target: { value: "One pending change" } });
  fireEvent.keyDown(editor, { key: "Enter" });
  await screen.findByText(ids[0], { exact: true });
  fireEvent.click(nameOnlyTab);
  await waitFor(() => expect(screen.getByRole("tab", { name: "Name only" }).getAttribute("aria-selected")).toBe("true"));
  expect(within(screen.getByRole("grid", { name: "Orders" })).queryByRole("columnheader", { name: /Amount/ })).toBeNull();
  await waitFor(() => expect(rowQueries.at(-1)).toBe("name-only"));
  expect((await screen.findByRole("gridcell", { name: "Name · order" })).textContent).toContain("One pending change");
  expect(screen.getByText(ids[0], { exact: true })).toBeTruthy();
  expect(patch).toHaveBeenCalledTimes(1);
  expect(get).toHaveBeenCalledWith("/api/v1/workspace/tables/{id}/views/{vid}", expect.objectContaining({ params: { path: { id: table.id, vid: "name-only" } } }));
  expect(rowQueries).toContain("default");
  expect(rowQueries).toContain("name-only");
});

it.each(["write first", "view first"])("keeps the first read of a new Chat table view when the edit succeeds (%s)", async order => {
  const table = structuredClone(tableFixture);
  const nameOnly = { ...table.defaultView, view: { ...table.defaultView.view, id: "name-only", name: "Name only", hidden: ["amount"] }, viewETag: "v2", queryRev: "q2", isDefault: false };
  table.views.push({ id: "name-only", name: "Name only", status: "ready", isDefault: false, viewETag: "v2", queryRev: "q2" });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
  const receipt = { requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: table.id, rowID: "order" }] };
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") return ok({
      items: [{ id: "block", position: 0, type: "tool", status: "succeeded", data: { name: "table.upsert", output: JSON.stringify(receipt) } }], pagination: {},
    });
    if (path === "/api/v1/workspace/files") return ok(gridNode);
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(nameOnly);
    throw Error(path);
  });
  let startView!: () => void, deliverView!: () => void, deliverWrite!: () => void;
  const viewStarted = new Promise<void>(resolve => { startView = resolve; });
  const viewReply = new Promise<void>(resolve => { deliverView = resolve; });
  const writeReply = new Promise<void>(resolve => { deliverWrite = resolve; });
  let nameReads = 0;
  let stored = "Before edit";
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows/query" && path !== "/api/v1/workspace/tables/{id}/rows/window") throw Error(path);
    const { view, fields } = (options as { body: { view: string; fields: string[] } }).body;
    if (view === "name-only" && ++nameReads === 1) {
      startView();
      await viewReply;
    }
    return ok({ tableID: table.id, definitionETag: table.definitionETag, viewID: view, viewETag: view === "name-only" ? "v2" : "dv1", queryRev: view === "name-only" ? "q2" : "dq1", fields: fieldHeaders(table, fields), kind: "rows",
      items: [{ rowID: "order", etag: stored === "Before edit" ? "observed" : "saved", values: { name: stored, ...(fields.includes("amount") ? { amount: 42 } : {}) } }],
      pagination: { has_more_after: false, has_more_before: false } });
  });
  const patch = vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
    expect(path).toBe("/api/v1/workspace/tables/{id}/rows");
    await writeReply;
    stored = "Stored value";
    const { headers } = options as { headers: Record<string, string> };
    return ok({ requestID: headers["Idempotency-Key"], status: "committed", items: [{ status: "applied", action: "update", rowID: "order", etag: "saved", values: { name: stored } }] });
  });
  const projectedCard = {
    blockID: "block",
    status: "succeeded",
    name: "table.upsert",
    output: JSON.stringify({ requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: table.id, rowID: "order" }] }),
  };
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <CallHistory sessionID="chat" call={originalCall(projectedCard, "succeeded")!} />
  </QueryClientProvider>);
  const cell = () => screen.queryByRole("gridcell", { name: "Name · order" });
  fireEvent.doubleClick(await screen.findByRole("gridcell", { name: "Name · order" }));
  const editor = screen.getByRole("textbox", { name: "Name" });
  fireEvent.change(editor, { target: { value: "Draft value" } });
  fireEvent.keyDown(editor, { key: "Enter" });
  expect(patch).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("tab", { name: "Name only" }));
  await viewStarted;
  if (order === "write first") {
    await act(async () => { deliverWrite(); });
    await act(async () => { deliverView(); });
  } else {
    await act(async () => { deliverView(); });
    await waitFor(() => expect(cell()?.textContent ?? "NO ROW").toContain("Draft value"));
    await act(async () => { deliverWrite(); });
  }
  await waitFor(() => expect(cell()?.textContent ?? "NO ROW").toContain("Stored value"));
  expect(screen.getByRole("tab", { name: "Name only" }).getAttribute("aria-selected")).toBe("true");
  expect(patch).toHaveBeenCalledTimes(1);
});

/**
 * renderRunRefs renders one finished turn whose payload references RUN_ID. The run query answers
 * with initialStatus, and no status (undefined) answers 404. The shared event stream is stubbed so
 * the test can publish run.finished without opening a socket.
 */
function renderRunRefs(initialStatus?: string, notification = false) {
  let status = initialStatus;
  const get = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path !== RUN_PATH) return { data: { code: "ok", data: {} }, response: new Response(null) };
    if (!status) return { error: { code: "common.not_found", message: "运行不存在" }, response: new Response(null, { status: 404 }) };
    return { data: { code: "ok", data: { id: RUN_ID, status, ...(notification && { originKind: "chat", result: 42 }) } }, response: new Response(null) };
  }) as never);
  const listeners: ((event: CloudEvent) => void)[] = [];
  vi.spyOn(events, "subscribe").mockImplementation((listener) => {
    listeners.push(listener);
    return () => {};
  });
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(meKey, { kind: "apikey", apiKeyID: "key_admin", admin: true });
  const root = createRootRoute();
  const runs = createRoute({ getParentRoute: () => root, path: "/runs/$runID" });
  const tasks = createRoute({ getParentRoute: () => root, path: "/automations/$automationID" });
  const router = createRouter({ routeTree: root.addChildren([runs, tasks]), history: createMemoryHistory() });
  const wake = { ...turnRow.message, channelID: "", senderID: "system", status: "", payload: { runIDs: [RUN_ID] }, content: "Run completed", time: "2026-11-24T16:29:00+08:00" };
  render(
    <QueryClientProvider client={query}>
      <RouterContextProvider router={router}>
        {notification ? <AgentTranscript rows={[{ type: "message", id: wake.id, message: wake }]} /> : <TurnView row={{ ...turnRow, message: { ...turnRow.message, payload: { runIDs: [RUN_ID] } } }} channelID="ch_1" last />}
      </RouterContextProvider>
    </QueryClientProvider>,
  );
  return {
    get,
    finish: (next: string) => {
      status = next;
      listeners.forEach((listener) => listener({ id: "e1", source: `/runs/${RUN_ID}`, type: "run.finished", data: { runID: RUN_ID, status: next } }));
    },
  };
}

/** runBadge reads the current run badge text; the label itself carries the status. */
const runID = formatMessage(assistantText.linkedRun, { id: "123456" });
const runBadge = () => screen.getByRole("link", { name: new RegExp(runID) });

it("opens the persisted Run from a management terminal notification as a clean ProductCard without leaking execution details", async () => {
  const { get } = renderRunRefs("failed", true);
  const event = await screen.findByText(`${shared.wakeEvent} · 16:29`);
  expect(screen.getByText("Run completed").closest("details")?.open).toBe(false);
  fireEvent.click(event);
  expect(await screen.findByText("Run completed")).toBeTruthy();
  const result = await screen.findByRole("region", { name: shared.runResult });
  expect(result.textContent).toContain(shared.assistantRun);
  expect(result.textContent).not.toContain("42");
  expect(result.textContent).not.toContain(shared.executionDetails);
  expect(result.textContent).not.toContain(shared.additions);
  expect(result.textContent).not.toContain(wt("SavedCall"));
  const openLink = within(result).getByRole("link", { name: assistantText.openTarget });
  expect(openLink.getAttribute("href")).toBe(`/runs/${RUN_ID}`);
  expect(get).toHaveBeenCalledExactlyOnceWith(RUN_PATH, expect.objectContaining({ params: { path: { runID: RUN_ID } } }));
});

it("shows one completion when a wake-up follows both run.start and run.list observations", async () => {
  const runID = "run_same_completion";
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") return {
      data: { code: "ok", data: { items: [
        { id: "start", position: 0, type: "tool", status: "succeeded", data: { name: "run.start", output: JSON.stringify({ runID, summary: {} }) } },
        { id: "observe", position: 1, type: "tool", status: "succeeded", data: { name: "run.list", output: JSON.stringify({ id: runID, status: "succeeded" }) } },
        { id: "notice", position: 2, type: "notice", content: "Both observations loaded" },
      ], pagination: {} } },
      response: new Response(null),
    };
    if (path === RUN_PATH) return { data: { code: "ok", data: { id: runID, status: "succeeded" } }, response: new Response(null) };
    throw Error(path);
  }) as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const notification = { ...turnRow.message, id: "wake", channelID: "", senderID: "system", status: "", payload: { runIDs: [runID] }, time: "2026-11-24T16:29:00+08:00" };
  const turn = {
    ...turnRow,
    id: "management-turn",
    message: {
      ...turnRow.message,
      id: "management-turn",
      sessionID: "session_fixture",
      channelID: "",
      content: "",
      status: "succeeded",
      payload: {
        projectionVersion: 2,
        notices: ["Both observations loaded"],
        callCards: [
          { blockID: "start", status: "succeeded", name: "run.start", output: JSON.stringify({ runID, summary: {} }) },
          { blockID: "observe", status: "succeeded", name: "run.list", output: JSON.stringify({ id: runID, status: "succeeded" }) },
        ],
      },
    },
  };
  render(
    <QueryClientProvider client={query}>
      <AgentTranscript rows={[turn, { type: "message", id: notification.id, message: notification }]} />
    </QueryClientProvider>,
  );
  await screen.findByText("Both observations loaded");
  expect(screen.getAllByRole("region", { name: shared.runResult })).toHaveLength(1);
  expect(await screen.findByText(`${shared.wakeEvent} · 16:29`)).toBeTruthy();
});

it("shows a running run ref with its live status", async () => {
  renderRunRefs("running");
  await screen.findByRole("link", { name: new RegExp(runID) });
  await waitFor(() => expect(runBadge().textContent).toBe(`${runID} · ${shared.statusRunning}`));
  expect(runBadge().getAttribute("href")).toContain(`/runs/${RUN_ID}`);
});

it("shows the terminal status of a run ref", async () => {
  renderRunRefs("failed");
  await screen.findByRole("link", { name: new RegExp(runID) });
  await waitFor(() => expect(runBadge().textContent).toBe(`${runID} · ${shared.statusFailed}`));
});

it("keeps the run link without a status when the run cannot be read", async () => {
  renderRunRefs();
  await screen.findByRole("link", { name: new RegExp(runID) });
  await waitFor(() => expect(runBadge().textContent).toBe(runID));
  expect(runBadge().getAttribute("href")).toContain(`/runs/${RUN_ID}`);
});

it("refreshes the run badge from run.finished", async () => {
  const view = renderRunRefs("running");
  await screen.findByRole("link", { name: new RegExp(runID) });
  await waitFor(() => expect(runBadge().textContent).toBe(`${runID} · ${shared.statusRunning}`));
  view.finish("succeeded");
  await waitFor(() => expect(runBadge().textContent).toBe(`${runID} · ${shared.statusSucceeded}`));
  expect(view.get).toHaveBeenCalledTimes(2);
});

it("fires zero /submessages requests for 12 collapsed projectionVersion 2 tool turns until one is expanded", async () => {
  const submessageGets: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, options: { params?: { path?: { messageID?: string } } }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      submessageGets.push(options.params?.path?.messageID ?? "");
      return {
        data: { code: "ok", data: { items: [{ id: "step-1", position: 0, type: "tool", status: "succeeded", data: { name: "current_time", kind: "other", output: "2026-12-01" } }], pagination: {} } },
        response: new Response(null),
      };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const turns = Array.from({ length: 12 }, (_, index) => ({
    type: "turn" as const,
    id: `turn-${index}`,
    message: {
      id: `turn-${index}`,
      sessionID: "chat-long",
      type: "text",
      status: "succeeded",
      content: `Reply ${index}`,
      isSelf: false,
      payload: {
        projectionVersion: 2,
        notices: index === 0 ? ["Resumed after restart"] : [],
        callCards: [],
        turn: { durationMs: 800, changedFileCount: 0, stats: { steps: 2, texts: 1, reasoning: 0, tools: 1, failedTools: 0, kinds: { read: 1 } } },
      },
    },
    turn: {
      durationMs: 800,
      changedFileCount: 0,
      stats: { steps: 2, texts: 1, reasoning: 0, tools: 1, failedTools: 0, kinds: { read: 1 } },
    },
    steers: [],
  }));

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <AgentTranscript rows={turns} />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Resumed after restart")).toBeTruthy();
  expect(screen.getByText("Reply 11")).toBeTruthy();
  expect(submessageGets).toEqual([]);

  const expandButtons = screen.getAllByRole("button", { name: new RegExp(assistantText.expand) });
  fireEvent.click(expandButtons[3]);
  await waitFor(() => expect(submessageGets).toEqual(["turn-3"]));
});

it("fires zero /submessages requests for multiple collapsed unversioned legacy tool turns until one is expanded", async () => {
  const submessageGets: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, options: { params?: { path?: { messageID?: string } } }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      const id = options.params?.path?.messageID ?? "";
      submessageGets.push(id);
      return {
        data: {
          code: "ok",
          data: {
            items: [
              { id: `${id}-n`, position: 0, type: "notice", content: "Legacy resumed notice" },
              {
                id: `${id}-t`,
                position: 1,
                type: "tool",
                status: "succeeded",
                data: {
                  name: "doc.read",
                  kind: "read",
                  output: JSON.stringify({ kind: "document", id: "node_legacy", path: "/Legacy.md" }),
                },
              },
            ],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/workspace/files") {
      return { data: { code: "ok", data: { id: "node_legacy", kind: "document", path: "/Legacy.md" } }, response: new Response(null) };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const legacyTurnSummary = {
    durationMs: 900,
    changedFileCount: 0,
    stats: { steps: 3, texts: 1, reasoning: 0, tools: 2, failedTools: 0, kinds: { read: 2 } },
  };
  const legacyTurns = Array.from({ length: 4 }, (_, index) => ({
    type: "turn" as const,
    id: `legacy-${index}`,
    message: {
      id: `legacy-${index}`,
      sessionID: "chat-legacy",
      type: "text",
      status: "succeeded",
      content: `Legacy reply ${index}`,
      isSelf: false,
      payload: { turn: legacyTurnSummary },
    },
    turn: legacyTurnSummary,
    steers: [],
  }));

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <AgentTranscript rows={legacyTurns} />
    </QueryClientProvider>,
  );

  expect(screen.getByText("Legacy reply 0")).toBeTruthy();
  expect(screen.getByText("Legacy reply 3")).toBeTruthy();
  expect(submessageGets).toEqual([]);

  const expandButtons = screen.getAllByRole("button", { name: new RegExp(assistantText.expand) });
  fireEvent.click(expandButtons[1]);
  await waitFor(() => expect(submessageGets).toEqual(["legacy-1"]));
  expect(await screen.findByText("Legacy resumed notice")).toBeTruthy();
  expect(await screen.findByRole("button", { name: `doc.read，${assistantText.done}` })).toBeTruthy();
  expect(document.querySelector("[data-product-card]")).toBeNull();
});

it("resolves Library paths in assistant turn markdown answers into in-app /workspace links", async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const turn = {
    type: "turn" as const,
    id: "t-path-link",
    message: {
      id: "t-path-link",
      sessionID: "chat-1",
      type: "text",
      status: "succeeded",
      content: "查看完整报告：[月度报告](</collections/Discord/Group A/reports/2026-12-10_Summary>)",
      isSelf: false,
      payload: {
        turn: {
          durationMs: 300,
          changedFileCount: 0,
          stats: { steps: 1, texts: 1, reasoning: 0, tools: 0, failedTools: 0, kinds: {} },
        },
      },
    },
    turn: {
      durationMs: 300,
      changedFileCount: 0,
      stats: { steps: 1, texts: 1, reasoning: 0, tools: 0, failedTools: 0, kinds: {} },
    },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={turn} />
    </QueryClientProvider>,
  );

  const link = await screen.findByRole("link", { name: "月度报告" });
  expect(link.getAttribute("href")).toBe(
    `/workspace?${new URLSearchParams({ path: "/collections/Discord/Group A/reports/2026-12-10_Summary" }).toString()}`,
  );
  expect(link.getAttribute("target")).toBeNull();
});

it("renders user message @ mentions via EntityMentionChip with 16px avatar and resolves user URIs through MorningRefsBoundary", async () => {
  const aliceURI = "morning://channels/work/contacts/alice";
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        identities: {
          [aliceURI]: {
            kind: "contact",
            name: "Alice Chen",
            channelID: "work",
            sourceID: "alice",
            avatarURL: "media://file_0000000000e008000000000009",
          },
        },
      },
    },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={query}>
      <AgentTranscript
        rows={[
          {
            type: "user",
            id: "u1",
            message: {
              id: "u1",
              sessionID: "chat-1",
              type: "text",
              content: `请 @[Alice Chen](${aliceURI}) 查一下 @[Q4 Plan v2](workspace://Projects/Q4%20Plan%20%28v2%29.md)`,
              isSelf: true,
            },
          },
        ]}
      />
    </QueryClientProvider>,
  );

  await waitFor(() => expect(postSpy).toHaveBeenCalledTimes(1));
  expect(postSpy).toHaveBeenCalledWith("/api/v1/refs", expect.objectContaining({ body: { uris: [aliceURI] } }));

  const identityChip = container.querySelector<HTMLElement>('[data-mention-kind="identity"]');
  expect(identityChip).toBeTruthy();
  expect(identityChip?.textContent).toContain("Alice Chen");
  await waitFor(() => {
    const img = identityChip?.querySelector("img");
    expect(img).toBeTruthy();
    expect(img?.getAttribute("src")).toBe("/files/file_0000000000e008000000000009");
  });

  const fileChip = container.querySelector<HTMLElement>('[data-mention-kind="file"]');
  expect(fileChip).toBeTruthy();
  expect(fileChip?.textContent).toContain("Q4 Plan v2");
  expect(container.textContent).not.toContain("morning://");
  expect(container.textContent).not.toContain("workspace://");
});

it("keeps text before a valid mention intact in UserBubble when preceded by an unclosed @[ opener (M2)", () => {
  const aliceURI = "morning://channels/work/contacts/alice";
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={query}>
      <UserBubble
        message={{
          content: `prefix @[unfinished then @[Alice](${aliceURI})`,
        }}
      />
    </QueryClientProvider>,
  );

  const chips = container.querySelectorAll<HTMLElement>('[data-mention-kind="identity"]');
  expect(chips).toHaveLength(1);
  expect(chips[0].textContent).toContain("Alice");
  expect(chips[0].textContent).not.toContain("unfinished");
  expect(container.textContent).toContain("prefix @[unfinished then ");
  expect(container.textContent).not.toContain("morning://");
});

it("renders @[Bot](morning://bots/bot_x) as /bots/bot_x link in UserBubble alongside contact and library chips, and in Markdown Answer", async () => {
  const aliceURI = "morning://channels/work/contacts/alice";
  const botURI = "morning://bots/bot_x";
  const docURI = "workspace://Docs/Spec";
  vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { identities: {}, files: {}, tables: {} } },
    response: new Response(null),
  } as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rootRoute = createRootRoute();
  const homeRoute = createRoute({ getParentRoute: () => rootRoute, path: "/", component: () => null });
  const botRoute = createRoute({ getParentRoute: () => rootRoute, path: "/bots/$botID", component: () => null });
  const wsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/workspace", component: () => null });
  const entRoute = createRoute({ getParentRoute: () => rootRoute, path: "/entities/$kind/$id", component: () => null });
  const router = createRouter({
    routeTree: rootRoute.addChildren([homeRoute, botRoute, wsRoute, entRoute]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });

  const { container } = render(
    <QueryClientProvider client={query}>
      <RouterContextProvider router={router}>
        <UserBubble
          message={{
            content: `让 @[客服华东](${botURI}) 和 @[Alice](${aliceURI}) 查 @[规范](${docURI})`,
          }}
        />
        <TurnView
          row={{
            type: "turn",
            id: "turn_bot_link",
            message: {
              id: "m_r",
              channelID: "",
              sessionID: "s1",
              type: "text",
              content: `已咨询 [客服华东](${botURI})，结果如下。`,
              isSelf: false,
              status: "succeeded",
            },
            turn: { durationMs: 1000, changedFileCount: 0 },
            steers: [],
          }}
        />
      </RouterContextProvider>
    </QueryClientProvider>,
  );

  const userBotLink = container.querySelector<HTMLAnchorElement>('[data-mention-bot="bot_x"]');
  expect(userBotLink).not.toBeNull();
  expect(userBotLink?.getAttribute("href")).toBe("/bots/bot_x");
  expect(userBotLink?.textContent).toContain("客服华东");

  const identityChip = container.querySelector<HTMLElement>('[data-mention-kind="identity"]');
  const identityLink = identityChip?.querySelector<HTMLAnchorElement>("a");
  expect(identityLink?.getAttribute("href")).toContain("/entities?uri=");
  const fileChip = container.querySelector<HTMLElement>('[data-mention-kind="file"]');
  const fileLink = fileChip?.querySelector<HTMLAnchorElement>("a");
  expect(fileLink?.getAttribute("href")).toContain("/workspace?path=");
  expect(container.querySelectorAll('[data-mention-kind="file"]')).toHaveLength(1);

  const answerBotLink = await waitFor(() => {
    const links = Array.from(container.querySelectorAll<HTMLAnchorElement>(".prose a"));
    const match = links.find((a) => a.getAttribute("href") === "/bots/bot_x");
    expect(match).toBeTruthy();
    return match!;
  });
  expect(answerBotLink.textContent).toContain("客服华东");
});

it("renders Live Turn with elapsed clock, pulsing active tool, expandable live reasoning, and tail polling without SSE", async () => {
  const get = vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          { id: "r_live", position: 0, type: "reasoning", status: "running", content: "先排查群聊日志" },
          { id: "t_live", position: 1, type: "tool", status: "running", data: { name: "messages.search", title: "检索研发群聊" } },
        ],
        pagination: {},
      },
    },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const runningRow = {
    type: "turn" as const,
    id: "m_live",
    message: { id: "m_live", sessionID: "s_live", type: "text", status: "running", content: "", isSelf: false, time: new Date(Date.now() - 5000).toISOString() },
    turn: { durationMs: 0, changedFileCount: 0 },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={runningRow} last />
    </QueryClientProvider>,
  );

  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages",
      expect.objectContaining({ params: { path: { sessionID: "s_live", messageID: "m_live" }, query: { before: "END", limit: 100 } } }),
    ),
  );
  expect(await screen.findByText(/检索研发群聊/)).toBeTruthy();
  expect(screen.queryByText(assistantText.thinkingNotReadable)).toBeNull();
  const thinkingBtn = screen.getByRole("button", { name: assistantText.thinking });
  expect(thinkingBtn.textContent).toBe(assistantText.thinking);
  expect(await screen.findByText("先排查群聊日志")).toBeTruthy();
  fireEvent.click(thinkingBtn);
  expect(screen.queryByText("先排查群聊日志")).toBeNull();
});

it("renders Settled Turn with ordered toolSummary, gray Check, self-healed suffix, flat 1px timeline, and onToggleExpand", async () => {
  const onToggleExpand = vi.fn();
  const get = vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          { id: "s1", position: 0, type: "tool", status: "failed", data: { name: "table.upsert", title: "写入客户表", error: "column mismatch" } },
          { id: "s2", position: 1, type: "tool", status: "succeeded", data: { name: "table.upsert", title: "写入客户表" } },
        ],
        pagination: {},
      },
    },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const settledRow = {
    type: "turn" as const,
    id: "m_healed",
    message: {
      id: "m_healed",
      sessionID: "s_healed",
      type: "text",
      status: "succeeded",
      content: "已完成客户表更新。",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        toolSummary: {
          items: [
            { kind: "search", name: "messages.search", count: 2, failed: 0 },
            { kind: "edit", name: "table.upsert", count: 3, failed: 1 },
          ],
          totalTools: 5,
          failedTools: 1,
        },
        turn: { durationMs: 32000, changedFileCount: 0 },
      },
    },
    turn: { durationMs: 32000, changedFileCount: 0 },
    steers: [],
  };

  const { container } = render(
    <QueryClientProvider client={query}>
      <TurnView row={settledRow} last onToggleExpand={onToggleExpand} />
    </QueryClientProvider>,
  );

  const toggle = screen.getByRole("button", { name: new RegExp(assistantText.expand) });
  expect(toggle.textContent).toContain("已处理 32 秒");
  expect(toggle.textContent).toContain("检索群聊 2 次、更新表格 3 次");
  expect(toggle.textContent).toContain("1 项自愈");
  expect(toggle.querySelector("svg")?.getAttribute("class")).toContain("text-faint");
  expect(toggle.querySelector("svg")?.getAttribute("class")).not.toContain("text-success");
  expect(get).not.toHaveBeenCalled();

  fireEvent.click(toggle);
  expect(onToggleExpand).toHaveBeenCalledTimes(1);
  await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
  expect(await screen.findByText("尝试写入客户表")).toBeTruthy();
  expect(container.querySelector("ul")?.parentElement?.className).toContain("border-l");
});

it("renders canceled turn with neutral gray stopped state instead of destructive red box", () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const canceledRow = {
    type: "turn" as const,
    id: "m_canceled",
    message: { id: "m_canceled", sessionID: "s1", type: "text", status: "canceled", content: "", isSelf: false },
    turn: { durationMs: 4000, changedFileCount: 0 },
    steers: [],
  };

  const { container } = render(
    <QueryClientProvider client={query}>
      <TurnView row={canceledRow} last />
    </QueryClientProvider>,
  );

  expect(screen.getByText(/已停止/)).toBeTruthy();
  expect(container.querySelector(".border-destructive\\/40")).toBeNull();
});

it("strips model-facing instructions in collapsed self-healed timeline while keeping full error on step expand", async () => {
  const fullError = "Tool failed: HTTP tool returned HTTP 503. Check the arguments and available resources before making a corrected call.";
  vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          {
            id: "b_fail",
            type: "tool",
            status: "failed",
            data: { name: "verify_slowreadfail", title: "verify_slowreadfail", error: fullError, durationMs: 1400 },
          },
        ],
        pagination: {},
      },
    },
    response: new Response(null, { status: 200 }),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const row = {
    type: "turn" as const,
    id: "m_heal_concise",
    message: {
      id: "m_heal_concise",
      sessionID: "s1",
      type: "text",
      status: "succeeded",
      content: "Recovered.",
      submessageCount: 1,
      isSelf: false,
      payload: {
        projectionVersion: 2,
        toolSummary: { items: [{ kind: "web", name: "verify_slowreadfail", count: 1, failed: 1 }], totalTools: 1, failedTools: 1 },
      },
    },
    turn: { durationMs: 2000, changedFileCount: 0, stats: { steps: 1, texts: 0, reasoning: 0, tools: 1, failedTools: 1, kinds: { web: 1 } } },
    steers: [],
  };

  const { container } = render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  expect(await screen.findByText("尝试 verify_slowreadfail")).toBeTruthy();
  expect(screen.getByText("HTTP tool returned HTTP 503")).toBeTruthy();
  expect(container.textContent).not.toContain("corrected call");
  expect(container.textContent).not.toContain("Tool failed:");

  fireEvent.click(screen.getByRole("button", { name: /verify_slowreadfail/ }));
  expect(await screen.findByText(fullError)).toBeTruthy();
});

it("does not fall back to generic other-tool stats when projection toolSummary is explicitly empty (ask_user only)", () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const row = {
    type: "turn" as const,
    id: "m_ask_only",
    message: {
      id: "m_ask_only",
      sessionID: "s1",
      type: "text",
      status: "succeeded",
      content: "Got your answers.",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        toolSummary: { items: [], totalTools: 0, failedTools: 0 },
      },
    },
    turn: { durationMs: 500, changedFileCount: 0, stats: { steps: 1, texts: 0, reasoning: 0, tools: 1, failedTools: 0, kinds: { other: 1 } } },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  const toggle = screen.getByRole("button", { name: new RegExp(assistantText.expand) });
  expect(toggle.textContent).toContain("已处理");
  expect(toggle.textContent).not.toContain("其他工具");
});

it("renders natural phrases for channel.sessions, bot.save, and analyze.summarize in settled headline", () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const row = {
    type: "turn" as const,
    id: "m_natural",
    message: {
      id: "m_natural",
      sessionID: "s1",
      type: "text",
      status: "succeeded",
      content: "Created bot and started analysis.",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        toolSummary: {
          items: [
            { kind: "read", name: "channel.sessions", count: 2, failed: 0 },
            { kind: "edit", name: "bot.save", count: 1, failed: 0 },
            { kind: "edit", name: "analyze.summarize", count: 1, failed: 0 },
          ],
          totalTools: 4,
          failedTools: 0,
        },
      },
    },
    turn: { durationMs: 4000, changedFileCount: 0 },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  const toggle = screen.getByRole("button", { name: new RegExp(assistantText.expand) });
  expect(toggle.textContent).toContain("检索群聊 2 次");
  expect(toggle.textContent).toContain("配置 Bot 1 次");
  expect(toggle.textContent).toContain("发起分析 1 次");
});

it("does not poll /submessages every 2s when streamActive is true and running turn is expanded", async () => {
  vi.useFakeTimers();
  try {
    const get = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { items: [], pagination: {} } },
      response: new Response(null, { status: 200 }),
    } as never);
    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const row = {
      type: "turn" as const,
      id: "m_stream_open",
      message: { id: "m_stream_open", sessionID: "s1", type: "text", status: "running", content: "", isSelf: false },
      turn: { durationMs: 0, changedFileCount: 0 },
      steers: [],
    };
    const live = {
      messageID: "m_stream_open",
      text: "",
      reasoning: "",
      blocks: [
        {
          id: "b_live_1",
          type: "tool",
          text: "",
          status: "succeeded",
          tool: { id: "b_live_1", name: "bot.save", title: "bot.save", kind: "edit" as const, status: "succeeded" },
          data: { name: "bot.save", title: "bot.save", kind: "edit", durationMs: 1200 },
        },
      ],
    };

    render(
      <QueryClientProvider client={query}>
        <TurnView row={row} live={live} streamActive last />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.working) }));
    await vi.advanceTimersByTimeAsync(100);
    expect(get).toHaveBeenCalledTimes(1);
    expect(screen.getByText("bot.save")).toBeTruthy();
    expect(screen.getByText("1 秒")).toBeTruthy();

    await vi.advanceTimersByTimeAsync(6500);
    expect(get).toHaveBeenCalledTimes(1);
  } finally {
    vi.useRealTimers();
  }
});

it("fires zero /submessages requests while streamActive is true even before the first live block arrives", () => {
  const get = vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: [], pagination: {} } },
    response: new Response(null),
  } as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const runningRow = {
    type: "turn" as const,
    id: "m_stream",
    message: { id: "m_stream", sessionID: "s_stream", type: "text", status: "running", content: "", isSelf: false, time: new Date().toISOString() },
    turn: { durationMs: 0, changedFileCount: 0 },
    steers: [],
  };
  render(
    <QueryClientProvider client={query}>
      <TurnView row={runningRow} streamActive last />
    </QueryClientProvider>,
  );
  expect(get).not.toHaveBeenCalled();
});

it("deduplicates running text when expanded, merges tail updates across pages, and auto-collapses when settled", async () => {
  const subCalls: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "GET").mockImplementation((async (_path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    const q = opts?.params?.query ?? {};
    subCalls.push(q);
    if (q.before === "END") {
      return {
        data: {
          code: "ok",
          data: {
            items: [{ id: "txt_1", position: 1, type: "text", status: "running", content: "partial tail" }],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    return {
      data: {
        code: "ok",
        data: {
          items: [
            { id: "tool_0", position: 0, type: "tool", status: "succeeded", data: { name: "doc.read", title: "读取规范" } },
            { id: "txt_1", position: 1, type: "text", status: "running", content: "partial tail" },
          ],
          pagination: { has_more_after: false },
        },
      },
      response: new Response(null),
    };
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const runningRow = {
    type: "turn" as const,
    id: "m_expand_run",
    message: { id: "m_expand_run", sessionID: "s_exp", type: "text", status: "running", content: "", isSelf: false, time: new Date().toISOString() },
    turn: { durationMs: 0, changedFileCount: 0 },
    steers: [],
  };
  const settledRow = {
    ...runningRow,
    message: { ...runningRow.message, status: "succeeded", content: "final settled answer" },
    turn: { durationMs: 4000, changedFileCount: 0 },
  };

  const { rerender } = render(
    <QueryClientProvider client={query}>
      <TurnView row={runningRow} last />
    </QueryClientProvider>,
  );

  await screen.findByText("partial tail");
  const runToggle = screen.getByRole("button", { name: new RegExp(assistantText.working) });
  fireEvent.click(runToggle);
  await screen.findByText("读取规范");
  expect(screen.getAllByText("partial tail")).toHaveLength(1);
  expect(runToggle.getAttribute("aria-expanded")).toBe("true");

  rerender(
    <QueryClientProvider client={query}>
      <TurnView row={settledRow} last />
    </QueryClientProvider>,
  );

  const settledToggle = await screen.findByRole("button", { name: new RegExp(assistantText.expand) });
  expect(settledToggle.getAttribute("aria-expanded")).toBe("false");
  expect(await screen.findByText("final settled answer")).toBeTruthy();

  fireEvent.click(settledToggle);
  expect(settledToggle.getAttribute("aria-expanded")).toBe("true");
  expect(subCalls.some((q) => q.before === undefined)).toBe(true);
});

it("shows token total on external /chat channel turns while keeping management assistant turns clean", () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rowWithUsage = {
    type: "turn" as const,
    id: "m_tok",
    message: { id: "m_tok", channelID: "ch_ext", sessionID: "s1", type: "text", status: "succeeded", content: "External reply", isSelf: false },
    turn: {
      durationMs: 3000,
      changedFileCount: 0,
      usage: { input: 1000, output: 500, cacheRead: 0, cacheWrite: 0, reasoning: 0, total: 1500 },
    },
    steers: [],
  };

  const { unmount } = render(
    <QueryClientProvider client={query}>
      <TurnView row={rowWithUsage} channelID="ch_ext" last />
    </QueryClientProvider>,
  );
  expect(screen.getByText(/1\.5k tokens/)).toBeTruthy();
  unmount();

  render(
    <QueryClientProvider client={query}>
      <TurnView row={{ ...rowWithUsage, message: { ...rowWithUsage.message, channelID: undefined } }} last />
    </QueryClientProvider>,
  );
  expect(screen.queryByText(/1\.5k tokens/)).toBeNull();
});

it("keeps streaming same-ID deltas and new-ID text blocks visible while expanded across multi-page active streams (M3)", async () => {
  const get = vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          { id: "p1", position: 0, type: "text", status: "succeeded", content: "phase1" },
          {
            id: "t1",
            position: 1,
            type: "tool",
            status: "failed",
            data: { name: "doc.read", title: "读取文件", kind: "read", error: "not found", arguments: { path: "/missing.md" } },
          },
        ],
        pagination: { has_more_after: true, after_cursor: "next_page" },
      },
    },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const runningRow = {
    type: "turn" as const,
    id: "m_multi_sse",
    message: { id: "m_multi_sse", sessionID: "s_multi", type: "text", status: "running", content: "", isSelf: false, time: new Date().toISOString() },
    turn: { durationMs: 0, changedFileCount: 0 },
    steers: [],
  };
  const live1 = {
    messageID: "m_multi_sse",
    text: "phase1",
    reasoning: "",
    blocks: [
      { id: "p1", type: "text", text: "phase1", status: "succeeded" },
      { id: "t1", type: "tool", text: "", status: "failed", tool: { id: "t1", name: "doc.read", title: "读取文件", kind: "read" as const, status: "failed" } },
    ],
  };
  const live2 = {
    messageID: "m_multi_sse",
    text: "phase1\n\nphase2-streaming",
    reasoning: "",
    blocks: [
      { id: "p1", type: "text", text: "phase1", status: "succeeded" },
      { id: "t1", type: "tool", text: "", status: "failed", tool: { id: "t1", name: "doc.read", title: "读取文件", kind: "read" as const, status: "failed" } },
      { id: "p2", type: "text", text: "phase2-streaming", status: "running" },
    ],
  };

  const { rerender } = render(
    <QueryClientProvider client={query}>
      <TurnView row={runningRow} live={live1} streamActive last />
    </QueryClientProvider>,
  );

  const toggle = screen.getByRole("button", { name: new RegExp(assistantText.working) });
  fireEvent.click(toggle);
  await screen.findByText(/not found/);
  expect(screen.getAllByText("phase1")).toHaveLength(1);

  rerender(
    <QueryClientProvider client={query}>
      <TurnView row={runningRow} live={live2} streamActive last />
    </QueryClientProvider>,
  );

  expect(screen.getAllByText("phase1")).toHaveLength(1);
  expect(screen.getAllByText("phase2-streaming")).toHaveLength(1);
  expect(screen.getByText("not found")).toBeTruthy();
  const toolBtn = screen.getByRole("button", { name: /读取文件/ });
  expect((toolBtn as HTMLButtonElement).disabled).toBe(false);
  fireEvent.click(toolBtn);
  expect(await screen.findByText(/\/missing\.md/)).toBeTruthy();

  const callsBeforeCollapse = get.mock.calls.length;
  fireEvent.click(toggle);
  expect(screen.getByText(/phase1/)).toBeTruthy();
  expect(screen.getByText(/phase2-streaming/)).toBeTruthy();
  expect(get.mock.calls.length).toBe(callsBeforeCollapse);
});

it("renders Stopping anchor when stopping, live thinking viewport with caret and auto-scroll, and real step durations in timeline", async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const runningRow: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_live_proto",
    message: { id: "m_live_proto", sessionID: "s1", type: "text", content: "", isSelf: false, status: "running" },
    turn: { durationMs: 2500, changedFileCount: 0 },
    steers: [],
  };

  const view = render(
    <QueryClientProvider client={query}>
      <TurnView
        row={runningRow}
        live={{ messageID: "m_live_proto", text: "", reasoning: "Line 1\nLine 2\nLine 3\nLine 4\nLine 5", blocks: [] }}
        streamActive
        stopping
        last
      />
    </QueryClientProvider>,
  );

  expect(screen.getByRole("status").textContent).toBe(assistantText.stopping);
  const thinkViewport = view.container.querySelector<HTMLElement>("[data-live-thinking]")!;
  expect(thinkViewport).toBeTruthy();
  expect(view.container.querySelector("[data-live-thinking-caret]")).toBeTruthy();
  view.unmount();

  vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          {
            id: "r1",
            position: 0,
            type: "reasoning",
            status: "succeeded",
            content: "Inspecting data",
            data: { durationMs: 1400 },
          },
          {
            id: "t1",
            position: 1,
            type: "tool",
            status: "succeeded",
            content: "",
            data: { name: "doc.read", title: "读取报告", startedAt: "2026-12-21T09:00:00Z", finishedAt: "2026-12-21T09:00:02.1Z" },
          },
          {
            id: "t2",
            position: 2,
            type: "tool",
            status: "succeeded",
            content: "",
            data: { name: "doc.list", title: "列出目录" },
          },
        ],
        pagination: {},
      },
    },
    response: new Response(null),
  } as never);

  const settledRow: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_settled_dur",
    message: { id: "m_settled_dur", sessionID: "s1", type: "text", content: "Done.", isSelf: false, status: "succeeded" },
    turn: { durationMs: 3500, changedFileCount: 0 },
    steers: [],
  };
  const v2 = render(
    <QueryClientProvider client={query}>
      <TurnView row={settledRow} last />
    </QueryClientProvider>,
  );
  fireEvent.click(v2.container.querySelector("button[aria-expanded]")!);
  await screen.findByText("读取报告");
  const durations = Array.from(v2.container.querySelectorAll<HTMLElement>("[data-step-duration]")).map((el) => el.textContent);
  expect(durations).toHaveLength(2);
  expect(durations[0]).toContain("1");
  expect(durations[1]).toContain("2");
});

it.each([
  ["zh-Hans", "1 项结果未知", "结果未知", "调用已发出，但没有收到结果。请先在目标系统核对是否已生效，再决定是否重试。", "项自愈", "尝试"],
  ["en", "1 outcome unknown", "Outcome unknown", "The call was sent, but no result came back. Check the target system before trying again.", "recovered", "Tried"],
] as const)("renders U-10 MCP unknown outcome in collapsed headline and expanded step without retry button (%s)", async (locale, collapsedSuffix, badgeLabel, warningNote, healedWord, attemptedWord) => {
  chooseLocale(locale);
  const get = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      return {
        data: {
          code: "ok",
          data: {
            items: [
              {
                id: "b_unknown",
                position: 0,
                type: "tool",
                status: "failed",
                data: {
                  name: "mcp.feishu.create_record",
                  title: "mcp.feishu.create_record",
                  kind: "command",
                  outcome: "unknown",
                  arguments: { table: "orders" },
                  error: "upstream timeout",
                  durationMs: 60000,
                },
              },
            ],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["mcp-servers", "list"], {
    items: [{ id: "mcp_1", slug: "feishu", name: "飞书多维表格" }],
  });

  const row: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_mcp_unknown",
    message: {
      id: "m_mcp_unknown",
      sessionID: "s1",
      type: "text",
      status: "succeeded",
      content: "写入结果待确认。",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        callCards: [
          {
            blockID: "b_unknown",
            name: "mcp.feishu.create_record",
            status: "failed",
            outcome: "unknown",
          },
        ],
        toolSummary: {
          items: [{ kind: "command", name: "mcp.feishu.create_record", count: 1, failed: 1 }],
          totalTools: 1,
          failedTools: 1,
        },
      },
    },
    turn: { durationMs: 61000, changedFileCount: 0 },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  const toggle = screen.getByRole("button", { name: new RegExp(assistantText.expand) });
  expect(toggle.textContent).toContain(collapsedSuffix);
  expect(toggle.textContent).not.toContain(healedWord);
  expect(get).not.toHaveBeenCalled();

  fireEvent.click(toggle);
  expect(await screen.findByText(badgeLabel)).toBeTruthy();
  expect(screen.getByText(warningNote)).toBeTruthy();
  expect(screen.getByText("飞书多维表格")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /重试|retry/i })).toBeNull();

  const stepBtn = screen.getByRole("button", { name: new RegExp(`mcp\\.feishu\\.create_record.*${badgeLabel}`) });
  expect(stepBtn.textContent).not.toContain(attemptedWord);

  expect(toggle.textContent).toContain(collapsedSuffix);
  expect(get).toHaveBeenCalledTimes(1);
});

it.each([
  ["zh-Hans", "省略 66 KiB", "完整结果约 66 KiB（省略 66 KiB）；Agent 仅读取了开头和结尾各约 10 KiB。"],
  ["en", "Omitted 66 KiB", "Total output 66 KiB (66 KiB omitted); the Agent only read about 10 KiB from the beginning and 10 KiB from the end."],
] as const)("renders MCP head+tail truncation badge and note when truncatedBytes > 0 (%s)", async (locale, badgeText, noteText) => {
  chooseLocale(locale);
  vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          {
            id: "b_trunc",
            position: 0,
            type: "tool",
            status: "succeeded",
            data: {
              name: "mcp.kb.big_read",
              title: "mcp.kb.big_read",
              kind: "command",
              output: "head content ... tail content",
              outputTruncated: true,
              truncatedBytes: 67584,
              durationMs: 1200,
            },
          },
        ],
        pagination: {},
      },
    },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const row: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_mcp_trunc",
    message: {
      id: "m_mcp_trunc",
      sessionID: "s1",
      type: "text",
      status: "succeeded",
      content: "已读取结果。",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        callCards: [
          {
            blockID: "b_trunc",
            name: "mcp.kb.big_read",
            status: "succeeded",
            output: "head content ... tail content",
            outputTruncated: true,
            truncatedBytes: 67584,
          },
        ],
        toolSummary: {
          items: [{ kind: "command", name: "mcp.kb.big_read", count: 1, failed: 0 }],
          totalTools: 1,
          failedTools: 0,
        },
      },
    },
    turn: { durationMs: 2000, changedFileCount: 0 },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  expect(await screen.findByText(badgeText)).toBeTruthy();

  const stepBtn = screen.getByRole("button", { name: /mcp\.kb\.big_read/ });
  fireEvent.click(stepBtn);
  expect(await screen.findByText(noteText)).toBeTruthy();
  expect(screen.queryByText(assistantText.truncatedOnlyTheBeginningIsKept)).toBeNull();
});

it("renders succeeded MCP calls with empty output cleanly and omits deleted server names", async () => {
  chooseLocale("en");
  const get = vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        items: [
          {
            id: "b_empty",
            position: 0,
            type: "tool",
            status: "succeeded",
            data: {
              name: "mcp.deleted_srv.ping",
              title: "mcp.deleted_srv.ping",
              kind: "command",
              output: "",
              durationMs: 300,
            },
          },
        ],
        pagination: {},
      },
    },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["mcp-servers", "list"], {
    items: [{ id: "mcp_other", slug: "other", name: "Other Server" }],
  });

  const row: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_mcp_empty",
    message: {
      id: "m_mcp_empty",
      sessionID: "s1",
      type: "text",
      status: "succeeded",
      content: "Done.",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        callCards: [
          {
            blockID: "b_empty",
            name: "mcp.deleted_srv.ping",
            status: "succeeded",
            output: "",
          },
        ],
        toolSummary: {
          items: [{ kind: "command", name: "mcp.deleted_srv.ping", count: 1, failed: 0 }],
          totalTools: 1,
          failedTools: 0,
        },
      },
    },
    turn: { durationMs: 1000, changedFileCount: 0 },
    steers: [],
  };

  const { container } = render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  const toggle = screen.getByRole("button", { name: new RegExp(assistantText.expand) });
  expect(toggle.textContent).toContain("called 1 MCP tool");
  expect(container.querySelector("[data-product-card]")).toBeNull();

  fireEvent.click(toggle);
  const stepBtn = await screen.findByRole("button", { name: /mcp\.deleted_srv\.ping/ });
  expect(container.querySelector("[data-mcp-server-name]")).toBeNull();

  fireEvent.click(stepBtn);
  expect(await screen.findByText("(empty)")).toBeTruthy();
  expect(get).toHaveBeenCalledTimes(1);
});

it("M12: cold-start fetches MCP server display name for external MCP calls and cleanly omits deleted servers", async () => {
  chooseLocale("en");
  const getPaths: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    getPaths.push(path);
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      return {
        data: {
          code: "ok",
          data: {
            items: [
              {
                id: "b_kb",
                position: 0,
                type: "tool",
                status: "succeeded",
                data: { name: "mcp.kb.search", title: "mcp.kb.search", kind: "command", output: "ok" },
              },
              {
                id: "b_deleted",
                position: 1,
                type: "tool",
                status: "succeeded",
                data: { name: "mcp.removed.ping", title: "mcp.removed.ping", kind: "command", output: "ok" },
              },
            ],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/mcp-servers") {
      return {
        data: {
          code: "ok",
          data: {
            items: [{ id: "mcp_kb", slug: "kb", name: "Knowledge Base" }],
          },
        },
        response: new Response(null),
      };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const row: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_cold_mcp",
    message: {
      id: "m_cold_mcp",
      sessionID: "s_cold",
      type: "text",
      status: "succeeded",
      content: "Done.",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        callCards: [],
        toolSummary: {
          items: [
            { kind: "command", name: "mcp.kb.search", count: 1, failed: 0 },
            { kind: "command", name: "mcp.removed.ping", count: 1, failed: 0 },
          ],
          totalTools: 2,
          failedTools: 0,
        },
      },
    },
    turn: { durationMs: 900, changedFileCount: 0 },
    steers: [],
  };

  const { container } = render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  expect(getPaths).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));

  expect(await screen.findByText("Knowledge Base")).toBeTruthy();
  const serverLabels = Array.from(container.querySelectorAll<HTMLElement>("[data-mcp-server-name]")).map(
    (el) => el.textContent,
  );
  expect(serverLabels).toEqual(["Knowledge Base"]);
  expect(screen.getByRole("button", { name: /mcp\.removed\.ping/ })).toBeTruthy();
  expect(getPaths.filter((p) => p === "/api/v1/mcp-servers")).toHaveLength(1);
});

it("M12: skips MCP server lookup for non-MCP turns and falls back cleanly when MCP server list fails", async () => {
  chooseLocale("en");
  const getPaths: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    getPaths.push(path);
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      return {
        data: {
          code: "ok",
          data: {
            items: [
              {
                id: "b_builtin",
                position: 0,
                type: "tool",
                status: "succeeded",
                data: { name: "doc.read", title: "doc.read", kind: "read", output: "ok" },
              },
            ],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const nonMcpRow: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_non_mcp",
    message: {
      id: "m_non_mcp",
      sessionID: "s_non_mcp",
      type: "text",
      status: "succeeded",
      content: "Done.",
      isSelf: false,
      payload: { projectionVersion: 2, callCards: [] },
    },
    turn: { durationMs: 500, changedFileCount: 0 },
    steers: [],
  };

  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <TurnView row={nonMcpRow} last />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await screen.findByRole("button", { name: /doc\.read/ });
  expect(getPaths).not.toContain("/api/v1/mcp-servers");

  cleanup();
  vi.restoreAllMocks();
  const mcpFailPaths: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    mcpFailPaths.push(path);
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      return {
        data: {
          code: "ok",
          data: {
            items: [
              {
                id: "b_kb_err",
                position: 0,
                type: "tool",
                status: "succeeded",
                data: { name: "mcp.kb.search", title: "mcp.kb.search", kind: "command", output: "ok" },
              },
            ],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/mcp-servers") {
      return { error: { code: "forbidden", message: "Forbidden" }, response: new Response(null, { status: 403 }) };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const { container } = render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <TurnView row={{ ...nonMcpRow, id: "m_mcp_403", message: { ...nonMcpRow.message, id: "m_mcp_403" } }} last />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await screen.findByRole("button", { name: /mcp\.kb\.search/ });
  await waitFor(() => expect(mcpFailPaths).toContain("/api/v1/mcp-servers"));
  expect(container.querySelector("[data-mcp-server-name]")).toBeNull();
  expect(screen.queryByText("Forbidden")).toBeNull();
});

it.each([
  ["zh-Hans", "省略 66 KiB", "完整结果约 86 KiB（省略 66 KiB）；Agent 仅读取了开头和结尾各约 10 KiB。"],
  ["en", "Omitted 66 KiB", "Total output 86 KiB (66 KiB omitted); the Agent only read about 10 KiB from the beginning and 10 KiB from the end."],
] as const)("M12: renders total size, omitted bytes, and head+tail note for both truncated IsError and truncated succeeded MCP calls (%s)", async (locale, badgeText, noteText) => {
  chooseLocale(locale);
  const twentyKiB = "x".repeat(20480);
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      return {
        data: {
          code: "ok",
          data: {
            items: [
              {
                id: "b_err_trunc",
                position: 0,
                type: "tool",
                status: "failed",
                data: {
                  name: "mcp.kb.fail_big",
                  title: "mcp.kb.fail_big",
                  kind: "command",
                  error: twentyKiB,
                  outputTruncated: true,
                  truncatedBytes: 67584,
                  durationMs: 800,
                },
              },
              {
                id: "b_ok_trunc",
                position: 1,
                type: "tool",
                status: "succeeded",
                data: {
                  name: "mcp.kb.ok_big",
                  title: "mcp.kb.ok_big",
                  kind: "command",
                  output: twentyKiB,
                  outputTruncated: true,
                  truncatedBytes: 67584,
                  durationMs: 900,
                },
              },
            ],
            pagination: {},
          },
        },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/mcp-servers") {
      return {
        data: { code: "ok", data: { items: [{ id: "mcp_kb", slug: "kb", name: "KB" }] } },
        response: new Response(null),
      };
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const row: Extract<Row, { type: "turn" }> = {
    type: "turn",
    id: "m_mcp_err_ok_trunc",
    message: {
      id: "m_mcp_err_ok_trunc",
      sessionID: "s_trunc",
      type: "text",
      status: "succeeded",
      content: "Done.",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        callCards: [],
        toolSummary: {
          items: [
            { kind: "command", name: "mcp.kb.fail_big", count: 1, failed: 1 },
            { kind: "command", name: "mcp.kb.ok_big", count: 1, failed: 0 },
          ],
          totalTools: 2,
          failedTools: 1,
        },
      },
    },
    turn: { durationMs: 2000, changedFileCount: 0 },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={row} last />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: new RegExp(assistantText.expand) }));
  await waitFor(() => expect(screen.getAllByText(badgeText)).toHaveLength(2));

  fireEvent.click(screen.getByRole("button", { name: /mcp\.kb\.fail_big/ }));
  fireEvent.click(screen.getByRole("button", { name: /mcp\.kb\.ok_big/ }));

  await waitFor(() => expect(screen.getAllByText(noteText)).toHaveLength(2));
  expect(screen.queryByText(assistantText.truncatedOnlyTheBeginningIsKept)).toBeNull();
});
