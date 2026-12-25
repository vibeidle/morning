import { expect, test, type Locator, type Page } from "@playwright/test";
import { workspaceChinese, workspaceEnglish } from "../src/locales/workspace";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { requestID } from "./request-id";

const key = process.env.E2E_ADMIN_KEY!;
const shots = process.env.R955_SHOTS;
const handbook = `${await readFile(new URL("../testdata/design-handbook.md", import.meta.url), "utf8")}\n<details><summary>More</summary>\n\nHidden\n\n</details>\n\nA note[^1].\n\n[^1]: Kept as written.\n`;

async function seedLibrary(page: Page) {
  expect((await page.request.put("/api/v1/morning", { data: { name: "Studio Mac" } })).ok()).toBe(true);
  const folder = await page.request.post("/api/v1/workspace/files/apply-patch", {
    headers: { "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: /Projects\n*** End Patch\n`,
  });
  expect((await folder.json()).data.status).toBe("committed");
  for (const name of ["People", "Tasks", "Customers"]) {
    const table = await page.request.post("/api/v1/workspace/tables", {
      data: { requestID: requestID(), path: `/Projects/${name}.data`, name, fields: [{ name: "Name", kind: "text", primary: true }] },
    });
    expect((await table.json()).data.status).toBe("committed");
  }
}

async function createDocument(page: Page, path: string, content: string) {
  const response = await page.request.put("/api/v1/workspace/files", {
    data: { requestID: requestID(), path, content, ifNoneMatch: "*" },
  });
  const body = await response.json();
  expect(response.ok(), JSON.stringify(body)).toBe(true);
  expect(body.data.status).toBe("committed");
  return { id: body.data.items[0].nodeID as string, content };
}

async function readDocument(page: Page, nodeID: string) {
  const response = await page.request.get("/api/v1/workspace/files", { params: { nodeID } });
  expect(response.ok()).toBe(true);
  return (await response.json()).data as { id: string; path: string; etag: string; content: string };
}

async function editFirstCodeLine(page: Page, code: Locator) {
  await code.scrollIntoViewIfNeeded();
  const point = await code.evaluate(element => {
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const index = node.textContent?.indexOf(";") ?? -1;
      if (index < 0) continue;
      const range = document.createRange();
      range.setStart(node, index);
      range.setEnd(node, index + 1);
      const rect = range.getBoundingClientRect();
      return { x: rect.right - 0.1, y: rect.top + rect.height / 2 };
    }
    throw new Error("Missing semicolon in the code fixture");
  });
  await page.mouse.click(point.x, point.y);
  await page.keyboard.insertText("Z");
}

test.beforeEach(async ({ page, baseURL }) => {
  await page.route("**/*", route => new URL(route.request().url()).origin === baseURL ? route.fallback() : route.abort());
  expect((await page.request.post("/api/v1/login", { data: { key } })).ok()).toBe(true);
});

