import { expect, test, type APIRequestContext, type Locator } from "@playwright/test";
import { workspaceEnglish as labels } from "../src/locales/workspace";
import { ADMIN_KEY } from "./env";

type Created = { items: { nodeID: string }[] };

async function workspace<Data>(request: APIRequestContext, path: string, data?: unknown) {
  const response = await request.fetch(`/api/v1/workspace${path}`, {
    method: data === undefined ? "GET" : "POST",
    headers: { Authorization: `Bearer ${ADMIN_KEY}` },
    data,
  });
  const result = await response.json();
  expect(response.ok(), JSON.stringify(result)).toBe(true);
  expect(result.code).toBe("ok");
  return result.data as Data;
}

async function location(locator: Locator) {
  const bounds = await locator.boundingBox();
  if (!bounds) throw new Error(`Missing bounds for ${locator}`);
  return bounds;
}

test.use({ locale: "en-US", colorScheme: "light", viewport: { width: 1024, height: 768 } });

const moreViews = new RegExp(`^${labels.MoreViews.replace("{n}", "\\d+")}$`);
const rowActions = new RegExp(`^${labels.RowMenu}`);
const changeNotesToNumber = labels.ChangeFieldType.replace("{name}", "Notes").replace("{type}", labels.number);
const typeText = new RegExp(`${labels.Type} .*${labels.text}`);
const emptyCount = labels.RecordCount.replace("{count}", "0");
const technologyActions = `${labels.OptionActions} Technology`;

for (const viewport of [{ width: 1440, height: 900 }, { width: 1024, height: 768 }]) {
  for (const colorScheme of ["light", "dark"] as const) {
    test.describe(`${viewport.width}×${viewport.height} ${colorScheme}`, () => {
      test.use({ viewport, colorScheme });

      test("selects full rows via gutter click and keeps row menu distinct from boolean checkboxes", async ({ page, request }) => {
        const name = `Checkbox review ${crypto.randomUUID().slice(0, 8)}`;
        const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
          { name: "Name", kind: "text", primary: true },
          { name: "Confirmed", kind: "checkbox" },
        ] });
        await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Quarterly review", Confirmed: true }] });
        await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
        await page.goto(`/workspace?nodeID=${nodeID}`);

        const row = page.getByRole("row").filter({ hasText: "Quarterly review" });
        const gutter = row.locator("[data-row-gutter]");
        await expect(gutter.getByRole("checkbox")).toHaveCount(0);
        await gutter.click({ position: { x: 10, y: 12 } });
        await expect(gutter).toHaveAttribute("data-row-selected", "true");
        await expect(row.locator(`[aria-description="${labels.RangeSelected}"]`)).toHaveCount(2);

        await row.hover({ position: { x: 30, y: 10 } });
        const boolean = row.getByRole("checkbox", { name: "Confirmed" });
        await expect(boolean).toBeChecked();
        const menu = row.getByRole("button", { name: rowActions });
        for (const [control, size, stroke] of [[boolean, "12px", "3px"], [menu, "14px", "2px"]] as const) {
          const icon = control.locator("svg");
          await expect(icon).toBeVisible();
          await expect.poll(() => icon.evaluate(element => {
            const { width, height, strokeWidth } = getComputedStyle(element);
            return { width, height, strokeWidth };
          })).toEqual({ width: size, height: size, strokeWidth: stroke });
        }
      });
    });
  }
}

