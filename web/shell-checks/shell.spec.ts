import { expect, test, type Page } from "@playwright/test";
import { workspaceChinese as labels } from "../src/locales/workspace";
import { formatRelative } from "../src/lib/utils";
import { sharedChinese } from "../src/locales/shared";
import { requestID } from "./request-id";

const settings = [
  ["/channels", "通道"], ["/webhooks", "外部推送"], ["/ai/models", "模型"], ["/ai/skills", "技能"], ["/ai/tools", "工具"],
  ["/plugins", "插件"], ["/admin/remotes", "远程实例"], ["/admin/apikeys", "API Key"], ["/admin/storage", "存储"], ["/admin/system", "通用"], ["/admin/network", "网关"], ["/admin/about", "关于"],
];

const suffix = "01m80000000000000000000000";
const channel = { id: `ch_${suffix}`, name: "演示账号", displayName: "演示账号", type: "mock", online: false };
const session = { id: `session_${suffix}`, channelID: channel.id, name: "季度讨论", content: "" };
const automation = { id: `task_${suffix}`, name: "每周一整理客户回访", trigger: "manual", enabled: true, action: { kind: "function", function: "example.collect" }, sessionRules: [], events: [] };
const step = { id: `step_${suffix}`, name: "整理本周回访", status: "succeeded" };
const run = { id: `run_${suffix}`, automationID: automation.id, originKind: "automation", status: "succeeded", config: { name: automation.name }, steps: [step], completedSteps: 1, totalSteps: 1 };
const webhook = { id: `wh_${suffix}`, url: "http://127.0.0.1:9/hook", events: [], sessionRules: [] };
const entity = { identityURI: `morning://channels/${channel.id}/contacts/local`, channelID: channel.id, channelType: channel.type, kind: "contact", sourceID: "local", name: "张老师", refCount: 0, orphaned: false };
const entityRoute = `/entities?uri=${encodeURIComponent(entity.identityURI)}`;
const record = { id: `as_${suffix}`, lastSeq: 1, createdAt: "2020-06-15T12:00:00" };
const recordFallback = `过程记录 · ${formatRelative(record.createdAt, new Date(), sharedChinese)}`;
const pluginDigest = "a".repeat(64);
const pluginPage = { id: "main", title: "季度看板" };
const plugin = {
  name: "shell.example",
  enabled: true,
  description: "",
  documents: [],
  functions: [],
  ui: { digest: pluginDigest, pages: [pluginPage] },
};
const paged = (items: unknown[] = []) => ({ items, pagination: { has_more_before: false, has_more_after: false } });
let tableID: string;

function routes() {
  return [
    ["/", "聊天"], ["/assistant", "聊天"], [`/assistant/${session.id}`, session.name], ["/chat", "聊天"], [`/chat/${channel.id}`, channel.name], [`/chat/${channel.id}/${session.id}`, session.name],
    ["/workspace", "资料库"], [`/workspace?nodeID=${tableID}`, "Customers"], ["/workspace?path=/topic/Weekly.md", "Weekly"], ["/uploads", "文件与附件"], ["/automations", "自动化"], [`/automations/${automation.id}`, automation.name],
    ["/runs", "自动化"], [`/runs/${run.id}`, automation.name], ["/agent-sessions", "过程记录"], [`/agent-sessions/${record.id}`, recordFallback], ["/entities", "人与群"], [entityRoute, "人与群"],
    ["/outbox", "自动化"], ...settings, [`/channels/${channel.id}`, channel.name], [`/webhooks/${webhook.id}`, "127.0.0.1:9/hook"], [`/plugins/${plugin.name}/${pluginPage.id}`, pluginPage.title], ["/nope-404", "找不到这个页面"],
  ];
}