test("opening the handbook is read-only at six target sizes and themes", async ({ page }) => {
  if (shots) await mkdir(shots, { recursive: true });
  await seedLibrary(page);
  const doc = await createDocument(page, "/Projects/Design handbook.md", handbook);
  const before = await readDocument(page, doc.id);
  const writes: string[] = [];
  page.on("request", request => {
    if (request.method() === "PUT" && new URL(request.url()).pathname === "/api/v1/workspace/files") writes.push(request.url());
  });
  await page.goto("/workspace");
  const tree = page.getByRole("tree", { name: "资料" });
  await tree.getByRole("treeitem", { name: "Projects", exact: true }).press("ArrowRight");
  await tree.getByRole("button", { name: "Design handbook", exact: true }).click();
  await expect(page.getByRole("textbox").first()).toHaveAttribute("contenteditable", "true");
  const geometry = [];
  for (const [width, height] of [[1440, 900], [1024, 768], [640, 480]]) {
    for (const theme of ["light", "dark"]) {
      await page.setViewportSize({ width, height });
      await page.evaluate(value => localStorage.setItem("morning-theme", value), theme);
      await page.reload();
      await expect(page.getByRole("textbox").first()).toHaveAttribute("contenteditable", "true");
      const title = page.getByRole("heading", { name: "Design handbook", exact: true }).first();
      const box = await title.boundingBox();
      const paragraph = page.locator(".ProseMirror p").first();
      expect(box?.y).toBeGreaterThanOrEqual(0);
      expect((box?.y ?? 0) + (box?.height ?? 0)).toBeLessThanOrEqual(44);
      await expect(title).toHaveCSS("font-size", "13px");
      await expect(paragraph).toHaveCSS("font-size", "16px");
      geometry.push({ width, height, theme, title: box, paragraph: await paragraph.boundingBox() });
      if (shots) await page.screenshot({ path: join(shots, `after-handbook-${width}x${height}-${theme}.png`) });
    }
  }
  if (shots) await writeFile(join(shots, "after-geometry.json"), JSON.stringify(geometry, null, 2));
  await page.waitForTimeout(3000);
  await page.goto("/");
  expect(writes).toEqual([]);
  expect((await readDocument(page, doc.id)).etag).toBe(before.etag);
  await page.addInitScript(() => Object.defineProperty(navigator, "languages", {
    get: () => [sessionStorage.getItem("fixture-locale") ?? "zh-CN"], configurable: true,
  }));
  for (const [language, source, visual, saved] of [
    ["zh-CN", "查看 Markdown 源码", "可视化编辑器", "已保存"],
    ["en-US", "View Markdown source", "Visual editor", "Saved"],
  ]) {
    await page.evaluate(locale => sessionStorage.setItem("fixture-locale", locale), language);
    await page.goto(`/workspace?nodeID=${doc.id}`);
    await expect(page.getByText(saved, { exact: true })).toBeVisible();
    await page.getByRole("button", { name: (language === "zh-CN" ? workspaceChinese : workspaceEnglish).ShellPageActions, exact: true }).click();
    await page.getByRole("menuitem", { name: source }).click();
    expect(await page.locator("textarea").inputValue()).toBe(handbook);
    await page.getByRole("button", { name: (language === "zh-CN" ? workspaceChinese : workspaceEnglish).ShellPageActions, exact: true }).click();
    await page.getByRole("menuitem", { name: visual }).click();
    await expect(page.locator(".ProseMirror")).toBeVisible();
  }
  expect(writes).toEqual([]);
});

test("a real keyboard edit autosaves while preserving the handbook constructs", async ({ page }) => {
  const doc = await createDocument(page, "/Handbook edit.md", handbook);
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.locator("[contenteditable=true]");
  await expect(editor).toBeVisible();
  const paragraph = editor.locator("p").first();
  const end = await paragraph.evaluate(element => {
    const text = element.firstChild!;
    const range = document.createRange();
    range.setStart(text, text.textContent!.length);
    range.setEnd(text, text.textContent!.length);
    const rect = range.getBoundingClientRect();
    return { x: rect.right, y: rect.top + rect.height / 2 };
  });
  await page.mouse.click(end.x, end.y);
  await page.keyboard.press("End");
  await page.keyboard.type(" Dune");
  await expect(page.locator("[aria-live=polite]").first()).toHaveText("正在保存…");
  await expect(page.locator("[aria-live=polite]").first()).toHaveText("已保存", { timeout: 5000 });
  const result = await readDocument(page, doc.id);
  expect(result.content).toContain("long enough to scroll. Dune");
  expect(result.content).toContain("<details><summary>More</summary>");
  expect(result.content).toContain("[^1]: Kept as written.");
  const normalize = (content: string) => content.split("\n").map(line => line.startsWith("|")
    ? line.split("|").map(cell => cell.trim().replace(/^(:?)-+(:?)$/, "$1-$2")).join("|") : line).join("\n");
  expect(normalize(result.content.replace("scroll. Dune", "scroll."))).toBe(normalize(handbook));
});

