import { act, renderHook, waitFor } from "@testing-library/react";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { PropsWithChildren } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { cellText } from "@/lib/workspace-values";
import * as workspaceRows from "@/lib/workspace-rows";
import { fieldHeaders, tableFixture } from "@/test/row-fixtures";
import { matchTablePeekQuery, matchTableSkeletonQuery, matchTableValuesQuery, tableKeys, useRowWindow } from "./window";
import { useCellWrites } from "./writes";

afterEach(() => vi.restoreAllMocks());

it("keeps the row query unchanged while paging through the skeleton", async () => {
  const requests: { includeCount?: boolean; after?: string }[] = [];
  vi.spyOn(workspaceRows, "readRows").mockImplementation(async (_table, _view, query) => {
    requests.push({ includeCount: query.includeCount, after: query.after });
    const secondPage = !!query.after;
    return {
      kind: "rows", tableID: tableFixture.id, definitionETag: tableFixture.definitionETag,
      viewID: tableFixture.defaultView.view.id, viewETag: tableFixture.defaultView.viewETag, queryRev: tableFixture.defaultView.queryRev,
      fields: [], items: [{ rowID: secondPage ? "r2" : "r1", etag: "e1", values: {} }],
      pagination: { has_more_before: false, has_more_after: !secondPage, after_cursor: secondPage ? undefined : "next" },
      ...(secondPage ? {} : { total: 1000 }),
    };
  });
  vi.spyOn(workspaceRows, "readExactPage").mockResolvedValue({ items: [] });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useRowWindow(tableFixture, tableFixture.defaultView, ["name"], 0, 30), { wrapper });
  await waitFor(() => expect(result.current.skeleton.hasNextPage).toBe(true));
  await act(() => result.current.skeleton.fetchNextPage());
  await waitFor(() => expect(result.current.rows).toHaveLength(2));
  expect(requests).toEqual([{ includeCount: true, after: undefined }, { includeCount: false, after: "next" }]);
  unmount();
  cache.clear();
});

it("hydrates numbers after the row window advances to a continuation page", async () => {
  const base = { tableID: tableFixture.id, definitionETag: tableFixture.definitionETag };
  let lateAmount = 9998;
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { rows?: string[]; fields: string[]; after?: string } }).body;
    const data = body.rows ? {
      ...base, kind: "exact", fields: fieldHeaders(tableFixture, body.fields),
      items: body.rows.map(rowID => ({ row: { rowID, etag: "e1", values: { amount: rowID === "late" ? lateAmount : 1000 } } })),
    } : {
      ...base, kind: "rows", fields: [], viewID: tableFixture.defaultView.view.id, viewETag: tableFixture.defaultView.viewETag, queryRev: tableFixture.defaultView.queryRev,
      items: body.after ? [{ rowID: "late", etag: "e1", values: {} }] : Array.from({ length: 100 }, (_, index) => ({ rowID: `first-${index}`, etag: "e1", values: {} })),
      pagination: { has_more_before: !!body.after, has_more_after: !body.after, ...(!body.after && { after_cursor: "next" }) },
    };
    return { data: JSON.stringify({ code: "ok", data }), response: new Response(null) } as never;
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const fields = ["amount"];
  const { result, rerender, unmount } = renderHook(({ start, end }) => useRowWindow(tableFixture, tableFixture.defaultView, fields, start, end, undefined, 100), { wrapper, initialProps: { start: 0, end: 30 } });
  await waitFor(() => expect(cellText(result.current.hydrated.get("first-0")?.values.amount)).toBe("1000"));
  await act(() => result.current.skeleton.fetchNextPage());
  rerender({ start: 95, end: 100 });
  const displayed = () => cellText(result.current.hydrated.get("late")?.values.amount);
  await waitFor(() => expect(displayed()).toBe("9998"));
  lateAmount = 9999;
  await act(async () => { focusManager.setFocused(false); focusManager.setFocused(true); });
  expect(displayed()).toBe("9998");
  unmount();
  cache.clear();
});

it("evicts stale hydrated values and refetches the chunk when skeleton observes a newer row etag", async () => {
  const base = { tableID: tableFixture.id, definitionETag: tableFixture.definitionETag };
  let version = "e1";
  let amount = 100;
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { rows?: string[]; fields: string[] } }).body;
    const data = body.rows ? {
      ...base, kind: "exact", fields: fieldHeaders(tableFixture, body.fields),
      items: body.rows.map(rowID => ({ row: { rowID, etag: version, values: { amount } } })),
    } : {
      ...base, kind: "rows", fields: [], viewID: tableFixture.defaultView.view.id, viewETag: tableFixture.defaultView.viewETag, queryRev: tableFixture.defaultView.queryRev,
      items: [{ rowID: "r1", etag: version, values: {} }],
      pagination: { has_more_before: false, has_more_after: false },
    };
    return { data: JSON.stringify({ code: "ok", data }), response: new Response(null) } as never;
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const fields = ["amount"];
  const { result, unmount } = renderHook(() => useRowWindow(tableFixture, tableFixture.defaultView, fields, 0, 30), { wrapper });
  await waitFor(() => expect(cellText(result.current.hydrated.get("r1")?.values.amount)).toBe("100"));

  version = "e2";
  amount = 250;
  await act(() => result.current.skeleton.refetch());
  await waitFor(() => expect(cellText(result.current.hydrated.get("r1")?.values.amount)).toBe("250"));
  unmount();
  cache.clear();
});

