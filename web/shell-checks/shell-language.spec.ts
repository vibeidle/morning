import { expect, test } from "@playwright/test";
import { adminSystemChinese, adminSystemEnglish } from "../src/locales/admin-system";
import { pluginsChinese, pluginsEnglish } from "../src/locales/plugins";
import { workspaceChinese, workspaceEnglish } from "../src/locales/workspace";
import { requestID } from "./request-id";

const adminKey = process.env.E2E_ADMIN_KEY!;
const label = (locale: "en" | "zh-Hans", key: keyof typeof workspaceEnglish) => (locale === "en" ? workspaceEnglish : workspaceChinese)[key];

async function seedWorkspace(request: import("@playwright/test").APIRequestContext) {
  const headers = { Authorization: `Bearer ${adminKey}` };
  const targetResponse = await request.post("/api/v1/workspace/tables", { headers, data: {
    requestID: requestID(), path: `/language-target-${requestID()}.data`, name: "Language target",
    fields: [{ name: "Name", kind: "text", primary: true }],
  } });
  expect(targetResponse.ok(), await targetResponse.text()).toBe(true);
  const targetID = (await targetResponse.json()).data.items[0].nodeID as string;
  const targetDefinition = await request.get(`/api/v1/workspace/tables/${targetID}`, { headers });
  const target = (await targetDefinition.json()).data;
  const targetRows = await request.post(`/api/v1/workspace/tables/${targetID}/rows`, { headers, data: {
    requestID: requestID(), rows: [{ [target.fields.find((field: { name: string }) => field.name === "Name").id]: "Reference target" }],
  } });
  expect(targetRows.ok(), await targetRows.text()).toBe(true);
  const targetRowID = (await targetRows.json()).data.items[0].rowID as string;
  const document = await request.put("/api/v1/workspace/files", { headers, data: {
    requestID: requestID(), path: `/language-${requestID()}.md`, content: "Synthetic document body", ifNoneMatch: "*",
  } });
  expect(document.ok(), await document.text()).toBe(true);
  const documentID = (await document.json()).data.items[0].nodeID as string;
  const created = await request.post("/api/v1/workspace/tables", { headers, data: {
    requestID: requestID(), path: `/Language fixture ${requestID()}.data`, name: "Language fixture",
    fields: [
      { name: "Name", kind: "text", primary: true }, { name: "Amount", kind: "number" },
      { name: "Date", kind: "date" }, { name: "Status", kind: "select", config: { options: [{ name: "Open" }, { name: "Closed" }] } },
      { name: "Tags", kind: "multiSelect", config: { options: [{ name: "Alpha" }, { name: "Beta" }] } },
      { name: "Related", kind: "relation", config: { table: targetID } }, { name: "Page", kind: "file" },
    ],
  } });
  expect(created.ok(), await created.text()).toBe(true);
  const tableID = (await created.json()).data.items[0].nodeID as string;
  const tableResponse = await request.get(`/api/v1/workspace/tables/${tableID}`, { headers });
  const table = (await tableResponse.json()).data;
  const fields = Object.fromEntries(table.fields.map((field: { id: string; name: string }) => [field.name, field.id]));
  const rows = await request.post(`/api/v1/workspace/tables/${tableID}/rows`, { headers, data: {
    requestID: requestID(), rows: ["North", "West", "South"].map((name, index) => ({
      [fields.Name]: name, [fields.Amount]: index + 1, [fields.Date]: "2026-11-28",
      [fields.Status]: table.fields.find((field: { name: string }) => field.name === "Status").config.options[0].id,
      [fields.Tags]: [table.fields.find((field: { name: string }) => field.name === "Tags").config.options[0].id],
      [fields.Related]: targetRowID, [fields.Page]: documentID,
    })),
  } });
  expect(rows.ok(), await rows.text()).toBe(true);
  const viewResponse = await request.post(`/api/v1/workspace/tables/${tableID}/views`, { headers, data: { requestID: requestID(), name: "Secondary view" } });
  expect(viewResponse.ok(), await viewResponse.text()).toBe(true);
  const viewID = (await viewResponse.json()).data.items[0].viewID as string;
  return { documentID, tableID, viewID, targetID, targetRowID, fields };
}

async function openConsole(page: import("@playwright/test").Page, locale: "en" | "zh-Hans", path: string) {
  await page.addInitScript(value => localStorage.setItem("morning-locale", value), locale);
  await page.goto(`/?k=${encodeURIComponent(adminKey)}`);
  await expect(page.getByRole("navigation", { name: label(locale, "ShellMainNavigation"), exact: true })).toBeVisible();
  await page.goto(path);
}

