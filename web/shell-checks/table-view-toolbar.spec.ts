import { join } from "node:path";
import { expect, test, type APIRequestContext, type Locator, type Page, type Response, type TestInfo } from "@playwright/test";
import { requestID } from "./request-id";

test.use({ locale: "en-US" });

const tables = "/api/v1/workspace/tables";
type Fixture = { tableID: string; viewID: string; fields: Record<string, string>; rows: string[]; retail: string };
let fixture: Fixture;

async function data(request: APIRequestContext, path: string, method = "GET", body?: unknown) {
  const response = await request.fetch(path, { method, ...(body === undefined ? {} : { data: body }) });
  expect(response.ok(), `${method} ${path}: ${await response.text()}`).toBe(true);
  const result = await response.json();
  expect(result.code).toBe("ok");
  return result.data;
}

async function makeFixture(request: APIRequestContext): Promise<Fixture> {
  const options = [
    { name: "Technology", color: "blue" },
    { name: "Retail", color: "green" },
  ];
  const created = await data(request, tables, "POST", {
    requestID: requestID(), path: `/Customers-${requestID()}.data`, name: "Customers", fullText: [],
    fields: [
      { name: "Name", kind: "text", primary: true },
      { name: "Industry", kind: "select", config: { options } },
      { name: "Tags", kind: "multiSelect", config: { options: [{ name: "Priority", color: "orange" }, { name: "Renewal", color: "green" }] } },
      { name: "Annual revenue", kind: "number", config: { format: "currency", currency: "CNY", decimals: 2 } },
      { name: "Website", kind: "url" },
      { name: "Active", kind: "checkbox" },
    ],
  });
  const tableID = created.items[0].nodeID as string;
  const table = await data(request, `${tables}/${tableID}`);
  const fields = Object.fromEntries(table.fields.map((field: { id: string; name: string }) => [field.name, field.id])) as Record<string, string>;
  const metadata = table.fields as { id: string; name: string; config: { options?: { id: string; name: string }[] } }[];
  const optionID = (fieldName: string, name: string) => metadata.find(field => field.name === fieldName)!.config.options!.find(option => option.name === name)!.id;
  const inserted = await data(request, `${tables}/${tableID}/rows`, "POST", {
    requestID: requestID(), rows: [
      ["Northwind Systems", "Technology", "Priority", 2000000, "https://northwind.example"],
      ["Northwind Research", "Technology", "Renewal", 1891063.25, "https://research.example"],
      ["Retail Goods", "Retail", "Priority", 999999.99, "https://retail.example"],
    ].map(([name, industry, tags, revenue, website]) => ({
      [fields.Name]: name,
      [fields.Industry]: optionID("Industry", industry as string),
      [fields.Tags]: [optionID("Tags", tags as string)],
      [fields["Annual revenue"]]: revenue,
      [fields.Website]: website,
      [fields.Active]: name !== "Retail Goods",
    })),
  });
  return { tableID, viewID: table.defaultView.view.id, fields, rows: inserted.items.map((row: { rowID: string }) => row.rowID), retail: optionID("Industry", "Retail") };
}

async function openTable(page: Page) {
  await page.goto(`/workspace?nodeID=${fixture.tableID}&view=${fixture.viewID}`);
  await expect(page.getByRole("grid", { name: "Customers" })).toBeVisible();
}
const filterPanel = (page: Page) => page.getByRole("dialog", { name: "Filter", exact: true });

