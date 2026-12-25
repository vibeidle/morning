import { expect, test, type Page } from "@playwright/test";
import { workspaceEnglish as labels } from "../src/locales/workspace";
import { randomUUID } from "node:crypto";
import { mkdir, readFile, stat, truncate, writeFile } from "node:fs/promises";
import { join } from "node:path";

test.use({ locale: "en-US" });
const fixtures = join(process.env.MORNING_HOME!, "document-file-fixtures");
const pdfName = "Q4 review.pdf";
const original = "Design notes and references.\n";
function requestID() {
  const time = Date.now().toString(16).padStart(12, "0");
  const tail = randomUUID().slice(15);
  return `${time.slice(0, 8)}-${time.slice(8)}-7${tail}`;
}

test.beforeAll(async ({ browser }) => {
  await mkdir(fixtures, { recursive: true });
  const page = await browser.newPage();
  try {
    await page.setContent("<h1>Q4 review</h1><p>Design handbook. Synthetic preview fixture.</p>");
    const bytes = await page.pdf();
    const pdf = bytes.toString("latin1");
    const xref = pdf.lastIndexOf("\nxref\n") + 1;
    expect(xref).toBeGreaterThan(0);
    let padding = 2_516_582 - bytes.length;
    padding -= String(xref + padding).length - String(xref).length;
    await writeFile(join(fixtures, pdfName), Buffer.from(pdf.slice(0, xref) + "%" + "x".repeat(padding - 2) + "\n" +
      pdf.slice(xref).replace(/(startxref\s+)\d+/, (_, prefix) => prefix + (xref + padding)), "latin1"));
    await page.setContent('<div style="width:320px;height:120px;background:#2f6bd6;color:white;padding:10px;font:24px sans-serif">Synthetic roadmap</div>');
    await page.locator("div").screenshot({ path: join(fixtures, "roadmap.png") });
    const sparse = join(fixtures, "oversize.bin");
    await writeFile(sparse, "");
    await truncate(sparse, 3 * 1024 ** 3);
    const info = await stat(sparse);
    expect(info.size).toBe(3 * 1024 ** 3);
    expect(info.blocks * 512).toBeLessThan(1024 ** 2);
  } finally {
    await page.close();
  }
});

