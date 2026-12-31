// @vitest-environment jsdom
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import type { Table } from "@/lib/workspace-rows";
import type { Receipt } from "@/lib/workspace";
import { wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { LossyChangeSamples, TableTools, useTableTools } from "./definition";
import { clearOptionUsageCache } from "./field-config-form";
import { TableSettings } from "./table-settings";
import { TableSettingsSaveQueue } from "./table-settings-queue";

afterEach(() => {
  cleanup();
  clearOptionUsageCache();
  vi.restoreAllMocks();
});

const ok = (data: unknown) =>
  ({ data: { code: "ok", data }, response: new Response(JSON.stringify({ code: "ok", data })) }) as never;

function makeSettingsTable(): Table {
  const fields = [
    { ...rowField("fld_name", "Name", "text"), primary: true, fullTextEligible: true, fullTextSelected: true },
    { ...rowField("fld_notes", "Notes", "text"), fullTextEligible: true, fullTextSelected: false },
    {
      ...rowField("fld_status", "Status", "select"),
      config: {
        options: [
          { id: "opt_open", name: "Open", color: "blue" },
          { id: "opt_done", name: "Done", color: "green" },
        ],
      },
      orderedIndex: true,
    },
    { ...rowField("fld_amount", "Amount", "number"), orderedIndex: true },
  ];
  return {
    ...tableFixture,
    id: "tbl_settings",
    path: "/CRM/Orders",
    name: "Orders",
    primary: "fld_name",
    fullText: ["fld_name"],
    indexes: [],
    autoIndexes: [
      {
        name: "wsai_orders_status",
        fieldID: "fld_status",
        priority: 3,
        lastUsedAt: "2026-12-10T10:00:00Z",
      },
    ],
    fields,
    defaultView: {
      ...tableFixture.defaultView,
      view: {
        ...tableFixture.defaultView.view,
        fieldOrder: ["fld_amount", "fld_name", "fld_notes", "fld_status"],
        hidden: [],
      },
    },
  };
}

describe("Dual-Pane TableSettings, Unified FieldInspector & SaveQueue", () => {
  it("switches across all 4 sections + fixed bottom Delete Table: General instant rename + explicit Primary, Fields master-detail + option usage + create field, Views sync order, Search & indexes, and inline Delete Table using UUIDv7", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    const patchCalls: Array<{ path: string; body: Record<string, unknown> }> = [];
    const postCalls: Array<{ path: string; body: Record<string, unknown> }> = [];
    const deleteHeaders: Array<Record<string, unknown>> = [];
    let etagCounter = 1;

    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push({ path: String(path), body });
      const reqID = String(body.requestID ?? "req_patch");
      if (String(path).includes("/views/")) {
        return ok({
          requestID: reqID,
          status: "committed",
          committed: true,
          items: [{ action: "updateView", nodeID: initialTable.id, viewID: initialTable.defaultView.view.id, viewETag: "v2", status: "applied" }],
        });
      }
      etagCounter++;
      const nextETag = `d${etagCounter}`;
      if (String(path).includes("/fields/")) {
        const fid = (options as { params?: { path?: { fid?: string } } }).params?.path?.fid ?? "fld_notes";
        return ok({
          requestID: reqID,
          status: "committed",
          committed: true,
          items: [{ action: "configure", nodeID: initialTable.id, fieldID: fid, definitionETag: nextETag, status: "applied" }],
        });
      }
      return ok({
        requestID: reqID,
        status: "committed",
        committed: true,
        items: [{ action: "tableSettings", nodeID: initialTable.id, definitionETag: nextETag, status: "applied" }],
      });
    });

    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      if (String(path).includes("/api/v1/call")) {
        return ok({ output: JSON.stringify({ table: { id: initialTable.id, path: initialTable.path, name: initialTable.name, rowCount: 17 }, text: `${initialTable.path} (${initialTable.id}) primary=Name\nName (text)` }) });
      }
      if (String(path).includes("/rows/window")) {
        return ok({
          kind: "rows",
          tableID: initialTable.id,
          definitionETag: initialTable.definitionETag,
          fields: initialTable.fields
            .filter((f) => ((body.fields as string[] | undefined) ?? []).includes(f.id))
            .map((f) => ({ id: f.id, name: f.name, kind: f.kind })),
          items: [],
          offset: 0,
          hasMore: false,
        });
      }
      if (String(path).includes("/rows/query")) {
        return ok({
          kind: "aggregate",
          items: [
            { group: { fld_status: "opt_open" }, n: 12 },
            { group: { fld_status: "opt_done" }, n: 5 },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      postCalls.push({ path: String(path), body });
      const reqID = String(body.requestID ?? "req_post");
      etagCounter++;
      return ok({
        requestID: reqID,
        status: "committed",
        committed: true,
        items: [{ action: "add", nodeID: initialTable.id, fieldID: "fld_created", definitionETag: `d${etagCounter}`, status: "applied" }],
      });
    });

    vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
      const header = (options as { params?: { header?: Record<string, unknown> } }).params?.header ?? {};
      deleteHeaders.push(header);
      return ok({
        requestID: String(header["Idempotency-Key"] ?? "req_del"),
        status: "committed",
        committed: true,
        items: [{ action: "deleteTable", nodeID: initialTable.id, status: "applied" }],
      });
    });

    function Harness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const lastPatch = patchCalls[patchCalls.length - 1];
          const next: Table = {
            ...table,
            definitionETag: item?.definitionETag ?? table.definitionETag,
          };
          if (lastPatch?.path === "/api/v1/workspace/tables/{id}") {
            if (typeof lastPatch.body.name === "string") next.name = lastPatch.body.name;
            if (lastPatch.body.primary !== undefined) next.primary = lastPatch.body.primary as string | null;
            if (Array.isArray(lastPatch.body.fullText)) next.fullText = lastPatch.body.fullText as string[];
          }
          if (item?.fieldID === "fld_created") {
            next.fields = [...table.fields, rowField("fld_created", "Region", "text")];
          }
          setTable(next);
          return next;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} />;
    }

    render(<Harness />);

    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getAllByRole("tab")).toHaveLength(4);

    const nameInput = dialog.getByRole("textbox", { name: wt("Name") });
    await user.clear(nameInput);
    await user.type(nameInput, "Enterprise Orders{Enter}");
    await waitFor(() => expect(patchCalls.some((c) => c.body.name === "Enterprise Orders")).toBe(true));

    await user.click(dialog.getByRole("combobox", { name: wt("Primary") }));
    await user.click(await screen.findByRole("option", { name: "Notes" }));

    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabSearchIndex")) }));
    const autoSection = within(dialog.getByRole("region", { name: wt("AutoIndexes") }));
    expect(autoSection.getByText("wsai_orders_status")).toBeTruthy();
    expect(autoSection.getByText("Status")).toBeTruthy();
    expect(autoSection.getByText(wt("AutoIndexPriorityMatch"))).toBeTruthy();

    await user.click(dialog.getByRole("switch", { name: `${wt("FullText")} Notes` }));
    await user.click(dialog.getByRole("button", { name: wt("SettingsApplyChanges") }));
    await waitFor(() => expect(patchCalls.some((c) => c.body.primary === "fld_notes")).toBe(true));
    const applyCall = patchCalls.find((c) => c.body.primary === "fld_notes")!;
    expect(applyCall.body).toMatchObject({
      primary: "fld_notes",
      fullText: ["fld_name", "fld_notes"],
    });
    expect(applyCall.body).not.toHaveProperty("recordPage");

    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabFields")) }));
    const search = dialog.getByRole("textbox", { name: wt("SearchFields") });
    await user.type(search, "Notes");
    expect(dialog.queryByRole("button", { name: `${wt("EditProperty")} Amount` })).toBeNull();
    expect(dialog.getByRole("button", { name: `${wt("EditProperty")} Notes` })).toBeTruthy();
    await user.clear(search);

    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Notes` }));
    const fieldForm = within(dialog.getByTestId("field-config-form-fld_notes"));
    await user.type(fieldForm.getByRole("textbox", { name: wt("Description") }), "Long meeting notes");
    await user.tab();
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}/fields/{fid}")).toBe(true));
    expect(patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}/fields/{fid}")!.body).toMatchObject({
      description: "Long meeting notes",
    });

    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Status` }));
    const statusForm = within(dialog.getByTestId("field-config-form-fld_status"));
    expect(await statusForm.findByText(/12/)).toBeTruthy();
    expect(statusForm.getByDisplayValue("Open")).toBeTruthy();
    expect(statusForm.getByDisplayValue("Done")).toBeTruthy();

    await user.click(dialog.getByRole("button", { name: wt("NewField") }));
    const newFieldPop = await screen.findByRole("dialog", { name: wt("NewField") });
    await user.type(within(newFieldPop).getByRole("textbox", { name: wt("PropertyName") }), "Region");
    await user.click(within(newFieldPop).getByRole("button", { name: wt("AddField") }));
    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).toMatchObject({
      field: { name: "Region", kind: "text" },
    });

    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabViews")) }));
    await user.click(dialog.getByRole("button", { name: wt("SyncFieldOrderToView") }));
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}/views/{vid}")).toBe(true));
    expect(patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}/views/{vid}")!.body).toMatchObject({
      fieldOrder: ["fld_name", "fld_notes", "fld_status", "fld_amount", "fld_created"],
    });

    await user.click(dialog.getByRole("button", { name: wt("DeleteTable") }));
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    const confirmDeleteBtns = dialog.getAllByRole("button", { name: wt("DeleteTable") });
    await user.click(confirmDeleteBtns[confirmDeleteBtns.length - 1]);
    await waitFor(() => expect(deleteHeaders).toHaveLength(1));
    const key = String(deleteHeaders[0]["Idempotency-Key"]);
    expect(key).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i);
  });

  it("shares unified FieldConfigForm with the column header Edit property dialog", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();

    function ColumnHarness() {
      const tools = useTableTools(initialTable, initialTable.defaultView, false, async () => initialTable, () => {});
      return (
        <>
          <button type="button" onClick={() => tools.open("FieldSettings", "fld_status")}>
            OpenHeaderEdit
          </button>
          <TableTools table={initialTable} view={initialTable.defaultView} tools={tools} rowsKey={initialTable.definitionETag} />
        </>
      );
    }

    render(<ColumnHarness />);
    await user.click(screen.getByRole("button", { name: "OpenHeaderEdit" }));

    const form = await screen.findByTestId("field-config-form-fld_status");
    expect(within(form).getByDisplayValue("Status")).toBeTruthy();
    expect(within(form).getByDisplayValue("Open")).toBeTruthy();
    expect(within(form).getByDisplayValue("Done")).toBeTruthy();
  });

  it("keeps TableSettings open on Fields master-detail with initialTab fields:<id> and preserves unrelated drafts across refresh", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    const patchCalls: Array<{ path: string; body: Record<string, unknown> }> = [];

    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push({ path: String(path), body });
      return ok({
        requestID: String(body.requestID ?? "req_tab2"),
        status: "committed",
        committed: true,
        items: [{ action: "configure", nodeID: initialTable.id, fieldID: "fld_notes", definitionETag: "d2", status: "applied" }],
      });
    });

    let triggerExternalRefresh: (() => void) | undefined;

    function ModalTab2Harness() {
      const [table, setTable] = useState(initialTable);
      triggerExternalRefresh = () =>
        setTable((prev) => ({
          ...prev,
          definitionETag: "d2",
          fields: prev.fields.map((f) => (f.id === "fld_notes" ? { ...f, name: "Meeting Notes" } : f)),
        }));
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const next = {
            ...table,
            definitionETag: item?.definitionETag ?? table.definitionETag,
          };
          setTable(next);
          return next;
        },
        () => {},
      );
      return (
        <>
          <button type="button" onClick={() => tools.open("TableSettings", "fields:fld_notes")}>
            OpenTableSettingsFields
          </button>
          <TableTools table={table} view={table.defaultView} tools={tools} rowsKey={table.definitionETag} />
        </>
      );
    }

    render(<ModalTab2Harness />);
    await user.click(screen.getByRole("button", { name: "OpenTableSettingsFields" }));

    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabFields")) }).getAttribute("aria-selected")).toBe("true");

    const fieldForm = within(dialog.getByTestId("field-config-form-fld_notes"));
    await user.type(fieldForm.getByRole("textbox", { name: wt("Description") }), "Draft in progress");
    act(() => {
      triggerExternalRefresh?.();
    });

    await waitFor(() => expect((fieldForm.getByRole("textbox", { name: wt("PropertyName") }) as HTMLInputElement).value).toBe("Meeting Notes"));
    expect((fieldForm.getByRole("textbox", { name: wt("Description") }) as HTMLInputElement).value).toBe("Draft in progress");
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(patchCalls).toHaveLength(0);
  });

  it("strips deleted fields from dirty fullText draft when definitionETag advances", async () => {
    const user = userEvent.setup();
    const base = makeSettingsTable();
    const initialTable: Table = {
      ...base,
      fields: [
        ...base.fields,
        { ...rowField("fld_summary", "Summary", "text"), fullTextEligible: true, fullTextSelected: false },
      ],
      fullText: ["fld_name", "fld_notes"],
    };
    const patchCalls: Array<{ path: string; body: Record<string, unknown> }> = [];

    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push({ path: String(path), body });
      return ok({
        requestID: String(body.requestID ?? "req_m2_del"),
        status: "committed",
        committed: true,
        items: [{ action: "tableSettings", nodeID: initialTable.id, definitionETag: "d3", status: "applied" }],
      });
    });

    let triggerDeleteNotes: (() => void) | undefined;

    function DeleteFieldSyncHarness() {
      const [table, setTable] = useState(initialTable);
      triggerDeleteNotes = () =>
        setTable((prev) => ({
          ...prev,
          definitionETag: "d2",
          fields: prev.fields.filter((f) => f.id !== "fld_notes"),
          fullText: prev.fullText.filter((id) => id !== "fld_notes"),
        }));
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const next = { ...table, definitionETag: item?.definitionETag ?? table.definitionETag };
          setTable(next);
          return next;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} />;
    }

    render(<DeleteFieldSyncHarness />);
    const dialog = within(await screen.findByRole("dialog"));

    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabSearchIndex")) }));
    await user.click(dialog.getByRole("switch", { name: `${wt("FullText")} Summary` }));

    act(() => {
      triggerDeleteNotes?.();
    });

    await user.click(dialog.getByRole("button", { name: wt("SettingsApplyChanges") }));
    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0].body).toMatchObject({
      ifDefinitionETag: "d2",
      fullText: ["fld_name", "fld_summary"],
    });
  });

  it("exits inline delete confirmation on Escape before closing TableSettings dialog", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    const onCloseSpy = vi.fn();

    function EscapeHarness() {
      const tools = useTableTools(initialTable, initialTable.defaultView, false, async () => initialTable, () => {});
      return <TableSettings table={initialTable} view={initialTable.defaultView} tools={{ ...tools, close: onCloseSpy }} />;
    }

    render(<EscapeHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    await user.click(dialog.getByRole("button", { name: wt("DeleteTable") }));
    expect(dialog.getByText(wt("SettingsDeleteConfirmInline"))).toBeTruthy();

    await user.keyboard("{Escape}");
    expect(dialog.queryByText(wt("SettingsDeleteConfirmInline"))).toBeNull();
    expect(onCloseSpy).not.toHaveBeenCalled();
  });
});

