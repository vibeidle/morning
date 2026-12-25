import { expect, test, type Locator, type Page } from "@playwright/test";
import { customerNotes, serveCustomers } from "./customers";
import { paintedText } from "./painted-text";

test.use({ reducedMotion: "reduce" });

const route = "/workspace?nodeID=customers";
const grid = (page: Page) => page.getByRole("grid");
const detail = (page: Page) => page.getByRole("region", { name: "行详情" });
const trigger = (page: Page, id: string) => page.getByRole("button", { name: `行操作 ${id}`, exact: true });
const cell = (page: Page, field: string, id: string) => grid(page).getByRole("gridcell", { name: `${field} · ${id}`, exact: true });
const cellValue = (page: Page, field: string, id: string) => cell(page, field, id).locator("[data-cell-value]");
const box = async (locator: Locator) => {
  const rect = await locator.boundingBox();
  expect(rect).not.toBeNull();
  return rect!;
};
const library = (page: Page) => page.getByRole("complementary", { name: "资料库", exact: true });
const selection = (page: Page) => page.getByRole("textbox", { name: /^(Table selection|表格选择)$/ });

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await serveCustomers(page);
  await page.goto(route);
  await expect(cellValue(page, "Name", "customer-001")).toHaveText("Customer 001");
});

test("Customers header identifies its parent, current view and New row action", async ({ page }) => {
  const heading = page.getByRole("heading", { level: 1 });
  await page.getByRole("tab", { name: "Revenue ↓" }).click();
  await expect(page.getByRole("tab", { selected: true })).toHaveText("Revenue ↓");
  expect(await heading.allTextContents()).toEqual(["Customers"]);
  const title = await box(heading), tab = await box(page.getByRole("tab", { selected: true })), toolbar = await box(page.getByRole("tablist"));
  expect(tab.y).toBeGreaterThan(title.y);
  const add = page.getByRole("button", { name: /新建行/ });
  expect(await add.count()).toBe(1);
  expect(await add.isVisible()).toBe(true);
  const summary = page.getByRole("img", { name: "Annual revenue · 降序", exact: true });
  await expect(summary).toBeVisible();
  const summaryBox = await box(summary);
  expect(summaryBox.y).toBeGreaterThanOrEqual(toolbar.y + toolbar.height);
  expect(summaryBox.y - toolbar.height - toolbar.y).toBeLessThan(32);
  await page.getByRole("tab", { name: "Technology" }).click();
  await expect(page.getByText("Industry: Technology", { exact: true })).toBeVisible();
  await expect(summary).toHaveCount(0);
  expect(await page.locator("main").innerText()).not.toMatch(/opt_tech|"op"\s*:/);
  await page.keyboard.press("ControlOrMeta+Shift+Backslash");
  await expect(library(page)).toBeHidden();
  await page.keyboard.press("ControlOrMeta+Shift+Backslash");
  await expect(library(page)).toBeVisible();
  await expect(page.getByRole("tab", { selected: true })).toHaveText("Technology");
});

