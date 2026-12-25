import { expect, test, type Locator, type Page, type Route } from "@playwright/test";
import { automation, channel, created, delivery, detailFixture, record, run, runDetail, updated, webhook } from "./detail-fixture";

test.use({ timezoneId: "Asia/Shanghai", permissions: ["clipboard-read", "clipboard-write"] });
test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await page.clock.setFixedTime(new Date(created));
});

function fieldValue(scope: Locator, field: string) {
  return scope.locator("dt").getByText(field, { exact: true }).locator("+ dd");
}

async function copyFields(page: Page, fields: [string, ...string[]][], scope = page.getByRole("main")) {
  const disclosure = fieldValue(scope, fields[0][0]).first().locator("xpath=ancestor::details[1]");
  await disclosure.locator(":scope > summary").press("Enter");
  for (const [field, ...values] of fields) {
    const rows = fieldValue(disclosure, field);
    await expect(rows).toHaveCount(values.length);
    for (const [index, value] of values.entries()) {
      const row = rows.nth(index);
      await row.getByRole("button", { name: `复制${field}`, exact: true }).click();
      expect(await page.evaluate(() => navigator.clipboard.readText()), `复制${field} (${index + 1})`).toBe(value);
      await expect(row.getByText(value, { exact: true })).toBeVisible();
    }
  }
}

test("TestS10aAutomationAndRunDetails", async ({ page }) => {
  const data = await detailFixture(page);
  const currentName = "Renamed before opening the page";
  data[`automations/${automation.id}`] = { ...automation, name: currentName };
  const title = page.getByRole("heading", { level: 1 });
  const main = page.getByRole("main");
  await page.goto(`/automations/${automation.id}`);
  await expect(title).toHaveText(currentName);
  await expect(main.getByText("每周一 09:00")).toBeVisible();
  expect(await main.getByRole("heading", { level: 2 }).allTextContents()).toEqual(["设置", "读取的聊天", "最近运行", "会话状态"]);
  const recent = main.locator("section").filter({ has: page.getByRole("heading", { name: "最近运行", exact: true }) });
  const link = recent.getByRole("link");
  await expect(link).toHaveText(currentName);
  await expect(link).toHaveAttribute("href", `/runs/${run.id}`);
  expect(await main.innerText()).not.toMatch(/task_weekly|run_weekly|ch_lab|session_q[12]|demo\.write|msg_waiting/);
  await copyFields(page, [["自动化 ID", automation.id], ["函数", automation.action.function], ["账号 ID", channel.id], ["会话 ID", "session_q1", "session_q2"]]);
  await link.press("Enter");
  await expect(page).toHaveURL(url => url.pathname === `/runs/${run.id}`);
  const summary = main.locator("section").filter({ has: page.getByRole("heading", { name: "概要", exact: true }) });
  const parent = fieldValue(summary, "自动化").getByRole("link");
  await expect(parent).toBeVisible();
  expect(await parent.innerText()).toBe("Weekly contact review");
  expect(await title.innerText()).toBe("Weekly contact review");
  await expect(parent).toHaveAttribute("href", `/automations/${automation.id}`);
  await expect(main.getByText(runDetail.result.text, { exact: true }).last()).toBeVisible();
  expect(await main.innerText()).not.toMatch(/task_weekly|run_weekly|ch_lab|session_q1|node_customers|node_missing|row_original|demo\.reports\.write/);
  await copyFields(page, [["自动化 ID", automation.id], ["运行 ID", run.id], ["账号 ID", channel.id], ["会话 ID", run.sessionID],
    ["函数", "demo.reports.write"], ["目标 ID", "node_customers", "node_missing"], ["行 ID", "row_original"]], summary);
  await main.getByText("执行记录", { exact: true }).press("Enter");
  await expect(main.getByRole("link").filter({ hasText: automation.argumentPaths.table })).toBeVisible();
  await expect(main.getByRole("alert").filter({ hasText: "node_missing" })).toBeVisible();
  await parent.click();
  await expect(page).toHaveURL(url => url.pathname === `/automations/${automation.id}`);
  await page.reload();
  await expect(title).toHaveText(currentName);
});