test("fits table controls and limits hover actions to the hovered row", async ({ page, request }) => {
  const name = `Customer review ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}`, initialView: { name: "All customers" }, fields: [
    { name: "Name", kind: "text", primary: true },
    ...Array.from({ length: 6 }, (_, index) => ({ name: `Property ${index + 1}`, kind: "text" })),
  ] });
  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Quarterly review 季度回访" }, { Name: "Renewal 续约" }, { Name: "Exploration 探索" }] });
  for (const view of ["Customers who may renew", "Customers who need follow-up", "Recent customer changes", "Archived customers"]) await workspace(request, `/tables/${nodeID}/views`, { name: view });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  const title = page.getByRole("heading", { name });
  const primary = page.getByRole("columnheader", { name: /Name/ });
  const tab = page.getByRole("tab", { name: "All customers", selected: true });
  await expect(tab).toBeInViewport({ ratio: 1 });
  await expect(page.getByRole("button", { name: labels.NewView })).toBeInViewport({ ratio: 1 });
  const more = page.getByRole("button", { name: moreViews });
  await more.click();
  const lastOverflowedView = page.getByRole("menu").getByRole("menuitem").last();
  const overflowedName = (await lastOverflowedView.textContent())!.trim();
  await lastOverflowedView.click();
  await expect(page.getByRole("tab", { name: overflowedName, selected: true })).toBeInViewport({ ratio: 1 });
  await expect(page.getByRole("button", { name: labels.NewView })).toBeInViewport({ ratio: 1 });
  const table = page.getByRole("region", { name, exact: true });
  const tableBounds = await location(table);
  const primaryBounds = await location(primary);
  expect(Math.abs(primaryBounds.x - tableBounds.x - 40)).toBeLessThanOrEqual(2);
  await expect(table.locator("[data-view-tabs-bar]")).toBeVisible();
  await expect(table.locator("[data-view-toolbar]")).toBeVisible();
  await expect(table.locator("[data-stats-bar]")).toHaveCount(0);
  await expect(table.locator("[data-footer-summary]")).toHaveCount(0);
  await expect(table.getByRole("button", { name: labels.AddRecord })).toBeVisible();
  await expect(table.getByRole("button", { name: labels.FieldConfig })).toBeVisible();
  await expect(table.getByRole("button", { name: labels.TableSettings })).toHaveCount(1);
  await expect(page.getByRole("button", { name: labels.ShellPageActions, exact: true })).toHaveCount(1);
  await table.getByRole("button", { name: labels.FieldConfig }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");

  const selectedRow = page.getByRole("row").filter({ hasText: "Quarterly review 季度回访" });
  const hovered = page.getByRole("row").filter({ hasText: "Renewal 续约" });
  await selectedRow.locator("[data-row-gutter]").click({ position: { x: 10, y: 12 } });
  await expect(selectedRow.locator("[data-row-gutter]")).toHaveAttribute("data-row-selected", "true");
  await hovered.hover({ position: { x: 30, y: 10 } });
  await expect(hovered.getByRole("button", { name: labels.Open, exact: true })).toBeVisible();
  await expect(selectedRow.getByRole("button", { name: labels.Open, exact: true })).toBeHidden();
  const editedCell = hovered.getByRole("gridcell", { name: /^Name ·/ });
  await title.hover();
  const background = await editedCell.evaluate(element => getComputedStyle(element).backgroundColor);
  await editedCell.dblclick();
  await title.hover();
  await expect(hovered.getByRole("textbox", { name: "Name" })).toBeFocused();
  await expect(editedCell).toHaveCSS("background-color", background);
  await expect(editedCell).toHaveCSS("background-image", "none");
  expect(await hovered.getByRole("button", { name: rowActions }).evaluate(element => Number(getComputedStyle(element.parentElement!).opacity))).toBe(0);
  await page.keyboard.press("Escape");

  const center = hovered.getByRole("gridcell", { name: /^Property 1 ·/ });
  const line = await center.evaluate(element => getComputedStyle(element).borderRightColor);
  await selectedRow.getByRole("gridcell", { name: /^Name ·/ }).click();
  for (const key of ["Shift+ArrowDown", "Shift+ArrowDown", "Shift+ArrowRight", "Shift+ArrowRight"]) await page.keyboard.press(key);
  await expect(page.getByRole("grid").locator(`[aria-description="${labels.RangeSelected}"]`)).toHaveCount(9);
  await expect(center).not.toHaveCSS("border-right-color", line);
  await expect(center).toHaveCSS("border-right-width", "1px");
  await page.keyboard.press("Escape");
});

