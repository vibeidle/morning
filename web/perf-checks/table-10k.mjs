import { randomBytes } from "node:crypto";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdir, realpath } from "node:fs/promises";
import { join } from "node:path";
import { chromium, expect } from "@playwright/test";

const baseURL = process.env.MORNING_BASE_URL ?? "http://127.0.0.1:9810";
const key = process.env.MORNING_ADMIN_KEY;
const home = process.env.MORNING_HOME;
const tableID = process.env.TABLE_ID;
const seed = Number(process.env.TABLE_SEED ?? 981);
const baseline = process.env.TABLE_BASELINE === "1";
const mode = process.argv[2] ?? "measure";
if (!key || !/^\/tmp\/morning-981-[\w-]+$/.test(home ?? "") || !/^http:\/\/127\.0\.0\.1:[1-9]\d{0,4}$/.test(baseURL)) {
  throw new Error("Use a disposable /tmp/morning-981-* MORNING_HOME, loopback MORNING_BASE_URL and MORNING_ADMIN_KEY");
}
const socket = join(home, "run/daemon.sock");
assert.equal(await realpath(socket), join(await realpath("/tmp"), home.slice("/tmp/".length), "run/daemon.sock"));
const address = JSON.parse(execFileSync("curl", ["-q", "--noproxy", "*", "-fsS", "--max-time", "5", "--unix-socket", socket, "-H", "X-Morning-CLI-Protocol: 1", "http://localhost/v1/browser-address"], { encoding: "utf8" }));
assert.equal(new URL(address.data.url).origin, baseURL, "MORNING_BASE_URL belongs to MORNING_HOME");
const openAPI = await fetch(`${baseURL}/docs/openapi.json`).then(response => response.json());
assert.ok(openAPI.paths["/api/v1/workspace/tables/{id}/rows/query"]?.post);
let cookieHeader = "";
const requestID = () => {
  const bytes = randomBytes(16);
  bytes.writeUIntBE(Date.now(), 0, 6);
  bytes[6] = (bytes[6] & 15) | 112;
  bytes[8] = (bytes[8] & 63) | 128;
  return bytes.toString("hex").replace(/^(........)(....)(....)(....)(.*)$/, "$1-$2-$3-$4-$5");
};

async function api(path, body, method = "POST") {
  const response = await fetch(`${baseURL}${path}`, {
    method,
    headers: { "Content-Type": "application/json", ...(cookieHeader && { Cookie: cookieHeader }) },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const result = await response.json();
  if (!response.ok || result.code !== "ok") throw new Error(`${method} ${path}: ${JSON.stringify(result)}`);
  return result.data;
}

async function loginAPI() {
  const login = await fetch(`${baseURL}/api/v1/login`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key }) });
  if (!login.ok) throw new Error(`login failed: ${login.status}`);
  cookieHeader = login.headers.get("set-cookie")?.split(";")[0] ?? "";
  assert.ok(cookieHeader, "API login returned a session cookie");
}

function random(seedValue) {
  let value = seedValue >>> 0;
  return () => {
    value = (value * 1664525 + 1013904223) >>> 0;
    return value / 0x100000000;
  };
}

async function createTable(name, fields = []) {
  const receipt = await api("/api/v1/workspace/tables", {
    requestID: requestID(), path: `/${name}.data`,
    fields: [{ name: "Name", kind: "text", primary: true }, ...fields],
  });
  assert.equal(receipt.status, "committed", JSON.stringify(receipt));
  return receipt.items[0].nodeID;
}