test("TestS10aWebhookAndChannelDetails", async ({ page }) => {
  await detailFixture(page);
  await page.goto(`/webhooks/${webhook.id}`);
  const main = page.getByRole("main");
  await expect(main.getByRole("heading", { name: "Delivery hook", exact: true })).toHaveCount(1);
  const row = main.getByRole("row").filter({ hasText: "503" });
  expect(await row.innerText()).not.toContain(delivery.event.type);
  expect(await main.innerText()).not.toMatch(/whk_delivery|ch_lab|session_q[12]|message\.created/);
  await expect(main.getByText("1 个账号 · 2 个会话")).toBeVisible();
  await copyFields(page, [["推送 ID", webhook.id], ["事件 1", delivery.event.type], ["账号 ID", channel.id], ["会话 ID", "session_q1", "session_q2"]]);
  await row.getByRole("button", { name: "新消息" }).press("Enter");
  await expect(main.getByText("已截断（64 KiB）")).toBeVisible();
  const body = main.locator("tbody details");
  await body.locator("summary").press("Enter");
  await expect(body.locator("pre").filter({ hasText: "Synthetic delivery body" })).toContainText('"type": "message.created"');
  await expect(body.getByText(delivery.responseBody)).toBeVisible();
  await page.goto(`/channels/${channel.id}`);
  await expect(main.getByRole("heading", { name: "Lab · account", exact: true })).toHaveCount(1);
  await expect(main.getByRole("region", { name: "页头" }).getByText("离线")).toBeVisible();
  await expect(main.getByRole("complementary", { name: "会话列表" })).toBeVisible();
  await expect(main.getByRole("tab", { name: "概览", exact: true })).toBeVisible();
  await expect(main.getByRole("tab", { name: "通讯录", exact: true })).toBeVisible();
  await expect(main.getByRole("tab", { name: "工具", exact: true })).toBeVisible();
  await expect(main.getByText(/1 \/ 3/)).toBeVisible();
  expect(await main.innerText()).not.toContain(channel.id);
  await copyFields(page, [["账号 ID", channel.id], ["本人 ID", channel.selfID], ["来源账号 ID", channel.accountID]]);
  await main.getByRole("tab", { name: "通讯录", exact: true }).click();
  await expect(main.getByRole("tab", { name: "联系人" })).toBeVisible();
  await expect(main.getByRole("tab", { name: "群", exact: true })).toBeVisible();
});

test("Automation keeps the newer Channel detail when a second directory page arrives", async ({ page }) => {
  const data = await detailFixture(page);
  const last = { ...channel, id: "ch_last", alias: "Final channel", online: true };
  const target = { ...channel, alias: "Directory name", online: true };
  const items = [...Array.from({ length: 499 }, (_, index) => ({ ...target, id: `ch_${1000 + index}`, alias: `Account ${index}` })), target];
  data.automations = { items: [automation], pagination: {} };
  data[`automations/${automation.id}`] = { ...automation, sessionRules: [...automation.sessionRules, { channelID: last.id }] };
  const detail = Promise.withResolvers<Route>();
  const second = Promise.withResolvers<Route>();
  await page.route(`**/api/v1/channels/${channel.id}`, route => detail.resolve(route));
  await page.route("**/api/v1/channels?*", route => new URL(route.request().url()).searchParams.has("after")
    ? second.resolve(route) : route.fulfill({ json: { code: "ok", data: { items, pagination: { after_cursor: target.id, has_more_after: true } } } }));
  await page.goto(`/channels/${channel.id}`);
  const pending = await detail.promise;
  await page.getByRole("navigation", { name: "主导航" }).getByRole("link", { name: "自动化", exact: true }).click();
  const main = page.getByRole("main");
  await main.getByRole("link", { name: automation.name, exact: true }).click();
  const continuation = await second.promise;
  await pending.fulfill({ json: { code: "ok", data: { ...target, alias: "Latest detail" } } });
  const state = main.locator(`a[href="/chat/${channel.id}/${run.sessionID}"]`);
  await expect(state).toHaveText("Latest detail · account · 1 个会话");
  await page.clock.setFixedTime(new Date(updated));
  await continuation.fulfill({ json: { code: "ok", data: { items: [last], pagination: { has_more_before: true, before_cursor: last.id } } } });
  await expect(main.getByText("Final channel · account · 全部会话", { exact: true })).toBeVisible();
  expect(await state.innerText()).toBe("Latest detail · account · 1 个会话");
  await expect(main.getByText("Latest detail · account · 2 个会话", { exact: true })).toBeVisible();
});

