import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Link, RouterProvider } from "@tanstack/react-router";
import { useState } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import { wt } from "@/locales/workspace";
import { CallHistory, ChatWorkspaceResult } from "./chat-workspace-result";
import { originalCall } from "@/lib/chat-workspace-history";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { useWorkspacePending, WorkspacePending } from "./workspace/write";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("opens an original row through the router with both original IDs, not its old path", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(ok({ id: "original", kind: "directory", path: "/topic/new" }));
  const root = createRootRoute();
  const chat = createRoute({
    getParentRoute: () => root,
    path: "/assistant",
    component: () => (
      <ChatWorkspaceResult
        sessionID="one"
        name="table.upsert"
        output={JSON.stringify({
          requestID: "before",
          status: "committed",
          atomicity: "batch",
          committed: true,
          items: [{ action: "update", status: "applied", nodeID: "original", rowID: "not-on-page-one", path: "/topic/old" }],
        })}
      />
    ),
  });
  const library = createRoute({ getParentRoute: () => root, path: "/workspace", component: () => <p>Opened Library</p> });
  const router = createRouter({
    routeTree: root.addChildren([chat, library]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  fireEvent.click(await screen.findByRole("link", { name: `${wt("OriginalRow")} · not-on-page-one` }));
  await screen.findByText("Opened Library");
  expect(router.state.location.search).toEqual({ nodeID: "original", row: "not-on-page-one" });
});

it.each(["no peer", 200, 404, 503] as const)("keeps the original card's write and guard across terminal refresh (peer read: %s)", async (peer) => {
  vi.spyOn(navigator, "languages", "get").mockReturnValue(["zh-CN"]);
  let current = "Today",
    request = "",
    finished = false;
  const writes: unknown[] = [];
  const lookups: string[] = [];
  let deliverBlocks!: () => void, deliverReceipt!: () => void;
  const finalBlocks = new Promise<void>((resolve) => { deliverBlocks = resolve; });
  const receipt = new Promise<void>((resolve) => { deliverReceipt = resolve; });
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      if (finished) await finalBlocks;
      return ok({
        items: [
          { id: "block", position: 0, type: "tool", status: "succeeded", data: { name: "table.upsert", output: original } },
          ...(finished && peer !== "no peer" ? [{ id: "peer", position: 1, type: "tool", status: "succeeded", data: { name: "doc.read", output: JSON.stringify(gridNode) } }] : []),
          ...(finished ? [{ id: "notice", position: 2, type: "notice", content: "Final blocks delivered" }] : []),
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/workspace/files") {
      expect(options).toMatchObject({ params: { query: { nodeID: "orders" } } });
      if (finished && peer === 404) throw new ApiError(404, "Deleted since the tool call", "", { code: "not_found" });
      if (finished && peer === 503) throw new ApiError(503, "Current node unavailable", "");
      return ok(gridNode);
    }
    if (path === "/api/v1/workspace/tables/{id}") return ok(tableFixture);
    if (path === "/api/v1/workspace/writes/{requestID}") {
      const { requestID } = (options as { params: { path: { requestID: string } } }).params.path;
      lookups.push(requestID);
      if (peer === 404 && lookups.length === 1) throw new ApiError(404, "No receipt yet");
      await receipt;
      return ok({ requestID, status: "committed", items: [], currentResourceMissing: peer === 404 });
    }
    throw Error(path);
  });
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows/query" && path !== "/api/v1/workspace/tables/{id}/rows/window") throw Error(path);
    const { body } = options as { body: { fields: string[]; rows?: string[] } };
    const row = { rowID: "r", etag: "observed", values: { name: current } };
    const base = { tableID: "orders", definitionETag: "d1", fields: fieldHeaders(tableFixture, body.fields) };
    return ok(
      body.rows
        ? { ...base, kind: "exact", items: [{ row }] }
        : {
            ...base,
            kind: "rows",
            viewID: "default",
            viewETag: "dv1",
            queryRev: "dq1",
            items: [row],
            pagination: { has_more_after: false, has_more_before: false },
          },
    );
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
    expect(path).toBe("/api/v1/workspace/tables/{id}/rows");
    const { body, headers } = options as { body: unknown; headers: Record<string, string> };
    writes.push(body);
    request = headers["Idempotency-Key"];
    current = "Edited";
    throw Error("lost reply");
  });
  const original = JSON.stringify({
    requestID: "historical",
    status: "committed",
    atomicity: "batch",
    items: [{ status: "applied", action: "update", nodeID: "orders", rowID: "r", values: { name: "Yesterday" } }],
  });
  const root = createRootRoute();
  const chat = createRoute({
    getParentRoute: () => root,
    path: "/assistant/$sessionID",
    component: function Conversation() {
      const pending = useWorkspacePending();
      const { sessionID } = chat.useParams();
      const [delivered, setDelivered] = useState(false);
      const finishedPayload = {
        projectionVersion: 2,
        notices: delivered ? ["Final blocks delivered"] : [],
        callCards: [
          { blockID: "block", status: "succeeded", name: "table.upsert", output: original },
          ...(delivered && peer !== "no peer" ? [{ blockID: "peer", status: "succeeded", name: "doc.read", output: JSON.stringify(gridNode) }] : []),
        ],
      };
      return (
        <WorkspacePending.Provider value={pending}>
          <button
            onClick={() => {
              finished = true;
              void finalBlocks.then(() => setDelivered(true));
            }}
          >
            Finish reply
          </button>
          <Link to="/assistant/$sessionID" params={{ sessionID: "two" }}>
            Other conversation
          </Link>
          {sessionID === "one" ? (
            <>
              {finishedPayload.notices.map((notice) => <p key={notice}>{notice}</p>)}
              {finishedPayload.callCards.flatMap((card) => {
                const parsed = originalCall(card, card.status);
                return parsed ? [<CallHistory key={card.blockID} sessionID={sessionID} call={parsed} />] : [];
              })}
            </>
          ) : (
            <p>Second conversation</p>
          )}
        </WorkspacePending.Provider>
      );
    },
  });
  const router = createRouter({
    routeTree: root.addChildren([chat]),
    history: createMemoryHistory({ initialEntries: ["/assistant/one"] }),
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000, refetchOnWindowFocus: false } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  const cell = await screen.findByText("Today");
  fireEvent.doubleClick(cell.closest('[role="gridcell"]')!);
  const input = screen.getByRole("textbox", { name: "Name" });
  fireEvent.change(input, { target: { value: "Edited" } });
  const leave = () => fireEvent.click(screen.getByRole("link", { name: "Other conversation" }));
  leave();
  fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: wt("KeepEditing") }));
  expect((input as HTMLInputElement).value).toBe("Edited");
  expect(writes).toEqual([]);
  fireEvent.keyDown(input, { key: "Enter" });
  await screen.findByText(wt("UnknownHint"));
  const originalID = request;
  expect(originalID).toBeTruthy();
  expect(originalID).not.toBe("historical");
  const originalCard = () => within(screen.getByText("historical").closest("section")!);
  fireEvent.click(screen.getByRole("button", { name: "Finish reply" }));
  await act(async () => { leave(); });
  fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: wt("KeepEditing") }));
  expect(router.state.location.pathname).toBe("/assistant/one");
  expect(originalCard().getByText(originalID)).toBeTruthy();
  deliverBlocks();
  await screen.findByText("Final blocks delivered");
  if (peer === 404 || peer === 503) {
    await originalCard().findByText(peer === 404 ? new RegExp(wt("TargetGone")) : /Current node unavailable/);
    expect(screen.queryByRole("grid")).toBeNull();
  } else {
    await waitFor(() => expect(screen.getAllByRole("grid")).toHaveLength(peer === 200 ? 2 : 1));
  }
  expect.soft(originalCard().queryByText(originalID)).not.toBeNull();
  expect.soft(originalCard().queryByText(wt("UnknownHint"))).not.toBeNull();
  expect(lookups).toEqual([]);
  await act(async () => { leave(); });
  if (peer === "no peer" || peer === 200) {
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: wt("KeepEditing") }));
  }
  expect(router.state.location.pathname).toBe("/assistant/one");
  expect(writes).toEqual([{ updates: [{ row: "r", set: { name: "Edited" }, expect: { name: "Today" } }] }]);
  const checkReceipt = () => {
    const unknown = originalCard().getByText(wt("UnknownHint")).closest("section")!;
    fireEvent.click(within(unknown).getByRole("button", { name: wt("CheckReceipt") }));
  };
  checkReceipt();
  expect(lookups).toEqual([originalID]);
  if (peer === 404) {
    await originalCard().findByText(wt("MissingReceipt"));
    expect(originalCard().getByText(originalID)).toBeTruthy();
    expect(originalCard().queryByRole("button", { name: wt("SendAgain") })).toBeNull();
    await act(async () => { leave(); });
    expect(router.state.location.pathname).toBe("/assistant/one");
    checkReceipt();
  }
  await act(async () => { leave(); });
  expect(router.state.location.pathname).toBe("/assistant/one");
  if (peer === 404 || peer === 503) expect(originalCard().getByText(originalID)).toBeTruthy();
  deliverReceipt();
  const recovered = within(await originalCard().findByRole("region", { name: wt("Receipt") }));
  expect(recovered.getByText("成功")).toBeTruthy();
  expect(recovered.getByText(originalID)).toBeTruthy();
  expect(screen.getByText('values: {"name":"Yesterday"}')).toBeTruthy();
  expect(originalCard().getByText(originalID)).toBeTruthy();
  leave();
  await waitFor(() => expect(router.state.location.pathname).toBe("/assistant/two"));
  expect(lookups).toEqual(peer === 404 ? [originalID, originalID] : [originalID]);
  expect(writes).toHaveLength(1);
});

