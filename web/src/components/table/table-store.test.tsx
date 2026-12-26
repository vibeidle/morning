import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { PropsWithChildren } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { fieldHeaders, tableFixture } from "@/test/row-fixtures";
import type { Row, Table, View } from "@/lib/workspace-rows";
import { useTableStore } from "./table-store";
import { useViewSession } from "./view-session";
import { tableKeys } from "./window";
import { useCellWrites } from "./writes";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

beforeEach(() => {
  window.localStorage.clear();
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("TableStore & ViewSession (W2B1-2)", () => {
  it("loads single-phase POST /rows/window with refs.attachments and 0 secondary exact requests", async () => {
    const postPaths: string[] = [];
    const table: Table = {
      ...structuredClone(tableFixture),
      fields: [
        ...structuredClone(tableFixture.fields),
        {
          ...structuredClone(tableFixture.fields[0]),
          id: "files",
          name: "Attachments",
          kind: "attachment",
          config: {},
          writable: true,
          sortable: false,
          groupable: false,
          operators: ["isEmpty", "isNotEmpty"],
          fullTextEligible: false,
          fullTextSelected: false,
        },
      ],
    };
    table.defaultView.view.fieldOrder = ["name", "amount", "score", "files"];
    table.defaultView.view.hidden = [];

    vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
      postPaths.push(path);
      const body = (options as { body: { fields: string[]; offset?: number; cellPreviewBytes?: number; includeRefs?: boolean } }).body;
      expect(body.cellPreviewBytes).toBe(512);
      expect(body.includeRefs).toBe(true);
      return ok({
        tableID: table.id,
        viewID: table.defaultView.view.id,
        viewETag: table.defaultView.viewETag,
        queryRev: table.defaultView.queryRev,
        definitionETag: table.definitionETag,
        optionsRev: 2,
        fields: fieldHeaders(table, body.fields),
        items: [
          { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5, files: ["file_1"] } },
        ],
        refs: {
          attachments: {
            file_1: {
              id: "file_1",
              name: "cover.png",
              ext: "png",
              mimeType: "image/png",
              size: 4096,
              status: "success",
              kind: "image",
              url: "/files/file_1",
              thumbUrl: "/files/file_1?w=192",
            },
          },
        },
        total: 1,
        offset: 0,
        hasMore: false,
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const invalidateSpy = vi.spyOn(cache, "invalidateQueries");
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name", "amount", "score", "files"];

    const { result, unmount } = renderHook(
      () => useTableStore({ table, view: table.defaultView, fields, start: 0, end: 30 }),
      { wrapper },
    );

    await waitFor(() => expect(result.current.hydrated.get("r1")?.values.name).toBe("Dune"));
    expect(result.current.singlePhase).toBe(true);
    expect(postPaths).toEqual(["/api/v1/workspace/tables/{id}/rows/window"]);
    expect(result.current.refs.attachments?.file_1?.thumbUrl).toBe("/files/file_1?w=192");
    await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: tableKeys.table(table.id) }));

    unmount();
    cache.clear();
  });

  it("automatically backfills omitted refs via readDetails when rows/window returns refsOmitted: true", async () => {
    const calls: string[] = [];
    vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
      calls.push(path);
      const body = (options as { body: { fields: string[]; rows?: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: tableFixture.id,
          viewID: tableFixture.defaultView.view.id,
          viewETag: tableFixture.defaultView.viewETag,
          queryRev: tableFixture.defaultView.queryRev,
          definitionETag: tableFixture.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(tableFixture, body.fields),
          items: [{ rowID: "r1", etag: "e1", values: { name: "Huge row" } }],
          refsOmitted: true,
          total: 1,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({
        kind: "exact",
        tableID: tableFixture.id,
        definitionETag: tableFixture.definitionETag,
        fields: fieldHeaders(tableFixture, body.fields),
        refs: {
          attachments: {
            file_backfill: {
              id: "file_backfill",
              name: "doc.pdf",
              ext: "pdf",
              mimeType: "application/pdf",
              size: 1024,
              status: "success",
              kind: "document",
              url: "/files/file_backfill",
            },
          },
        },
        items: [{ row: { rowID: "r1", etag: "e1", values: { name: "Huge row" } } }],
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name"];
    const { result, unmount } = renderHook(
      () => useTableStore({ table: tableFixture, view: tableFixture.defaultView, fields, start: 0, end: 30 }),
      { wrapper },
    );

    await waitFor(() => expect(result.current.refs.attachments?.file_backfill?.name).toBe("doc.pdf"));
    expect(calls).toEqual([
      "/api/v1/workspace/tables/{id}/rows/window",
      "/api/v1/workspace/tables/{id}/rows/query",
    ]);
    unmount();
    cache.clear();
  });

  it("changes density, frozenCount, and column widthDraft via uiRev only with 0 data requests", async () => {
    let windowCalls = 0;
    vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
      windowCalls += 1;
      const body = (options as { body: { fields: string[] } }).body;
      return ok({
        tableID: tableFixture.id,
        viewID: tableFixture.defaultView.view.id,
        viewETag: tableFixture.defaultView.viewETag,
        queryRev: tableFixture.defaultView.queryRev,
        definitionETag: tableFixture.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(tableFixture, body.fields),
        items: [{ rowID: "r1", etag: "e1", values: { name: "Order 1", amount: 10 } }],
        total: 1,
        offset: 0,
        hasMore: false,
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name", "amount"];

    const { result, rerender, unmount } = renderHook(
      ({ view }: { view: View }) => {
        const session = useViewSession(tableFixture, view, tableFixture.fields, "name");
        const store = useTableStore({ table: tableFixture, view, fields, start: 0, end: 30 });
        return { session, store };
      },
      { wrapper, initialProps: { view: tableFixture.defaultView } },
    );

    await waitFor(() => expect(windowCalls).toBe(1));
    const initialUiRev = result.current.session.uiRev;

    act(() => {
      result.current.session.setDensity("tall");
      result.current.session.freezeUpTo("amount");
      result.current.session.setWidthDraft({ amount: 240 });
    });

    expect(result.current.session.density).toBe("tall");
    expect(result.current.session.frozenCount).toBe(2);
    expect(result.current.session.widths[1]).toBe(240);
    expect(result.current.session.uiRev).toBeGreaterThan(initialUiRev);

    rerender({
      view: {
        ...tableFixture.defaultView,
        viewETag: "dv2",
        queryRev: tableFixture.defaultView.queryRev,
      },
    });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 30));
    });
    expect(windowCalls).toBe(1);

    unmount();
    cache.clear();
  });

  it("survives SecurityError on window.localStorage getter, failing getItem/setItem, and corrupt JSON", () => {
    const originalDesc = Object.getOwnPropertyDescriptor(window, "localStorage");
    try {
      Object.defineProperty(window, "localStorage", {
        configurable: true,
        get() {
          throw new DOMException("blocked", "SecurityError");
        },
      });
      const blocked = renderHook(() =>
        useViewSession(tableFixture, tableFixture.defaultView, tableFixture.fields, "name"),
      );
      expect(blocked.result.current.density).toBe("short");
      expect(blocked.result.current.frozenCount).toBe(1);
      act(() => {
        blocked.result.current.setDensity("medium");
        blocked.result.current.setFrozenCount(2);
      });
      expect(blocked.result.current.density).toBe("medium");
      expect(blocked.result.current.frozenCount).toBe(2);
      blocked.unmount();

      Object.defineProperty(window, "localStorage", {
        configurable: true,
        value: {
          getItem() {
            throw new DOMException("read denied", "SecurityError");
          },
          setItem() {
            throw new DOMException("quota exceeded", "QuotaExceededError");
          },
        },
      });
      const failingMethods = renderHook(() =>
        useViewSession(tableFixture, tableFixture.defaultView, tableFixture.fields, "name"),
      );
      expect(failingMethods.result.current.density).toBe("short");
      act(() => {
        failingMethods.result.current.setDensity("tall");
      });
      expect(failingMethods.result.current.density).toBe("tall");
      failingMethods.unmount();

      Object.defineProperty(window, "localStorage", {
        configurable: true,
        value: {
          getItem() {
            return "{corrupt-json";
          },
          setItem() {},
        },
      });
      const corrupt = renderHook(() =>
        useViewSession(tableFixture, tableFixture.defaultView, tableFixture.fields, "name"),
      );
      expect(corrupt.result.current.density).toBe("short");
      expect(corrupt.result.current.frozenCount).toBe(1);
      corrupt.unmount();
    } finally {
      if (originalDesc) {
        Object.defineProperty(window, "localStorage", originalDesc);
      }
    }
  });

  it("C2: deduplicates matchedRows by rowID across paginated window pages preserving first occurrence", async () => {
    vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
      const body = (options as { body: { fields: string[]; offset?: number } }).body;
      const offset = body.offset ?? 0;
      if (offset === 0) {
        return ok({
          tableID: tableFixture.id,
          viewID: tableFixture.defaultView.view.id,
          viewETag: tableFixture.defaultView.viewETag,
          queryRev: tableFixture.defaultView.queryRev,
          definitionETag: tableFixture.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(tableFixture, body.fields),
          items: [
            { rowID: "r1", etag: "e1", values: { name: "First" } },
            { rowID: "r2", etag: "e2", values: { name: "Second-Page1" } },
          ],
          total: 3,
          offset: 0,
          nextOffset: 2,
          hasMore: true,
        });
      }
      return ok({
        tableID: tableFixture.id,
        viewID: tableFixture.defaultView.view.id,
        viewETag: tableFixture.defaultView.viewETag,
        queryRev: tableFixture.defaultView.queryRev,
        definitionETag: tableFixture.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(tableFixture, body.fields),
        items: [
          { rowID: "r2", etag: "e2-dup", values: { name: "Second-Page2-Duplicate" } },
          { rowID: "r3", etag: "e3", values: { name: "Third" } },
        ],
        total: 3,
        offset: 2,
        hasMore: false,
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name"];
    const { result, unmount } = renderHook(
      () => useTableStore({ table: tableFixture, view: tableFixture.defaultView, fields, start: 0, end: 30, limit: 2 }),
      { wrapper },
    );

    await waitFor(() => expect(result.current.matchedRows.map((row) => row.rowID)).toEqual(["r1", "r2"]));
    await act(async () => {
      await result.current.skeleton.fetchNextPage();
    });
    await waitFor(() => expect(result.current.matchedRows.map((row) => row.rowID)).toEqual(["r1", "r2", "r3"]));
    expect(result.current.matchedRows[1]?.values.name).toBe("Second-Page1");

    unmount();
    cache.clear();
  });

  it("C3: retries refsOmitted backfill after an aborted or failed first readDetails attempt", async () => {
    let detailCalls = 0;
    vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
      const body = (options as { body: { fields: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: tableFixture.id,
          viewID: tableFixture.defaultView.view.id,
          viewETag: tableFixture.defaultView.viewETag,
          queryRev: tableFixture.defaultView.queryRev,
          definitionETag: tableFixture.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(tableFixture, body.fields),
          items: [{ rowID: "r1", etag: "e1", values: { name: "OmittedRefsRow" } }],
          refsOmitted: true,
          total: 1,
          offset: 0,
          hasMore: false,
        });
      }
      detailCalls += 1;
      if (detailCalls === 1) {
        throw new DOMException("aborted", "AbortError");
      }
      return ok({
        kind: "exact",
        tableID: tableFixture.id,
        definitionETag: tableFixture.definitionETag,
        fields: fieldHeaders(tableFixture, body.fields),
        refs: {
          attachments: {
            att_retry: {
              id: "att_retry",
              name: "recovered.png",
              ext: "png",
              mimeType: "image/png",
              size: 512,
              status: "success",
              kind: "image",
              url: "/files/att_retry",
              thumbUrl: "/files/att_retry?w=192",
            },
          },
        },
        items: [{ row: { rowID: "r1", etag: "e1", values: { name: "OmittedRefsRow" } } }],
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const { result, rerender, unmount } = renderHook(
      ({ enabled }: { enabled: boolean }) =>
        useTableStore({ table: tableFixture, view: tableFixture.defaultView, fields: ["name"], start: 0, end: 30, enabled }),
      { wrapper, initialProps: { enabled: true } },
    );

    await waitFor(() => expect(detailCalls).toBe(1));
    expect(result.current.refs.attachments?.att_retry).toBeUndefined();

    rerender({ enabled: false });
    rerender({ enabled: true });

    await waitFor(() => expect(result.current.refs.attachments?.att_retry?.name).toBe("recovered.png"));
    expect(detailCalls).toBe(2);

    unmount();
    cache.clear();
  });

  it("W2B2-1: hydrates rowHeight and frozenFieldID from backend view and persists updates via PATCH without touching queryRev", async () => {
    const patchSpy = vi.spyOn(client, "PATCH").mockResolvedValue(
      ok({
        status: "committed",
        committed: true,
        items: [{ action: "updateView", viewETag: "v2", status: "applied" }],
      }),
    );
    const viewWithPresentation = {
      ...tableFixture.defaultView,
      viewETag: "v1",
      queryRev: "q1",
      view: {
        ...tableFixture.defaultView.view,
        rowHeight: "medium" as const,
        frozenFieldID: "amount",
      },
    };

    const { result, unmount } = renderHook(() =>
      useViewSession(tableFixture, viewWithPresentation, tableFixture.fields, "name", { persist: true }),
    );

    expect(result.current.density).toBe("medium");
    expect(result.current.frozenCount).toBe(2);
    expect(result.current.frozenFieldID).toBe("amount");
    expect(result.current.queryRev).toBe("q1");

    act(() => {
      result.current.setDensity("tall");
    });
    expect(result.current.density).toBe("tall");
    expect(result.current.queryRev).toBe("q1");
    await waitFor(() =>
      expect(patchSpy).toHaveBeenCalledWith(
        "/api/v1/workspace/tables/{id}/views/{vid}",
        expect.objectContaining({
          body: { ifViewETag: "v1", rowHeight: "tall" },
        }),
      ),
    );

    act(() => {
      result.current.unfreezeAll();
    });
    await waitFor(() =>
      expect(patchSpy).toHaveBeenCalledWith(
        "/api/v1/workspace/tables/{id}/views/{vid}",
        expect.objectContaining({
          body: { ifViewETag: "v2", frozenFieldID: "" },
        }),
      ),
    );

    unmount();
  });

  it("M1: recovers from 409 etag_conflict by fetching latest viewETag, retrying once, advancing subsequent queued writes, and issuing zero row data requests", async () => {
    const patchCalls: Array<{ ifViewETag?: string; rowHeight?: string; frozenFieldID?: string | null }> = [];
    const postSpy = vi.spyOn(client, "POST");
    let firstConflictFired = false;

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: { ifViewETag?: string; rowHeight?: string; frozenFieldID?: string | null } }).body;
      patchCalls.push(body);
      if (!firstConflictFired && body.ifViewETag === "v1") {
        firstConflictFired = true;
        return {
          data: undefined,
          error: {
            code: "workspace.etag_conflict",
            message: "View has changed",
            data: { code: "etag_conflict", message: "View has changed", currentETag: "v2" },
          },
          response: new Response(
            JSON.stringify({
              code: "workspace.etag_conflict",
              message: "View has changed",
              data: { code: "etag_conflict", message: "View has changed", currentETag: "v2" },
            }),
            { status: 409, headers: { "content-type": "application/json" } },
          ),
        } as never;
      }
      if (body.ifViewETag === "v2") {
        return ok({
          status: "committed",
          committed: true,
          items: [{ action: "updateView", viewETag: "v3", status: "applied" }],
        });
      }
      if (body.ifViewETag === "v3") {
        return ok({
          status: "committed",
          committed: true,
          items: [{ action: "updateView", viewETag: "v4", status: "applied" }],
        });
      }
      throw new Error(`unexpected ifViewETag: ${String(body.ifViewETag)}`);
    });

    const getSpy = vi.spyOn(client, "GET").mockResolvedValue(
      ok({
        ...tableFixture.defaultView,
        viewETag: "v2",
        queryRev: "q1",
        view: {
          ...tableFixture.defaultView.view,
          rowHeight: "short",
        },
      }),
    );

    const syncEvents: Array<{ viewETag: string }> = [];
    const initialView = {
      ...tableFixture.defaultView,
      viewETag: "v1",
      queryRev: "q1",
    };

    const { result, unmount } = renderHook(() =>
      useViewSession(tableFixture, initialView, tableFixture.fields, "name", {
        persist: true,
        onViewSync: (event) => {
          syncEvents.push({ viewETag: event.viewETag });
        },
      }),
    );

    act(() => {
      result.current.setDensity("tall");
      result.current.freezeUpTo("amount");
    });

    await waitFor(() => expect(patchCalls).toHaveLength(3));
    expect(patchCalls[0]).toEqual({ ifViewETag: "v1", rowHeight: "tall" });
    expect(getSpy).toHaveBeenCalledWith(
      "/api/v1/workspace/tables/{id}/views/{vid}",
      expect.objectContaining({
        params: { path: { id: tableFixture.id, vid: initialView.view.id } },
      }),
    );
    expect(patchCalls[1]).toEqual({ ifViewETag: "v2", rowHeight: "tall" });
    expect(patchCalls[2]).toEqual({ ifViewETag: "v3", frozenFieldID: "amount" });
    expect(result.current.queryRev).toBe("q1");
    expect(result.current.persistConflict).toBe(false);
    expect(syncEvents.map((e) => e.viewETag)).toContain("v4");
    expect(postSpy).not.toHaveBeenCalled();

    unmount();
  });

  it("M1 edge: caps automatic conflict retry at 1, halts stale queued writes, sets persistConflict, and syncs server state", async () => {
    const patchCalls: Array<{ ifViewETag?: string }> = [];
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: { ifViewETag?: string } }).body;
      patchCalls.push(body);
      return {
        data: undefined,
        error: { code: "workspace.etag_conflict", message: "View has changed", data: { code: "etag_conflict", currentETag: "v2" } },
        response: new Response(
          JSON.stringify({ code: "workspace.etag_conflict", message: "View has changed", data: { code: "etag_conflict", currentETag: "v2" } }),
          { status: 409, headers: { "content-type": "application/json" } },
        ),
      } as never;
    });
    vi.spyOn(client, "GET").mockResolvedValue(
      ok({
        ...tableFixture.defaultView,
        viewETag: "v2",
        queryRev: "q1",
        view: {
          ...tableFixture.defaultView.view,
          rowHeight: "medium",
        },
      }),
    );

    const { result, unmount } = renderHook(() =>
      useViewSession(tableFixture, { ...tableFixture.defaultView, viewETag: "v1", queryRev: "q1" }, tableFixture.fields, "name", {
        persist: true,
      }),
    );

    act(() => {
      result.current.setDensity("tall");
      result.current.freezeUpTo("amount");
    });

    await waitFor(() => expect(result.current.persistConflict).toBe(true));
    expect(patchCalls).toHaveLength(2);
    expect(patchCalls[0].ifViewETag).toBe("v1");
    expect(patchCalls[1].ifViewETag).toBe("v2");
    expect(result.current.density).toBe("medium");

    unmount();
  });

  it("unfiltered single-phase window renders immediate edit on newly added sessionRow before reload", async () => {
    const newRow: Row = { rowID: "r_new", etag: "e1", values: {} };
    vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
      expect(path).toBe("/api/v1/workspace/tables/{id}/rows/window");
      const body = (options as { body: { fields: string[] } }).body;
      return ok({
        tableID: tableFixture.id,
        viewID: tableFixture.defaultView.view.id,
        viewETag: tableFixture.defaultView.viewETag,
        queryRev: tableFixture.defaultView.queryRev,
        definitionETag: tableFixture.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(tableFixture, body.fields),
        items: [
          { rowID: "r1", etag: "e0", values: { name: "Alpha" } },
          { rowID: "r_new", etag: "e1", values: {} },
        ],
        total: 2,
        offset: 0,
        hasMore: false,
      });
    });
    vi.spyOn(client, "PATCH").mockResolvedValue(
      ok({
        status: "committed",
        committed: true,
        items: [{ rowID: "r_new", etag: "e2", values: { name: "Delta Launch" } }],
      }),
    );

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name"];
    const nameField = tableFixture.fields.find((field) => field.id === "name")!;
    const sessionRows = [newRow];

    const { result, unmount } = renderHook(
      () => {
        const writes = useCellWrites(tableFixture.id);
        const store = useTableStore({
          table: tableFixture,
          view: tableFixture.defaultView,
          fields,
          start: 0,
          end: 30,
          sessionRows,
          writes,
        });
        return { writes, store };
      },
      { wrapper },
    );

    await waitFor(() => expect(result.current.store.singlePhase).toBe(true));
    await waitFor(() => expect(result.current.store.hydrated.has("r_new")).toBe(true));

    await act(async () => {
      const pending = result.current.writes.write(tableFixture.definitionETag, [
        { rowID: "r_new", field: nameField, original: undefined, value: "Delta Launch", draft: "Delta Launch" },
      ]);
      if (pending && "completion" in pending) {
        await pending.completion;
      }
    });

    expect(result.current.store.hydrated.get("r_new")?.values.name).toBe("Delta Launch");
    expect(result.current.store.rows.find((row) => row.rowID === "r_new")?.etag).toBe("e2");

    unmount();
    cache.clear();
  });

  it("filtered single-phase window renders immediate edit on newly added sessionRow excluded by filter", async () => {
    const newRow: Row = { rowID: "r_filtered", etag: "e1", values: {} };
    vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
      expect(path).toBe("/api/v1/workspace/tables/{id}/rows/window");
      const body = (options as { body: { fields: string[] } }).body;
      return ok({
        tableID: tableFixture.id,
        viewID: tableFixture.defaultView.view.id,
        viewETag: tableFixture.defaultView.viewETag,
        queryRev: tableFixture.defaultView.queryRev,
        definitionETag: tableFixture.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(tableFixture, body.fields),
        items: [{ rowID: "r1", etag: "e0", values: { name: "Matched Only" } }],
        total: 1,
        offset: 0,
        hasMore: false,
      });
    });
    vi.spyOn(client, "PATCH").mockResolvedValue(
      ok({
        status: "committed",
        committed: true,
        items: [{ rowID: "r_filtered", etag: "e2", values: { name: "Delta Launch" } }],
      }),
    );

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name"];
    const nameField = tableFixture.fields.find((field) => field.id === "name")!;
    const sessionRows = [newRow];

    const { result, unmount } = renderHook(
      () => {
        const writes = useCellWrites(tableFixture.id);
        const store = useTableStore({
          table: tableFixture,
          view: tableFixture.defaultView,
          fields,
          start: 0,
          end: 30,
          filter: { op: "eq", field: "name", value: "Matched Only" },
          sessionRows,
          writes,
        });
        return { writes, store };
      },
      { wrapper },
    );

    await waitFor(() => expect(result.current.store.singlePhase).toBe(true));
    expect(result.current.store.matchedRows.some((row) => row.rowID === "r_filtered")).toBe(false);
    expect(result.current.store.hydrated.has("r_filtered")).toBe(true);

    await act(async () => {
      const pending = result.current.writes.write(tableFixture.definitionETag, [
        { rowID: "r_filtered", field: nameField, original: undefined, value: "Delta Launch", draft: "Delta Launch" },
      ]);
      if (pending && "completion" in pending) {
        await pending.completion;
      }
    });

    expect(result.current.store.hydrated.get("r_filtered")?.values.name).toBe("Delta Launch");
    expect(result.current.store.rows.find((row) => row.rowID === "r_filtered")?.etag).toBe("e2");

    unmount();
    cache.clear();
  });

  it("single-phase window with >500 rows renders immediate edit on newly added sessionRow outside loaded page", async () => {
    const newRow: Row = { rowID: "r_501", etag: "e1", values: {} };
    const firstPageItems = Array.from({ length: 500 }, (_, index) => ({
      rowID: `r_${index + 1}`,
      etag: `e_${index + 1}`,
      values: { name: `Row ${index + 1}` },
    }));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
      expect(path).toBe("/api/v1/workspace/tables/{id}/rows/window");
      const body = (options as { body: { fields: string[] } }).body;
      return ok({
        tableID: tableFixture.id,
        viewID: tableFixture.defaultView.view.id,
        viewETag: tableFixture.defaultView.viewETag,
        queryRev: tableFixture.defaultView.queryRev,
        definitionETag: tableFixture.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(tableFixture, body.fields),
        items: firstPageItems,
        total: 501,
        offset: 0,
        nextOffset: 500,
        hasMore: true,
      });
    });
    vi.spyOn(client, "PATCH").mockResolvedValue(
      ok({
        status: "committed",
        committed: true,
        items: [{ rowID: "r_501", etag: "e2", values: { name: "Delta Launch" } }],
      }),
    );

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
    const fields = ["name"];
    const nameField = tableFixture.fields.find((field) => field.id === "name")!;
    const sessionRows = [newRow];

    const { result, unmount } = renderHook(
      () => {
        const writes = useCellWrites(tableFixture.id);
        const store = useTableStore({
          table: tableFixture,
          view: tableFixture.defaultView,
          fields,
          start: 0,
          end: 30,
          limit: 500,
          sessionRows,
          writes,
        });
        return { writes, store };
      },
      { wrapper },
    );

    await waitFor(() => expect(result.current.store.singlePhase).toBe(true));
    expect(result.current.store.matchedRows).toHaveLength(500);
    expect(result.current.store.matchedRows.some((row) => row.rowID === "r_501")).toBe(false);
    expect(result.current.store.hydrated.has("r_501")).toBe(true);

    await act(async () => {
      const pending = result.current.writes.write(tableFixture.definitionETag, [
        { rowID: "r_501", field: nameField, original: undefined, value: "Delta Launch", draft: "Delta Launch" },
      ]);
      if (pending && "completion" in pending) {
        await pending.completion;
      }
    });

    expect(result.current.store.hydrated.get("r_501")?.values.name).toBe("Delta Launch");
    expect(result.current.store.rows.find((row) => row.rowID === "r_501")?.etag).toBe("e2");

    unmount();
    cache.clear();
  });
});
