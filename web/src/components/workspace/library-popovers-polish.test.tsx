// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PageHeader } from "@/components/layout/page";
import { setup as setupGrid } from "@/components/table/__fixtures__/grid-test-helpers";
import { cellFace } from "@/components/table/cell-surface";
import { client } from "@/lib/api";
import type { FieldInfo, Table, View } from "@/lib/workspace-rows";
import { filesText } from "@/locales/files";
import { formatMessage } from "@/locales/format-message";
import { shellText, wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { DocumentEditor } from "./document";
import { FieldConfigPopover, FilterToolbar, NewFieldPopover, SortPopover } from "./view-controls";
import type { Tools } from "./definition";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeTableAndView(): { table: Table; view: View } {
  const fields: FieldInfo[] = [
    { ...rowField("fld_title", "Title", "text"), primary: true, sortable: true, operators: ["eq", "contains"] },
    { ...rowField("fld_amount", "Amount", "number"), sortable: true, operators: ["eq", "gt"] },
    { ...rowField("fld_due", "Due Date", "date"), sortable: true, operators: ["eq", "gt"] },
    {
      ...rowField("fld_status", "Status", "select"),
      sortable: true,
      operators: ["eq"],
      config: { options: [{ id: "opt_1", name: "Open", color: "blue" }] },
    },
  ];
  const view: View = {
    ...tableFixture.defaultView,
    view: {
      ...tableFixture.defaultView.view,
      fieldOrder: fields.map((f) => f.id),
      hidden: ["fld_amount", "fld_due"],
      sort: [
        { field: "fld_due", desc: false },
        { field: "fld_amount", desc: true },
        { field: "fld_title", desc: false },
      ],
      filter: {
        op: "and",
        args: [
          { field: "fld_title", op: "contains", value: "alpha" },
          { field: "fld_amount", op: "gt", value: 10 },
        ],
      },
    },
  };
  const table: Table = {
    ...tableFixture,
    primary: "fld_title",
    fields,
    defaultView: view,
  };
  return { table, view };
}

function makeMockTools(): {
  tools: Tools;
  patchView: ReturnType<typeof vi.fn>;
  add: ReturnType<typeof vi.fn>;
} {
  const patchView = vi.fn();
  const add = vi.fn();
  const tools = {
    panel: undefined,
    busy: false,
    retryingName: false,
    error: "",
    fail: vi.fn(),
    write: { state: { phase: "idle" }, blocked: false, dismiss: vi.fn(), begin: vi.fn() },
    open: vi.fn(),
    confirmDeleteView: vi.fn(),
    close: vi.fn(),
    add,
    settings: vi.fn(),
    patchField: vi.fn(),
    patchView,
    createView: vi.fn(),
    deleteView: vi.fn(),
    refresh: vi.fn(async () => undefined),
    send: vi.fn(),
  } as unknown as Tools;
  return { tools, patchView, add };
}

describe("P1-A Table popover polish", () => {
  it("renders graphical row height thumbnail blocks in TableCoreGrid", async () => {
    const user = userEvent.setup();
    setupGrid([{ rowID: "r1", etag: "e1", values: { name: "Alpha", score: "10", amount: 5 } }]);
    await screen.findByRole("gridcell", { name: "Name · r1" });

    await user.click(screen.getByRole("button", { name: wt("RowHeight") }));
    const tilesRoot = document.querySelector("[data-row-height-tiles]");
    expect(tilesRoot).not.toBeNull();
    const tiles = tilesRoot!.querySelectorAll("[data-density-tile]");
    expect(tiles).toHaveLength(4);
    for (const tile of tiles) {
      expect(tile.querySelector("svg")).not.toBeNull();
    }
    await user.click(await screen.findByRole("menuitem", { name: wt("RowHeightTall") }));
    await user.click(screen.getByRole("button", { name: wt("RowHeight") }));
    expect(document.querySelector('[data-density-tile="tall"]')?.getAttribute("data-selected")).toBe("true");
  });

  it("shows type-aware semantic sort directions in SortPopover", async () => {
    const user = userEvent.setup();
    const { table, view } = makeTableAndView();
    const { tools, patchView } = makeMockTools();

    render(<SortPopover table={table} view={view} tools={tools} />);
    await user.click(screen.getByRole("button", { name: wt("Sort") }));

    const dateGroup = await screen.findByRole("group", { name: "Due Date" });
    expect(within(dateGroup).getByRole("button", { name: wt("SortDirDateAsc") })).toBeTruthy();
    expect(within(dateGroup).getByRole("button", { name: wt("SortDirDateDesc") })).toBeTruthy();

    const numGroup = screen.getByRole("group", { name: "Amount" });
    expect(within(numGroup).getByRole("button", { name: wt("SortDirNumberAsc") })).toBeTruthy();
    expect(within(numGroup).getByRole("button", { name: wt("SortDirNumberDesc") })).toBeTruthy();

    const textGroup = screen.getByRole("group", { name: "Title" });
    expect(within(textGroup).getByRole("button", { name: wt("SortDirTextAsc") })).toBeTruthy();
    expect(within(textGroup).getByRole("button", { name: wt("SortDirTextDesc") })).toBeTruthy();

    await user.click(within(dateGroup).getByRole("button", { name: wt("SortDirDateDesc") }));
    expect(patchView).toHaveBeenCalledWith({
      sort: [
        { field: "fld_due", desc: true },
        { field: "fld_amount", desc: true },
        { field: "fld_title", desc: false },
      ],
    });
  });

  it("shows hidden count summary, omits Hide all, and protects primary field with badge instead of switch in FieldConfigPopover", async () => {
    const user = userEvent.setup();
    const { table, view } = makeTableAndView();
    const { tools, patchView } = makeMockTools();

    render(<FieldConfigPopover table={table} view={view} tools={tools} />);
    await user.click(screen.getByRole("button", { name: wt("FieldConfig") }));

    const pop = await screen.findByRole("dialog", { name: wt("FieldConfig") });
    expect(pop.querySelector("[data-fields-hidden-summary]")?.textContent).toBe(
      formatMessage(wt("FieldsHiddenCount"), { count: 2 }),
    );
    expect(within(pop).getByRole("button", { name: wt("ShowAllFields") })).toBeTruthy();
    expect(within(pop).queryByRole("button", { name: /hide all|全部隐藏/i })).toBeNull();

    expect(within(pop).queryByRole("switch", { name: `${wt("Visible")} Title` })).toBeNull();
    expect(pop.querySelector("[data-primary-field-badge]")?.textContent).toBe(wt("PrimaryBadge"));
    expect(within(pop).getByRole("switch", { name: `${wt("Visible")} Amount` })).toBeTruthy();

    await user.click(within(pop).getByRole("button", { name: wt("ShowAllFields") }));
    expect(patchView).toHaveBeenCalledWith({ hidden: [] }, view);
  });

  it("renders 540px dual-column NewFieldPopover supporting preset options and description", async () => {
    const user = userEvent.setup();
    const { table } = makeTableAndView();
    const { tools, add } = makeMockTools();

    render(
      <NewFieldPopover
        table={table}
        tools={tools}
        trigger={<button type="button">OpenNewField</button>}
      />,
    );
    await user.click(screen.getByRole("button", { name: "OpenNewField" }));

    const pop = await screen.findByRole("dialog", { name: wt("NewField") });
    expect(pop.className).toContain("540px");

    await user.click(within(pop).getByRole("option", { name: wt("select") }));
    await user.type(within(pop).getByRole("textbox", { name: wt("PropertyName") }), "Priority");
    await user.click(within(pop).getByRole("button", { name: wt("AddOption") }));
    await user.type(within(pop).getByRole("textbox", { name: `${wt("FieldOptionsHeading")} 1` }), "High");
    await user.click(within(pop).getByRole("button", { name: wt("AddOption") }));
    await user.type(within(pop).getByRole("textbox", { name: `${wt("FieldOptionsHeading")} 2` }), "Low");
    await user.type(within(pop).getByRole("textbox", { name: wt("Description") }), "Urgency level for triage");

    await user.click(within(pop).getByRole("button", { name: wt("AddField") }));
    expect(add).toHaveBeenCalledWith(
      undefined,
      undefined,
      expect.objectContaining({
        name: "Priority",
        kind: "select",
        description: "Urgency level for triage",
        config: {
          options: [
            expect.objectContaining({ name: "High" }),
            expect.objectContaining({ name: "Low" }),
          ],
        },
      }),
      { keepPanel: false },
    );
  });

  it("displays denominator match count and When/And connectors in FilterToolbar", async () => {
    const user = userEvent.setup();
    const { table, view } = makeTableAndView();
    const { tools } = makeMockTools();

    render(<FilterToolbar table={table} view={view} tools={tools} totalCount={71} unfilteredTotal={1434} />);
    await user.click(screen.getByRole("button", { name: wt("Filter") }));

    const pop = await screen.findByRole("dialog", { name: wt("Filter") });
    const countBadge = pop.querySelector("[data-filter-match-count]");
    expect(countBadge?.textContent).toContain("71");
    expect(countBadge?.textContent).toContain("1,434");
    expect(within(pop).getByText(wt("FilterWhen"))).toBeTruthy();
    expect(within(pop).getByText(wt("FilterJoinAnd"))).toBeTruthy();
  });
});

describe("P1-B Pages, breadcrumbs, document meta strip, and message cells", () => {
  it("collapses intermediate breadcrumb levels into an interactive ellipsis menu when depth >= 4", async () => {
    const user = userEvent.setup();
    const clicked: string[] = [];

    render(
      <PageHeader
        title="群聊议题"
        crumbs={[
          { label: "资料库", onClick: () => clicked.push("root") },
          { label: "collections", onClick: () => clicked.push("collections") },
          { label: "user:819105758", onClick: () => clicked.push("user") },
          { label: "在花小茶馆", onClick: () => clicked.push("group") },
        ]}
      />,
    );

    const nav = screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") });
    expect(within(nav).getByRole("button", { name: "资料库" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "在花小茶馆" })).toBeTruthy();
    expect(within(nav).queryByRole("button", { name: "collections" })).toBeNull();
    expect(within(nav).queryByRole("button", { name: "user:819105758" })).toBeNull();

    const ellipsis = within(nav).getByRole("button", { name: shellText("BreadcrumbHiddenLevels") });
    await user.click(ellipsis);
    await user.click(await screen.findByRole("menuitem", { name: "collections" }));
    expect(clicked).toEqual(["collections"]);
  });

  it("renders message grid cells as compact count pills instead of repeating chat names", () => {
    const msgField: FieldInfo = {
      ...rowField("fld_ev", "证据", "message"),
      config: { multiple: true },
    };
    const uris = [
      "morning://channels/c1/sessions/s1/messages/m1",
      "morning://channels/c1/sessions/s1/messages/m2",
      "morning://channels/c1/sessions/s1/messages/m3",
      "morning://channels/c1/sessions/s1/messages/m4",
      "morning://channels/c1/sessions/s1/messages/m5",
    ];
    const refs = {
      sessions: { "morning://channels/c1/sessions/s1": { channelID: "c1", sessionID: "s1", name: "在花小茶馆" } },
    };

    const { container, rerender } = render(
      <div>{cellFace(msgField, uris, refs, undefined, false, false)}</div>,
    );
    const pill = container.querySelector("[data-message-count-cell]");
    expect(pill).not.toBeNull();
    expect(pill!.textContent).toBe(formatMessage(wt("MessageCountShort"), { count: 5 }));
    expect(pill!.textContent).not.toContain("在花小茶馆");

    rerender(<div>{cellFace(msgField, [uris[0]], refs, undefined, false, false)}</div>);
    expect(container.querySelector("[data-message-count-cell]")?.textContent).toBe(wt("MessageSingleShort"));
  });

  it("renders labeled collapsible document attribute strip with tags summary when folded", async () => {
    const user = userEvent.setup();
    vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { items: [], hasMore: false } },
      response: new Response("{}"),
    } as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <DocumentEditor
          initial={{
            id: "doc_1",
            path: "/Notes/Release.md",
            kind: "document",
            etag: "e1",
            content: "# Release Notes\n\nSummary body text.",
            description: "Quarterly rollout notes",
            tags: ["release", "q4"],
            updatedAt: "2026-12-30T10:00:00Z",
          }}
          renderHeader={() => null}
          navigate={() => {}}
        />
      </QueryClientProvider>,
    );

    const strip = document.querySelector("[data-doc-meta-strip]");
    expect(strip).not.toBeNull();
    expect(within(strip as HTMLElement).getByText(wt("TableTagsLabel"))).toBeTruthy();
    expect(within(strip as HTMLElement).getByText(wt("LibrarySummaryLabel"))).toBeTruthy();

    const toggle = document.querySelector("[data-doc-meta-toggle]") as HTMLButtonElement;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    await user.click(toggle);

    expect(document.querySelector("[data-doc-meta-strip]")).toBeNull();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(screen.getByText(formatMessage(wt("DocMetaTagsCount"), { count: 2 }))).toBeTruthy();

    await user.click(toggle);
    await waitFor(() => expect(document.querySelector("[data-doc-meta-strip]")).not.toBeNull());
  });

  it("uses Upload label in filesText catalog", () => {
    expect(filesText.chooseFiles).toMatch(/Upload|上传文件/);
  });
});