test.describe(() => {
  test.use({ viewport: { width: 1024, height: 768 } });

  test("Customers opens with eight complete readable rows including the long note", async ({ page }) => {
    const table = grid(page);
    const sizes = await table.evaluate(element => {
      const viewport = element.parentElement!, head = element.querySelector("thead")!.getBoundingClientRect();
      const bottom = Math.min(innerHeight, viewport.getBoundingClientRect().bottom);
      const rows = Array.from(element.querySelectorAll("tbody tr"), row => row.getBoundingClientRect());
      return { top: viewport.scrollTop, left: viewport.scrollLeft, count: rows.filter(row => row.top >= Math.max(0, head.bottom) && row.bottom <= bottom).length,
        first: rows[0].height, ordinary: rows[1].height };
    });
    expect(sizes.count, JSON.stringify(sizes)).toBeGreaterThanOrEqual(8);
    expect([sizes.top, sizes.left]).toEqual([0, 0]);
    expect(sizes.ordinary).toBe(34);
    expect(sizes.first).toBeLessThanOrEqual(2 * sizes.ordinary);
    const name = await paintedText(cellValue(page, "Name", "customer-001"), "Customer 001");
    expect(name.visible).toBe(true);
    expect(name.fontSize).toBeGreaterThanOrEqual(14);
    await expect(page.getByRole("tab", { selected: true })).toHaveText("All customers");
    await expect(table.getByRole("columnheader", { name: /^Notes/ })).toHaveCount(1);
    const notes = cellValue(page, "Notes", "customer-001");
    await notes.evaluate(element => {
      const grid = element.closest("table")!;
      const viewport = grid.parentElement!;
      const title = grid.querySelector("thead th[data-field='name']")!;
      viewport.scrollLeft += element.getBoundingClientRect().left - title.getBoundingClientRect().right - 8;
    });
    await expect(notes).toBeInViewport({ ratio: 1 });
    expect(customerNotes.length).toBe(2800);
    await expect(notes).toHaveCSS("text-overflow", "ellipsis");
    expect(await notes.evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true);
    expect((await paintedText(notes, "季度客户回访记录")).visible).toBe(true);
    const compactTab = page.getByRole("tab", { name: "Compact", exact: true });
    if (await compactTab.isVisible()) await compactTab.click();
    else {
      await page.getByRole("button", { name: /另有 \d+ 个视图/ }).click();
      await page.getByRole("menuitem", { name: "Compact", exact: true }).click();
    }
    const last = cell(page, "Active", "customer-001");
    await table.locator("..").evaluate(element => {element.scrollLeft = 0;});
    await expect(last).toBeInViewport({ratio:1});
    expect((await box(last)).x + (await box(last)).width).toBeLessThanOrEqual((await box(table.locator(".."))).x + (await box(table.locator(".."))).width + 1);
  });
});

test("Customers reopens the saved width and keeps the primary cell visible", async ({ page }) => {
  const table = grid(page);
  await page.getByRole("tab", { name: "Revenue ↓" }).click();
  await expect(cell(page, "Industry", "customer-300")).toHaveText("Manufacturing");
  await page.reload();
  await expect(page.getByRole("tab", { selected: true })).toHaveText("Revenue ↓");
  const industry = cell(page, "Industry", "customer-300");
  await expect(industry).toHaveText("Manufacturing");
  for (const target of [table.getByRole("columnheader", { name: /^Industry/ }), industry, cell(page, "Industry", "customer-299")])
    expect(Math.abs((await box(target)).width - 48)).toBeLessThanOrEqual(2);
  const name = cell(page, "Name", "customer-300"), notes = cell(page, "Notes", "customer-300");
  const viewport = table.locator(".."), left = (await box(viewport)).x;
  await viewport.evaluate(el => { el.scrollLeft += el.querySelector('[data-field="notes"]')!.getBoundingClientRect().left - el.getBoundingClientRect().left - 240; });
  await expect(notes).toBeInViewport({ ratio: 1 });
  await expect(name).toBeInViewport({ ratio: 1 });
  expect((await box(industry)).x + (await box(industry)).width).toBeLessThan(left);
  expect((await box(name)).x).toBeGreaterThanOrEqual(left);
  expect(await name.evaluate(el => { const rect = el.getBoundingClientRect(); return el.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2)); })).toBe(true);
});

