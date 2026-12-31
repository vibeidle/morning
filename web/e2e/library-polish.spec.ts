import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { workspaceEnglish as labels } from "../src/locales/workspace";
import { ADMIN_KEY, BASE_URL } from "./env";
import { uniq } from "./helpers";

test.use({ locale: "en-US", viewport: { width: 1440, height: 900 }, launchOptions: { args: [`--unsafely-treat-insecure-origin-as-secure=${BASE_URL}`] } });

const untitled = new RegExp(`^${labels.Untitled}(?: \\d+)?$`);
const searchLabel = `${labels.Search} ${process.platform === "darwin" ? "⌘K" : "Ctrl+K"}`;
const pageHeader = (page: Page) => page.getByRole("region", { name: labels.ShellPageHeader, exact: true });

test("shared input shows keyboard and pointer focus rings and a destructive edge after rejection", async ({ page }) => {
  for (const [colorScheme, idle, primary, ring, destructive] of [
    ["light", "rgb(216, 216, 222)", "rgb(28, 28, 33)", "rgb(112, 112, 121)", "rgb(209, 59, 59)"],
    ["dark", "rgb(58, 58, 64)", "rgb(237, 237, 241)", "rgb(161, 161, 170)", "rgb(242, 139, 130)"],
  ] as const) await test.step(colorScheme, async () => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/login");
    const key = page.getByLabel("API Key");
    await expect(key).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(key).not.toBeFocused();
    const visibleShadows = () => key.evaluate(element => getComputedStyle(element).boxShadow
      .split(/, (?![^()]*\))/).filter(shadow => !shadow.startsWith("rgba(0, 0, 0, 0)")));
    await expect.poll(visibleShadows).toEqual([`${idle} 0px 0px 0px 1px inset`]);
    const focusRing = `${ring} 0px 0px 0px 2px`;
    const primaryEdge = `${primary} 0px 0px 0px 1px inset`;
    await page.keyboard.press("Shift+Tab");
    await expect(key).toBeFocused();
    await expect.poll(visibleShadows, { message: "keyboard focus draws both rings" }).toEqual([primaryEdge, focusRing]);
    await page.keyboard.press("Tab");
    await key.click();
    await expect(key).toBeFocused();
    await expect.poll(visibleShadows, { message: "pointer focus draws both rings" }).toEqual([primaryEdge, focusRing]);

    await key.fill("sk-disposable-rejected");
    await key.press("Enter");
    await expect(page.getByRole("alert")).toBeVisible();
    await expect(key).toBeFocused();
    const invalidEdge = `${destructive} 0px 0px 0px 1px inset`;
    await expect.poll(visibleShadows, { message: "the focused invalid edge stays destructive" }).toEqual([invalidEdge, focusRing]);
    await page.keyboard.press("Tab");
    await expect(key).not.toBeFocused();
    await expect.poll(visibleShadows).toEqual([invalidEdge]);
  });
});

function requestID() {
  const time = Date.now().toString(16).padStart(12, "0");
  return `${time.slice(0, 8)}-${time.slice(8)}-7${crypto.randomUUID().slice(15)}`;
}

async function seed(request: APIRequestContext, method: "POST" | "PUT" | "PATCH", route: string, data: unknown, contentType = "application/json") {
  const reply = await request.fetch(`/api/v1/workspace/${route}`, {
    method, data, headers: { Authorization: `Bearer ${ADMIN_KEY}`, "Content-Type": contentType },
  });
  const result = await reply.json();
  expect(result, JSON.stringify(result)).toMatchObject({ code: "ok", data: { status: "committed" } });
  return result.data;
}

async function openLibrary(page: Page, query = "") {
  const login = await page.request.post("/api/v1/login", { data: { key: ADMIN_KEY }, headers: { Origin: BASE_URL } });
  expect(login.ok(), await login.text()).toBe(true);
  await page.goto(`/workspace${query}`);
}

async function openDocument(page: Page, request: APIRequestContext) {
  const name = uniq("Design handbook");
  const path = `/${name}.md`;
  await seed(request, "PUT", "files", { path, content: "Build calm, accessible software.", requestID: requestID(), ifNoneMatch: "*" });
  await openLibrary(page, `?path=${encodeURIComponent(path)}`);
  await expect(page.locator("[data-doc-page-title]")).toHaveText(name);
}

