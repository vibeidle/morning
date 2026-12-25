import { expect, test, type APIRequestContext, type Locator, type Page, type WebSocketRoute } from "@playwright/test";
import { execFileSync } from "node:child_process";
import { createServer } from "node:http";
import { fileURLToPath } from "node:url";
import { readFile } from "node:fs/promises";
import { requestID } from "./request-id";
import { workspaceChinese as labels } from "../src/locales/workspace";
import { assistantChinese as assistantLabels } from "../src/locales/assistant";

type Fixture = {
  session: string; run: string; table: string; otherTarget: string; originalRows: string[]; previousRow: string; requestID: string; scriptReceiptID: string; wakeText: string;
  runStartStep: { data: { title: string } };
  attribution: { session: string; table: string; rows: string[]; related: string; principal: string; fields: Record<string, string>; options: Record<string, string> };
};
let fixture: Fixture;
const key = process.env.E2E_ADMIN_KEY!;
const sessionRoute = "/assistant/session_fixture";

async function api(request: APIRequestContext, route: string, data?: unknown, method = data === undefined ? "GET" : "POST", token = key) {
  const response = await request.fetch(route, { method, headers: { Authorization: `Bearer ${token}` }, data });
  const body = await response.json();
  expect(response.ok(), `${route}: ${response.status()} ${JSON.stringify(body)}`).toBeTruthy();
  expect(body.code).toBe("ok");
  return body.data;
}

async function addScrollHistory(page: Page, sessionID: string, userQuote?: string) {
  await page.route("**/api/v1/chat/sessions/session_fixture/messages*", async route => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch({ url: route.request().url().replace("/session_fixture/", `/${sessionID}/`) });
    const body = await response.json();
    if (!body.data?.items) return route.fulfill({ response, json: body });
    const earlier = Array.from({ length: 18 }, (_, index) => ({
      id: `fixture-history-${index}`,
      sessionID,
      senderID: "fixture-user",
      senderName: "Test history",
      type: "text",
      content: index === 0 && userQuote ? userQuote : `Synthetic earlier conversation ${index + 1}.`,
      time: new Date(Date.parse("2026-11-24T12:00:00+08:00") + index * 60_000).toISOString(),
      isSelf: true,
    }));
    const items = body.data.items.map((item: { time: string }, index: number) => ({ ...item, time: new Date(Date.parse("2026-11-24T16:29:00+08:00") + index * 100).toISOString() }));
    return route.fulfill({ response, json: { ...body, data: { ...body.data, items: [...earlier, ...items] } } });
  });
}

async function login(page: Page, token = key) {
  const response = await page.request.post("/api/v1/login", { data: { key: token } });
  expect(response.ok()).toBe(true);
  await page.route("**/api/v1/chat/sessions/session_fixture**", route => route.continue({ url: route.request().url().replace("/session_fixture", `/${fixture.session}`) }));
}

async function checkSingleHistory(page: Page) {
  const start = page.locator("[data-mid]").filter({ hasText: "The synthetic Run has started." });
  await start.getByRole("button", { name: /展开过程/ }).click();
  await start.getByRole("button", { name: "使用其他工具 1 次", exact: true }).click();
  await expect(start.getByText(fixture.runStartStep.data.title, { exact: true })).toBeVisible();
  await expect(page.getByRole("region", { name: "本次调用", exact: true })).toHaveCount(0);
  await expect(page.getByRole("grid")).toHaveCount(0);
}

async function fixtureRunTime(page: Page, runID: string) {
  await page.clock.setFixedTime(new Date("2026-11-24T16:30:00+08:00"));
  await page.route(`**/api/v1/runs/${runID}`, async route => {
    const response = await route.fetch();
    const body = await response.json();
    if (body.data) {
      body.data.startedAt = "2026-11-24T16:29:00+08:00";
      body.data.finishedAt = "2026-11-24T16:29:00.300+08:00";
    }
    await route.fulfill({ response, json: body });
  });
}

async function newSession(page: Page, token: string) {
  const context = await page.context().browser()!.newContext({ baseURL: process.env.SHELL_BASE_URL, locale: "zh-CN", timezoneId: "Asia/Shanghai", viewport: { width: 1440, height: 900 } });
  const otherPage = await context.newPage();
  await login(otherPage, token);
  return { context, page: otherPage };
}

async function receiptFor(request: APIRequestContext, fixture: Fixture) {
  const run = await api(request, `/api/v1/runs/${fixture.run}`);
  const script = await api(request, "/api/v1/call", { name: "system.audit", args: { kind: "script_receipt", id: run.scriptReceiptID } });
  const records = JSON.parse(script.output) as { name: string; output: string }[];
  const insert = records.find(record => record.name === "table.upsert");
  expect(insert).toBeTruthy();
  return { run, raw: insert!.output, requestID: JSON.parse(insert!.output).requestID as string };
}

test.use({ timezoneId: "Asia/Shanghai" });
test.beforeAll(async () => {
  const path = `${process.env.MORNING_HOME}/assistant-fixture-${process.pid}.json`;
  execFileSync(process.execPath, [fileURLToPath(new URL("./assistant-seed.mjs", import.meta.url))], { env: { ...process.env, ASSISTANT_FIXTURE_OUT: path } });
  fixture = JSON.parse(await readFile(path, "utf8"));
});
test.beforeEach(async ({ page }) => {
  await login(page);
});