test("Automation, Run and Webhook keep the session name read before a partial catalog", async ({ page }) => {
  const data = await detailFixture(page);
  data.channels = { items: [{ ...channel, online: true }], pagination: {} };
  data.webhooks = { items: [webhook], pagination: {} };
  const sessions = `channels/${channel.id}/sessions`;
  data[`${sessions}/${run.sessionID}`] = { channelID: channel.id, id: run.sessionID, name: "Quarterly review" };
  data[`${sessions}/${run.sessionID}/messages`] = { items: [], pagination: {} };
  const pending = Promise.withResolvers<Route>();
  await page.route(`**/api/v1/${sessions}?*`, route => pending.resolve(route));
  const main = page.getByRole("main");
  const chat = main.locator(`a[href="/chat/${channel.id}/${run.sessionID}"]`);
  await page.goto(`/automations/${automation.id}`);
  await chat.click();
  await expect(main.getByRole("heading", { name: "Quarterly review" })).toBeVisible();
  await page.clock.setFixedTime(new Date(updated));
  await (await pending.promise).fulfill({ json: { code: "ok", data: {
    items: [{ channelID: channel.id, id: "other", name: "Another session" }], pagination: { after_cursor: "next", has_more_after: true },
  } } });
  await expect(page.getByRole("link", { name: /Another session/ })).toBeVisible();
  await page.goBack();
  const known = "Lab · account · Quarterly review";
  await expect(chat).toBeVisible();
  expect(await chat.innerText()).toBe(known);
  await expect(main.getByText(`${known} · 1 个会话`, { exact: true })).toBeVisible();
  await main.locator(`a[href="/runs/${run.id}"]`).click();
  await expect(fieldValue(main, "会话范围")).toHaveText(known);
  await page.getByRole("button", { name: "设置", exact: true }).click();
  const settingsNavigation = page.getByRole("navigation", { name: "设置", exact: true });
  await settingsNavigation.getByRole("button", { name: "网络", exact: true }).click();
  await settingsNavigation.getByRole("link", { name: "外部推送", exact: true }).click();
  await main.getByRole("link", { name: "Delivery hook" }).click();
  await expect(fieldValue(main, "会话范围")).toHaveText(`${known} · 1 个会话`);
});

test("Automation keeps a confirmed 404 after a 503 retry and a later partial directory with simulated reads", async ({ page }) => {
  const data = await detailFixture(page);
  const sessions = `channels/${channel.id}/sessions`;
  const detail = `${sessions}/${run.sessionID}`;
  data.channels = { items: [{ ...channel, online: true }], pagination: {} };
  data[sessions] = { items: [{ channelID: channel.id, id: "earlier", name: "Earlier session" }], pagination: { after_cursor: "next", has_more_after: true } };
  data[`${detail}/messages`] = { items: [], pagination: {} };
  let status = 404;
  await page.route(`**/api/v1/${detail}`, route => route.fulfill({ status, json: { code: status, message: `Session read ${status}` } }));
  const main = page.getByRole("main");
  const chat = main.locator(`a[href="/chat/${channel.id}/${run.sessionID}"]`);
  const readError = main.getByText(`会话资料不可读取 · ${run.sessionID}`, { exact: true });
  const unavailable = "Lab · account · 不可用的会话";
  await page.goto(`/automations/${automation.id}`);
  await chat.click();
  await expect(readError).toBeVisible();
  await page.goBack();
  await expect(chat).toHaveText(unavailable);

  status = 503;
  await page.clock.setFixedTime(new Date(updated));
  const pending = Promise.withResolvers<Route>();
  await page.route(`**/api/v1/${sessions}?*`, route => pending.resolve(route));
  let failures = 0;
  const retry = page.waitForResponse(response => {
    if (!response.url().endsWith(`/api/v1/${detail}`) || response.status() !== 503) return false;
    failures++;
    return failures === 2;
  });
  await chat.click();
  await retry;
  await expect(readError).toBeVisible();
  await (await pending.promise).fulfill({ json: { code: "ok", data: {
    items: [{ channelID: channel.id, id: "other", name: "Another session" }], pagination: { after_cursor: "next", has_more_after: true },
  } } });
  await expect(page.getByRole("link", { name: /Another session/ })).toBeVisible();
  await page.goBack();
  await expect(chat).toBeVisible();
  expect(await chat.innerText()).toBe(unavailable);
});