test.beforeEach(async ({ page, baseURL }) => {
  await page.route("**/*", route => {
    const url = new URL(route.request().url());
    return /^https?:$/.test(url.protocol) && url.origin !== baseURL ? route.abort() : route.fallback();
  });
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

async function createDocument(page: Page, name: string, content = original) {
  const response = await page.request.put("/api/v1/workspace/files", {
    data: { requestID: requestID(), path: `/${name}.md`, content, ifNoneMatch: "*" },
  });
  const result = await response.json();
  expect(result.data.status, JSON.stringify(result)).toBe("committed");
  return result.data.items[0].nodeID as string;
}

async function readDocument(page: Page, nodeID: string) {
  const response = await page.request.get("/api/v1/workspace/files", { params: { nodeID } });
  expect(response.ok()).toBe(true);
  return (await response.json()).data as { content: string; etag: string };
}

async function upload(page: Page, name: string, mimeType: string, marker?: string | Buffer) {
  const response = await page.request.post("/api/v1/fileaction/upload", { multipart: { file: {
    name, mimeType, buffer: marker === undefined ? await readFile(join(fixtures, name)) : typeof marker === "string" ? Buffer.from(marker) : marker,
  } } });
  const result = await response.json();
  expect(response.ok(), JSON.stringify(result)).toBe(true);
  return result.data as { id: string; ref: string; name: string };
}

const markdownFile = (file: { ref: string; name: string }) => `[${file.name}](${file.ref}/${encodeURIComponent(file.name)})`;
const markdownImage = (file: { ref: string; name: string }) => `!${markdownFile(file)}`;
const docURL = (id: string) => `/workspace?nodeID=${id}`;
function playableWAV() {
  const bytes = Buffer.alloc(52);
  bytes.write("RIFF", 0); bytes.writeUInt32LE(44, 4); bytes.write("WAVEfmt ", 8); bytes.writeUInt32LE(16, 16);
  bytes.writeUInt16LE(1, 20); bytes.writeUInt16LE(1, 22); bytes.writeUInt32LE(8000, 24); bytes.writeUInt32LE(8000, 28);
  bytes.writeUInt16LE(1, 32); bytes.writeUInt16LE(8, 34); bytes.write("data", 36); bytes.writeUInt32LE(8, 40);
  return bytes;
}

async function openDocument(page: Page, id: string) {
  await page.goto(docURL(id));
  const editor = page.locator(".ProseMirror");
  await expect(editor).toBeVisible();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();
  return editor;
}

async function handFile(page: Page, file: string, method: "drop" | "paste") {
  await page.evaluate(() => {
    const input = document.createElement("input");
    input.type = "file";
    input.id = "handoff-fixture";
    input.hidden = true;
    document.body.append(input);
  });
  await page.locator("#handoff-fixture").setInputFiles(join(fixtures, file));
  await page.locator(".ProseMirror").evaluate((editor, action) => {
    const input = document.querySelector<HTMLInputElement>("#handoff-fixture")!;
    const transfer = new DataTransfer();
    transfer.items.add(input.files![0]);
    const box = editor.getBoundingClientRect();
    const event = action === "drop" ? new DragEvent("drop", { dataTransfer: transfer, bubbles: true, cancelable: true, clientX: box.left + 10, clientY: box.bottom - 4 })
      : new ClipboardEvent("paste", { clipboardData: transfer, bubbles: true, cancelable: true });
    editor.dispatchEvent(event);
    input.remove();
  }, method);
}

function writesToDocument(page: Page) {
  const writes: string[] = [];
  page.on("request", request => {
    if (request.method() === "PUT" && new URL(request.url()).pathname === "/api/v1/workspace/files") writes.push(request.postData() ?? "");
  });
  return writes;
}

test("dropping a PDF replaces its uploading card with a standalone media link and no Library node", async ({ page }) => {
  const id = await createDocument(page, "Design handbook upload");
  const editor = await openDocument(page, id);
  await editor.press("End");
  let release!: () => void;
  const pause = new Promise<void>(resolve => { release = resolve; });
  await page.route("**/api/v1/fileaction/upload", async route => { await pause; await route.continue(); }, { times: 1 });
  try {
    await handFile(page, pdfName, "drop");
    await expect(page.getByRole("progressbar", { name: `Uploading… ${pdfName}` })).toBeVisible();
    expect((await readDocument(page, id)).content).toBe(original);
  } finally { release(); }
  await expect(page.locator("[data-document-file]")).toContainText("PDF · 2.4 MB");
  await expect(page.locator("[data-document-file]")).toContainText(pdfName);
  await expect.poll(async () => (await readDocument(page, id)).content.trimEnd()).toMatch(/^Design notes and references\.\n\n\[Q4 review\.pdf\]\(media:\/\/file_[0-9a-z]{26}\/Q4%20review\.pdf\)$/);
  await expect(page.getByRole("tree").getByText(pdfName, { exact: true })).toHaveCount(0);
});

test("an in-flight upload survives an external save and title re-read", async ({ page }) => {
  const name = `Design handbook in-flight ${requestID().slice(-6)}`;
  const renamed = `Design handbook renamed ${requestID().slice(-6)}`;
  const id = await createDocument(page, name);
  const editor = await openDocument(page, id);
  await editor.press("End");
  let release!: () => void;
  const pause = new Promise<void>(resolve => { release = resolve; });
  await page.route("**/api/v1/fileaction/upload", async route => { await pause; await route.continue(); }, { times: 1 });
  await handFile(page, pdfName, "drop");
  await expect(page.getByRole("progressbar", { name: `Uploading… ${pdfName}` })).toBeVisible();
  const before = await readDocument(page, id);
  const changed = await page.request.put("/api/v1/workspace/files", { data: {
    requestID: requestID(), ref: { nodeID: id }, ifMatch: before.etag, content: "External text is retained.\n",
  } });
  expect((await changed.json()).data.status).toBe("committed");
  await page.locator("h1 button").click();
  const title = page.locator("h1 input");
  await title.fill(`${renamed}.md`);
  const reread = page.waitForResponse(response => response.request().method() === "GET" && new URL(response.url()).pathname === "/api/v1/workspace/files" && new URL(response.url()).searchParams.get("nodeID") === id);
  await title.press("Enter");
  expect((await (await reread).json()).data.content).toBe("External text is retained.\n");
  await expect(page.getByRole("heading", { name: renamed })).toBeVisible();
  await expect(editor).toContainText("External text is retained.");
  await expect(page.getByRole("progressbar", { name: `Uploading… ${pdfName}` })).toBeVisible();
  release();
  await expect.poll(async () => (await readDocument(page, id)).content).toContain("External text is retained.");
  await expect.poll(async () => (await readDocument(page, id)).content.match(/media:\/\/file_[^\s)]+/g) ?? []).toHaveLength(1);
  expect((await readDocument(page, id)).content).toMatch(/External text is retained\.\n\n\[Q4 review\.pdf\]\(media:\/\/file_/);
});

test("expanding a local PDF embeds it without triggering a download", async ({ page }) => {
  const pdf = await upload(page, pdfName, "application/pdf");
  const downloads: string[] = [];
  page.on("download", download => downloads.push(download.suggestedFilename()));
  const id = await createDocument(page, "Design handbook PDF", markdownFile(pdf));
  const editor = await openDocument(page, id);
  const card = page.locator("[data-document-file]");
  const iframe = card.locator("iframe");
  const navigation = page.waitForResponse(response => new URL(response.url()).pathname === `/files/${pdf.id}` && response.request().isNavigationRequest());
  await card.getByRole("button", { name: "Preview" }).click();
  expect((await navigation).headers()["content-disposition"]).toMatch(/^inline;/);
  await expect(iframe).toHaveAttribute("src", `/files/${pdf.id}?disposition=inline`);
  await expect(iframe).toBeVisible();
  const preview = await (await iframe.elementHandle()).contentFrame();
  const viewerFrame = () => preview?.childFrames().find(frame => frame.url().startsWith("chrome-extension://"));
  await expect.poll(() => viewerFrame()?.url() ?? "", { message: "Chromium PDF viewer inside the preview iframe" }).toMatch(/^chrome-extension:\/\//);
  const viewer = viewerFrame()!.locator("pdf-viewer");
  await expect(viewer).toBeVisible();
  await expect(viewer).toHaveJSProperty("loadState_", "success");
  expect(downloads).toEqual([]);
  await card.getByRole("button", { name: "Hide preview" }).click();
  await expect(iframe).toHaveCount(0);
  await editor.locator("p").click();
  await page.keyboard.type("Notes after the PDF.");
  await expect.poll(async () => (await readDocument(page, id)).content).toBe(`${markdownFile(pdf)}\n\nNotes after the PDF.`);
});

test("pasting a PNG uploads an inline image instead of embedding base64", async ({ page }) => {
  const id = await createDocument(page, "Design handbook image");
  const editor = await openDocument(page, id);
  await editor.press("End");
  await handFile(page, "roadmap.png", "paste");
  await expect.poll(async () => (await readDocument(page, id)).content).toMatch(/!\[roadmap\.png\]\(media:\/\/file_[0-9a-z]{26}\/roadmap\.png\)/);
  expect((await readDocument(page, id)).content).not.toContain("data:");
  const image = editor.getByRole("img", { name: "roadmap.png" });
  await expect(image).toBeVisible();
  await expect.poll(() => image.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBeGreaterThan(0);
  await editor.getByRole("button", { name: "roadmap.png" }).click();
  await expect(page.getByRole("dialog").getByRole("img", { name: "roadmap.png" })).toBeVisible();
  await page.keyboard.press("Escape");
});

test("inserts an existing image URL without an upload", async ({ page }) => {
  const id = await createDocument(page, "Design handbook linked image");
  await page.route("https://example.invalid/cover.png", async route => route.fulfill({ status: 200, contentType: "image/png", body: await readFile(join(fixtures, "roadmap.png")) }));
  const uploads: string[] = [];
  page.on("request", request => { if (request.url().includes("/api/v1/fileaction/upload")) uploads.push(request.url()); });
  const editor = await openDocument(page, id);
  await editor.click();
  await page.keyboard.press("Enter");
  await page.keyboard.type("/image");
  page.once("dialog", dialog => void dialog.accept("https://example.invalid/cover.png"));
  await page.getByRole("menuitem", { name: "Image URL" }).click();
  await expect.poll(async () => (await readDocument(page, id)).content).toContain("https://example.invalid/cover.png");
  await expect(editor.locator('img[src="https://example.invalid/cover.png"]')).toHaveAttribute("referrerpolicy", "no-referrer");
  expect(uploads).toEqual([]);
});

test("redirected media stays out of native players and offers Open and Download", async ({ page }) => {
  const media = await upload(page, "remote.wav", "audio/wav", playableWAV());
  const id = await createDocument(page, "Design handbook remote audio", markdownFile(media));
  await page.route("https://objects.example.test/playable.wav", route => route.fulfill({ status: 200, contentType: "audio/wav", body: playableWAV() }));
  await page.route(`**/files/${media.id}/**`, async route => {
    if (route.request().method() === "HEAD") return route.continue();
    await route.fulfill({ status: 302, headers: { location: "https://objects.example.test/playable.wav" } });
  });
  const editor = await openDocument(page, id);
  const card = page.locator("[data-document-file]");
  await card.getByRole("button", { name: "Preview" }).click();
  await expect(card.getByRole("link", { name: "Open" })).toBeVisible();
  await expect(card.getByRole("link", { name: "Download" })).toBeVisible();
  await expect(card.locator("audio[src], video[src]")).toHaveCount(0);
  await editor.waitFor();
});

test("deleting the file in Files leaves a named unavailable reference and does not write on open", async ({ page }) => {
  test.slow();
  const pdf = await upload(page, pdfName, "application/pdf", "%PDF-1.4\nSynthetic deleted-file marker");
  const id = await createDocument(page, "Design handbook deleted file", markdownFile(pdf));
  const before = await readDocument(page, id);
  await page.goto("/uploads");
  await page.locator(`tr[data-file-id="${pdf.id}"]`).getByRole("button", { name: `Actions for ${pdfName}` }).click();
  await page.getByRole("menuitem", { name: "Delete…" }).click();
  await page.getByRole("button", { name: "Delete", exact: true }).click();
  await expect.poll(async () => (await page.request.head(`/files/${pdf.id}`)).status()).toBe(404);
  const writes = writesToDocument(page);
  await openDocument(page, id);
  await expect(page.locator(".ProseMirror")).toContainText(`File unavailable · ${pdfName}`);
  await expect(page.locator(".ProseMirror img")).toHaveCount(0);
  await page.goto("/");
  expect(writes).toEqual([]);
  expect(await readDocument(page, id)).toEqual(before);
});

test("dropping a sparse 3 GB file is removable and never uploads or changes Markdown", async ({ page }) => {
  const id = await createDocument(page, "Design handbook oversized file");
  await openDocument(page, id);
  const writes = writesToDocument(page);
  const requests: string[] = [];
  await page.route("**/api/v1/fileaction/upload", route => { requests.push(route.request().url()); return route.abort(); });
  await handFile(page, "oversize.bin", "drop");
  const card = page.locator("[data-document-file]");
  await expect(card).toHaveText(/oversize\.bin.*Too large \(max 2 GB\)/);
  await expect(card.getByRole("button", { name: "Retry" })).toBeVisible();
  await card.getByRole("button", { name: "Remove" }).click();
  await expect(card).toHaveCount(0);
  expect((await readDocument(page, id)).content).toBe(original);
  expect(writes).toEqual([]);
  expect(requests).toEqual([]);
});

test("reopening restores cards and images while source and stored Markdown stay identical", async ({ page }) => {
  const pdf = await upload(page, pdfName, "application/pdf");
  const image = await upload(page, "roadmap.png", "image/png");
  const markdown = `${original}\n${markdownFile(pdf)}\n\n${markdownImage(image)}\n`;
  const id = await createDocument(page, "Design handbook reopen", markdown);
  const before = await readDocument(page, id);
  const writes = writesToDocument(page);
  await openDocument(page, id);
  await page.reload();
  await expect(page.locator("[data-document-file]")).toContainText(pdfName);
  await expect(page.locator(".ProseMirror").getByRole("img", { name: "roadmap.png" })).toBeVisible();
  await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "View Markdown source" }).click();
  expect(await page.locator("textarea").inputValue()).toBe(markdown);
  expect(writes).toEqual([]);
  expect(await readDocument(page, id)).toEqual(before);
});

test("slash items use a picker and a failed attachment can retry without losing newer text", async ({ page }) => {
  const id = await createDocument(page, "Design handbook slash picker");
  const editor = await openDocument(page, id);
  await editor.press("End");
  await page.keyboard.press("Enter");
  await page.keyboard.type("/file");
  await expect(page.getByRole("menuitem", { name: "File", exact: true })).toBeVisible();
  const selectFile = page.waitForEvent("filechooser");
  await page.getByRole("menuitem", { name: "File", exact: true }).click();
  await page.route("**/api/v1/fileaction/upload", route => route.fulfill({ status: 503, json: { code: "common.unavailable", message: "Storage unavailable" } }), { times: 1 });
  await (await selectFile).setFiles(join(fixtures, pdfName));
  const card = page.locator("[data-document-file]");
  await expect(card).toContainText("Could not upload file · Storage unavailable");
  expect((await readDocument(page, id)).content).not.toContain("media://");
  await editor.locator("p").first().click();
  await page.keyboard.press("End");
  await page.keyboard.type(" Dune");
  await card.getByRole("button", { name: "Retry" }).click();
  await expect.poll(async () => (await readDocument(page, id)).content).toMatch(/references\. Dune\n\n\[Q4 review\.pdf\]\(media:\/\/file_/);
  await editor.press("End");
  await page.keyboard.press("Enter");
  await page.keyboard.type("/image");
  const selectImage = page.waitForEvent("filechooser");
  await page.getByRole("menuitem", { name: "Upload image", exact: true }).click();
  const picker = await selectImage;
  expect(await picker.element().getAttribute("accept")).toBe("image/*");
  await picker.setFiles(join(fixtures, "roadmap.png"));
  await expect(editor.getByRole("img", { name: "roadmap.png" })).toBeVisible();
});

test("the formatting bar attaches without replacing selected text", async ({ page }) => {
  const id = await createDocument(page, "Design handbook format bar");
  const editor = await openDocument(page, id);
  await editor.press("End");
  await page.keyboard.press("Shift+Home");
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("toolbar", { name: "Formatting" }).getByRole("button", { name: "Attach file" }).click();
  await (await chooser).setFiles(join(fixtures, pdfName));
  await expect.poll(async () => (await readDocument(page, id)).content).toMatch(/^Design notes and references\.\n\n\[Q4 review\.pdf\]/);
});