test("keeps one new-chat action and centers the empty Assistant workspace", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto("/assistant");
  const newConversation = page.getByRole("link", { name: assistantLabels.newConversation, exact: true });
  const history = page.getByRole("complementary", { name: assistantLabels.conversationHistory });
  await expect(newConversation).toHaveCount(1);
  await expect(history.getByRole("link", { name: assistantLabels.newConversation, exact: true })).toBeVisible();
  const emptyState = page.locator("[data-assistant-empty]");
  await expect(emptyState).toBeVisible();
  await expect(emptyState.getByRole("textbox", { name: assistantLabels.message })).toBeVisible();
  await expect(emptyState.getByText(assistantLabels.howCanIHelp, { exact: true })).toBeVisible();
  await expect(emptyState.getByRole("button", { name: assistantLabels.quickPromptUnread })).toBeVisible();
  const emptyBox = await emptyState.boundingBox();
  expect(emptyBox).not.toBeNull();
  expect(emptyBox!.y + emptyBox!.height / 2).toBeGreaterThan(320);
  expect(emptyBox!.y + emptyBox!.height / 2).toBeLessThan(500);
  const toggle = page.getByRole("button", { name: assistantLabels.toggleHistory });
  await toggle.click();
  const headerAction = page.getByRole("region", { name: labels.ShellPageHeader }).getByRole("link", { name: assistantLabels.newConversation, exact: true });
  await expect(headerAction).toBeVisible();
  await expect(newConversation).toHaveCount(1);

  await page.setViewportSize({ width: 390, height: 780 });
  await expect(headerAction).toBeVisible();
  await toggle.click();
  await expect(page.getByRole("dialog", { name: assistantLabels.conversationHistory }).getByRole("link", { name: assistantLabels.newConversation, exact: true })).toBeVisible();
  await expect(newConversation).toHaveCount(1);
});

test("keeps the first-message composer focused when the assistant adopts its new session", async ({ page }) => {
  const originalChat = await api(page.request, "/api/v1/chat/config");
  const originalSettings = await api(page.request, "/api/v1/settings");
  let releaseModel!: () => void;
  const modelGate = new Promise<void>(resolve => { releaseModel = resolve; });
  const model = createServer((request, response) => {
    const url = new URL(request.url ?? "/", "http://127.0.0.1");
    if (request.method === "GET" && url.pathname === "/models") {
      response.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({ data: [{ id: "focus-check-model" }] }));
      return;
    }
    if (request.method !== "POST" || url.pathname !== "/responses") {
      response.writeHead(404).end();
      return;
    }
    request.resume();
    request.on("end", async () => {
      await modelGate;
      const responseBody = { id: "response_focus_check", status: "completed", output: [{ type: "message", role: "assistant", content: [{ type: "output_text", text: "The focus check response is ready." }] }], usage: { input_tokens: 1, output_tokens: 1 } };
      response.writeHead(200, { "Content-Type": "text/event-stream" }).end(`data: ${JSON.stringify({ type: "response.completed", response: responseBody })}\n\n`);
    });
  });
  await new Promise<void>(resolve => model.listen(0, "127.0.0.1", resolve));
  const address = model.address();
  if (!address || typeof address === "string") throw new Error("Local focus model did not bind a TCP port");
  const providerID = "ui-focus-check";
  const modelID = "focus-check-model";
  try {
    await api(page.request, "/api/v1/modelproviders", {
      id: providerID,
      name: "Composer focus check",
      preset: "custom-responses",
      baseURL: `http://127.0.0.1:${address.port}`,
      models: [{ modelID, name: "Composer focus check", kind: "llm", contextWindow: 4096, streaming: true }],
    });
    await api(page.request, "/api/v1/settings", { defaultModelID: modelID }, "PUT");
    await api(page.request, "/api/v1/chat/config", { modelID }, "PUT");

    await page.goto("/assistant");
    const composer = page.locator("[data-composer-input]");
    await composer.fill("Keep focus while starting this conversation");
    const streamRequest = page.waitForRequest(request => new URL(request.url()).pathname === "/api/v1/chat/messages");
    await composer.press("Enter");
    const request = await streamRequest;
    expect(request.postDataJSON()).toMatchObject({ sessionID: "", stream: true });
    await expect(page).toHaveURL(/\/assistant\/session_[a-z0-9]+$/);
    await expect(composer).toHaveAttribute("placeholder", assistantLabels.workingEnterToAddAnInstruction);
    await expect(composer).toBeFocused();
    releaseModel();
    await expect(page.getByText("The focus check response is ready.")).toBeVisible();
  } finally {
    releaseModel();
    await api(page.request, "/api/v1/chat/config", originalChat, "PUT");
    await api(page.request, "/api/v1/settings", originalSettings, "PUT");
    await api(page.request, `/api/v1/modelproviders/${providerID}`, undefined, "DELETE");
    model.closeAllConnections();
    await new Promise<void>(resolve => model.close(() => resolve()));
  }
});

