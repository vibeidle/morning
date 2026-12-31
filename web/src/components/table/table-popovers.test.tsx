// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { readAllWorkspaceDirectories } from "@/lib/workspace-listing";
import { RefsProvider } from "@/lib/workspace-refs";
import type { Row, Table } from "@/lib/workspace-rows";
import { wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { BoardView } from "./board-view";
import { computeSelectionStats } from "./grid";
import { FilterToolbar } from "@/components/workspace/view-controls";
import { useTableTools } from "@/components/workspace/definition";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const ok = (data: unknown) =>
  ({ data: { code: "ok", data }, response: new Response(JSON.stringify({ code: "ok", data })) }) as never;

describe("Wave 1B polish: selection aggregation, horizontal filter toolbar, board lane create, and >200 directory pagination", () => {
  it("computes numeric and non-numeric selection aggregation stats cleanly", () => {
    const fields = [
      rowField("fld_name", "Name", "text"),
      rowField("fld_amount", "Amount", "number"),
    ];
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { fld_name: "Alpha", fld_amount: 10 } },
      { rowID: "r2", etag: "e2", values: { fld_name: "", fld_amount: 25 } },
      { rowID: "r3", etag: "e3", values: { fld_name: "Gamma", fld_amount: 40 } },
    ];
    const hydrated = new Map(rows.map((r) => [r.rowID, r]));

    expect(
      computeSelectionStats({ top: 0, bottom: 0, left: 0, right: 0 }, rows, hydrated, fields),
    ).toBeUndefined();

    const numericOnly = computeSelectionStats(
      { top: 0, bottom: 2, left: 1, right: 1 },
      rows,
      hydrated,
      fields,
    );
    expect(numericOnly).toEqual({
      cellCount: 3,
      nonEmptyCount: 3,
      numericOnly: true,
      sum: 75,
      avg: 25,
      max: 40,
    });

    const textOnly = computeSelectionStats(
      { top: 0, bottom: 2, left: 0, right: 0 },
      rows,
      hydrated,
      fields,
    );
    expect(textOnly).toEqual({
      cellCount: 3,
      nonEmptyCount: 2,
      numericOnly: false,
    });
  });

  it("renders all active filter rules horizontally with match count and one-click clear", async () => {
    const user = userEvent.setup();
    const patched: Array<Record<string, unknown>> = [];
    const fields = [
      { ...rowField("fld_name", "Name", "text"), operators: ["contains", "eq"] },
      { ...rowField("fld_amount", "Amount", "number"), operators: ["gt", "lt"] },
    ];
    const table: Table = {
      ...tableFixture,
      id: "tbl_filter",
      fields,
      defaultView: {
        ...tableFixture.defaultView,
        view: {
          ...tableFixture.defaultView.view,
          fieldOrder: ["fld_name", "fld_amount"],
          filter: {
            op: "and",
            args: [
              { field: "fld_name", op: "contains", value: "Alpha" },
              { field: "fld_amount", op: "gt", value: 10 },
            ],
          },
        },
      },
    };

    function FilterHarness() {
      const tools = useTableTools(table, table.defaultView, false, async () => table, () => {});
      return (
        <FilterToolbar
          table={table}
          view={table.defaultView}
          tools={{
            ...tools,
            patchView: (patch) => {
              patched.push(patch as Record<string, unknown>);
            },
          }}
          totalCount={7}
        />
      );
    }

    render(<FilterHarness />);
    const trigger = screen.getByRole("button", { name: wt("Filter") });
    expect(trigger.querySelector("[data-filter-active-count]")?.textContent).toBe("2");

    await user.click(trigger);
    const popover = await screen.findByRole("dialog", { name: wt("Filter") });
    expect(popover.querySelectorAll("[data-filter-rule-row]")).toHaveLength(2);
    expect(popover.querySelector("[data-filter-match-count]")?.textContent).toContain("7");

    await user.click(within(popover).getByRole("button", { name: wt("ClearAll") }));
    expect(patched).toEqual([{ filter: null }]);
  });

  it("renders BoardView lane + New card button with prefilled group value and 2-line text summary", async () => {
    const user = userEvent.setup();
    const onCreateInLane = vi.fn();
    const statusField = {
      ...rowField("fld_status", "Status", "select"),
      config: {
        options: [
          { id: "opt_todo", name: "Todo", color: "blue" },
          { id: "opt_done", name: "Done", color: "green" },
        ],
      },
    };
    const fields = [
      { ...rowField("fld_title", "Title", "text"), primary: true },
      statusField,
      rowField("fld_summary", "Summary", "text"),
    ];
    const table: Table = {
      ...tableFixture,
      id: "tbl_board_lane",
      primary: "fld_title",
      fields,
      defaultView: {
        ...tableFixture.defaultView,
        view: {
          ...tableFixture.defaultView.view,
          layout: "board",
          groupByFieldID: "fld_status",
          fieldOrder: ["fld_title", "fld_status", "fld_summary"],
        },
      },
    };
    const rows: Row[] = [
      {
        rowID: "r_card",
        etag: "e_card",
        values: {
          fld_title: "Launch Wave 1B",
          fld_status: "opt_todo",
          fld_summary: "Concise card summary for kanban preview",
        },
      },
    ];

    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body: { aggregate?: unknown[] } }).body;
      if (String(path).includes("/rows/query") && body.aggregate) {
        return ok({
          kind: "aggregate",
          items: [{ group: { fld_status: "opt_todo" }, count: 1 }],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fields.map((f) => ({ id: f.id, name: f.name, kind: f.kind })),
        items: rows,
        total: 1,
        offset: 0,
        hasMore: false,
      });
    });

    const onTotalCountChange = vi.fn();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <BoardView
          table={table}
          view={table.defaultView}
          readOnly={false}
          onOpenRow={() => {}}
          onCreateInLane={onCreateInLane}
          onTotalCountChange={onTotalCountChange}
        />
      </QueryClientProvider>,
    );

    const todoLane = await screen.findByRole("region", { name: "Todo" });
    expect(await within(todoLane).findByText("Concise card summary for kanban preview")).toBeTruthy();
    await waitFor(() => expect(onTotalCountChange).toHaveBeenCalledWith(1));

    await user.click(within(todoLane).getByRole("button", { name: `${wt("BoardAddCard")} · Todo` }));
    expect(onCreateInLane).toHaveBeenCalledWith({ fld_status: "opt_todo" });
  });

  it("M7 + M8: resolves saved relation filter titles from refs.rows[rowID] and flushes pending filter edits on immediate Close", async () => {
    const user = userEvent.setup();
    const patched: Array<Record<string, unknown>> = [];
    const managerField = {
      ...rowField("fld_manager", "Manager", "relation"),
      operators: ["eq"],
      config: { table: "tbl_people" },
    };
    const amountField = {
      ...rowField("fld_amount", "Amount", "number"),
      operators: ["gte", "eq"],
    };
    const table: Table = {
      ...tableFixture,
      id: "tbl_teams",
      fields: [managerField, amountField],
      defaultView: {
        ...tableFixture.defaultView,
        view: {
          ...tableFixture.defaultView.view,
          fieldOrder: ["fld_manager", "fld_amount"],
          filter: {
            op: "and",
            args: [
              { field: "fld_manager", op: "eq", value: "row_tom" },
              { field: "fld_amount", op: "gte", value: 6 },
            ],
          },
        },
      },
    };

    function RelationFlushHarness() {
      const tools = useTableTools(table, table.defaultView, false, async () => table, () => {});
      return (
        <RefsProvider refs={{ rows: { row_tom: { tableID: "tbl_people", title: "Tom" } } }}>
          <FilterToolbar
            table={table}
            view={table.defaultView}
            tools={{
              ...tools,
              patchView: (patch) => {
                patched.push(patch as Record<string, unknown>);
              },
            }}
            totalCount={2}
          />
        </RefsProvider>
      );
    }

    render(<RelationFlushHarness />);
    await user.click(screen.getByRole("button", { name: wt("Filter") }));
    const popover = await screen.findByRole("dialog", { name: wt("Filter") });
    expect(within(popover).getByRole("button", { name: wt("Value") }).textContent).toContain("Tom");
    expect(popover.textContent).not.toContain("row_tom");

    const numInput = within(popover).getByDisplayValue("6");
    await user.clear(numInput);
    await user.type(numInput, "9");
    await user.click(within(popover).getByRole("button", { name: wt("Close") }));

    expect(patched).toHaveLength(1);
    expect(patched[0]).toEqual({
      filter: {
        op: "and",
        args: [
          { field: "fld_manager", op: "eq", value: "row_tom" },
          { field: "fld_amount", op: "gte", value: 9 },
        ],
      },
    });
  });

  it("paginates readAllWorkspaceDirectories past 200 directories without dropping top-level folders", async () => {
    const page1 = Array.from({ length: 200 }, (_, i) => ({
      nodeID: `dir_${i + 1}`,
      parentID: "dir_1",
      path: `/Subtree/Child-${i + 1}`,
      name: `Child-${i + 1}`,
      kind: "directory",
    }));
    const page2 = [
      {
        nodeID: "dir_top_late",
        parentID: "root_1",
        path: "/TopFolder",
        name: "TopFolder",
        kind: "directory",
      },
    ];
    const seenAfter: Array<string | undefined> = [];
    vi.spyOn(client, "GET").mockImplementation(async (_path, options) => {
      const after = (options as { params?: { query?: { after?: string } } }).params?.query?.after;
      seenAfter.push(after);
      return ok(after ? page2 : page1);
    });

    const all = await readAllWorkspaceDirectories();
    expect(seenAfter).toEqual([undefined, "dir_200"]);
    expect(all).toHaveLength(201);
    expect(all.some((item) => item.path === "/TopFolder")).toBe(true);
  });

  it("R3-M3: queues final valid filter edit made while previous filter PATCH is in flight and commits it after close (both Close button and outside click)", async () => {
    for (const dismissMode of ["close-button", "outside-click"] as const) {
      cleanup();
      const user = userEvent.setup();
      const amountField = {
        ...rowField("fld_amount", "Amount", "number"),
        operators: ["gte", "eq"],
      };
      const initialTable: Table = {
        ...tableFixture,
        id: "tbl_m3_filter",
        fields: [amountField],
        defaultView: {
          ...tableFixture.defaultView,
          viewETag: "v1",
          view: {
            ...tableFixture.defaultView.view,
            fieldOrder: ["fld_amount"],
            filter: { field: "fld_amount", op: "gte", value: 6 },
          },
        },
      };

      let viewETagSeq = 1;
      let releaseFirstPatch!: () => void;
      const firstPatchGate = new Promise<void>((resolve) => {
        releaseFirstPatch = resolve;
      });
      const patchHistory: Array<{ ifViewETag: string; filter: unknown }> = [];
      let currentView = structuredClone(initialTable.defaultView);

      vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
        const body = (options as { body: { ifViewETag?: string; filter?: unknown; requestID?: string } }).body;
        const callIndex = patchHistory.length;
        patchHistory.push({ ifViewETag: String(body.ifViewETag ?? ""), filter: structuredClone(body.filter) });
        if (callIndex === 0) {
          await firstPatchGate;
        }
        viewETagSeq++;
        const nextETag = `v${viewETagSeq}`;
        currentView = {
          ...currentView,
          viewETag: nextETag,
          view: {
            ...currentView.view,
            filter: body.filter as Table["defaultView"]["view"]["filter"],
          },
        };
        return ok({
          requestID: String(body.requestID ?? "req_m3"),
          status: "committed",
          committed: true,
          items: [{ nodeID: initialTable.id, viewID: currentView.view.id, action: "updateView", status: "applied", viewETag: nextETag }],
        });
      });

      function BusyFilterHarness() {
        const [table, setTable] = useState(initialTable);
        const tools = useTableTools(
          table,
          table.defaultView,
          false,
          async () => {
            const nextTable: Table = { ...table, defaultView: structuredClone(currentView) };
            setTable(nextTable);
            return nextTable;
          },
          () => {},
        );
        return (
          <div>
            <button type="button" data-testid="outside-target">
              Outside
            </button>
            <FilterToolbar table={table} view={table.defaultView} tools={tools} totalCount={2} />
          </div>
        );
      }

      render(<BusyFilterHarness />);
      await user.click(screen.getByRole("button", { name: wt("Filter") }));
      const popover = await screen.findByRole("dialog", { name: wt("Filter") });
      const numInput = within(popover).getByDisplayValue("6");

      await user.clear(numInput);
      await user.type(numInput, "5");
      await waitFor(() => expect(patchHistory).toHaveLength(1));

      await user.clear(numInput);
      await user.type(numInput, "7");
      if (dismissMode === "close-button") {
        await user.click(within(popover).getByRole("button", { name: wt("Close") }));
      } else {
        await user.pointer({ keys: "[MouseLeft]", target: screen.getByTestId("outside-target") });
      }
      await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("Filter") })).toBeNull());

      releaseFirstPatch();

      await waitFor(() => expect(patchHistory).toHaveLength(2));
      expect(patchHistory[0]).toEqual({
        ifViewETag: "v1",
        filter: { field: "fld_amount", op: "gte", value: 5 },
      });
      expect(patchHistory[1]).toEqual({
        ifViewETag: "v2",
        filter: { field: "fld_amount", op: "gte", value: 7 },
      });
      expect(currentView.view.filter).toEqual({ field: "fld_amount", op: "gte", value: 7 });

      await waitFor(() =>
        expect((screen.getByRole("button", { name: wt("Filter") }) as HTMLButtonElement).disabled).toBe(false),
      );
      await user.click(screen.getByRole("button", { name: wt("Filter") }));
      const reopened = await screen.findByRole("dialog", { name: wt("Filter") });
      expect(within(reopened).getByDisplayValue("7")).toBeTruthy();

      vi.restoreAllMocks();
    }
  });
});