test("keeps the row actions hit-testable beside the pinned Name at both scroll positions", async ({ page, request }) => {
  const name = `Gutter review ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
    { name: "Name", kind: "text", primary: true },
    ...Array.from({ length: 10 }, (_, index) => ({ name: `Property ${index + 1}`, kind: "text" })),
  ] });
  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Quarterly review 季度回访" }] });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  const grid = page.getByRole("grid", { name });
  const scroller = grid.locator("..");
  const primary = grid.getByRole("columnheader", { name: /^Name/ });
  const cell = grid.getByRole("gridcell", { name: /^Name ·/ });
  const row = grid.getByRole("row").filter({ has: page.getByRole("gridcell", { name: /^Name ·/ }) });
  const controls = [row.getByRole("button", { name: rowActions })];
  await expect(controls[0]).toBeVisible();
  const start = await location(primary);
  expect(Math.abs(start.x - (await location(scroller)).x - 40)).toBeLessThanOrEqual(2);
  const left = (await location(scroller)).x;
  for (const scroll of [0, 60, 380, 600, 0]) {
    await scroller.evaluate((element, scrollLeft) => { element.scrollLeft = scrollLeft; }, scroll);
    await cell.hover({ position: { x: 24, y: 12 } });
    const pinned = await location(primary);
    expect(pinned.width).toBe(start.width);
    expect((await location(cell)).x).toBe(pinned.x);
    if (scroll >= 380) {
      expect(pinned.x - left).toBeLessThanOrEqual(40);
      expect((await location(controls[0])).x).toBeGreaterThanOrEqual(left);
    }
    if (!scroll) expect(pinned.x).toBe(start.x);
    for (const control of controls) {
      await expect.poll(() => control.evaluate(element => {
        const bounds = element.getBoundingClientRect();
        return element.contains(document.elementFromPoint(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2));
      }), { message: `${control} stays hit-testable after scrolling ${scroll}px` }).toBe(true);
      const bounds = await location(control);
      expect(bounds.x).toBeGreaterThanOrEqual(left);
      expect(bounds.x + bounds.width).toBeLessThanOrEqual(pinned.x);
    }
  }
});

test("shows the full names of overflowed views", async ({ page, request }) => {
  const name = `View review ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data` });
  const names = Array.from({ length: 6 }, (_, index) => `Long cohort view for families · 家庭回访 · ${index + 1}`);
  for (const view of names) await workspace(request, `/tables/${nodeID}/views`, { name: view });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  await page.getByRole("button", { name: moreViews }).click();
  const item = page.getByRole("menuitem", { name: names.at(-1), exact: true });
  await expect(item).toBeVisible();
  await expect.poll(() => item.evaluate(element => {
    const label = element.querySelector("span")!;
    return label.scrollWidth <= label.clientWidth;
  })).toBe(true);
  await item.click();
  await expect(page.getByRole("tab", { name: names.at(-1), exact: true, selected: true })).toBeVisible();
});

test("focuses only Cancel with the full-token outline in the lossy type confirmation", async ({ page, request }) => {
  const name = `Type review ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
    { name: "Name", kind: "text", primary: true }, { name: "Notes", kind: "text" },
  ] });
  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Quarterly review", Notes: "Keep this note" }] });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  await page.getByRole("button", { name: /^Notes ·/ }).click();
  await page.getByRole("menuitem", { name: typeText }).click();
  await page.getByRole("menuitemradio", { name: labels.number, exact: true }).click();
  const dialog = page.getByRole("dialog", { name: changeNotesToNumber, exact: true });
  const cancel = dialog.getByRole("button", { name: labels.Cancel, exact: true });
  const confirm = dialog.getByRole("button", { name: labels.ClearAndChange.replace("{n}", "1"), exact: true });
  await expect(cancel).toBeFocused();
  await expect(confirm).not.toBeFocused();
  await expect(cancel).toHaveCSS("outline-style", "solid");
  await expect(cancel).toHaveCSS("outline-width", "2px");
  await expect(cancel).toHaveCSS("outline-offset", "1px");
  await expect(cancel).toHaveCSS("outline-color", "rgb(112, 112, 121)");
  await expect.poll(async () => {
    const panel = await location(dialog);
    const action = await location(confirm);
    return Math.abs(panel.x + panel.width - action.x - action.width - 20);
  }).toBeLessThanOrEqual(2);
  await cancel.click();
  await expect(dialog).toBeHidden();
  await expect(page.getByRole("gridcell", { name: /^Notes ·/ })).toHaveText("Keep this note");
});

