import { expect, test, type Page } from "@playwright/test";
import { requestID } from "./request-id";

const library = (page: Page) => page.getByRole("tree", { name: "Library" });
const breadcrumb = (page: Page) => page.getByRole("navigation", { name: "Breadcrumb" });
const searchLabel = process.platform === "darwin" ? "Search ⌘K" : "Search Ctrl+K";
const palette = /(?:^|\s)(?:[\w-]+:)*(?:bg|text|border|ring|fill|stroke|outline|decoration)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d+/;

test.use({ locale: "en-US", reducedMotion: "reduce" });

test.beforeEach(async ({ page }) => {
  const login = await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
  expect(login.ok()).toBe(true);
});

test("the sidebar header keeps only the toggle and search controls and Chat icon matches in both themes", async ({ page, baseURL }) => {
  await page.route("**/*", route => new URL(route.request().url()).origin === baseURL ? route.fallback() : route.abort());
  await page.goto("/");
  const sidebar = page.getByRole("complementary").first();
  await expect(sidebar.getByRole("button", { name: /^Instance menu/ })).toHaveCount(0);
  await expect(sidebar.getByRole("button", { name: searchLabel })).toBeVisible();
  await expect(page.getByRole("region", { name: "Page header" }).getByRole("button", { name: searchLabel })).toHaveCount(0);
  const icon = sidebar.getByRole("link", { name: "Chat", exact: true }).locator("svg");
  for (const theme of ["light", "dark"]) {
    await page.evaluate(value => localStorage.setItem("morning-theme", value), theme);
    await page.reload();
    await expect(icon).toHaveCSS("stroke-width", "1.75px");
    await expect(icon).toHaveCSS("width", "16px");
    await expect(icon).toHaveCSS("height", "16px");
  }
});

test("Customers opens from the one docked Library sidebar", async ({ page }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const tableResponse = await page.request.get("/api/v1/workspace/files", { headers, params: { path: "/Projects/Customers.data" } });
  const tableID = (await tableResponse.json()).data.id as string;
  const definition = (await (await page.request.get(`/api/v1/workspace/tables/${tableID}`, { headers })).json()).data;
  const nameFieldID = definition.fields.find((field: { name: string }) => field.name === "Name").id as string;
  const inserted = await page.request.post(`/api/v1/workspace/tables/${tableID}/rows`, { headers, data: { requestID: requestID(), rows: [{ [nameFieldID]: "ACME" }] } });
  expect((await inserted.json()).data.status).toBe("committed");
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/workspace");
  const tree = library(page);
  await tree.getByRole("treeitem", { name: "Projects", exact: true }).focus();
  await page.keyboard.press("ArrowRight");
  await tree.getByRole("treeitem", { name: "Customers" }).focus();
  await page.keyboard.press("Enter");
  await expect(breadcrumb(page)).toHaveText("Library/Projects/Customers");
  await expect(tree.getByRole("treeitem", { name: "Customers", selected: true })).toBeVisible();
  const primary = page.getByRole("complementary").first();
  const libraryAside = page.getByRole("complementary", { name: "Library" });
  const grid = page.getByRole("grid");
  await expect(grid).toBeVisible();
  expect((await primary.boundingBox())?.width).toBe(200);
  expect((await libraryAside.boundingBox())?.width).toBe(216);
  const header = page.getByRole("region", { name: "Page header" });
  expect((await header.boundingBox())?.height).toBe(44);
  expect((await grid.boundingBox())?.x).toBeGreaterThanOrEqual(416);
  await expect(header.getByRole("heading", { name: "Customers", exact: true })).toBeVisible();
  await expect(page.locator("h1")).toHaveCount(1);
  expect((await grid.getByRole("columnheader", { name: /^Name/ }).boundingBox())?.y).toBeLessThan(90);
  await expect(grid.getByText("ACME", { exact: true })).toBeVisible();
  await grid.getByText("ACME", { exact: true }).click();
  await page.keyboard.press("Space");
  const peek = page.getByRole("region", { name: "Details" });
  await expect(peek).toBeVisible();
  expect((await peek.boundingBox())?.y).toBe(44);
  await expect(peek.getByRole("button", { name: "Previous row" })).toBeVisible();
  await expect(peek.getByRole("button", { name: "Next row" })).toBeVisible();
  await expect(page.getByRole("tree")).toHaveCount(1);
  expect(await page.locator("body").innerText()).not.toMatch(/node_[a-z0-9]+|\.data\b/);
});