for (const action of ["discard", "save"]) test(`a host notification keeps the single Run card and its editable draft: ${action}`, async ({ page }) => {
  const messages = await api(page.request, `/api/v1/chat/sessions/${fixture.session}/messages`);
  const wake = messages.items.find((item: { senderID: string }) => item.senderID === "system");
  const preceding = messages.items.slice(0, messages.items.indexOf(wake));
  let socket: WebSocketRoute;
  await page.routeWebSocket("**/api/v1/events", route => { socket = route; });
  let finished = false;
  await page.route(`**/api/v1/chat/sessions/${fixture.session}/messages?*`, route => route.fulfill({ json: { code: "ok", data: { ...messages, items: finished ? messages.items : preceding } } }));
  await page.route(`**/api/v1/runs/${fixture.run}`, async route => {
    if (finished) return route.continue();
    const response = await route.fetch(), body = await response.json();
    await route.fulfill({ response, json: { ...body, data: { ...body.data, status: "running", finishedAt: undefined, scriptReceiptID: undefined, result: undefined } } });
  });
  await page.goto(`/assistant/${fixture.session}`);
  const cards = page.getByRole("region", { name: "助手运行结果" });
  await expect(cards).toHaveCount(1);
  await expect(cards.getByRole("heading")).toHaveText("进行中");
  await cards.getByText("当前表格", { exact: true }).click();
  const cell = cards.getByRole("gridcell", { name: /^Name ·/ }).first();
  const initial = await cell.innerText();
  await cell.dblclick();
  const editor = cards.getByRole("textbox", { name: "Name", exact: true });
  const writes: string[] = [];
  page.on("request", request => {
    if (new URL(request.url()).pathname === `/api/v1/workspace/tables/${fixture.table}/rows` && request.method() !== "GET") writes.push(request.method());
  });
  await editor.fill("Unsaved contact");
  await expect(editor).toHaveValue("Unsaved contact");
  finished = true;
  socket!.send(JSON.stringify({ id: "end", source: `/runs/${fixture.run}`, type: "run.finished", data: { runID: fixture.run, status: "succeeded" } }));
  socket!.send(JSON.stringify({ id: wake.id, source: `/chat/sessions/${fixture.session}`, type: "message.created", data: wake }));
  await expect(page.getByText(/^运行结束，已通知助手/)).toBeVisible();
  await expect(cards).toHaveCount(1);
  await expect(cards.getByRole("heading", { name: "已新增 2 行到 Chat results" })).toBeVisible();
  expect(await editor.count()).toBe(1);
  expect(await editor.inputValue()).toBe("Unsaved contact");
  expect(writes).toEqual([]);
  await editor.press(action === "save" ? "Enter" : "Escape");
  await expect(editor).toHaveCount(0);
  await expect(cell.locator("[data-cell-value]")).toHaveText(action === "save" ? "Unsaved contact" : initial.replace(/打开$/, ""));
  expect(writes).toEqual(action === "save" ? ["PATCH"] : []);
});

test("one Run completion owns its result, table and original row identities", async ({ page }) => {
  await fixtureRunTime(page, fixture.run);
  await addScrollHistory(page, fixture.session);
  await page.goto(sessionRoute);

  const cards = page.getByRole("region", { name: "助手运行结果" });
  await expect(cards).toHaveCount(1);
  const card = cards.first();
  await expect(card.getByText("已新增 2 行到 Chat results", { exact: true })).toBeVisible();
  await expect(card.getByText(/助手发起的运行 · 今天 16:29 · 不到 1 秒/)).toBeVisible();
  expect((await card.boundingBox())?.height).toBeLessThanOrEqual(240);
  await expect(card.getByRole("link", { name: "打开数据表" })).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}`);
  expect(await card.evaluate((element: HTMLElement) => element.innerText)).not.toMatch(/run_|node_|row_|committed|019[a-z0-9-]{30,}/);
  expect(await card.innerText()).not.toContain(fixture.requestID);
  await checkSingleHistory(page);

  const main = await receiptFor(page.request, fixture);
  expect(main.requestID).toBe(fixture.requestID);

  await card.getByRole("link", { name: "打开数据表" }).click();
  await expect(page).toHaveURL(`/workspace?nodeID=${fixture.table}`);
  await expect(page.getByRole("grid").getByRole("row")).toHaveCount(13);
  await expect(page.getByText("松林工业", { exact: true })).toBeVisible();

  const otherID = "run_01jpw64m90e9zvd2h3x8x2g9h8";
  await page.route(`**/api/v1/runs/${otherID}`, route => route.fulfill({ json: { code: "ok", data: { ...main.run, id: otherID, scriptReceiptID: undefined, result: {}, steps: [] } } }));
  await page.route("**/api/v1/chat/sessions/session_fixture/messages*", async route => {
    const response = await route.fetch({ url: route.request().url().replace("/session_fixture/", `/${fixture.session}/`) });
    const body = await response.json();
    const wake = body.data.items.find((item: { senderID: string }) => item.senderID === "system");
    body.data.items.push({ ...wake, id: "second-wake", content: wake.content.replaceAll(fixture.run, otherID), payload: { runIDs: [otherID] } });
    await route.fulfill({ response, json: body });
  });
  await page.goto(sessionRoute);
  await expect(cards).toHaveCount(2);
  for (const id of [fixture.run, otherID]) {
    const distinct = cards.filter({ has: page.getByText(id, { exact: true }) });
    await expect(distinct).toHaveCount(1);
    await expect(distinct.getByRole("link", { name: "打开数据表" })).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}`);
  }
});