async function createFixture() {
  await loginAPI();
  const rand = random(seed);
  const ownersID = await createTable("Owners");
  const owners = await api(`/api/v1/workspace/tables/${ownersID}/rows`, {
    rows: Array.from({ length: 20 }, (_, index) => ({ Name: `Synthetic owner ${index + 1}` })),
  });
  assert.equal(owners.status, "committed");
  assert.equal(owners.items.length, 20);
  const ownerIDs = owners.items.map(item => item.rowID);
  const bigID = await createTable("Big", [
    { name: "Notes", kind: "text" },
    { name: "Amount", kind: "number" },
    { name: "Status", kind: "select", config: { options: [{ name: "Open", color: "green" }, { name: "Closed", color: "gray" }] } },
    { name: "Tags", kind: "multiSelect", config: { options: [{ name: "Alpha", color: "blue" }, { name: "Beta", color: "purple" }] } },
    { name: "Due", kind: "date" },
    { name: "Done", kind: "checkbox" },
    { name: "Website", kind: "url" },
    { name: "Owner", kind: "relation", config: { table: ownersID } },
    ...Array.from({ length: 6 }, (_, index) => ({ name: `Detail ${index + 1}`, kind: "text" })),
  ]);
  const metadata = await api(`/api/v1/workspace/tables/${bigID}`, undefined, "GET");
  assert.equal(metadata.fields.length, 15);
  const optionID = (fieldName, optionName) => metadata.fields.find(field => field.name === fieldName).config.options.find(option => option.name === optionName).id;
  const openID = optionID("Status", "Open"), closedID = optionID("Status", "Closed");
  const alphaID = optionID("Tags", "Alpha"), betaID = optionID("Tags", "Beta");
  for (let offset = 0; offset < 10000; offset += 100) {
    const rows = Array.from({ length: Math.min(100, 10000 - offset) }, (_, index) => {
      const number = offset + index + 1;
      return {
        Name: `Synthetic row ${String(number).padStart(5, "0")}`,
        Notes: `Seed ${seed}; generated note ${number}`,
        Amount: Math.floor(rand() * 100000),
        Status: number % 2 ? openID : closedID,
        Tags: number % 2 ? [alphaID] : [betaID, alphaID],
        Due: `2026-${String(number % 12 + 1).padStart(2, "0")}-${String(number % 27 + 1).padStart(2, "0")}`,
        Done: number % 3 === 0,
        Website: `https://example.invalid/items/${number}`,
        Owner: ownerIDs[number % ownerIDs.length],
        ...Object.fromEntries(Array.from({ length: 6 }, (_, detail) => [`Detail ${detail + 1}`, `Detail ${detail + 1} row ${number}`])),
      };
    });
    const receipt = await api(`/api/v1/workspace/tables/${bigID}/rows`, { rows });
    if (receipt.status !== "committed" || receipt.items.length !== rows.length) throw new Error(`Insert failed at row ${offset + 1}: ${JSON.stringify(receipt)}`);
  }
  for (const [name, sample] of [["People", "Ada Example"], ["Tasks", "Prepare sample"], ["Customers", "Example Studio"]]) {
    const id = await createTable(name);
    const receipt = await api(`/api/v1/workspace/tables/${id}/rows`, { rows: [{ Name: sample }] });
    assert.equal(receipt.status, "committed");
  }
  const handbook = await api("/api/v1/workspace/files", { requestID: requestID(), path: "/Design handbook.md", content: "# Design handbook\n\nSynthetic sample.", ifNoneMatch: "*" }, "PUT");
  assert.equal(handbook.status, "committed");
  console.log(JSON.stringify({ fixture: "Big", tableID: bigID, ownersID, rows: 10000, fields: 15, seed }));
}

const p95 = samples => samples.sort((left, right) => left - right)[Math.ceil(samples.length * 0.95) - 1];
const rounded = value => Math.round(value * 10) / 10;