for (const [theme, shadow] of [
  ["light", "rgba(20, 22, 30, 0.1) 0px 0px 0px 0.5px, rgba(15, 15, 15, 0.28) 0px 24px 64px -12px"],
  ["dark", "rgba(255, 255, 255, 0.1) 0px 0px 0px 0.5px, rgba(0, 0, 0, 0.6) 0px 24px 64px -12px"],
] as const) {
  test(`uses the dialog shadow and sample spacing for a lossy change in ${theme} mode`, async ({ page, request }) => {
    await page.emulateMedia({ colorScheme: theme });
    const name = `Conversion review ${crypto.randomUUID().slice(0, 8)}`;
    const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
      { name: "Name", kind: "text", primary: true }, { name: "Notes", kind: "text" },
    ] });
    await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Quarterly review", Notes: "Keep this note" }] });
    await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
    await page.goto(`/workspace?nodeID=${nodeID}`);
    await page.getByRole("button", { name: /^Notes ·/ }).click();
    await page.getByRole("menuitem", { name: typeText }).click();
    await page.getByRole("menuitemradio", { name: labels.number, exact: true }).click();
    const dialog = page.getByRole("dialog", { name: changeNotesToNumber, exact: true });
    const warning = dialog.getByText(labels.TextToNumberLoss.replaceAll("{count}", "1").replace("{rows}", "1"), { exact: true });
    const sample = dialog.getByText("“Keep this note”").locator("../..");
    const button = dialog.getByRole("button", { name: labels.Cancel, exact: true });
    await expect.poll(() => dialog.evaluate(element => getComputedStyle(element).boxShadow)).toContain(shadow);
    await expect.poll(async () => {
      const [samples, description, cancel] = await Promise.all([location(sample), location(warning), location(button)]);
      return Math.max(Math.abs(samples.y - description.y - description.height - 12), Math.abs(cancel.y - samples.y - samples.height - 18));
    }).toBeLessThanOrEqual(2);
  });
}

for (const width of [1440, 1024]) for (const entry of ["pointer", "keyboard"] as const) {
  test(`lays out multi-line peek values opened by ${entry} at ${width}px`, async ({ page, request }) => {
    await page.setViewportSize({ width, height: 768 });
    const name = `Peek review ${crypto.randomUUID().slice(0, 8)}`;
    const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
      { name: "Name", kind: "text", primary: true }, { name: "Notes", kind: "text" }, { name: "Next contact", kind: "text" },
    ] });
    const notes = "Follow up 季度回访\n\nSend a summary.\nReview the schedule.";
    await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Quarterly review", Notes: notes, "Next contact": "Northwind Studio" }] });
    await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
    await page.goto(`/workspace?nodeID=${nodeID}`);
    const title = page.getByRole("gridcell", { name: /^Name ·/ });
    if (entry === "pointer") {
      await title.hover();
      await title.getByRole("button", { name: labels.Open, exact: true }).click();
    } else {
      await title.click({ position: { x: 24, y: 16 } });
      await page.keyboard.press("Space");
    }
    const peek = page.getByRole("region", { name: labels.Details, exact: true });
    await expect(peek.getByRole("button", { name: labels.CustomizeRecordPage })).toBeVisible();
    const propsSection = peek.locator('[data-record-section="properties"]');
    await expect(propsSection.getByText("Next contact", { exact: true })).toBeVisible();
    await expect(propsSection.getByRole("button", { name: "Northwind Studio" })).toBeVisible();

    const longSection = peek.locator('[data-record-section="long-text"]');
    await expect(longSection.getByText("Notes", { exact: true })).toBeVisible();
    const value = longSection.locator('[data-prose-markdown="true"]');
    await expect(value).toBeVisible();
    await expect(value).toContainText("Follow up 季度回访");
    await expect(value).toContainText("Send a summary.");
    await expect(value).toContainText("Review the schedule.");
    const propsBox = await location(propsSection);
    const longBox = await location(longSection);
    expect(longBox.y).toBeGreaterThanOrEqual(propsBox.y + propsBox.height - 2);
    await value.click();
    const proseEditor = longSection.locator('textarea[data-prose-editor="true"]');
    await expect(proseEditor).toBeVisible();
    await expect(proseEditor).toHaveValue(notes);
    await proseEditor.press("Escape");
    await expect(proseEditor).toHaveCount(0);
  });
}