async function addFilter(page: Page, property: string, operator: string, value?: string) {
  await page.getByRole("button", { name: /Filter|筛选/, exact: true }).click();
  await filterPanel(page).getByRole("button", { name: "Add filter", exact: true }).click();
  const propertyPicker = page.getByLabel(/Fields|字段列表/, { exact: true });
  await propertyPicker.focus();
  await page.keyboard.press("Enter");
  const fieldOption = page.getByRole("menuitemradio", { name: property, exact: true });
  await fieldOption.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("button", { name: /Apply to this view/ })).toHaveCount(0);
  const operatorPicker = page.getByRole("button", { name: /Operator|运算符/, exact: true });
  await operatorPicker.focus();
  await page.keyboard.press("Enter");
  const operatorName = ({ is: "Is", contains: "Contains" } as Record<string, string>)[operator] ?? operator;
  const operatorChoice = page.getByRole("menuitemradio", { name: operatorName, exact: true });
  await operatorChoice.focus();
  await page.keyboard.press("Enter");
  if (value !== undefined) {
    const operand = page.getByLabel(/Value|值/, { exact: true });
    if (await operand.evaluate(element => element.tagName === "BUTTON")) {
      await operand.focus();
      await page.keyboard.press("Enter");
      const option = page.getByRole("listbox", { name: property }).getByRole("option", { name: value, exact: true });
      await option.focus();
      await expect(option.locator("[class*='text-option-6-fg']")).toHaveCount(1);
      await page.keyboard.press("Enter");
    } else {
      await operand.focus();
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.type(value);
    }
  }
}
async function readView(page: Page, viewID = fixture.viewID) {
  return data(page.request, `${tables}/${fixture.tableID}/views/${viewID}`);
}
async function screenshotStates(page: Page, testInfo: TestInfo, state: string, target: Locator, reopen: () => Promise<void> = async () => {}) {
  await page.evaluate(() => { localStorage.setItem("toolbar-screenshot-locale", "en"); });
  await page.reload();
  await reopen();
  await expect.poll(async () => page.evaluate(() => navigator.languages[0])).toBe("en-US");
  for (const [width, height, size] of [[1440, 900, "wide"], [1024, 768, "medium"], [640, 480, "compact"]] as const) {
    for (const theme of ["light", "dark"] as const) {
      await page.setViewportSize({ width, height });
      await page.evaluate(value => { localStorage.setItem("morning-theme", value); document.documentElement.classList.toggle("dark", value === "dark"); }, theme);
      if (!(await target.isVisible().catch(() => false))) await reopen();
      await expect(target).toBeVisible();
      await page.evaluate(() => document.getAnimations().forEach(animation => animation.finish()));
      await page.screenshot({ path: testInfo.outputPath(`toolbar-${state}-${size}-${theme}-en.png`), animations: "disabled" });
    }
  }
  await page.evaluate(() => { localStorage.setItem("toolbar-screenshot-locale", "zh"); });
  await page.reload();
  await reopen();
  await expect.poll(async () => page.evaluate(() => navigator.languages[0])).toBe("zh-CN");
  await page.setViewportSize({ width: 640, height: 480 });
  for (const theme of ["light", "dark"] as const) {
    await page.evaluate(value => { localStorage.setItem("morning-theme", value); document.documentElement.classList.toggle("dark", value === "dark"); }, theme);
    await expect(target).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath(`toolbar-${state}-compact-${theme}-zh.png`), animations: "disabled" });
  }
  await page.evaluate(() => { localStorage.removeItem("toolbar-screenshot-locale"); });
  await page.reload();
  await reopen();
}

test.beforeAll(async ({ request }) => {
  expect((await request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  fixture = await makeFixture(request);
});
test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "languages", { configurable: true, get: () => localStorage.getItem("toolbar-screenshot-locale") === "zh" ? ["zh-CN"] : ["en-US"] });
  });
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

test("row 1: filter selects Technology, autosaves without Apply, survives reload", async ({ page }) => {
  await openTable(page);
  await page.getByRole("gridcell", { name: `Industry · ${fixture.rows[0]}`, exact: true }).dblclick();
  const cellSearch = page.getByRole("textbox", { name: "Search or create an option", exact: true });
  const cellRetail = page.getByRole("listbox", { name: "Industry", exact: true }).getByRole("option").filter({ has: page.getByRole("button", { name: "Retail", exact: true }) });
  await expect(cellSearch).toBeFocused();
  await cellSearch.press("ArrowDown");
  await expect(cellSearch).toHaveAttribute("aria-activedescendant", (await cellRetail.getAttribute("id"))!);
  await expect(cellRetail).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  await page.keyboard.press("Escape");
  await addFilter(page, "Industry", "is", "Technology");
  const chip = page.getByRole("button", { name: "Industry: Technology", exact: true });
  await expect(chip).toBeVisible();
  await expect(chip).toHaveAttribute("aria-label", "Industry: Technology");
  expect(await chip.innerText()).toBe("Industry: Technology");
  await expect(page.getByRole("grid").getByText("Northwind Systems", { exact: true })).toBeVisible();
  await expect(page.getByRole("grid").getByText("Retail Goods", { exact: true })).toHaveCount(0);
  const saved = await readView(page);
  expect(saved.view.filter).toMatchObject({ op: "is", field: fixture.fields.Industry });
  await page.reload();
  await expect(page.getByRole("grid").getByText("Northwind Research", { exact: true })).toBeVisible();
  await expect(page.getByRole("grid").getByText("Retail Goods", { exact: true })).toHaveCount(0);
  await chip.click();
  const editor = page.getByLabel(/Operator|运算符/, { exact: true });
  await expect(editor).toBeVisible();
  await expect(page.getByRole("dialog").locator("select")).toHaveCount(0);
  const search = page.getByRole("textbox", { name: "Search options", exact: true });
  const technology = page.getByRole("option", { name: "Technology", exact: true });
  const retail = page.getByRole("option", { name: "Retail", exact: true });
  await expect(technology).toHaveAttribute("aria-selected", "true");
  await search.press("ArrowDown");
  await expect(search).toHaveAttribute("aria-activedescendant", (await retail.getAttribute("id"))!);
  await expect(retail).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  await expect(technology).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  await expect(search.locator("..")).toHaveCSS("height", "30px");
  await screenshotStates(page, test.info(), "filter-chip-editor", editor, async () => page.getByRole("button", { name: "Industry: Technology", exact: true }).click());
  await page.keyboard.press("Escape");
  await chip.click();
  await page.getByRole("dialog").getByRole("button", { name: /More actions|更多操作/ }).press("Enter");
  await page.getByRole("menuitem", { name: /Remove|移除/, exact: true }).press("Enter");
  await expect.poll(async () => (await readView(page)).view.filter).toBeUndefined();
  await page.getByRole("button", { name: /Filter|筛选/, exact: true }).click();
  await page.getByRole("button", { name: /Add filter group|添加筛选组/, exact: true }).click();
  const group = page.getByLabel(/Group|条件组/, { exact: true });
  await group.focus();
  await page.keyboard.press("Enter");
  const anyCondition = page.getByRole("menuitemradio", { name: /Any condition|满足任一条件/, exact: true });
  await anyCondition.focus();
  await page.keyboard.press("Enter");
  await expect(group).toContainText(/Any condition|满足任一条件/);
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: /Filter|筛选/, exact: true }).click();
  await filterPanel(page).getByRole("button", { name: "Add filter", exact: true }).click();
  const fieldPicker = page.getByLabel(/Fields|字段列表/, { exact: true });
  await fieldPicker.focus();
  await page.keyboard.press("Enter");
  const checkboxField = page.getByRole("menuitemradio", { name: "Active", exact: true });
  await checkboxField.focus();
  await page.keyboard.press("Enter");
  const checkboxOperator = page.getByLabel(/Operator|运算符/, { exact: true });
  await checkboxOperator.focus();
  await page.keyboard.press("Enter");
  const equals = page.getByRole("menuitemradio", { name: /Equals|等于/, exact: true });
  await equals.focus();
  await page.keyboard.press("Enter");
  const checkboxValue = page.getByLabel(/Value|值/, { exact: true });
  await expect(checkboxValue).toHaveAttribute("role", "checkbox");
  await checkboxValue.focus();
  await page.keyboard.press("Space");
  await expect(checkboxValue).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("Escape");
});

