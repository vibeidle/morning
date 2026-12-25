import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import type { Row, Table } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, rowField } from "@/test/row-fixtures";
import { TableCoreGrid } from "./grid";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function richTable(): Table {
  const fields: Table["fields"] = [
    { ...rowField("title", "Title", "text"), operators: ["contains"] },
    {
      ...rowField("status", "Status", "select"),
      groupable: true,
      config: {
        options: [
          { id: "opt_todo", name: "To Do", color: "blue" },
          { id: "opt_done", name: "Done", color: "green" },
        ],
      },
      optionsPage: { offset: 0, total: 2, complete: true },
      operators: ["in"],
    },
    { ...rowField("amount", "Amount", "number"), config: { format: "integer" }, operators: ["eq"] },
    { ...rowField("due", "Due", "date"), operators: ["eq"] },
    { ...rowField("done", "Done", "checkbox"), operators: ["eq"] },
    { ...rowField("website", "Website", "url"), operators: ["contains"] },
    { ...rowField("notes", "Notes", "text"), operators: ["contains"] },
    { ...rowField("created_at", "Created time", "createdAt"), writable: false },
    { ...rowField("updated_by", "Updated by", "updatedBy"), writable: false },
  ];
  return {
    id: "tbl_drawer",
    path: "/Tasks.data",
    name: "Tasks",
    primary: "title",
    definitionETag: "def_1",
    tableETag: "te_1",
    indexes: [],
    fullText: [],
    fields,
    recordPage: {
      mode: "side_peek",
      sections: [
        {
          id: "sec_1",
          title: "Details",
          showTitle: true,
          columns: 1,
          fieldIDs: ["notes", "status", "amount", "due", "done", "website", "created_at"],
        },
      ],
    },
    views: [
      { id: "v_table", name: "All tasks", status: "ready", viewETag: "ve_1", queryRev: "qr_1", isDefault: true },
      { id: "v_board", name: "Board", status: "ready", viewETag: "ve_2", queryRev: "qr_2", isDefault: false },
    ],
    defaultView: {
      isDefault: true,
      viewETag: "ve_1",
      queryRev: "qr_1",
      status: "ready",
      issues: [],
      view: {
        id: "v_table",
        name: "All tasks",
        layout: "table",
        fieldOrder: ["title", "status", "amount", "due", "done", "website", "notes", "created_at", "updated_by"],
        hidden: [],
        widths: {},
        sort: [],
      },
    },
  };
}

function setupDrawerGrid(options?: {
  filter?: Table["defaultView"]["view"]["filter"];
  initialViewID?: string;
  hideInsertedRow?: boolean;
}) {
  const table = richTable();
  if (options?.filter) {
    table.defaultView.view.filter = options.filter;
  }
  const boardView = {
    tableID: "tbl_drawer",
    definitionETag: "def_1",
    isDefault: false,
    viewETag: "ve_2",
    queryRev: "qr_2",
    status: "ready" as const,
    issues: [],
    view: {
      id: "v_board",
      name: "Board",
      layout: "board" as const,
      fieldOrder: ["title", "status", "amount", "due", "done", "website", "notes", "created_at", "updated_by"],
      hidden: [],
      widths: {},
      sort: [],
      groupByFieldID: "status",
    },
  };
  const rows: Row[] = [
    { rowID: "r1", etag: "e1", values: { title: "Existing Task", status: "opt_todo", amount: 10 } },
  ];
  const insertBodies: Array<Record<string, unknown>> = [];
  let seq = 1;

  vi.spyOn(client, "GET").mockImplementation(async (path: string, req) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(structuredClone(table));
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") {
      const vid = (req as { params?: { path?: { vid?: string } } })?.params?.path?.vid;
      return ok(structuredClone(vid === "v_board" ? boardView : table.defaultView));
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (path: string, req) => {
    const body = (req as { body: Record<string, unknown> }).body;
    if (path === "/api/v1/workspace/tables/{id}/rows") {
      insertBodies.push(body);
      const createdValues = (body.rows as Record<string, unknown>[])[0] ?? {};
      const newID = `r-created-${++seq}`;
      const newRow: Row = { rowID: newID, etag: `e-${newID}`, values: createdValues };
      rows.push(newRow);
      return ok({ status: "committed", items: [{ action: "insert", rowID: newID, etag: newRow.etag }] });
    }
    if (path === "/api/v1/workspace/tables/{id}/rows/window" || path === "/api/v1/workspace/tables/{id}/rows/query") {
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
      }
      const requested = (body.fields as string[] | undefined) ?? [];
      if (Array.isArray(body.rows)) {
        const ids = body.rows as string[];
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, requested),
          items: rows.filter(r => ids.includes(r.rowID)).map(row => ({ row })),
        });
      }
      const visible = options?.hideInsertedRow ? rows.filter(r => r.rowID === "r1") : rows;
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        ...(body.view ? {
          viewID: options?.initialViewID ?? "v_table",
          viewETag: options?.initialViewID === "v_board" ? "ve_2" : "ve_1",
          queryRev: options?.initialViewID === "v_board" ? "qr_2" : "qr_1",
        } : {}),
        fields: fieldHeaders(table, requested),
        items: visible.map(row => ({ ...row, values: { ...row.values } })),
        total: visible.length,
        pagination: { has_more_before: false, has_more_after: false },
      });
    }
    if (path === "/api/v1/workspace/tables/{id}/rows/aggregate") {
      return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
    }
    throw new Error(`Unexpected POST ${path}`);
  });

  const drawerNode = { ...gridNode, id: table.id, name: table.name, path: table.path };
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <TableCoreGrid node={drawerNode} viewID={options?.initialViewID} />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  return { rows, insertBodies, cache };
}