test("keeps compact option labels readable and the empty count beside New row", async ({ page, request }) => {
  const name = `Property choices ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
    { name: "Name", kind: "text", primary: true },
    { name: "Industry", kind: "select", config: { options: [{ name: "Technology" }, { name: "Quarterly care 季度支持" }] } },
  ] });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  await expect(page.getByText(emptyCount, { exact: true })).toBeVisible();
  const newRow = await location(page.getByRole("button", { name: labels.NewRow }));
  const count = await location(page.getByText(emptyCount, { exact: true }));
  expect(count.y).toBeGreaterThanOrEqual(newRow.y + newRow.height - 2);

  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Northwind Studio 北风", Industry: "Quarterly care 季度支持" }] });
  await page.reload();
  const industry = page.getByRole("gridcell", { name: /^Industry ·/ });
  await industry.click();
  await page.keyboard.press("Enter");
  const picker = page.getByRole("dialog").filter({ has: page.getByRole("listbox", { name: "Industry" }) });
  await expect(picker.getByRole("textbox", { name: labels.SearchOrCreateOption })).not.toHaveAttribute("placeholder", /.+/);
  const label = picker.getByText("Technology", { exact: true });
  await label.hover();
  await picker.getByRole("button", { name: technologyActions }).click();
  const menu = page.getByRole("dialog", { name: technologyActions });
  await expect(menu).toBeInViewport({ ratio: 1 });
  await expect.poll(async () => {
    const bounds = await location(menu);
    const option = await location(label);
    return bounds.x >= option.x + option.width || bounds.x + bounds.width <= option.x;
  }).toBe(true);
  const prototypeOptionEditorHeight = 420.4;
  await expect.poll(async () => Math.abs((await location(menu)).height - prototypeOptionEditorHeight)).toBeLessThanOrEqual(2);
});

test("option editor fits short content without leaving a blank area", async ({ page, request }) => {
  const name = `Option editor ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
    { name: "Name", kind: "text", primary: true },
    { name: "Industry", kind: "select", config: { options: [{ name: "Technology" }, { name: "Retail" }] } },
  ] });
  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Northwind Studio", Industry: "Retail" }] });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);

  for (const viewport of [{ width: 1440, height: 900 }, { width: 1024, height: 768 }]) await test.step(`${viewport.width}×${viewport.height}`, async () => {
    await page.setViewportSize(viewport);
    await page.goto(`/workspace?nodeID=${nodeID}`);
    await page.getByRole("gridcell", { name: /^Industry ·/ }).click();
    await page.keyboard.press("Enter");
    const picker = page.getByRole("dialog").filter({ has: page.getByRole("listbox", { name: "Industry" }) });
    await picker.getByText("Technology", { exact: true }).hover();
    await picker.getByRole("button", { name: technologyActions }).click();
    const menu = page.getByRole("dialog", { name: technologyActions });
    await expect(menu.getByRole("button", { name: labels.red, exact: true })).toBeInViewport({ ratio: 1 });
    await menu.locator('button[aria-pressed]').evaluateAll(buttons => {
      for (const button of buttons.slice(1)) (button as HTMLElement).style.display = "none";
    });
    const remainingColor = menu.getByRole("button", { name: labels.default, exact: true });
    await expect(menu).toBeInViewport({ ratio: 1 });
    await expect(remainingColor).toBeInViewport({ ratio: 1 });
    const prototypeShortHeight = 150.4;
    await expect.poll(async () => Math.abs((await location(menu)).height - prototypeShortHeight), { message: "editor fits one remaining color row" }).toBeLessThanOrEqual(2);
  });
});