test("filter option search leaves only Renewal and saves the keyboard choice", async ({ page }) => {
  await openTable(page);
  await addFilter(page, "Tags", "Contains any");
  await page.getByRole("button", { name: "Add Value", exact: true }).click();
  await page.getByRole("button", { name: "Value 1", exact: true }).press("Enter");
  const options = page.getByRole("listbox", { name: "Tags" }).getByRole("option");
  await expect(options).toHaveText(["Priority", "Renewal"]);
  const search = page.getByRole("textbox", { name: "Search options", exact: true });
  await expect(search).toBeFocused();
  await page.keyboard.type("Ren");
  await expect(options).toHaveText(["Renewal"]);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("button", { name: "Tags: contains any Renewal", exact: true })).toBeVisible();
  await expect(page.getByRole("grid").getByText("Northwind Research", { exact: true })).toBeVisible();
  await expect(page.getByRole("grid").getByText("Northwind Systems", { exact: true })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Tags: contains any Renewal", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: /More actions|更多操作/ }).click();
  await page.getByRole("menuitem", { name: /Remove|移除/, exact: true }).click();
  await expect.poll(async () => (await readView(page)).view.filter).toBeUndefined();
});

test("negating a root chip or group saves the complement across reload", async ({ page }) => {
  await openTable(page);
  await addFilter(page, "Industry", "is", "Technology");
  const originalChip = page.getByRole("button", { name: "Industry: Technology", exact: true });
  await expect(originalChip).toBeVisible();
  const original = (await readView(page)).view.filter;
  await page.keyboard.press("Escape");
  await originalChip.click();
  const negate = page.getByRole("button", { name: "Not", exact: true });
  await page.getByRole("dialog").getByRole("button", { name: "More actions" }).click();
  await page.getByRole("menuitem", { name: "Not", exact: true }).press("Enter");
  await expect.poll(async () => (await readView(page)).view.filter).toEqual({ op: "not", args: [original] });
  await page.reload();
  const grid = page.getByRole("grid", { name: "Customers" });
  await expect(grid.getByText("Retail Goods", { exact: true })).toBeVisible();
  await expect(grid.getByText(/^Northwind (Systems|Research)$/)).toHaveCount(0);
  const negatedChip = page.getByRole("button", { name: "Not (Industry: Technology)", exact: true });
  await negatedChip.click();
  await expect(negate).toHaveAttribute("aria-pressed", "true");
  const industryOptions = page.getByRole("dialog").getByRole("listbox", { name: "Industry", exact: true });
  const filterAction = page.getByRole("button", { name: "Filter", exact: true });
  const toggleIndustry = async (condition: unknown) => {
    await industryOptions.getByRole("option", { name: "Retail", exact: true }).click();
    await expect(page.getByRole("dialog")).toHaveCount(1);
    await expect.poll(async () => (await readView(page)).view.filter.args[0]).toEqual({ ...original, value: fixture.retail });
    await expect(filterAction).toBeEnabled();
    await industryOptions.getByRole("option", { name: "Technology", exact: true }).click();
    await expect.poll(async () => (await readView(page)).view.filter).toEqual(condition);
    await expect(filterAction).toBeEnabled();
  };
  await toggleIndustry({ op: "not", args: [original] });
  await negate.press("Space");
  await expect.poll(async () => (await readView(page)).view.filter).toEqual(original);

  await page.reload();
  await addFilter(page, "Name", "contains", "Systems");
  await expect.poll(async () => (await readView(page)).view.filter?.op).toBe("and");
  const compound = (await readView(page)).view.filter;
  await expect(grid.getByText("Northwind Systems", { exact: true })).toBeVisible();
  await expect(grid.getByText(/^(Northwind Research|Retail Goods)$/)).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: /^All conditions \(/i }).click();
  await toggleIndustry(compound);
  await negate.press("Space");
  await expect.poll(async () => (await readView(page)).view.filter).toEqual({ op: "not", args: [compound] });
  await page.reload();
  await expect(grid.getByText("Retail Goods", { exact: true })).toBeVisible();
  await expect(grid.getByText("Northwind Research", { exact: true })).toBeVisible();
  await expect(grid.getByText("Northwind Systems", { exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: /^Not \(All conditions/ }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove", exact: true }).first().click();
  await expect.poll(async () => (await readView(page)).view.filter).toBeUndefined();
});

test("row 2: descending revenue sorts numerically and exposes sort controls", async ({ page }) => {
  await openTable(page);
  await page.getByRole("button", { name: /Sort|排序/, exact: true }).click();
  const picker = page.getByRole("combobox", { name: /Add sort|添加排序/ });
  await picker.focus();
  await page.keyboard.type("Annual revenue");
  await page.keyboard.press("Enter");
  await page.getByRole("button", { name: /Descending|降序/, exact: true }).click();
  const first = await data(page.request, `${tables}/${fixture.tableID}/rows/query`, "POST", { view: fixture.viewID, fields: [fixture.fields.Name, fixture.fields["Annual revenue"]], limit: 1 });
  expect(first.items[0].values[fixture.fields.Name]).toBe("Northwind Systems");
  expect((await readView(page)).view.sort).toEqual([{ field: fixture.fields["Annual revenue"], desc: true }]);
  await picker.selectOption(fixture.fields.Name);
  await page.getByRole("button", { name: /Move up Name|上移 Name/ }).focus();
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await readView(page)).view.sort).toEqual([
    { field: fixture.fields.Name },
    { field: fixture.fields["Annual revenue"], desc: true },
  ]);
  const moveNameDown = page.getByRole("button", { name: /Move down Name|下移 Name/ });
  await expect(moveNameDown).toBeEnabled();
  await moveNameDown.focus();
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await readView(page)).view.sort).toEqual([
    { field: fixture.fields["Annual revenue"], desc: true },
    { field: fixture.fields.Name },
  ]);
  const sortableRows = page.getByRole("dialog").locator('div[draggable="true"]');
  await sortableRows.filter({ hasText: "Name" }).dragTo(sortableRows.filter({ hasText: "Annual revenue" }));
  await expect.poll(async () => (await readView(page)).view.sort).toEqual([
    { field: fixture.fields.Name },
    { field: fixture.fields["Annual revenue"], desc: true },
  ]);
  for (const [width, height] of [[640, 480], [1024, 768], [1440, 900]]) {
    await page.setViewportSize({ width, height });
    await openTable(page);
    await page.getByRole("button", { name: "Sort", exact: true }).click();
    const panel = page.getByRole("dialog").filter({ has: picker });
    const moves = panel.getByRole("button", { name: /^Move (up|down) / });
    await expect(moves).toHaveCount(4);
    const geometry = await panel.evaluate(element => {
      const rect = element.getBoundingClientRect();
      const controls = [...element.querySelectorAll("button, select")].map(control => {
        const { left, right, top, bottom } = control.getBoundingClientRect();
        return { label: control.getAttribute("aria-label"), left, right, top, bottom };
      });
      return { left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom, scrollLeft: element.scrollLeft, controls };
    });
    expect(geometry.scrollLeft).toBe(0);
    expect(geometry.left).toBeGreaterThanOrEqual(0);
    expect(geometry.right).toBeLessThanOrEqual(width);
    for (const { label, left, right, top, bottom } of geometry.controls) {
      const name = `${label} at ${width}×${height}`;
      expect(left, name).toBeGreaterThanOrEqual(0);
      expect(right, name).toBeLessThanOrEqual(width);
      expect(top, name).toBeGreaterThanOrEqual(0);
      expect(bottom, name).toBeLessThanOrEqual(height);
      expect(left, name).toBeGreaterThanOrEqual(geometry.left);
      expect(right, name).toBeLessThanOrEqual(geometry.right);
      expect(top, name).toBeGreaterThanOrEqual(geometry.top);
      expect(bottom, name).toBeLessThanOrEqual(geometry.bottom);
    }
    await page.screenshot({ path: process.env.R3_SORT_SHOTS ? join(process.env.R3_SORT_SHOTS, `sort-${width}.png`) : test.info().outputPath(`sort-${width}.png`), animations: "disabled" });
  }
  await screenshotStates(page, test.info(), "sort-popover", picker, async () => page.getByRole("button", { name: /Sort|排序/, exact: true }).click());
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: /Sort|排序/, exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove Annual revenue" }).focus();
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await readView(page)).view.sort).toEqual([{ field: fixture.fields.Name }]);
});