beforeEach(() => {
  chooseLocale("en");
  window.localStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  chooseLocale("");
});

describe("CreateRecordDrawer (Row 2 + Add record)", () => {
  it("opens as a single clean button without split NewActions dropdown, filters audit fields, and closes with 0 writes when untouched", async () => {
    const user = userEvent.setup();
    const { insertBodies } = setupDrawerGrid();
    await screen.findByText("Existing Task");

    const addBtn = screen.getByRole("button", { name: wt("AddRecord") });
    expect(addBtn.getAttribute("aria-haspopup")).toBeNull();
    await user.click(addBtn);

    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    expect(within(drawer).queryByText("Created time")).toBeNull();
    expect(within(drawer).queryByText("Updated by")).toBeNull();

    const labels = Array.from(drawer.querySelectorAll("[data-create-field]")).map(el => el.getAttribute("data-create-field"));
    expect(labels[0]).toBe("title");
    expect(labels.indexOf("notes")).toBeLessThan(labels.indexOf("status"));

    await user.click(within(drawer).getByRole("button", { name: wt("Cancel") }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("AddRecord") })).toBeNull());
    expect(insertBodies).toHaveLength(0);
  });

  it("asks for confirmation when cancelling a dirty form and allows keeping or discarding without writes", async () => {
    const user = userEvent.setup();
    const { insertBodies } = setupDrawerGrid();
    await screen.findByText("Existing Task");

    await user.click(screen.getByRole("button", { name: wt("AddRecord") }));
    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    expect(drawer.getAttribute("aria-modal")).toBeNull();
    const titleInput = within(drawer).getByLabelText("Title");
    await user.type(titleInput, "Unsaved draft");

    await user.click(within(drawer).getByRole("button", { name: wt("Cancel") }));
    const confirm = await screen.findByRole("dialog", { name: wt("DiscardNewRecordTitle") });
    await user.click(within(confirm).getByRole("button", { name: wt("KeepEditing") }));
    expect(screen.getByRole("dialog", { name: wt("AddRecord") })).toBeTruthy();

    await user.keyboard("{Escape}");
    const confirmAgain = await screen.findByRole("dialog", { name: wt("DiscardNewRecordTitle") });
    await user.click(within(confirmAgain).getByRole("button", { name: wt("Discard") }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("AddRecord") })).toBeNull());
    expect(insertBodies).toHaveLength(0);
  });

  it("submits multi-field values to table tail, closes drawer, and supports Save & add another", async () => {
    const user = userEvent.setup();
    const { insertBodies } = setupDrawerGrid();
    await screen.findByText("Existing Task");

    await user.click(screen.getByRole("button", { name: wt("AddRecord") }));
    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    expect(drawer.getAttribute("aria-modal")).toBeNull();

    await user.type(within(drawer).getByLabelText("Title"), "Launch Polish");
    await user.type(within(drawer).getByLabelText("Notes"), "Line 1\nLine 2");
    await user.type(within(drawer).getByLabelText("Amount"), "42");
    await user.type(within(drawer).getByLabelText("Website"), "https://morning.test");
    await user.click(within(drawer).getByLabelText("Done"));

    await user.click(within(drawer).getByRole("button", { name: "Status" }));
    const listbox = await screen.findByRole("listbox", { name: "Status" });
    await user.click(within(listbox).getByRole("button", { name: "Done" }));

    await user.click(within(drawer).getByRole("button", { name: wt("SaveAndAddAnother") }));
    await waitFor(() => expect(insertBodies).toHaveLength(1));
    expect(insertBodies[0]).toEqual({
      ifDefinitionETag: "def_1",
      rows: [
        {
          title: "Launch Polish",
          notes: "Line 1\nLine 2",
          amount: 42,
          website: "https://morning.test",
          done: true,
          status: "opt_done",
        },
      ],
    });
    expect(insertBodies[0]).not.toHaveProperty("position");
    expect(screen.getByRole("dialog", { name: wt("AddRecord") })).toBeTruthy();
    await waitFor(() => expect((within(drawer).getByLabelText("Title") as HTMLTextAreaElement).value).toBe(""));

    await user.type(within(drawer).getByLabelText("Title"), "Second Record");
    await user.click(within(drawer).getByRole("button", { name: wt("AddRecord") }));
    await waitFor(() => expect(insertBodies).toHaveLength(2));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("AddRecord") })).toBeNull());
    expect(await screen.findByText("Second Record")).toBeTruthy();
  });

  it("shows toast with View record action when active filter hides the newly added row", async () => {
    const user = userEvent.setup();
    const toastSpy = vi.spyOn(toast, "info").mockImplementation(() => "" as never);
    setupDrawerGrid({
      filter: { field: "status", op: "in", values: ["opt_done"] },
      hideInsertedRow: true,
    });
    await screen.findByText("Existing Task");

    await user.click(screen.getByRole("button", { name: wt("AddRecord") }));
    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    expect(drawer.getAttribute("aria-modal")).toBeNull();
    await user.type(within(drawer).getByLabelText("Title"), "Filtered Out Task");
    await user.click(within(drawer).getByRole("button", { name: wt("AddRecord") }));

    await waitFor(() => expect(toastSpy).toHaveBeenCalled());
    const [message, opts] = toastSpy.mock.calls[0] as [string, { action?: { label: string; onClick: () => void } }];
    expect(message).toBe(wt("RecordAddedHiddenByFilter"));
    expect(opts?.action?.label).toBe(wt("ViewRecord"));

    opts?.action?.onClick();
    expect(await screen.findByRole("region", { name: wt("Details") })).toBeTruthy();
  });

  it("opens CreateRecordDrawer from Row 2 + Add record in Board view as well", async () => {
    const user = userEvent.setup();
    const { insertBodies } = setupDrawerGrid({ initialViewID: "v_board" });

    const addBtn = await screen.findByRole("button", { name: wt("AddRecord") });
    expect((addBtn as HTMLButtonElement).disabled).toBe(false);
    await user.click(addBtn);

    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    await user.type(within(drawer).getByLabelText("Title"), "Board Card");
    await user.click(within(drawer).getByRole("button", { name: wt("AddRecord") }));
    await waitFor(() => expect(insertBodies).toHaveLength(1));
    expect(insertBodies[0]).toEqual({
      ifDefinitionETag: "def_1",
      rows: [{ title: "Board Card" }],
    });
  });

  it("traps Tab and Shift+Tab focus within CreateRecordDrawer and restores focus to Add record button on close", async () => {
    const user = userEvent.setup();
    setupDrawerGrid();
    await screen.findByText("Existing Task");

    const addBtn = screen.getByRole("button", { name: wt("AddRecord") });
    await user.click(addBtn);

    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    const closeBtn = within(drawer).getByRole("button", { name: wt("Close") });
    const submitBtn = within(drawer).getByRole("button", { name: wt("AddRecord") });

    submitBtn.focus();
    expect(document.activeElement).toBe(submitBtn);
    await user.tab();
    expect(drawer.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).toBe(closeBtn);

    await user.tab({ shift: true });
    expect(document.activeElement).toBe(submitBtn);

    await user.click(within(drawer).getByRole("button", { name: wt("Cancel") }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("AddRecord") })).toBeNull());
    expect(document.activeElement).toBe(addBtn);
  });

  it("scopes CreateRecordDrawer overlay inside the table section with absolute inset-0 and no fixed classes", async () => {
    const user = userEvent.setup();
    setupDrawerGrid();
    await screen.findByText("Existing Task");

    const section = screen.getByRole("region", { name: "Tasks" });
    await user.click(screen.getByRole("button", { name: wt("AddRecord") }));

    const drawer = await screen.findByTestId("create-record-drawer");
    const wrapper = drawer.parentElement!;
    expect(section.contains(wrapper)).toBe(true);
    expect(wrapper.parentElement).toBe(section);

    const wrapperClasses = wrapper.className.split(/\s+/);
    expect(wrapperClasses).toContain("absolute");
    expect(wrapperClasses).toContain("inset-0");
    expect(wrapperClasses).not.toContain("fixed");

    const backdrop = wrapper.querySelector<HTMLElement>('[aria-hidden="true"]')!;
    const backdropClasses = backdrop.className.split(/\s+/);
    expect(backdropClasses).toContain("absolute");
    expect(backdropClasses).toContain("inset-0");
    expect(backdropClasses).not.toContain("fixed");
  });
});