test("option editor separator uses the border color edge to edge", async ({ page, request }) => {
  const name = `Separator review ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
    { name: "Name", kind: "text", primary: true },
    { name: "Industry", kind: "select", config: { options: [{ name: "Technology" }, { name: "Retail" }] } },
  ] });
  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Northwind Studio", Industry: "Retail" }] });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  await page.getByRole("gridcell", { name: /^Industry ·/ }).click();
  await page.keyboard.press("Enter");
  const picker = page.getByRole("dialog").filter({ has: page.getByRole("listbox", { name: "Industry" }) });
  await picker.getByText("Technology", { exact: true }).hover();
  await picker.getByRole("button", { name: technologyActions }).click();
  const menu = page.getByRole("dialog", { name: technologyActions });
  const line = menu.locator("div[class~='my-1.5']");
  await expect(line).toBeVisible();
  const { menuBounds, lineBounds } = await menu.evaluate(async element => {
    await Promise.all(element.getAnimations({ subtree: true }).map(animation => animation.finished.catch(() => {})));
    const separator = element.querySelector("div[class~='my-1.5']");
    if (!separator) throw new Error("Missing separator");
    const box = (node: Element) => { const rect = node.getBoundingClientRect(); return { x: rect.x, width: rect.width }; };
    return { menuBounds: box(element), lineBounds: box(separator) };
  });
  const color = await line.evaluate(element => getComputedStyle(element).backgroundColor);
  const expectedColor = await page.locator("body").evaluate(element => {
    const probe = document.createElement("div");
    probe.style.backgroundColor = "var(--border)";
    element.append(probe);
    const color = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return color;
  });
  expect(color).not.toBe("rgba(0, 0, 0, 0)");
  expect(color).toBe(expectedColor);
  expect(Math.abs(lineBounds.width - menuBounds.width)).toBeLessThanOrEqual(2);
  expect(Math.abs(lineBounds.x - menuBounds.x)).toBeLessThanOrEqual(2);
});

test("text-like editing cells show the inset primary frame on double-click and Enter", async ({ page, request }) => {
  const name = `Editing frame ${crypto.randomUUID().slice(0, 8)}`;
  const { items: [{ nodeID }] } = await workspace<Created>(request, "/tables", { path: `/${name}.data`, fields: [
    { name: "Name", kind: "text", primary: true },
    { name: "Notes", kind: "text" },
    { name: "Revenue", kind: "number" },
    { name: "Website", kind: "url" },
  ] });
  await workspace(request, `/tables/${nodeID}/rows`, { rows: [{ Name: "Northwind Studio", Notes: "Follow up", Revenue: 42, Website: "https://example.test" }] });
  await page.goto(`/workspace?k=${encodeURIComponent(ADMIN_KEY)}`);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  const cells = page.getByRole("gridcell");
  for (const [index, action] of [[0, "dblclick"], [1, "enter"], [2, "enter"], [3, "enter"]] as const) {
    const cell = cells.nth(index);
    if (action === "dblclick") await cell.dblclick();
    else {
      await cell.click();
      await page.keyboard.press("Enter");
    }
    await expect(cell.locator("input, textarea").first()).toBeVisible();
    await expect.poll(() => cell.evaluate(element => getComputedStyle(element).boxShadow)).toContain("rgb(28, 28, 33) 0px 0px 0px 2px inset");
    await page.keyboard.press("Escape");
  }
});