test("original row history remains separate from the renamed current table", async ({ page }) => {
  await fixtureRunTime(page, fixture.run);
  await page.goto(sessionRoute);
  const main = await receiptFor(page.request, fixture);
  const result = page.getByRole("region", { name: "助手运行结果" });
  await expect(result).toBeVisible();
  const writeRequests: string[] = [];
  let detailsReadCount = 0;
  page.on("request", request => {
    if (/\/api\/v1\/workspace\/tables\/[^/]+\/rows$/.test(new URL(request.url()).pathname) && ["POST", "PATCH"].includes(request.method())) writeRequests.push(request.url());
    if (request.url().endsWith("/api/v1/call") && request.postDataJSON()?.name !== "system.audit") writeRequests.push(request.url());
    if (new URL(request.url()).pathname === `/api/v1/workspace/writes/${fixture.requestID}/details`) detailsReadCount++;
  });
  await result.getByText("新增记录").click();
  const pine = result.getByRole("link", { name: "查看行 · 松林工业" });
  const north = result.getByRole("link", { name: "查看行 · Northstar Labs" });
  await expect(pine).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}&row=${fixture.originalRows[0]}`);
  await expect(north).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}&row=${fixture.originalRows[1]}`);
  await expect(result).toContainText("Archived AAAAA");
  await expect(result).toContainText("Archived BBBBB");
  const definitionAtOpen = await api(page.request, `/api/v1/workspace/tables/${fixture.table}`);
  const createdAt = definitionAtOpen.fields.find((field: { name: string }) => field.name === "Created at").id;
  const notes = definitionAtOpen.fields.find((field: { name: string }) => field.name === "Notes").id;
  const details = await api(page.request, `/api/v1/workspace/writes/${fixture.requestID}/details`);
  for (const [index, link] of [pine, north].entries()) {
    const row = link.locator("../../..");
    await expect(row.locator("details dt").filter({ hasText: createdAt })).toHaveCount(1);
    await expectTechnical(page, row, [[definitionAtOpen.primary, ["松林工业", "Northstar Labs"][index]], [notes, details[index].values[notes]], [createdAt, details[index].values[createdAt]]]);
  }
  expect(detailsReadCount).toBe(1);
  for (const link of [pine, north]) await expect(link.locator("../..").locator(":scope > span")).toHaveCount(0);
  await pine.click();
  await expect(page).toHaveURL(`/workspace?nodeID=${fixture.table}&row=${fixture.originalRows[0]}`);
  await page.goto(sessionRoute);
  await result.getByText("新增记录").click();
  await north.click();
  await expect(page).toHaveURL(`/workspace?nodeID=${fixture.table}&row=${fixture.originalRows[1]}`);

  let definition = await api(page.request, `/api/v1/workspace/tables/${fixture.table}`);
  for (const [oldName, name] of [["Name", "Customer"], ["Notes", "Name"]]) {
    const field = definition.fields.find((item: { name: string }) => item.name === oldName);
    expect(field).toBeTruthy();
    await api(page.request, `/api/v1/workspace/tables/${fixture.table}/fields/${field.id}`, { name, ifDefinitionETag: definition.definitionETag }, "PATCH");
    definition = await api(page.request, `/api/v1/workspace/tables/${fixture.table}`);
  }
  await api(page.request, `/api/v1/workspace/tables/${fixture.table}/fields`, {
    field: { name: "Industry", kind: "select", config: { options: [{ name: "Retail", color: "green" }] } },
    ifDefinitionETag: definition.definitionETag,
  });
  definition = await api(page.request, `/api/v1/workspace/tables/${fixture.table}`);
  const amendment = await api(page.request, `/api/v1/workspace/tables/${fixture.table}/rows`, {
    ifDefinitionETag: definition.definitionETag,
    updates: [
      { row: fixture.originalRows[0], set: { Customer: "Revised customer", Industry: "Retail" } },
      { row: fixture.previousRow, set: { Customer: "松林工业" } },
    ],
  }, "PATCH");
  expect(amendment.status).toBe("committed");

  let releaseOriginal!: () => void;
  const permit = new Promise<void>(resolve => { releaseOriginal = resolve; });
  await page.route("**/api/v1/call", async route => {
    const call = route.request().postDataJSON();
    if (call?.name !== "system.audit" || call.args?.id !== fixture.scriptReceiptID) return route.fallback();
    await permit;
    return route.continue();
  });
  await page.goto(sessionRoute);
  const updatedCard = page.getByRole("region", { name: "助手运行结果" });
  try {
    await expect(updatedCard.getByRole("heading", { name: "成功", exact: true })).toBeVisible();
    await expect(updatedCard.getByText("新增记录", { exact: true })).toHaveCount(0);
    await checkSingleHistory(page);
  } finally { releaseOriginal(); }
  await expect(updatedCard.getByRole("heading")).toHaveText("已新增 2 行到 Chat results");
  await updatedCard.getByText("新增记录").click();
  await expect(updatedCard.getByRole("link", { name: "查看行 · 松林工业" })).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}&row=${fixture.originalRows[0]}`);
  await expect(updatedCard.getByRole("link", { name: "查看行 · Northstar Labs" })).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}&row=${fixture.originalRows[1]}`);
  await expect(updatedCard).toContainText("松林工业");
  await expect(updatedCard).toContainText("Northstar Labs");
  await expect(updatedCard).not.toContainText("Revised customer");
  await expect(updatedCard).not.toContainText("Retail");
  await updatedCard.getByText("技术信息", { exact: true }).click();
  await expect(updatedCard.getByText(main.requestID, { exact: true })).toBeVisible();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"], { origin: new URL(process.env.SHELL_BASE_URL!).origin });
  await updatedCard.getByRole("button", { name: "复制请求 ID" }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(main.requestID);
  await updatedCard.getByRole("button", { name: "复制原始操作明细" }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(main.raw);
  await updatedCard.getByText("当前表格").click();
  await expect(updatedCard.getByRole("grid")).toBeVisible();
  await updatedCard.getByRole("button", { name: "加载更多" }).click();
  await expect(updatedCard.getByRole("grid").getByText("Revised customer", { exact: true })).toBeVisible();
  await expect(updatedCard.getByRole("grid").getByText("Retail", { exact: true })).toBeVisible();
  await updatedCard.getByText("执行明细").click();
  const recheck = page.waitForResponse(response => new URL(response.url()).pathname === `/api/v1/workspace/writes/${fixture.requestID}` && response.request().method() === "GET");
  await updatedCard.getByRole("button", { name: "查询原请求回执" }).click();
  expect((await recheck).status()).toBe(200);
  expect(writeRequests).toEqual([]);
});