test("the Library toolbar searches nested names and full-text hits in one list", async ({ page, request }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}`, "Content-Type": "text/plain" };
  const folder = `/RecursiveSearch-${requestID().slice(0, 8)}`;
  const nested = `${folder}/Nested`;
  const contentPath = `${nested}/Content target.md`;
  const seed = await request.post("/api/v1/workspace/files/apply-patch", {
    headers,
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n*** Add Directory: ${folder}\n*** Add Directory: ${nested}\n*** Add File: ${nested}/NestedTitle.md\n+Title result\n*** Add File: ${contentPath}\n+bodyneedle content result\n*** End Patch\n`,
  });
  expect((await seed.json()).data.status).toBe("committed");
  const auth = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const namesResponse = await request.get("/api/v1/workspace/nodes", { headers: auth, params: { nameContains: "NestedTitle", limit: 20 } });
  expect(namesResponse.ok(), await namesResponse.text()).toBe(true);
  expect((await namesResponse.json()).data.some((item: { path: string }) => item.path === `${nested}/NestedTitle.md`)).toBe(true);
  const contentResponse = await request.post("/api/v1/workspace/search", { headers: auth, data: { query: "bodyneedle", kinds: ["document", "row", "table"], limit: 100 } });
  expect(contentResponse.ok(), await contentResponse.text()).toBe(true);
  expect((await contentResponse.json()).data.items.some((item: { path?: string }) => item.path === contentPath)).toBe(true);

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/workspace");
  const aside = page.getByRole("complementary", { name: "Library" });
  await expect(aside.getByRole("button", { name: "Find in library…", exact: true })).toBeVisible();
  await expect(aside.getByRole("button", { name: "New", exact: true })).toBeVisible();
  await expect(aside.getByRole("button", { name: "Library actions", exact: true })).toHaveCount(0);
  await expect(aside.getByText("Receipt lookup", { exact: true })).toHaveCount(0);
  await aside.getByRole("button", { name: "Find in library…", exact: true }).click();
  const input = aside.getByRole("textbox", { name: "Find in library…" });
  await expect(input).toHaveAttribute("type", "text");
  await input.fill("NestedTitle");
  await expect(aside.getByRole("treeitem", { name: "NestedTitle", exact: true })).toBeVisible();
  await expect(aside.getByRole("button", { name: "Clear search", exact: true })).toHaveCount(1);
  await input.fill("bodyneedle");
  const contentSearch = await page.waitForResponse(response => response.url().includes("/api/v1/workspace/search") && response.request().method() === "POST" && response.request().postDataJSON().query === "bodyneedle");
  expect(contentSearch.ok(), await contentSearch.text()).toBe(true);
  await expect(aside.getByRole("treeitem", { name: "Content target.md", exact: true })).toBeVisible();
});

test("the 800px Library toggle opens the overlay drawer and navigating to Tasks closes it", async ({ page }) => {
  await page.setViewportSize({ width: 800, height: 700 });
  await page.goto("/workspace");
  await page.getByRole("button", { name: "Toggle library tree", exact: true }).click();
  const drawer = page.getByRole("dialog", { name: "Library" });
  await expect(drawer).toBeVisible();
  await drawer.getByRole("button", { name: "Expand Projects" }).click();
  await drawer.getByRole("button", { name: "Tasks", exact: true }).click();
  await expect(page.locator("h1")).toHaveText("Tasks");
  await expect(drawer).toBeHidden();
  await expect(breadcrumb(page)).toHaveText("Library/Projects/Tasks");
  await expect(page.getByRole("grid")).toBeVisible();
  expect((await page.getByRole("main").boundingBox())?.width).toBe(800 - 192);
});