async function readTable(request: APIRequestContext, nodeID: string) {
  const response = await request.get("/api/v1/workspace/files", {
    params: { nodeID }, headers: { Authorization: `Bearer ${ADMIN_KEY}` },
  });
  const result = await response.json();
  expect(result, JSON.stringify(result)).toMatchObject({ code: "ok", data: { id: nodeID } });
  return result.data;
}

async function readPath(request: APIRequestContext, path: string) {
  const response = await request.get("/api/v1/workspace/files", {
    params: { path }, headers: { Authorization: `Bearer ${ADMIN_KEY}` },
  });
  const result = await response.json();
  expect(result, JSON.stringify(result)).toMatchObject({ code: "ok", data: { path } });
  return result.data;
}

function watchTableWrites(page: Page) {
  const writes: { kind: "move" | "name" | "row"; value?: string }[] = [];
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (request.method() === "POST" && path === "/api/v1/workspace/files/move") writes.push({ kind: "move", value: request.postDataJSON().destination });
    if (request.method() === "PATCH" && /^\/api\/v1\/workspace\/tables\/[^/]+$/.test(path)) writes.push({ kind: "name", value: request.postDataJSON().name });
    if (request.method() === "POST" && /^\/api\/v1\/workspace\/tables\/[^/]+\/rows$/.test(path)) writes.push({ kind: "row" });
  });
  return writes;
}

async function createTableFromToolbar(page: Page) {
  const created = page.waitForResponse(
    response => new URL(response.url()).pathname === "/api/v1/workspace/tables" && response.request().method() === "POST",
  );
  const newMenuButton = page.getByRole("button", { name: labels.New, exact: true });
  const emptyNewTableButton = page.getByRole("button", { name: labels.NewTable, exact: true });
  await expect(newMenuButton.or(emptyNewTableButton).first()).toBeVisible();
  if (await newMenuButton.isVisible()) {
    await newMenuButton.click();
    await page.getByRole("menuitem", { name: labels.LibraryTableSingular, exact: true }).click();
  } else {
    await emptyNewTableButton.click();
  }
  const receipt = (await (await created).json()).data;
  const nodeID = receipt.items?.[0]?.nodeID as string;
  await expect(page).toHaveURL(new RegExp(`nodeID=${nodeID}`));
  return nodeID;
}

async function startHeaderTitleRename(page: Page, currentName: string | RegExp) {
  await pageHeader(page).getByRole("button", { name: currentName }).click();
  const rename = pageHeader(page).getByRole("textbox");
  await expect(rename).toBeFocused();
  return rename;
}

