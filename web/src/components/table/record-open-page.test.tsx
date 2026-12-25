// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { modKeyLabel } from "@/lib/platform";
import { resizeTextareaToContent } from "@/lib/use-autogrow-textarea";
import type { Row, Table } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import type { CellSurfaceHandle } from "./cell-surface";
import { buildRecordPagePreset, resolveTimelineBodyField, type RecordPageConfigInput } from "./record-page";
import { RecordOpenPage } from "./row-peek";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSurface(table: Table, overrides: Partial<CellSurfaceHandle> = {}): CellSurfaceHandle {
  return {
    table,
    refs: {},
    titleID: table.primary ?? undefined,
    preview: false,
    locale: "en-US",
    writeFocused: false,
    hasValidation: false,
    validationID: "val-1",
    longDraft: false,
    setLongDraft: () => {},
    hasLeave: false,
    hasDeletion: false,
    inputRef: createRef(),
    textRef: createRef(),
    proxyRef: createRef(),
    relationDuplicates: new Map(),
    optimisticByRow: new Map(),
    cellStatus: () => undefined,
    pendingWrite: () => undefined,
    setNull: () => {},
    dispatch: () => {},
    setValidation: () => {},
    setWriteFocus: () => {},
    handleKey: () => {},
    commit: async () => true,
    cancelEdit: () => {},
    focusEditor: () => {},
    restoreProxy: () => {},
    selectOption: () => {},
    createOption: () => {},
    chooseReference: () => {},
    toggleCheckbox: () => {},
    patchOptions: () => {},
    openDeleteOption: () => {},
    reloadProperties: () => {},
    showPeek: () => {},
    activatePeekCell: () => {},
    retryInsert: () => {},
    discardInsert: () => {},
    checkCellWrite: async () => {},
    discardCellWrite: () => {},
    retryCellWrite: async () => {},
    useCurrentCell: () => {},
    keepMineCell: () => {},
    ...overrides,
  };
}

function makeRichTable(recordPage?: Table["recordPage"]): Table {
  const fields = [
    { ...rowField("fld_title", "Title", "text"), primary: true },
    {
      ...rowField("fld_status", "Status", "select"),
      config: {
        options: [
          { id: "opt_open", name: "Open", color: "blue" },
          { id: "opt_done", name: "Done", color: "green" },
        ],
      },
    },
    rowField("fld_priority", "Priority", "number"),
    rowField("fld_body", "Description", "text"),
    rowField("fld_actions", "Action Items", "text"),
    rowField("fld_owner", "Owner", "text"),
    { ...rowField("fld_rel", "Customer", "relation"), config: { table: "node_cust" } },
    rowField("fld_att", "Files", "attachment"),
    rowField("fld_new", "Agent Added Column", "text"),
  ];
  return {
    ...tableFixture,
    primary: "fld_title",
    fields,
    recordPage,
    defaultView: {
      ...tableFixture.defaultView,
      view: {
        ...tableFixture.defaultView.view,
        fieldOrder: fields.map((f) => f.id),
        hidden: [],
      },
    },
  };
}

const sampleRow: Row = {
  rowID: "row_1",
  etag: "e1",
  values: {
    fld_title: "Launch Wave 2b-2",
    fld_status: "opt_open",
    fld_priority: 1,
    fld_body: "Detailed specification notes for Wave 2b-2 record page.",
    fld_actions: "1. Finalize designer\n2. Ship gates",
    fld_owner: "Alice",
    fld_new: "Freshly added by Analyze",
  },
};

