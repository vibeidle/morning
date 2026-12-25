import { expect, test, type Locator, type Page } from "@playwright/test";
import { workspaceChinese as labels } from "../src/locales/workspace";
import { entities, listFixture, weekly } from "./list-fixture";

const multiArgPlugins = {
  items: [
    {
      name: "demo",
      enabled: true,
      functions: [
        {
          name: "demo.write",
          description: "Write a follow-up",
          inputSchema: { type: "object", required: ["message"], properties: { message: { type: "string" } } },
          parameters: { file: "file", table: "table" },
          poolOutput: false,
        },
        { name: "demo.reports.write" },
      ],
      documents: [],
    },
    { name: "demo.reports", enabled: true, functions: [{ name: "demo.reports.prepare" }], documents: [] },
  ],
};

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await listFixture(page);
});

async function openEdit(page: Page) {
  await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "编辑全部设置", exact: true }).click();
  await expect(page).toHaveURL(/\/automations\/[^/]+\/edit$/);
  const form = page.getByRole("form", { name: "编辑规则表单" });
  await expect(form).toBeVisible();
  return form;
}

async function expectArgumentsHint(form: Locator) {
  await expect(form.getByRole("group", { name: "资料参数", exact: true })).toBeVisible();
  const hint = form.getByText(/选择已有资料路径/);
  await expect(hint).toHaveCount(1);
  await expect(hint).toBeVisible();
}

test("TestS11aAutomationFormOrder", async ({ page }) => {
  await page.route("**/api/v1/plugins", route => route.fulfill({ json: { code: "ok", data: multiArgPlugins } }));
  await page.route("**/api/v1/channels?*", route => route.fulfill({ json: { code: "ok", data: { items: [
    { id: "ch_local", name: "local", online: true, remote: false },
  ], pagination: {} } } }));
  await page.route("**/api/v1/channels/ch_local/tools*", route => route.fulfill({ json: { code: "ok", data: { items: [{ name: "session.list" }], pagination: {} } } }));
  await page.route("**/api/v1/directory*", route => route.fulfill({ json: { code: "ok", data: { items: entities.map(entity => ({ ...entity, name: "Alex" })), pagination: {}, coverage: { excludedChannels: [] } } } }));
  let saved: Record<string, unknown> = weekly;
  await page.route("**/api/v1/automations", route => {
    if (route.request().method() === "GET") return route.fallback();
    const draft = route.request().postDataJSON();
    const argumentPaths = { file: draft.action.arguments?.file?.path, table: draft.action.arguments?.table?.path };
    saved = { ...draft, id: weekly.id, argumentPaths, action: { ...draft.action, arguments: {
      file: { ref: { nodeID: "node_file", admissionPath: argumentPaths.file } }, table: { ref: { nodeID: "node_table", admissionPath: argumentPaths.table } },
    } } };
    return route.fulfill({ json: { code: "ok", data: saved } });
  });
  await page.route(`**/api/v1/automations/${weekly.id}`, route => route.fulfill({ json: { code: "ok", data: saved } }));
  await page.goto("/automations");
  await page.getByRole("button", { name: "新建规则", exact: true }).click();
  await expect(page).toHaveURL(/\/automations\/new$/);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  const form = page.getByRole("form", { name: "新建规则表单" });
  const name = form.getByRole("textbox", { name: "名称" });
  await form.getByRole("radiogroup", { name: "执行方式" }).getByRole("radio", { name: "插件", exact: true }).click();
  const action = form.getByLabel("已安装函数");
  await expect(action).toBeVisible();
  await expect(action).toBeEnabled();
  await name.fill("Quarterly follow-up");
  await action.selectOption("demo.write");
  await expect(action.getByRole("option", { name: "demo · demo.write — Write a follow-up", selected: true })).toBeEnabled();
  const message = form.getByRole("textbox", { name: "message" });
  const file = form.getByLabel("文件参数");
  const table = form.getByLabel("数据表参数");
  const addSource = form.getByRole("button", { name: "添加账号" });
  const advanced = form.getByText("高级设置", { exact: true });
  const allow = form.getByRole("button", { name: "允许触发的主体" });
  const deny = form.getByRole("button", { name: "禁止触发的主体" });
  const recentMessages = form.getByLabel("预加载最近消息条数");
  await expect(form.getByLabel("输出目录参数")).toBeHidden();
  await expect(recentMessages).toBeHidden();
  await expect(allow).toBeHidden();
  await expect(deny).toBeHidden();
  await expectArgumentsHint(form);
  const orderedFields = [name, addSource, action, message, file, table, advanced];
  const boxes = await Promise.all(orderedFields.map(field => field.boundingBox()));
  for (const [index, box] of boxes.entries()) {
    if (!index) continue;
    const previous = boxes[index - 1]!;
    expect(box!.y > previous.y || (box!.y === previous.y && box!.x > previous.x), `Visible field order at ${index}`).toBe(true);
  }
  await advanced.click();
  await expect(recentMessages).toBeVisible();
  await expect(form.getByText("允许触发的主体", { exact: true })).toBeVisible();
  await expect(form.getByText("禁止触发的主体", { exact: true })).toBeVisible();
  for (const [button, index] of [[allow, 1], [deny, 0]] as const) {
    await button.click();
    const people = page.getByRole("dialog", { name: "选择触发发信人" }).getByRole("listitem").filter({ hasText: "Alex" });
    await expect(people).toHaveCount(2);
    for (const person of await people.all()) await expect(person).toBeVisible();
    await people.nth(index).getByRole("button", { name: "添加" }).click();
  }
  await advanced.click();
  await message.fill("Review stalled invoices");
  await file.fill("/topic/reports/q1.md");
  await table.fill("/topic/tables/customers");
  await addSource.click();
  await form.getByRole("combobox", { name: "账号", exact: true }).selectOption({ label: "local" });
  await form.getByText(/手动输入 Session ID/).click();
  const sessions = form.getByPlaceholder(/会话 ID/);
  await sessions.fill("session_q1");
  await sessions.press("Enter");
  await page.setViewportSize({ width: 640, height: 480 });
  await name.focus();
  await expect(form.getByRole("button", { name: /创建规则/ })).toBeInViewport({ ratio: 1 });
  const submitted = page.waitForRequest(request => request.method() === "POST" && new URL(request.url()).pathname === "/api/v1/automations");
  await form.getByRole("button", { name: /创建规则/ }).click();
  expect((await submitted).postDataJSON()).toEqual({
    name: "Quarterly follow-up", botID: "", trigger: "message", enabled: true, permissionMode: "standard", recentMessages: 0, messageFilters: [{ mentionSelf: true }],
    sessionRules: [{ channelID: "ch_local", sessionIDs: ["session_q1"] }], senders: { allow: [entities[1].identityURI], deny: [entities[0].identityURI] },
    action: { kind: "function", function: "demo.write", input: { message: "Review stalled invoices" }, arguments: { file: { path: "/topic/reports/q1.md" }, table: { path: "/topic/tables/customers" } } },
  });
  await expect(page).toHaveURL(new RegExp(`/automations/${weekly.id}$`));
  const edit = await openEdit(page);
  await expectArgumentsHint(edit);
  for (const [label, value] of [["文件参数", "/topic/reports/q1.md"], ["数据表参数", "/topic/tables/customers"]]) {
    const target = edit.getByRole("textbox", { name: label });
    await expect(target).toBeVisible();
    await expect(target).toHaveValue(value);
  }
  await expect(edit.getByLabel("输出目录参数")).toBeHidden();
});