test("labelled code uses the Library syntax colours; other fences stay plain", async ({ page }) => {
  const samples = [
    ["ts", 'type CellState = string | "idle"; // status', "type", "CellState", '"idle"', "// status"],
    ["js", 'const state = "idle"; // status', "const", null, '"idle"', "// status"],
    ["json", '{"state": "idle", "ready": true}', "true", null, '"idle"', null],
    ["go", 'var state string = "idle" // status', "var", "string", '"idle"', "// status"],
    ["bash", 'if [ "$state" = "idle" ]; then echo ready; fi # status', "if", null, '"idle"', "# status"],
    ["python", 'def state() -> str: return "idle" # status', "def", "str", '"idle"', "# status"],
    ["sql", "SELECT CAST(state AS VARCHAR(20)) WHERE state = 'idle' -- status", "SELECT", "VARCHAR", "'idle'", "-- status"],
    ["css", '.row { content: "idle"; } /* status */', null, null, '"idle"', "/* status */"],
    ["html", '<div title="idle"><!-- status -->', "div", null, '"idle"', "<!-- status -->"],
    ["yaml", 'state: "idle" # status', null, null, '"idle"', "# status"],
    ["", 'const state = "idle"; // status'],
    ["unregistered", 'const state = "idle"; // status'],
  ] as const;
  const doc = await createDocument(page, "/Syntax colours.md", samples.map(([language, text]) => `\`\`\`${language}\n${text}\n\`\`\``).join("\n\n") + "\n");
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const blocks = page.getByRole("textbox", { name: "文档可视编辑器" }).locator("pre code");
  for (const [theme, colors] of [
    ["light", ["rgb(161, 66, 196)", "rgb(47, 107, 214)", "rgb(47, 125, 79)", "rgb(133, 133, 141)"]],
    ["dark", ["rgb(210, 154, 240)", "rgb(143, 183, 245)", "rgb(143, 211, 167)", "rgb(133, 133, 143)"]],
  ] as const) {
    await page.evaluate(value => localStorage.setItem("morning-theme", value), theme);
    await page.reload();
    await expect(blocks).toHaveCount(samples.length);
    for (const [index, [language, text, ...tokens]] of samples.entries()) {
      const block = blocks.nth(index);
      expect(await block.textContent(), language).toBe(text);
      if (!tokens.length) {
        expect(await block.evaluate(code => [...new Set([code, ...code.querySelectorAll("*")].map(node => getComputedStyle(node).color))])).toEqual([
          theme === "dark" ? "rgb(237, 237, 241)" : "rgb(28, 28, 33)",
        ]);
      }
      for (const [tokenIndex, token] of tokens.entries()) {
        if (token) await expect(block.getByText(token, { exact: true }), `${language}: ${token} in ${theme}`).toHaveCSS("color", colors[tokenIndex]);
      }
    }
  }
});

test("editing a coloured fence saves exact code and fence bytes through the API", async ({ page }) => {
  const content = '  const state = "<draft> & 中文";';
  const added = " // updated";
  const fence = (language: string, body: string) => `\`\`\`${language}\n${body}\n\`\`\`\n`;
  const saved: string[] = [];
  for (const language of ["TS", "unregistered"]) {
    const doc = await createDocument(page, `/Code ${language}.md`, fence(language, content));
    await page.goto(`/workspace?nodeID=${doc.id}`);
    const code = page.getByRole("textbox", { name: "文档可视编辑器" }).locator("pre code");
    await expect(code).toBeVisible();
    expect(await code.textContent()).toBe(content);
    await code.click();
    await page.keyboard.press("End");
    await page.keyboard.insertText(added);
    expect(await code.textContent()).toBe(content + added);
    await expect(page.getByText("已保存", { exact: true })).toBeVisible();
    const result = await readDocument(page, doc.id);
    expect(result.content).toBe(fence(language, content + added));
    saved.push(result.content.replace(`\`\`\`${language}`, "```LANG"));
    await page.reload();
    await expect(code).toBeVisible();
    expect(await code.textContent()).toBe(content + added);
    if (language === "TS") await expect(code.getByText(added.trim(), { exact: true })).toHaveCSS("color", "rgb(133, 133, 141)");
  }
  expect(saved[0]).toBe(saved[1]);
});