test("Customers detail copies the full note, docks by available space and returns focus", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const panel = detail(page), viewport = grid(page).locator(".."), source = trigger(page, "customer-001");
  const open = async () => {
    await source.click();
    await page.getByRole("menuitem", { name: "行详情", exact: true }).click();
    await expect(panel.getByText("Customer 001", { exact: true })).toBeVisible();
  };
  const close = async () => {
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
    const proxy = selection(page);
    await expect(proxy).toBeFocused();
    await expect(proxy).toHaveAttribute("aria-activedescendant", "table-cell-customer-001-name");
  };
  const initialViewportWidth = (await box(viewport)).width;
  await open();
  await panel.locator('[data-peek-value="notes"]').click();
  const notes = panel.getByRole("textbox", { name: "Notes", exact: true });
  await expect(notes).toHaveValue(customerNotes);
  await notes.focus();
  await notes.press("ControlOrMeta+a");
  await notes.press("ArrowRight");
  expect(await notes.evaluate(el => (el as HTMLTextAreaElement).selectionEnd)).toBe(2800);
  await notes.press("ControlOrMeta+a");
  await notes.press("ControlOrMeta+c");
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(customerNotes);
  expect((await box(panel)).width).toBe(600);
  await notes.press("Escape");
  await expect(notes).toHaveCount(0);
  await close();
  await expect.poll(async () => (await box(viewport)).width).toBe(initialViewportWidth);

  const extra = 1440 - initialViewportWidth;
  const peekHost = page.locator('section[aria-label="Customers"]');
  for (const width of [extra + 1000, extra + 999, 1200]) {
    await page.setViewportSize({ width, height: 768 });
    const expectedWidth = width >= 1240 ? width - extra : width - (extra - 20);
    await expect.poll(async () => (await box(viewport)).width).toBe(expectedWidth);
    const before = await box(viewport), remaining = before.width - 600;
    if (width === 1200) expect(remaining).toBeLessThan(400);
    else expect(remaining).toBe(width === extra + 1000 ? 400 : 399);
    await open();
    await expect(library(page)).toBeVisible();
    const container = await box(peekHost), pane = await box(panel), after = await box(viewport);
    expect(pane).toEqual({ x: width - 600, y: container.y, width: 600, height: 768 - container.y });
    expect(after.width).toBe(remaining >= 400 ? remaining : before.width);
    if (remaining >= 400) expect(pane.x - (after.x + after.width)).toBe(width - (before.x + before.width));
    else expect(pane.x).toBeLessThan(after.x + after.width);
    await close();
    await expect.poll(async () => (await box(viewport)).width).toBe(before.width);
  }
  await page.keyboard.press("ControlOrMeta+Backslash");
  await page.keyboard.press("ControlOrMeta+Shift+Backslash");
  await expect(library(page)).toBeHidden();
  const expanded = await box(viewport);
  expect(expanded.width - 600).toBeGreaterThanOrEqual(400);
  await open();
  expect((await box(viewport)).width).toBe(expanded.width - 600);
  await close();
  for (const width of [899, 640, 639]) {
    await page.setViewportSize({ width, height: 480 });
    const before = await box(viewport);
    if (width === 899) expect(before.width - 600).toBeLessThan(400);
    expect((await box(grid(page).locator("[data-row-gutter]").first())).x).toBeGreaterThanOrEqual(0);
    await open();
    const container = await box(peekHost), pane = await box(panel);
    expect((await box(viewport)).width).toBe(before.width);
    expect(pane).toEqual(width >= 640 ? { x: width - 600, y: container.y, width: 600, height: 480 - container.y } : { x: 0, y: 0, width, height: 480 });
    await close();
  }
});

test("Customers discards an unsent peek edit and restores its source cell", async ({ page }) => {
  const first = trigger(page, "customer-001"), writes: string[] = [];
  page.on("request", request => { if (request.url().includes("/workspace/") && request.method() !== "GET" && !request.url().endsWith("/rows/query")) writes.push(request.url()); });
  const command = page.getByRole("menuitem", { name: "行详情", exact: true });
  await first.click();
  await command.click();
  await detail(page).locator('[data-peek-value="name"]').click();
  const name = detail(page).getByRole("textbox", { name: "Name", exact: true });
  await expect(name).toHaveValue("Customer 001");
  await name.fill("Edited customer");
  await name.press("Escape");
  await expect(name).toHaveCount(0);
  await expect(detail(page)).toBeVisible();
  await expect(cellValue(page, "Name", "customer-001")).toHaveText("Customer 001");
  await page.keyboard.press("Escape");
  await expect(detail(page)).toHaveCount(0);
  const proxy = selection(page);
  await expect(proxy).toBeFocused();
  await expect(proxy).toHaveAttribute("aria-activedescendant", "table-cell-customer-001-name");
  expect(writes).toEqual([]);
});