async function shellObjects(page: Page) {
  await page.route("**/api/v1/**", async route => {
    const url = new URL(route.request().url());
    const path = url.pathname.slice("/api/v1/".length);
    const objects: Record<string, unknown> = {
      channels: paged([channel]), [`channels/${channel.id}`]: channel, [`channels/${channel.id}/sessions`]: paged([session]), [`channels/${channel.id}/sessions/${session.id}`]: session,
      automations: paged([automation]), [`automations/${automation.id}`]: automation, [`automations/${automation.id}/sessions`]: paged(), [`chat/sessions/${session.id}`]: session,
      runs: paged([run]), [`runs/${run.id}`]: run, [`webhooks/${webhook.id}`]: webhook, directory: { ...paged([entity]), coverage: { excludedChannels: [] } }, ["identities/references"]: paged(),
      [`stepruns/${step.id}`]: { ...step, agentSessions: [{ sessionID: record.id, inputEntryID: "input", status: "succeeded" }] },
      agentsessions: paged([record]), [`agentsessions/${record.id}`]: record, [`agentsessions/${record.id}/entries`]: paged([{ id: "input", role: "user", content: [{ role: "user", parts: [{ type: "text", text: "整理回访记录" }] }] }]),
      plugins: { items: [plugin] },
    };
    if (path === "identities/detail" && url.searchParams.get("uri") === entity.identityURI) return route.fulfill({ json: { code: "ok", data: { ...entity, note: "", hasIdentityRow: false } } });
    if (path === `views/plugin/${plugin.name}/${pluginPage.id}/${pluginDigest}`) return route.fulfill({ contentType: "text/html", body: "<p>季度看板</p>" });
    const data = objects[path] ?? (path.startsWith(`channels/${channel.id}/`) || path.startsWith(`chat/sessions/${session.id}/`) ? paged() : undefined);
    if (data !== undefined) return route.fulfill({ json: { code: "ok", data } });
    if (path === "workspace/files" && (url.searchParams.get("path") === "/topic/Weekly.md" || url.searchParams.get("nodeID") === "shell-document")) {
      return route.fulfill({ json: { code: "ok", data: { id: "shell-document", kind: "document", path: "/topic/Weekly.md", content: "每周简报", etag: "shell-v1" } } });
    }
    return route.continue();
  });
}