for (const [name, content] of [
  ["CRLF with extra info", '~~~~TS  title="review"\r\nconst key = "idle";\r\n// next\r\n~~~~~\r\n'],
  ["Indented fence", '  ~~~~TS  title="review"\n  const key = "idle";\n   ~~~~~  \n'],
  ["Indented closing line", '~~~~TS  title="review"\nconst key = "idle";\n  ~~~~~  \n'],
  ["Unclosed final block", '~~~~TS  title="review"\nconst key = "idle";\n'],
  ["Normal fence with extra info", '~~~~TS  title="review"\nconst key = "idle";\n~~~~\n'],
  ["Longer closing fence with extra info", '~~~~TS  title="review"\nconst key = "idle";\n~~~~~\n'],
  ["Blockquote fence with extra info", '> ~~~~TS  title="review"\n> const key = "idle";\n> ~~~~~\n'],
] as const) {
  test(`${name} stays in source protection without writing`, async ({ page }) => {
    const doc = await createDocument(page, `/${name}.md`, content);
    const before = await readDocument(page, doc.id);
    expect(before.content).toBe(content);
    const writes: string[] = [];
    page.on("request", request => {
      if (request.method() === "PUT" && new URL(request.url()).pathname === "/api/v1/workspace/files") writes.push(request.url());
    });
    await page.goto(`/workspace?nodeID=${doc.id}`);
    const source = page.getByRole("textbox", { name: "文档", exact: true });
    const visual = page.getByRole("textbox", { name: "文档可视编辑器" });
    await expect(source.or(visual)).toBeVisible();
    await expect(page.getByRole("status")).toContainText("这篇文档包含可视编辑器无法无损保存的内容");
    await expect(visual).toHaveCount(0);
    await expect(source).toHaveValue(content.replaceAll("\r\n", "\n"));
    await page.reload();
    await expect(source).toBeVisible();
    expect(await readDocument(page, doc.id)).toEqual(before);
    expect(writes).toEqual([]);
  });
}

for (const [name, content, expected] of [
  ["Longer closing fence", '```TS\nconst key = "idle";\n````\n', '```TS\nconst key = "idle";Z\n```\n'],
  ["Blockquote fence", '> ```TS\n> const key = "idle";\n> ```\n', '> ```TS\n> const key = "idle";Z\n> ```\n'],
] as const) {
  test(`${name} saves the same bytes as the uncoloured editor`, async ({ page }) => {
    const doc = await createDocument(page, `/${name}.md`, content);
    await page.goto(`/workspace?nodeID=${doc.id}`);
    const code = page.getByRole("textbox", { name: "文档可视编辑器" }).locator("pre code");
    await expect(code).toBeVisible();
    await editFirstCodeLine(page, code);
    await expect.poll(async () => (await readDocument(page, doc.id)).content).toBe(expected);
    await page.reload();
    await expect(code).toHaveText('const key = "idle";Z');
  });
}

for (const theme of ["light", "dark"]) {
  test(`CRLF code stays plain on open in ${theme} and edits save the same bytes as main`, async ({ page }) => {
    const content = '```TS\r\n// first\r\nconst key = "idle";\r\n// next\r\n```\r\n';
    const expected = '```TS\n// first\nconst key = "idZle";\n// next\n```\r\n';
    const doc = await createDocument(page, `/CRLF ${theme}.md`, content);
    expect((await readDocument(page, doc.id)).content).toBe(content);
    await page.addInitScript(value => localStorage.setItem("morning-theme", value), theme);
    await page.goto(`/workspace?nodeID=${doc.id}`);
    const editor = page.getByRole("textbox", { name: "文档可视编辑器" });
    const code = editor.locator("pre code");
    await expect(code).toBeVisible();
    const colourClasses = await editor.locator(".document-code-highlighted, .document-code-keyword, .document-code-type, .document-code-string, .document-code-comment").count();
    await code.scrollIntoViewIfNeeded();
    const point = await code.evaluate(element => {
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const index = node.textContent?.indexOf('"idle"') ?? -1;
        if (index < 0) continue;
        const range = document.createRange();
        range.setStart(node, index + 2);
        range.setEnd(node, index + 3);
        const rect = range.getBoundingClientRect();
        return { x: rect.right - 0.1, y: rect.top + rect.height / 2 };
      }
      throw new Error("Missing string in the code fixture");
    });
    await page.mouse.click(point.x, point.y);
    await page.keyboard.type("Z");
    await expect.poll(async () => (await readDocument(page, doc.id)).content).toBe(expected);
    expect(colourClasses).toBe(0);
    await page.reload();
    await expect(code).toBeVisible();
    expect(await code.textContent()).toBe('// first\nconst key = "idZle";\n// next');
  });
}