test("Customers returns focus to the source cell after a right-click on its row", async ({ page }) => {
  const source = cell(page, "Name", "customer-001");
  expect(await source.evaluate(el => {
    const { x, y } = el.getBoundingClientRect();
    return document.elementFromPoint(x + 2, y + 2) === el;
  })).toBe(true);
  await source.click({ button: "right", position: { x: 2, y: 2 } });
  await page.getByRole("menuitem", { name: "行详情", exact: true }).click();
  await expect(detail(page).getByText("Customer 001", { exact: true })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(detail(page)).toHaveCount(0);
  const proxy = selection(page);
  await expect(proxy).toBeFocused();
  await expect(proxy).toHaveAttribute("aria-activedescendant", "table-cell-customer-001-name");
});

test("Customers opens the keyboard row menu for all 300 rows with the range end offscreen", async ({ page }) => {
  const proxy = selection(page);
  for (let step = 0; step < 60 && !await proxy.evaluate(element => element === document.activeElement); step++) await page.keyboard.press("Tab");
  await expect(proxy).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(proxy).toHaveAttribute("aria-activedescendant", /^table-cell-customer-00[1-9]-/);
  await page.keyboard.press("ControlOrMeta+a");
  await expect(page.getByRole("button", { name: /^删除.*…$/ })).toHaveCount(0);
  await expect(cell(page, "Name", "customer-300")).toHaveCount(0);
  await page.keyboard.press("Shift+F10");
  const menu = page.getByRole("menu", { name: "行操作" });
  await expect(menu).toBeInViewport({ ratio: 1 });
  await expect(menu.getByText("300 行已选择；上限 100")).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "删除 300 行…" })).toBeDisabled();
  await page.keyboard.press("Escape");
  await expect(proxy).toBeFocused();
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("Customers commands follow each row or column that opened them", async ({ page }) => {
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  const menu = page.getByRole("menu"), commands = ["行详情", "复制行内容", "在上方插入", "在下方插入", "复制行", "删除行…", "清除"];
  for (const id of ["customer-001", "customer-008"]) {
    const handle = trigger(page, id), row = page.locator("tr").filter({ has: page.locator(`[data-row="${id}"]`) });
    for (const gesture of ["button", "right click", "keyboard"]) {
      const source = gesture === "button" ? handle : cell(page, "Industry", id);
      if (gesture === "button") await handle.hover();
      const before = await box(row), anchor = await box(source);
      if (gesture === "keyboard") {
        await source.click();
        await page.keyboard.press("Shift+F10");
      } else await source.click({ button: gesture === "button" ? "left" : "right" });
      expect(await menu.count(), `${gesture} on ${id}`).toBe(1);
      await expect(menu.getByRole("menuitem")).toHaveText(commands);
      await expect(menu).toBeInViewport({ ratio: 1 });
      const popup = await box(menu);
      const anchorX = gesture === "keyboard" ? anchor.x : anchor.x + anchor.width / 2;
      const anchorY = gesture === "keyboard" ? anchor.y + anchor.height : anchor.y + anchor.height / 2;
      expect(Math.abs(popup.y - anchorY)).toBeLessThanOrEqual(8);
      expect(Math.abs(popup.x + popup.width / 2 - anchorX)).toBeLessThanOrEqual(8);
      expect((await box(row)).height).toBe(before.height);
      if (id === "customer-008" && gesture === "keyboard") {
        await menu.getByRole("menuitem", { name: "行详情" }).click();
        await expect(detail(page).getByText("Customer 008", { exact: true })).toBeVisible();
        const rowActions = detail(page).getByRole("button", { name: "行操作", exact: true });
        await rowActions.click();
        await page.getByRole("menuitem", { name: "复制链接", exact: true }).click();
        await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toContain("row=customer-008");
        await expect(rowActions).toBeFocused();
        await page.keyboard.press("Escape");
        const proxy = selection(page);
        await expect(proxy).toBeFocused();
        await expect(proxy).toHaveAttribute("aria-activedescendant", `table-cell-${id}-industry`);
      } else { await page.keyboard.press("Escape"); await expect(menu).toHaveCount(0); }
    }
  }
  for (const field of ["Industry", "Annual revenue"]) {
    const head = grid(page).getByRole("columnheader", { name: new RegExp(`^${field}`) });
    const anchor = await box(head);
    await head.getByRole("button", { name: new RegExp(field) }).click();
    await expect(menu.getByRole("menuitem", { name: "筛选", exact: true })).toBeVisible();
    await expect(menu).toBeInViewport({ ratio: 1 });
    const popup = await box(menu);
    expect(Math.abs(popup.x - anchor.x)).toBeLessThanOrEqual(10);
    expect(Math.abs(popup.y - anchor.y - anchor.height)).toBeLessThanOrEqual(8);
    await page.keyboard.press("Escape");
  }
});