test("narrow Library drawer stays below the header and clear of the docked sidebar", async ({ page }) => {
  await page.setViewportSize({ width: 800, height: 600 });
  await page.goto("/workspace");
  const toggle = page.getByRole("button", { name: "Toggle library tree", exact: true });
  const drawer = page.getByRole("dialog", { name: "Library" });
  const peopleLink = page.getByRole("navigation", { name: "Main navigation" }).getByRole("link", { name: "People & groups", exact: true });

  await toggle.click();
  await expect(drawer).toBeVisible();
  const box800 = await drawer.boundingBox();
  expect(box800).not.toBeNull();
  expect(box800!.y).toBeGreaterThanOrEqual(44);
  expect(box800!.x).toBeGreaterThanOrEqual(192);

  await peopleLink.click({ trial: true });
  await toggle.click();
  await expect(drawer).toBeHidden();

  await toggle.click();
  await expect(drawer).toBeVisible();
  await peopleLink.click();
  await expect(page).toHaveURL(/\/entities$/);

  await page.setViewportSize({ width: 640, height: 480 });
  await page.goto("/workspace");
  await toggle.click();
  await expect(drawer).toBeVisible();
  const box640 = await drawer.boundingBox();
  expect(box640).not.toBeNull();
  expect(box640!.x).toBe(0);
  expect(box640!.y).toBeGreaterThanOrEqual(44);

  const navDrawer = page.getByRole("dialog", { name: "Navigation" });
  const libraryDrawerEl = page.locator('aside[role="dialog"][aria-label="Library"]');
  await page.getByRole("button", { name: "Open navigation", exact: true }).click();
  await expect(drawer).toBeHidden();
  await expect(libraryDrawerEl).toHaveCount(0);
  await expect(navDrawer).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(1);

  await page.keyboard.press("Escape");
  await expect(navDrawer).toBeHidden();
  await expect(drawer).toBeHidden();

  await toggle.click();
  await expect(drawer).toBeVisible();
  await page.keyboard.press("ControlOrMeta+\\");
  await expect(drawer).toBeHidden();
  await expect(libraryDrawerEl).toHaveCount(0);
  await expect(navDrawer).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(1);

  await page.keyboard.press("Escape");
  await expect(navDrawer).toBeHidden();
  await expect(drawer).toBeHidden();

  await toggle.click();
  await expect(drawer).toBeVisible();
  await toggle.click();
  await expect(drawer).toBeHidden();
});

test("Projects stays expanded after a browser reload", async ({ page }) => {
  await page.goto("/workspace");
  const folder = library(page).getByRole("treeitem", { name: "Projects", exact: true });
  await folder.focus();
  await page.keyboard.press("ArrowRight");
  await expect(folder).toHaveAttribute("aria-expanded", "true");
  await page.reload();
  await expect(folder).toHaveAttribute("aria-expanded", "true");
  await expect(library(page).getByRole("treeitem", { name: "Customers" })).toBeVisible();
});

test("the dark Design handbook uses semantic colours", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/workspace");
  await library(page).getByRole("button", { name: "Expand Projects" }).click();
  await library(page).getByRole("button", { name: "Design handbook", exact: true }).click();
  await expect(page.getByText("This handbook explains how we design and ship the Library and the Database.")).toBeVisible();
  await expect(page.locator("html")).toHaveClass(/\bdark\b/);
  const colours = await page.locator("#root [class]").evaluateAll((elements) => elements.map((element) => element.getAttribute("class")).join(" "));
  expect(colours).not.toMatch(palette);
});

test("an unknown path keeps the docked primary navigation", async ({ page }) => {
  await page.goto("/does-not-exist");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Chat", exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "Library", exact: true })).toBeVisible();
});