it("offers Unsaved and Discard confirmation when leaving a Chat preview with a rejected cell edit", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/files") return ok(gridNode);
    if (path === "/api/v1/workspace/tables/{id}") return ok(tableFixture);
    throw Error(path);
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { body } = options as { body: { fields: string[]; rows?: string[] } };
    const row = { rowID: "r1", etag: "e1", values: { name: "Today" } };
    const base = { tableID: "orders", definitionETag: "d1", fields: fieldHeaders(tableFixture, body.fields) };
    return ok(body.rows
      ? { ...base, kind: "exact", items: [{ row }] }
      : { ...base, kind: "rows", viewID: "default", viewETag: "dv1", queryRev: "dq1", items: [row], pagination: { has_more_after: false, has_more_before: false } });
  });
  vi.spyOn(client, "PATCH").mockResolvedValue(ok({
    status: "failed",
    items: [],
    error: { code: "invalid_value", message: "Rejected by server" },
  }));
  const root = createRootRoute();
  const chat = createRoute({
    getParentRoute: () => root,
    path: "/assistant",
    component: () => <>
      <Link to="/workspace">Go Library</Link>
      <ChatWorkspaceResult
        sessionID="one"
        name="table.upsert"
        output={JSON.stringify({
          requestID: "historical",
          status: "committed",
          atomicity: "batch",
          items: [{ action: "update", status: "applied", nodeID: "orders", rowID: "r1" }],
        })}
      />
    </>,
  });
  const library = createRoute({ getParentRoute: () => root, path: "/workspace", component: () => <p>Library page</p> });
  const router = createRouter({
    routeTree: root.addChildren([chat, library]),
    history: createMemoryHistory({ initialEntries: ["/assistant"] }),
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  const cell = await screen.findByText("Today");
  expect(cell.closest("section")?.className).toContain("max-h-72");
  fireEvent.doubleClick(cell.closest('[role="gridcell"]')!);
  const input = screen.getByRole("textbox", { name: "Name" });
  fireEvent.change(input, { target: { value: "Bad value" } });
  fireEvent.keyDown(input, { key: "Enter" });
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  fireEvent.keyDown(document.activeElement!, { key: "Escape" });

  fireEvent.click(screen.getByRole("link", { name: "Go Library" }));
  const confirm = await screen.findByRole("alertdialog");
  fireEvent.click(within(confirm).getByRole("button", { name: wt("Discard") }));
  await screen.findByText("Library page");
  expect(router.state.location.pathname).toBe("/workspace");
});
