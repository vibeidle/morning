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
  await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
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

async function startTableRename(page: Page, trigger: string = labels.New, exerciseExit = false) {
  const menu = page.locator('[role="menu"]');
  const rename = page.getByRole("tree", { name: labels.ShellLibrary }).getByRole("textbox", { name: labels.Rename, exact: true });
  if (exerciseExit) await page.addStyleTag({ content: '[role="menu"][data-state="closed"] { animation-duration: 700ms !important; }' });
  await page.getByRole("button", { name: trigger, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.Table, exact: true }).click();
  if (exerciseExit) {
    await page.waitForFunction(() => !document.querySelector('[role="menu"]') || document.activeElement?.matches('[data-library-rename]'));
    await page.mouse.move(700, 300);
  }
  await expect(menu).toHaveCount(0);
  await page.evaluate(() => new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
  return rename;
}

for (const commit of ["Enter", "blur"] as const) {
  test(`new Library table waits for ${commit} on the selected tree name before editing its first cell`, async ({ page, request }) => {
    const folder = uniq("Release planning");
    if (commit === "blur") await seed(request, "POST", "files/apply-patch", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /${folder}\n*** End Patch\n`, "text/plain");
    await openDocument(page, request);
    const writes = watchTableWrites(page);
    const rename = await startTableRename(page, commit === "Enter" ? labels.New : `${labels.New} ${folder}`, commit === "Enter");
    await expect(rename).toBeFocused();
    await expect(rename).toHaveValue(untitled);
    await expect(page.getByRole("heading", { name: untitled })).toBeVisible();
    expect(await rename.evaluate((input: HTMLInputElement) => input.value.slice(input.selectionStart!, input.selectionEnd!))).toBe(await rename.inputValue());
    await expect(page.getByRole("grid")).toHaveCount(0);
    expect(writes).toEqual([]);
    const nodeID = new URL(page.url()).searchParams.get("nodeID")!;

    const name = uniq("Customer register 客户名册");
    await rename.fill(name);
    if (commit === "Enter") await rename.press("Enter");
    else await pageHeader(page).click({ position: { x: 650, y: 15 } });
    await expect(page.getByRole("textbox", { name: "Name", exact: true })).toBeFocused();
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
    await page.reload();
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Name", exact: true })).toHaveCount(0);
    const path = `${commit === "blur" ? `/${folder}` : ""}/${name}`;
    expect(writes).toEqual([{ kind: "move", value: path }, { kind: "row" }]);
    expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
  });

  test(`existing table tree ${commit} renames the same table once without inserting a row`, async ({ page, request }) => {
    const oldName = uniq("Customer register");
    const receipt = await seed(request, "POST", "tables", { path: `/${oldName}`, requestID: requestID() });
    const nodeID = receipt.items[0].nodeID as string;
    await openLibrary(page, `?nodeID=${nodeID}`);
    await expect(page.getByRole("heading", { name: oldName, exact: true })).toBeVisible();
    const writes = watchTableWrites(page);
    await page.getByRole("treeitem", { name: oldName, exact: true }).press("F2");
    const rename = page.getByRole("textbox", { name: labels.Rename, exact: true });
    const name = uniq("Renamed customer register");
    await rename.fill(name);
    if (commit === "Enter") await rename.press("Enter");
    await pageHeader(page).click({ position: { x: 650, y: 15 } });
    await expect(rename).toHaveCount(0);
    const path = `/${name}`;
    expect(writes).toEqual([{ kind: "move", value: path }]);
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
    expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
  });
}

for (const width of [1440, 800]) {
  test(`new table rename draft survives hiding and showing navigation at ${width}px`, async ({ page, request }) => {
    await page.setViewportSize({ width, height: 900 });
    await openDocument(page, request);
    const toggle = () => page.keyboard.press("ControlOrMeta+Shift+\\");
    if (width === 800) await toggle();
    const writes = watchTableWrites(page);
    const rename = await startTableRename(page);
    const draft = uniq("Held draft");
    await rename.fill(draft);
    const tree = page.getByRole("tree", { name: labels.ShellLibrary });
    await toggle();
    await expect(tree).toBeHidden();
    await toggle();
    await expect(rename).toBeFocused();
    await expect(rename).toHaveValue(draft);
    expect(writes).toEqual([]);
    await rename.press("Enter");
    await expect(page.getByRole("textbox", { name: "Name", exact: true })).toBeFocused();
    await expect(page.getByRole("heading", { name: draft, exact: true })).toBeVisible();
  });
}

test("new table rename stays read-only across a sidebar remount while its preflight is pending", async ({ page, request }) => {
  await openDocument(page, request);
  const writes = watchTableWrites(page);
  const rename = await startTableRename(page);
  await expect(page.getByRole("heading", { name: untitled })).toBeVisible();
  const nodeID = new URL(page.url()).searchParams.get("nodeID")!;
  const name = uniq("Committing table name");
  const path = `/${name}`;
  const tree = page.getByRole("tree", { name: labels.ShellLibrary });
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
    await expect(tree).toBeHidden();
    await page.keyboard.press("ControlOrMeta+Shift+\\");
    await expect(rename).toBeFocused();
    await page.keyboard.type(" unwanted edit");
    expect(await rename.inputValue()).toBe(name);
    await expect(rename).not.toBeEditable();
    expect(writes).toEqual([]);
  } finally {
    hold.resolve();
  }

  await expect(page.getByRole("textbox", { name: "Name", exact: true })).toBeFocused();
  await expect(rename).toHaveCount(0);
  expect(writes).toEqual([{ kind: "move", value: path }, { kind: "row" }]);
  expect(await readTable(request, nodeID)).toMatchObject({ path, definition: { name } });
});

test("tree rename keeps the draft and the concurrent table name until an explicit retry", async ({ page, request }) => {
  await openDocument(page, request);
  const writes = watchTableWrites(page);
  const rename = await startTableRename(page);
  await expect(rename).toBeFocused();
  await expect(page.getByRole("heading", { name: untitled })).toBeVisible();
  const nodeID = new URL(page.url()).searchParams.get("nodeID")!;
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
  await expect(page.getByRole("tree", { name: labels.ShellLibrary }).getByRole("alert")).toContainText("The source moved; select its current location again");
  await expect(rename).toHaveValue(name);
  await expect(rename).toBeEditable();
  await expect(page.getByRole("grid")).toHaveCount(0);
  await expect(page.getByRole("heading", { name: concurrentName, exact: true })).toBeVisible();
  expect(writes).toEqual([{ kind: "move", value: path }]);
  expect(await readTable(request, nodeID)).toMatchObject({ path: concurrentPath, definition: { name: concurrentName } });

  await rename.press("Enter");
  await expect(page.getByRole("textbox", { name: "Name", exact: true })).toBeFocused();
  expect(guards).toHaveLength(2);
  expect(guards[0]).not.toBe(concurrentETag);
  expect(guards[1]).toBe(concurrentETag);
  expect(writes).toEqual([{ kind: "move", value: path }, { kind: "move", value: path }, { kind: "row" }]);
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
  const title = page.getByRole("heading", { name, exact: true }).getByRole("button", { name, exact: true });
  const paragraph = page.getByText(opening, { exact: true });

  await expect(paragraph).toHaveCSS("line-height", "25.5px");
  expect(await paragraph.boundingBox()).toMatchObject({ x: 508, y: 76 });
  for (const [heading, size, weight] of [
    ["Principles", "18px", "650"],
    ["Spacing", "15.5px", "600"],
  ]) {
    const element = page.getByRole("heading", { name: heading });
    await expect(element).toHaveCSS("font-size", size);
    await expect(element).toHaveCSS("font-weight", weight);
  }
  const quote = page.getByRole("blockquote");
  await expect(quote).toHaveCSS("color", "rgb(99, 99, 107)");
  await expect(quote).toHaveCSS("border-left-color", "rgb(229, 229, 234)");
  await expect(quote).toHaveCSS("padding-left", "14px");
  await expect(page.getByText("space-2", { exact: true })).toHaveCSS("color", "rgb(194, 65, 58)");
  const cell = page.getByRole("columnheader", { name: "Token" });
  await expect(cell).toHaveCSS("padding", "7px 12px");
  await expect(cell).toHaveCSS("font-weight", "600");
  await expect(cell).toHaveCSS("border-top-color", "rgb(236, 236, 239)");
  await expect(cell).toHaveCSS("background-color", "rgb(245, 245, 247)");
  const list = page.getByRole("list").filter({ hasText: "Content first." });
  await expect(list).toHaveCSS("padding-left", "24px");
  await expect(list.getByRole("listitem").last()).toHaveCSS("margin-top", "3.75px");
  const codeBlock = page.locator("pre").filter({ hasText: code });
  await expect(codeBlock.getByText("TypeScript", { exact: true })).toBeVisible();
  await expect(codeBlock).toHaveCSS("padding", "34px 18px 16px");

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
  expect(Math.abs(barBox.y - 33)).toBeLessThanOrEqual(2);
  expect(barBox.x >= titleBox.x + titleBox.width || barBox.y >= titleBox.y + titleBox.height).toBe(true);

  await page.getByRole("button", { name: labels.DocCopyCode }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(code);
  await actions.press("Enter");
  await page.getByRole("menuitem", { name: labels.DeleteEllipsis }).press("Enter");
  const cancel = page.getByRole("button", { name: labels.Cancel, exact: true });
  await expect(cancel).toBeFocused();
  await expect(cancel).toHaveCSS("outline-width", "2px");
  await expect(cancel).toHaveCSS("outline-offset", "1px");
  await expect(cancel).toHaveCSS("outline-color", "rgb(112, 112, 121)");
});

for (const [theme, muted, foreground] of [
  ["light", "rgb(99, 99, 107)", "rgb(28, 28, 33)"],
  ["dark", "rgb(156, 156, 166)", "rgb(237, 237, 241)"],
] as const) {
  test(`renders Library and quick-open icons with their ${theme} roles`, async ({ page, request }) => {
    await page.emulateMedia({ colorScheme: theme });
    const folder = uniq("Release planning");
    await seed(request, "POST", "files/apply-patch", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /${folder}\n*** End Patch\n`, "text/plain");
    await openDocument(page, request);

    const tree = page.getByRole("tree", { name: labels.ShellLibrary });
    const selected = tree.getByRole("treeitem", { selected: true }).getByRole("button", { name: /^Design handbook/ }).locator("svg");
    const unselected = tree.getByRole("treeitem", { name: folder, exact: true }).getByRole("button", { name: folder, exact: true }).locator("svg");
    const expand = tree.getByRole("button", { name: `${labels.Expand} ${folder}` }).locator("svg");
    const add = page.getByRole("button", { name: labels.New, exact: true });
    await add.hover();
    const plus = add.locator("svg");
    const settingsIcon = page.getByRole("button", { name: labels.ShellSettings, exact: true }).locator("svg");
    const search = page.getByRole("button", { name: searchLabel }).locator("svg");
    const more = pageHeader(page).getByRole("button", { name: labels.ShellPageActions, exact: true }).locator("svg");
    for (const icon of [selected, unselected, expand, plus, settingsIcon, search, more]) await expect(icon).toHaveCSS("stroke-width", "1.75px");
    for (const icon of [selected, unselected, plus, settingsIcon]) await expect(icon).toHaveCSS("color", muted);
    for (const icon of [expand, plus]) {
      await expect(icon).toHaveCSS("width", "14px");
      await expect(icon).toHaveCSS("height", "14px");
    }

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
  for (const icon of [bar.locator("svg.lucide-chevron-down"), bar.getByRole("button", { name: labels.DocInlineCode }).locator("svg.lucide-code"), bar.getByRole("button", { name: labels.DocLinkURL }).locator("svg.lucide-link")]) {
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