test("sidebar shortcuts toggle the primary sidebar and Library column", async ({ page }) => {
  await page.goto("/workspace");
  const primary = page.getByRole("navigation", { name: "Main navigation" });
  const tree = library(page);
  await expect(primary).toBeVisible();
  await expect(tree).toBeVisible();
  await expect(page.getByRole("link", { name: "Chat", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Settings", exact: true })).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  await expect(page.getByRole("dialog", { name: "Quick open" })).toBeVisible();
  await page.keyboard.press("Escape");
  await page.keyboard.press("ControlOrMeta+\\");
  await expect(primary).toBeHidden();
  await page.keyboard.press("ControlOrMeta+\\");
  await expect(primary).toBeVisible();
  await page.keyboard.press("ControlOrMeta+Shift+\\");
  await expect(tree).toBeHidden();
  await page.keyboard.press("ControlOrMeta+Shift+\\");
  await expect(tree).toBeVisible();
  await page.setViewportSize({ width: 640, height: 480 });
  await page.getByRole("button", { name: "Open navigation" }).click();
  await expect(primary).toBeVisible();
  await expect(page.getByRole("region", { name: "Page header" }).getByRole("button", { name: searchLabel })).toHaveCount(0);
  await page.keyboard.press("ControlOrMeta+k");
  await expect(page.getByRole("dialog", { name: "Quick open" })).toBeVisible();
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Open navigation" }).click();
  await page.getByRole("dialog").getByRole("button", { name: searchLabel }).click();
  await expect(page.getByRole("dialog", { name: "Quick open" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", { name: "Open navigation" })).toBeVisible();
});

test("truncated long same-prefix sibling titles reveal their full title on hover and keyboard focus", async ({ page, request }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const folder = `/LongTitles-${requestID().slice(0, 8)}`;
  const prefix = "Quarterly engineering architecture review — ";
  const firstTitle = `${prefix}platform capacity forecast alpha variant report`;
  const secondTitle = `${prefix}platform capacity forecast beta variant report`;
  const seed = await request.post("/api/v1/workspace/files/apply-patch", {
    headers: { ...headers, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n*** Add Directory: ${folder}\n*** Add File: ${folder}/${firstTitle}.md\n+Alpha\n*** Add File: ${folder}/${secondTitle}.md\n+Beta\n*** End Patch\n`,
  });
  expect((await seed.json()).data.status).toBe("committed");

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/workspace");
  const sidebar = page.getByRole("complementary", { name: "Library" });
  expect((await sidebar.boundingBox())?.width).toBe(216);
  const tree = library(page);
  const folderRow = tree.getByRole("treeitem", { name: folder.slice(1), exact: true });
  await folderRow.focus();
  await page.keyboard.press("ArrowRight");
  await expect(folderRow).toHaveAttribute("aria-expanded", "true");

  const firstRow = folderRow.getByRole("treeitem", { name: firstTitle, exact: true });
  const secondRow = folderRow.getByRole("treeitem", { name: secondTitle, exact: true });
  await expect(firstRow).toBeVisible();
  await expect(secondRow).toBeVisible();
  expect(await firstRow.locator("span.truncate").evaluate(el => el.scrollWidth > el.clientWidth)).toBe(true);
  expect(await secondRow.locator("span.truncate").evaluate(el => el.scrollWidth > el.clientWidth)).toBe(true);

  await firstRow.getByRole("button", { name: firstTitle, exact: true }).hover();
  await expect(page.getByRole("tooltip")).toHaveText(firstTitle);

  await page.mouse.move(600, 100);
  await secondRow.focus();
  await expect(page.getByRole("tooltip")).toHaveText(secondTitle);
});

test("open long-title tooltip does not intercept neighbouring row actions or drag-and-drop", async ({ page, request }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const folder = `/LongTitlesInteract-${requestID().slice(0, 8)}`;
  const prefix = "Quarterly engineering architecture review — ";
  const alphaTitle = `${prefix}platform capacity forecast alpha variant report`;
  const betaTitle = `${prefix}platform capacity forecast beta variant report`;
  const seed = await request.post("/api/v1/workspace/files/apply-patch", {
    headers: { ...headers, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n*** Add Directory: ${folder}\n*** Add Directory: ${folder}/Inbox\n*** Add File: ${folder}/${alphaTitle}.md\n+Alpha\n*** Add File: ${folder}/${betaTitle}.md\n+Beta\n*** End Patch\n`,
  });
  expect((await seed.json()).data.status).toBe("committed");

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/workspace");
  const tree = library(page);
  const folderRow = tree.getByRole("treeitem", { name: folder.slice(1), exact: true });
  await folderRow.focus();
  await page.keyboard.press("ArrowRight");
  await expect(folderRow).toHaveAttribute("aria-expanded", "true");

  const inboxRow = folderRow.getByRole("treeitem", { name: "Inbox", exact: true });
  const alphaRow = folderRow.getByRole("treeitem", { name: alphaTitle, exact: true });
  const betaRow = folderRow.getByRole("treeitem", { name: betaTitle, exact: true });
  await expect(inboxRow).toBeVisible();
  await expect(alphaRow).toBeVisible();
  await expect(betaRow).toBeVisible();

  await alphaRow.press("ArrowDown");
  await expect(betaRow).toBeFocused();
  await expect(page.getByRole("tooltip")).toHaveText(betaTitle);

  const actionsButton = alphaRow.getByRole("button", { name: `Actions ${alphaTitle}`, exact: true });
  const box = await actionsButton.boundingBox();
  expect(box).not.toBeNull();
  const center = { x: box!.x + box!.width / 2, y: box!.y + box!.height / 2 };
  await page.mouse.move(center.x, center.y);
  await expect(page.getByRole("tooltip")).toHaveText(betaTitle);
  await page.mouse.click(center.x, center.y);
  const renameItem = page.getByRole("menuitem", { name: "Rename", exact: true });
  await expect(renameItem).toBeVisible();
  await renameItem.click();
  await expect(page.getByRole("textbox", { name: "Rename", exact: true })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("textbox", { name: "Rename", exact: true })).toHaveCount(0);

  await alphaRow.getByRole("button", { name: alphaTitle, exact: true }).hover();
  await expect(page.getByRole("tooltip")).toHaveText(alphaTitle);
  await alphaRow.getByRole("button", { name: alphaTitle, exact: true }).dragTo(inboxRow.getByRole("button", { name: "Inbox", exact: true }));
  await expect(inboxRow).toHaveAttribute("aria-expanded", "true");
  await expect(inboxRow.getByRole("treeitem", { name: alphaTitle, exact: true })).toBeVisible();

  const moved = await request.get("/api/v1/workspace/files", { headers, params: { path: `${folder}/Inbox/${alphaTitle}.md` } });
  expect(moved.status()).toBe(200);
  expect((await moved.json()).data.path).toBe(`${folder}/Inbox/${alphaTitle}.md`);
  expect((await request.get("/api/v1/workspace/files", { headers, params: { path: `${folder}/${alphaTitle}.md` } })).status()).toBe(404);
});

test("Library tree, page body and quick open stay in sync after external API writes on navigation and focus", async ({ page, request }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const suffix = requestID().slice(0, 8);
  const tableName = `ExternalTable-${suffix}`;
  const folderName = `ExternalFolder-${suffix}`;
  const focusTableName = `FocusTable-${suffix}`;

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/workspace");
  const tree = library(page);
  await expect(tree.getByRole("treeitem", { name: "Projects", exact: true })).toBeVisible();

  const createTable = await request.post("/api/v1/workspace/tables", {
    headers,
    data: { requestID: requestID(), path: `/${tableName}.data`, name: tableName, fields: [{ name: "Name", kind: "text", primary: true }] },
  });
  expect((await createTable.json()).data.status).toBe("committed");
  const createFolder = await request.post("/api/v1/workspace/files/apply-patch", {
    headers: { ...headers, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /${folderName}\n*** End Patch\n`,
  });
  const folderReceipt = await createFolder.json();
  expect(folderReceipt.data.status).toBe("committed");
  const folderID = folderReceipt.data.items[0].nodeID as string;

  await page.getByRole("link", { name: "Chat", exact: true }).click();
  await expect(page).toHaveURL(/\/assistant$/);
  await page.getByRole("link", { name: "Library", exact: true }).click();
  await expect(tree.getByRole("treeitem", { name: tableName, exact: true })).toBeVisible();
  await expect(tree.getByRole("treeitem", { name: folderName, exact: true })).toBeVisible();
  await expect(page.locator("[data-page-content]").getByRole("button", { name: tableName, exact: true })).toBeVisible();
  await expect(page.locator("[data-page-content]").getByRole("button", { name: folderName, exact: true })).toBeVisible();

  await page.keyboard.press("ControlOrMeta+k");
  const dialog = page.getByRole("dialog", { name: "Quick open" });
  await dialog.getByRole("combobox").fill(tableName);
  await expect(dialog.getByRole("option", { name: tableName, exact: true })).toBeVisible();
  await page.keyboard.press("Escape");

  const preview = await request.delete("/api/v1/workspace/files/subtree", {
    headers,
    params: { nodeID: folderID, expectedPath: `/${folderName}`, preview: "true" },
  });
  const previewBody = await preview.json();
  expect(preview.ok(), JSON.stringify(previewBody)).toBe(true);
  const del = await request.delete("/api/v1/workspace/files/subtree", {
    headers: { ...headers, "Idempotency-Key": requestID() },
    params: { nodeID: folderID, expectedPath: `/${folderName}`, ifMatch: previewBody.data.etag },
  });
  expect((await del.json()).data.status).toBe("committed");
  const createFocusTable = await request.post("/api/v1/workspace/tables", {
    headers,
    data: { requestID: requestID(), path: `/${focusTableName}.data`, name: focusTableName, fields: [{ name: "Name", kind: "text", primary: true }] },
  });
  expect((await createFocusTable.json()).data.status).toBe("committed");

  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(tree.getByRole("treeitem", { name: folderName, exact: true })).toHaveCount(0);
  await expect(page.locator("[data-page-content]").getByRole("button", { name: folderName, exact: true })).toHaveCount(0);
  await expect(tree.getByRole("treeitem", { name: focusTableName, exact: true })).toBeVisible();
  await expect(page.locator("[data-page-content]").getByRole("button", { name: focusTableName, exact: true })).toBeVisible();
});