async function frameWork(session, scroll) {
  const events = [];
  session.on("Tracing.dataCollected", ({ value }) => events.push(...value));
  const complete = new Promise(resolve => session.once("Tracing.tracingComplete", resolve));
  await session.send("Tracing.start", { categories: "devtools.timeline,disabled-by-default-devtools.timeline,toplevel" });
  await scroll();
  await session.send("Tracing.end");
  await complete;
  const frameEvents = events.filter(event => event.name === "FireAnimationFrame");
  const renderer = frameEvents[0];
  assert.ok(renderer, `Chrome traced main-thread rendering frames: ${[...new Set(events.map(event => event.name))].filter(name => /frame|render|runTask/i.test(name)).join(", ")}`);
  const tasks = events.filter(event => event.name === "RunTask" && event.ph === "X" && event.pid === renderer.pid && event.tid === renderer.tid).sort((left, right) => left.ts - right.ts);
  const starts = [...new Set(frameEvents.filter(event => event.pid === renderer.pid && event.tid === renderer.tid)
    .map(frame => tasks.find(task => task.ts <= frame.ts && task.ts + task.dur > frame.ts)?.ts ?? frame.ts))].sort((left, right) => left - right);
  const work = starts.slice(0, -1).map((start, index) => {
    const next = starts[index + 1];
    let previousEnd = start;
    let duration = 0;
    for (const task of tasks) {
      if (task.ts >= next) break;
      const end = Math.min(next, task.ts + task.dur);
      if (end <= previousEnd) continue;
      duration += end - Math.max(task.ts, previousEnd);
      previousEnd = end;
    }
    return duration / 1000;
  });
  assert.ok(work.length >= 30 && work.some(Boolean), "Chrome traced CPU work during the wheel sequence");
  return { p95FrameMs: rounded(p95(work)), tracedFrames: work.length };
}

async function browserCheck(check) {
  if (!/^node_[a-z0-9]+$/.test(tableID ?? "")) throw new Error("TABLE_ID must be the synthetic Big table ID");
  const browser = await chromium.launch({ headless: true, channel: "chrome" });
  try {
    await check(browser);
  } finally {
    await browser.close();
  }
}

const tablePath = `/api/v1/workspace/tables/${tableID}`;
const routeURL = `${baseURL}/workspace?nodeID=${tableID}`;
const gridFor = page => page.getByRole("grid", { name: "Big" });
const viewportFor = page => gridFor(page).locator("..");
const rowTitle = (page, number) => page.getByText(`Synthetic row ${String(number).padStart(5, "0")}`, { exact: true });
const selectCell = page => page.locator('[role="gridcell"][aria-selected="true"]');
const skeletonRequest = request => request.url() === `${baseURL}${tablePath}/rows/query` && request.postDataJSON()?.fields?.length === 0;

async function pageFor(browser, options = {}) {
  const context = await browser.newContext({ locale: "en-US", viewport: { width: 1440, height: 900 }, reducedMotion: "reduce", ...options });
  const page = await context.newPage();
  if (!(await page.request.post(`${baseURL}/api/v1/login`, { data: { key } })).ok()) throw new Error("Browser login failed");
  return page;
}

function lastSkeletonPage(page, failed = false) {
  return page.waitForResponse(async response => {
    if (!skeletonRequest(response.request())) return false;
    if (failed) return response.status() === 409;
    return response.ok() && (await response.json()).data?.pagination?.has_more_after === false;
  }, { timeout: 15000 });
}