async function originalFields(page: Page) {
  const { session, table, rows } = fixture.attribution;
  await page.goto(`/assistant/${session}`);
  const card = page.getByRole("region", { name: "助手运行结果" });
  await card.getByText("新增记录", { exact: true }).click();
  return (index: number) => card.locator(`a[href="/workspace?nodeID=${table}&row=${rows[index]}"]`).locator("../../..");
}

async function expectTechnical(page: Page, row: Locator, entries: [string, unknown][]) {
  const info = row.locator("details");
  await expect(info).toHaveJSProperty("open", false);
  await info.getByText("行技术信息", { exact: true }).click();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"], { origin: process.env.SHELL_BASE_URL });
  await expect(info.getByRole("button")).toHaveCount(entries.length);
  const keys = await info.locator("dt").allTextContents();
  expect([...keys].sort()).toEqual(entries.map(([field]) => field).sort());
  for (const [key, value] of entries) {
    const detail = info.locator("dd").nth(keys.indexOf(key)), raw = JSON.stringify(value);
    expect(await detail.locator("pre").textContent()).toBe(raw);
    await detail.getByRole("button").click();
    await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(raw);
  }
}

test("a single returned Industry or Name fills an ordinary attribute, not a chip or title", async ({ page }) => {
  const { table, rows, fields } = fixture.attribution;
  await api(page.request, `/api/v1/workspace/tables/${table}/rows`, { updates: [{ row: rows[0], set: { Industry: "Technology" } }, { row: rows[1], set: { Industry: "Manufacturing" } }] }, "PATCH");
  const row = await originalFields(page);
  for (const [index, name, industry] of [[0, "松林工业", "Manufacturing"], [1, "Northstar Labs", "Technology"]] as const) {
    await expect(row(index).getByRole("heading")).toHaveText("新增的行");
    const link = row(index).getByRole("link", { name: "查看行 · 新增的行" });
    await expect(link).toHaveAttribute("href", `/workspace?nodeID=${table}&row=${rows[index]}`);
    await expect(link.locator("../..").locator(":scope > span")).toHaveCount(0);
    await expect(row(index).getByText(`Name: ${name}`, { exact: true })).toBeVisible();
    await expect(row(index).getByText(`Industry: ${industry}`, { exact: true })).toBeVisible();
  }
  await expect(row(0).getByText("客户名称: Primary pine", { exact: true })).toBeVisible();
  const named = row(5).getByRole("link", { name: "查看行 · 新增的行" });
  await expect(named).toBeVisible();
  await expect(named).toHaveAttribute("href", `/workspace?nodeID=${table}&row=${rows[5]}`);
  await expect(row(5).getByRole("heading")).toHaveText("新增的行");
  await expect(named.locator("../..").locator(":scope > span")).toHaveCount(0);
  await expect(row(5).getByText("Name: Returned only", { exact: true })).toBeVisible();
  await expect(row(5).getByText("客户名称: Only the primary", { exact: true })).toBeVisible();
  await expect(row(5).getByText("Industry: null", { exact: true })).toBeVisible();
  await expectTechnical(page, row(5), [[fields.Notes, ""]]);
});

test("literal field and option names stay readable while canonical option IDs stay technical", async ({ page }) => {
  const row = (await originalFields(page))(2);
  const literal = "opt_abcdefghijklmnopqrst";
  const link = row.getByRole("link", { name: "查看行 · 新增的行" });
  await expect(link).toBeVisible();
  await expect(link.locator("../..").locator(":scope > span")).toHaveCount(0);
  await expect(row.getByText(`Industry: ${literal}`, { exact: true })).toBeVisible();
  await expect(row.getByText(`Name: ${literal}`, { exact: true })).toBeVisible();
  await expect(row.getByText("field_abcdefghijklmnopqrst: Literal SKU", { exact: true })).toBeVisible();
  await expect(row.getByText(`Status: ${literal}`, { exact: true })).toBeVisible();
  const { fields, options } = fixture.attribution;
  expect(await row.innerText()).not.toContain(options.Contact);
  await expectTechnical(page, row, [["Notes", options.Contact], [fields.Status, options[literal]]]);
});

test("a padded primary ID proves the title but remains copyable with its original spelling", async ({ page }) => {
  const row = (await originalFields(page))(3);
  await expect(row.getByRole("link", { name: "查看行 · Padded field customer" })).toBeVisible();
  await expect(row.getByRole("heading")).toHaveText("Padded field customer");
  expect(await row.locator(":scope > p").allTextContents()).toEqual(["\u0085Cafe\u0301 : Receipt reference"]);
  expect(await row.innerText()).not.toMatch(/field_|opt_|Returned padded customer/);
  const { fields, options } = fixture.attribution;
  await expectTechnical(page, row, [[` ${fields["客户名称"]} `, "Padded field customer"], [fields["客户名称"], "Returned padded customer"], ["Industry", options.Contact]]);
});

test("a real relation ID and a sole returned principal are only in copyable technical information", async ({ page }) => {
  const { table, related, principal, fields } = fixture.attribution;
  const rowReads: string[] = [];
  page.on("request", request => { if (new URL(request.url()).pathname.startsWith(`/api/v1/workspace/tables/${table}/rows`)) rowReads.push(request.url()); });
  const row = (await originalFields(page))(6);
  await expect(row.getByRole("link")).toHaveText("查看行 · 新增的行");
  await expect(row.locator(":scope > p")).toHaveText("Name: Buyer liaison");
  for (const id of [related, principal]) expect(await row.innerText()).not.toContain(id);
  await expectTechnical(page, row, [["Notes", related], ["Related", related], [fields["Created by"], principal]]);
  expect(rowReads).toEqual([]);
});