test("edit shows moved, renamed and missing targets in order and sends their saved refs", async ({ page }) => {
  const bindings = {
    file: { ref: { nodeID: "node_file", admissionPath: "/data/report.md" } },
    outputDir: { ref: { nodeID: "node_dir", admissionPath: "/topic/old" } },
    table: { ref: { nodeID: "node_table", admissionPath: "/topic/deleted.data" } },
  };
  const task = { ...weekly, action: { ...weekly.action, input: { message: "Saved" }, arguments: bindings },
    argumentPaths: { file: "/topic/moved/report.md", outputDir: "/topic/renamed" } };
  await page.route(`**/api/v1/automations/${weekly.id}`, route => route.fulfill({ json: { code: "ok", data: task } }));
  await page.goto(`/automations/${weekly.id}`);
  const form = await openEdit(page);
  const message = form.getByRole("textbox", { name: "message" });
  await message.fill("Edited");
  await expectArgumentsHint(form);
  for (const [label, value] of [["文件参数", task.argumentPaths.file], ["输出目录参数", task.argumentPaths.outputDir], ["数据表参数", bindings.table.ref.admissionPath]]) {
    const target = form.getByRole("textbox", { name: label });
    await page.keyboard.press("Tab");
    await expect(target).toBeFocused();
    await expect(target).toBeVisible();
    await expect(target).toHaveValue(value);
    await expect(target).not.toBeEditable();
  }
  const saved = page.waitForRequest(request => request.method() === "PUT" && new URL(request.url()).pathname === `/api/v1/automations/${weekly.id}`);
  await form.getByRole("button", { name: /保存/ }).click();
  expect((await saved).postDataJSON()).toEqual({
    action: { kind: "function", function: "demo.write", input: { message: "Edited" }, arguments: bindings },
  });
});

