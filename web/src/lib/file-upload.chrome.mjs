import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { chromium, expect } from "@playwright/test";

const { MORNING_HOME, WEB_UPLOAD_ORIGIN, WEB_UPLOAD_KEY, WEB_UPLOAD_BROWSER_DOC } = process.env;
assert.match(MORNING_HOME ?? "", /^\/tmp\/morning-985-[^/]+\/home$/);
assert.match(WEB_UPLOAD_ORIGIN ?? "", /^http:\/\/127\.0\.0\.1:[1-9][0-9]*$/);
assert.match(WEB_UPLOAD_BROWSER_DOC ?? "", /^\/workspace\?path=%2Fw4-browser\.md$/);
const screenshot = await readFile(join(MORNING_HOME, "browser-paste.png"));
const sha256 = bytes => createHash("sha256").update(bytes).digest("hex");
const browser = await chromium.launch({ channel: "chrome", headless: true });
try {
  const page = await browser.newPage({ baseURL: WEB_UPLOAD_ORIGIN, locale: "en-US", viewport: { width: 1440, height: 900 } });
  await page.route("**/*", route => new URL(route.request().url()).origin === WEB_UPLOAD_ORIGIN ? route.fallback() : route.abort());
  const spec = await page.request.get("/docs/openapi.json");
  assert.equal(spec.ok(), true);
  assert.ok((await spec.json()).paths["/api/v1/fileaction/upload"]?.post);
  assert.equal((await page.request.post("/api/v1/login", { data: { key: WEB_UPLOAD_KEY } })).ok(), true);
  const uploads = [];
  page.on("request", request => {
    if (new URL(request.url()).pathname === "/api/v1/fileaction/upload" && request.method() === "POST") uploads.push(request);
  });

  async function upload(label, name, bytes, action) {
    const expected = uploads.length + 1;
    const response = page.waitForResponse(candidate => new URL(candidate.url()).pathname === "/api/v1/fileaction/upload" && candidate.request().method() === "POST");
    await action();
    const result = await response;
    assert.equal(result.ok(), true, `${label}: ${await result.text()}`);
    assert.equal(uploads.length, expected, `${label}: exactly one upload request`);
    const request = uploads.at(-1);
    const contentType = request.headers()["content-type"];
    assert.match(contentType, /^multipart\/form-data; boundary=/);
    const form = await new Response(request.postDataBuffer(), { headers: { "content-type": contentType } }).formData();
    const uploaded = form.get("file");
    assert.equal(uploaded.name, name);
    assert.equal(uploaded.size, bytes.length);
    assert.equal(sha256(Buffer.from(await uploaded.arrayBuffer())), sha256(bytes));
    const data = (await result.json()).data;
    assert.equal(data.size, bytes.length);
    assert.equal(data.hash, sha256(bytes));
    console.log(`${label}: FormData ${name} ${bytes.length} bytes SHA-256 ${sha256(bytes)}`);
    return data;
  }

  await page.goto("/uploads");
  assert.equal(await page.evaluate(() => window.morningBridge !== undefined), false);
  const files = Buffer.from("synthetic browser Files payload");
  await upload("Files", "browser-files.txt", files, async () => {
    const chooser = page.waitForEvent("filechooser");
    await page.getByRole("button", { name: "选择文件", exact: true }).click();
    await (await chooser).setFiles({ name: "browser-files.txt", mimeType: "text/plain", buffer: files });
  });
  await expect(page.getByRole("link", { name: /browser-files\.txt/ })).toBeVisible();

  await page.goto(WEB_UPLOAD_BROWSER_DOC);
  const editor = page.locator(".ProseMirror[contenteditable=true]");
  await expect(editor).toBeVisible();
  await upload("Document paste", "browser-paste.png", screenshot, () => editor.evaluate(async (node, { name, data }) => {
    const transfer = new DataTransfer();
    transfer.items.add(new File([Uint8Array.from(atob(data), char => char.charCodeAt(0))], name, { type: "image/png" }));
    node.dispatchEvent(new ClipboardEvent("paste", { clipboardData: transfer, bubbles: true, cancelable: true }));
  }, { name: "browser-paste.png", data: screenshot.toString("base64") }));
  const image = editor.getByRole("img", { name: "browser-paste.png" });
  await expect.poll(() => image.evaluate(node => node.naturalWidth)).toBe(64);
  const stored = await page.request.get(await image.getAttribute("src"));
  assert.equal(stored.ok(), true);
  assert.equal(sha256(await stored.body()), sha256(screenshot));

  await page.goto("/assistant");
  const pdf = Buffer.from("%PDF-1.4\nSynthetic Chrome attachment\n%%EOF\n");
  const data = await upload("Assistant", "browser-assistant.pdf", pdf, async () => {
    const chooser = page.waitForEvent("filechooser");
    await page.getByRole("button", { name: "Attach file", exact: true }).click();
    await (await chooser).setFiles({ name: "browser-assistant.pdf", mimeType: "application/pdf", buffer: pdf });
  });
  const composer = page.locator("[data-assistant-composer]");
  await expect(composer.getByText("browser-assistant.pdf ×", { exact: true })).toBeVisible();
  await expect(composer.getByRole("button", { name: "Attach file" })).toBeInViewport({ ratio: 1 });
  await composer.getByRole("textbox").fill("Summarize the synthetic Chrome attachment.");
  const send = page.waitForRequest(request => new URL(request.url()).pathname === "/api/v1/chat/messages" && request.method() === "POST");
  await composer.getByRole("button", { name: "发送", exact: true }).click();
  assert.deepEqual((await send).postDataJSON().contents[0].media, [{ name: data.name, url: data.ref, type: "file", mimeType: data.mimeType, size: data.size }]);
  const transcript = page.locator("[data-assistant-transcript]");
  await expect(transcript.getByText("browser-assistant.pdf", { exact: true })).toBeVisible();
  await expect(transcript.getByText("Synthetic W4 model reply.", { exact: true })).toBeVisible();
  assert.equal(uploads.length, 3);
} finally {
  await browser.close();
}
