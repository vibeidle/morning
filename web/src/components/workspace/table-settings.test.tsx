// @vitest-environment jsdom
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import type { Table } from "@/lib/workspace-rows";
import { wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { TableTools, useTableTools } from "./definition";
import { TableSettings } from "./table-settings";

afterEach(() => {
  cleanup();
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

describe("3-Tab TableSettings & Shared FieldConfigForm (AC-4)", () => {
  it("switches across all 3 tabs: General rename/primary, Fields search/create/shared FieldConfigForm/sync order, and Advanced fullText/autoIndexes without a Record page tab", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    const patchCalls: Array<{ path: string; body: Record<string, unknown> }> = [];
    const postCalls: Array<{ path: string; body: Record<string, unknown> }> = [];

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
      if (String(path).includes("/fields/")) {
        const fid = (options as { params?: { path?: { fid?: string } } }).params?.path?.fid ?? "fld_notes";
        return ok({
          requestID: reqID,
          status: "committed",
          committed: true,
          items: [{ action: "configure", nodeID: initialTable.id, fieldID: fid, definitionETag: "d2", status: "applied" }],
        });
      }
      return ok({
        requestID: reqID,
        status: "committed",
        committed: true,
        items: [{ action: "tableSettings", nodeID: initialTable.id, definitionETag: "d2", status: "applied" }],
      });
    });

    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      postCalls.push({ path: String(path), body });
      const reqID = String(body.requestID ?? "req_post");
      return ok({
        requestID: reqID,
        status: "committed",
        committed: true,
        items: [{ action: "add", nodeID: initialTable.id, fieldID: "fld_created", definitionETag: "d2", status: "applied" }],
      });
    });

    function Harness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const next = { ...table, definitionETag: item?.definitionETag ?? table.definitionETag };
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
    expect(dialog.getAllByRole("tab")).toHaveLength(3);

    const nameInput = dialog.getByRole("textbox", { name: wt("Name") });
    await user.clear(nameInput);
    await user.type(nameInput, "Enterprise Orders");
    await user.selectOptions(dialog.getByRole("combobox", { name: wt("Primary") }), "fld_notes");

    await user.click(dialog.getByRole("tab", { name: wt("SettingsTabAdvanced") }));
    const autoSection = within(dialog.getByRole("region", { name: wt("AutoIndexes") }));
    expect(autoSection.getByText("wsai_orders_status")).toBeTruthy();
    expect(autoSection.getByText("Status")).toBeTruthy();
    expect(autoSection.getByText(wt("AutoIndexPriorityMatch"))).toBeTruthy();

    await user.click(dialog.getByRole("checkbox", { name: `${wt("FullText")} Notes` }));

    await user.click(dialog.getByRole("button", { name: wt("Save") }));
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}")).toBe(true));
    const tableSettingsBody = patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}")!.body;
    expect(tableSettingsBody).toMatchObject({
      name: "Enterprise Orders",
      primary: "fld_notes",
      fullText: ["fld_name", "fld_notes"],
    });
    expect(tableSettingsBody).not.toHaveProperty("recordPage");

    await user.click(dialog.getByRole("tab", { name: wt("SettingsTabFields") }));
    const search = dialog.getByRole("textbox", { name: wt("SearchFields") });
    await user.type(search, "Notes");
    expect(dialog.queryByText("Amount")).toBeNull();
    expect(dialog.getByText("Notes")).toBeTruthy();
    await user.clear(search);

    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Notes` }));
    const fieldForm = within(dialog.getByTestId("field-config-form-fld_notes"));
    await user.type(fieldForm.getByRole("textbox", { name: wt("Description") }), "Long meeting notes");
    await user.click(fieldForm.getByRole("button", { name: wt("Save") }));
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}/fields/{fid}")).toBe(true));
    expect(patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}/fields/{fid}")!.body).toMatchObject({
      description: "Long meeting notes",
    });

    await user.click(dialog.getByRole("button", { name: wt("SyncFieldOrderToView") }));
    await waitFor(() => expect(patchCalls.some((c) => c.path === "/api/v1/workspace/tables/{id}/views/{vid}")).toBe(true));
    expect(patchCalls.find((c) => c.path === "/api/v1/workspace/tables/{id}/views/{vid}")!.body).toMatchObject({
      fieldOrder: ["fld_name", "fld_notes", "fld_status", "fld_amount"],
    });

    await user.click(dialog.getByRole("button", { name: wt("NewField") }));
    await user.type(dialog.getByRole("textbox", { name: wt("PropertyName") }), "Region");
    await user.click(dialog.getByRole("button", { name: wt("AddField") }));
    await waitFor(() => expect(postCalls).toHaveLength(1));
    expect(postCalls[0].body).toMatchObject({
      field: { name: "Region", kind: "text" },
    });
  });

  it("shares FieldConfigForm with the column header Edit property dialog", async () => {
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
    expect(within(form).getByText("Open")).toBeTruthy();
    expect(within(form).getByText("Done")).toBeTruthy();
  });

  it("keeps TableSettings open on Tab 2 and collapses the inline form after saving a field", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      return ok({
        requestID: String(body.requestID ?? "req_tab2"),
        status: "committed",
        committed: true,
        items: [{ action: "configure", nodeID: initialTable.id, fieldID: "fld_notes", definitionETag: "d2", status: "applied" }],
      });
    });

    function ModalTab2Harness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const next = {
            ...table,
            definitionETag: item?.definitionETag ?? table.definitionETag,
            fields: table.fields.map((f) => (f.id === "fld_notes" ? { ...f, description: "Updated inline" } : f)),
          };
          setTable(next);
          return next;
        },
        () => {},
      );
      return (
        <>
          <button type="button" onClick={() => tools.open("TableSettings", "fields")}>
            OpenTableSettingsFields
          </button>
          <TableTools table={table} view={table.defaultView} tools={tools} rowsKey={table.definitionETag} />
        </>
      );
    }

    render(<ModalTab2Harness />);
    await user.click(screen.getByRole("button", { name: "OpenTableSettingsFields" }));

    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByRole("tab", { name: wt("SettingsTabFields") }).getAttribute("aria-selected")).toBe("true");

    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Notes` }));
    const fieldForm = within(dialog.getByTestId("field-config-form-fld_notes"));
    await user.type(fieldForm.getByRole("textbox", { name: wt("Description") }), "Updated inline");
    await user.click(fieldForm.getByRole("button", { name: wt("Save") }));

    await waitFor(() => expect(dialog.queryByTestId("field-config-form-fld_notes")).toBeNull());
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(dialog.getByRole("tab", { name: wt("SettingsTabFields") }).getAttribute("aria-selected")).toBe("true");
  });

  it("Opus M2: refreshes unmodified drafts when Tab 2 changes primary so saving Advanced does not revert primary", async () => {
    const user = userEvent.setup();
    const initialTable = makeSettingsTable();
    const patchCalls: Array<{ path: string; body: Record<string, unknown> }> = [];

    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push({ path: String(path), body });
      const nextETag = patchCalls.length === 1 ? "d2" : "d3";
      return ok({
        requestID: String(body.requestID ?? "req_m2"),
        status: "committed",
        committed: true,
        items: [{ action: "tableSettings", nodeID: initialTable.id, definitionETag: nextETag, status: "applied" }],
      });
    });

    function PrimaryFlowHarness() {
      const [table, setTable] = useState(initialTable);
      const tools = useTableTools(
        table,
        table.defaultView,
        false,
        async (item) => {
          const lastBody = patchCalls[patchCalls.length - 1]?.body ?? {};
          const nextPrimary = typeof lastBody.primary === "string" || lastBody.primary === null
            ? (lastBody.primary as string | null)
            : table.primary;
          const next: Table = {
            ...table,
            definitionETag: item?.definitionETag ?? table.definitionETag,
            primary: nextPrimary,
            fields: table.fields.map((f) => ({ ...f, primary: f.id === nextPrimary })),
          };
          setTable(next);
          return next;
        },
        () => {},
      );
      return (
        <>
          <button type="button" onClick={() => tools.open("TableSettings", "fields")}>
            OpenSettingsTab2
          </button>
          <TableTools table={table} view={table.defaultView} tools={tools} rowsKey={table.definitionETag} />
        </>
      );
    }

    render(<PrimaryFlowHarness />);
    await user.click(screen.getByRole("button", { name: "OpenSettingsTab2" }));
    const dialog = within(await screen.findByRole("dialog"));

    await user.click(dialog.getByRole("button", { name: `${wt("EditProperty")} Notes` }));
    const fieldForm = within(dialog.getByTestId("field-config-form-fld_notes"));
    await user.click(fieldForm.getByRole("button", { name: wt("Primary") }));
    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0].body).toMatchObject({ primary: "fld_notes" });

    await user.click(dialog.getByRole("tab", { name: wt("SettingsTabGeneral") }));
    const primarySelect = dialog.getByRole("combobox", { name: wt("Primary") }) as HTMLSelectElement;
    expect(primarySelect.value).toBe("fld_notes");
    expect((dialog.getByRole("button", { name: wt("Save") }) as HTMLButtonElement).disabled).toBe(true);

    await user.click(dialog.getByRole("tab", { name: wt("SettingsTabAdvanced") }));
    await user.click(dialog.getByRole("checkbox", { name: `${wt("FullText")} Notes` }));
    await user.click(dialog.getByRole("button", { name: wt("Save") }));

    await waitFor(() => expect(patchCalls).toHaveLength(2));
    expect(patchCalls[1].body).toMatchObject({
      ifDefinitionETag: "d2",
      fullText: ["fld_name", "fld_notes"],
    });
    expect(patchCalls[1].body).not.toHaveProperty("primary");
  });

  it("Opus M2: strips deleted fields from dirty fullText draft when definitionETag advances", async () => {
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

    await user.click(dialog.getByRole("tab", { name: wt("SettingsTabAdvanced") }));
    await user.click(dialog.getByRole("checkbox", { name: `${wt("FullText")} Summary` }));

    act(() => {
      triggerDeleteNotes?.();
    });

    await user.click(dialog.getByRole("button", { name: wt("Save") }));
    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0].body.fullText).toEqual(["fld_name", "fld_summary"]);
  });
});
