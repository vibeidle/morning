// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { modKeyLabel } from "@/lib/platform";
import { resizeTextareaToContent } from "@/lib/use-autogrow-textarea";
import type { Row, Table } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import type { CellSurfaceHandle } from "./cell-surface";
import {
  buildRecordPagePreset,
  classifyTextFieldDisplay,
  effectiveRecordPageMode,
  formatRecordLongTextForMarkdown,
  resolveTimelineBodyField,
  type RecordPageConfigInput,
} from "./record-page";
import { clearRecordTextSampleCache, RecordOpenPage } from "./row-peek";

afterEach(() => {
  cleanup();
  clearRecordTextSampleCache();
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

  it("maps legacy center_modal to full_page without backdrop and switches cleanly between side_peek and full_page", async () => {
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

    const region = screen.getByRole("region", { name: wt("Details") });
    expect(region.getAttribute("data-record-mode")).toBe("full_page");
    expect(document.body.querySelector('[data-record-backdrop="center_modal"]')).toBeNull();
    expect(container.querySelector('[data-record-backdrop="center_modal"]')).toBeNull();
    const modeGroup = screen.getByRole("group", { name: wt("RecordPageMode") });
    expect(within(modeGroup).getAllByRole("button")).toHaveLength(2);

    region.focus();
    await user.keyboard("{Escape}");
    expect(onClose).toHaveBeenCalledTimes(1);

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

  it("M2: closes legacy center_modal (mapped to full_page) on Escape cleanly", async () => {
    const user = userEvent.setup();
    const table = makeRichTable({ mode: "center_modal" });
    const surface = makeSurface(table);

    function LegacyModeHarness() {
      const [open, setOpen] = useState(false);
      return (
        <div>
          <button type="button" onClick={() => setOpen(true)}>
            OpenModalRow
          </button>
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

    render(<LegacyModeHarness />);
    await user.click(screen.getByRole("button", { name: "OpenModalRow" }));

    const region = await screen.findByRole("region", { name: wt("Details") });
    expect(region.getAttribute("data-record-mode")).toBe("full_page");
    region.focus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull();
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

  it("opens RecordPageDesigner in table section for legacy center_modal config (mapped to full_page) and restores Customize focus on close", async () => {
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
    expect(document.body.querySelector('[data-record-backdrop="center_modal"]')).toBeNull();

    const customizeBtn = screen.getByRole("button", { name: wt("CustomizeRecordPage") });
    await user.click(customizeBtn);

    const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
    expect(designer.parentElement).toBe(section);
    expect(within(designer).getByRole("button", { name: wt("RecordPageModeSidePeek") })).toBeTruthy();
    expect(within(designer).getByRole("button", { name: wt("RecordPageModeFullPage") })).toBeTruthy();

    await user.click(within(designer).getByRole("button", { name: wt("Cancel") }));
    expect(screen.queryByRole("dialog", { name: wt("CustomizeRecordPageTitle") })).toBeNull();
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

  it("classifies text fields via classifyTextFieldDisplay thresholds, formats 【小节】 headings outside fences, and uses a view-independent 50-row sample only when no custom layout exists", async () => {
    const textField = rowField("fld_body", "Body", "text");
    expect(classifyTextFieldDisplay(textField, ["", "   ", null, undefined], 0)).toBe("short");
    expect(classifyTextFieldDisplay(textField, ["x".repeat(120), "a", "b", "c", "d"], 0)).toBe("long");
    expect(classifyTextFieldDisplay(textField, ["x".repeat(119), "a", "b", "c", "d"], 0)).toBe("short");
    expect(classifyTextFieldDisplay(textField, ["x".repeat(120), "a", "b", "c", "d", "e"], 0)).toBe("short");
    expect(classifyTextFieldDisplay(textField, ["line1\n" + "b".repeat(34), "a", "b", "c", "d"], 0)).toBe("long");
    expect(classifyTextFieldDisplay(textField, ["line1\n" + "b".repeat(33), "a", "b", "c", "d"], 0)).toBe("short");
    expect(classifyTextFieldDisplay(textField, ["short1", "short2", "short3", "short4", "short5"], 1)).toBe("long");
    expect(effectiveRecordPageMode({ mode: "center_modal" })).toBe("full_page");

    expect(
      formatRecordLongTextForMarkdown("【核心结论】\n正文段落\n```\n【代码块内】\n```"),
    ).toBe("### 核心结论\n正文段落\n```\n【代码块内】\n```");

    const table = makeRichTable(undefined);
    const shortRow: Row = {
      rowID: "row_short",
      etag: "e_short",
      values: {
        fld_title: "Brief item",
        fld_status: "opt_a",
        fld_owner: "Ada",
        fld_body: "【摘要】\n简短分析正文",
      },
      meta: {
        createdAt: "2026-12-10T09:00:00Z",
        createdBy: "local_admin",
        updatedAt: "2026-12-11T10:00:00Z",
        updatedBy: "local_admin",
      },
    };
    const windowBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      if (String(path).includes("/rows/window")) {
        const body = (options as { body: Record<string, unknown> }).body;
        windowBodies.push(body);
        const requested = (body.fields as string[]) ?? [];
        return {
          data: {
            code: "ok",
            data: {
              tableID: table.id,
              definitionETag: table.definitionETag,
              fields: requested.map((id) => {
                const f = table.fields.find((item) => item.id === id)!;
                return { id: f.id, name: f.name, kind: f.kind };
              }),
              items: [
                { rowID: "s1", etag: "es1", values: { fld_owner: "Ada", fld_body: "y".repeat(140) } },
                { rowID: "s2", etag: "es2", values: { fld_owner: "Bob", fld_body: "short" } },
                { rowID: "s3", etag: "es3", values: { fld_owner: "Cal", fld_body: "short" } },
                { rowID: "s4", etag: "es4", values: { fld_owner: "Dan", fld_body: "short" } },
                { rowID: "s5", etag: "es5", values: { fld_owner: "Eve", fld_body: "short" } },
              ],
              total: 5,
              offset: 0,
              hasMore: false,
            },
          },
          response: new Response(JSON.stringify({ code: "ok" })),
        } as never;
      }
      throw new Error(`Unexpected POST ${String(path)}`);
    });

    const boardStyleView = {
      ...table.defaultView,
      view: {
        ...table.defaultView.view,
        layout: "board" as const,
        groupByFieldID: "fld_status",
        hidden: ["fld_body"],
      },
    };
    const surface = makeSurface(table);
    const { container, unmount } = render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={boardStyleView}
        surface={surface}
        target={{ rowID: shortRow.rowID, row: shortRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{ rowIDs: [shortRow.rowID], onClose: () => {}, navigate: () => {} }}
        actions={{ deleting: false, addProperty: null, rowOperation: null }}
      />,
    );

    await waitFor(() => expect(windowBodies).toHaveLength(1));
    expect(windowBodies[0]).toMatchObject({ limit: 50 });
    expect(windowBodies[0]).not.toHaveProperty("view");
    expect(windowBodies[0]).not.toHaveProperty("filter");

    await waitFor(() => {
      expect(container.querySelector('[data-record-long-field="fld_body"]')).toBeTruthy();
    });
    expect(container.querySelector('[data-record-long-field="fld_owner"]')).toBeNull();
    expect(container.querySelector('[data-record-long-field="fld_body"] h3')?.textContent).toBe("摘要");
    expect(screen.queryByRole("button", { name: formatMessage(wt("HiddenProperty"), { count: 1 }) })).toBeNull();
    expect(screen.queryByText(/MORNING_ADMIN_KEY|local_admin/)).toBeNull();
    unmount();

    windowBodies.length = 0;
    const customTable = makeRichTable(buildRecordPagePreset(table, "single_column"));
    render(
      <RecordOpenPage
        panelRef={createRef()}
        table={customTable}
        view={customTable.defaultView}
        surface={makeSurface(customTable)}
        target={{ rowID: shortRow.rowID, row: shortRow, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{ rowIDs: [shortRow.rowID], onClose: () => {}, navigate: () => {} }}
        actions={{ deleting: false, addProperty: null, rowOperation: null }}
      />,
    );
    expect(windowBodies).toHaveLength(0);
  });

  it("Wave 2: honors explicit text field config.display (long/short) without running auto sample fetch", async () => {
    clearRecordTextSampleCache();
    const base = makeRichTable();
    const table: Table = {
      ...base,
      fields: base.fields.map((field) => {
        if (field.id === "fld_owner") {
          return { ...field, config: { ...field.config, display: "long" } };
        }
        if (field.kind === "text" && field.id !== base.primary) {
          return { ...field, config: { ...field.config, display: "short" } };
        }
        return field;
      }),
    };
    const row: Row = {
      rowID: "row_explicit_display",
      etag: "r_exp",
      values: {
        fld_title: "Explicit display row",
        fld_owner: "Short owner string forced long",
        fld_body: "A very long paragraph that would normally trigger auto long-text detection. ".repeat(6),
      },
      meta: { createdAt: "2026-12-31T08:00:00Z", createdBy: "u1", updatedAt: "2026-12-31T08:00:00Z", updatedBy: "u1" },
    };

    const postSpy = vi.spyOn(client, "POST").mockRejectedValue(new Error("Should not call /rows/window when all text fields have explicit display"));

    const { container } = render(
      <RecordOpenPage
        panelRef={createRef()}
        table={table}
        view={table.defaultView}
        surface={makeSurface(table)}
        target={{ rowID: row.rowID, row, error: false, retry: () => {} }}
        fullPage={false}
        navigation={{ rowIDs: [row.rowID], onClose: () => {}, navigate: () => {} }}
        actions={{ deleting: false, addProperty: null, rowOperation: null }}
      />,
    );

    expect(container.querySelector('[data-record-long-field="fld_owner"]')).toBeTruthy();
    expect(container.querySelector('[data-record-long-field="fld_body"]')).toBeNull();
    expect(postSpy).not.toHaveBeenCalled();
  });

  it("Wave 3: renders real row backlinks via BacklinksSection and jumps directly to same-table referencing row", async () => {
    clearRecordTextSampleCache();
    const table = makeRichTable();
    const navigatedRows: string[] = [];
    const getSpy = vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/backlinks") {
        const q = ((options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {}) as Record<string, unknown>;
        expect(q).toMatchObject({ targetKind: "row", targetID: table.id, targetRowID: sampleRow.rowID });
        return {
          data: {
            code: "ok",
            data: {
              items: [
                {
                  sourceKind: "row",
                  sourceNodeID: table.id,
                  sourcePath: table.path,
                  sourceTitle: table.name,
                  sourceRowID: "row_parent",
                  sourceRowTitle: "Parent Order",
                  sourceFieldName: "Related",
                  referenceKind: "relation",
                  excerpt: "Status: Open",
                  updatedAt: "2026-12-31T08:00:00Z",
                },
              ],
              total: 1,
              hasMore: false,
            },
          },
          response: new Response(JSON.stringify({ code: "ok" })),
        } as never;
      }
      throw new Error(`Unexpected GET ${String(endpoint)}`);
    });
    vi.spyOn(client, "POST").mockResolvedValue({
      data: { code: "ok", data: { kind: "rows", tableID: table.id, definitionETag: table.definitionETag, fields: [], items: [], offset: 0, hasMore: false } },
      response: new Response(JSON.stringify({ code: "ok" })),
    } as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <RecordOpenPage
          panelRef={createRef()}
          table={table}
          view={table.defaultView}
          surface={makeSurface(table)}
          target={{ rowID: sampleRow.rowID, row: sampleRow, error: false, retry: () => {} }}
          fullPage={false}
          navigation={{
            rowIDs: [sampleRow.rowID, "row_parent"],
            onClose: () => {},
            navigate: (id) => navigatedRows.push(id),
          }}
          actions={{ deleting: false, addProperty: null, rowOperation: null }}
        />
      </QueryClientProvider>,
    );

    const section = await screen.findByRole("region", { name: wt("Backlinks") });
    const rowBtn = await within(section).findByRole("button", { name: /Parent Order · Orders/ });
    fireEvent.click(rowBtn);
    expect(navigatedRows).toEqual(["row_parent"]);
    expect(getSpy).toHaveBeenCalled();
  });
});