async function measure(browser) {
    const page = await pageFor(browser);
    const skeletonFinished = lastSkeletonPage(page, baseline);
    const started = performance.now();
    await page.goto(routeURL);
    const first = rowTitle(page, 1);
    await first.waitFor();
    await first.click();
    await page.keyboard.press("Enter");
    await gridFor(page).getByRole("textbox", { name: "Name" }).waitFor();
    const firstInteractiveMs = performance.now() - started;
    await page.keyboard.press("Escape");
    const grid = gridFor(page);
    const viewport = viewportFor(page);
    assert.equal(await viewport.locator("p.text-xs").first().innerText(), "10,000 rows");
    await expect(page.getByRole("button", { name: /^Load more/i })).toHaveCount(0);
    const skeleton = await skeletonFinished;
    assert.equal(skeleton.ok(), !baseline);
    const viewportBox = await viewport.boundingBox();
    await page.mouse.move(viewportBox.x + viewportBox.width / 2, viewportBox.y + viewportBox.height / 2);
    const session = await page.context().newCDPSession(page);
    const work = await frameWork(session, async () => {
      await page.evaluate(() => {
        window.__tableFrameSamples = [];
        let previous;
        const track = () => requestAnimationFrame(time => {
          if (previous !== undefined) window.__tableFrameSamples.push(time - previous);
          previous = time;
          if (window.__tableFrameSamples.length < 150) track();
        });
        track();
      });
      for (let step = 0; step < 50; step++) {
        await page.mouse.wheel(0, 120);
        await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => resolve())));
      }
    });
    const intervals = await page.evaluate(() => window.__tableFrameSamples.slice());
    const wheelScrollPx = await viewport.evaluate(element => element.scrollTop);
    assert.equal(wheelScrollPx, 6000, "50 wheel steps move the grid");
    await rowTitle(page, 180).waitFor();
    const missingVisibleRows = await viewport.evaluate(element => {
      const bounds = element.getBoundingClientRect();
      return [...element.querySelectorAll("tbody tr")].filter(row => {
        const rowBounds = row.getBoundingClientRect();
        return rowBounds.bottom > bounds.top + 34 && rowBounds.top < bounds.bottom && !row.querySelector("[data-cell-value]")?.textContent;
      }).length;
    });
    const gridNodes = await page.locator('[role="grid"] *').count();
    const lastField = await grid.locator("th[data-field]").last().getAttribute("data-field");
    await viewport.evaluate(element => { element.scrollTop = 0; });
    await first.click();
    const endStarted = performance.now();
    await page.keyboard.press("Meta+End");
    const selected = selectCell(page);
    await expect(selected).toHaveText(baseline ? "Detail 6 row 500" : "Detail 6 row 10000");
    const endMs = rounded(performance.now() - endStarted);
    const last = await selected.evaluate(element => {
      const rect = element.getBoundingClientRect();
      const parent = element.closest('[role="grid"]').parentElement.getBoundingClientRect();
      return { visible: rect.bottom > parent.top + 34 && rect.top < parent.bottom && rect.right > parent.left && rect.left < parent.right, field: element.getAttribute("data-field"), text: element.textContent };
    });
    console.log(JSON.stringify({ firstInteractiveMs: rounded(firstInteractiveMs), ...work, p95FrameIntervalMs: rounded(p95(intervals)), gridNodes, wheelScrollPx, missingVisibleRows, endMs, lastCell: last, skeletonComplete: skeleton.ok() }));
    if (baseline) return;
    assert.equal(missingVisibleRows, 0, "visible rows fill after scrolling stops");
    assert.equal(last.field, lastField, "Meta+End selects the last property");
    assert.equal(last.visible, true, "Meta+End reveals the selected cell");
    assert.ok(work.p95FrameMs <= 16, `wheel p95 frame work was ${work.p95FrameMs} ms (budget 16 ms)`);
    assert.ok(firstInteractiveMs <= 1000, `first editor took ${rounded(firstInteractiveMs)} ms (budget 1000 ms)`);
    assert.ok(gridNodes < 2000, `${gridNodes} grid elements (budget <2000)`);
}