test("TestS10aAgentRecordDetail", async ({ page }) => {
  await detailFixture(page);
  await page.goto(`/agent-sessions/${record.id}`);
  const main = page.getByRole("main");
  await expect(main.getByRole("heading", { level: 1 })).toHaveText("过程记录 · 今天 16:29");
  await expect(fieldValue(main, "条目数")).toHaveText("8");
  await expect(fieldValue(main, "创建时间")).toHaveText("2026-11-24 16:29");
  await expect(fieldValue(main, "更新时间")).toHaveText("2026-11-24 16:31");
  const rows = main.getByRole("list", { name: "过程条目，按时间顺序" }).locator(":scope > li");
  await expect(rows).toHaveCount(2);
  await expect(rows.first()).toContainText("Review my contacts");
  expect(await main.innerText()).not.toMatch(/as_fixture|ae_compacted|demo\.reports\.write|8 步|步骤数/);
  await copyFields(page, [["记录 ID", record.id], ["压缩条目 ID", record.compactionID]]);
  const model = rows.last();
  const toggle = model.getByRole("button");
  await expect(toggle).toContainText("模型");
  await expect(toggle).toContainText("1 次工具调用");
  expect(await toggle.innerText()).not.toMatch(/provider-a\/logical-fast|ae_call|call_fixture/);
  await toggle.press("Enter");
  await copyFields(page, [["模型 ID", "provider-a/logical-fast"], ["条目 ID", "ae_call"], ["条目类型", "message"], ["角色", "assistant"]], model);
  await copyFields(page, [["函数", "demo.reports.write"], ["调用 ID", "call_fixture"]], model);
  await expect(main.getByRole("textbox")).toHaveCount(0);
});

test("namesakes retain their routes, and a deleted parent does not rename a frozen Run", async ({ page }) => {
  const data = await detailFixture(page);
  data.runs = { items: [{ ...run, id: "run_other" }, run], pagination: {} };
  data["runs/run_other"] = { ...runDetail, id: "run_other", status: "failed", result: "Another execution", targets: [] };
  const main = page.getByRole("main");
  await page.goto(`/automations/${automation.id}`);
  await expect(main.getByRole("link", { name: automation.name })).toHaveCount(2);
  await main.locator('a[href="/runs/run_other"]').click();
  await expect(main.getByRole("heading", { name: "报告正文" }).locator("xpath=ancestor::section[1]")).toContainText("Another execution");
  await page.route(`**/api/v1/automations/${automation.id}`, route => route.fulfill({ status: 404, json: { code: "common.not_found", message: "Automation was deleted" } }));
  await page.goto(`/runs/${run.id}`);
  await main.getByRole("link", { name: automation.name }).click();
  const error = main.getByRole("alert");
  await error.locator("summary").click();
  await expect(error).toContainText("Automation was deleted");
  await page.goBack();
  await expect(main.getByRole("heading", { level: 1 })).toHaveText(automation.name);

  const secondID = "as_01m83rd47qekcsk1bzz7ntawc8";
  data[`agentsessions/${secondID}`] = { ...record, id: secondID };
  data[`agentsessions/${secondID}/entries`] = { items: [], pagination: {} };
  await page.goto(`/agent-sessions/${secondID}`);
  await expect(main.getByRole("heading", { level: 1 })).toHaveText("过程记录 · 今天 16:29");
  await copyFields(page, [["记录 ID", secondID]]);
  data["webhooks/whk_second"] = { ...webhook, id: "whk_second", sessionRules: [] };
  data["webhooks/whk_second/calls"] = { items: [{ ...delivery, event: { ...delivery.event, type: "custom.unknown" } }], pagination: {} };
  await page.goto("/webhooks/whk_second");
  await expect(main.getByRole("heading", { level: 1 })).toHaveText("Delivery hook");
  await expect(main.getByText("全部账号", { exact: true })).toBeVisible();
  expect(await main.innerText()).not.toContain("custom.unknown");
  await copyFields(page, [["推送 ID", "whk_second"]]);
  await main.getByRole("button", { name: "事件", exact: true }).click();
  await copyFields(page, [["事件名", "custom.unknown"]]);
});