test("row 3: search is keyboard-driven and never writes the view", async ({ page }) => {
  await openTable(page);
  const before = await readView(page);
  await page.getByRole("button", { name: "Search this table" }).click();
  const input = page.getByRole("textbox", { name: "Search this table" });
  await input.focus();
  await page.keyboard.type("Northwind");
  await expect(page.getByRole("grid").getByText("Northwind Systems", { exact: true })).toBeVisible();
  await expect(page.getByRole("grid").getByText("Retail Goods", { exact: true })).toHaveCount(0);
  const after = await readView(page);
  expect(after.view).toEqual(before.view);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", { name: "Search this table" })).toBeVisible();
  await expect(page.getByRole("textbox", { name: "Search this table" })).toHaveCount(0);
  expect((await readView(page)).view).toEqual(before.view);
});

test("row 4: an empty filter explains the result and Clear filter resets it", async ({ page }) => {
  await openTable(page);
  await addFilter(page, "Name", "contains", "No such customer");
  await expect(page.getByText(/No rows match this filter\.|没有符合此筛选条件的行。/, { exact: true })).toBeVisible();
  const clear = page.getByRole("button", { name: /Clear filter|清除筛选/, exact: true }).last();
  await clear.focus();
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await readView(page)).view.filter).toBeUndefined();
});