async function behavior(browser) {
  const page = await pageFor(browser);
  const viewport = viewportFor(page);
  const endpoint = `${baseURL}${tablePath}/rows/query`;
  const target = 9000;
  let releasePages;
  const pages = new Promise(resolve => { releasePages = resolve; });
  const pauseContinuation = async route => {
    if (skeletonRequest(route.request()) && route.request().postDataJSON().after) await pages;
    await route.continue();
  };
  await page.route(endpoint, pauseContinuation);
  const complete = lastSkeletonPage(page);
  await page.goto(routeURL);
  await rowTitle(page, 1).waitFor();
  await viewport.evaluate((element, row) => { element.scrollTop = (row - 3) * 34; }, target);
  const placeholder = gridFor(page).locator('tbody tr:not(:has([data-row]))').first();
  await placeholder.waitFor();
  const before = await viewport.evaluate(element => ({ top: element.scrollTop, height: element.scrollHeight }));
  const placeholderHeight = (await placeholder.boundingBox()).height;
  assert.equal(placeholderHeight, 34, "far region reserves the populated row height");
  await expect(rowTitle(page, target)).toHaveCount(0);
  releasePages();
  await complete;
  await page.unroute(endpoint, pauseContinuation);
  const title = rowTitle(page, target);
  await title.waitFor();
  const after = await viewport.evaluate(element => ({ top: element.scrollTop, height: element.scrollHeight }));
  assert.deepEqual(after, before, "hydration preserves scroll offset and extent");
  assert.equal((await title.locator("xpath=ancestor::tr").boundingBox()).height, placeholderHeight);
  const draftCell = title.locator('xpath=ancestor::*[@role="gridcell"]');
  const rowID = await draftCell.getAttribute("data-row");
  const nameField = await draftCell.getAttribute("data-field");
  const cell = gridFor(page).locator(`[data-row="${rowID}"][data-field="${nameField}"]`);
  const draft = "Synthetic pending draft 09000";
  const writes = [];
  await page.route(`${baseURL}${tablePath}/rows`, async route => {
    if (route.request().method() !== "PATCH") return route.continue();
    writes.push(route.request().postDataJSON());
    await route.abort("failed");
  });
  await title.click();
  await page.keyboard.type(draft);
  await page.keyboard.press("Enter");
  await page.getByRole("dialog", { name: "Cell write status" }).waitFor();
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Sort", exact: true }).click();
  const sorted = lastSkeletonPage(page);
  const sortPicker = page.getByRole("combobox", { name: "Add sort" });
  await sortPicker.selectOption({ label: "Amount" });
  await sorted;
  try {
    const rand = random(seed);
    const order = Array.from({ length: 10000 }, (_, index) => ({ number: index + 1, amount: Math.floor(rand() * 100000) }));
    order.sort((left, right) => left.amount - right.amount);
    const index = order.findIndex(row => row.number === target);
    assert.notEqual(index + 1, target, "sorting moved the target row");
    await viewport.evaluate((element, rowIndex) => { element.scrollTop = Math.max(0, rowIndex - 2) * 34; }, index);
    await expect(cell).toContainText(draft);
    await expect(gridFor(page).getByText(draft, { exact: true })).toHaveCount(1);
    assert.equal(writes.length, 1, "sorting does not replay the pending write");
    assert.equal(writes[0].updates[0].row, rowID);
    console.log(JSON.stringify({ placeholderHeight, scrollBefore: before.top, scrollAfter: after.top, originalRow: target, sortedRow: index + 1, draftsOnTarget: 1, cellWrites: writes.length }));
  } finally {
    await page.getByRole("dialog").getByRole("button", { name: "Remove Amount", exact: true }).click();
    await expect(sortPicker.getByRole("option", { name: "Amount", exact: true })).toHaveCount(1);
  }
}

async function screenshots(browser) {
  const directory = process.env.TABLE_SHOT_DIR;
  if (!directory) throw new Error("TABLE_SHOT_DIR is required for screenshots");
  await mkdir(directory, { recursive: true });
  for (const [width, height] of [[1440, 900], [1024, 768], [640, 480]]) {
    for (const colorScheme of ["light", "dark"]) {
      const page = await pageFor(browser, { viewport: { width, height }, colorScheme });
      await page.goto(routeURL);
      await rowTitle(page, 1).waitFor();
      await expect(page.locator("html")).toHaveClass(colorScheme === "dark" ? /\bdark\b/ : /^(?!.*\bdark\b).*$/);
      await page.screenshot({ path: join(directory, `${baseline ? "before" : "after"}-${width}x${height}-${colorScheme}.png`) });
      await page.context().close();
    }
  }
}

if (mode === "seed") await createFixture();
else if (mode === "measure") await browserCheck(measure);
else if (mode === "behavior") await browserCheck(behavior);
else if (mode === "screenshots") await browserCheck(screenshots);
else throw new Error("mode must be seed, measure, behavior or screenshots");
