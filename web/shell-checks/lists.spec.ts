import { expect, test, type Route } from "@playwright/test";
import { workspaceChinese as labels } from "../src/locales/workspace";
import { archive, automations, cached, direct, entities, first, keys, listFixture, outbox, record, remote, second, webhook, weekly } from "./list-fixture";

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

test("visible Runs share detail titles, original write evidence and record identity", async ({ page }) => {
  const { reads } = await listFixture(page);
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.goto(`/runs/${cached.id}`);
  const title = page.getByRole("heading", { level: 1 });
  await expect(title).toHaveText(weekly.name);
  await page.getByRole("button", { name: labels.ShellMore, exact: true }).click();
  await expect(page.getByRole("menu")).toContainText("已连接");
  await page.keyboard.press("Escape");
  const initialReads = reads.filter(path => path === `runs/${cached.id}`).length;
  await page.getByRole("link", { name: "运行记录", exact: true }).first().click();
  const link = (id: string) => page.locator(`main a[href="/runs/${id}"]`);
  await expect(link(cached.id)).toBeVisible();
  expect(await link(cached.id).textContent()).toBe(weekly.name);
  await expect(link(direct.id)).toHaveText("Prepare report");
  const directRow = link(direct.id).locator("xpath=ancestor::li");
  const reportLine = directRow.locator("[data-row-title] + div");
  await expect(reportLine).toContainText("Report ready");
  await expect(reportLine).not.toContainText(/Details belong in the report|新增/);
  expect(await page.locator('main li a[href^="/runs/"]').allTextContents()).not.toEqual(expect.arrayContaining([expect.stringMatching(/\b[a-z]{2,8}_[0-9a-z]{20,}\b/)]));
  for (const run of [first, second]) {
    await expect(link(run.id)).toHaveText("助手发起的运行");
    const row = link(run.id).locator("xpath=ancestor::tr | ancestor::li").last();
    const subtitle = row.locator("[data-row-title] + div");
    await expect(subtitle).toHaveText(new RegExp(`助手.*今天 16:29.*不到 1 秒.*${run.id.slice(-6)}$`));
    if (run === first) await expect(subtitle).toContainText("新增 2 行");
    else await expect(subtitle).not.toContainText("新增");
    await expect(row).not.toContainText(/— · 0s/);
  }
  expect(reads.filter(path => path.startsWith("runs/"))).toHaveLength(initialReads);
  await link(archive.id).scrollIntoViewIfNeeded();
  await expect(link(archive.id)).toHaveText("Archive report");
  expect(reads.filter(path => path.startsWith("runs/"))).toHaveLength(initialReads);
  for (const [id, name] of [[direct.id, "Prepare report"], [first.id, "助手发起的运行"], [second.id, "助手发起的运行"]]) {
    await link(id).focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(url => url.pathname === `/runs/${id}`);
    await expect(title).toHaveText(name);
    await page.goBack();
  }
  await page.goto("/agent-sessions");
  const entry = page.locator(`main a[href="/agent-sessions/${record.id}"]`);
  await expect(entry).toHaveText("过程记录 · 今天 16:29");
  await expect(entry.locator("xpath=ancestor::tr | ancestor::li").last()).toContainText(/条目数[： ]*8.*今天 16:29/);
  await entry.press("Enter");
  await expect(page).toHaveURL(url => url.pathname === `/agent-sessions/${record.id}`);
  await expect(page.getByText("私人消息不作标题")).toBeVisible();
  await expect(title).toHaveText("过程记录 · 今天 16:29");
});