test("Customers offers reversible contiguous row selection and confirms an irreversible bulk delete", async ({ page }) => {
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  const writes: string[] = [];
  page.on("request", request => { if (request.url().includes("/workspace/") && request.method() !== "GET" && !request.url().endsWith("/rows/query")) writes.push(request.url()); });
  const bulk = page.getByRole("button", { name: /^删除.*…$/ });
  expect(await bulk.count()).toBe(0);
  await cell(page, "Name", "customer-002").click();
  await page.keyboard.press("Shift+ArrowDown");
  await expect(bulk).toHaveCount(0);
  await page.keyboard.press("Shift+F10");
  const rangeDelete = page.getByRole("menuitem", { name: "删除 2 行…", exact: true });
  await expect(rangeDelete).toBeEnabled();
  await rangeDelete.click();
  const confirmation = page.getByRole("dialog", { name: "删除 2 行？" });
  await expect(confirmation.getByRole("listitem")).toHaveText(["Customer 002 · customer-002", "Customer 003 · customer-003"]);
  await expect(confirmation).toContainText("此操作无法撤销。");
  await confirmation.getByRole("button", { name: "取消" }).click();
  await expect(confirmation).toHaveCount(0);
  for (const index of [2, 3]) await expect(cellValue(page, "Name", `customer-00${index}`)).toHaveText(`Customer 00${index}`);
  await cell(page, "Name", "customer-002").click();
  await expect(bulk).toHaveCount(0);

  for (const index of [2, 4]) {
    await cell(page, "Name", `customer-00${index}`).hover();
    await page.getByRole("checkbox", { name: `选择行 Customer 00${index}` }).click();
  }
  await expect(page.getByText("已选 2 行", { exact: true })).toBeVisible();
  await expect(bulk).toHaveText("删除…");
  expect(await bulk.evaluate(button => {
    const sample = document.createElement("span"); sample.style.color = "var(--destructive)"; button.append(sample);
    const danger = getComputedStyle(sample).color; sample.remove();
    return getComputedStyle(button).color === danger && getComputedStyle(button).backgroundColor !== danger;
  })).toBe(true);
  await bulk.click();
  await expect(confirmation.getByRole("listitem")).toHaveText(["Customer 002 · customer-002", "Customer 004 · customer-004"]);
  await expect(confirmation).toContainText("此操作无法撤销。");
  await confirmation.getByRole("button", { name: "取消" }).click();
  await expect(confirmation).toHaveCount(0);
  for (const index of [2, 4]) await expect(cellValue(page, "Name", `customer-00${index}`)).toHaveText(`Customer 00${index}`);
  await page.getByRole("button", { name: "取消选择", exact: true }).click();
  await expect(bulk).toHaveCount(0);
  expect(writes).toEqual([]);
});
