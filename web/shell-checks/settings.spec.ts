import { expect, test } from "@playwright/test";

const toggleSidebar = "Toggle sidebar";
const toggleSettings = "Toggle settings navigation";
const general = "General";
const network = "Network";
const toolsSkills = "Tools & skills";

test.use({ locale: "en-US", reducedMotion: "reduce", viewport: { width: 1200, height: 780 } });

test.beforeEach(async ({ page }) => {
  expect((await page.request.get("/docs/openapi.json")).ok()).toBe(true);
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

test("the collapsed toggle clears the native inset on Automations and Settings", async ({ page }) => {
  for (const path of ["/automations", "/admin/system"]) {
    await page.goto(path);
    await page.evaluate(() => document.documentElement.style.setProperty("--mygo-titlebar-inset-left", "70px"));
    const header = page.getByRole("region", { name: "Page header" });
    await page.getByRole("button", { name: toggleSidebar }).click();
    const primary = header.getByRole("button", { name: toggleSidebar });
    await expect.poll(async () => (await primary.boundingBox())?.x ?? 0, { message: path }).toBeGreaterThanOrEqual(78);
    if (path === "/admin/system") {
      const secondary = header.getByRole("button", { name: toggleSettings });
      await expect(secondary).toBeVisible();
      expect(await secondary.locator("svg").innerHTML()).not.toBe(await primary.locator("svg").innerHTML());
    }
  }
});

test("search sits next to the sidebar toggle in the same left slot across collapse and selection stays highlighted on hover", async ({ page }) => {
  await page.goto("/automations");
  await page.evaluate(() => document.documentElement.style.setProperty("--mygo-titlebar-inset-left", "70px"));
  const header = page.getByRole("region", { name: "Page header" });
  const sidebar = page.getByRole("complementary");
  const searchLabel = process.platform === "darwin" ? "Search ⌘K" : "Search Ctrl+K";
  const sidebarSearch = sidebar.getByRole("button", { name: searchLabel });
  await expect(sidebarSearch).toBeVisible();
  await expect.soft(header.getByRole("button", { name: searchLabel })).toHaveCount(0, { timeout: 500 });
  const active = sidebar.getByRole("link", { name: "Automations", exact: true });
  await expect(active).toHaveAttribute("aria-current", "page");
  const background = await active.evaluate(node => getComputedStyle(node).backgroundColor);
  await active.hover();
  await expect.soft(active).toHaveCSS("background-color", background, { timeout: 500 });
  await expect(sidebarSearch).toHaveAttribute("title", searchLabel);
  await expect(sidebarSearch.locator("svg")).toBeVisible();
  const expandedBox = (await sidebarSearch.boundingBox())!;
  await sidebar.getByRole("button", { name: toggleSidebar }).click();
  const collapsedSearch = header.getByRole("button", { name: searchLabel });
  await expect(collapsedSearch).toBeVisible();
  const collapsedBox = (await collapsedSearch.boundingBox())!;
  expect(collapsedBox.x).toBe(expandedBox.x);
  expect(collapsedBox.width).toBe(expandedBox.width);
  await collapsedSearch.click();
  await expect(page.getByRole("dialog", { name: "Quick open" })).toBeVisible();
});

test("Settings opens standalone, with clickable grouped breadcrumbs and last child recall", async ({ page }) => {
  await page.goto("/automations");
  const entry = page.getByRole("button", { name: "Settings", exact: true });
  await entry.click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page).toHaveURL(/\/admin\/system$/);
  await expect(entry).toHaveAttribute("aria-current", "page");
  const nav = page.getByRole("navigation", { name: "Settings", exact: true });
  const heading = page.getByRole("heading", { level: 1 });
  const crumbs = page.getByRole("navigation", { name: "Breadcrumb" });
  await expect(heading).toHaveText(general);
  const settingsSidebar = page.getByRole("complementary", { name: "Settings", exact: true });
  expect((await settingsSidebar.boundingBox())!.width).toBe(216);
  const skills = nav.getByRole("button", { name: toolsSkills });
  await expect(skills).toHaveAttribute("aria-expanded", "false");
  await skills.click();
  await expect(page).toHaveURL(/\/ai\/tools$/);
  await expect(skills).toHaveAttribute("aria-expanded", "true");
  await expect(skills).not.toHaveClass(/sidebar-active/);
  const activeTool = nav.getByRole("link", { name: "Tools", exact: true });
  await expect(activeTool).toHaveClass(/sidebar-active/);
  expect((await activeTool.boundingBox())!.y - (await skills.boundingBox())!.y - (await skills.boundingBox())!.height).toBeGreaterThanOrEqual(4);
  await nav.getByRole("link", { name: "Skills", exact: true }).click();
  await expect(page).toHaveURL(/\/ai\/skills$/);
  await expect(crumbs.getByRole("link", { name: toolsSkills })).toHaveAttribute("href", "/ai/tools");
  await skills.click();
  await expect(nav.getByRole("link", { name: "Skills", exact: true })).toHaveCount(0);
  await skills.click();
  await expect(page).toHaveURL(/\/ai\/skills$/);
  await nav.getByRole("button", { name: network }).click();
  await expect(page).toHaveURL(/\/admin\/network$/);
  for (const [label, href] of [["API keys", "/admin/apikeys"], ["Remote instances", "/admin/remotes"], ["Webhooks", "/webhooks"]]) {
    await nav.getByRole("link", { name: label, exact: true }).click();
    await expect(page).toHaveURL(url => url.pathname + url.search === href);
    await expect(heading).toHaveText(label);
    await expect(crumbs.getByRole("link", { name: network })).toHaveAttribute("href", "/admin/network");
    await expect(nav.getByRole("link", { name: label, exact: true })).toHaveAttribute("aria-current", "page");
    await expect(page.getByRole("tablist")).toHaveCount(0);
  }
  await crumbs.getByRole("link", { name: "Settings" }).click();
  await expect(page).toHaveURL(/\/admin\/system$/);
  await page.goto("/admin/system?tab=invalid");
  await expect(heading).toHaveText(general);
});

test("Settings shortcut returns to the exact previous URL and reopens the last settings location", async ({ page }) => {
  await page.goto("/automations?source=fixture#return");
  await page.getByRole("region", { name: "Page header" }).waitFor();
  await page.keyboard.press("ControlOrMeta+,");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page).toHaveURL(/\/admin\/system$/);
  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/automations\?source=fixture#return$/);
  await page.keyboard.press("ControlOrMeta+,");
  const nav = page.getByRole("navigation", { name: "Settings", exact: true });
  await nav.getByRole("button", { name: network }).click();
  await nav.getByRole("link", { name: "API keys" }).click();
  await expect(page).toHaveURL(/\/admin\/apikeys$/);
  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/automations\?source=fixture#return$/);
  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/admin\/apikeys$/);
});