test("shell and Library use one language across routes", async ({ page }) => {
  const main = page.getByRole("main");
  for (const locale of ["en", "zh-Hans"] as const) {
    for (const path of ["/workspace", "/workspace?search=morningunmatchedlanguagecheckfixture", "/missing-language-check"]) {
      await openConsole(page, locale, path);
      const sidebar = page.getByRole("navigation", { name: label(locale, "ShellMainNavigation"), exact: true });
      await expect(sidebar.getByRole("link")).toHaveText([
        label(locale, "ShellChat"), label(locale, "ShellAutomations"), label(locale, "ShellLibrary"), label(locale, "ShellPeople"),
      ]);
      await expect(page.getByRole("button", { name: label(locale, "ShellSettings"), exact: true })).toBeVisible();
      await expect(page.getByRole("region", { name: label(locale, "ShellPageHeader") })).toBeVisible();
      if (path.startsWith("/workspace")) {
        await expect(page.getByRole("complementary", { name: label(locale, "ShellLibrary") })).toBeVisible();
      }
      if (path === "/workspace") {
        await expect(main.getByRole("heading", { name: label(locale, "LibraryEmpty"), exact: true })).toBeVisible();
        await expect(main.getByText(label(locale, "LibraryEmptyDescription"), { exact: true })).toBeVisible();
        for (const action of ["NewDocument", "NewTable", "NewFolder"] as const) {
          await expect(main.getByRole("button", { name: label(locale, action), exact: true })).toBeVisible();
        }
      } else if (path.startsWith("/workspace?")) {
        await expect(main.getByRole("heading", { name: label(locale, "QuickOpenFullText"), exact: true })).toBeVisible();
        await expect(main.getByText(label(locale, "SearchHint"), { exact: true })).toBeVisible();
        await expect(main.getByRole("textbox", { name: label(locale, "SearchText"), exact: true })).toBeVisible();
        await expect(main.getByRole("textbox", { name: label(locale, "SearchPath"), exact: true })).toBeVisible();
        await expect(main.getByRole("button", { name: label(locale, "Search"), exact: true })).toBeVisible();
        await expect(main.getByText(label(locale, "NoMatches"), { exact: true })).toBeVisible();
      } else {
        await expect(main.getByRole("heading", { name: label(locale, "NotFoundTitle"), exact: true })).toBeVisible();
      }
    }
  }
});

test.describe("live shell language", () => {
  test.use({ locale: "en-US" });

  test("sidebar and Settings workspace follow language changes without reloading", async ({ page }) => {
    const login = await page.request.post("/api/v1/login", { data: { key: adminKey } });
    expect(login.ok()).toBe(true);
    await page.goto("/admin/system");
    const documentStart = await page.evaluate(() => performance.timeOrigin);

    for (const [locale, next] of [["en", "zh-Hans"], ["zh-Hans", "en"], ["en", null]] as const) {
      const settingsNav = page.getByRole("navigation", { name: label(locale, "ShellSettings"), exact: true });
      await expect(settingsNav.getByRole("link")).toHaveText([
        label(locale, "ShellGeneral"), label(locale, "ShellStorage"), label(locale, "ShellChannels"), label(locale, "ShellModels"), (locale === "en" ? pluginsEnglish : pluginsChinese).Title, label(locale, "ShellAbout"),
      ]);
      await expect(settingsNav.getByRole("button")).toHaveText([label(locale, "ShellNetwork"), label(locale, "ShellToolsSkills")]);
      const toastRegion = page.locator("section[aria-label][aria-live='polite']");
      await expect(toastRegion).toHaveAttribute("aria-label", new RegExp(`^${label(locale, "ShellNotifications")}\\s`));
      if (locale === "zh-Hans") await expect(toastRegion).not.toHaveAttribute("aria-label", /Notifications/);
      await expect(page.locator("html")).toHaveAttribute("lang", locale === "en" ? "en" : "zh-CN");
      expect(await page.evaluate(() => performance.timeOrigin)).toBe(documentStart);

      if (next) {
        const changeLanguage = (locale === "en" ? adminSystemEnglish : adminSystemChinese).changeLanguage;
        await page.getByRole("combobox", { name: changeLanguage, exact: true }).selectOption(next);
      }
    }
    await page.goto("/assistant");
    const sidebar = page.getByRole("navigation", { name: label("en", "ShellMainNavigation"), exact: true });
    await expect(sidebar.getByRole("link")).toHaveText([
      label("en", "ShellChat"), label("en", "ShellAutomations"), label("en", "ShellLibrary"), label("en", "ShellPeople"),
    ]);
  });
});