describe("TableSettingsSaveQueue", () => {
  it("coalesces duplicate pending keys, chains definitionETag, retries once on safe 409, and reports inline conflict when server changed target prop", async () => {
    const base = makeSettingsTable();
    let currentServerTable: Table = { ...base, definitionETag: "d1", name: "Orders" };
    const sent: Array<{ etag: string; value: string }> = [];
    let releaseFirst!: () => void;
    const firstGate = new Promise<void>((resolve) => {
      releaseFirst = resolve;
    });

    const queue = new TableSettingsSaveQueue({
      getDefinitionETag: () => currentServerTable.definitionETag,
      readLatestTable: async () => currentServerTable,
    });

    queue.enqueue<string>({
      key: "table:name",
      baseline: "Orders",
      readServerValue: (t) => t.name,
      execute: async (etag, reqID) => {
        sent.push({ etag, value: "First" });
        await firstGate;
        currentServerTable = { ...currentServerTable, name: "First", definitionETag: "d2" };
        return {
          requestID: reqID,
          status: "committed",
          committed: true,
          items: [{ nodeID: base.id, action: "tableSettings", status: "applied", definitionETag: "d2" }],
        } as Receipt;
      },
    });

    queue.enqueue<string>({
      key: "field:fld_notes:desc",
      baseline: "",
      readServerValue: (t) => t.fields.find((f) => f.id === "fld_notes")?.description ?? "",
      execute: async (etag, reqID) => {
        sent.push({ etag, value: "ShouldBeCoalesced" });
        return { requestID: reqID, atomicity: "atomic", status: "committed", committed: true, items: [] } as Receipt;
      },
    });

    let safeRetryCommitted = false;
    queue.enqueue<string>({
      key: "field:fld_notes:desc",
      baseline: "ignored-coalesced-baseline",
      readServerValue: (t) => t.fields.find((f) => f.id === "fld_notes")?.description ?? "",
      execute: async (etag, reqID) => {
        sent.push({ etag, value: "FinalDesc" });
        if (etag === "d2") {
          currentServerTable = { ...currentServerTable, definitionETag: "d3" };
          throw new ApiError(409, "conflict", "", { code: "etag_conflict" }, "etag_conflict");
        }
        currentServerTable = {
          ...currentServerTable,
          definitionETag: "d4",
          fields: currentServerTable.fields.map((f) =>
            f.id === "fld_notes" ? { ...f, description: "FinalDesc" } : f,
          ),
        };
        return {
          requestID: reqID,
          status: "committed",
          committed: true,
          items: [{ nodeID: base.id, action: "configure", status: "applied", definitionETag: "d4" }],
        } as Receipt;
      },
      onCommitted: () => {
        safeRetryCommitted = true;
      },
    });

    let conflictReported = false;
    queue.enqueue<string>({
      key: "table:name:conflict",
      baseline: "StaleName",
      readServerValue: (t) => t.name,
      execute: async (etag, reqID) => {
        sent.push({ etag, value: "WillConflict" });
        return {
          requestID: reqID,
          status: "failed",
          error: { code: "etag_conflict", message: "Changed elsewhere" },
        } as Receipt;
      },
      onConflict: () => {
        conflictReported = true;
      },
    });

    releaseFirst();

    await waitFor(() => expect(queue.pendingCount).toBe(0));
    expect(safeRetryCommitted).toBe(true);
    expect(conflictReported).toBe(true);
    expect(sent).toEqual([
      { etag: "d1", value: "First" },
      { etag: "d2", value: "FinalDesc" },
      { etag: "d3", value: "FinalDesc" },
    ]);
  });

  it("M1: validates every queued item independently after an external 409 reload without overwriting concurrent edits, while safely retrying untouched sibling props", async () => {
    const base = makeSettingsTable();
    let serverTable: Table = { ...base, definitionETag: "d1" };
    let releaseFirst!: () => void;
    const firstGate = new Promise<void>((resolve) => {
      releaseFirst = resolve;
    });
    const writes: Array<{ key: string; etag: string }> = [];

    const queue = new TableSettingsSaveQueue({
      getDefinitionETag: () => serverTable.definitionETag,
      readLatestTable: async () => serverTable,
    });

    let conflictName = false;
    let conflictDesc = false;
    let committedUntouched = false;

    queue.enqueue<string>({
      key: "field:fld_status:name",
      baseline: "Status",
      readServerValue: (t) => t.fields.find((f) => f.id === "fld_status")?.name ?? "",
      execute: async (etag, reqID) => {
        writes.push({ key: "name", etag });
        await firstGate;
        return {
          requestID: reqID,
          status: "failed",
          error: { code: "etag_conflict", message: "Changed elsewhere" },
        } as Receipt;
      },
      onConflict: () => {
        conflictName = true;
      },
    });

    queue.enqueue<string>({
      key: "field:fld_status:description",
      baseline: "",
      readServerValue: (t) => t.fields.find((f) => f.id === "fld_status")?.description ?? "",
      execute: async (etag, reqID) => {
        writes.push({ key: "desc", etag });
        return {
          requestID: reqID,
          atomicity: "atomic",
          status: "committed",
          committed: true,
          items: [{ nodeID: base.id, action: "configure", status: "applied", definitionETag: "d3" }],
        } as Receipt;
      },
      onConflict: () => {
        conflictDesc = true;
      },
    });

    queue.enqueue<string>({
      key: "field:fld_notes:description",
      baseline: "",
      readServerValue: (t) => t.fields.find((f) => f.id === "fld_notes")?.description ?? "",
      execute: async (etag, reqID) => {
        writes.push({ key: "notes_desc", etag });
        return {
          requestID: reqID,
          atomicity: "atomic",
          status: "committed",
          committed: true,
          items: [{ nodeID: base.id, action: "configure", status: "applied", definitionETag: "d3" }],
        } as Receipt;
      },
      onCommitted: () => {
        committedUntouched = true;
      },
    });

    serverTable = {
      ...serverTable,
      definitionETag: "d2",
      fields: serverTable.fields.map((f) =>
        f.id === "fld_status" ? { ...f, name: "Concurrent", description: "Concurrency retained?" } : f,
      ),
    };
    releaseFirst();

    await waitFor(() => expect(queue.pendingCount).toBe(0));
    expect(conflictName).toBe(true);
    expect(conflictDesc).toBe(true);
    expect(committedUntouched).toBe(true);
    expect(writes).toEqual([
      { key: "name", etag: "d1" },
      { key: "notes_desc", etag: "d2" },
    ]);
  });

  it("M2: merges decimals retry and inline Undo onto latest server currency (EUR) without reverting to stale USD", async () => {
    const user = userEvent.setup();
    const base = makeSettingsTable();
    const initialTable: Table = {
      ...base,
      fields: base.fields.map((f) =>
        f.id === "fld_amount"
          ? { ...f, config: { format: "currency", currency: "USD", decimals: 2 } }
          : f,
      ),
    };
    let serverTable: Table = {
      ...initialTable,
      definitionETag: "d2",
      fields: initialTable.fields.map((f) =>
        f.id === "fld_amount"
          ? { ...f, config: { format: "currency", currency: "EUR", decimals: 2 } }
          : f,
      ),
    };
    const sentConfigs: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(structuredClone(serverTable)));
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: { ifDefinitionETag?: string; config?: Record<string, unknown>; requestID?: string } }).body;
      if (body.ifDefinitionETag !== serverTable.definitionETag) {
        return ok({
          requestID: String(body.requestID ?? "req_c"),
          status: "failed",
          error: { code: "etag_conflict", message: "etag_conflict" },
        });
      }
      sentConfigs.push(body.config ?? {});
      const nextETag = serverTable.definitionETag === "d2" ? "d3" : "d4";
      serverTable = {
        ...serverTable,
        definitionETag: nextETag,
        fields: serverTable.fields.map((f) =>
          f.id === "fld_amount" ? { ...f, config: { ...f.config, ...(body.config ?? {}) } } : f,
        ),
      };
      return ok({
        requestID: String(body.requestID ?? "req_ok"),
        status: "committed",
        committed: true,
        items: [{ nodeID: base.id, fieldID: "fld_amount", action: "configure", status: "applied", definitionETag: nextETag }],
      });
    });

    function CurrencyHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async () => {
          const copy = structuredClone(serverTable);
          setTable(copy);
          return copy;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_amount" />;
    }

    render(<CurrencyHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const decimalsInput = dialog.getByLabelText(wt("Decimals")) as HTMLInputElement;
    await user.clear(decimalsInput);
    await user.type(decimalsInput, "3");
    await user.tab();

    await waitFor(() => expect(sentConfigs).toHaveLength(1));
    expect(sentConfigs[0]).toEqual({ format: "currency", currency: "EUR", decimals: 3 });

    const undoBar = await dialog.findByRole("status");
    await user.click(within(undoBar).getByRole("button", { name: wt("SettingsUndo") }));

    await waitFor(() => expect(sentConfigs).toHaveLength(2));
    expect(sentConfigs[1]).toEqual({ format: "currency", currency: "EUR", decimals: 2 });
  });

  it("M3: keeps newer in-flight name and fullText drafts dirty when an earlier PATCH receipt arrives", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    let releaseNamePatch!: () => void;
    const nameGate = new Promise<void>((resolve) => {
      releaseNamePatch = resolve;
    });
    let releaseFullTextPatch!: () => void;
    const fullTextGate = new Promise<void>((resolve) => {
      releaseFullTextPatch = resolve;
    });
    const patchBodies: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchBodies.push(body);
      if (body.name === "First.data") {
        await nameGate;
        return ok({
          requestID: String(body.requestID),
          status: "committed",
          committed: true,
          items: [{ nodeID: initialTable.id, action: "tableSettings", status: "applied", definitionETag: "d2" }],
        });
      }
      if (Array.isArray(body.fullText)) {
        await fullTextGate;
        return ok({
          requestID: String(body.requestID),
          status: "committed",
          committed: true,
          items: [{ nodeID: initialTable.id, action: "tableSettings", status: "applied", definitionETag: "d3" }],
        });
      }
      return ok({
        requestID: String(body.requestID),
        status: "committed",
        committed: true,
        items: [{ nodeID: initialTable.id, action: "tableSettings", status: "applied", definitionETag: "d4" }],
      });
    });

    function DraftRaceHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const last = patchBodies[patchBodies.length - 1] ?? {};
          const next: Table = {
            ...table,
            definitionETag: item?.definitionETag ?? table.definitionETag,
            ...(typeof last.name === "string" ? { name: last.name } : {}),
            ...(Array.isArray(last.fullText) ? { fullText: last.fullText as string[] } : {}),
          };
          setTable(next);
          return next;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} />;
    }

    render(<DraftRaceHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const nameInput = dialog.getByRole("textbox", { name: wt("Name") }) as HTMLInputElement;
    await user.clear(nameInput);
    await user.type(nameInput, "First.data{Enter}");
    await waitFor(() => expect(patchBodies).toHaveLength(1));

    await user.clear(nameInput);
    await user.type(nameInput, "Second.data");
    releaseNamePatch();

    await waitFor(() => expect(nameInput.value).toBe("Second.data"));
    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabSearchIndex")) }));
    await user.click(dialog.getByRole("switch", { name: `${wt("FullText")} Notes` }));
    await user.click(dialog.getByRole("button", { name: wt("SettingsApplyChanges") }));
    await waitFor(() => expect(patchBodies.some((b) => Array.isArray(b.fullText))).toBe(true));

    const nameSwitch = dialog.getByRole("switch", { name: `${wt("FullText")} Name` });
    await user.click(nameSwitch);
    releaseFullTextPatch();

    await waitFor(() => expect(nameSwitch.getAttribute("data-state")).toBe("unchecked"));
    expect(dialog.getByRole("button", { name: wt("SettingsApplyChanges") })).toBeTruthy();
  });

  it("M4: column header Edit property shares TableSettingsSaveQueue and keeps inspector open across name, description, and option rename", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    const patchCalls: Array<Record<string, unknown>> = [];
    let etagSeq = 1;

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push(body);
      etagSeq++;
      return ok({
        requestID: String(body.requestID ?? "req_hdr"),
        status: "committed",
        committed: true,
        items: [{ nodeID: initialTable.id, fieldID: "fld_status", action: "configure", status: "applied", definitionETag: `d${etagSeq}` }],
      });
    });

    function HeaderInspectorHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const last = patchCalls[patchCalls.length - 1] ?? {};
          const next: Table = {
            ...table,
            definitionETag: item?.definitionETag ?? table.definitionETag,
            fields: table.fields.map((f) => {
              if (f.id !== "fld_status") return f;
              let opts = f.config.options ?? [];
              const ops = last.optionOps as Array<{ op: string; id?: string; name?: string }> | undefined;
              if (ops) {
                for (const op of ops) {
                  if (op.op === "patch" && op.id && op.name) {
                    opts = opts.map((o) => (o.id === op.id ? { ...o, name: op.name! } : o));
                  }
                }
              }
              return {
                ...f,
                ...(typeof last.name === "string" ? { name: last.name } : {}),
                ...(typeof last.description === "string" ? { description: last.description } : {}),
                config: { ...f.config, options: opts },
              };
            }),
          };
          setTable(next);
          return next;
        },
        () => {},
      );
      return (
        <>
          <button type="button" onClick={() => tools.open("FieldSettings", "fld_status")}>
            OpenHeaderEdit
          </button>
          <TableTools table={table} view={table.defaultView} tools={tools} rowsKey={table.definitionETag} />
        </>
      );
    }

    render(<HeaderInspectorHarness />);
    await user.click(screen.getByRole("button", { name: "OpenHeaderEdit" }));
    const sidePanel = within(await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Status` }));
    expect(screen.queryByRole("dialog")).toBeNull();
    const form = within(sidePanel.getByTestId("field-config-form-fld_status"));

    const propName = form.getByRole("textbox", { name: wt("PropertyName") });
    await user.clear(propName);
    await user.type(propName, "RenamedHeader");
    await user.tab();

    const desc = form.getByRole("textbox", { name: wt("Description") });
    await user.type(desc, "Header note");
    await user.tab();

    const openOpt = form.getByDisplayValue("Open");
    await user.clear(openOpt);
    await user.type(openOpt, "Urgent");
    await user.tab();

    await waitFor(() => expect(patchCalls).toHaveLength(3));
    expect(patchCalls[0]).toMatchObject({ name: "RenamedHeader", ifDefinitionETag: "d1" });
    expect(patchCalls[1]).toMatchObject({ description: "Header note", ifDefinitionETag: "d2" });
    expect(patchCalls[2]).toMatchObject({ optionOps: [{ op: "patch", id: "opt_open", name: "Urgent" }], ifDefinitionETag: "d3" });
    expect(screen.getByRole("complementary")).toBeTruthy();
    expect(sidePanel.getByRole("button", { name: wt("SettingsUndo") })).toBeTruthy();
  });

  it("M9: requires inline preview before committing lossless withTime toggle and excludes convertible samples from LossyChangeSamples", async () => {
    const user = userEvent.setup();
    const base = makeSettingsTable();
    const dateField = { ...rowField("fld_due", "Due", "date"), config: {} };
    const initialTable: Table = { ...base, fields: [...base.fields, dateField] };
    const convertCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      if (String(path).includes("/convert")) {
        const body = (options as { body: Record<string, unknown> }).body;
        convertCalls.push(body);
        if (body.preview) {
          return ok({
            kind: "preview",
            action: "convertField",
            tableID: initialTable.id,
            path: initialTable.path,
            definitionETag: initialTable.definitionETag,
            fieldID: "fld_due",
            tableETag: initialTable.tableETag,
            requiresClear: false,
            counts: { rows: 0, missing: 0, null: 0, stored: 0, nonEmpty: 0, convertible: 0, unconvertible: 0, clearCount: 0, takeoverCount: 0, affectedRows: 0 },
            blockers: [],
            views: [],
            samples: [],
            indexes: [],
            fullText: [],
            newOptions: [],
            dependents: [],
          });
        }
        return ok({
          requestID: String(body.requestID),
          status: "committed",
          committed: true,
          items: [{ nodeID: initialTable.id, fieldID: "fld_due", action: "convertField", status: "applied", definitionETag: "d2" }],
        });
      }
      return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
    });

    function DateConvertHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const next = { ...table, definitionETag: item?.definitionETag ?? table.definitionETag };
          setTable(next);
          return next;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_due" />;
    }

    render(<DateConvertHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    await user.click(dialog.getByRole("switch", { name: wt("WithTime") }));
    await user.click(dialog.getByRole("button", { name: wt("PreviewImpact") }));

    await waitFor(() => expect(convertCalls).toHaveLength(1));
    expect(convertCalls[0]).toMatchObject({ preview: true });
    expect(dialog.getByRole("button", { name: wt("Convert") })).toBeTruthy();

    await user.click(dialog.getByRole("button", { name: wt("Convert") }));
    await waitFor(() => expect(convertCalls).toHaveLength(2));
    expect(convertCalls[1]).not.toHaveProperty("preview");

    cleanup();
    const { container } = render(
      <LossyChangeSamples
        impact={{
          kind: "preview",
          action: "convertField",
          tableID: "t1",
          path: "/t1.data",
          definitionETag: "d1",
          fieldID: "f1",
          tableETag: "te1",
          requiresClear: true,
          counts: { rows: 3, missing: 0, null: 0, stored: 3, nonEmpty: 3, convertible: 2, unconvertible: 1, clearCount: 1, takeoverCount: 0, affectedRows: 1 },
          blockers: [],
          views: [],
          samples: [
            { rowID: "r1", before: "1", after: 1, afterMissing: false, reason: "" },
            { rowID: "r2", before: "2", after: 2, afterMissing: false, reason: "" },
            { rowID: "r3", before: "not-a-num", afterMissing: true, reason: "invalid_number" },
          ],
          indexes: [],
          fullText: [],
          newOptions: [],
          dependents: [],
        }}
      />,
    );
    expect(container.textContent).toContain("not-a-num");
    expect(container.textContent).not.toContain("“1”");
    expect(container.textContent).not.toContain("“2”");
  });

  it("R3-M1 (sequential): queued currency PATCH uses latest committed decimals instead of stale React table snapshot", async () => {
    const user = userEvent.setup();
    const base = makeSettingsTable();
    const initialTable: Table = {
      ...base,
      definitionETag: "d13",
      fields: base.fields.map((f) =>
        f.id === "fld_amount"
          ? { ...f, config: { format: "currency", currency: "EUR", decimals: 2 } }
          : f,
      ),
    };
    let serverTable: Table = structuredClone(initialTable);
    let etagNum = 13;
    let releaseFirstPatch!: () => void;
    const firstPatchGate = new Promise<void>((resolve) => {
      releaseFirstPatch = resolve;
    });
    const sentPatches: Array<{ etag: string; config: Record<string, unknown> }> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(structuredClone(serverTable)));
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: { ifDefinitionETag?: string; config?: Record<string, unknown>; requestID?: string } }).body;
      const patchIndex = sentPatches.length;
      sentPatches.push({ etag: String(body.ifDefinitionETag ?? ""), config: structuredClone(body.config ?? {}) });
      if (patchIndex === 0) {
        await firstPatchGate;
      }
      etagNum++;
      const nextETag = `d${etagNum}`;
      serverTable = {
        ...serverTable,
        definitionETag: nextETag,
        fields: serverTable.fields.map((f) =>
          f.id === "fld_amount" ? { ...f, config: { ...f.config, ...(body.config ?? {}) } } : f,
        ),
      };
      return ok({
        requestID: String(body.requestID ?? "req_m1"),
        status: "committed",
        committed: true,
        items: [{ nodeID: base.id, fieldID: "fld_amount", action: "configure", status: "applied", definitionETag: nextETag }],
      });
    });

    function SequentialHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async () => {
          const copy = structuredClone(serverTable);
          setTable(copy);
          return copy;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_amount" />;
    }

    render(<SequentialHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const decimalsInput = dialog.getByLabelText(wt("Decimals")) as HTMLInputElement;
    const currencyInput = dialog.getByLabelText(wt("Currency")) as HTMLInputElement;

    await user.clear(decimalsInput);
    await user.type(decimalsInput, "3");
    await user.click(currencyInput);
    await waitFor(() => expect(sentPatches).toHaveLength(1));

    await user.clear(currencyInput);
    await user.type(currencyInput, "JPY");
    await user.tab();

    releaseFirstPatch();

    await waitFor(() => expect(sentPatches).toHaveLength(2));
    expect(sentPatches[0]).toEqual({ etag: "d13", config: { format: "currency", currency: "EUR", decimals: 3 } });
    expect(sentPatches[1]).toEqual({ etag: "d14", config: { format: "currency", currency: "JPY", decimals: 3 } });
    expect(serverTable.fields.find((f) => f.id === "fld_amount")?.config).toEqual({
      format: "currency",
      currency: "JPY",
      decimals: 3,
    });
  });

  it("R3-M1 (concurrent remote description): safe retry of decimals followed by queued currency persists JPY/3 and retains remote description", async () => {
    const user = userEvent.setup();
    const base = makeSettingsTable();
    const initialTable: Table = {
      ...base,
      definitionETag: "d13",
      fields: base.fields.map((f) =>
        f.id === "fld_amount"
          ? { ...f, description: "", config: { format: "currency", currency: "EUR", decimals: 2 } }
          : f,
      ),
    };
    let serverTable: Table = structuredClone(initialTable);
    let etagNum = 13;
    let releaseFirstPatch!: () => void;
    const firstPatchGate = new Promise<void>((resolve) => {
      releaseFirstPatch = resolve;
    });
    const committedPatches: Array<{ etag: string; config: Record<string, unknown> }> = [];
    let firstAttemptSeen = false;

    vi.spyOn(client, "GET").mockImplementation(async () => ok(structuredClone(serverTable)));
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: { ifDefinitionETag?: string; config?: Record<string, unknown>; requestID?: string } }).body;
      if (!firstAttemptSeen) {
        firstAttemptSeen = true;
        await firstPatchGate;
      }
      if (body.ifDefinitionETag !== serverTable.definitionETag) {
        return ok({
          requestID: String(body.requestID ?? "req_conflict"),
          status: "failed",
          error: { code: "etag_conflict", message: "etag_conflict" },
        });
      }
      committedPatches.push({ etag: String(body.ifDefinitionETag ?? ""), config: structuredClone(body.config ?? {}) });
      etagNum++;
      const nextETag = `d${etagNum}`;
      serverTable = {
        ...serverTable,
        definitionETag: nextETag,
        fields: serverTable.fields.map((f) =>
          f.id === "fld_amount" ? { ...f, config: { ...f.config, ...(body.config ?? {}) } } : f,
        ),
      };
      return ok({
        requestID: String(body.requestID ?? "req_ok"),
        status: "committed",
        committed: true,
        items: [{ nodeID: base.id, fieldID: "fld_amount", action: "configure", status: "applied", definitionETag: nextETag }],
      });
    });

    function ConcurrentRetryHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async () => {
          const copy = structuredClone(serverTable);
          setTable(copy);
          return copy;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_amount" />;
    }

    render(<ConcurrentRetryHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const decimalsInput = dialog.getByLabelText(wt("Decimals")) as HTMLInputElement;
    const currencyInput = dialog.getByLabelText(wt("Currency")) as HTMLInputElement;

    await user.clear(decimalsInput);
    await user.type(decimalsInput, "3");
    await user.click(currencyInput);
    await waitFor(() => expect(firstAttemptSeen).toBe(true));

    etagNum = 14;
    serverTable = {
      ...serverTable,
      definitionETag: "d14",
      fields: serverTable.fields.map((f) =>
        f.id === "fld_amount" ? { ...f, description: "Remote note" } : f,
      ),
    };

    await user.clear(currencyInput);
    await user.type(currencyInput, "JPY");
    await user.tab();

    releaseFirstPatch();

    await waitFor(() => expect(committedPatches).toHaveLength(2));
    expect(committedPatches[0]).toEqual({ etag: "d14", config: { format: "currency", currency: "EUR", decimals: 3 } });
    expect(committedPatches[1]).toEqual({ etag: "d15", config: { format: "currency", currency: "JPY", decimals: 3 } });
    const finalField = serverTable.fields.find((f) => f.id === "fld_amount")!;
    expect(finalField.config).toEqual({ format: "currency", currency: "JPY", decimals: 3 });
    expect(finalField.description).toBe("Remote note");
  });

  it("R3-M2: decimals receipt arrival preserves focused in-progress currency draft (EUR) and persists EUR/3 on blur", async () => {
    const user = userEvent.setup();
    const base = makeSettingsTable();
    const initialTable: Table = {
      ...base,
      definitionETag: "d1",
      fields: base.fields.map((f) =>
        f.id === "fld_amount"
          ? { ...f, config: { format: "currency", currency: "JPY", decimals: 2 } }
          : f,
      ),
    };
    let serverTable: Table = structuredClone(initialTable);
    let etagNum = 1;
    let releaseDecimalsPatch!: () => void;
    const decimalsGate = new Promise<void>((resolve) => {
      releaseDecimalsPatch = resolve;
    });
    const sentConfigs: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(structuredClone(serverTable)));
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: { config?: Record<string, unknown>; requestID?: string } }).body;
      const idx = sentConfigs.length;
      sentConfigs.push(structuredClone(body.config ?? {}));
      if (idx === 0) {
        await decimalsGate;
      }
      etagNum++;
      const nextETag = `d${etagNum}`;
      serverTable = {
        ...serverTable,
        definitionETag: nextETag,
        fields: serverTable.fields.map((f) =>
          f.id === "fld_amount" ? { ...f, config: { ...f.config, ...(body.config ?? {}) } } : f,
        ),
      };
      return ok({
        requestID: String(body.requestID ?? "req_m2"),
        status: "committed",
        committed: true,
        items: [{ nodeID: base.id, fieldID: "fld_amount", action: "configure", status: "applied", definitionETag: nextETag }],
      });
    });

    function DraftIsolationHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async () => {
          const copy = structuredClone(serverTable);
          setTable(copy);
          return copy;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_amount" />;
    }

    render(<DraftIsolationHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const decimalsInput = dialog.getByLabelText(wt("Decimals")) as HTMLInputElement;
    const currencyInput = dialog.getByLabelText(wt("Currency")) as HTMLInputElement;

    await user.clear(decimalsInput);
    await user.type(decimalsInput, "3");
    await user.click(currencyInput);
    await waitFor(() => expect(sentConfigs).toHaveLength(1));

    await user.clear(currencyInput);
    await user.type(currencyInput, "EUR");
    expect(document.activeElement).toBe(currencyInput);

    releaseDecimalsPatch();

    await waitFor(() => expect(serverTable.definitionETag).toBe("d2"));
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.activeElement).toBe(currencyInput);
    expect(currencyInput.value).toBe("EUR");
    expect(sentConfigs).toHaveLength(1);

    await user.tab();
    await waitFor(() => expect(sentConfigs).toHaveLength(2));
    expect(sentConfigs[1]).toEqual({ format: "currency", currency: "EUR", decimals: 3 });
    expect(serverTable.fields.find((f) => f.id === "fld_amount")?.config).toEqual({
      format: "currency",
      currency: "EUR",
      decimals: 3,
    });
  });

  it("Wave 2: edits table description with live Agent schema preview and configures text field display mode", async () => {
    const user = userEvent.setup();
    let serverTable: Table = {
      ...makeSettingsTable(),
      description: "Initial customer orders ledger",
    };
    const patchCalls: Array<{ path: string; body: Record<string, unknown> }> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(structuredClone(serverTable)));
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      if (String(path).includes("/api/v1/call")) {
        return ok({
          output: JSON.stringify({
            table: {
              id: serverTable.id,
              path: serverTable.path,
              name: serverTable.name,
              description: serverTable.description,
              rowCount: 1,
            },
            text: `${serverTable.path} (${serverTable.id}) primary=Name\n${serverTable.description ?? ""}\nName (text)`,
          }),
        });
      }
      if (String(path).includes("/rows/window")) {
        const reqFields = (body.fields as string[] | undefined) ?? ["fld_notes"];
        return ok({
          kind: "rows",
          tableID: serverTable.id,
          definitionETag: serverTable.definitionETag,
          fields: serverTable.fields
            .filter((f) => reqFields.includes(f.id))
            .map((f) => ({ id: f.id, name: f.name, kind: f.kind })),
          items: [
            {
              rowID: "r1",
              etag: "e1",
              values: { fld_notes: "Long paragraph ".repeat(16) },
            },
          ],
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push({ path: String(path), body });
      if (String(path) === "/api/v1/workspace/tables/{id}") {
        if (typeof body.description === "string") {
          serverTable = { ...serverTable, description: body.description };
        }
        return ok({
          requestID: String(body.requestID ?? "req_desc"),
          status: "committed",
          committed: true,
          items: [{ action: "tableSettings", nodeID: serverTable.id, definitionETag: serverTable.definitionETag, status: "applied" }],
        });
      }
      if (String(path) === "/api/v1/workspace/tables/{id}/fields/{fid}") {
        const fid = String((options as { params: { path: { fid: string } } }).params.path.fid);
        const nextETag = "d2";
        serverTable = {
          ...serverTable,
          definitionETag: nextETag,
          fields: serverTable.fields.map((f) =>
            f.id === fid ? { ...f, config: { ...f.config, ...(body.config as Record<string, unknown>) } } : f,
          ),
        };
        return ok({
          requestID: String(body.requestID ?? "req_disp"),
          status: "committed",
          committed: true,
          items: [{ action: "configure", nodeID: serverTable.id, fieldID: fid, definitionETag: nextETag, status: "applied" }],
        });
      }
      throw new Error(`Unexpected PATCH ${String(path)}`);
    });

    function Wave2Harness() {
      const [table, setTable] = useState(serverTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async () => {
          const copy = structuredClone(serverTable);
          setTable(copy);
          return copy;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} />;
    }

    render(<Wave2Harness />);
    const dialog = within(await screen.findByRole("dialog"));
    const preview = dialog.getByLabelText(wt("TableAgentSchemaPreview"));
    expect(preview.textContent).toContain("Initial customer orders ledger");

    const descBox = dialog.getByRole("textbox", { name: wt("TableDescriptionLabel") });
    await user.clear(descBox);
    await user.type(descBox, "Tracks quarterly enterprise contracts");
    expect(preview.textContent).toContain("Tracks quarterly enterprise contracts");

    await user.tab();
    await waitFor(() =>
      expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}" && c.body.description === "Tracks quarterly enterprise contracts")).toBe(true),
    );
    expect(serverTable.definitionETag).toBe("d1");

    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabFields")) }));
    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Notes` }));
    const notesForm = within(dialog.getByTestId("field-config-form-fld_notes"));

    const displayGroup = await notesForm.findByRole("radiogroup", { name: wt("TextDisplayMode") });
    await waitFor(() => expect(displayGroup.textContent).toContain(wt("TextDisplayLongBadge")));

    await user.click(within(displayGroup).getByRole("radio", { name: new RegExp(wt("TextDisplayShort")) }));
    await waitFor(() =>
      expect(
        patchCalls.some(
          (c) =>
            c.path === "/api/v1/workspace/tables/{id}/fields/{fid}" &&
            (c.body.config as { display?: string } | undefined)?.display === "short",
        ),
      ).toBe(true),
    );
  });

  it("M4: undoing the first display change on a legacy text field sends explicit empty display to restore auto mode", async () => {
    const user = userEvent.setup();
    let etagNum = 1;
    let serverTable: Table = {
      ...makeSettingsTable(),
      fields: makeSettingsTable().fields.map((f) => (f.id === "fld_notes" ? { ...f, config: {} } : f)),
    };
    const sentConfigs: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(structuredClone(serverTable)));
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      if (String(path).includes("/api/v1/call")) {
        return ok({
          output: JSON.stringify({
            table: {
              id: serverTable.id,
              path: serverTable.path,
              name: serverTable.name,
              description: serverTable.description,
              rowCount: 1,
            },
            text: `${serverTable.path} (${serverTable.id}) primary=Name\n${serverTable.description ?? ""}\nName (text)`,
          }),
        });
      }
      if (String(path).includes("/rows/window")) {
        const reqFields = (body.fields as string[] | undefined) ?? ["fld_notes"];
        return ok({
          kind: "rows",
          tableID: serverTable.id,
          definitionETag: serverTable.definitionETag,
          fields: serverTable.fields
            .filter((f) => reqFields.includes(f.id))
            .map((f) => ({ id: f.id, name: f.name, kind: f.kind })),
          items: [{ rowID: "r1", etag: "e1", values: { fld_notes: "short note" } }],
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}/fields/{fid}") {
        const body = (options as { body: { config?: Record<string, unknown>; requestID?: string } }).body;
        const cfgPatch = body.config ?? {};
        sentConfigs.push(cfgPatch);
        const current = serverTable.fields.find((f) => f.id === "fld_notes")!.config;
        const merged: Record<string, unknown> = { ...current, ...cfgPatch };
        if (merged.display === "") {
          delete merged.display;
        }
        const changed = JSON.stringify(merged) !== JSON.stringify(current);
        if (changed) etagNum++;
        const nextETag = `d${etagNum}`;
        serverTable = {
          ...serverTable,
          definitionETag: nextETag,
          fields: serverTable.fields.map((f) =>
            f.id === "fld_notes" ? { ...f, config: merged as Table["fields"][number]["config"] } : f,
          ),
        };
        return ok({
          requestID: String(body.requestID ?? "req_m4"),
          status: "committed",
          committed: true,
          items: [{ action: "configure", nodeID: serverTable.id, fieldID: "fld_notes", definitionETag: nextETag, status: changed ? "applied" : "unchanged" }],
        });
      }
      throw new Error(`Unexpected PATCH ${String(path)}`);
    });

    function UndoDisplayHarness() {
      const [table, setTable] = useState(serverTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async () => {
          const copy = structuredClone(serverTable);
          setTable(copy);
          return copy;
        },
        () => {},
      );
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_notes" />;
    }

    render(<UndoDisplayHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const notesForm = within(dialog.getByTestId("field-config-form-fld_notes"));
    const displayGroup = await notesForm.findByRole("radiogroup", { name: wt("TextDisplayMode") });
    await waitFor(() => expect(displayGroup.textContent).toContain(wt("TextDisplayShortBadge")));

    await user.click(within(displayGroup).getByRole("radio", { name: new RegExp(wt("TextDisplayLong")) }));
    await waitFor(() => expect(sentConfigs).toHaveLength(1));
    expect(sentConfigs[0]).toEqual({ display: "long" });
    expect(serverTable.fields.find((f) => f.id === "fld_notes")?.config.display).toBe("long");

    const undoBtn = await dialog.findByRole("button", { name: wt("SettingsUndo") });
    await user.click(undoBtn);
    await waitFor(() => expect(sentConfigs).toHaveLength(2));
    expect(sentConfigs[1]).toEqual({ display: "" });
    expect(serverTable.fields.find((f) => f.id === "fld_notes")?.config.display).toBeUndefined();
    await waitFor(() => expect(displayGroup.textContent).toContain(wt("TextDisplayShortBadge")));
  });
});