test("row 5: server-non-sortable multi-value Tags is absent", async ({ page }) => {
  await openTable(page);
  await page.getByRole("button", { name: /Sort|排序/, exact: true }).focus();
  await page.keyboard.press("Enter");
  const picker = page.getByRole("combobox", { name: /Add sort|添加排序/ });
  await picker.focus();
  await page.keyboard.type("Tags");
  await expect(picker.locator("option", { hasText: "Tags" })).toHaveCount(0);
});

test("toolbar view controls rename in place and keep Properties discoverable", async ({ page }) => {
  await openTable(page);
  await page.getByRole("tab", { name: "Table" }).click();
  await expect(page.getByRole("menuitem", { name: /Delete view|删除视图/ })).toBeDisabled();
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: /New view|新建视图/ }).click();
  const rename = page.locator('input[aria-label="Rename view"], input[aria-label="重命名视图"]');
  await expect(rename).toHaveValue(/^(Table|表格) 2$/);
  await screenshotStates(page, test.info(), "inline-new-view-rename", rename, async () => {
    const existingView = page.getByRole("tab", { name: /Table 2|表格 2/, exact: true });
    await existingView.click();
    await expect(page.getByRole("menuitem", { name: /Rename view|重命名视图/, exact: true })).toBeVisible();
    await page.getByRole("menuitem", { name: /Rename view|重命名视图/, exact: true }).click();
    await expect(rename).toBeVisible();
  });
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: /New view|新建视图/, exact: true }).click();
  await expect(rename).toHaveValue(/^(Table|表格) \d+$/);
  await rename.focus();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("Technology");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("tab", { name: "Technology" })).toBeVisible();
  await page.getByRole("tab", { name: "Technology" }).click();
  await page.getByRole("menuitem", { name: /Rename view|重命名视图/, exact: true }).waitFor();
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "More actions" }).click();
  await page.getByRole("menuitem", { name: /Properties|属性/, exact: true }).click();
  await expect(page.getByRole("checkbox", { name: /Visible Name|显示 Name/ })).toBeVisible();
  const industryDown = page.getByRole("button", { name: /Move down Industry|下移 Industry/ });
  await industryDown.focus();
  await page.keyboard.press("Enter");
  const table = await data(page.request, `${tables}/${fixture.tableID}`);
  const newViewID = [...table.views].reverse().find((entry: { name: string }) => entry.name === "Technology").id;
  await expect.poll(async () => (await readView(page, newViewID)).view.fieldOrder.indexOf(fixture.fields.Industry)).toBeGreaterThan(1);
  const propertyRows = page.getByRole("dialog").locator('div[draggable="true"]');
  await propertyRows.filter({ hasText: "Website" }).dragTo(propertyRows.filter({ hasText: "Name" }));
  await expect.poll(async () => (await readView(page, newViewID)).view.fieldOrder.indexOf(fixture.fields.Website)).toBeLessThan(1);
  const visibleWebsite = page.getByRole("checkbox", { name: /Visible Website|显示 Website/ });
  await expect(visibleWebsite).toBeEnabled();
  await visibleWebsite.focus();
  await expect(visibleWebsite).toBeFocused();
  await visibleWebsite.press("Space");
  await expect.poll(async () => (await readView(page, newViewID)).view.hidden).toContain(fixture.fields.Website);
  await expect(visibleWebsite).toBeEnabled();
  await visibleWebsite.focus();
  await visibleWebsite.press("Space");
  await expect.poll(async () => (await readView(page, newViewID)).view.hidden).not.toContain(fixture.fields.Website);
  await page.keyboard.press("Escape");
  const overflow = page.getByRole("region", { name: "Customers" }).getByRole("button", { name: "More actions", exact: true });
  await expect(overflow).toBeFocused();
  await overflow.press("Enter");
  const propertiesAction = page.getByRole("menuitem", { name: "Properties", exact: true });
  await expect(propertiesAction).toBeEnabled();
  await propertiesAction.press("Enter");
  const properties = page.getByRole("dialog", { name: "Properties", exact: true });
  await expect(properties).toBeVisible();
  await properties.getByRole("button", { name: "Move up Industry", exact: true }).press("Enter");
  await expect.poll(async () => (await readView(page, newViewID)).view.fieldOrder.indexOf(fixture.fields.Industry)).toBe(2);
  const visibleTags = properties.getByRole("checkbox", { name: "Visible Tags", exact: true });
  await expect(visibleTags).toBeEnabled();
  await visibleTags.press("Space");
  await expect.poll(async () => (await readView(page, newViewID)).view.hidden).toContain(fixture.fields.Tags);
  await expect(properties).toBeVisible();
  const visibleName = page.getByRole("checkbox", { name: /Visible Name|显示 Name/ });
  await page.goto(`/workspace?nodeID=${fixture.tableID}&view=${newViewID}`);
  await page.getByRole("region", { name: "Customers" }).getByRole("button", { name: /More actions|更多操作/, exact: true }).click();
  await page.getByRole("menuitem", { name: /Properties|属性/, exact: true }).click();
  await screenshotStates(page, test.info(), "properties-popover", visibleName, async () => {
    if (!(await page.getByRole("menuitem", { name: /Properties|属性/, exact: true }).isVisible().catch(() => false)))
      await page.getByRole("region", { name: "Customers" }).getByRole("button", { name: /More actions|更多操作/, exact: true }).click();
    await page.getByRole("menuitem", { name: /Properties|属性/, exact: true }).click();
  });
  await page.keyboard.press("Escape");
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.getByRole("region", { name: "Customers" }).getByRole("button", { name: /More actions|更多操作/, exact: true }).click();
  await page.getByRole("menuitem", { name: "Copy view link" }).click();
  const link = new URL(await page.evaluate(() => navigator.clipboard.readText()));
  expect(link.searchParams.get("view")).toBe(newViewID);
  await page.goto(`${link.pathname}${link.search}`);
  await expect(page.getByRole("tab", { name: "Technology" })).toHaveAttribute("aria-selected", "true");
});