for (const commit of ["Enter", "blur"] as const) {
  test(`new Library table focuses its first cell and header ${commit} renames the table once`, async ({ page, request }) => {
    const folder = uniq("Release planning");
    if (commit === "blur") await seed(request, "POST", "files/apply-patch", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /${folder}\n*** End Patch\n`, "text/plain");
    await openLibrary(page, commit === "blur" ? `?path=${encodeURIComponent(`/${folder}`)}` : "");
    const writes = watchTableWrites(page);
    const nodeID = await createTableFromToolbar(page);
    await expect(page.getByRole("textbox", { name: "Name", exact: true })).toBeFocused();
    await page.keyboard.press("Escape");

    const rename = await startHeaderTitleRename(page, untitled);
    const name = uniq("Customer register 客户名册");
    await rename.fill(name);
    if (commit === "Enter") await rename.press("Enter");
    else await rename.blur();
    await expect(rename).toHaveCount(0);
    await expect(pageHeader(page).getByRole("button", { name, exact: true })).toBeVisible();
    await page.reload();
    await expect(pageHeader(page).getByRole("button", { name, exact: true })).toBeVisible();
    const path = `${commit === "blur" ? `/${folder}` : ""}/${name}`;
    expect(writes).toEqual([{ kind: "row" }, { kind: "move", value: path }]);
    expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
  });

  test(`existing table list ${commit} renames the same table once without inserting a row`, async ({ page, request }) => {
    const oldName = uniq("Customer register");
    const receipt = await seed(request, "POST", "tables", { path: `/${oldName}`, requestID: requestID() });
    const nodeID = receipt.items[0].nodeID as string;
    await openLibrary(page);
    const row = page.locator(`tr[data-library-list-row="${nodeID}"]`);
    await expect(row).toBeVisible();
    const writes = watchTableWrites(page);
    await row.hover();
    await row.getByRole("button", { name: `${labels.Actions} ${oldName}`, exact: true }).click();
    await page.getByRole("menuitem", { name: labels.Rename, exact: true }).click();
    const rename = row.getByRole("textbox", { name: labels.Name, exact: true });
    await expect(rename).toBeFocused();
    const name = uniq("Renamed customer register");
    await rename.fill(name);
    if (commit === "Enter") await rename.press("Enter");
    else await rename.blur();
    await expect(rename).toHaveCount(0);
    const path = `/${name}`;
    expect(writes).toEqual([{ kind: "move", value: path }]);
    await expect(row.getByRole("button", { name, exact: true })).toBeVisible();
    expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
  });
}

for (const width of [1440, 800]) {
  test(`table header rename draft survives toggling Library subnav at ${width}px`, async ({ page, request }) => {
    await page.setViewportSize({ width, height: 900 });
    const oldName = uniq("Draft target");
    const receipt = await seed(request, "POST", "tables", { path: `/${oldName}`, requestID: requestID() });
    const nodeID = receipt.items[0].nodeID as string;
    await openLibrary(page, `?nodeID=${nodeID}`);
    const toggle = () => page.keyboard.press("ControlOrMeta+Shift+\\");
    const writes = watchTableWrites(page);
    const rename = await startHeaderTitleRename(page, oldName);
    const draft = uniq("Held draft");
    await rename.fill(draft);
    await toggle();
    await toggle();
    await expect(rename).toHaveValue(draft);
    expect(writes).toEqual([]);
    await rename.press("Enter");
    await expect(rename).toHaveCount(0);
    await expect(pageHeader(page).getByRole("button", { name: draft, exact: true })).toBeVisible();
    expect(writes).toEqual([{ kind: "move", value: `/${draft}` }]);
  });
}

test("inline rename stays guarded across a sidebar toggle while its preflight is pending", async ({ page, request }) => {
  const oldName = uniq("Preflight table");
  const receipt = await seed(request, "POST", "tables", { path: `/${oldName}`, requestID: requestID() });
  const nodeID = receipt.items[0].nodeID as string;
  await openLibrary(page, `?nodeID=${nodeID}`);
  const writes = watchTableWrites(page);
  const rename = await startHeaderTitleRename(page, oldName);
  const name = uniq("Committing table name");
  const path = `/${name}`;
  const preflight = (url: URL) => url.pathname === "/api/v1/workspace/files" && url.searchParams.get("nodeID") === nodeID;
  await rename.fill(name);
  const hold = Promise.withResolvers<void>();
  const intercepted = Promise.withResolvers<void>();
  let paused = false;
  await page.route(preflight, async route => {
    if (route.request().method() !== "GET" || paused) return route.fallback();
    paused = true;
    intercepted.resolve();
    await hold.promise;
    await route.fallback();
  });

  try {
    await rename.press("Enter");
    await intercepted.promise;
    await expect(rename).not.toBeEditable();
    await page.keyboard.press("ControlOrMeta+Shift+\\");
    await page.keyboard.press("ControlOrMeta+Shift+\\");
    await expect(rename).toBeFocused();
    await page.keyboard.type(" unwanted edit");
    expect(await rename.inputValue()).toBe(name);
    await expect(rename).not.toBeEditable();
    expect(writes).toEqual([]);
  } finally {
    hold.resolve();
  }

  await expect(rename).toHaveCount(0);
  expect(writes).toEqual([{ kind: "move", value: path }]);
  expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
});

test("inline rename keeps the draft and the concurrent table name until an explicit retry", async ({ page, request }) => {
  const oldName = uniq("Conflict source");
  const receipt = await seed(request, "POST", "tables", { path: `/${oldName}`, requestID: requestID() });
  const nodeID = receipt.items[0].nodeID as string;
  await openLibrary(page);
  const row = page.locator(`tr[data-library-list-row="${nodeID}"]`);
  await expect(row).toBeVisible();
  const writes = watchTableWrites(page);
  await row.hover();
  await row.getByRole("button", { name: `${labels.Actions} ${oldName}`, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.Rename, exact: true }).click();
  const rename = row.getByRole("textbox", { name: labels.Name, exact: true });
  await expect(rename).toBeFocused();
  const name = uniq("Conflicted table");
  const path = `/${name}`;
  const concurrentName = uniq("Concurrent display name");
  const concurrentPath = `/${concurrentName}`;
  const moveRoute = "**/api/v1/workspace/files/move";
  const guards: string[] = [];
  let concurrentETag = "";
  await page.route(moveRoute, async route => {
    if (route.request().method() !== "POST") return route.fallback();
    const payload = route.request().postDataJSON();
    if (payload?.ref?.nodeID !== nodeID) return route.fallback();
    guards.push(payload.ifMatch);
    try {
      if (guards.length === 1) {
        const [current, root] = await Promise.all([readTable(request, nodeID), readPath(request, "/")]);
        await seed(request, "POST", "files/move", {
          ref: { nodeID, admissionPath: current.path },
          expectedPath: current.path,
          ifMatch: current.etag,
          destination: concurrentPath,
          destinationParentID: root.id,
          requestID: requestID(),
        });
        concurrentETag = (await readTable(request, nodeID)).etag;
      }
    } finally {
      await route.continue();
    }
  });

  const rejected = page.waitForResponse(response => response.url().endsWith("/files/move") && response.request().method() === "POST");
  await rename.fill(name);
  await rename.press("Enter");
  expect((await (await rejected).json()).data).toMatchObject({ status: "failed", error: { code: "path_conflict" } });
  await expect(row.getByRole("alert")).toContainText("The source moved; select its current location again");
  await expect(rename).toHaveValue(name);
  expect(writes).toEqual([{ kind: "move", value: path }]);
  expect(await readTable(request, nodeID)).toMatchObject({ path: concurrentPath, definition: { name: concurrentName } });

  await rename.press("Escape");
  await page.reload();
  const movedRow = page.locator(`tr[data-library-list-row="${nodeID}"]`);
  await expect(movedRow.getByRole("button", { name: concurrentName, exact: true })).toBeVisible();
  await movedRow.hover();
  await movedRow.getByRole("button", { name: `${labels.Actions} ${concurrentName}`, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.Rename, exact: true }).click();
  const retryRename = movedRow.getByRole("textbox", { name: labels.Name, exact: true });
  await retryRename.fill(name);
  await retryRename.press("Enter");
  await expect(retryRename).toHaveCount(0);
  expect(guards).toHaveLength(2);
  expect(guards[0]).not.toBe(concurrentETag);
  expect(guards[1]).toBe(concurrentETag);
  expect(writes).toEqual([{ kind: "move", value: path }, { kind: "move", value: path }]);
  expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
});

test("renders the document typography and keeps the first selection toolbar clear of the title", async ({ page, request, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await context.addInitScript(() => {
    if (navigator.clipboard) return;
    let copied = "";
    Object.defineProperty(navigator, "clipboard", { value: { writeText: async (text: string) => { copied = text; }, readText: async () => copied } });
  });
  const name = `Design handbook ${crypto.randomUUID().slice(0, 6)}`;
  const path = `/${name}.md`;
  const code = 'const status = "ready";';
  const opening = "This handbook explains how we design and ship the Library and the Database. It is synthetic test content, long enough to scroll.";
  const content = `${opening}\n\n## Principles\n\n1. Content first.\n2. Keep controls quiet.\n\n> Keep a record that someone else can read.\n\n### Spacing\n\nUse \`space-2\` inside a group.\n\n| Token | Use |\n| --- | --- |\n| Small | Icon gaps |\n\n\`\`\`ts\n${code}\n\`\`\`\n`;
  await seed(request, "PUT", "files", { path, content, requestID: requestID(), ifNoneMatch: "*" });
  await openLibrary(page, `?path=${encodeURIComponent(path)}`);
  const header = pageHeader(page).getByRole("navigation", { name: labels.ShellBreadcrumb });
  const title = page.locator("[data-doc-page-title]");
  await expect(title).toHaveText(name);
  const paragraph = page.getByText(opening, { exact: true });

  await expect(paragraph).toHaveCSS("font-size", "16px");
  await expect(paragraph).toHaveCSS("line-height", "28px");
  const quote = page.getByRole("blockquote");
  await expect(quote).toHaveCSS("color", "rgb(75, 75, 83)");
  await expect(quote).toHaveCSS("border-left-color", "rgb(229, 229, 234)");
  await expect(quote).toHaveCSS("padding-left", "14px");
  await expect(page.getByText("space-2", { exact: true })).toHaveCSS("color", "rgb(194, 65, 58)");
  const cell = page.getByRole("columnheader", { name: "Token" });
  await expect(cell).toHaveCSS("font-weight", "600");
  await expect(cell).toHaveCSS("border-top-color", "rgb(236, 236, 239)");
  await expect(cell).toHaveCSS("background-color", "rgb(245, 245, 247)");
  const list = page.getByRole("list").filter({ hasText: "Content first." });
  await expect(list).toHaveCSS("padding-left", "25.6px");
  const codeBlock = page.locator("pre").filter({ hasText: code });
  await expect(codeBlock.getByText("TypeScript", { exact: true })).toBeVisible();

  const search = page.getByRole("button", { name: searchLabel });
  const chat = page.getByRole("link", { name: labels.ShellChat, exact: true });
  const settings = page.getByRole("button", { name: labels.ShellSettings, exact: true });
  for (const control of [search, chat, settings, header]) await expect(control).toHaveCSS("font-size", "13px");
  await expect(settings).toHaveCSS("font-weight", "400");
  const more = page.getByRole("button", { name: labels.ShellMore, exact: true });
  for (const control of [settings, more]) {
    expect(await control.boundingBox()).toMatchObject({ width: 28, height: 28 });
    expect(await control.textContent()).toBe("");
  }
  const actions = pageHeader(page).getByRole("button", { name: labels.ShellPageActions, exact: true });
  expect(await actions.boundingBox()).toMatchObject({ width: 24, height: 24 });
  await expect(actions).toHaveCSS("color", "rgb(99, 99, 107)");

  const [first, last] = await paragraph.evaluate(element => {
    const text = element.firstChild!;
    const from = text.textContent!.indexOf("synthetic");
    const range = document.createRange();
    range.setStart(text, from);
    range.setEnd(text, from + "synthetic test content".length);
    const rectangles = Array.from(range.getClientRects());
    return rectangles.map(rect => ({ x: rect.x, y: rect.y + rect.height / 2, right: rect.right }));
  });
  await page.mouse.move(first.x, first.y);
  await page.mouse.down();
  await page.mouse.move((last ?? first).right, (last ?? first).y, { steps: 12 });
  await page.mouse.up();
  const bar = page.getByRole("toolbar", { name: labels.FormatBar });
  await expect(bar).toBeVisible();
  const barBox = (await bar.boundingBox())!;
  const titleBox = (await title.boundingBox())!;
  expect(barBox.y >= titleBox.y + titleBox.height || barBox.x >= titleBox.x + titleBox.width).toBe(true);

  await page.getByRole("button", { name: labels.DocCopyCode }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(code);
  await actions.press("Enter");
  await page.getByRole("menuitem", { name: labels.DeleteEllipsis }).press("Enter");
  const cancel = page.getByRole("button", { name: labels.Cancel, exact: true });
  await expect(cancel).toBeFocused();
  await expect.poll(async () => {
    const style = await cancel.evaluate(el => {
      const computed = getComputedStyle(el);
      return { boxShadow: computed.boxShadow, outlineStyle: computed.outlineStyle, outlineWidth: computed.outlineWidth };
    });
    const hasVisibleRing = style.boxShadow.includes("rgb(112, 112, 121)") && style.boxShadow.includes("2px");
    const hasVisibleOutline = style.outlineStyle !== "none" && style.outlineWidth !== "0px";
    return hasVisibleRing || hasVisibleOutline;
  }).toBe(true);
});

for (const [theme, sidebarFg, muted, foreground] of [
  ["light", "rgb(75, 75, 83)", "rgb(99, 99, 107)", "rgb(28, 28, 33)"],
  ["dark", "rgb(185, 185, 193)", "rgb(156, 156, 166)", "rgb(237, 237, 241)"],
] as const) {
  test(`renders Library and quick-open icons with their ${theme} roles`, async ({ page, request }) => {
    await page.emulateMedia({ colorScheme: theme });
    const folder = uniq("Release planning");
    await seed(request, "POST", "files/apply-patch", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /${folder}\n*** End Patch\n`, "text/plain");
    await openLibrary(page);

    const subnav = page.getByRole("complementary", { name: labels.ShellLibrary });
    const folderBtn = subnav.locator("[data-library-pinned-folders]").getByRole("button", { name: folder, exact: true });
    await expect(folderBtn).toBeVisible();
    const folderIcon = folderBtn.locator("svg");
    const allIcon = subnav.getByRole("button", { name: new RegExp(`^${labels.LibraryAllItems}`) }).locator("svg");
    const add = page.getByRole("button", { name: labels.New, exact: true });
    const plus = add.locator("svg").first();
    const settingsIcon = page.getByRole("button", { name: labels.ShellSettings, exact: true }).locator("svg");
    const search = page.getByRole("button", { name: searchLabel }).locator("svg");
    for (const icon of [folderIcon, allIcon, plus, settingsIcon, search]) await expect(icon).toHaveCSS("stroke-width", "1.75px");
    await expect(folderIcon).toHaveCSS("color", sidebarFg);
    await expect(settingsIcon).toHaveCSS("color", muted);

    await page.keyboard.press("ControlOrMeta+k");
    await page.getByRole("combobox").fill(folder);
    const quickOpen = page.getByRole("dialog");
    const result = quickOpen.getByRole("option", { name: folder, exact: true });
    for (const icon of [quickOpen.locator("svg").first(), result.locator("svg")]) {
      await expect(icon).toHaveCSS("stroke-width", "1.75px");
      await expect(icon).toHaveCSS("color", foreground);
      await expect(icon).toHaveCSS("width", "16px");
      await expect(icon).toHaveCSS("height", "16px");
    }
  });
}

test("shows styled marks and compact formatting icons on text selection and the slash menu", async ({ page, request }) => {
  await openDocument(page, request);
  const paragraph = page.getByText("Build calm, accessible software.", { exact: true });
  await paragraph.click({ position: { x: 1, y: 7 } });
  await page.keyboard.press("Shift+ArrowRight");
  const bar = page.getByRole("toolbar", { name: labels.FormatBar });
  await expect(bar).toBeVisible();
  const bold = bar.getByRole("button", { name: labels.DocBold, exact: true }).getByText("B", { exact: true });
  const italic = bar.getByRole("button", { name: labels.DocItalic, exact: true }).getByText("I", { exact: true });
  const strike = bar.getByRole("button", { name: labels.DocStrike, exact: true }).getByText("S", { exact: true });
  await expect(bold).toHaveCSS("font-weight", "700");
  await expect(italic).toHaveCSS("font-style", "italic");
  await expect(strike).toHaveCSS("text-decoration-line", "line-through");
  const chevron = bar.locator("svg.lucide-chevron-down");
  await expect(chevron).toHaveCSS("stroke-width", "1.75px");
  await expect(chevron).toHaveCSS("width", "12px");
  await expect(chevron).toHaveCSS("height", "12px");
  for (const icon of [bar.getByRole("button", { name: labels.DocInlineCode }).locator("svg.lucide-code"), bar.getByRole("button", { name: labels.DocLinkURL }).locator("svg.lucide-link")]) {
    await expect(icon).toHaveCSS("stroke-width", "1.75px");
    await expect(icon).toHaveCSS("width", "14px");
    await expect(icon).toHaveCSS("height", "14px");
  }

  await paragraph.click();
  await page.keyboard.press("Enter");
  await page.keyboard.type("/");
  const quote = page.getByRole("menuitem", { name: labels.DocQuote, exact: true }).locator("svg.lucide-text-quote");
  await expect(quote).toHaveCSS("stroke-width", "1.75px");
});