test("front matter opens unchanged in Markdown source and does not write", async ({ page }) => {
  const content = "---\ntitle: x\n---\n\n# Doc";
  const doc = await createDocument(page, "/Front matter.md", content);
  const writes: string[] = [];
  page.on("request", request => request.method() === "PUT" && writes.push(request.url()));
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const source = page.getByRole("textbox", { name: "文档" });
  await expect(source).toBeVisible();
  expect(await source.inputValue()).toBe(content);
  await expect(page.getByRole("status")).toContainText("这篇文档包含可视编辑器无法无损保存的内容");
  expect(writes).toEqual([]);
});

test("slash heading selection saves a heading instead of slash text", async ({ page }) => {
  const doc = await createDocument(page, "/Slash menu.md", "");
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.locator("[contenteditable=true]");
  await editor.click();
  await page.keyboard.type("/head");
  await expect(page.getByRole("menuitem", { name: "二级标题" })).toBeVisible();
  await page.keyboard.press("ArrowDown");
  if (shots) await page.screenshot({ path: join(shots, "slash-heading.png") });
  await page.keyboard.press("Enter");
  expect(await editor.getByRole("heading").evaluate(heading => heading.tagName)).toBe("H2");
  await expect(page.locator("[aria-live=polite]").first()).toHaveText("已保存", { timeout: 5000 });
  const result = await readDocument(page, doc.id);
  expect(result.content).toMatch(/^##\s*$/);
  expect(result.content).not.toContain("/head");
});

test("selected text formatting survives a save and reload", async ({ page }) => {
  const doc = await createDocument(page, "/Format selection.md", "reliable text\n\nHeading candidate\n\nshortcut\n");
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.getByRole("textbox", { name: "文档可视编辑器" });
  const toolbar = page.getByRole("toolbar", { name: "格式工具栏" });
  await editor.getByText("reliable text", { exact: true }).dblclick({ position: { x: 20, y: 12 } });
  await expect(toolbar).toBeVisible();
  await toolbar.getByRole("button", { name: "粗体" }).click();
  await expect(editor.locator("strong").first()).toHaveText("reliable");
  const heading = editor.getByText("Heading candidate", { exact: true });
  await heading.click({ position: { x: 1, y: 12 } });
  await page.keyboard.press("Shift+ArrowRight");
  await expect(toolbar).toBeVisible();
  await toolbar.getByRole("combobox").selectOption({ label: "二级标题" });
  await expect(editor.getByRole("heading", { level: 2 })).toHaveText("Heading candidate");
  await editor.getByText("shortcut", { exact: true }).dblclick({ position: { x: 20, y: 12 } });
  await page.keyboard.press(process.platform === "darwin" ? "Meta+b" : "Control+b");
  await expect(editor.locator("strong").last()).toHaveText("shortcut");
  await expect(page.getByText("已保存", { exact: true })).toBeVisible();
  expect((await readDocument(page, doc.id)).content).toBe("**reliable** text\n\n## Heading candidate\n\n**shortcut**\n");
  await page.reload();
  await expect(editor.locator("strong")).toHaveText(["reliable", "shortcut"]);
  await expect(editor.getByRole("heading", { level: 2 })).toHaveText("Heading candidate");
});

test("slash list and table actions persist exact Markdown and render on reload", async ({ page }) => {
  const doc = await createDocument(page, "/Slash inserts.md", "");
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.getByRole("textbox", { name: "文档可视编辑器" });
  const menu = page.getByRole("menu", { name: "基础块" });
  await editor.click();
  await page.keyboard.type("/list");
  await expect(menu.getByRole("menuitem", { name: "无序列表" })).toBeVisible();
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("Enter");
  await page.keyboard.type("inserted item");
  await expect(editor.getByRole("listitem")).toHaveText("inserted item");
  await page.keyboard.press("Enter");
  await page.keyboard.type("/table");
  await expect(menu.getByRole("menuitem", { name: "表格" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await expect(editor).toContainText("/table");
  await page.keyboard.press("Backspace");
  await page.keyboard.type("e");
  await expect(menu.getByRole("menuitem", { name: "表格" })).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(editor.getByRole("table")).toBeVisible();
  await page.keyboard.type("Plan");
  await expect(editor.getByRole("columnheader").first()).toHaveText("Plan");
  await expect(page.getByText("已保存", { exact: true })).toBeVisible();
  const expected = "- inserted item\n\n| Plan |    |    |\n| :--- | :- | :- |\n|      |    |    |\n|      |    |    |\n";
  expect((await readDocument(page, doc.id)).content).toBe(expected);
  await page.reload();
  await expect(editor.getByRole("listitem")).toHaveText("inserted item");
  await expect(editor.getByRole("columnheader").first()).toHaveText("Plan");
  expect((await readDocument(page, doc.id)).content).toBe(expected);
});

test("a failed save keeps the draft and asks before leaving", async ({ page }) => {
  const doc = await createDocument(page, "/Offline.md", "Original.");
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.locator("[contenteditable=true]");
  await expect(editor.locator("p")).toHaveText("Original.");
  await page.route("**/api/v1/workspace/files", route => route.request().method() === "PUT" ? route.abort("failed") : route.continue());
  await editor.locator("p").click();
  await page.keyboard.press("End");
  await page.keyboard.type(" x");
  await expect(page.locator("[aria-live=polite]").first()).toHaveText("未保存 · 重试", { timeout: 5000 });
  await expect(page.getByRole("region", { name: workspaceChinese.ShellPageHeader, exact: true }).getByRole("button", { name: "未保存 · 重试" })).toBeEnabled();
  await expect(editor).toContainText("Original. x");
  let prompted = false;
  page.once("dialog", async dialog => {
    prompted = dialog.type() === "beforeunload";
    await dialog.accept();
  });
  await page.goto("/");
  expect(prompted).toBe(true);
});

test("a competing write pauses autosave on an ETag conflict", async ({ page }) => {
  const doc = await createDocument(page, "/Conflict.md", "Original paragraph.");
  const original = await readDocument(page, doc.id);
  await page.goto(`/workspace?nodeID=${doc.id}`);
  await expect(page.locator("[contenteditable=true] p")).toHaveText("Original paragraph.");
  const other = await page.request.put("/api/v1/workspace/files", {
    data: { requestID: requestID(), ref: { nodeID: doc.id, admissionPath: original.path }, content: "Other client saved.", ifMatch: original.etag },
  });
  expect(other.ok()).toBe(true);
  const editor = page.locator("[contenteditable=true]");
  await editor.locator("p").click();
  await page.keyboard.press("End");
  await page.keyboard.type(" y");
  await expect(page.locator("[aria-live=polite]").first()).toHaveText(/^未保存/);
  expect(await page.getByRole("alert").filter({ hasText: "这篇文档已在别处修改。" }).count()).toBe(1);
  await expect(page.getByRole("button", { name: "载入最新" })).toBeVisible();
  await page.keyboard.type("z");
  await page.keyboard.press("ControlOrMeta+s");
  expect((await readDocument(page, doc.id)).content).toBe("Other client saved.");
  page.once("dialog", async dialog => { expect(dialog.message()).toBe("你的修改会丢失。"); await dialog.dismiss(); });
  await page.getByRole("button", { name: "载入最新" }).click();
  await expect(editor).toContainText("yz");
  let releaseRead!: () => void;
  const held = new Promise<void>(resolve => { releaseRead = resolve; });
  await page.route(url => url.pathname === "/api/v1/workspace/files" && url.searchParams.get("nodeID") === doc.id,
    async route => { await held; await route.fallback(); }, { times: 1 });
  const pendingRead = page.waitForRequest(request => request.method() === "GET" && new URL(request.url()).searchParams.get("nodeID") === doc.id);
  const loadLatest = page.getByRole("button", { name: "载入最新" });
  page.once("dialog", async dialog => { await dialog.accept(); });
  await loadLatest.click();
  await pendingRead;
  await editor.locator("p").click();
  await page.keyboard.press("End");
  await page.keyboard.type(" NEW");
  releaseRead();
  await expect(editor.locator("p")).toHaveText("Original paragraph. yz NEW");
  await expect(loadLatest).toBeEnabled();
  page.once("dialog", async dialog => { await dialog.accept(); });
  await loadLatest.click();
  await expect(editor.locator("p")).toHaveText("Other client saved.");
  expect((await readDocument(page, doc.id)).content).toBe("Other client saved.");
});

test("keyboard input rules build Markdown blocks", async ({ page }) => {
  for (const [index, [text, selector]] of [["# ", "h1"], ["- ", "ul"], ["1. ", "ol"], ["[] ", "input[type=checkbox]"], ["> ", "blockquote"], ["```", "pre"], ["---", "hr"]].entries()) {
    const doc = await createDocument(page, `/Input rule ${index}.md`, "");
    await page.goto(`/workspace?nodeID=${doc.id}`);
    const editor = page.locator(".ProseMirror");
    await editor.press("Home");
    await page.keyboard.type(text);
    expect(await editor.locator(selector).count(), text).toBe(1);
    await page.keyboard.press("ControlOrMeta+s");
    await expect(page.locator("[aria-live=polite]").first()).toHaveText("已保存");
  }
});

test("leaving for another app page flushes a draft before the debounce", async ({ page }) => {
  const doc = await createDocument(page, "/Leave document.md", "Draft paragraph.");
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.locator(".ProseMirror p");
  await editor.click();
  await page.keyboard.press("End");
  await page.keyboard.type(" x");
  await page.getByRole("link", { name: "聊天", exact: true }).click();
  await expect(page).toHaveURL(/\/assistant$/);
  expect((await readDocument(page, doc.id)).content).toBe("Draft paragraph. x");
});

test("English slash menu and format bar label code as Code while Chinese keeps 代码块", async ({ page }) => {
  const doc = await createDocument(page, "/Code label check.md", "Select this word\n");
  await page.goto("/workspace");
  await page.evaluate(() => localStorage.setItem("morning-locale", "en"));
  await page.goto(`/workspace?nodeID=${doc.id}`);
  const editor = page.getByRole("textbox", { name: "Visual document editor" });
  await expect(editor).toBeVisible();

  await editor.getByText("Select this word", { exact: true }).dblclick({ position: { x: 20, y: 12 } });
  const toolbar = page.getByRole("toolbar", { name: "Formatting" });
  await expect(toolbar).toBeVisible();
  await expect(toolbar.getByRole("button", { name: "Code", exact: true })).toBeVisible();
  await expect(toolbar.getByRole("button", { name: "Code block" })).toHaveCount(0);

  await editor.locator("p").first().click();
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  await page.keyboard.type("/");
  const menu = page.getByRole("menu", { name: "Basic blocks" });
  await expect(menu).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "Code", exact: true })).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "Code block" })).toHaveCount(0);
  await page.keyboard.press("Escape");

  await page.evaluate(() => localStorage.setItem("morning-locale", "zh-Hans"));
  await page.reload();
  const zhEditor = page.getByRole("textbox", { name: "文档可视编辑器" });
  await expect(zhEditor).toBeVisible();
  await zhEditor.locator("p").first().click();
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  await page.keyboard.type("/");
  const zhMenu = page.getByRole("menu", { name: "基础块" });
  await expect(zhMenu.getByRole("menuitem", { name: "代码块", exact: true })).toBeVisible();
});