test("automations identify their function and open from the row without starting a Run", async ({ page }) => {
  const { writes } = await listFixture(page);
  await page.goto("/automations");
  for (const [index, [schedule, owner]] of [["每周一 09:00", "demo 插件的 write"], ["每小时", "demo.reports 插件的 prepare"], ["手动", "demo 插件的 reports.write"]].entries()) {
    const link = page.getByRole("link", { name: automations[index].name, exact: true });
    await expect(link).toBeVisible();
    const row = link.locator("xpath=ancestor::tr | ancestor::li").last();
    await expect(row).toContainText(owner);
    await expect(row).toContainText(schedule);
    await expect(row.getByText("已停用", { exact: true })).toHaveCount(index === 1 ? 1 : 0);
    if (index === 1) expect(await row.getByText("已停用").evaluate(el => getComputedStyle(el).borderTopWidth)).toBe("1px");
  }
  const link = page.getByRole("link", { name: weekly.name, exact: true });
  await link.locator("xpath=ancestor::li").click({ position: { x: 4, y: 5 } });
  await expect(page).toHaveURL(url => url.pathname === `/automations/${weekly.id}`);
  await page.goBack();
  await link.press("Enter");
  await expect(page).toHaveURL(url => url.pathname === `/automations/${weekly.id}`);
  expect(writes).toEqual([]);
});

test("same-named skills end their second line with the ID of the skill they open", async ({ page }) => {
  await listFixture(page);
  await page.goto("/ai/skills");
  const monthly = page.getByRole("row").filter({ has: page.getByRole("button", { name: "编辑 月报", exact: true }) });
  await expect(monthly).toHaveCount(2);
  await expect(monthly.locator("[data-row-title]")).toHaveText(["月报", "月报"]);
  for (const suffix of ["0000a1", "0000a2"]) {
    await expect(monthly.locator("[data-row-title] + div")).toContainText([new RegExp(`^导出明细 · ${suffix}$`)]);
    await monthly.filter({ hasText: suffix }).getByRole("button", { name: "编辑 月报" }).click();
    await expect(page.getByRole("dialog").getByLabel(/^ID/)).toHaveValue(`monthly_${suffix}`);
    await page.keyboard.press("Escape");
  }
  const weekly = page.getByRole("row").filter({ hasText: "周报整理" });
  await expect(weekly).not.toContainText("report");
});

test("Tools keeps one create action in the content for empty and populated lists", async ({ page }) => {
  const state = { empty: true };
  await listFixture(page, state);
  await page.goto("/ai/tools");
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  const content = page.locator("[data-page-content]");
  const create = content.getByRole("button", { name: "新建工具", exact: true });
  await expect(create).toHaveCount(1);
  await expect(header.getByRole("button", { name: "新建工具", exact: true })).toHaveCount(0);
  state.empty = false;
  await page.reload();
  await expect(content.getByRole("button", { name: "新建工具", exact: true })).toHaveCount(1);
  await expect(header.getByRole("button", { name: "新建工具", exact: true })).toHaveCount(0);
});