test("new view reuses the first free number after duplicating and deleting a view", async ({ page }) => {
  const table = await data(page.request, tables, "POST", {
    requestID: requestID(), path: `/View names-${requestID()}.data`,
    fields: [{ name: "Name", kind: "text", primary: true }],
  });
  const tableURL = `${tables}/${table.items[0].nodeID}`;
  for (const name of ["Table 2", "Table 3", "Table 4"]) {
    const receipt = await data(page.request, `${tableURL}/views`, "POST", { requestID: requestID(), name });
    expect(receipt.committed).toBe(true);
  }
  await page.goto(`/workspace?nodeID=${table.items[0].nodeID}`);
  const original = page.getByRole("tab", { name: "Table 4", exact: true });
  await original.click({ button: "right" });
  await page.getByRole("menuitem", { name: "Duplicate view", exact: true }).click();
  const copy = page.getByRole("tab", { name: "Table 5", exact: true });
  await expect(copy).toHaveAttribute("aria-selected", "true");
  await original.click({ button: "right" });
  await page.getByRole("menuitem", { name: "Delete view…", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: /^(Delete|删除)$/ }).click();
  await expect(original).toHaveCount(0);

  const add = page.getByRole("button", { name: "New view", exact: true });
  const rename = page.getByRole("tab", { name: "Rename view", exact: true });
  for (const [activation, name] of [["pointer", "Table 4"], ["keyboard", "Table 6"]]) {
    if (activation === "pointer") await add.click();
    else await add.press("Enter");
    await expect(rename).toHaveValue(name);
    await expect(rename).toHaveAttribute("aria-selected", "true");
    const latest = await data(page.request, tableURL);
    const created = latest.views.find((view: { name: string }) => view.name === name);
    expect(created).toBeDefined();
    expect(new URL(page.url()).searchParams.get("view")).toBe(created.id);
    await page.reload();
    await expect(page.getByRole("tab", { name, exact: true })).toHaveAttribute("aria-selected", "true");
  }
  await expect(copy).toBeVisible();
});