test.beforeAll(async ({ request }) => {
  const response = await request.post("/api/v1/workspace/tables", { headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` },
    data: { path: `/data/shell-${crypto.randomUUID()}.data`, name: "Customers", fields: [{ name: "Name", kind: "text", primary: true }] } });
  expect(response.ok()).toBe(true);
  const { data } = await response.json();
  expect(data.status).toBe("committed");
  tableID = data.items[0].nodeID;
});

test.beforeEach(async ({ page }) => {
  const response = await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
  expect(response.ok()).toBe(true);
  await shellObjects(page);
});

test("every console route has one page or object title", async ({ page }) => {
  for (const [path, title] of routes()) {
    await page.goto(path);
    const heading = page.getByRole("heading", { level: 1 });
    await expect(heading, path).toHaveText([title]);
    await expect(heading, path).not.toHaveText(/\b[a-z]{2,8}_[0-9a-z]{20,}\b/);
    await expect(heading, path).toBeVisible();
    expect(new URL(page.url()).pathname, path).toBe(path === "/" ? "/assistant" : path.split("?")[0]);
    if (path.includes(`nodeID=${tableID}`)) await expect(page.getByRole("tab", { selected: true })).toBeVisible();
    if (path === entityRoute) await expect(page.getByRole("region", { name: entity.name }).getByRole("heading", { level: 2 })).toHaveText(entity.name);
  }
});

test("a webhook with a non-text name opens by host and path and remains editable", async ({ page }) => {
  await page.route(`**/api/v1/webhooks/${webhook.id}`, route => route.fulfill({ json: { code: "ok", data: { ...webhook, url: "http://127.0.0.1:9/review", metadata: { name: { "zh-CN": "月报" } } } } }));
  await page.goto(`/webhooks/${webhook.id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("127.0.0.1:9/review");
  await expect(page.getByRole("button", { name: "编辑", exact: true })).toBeEnabled();
});

test("Library directory titles preserve names and resolve an Assistant's default directory", async ({ page }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const response = await page.request.post("/api/v1/chat/sessions", { headers, data: { name: "审查会话" } });
  expect(response.ok()).toBe(true);
  const { data: assistant } = await response.json();
  const parent = `/topic/shell-${crypto.randomUUID()}`;
  const sessionPath = `/Chat/${assistant.id}`;
  const receipt = await page.request.post("/api/v1/workspace/files/apply-patch", {
    headers: { ...headers, "Content-Type": "text/plain" }, data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n*** Add Directory: /Chat\n*** Add Directory: ${parent}\n*** Add Directory: ${parent}/归档.md\n*** Add Directory: ${sessionPath}\n*** End Patch\n`,
  });
  expect((await receipt.json()).data.status).toBe("committed");
  const heading = page.getByRole("heading", { level: 1 });
  await page.goto(`/workspace?${new URLSearchParams({ path: sessionPath })}`);
  await expect.soft(heading).toHaveText("审查会话");
  await page.route(`**/api/v1/chat/sessions/${assistant.id}`, route => route.fulfill({ json: { code: "ok", data: { id: assistant.id } } }));
  await page.reload();
  await expect.soft(heading).toHaveText("助手会话目录");
  await page.goto(`/workspace?${new URLSearchParams({ path: `${parent}/归档.md` })}`);
  await expect(heading).toHaveText("归档.md");
});

test("opening Chat from a Channel keeps the alias and source display name", async ({ page }) => {
  const account = { ...channel, alias: "业务线", name: "sales-west", displayName: "西区销售" };
  await page.route("**/api/v1/channels?*", route => route.fulfill({ json: { code: "ok", data: paged([account]) } }));
  await page.route(`**/api/v1/channels/${account.id}`, route => route.fulfill({ json: { code: "ok", data: account } }));
  await page.goto(`/channels/${account.id}`);
  const heading = page.getByRole("heading", { level: 1 });
  await expect(heading).toHaveText("业务线 · 西区销售");
  await page.getByRole("complementary", { name: "会话列表" }).getByRole("link", { name: new RegExp(session.name) }).click();
  await expect(page).toHaveURL(url => url.pathname === `/chat/${account.id}/${session.id}`);
  await expect(heading).toHaveText(session.name);
  await page.getByRole("navigation", { name: "面包屑导航" }).getByRole("link", { name: "业务线 · 西区销售" }).click();
  await expect(page).toHaveURL(url => url.pathname === `/channels/${account.id}`);
  await expect(heading).toHaveText("业务线 · 西区销售");
});

test("an API Run uses the local function name of a dotted plugin package", async ({ page }) => {
  const data = { ...run, automationID: "", originKind: "api", config: { plugin: { package: "weekly.review", name: "weekly.review.collect" } } };
  await page.route(`**/api/v1/runs/${run.id}`, route => route.fulfill({ json: { code: "ok", data } }));
  await page.goto(`/runs/${run.id}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("weekly.review 插件的 collect");
});

test("webhook and automation create and edit forms fit the readable width", async ({ page }) => {
  for (const [path, label] of [["/webhooks", "新建推送"], [`/webhooks/${webhook.id}`, "编辑"], ["/automations", "新建规则"], [`/automations/${automation.id}`, "编辑"]]) {
    await page.goto(path);
    if (path === `/automations/${automation.id}`) {
      await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
      await page.getByRole("menuitem", { name: label }).click();
    } else {
      await page.getByRole("button", { name: label, exact: true }).click();
    }
    const form = page.getByRole("dialog").locator("form");
    await expect(form).toBeVisible();
    expect.soft(await form.evaluate((element: HTMLElement) => element.offsetWidth), `${path} visible form width`).toBeLessThanOrEqual(680);
  }
  await page.goto(`/runs/${run.id}`);
  const stepButton = page.getByRole("button", { name: new RegExp(step.name) });
  await stepButton.click();
  await expect(stepButton).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("Library tables and documents fill the main area while lists keep gutters", async ({ page }) => {
  for (const [width, height] of [[1440, 900], [1024, 768], [640, 480]]) {
    await page.setViewportSize({ width, height });
    for (const [path, title] of [[`/workspace?nodeID=${tableID}`, "Customers"], ["/workspace?path=/topic/Weekly.md", "Weekly"], ["/admin/apikeys", "API Key"]]) {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toHaveText(title);
      const main = (await page.getByRole("main").boundingBox())!;
      const subnav = width >= 960 ? await page.getByRole("complementary", { name: path.startsWith("/workspace") ? "资料库" : "设置", exact: true }).boundingBox() : null;
      const containerLeft = subnav ? subnav.x + subnav.width : main.x;
      const frame = (await page.locator("[data-page-content]").boundingBox())!;
      const gutter = path === "/admin/apikeys" ? (width >= 720 ? 24 : 16) : 0;
      expect.soft(frame.x - containerLeft, `${title} left gutter at ${width}`).toBe(gutter);
      expect.soft(main.x + main.width - frame.x - frame.width, `${title} right gutter at ${width}`).toBe(gutter);
    }
  }
});

test("agent records show the parent Run in the breadcrumb only when opened from its step", async ({ page }) => {
  const heading = page.getByRole("heading", { level: 1 });
  await page.goto(`/runs/${run.id}`);
  await expect(heading).toHaveText(automation.name);
  await page.getByRole("button", { name: new RegExp(step.name) }).click();
  await page.getByRole("button", { name: "查看步骤输入 / 输出" }).click();
  const recordFromStep = page.getByRole("link", { name: /过程记录/ }).last();
  await expect(recordFromStep).toHaveAttribute("href", `/agent-sessions/${record.id}?inputEntryID=input`);
  await recordFromStep.click();
  await expect(page.getByRole("button", { name: /整理回访记录/ })).toBeVisible();
  await expect(heading).toHaveText("过程记录");
  await expect(page.getByRole("region", { name: labels.ShellPageHeader, exact: true }).getByRole("button", { name: automation.name })).toBeVisible();
  await page.getByRole("link", { name: "查看全部" }).click();
  await expect(page).toHaveURL(url => url.pathname === `/agent-sessions/${record.id}` && !url.search);
  await expect(heading).toHaveText("过程记录");
  await page.goto("/agent-sessions");
  const recordLink = page.getByRole("link", { name: recordFallback, exact: true });
  await expect(recordLink).toHaveAttribute("href", `/agent-sessions/${record.id}`);
  await recordLink.click();
  await expect(heading).toHaveText(recordFallback);
});

test("each header has at most one accent action and successful empty lists own their create action", async ({ page }) => {
  const creates: Record<string, string> = { "/automations": "新建规则", "/admin/apikeys": "创建 API Key", "/uploads": "选择文件", "/ai/models": "自定义供应商", "/plugins": "安装" };
  for (const [path, title] of routes()) {
    await page.goto(path);
    const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(title);
    const actions = await header.evaluate(element => {
      const swatch = document.createElement("span");
      swatch.style.backgroundColor = "var(--primary)";
      element.append(swatch);
      const accent = getComputedStyle(swatch).backgroundColor;
      swatch.remove();
      return Array.from(element.querySelectorAll<HTMLElement>("a,button")).filter(action => action.offsetWidth && getComputedStyle(action).backgroundColor === accent).map(action => action.getAttribute("aria-label") || action.innerText);
    });
    expect(actions.length, path).toBeLessThanOrEqual(1);
    if (path === "/uploads" || path === "/ai/models") {
      const empty = page.locator("[data-page-content]").getByRole("button", { name: creates[path], exact: true });
      await expect(empty).toBeVisible();
      await expect(header.getByRole("button", { name: creates[path], exact: true })).toHaveCount(0);
      await expect(page.locator("[data-page-content]").getByRole("button", { name: creates[path], exact: true })).toHaveCount(1);
    } else if (path === "/automations") {
      expect(actions, path).toEqual([]);
      await expect(page.locator("[data-workbench-toolbar]").getByRole("button", { name: creates[path], exact: true })).toBeVisible();
    } else if (creates[path]) {
      expect(actions, path).toEqual([]);
      await expect(page.locator("[data-page-content]").getByRole("button", { name: creates[path], exact: true })).toHaveCount(1);
    }
  }
});

test("compact pages retain the title, drawer and viewport width", async ({ page }) => {
  await page.setViewportSize({ width: 640, height: 480 });
  for (const [path, title] of routes()) {
    await page.goto(path);
    const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
    const heading = page.getByRole("heading", { level: 1 });
    await expect(heading).toHaveText(title);
    await expect(heading, path).toBeInViewport();
    expect((await heading.boundingBox())!.width, path).toBeGreaterThan(0);
    expect((await header.boundingBox())!.height, path).toBe(44);
    await expect(header.getByRole("button", { name: "打开导航" })).toBeVisible();
    expect(await page.locator("main").evaluate(main => Math.max(document.documentElement.scrollWidth - innerWidth, main.scrollWidth - main.clientWidth, ...Array.from(main.children, child => child.scrollWidth - child.clientWidth))), path).toBeLessThanOrEqual(1);
    if (path === "/admin/network") {
      await expect(page.getByRole("textbox", { name: "实例名称" })).toBeVisible();
    }
    if (path === "/admin/system") {
      expect((await header.boundingBox())!.y).toBe(0);
    }
  }
  await page.getByRole("button", { name: "打开导航" }).click();
  await page.getByRole("dialog", { name: "导航" }).getByRole("link", { name: "聊天", exact: true }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("聊天");
  await page.setViewportSize({ width: 719, height: 768 });
  await expect(page.getByRole("button", { name: "打开导航" })).toBeVisible();
  await page.setViewportSize({ width: 720, height: 768 });
  await expect(page.getByRole("button", { name: "打开导航" })).toBeHidden();
  await expect(page.getByRole("navigation", { name: "主导航" })).toBeVisible();
});

test("missing pages keep navigation and lead back home", async ({ page }) => {
  await page.goto("/nope-404");
  await expect(page.getByRole("navigation", { name: "主导航" })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("找不到这个页面");
  await page.getByRole("link", { name: "回到首页" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("聊天");
});

test("list pages fill the same gutters and system settings use the centered readable width", async ({ page }) => {
  const lists = ["/admin/apikeys", "/admin/storage", "/webhooks", "/admin/remotes", "/plugins", "/automations", "/runs", "/outbox", "/uploads", "/agent-sessions", "/channels", "/entities", "/ai/skills", "/ai/tools", "/ai/models"];
  const titles = Object.fromEntries(routes());
  for (const [width, height] of [[1440, 900], [1024, 768], [640, 480]]) {
    await page.setViewportSize({ width, height });
    let listLeft: number | undefined;
    for (const path of [...lists, "/admin/system"]) {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toHaveText(titles[path]);
      const content = page.locator("[data-page-content]");
      const box = await content.boundingBox();
      const main = (await page.getByRole("main").boundingBox())!;
      const subnavName = path === "/uploads" ? "资料库" : settings.some(([route]) => route === path) ? "设置" : undefined;
      const subnav = subnavName && width >= 960 ? await page.getByRole("complementary", { name: subnavName, exact: true }).boundingBox() : null;
      const containerX = subnav ? subnav.x + subnav.width : main.x;
      const containerWidth = main.x + main.width - containerX;
      expect(box, path).not.toBeNull();
      const flush = path === "/uploads" || path === "/entities" || path === "/outbox";
      const gutter = flush ? 0 : width >= 720 ? 24 : 16;
      const available = containerWidth - 2 * gutter;
      const isSettingsRoute = settings.some(([route]) => route === path);
      const maxWidth = isSettingsRoute ? await content.evaluate(element => Number.parseFloat(getComputedStyle(element).maxWidth)) : available;
      const expected = Math.min(maxWidth, available);
      expect(Math.abs(box!.width - expected), `${path} content width at ${width}`).toBeLessThanOrEqual(1);
      expect(Math.abs(box!.x - (containerX + (containerWidth - expected) / 2)), `${path} left edge at ${width}`).toBeLessThanOrEqual(1);
      if (!isSettingsRoute && !subnav && !flush) {
        listLeft ??= box!.x;
        expect(Math.abs(box!.x - listLeft), path).toBeLessThanOrEqual(1);
      }
      const surface = await content.locator(":scope > :visible").evaluateAll(children => {
        const rect = children[0]?.getBoundingClientRect();
        return rect && { x: rect.x, width: rect.width };
      });
      expect(surface, path).toBeDefined();
      expect(Math.abs(surface!.x - box!.x), path).toBeLessThanOrEqual(1);
      expect(Math.abs(surface!.width - box!.width), path).toBeLessThanOrEqual(1);
    }
  }
});

test("each masked API key stays on one line in the list", async ({ page }) => {
  const rows = [
    { id: "key_report_fixture", name: "报表脚本（只读）", key: "sk-gTC-synthetic-vvYS", status: 1 },
    { id: "key_admin_fixture", name: "MORNING_ADMIN_KEY", key: "sk-iso-synthetic-1234", status: 1, admin: true, readOnly: true, lastUsedAt: "2026-06-15T12:00:00Z" },
  ];
  await page.route("**/api/v1/apikeys?*", route => route.fulfill({ json: { code: "ok", data: paged(rows) } }));
  await page.goto("/admin/apikeys");
  const keys = page.getByRole("table").locator("tbody code");
  await expect(keys).toHaveText(["sk-gTC…vvYS", "sk-iso…1234"]);
  for (const [width, height] of [[1440, 900], [1024, 768], [640, 480]]) {
    await page.setViewportSize({ width, height });
    const lines = await keys.evaluateAll(elements => elements.map(element => {
      const range = document.createRange();
      range.selectNodeContents(element);
      return new Set(Array.from(range.getClientRects(), rect => rect.top)).size;
    }));
    expect(lines, `rendered lines per masked key at ${width}`).toEqual([1, 1]);
  }
});

test("settings appearance persists and More menu signs out", async ({ page }) => {
  await page.goto("/");
  const sidebar = page.getByRole("complementary").first();
  await sidebar.getByRole("button", { name: "设置", exact: true }).click();
  await page.getByRole("main").getByRole("radio", { name: "深色", exact: true }).click();
  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/assistant$/);
  await expect(page.locator("html")).toHaveClass(/\bdark\b/);
  await page.reload();
  await expect(page.locator("html")).toHaveClass(/\bdark\b/);
  await sidebar.getByRole("button", { name: labels.ShellMore, exact: true }).click();
  await page.getByRole("menuitem", { name: "退出登录" }).click();
  await expect(page).toHaveURL(/\/login/);
  expect((await page.request.get("/api/v1/me")).status()).toBe(401);
  await page.goto("/admin/apikeys");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("登录 morning");
});

test("primary sidebar follows v5 groups and opens the standalone Settings workspace", async ({ page }) => {
  await page.goto("/");
  const sidebar = page.getByRole("navigation", { name: "主导航" });
  await expect(sidebar.getByRole("link", { name: "聊天", exact: true })).toBeVisible();
  await expect(sidebar.getByRole("link", { name: "自动化", exact: true })).toBeVisible();
  await expect(sidebar.getByRole("group", { name: "资料" }).getByRole("link")).toHaveText(["资料库", "人与群"]);
  await expect(sidebar.getByRole("group", { name: "通道" }).getByRole("link")).toHaveText([`${channel.name}离线`]);
  await expect(sidebar.getByRole("group", { name: "扩展" }).getByRole("link")).toHaveText([pluginPage.title]);
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/system$/);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.getByRole("navigation", { name: "设置", exact: true }).getByRole("link")).toHaveText(["通用", "存储", "通道", "模型", "插件", "关于"]);
  const settingsNavigation = page.getByRole("navigation", { name: "设置", exact: true });
  await settingsNavigation.getByRole("button", { name: "工具与技能" }).click();
  await expect(page).toHaveURL(/\/ai\/tools$/);
  await expect(settingsNavigation.getByRole("link")).toHaveText(["通用", "存储", "通道", "模型", "工具", "技能", "插件", "关于"]);
  await settingsNavigation.getByRole("button", { name: "网络" }).click();
  await expect(page).toHaveURL(/\/admin\/network$/);
  await expect(settingsNavigation.getByRole("link")).toHaveText(["通用", "网关", "API Key", "远程实例", "外部推送", "存储", "通道", "模型", "插件", "关于"]);
  await sidebar.getByRole("link", { name: pluginPage.title }).click();
  await expect(settingsNavigation).toHaveCount(0);
  await expect(sidebar.getByRole("link", { name: pluginPage.title })).toHaveAttribute("aria-current", "page");
  await page.route("**/api/v1/plugins?*", route => route.fulfill({ json: { code: "ok", data: { items: [] } } }));
  await page.reload();
  await expect(sidebar.getByRole("group", { name: "扩展" })).toHaveCount(0);
});