test("the Settings drawer starts below the header and yields to the mobile Menu", async ({ page }) => {
  await page.setViewportSize({ width: 959, height: 780 });
  await page.goto("/admin/system");
  const nav = page.getByRole("navigation", { name: "Settings", exact: true });
  const toggle = page.getByRole("button", { name: toggleSettings });
  await expect(nav).toBeHidden();
  await expect(toggle).toHaveAttribute("aria-pressed", "false");
  await toggle.click();
  await expect(nav).toBeVisible();
  const drawer = page.getByRole("complementary", { name: "Settings", exact: true });
  expect((await drawer.boundingBox())!.y).toBe(44);
  await page.setViewportSize({ width: 680, height: 780 });
  await page.getByRole("button", { name: "Open navigation", exact: true }).click();
  await expect(page.getByRole("navigation", { name: "Main navigation" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(nav).toBeHidden();
  await expect(toggle).toHaveAttribute("aria-pressed", "false");
  await toggle.click();
  await nav.getByRole("link", { name: "Channels", exact: true }).click();
  await expect(page).toHaveURL(/\/channels$/);
  await expect(nav).toBeHidden();
});

test("a non-admin API key opens Channels without Settings navigation", async ({ page }) => {
  const create = await page.request.post("/api/v1/apikeys", {
    headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` },
    data: { name: "Shell reader", admin: false, status: 1 },
  });
  expect(create.ok()).toBe(true);
  const { data } = await create.json();
  expect((await page.request.post("/api/v1/login", { data: { key: data.key } })).ok()).toBe(true);
  await page.goto("/channels");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Channels");
  await expect(page.getByRole("navigation", { name: "Settings", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: toggleSettings })).toHaveCount(0);
  await page.goto("/admin/apikeys");
  await expect(page).toHaveURL(/\/channels$/);
});

test("General places Appearance and Language in a clean two-row grouped card", async ({ page }) => {
  await page.goto("/admin/system");
  const content = page.locator("[data-page-content]");
  for (const title of ["Appearance", "Language"]) {
    const row = content.locator("section").filter({ has: page.getByRole("heading", { level: 2, name: title, exact: true }) });
    const heading = row.getByRole("heading", { name: title, exact: true });
    await expect(heading.locator("..")).toHaveCSS("border-bottom-width", "0px");
    await expect(heading.locator("+ p")).toHaveCount(0);
  }
  await expect(content.getByRole("heading", { level: 2 })).toHaveText(["Appearance", "Language"]);
  await expect(page.getByRole("combobox", { name: "Change interface language", exact: true })).toBeVisible();
});

test("Models settings UI removes box-in-box borders, supports slashed/colon IDs, searchable ModelSelect and Assistant composer model picker, and clears default on delete", async ({ page }) => {
  const auth = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const origChatConfigRes = await page.request.get("/api/v1/chat/config", { headers: auth });
  expect(origChatConfigRes.ok()).toBe(true);
  const origChatConfig = ((await origChatConfigRes.json()) as {
    data?: { modelID?: string; reasoning?: string; permissionMode?: string };
  }).data ?? {};
  const cleanupProviders = async () => {
    const listRes = await page.request.get("/api/v1/modelproviders", { headers: auth });
    if (!listRes.ok()) return;
    const body = (await listRes.json()) as { data?: { items?: { id: string }[] } };
    for (const p of body.data?.items ?? []) {
      await page.request.delete(`/api/v1/modelproviders/${p.id}`, { headers: auth });
    }
  };

  await cleanupProviders();
  try {
    await page.goto("/ai/models");
    const main = page.getByRole("main");
    await expect(main.getByRole("heading", { level: 2, name: "Add your first provider", exact: true })).toBeVisible();
    const emptySheet = main.locator("[data-section='add-provider']");
    await expect(emptySheet).toHaveCSS("border-top-width", "0px");
    const magpieTile = main.getByRole("button", { name: "magpie", exact: true });
    await expect(magpieTile).toHaveCSS("border-top-width", "0px");

    await magpieTile.click();
    const localConnect = main.getByRole("button", { name: "Connect local magpie", exact: true });
    await expect(localConnect).toBeVisible();
    await expect(localConnect.locator("..")).toHaveCSS("border-top-width", "0px");
    await main.getByRole("button", { name: "Back", exact: true }).click();

    const createRelay = await page.request.post("/api/v1/modelproviders", {
      headers: auth,
      data: {
        id: "demo-relay",
        name: "Demo Relay",
        preset: "custom-completions",
        baseURL: "http://127.0.0.1:1/v1",
        apiKey: "sk-fixture",
        models: [
          { modelID: "pie/auto/gpt-6.3-astra" },
          { modelID: "qwen3:32b" },
          { modelID: "anthropic/claude-opus-4.5" },
        ],
      },
    });
    expect(createRelay.ok()).toBe(true);
    const createBackup = await page.request.post("/api/v1/modelproviders", {
      headers: auth,
      data: {
        id: "demo-backup",
        name: "Demo Backup",
        preset: "custom-completions",
        baseURL: "http://127.0.0.1:2/v1",
        models: [],
      },
    });
    expect(createBackup.ok()).toBe(true);

    await page.goto("/ai/models");
    const defaultSection = main.locator("[data-section='default-model']");
    const availableSection = main.locator("[data-section='available-models']");
    const providersSection = main.locator("[data-section='providers']");
    await expect(defaultSection).toBeVisible();
    await expect(defaultSection).toHaveCSS("border-top-width", "0px");
    await expect(availableSection.locator("ul")).toHaveCSS("border-top-width", "0px");
    await expect(providersSection.locator("ul")).toHaveCSS("border-top-width", "0px");

    const defaultCombo = defaultSection.getByRole("combobox");
    await defaultCombo.click();
    const searchInput = page.getByPlaceholder("Search IDs or names");
    await expect(searchInput).toBeFocused();
    await searchInput.fill("gpt 6.3");
    const listbox = page.getByRole("listbox");
    await expect(listbox.getByRole("option")).toHaveCount(1);
    await expect(listbox.getByRole("option")).toContainText("pie/auto/gpt-6.3-astra");
    await searchInput.press("Enter");
    await expect(defaultCombo).toHaveAttribute("data-value", "pie/auto/gpt-6.3-astra");

    const availSearch = availableSection.getByPlaceholder("Search models…");
    await availSearch.fill("claude opus");
    await expect(availableSection.getByRole("listitem")).toHaveCount(1);
    await expect(availableSection.getByRole("listitem")).toContainText("Claude Opus 4.5");
    await availSearch.fill("");

    const relayRow = providersSection.locator("[data-provider-id='demo-relay']");
    await relayRow.getByRole("button").filter({ hasText: "Demo Relay" }).first().click();
    const editDialog = page.getByRole("dialog", { name: "Demo Relay", exact: true });
    await expect(editDialog).toBeVisible();
    await expect(editDialog.getByText("Claude Opus 4.5", { exact: true })).toBeVisible();
    const groupLists = editDialog.locator("ul");
    const groupListCount = await groupLists.count();
    expect(groupListCount).toBeGreaterThanOrEqual(3);
    for (let i = 0; i < groupListCount; i++) {
      await expect(groupLists.nth(i)).toHaveCSS("border-top-width", "0px");
    }
    await editDialog.getByRole("button", { name: "Add manually", exact: true }).click();
    await editDialog.getByRole("textbox", { name: "Model ID", exact: true }).fill("meta-llama/llama-3.3-70b-instruct:free");
    await editDialog.getByRole("button", { name: "Add", exact: true }).click();
    await expect(editDialog.getByRole("listitem").getByText("meta-llama/llama-3.3-70b-instruct:free", { exact: true })).toBeVisible();
    await editDialog.getByRole("button", { name: "Save", exact: true }).click();
    await expect(editDialog).toBeHidden();

    await page.goto("/assistant");
    const assistantCombo = page.locator("[data-composer-model]");
    await expect(assistantCombo).toBeVisible();
    await assistantCombo.click();
    const composerComboSearch = page.getByPlaceholder("Search IDs or names");
    await expect(composerComboSearch).toBeFocused();
    await composerComboSearch.fill("qwen3:32b");
    await expect(page.getByRole("listbox").getByRole("option")).toHaveCount(1);
    await composerComboSearch.press("Escape");
    await expect(composerComboSearch).toHaveValue("");
    await expect(page.getByRole("listbox")).toBeVisible();
    await composerComboSearch.fill("qwen3:32b");
    await composerComboSearch.press("Enter");
    await expect(assistantCombo).toHaveAttribute("data-value", "qwen3:32b");
    await composerComboSearch.press("Escape");
    await expect(composerComboSearch).toHaveValue("");
    await expect(page.getByRole("listbox")).toBeVisible();
    await composerComboSearch.press("Escape");
    await expect(page.getByRole("listbox")).toBeHidden();
    const clearChatModel = await page.request.put("/api/v1/chat/config", { headers: auth, data: { modelID: "" } });
    expect(clearChatModel.ok()).toBe(true);

    await page.goto("/ai/models");
    const relayRow2 = main.locator("[data-provider-id='demo-relay']");
    await relayRow2.getByRole("button", { name: "Delete", exact: true }).click();
    const confirmDialog = page.getByRole("alertdialog");
    await expect(confirmDialog).toBeVisible();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await confirmDialog.getByRole("button", { name: "Delete", exact: true }).click();
    await expect(confirmDialog).toBeHidden();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(main.locator("[data-section='default-model']").getByRole("combobox")).toHaveAttribute("data-value", "");
    await expect(main.locator("[data-section='default-model']").getByRole("combobox")).toContainText("Unspecified");
  } finally {
    const restoreConfig = await page.request.put("/api/v1/chat/config", {
      headers: auth,
      data: {
        modelID: origChatConfig.modelID ?? "",
        reasoning: origChatConfig.reasoning ?? "",
        permissionMode: origChatConfig.permissionMode ?? "standard",
      },
    });
    expect(restoreConfig.ok()).toBe(true);
    await cleanupProviders();
  }
});

test("Models Step 2 filtered import, Edit Provider bulk actions, Available Models capability overrides, and borderless icon actions work end to end", async ({ page }) => {
  const auth = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const cleanupProviders = async () => {
    const listRes = await page.request.get("/api/v1/modelproviders", { headers: auth });
    if (!listRes.ok()) return;
    const body = (await listRes.json()) as { data?: { items?: { id: string }[] } };
    for (const p of body.data?.items ?? []) {
      await page.request.delete(`/api/v1/modelproviders/${p.id}`, { headers: auth });
    }
  };

  const makeDiscovered = (id: string, name: string, extra: Record<string, unknown> = {}) => ({
    upstreamModelID: id,
    status: "new",
    known: true,
    model: { modelID: id },
    info: {
      id,
      name,
      kind: "llm",
      contextWindow: 128000,
      maxOutputTokens: 16384,
      thinking: false,
      inputModalities: ["text"],
      streaming: true,
      toolCalling: true,
      structuredOutput: true,
      assumed: [],
      ...extra,
    },
  });

  const discoveredTen = [
    makeDiscovered("anthropic/claude-opus-4.5", "Claude Opus 4.5", { contextWindow: 200000, thinking: true, inputModalities: ["text", "image"] }),
    makeDiscovered("anthropic/claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true }),
    makeDiscovered("openai/gpt-5.2", "GPT-5.2"),
    makeDiscovered("openai/gpt-4o", "GPT-4o", { inputModalities: ["text", "image"] }),
    makeDiscovered("google/gemini-2.5-pro", "Gemini 2.5 Pro", { contextWindow: 1000000 }),
    makeDiscovered("deepseek/deepseek-r1", "DeepSeek R1", { thinking: true }),
    makeDiscovered("qwen/qwen3-32b", "Qwen3 32B"),
    makeDiscovered("meta/llama-3.3-70b", "Llama 3.3 70B"),
    makeDiscovered("mistral/mistral-large", "Mistral Large"),
    makeDiscovered("x-ai/grok-3", "Grok 3"),
  ];

  await cleanupProviders();
  try {
    let providerPostCount = 0;
    let providerPutCount = 0;
    page.on("request", (req) => {
      const path = new URL(req.url()).pathname;
      if (path === "/api/v1/modelproviders" && req.method() === "POST") providerPostCount += 1;
      if (path.startsWith("/api/v1/modelproviders/") && req.method() === "PUT") providerPutCount += 1;
    });

    await page.route("**/api/v1/model-discovery", async (route) => {
      await route.fulfill({
        status: 200,
        json: {
          code: "ok",
          data: {
            detectedPreset: "custom-completions",
            detectedBaseURL: "http://127.0.0.1:1/v1",
            items: discoveredTen,
            removed: [],
          },
        },
      });
    });

    await page.goto("/ai/models");
    const main = page.getByRole("main");
    await main.getByRole("button", { name: "Custom provider", exact: true }).click();
    await main.getByLabel("API address").fill("http://127.0.0.1:1/v1");
    await main.getByLabel("API Key").fill("sk-step2-fixture");
    await main.getByRole("button", { name: "Connect", exact: true }).click();

    await expect(main.getByText("Selected 0 / 10", { exact: true })).toBeVisible();
    expect(providerPostCount).toBe(0);

    const step2Search = main.getByPlaceholder("Search models…");
    await step2Search.fill("claude");
    await expect(main.getByText("Matching 2 (0 selected / 0 total)", { exact: true })).toBeVisible();
    await main.getByRole("button", { name: "Select all", exact: true }).click();
    await expect(main.getByText("Matching 2 (2 selected / 2 total)", { exact: true })).toBeVisible();

    await step2Search.fill("gpt");
    await expect(main.getByText("Matching 2 (0 selected / 2 total)", { exact: true })).toBeVisible();
    await main.getByRole("button", { name: "Invert", exact: true }).click();
    await expect(main.getByText("Matching 2 (2 selected / 4 total)", { exact: true })).toBeVisible();
    await main.getByRole("button", { name: "Clear", exact: true }).click();
    await expect(main.getByText("Matching 2 (0 selected / 2 total)", { exact: true })).toBeVisible();

    await main.getByRole("button", { name: "Back", exact: true }).click();
    await expect(main.getByLabel("API address")).toHaveValue("http://127.0.0.1:1/v1");
    await expect(main.getByLabel("API Key")).toHaveValue("sk-step2-fixture");
    await main.getByRole("button", { name: "Connect", exact: true }).click();
    await expect(main.getByText("Matching 2 (0 selected / 2 total)", { exact: true })).toBeVisible();

    await main.getByRole("button", { name: "Confirm import", exact: true }).click();
    await expect(main.locator("[data-section='available-models']")).toBeVisible();
    expect(providerPostCount).toBe(1);

    const providersRes = await page.request.get("/api/v1/modelproviders", { headers: auth });
    const providersBody = (await providersRes.json()) as { data: { items: { id: string; models: { modelID: string }[] }[] } };
    expect(providersBody.data.items).toHaveLength(1);
    const createdID = providersBody.data.items[0].id;
    expect(providersBody.data.items[0].models.map((m) => m.modelID).sort()).toEqual([
      "anthropic/claude-opus-4.5",
      "anthropic/claude-sonnet-4.5",
    ]);

    const availableSection = main.locator("[data-section='available-models']");
    const opusRow = availableSection.getByRole("listitem").filter({ hasText: "Claude Opus 4.5" });
    const sonnetRow = availableSection.getByRole("listitem").filter({ hasText: "Claude Sonnet 4.5" });
    const activeStar = opusRow.getByRole("button", { name: "Current default model", exact: true });
    const sonnetStar = sonnetRow.getByRole("button", { name: "Set as default model: anthropic/claude-sonnet-4.5", exact: true });
    const testBtn = opusRow.getByRole("button", { name: "Test model anthropic/claude-opus-4.5", exact: true });
    const configBtn = opusRow.getByRole("button", { name: "Configure model capabilities: anthropic/claude-opus-4.5", exact: true });
    for (const iconBtn of [activeStar, sonnetStar, testBtn, configBtn]) {
      await expect(iconBtn).toBeVisible();
      await expect(iconBtn).toHaveCSS("border-top-width", "0px");
      await expect(iconBtn).toHaveText("");
    }
    await expect(activeStar).toHaveAttribute("aria-pressed", "true");

    await sonnetStar.click();
    await expect(sonnetRow.getByRole("button", { name: "Current default model", exact: true })).toHaveAttribute("aria-pressed", "true");
    await opusRow.getByRole("button", { name: "Set as default model: anthropic/claude-opus-4.5", exact: true }).click();
    await expect(opusRow.getByRole("button", { name: "Current default model", exact: true })).toHaveAttribute("aria-pressed", "true");
    const defaultCheckBtn = main.locator("[data-section='default-model']").getByRole("button", { name: "Test model anthropic/claude-opus-4.5", exact: true });
    await expect(defaultCheckBtn).toHaveCSS("border-top-width", "0px");
    await expect(defaultCheckBtn).toHaveText("");

    await configBtn.click();
    const singleOverride = page.getByRole("dialog", { name: /Configure model capabilities:/ });
    await expect(singleOverride).toBeVisible();
    await expect(singleOverride.getByRole("radiogroup")).toHaveCount(0);
    await singleOverride.getByLabel("Context window", { exact: true }).fill("256000");
    await singleOverride.getByRole("button", { name: "Save", exact: true }).click();
    await expect(singleOverride).toBeHidden();

    const afterSingle = await (await page.request.get(`/api/v1/modelproviders/${createdID}`, { headers: auth })).json() as {
      data: { models: { modelID: string; contextWindow?: number }[] };
    };
    expect(afterSingle.data.models.find((m) => m.modelID === "anthropic/claude-opus-4.5")?.contextWindow).toBe(256000);

    const createSecond = await page.request.post("/api/v1/modelproviders", {
      headers: auth,
      data: {
        id: "second-route",
        name: "Second Route",
        preset: "custom-completions",
        baseURL: "http://127.0.0.1:2/v1",
        models: [{ modelID: "anthropic/claude-opus-4.5", contextWindow: 180000 }],
      },
    });
    expect(createSecond.ok()).toBe(true);

    await page.goto("/ai/models");
    const splitOpusRows = main.locator("[data-section='available-models']").getByRole("listitem").filter({ hasText: "Claude Opus 4.5" });
    await expect(splitOpusRows).toHaveCount(2);
    const secondRouteOpusRow = splitOpusRows.filter({ hasText: "Second Route / Claude Opus 4.5" });
    await expect(secondRouteOpusRow).toContainText("second-route/anthropic/claude-opus-4.5");
    await secondRouteOpusRow.getByRole("button", { name: "Configure model capabilities: second-route/anthropic/claude-opus-4.5", exact: true }).click();
    const directOverride = page.getByRole("dialog", { name: /Configure model capabilities:/ });
    await expect(directOverride.getByRole("radiogroup")).toHaveCount(0);
    await expect(directOverride.getByLabel("Context window", { exact: true })).toHaveValue("180000");
    await directOverride.getByLabel("Context window", { exact: true }).fill("300000");
    await directOverride.getByRole("button", { name: "Save", exact: true }).click();
    await expect(directOverride).toBeHidden();

    const secondAfter = await (await page.request.get("/api/v1/modelproviders/second-route", { headers: auth })).json() as {
      data: { models: { modelID: string; contextWindow?: number }[] };
    };
    expect(secondAfter.data.models[0].contextWindow).toBe(300000);
    const firstAfter = await (await page.request.get(`/api/v1/modelproviders/${createdID}`, { headers: auth })).json() as {
      data: { models: { modelID: string; contextWindow?: number }[] };
    };
    expect(firstAfter.data.models.find((m) => m.modelID === "anthropic/claude-opus-4.5")?.contextWindow).toBe(256000);

    const primaryRow = main.locator(`[data-provider-id="${createdID}"]`);
    await primaryRow.getByRole("button").first().click();
    const editDialog = page.getByRole("dialog");

    const headerNameInput = editDialog.getByRole("textbox", { name: "Name", exact: true });
    const headerTypeBadge = headerNameInput.locator("..").locator("span").filter({ hasText: /^Custom OpenAI Chat Completions$/ });
    await expect(headerNameInput).toBeVisible();
    await expect(headerTypeBadge).toBeVisible();
    const [nameBox, badgeBox] = await Promise.all([headerNameInput.boundingBox(), headerTypeBadge.boundingBox()]);
    expect(nameBox).not.toBeNull();
    expect(badgeBox).not.toBeNull();
    const nameCenterY = nameBox!.y + nameBox!.height / 2;
    const badgeCenterY = badgeBox!.y + badgeBox!.height / 2;
    expect(Math.abs(nameCenterY - badgeCenterY)).toBeLessThan(8);
    expect(badgeBox!.x).toBeGreaterThanOrEqual(nameBox!.x + nameBox!.width - 1);

    await editDialog.getByRole("tab", { name: "Connection", exact: true }).click();
    await expect(editDialog.getByRole("textbox", { name: "Name", exact: true })).toHaveCount(1);
    await editDialog.getByRole("tab", { name: "Models", exact: true }).click();

    const putsBeforeHeaderEdit = providerPutCount;
    const origHeaderName = await headerNameInput.inputValue();
    await headerNameInput.fill("Renamed Primary Relay");
    await headerNameInput.blur();
    expect(providerPutCount).toBe(putsBeforeHeaderEdit);
    await editDialog.getByRole("button", { name: "Reset", exact: true }).click();
    await expect(headerNameInput).toHaveValue(origHeaderName);
    expect(providerPutCount).toBe(putsBeforeHeaderEdit);
    await headerNameInput.fill("Renamed Primary Relay");
    await expect(headerNameInput).toBeFocused();
    await headerNameInput.press("Escape");
    const escapeDiscardDialog = page.getByRole("alertdialog");
    await expect(escapeDiscardDialog).toBeVisible();
    await escapeDiscardDialog.getByRole("button", { name: "Keep editing", exact: true }).click();
    await expect(escapeDiscardDialog).toBeHidden();
    await expect(editDialog).toBeVisible();
    await expect(headerNameInput).toHaveValue("Renamed Primary Relay");
    expect(providerPutCount).toBe(putsBeforeHeaderEdit);

    const toolbar = editDialog.locator("[data-model-selector-toolbar]");
    const footer = editDialog.locator("[data-edit-provider-footer]");
    await expect(toolbar.getByText("Enabled 2 / 2", { exact: true })).toBeVisible();
    await expect(footer.getByText("Enabled 2 / 2", { exact: true })).toBeVisible();
    await expect(editDialog.getByRole("button", { name: /More actions/i })).toHaveCount(0);
    const dialogConfigBtn = editDialog.getByRole("button", { name: "Configure model capabilities: anthropic/claude-opus-4.5", exact: true });
    await expect(dialogConfigBtn).toHaveCSS("border-top-width", "0px");

    const putsBeforeDraft = providerPutCount;
    await editDialog.getByRole("button", { name: "Clear", exact: true }).click();
    await expect(toolbar.getByText("Enabled 0 / 2", { exact: true })).toBeVisible();
    await expect(footer.getByText("Enabled 0 / 2", { exact: true })).toBeVisible();
    await expect(footer).toContainText("(+0 / −2)");
    expect(providerPutCount).toBe(putsBeforeDraft);

    const dialogSearch = editDialog.getByPlaceholder("Search models…");
    await dialogSearch.fill("opus");
    await expect(toolbar.getByText("Matching 1 (0 enabled)", { exact: true })).toBeVisible();
    await expect(footer.getByText("Enabled 0 / 2", { exact: true })).toBeVisible();
    await expect(footer).toContainText("(+0 / −2)");
    await editDialog.getByRole("button", { name: "Select all", exact: true }).click();
    await expect(toolbar.getByText("Matching 1 (1 enabled)", { exact: true })).toBeVisible();
    await expect(footer.getByText("Enabled 1 / 2", { exact: true })).toBeVisible();
    await expect(footer).toContainText("(+0 / −1)");
    expect(providerPutCount).toBe(putsBeforeDraft);

    await dialogSearch.fill("");
    await expect(toolbar.getByText("Enabled 1 / 2", { exact: true })).toBeVisible();
    await expect(footer.getByText("Enabled 1 / 2", { exact: true })).toBeVisible();
    await expect(footer).toContainText("(+0 / −1)");
    await editDialog.getByRole("button", { name: "Invert", exact: true }).click();
    await expect(toolbar.getByText("Enabled 1 / 2", { exact: true })).toBeVisible();
    await expect(footer.getByText("Enabled 1 / 2", { exact: true })).toBeVisible();
    await expect(footer).toContainText("(+0 / −1)");
    expect(providerPutCount).toBe(putsBeforeDraft);

    await editDialog.getByRole("button", { name: "Cancel", exact: true }).click();
    const discardDialog = page.getByRole("alertdialog");
    await expect(discardDialog).toBeVisible();
    await discardDialog.getByRole("button", { name: "Keep editing", exact: true }).click();
    await expect(discardDialog).toBeHidden();
    expect(providerPutCount).toBe(putsBeforeDraft);

    await editDialog.getByRole("button", { name: "Save", exact: true }).click();
    await expect(editDialog).toBeHidden();
    expect(providerPutCount - putsBeforeDraft).toBe(1);

    const invertedAfter = await (await page.request.get(`/api/v1/modelproviders/${createdID}`, { headers: auth })).json() as {
      data: { name: string; models: { modelID: string }[] };
    };
    expect(invertedAfter.data.name).toBe("Renamed Primary Relay");
    expect(invertedAfter.data.models.map((m) => m.modelID)).toEqual(["anthropic/claude-sonnet-4.5"]);
  } finally {
    await page.unroute("**/api/v1/model-discovery");
    await cleanupProviders();
  }
});