test("a batch update keeps every input and copies multi-field returns under receipt IDs", async ({ page }) => {
  const row = (await originalFields(page))(4);
  const { fields, options } = fixture.attribution;
  const link = row.getByRole("link", { name: "查看行 · Final Willow" });
  await expect(link).toBeVisible();
  await expect(link.locator("../..").locator(":scope > span")).toHaveCount(0);
  await expect(row.getByText("Name: First liaison", { exact: true })).toBeVisible();
  await expect(row.getByText("Industry: Manufacturing", { exact: true })).toBeVisible();
  await expect(row.getByText("客户名称: Initial Willow", { exact: true })).toBeVisible();
  await expect(row.getByText("Status: Contact", { exact: true })).toBeVisible();
  expect(await row.innerText()).not.toMatch(/New liaison|Technology|opt_/);
  await expectTechnical(page, row, [[fields["客户名称"], "Final Willow"], [fields.Name, "New liaison"], [fields.Industry, "Technology"], [fields.Status, options.Won]]);
});

test("renaming the primary field cannot relabel original inputs, option IDs or returns", async ({ page }) => {
  const { table, fields, options } = fixture.attribution, primary = fields["客户名称"];
  const definition = await api(page.request, `/api/v1/workspace/tables/${table}`);
  const renamed = await api(page.request, `/api/v1/workspace/tables/${table}/fields/${primary}`, { name: "Current customer", ifDefinitionETag: definition.definitionETag }, "PATCH");
  expect(renamed.status).toBe("committed");
  expect((await api(page.request, `/api/v1/workspace/tables/${table}`)).definitionETag).not.toBe(definition.definitionETag);
  const rows = await originalFields(page);
  await expect(rows(0).getByRole("link", { name: "查看行 · 新增的行" })).toBeVisible();
  await expect(rows(0).getByText("客户名称: Primary pine", { exact: true })).toBeVisible();
  const row = rows(3);
  const link = row.getByRole("link", { name: "查看行 · Padded field customer" });
  await expect(link).toBeVisible();
  await expect(row.getByRole("heading")).toHaveText("Padded field customer");
  await expect(link.locator("../..").locator(":scope > span")).toHaveCount(0);
  expect(await row.innerText()).not.toMatch(/field_|opt_|Returned padded customer/);
  await expectTechnical(page, row, [[` ${primary} `, "Padded field customer"], [primary, "Returned padded customer"], ["Industry", options.Contact]]);
});

test("the renamed primary keeps its inserted heading and opens the original row after a current edit", async ({ page }) => {
  const { table, fields, rows } = fixture.attribution;
  const primary = fields["客户名称"], rowID = rows[7];
  const original = (await originalFields(page))(7);
  await expect(original.getByRole("heading")).toHaveText("Pine Works");
  const definition = await api(page.request, `/api/v1/workspace/tables/${table}`);
  expect((await api(page.request, `/api/v1/workspace/tables/${table}/fields/${primary}`, { name: "Account", ifDefinitionETag: definition.definitionETag }, "PATCH")).status).toBe("committed");
  expect((await api(page.request, `/api/v1/workspace/tables/${table}/rows`, { updates: [{ row: rowID, set: { Account: "New Pine" } }] }, "PATCH")).status).toBe("committed");
  const row = (await originalFields(page))(7);
  await expect(row.getByRole("heading")).toHaveText("Pine Works");
  await expect(row.getByRole("link", { name: "查看行 · Pine Works" })).toHaveAttribute("href", `/workspace?nodeID=${table}&row=${rowID}`);
  await expect(row.getByText("Name: Buyer liaison", { exact: true })).toBeVisible();
  await expect(row.getByText("Industry: Retail", { exact: true })).toBeVisible();
  await expect(row.locator(":scope > div > span")).toHaveCount(0);
  await expect(row).not.toContainText("New Pine");
  await expectTechnical(page, row, [[` ${primary} `, "Pine Works"]]);
  await row.getByRole("link", { name: "查看行 · Pine Works" }).click();
  await expect(page).toHaveURL(`/workspace?nodeID=${table}&row=${rowID}`);
  await expect(page.getByText("New Pine", { exact: true }).first()).toBeVisible();
});

test("system wake-ups are local-time events that expand to the exact source message", async ({ page }) => {
  await fixtureRunTime(page, fixture.run);
  await addScrollHistory(page, fixture.session, fixture.wakeText);
  const messages = await api(page.request, `/api/v1/chat/sessions/${fixture.session}/messages`);
  const wake = messages.items.find((message: { senderID: string; channelID?: string }) => message.senderID === "system" && !message.channelID);
  expect(wake).toBeTruthy();
  expect(wake.content).toBe(fixture.wakeText);
  await page.goto(sessionRoute);
  const event = page.getByText("运行结束，已通知助手 · 16:29", { exact: true });
  await expect(event).toBeVisible();
  const details = event.locator("xpath=ancestor::details");
  await expect(details).toHaveJSProperty("open", false);
  const [cardBottom, eventTop] = await event.evaluate(notification => [
    document.querySelector('section[aria-label="助手运行结果"]')!.getBoundingClientRect().bottom,
    notification.getBoundingClientRect().top,
  ]);
  const original = details.locator("p");
  await expect(original).not.toBeVisible();
  await event.click();
  expect(await original.textContent()).toBe(wake.content);
  await expect(original).toBeVisible();
  const quote = page.locator('[data-mid="fixture-history-0"]');
  await expect(quote).toHaveText(wake.content);
  await expect(quote.locator("details")).toHaveCount(0);
  await expect(page.getByRole("region", { name: "助手运行结果" })).toHaveCount(1);
  expect(cardBottom).toBeLessThanOrEqual(eventTop);
});

