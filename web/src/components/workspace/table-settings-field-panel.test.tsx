// @vitest-environment jsdom
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setup as setupGrid } from "@/components/table/__fixtures__/grid-test-helpers";
import { client } from "@/lib/api";
import type { Table } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { shellText, wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";
import { useTableTools } from "./definition";
import { clearOptionUsageCache } from "./field-config-form";
import { TableSettings } from "./table-settings";

afterEach(() => {
  cleanup();
  clearOptionUsageCache();
  vi.restoreAllMocks();
});

const ok = (data: unknown) =>
  ({ data: { code: "ok", data }, response: new Response(JSON.stringify({ code: "ok", data })) }) as never;

const okText = (data: unknown) => {
  const raw = JSON.stringify({ code: "ok", data });
  return { data: raw, response: new Response(raw, { headers: { "content-type": "application/json" } }) } as never;
};

const LONG_CJK_PATH =
  "/客户成功部/华东区重点企业客户全生命周期管理与续约跟进台账/2026年度第四季度核心大客户主数据工作表";

function makeRealShapeTable(): Table {
  const fields = [
    { ...rowField("fld_1", "客户名称", "text"), primary: true, description: "签约主体全称", fullTextEligible: true },
    { ...rowField("fld_2", "行业分类", "text"), description: "所属一级行业", fullTextEligible: true },
    {
      ...rowField("fld_3", "阶段状态", "select"),
      description: "当前跟进阶段",
      config: {
        options: [
          { id: "opt_open", name: "Open", color: "blue" },
          { id: "opt_prog", name: "In Progress", color: "amber" },
          { id: "opt_done", name: "Done", color: "green" },
        ],
      },
    },
    { ...rowField("fld_4", "年合同额", "number"), description: "年度经常性收入（元）" },
    { ...rowField("fld_5", "联系人", "text"), description: "", fullTextEligible: true },
    { ...rowField("fld_6", "联系电话", "text"), description: "" },
    { ...rowField("fld_7", "电子邮箱", "text"), description: "" },
    { ...rowField("fld_8", "区域分组", "text"), description: "" },
    { ...rowField("fld_9", "续约日期", "date"), description: "" },
    { ...rowField("fld_10", "风险备注", "text"), description: "", fullTextEligible: true },
    { ...rowField("fld_11", "跟进人", "text"), description: "" },
  ];
  return {
    ...tableFixture,
    id: "tbl_cjk_real",
    path: LONG_CJK_PATH,
    name: "大客户台账",
    description: "用于华东区客户成功团队追踪核心大客户签约、交付与续约健康度。",
    primary: "fld_1",
    fullText: ["fld_1"],
    indexes: [],
    fields,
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

describe("P0-D TableSettings 1160px center, real table.schema preview, and modern option editor", () => {
  it("loads real table.schema preview, handles 61+ CJK path without overflow, and jumps from missing-desc banner to filtered Fields tab", async () => {
    const user = userEvent.setup();
    const table = makeRealShapeTable();
    const callPayloads: Array<Record<string, unknown>> = [];
    const schemaText = `${LONG_CJK_PATH} (${table.id}) primary=客户名称\n- 客户名称#fld_1 (text) — 签约主体全称\n- 阶段状态#fld_3 (select: Open, In Progress, Done)`;

    vi.spyOn(client, "GET").mockImplementation(async (path) => {
      if (String(path) === "/api/v1/workspace/files") {
        return ok({ id: table.id, path: table.path, kind: "table", etag: "n1", tags: ["核心客户", "华东"] });
      }
      return ok(table);
    });

    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      if (String(path) === "/api/v1/call") {
        callPayloads.push(body);
        return okText({
          output: JSON.stringify({
            table: {
              id: table.id,
              path: table.path,
              name: table.name,
              description: table.description,
              rowCount: 42,
            },
            text: schemaText,
          }),
        });
      }
      return ok({ kind: "aggregate", items: [], pagination: { has_more_before: false, has_more_after: false } });
    });

    function Harness() {
      const tools = useTableTools(table, table.defaultView, false, async () => table, () => {});
      return <TableSettings table={table} view={table.defaultView} tools={tools} />;
    }

    render(<Harness />);
    const dialogEl = await screen.findByRole("dialog");
    const dialog = within(dialogEl);

    expect(dialogEl.className).toContain("max-w-[1160px]");
    expect(dialog.getAllByRole("tab")).toHaveLength(4);
    expect(dialog.queryByRole("tab", { name: /danger|危险/i })).toBeNull();
    expect(dialog.getByRole("button", { name: wt("DeleteTable") })).toBeTruthy();

    await waitFor(() => expect(callPayloads).toHaveLength(1));
    expect(callPayloads[0]).toEqual({ name: "table.schema", args: { table: table.id } });

    expect(await dialog.findByText(formatMessage(wt("RecordCount"), { count: 42 }))).toBeTruthy();

    const preview = dialog.getByLabelText(wt("TableAgentSchemaPreview"));
    await waitFor(() => expect(preview.textContent).toContain("- 阶段状态#fld_3 (select: Open, In Progress, Done)"));
    expect(preview.querySelector("[data-agent-schema-text]")?.textContent).toContain("- 客户名称#fld_1");
    expect(preview.querySelector("[data-agent-schema-description]")?.textContent).toContain(table.description);
    expect(preview.textContent).toContain(LONG_CJK_PATH);
    expect(preview.textContent).toContain("KB");
    expect(preview.textContent).not.toContain("{tokens}");
    expect(preview.textContent).not.toContain("{count}");

    const missingBanner = dialogEl.querySelector("[data-agent-missing-desc-banner]");
    expect(missingBanner).not.toBeNull();
    expect(missingBanner!.textContent).toContain(formatMessage(wt("AgentSchemaMissingDesc"), { count: 7 }));

    await user.click(within(missingBanner as HTMLElement).getByRole("button", { name: wt("AgentSchemaFillMissing") }));

    expect(dialog.getByRole("tab", { name: new RegExp(wt("SettingsTabFields")) }).getAttribute("aria-selected")).toBe("true");
    const filterPill = dialogEl.querySelector("[data-missing-desc-filter]") as HTMLButtonElement;
    expect(filterPill.getAttribute("aria-pressed")).toBe("true");
    expect(filterPill.textContent).toContain(formatMessage(wt("FieldsMissingDescFilter"), { count: 7 }));
    expect(filterPill.textContent).not.toContain("{count}");

    const fieldRows = dialogEl.querySelectorAll("[data-field-row]");
    expect(fieldRows).toHaveLength(7);
    expect(dialog.queryByRole("button", { name: `${wt("EditProperty")} 客户名称` })).toBeNull();
    expect(dialog.getByRole("button", { name: `${wt("EditProperty")} 联系人` })).toBeTruthy();
    expect(dialog.queryByRole("button", { name: wt("SyncFieldOrderToView") })).toBeNull();

    expect(dialogEl.querySelector("[data-field-inspector]")).not.toBeNull();
    await user.click(dialog.getByRole("button", { name: wt("FieldInspectorClose") }));
    expect(dialogEl.querySelector("[data-field-inspector]")).toBeNull();
  });

  it("renders modern option editor with one overflow menu per option row supporting Move Up, Merge, and Delete", async () => {
    const user = userEvent.setup();
    const initialTable = makeRealShapeTable();
    const patchCalls: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(initialTable));
    vi.spyOn(client, "POST").mockImplementation(async (path) => {
      if (String(path).includes("/rows/query")) {
        return ok({
          kind: "aggregate",
          items: [
            { group: { fld_3: "opt_open" }, n: 8 },
            { group: { fld_3: "opt_prog" }, n: 4 },
            { group: { fld_3: "opt_done" }, n: 2 },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      return ok({ output: JSON.stringify({ text: "schema" }) });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body: Record<string, unknown> }).body;
      patchCalls.push(body);
      return ok({
        requestID: String(body.requestID ?? "req_opt"),
        status: "committed",
        committed: true,
        items: [{ action: "configure", nodeID: initialTable.id, fieldID: "fld_3", definitionETag: "d2", status: "applied" }],
      });
    });

    function OptionHarness() {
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
      return <TableSettings table={table} view={table.defaultView} tools={tools} initialTab="fields:fld_3" />;
    }

    render(<OptionHarness />);
    const dialog = within(await screen.findByRole("dialog"));
    const formEl = dialog.getByTestId("field-config-form-fld_3");
    const form = within(formEl);

    expect(form.getByText(wt("FieldOptionsHeading"))).toBeTruthy();
    const triggers = formEl.querySelectorAll("[data-option-more-trigger]");
    expect(triggers).toHaveLength(3);

    await user.click(triggers[2] as HTMLElement);
    await user.click(await screen.findByRole("menuitem", { name: wt("Up") }));

    await waitFor(() => expect(patchCalls).toHaveLength(1));
    expect(patchCalls[0]).toMatchObject({
      optionOps: [{ op: "move", id: "opt_done", before: "opt_prog" }],
    });

    await user.click(triggers[2] as HTMLElement);
    await user.click(await screen.findByRole("menuitem", { name: wt("MergeOptionInto") }));
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    await user.click(form.getByRole("button", { name: wt("SettingsMergeConfirmBtn") }));
    await waitFor(() => expect(patchCalls).toHaveLength(2));
    expect(patchCalls[1]).toMatchObject({
      optionOps: [{ op: "merge", id: "opt_done", into: "opt_open" }],
    });
  });

  it("B3: supports adding and removing table tags in General tab and reads back persisted tags", async () => {
    const user = userEvent.setup();
    const table = makeRealShapeTable();
    let persistedTags = ["核心客户", "华东"];
    const metaPatches: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation(async (path) => {
      if (String(path) === "/api/v1/workspace/files") {
        return ok({ id: table.id, path: table.path, kind: "table", etag: "n1", tags: [...persistedTags] });
      }
      if (String(path) === "/api/v1/workspace/summary") {
        return ok({ tags: persistedTags.map((name) => ({ name, count: 1 })) });
      }
      return ok(table);
    });
    vi.spyOn(client, "POST").mockImplementation(async () =>
      okText({ output: JSON.stringify({ table: { id: table.id, rowCount: 10 }, text: "schema" }) }),
    );
    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      const body = (options as { body: { tags?: string[] } }).body;
      if (String(path) === "/api/v1/workspace/files/meta") {
        metaPatches.push(body);
        persistedTags = [...(body.tags ?? [])];
        return ok({ id: table.id, path: table.path, kind: "table", etag: "n2", tags: [...persistedTags] });
      }
      return ok({ status: "committed", committed: true, items: [] });
    });

    function TagHarness() {
      const tools = useTableTools(table, table.defaultView, false, async () => table, () => {});
      return <TableSettings table={table} view={table.defaultView} tools={tools} />;
    }

    const { unmount } = render(<TagHarness />);
    const dialogEl = await screen.findByRole("dialog");
    const dialog = within(dialogEl);

    await dialog.findByText("核心客户");
    const trigger = dialogEl.querySelector<HTMLButtonElement>("[data-table-tags-trigger]");
    expect(trigger).not.toBeNull();
    expect(trigger?.textContent).toContain(shellText("LibraryNoTags"));

    await user.click(trigger!);
    const tagInput = await screen.findByRole("textbox", { name: shellText("LibraryAddTagPlaceholder") });
    await user.type(tagInput, "Q4重点{Enter}");

    await waitFor(() => expect(metaPatches).toHaveLength(1));
    expect(metaPatches[0]).toEqual({ nodeID: table.id, tags: ["核心客户", "华东", "Q4重点"] });
    expect(dialog.getByText("Q4重点")).toBeTruthy();

    await user.keyboard("{Escape}");
    const removeBtn = dialog.getByRole("button", { name: `${shellText("Remove")} 华东` });
    await user.click(removeBtn);

    await waitFor(() => expect(metaPatches).toHaveLength(2));
    expect(metaPatches[1]).toEqual({ nodeID: table.id, tags: ["核心客户", "Q4重点"] });
    expect(dialog.queryByText("华东")).toBeNull();

    unmount();
    render(<TagHarness />);
    const reopenedDialog = within(await screen.findByRole("dialog"));
    await reopenedDialog.findByText("Q4重点");
    expect(reopenedDialog.getByText("核心客户")).toBeTruthy();
    expect(reopenedDialog.queryByText("华东")).toBeNull();
  });
});

