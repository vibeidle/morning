import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import { wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { ChatWorkspaceResult } from "./chat-workspace-result";

vi.mock("@tanstack/react-router", async (original) => ({
  ...(await original<typeof import("@tanstack/react-router")>()),
  useNavigate: () => vi.fn(),
}));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("revalidates the original node, definition and rows on reopen after a Library move or deletion", async () => {
  const cache = new QueryClient({ defaultOptions: { queries: { staleTime: 15_000, retry: false } } });
  let phase: "original" | "moved" | "deleted" = "original";
  let release!: () => void;
  const fresh = new Promise<void>((resolve) => { release = resolve; });
  const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    const { params } = options as { params: { query?: { nodeID?: string }; path?: { id: string } } };
    if (path === "/api/v1/workspace/files" && params.query?.nodeID === "orders") {
      if (phase === "moved") await fresh;
      if (phase === "deleted") throw new ApiError(404, "Deleted", "", { code: "not_found" });
      return ok({ ...gridNode, path: `/topic/${phase}/orders.data` });
    }
    if (path === "/api/v1/workspace/tables/{id}" && params.path?.id === "orders") {
      return ok({
        ...tableFixture, path: `/topic/${phase}/orders.data`, definitionETag: phase,
        fields: tableFixture.fields.map((field) => ({ ...field, name: `${phase} ${field.name}` })),
      });
    }
    throw Error(path);
  });
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if ((path !== "/api/v1/workspace/tables/{id}/rows/query" && path !== "/api/v1/workspace/tables/{id}/rows/window") || (options as { params: { path: { id: string } } }).params.path.id !== "orders") throw Error(path);
    return ok({
      kind: "rows", tableID: "orders", definitionETag: phase, viewID: "default", viewETag: "dv1", queryRev: "dq1", fields: fieldHeaders(tableFixture, ["name", "amount"]),
      items: [{ rowID: "r", etag: phase, values: { name: `Row at ${phase}` } }], pagination: { has_more_after: false, has_more_before: false },
    });
  });
  const output = JSON.stringify({
    requestID: "original-write", status: "committed", atomicity: "batch",
    items: [{ action: "update", status: "applied", nodeID: "orders", rowID: "r", values: { name: "Yesterday" } }],
  });
  const enter = () => render(
    <QueryClientProvider client={cache}><ChatWorkspaceResult sessionID="chat" name="table.upsert" output={output}/></QueryClientProvider>,
  );
  const first = enter();
  await screen.findByText("Row at original");
  expect(screen.getByText("original Name")).toBeTruthy();
  first.unmount();
  phase = "moved";
  const second = enter();
  expect(screen.getByText("original-write")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /original\/orders\.data/ })).toBeNull();
  release();
  await screen.findByText("Row at moved");
  expect(screen.getByRole("link", { name: /moved\/orders\.data/ }).getAttribute("href")).toBe("/workspace?nodeID=orders");
  expect(screen.getByText("moved Name")).toBeTruthy();
  second.unmount();
  phase = "deleted";
  enter();
  await screen.findByText(new RegExp(wt("TargetGone")));
  expect(screen.getByText('values: {"name":"Yesterday"}')).toBeTruthy();
  expect(screen.queryByRole("link", { name: /orders\.data/ })).toBeNull();
  expect(screen.queryByText("Row at moved")).toBeNull();
});