for (const change of ["input", "function"] as const) {
  test(`editing the ${change} preserves or clears saved refs cleanly after paths move during editing`, async ({ page }) => {
    const bindings = {
      file: { ref: { nodeID: "node_only", admissionPath: "" } },
      outputDir: { ref: { nodeID: "node_moved", admissionPath: "/topic/reports" } },
      table: { ref: { nodeID: "node_deleted", admissionPath: "/topic/original.data" } },
    };
    const task = { ...weekly, action: { ...weekly.action, input: { message: "Saved" }, arguments: bindings } };
    let argumentPaths: { outputDir: string; table?: string } = { outputDir: "/topic/reports", table: "/topic/renamed.data" };
    const path = `/api/v1/automations/${weekly.id}`;
    await page.route(`**${path}`, route => {
      if (route.request().method() === "PUT") return route.fulfill({ json: { code: "ok", data: { ...task, ...route.request().postDataJSON(), argumentPaths } } });
      return route.fulfill({ json: { code: "ok", data: { ...task, argumentPaths } } });
    });
    await page.clock.install();
    await page.goto(`/automations/${weekly.id}`);
    const form = await openEdit(page);
    await form.getByRole("textbox", { name: "message" }).fill("Edited");
    if (change === "function") await form.getByLabel("已安装函数").selectOption("demo.reports.write");
    argumentPaths = { outputDir: "/topic/archive" };
    const refreshed = page.waitForResponse(response => response.request().method() === "GET" && new URL(response.url()).pathname === path);
    await page.clock.fastForward(16_000);
    await page.evaluate(() => {
      window.dispatchEvent(new Event("offline"));
      window.dispatchEvent(new Event("online"));
    });
    await refreshed;
    const submitted = page.waitForRequest(request => request.method() === "PUT" && new URL(request.url()).pathname === path);
    await form.getByRole("button", { name: /保存/ }).click();
    const sent = (await submitted).postDataJSON();
    expect(sent.action.input).toEqual({ message: "Edited" });
    expect(sent.action.function).toBe(change === "function" ? "demo.reports.write" : weekly.action.function);
    if (change === "input") {
      expect(sent.action.arguments).toEqual(bindings);
      await expect(page).toHaveURL(new RegExp(`/automations/${weekly.id}$`));
      const edit = await openEdit(page);
      for (const [label, value] of [["文件参数", bindings.file.ref.nodeID], ["输出目录参数", "/topic/archive"], ["数据表参数", bindings.table.ref.admissionPath]]) {
        const field = edit.getByRole("textbox", { name: label });
        await expect(field).toBeVisible();
        await expect(field).toHaveValue(value);
      }
    } else {
      expect(sent.action.arguments).toBeUndefined();
      await expect(page).toHaveURL(new RegExp(`/automations/${weekly.id}$`));
    }
  });
}

for (const mode of ["create", "edit"] as const) {
  test(`${mode} keeps a rejected save and its draft on the form page for retry`, async ({ page }) => {
    const create = mode === "create";
    if (create) await page.route("**/api/v1/plugins", route => route.fulfill({ json: { code: "ok", data: multiArgPlugins } }));
    const endpoint = `/api/v1/automations${create ? "" : `/${weekly.id}`}`;
    const reason = create ? "Parameter file: Expected an absolute virtual path. Use an absolute virtual path or ref to an existing writable document." : "Schedule conflict with service policy";
    const refusals = [{ status: 400, json: { code: "common.invalid_argument", message: reason } }, create
      ? { status: 403, json: { code: "auth.admin_required", message: "Administrator access required" } }
      : { status: 404, json: { code: "automation.target_missing", message: "Bound target is missing", data: { reason: "target_missing" } } }];
    const writes: string[] = [];
    await page.route(`**${endpoint}`, async route => {
      if (route.request().method() === "GET") return route.fallback();
      writes.push(route.request().postData()!);
      return route.fulfill(refusals[writes.length - 1] ?? { json: { code: "ok", data: { ...weekly, ...route.request().postDataJSON() } } });
    });
    await page.goto(create ? "/automations" : `/automations/${weekly.id}`);
    if (create) await page.getByRole("button", { name: "新建规则", exact: true }).click();
    const form = create ? page.getByRole("form", { name: "新建规则表单" }) : await openEdit(page);
    const name = form.getByRole("textbox", { name: "名称" });
    if (create) {
      await form.getByRole("radiogroup", { name: "触发方式" }).getByRole("radio", { name: /手动/ }).click();
      await form.getByRole("radiogroup", { name: "执行方式" }).getByRole("radio", { name: "插件", exact: true }).click();
    }
    const action = form.getByLabel("已安装函数");
    const field = form.getByRole("textbox", { name: create ? "文件参数" : "时间规则" });
    const value = create ? "relative.md" : "0 10 * * 1";
    await name.fill("Unsaved review");
    if (create) await action.selectOption("demo.write");
    const message = form.getByRole("textbox", { name: "message" });
    await message.fill("Keep this draft");
    await field.fill(value);
    const save = form.getByRole("button", { name: create ? /创建规则/ : /保存/ });
    for (const refusal of refusals) {
      await save.click();
      const error = form.getByRole("alert").filter({ hasText: refusal.json.message });
      await expect(error).toBeVisible();
      await expect(error).toBeFocused();
      await expect(action).not.toHaveAttribute("aria-invalid", "true");
      await expect(field).not.toHaveAttribute("aria-invalid", "true");
      await expect(page.locator("[data-sonner-toast]")).toHaveCount(0);
      await expect(name).toHaveValue("Unsaved review");
      await expect(message).toHaveValue("Keep this draft");
      await expect(field).toHaveValue(value);
    }
    expect(writes[1]).toBe(writes[0]);
    await field.fill(create ? "/topic/report.md" : "0 9 * * *");
    await save.click();
    await expect(page).toHaveURL(new RegExp(`/automations/${weekly.id}$`));
    expect(JSON.parse(writes[2])).toMatchObject({ name: "Unsaved review", ...(create
      ? { action: { arguments: { file: { path: "/topic/report.md" } } } }
      : { cron: "0 9 * * *" }) });
  });
}