describe("P0-E Column header menu and 340px right FieldSidePanel", () => {
  it("streamlines column header menu, opens 340px docked right FieldSidePanel mutually exclusive with RowPeek, and restores focus on Escape", async () => {
    const user = userEvent.setup();
    setupGrid([{ rowID: "r1", etag: "e1", values: { name: "Acme Corp", score: "88", amount: 120 } }]);

    await screen.findByRole("gridcell", { name: "Name · r1" });

    const colHeaderBtn = screen.getByRole("button", { name: `Score · ${wt("FieldSettings")}` });
    await user.click(colHeaderBtn);

    const colMenu = await screen.findByRole("menu", { name: "Score" });
    expect(within(colMenu).getByRole("menuitem", { name: wt("EditProperty") })).toBeTruthy();
    expect(within(colMenu).getByRole("menuitem", { name: new RegExp(wt("Type")) })).toBeTruthy();
    expect(within(colMenu).queryByRole("menuitem", { name: /delete|删除/i })).toBeNull();

    await user.click(within(colMenu).getByRole("menuitem", { name: wt("EditProperty") }));

    const sidePanel = await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Score` });
    expect(sidePanel.hasAttribute("data-field-side-panel")).toBe(true);
    expect(sidePanel.className).toContain("w-[340px]");
    expect(screen.queryByRole("dialog")).toBeNull();

    const otherColBtn = screen.getByRole("button", { name: `Amount · ${wt("FieldSettings")}` });
    await user.click(otherColBtn);
    expect(screen.queryByRole("menu", { name: "Amount" })).toBeNull();
    expect(await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Amount` })).toBeTruthy();

    const openRowBtn = document.querySelector("[data-open-row]") as HTMLElement;
    expect(openRowBtn).not.toBeNull();
    await user.click(openRowBtn);
    await waitFor(() => expect(document.querySelector("[data-field-side-panel]")).toBeNull());
    expect(await screen.findByRole("region", { name: wt("Details") })).toBeTruthy();

    await user.click(colHeaderBtn);
    await user.click(within(await screen.findByRole("menu", { name: "Score" })).getByRole("menuitem", { name: wt("EditProperty") }));
    await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Score` });
    await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());

    await user.keyboard("{Escape}");
    await waitFor(() => expect(document.querySelector("[data-field-side-panel]")).toBeNull());
    expect(document.activeElement).toBe(colHeaderBtn);
  });

  it("guards unsaved inline delete confirmation when clicking another column header while FieldSidePanel is open", async () => {
    const user = userEvent.setup();
    setupGrid([{ rowID: "r1", etag: "e1", values: { name: "Acme Corp", score: "88", amount: 120 } }]);
    await screen.findByRole("gridcell", { name: "Name · r1" });

    const scoreColBtn = screen.getByRole("button", { name: `Score · ${wt("FieldSettings")}` });
    await user.click(scoreColBtn);
    await user.click(within(await screen.findByRole("menu", { name: "Score" })).getByRole("menuitem", { name: wt("EditProperty") }));

    const sidePanel = await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Score` });
    await user.click(within(sidePanel).getByRole("button", { name: wt("DeleteFieldConfirm") }));
    await waitFor(() => expect(within(sidePanel).getByText(formatMessage(wt("DeleteFieldTitle"), { name: "Score" }))).toBeTruthy());

    const amountColBtn = screen.getByRole("button", { name: `Amount · ${wt("FieldSettings")}` });
    await user.click(amountColBtn);

    const guard = sidePanel.querySelector("[data-field-switch-guard]") as HTMLElement;
    expect(guard).not.toBeNull();
    expect(guard.textContent).toContain("Amount");
    expect(within(sidePanel).getByText(formatMessage(wt("DeleteFieldTitle"), { name: "Score" }))).toBeTruthy();

    await user.click(within(guard).getByRole("button", { name: wt("FieldPanelKeepConfirming") }));
    expect(sidePanel.querySelector("[data-field-switch-guard]")).toBeNull();
    expect(screen.getByRole("complementary", { name: `${wt("EditProperty")}: Score` })).toBeTruthy();

    await user.click(amountColBtn);
    const guardAgain = sidePanel.querySelector("[data-field-switch-guard]") as HTMLElement;
    await user.click(within(guardAgain).getByRole("button", { name: wt("FieldPanelDiscardAndSwitch") }));
    expect(await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Amount` })).toBeTruthy();
  });
});