test("Run results preserve arbitrary wire JSON, including empty and absent results", async ({ page }) => {
  await detailFixture(page);
  const full = { ...runDetail, config: { name: automation.name, extra: { result: "configuration" } }, targets: [], result: undefined };
  const samples = [
    'null', 'false', 'true', '0', '9007199254740993', '1.00e+2', '""', '"[1,2]"', '"an ordinary string"', '[]', '{}',
    String.raw`[ 1, "\u0061", {"result":null} ]`, '{"custom": 7}', '{"text":"A report","custom": 7}',
  ];
  let raw: string | undefined;
  await page.route(`**/api/v1/runs/${run.id}`, route => route.fulfill({ contentType: "application/json", body: `{"code":"ok","data":${JSON.stringify(full).slice(0, -1)}${raw === undefined ? "" : `,"result":${raw}`}}}` }));
  const report = page.getByRole("heading", { name: "报告正文" }).locator("xpath=ancestor::section[1]");
  for (raw of samples) {
    await page.goto(`/runs/${run.id}`);
    await expect(report).toBeVisible();
    const visible = raw.startsWith('"') && JSON.parse(raw) !== "" ? JSON.parse(raw) : raw;
    await expect(page.locator("[data-page-content] section pre:visible").filter({ hasText: visible }).first()).toBeVisible();
    await page.locator("[data-page-content] section").first().locator("summary").press("Enter");
    await page.getByRole("button", { name: "复制结果 JSON" }).click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(raw);
  }
  raw = undefined;
  await page.goto(`/runs/${run.id}`);
  await expect(report.getByText("无报告正文")).toBeVisible();
  await page.locator("[data-page-content] section").first().locator("summary").press("Enter");
  await expect(page.getByRole("button", { name: "复制结果 JSON" })).toHaveCount(0);
});

for (const [routePath, apiPath, known] of [
  ["automations/task_weekly", "automations/task_weekly", automation.name],
  ["runs/run_weekly", "runs/run_weekly", automation.name],
  ["webhooks/whk_delivery", "webhooks/whk_delivery", "Delivery hook"],
  ["channels/ch_lab", "channels/ch_lab", "Lab · account"],
  ["agent-sessions/as_fixture", "agentsessions/as_fixture", "过程记录 · 今天 16:29"],
]) {
  test(`detail waits for ${apiPath}, recovers from a read error and respects a 403`, async ({ page }) => {
    await detailFixture(page);
    const pending = Promise.withResolvers<Route>();
    let status = 503;
    const fail = (route: Route) => route.fulfill({ status, json: { code: status, message: `Synthetic read error ${status}` } });
    await page.route(`**/api/v1/${apiPath}`, route => status ? fail(route) : route.fallback());
    await page.route(`**/api/v1/${apiPath}`, route => pending.resolve(route), { times: 1 });
    await page.goto(`/${routePath}`);
    const first = await pending.promise;
    const main = page.getByRole("main");
    const heading = main.getByRole("heading", { level: 1 });
    await expect(heading).not.toHaveText(known);
    await expect(main.getByRole("alert")).toHaveCount(0);
    await fail(first);
    const alert = main.getByRole("alert").first();
    await expect(alert).toBeVisible();
    status = 0;
    await alert.getByRole("button", { name: "重试" }).click();
    await expect(heading).toHaveText(known);
    status = 403;
    await page.reload();
    await alert.locator("summary").click();
    await expect(alert).toContainText("Synthetic read error 403");
    await expect(heading).not.toHaveText(known);
    expect(await main.innerText()).not.toMatch(/Review my contacts|Weekly contact review|Delivery hook|Lab · account|whsec_|Reviewed 8 contacts/);
  });
}
