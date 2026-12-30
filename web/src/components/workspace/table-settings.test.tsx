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
import { TableTools, useTableTools } from "./definition";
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
  it("switches across all 5 sections: General instant rename + explicit Primary, Fields master-detail + option usage + sync order + create field, Views, Search & indexes, and inline Danger Zone delete using UUIDv7", async () => {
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
    expect(dialog.getAllByRole("tab")).toHaveLength(5);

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
    await user.type(fieldForm.getByRole("textbox", { name: wt("Description") }), "Long meeting notes{Enter}");
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}/fields/{fid}")).toBe(true));
    expect(patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}/fields/{fid}")!.body).toMatchObject({
      description: "Long meeting notes",
    });

    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Status` }));
    const statusForm = within(dialog.getByTestId("field-config-form-fld_status"));
    expect(await statusForm.findByText(/12/)).toBeTruthy();
    expect(statusForm.getByDisplayValue("Open")).toBeTruthy();
    expect(statusForm.getByDisplayValue("Done")).toBeTruthy();

    await user.click(dialog.getByRole("button", { name: wt("SyncFieldOrderToView") }));
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}/views/{vid}")).toBe(true));
    expect(patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}/views/{vid}")!.body).toMatchObject({
      fieldOrder: ["fld_name", "fld_notes", "fld_status", "fld_amount"],
    });

    await user.click(dialog.getByRole("button", { name: wt("NewField") }));
    const newFieldPop = await screen.findByRole("dialog", { name: wt("NewField") });
    await user.type(within(newFieldPop).getByRole("textbox", { name: wt("PropertyName") }), "Region");
    await user.click(within(newFieldPop).getByRole("button", { name: wt("AddField") }));
    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).toMatchObject({
      field: { name: "Region", kind: "text" },
    });

    await user.click(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabDanger")) }));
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
      return <TableSettings table={initialTable} view={initialTable.defaultView} tools={{ ...tools, close: onCloseSpy }} initialTab="danger" />;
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

    let conflictReported = "";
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
      onConflict: (_latest, message) => {
        conflictReported = message;
      },
    });

    releaseFirst();

    await waitFor(() => expect(queue.pendingCount).toBe(0));
    expect(safeRetryCommitted).toBe(true);
    expect(conflictReported).toBe("Changed elsewhere");
    expect(sent).toEqual([
      { etag: "d1", value: "First" },
      { etag: "d2", value: "FinalDesc" },
      { etag: "d3", value: "FinalDesc" },
      { etag: "d4", value: "WillConflict" },
    ]);
  });
});