test("a second administrator cannot mistake an unreadable receipt for no write", async ({ page }) => {
  const directory = await api(page.request, `/api/v1/workspace/files?nodeID=${fixture.otherTarget}`);
  expect(directory.kind).toBe("directory");
  const removed = await api(page.request, "/api/v1/call", { name: "table.batch", args: { requestID: requestID(), items: [{ kind: "patch", patch: `*** Begin Patch\n*** Delete Directory: ${directory.path}\n*** If Match: ${directory.etag}\n*** End Patch` }] } });
  expect(JSON.parse(removed.output).items).toMatchObject([{ nodeID: fixture.otherTarget, action: "rmdir", status: "applied" }]);
  const second = await api(page.request, "/api/v1/apikeys", { name: "Issue 881 second admin", admin: true });
  const other = await newSession(page, second.key);
  try {
    await fixtureRunTime(other.page, fixture.run);
    const original = other.page.waitForResponse(response => response.url().endsWith("/api/v1/call") && response.request().postDataJSON()?.args?.id === fixture.scriptReceiptID);
    const node = (id: string) => other.page.waitForResponse(response => new URL(response.url()).searchParams.get("nodeID") === id);
    const bindings = Promise.all([node(fixture.table), node(fixture.otherTarget)]);
    await other.page.goto(sessionRoute);
    expect((await original).status()).toBe(404);
    expect((await bindings).map(response => response.status())).toEqual([200, 404]);
    const card = other.page.getByRole("region", { name: "助手运行结果" });
    await expect(card.getByRole("button", { name: "重试", exact: true })).toBeVisible();
    expect(await card.innerText()).toContain("当前身份无法核验这次写入的原始记录。");
    await expect(card.getByRole("status")).toHaveText("当前身份无法核验这次写入的原始记录。");
    await expect(card).toHaveText("成功 助手发起的运行 · 今天 16:29 · 不到 1 秒 打开数据表 当前身份无法核验这次写入的原始记录。 重试 当前表格 技术信息", { useInnerText: true });
    await expect(card.getByRole("link", { name: "打开数据表" })).toHaveAttribute("href", `/workspace?nodeID=${fixture.table}`);
    await expect(card).not.toContainText(/Resource not found|owner|0 rows|已新增|松林工业|Northstar Labs/);
    await expect(card.getByRole("link", { name: /查看行/ })).toHaveCount(0);
    await card.getByRole("link", { name: "打开数据表" }).click();
    await expect(other.page).toHaveURL(`/workspace?nodeID=${fixture.table}`);
    await expect(other.page.getByRole("grid").getByRole("row")).toHaveCount(13);
  } finally {
    await other.context.close();
  }

  const ordinary = await api(page.request, "/api/v1/apikeys", { name: "Issue 881 non-admin", admin: false });
  const unprivileged = await newSession(page, ordinary.key);
  try {
    await unprivileged.page.goto(sessionRoute);
    await expect(unprivileged.page).toHaveURL(/\/channels$/);
    expect((await unprivileged.page.request.get(`/api/v1/chat/sessions/${fixture.session}`)).status()).toBe(403);
    await expect(unprivileged.page.getByRole("region", { name: "助手运行结果" })).toHaveCount(0);
  } finally {
    await unprivileged.context.close();
  }
});

test("the header menu keeps directory and settings reachable; latest control occupies its own right-aligned row", async ({ page }) => {
  await fixtureRunTime(page, fixture.run);
  await addScrollHistory(page, fixture.session);
  await page.setViewportSize({ width: 640, height: 480 });
  await page.goto(sessionRoute);
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  const title = page.getByRole("main").getByRole("heading", { level: 1, name: "Quarterly follow-up", exact: true });
  await expect(title).toBeVisible();
  await expect(page.getByRole("button", { name: "助手设置" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "更改目录" })).toHaveCount(0);
  await header.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "工作目录" }).click();
  const directory = page.getByRole("dialog");
  await expect(directory.getByRole("button", { name: "更改目录" })).toBeVisible();
  await page.keyboard.press("Escape");
  await header.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "助手设置" }).click();
  await expect(page.getByRole("dialog").getByRole("heading", { name: "助手设置" })).toBeVisible();
  await page.keyboard.press("Escape");

  const transcript = page.locator("[data-assistant-transcript]");
  const button = page.getByRole("button", { name: "回到最新" });
  for (const width of [640, 1440]) {
    await page.setViewportSize({ width, height: width === 640 ? 480 : 900 });
    await expect(title).toBeVisible();
    await expect(page.getByRole("button", { name: "助手设置" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "更改目录" })).toHaveCount(0);
    await transcript.evaluate(element => { element.scrollTop = element.scrollHeight; });
    await expect(button).toHaveCount(0);
    await transcript.evaluate(element => { element.scrollTop -= 12; });
    await expect(button).toBeVisible();
    const [scrollBox, buttonBox, rowBox, composerBox] = await Promise.all([
      transcript.boundingBox(), button.boundingBox(), page.locator("[data-assistant-latest-row]").boundingBox(), page.locator("[data-assistant-composer]").boundingBox(),
    ]);
    expect(scrollBox && buttonBox && rowBox && composerBox).toBeTruthy();
    expect(buttonBox!.y).toBeGreaterThanOrEqual(scrollBox!.y + scrollBox!.height - 1);
    expect(buttonBox!.y + buttonBox!.height).toBeLessThanOrEqual(composerBox!.y + 1);
    expect(rowBox!.y).toBeGreaterThanOrEqual(scrollBox!.y + scrollBox!.height - 1);
    expect(rowBox!.y + rowBox!.height).toBeLessThanOrEqual(composerBox!.y + 1);
    const input = (await page.getByRole("textbox", { name: "输入消息" }).locator("..").boundingBox())!;
    expect(Math.abs(buttonBox!.x + buttonBox!.width - (input.x + input.width))).toBeLessThanOrEqual(2);
    await button.click();
    await expect(button).toHaveCount(0);
    await expect(transcript).toHaveJSProperty("scrollTop", await transcript.evaluate(element => element.scrollHeight - element.clientHeight));
    await expect(transcript.getByText("Synthetic follow-up results are ready.", { exact: true })).toBeInViewport();
  }
});