test("document and table interfaces follow the selected language", async ({ page, request }) => {
  const fixture = await seedWorkspace(request);
  for (const locale of ["en", "zh-Hans"] as const) {
    await openConsole(page, locale, `/workspace?nodeID=${fixture.documentID}`);
    const headerActions = page.getByRole("region", { name: label(locale, "ShellPageHeader"), exact: true })
      .getByRole("button", { name: label(locale, "ShellPageActions"), exact: true });
    await headerActions.click();
    const documentMenu = page.getByRole("menu");
    await expect(documentMenu).toBeVisible();
    await page.keyboard.press("Escape");

    await openConsole(page, locale, `/workspace?nodeID=${fixture.tableID}&view=${fixture.viewID}`);
    const main = page.getByRole("main");
    const grid = main.getByRole("grid");
    await expect(grid).toBeVisible();
    await expect(headerActions).toBeVisible();
    await expect(main.getByRole("tablist", { name: label(locale, "Views"), exact: true })).toBeVisible();
    await expect(main.getByText(label(locale, "Saved"), { exact: true })).toBeVisible();
    const content = page.locator("[data-page-content]");
    for (const action of ["Filter", "Sort", "SearchTable", "MoreActions", "New", "NewActions", "NewRow"] as const) {
      await expect(content.getByRole("button", { name: label(locale, action), exact: true })).toBeVisible();
    }
    const columnHeaders = grid.getByRole("columnheader");
    const fieldSettings = (name: string) => columnHeaders.getByRole("button", { name: `${name} · ${label(locale, "FieldSettings")}`, exact: true });
    for (const name of Object.keys(fixture.fields)) await expect(fieldSettings(name)).toBeVisible();
    await expect(columnHeaders.getByRole("separator", { name: label(locale, "ResizeColumn"), exact: true })).toHaveCount(Object.keys(fixture.fields).length);
    await expect(columnHeaders.getByRole("button", { name: label(locale, "AddField"), exact: true })).toBeVisible();

    await fieldSettings("Name").click();
    const fieldMenu = page.getByRole("menu", { name: "Name", exact: true });
    await expect(fieldMenu.getByRole("textbox", { name: label(locale, "PropertyName"), exact: true })).toBeVisible();
    for (const action of ["EditProperty", "Ascending", "Descending", "InsertLeft", "InsertRight", "DuplicatePropertyMenu", "DeletePropertyMenu"] as const) {
      await expect(fieldMenu.getByRole("menuitem", { name: label(locale, action), exact: true })).toBeVisible();
    }
    if (locale === "en") await expect(fieldMenu).not.toContainText(/\p{Script=Han}/u, { useInnerText: true });
    await page.keyboard.press("Escape");

    const currentTab = page.getByRole("tab", { name: "Secondary view", exact: true });
    await currentTab.click({ button: "right" });
    await expect(page.getByRole("menu")).toBeVisible();
    if (locale === "en") expect(await page.getByRole("menu").innerText()).not.toMatch(/\p{Script=Han}/u);
    else await expect(page.getByRole("menuitem", { name: label(locale, "DeleteViewAction"), exact: true })).toBeVisible();
    await page.keyboard.press("Escape");

    const filter = page.getByRole("button", { name: label(locale, "Filter"), exact: true });
    await filter.click();
    const filterPopover = page.getByRole("dialog", { name: label(locale, "Filter"), exact: true });
    await expect(filterPopover).toBeVisible();
    if (locale === "en") expect(await filterPopover.innerText()).not.toMatch(/\p{Script=Han}/u);
    else await expect(filterPopover.getByRole("button", { name: label(locale, "AddFilter"), exact: true })).toBeVisible();
    await page.keyboard.press("Escape");

    await page.getByRole("button", { name: label(locale, "Sort"), exact: true }).click();
    const sortPopover = page.getByRole("combobox", { name: label(locale, "AddSort") });
    await expect(sortPopover).toBeVisible();
    if (locale === "en") expect(await page.locator('[data-radix-popper-content-wrapper]').last().innerText()).not.toMatch(/\p{Script=Han}/u);
    else await expect(sortPopover).toBeVisible();
    await page.keyboard.press("Escape");

    await currentTab.click({ button: "right" });
    await page.getByRole("menuitem", { name: label(locale, "DeleteViewAction"), exact: true }).click();
    const deleteView = page.getByRole("dialog");
    await expect(deleteView).toBeVisible();
    if (locale === "en") expect(await deleteView.innerText()).not.toMatch(/\p{Script=Han}/u);
    else await expect(deleteView.getByRole("button", { name: label(locale, "Delete"), exact: true })).toBeVisible();
    await page.keyboard.press("Escape");

    for (const fieldName of ["Related", "Page"] as const) {
      const cell = grid.getByRole("gridcell", { name: new RegExp(`^${fieldName} ·`) }).first();
      await cell.dblclick();
      const editor = fieldName === "Related"
        ? page.getByRole("combobox", { name: label(locale, "SearchRelatedRows"), exact: true })
        : page.getByRole("tree", { name: label(locale, "ShellLibrary") }).last();
      await expect(editor).toBeVisible();
      if (locale === "en") expect(await editor.innerText()).not.toMatch(/\p{Script=Han}/u);
      else await expect(page.getByRole("complementary", { name: label(locale, "ShellLibrary") })).toBeVisible();
      await page.keyboard.press("Escape");
    }

    await grid.getByRole("row").filter({ hasText: "North" }).getByRole("checkbox", { name: `${label(locale, "SelectRow")} North` }).click();
    await grid.getByRole("row").filter({ hasText: "West" }).getByRole("checkbox", { name: `${label(locale, "SelectRow")} West` }).click();
    const deleteRowsButton = page.getByRole("button", { name: label(locale, "DeleteSelected"), exact: true });
    await deleteRowsButton.click();
    const deleteRows = page.getByRole("dialog");
    await expect(deleteRows).toBeVisible();
    if (locale === "en") expect(await deleteRows.innerText()).not.toMatch(/\p{Script=Han}/u);
    else expect(await deleteRows.innerText()).toContain(label(locale, "DeleteRowsQuestion").replace("{count}", "2"));
    await page.keyboard.press("Escape");

    await grid.getByRole("button", { name: new RegExp(`^${label(locale, "RowMenu")} `) }).first().click();
    await page.getByRole("menuitem", { name: label(locale, "Details"), exact: true }).click();
    const peek = page.getByRole("region", { name: label(locale, "Details") });
    await expect(peek).toBeVisible();
    if (locale === "en") expect(await page.locator("body").innerText()).not.toMatch(/\p{Script=Han}/u);
    else await expect(peek.getByRole("button", { name: label(locale, "FullPage"), exact: true })).toBeVisible();
    await peek.getByRole("button", { name: label(locale, "FullPage"), exact: true }).click();
    await expect(page.getByRole("region", { name: label(locale, "Details") })).toBeVisible();
    if (locale === "en") expect(await page.locator("body").innerText()).not.toMatch(/\p{Script=Han}/u);
  }
});