test("a stale window creates and selects the next free view after another window commits", async ({ page, browser }) => {
  const created = await data(page.request, tables, "POST", {
    requestID: requestID(), path: `/Stale views-${requestID()}.data`,
    fields: [{ name: "Name", kind: "text", primary: true }],
  });
  const id = created.items[0].nodeID;
  const tableURL = `${tables}/${id}`;
  const url = `/workspace?nodeID=${id}`;
  const addView = (window: Page) => window.getByRole("button", { name: "New view", exact: true });
  const renameView = (window: Page) => window.getByRole("tab", { name: "Rename view", exact: true });
  await page.goto(url);
  await expect(addView(page)).toBeEnabled();

  const peer = await browser.newContext({ baseURL: page.url(), locale: "en-US" });
  try {
    expect((await peer.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
    const other = await peer.newPage();
    await other.goto(url);
    await addView(other).click();
    await expect(renameView(other)).toHaveValue("Table 2");
    expect((await data(peer.request, tableURL)).views.map((view: { name: string }) => view.name)).toEqual(["Table", "Table 2"]);
    await expect(page.getByRole("tab", { name: "Table 2", exact: true })).toHaveCount(0);

    const receipts: { name: string; receipt: { requestID: string; committed: boolean; error?: { code: string }; items: { viewID: string }[] } }[] = [];
    const postedView = (response: Response) => new URL(response.url()).pathname === `${tableURL}/views` && response.request().method() === "POST";
    page.on("response", async response => {
      if (postedView(response)) receipts.push({ name: response.request().postDataJSON().name, receipt: (await response.json()).data });
    });
    await addView(page).click();
    await expect.poll(async () => (await data(page.request, tableURL)).views.map((view: { name: string }) => view.name)).toEqual(["Table", "Table 2", "Table 3"]);
    await expect(renameView(page)).toHaveValue("Table 3");
    await expect(renameView(page)).toHaveAttribute("aria-selected", "true");
    await expect.poll(() => receipts.map(({ name, receipt }) => [name, receipt.committed, receipt.error?.code])).toEqual([["Table 2", false, "key_conflict"], ["Table 3", true, undefined]]);
    expect(receipts[0].receipt.requestID).not.toBe(receipts[1].receipt.requestID);
    const idFromReceipt = receipts[1].receipt.items[0].viewID;
    expect(new URL(page.url()).searchParams.get("view")).toBe(idFromReceipt);
    expect((await data(page.request, `${tableURL}/views/${idFromReceipt}`)).view).toMatchObject({ id: idFromReceipt, name: "Table 3" });
    await page.reload();
    const selected = page.getByRole("tab", { name: "Table 3", exact: true });
    await expect(selected).toHaveAttribute("aria-selected", "true");
    await selected.click();
    await page.getByRole("menuitem", { name: "Rename view", exact: true }).click();
    await renameView(page).fill("Table 2");
    await renameView(page).press("Enter");
    await expect(page.getByRole("alert").filter({ hasText: "View name is already in use" })).toBeVisible();
    await expect(selected).toHaveAttribute("aria-selected", "true");
    expect((await data(page.request, tableURL)).views.map((view: { name: string }) => view.name)).toEqual(["Table", "Table 2", "Table 3"]);
    expect(receipts).toHaveLength(2);
  } finally {
    await peer.close();
  }
});

for (const refusal of ["key_conflict", "validation_failed"] as const) {
  test(`automatic view creation surfaces ${refusal} when it cannot continue`, async ({ page }) => {
    const created = await data(page.request, tables, "POST", {
      requestID: requestID(), path: `/View refusal-${requestID()}.data`,
      fields: [{ name: "Name", kind: "text", primary: true }],
    });
    const id = created.items[0].nodeID;
    const tableURL = `${tables}/${id}`;
    const proposed: string[] = [];
    await page.route(`**${tableURL}/views`, async route => {
      const body = route.request().postDataJSON();
      proposed.push(body.name);
      if (refusal === "key_conflict" && proposed.length <= 3) {
        const peerReceipt = await data(page.request, `${tableURL}/views`, "POST", { requestID: requestID(), name: body.name });
        expect(peerReceipt.committed).toBe(true);
        await route.continue();
      } else {
        await route.fulfill({ json: { code: "ok", data: { requestID: body.requestID, status: "failed", committed: false, items: [], error: { code: "validation_failed", message: "Cannot create this view" } } } });
      }
    });
    await page.goto(`/workspace?nodeID=${id}`);
    await page.getByRole("button", { name: "New view", exact: true }).click();
    const alert = page.getByRole("alert").filter({ hasText: refusal });
    await expect(alert).toContainText(refusal === "key_conflict" ? "View name is already in use" : "Cannot create this view");
    expect(proposed).toEqual(refusal === "key_conflict" ? ["Table 2", "Table 3", "Table 4"] : ["Table 2"]);
    await expect(page.getByRole("tab", { name: "Table", exact: true })).toHaveAttribute("aria-selected", "true");
    expect((await data(page.request, tableURL)).views.map((view: { name: string }) => view.name)).toEqual(refusal === "key_conflict" ? ["Table", ...proposed] : ["Table"]);
  });
}

test("table menus, option chips and peek use the design text sizes", async ({ page }) => {
  await openTable(page);
  const grid = page.getByRole("grid");
  const industryChip = grid.getByRole("gridcell", { name: `Industry · ${fixture.rows[0]}` }).getByText("Technology", { exact: true });
  const tagsChip = grid.getByRole("gridcell", { name: `Tags · ${fixture.rows[0]}` }).getByText("Priority", { exact: true });
  await expect.soft(industryChip).toHaveCSS("font-size", "13px");
  await expect.soft(tagsChip).toHaveCSS("font-size", "13px");
  await page.getByRole("button", { name: /^Industry ·/ }).click();
  const property = page.getByRole("menu", { name: "Industry", exact: true });
  const propertyName = property.getByRole("textbox");
  await expect.soft(propertyName).toHaveCSS("font-size", "14px");
  await expect.soft(propertyName).toHaveCSS("line-height", "20.3px");
  await expect.soft.poll(async () => Math.abs((await propertyName.boundingBox())!.width - 216)).toBeLessThanOrEqual(2);
  await property.getByRole("menuitem", { name: /^Type/ }).press("ArrowRight");
  const types = page.getByRole("menu", { name: "Type", exact: true });
  await expect(types).toBeVisible();
  await expect.soft.poll(async () => Math.abs((await types.boundingBox())!.y - (await property.boundingBox())!.y - 67)).toBeLessThanOrEqual(2);
  await types.getByRole("menuitemradio", { name: "Number", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Change Industry to Number?" });
  const consequence = dialog.getByText(/can’t be undone/i);
  await expect.soft(consequence).toHaveCSS("font-size", "14px");
  await expect.soft(consequence).toHaveCSS("line-height", "20.3px");
  await expect.soft(consequence).toHaveCSS("width", "400px");
  await dialog.getByRole("button", { name: "Cancel" }).click();

  await page.getByRole("tab", { selected: true }).click();
  for (const name of ["Rename view", "Duplicate view", "Delete view…"]) {
    await expect.soft(page.getByRole("menuitem", { name, exact: true })).toHaveCSS("font-size", "14px");
  }
  await page.keyboard.press("Escape");
  await page.getByRole("treeitem", { name: /^Customers-/, selected: true }).click({ button: "right" });
  const libraryRename = page.getByRole("menuitem", { name: /^(Rename|重命名)$/ });
  await expect.soft(libraryRename).toHaveCSS("font-size", "14px");
  await expect.soft(libraryRename).toHaveCSS("line-height", "20.3px");
  await page.keyboard.press("Escape");

  const name = grid.getByRole("gridcell", { name: `Name · ${fixture.rows[0]}` });
  await name.click();
  await page.keyboard.press("Space");
  const peek = page.getByRole("region", { name: "Details" });
  await expect.soft(peek.getByText("Industry", { exact: true })).toHaveCSS("font-size", "14px");
  await expect.soft(peek.getByText("Technology", { exact: true })).toHaveCSS("font-size", "13px");
  await expect.soft(peek.getByText("Priority", { exact: true })).toHaveCSS("font-size", "13px");
  const title = peek.getByRole("button", { name: "Northwind Systems", exact: true });
  const titleTop = (await title.boundingBox())!.y;
  const propertyTop = (await peek.getByTitle("Industry", { exact: true }).boundingBox())!.y;
  expect.soft(Math.abs(propertyTop - titleTop - 55.5)).toBeLessThanOrEqual(2);
  await peek.getByRole("button", { name: "Close", exact: true }).click();

  await addFilter(page, "Industry", "is", "Technology");
  await page.getByRole("button", { name: "Industry: Technology", exact: true }).click();
  const search = page.getByRole("textbox", { name: "Search options", exact: true });
  await expect.soft(search).toHaveCSS("font-size", "14px");
  await expect.soft(search).toHaveCSS("line-height", "20.3px");
  await expect.soft.poll(async () => Math.abs((await search.boundingBox())!.width - 268)).toBeLessThanOrEqual(2);
  await expect.soft.poll(async () => Math.abs((await search.boundingBox())!.height - 30)).toBeLessThanOrEqual(2);
  const frame = (await search.locator("..").boundingBox())!;
  await search.evaluate(element => element.blur());
  await page.mouse.click(frame.x + 16, frame.y + 2);
  await expect.soft(search).toBeFocused();
  await page.keyboard.type("ret");
  await expect.soft(search).toHaveValue("ret");
  const options = page.getByRole("listbox", { name: "Industry", exact: true });
  await expect.soft(options.getByRole("option", { name: "Retail", exact: true })).toBeVisible();
  await expect.soft(options.getByRole("option", { name: "Technology", exact: true })).toHaveCount(0);
});

for (const theme of ["light", "dark"] as const) {
  test(`hovered frozen Name stays opaque after keyboard scrolling (${theme})`, async ({ page }) => {
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.addInitScript(value => localStorage.setItem("morning-theme", value), theme);
    await openTable(page);
    const grid = page.getByRole("grid");
    const name = grid.getByRole("gridcell", { name: `Name · ${fixture.rows[0]}` });
    const hoveredName = grid.getByRole("gridcell", { name: `Name · ${fixture.rows[1]}` });
    await name.click();
    for (let column = 0; column < 5; column++) await page.keyboard.press("ArrowRight");
    await expect.poll(() => grid.locator("..").evaluate(element => element.scrollLeft)).toBeGreaterThan(96);
    await hoveredName.hover({ position: { x: 10, y: 15 } });
    await expect(hoveredName.getByText("Northwind Research", { exact: true })).toBeVisible();
    const paint = await hoveredName.evaluate(element => {
      const style = getComputedStyle(element);
      const reference = document.createElement("div");
      reference.style.backgroundColor = "var(--background)";
      reference.style.backgroundImage = "linear-gradient(color-mix(in oklab, var(--hover) 60%, transparent), color-mix(in oklab, var(--hover) 60%, transparent))";
      element.append(reference);
      const expected = getComputedStyle(reference);
      const actual = { base: style.backgroundColor, tint: style.backgroundImage };
      const prototype = { base: expected.backgroundColor, tint: expected.backgroundImage };
      reference.remove();
      return { actual, prototype };
    });
    expect(paint.actual).toEqual(paint.prototype);
  });
}