test("create focuses the in-place function error while its first catalog read is pending", async ({ page }) => {
  let release!: () => void;
  const catalog = new Promise<void>(resolve => { release = resolve; });
  await page.route("**/api/v1/plugins", async route => { await catalog; await route.fallback(); });
  try {
    await page.goto("/automations/new");
    const form = page.getByRole("form", { name: "新建规则表单" });
    await form.getByRole("radiogroup", { name: "触发方式" }).getByRole("radio", { name: /手动/ }).click();
    await form.getByRole("radiogroup", { name: "执行方式" }).getByRole("radio", { name: "插件", exact: true }).click();
    const action = form.getByLabel("已安装函数");
    await expect(action).toBeDisabled();
    await form.getByRole("textbox", { name: "名称" }).fill("Pending review");
    await form.getByRole("button", { name: /创建规则/ }).click();
    const error = form.getByRole("alert").filter({ hasText: "请选择可用函数" });
    await expect(error).toBeVisible();
    await expect(error).toBeFocused();
    release();
    await expect(action).toBeEnabled();
    await page.keyboard.press("Shift+Tab");
    await expect(action).toBeFocused();
    await action.selectOption("demo.write");
    await expect(form.getByRole("textbox", { name: "message" })).toBeVisible();
  } finally { release(); }
});

test("edit focuses its invalid schedule and saves the original function while the catalog is pending", async ({ page }) => {
  let release!: () => void;
  const catalog = new Promise<void>(resolve => { release = resolve; });
  await page.route("**/api/v1/plugins", async route => { await catalog; await route.fallback(); });
  const task = { ...weekly, action: { kind: "function", function: "removed.review", input: { count: 0 }, arguments: {
    table: { ref: { nodeID: "node_missing", admissionPath: "/topic/old.data" } },
  } } };
  await page.route(`**/api/v1/automations/${weekly.id}`, route => {
    if (route.request().method() === "PUT") return route.fulfill({ json: { code: "ok", data: { ...task, ...route.request().postDataJSON() } } });
    return route.fulfill({ json: { code: "ok", data: task } });
  });
  try {
    await page.goto(`/automations/${weekly.id}`);
    const form = await openEdit(page);
    const action = form.getByLabel("已安装函数");
    await expect(action).toBeDisabled();
    await expect(action).toHaveValue(task.action.function);
    const cron = form.getByRole("textbox", { name: "时间规则" });
    await cron.fill("not a schedule");
    const save = form.getByRole("button", { name: /保存/ });
    await save.click();
    await expect(cron).toBeFocused();
    await expect(form.getByRole("alert")).toBeVisible();
    await expect(action).not.toHaveAttribute("aria-invalid", "true");
    await cron.fill("0 8 * * 1");
    const submitted = page.waitForRequest(request => request.method() === "PUT");
    await save.click();
    expect((await submitted).postDataJSON()).toEqual({ cron: "0 8 * * 1" });
    await expect(page).toHaveURL(new RegExp(`/automations/${weekly.id}$`));
  } finally { release(); }
});