it("matches typed table query keys and rejects unrelated or malformed shapes", () => {
  const valuesKey = tableKeys.values("tbl_1", "v1", ["r1", "r2"], ["name", "amount"], "def_1");
  const skeletonKey = tableKeys.skeleton("tbl_1", "v1", "null", "def_1", 100, []);
  const peekKey = tableKeys.peek("tbl_1", "r1", "def_1");

  expect(matchTableValuesQuery(valuesKey)).toEqual({
    tableID: "tbl_1",
    queryRev: "v1",
    ids: ["r1", "r2"],
    fields: ["name", "amount"],
    definitionETag: "def_1",
  });
  expect(matchTableValuesQuery(skeletonKey)).toBeUndefined();
  expect(matchTableValuesQuery(["table-core", "tbl_1", "v1", "values", [1], ["name"], "def_1"])).toBeUndefined();

  expect(matchTableSkeletonQuery(skeletonKey)).toEqual({
    tableID: "tbl_1",
    queryRev: "v1",
    filterKey: "null",
    definitionETag: "def_1",
  });
  expect(matchTableSkeletonQuery(valuesKey)).toBeUndefined();

  expect(matchTablePeekQuery(peekKey)).toEqual({ tableID: "tbl_1", rowID: "r1" });
  expect(matchTablePeekQuery(peekKey, "r1")).toEqual({ tableID: "tbl_1", rowID: "r1" });
  expect(matchTablePeekQuery(peekKey, "r2")).toBeUndefined();
  expect(matchTablePeekQuery(tableKeys.table("tbl_1"))).toBeUndefined();
});

it("updates values, skeleton, and peek caches via typed table matchers on commit and conflict resolution", async () => {
  const nameField = tableFixture.fields.find(field => field.id === "name")!;
  const valuesKey = tableKeys.values(tableFixture.id, tableFixture.defaultView.queryRev, ["r1"], ["name"], tableFixture.definitionETag);
  const skeletonKey = tableKeys.skeleton(tableFixture.id, tableFixture.defaultView.queryRev, "null", tableFixture.definitionETag, 100, ["name"]);
  const peekKey = tableKeys.peek(tableFixture.id, "r1", tableFixture.definitionETag);
  const initialRow: workspaceRows.Row = { rowID: "r1", etag: "e1", values: { name: "Before" } };

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  cache.setQueryData<workspaceRows.ExactChunk>(valuesKey, { items: [initialRow] });
  cache.setQueryData(skeletonKey, {
    pageParams: [undefined],
    pages: [{
      kind: "rows",
      tableID: tableFixture.id,
      definitionETag: tableFixture.definitionETag,
      viewID: tableFixture.defaultView.view.id,
      viewETag: tableFixture.defaultView.viewETag,
      queryRev: tableFixture.defaultView.queryRev,
      fields: fieldHeaders(tableFixture, ["name"]),
      items: [initialRow],
      pagination: { has_more_before: false, has_more_after: false },
    }],
  });
  cache.setQueryData<workspaceRows.ExactDetail>(peekKey, { row: initialRow });

  let mode: "commit" | "conflict" = "commit";
  vi.spyOn(client, "PATCH").mockImplementation(async () => {
    if (mode === "commit") {
      return {
        data: JSON.stringify({
          code: "ok",
          data: {
            requestID: "req_1",
            status: "committed",
            items: [{ rowID: "r1", etag: "e2", values: { name: "After" } }],
          },
        }),
        response: new Response(null),
      } as never;
    }
    return {
      data: JSON.stringify({
        code: "ok",
        data: {
          requestID: "req_2",
          status: "failed",
          error: { code: "cell_conflict", message: "Changed", rowID: "r1", current: { name: "Server" } },
          items: [],
        },
      }),
      response: new Response(null),
    } as never;
  });

  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useCellWrites(tableFixture.id), { wrapper });

  await act(async () => {
    await result.current.write(tableFixture.definitionETag, [{
      rowID: "r1",
      field: nameField,
      original: "Before",
      value: "After",
      draft: "After",
    }])?.completion;
  });

  expect(cache.getQueryData<workspaceRows.ExactChunk>(valuesKey)?.items[0].values.name).toBe("After");
  expect(cache.getQueryData<workspaceRows.ExactDetail>(peekKey)?.row.values.name).toBe("After");
  expect((cache.getQueryData<{ pages: { items: workspaceRows.Row[] }[] }>(skeletonKey))?.pages[0].items[0].values.name).toBe("After");

  mode = "conflict";
  await act(async () => {
    await result.current.write(tableFixture.definitionETag, [{
      rowID: "r1",
      field: nameField,
      original: "After",
      value: "Mine",
      draft: "Mine",
    }])?.completion;
  });
  expect(result.current.get("r1", "name")?.state).toBe("conflict");

  act(() => result.current.useCurrent("r1", "name"));
  expect(result.current.get("r1", "name")).toBeUndefined();
  expect(cache.getQueryData<workspaceRows.ExactChunk>(valuesKey)?.items[0].values.name).toBe("Server");
  expect(cache.getQueryData<workspaceRows.ExactDetail>(peekKey)?.row.values.name).toBe("Server");
  expect((cache.getQueryData<{ pages: { items: workspaceRows.Row[] }[] }>(skeletonKey))?.pages[0].items[0].values.name).toBe("Server");

  unmount();
  cache.clear();
});
