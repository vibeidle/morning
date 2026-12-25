import type { ReactNode } from "react";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { DocumentEditor } from "@/components/workspace/document";
import { ApiError, client } from "@/lib/api";
import type { FieldInfo, Row, Table, Update } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { TableCoreGrid } from "./grid";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

type PatchBody = {
  ifDefinitionETag?: string;
  updates: Update[];
};

function setupShortcutsGrid(options?: {
  initialRows?: Row[];
  extraFields?: FieldInfo[];
  conflictOnPatchNumber?: number;
  onPatch?: (patchNumber: number, body: PatchBody) => Promise<ReturnType<typeof ok> | undefined> | ReturnType<typeof ok> | undefined;
  preview?: boolean;
  wrapGrid?: (grid: ReactNode) => ReactNode;
  beforeGrid?: ReactNode;
}) {
  const table: Table = structuredClone(tableFixture);
  if (options?.extraFields) {
    table.fields.push(...options.extraFields);
    table.defaultView.view.fieldOrder.push(...options.extraFields.map((field) => field.id));
  }
  const rows: Row[] = structuredClone(
    options?.initialRows ?? [
      { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
      { rowID: "r2", etag: "e2", values: { name: "Arrival", amount: 20, score: 0.8 } },
      { rowID: "r3", etag: "e3", values: { name: "Blade", amount: 30, score: 0.9 } },
    ],
  );
  const patches: PatchBody[] = [];
  const deletions: unknown[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (path, rawOptions) => {
    const params = (rawOptions as { params?: { path?: { rid?: string } } })?.params?.path;
    if (String(path).includes("/rows/{rid}") && params?.rid) {
      const found = rows.find((row) => row.rowID === params.rid);
      if (found) {
        return ok({
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, table.fields.map((field) => field.id)),
          row: { ...found, values: { ...found.values } },
        });
      }
    }
    return ok(table);
  });

  vi.spyOn(client, "POST").mockImplementation(async (path, rawOptions) => {
    const body = (rawOptions as { body: { rows?: unknown[]; fields?: string[]; aggregate?: unknown[] } }).body;
    if (String(path).endsWith("/rows/delete")) {
      const targets = (body.rows ?? []) as Array<{ row: string; etag: string }>;
      deletions.push(targets);
      for (const target of targets) {
        const idx = rows.findIndex((row) => row.rowID === target.row);
        if (idx >= 0) rows.splice(idx, 1);
      }
      return ok({ status: "committed", items: [] });
    }
    if (body.aggregate) {
      return ok({
        kind: "aggregate",
        items: [{ total: rows.length }],
        pagination: { has_more_before: false, has_more_after: false },
      });
    }
    if (path === "/api/v1/workspace/tables/{id}/rows/window") {
      return ok({
        tableID: table.id,
        viewID: table.defaultView.view.id,
        viewETag: table.defaultView.viewETag,
        queryRev: table.defaultView.queryRev,
        definitionETag: table.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(table, body.fields ?? []),
        items: rows.map((row) => ({
          rowID: row.rowID,
          etag: row.etag,
          values: Object.fromEntries(Object.entries(row.values).filter(([key]) => (body.fields ?? []).includes(key))),
        })),
        total: rows.length,
        offset: 0,
        hasMore: false,
      });
    }
    if (Array.isArray(body.rows)) {
      const requested = body.rows as string[];
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: requested
          .map((id) => rows.find((row) => row.rowID === id))
          .filter((row): row is Row => Boolean(row))
          .map((row) => ({
            row: {
              rowID: row.rowID,
              etag: row.etag,
              values: Object.fromEntries(Object.entries(row.values).filter(([key]) => (body.fields ?? []).includes(key))),
            },
          })),
      });
    }
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: table.defaultView.view.id,
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      fields: fieldHeaders(table, body.fields ?? []),
      items: rows.map((row) => ({
        rowID: row.rowID,
        etag: row.etag,
        values: Object.fromEntries(Object.entries(row.values).filter(([key]) => (body.fields ?? []).includes(key))),
      })),
      total: rows.length,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  vi.spyOn(client, "PATCH").mockImplementation(async (_path, rawOptions) => {
    const body = (rawOptions as { body: PatchBody }).body;
    patches.push(structuredClone(body));
    const custom = await options?.onPatch?.(patches.length, body);
    if (custom !== undefined) return custom;
    if (options?.conflictOnPatchNumber && patches.length === options.conflictOnPatchNumber) {
      const firstUpdate = body.updates[0];
      return ok({
        status: "failed",
        requestID: `req_conflict_${patches.length}`,
        error: {
          code: "cell_conflict",
          message: "Changed elsewhere",
          rowID: firstUpdate?.row,
          current: { name: "RemoteWinner" },
        },
        items: [],
      });
    }
    for (const update of body.updates) {
      const row = rows.find((item) => item.rowID === update.row);
      if (!row) continue;
      for (const [fieldID, val] of Object.entries(update.set ?? {})) {
        row.values[fieldID] = val;
      }
      for (const fieldID of update.unset ?? []) {
        delete row.values[fieldID];
      }
      row.etag = `${row.etag}-next`;
    }
    return ok({
      status: "committed",
      items: body.updates.map((update) => {
        const row = rows.find((item) => item.rowID === update.row);
        return { rowID: update.row, etag: row?.etag, values: row ? { ...row.values } : {} };
      }),
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const grid = <TableCoreGrid node={gridNode} preview={options?.preview} />;
  const view = render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        {options?.beforeGrid}
        {options?.wrapGrid ? options.wrapGrid(grid) : grid}
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  return { table, rows, patches, deletions, cache, ...view };
}

beforeEach(() => {
  window.localStorage.clear();
  chooseLocale("en");
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 960,
    height: 600,
    top: 0,
    left: 0,
    right: 960,
    bottom: 600,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  chooseLocale("");
});

describe("Table shortcuts and macOS WKWebView Edit menu compatibility", () => {
  it("handles DOM copy, cut, and select events on the selection proxy without keydown (macOS WKWebView Edit menu)", async () => {
    const user = userEvent.setup();
    const { rows, patches, cache } = setupShortcutsGrid();
    const cell = await screen.findByRole("gridcell", { name: "Name · r1" });
    await user.click(cell);
    await user.keyboard("{Shift>}{ArrowRight}{/Shift}");

    const proxy = screen.getByTestId<HTMLTextAreaElement>("grid-ime-proxy");
    expect(proxy.value.length).toBeGreaterThanOrEqual(2);
    expect(proxy.selectionStart).toBe(0);
    expect(proxy.selectionEnd).toBe(1);

    const copiedData: Record<string, string> = {};
    const copyEvent = new Event("copy", { bubbles: true, cancelable: true }) as unknown as ClipboardEvent;
    Object.defineProperty(copyEvent, "clipboardData", {
      value: {
        setData: (type: string, data: string) => {
          copiedData[type] = data;
        },
      },
    });
    fireEvent(proxy, copyEvent);
    expect(copyEvent.defaultPrevented).toBe(true);
    expect(copiedData["text/plain"]).toBe("Dune\t15");
    expect(patches).toHaveLength(0);

    const cutData: Record<string, string> = {};
    const cutEvent = new Event("cut", { bubbles: true, cancelable: true }) as unknown as ClipboardEvent;
    Object.defineProperty(cutEvent, "clipboardData", {
      value: {
        setData: (type: string, data: string) => {
          cutData[type] = data;
        },
      },
    });
    fireEvent(proxy, cutEvent);
    expect(cutEvent.defaultPrevented).toBe(true);
    expect(cutData["text/plain"]).toBe("Dune\t15");
    await waitFor(() => expect(patches).toHaveLength(1));
    expect(rows[0].values).toEqual({ score: 0.5 });

    proxy.setSelectionRange(0, proxy.value.length);
    fireEvent.select(proxy);
    await waitFor(() => expect(screen.getByText(/3 records · 3 selected/)).toBeTruthy());
    cache.clear();
  });

  it("opens and focuses the table search input on Cmd+F without clicking any cell first", async () => {
    const { cache } = setupShortcutsGrid();
    await screen.findByRole("gridcell", { name: "Name · r1" });
    expect(screen.queryByRole("textbox", { name: wt("SearchTable") })).toBeNull();

    fireEvent.keyDown(window, { key: "f", metaKey: true });

    const searchInput = await screen.findByRole<HTMLInputElement>("textbox", { name: wt("SearchTable") });
    await waitFor(() => expect(document.activeElement).toBe(searchInput));
    cache.clear();
  });

  it("opens row details with Space on a non-primary text or number column while keeping checkbox toggle", async () => {
    const user = userEvent.setup();
    const { rows, cache } = setupShortcutsGrid({
      initialRows: [
        { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5, done: false } },
      ],
      extraFields: [
        { ...tableFixture.fields[0], id: "done", name: "Done", kind: "checkbox", writable: true, sortable: false, operators: ["eq"], config: {} },
      ],
    });
    const amountCell = await screen.findByRole("gridcell", { name: "Amount · r1" });
    await user.click(amountCell);
    await user.keyboard(" ");
    expect(await screen.findByRole("region", { name: wt("Details") })).toBeTruthy();

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());

    const doneCell = screen.getByRole("gridcell", { name: "Done · r1" });
    await user.click(doneCell);
    await waitFor(() => expect(rows[0].values.done).toBe(true));
    await user.keyboard(" ");
    await waitFor(() => expect(rows[0].values.done).toBe(false));
    expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull();
    cache.clear();
  });

  it("opens batch row delete confirmation on Cmd+Backspace for full-row selection while plain Backspace only clears cells", async () => {
    const user = userEvent.setup();
    const { rows, deletions, cache } = setupShortcutsGrid();
    await screen.findByRole("gridcell", { name: "Name · r1" });
    const gutters = Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));

    fireEvent.pointerDown(gutters[0], { button: 0, buttons: 1, clientY: 44 });
    fireEvent.pointerUp(window, { button: 0, clientY: 44 });
    fireEvent.pointerDown(gutters[1], { button: 0, buttons: 1, shiftKey: true, clientY: 78 });
    fireEvent.pointerUp(window, { button: 0, clientY: 78 });

    const proxy = screen.getByTestId("grid-ime-proxy");
    fireEvent.keyDown(proxy, { key: "Backspace", metaKey: true });

    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByText("Delete 2 rows?", { exact: true })).toBeTruthy();
    await user.click(dialog.getByRole("button", { name: wt("Cancel") }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(deletions).toHaveLength(0);

    await user.click(screen.getByRole("gridcell", { name: "Amount · r1" }));
    fireEvent.keyDown(proxy, { key: "Backspace" });
    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() => expect(rows[0].values.amount).toBeUndefined());
    expect(rows).toHaveLength(3);
    cache.clear();
  });

  it("undoes and redoes single-cell edits and multi-cell pastes via Cmd+Z / Cmd+Shift+Z and native beforeinput, and surfaces conflict without overwriting", async () => {
    const user = userEvent.setup();
    const { rows, patches, cache } = setupShortcutsGrid();
    const nameCell = await screen.findByRole("gridcell", { name: "Name · r1" });
    await user.dblClick(nameCell);
    const editor = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor);
    await user.type(editor, "Dune Revised{Enter}");
    await waitFor(() => expect(rows[0].values.name).toBe("Dune Revised"));

    fireEvent.keyDown(window, { key: "z", metaKey: true });
    await waitFor(() => expect(rows[0].values.name).toBe("Dune"));
    expect(patches.at(-1)?.updates).toEqual([{ row: "r1", set: { name: "Dune" }, expect: { name: "Dune Revised" } }]);

    const proxy = screen.getByTestId("grid-ime-proxy");
    const redoBeforeInput = new InputEvent("beforeinput", { inputType: "historyRedo", bubbles: true, cancelable: true });
    fireEvent(proxy, redoBeforeInput);
    expect(redoBeforeInput.defaultPrevented).toBe(true);
    await waitFor(() => expect(rows[0].values.name).toBe("Dune Revised"));
    expect(patches.at(-1)?.updates).toEqual([{ row: "r1", set: { name: "Dune Revised" }, expect: { name: "Dune" } }]);

    await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
    fireEvent.paste(proxy, { clipboardData: { getData: () => "Alpha\t101\nBeta\t202" } });
    await waitFor(() => expect(rows[0].values.name).toBe("Alpha"));
    expect(rows[1].values.name).toBe("Beta");
    expect(rows[0].values.amount).toBe(101);
    expect(rows[1].values.amount).toBe(202);

    fireEvent.keyDown(window, { key: "z", metaKey: true });
    await waitFor(() => expect(rows[0].values.name).toBe("Dune Revised"));
    expect(rows[1].values.name).toBe("Arrival");
    expect(rows[0].values.amount).toBe(15);
    expect(rows[1].values.amount).toBe(20);

    fireEvent.keyDown(window, { key: "z", metaKey: true, shiftKey: true });
    await waitFor(() => expect(rows[0].values.name).toBe("Alpha"));
    expect(rows[1].values.name).toBe("Beta");
    cache.clear();
  });

  it("shows conflict UI instead of silently overwriting when undo hits an optimistic concurrency conflict", async () => {
    const user = userEvent.setup();
    const { rows, cache } = setupShortcutsGrid({ conflictOnPatchNumber: 2 });
    const nameCell = await screen.findByRole("gridcell", { name: "Name · r1" });
    await user.dblClick(nameCell);
    const editor = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor);
    await user.type(editor, "LocalEdit{Enter}");
    await waitFor(() => expect(rows[0].values.name).toBe("LocalEdit"));

    fireEvent.keyDown(window, { key: "z", metaKey: true });

    const conflictDialog = await screen.findByRole("dialog", { name: wt("WriteStatus") });
    expect(within(conflictDialog).getByText("RemoteWinner")).toBeTruthy();
    expect(rows[0].values.name).toBe("LocalEdit");
    cache.clear();
  });

  it("selects all loaded rows on Cmd+A without clicking a cell first and keeps IME composition free of sentinel characters", async () => {
    const user = userEvent.setup();
    const { rows, cache } = setupShortcutsGrid();
    await screen.findByRole("gridcell", { name: "Name · r1" });

    fireEvent.keyDown(window, { key: "a", metaKey: true });
    await waitFor(() => expect(screen.getByText(/3 records · 3 selected/)).toBeTruthy());

    await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
    const proxy = screen.getByTestId<HTMLTextAreaElement>("grid-ime-proxy");
    expect(proxy.value.length).toBeGreaterThanOrEqual(2);
    fireEvent.compositionStart(proxy);
    expect(proxy.value).toBe("");
    fireEvent.compositionEnd(proxy, { data: "中文输入" });
    const editor = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Name" });
    expect(editor.value).toBe("中文输入");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(rows[1].values.name).toBe("中文输入"));
    cache.clear();
  });

  it("undoes and redoes checkbox toggle, fillDown, and clear via Ctrl+Z and Ctrl+Y", async () => {
    const user = userEvent.setup();
    const { rows, cache } = setupShortcutsGrid({
      initialRows: [
        { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, score: 0.5, done: false } },
        { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 20, score: 0.8, done: false } },
      ],
      extraFields: [
        { ...tableFixture.fields[0], id: "done", name: "Done", kind: "checkbox", writable: true, sortable: false, operators: ["eq"], config: {} },
      ],
    });
    const doneCell = await screen.findByRole("gridcell", { name: "Done · r1" });
    await user.click(doneCell);
    await waitFor(() => expect(rows[0].values.done).toBe(true));

    fireEvent.keyDown(window, { key: "z", ctrlKey: true });
    await waitFor(() => expect(rows[0].values.done).toBe(false));

    fireEvent.keyDown(window, { key: "y", ctrlKey: true });
    await waitFor(() => expect(rows[0].values.done).toBe(true));

    await user.click(screen.getByRole("gridcell", { name: "Amount · r1" }));
    await user.keyboard("{Shift>}{ArrowDown}{/Shift}{Control>}d{/Control}");
    await waitFor(() => expect(rows[1].values.amount).toBe(10));

    fireEvent.keyDown(window, { key: "z", ctrlKey: true });
    await waitFor(() => expect(rows[1].values.amount).toBe(20));

    await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
    await user.keyboard("{Delete}");
    await waitFor(() => expect(rows[0].values.name).toBeUndefined());

    fireEvent.keyDown(window, { key: "z", ctrlKey: true });
    await waitFor(() => expect(rows[0].values.name).toBe("Alpha"));
    cache.clear();
  });

  it("does not intercept window Cmd+A or Cmd+F when rendered as a preview table", async () => {
    const { cache } = setupShortcutsGrid({
      preview: true,
      beforeGrid: <button type="button">Outside preview button</button>,
    });
    await screen.findByRole("gridcell", { name: "Name · r1" });
    const outsideButton = screen.getByRole("button", { name: "Outside preview button" });
    outsideButton.focus();

    const cmdA = new KeyboardEvent("keydown", { key: "a", code: "KeyA", metaKey: true, bubbles: true, cancelable: true });
    outsideButton.dispatchEvent(cmdA);
    expect(cmdA.defaultPrevented).toBe(false);
    expect(document.activeElement).toBe(outsideButton);
    expect(screen.queryByText(/3 selected/)).toBeNull();

    const cmdF = new KeyboardEvent("keydown", { key: "f", code: "KeyF", metaKey: true, bubbles: true, cancelable: true });
    outsideButton.dispatchEvent(cmdF);
    expect(cmdF.defaultPrevented).toBe(false);
    expect(document.activeElement).toBe(outsideButton);
    expect(screen.queryByRole("textbox", { name: wt("SearchTable") })).toBeNull();
    cache.clear();
  });

  it("does not open document find bar when pressing Cmd+F inside a beside table alongside DocumentEditor", async () => {
    const user = userEvent.setup();
    const { container, cache } = setupShortcutsGrid({
      beforeGrid: (
        <DocumentEditor
          initial={{ id: "doc1", path: "/notes.md", kind: "file", content: "Alpha note body", etag: "doc-e1" }}
          navigate={() => {}}
          renderHeader={() => null}
        />
      ),
      wrapGrid: (grid) => <aside data-table-beside="">{grid}</aside>,
    });

    const cell = await screen.findByRole("gridcell", { name: "Name · r1" });
    await user.click(cell);
    const proxy = screen.getByTestId("grid-ime-proxy");
    fireEvent.keyDown(proxy, { key: "f", code: "KeyF", metaKey: true });

    expect(await screen.findByRole("textbox", { name: wt("SearchTable") })).toBeTruthy();
    expect(container.querySelector("[data-document-find-bar]")).toBeNull();

    fireEvent.keyDown(screen.getByRole("textbox", { name: wt("SearchTable") }), { key: "Escape" });
    const addBtn = screen.getByRole("button", { name: wt("AddRecord") });
    addBtn.focus();
    fireEvent.keyDown(addBtn, { key: "f", code: "KeyF", metaKey: true });
    expect(await screen.findByRole("textbox", { name: wt("SearchTable") })).toBeTruthy();
    expect(container.querySelector("[data-document-find-bar]")).toBeNull();
    cache.clear();
  });

  it("discards permanently failed history batches (404 / row_not_found) so earlier valid undo steps are not deadlocked", async () => {
    const user = userEvent.setup();
    const { rows, cache } = setupShortcutsGrid({
      onPatch: (patchNumber) => {
        if (patchNumber === 3) {
          throw new ApiError(404, "Row not found", "req-404", { code: "row_not_found", message: "Row not found" });
        }
        return undefined;
      },
    });

    await user.dblClick(await screen.findByRole("gridcell", { name: "Name · r1" }));
    const editor1 = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor1);
    await user.type(editor1, "Dune First{Enter}");
    await waitFor(() => expect(rows[0].values.name).toBe("Dune First"));

    await user.dblClick(screen.getByRole("gridcell", { name: "Name · r2" }));
    const editor2 = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor2);
    await user.type(editor2, "Arrival Second{Enter}");
    await waitFor(() => expect(rows[1].values.name).toBe("Arrival Second"));

    fireEvent.keyDown(window, { key: "z", metaKey: true });
    await waitFor(() => expect(rows[1].values.name).toBe("Arrival Second"));

    fireEvent.keyDown(window, { key: "z", metaKey: true });
    await waitFor(() => expect(rows[0].values.name).toBe("Dune"));
    cache.clear();
  });

  it("removes the exact undone batch and pushes onto the live redo stack when another cell write commits while undo is in flight", async () => {
    const user = userEvent.setup();
    let releaseUndo!: () => void;
    let undoStarted!: () => void;
    const undoStartedPromise = new Promise<void>((resolve) => {
      undoStarted = resolve;
    });

    const { rows, cache } = setupShortcutsGrid({
      onPatch: async (patchNumber) => {
        if (patchNumber === 2) {
          undoStarted();
          await new Promise<void>((resolve) => {
            releaseUndo = resolve;
          });
        }
        return undefined;
      },
    });

    await user.dblClick(await screen.findByRole("gridcell", { name: "Name · r1" }));
    const editor1 = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor1);
    await user.type(editor1, "Dune One{Enter}");
    await waitFor(() => expect(rows[0].values.name).toBe("Dune One"));

    fireEvent.keyDown(window, { key: "z", metaKey: true });
    await undoStartedPromise;

    await user.dblClick(screen.getByRole("gridcell", { name: "Name · r2" }));
    const editor2 = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor2);
    await user.type(editor2, "Arrival Two{Enter}");
    await waitFor(() => expect(rows[1].values.name).toBe("Arrival Two"));

    releaseUndo();
    await waitFor(() => expect(rows[0].values.name).toBe("Dune"));

    fireEvent.keyDown(window, { key: "z", metaKey: true });
    await waitFor(() => expect(rows[1].values.name).toBe("Arrival"));
    expect(rows[0].values.name).toBe("Dune");

    fireEvent.keyDown(window, { key: "z", metaKey: true, shiftKey: true });
    await waitFor(() => expect(rows[1].values.name).toBe("Arrival Two"));
    fireEvent.keyDown(window, { key: "z", metaKey: true, shiftKey: true });
    await waitFor(() => expect(rows[0].values.name).toBe("Dune One"));
    cache.clear();
  });

  it("ignores global Cmd+A and Cmd+Z on the main table when focus is inside a beside table overlay", async () => {
    const user = userEvent.setup();
    const { rows, cache } = setupShortcutsGrid({
      beforeGrid: (
        <div data-table-beside="">
          <button type="button">Beside toolbar button</button>
        </div>
      ),
    });

    await user.dblClick(await screen.findByRole("gridcell", { name: "Name · r1" }));
    const editor1 = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(editor1);
    await user.type(editor1, "Main Changed{Enter}");
    await waitFor(() => expect(rows[0].values.name).toBe("Main Changed"));

    const besideButton = screen.getByRole("button", { name: "Beside toolbar button" });
    besideButton.focus();

    const selectAllEvent = new KeyboardEvent("keydown", { key: "a", metaKey: true, bubbles: true, cancelable: true });
    besideButton.dispatchEvent(selectAllEvent);
    expect(selectAllEvent.defaultPrevented).toBe(false);

    const undoEvent = new KeyboardEvent("keydown", { key: "z", metaKey: true, bubbles: true, cancelable: true });
    besideButton.dispatchEvent(undoEvent);
    expect(undoEvent.defaultPrevented).toBe(false);
    expect(rows[0].values.name).toBe("Main Changed");
    cache.clear();
  });
});