it("reads the current table by identity, pages ten at a time, and moves the same Library node", async () => {
  vi.spyOn(navigator, "languages", "get").mockReturnValue(["zh-CN"]);
  let path = "/topic/moved/orders.data";
  const reads: unknown[] = [],
    moves: unknown[] = [];
  const preference = vi.spyOn(client, "PUT").mockRejectedValue(new Error("Preference rejected"));
  const result = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
  vi.spyOn(client, "GET").mockImplementation(async (resource, options) => {
    if (resource === "/api/v1/workspace/tables/{id}") return result({ ...tableFixture, path });
    if (resource === "/api/v1/workspace/files/list") return result([{ kind: "directory", id: "dest", path: "/topic/presale" }]);
    if (resource !== "/api/v1/workspace/files") throw new Error(resource);
    const query = (options as { params: { query: { nodeID?: string; path?: string } } }).params.query;
    return result(query.nodeID ? { ...gridNode, path, etag: "current-file" } : { kind: "directory", id: "dest", path: "/topic/presale" });
  });
  vi.spyOn(client, "POST").mockImplementation(async (resource, options) => {
    const body = (
      options as {
        body: {
          after?: string;
          fields: string[];
          rows?: string[];
          destination?: string;
        };
      }
    ).body;
    if (resource === "/api/v1/workspace/files/move") {
      moves.push(body);
      path = body.destination!;
      return result({ requestID: "move", status: "committed", items: [] });
    }
    expect(resource).toBe(body.rows ? "/api/v1/workspace/tables/{id}/rows/query" : "/api/v1/workspace/tables/{id}/rows/window");
    reads.push(body);
    const late = !!body.after || body.rows?.[0] === "r2";
    const row = {
      rowID: late ? "r2" : "r1",
      etag: "e",
      values: { name: late ? "Next row" : "Current row", amount: late ? 9999 : 0.1 },
    };
    const data = {
      tableID: gridNode.id,
      definitionETag: "d1",
      fields: fieldHeaders(tableFixture, body.fields),
      ...(body.rows
        ? { kind: "exact", items: [{ row }] }
        : {
            kind: "rows",
            viewID: "default",
            viewETag: "dv1",
            queryRev: "dq1",
            items: [row],
            pagination: {
              has_more_before: !!body.after,
              has_more_after: !body.after,
              ...(!body.after ? { after_cursor: "next" } : {}),
            },
          }),
    };
    return { data: JSON.stringify({ code: "ok", data }), response: new Response() } as never;
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ChatWorkspaceResult
        name="table.upsert"
        sessionID="chat"
        output={
          '{"requestID":"previous","status":"committed","atomicity":"batch","committed":true,"items":[{"action":"insert","status":"applied","nodeID":"orders","rowID":"r1","path":"/topic/old.data","values":{"id":9007199254740993}}]}'
        }
      />
    </QueryClientProvider>,
  );
  await screen.findByText("Current row");
  expect(screen.getByRole("gridcell", { name: "Amount · r1" }).textContent).toBe("0.1");
  expect(screen.getByText('values: {"id":9007199254740993}')).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: wt("More") }));
  await screen.findByText("Next row");
  expect(screen.getByRole("gridcell", { name: "Amount · r2" }).textContent).toBe("9,999");
  expect(reads).toMatchObject([
    { fields: ["name", "amount"], limit: 10, view: "default" },
    { fields: ["name", "amount"], limit: 10, after: "next" },
  ]);
  expect(screen.getByRole("button", { name: wt("NewRow") })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: `${wt("RowMenu")} r2` }));
  fireEvent.click(screen.getByRole("menuitem", { name: wt("Details") }));
  fireEvent.click(await screen.findByRole("button", { name: `${wt("Edit")} Name` }));
  expect(screen.getByRole("button", { name: `${wt("Edit")} Amount` }).textContent).toBe("9,999");
  await screen.findByRole("textbox", { name: "Name" });
  expect(reads[2]).toEqual({
    rows: ["r2"],
    fields: ["name", "amount", "score"],
    includeMeta: true,
  });
  fireEvent.click(screen.getByRole("button", { name: wt("MoveToFolder") }));
  fireEvent.click(await screen.findByRole("button", { name: "/topic/presale" }));
  fireEvent.click(screen.getByRole("button", { name: wt("MoveTable") }));
  await waitFor(() => expect(moves).toHaveLength(1));
  expect(moves[0]).toMatchObject({
    ref: { nodeID: "orders", admissionPath: "/topic/moved/orders.data" },
    ifMatch: "current-file",
    expectedPath: "/topic/moved/orders.data",
    destinationParentID: "dest",
    destination: "/topic/presale/orders.data",
  });
  expect(preference).not.toHaveBeenCalled();
  expect(moves).toHaveLength(1);
});