test("quick open can show the table beside without a model", async ({ browser, request }) => {
  const fixture = await seedWorkspace(request);
  for (const locale of ["en", "zh-Hans"] as const) {
    const context = await browser.newContext({ baseURL: process.env.SHELL_BASE_URL, locale: locale === "en" ? "en-US" : "zh-CN", viewport: { width: 1440, height: 900 } });
    const page = await context.newPage();
    try {
      await openConsole(page, locale, `/workspace?nodeID=${fixture.tableID}`);
      await page.getByRole("button", { name: new RegExp(label(locale, "Search")) }).click();
      const quickOpen = page.getByRole("dialog", { name: label(locale, "ShellQuickOpenTitle") });
      const input = quickOpen.getByRole("combobox", { name: label(locale, "QuickOpenInput") });
      await input.fill("Language fixture");
      const result = quickOpen.getByRole("option").filter({ hasText: "Language fixture" }).first();
      await expect(result).toBeVisible();
      await input.press("ControlOrMeta+Enter");
      const beside = page.getByRole("complementary", { name: label(locale, "QuickOpenBeside") });
      await expect(beside).toBeVisible();
      await expect(beside.getByRole("grid")).toBeVisible();
      if (locale === "en") expect(await beside.innerText()).not.toMatch(/\p{Script=Han}/u);
      else await expect(beside.getByRole("button", { name: label(locale, "FullPage"), exact: true })).toBeVisible();
    } finally {
      await context.close();
    }
  }
});

test("login interface follows the selected language", async ({ page, context }) => {
  await page.goto("/login");
  for (const locale of ["en", "zh-Hans"] as const) {
    await context.addInitScript(value => localStorage.setItem("morning-locale", value), locale);
    await page.reload();
    await expect(page.getByRole("heading", { name: label(locale, "LoginTitle") })).toBeVisible();
    if (locale === "en") expect(await page.locator("body").innerText()).not.toMatch(/\p{Script=Han}/u);
  }
});