test("webhook and outbox rows open their own named or composed destination", async ({ page }) => {
  await listFixture(page);
  await page.goto("/webhooks");
  const content = page.locator("[data-page-content]");
  await expect(content.getByText(/hooks.example.invalid/).first()).toBeVisible();
  expect(await content.innerText()).toContain("新消息");
  await expect(content).not.toContainText("message.created");
  await content.getByRole("link", { name: "hooks.example.invalid/incoming", exact: true }).press("Enter");
  await expect(page).toHaveURL(url => url.pathname === `/webhooks/${webhook.id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("hooks.example.invalid/incoming");
  await page.goto("/outbox");
  const blank = content.getByRole("row").filter({ hasText: "发给 3 个会话" }).getByRole("cell").last();
  await expect(blank).toBeEmpty();
  const cell = (await blank.boundingBox())!;
  await page.mouse.click(cell.x + cell.width / 2, cell.y + cell.height / 2);
  await expect(page).toHaveURL(url => url.searchParams.get("outboxID") === outbox[0].id);
  const drawer = page.locator("[data-outbox-detail]");
  await expect(drawer).toContainText("发给 3 个会话");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(drawer).toHaveCount(0);
  await content.getByRole("button", { name: "季度提醒 的操作" }).click();
  await expect(page.getByRole("menuitem", { name: "批准" })).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.keyboard.press("Escape");
  for (const task of outbox) {
    const name = task.name || "发给 3 个会话";
    await content.getByRole("link", { name, exact: true }).press("Enter");
    await expect(page).toHaveURL(url => url.searchParams.get("outboxID") === task.id);
    await expect(drawer).toContainText(name);
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await page.keyboard.press("Escape");
  }
});

const createActions = [
  ["/automations", "automations", "暂无自动化", "创建自动化来总结会话或采集资料。", "新建规则", weekly.name],
  ["/webhooks", "webhooks", "暂无外部推送", "添加推送后，新消息会发往指定网址。", "新建推送", "hooks.example.invalid/incoming"],
  ["/ai/skills", "skills", "暂无技能", "把方法存成技能，供任务重复使用。", "新建技能", "周报整理"],
  ["/admin/apikeys", "apikeys", "没有 API Key", "创建密钥，让外部应用访问实例。", "创建 API Key", keys[0].name],
  ["/admin/storage", "storages", "暂无存储", "添加存储来保存文件。", "添加存储", "Local storage"],
  ["/outbox", "outbox", "暂无发送任务", "在这里查看群发和定时发送的进度。", "新建群发", "季度提醒"],
  ["/admin/remotes", "remotes", "暂无远程实例", "添加实例以查看或共享已授权的账号。", "添加实例", remote.alias],
];
for (const [path, resource, title, sentence, name, item, headerName = name] of createActions) {
  test(`first read, empty action, populated list and retry at ${path}`, async ({ page }) => {
    const state = { empty: true, failed: false };
    await listFixture(page, state);
    const pending = Promise.withResolvers<Route>();
    await page.route(
      url => url.pathname.endsWith(`/v1/${resource}`) && (resource !== "outbox" || url.searchParams.has("before")),
      route => pending.resolve(route),
      { times: 1 },
    );
    await page.goto(path);
    const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
    const primary = page.getByRole("button", { name, exact: true });
    const headerPrimary = header.getByRole("button", { name: headerName, exact: true });
    const content = page.locator("[data-page-content]");
    const emptyPrimary = content.getByRole("button", { name, exact: true });
    const emptyTitle = content.getByText(title, { exact: true });
    const description = content.getByText(sentence, { exact: true });
    const firstRead = await pending.promise;
    try {
      expect(firstRead.request().method()).toBe("GET");
      await expect(content).toBeVisible();
      await expect(emptyTitle.or(description)).toHaveCount(0);
      await expect(emptyPrimary).toHaveCount(0);
    } finally {
      await firstRead.fallback();
    }
    await expect(description).toBeVisible();
    await expect(emptyPrimary).toBeVisible();
    await expect(primary).toHaveCount(1);
    await expect(headerPrimary).toHaveCount(0);
    await emptyPrimary.click();
    await expect(page.getByRole("dialog")).toHaveCount(1);
    await page.keyboard.press("Escape");
    state.empty = false;
    await page.reload();
    await expect(content.getByText(item, { exact: true })).toBeVisible();
    if (["/webhooks", "/ai/skills", "/admin/apikeys", "/admin/storage", "/admin/remotes"].includes(path)) {
      await expect(headerPrimary).toHaveCount(0);
      await expect(emptyPrimary).toHaveCount(1);
    } else {
      await expect(headerPrimary).toBeVisible();
      await expect(page.getByRole("button", { name: headerName, exact: true })).toHaveCount(1);
      if (headerName !== name) await expect(primary).toHaveCount(0);
    }
    state.failed = true;
    await page.reload();
    await expect(page.getByRole("alert").getByRole("button", { name: "重试" }).first()).toBeVisible();
    if (path === "/admin/remotes") await expect(emptyPrimary).toBeVisible();
    else await expect(emptyPrimary).toHaveCount(0);
  });
}

test("first read, empty onboarding, populated single-column workbench and retry at /ai/models", async ({ page }) => {
  const state = { empty: true, failed: false };
  await listFixture(page, state);
  const pending = Promise.withResolvers<Route>();
  await page.route(
    url => url.pathname.endsWith("/v1/modelproviders"),
    route => pending.resolve(route),
    { times: 1 },
  );
  await page.goto("/ai/models");
  const content = page.locator("[data-page-content]");
  const emptyTitle = content.getByText("添加第一个供应商", { exact: true });
  const customProviderButton = content.getByRole("button", { name: "自定义供应商", exact: true });
  const firstRead = await pending.promise;
  try {
    expect(firstRead.request().method()).toBe("GET");
    await expect(content).toBeVisible();
    await expect(emptyTitle).toHaveCount(0);
    await expect(customProviderButton).toHaveCount(0);
  } finally {
    await firstRead.fallback();
  }
  await expect(emptyTitle).toBeVisible();
  await expect(customProviderButton).toBeVisible();
  await expect(content.getByRole("button", { name: "magpie", exact: true })).toBeVisible();
  state.empty = false;
  await page.reload();
  await expect(content.getByText("Local provider", { exact: true }).first()).toBeVisible();
  await expect(content.getByRole("button", { name: "添加供应商", exact: true })).toHaveCount(1);
  state.failed = true;
  await page.reload();
  await expect(page.getByRole("alert").getByRole("button", { name: "重试" }).first()).toBeVisible();
  await expect(content.getByRole("button", { name: "添加供应商", exact: true })).toHaveCount(0);
});

test("first read, empty guidance, populated directory and retry at /entities", async ({ page }) => {
  const state = { empty: true, failed: false };
  await listFixture(page, state);
  const pending = Promise.withResolvers<Route>();
  await page.route(
    url => url.pathname.endsWith("/v1/directory"),
    route => pending.resolve(route),
    { times: 1 },
  );
  await page.goto("/entities");
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  const content = page.locator("[data-page-content]");
  const emptyTitle = content.getByText("暂无联系人与群", { exact: true });
  const description = content.getByText("已接入社交通道同步的联系人与群会显示在这里；本地编程 Agent 等无通讯录通道按会话组织，不会出现在此处。", { exact: true });
  const firstRead = await pending.promise;
  try {
    expect(firstRead.request().method()).toBe("GET");
    await expect(content).toBeVisible();
    await expect(emptyTitle.or(description)).toHaveCount(0);
  } finally {
    await firstRead.fallback();
  }
  await expect(emptyTitle).toBeVisible();
  await expect(description).toBeVisible();
  await expect(header.getByRole("button", { name: "确认身份" })).toHaveCount(0);
  state.empty = false;
  await page.reload();
  await expect(content.getByText("Morgan", { exact: true })).toBeVisible();
  await expect(header.getByRole("button", { name: "确认身份" })).toHaveCount(0);
  state.failed = true;
  await page.reload();
  await expect(page.getByRole("alert").getByRole("button", { name: "重试" }).first()).toBeVisible();
  await expect(emptyTitle).toHaveCount(0);
});

test("empty Channels leads administrators to registration grants and readers to help", async ({ page }) => {
  const state = { empty: true, reader: false };
  const { writes } = await listFixture(page, state);
  await page.goto("/channels");
  await expect(page.getByText("暂无接入账号", { exact: true })).toBeVisible();
  await page.getByRole("link", { name: "管理 API Key" }).click();
  await expect(page).toHaveURL(url => url.pathname === "/admin/apikeys");
  await page.getByRole("button", { name: "创建 API Key" }).click();
  await expect(page.getByRole("dialog").getByRole("switch", { name: "允许 Channel 接入", exact: true })).toBeEnabled();
  state.reader = true;
  await page.goto("/channels");
  await page.getByRole("button", { name: "注册帮助" }).click();
  await expect(page.getByRole("dialog")).toContainText(/管理员.*注册权限/);
  await expect(page.getByRole("link", { name: "管理 API Key" })).toHaveCount(0);
  await expect(page.getByRole("dialog").locator("form")).toHaveCount(0);
  expect(writes).toEqual([]);
});

test("API keys compare grants and protected actions without exposing a credential or resource ID", async ({ page, context }) => {
  const { writes } = await listFixture(page);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/admin/apikeys");
  const row = (index: number) => page.getByRole("row").filter({ hasText: keys[index].name });
  await expect(row(0)).toBeVisible();
  expect(await row(0).innerText()).not.toContain(keys[0].id);
  await row(0).focus();
  await row(0).press("Shift+F10");
  await expect(row(0).getByRole("img", { name: "环境管理" })).toBeVisible();
  await expect(row(0).getByRole("button", { name: /的操作/ })).toHaveCount(0);
  await expect(page.getByRole("menu")).toHaveCount(0);
  await expect(row(1)).not.toContainText(keys[1].id);
  await expect(row(1)).not.toContainText(keys[1].key);
  await expect(row(1)).toContainText("全部账号 · 只读");
  await expect(row(1)).toContainText("启用");
  await expect(row(1).getByRole("img", { name: "环境管理" })).toHaveCount(0);
  await row(1).focus();
  await expect(row(1).getByRole("button", { name: /的操作/ })).toHaveCSS("opacity", "1");
  await expect(row(2)).toContainText("接入权限");
  await expect(row(2)).not.toContainText("允许实例共享账号到本机");
  await row(1).getByRole("button", { name: "复制 API Key" }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(keys[1].key);
  await row(1).getByRole("button", { name: /的操作/ }).click();
  const last = page.getByRole("menuitem").last();
  await expect(last).toHaveText("删除…");
  expect(await last.evaluate(el => el.previousElementSibling?.getAttribute("role"))).toBe("separator");
  expect(await last.evaluate(el => { const swatch = document.createElement("i"); swatch.style.color = "var(--destructive)"; el.append(swatch); const matches = getComputedStyle(swatch).color === getComputedStyle(el).color; swatch.remove(); return matches; })).toBe(true);
  await last.click();
  await page.getByRole("alertdialog").getByRole("button", { name: "取消" }).click();
  await expect(row(0)).toBeVisible();
  await expect(row(1)).toBeVisible();
  expect(writes).toEqual([]);
});

test("an identity has one frame and narrow row and file actions work from the keyboard", async ({ page }) => {
  const { writes } = await listFixture(page);
  await page.setViewportSize({ width: 640, height: 480 });
  await page.goto("/entities");
  const selected = page.getByRole("link", { name: "Morgan", exact: true });
  await expect(selected).toBeVisible();
  expect(await selected.evaluate(el => {
    let frames = 0;
    for (let parent = el.parentElement; parent && !parent.hasAttribute("data-page-content"); parent = parent.parentElement) {
      const css = getComputedStyle(parent);
      if (parseFloat(css.borderLeftWidth) > 0 && parseFloat(css.borderRightWidth) > 0) frames++;
    }
    return frames;
  })).toBe(1);
  await selected.press("Enter");
  await expect(page).toHaveURL(url => url.pathname === "/entities" && url.searchParams.get("uri") === entities[1].identityURI);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("人与群");
  await expect(page.getByRole("region", { name: "Morgan" }).getByRole("heading", { level: 2 })).toHaveText("Morgan");
  await page.goto("/admin/remotes");
  const lab = page.getByRole("row").filter({ hasText: "Lab" });
  const more = lab.getByRole("button", { name: "Lab 的操作" });
  await expect(more).toBeInViewport();
  await expect(more).toHaveCSS("opacity", "1");
  await lab.press("Shift+F10");
  await page.getByRole("menuitem", { name: "设置 Lab 的别名" }).press("Enter");
  await expect(page.getByRole("dialog").getByLabel("本地别名")).toHaveValue(remote.alias);
  await page.keyboard.press("Escape");
  await page.goto("/uploads");
  await page.route("**/api/v1/files?*", route => route.fulfill({ json: { code: "ok", data: { items: [], pagination: {} } } }));
  await page.reload();
  await expect(page.getByText("暂无文件")).toBeVisible();
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  await expect(header.getByRole("button", { name: "选择文件" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "选择文件" })).toHaveCount(1);
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("button", { name: "选择文件" }).click()]);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await chooser.setFiles([]);
  await header.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "从网址导入" }).click();
  await expect(page.getByRole("dialog", { name: "从网址导入" })).toBeVisible();
  expect(writes).toEqual([]);
});

test("short-list Outbox and Entities drawers fill the viewport height and keep primary controls reachable", async ({ page }) => {
  await listFixture(page);
  const shortDraft = {
    ...outbox[1],
    authorChoice: 0,
    candidates: [{ position: 0, contents: [{ type: "text", content: "明天上午十点同步项目进度。" }] }],
    targets: [{ position: 0, channelID: "lab", sessionID: "room", status: "pending" }],
  };
  await page.route("**/api/v1/outbox**", async route => {
    const request = route.request();
    if (request.method() !== "GET") return route.fallback();
    const pathname = new URL(request.url()).pathname;
    if (pathname === "/api/v1/outbox") {
      return route.fulfill({ json: { code: "ok", data: { items: [shortDraft], pagination: {} } } });
    }
    if (pathname === `/api/v1/outbox/${shortDraft.id}`) {
      return route.fulfill({ json: { code: "ok", data: shortDraft } });
    }
    return route.fallback();
  });

  const viewports = [
    { width: 1024, height: 768, minHeight: 400 },
    { width: 800, height: 600, minHeight: 400 },
    { width: 640, height: 480, minHeight: 350 },
    { width: 480, height: 640, minHeight: 400 },
  ];

  for (const vp of viewports) {
    await page.setViewportSize({ width: vp.width, height: vp.height });

    await page.goto("/outbox");
    await page.getByRole("link", { name: shortDraft.name!, exact: true }).click();
    const outboxDrawer = page.locator("[data-outbox-detail]");
    await expect(outboxDrawer).toBeVisible();
    const approveButton = outboxDrawer.getByRole("button", { name: "确认发送 (1)", exact: true });
    await expect(approveButton).toBeAttached();
    const outboxBox = await outboxDrawer.boundingBox();
    const approveBox = await approveButton.boundingBox();
    expect(outboxBox, `outbox drawer box at ${vp.width}x${vp.height}`).not.toBeNull();
    expect(outboxBox!.height, `outbox drawer height at ${vp.width}x${vp.height}`).toBeGreaterThanOrEqual(vp.minHeight);
    await expect(approveButton).toBeVisible();
    expect(approveBox, `approve button box at ${vp.width}x${vp.height}`).not.toBeNull();
    expect(approveBox!.y).toBeGreaterThanOrEqual(outboxBox!.y);
    expect(approveBox!.y + approveBox!.height).toBeLessThanOrEqual(outboxBox!.y + outboxBox!.height + 1);
    await approveButton.click({ trial: true });
    const approveHit = await approveButton.evaluate(el => {
      const rect = el.getBoundingClientRect();
      const target = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
      return target === el || el.contains(target);
    });
    expect(approveHit, `approve button hit-test at ${vp.width}x${vp.height}`).toBe(true);

    await page.goto("/entities");
    await page.getByRole("link", { name: "Morgan", exact: true }).click();
    const entityDrawer = page.locator("[data-entity-archive-drawer]");
    await expect(entityDrawer).toBeVisible();
    const noteArea = entityDrawer.getByRole("textbox", { name: "档案摘要", exact: true });
    await expect(noteArea).toBeAttached();
    const entityBox = await entityDrawer.boundingBox();
    const noteBox = await noteArea.boundingBox();
    expect(entityBox, `entity drawer box at ${vp.width}x${vp.height}`).not.toBeNull();
    expect(entityBox!.height, `entity drawer height at ${vp.width}x${vp.height}`).toBeGreaterThanOrEqual(vp.minHeight);
    await expect(noteArea).toBeVisible();
    expect(noteBox, `entity note box at ${vp.width}x${vp.height}`).not.toBeNull();
    expect(noteBox!.y).toBeGreaterThanOrEqual(entityBox!.y);
    expect(noteBox!.y + noteBox!.height).toBeLessThanOrEqual(entityBox!.y + entityBox!.height + 1);
    await noteArea.click({ trial: true });
  }
});
