import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import * as fileUpload from "@/lib/file-upload";
import type { Row, Table } from "@/lib/workspace-rows";
import { filesText } from "@/locales/files";
import { chooseLocale } from "@/locales/locale-state";
import { fieldTerm, shellText as viewText, tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { AttachmentCellChips } from "./attachment-cell";
import { TableCoreGrid } from "./grid";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function makeAttachmentTable(): Table {
  const base = structuredClone(tableFixture);
  return {
    ...base,
    fields: [
      base.fields[0],
      base.fields[1],
      {
        ...base.fields[0],
        id: "files",
        name: "Attachments",
        kind: "attachment",
        config: {},
        writable: true,
        sortable: false,
        groupable: false,
        operators: ["isEmpty", "isNotEmpty", "hasAny", "hasAll"],
        fullTextEligible: false,
        fullTextSelected: false,
      },
    ],
    defaultView: {
      ...base.defaultView,
      queryRev: "dq1",
      view: {
        ...base.defaultView.view,
        fieldOrder: ["name", "amount", "files"],
        hidden: [],
        widths: { name: 260, amount: 150, files: 200 },
      },
    },
    views: base.views.map((v, idx) => ({ ...v, queryRev: idx === 0 ? "dq1" : "fq1" })),
  };
}

beforeEach(() => {
  chooseLocale("en");
  window.localStorage.clear();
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

describe("Wave 2b-1 Production Canvas 2D Grid, TableStore/ViewSession & Attachment Loop", () => {
  it("AC-2: mounts Canvas 2D surface, loads single-phase /rows/window, backfills refsOmitted, keeps uiRev at 0 data requests, and resolves 3-way conflicts", async () => {
    const user = userEvent.setup();
    const table = makeAttachmentTable();
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, files: ["att_1"] } },
      { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 25, files: [] } },
    ];
    const windowCalls: unknown[] = [];
    const exactCalls: unknown[] = [];
    let forceNameConflict = false;

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: rows.length, sum_amount: 35 }], pagination: { has_more_before: false, has_more_after: false } });
      }
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        windowCalls.push(body);
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: rows,
          refs: {
            attachments: {
              att_1: {
                id: "att_1",
                name: "spec.png",
                ext: "png",
                mimeType: "image/png",
                size: 2048,
                status: "success",
                kind: "image",
                url: "/files/att_1",
                thumbUrl: "/files/att_1?w=192",
              },
            },
          },
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      exactCalls.push(body);
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: (body.rows ?? []).map(id => ({ row: rows.find(r => r.rowID === id) })),
      });
    });

    const patchPayloads: unknown[] = [];
    vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, rawOptions) => {
      const body = (rawOptions as { body: { updates?: { row: string; set?: Record<string, unknown> }[] } }).body;
      patchPayloads.push(body);
      if (forceNameConflict && body.updates?.[0]?.set && "name" in body.updates[0].set) {
        return ok({
          status: "failed",
          requestID: "req_conflict",
          error: { code: "cell_conflict", message: "Changed elsewhere", rowID: "r1", current: { name: "Remote Alpha" } },
          items: [],
        });
      }
      for (const update of body.updates ?? []) {
        const target = rows.find(r => r.rowID === update.row);
        if (target && update.set) Object.assign(target.values, update.set);
      }
      return ok({
        status: "committed",
        items: (body.updates ?? []).map(u => ({ rowID: u.row, values: rows.find(r => r.rowID === u.row)?.values })),
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByTestId("canvas-grid-surface")).toBeTruthy();
    await screen.findByText("Alpha");
    expect(windowCalls).toHaveLength(1);
    expect(exactCalls).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: wt("RowHeight") }));
    await user.click(await screen.findByRole("menuitem", { name: wt("RowHeightTall") }));
    const firstRow = screen.getByRole("gridcell", { name: "Name · r1" }).closest("tr")!;
    expect(firstRow.style.height).toBe("84px");
    expect(windowCalls).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: `Amount · ${wt("FieldSettings")}` }));
    await user.click(await screen.findByRole("menuitem", { name: wt("FreezeUpToColumn") }));
    expect(screen.getByRole("columnheader", { name: /Amount/ }).getAttribute("data-frozen")).toBe("true");
    expect(windowCalls).toHaveLength(1);

    const amountCell = screen.getByRole("gridcell", { name: "Amount · r1" });
    await user.dblClick(amountCell);
    await user.clear(within(amountCell).getByRole("textbox"));
    await user.type(within(amountCell).getByRole("textbox"), "99{Enter}");
    await waitFor(() => expect(rows[0].values.amount).toBe(99));

    forceNameConflict = true;
    const nameCell = screen.getByRole("gridcell", { name: "Name · r1" });
    await user.dblClick(nameCell);
    await user.clear(within(nameCell).getByRole("textbox"));
    await user.type(within(nameCell).getByRole("textbox"), "My Local Alpha{Enter}");

    const conflictBadge = await screen.findByTestId("conflict-badge-r1-name");
    expect(conflictBadge).toBeTruthy();
    expect(nameCell.querySelector("[data-cell-value]")?.textContent).toBe("My Local Alpha");

    await user.click(conflictBadge);
    const conflictDialog = await screen.findByRole("dialog", { name: wt("WriteStatus") });
    expect(conflictDialog.textContent).toContain("My Local Alpha");
    expect(conflictDialog.textContent).toContain("Remote Alpha");
    await user.click(within(conflictDialog).getByRole("button", { name: wt("UseCurrent") }));
    await waitFor(() => expect(screen.queryByTestId("conflict-badge-r1-name")).toBeNull());
    expect(nameCell.querySelector("[data-cell-value]")?.textContent).toBe("Remote Alpha");

    cache.clear();
  });

  it("AC-3: handles attachment clipboard paste, desktop drop handles, 20-limit guard, missing degradation, and safe preview with 0 DELETE /files calls", async () => {
    const user = userEvent.setup();
    const table = makeAttachmentTable();
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, files: ["att_ok", "att_missing"] } },
      { rowID: "r2", etag: "e2", values: { name: "Full", amount: 20, files: Array.from({ length: 20 }, (_, i) => `f_${i}`) } },
    ];
    const deleteSpy = vi.spyOn(client, "DELETE");
    const uploadedFiles: string[] = [];
    let uploadSeq = 0;
    vi.spyOn(fileUpload, "uploadFile").mockImplementation(async (source) => {
      const id = `file_up_${++uploadSeq}`;
      uploadedFiles.push(`${id}:${source.name}`);
      return {
        id,
        name: source.name,
        ext: ".png",
        mimeType: "image/png",
        size: source.size || 1024,
        status: "success",
        ref: `media://${id}`,
      };
    });

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } });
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
          items: rows,
          refs: {
            attachments: {
              att_ok: {
                id: "att_ok",
                name: "diagram.png",
                ext: "png",
                mimeType: "image/png",
                size: 4096,
                status: "success",
                kind: "image",
                url: "/files/att_ok",
                thumbUrl: "/files/att_ok?w=192",
              },
              att_missing: {
                id: "att_missing",
                name: "deleted.pdf",
                ext: "pdf",
                mimeType: "application/pdf",
                size: 0,
                status: "missing",
                kind: "other",
                url: "",
              },
            },
          },
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    const patchUpdates: Array<{ row: string; set?: Record<string, unknown>; unset?: string[] }> = [];
    vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, rawOptions) => {
      const body = (rawOptions as { body: { updates?: Array<{ row: string; set?: Record<string, unknown>; unset?: string[] }> } }).body;
      for (const update of body.updates ?? []) {
        patchUpdates.push(update);
        const target = rows.find(r => r.rowID === update.row);
        if (target) {
          if (update.set) Object.assign(target.values, update.set);
          for (const key of update.unset ?? []) delete target.values[key];
        }
      }
      return ok({
        status: "committed",
        items: (body.updates ?? []).map(u => ({ rowID: u.row, values: rows.find(r => r.rowID === u.row)?.values })),
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const attCell1 = await screen.findByRole("gridcell", { name: "Attachments · r1" });
    expect(within(attCell1).getByTestId("attachment-badge-missing")).toBeTruthy();

    await user.click(attCell1);
    const proxy = screen.getByTestId("grid-ime-proxy");
    const pastedFile = new File([new Uint8Array([1, 2, 3])], "clip.png", { type: "image/png" });
    fireEvent.paste(proxy, {
      clipboardData: {
        files: [pastedFile],
        items: [],
        getData: () => "",
      },
    });
    await waitFor(() => expect(uploadedFiles).toContain("file_up_1:clip.png"));
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_ok", "att_missing", "file_up_1"]));

    act(() => {
      window.dispatchEvent(
        new CustomEvent("morning:file-drop-handles", {
          detail: {
            x: 520,
            y: 50,
            files: [{ handle: "hdl_desktop_1", name: "dropped.png", size: 2048 }],
          },
        }),
      );
    });
    await waitFor(() => expect(uploadedFiles).toContain("file_up_2:dropped.png"));
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_ok", "att_missing", "file_up_1", "file_up_2"]));

    const attCell2 = screen.getByRole("gridcell", { name: "Attachments · r2" });
    await user.click(attCell2);
    const beforePatches = patchUpdates.length;
    fireEvent.paste(proxy, {
      clipboardData: {
        files: [new File([new Uint8Array([9])], "overflow.png", { type: "image/png" })],
        items: [],
        getData: () => "",
      },
    });
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(wt("AttachmentLimitExceeded"));
    expect(patchUpdates.length).toBe(beforePatches);

    await user.dblClick(attCell1);
    const editor = await screen.findByTestId("attachment-editor-popover");
    await user.click(within(editor).getByRole("button", { name: `${wt("AttachmentPreview")} diagram.png` }));

    const drawer = await screen.findByRole("region", { name: "diagram.png" });
    expect(within(drawer).queryByRole("button", { name: filesText.deleteMenu })).toBeNull();

    await user.click(within(drawer).getByRole("button", { name: filesText.removeFromCell }));
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_missing", "file_up_1", "file_up_2"]));
    expect(deleteSpy).not.toHaveBeenCalled();

    cache.clear();
  });

  it("AC-4: positions IME proxy at active cell (never -10000px), guards truncated IME composition, and enforces ETag on fill handle drag", async () => {
    const user = userEvent.setup();
    const base = structuredClone(tableFixture);
    const table: Table = {
      ...base,
      fields: [
        base.fields[0],
        { ...base.fields[0], id: "body", name: "Body", kind: "text" },
      ],
      defaultView: {
        ...base.defaultView,
        queryRev: "dq1",
        view: { ...base.defaultView.view, fieldOrder: ["name", "body"], hidden: [], widths: { name: 260, body: 260 } },
      },
      views: base.views.map((v, idx) => ({ ...v, queryRev: idx === 0 ? "dq1" : "fq1" })),
    };

    let peerChangedOnExact = false;
    const patchCalls: unknown[] = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: 2 }], pagination: { has_more_before: false, has_more_after: false } });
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
          items: [
            { rowID: "r1", etag: "e-r1", values: { name: "One", body: "PREVIEW-1..." }, truncatedFields: ["body"] },
            { rowID: "r2", etag: "e-r2", values: { name: "Two", body: "PREVIEW-2..." }, truncatedFields: ["body"] },
          ],
          total: 2,
          offset: 0,
          hasMore: false,
        });
      }
      const id = body.rows?.[0] ?? "r1";
      const fullValues: Record<string, string> = {
        name: id === "r1" ? "One" : "Two",
        body: id === "r1" ? "FULL-BODY-1" : "FULL-BODY-2",
      };
      const reqFields = body.fields ?? [];
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, reqFields),
        items: [{
          row: {
            rowID: id,
            etag: peerChangedOnExact && id === "r1" ? "e-r1-changed" : `e-${id}`,
            values: Object.fromEntries(Object.entries(fullValues).filter(([key]) => reqFields.includes(key))),
          },
        }],
      });
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, rawOptions) => {
      patchCalls.push((rawOptions as { body: unknown }).body);
      return ok({ status: "committed", items: [] });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const bodyCell1 = await screen.findByRole("gridcell", { name: "Body · r1" });
    await user.click(bodyCell1);

    const proxy = screen.getByTestId("grid-ime-proxy") as HTMLTextAreaElement;
    expect(proxy.className).not.toContain("-10000px");
    expect(Number.parseFloat(proxy.style.left)).toBeGreaterThanOrEqual(56);
    expect(Number.parseFloat(proxy.style.top)).toBeGreaterThanOrEqual(34);

    const fillHandle = screen.getByTestId("grid-fill-handle");
    fireEvent.pointerDown(fillHandle, { clientX: 576, clientY: 68, pointerId: 1 });
    fireEvent.pointerMove(window, { clientX: 400, clientY: 86, pointerId: 1 });
    fireEvent.pointerUp(window, { clientX: 400, clientY: 86, pointerId: 1 });

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect((patchCalls[0] as { updates: unknown[] }).updates).toEqual([
      { row: "r2", set: { body: "FULL-BODY-1" }, expect: { body: "FULL-BODY-2" } },
    ]);

    peerChangedOnExact = true;
    fireEvent.pointerDown(screen.getByTestId("grid-fill-handle"), { clientX: 576, clientY: 68, pointerId: 2 });
    fireEvent.pointerMove(window, { clientX: 400, clientY: 86, pointerId: 2 });
    fireEvent.pointerUp(window, { clientX: 400, clientY: 86, pointerId: 2 });

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(wt("ChangedSinceSelection"));
    expect(patchCalls).toHaveLength(1);

    fireEvent.compositionStart(proxy);
    fireEvent.compositionEnd(proxy, { data: "中文" });
    const peek = await screen.findByRole("region", { name: wt("Details") });
    await within(peek).findByRole("button", { name: "FULL-BODY-1" });
    expect(patchCalls).toHaveLength(1);

    cache.clear();
  });

  it("AC-5: renders flush-left 40px gutter without ColumnFooterSummary and opens non-modal RowPeek keeping header + button clickable", async () => {
    const user = userEvent.setup();
    const table = makeAttachmentTable();
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "First Row", amount: 15, files: [] } },
      { rowID: "r2", etag: "e2", values: { name: "Second Row", amount: 25, files: [] } },
    ];
    const statsRequests: unknown[] = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[]; aggregate?: Array<{ name: string; op: string; field?: string }> } }).body;
      if (body.aggregate) {
        statsRequests.push(body.aggregate);
        return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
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
          items: rows,
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      const id = body.rows?.[0] ?? "r1";
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: [{ row: rows.find(r => r.rowID === id) }],
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByText("First Row");

    expect(screen.queryByTestId("column-footer-summary")).toBeNull();
    expect(container.querySelector("[data-stats-bar]")).toBeNull();
    expect(statsRequests).toHaveLength(0);

    const grid = screen.getByRole("grid", { name: table.name });
    expect(grid.style.getPropertyValue("--table-gutter-width")).toBe("40px");
    expect(container.querySelector('[data-row-number="1"]')?.textContent).toBe("1");
    expect(container.querySelector('[data-row-number="2"]')?.textContent).toBe("2");

    const row1Name = screen.getByRole("gridcell", { name: "Name · r1" });
    await user.click(row1Name);
    await user.keyboard(" ");
    const peek = await screen.findByRole("region", { name: wt("Details") });
    await within(peek).findByRole("button", { name: "First Row" });
    expect(container.querySelector("[inert]")).toBeNull();

    const headerAddBtn = within(grid).getByRole("button", { name: wt("AddField") });
    expect(headerAddBtn).toBeTruthy();
    expect((headerAddBtn as HTMLButtonElement).disabled).toBe(false);

    await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
    await within(peek).findByRole("button", { name: "Second Row" });
    expect(container.querySelector(".bg-scrim")).toBeNull();

    cache.clear();
  });

  it("R1: locks vertical fill-handle drag to Amount without bleeding into Done, previews attachment on single thumbnail click, wraps preview footer, and guards truncated double-click", async () => {
    const user = userEvent.setup();
    const table: Table = {
      ...tableFixture,
      fields: [
        tableFixture.fields[0],
        tableFixture.fields[1],
        { ...tableFixture.fields[0], id: "done", name: "Done", kind: "checkbox", sortable: false, operators: ["eq"] },
        { ...tableFixture.fields[0], id: "files", name: "Files", kind: "attachment", sortable: false, operators: ["is_empty", "is_not_empty"] },
        { ...tableFixture.fields[0], id: "notes", name: "Notes", kind: "text", sortable: false, operators: ["eq", "contains"] },
      ],
      defaultView: {
        ...tableFixture.defaultView,
        view: {
          ...tableFixture.defaultView.view,
          fieldOrder: ["name", "amount", "done", "files", "notes"],
          hidden: [],
        },
      },
    };
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Row 1", amount: 99, done: true, files: ["att_blue", "att_orange"], notes: "PREVIEW-NOTE..." }, truncatedFields: ["notes"] },
      { rowID: "r2", etag: "e2", values: { name: "Row 2", amount: 2, done: false, files: [], notes: "Short note" } },
      { rowID: "r3", etag: "e3", values: { name: "Row 3", amount: 3, done: false, files: [], notes: "Short note 3" } },
    ];
    const patchCalls: Array<{ updates?: Array<{ row: string; set?: Record<string, unknown> }> }> = [];
    const deleteSpy = vi.spyOn(client, "DELETE");

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } });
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
          items: rows,
          refs: {
            attachments: {
              att_blue: { id: "att_blue", name: "synthetic-blue.png", ext: "png", mimeType: "image/png", size: 179, status: "success", kind: "image", url: "/files/att_blue", thumbUrl: "/files/att_blue?w=192" },
              att_orange: { id: "att_orange", name: "synthetic-orange.png", ext: "png", mimeType: "image/png", size: 179, status: "success", kind: "image", url: "/files/att_orange", thumbUrl: "/files/att_orange?w=192" },
            },
          },
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      const id = body.rows?.[0] ?? "r1";
      const target = rows.find(r => r.rowID === id);
      const fullValues = target ? { ...target.values, ...(id === "r1" ? { notes: "FULL-UNTRUNCATED-NOTES-BODY" } : {}) } : {};
      const projected = Object.fromEntries(Object.entries(fullValues).filter(([key]) => (body.fields ?? []).includes(key)));
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: target ? [{ row: { rowID: target.rowID, etag: target.etag, values: projected } }] : [],
      });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, rawOptions) => {
      const body = (rawOptions as { body: { updates?: Array<{ row: string; set?: Record<string, unknown> }> } }).body;
      patchCalls.push(body);
      for (const u of body.updates ?? []) {
        const target = rows.find(r => r.rowID === u.row);
        if (target && u.set) Object.assign(target.values, u.set);
      }
      return ok({
        status: "committed",
        items: (body.updates ?? []).map(u => ({ rowID: u.row, values: u.set ?? {} })),
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const amount1 = await screen.findByRole("gridcell", { name: "Amount · r1" });
    await user.click(amount1);
    const fillHandle = await screen.findByTestId("grid-fill-handle");
    fireEvent.pointerDown(fillHandle, { clientX: 466, clientY: 68 });
    fireEvent.pointerMove(window, { clientX: 468, clientY: 145 });
    fireEvent.pointerUp(window, { clientX: 468, clientY: 145 });

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0].updates).toEqual([
      expect.objectContaining({ row: "r2", set: { amount: 99 } }),
      expect.objectContaining({ row: "r3", set: { amount: 99 } }),
    ]);
    for (const update of patchCalls[0].updates ?? []) {
      expect(update.set).not.toHaveProperty("done");
    }

    const filesCell = screen.getByRole("gridcell", { name: "Files · r1" });
    const orangeChip = within(filesCell).getByRole("button", { name: "synthetic-orange.png" });
    await user.click(orangeChip);
    const drawer = await screen.findByRole("region", { name: "synthetic-orange.png" });
    const drawerFooter = drawer.querySelector("footer");
    expect(drawerFooter?.className).toContain("flex-wrap");
    expect(within(drawer).queryByRole("button", { name: /Delete|删除/i })).toBeNull();
    await user.click(within(drawer).getByRole("button", { name: /Remove from cell|从当前单元格移除/i }));
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_blue"]));
    expect(deleteSpy).not.toHaveBeenCalled();

    await user.click(within(drawer).getByRole("button", { name: /Close preview|关闭预览/i }));

    const notesCell = screen.getByRole("gridcell", { name: "Notes · r1" });
    await user.dblClick(notesCell);
    const peek = await screen.findByRole("region", { name: wt("Details") });
    await within(peek).findByRole("button", { name: "FULL-UNTRUNCATED-NOTES-BODY" });
    expect(patchCalls.every(call => !(call.updates ?? []).some(u => u.set && "notes" in u.set))).toBe(true);

    cache.clear();
  });

  it("R2-1 & R2-3: never loads truncated Notes preview into an editor after Files edit + RowPeek switch/Escape/re-dblclick, and preserves active column on ArrowDown/ArrowUp with RowPeek open", async () => {
    const user = userEvent.setup();
    const table: Table = {
      ...tableFixture,
      fields: [
        tableFixture.fields[0],
        tableFixture.fields[1],
        { ...tableFixture.fields[0], id: "files", name: "Files", kind: "attachment", sortable: false, operators: ["is_empty", "is_not_empty"] },
        { ...tableFixture.fields[0], id: "notes", name: "Notes", kind: "text", sortable: false, operators: ["eq", "contains"] },
      ],
      defaultView: {
        ...tableFixture.defaultView,
        view: {
          ...tableFixture.defaultView.view,
          fieldOrder: ["name", "amount", "files", "notes"],
          hidden: [],
        },
      },
    };
    const truncatedPreview = "PREVIEW-456-CHARS...";
    const fullNotes = "FULL-3007-BYTES-NOTES-CONTENT-WITH-TAIL-MARKER";
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Record 01", amount: 10, files: ["att_blue", "att_orange"], notes: truncatedPreview }, truncatedFields: ["notes"] },
      { rowID: "r2", etag: "e2", values: { name: "Record 02", amount: 20, files: [], notes: "Short note 2" } },
    ];
    const patchCalls: Array<{ updates?: Array<{ row: string; set?: Record<string, unknown> }> }> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } });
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
          items: rows,
          refs: {
            attachments: {
              att_blue: { id: "att_blue", name: "blue.png", ext: "png", mimeType: "image/png", size: 179, status: "success", kind: "image", url: "/files/att_blue", thumbUrl: "/files/att_blue?w=192" },
              att_orange: { id: "att_orange", name: "orange.png", ext: "png", mimeType: "image/png", size: 179, status: "success", kind: "image", url: "/files/att_orange", thumbUrl: "/files/att_orange?w=192" },
            },
          },
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      const id = body.rows?.[0] ?? "r1";
      const target = rows.find(r => r.rowID === id);
      const fullValues = target ? { ...target.values, ...(id === "r1" ? { notes: fullNotes } : {}) } : {};
      const projected = Object.fromEntries(Object.entries(fullValues).filter(([key]) => (body.fields ?? []).includes(key)));
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: target ? [{ row: { rowID: target.rowID, etag: target.etag, values: projected } }] : [],
      });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, rawOptions) => {
      const body = (rawOptions as { body: { updates?: Array<{ row: string; set?: Record<string, unknown> }> } }).body;
      patchCalls.push(body);
      for (const u of body.updates ?? []) {
        const target = rows.find(r => r.rowID === u.row);
        if (target && u.set) Object.assign(target.values, u.set);
      }
      return ok({
        status: "committed",
        items: (body.updates ?? []).map(u => ({ rowID: u.row, etag: "e1-after-files", values: u.set ?? {} })),
      });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const filesCell = await screen.findByRole("gridcell", { name: "Files · r1" });
    await user.click(within(filesCell).getByRole("button", { name: "orange.png" }));
    const drawer = await screen.findByRole("region", { name: "orange.png" });
    await user.click(within(drawer).getByRole("button", { name: /Remove from cell|从当前单元格移除/i }));
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_blue"]));
    await user.click(within(drawer).getByRole("button", { name: /Close preview|关闭预览/i }));

    await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
    await user.keyboard(" ");
    const peek = await screen.findByRole("region", { name: wt("Details") });
    await within(peek).findByRole("button", { name: "Record 01" });

    await user.click(screen.getByRole("gridcell", { name: "Amount · r1" }));
    const proxy = screen.getByTestId("grid-ime-proxy");
    fireEvent.keyDown(proxy, { key: "ArrowDown" });
    await within(peek).findByRole("button", { name: "Record 02" });
    expect(document.getElementById("table-cell-r2-amount")?.getAttribute("aria-selected")).toBe("true");
    expect(document.getElementById("table-cell-r2-name")?.getAttribute("aria-selected")).toBe("false");

    fireEvent.keyDown(proxy, { key: "ArrowUp" });
    await within(peek).findByRole("button", { name: "Record 01" });
    expect(document.getElementById("table-cell-r1-amount")?.getAttribute("aria-selected")).toBe("true");

    const notesCell = screen.getByRole("gridcell", { name: "Notes · r1" });
    await user.dblClick(notesCell);
    expect(screen.queryByRole("textbox", { name: "Notes" })).toBeNull();
    await within(peek).findByRole("button", { name: fullNotes });

    fireEvent.keyDown(proxy, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());

    await user.dblClick(notesCell);
    const reopenedPeek = await screen.findByRole("region", { name: wt("Details") });
    await within(reopenedPeek).findByRole("button", { name: fullNotes });
    expect(screen.queryByRole("textbox", { name: "Notes" })).toBeNull();

    cache.clear();
  });

  it("R2-2: renders canvasBacked attachment hit buttons matching computeAttachmentThumbLayout across all 4 row heights", () => {
    const refs = {
      attachments: {
        att_blue: { id: "att_blue", name: "blue.png", ext: "png", mimeType: "image/png", size: 179, status: "success" as const, kind: "image" as const, url: "/files/att_blue", thumbUrl: "/files/att_blue?w=192" },
        att_orange: { id: "att_orange", name: "orange.png", ext: "png", mimeType: "image/png", size: 179, status: "success" as const, kind: "image" as const, url: "/files/att_orange", thumbUrl: "/files/att_orange?w=192" },
        att_green: { id: "att_green", name: "green.png", ext: "png", mimeType: "image/png", size: 179, status: "success" as const, kind: "image" as const, url: "/files/att_green", thumbUrl: "/files/att_green?w=192" },
      },
    };
    const cases: Array<{ rowHeight: number; expectedSize: number; expectedLefts: number[] }> = [
      { rowHeight: 34, expectedSize: 26, expectedLefts: [8, 40, 72] },
      { rowHeight: 56, expectedSize: 44, expectedLefts: [8, 58, 108] },
      { rowHeight: 84, expectedSize: 44, expectedLefts: [8, 58, 108] },
      { rowHeight: 112, expectedSize: 44, expectedLefts: [8, 58, 108] },
    ];
    for (const item of cases) {
      const { unmount } = render(
        <AttachmentCellChips
          value={["att_blue", "att_orange", "att_green"]}
          refs={refs}
          canvasBacked
          rowHeight={item.rowHeight}
          cellWidth={240}
        />,
      );
      const buttons = screen.getAllByRole("button");
      expect(buttons).toHaveLength(3);
      buttons.forEach((button, idx) => {
        expect(button.style.left).toBe(`${item.expectedLefts[idx]}px`);
        expect(button.style.width).toBe(`${item.expectedSize}px`);
        expect(button.style.height).toBe(`${item.expectedSize}px`);
        expect(button.dataset.attachmentIndex).toBe(String(idx));
      });
      unmount();
    }
  });

  it("Opus M2: serializes per-cell uploads without global cancel, allows cross-cell concurrency, and preserves concurrent removals", async () => {
    const user = userEvent.setup();
    const table = makeAttachmentTable();
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Row 1", amount: 10, files: ["att_1", "att_2"] } },
      { rowID: "r2", etag: "e2", values: { name: "Row 2", amount: 20, files: [] } },
    ];
    let abortCount = 0;
    const deferredUploads = new Map<string, { resolve: (id: string) => void }>();

    vi.spyOn(fileUpload, "uploadFile").mockImplementation((source, signal) => {
      const name = source instanceof File ? source.name : "dropped.png";
      signal?.addEventListener("abort", () => {
        abortCount += 1;
      });
      if (name === "slow.png" || name === "cellA.png" || name === "inflight.png") {
        return new Promise((resolve, reject) => {
          signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
          deferredUploads.set(name, {
            resolve: (id: string) => resolve({ id, name, ext: ".png", mimeType: "image/png", size: 128, status: "success" }),
          });
        });
      }
      return Promise.resolve({
        id: name === "fast.png" ? "att_fast" : "att_cellB",
        name,
        ext: ".png",
        mimeType: "image/png",
        size: 128,
        status: "success",
      });
    });

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } });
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
          items: rows.map((row) => ({ ...row, values: { ...row.values } })),
          refs: {
            attachments: {
              att_1: { id: "att_1", name: "one.png", ext: "png", mimeType: "image/png", size: 100, status: "success", kind: "image", url: "/files/att_1", thumbUrl: "/files/att_1?w=192" },
              att_2: { id: "att_2", name: "two.png", ext: "png", mimeType: "image/png", size: 100, status: "success", kind: "image", url: "/files/att_2", thumbUrl: "/files/att_2?w=192" },
            },
          },
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, rawOptions) => {
      const body = (rawOptions as { body: { updates: Array<{ row: string; set?: Record<string, unknown>; unset?: string[] }> } }).body;
      const items = body.updates.map((u) => {
        const target = rows.find((r) => r.rowID === u.row)!;
        if (u.set) Object.assign(target.values, u.set);
        if (u.unset) for (const k of u.unset) delete target.values[k];
        target.etag = `${target.etag}u`;
        return { rowID: target.rowID, etag: target.etag, values: { ...target.values } };
      });
      return ok({ status: "committed", definitionETag: table.definitionETag, items });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const r1Files = await screen.findByRole("gridcell", { name: "Attachments · r1" });
    await user.click(r1Files);
    const proxy = screen.getByTestId("grid-ime-proxy");

    const slowFile = new File(["slow"], "slow.png", { type: "image/png" });
    const fastFile = new File(["fast"], "fast.png", { type: "image/png" });
    fireEvent.paste(proxy, { clipboardData: { files: [slowFile], items: [], getData: () => "" } });
    fireEvent.paste(proxy, { clipboardData: { files: [fastFile], items: [], getData: () => "" } });

    await waitFor(() => expect(deferredUploads.has("slow.png")).toBe(true));
    await act(async () => {
      deferredUploads.get("slow.png")!.resolve("att_slow");
    });
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_1", "att_2", "att_slow", "att_fast"]));
    expect(abortCount).toBe(0);

    const cellAFile = new File(["a"], "cellA.png", { type: "image/png" });
    const cellBFile = new File(["b"], "cellB.png", { type: "image/png" });
    fireEvent.paste(proxy, { clipboardData: { files: [cellAFile], items: [], getData: () => "" } });
    await waitFor(() => expect(deferredUploads.has("cellA.png")).toBe(true));

    const grid = screen.getByRole("grid");
    const dropEvent = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperties(dropEvent, {
      clientX: { value: 520 },
      clientY: { value: 85 },
      dataTransfer: { value: { files: [cellBFile], items: [], types: ["Files"] } },
    });
    fireEvent(grid, dropEvent);
    await waitFor(() => expect(rows[1].values.files).toEqual(["att_cellB"]));
    await act(async () => {
      deferredUploads.get("cellA.png")!.resolve("att_cellA");
    });
    await waitFor(() => expect(rows[0].values.files).toEqual(["att_1", "att_2", "att_slow", "att_fast", "att_cellA"]));
    expect(abortCount).toBe(0);

    const inflightFile = new File(["inf"], "inflight.png", { type: "image/png" });
    fireEvent.paste(proxy, { clipboardData: { files: [inflightFile], items: [], getData: () => "" } });
    await waitFor(() => expect(deferredUploads.has("inflight.png")).toBe(true));

    await user.dblClick(r1Files);
    const popover = await screen.findByTestId("attachment-editor-popover");
    const removeTwo = within(popover).getByRole("button", { name: new RegExp(`${wt("AttachmentRemoveFromCell")}.*two\\.png`, "i") });
    await user.click(removeTwo);
    await waitFor(() => expect(rows[0].values.files).not.toContain("att_2"));

    await act(async () => {
      deferredUploads.get("inflight.png")!.resolve("att_inflight");
    });
    await waitFor(() => expect(rows[0].values.files).toContain("att_inflight"));
    expect(rows[0].values.files).not.toContain("att_2");
    expect(abortCount).toBe(0);

    cache.clear();
  });

  it("Opus M3: horizontal fill converts via copyTSV/planPaste across number, checkbox, text, and different select columns", async () => {
    const user = userEvent.setup();
    const base = structuredClone(tableFixture);
    const table: Table = {
      ...base,
      fields: [
        base.fields[0],
        base.fields[1],
        {
          ...base.fields[0],
          id: "done",
          name: "Done",
          kind: "checkbox",
          config: {},
          writable: true,
          sortable: true,
          groupable: true,
          operators: ["eq", "isEmpty", "isNotEmpty"],
          fullTextEligible: false,
          fullTextSelected: false,
        },
        {
          ...base.fields[0],
          id: "label",
          name: "Label",
          kind: "text",
          config: {},
          writable: true,
          sortable: true,
          groupable: false,
          operators: ["contains", "eq"],
          fullTextEligible: true,
          fullTextSelected: true,
        },
        {
          ...base.fields[0],
          id: "numTarget",
          name: "NumTarget",
          kind: "number",
          config: {},
          writable: true,
          sortable: true,
          groupable: false,
          operators: ["eq", "gt", "lt"],
          fullTextEligible: false,
          fullTextSelected: false,
        },
        {
          ...base.fields[0],
          id: "textOut",
          name: "TextOut",
          kind: "text",
          config: {},
          writable: true,
          sortable: true,
          groupable: false,
          operators: ["contains", "eq"],
          fullTextEligible: true,
          fullTextSelected: true,
        },
        {
          ...base.fields[0],
          id: "srcSel",
          name: "SrcSelect",
          kind: "select",
          config: { options: [{ id: "opt_src_hi", name: "High", color: "blue" }, { id: "opt_src_new", name: "Urgent", color: "red" }] },
          writable: true,
          sortable: false,
          groupable: true,
          operators: ["in"],
          fullTextEligible: false,
          fullTextSelected: false,
        },
        {
          ...base.fields[0],
          id: "dstSel",
          name: "DstSelect",
          kind: "select",
          config: { options: [{ id: "opt_dst_hi", name: "High", color: "blue" }] },
          writable: true,
          sortable: false,
          groupable: true,
          operators: ["in"],
          fullTextEligible: false,
          fullTextSelected: false,
        },
      ],
      defaultView: {
        ...base.defaultView,
        queryRev: "dq_m3",
        view: {
          ...base.defaultView.view,
          fieldOrder: ["name", "amount", "done", "label", "numTarget", "textOut", "srcSel", "dstSel"],
          hidden: [],
          widths: { name: 120, amount: 100, done: 100, label: 100, numTarget: 100, textOut: 100, srcSel: 100, dstSel: 100 },
        },
      },
      views: base.views.map((v, idx) => ({ ...v, queryRev: idx === 0 ? "dq_m3" : "fq_m3" })),
    };

    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Row 1", amount: 99, done: false, label: "42", numTarget: 0, textOut: "old", srcSel: "opt_src_hi", dstSel: undefined } },
      { rowID: "r2", etag: "e2", values: { name: "Row 2", amount: 12, done: false, label: "abc", numTarget: 5, textOut: "keep", srcSel: "opt_src_new", dstSel: undefined } },
    ];
    const patchCalls: Array<Array<{ row: string; set?: Record<string, unknown> }>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } });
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
          items: rows.map((row) => ({ ...row, values: { ...row.values } })),
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, rawOptions) => {
      const body = (rawOptions as { body: { updates: Array<{ row: string; set?: Record<string, unknown> }> } }).body;
      patchCalls.push(body.updates);
      const items = body.updates.map((u) => {
        const target = rows.find((r) => r.rowID === u.row)!;
        if (u.set) Object.assign(target.values, u.set);
        target.etag = `${target.etag}u`;
        return { rowID: target.rowID, etag: target.etag, values: { ...target.values } };
      });
      return ok({ status: "committed", definitionETag: table.definitionETag, items });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const dragFillRight = async (cellName: string, targetX: number, targetY: number) => {
      await user.click(await screen.findByRole("gridcell", { name: cellName }));
      const handle = await screen.findByTestId("grid-fill-handle");
      fireEvent.pointerDown(handle, { clientX: targetX - 100, clientY: targetY, button: 0 });
      fireEvent.pointerMove(window, { clientX: targetX, clientY: targetY });
      fireEvent.pointerUp(window, { clientX: targetX, clientY: targetY });
    };

    await dragFillRight("Amount · r1", 320, 50);
    await screen.findByRole("alert");
    expect(patchCalls).toHaveLength(0);

    await dragFillRight("Label · r1", 520, 50);
    await waitFor(() => expect(rows[0].values.numTarget).toBe(42));
    expect(patchCalls.at(-1)?.[0]?.set?.numTarget).toBe(42);

    await dragFillRight("NumTarget · r1", 620, 50);
    await waitFor(() => expect(rows[0].values.textOut).toBe("42"));
    expect(patchCalls.at(-1)?.[0]?.set?.textOut).toBe("42");

    const patchesBeforeInvalidNum = patchCalls.length;
    await dragFillRight("Label · r2", 520, 84);
    await screen.findByRole("alert");
    expect(patchCalls).toHaveLength(patchesBeforeInvalidNum);

    await dragFillRight("SrcSelect · r1", 820, 50);
    await waitFor(() => expect(rows[0].values.dstSel).toBe("opt_dst_hi"));
    expect(patchCalls.at(-1)?.[0]?.set?.dstSel).toBe("opt_dst_hi");

    const patchesBeforeNewOption = patchCalls.length;
    await dragFillRight("SrcSelect · r2", 820, 84);
    await screen.findByRole("dialog");
    expect(patchCalls).toHaveLength(patchesBeforeNewOption);

    cache.clear();
  });

  it("renders slim bottom record-count bar and 40px sticky frozen cells with zero ColumnFooterSummary", async () => {
    const table = makeAttachmentTable();
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, files: [] } },
    ];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: rows,
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByText("Alpha");
    expect(screen.queryByTestId("column-footer-summary")).toBeNull();

    const nameHeader = screen.getByRole("columnheader", { name: /^Name/ });
    expect(nameHeader.style.left).toBe("40px");

    const statusBar = container.querySelector("[data-table-status-bar]");
    expect(statusBar?.textContent).toContain("1");

    cache.clear();
  });

  it("handles prose Enter newline, dirty Escape auto-save, and WebKit IME keyCode 229 guard in TableCoreGrid peek", async () => {
    const user = userEvent.setup();
    const base = makeAttachmentTable();
    const table: Table = {
      ...base,
      fields: [
        ...base.fields,
        {
          ...base.fields[0],
          id: "notes",
          name: "Notes",
          kind: "text",
          primary: false,
          config: {},
          writable: true,
          sortable: true,
          groupable: false,
          operators: ["contains", "eq"],
          fullTextEligible: true,
          fullTextSelected: true,
        },
      ],
      recordPage: {
        mode: "side_peek",
        sections: [
          {
            id: "sec_prose",
            title: "",
            showTitle: false,
            direction: "vertical",
            columns: 1,
            labelPosition: "top",
            fieldIDs: ["notes"],
          },
        ],
      },
      defaultView: {
        ...base.defaultView,
        view: {
          ...base.defaultView.view,
          fieldOrder: ["name", "amount", "files", "notes"],
          hidden: [],
        },
      },
    };
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, files: [], notes: "Original paragraph" } },
    ];
    const patchCalls: Array<Array<{ row: string; set?: Record<string, unknown> }>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: rows.map((row) => ({ ...row, values: { ...row.values } })),
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: rows.map((row) => ({ row: { ...row, values: { ...row.values } } })),
      });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, rawOptions) => {
      const body = (rawOptions as { body: { updates: Array<{ row: string; set?: Record<string, unknown> }> } }).body;
      patchCalls.push(body.updates);
      const items = body.updates.map((u) => {
        const target = rows.find((r) => r.rowID === u.row)!;
        if (u.set) Object.assign(target.values, u.set);
        target.etag = `${target.etag}u`;
        return { rowID: target.rowID, etag: target.etag, values: { ...target.values } };
      });
      return ok({ status: "committed", definitionETag: table.definitionETag, items });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const nameCell = await screen.findByRole("gridcell", { name: "Name · r1" });
    await user.click(nameCell);
    await user.keyboard(" ");
    const peek = await screen.findByRole("region", { name: wt("Details") });

    const notesBtn = await within(peek).findByRole("button", { name: /Original paragraph/ });
    await user.click(notesBtn);
    const proseBox = (await within(peek).findByRole("textbox", { name: "Notes" })) as HTMLTextAreaElement;
    expect(proseBox.dataset.proseEditor).toBe("true");

    fireEvent.keyDown(proseBox, { key: "Enter" });
    expect(patchCalls).toHaveLength(0);
    expect(within(peek).getByRole("textbox", { name: "Notes" })).toBeTruthy();

    fireEvent.keyDown(proseBox, { key: "Enter", metaKey: true, keyCode: 229 });
    expect(patchCalls).toHaveLength(0);

    fireEvent.change(proseBox, { target: { value: "Original paragraph\nSecond paragraph" } });
    fireEvent.keyDown(proseBox, { key: "Escape" });

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0][0]?.set?.notes).toBe("Original paragraph\nSecond paragraph");
    expect(document.activeElement).not.toBe(document.body);
    expect(peek.contains(document.activeElement)).toBe(true);

    await user.dblClick(screen.getByRole("gridcell", { name: "Name · r1" }));
    const gridEditor = await screen.findByRole("textbox", { name: "Name" });
    fireEvent.change(gridEditor, { target: { value: "Alpha IME" } });
    fireEvent.keyDown(gridEditor, { key: "Enter", keyCode: 229 });
    expect(patchCalls).toHaveLength(1);
    expect(screen.getByRole("textbox", { name: "Name" })).toBeTruthy();

    cache.clear();
  });

  it("hides empty-table placeholder row visually without fake borders and references Add record in EmptyTable copy", async () => {
    const table = makeAttachmentTable();
    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: [],
          total: 0,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByText(wt("EmptyTable"));
    expect(wt("EmptyTable")).toContain(wt("AddRecord"));
    const placeholderRow = container.querySelector("tbody tr");
    expect(placeholderRow).toBeTruthy();
    expect(placeholderRow!.className).toContain("sr-only");
    expect(placeholderRow!.querySelector("td.border-b")).toBeNull();

    cache.clear();
  });

  it("hides Not and Remove in empty filter popover and uses ghost styling for filter Remove and Add condition", async () => {
    const user = userEvent.setup();
    const table = makeAttachmentTable();
    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: [],
          total: 0,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await screen.findByRole("button", { name: viewText("Filter") });
    await user.click(screen.getByRole("button", { name: viewText("Filter") }));
    const popover = await screen.findByRole("dialog", { name: viewText("Filter") });

    expect(within(popover).queryByRole("button", { name: fieldTerm("not") })).toBeNull();
    expect(within(popover).queryByRole("button", { name: viewText("Remove") })).toBeNull();

    await user.click(within(popover).getByRole("button", { name: viewText("AddFilterGroup") }));
    const removeButtons = await within(popover).findAllByRole("button", { name: viewText("Remove") });
    expect(removeButtons.length).toBeGreaterThan(0);
    for (const button of removeButtons) {
      expect(button.className).not.toContain("bg-primary");
    }
    const addConditionBtn = within(popover).getByRole("button", { name: `${viewText("Add")} ${viewText("Condition")}` });
    expect(addConditionBtn.className).not.toContain("bg-primary");

    cache.clear();
  });

  it("auto-saves dirty side-layout text fields on Escape in RecordOpenPage and exits clean Escape without PATCH", async () => {
    const user = userEvent.setup();
    const base = makeAttachmentTable();
    const table: Table = {
      ...base,
      fields: [
        ...base.fields,
        {
          ...base.fields[0],
          id: "notes",
          name: "Notes",
          kind: "text",
          primary: false,
          config: {},
          writable: true,
          sortable: true,
          groupable: false,
          operators: ["contains", "eq"],
          fullTextEligible: true,
          fullTextSelected: true,
        },
      ],
      defaultView: {
        ...base.defaultView,
        view: {
          ...base.defaultView.view,
          fieldOrder: ["name", "amount", "files", "notes"],
          hidden: [],
        },
      },
      recordPage: {
        mode: "side_peek",
        sections: [
          {
            id: "sec_side",
            title: "Details",
            showTitle: true,
            columns: 1,
            labelPosition: "side",
            fieldIDs: ["notes"],
          },
        ],
      },
    };
    const rows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, files: [], notes: "Side note line 1" } },
      { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 20, files: [], notes: "Second row note" } },
    ];
    const patchCalls: Array<Array<{ row: string; set?: Record<string, unknown> }>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; rows?: string[] } }).body;
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: rows.map((row) => ({ ...row, values: { ...row.values } })),
          total: rows.length,
          offset: 0,
          hasMore: false,
        });
      }
      const wanted = body.rows ? rows.filter((row) => body.rows!.includes(row.rowID)) : rows;
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: wanted.map((row) => ({ row: { ...row, values: { ...row.values } } })),
      });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (path: string, rawOptions) => {
      if (path === "/api/v1/workspace/tables/{id}/rows") {
        const body = (rawOptions as { body: { updates: Array<{ row: string; set?: Record<string, unknown> }> } }).body;
        patchCalls.push(body.updates);
        const items = body.updates.map((u) => {
          const target = rows.find((r) => r.rowID === u.row)!;
          if (u.set) Object.assign(target.values, u.set);
          target.etag = `${target.etag}u`;
          return { rowID: target.rowID, etag: target.etag, values: { ...target.values } };
        });
        return ok({ status: "committed", definitionETag: table.definitionETag, items });
      }
      return ok(table);
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const cell = await screen.findByRole("gridcell", { name: "Name · r1" });
    await user.click(cell);
    await user.keyboard(" ");

    const peek = await screen.findByRole("region", { name: wt("Details") });
    const noteButton = await within(peek).findByRole("button", { name: /Side note line 1/ });
    await user.click(noteButton);
    const cleanBox = await within(peek).findByRole("textbox", { name: "Notes" });
    fireEvent.keyDown(cleanBox, { key: "Escape" });
    expect(patchCalls).toHaveLength(0);
    expect(screen.getByRole("region", { name: wt("Details") })).toBeTruthy();

    await user.click(await within(peek).findByRole("button", { name: /Side note line 1/ }));
    const dirtyBox = await within(peek).findByRole("textbox", { name: "Notes" });
    fireEvent.change(dirtyBox, { target: { value: "Side note line 1\nSaved on Escape" } });
    fireEvent.keyDown(dirtyBox, { key: "Escape" });

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0][0]?.set?.notes).toBe("Side note line 1\nSaved on Escape");
    expect(screen.getByRole("region", { name: wt("Details") })).toBeTruthy();
    expect(within(peek).queryByRole("button", { name: "Beta" })).toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(peek.contains(document.activeElement)).toBe(true);

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());

    cache.clear();
  });
});