describe("RecordOpenPage & WYSIWYG Designer (Milestone B)", () => {
  it("renders horizontal summary bar, multiple untitled stacked prose blocks, 2-column collapsible sections, and implicit Other fields fallback", async () => {
    const user = userEvent.setup();
    const table = makeRichTable({
      mode: "side_peek",
      titleSize: "large",
      sections: [
        {
          id: "sec_summary",
          title: "",
          showTitle: false,
          direction: "horizontal",
          align: "left",
          columns: 1,
          tone: "muted",
          bordered: true,
          fieldIDs: ["fld_status", "fld_priority"],
        },
        {
          id: "sec_body_1",
          title: "",
          showTitle: false,
          direction: "vertical",
          columns: 1,
          labelPosition: "top",
          bordered: true,
          fieldIDs: ["fld_body"],
        },
        {
          id: "sec_body_2",
          title: "",
          showTitle: false,
          direction: "vertical",
          columns: 1,
          labelPosition: "top",
          bordered: true,
          fieldIDs: ["fld_actions"],
        },
        {
          id: "sec_main",
          title: "Details",
          showTitle: true,
          columns: 2,
          bordered: true,
          fieldIDs: ["fld_owner", "fld_rel"],
        },
      ],
      showBacklinks: true,
    });
    const surface = makeSurface(table);

    const { container } = render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1", "row_2"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
        }}
      />,
    );

    const region = screen.getByRole("region", { name: wt("Details") });
    expect(region.getAttribute("data-record-mode")).toBe("side_peek");

    const summarySec = container.querySelector('[data-record-section="sec_summary"]') as HTMLElement;
    expect(summarySec).toBeTruthy();
    expect(summarySec.getAttribute("data-direction")).toBe("horizontal");
    expect(within(summarySec).queryByRole("button", { name: wt("RecordPageDefaultSection") })).toBeNull();
    expect(within(summarySec).getByText("Status")).toBeTruthy();
    expect(within(summarySec).getByText("Priority")).toBeTruthy();

    const body1 = container.querySelector('[data-record-section="sec_body_1"]') as HTMLElement;
    const body2 = container.querySelector('[data-record-section="sec_body_2"]') as HTMLElement;
    expect(body1.getAttribute("data-label-position")).toBe("top");
    expect(body2.getAttribute("data-label-position")).toBe("top");
    expect(within(body1).getByText("Description")).toBeTruthy();
    expect(within(body2).getByText("Action Items")).toBeTruthy();

    const detailsSec = container.querySelector('[data-record-section="sec_main"]') as HTMLElement;
    expect(detailsSec.getAttribute("data-columns")).toBe("2");
    expect(within(detailsSec).getByText("Owner")).toBeTruthy();
    expect(within(detailsSec).getByText("Customer")).toBeTruthy();

    await user.click(within(detailsSec).getByRole("button", { name: /Details/i }));
    expect(within(detailsSec).queryByText("Owner")).toBeNull();
    await user.click(within(detailsSec).getByRole("button", { name: /Details/i }));
    expect(within(detailsSec).getByText("Owner")).toBeTruthy();

    const otherSec = container.querySelector('[data-record-section="other"]') as HTMLElement;
    expect(otherSec).toBeTruthy();
    expect(within(otherSec).getByText("Agent Added Column")).toBeTruthy();
    expect(within(otherSec).getByText("Files")).toBeTruthy();
  });

  it("supports center_modal with Escape and backdrop dismiss, plus runtime mode switching to side_peek and full_page", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    const onFullPage = vi.fn();
    const table = makeRichTable({ mode: "center_modal" });
    const surface = makeSurface(table);

    const { container } = render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose,
          onFullPage,
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
        }}
      />,
    );

    const dialog = screen.getByRole("dialog", { name: wt("Details") });
    expect(dialog.getAttribute("data-record-mode")).toBe("center_modal");
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    const backdrop = document.body.querySelector('[data-record-backdrop="center_modal"]') as HTMLElement;
    expect(backdrop).toBeTruthy();
    expect(backdrop.parentElement).toBe(document.body);
    expect(container.querySelector('[data-record-backdrop="center_modal"]')).toBeNull();

    dialog.focus();
    await user.keyboard("{Escape}");
    expect(onClose).toHaveBeenCalledTimes(1);

    await user.click(backdrop);
    expect(onClose).toHaveBeenCalledTimes(2);

    await user.click(screen.getByRole("button", { name: wt("RecordPageModeSidePeek") }));
    expect(screen.getByRole("region", { name: wt("Details") }).getAttribute("data-record-mode")).toBe("side_peek");

    await user.click(screen.getByRole("button", { name: wt("FullPage") }));
    expect(onFullPage).toHaveBeenCalledTimes(1);
  });

  it("renders standalone full_page mode without backdrop or grid chrome", () => {
    const table = makeRichTable({
      mode: "full_page",
      sections: [
        {
          id: "sec_body_1",
          title: "",
          showTitle: false,
          columns: 1,
          labelPosition: "top",
          fieldIDs: ["fld_body"],
        },
      ],
    });
    const surface = makeSurface(table);
    const { container } = render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
        }}
      />,
    );
    const region = screen.getByRole("region", { name: wt("Details") });
    expect(region.getAttribute("data-record-mode")).toBe("full_page");
    expect(container.querySelector("[data-record-backdrop]")).toBeNull();
    expect(container.querySelector('[data-record-section="sec_body_1"]')).toBeTruthy();
  });

  it("M2: traps Tab and Shift+Tab inside center_modal without escaping to background grid and restores focus on close", async () => {
    const user = userEvent.setup();
    const table = makeRichTable({ mode: "center_modal" });
    const surface = makeSurface(table);

    function ModalHarness() {
      const [open, setOpen] = useState(false);
      return (
        <div>
          <button type="button" onClick={() => setOpen(true)}>
            OpenModalRow
          </button>
          <button type="button">BackgroundGridButton</button>
          {open && (
            <RecordOpenPage
              panelRef={createRef()}
              table={table}
              view={table.defaultView}
              surface={surface}
              target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
              fullPage={false}
              navigation={{
                rowIDs: ["row_1"],
                onClose: () => setOpen(false),
                navigate: () => {},
              }}
              actions={{
                deleting: false,
                addProperty: null,
                rowOperation: null,
              }}
            />
          )}
        </div>
      );
    }

    render(<ModalHarness />);

    const trigger = screen.getByRole("button", { name: "OpenModalRow" });
    const backgroundBtn = screen.getByRole("button", { name: "BackgroundGridButton" });
    trigger.focus();
    await user.click(trigger);

    const dialog = await screen.findByRole("dialog", { name: wt("Details") });
    expect(dialog.contains(document.activeElement)).toBe(true);

    const focusables = Array.from(
      dialog.querySelectorAll<HTMLElement>(
        'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
      ),
    );
    expect(focusables.length).toBeGreaterThan(1);

    focusables[0].focus();
    await user.tab({ shift: true });
    expect(document.activeElement).toBe(focusables[focusables.length - 1]);
    expect(document.activeElement).not.toBe(backgroundBtn);

    await user.tab();
    expect(document.activeElement).toBe(focusables[0]);
    expect(dialog.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).not.toBe(backgroundBtn);

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: wt("Details") })).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("M3: shows backlinks section by default when recordPage is unset and hides it when showBacklinks is false", () => {
    const defaultTable = makeRichTable(undefined);
    const defaultSurface = makeSurface(defaultTable);

    const { container, rerender } = render(
      <RecordOpenPage
        panelRef={createRef()}
        table={defaultTable}
        view={defaultTable.defaultView}
        surface={defaultSurface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
        }}
      />,
    );

    expect(container.querySelector('[data-record-backlinks="true"]')).toBeTruthy();

    const hiddenBacklinksTable = makeRichTable({ showBacklinks: false });
    const hiddenSurface = makeSurface(hiddenBacklinksTable);
    rerender(
      <RecordOpenPage
        panelRef={createRef()}
        table={hiddenBacklinksTable}
        view={hiddenBacklinksTable.defaultView}
        surface={hiddenSurface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
        }}
      />,
    );

    expect(container.querySelector('[data-record-backlinks="true"]')).toBeNull();
  });

  it("opens standalone WYSIWYG designer from Customize button, adds horizontal and dual-prose blocks, toggles label layout, and saves payload", async () => {
    const user = userEvent.setup();
    const savedPayloads: Array<RecordPageConfigInput | null> = [];
    const table = makeRichTable();
    const surface = makeSurface(table);

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
          onSaveRecordPage: (next, onCommitted) => {
            savedPayloads.push(next);
            onCommitted();
          },
        }}
      />,
    );

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.getAttribute("aria-modal")).toBeNull();
    expect(within(designer).getByText("Launch Wave 2b-2")).toBeTruthy();

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    await user.click(await screen.findByRole("button", { name: wt("RecordPageHorizontalLayout") }));
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddFieldToSection") }));
    await user.click(await screen.findByRole("button", { name: /Status/ }));

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    await user.click(await screen.findByRole("button", { name: wt("RecordPageFullWidthBody") }));
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddFieldToSection") }));
    await user.click(await screen.findByRole("button", { name: /Description/ }));

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    await user.click(await screen.findByRole("button", { name: wt("RecordPageFullWidthBody") }));
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddFieldToSection") }));
    await user.click(await screen.findByRole("button", { name: /Action Items/ }));

    const bodySecEl = designer.querySelectorAll("[data-designer-section]");
    await user.click(bodySecEl[bodySecEl.length - 1]);
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageLabelSide") }));
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageLabelTop") }));

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageComplete") }));
    expect(savedPayloads).toHaveLength(1);
    const saved = savedPayloads[0]!;
    expect(saved.sections?.some((s) => s.direction === "horizontal" && s.fieldIDs?.includes("fld_status"))).toBe(true);
    const topProseSections = (saved.sections ?? []).filter((s) => s.labelPosition === "top");
    expect(topProseSections).toHaveLength(2);
    expect(topProseSections.map((s) => s.fieldIDs?.[0])).toEqual(["fld_body", "fld_actions"]);
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();
  });

  it("resizes auto-grow textarea via JS fallback while preserving parent scrollTop", () => {
    const scroller = document.createElement("div");
    scroller.style.overflowY = "auto";
    scroller.scrollTop = 142;
    const textarea = document.createElement("textarea");
    scroller.appendChild(textarea);
    document.body.appendChild(scroller);

    Object.defineProperty(textarea, "scrollHeight", { configurable: true, value: 320 });
    resizeTextareaToContent(textarea, { minHeight: 180, maxHeight: 480, forceFallback: true });
    expect(textarea.style.height).toBe("320px");
    expect(textarea.style.overflowY).toBe("hidden");
    expect(scroller.scrollTop).toBe(142);

    Object.defineProperty(textarea, "scrollHeight", { configurable: true, value: 640 });
    resizeTextareaToContent(textarea, { minHeight: 180, maxHeight: 480, forceFallback: true });
    expect(textarea.style.height).toBe("480px");
    expect(textarea.style.overflowY).toBe("auto");

    Object.defineProperty(textarea, "scrollHeight", { configurable: true, value: 60 });
    resizeTextareaToContent(textarea, { minHeight: 180, maxHeight: 480, forceFallback: true });
    expect(textarea.style.height).toBe("180px");
    scroller.remove();
  });

  it("routes prose editor keys with prose option, supports Enter newline, dirty Escape auto-save, and blocks parent Cmd+ArrowDown stepping", () => {
    const onNavigate = vi.fn();
    const handleKeyCalls: Array<{ key: string; prose?: boolean; metaKey: boolean; keyCode: number }> = [];
    const table = makeRichTable({
      mode: "side_peek",
      sections: [
        {
          id: "sec_prose",
          title: "",
          showTitle: false,
          columns: 1,
          labelPosition: "top",
          fieldIDs: ["fld_body"],
        },
      ],
    });
    const surface = makeSurface(table, {
      editing: {
        cell: { rowID: sampleRow.rowID, fieldID: "fld_body" },
        original: sampleRow.values.fld_body,
        value: "Line 1\nLine 2",
      },
      handleKey: (event, _proxy, options) => {
        event.stopPropagation();
        handleKeyCalls.push({
          key: event.key,
          prose: options?.prose,
          metaKey: event.metaKey,
          keyCode: event.keyCode,
        });
      },
    });

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1", "row_2"],
          onClose: () => {},
          navigate: onNavigate,
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
        }}
      />,
    );

    const textarea = screen.getByRole("textbox", { name: "Description" });
    expect(textarea.getAttribute("data-prose-editor")).toBe("true");
    expect(screen.getByText(formatMessage(wt("RecordPageBodyEditorHint"), { mod: modKeyLabel() }))).toBeTruthy();

    fireEvent.keyDown(textarea, { key: "Enter" });
    fireEvent.keyDown(textarea, { key: "Enter", metaKey: true });
    fireEvent.keyDown(textarea, { key: "Escape" });
    fireEvent.keyDown(textarea, { key: "ArrowDown", metaKey: true });
    fireEvent.keyDown(textarea, { key: "Enter", keyCode: 229 });

    expect(handleKeyCalls.map((c) => [c.key, c.prose, c.metaKey, c.keyCode])).toEqual([
      ["Enter", true, false, 0],
      ["Enter", true, true, 0],
      ["Escape", true, false, 0],
      ["ArrowDown", true, true, 0],
      ["Enter", true, false, 229],
    ]);
    expect(onNavigate).not.toHaveBeenCalled();
  });

  it("generates valid RecordPageConfig for single_column, two_column, doc_first, and grouped presets and resolves timeline body field", () => {
    const table = makeRichTable();
    for (const preset of ["single_column", "two_column", "doc_first", "grouped"] as const) {
      const cfg = buildRecordPagePreset(table, preset);
      const assigned = (cfg.sections ?? []).flatMap((sec) => sec.fieldIDs);
      expect(assigned).not.toContain("fld_title");
      expect(new Set(assigned).size).toBe(assigned.length);
      for (const sec of cfg.sections ?? []) {
        expect([1, 2]).toContain(sec.columns);
        expect(sec.id.length).toBeGreaterThan(0);
      }
    }

    const docFirst = buildRecordPagePreset(table, "doc_first");
    const summarySec = docFirst.sections?.find((s) => s.direction === "horizontal");
    const proseSections = (docFirst.sections ?? []).filter((s) => s.labelPosition === "top");
    expect(summarySec?.fieldIDs.length).toBeGreaterThan(0);
    expect(summarySec?.fieldIDs.length).toBeLessThanOrEqual(4);
    expect(proseSections.map((s) => s.fieldIDs[0])).toEqual(["fld_body", "fld_actions", "fld_owner"]);

    const grouped = buildRecordPagePreset(table, "grouped");
    const relSec = grouped.sections?.find((s) => s.id === "sec_relations");
    expect(relSec?.fieldIDs).toEqual(["fld_rel", "fld_att"]);

    const tableWithDocFirst: Table = { ...table, recordPage: docFirst };
    expect(resolveTimelineBodyField(tableWithDocFirst, table.fields)?.id).toBe("fld_body");
  });

  it("guards dirty RecordPageDesigner against silent discard on Cancel and Escape while allowing clean exit", async () => {
    const user = userEvent.setup();
    const onSaveRecordPage = vi.fn();
    const table = makeRichTable();
    const surface = makeSurface(table);

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
          onSaveRecordPage,
        }}
      />,
    );

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    let designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    await user.click(within(designer).getByRole("button", { name: wt("Cancel") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    await user.click(await screen.findByRole("button", { name: wt("RecordPageHorizontalLayout") }));
    expect(designer.querySelectorAll("[data-designer-section]")).toHaveLength(2);

    await user.click(within(designer).getByRole("button", { name: wt("Cancel") }));
    const confirmByCancel = await screen.findByRole("dialog", { name: wt("Unsaved") });
    await user.click(within(confirmByCancel).getByRole("button", { name: wt("KeepEditing") }));
    expect(screen.queryByRole("dialog", { name: wt("Unsaved") })).toBeNull();
    expect(screen.getByRole("dialog", { name: wt("CustomizeRecordPageTitle") }).querySelectorAll("[data-designer-section]")).toHaveLength(2);

    await user.keyboard("{Escape}");
    expect(await screen.findByRole("dialog", { name: wt("Unsaved") })).toBeTruthy();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: wt("Unsaved") })).toBeNull();
    expect(screen.getByRole("dialog", { name: wt("CustomizeRecordPageTitle") }).querySelectorAll("[data-designer-section]")).toHaveLength(2);

    await user.keyboard("{Escape}");
    const confirmDiscard = await screen.findByRole("dialog", { name: wt("Unsaved") });
    await user.click(within(confirmDiscard).getByRole("button", { name: wt("Discard") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();
    expect(onSaveRecordPage).not.toHaveBeenCalled();
  });

  it("distinguishes In this section vs Move here in section Add field and Add component menus and keeps section selected", async () => {
    const user = userEvent.setup();
    const table = makeRichTable();
    const surface = makeSurface(table);

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
          onSaveRecordPage: (_next, onCommitted) => onCommitted(),
        }}
      />,
    );

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.getAttribute("aria-modal")).toBeNull();

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    await user.click(await screen.findByRole("button", { name: wt("RecordPageHorizontalLayout") }));

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddFieldToSection") }));
    const statusChoice = await screen.findByRole("button", { name: new RegExp(`Status.*${wt("RecordPageMoveHere")}`) });
    expect(statusChoice).toHaveProperty("disabled", false);
    await user.click(statusChoice);

    expect(within(designer).getByRole("button", { name: wt("RecordPageAddFieldToSection") })).toBeTruthy();
    expect(within(designer).getByText(wt("RecordPageSectionHeader"))).toBeTruthy();

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddFieldToSection") }));
    const statusAlreadyHere = await screen.findByRole("button", { name: new RegExp(`Status.*${wt("RecordPageInThisSection")}`) });
    expect(statusAlreadyHere).toHaveProperty("disabled", true);
    const bodyMoveHere = screen.getByRole("button", { name: new RegExp(`Description.*${wt("RecordPageMoveHere")}`) });
    expect(bodyMoveHere).toHaveProperty("disabled", false);
    await user.click(bodyMoveHere);

    expect(within(designer).getByText(wt("RecordPageSectionHeader"))).toBeTruthy();

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    const compStatusHere = await screen.findByRole("button", { name: new RegExp(`Status.*${wt("RecordPageInThisSection")}`) });
    expect(compStatusHere).toHaveProperty("disabled", true);
    const compActionsMove = screen.getByRole("button", { name: new RegExp(`Action Items.*${wt("RecordPageMoveHere")}`) });
    expect(compActionsMove).toHaveProperty("disabled", false);
    await user.click(compActionsMove);

    expect(within(designer).getByText(wt("RecordPageSectionHeader"))).toBeTruthy();
    const allSections = designer.querySelectorAll("[data-designer-section]");
    const horizontalSection = allSections[allSections.length - 1];
    expect(within(horizontalSection as HTMLElement).getByText("Status")).toBeTruthy();
    expect(within(horizontalSection as HTMLElement).getByText("Description")).toBeTruthy();
    expect(within(horizontalSection as HTMLElement).getByText("Action Items")).toBeTruthy();
  });

  it("shows only errors from the active designer save and clears them on retry or reopen", async () => {
    const user = userEvent.setup();
    const table = makeRichTable();
    const surface = makeSurface(table);
    let failNext = true;

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
          onSaveRecordPage: (_next, onCommitted, onFailed) => {
            if (failNext) {
              onFailed?.("Layout save conflict");
              return;
            }
            onCommitted();
          },
        }}
      />,
    );

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    let designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(within(designer).queryByRole("alert")).toBeNull();

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageComplete") }));
    expect(within(designer).getByRole("alert").textContent).toBe("Layout save conflict");

    await user.click(within(designer).getByRole("button", { name: wt("Cancel") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(within(designer).queryByRole("alert")).toBeNull();

    failNext = false;
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageComplete") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();
  });

  it("disables unplaced component fields with a clear limit hint at 20 sections when no section is selected", async () => {
    const user = userEvent.setup();
    const twentySections = Array.from({ length: 20 }, (_, index) => ({
      id: `sec_${index + 1}`,
      title: `Section ${index + 1}`,
      showTitle: true,
      direction: "vertical" as const,
      columns: 1 as const,
      labelPosition: "side" as const,
      fieldIDs: index === 0 ? ["fld_status"] : [],
    }));
    const table = makeRichTable({ sections: twentySections });
    const surface = makeSurface(table);

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
          onSaveRecordPage: (_next, onCommitted) => onCommitted(),
        }}
      />,
    );

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.getAttribute("aria-modal")).toBeNull();

    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    const blockedUnplaced = await screen.findByRole("button", {
      name: new RegExp(`Description.*${wt("RecordPageSectionLimit")}`),
    });
    expect(blockedUnplaced).toHaveProperty("disabled", true);
    expect(screen.getByRole("button", { name: wt("RecordPageHorizontalLayout") })).toHaveProperty("disabled", true);

    await user.keyboard("{Escape}");
    const firstSection = designer.querySelectorAll("[data-designer-section]")[0] as HTMLElement;
    await user.click(firstSection);
    await user.click(within(designer).getByRole("button", { name: wt("RecordPageAddComponent") }));
    const enabledUnplaced = await screen.findByRole("button", { name: /^Description$/ });
    expect(enabledUnplaced).toHaveProperty("disabled", false);
  });

  it("portals RecordPageDesigner into the table section with absolute inset-0 (no fixed), leaves external navigation uncovered, and restores focus on close", async () => {
    const user = userEvent.setup();
    const table = makeRichTable({ mode: "side_peek" });
    const surface = makeSurface(table);

    function ScopedHarness() {
      const [sectionEl, setSectionEl] = useState<HTMLElement | null>(null);
      return (
        <div className="flex">
          <nav aria-label="Library Navigation">Sidebar</nav>
          <section ref={setSectionEl} aria-label={table.name} className="@container/row-peek relative flex-1">
            <RecordOpenPage
              panelRef={createRef()}
              table={table}
              view={table.defaultView}
              surface={surface}
              target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
              fullPage={false}
              designerPortalContainer={sectionEl}
              navigation={{
                rowIDs: ["row_1"],
                onClose: () => {},
                navigate: () => {},
              }}
              actions={{
                deleting: false,
                addProperty: null,
                rowOperation: null,
                onSaveRecordPage: (_next, onCommitted) => onCommitted(),
              }}
            />
          </section>
        </div>
      );
    }

    render(<ScopedHarness />);

    const nav = screen.getByRole("navigation", { name: "Library Navigation" });
    const section = screen.getByRole("region", { name: table.name });
    const customizeBtn = screen.getByRole("button", { name: wt("CustomizeRecordPage") });
    await user.click(customizeBtn);

    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.parentElement).toBe(section);
    expect(nav.contains(designer)).toBe(false);
    expect(designer.closest("aside")).toBeNull();

    const rootClasses = designer.className.split(/\s+/);
    expect(rootClasses).toContain("absolute");
    expect(rootClasses).toContain("inset-0");
    expect(rootClasses).toContain("@container/designer");
    expect(rootClasses).not.toContain("fixed");

    const fixedDescendants = Array.from(designer.querySelectorAll("*")).filter((el) =>
      el.classList.contains("fixed"),
    );
    expect(fixedDescendants).toHaveLength(0);

    await user.click(within(designer).getByRole("button", { name: wt("Cancel") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();
    expect(document.activeElement).toBe(customizeBtn);
  });

  it("hides center_modal fixed backdrop while RecordPageDesigner is open in table section and restores modal + Customize focus on close", async () => {
    const user = userEvent.setup();
    const table = makeRichTable({ mode: "center_modal" });
    const surface = makeSurface(table);

    function CenterModalDesignerHarness() {
      const [sectionEl, setSectionEl] = useState<HTMLElement | null>(null);
      return (
        <section ref={setSectionEl} aria-label={table.name} className="@container/row-peek relative flex-1">
          <RecordOpenPage
            panelRef={createRef()}
            table={table}
            view={table.defaultView}
            surface={surface}
            target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
            fullPage={false}
            designerPortalContainer={sectionEl}
            navigation={{
              rowIDs: ["row_1"],
              onClose: () => {},
              navigate: () => {},
            }}
            actions={{
              deleting: false,
              addProperty: null,
              rowOperation: null,
              onSaveRecordPage: (_next, onCommitted) => onCommitted(),
            }}
          />
        </section>
      );
    }

    render(<CenterModalDesignerHarness />);

    const section = screen.getByRole("region", { name: table.name });
    const backdropBefore = document.body.querySelector('[data-record-backdrop="center_modal"]');
    expect(backdropBefore?.parentElement).toBe(document.body);

    const customizeBtn = screen.getByRole("button", { name: wt("CustomizeRecordPage") });
    await user.click(customizeBtn);

    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.parentElement).toBe(section);
    expect(document.body.querySelector('[data-record-backdrop="center_modal"]')).toBeNull();

    await user.click(within(designer).getByRole("button", { name: wt("Cancel") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();

    const backdropAfter = document.body.querySelector('[data-record-backdrop="center_modal"]');
    expect(backdropAfter?.parentElement).toBe(document.body);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
  });

  it("supports narrow-workspace responsive inspector drawer toggles and saves via always-visible Complete button", async () => {
    const user = userEvent.setup();
    const savedPayloads: Array<RecordPageConfigInput | null> = [];
    const table = makeRichTable();
    const surface = makeSurface(table);

    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={surface}
        target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{
          rowIDs: ["row_1"],
          onClose: () => {},
          navigate: () => {},
        }}
        actions={{
          deleting: false,
          addProperty: null,
          rowOperation: null,
          onSaveRecordPage: (next, onCommitted) => {
            savedPayloads.push(next);
            onCommitted();
          },
        }}
      />,
    );

    await user.click(screen.getByRole("button", { name: wt("CustomizeRecordPage") }));
    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.getAttribute("aria-modal")).toBeNull();

    const settingsBtn = within(designer).getByRole("button", { name: wt("RecordPageSettings") });
    const cancelBtn = within(designer).getByRole("button", { name: wt("Cancel") });
    const completeBtn = within(designer).getByRole("button", { name: wt("RecordPageComplete") });
    expect(settingsBtn.className).toContain("shrink-0");
    expect(cancelBtn.className).toContain("shrink-0");
    expect(completeBtn.className).toContain("shrink-0");
    expect(settingsBtn.querySelector("span")?.className).toContain("@max-[541px]/designer:hidden");

    const inspector = designer.querySelector<HTMLElement>("[data-designer-inspector]")!;
    expect(inspector.className).toContain("@min-[720px]/designer:w-[268px]");
    expect(inspector.className).toContain("@min-[920px]/designer:w-[300px]");
    expect(inspector.className).toContain("@max-[720px]/designer:absolute");
    expect(inspector.getAttribute("data-narrow-open")).toBe("false");
    expect(inspector.className).toContain("@max-[720px]/designer:hidden");

    await user.click(settingsBtn);
    expect(inspector.getAttribute("data-narrow-open")).toBe("true");
    expect(inspector.className).not.toContain("@max-[720px]/designer:hidden");

    const closeInspectorBtn = within(inspector).getByRole("button", { name: wt("Close") });
    expect(closeInspectorBtn.className).toContain("@min-[720px]/designer:hidden");
    await user.click(closeInspectorBtn);
    expect(inspector.getAttribute("data-narrow-open")).toBe("false");

    const firstSection = designer.querySelector<HTMLElement>("[data-designer-section]")!;
    await user.click(firstSection);
    expect(inspector.getAttribute("data-narrow-open")).toBe("true");

    const canvas = designer.querySelector<HTMLElement>("[data-designer-canvas]")!;
    await user.click(canvas);
    expect(inspector.getAttribute("data-narrow-open")).toBe("false");

    await user.click(completeBtn);
    expect(savedPayloads).toHaveLength(1);
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();
  });
});