test("zero /submessages waterfall on collapsed turns, single-border composer, and session rename/search/delete", async ({ page }) => {
  await fixtureRunTime(page, fixture.run);
  const submessageURLs: string[] = [];
  page.on("request", request => {
    const pathname = new URL(request.url()).pathname;
    if (pathname.endsWith("/submessages") && request.method() === "GET") submessageURLs.push(pathname);
  });

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(sessionRoute);
  await expect(page.getByRole("region", { name: "助手运行结果" })).toHaveCount(1);
  await expect(page.getByText("Synthetic follow-up results are ready.", { exact: true })).toBeVisible();
  expect(submessageURLs).toEqual([]);

  const firstTurn = page.locator("[data-mid]").filter({ hasText: "The synthetic Run has started." });
  await firstTurn.getByRole("button", { name: /展开过程/ }).click();
  await expect.poll(() => submessageURLs.length).toBe(1);

  const composerStyle = await page.locator("[data-assistant-composer]").evaluate(root => {
    const shell = root.querySelector<HTMLElement>("[data-composer-shell]")!;
    const textarea = root.querySelector<HTMLTextAreaElement>("textarea")!;
    const shellStyle = getComputedStyle(shell);
    const taStyle = getComputedStyle(textarea);
    return {
      shellBorder: Number.parseFloat(shellStyle.borderTopWidth),
      taBorder: Number.parseFloat(taStyle.borderTopWidth),
      taShadow: taStyle.boxShadow,
    };
  });
  expect(composerStyle.shellBorder).toBeGreaterThan(0);
  expect(composerStyle.taBorder).toBe(0);
  expect(composerStyle.taShadow).toBe("none");

  const temp = await api(page.request, "/api/v1/chat/sessions", { name: "" }, "POST");
  expect(temp.name).toBe("");
  await page.goto(`/assistant/${temp.id}`);
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  await header.getByRole("button", { name: "新会话" }).click();
  const titleInput = header.getByRole("textbox", { name: "重命名会话" });
  await titleInput.fill("M2 现代聊天验收");
  await titleInput.press("Enter");
  await expect(page.getByRole("main").getByRole("heading", { level: 1, name: "M2 现代聊天验收", exact: true })).toBeVisible();

  const historySidebar = page.getByRole("complementary", { name: "历史会话" });
  const searchBox = historySidebar.getByRole("searchbox", { name: "搜索对话…" });
  await searchBox.fill("M2 现代聊天");
  await expect(historySidebar.getByRole("link", { name: /M2 现代聊天验收/ })).toBeVisible();
  await expect(historySidebar.getByRole("link", { name: /Quarterly follow-up/ })).toHaveCount(0);

  await header.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "删除" }).click();
  const confirmDialog = page.getByRole("dialog");
  await expect(confirmDialog).toContainText("M2 现代聊天验收");
  await confirmDialog.getByRole("button", { name: "删除对话" }).click();
  await expect(page).toHaveURL(/\/assistant$/);
});

test("narrow history drawer anchors below the 44px header and right of the primary sidebar at 900x700 and 640x480", async ({ page }) => {
  await fixtureRunTime(page, fixture.run);

  await page.setViewportSize({ width: 900, height: 700 });
  await page.goto(sessionRoute);
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  const toggle = header.getByRole("button", { name: "切换历史会话栏" });
  const drawer = page.getByRole("dialog", { name: "历史会话" });
  await expect(drawer).toHaveCount(0);

  await toggle.click();
  await expect(drawer).toBeVisible();
  const mediumBox = await drawer.boundingBox();
  expect(mediumBox).not.toBeNull();
  expect(mediumBox!.y).toBeGreaterThanOrEqual(44);
  expect(mediumBox!.x).toBeGreaterThanOrEqual(192);

  const navLink = page.locator("nav a[href='/workspace']").first();
  await expect(navLink).toBeVisible();
  await navLink.click({ trial: true });
  await toggle.click();
  await expect(drawer).toHaveCount(0);

  await toggle.click();
  await expect(drawer).toBeVisible();
  await navLink.click();
  await expect(page).toHaveURL(/\/workspace/);

  await page.setViewportSize({ width: 640, height: 480 });
  await page.goto(sessionRoute);
  await expect(drawer).toHaveCount(0);
  await toggle.click();
  await expect(drawer).toBeVisible();
  const compactBox = await drawer.boundingBox();
  expect(compactBox).not.toBeNull();
  expect(compactBox!.x).toBe(0);
  expect(compactBox!.y).toBeGreaterThanOrEqual(44);

  const navDrawer = page.getByRole("dialog", { name: labels.ShellNavigation });
  await header.getByRole("button", { name: labels.ShellMenu, exact: true }).click();
  await expect(page.locator('aside[role="dialog"][aria-label="历史会话"]')).toHaveCount(0);
  await expect(navDrawer).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(navDrawer).toBeHidden();
  await expect(drawer).toHaveCount(0);

  await toggle.click();
  await expect(drawer).toBeVisible();
  await toggle.click();
  await expect(drawer).toHaveCount(0);
});
