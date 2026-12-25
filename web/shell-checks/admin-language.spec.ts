import { expect, test, type Locator, type Page } from "@playwright/test";
import { join } from "node:path";
import { formatMessage } from "@/locales/format-message";
import { adminLanguageRows as rows, seedAdminLanguageRows } from "./admin-language-fixture";

Object.assign(globalThis, {
  window: { addEventListener: () => undefined },
  document: { documentElement: { lang: "en" } },
  localStorage: { getItem: () => null, setItem: () => undefined, removeItem: () => undefined },
});
const [keyCatalog, storageCatalog, systemCatalog, modelCatalog, remoteCatalog, sharedCatalog, skillCatalog, toolCatalog, workspaceCatalog] = await Promise.all([
  import("../src/locales/admin-apikeys"), import("../src/locales/admin-storage"), import("../src/locales/admin-system"),
  import("../src/locales/models"), import("../src/locales/remotes"), import("../src/locales/shared"),
  import("../src/locales/skills"), import("../src/locales/tools"), import("../src/locales/workspace"),
]);
const { adminAPIKeysChinese, adminAPIKeysEnglish } = keyCatalog;
const { adminStorageChinese, adminStorageEnglish } = storageCatalog;
const { adminSystemChinese, adminSystemEnglish } = systemCatalog;
const { modelsChinese, modelsEnglish } = modelCatalog;
const { remotesChinese, remotesEnglish } = remoteCatalog;
const { sharedChinese, sharedEnglish } = sharedCatalog;
const { skillsChinese, skillsEnglish } = skillCatalog;
const { toolsChinese, toolsEnglish } = toolCatalog;
const { workspaceChinese, workspaceEnglish } = workspaceCatalog;

const routes = [
  ["/admin/system", "通用"],
  ["/admin/network", "网关"],
  ["/admin/apikeys", "创建 API Key"],
  ["/admin/storage", "存储"],
  ["/admin/remotes", "远程实例"],
  ["/ai/models", "模型"],
  ["/ai/skills", "技能"],
  ["/ai/tools", "工具"],
  ["/plugins", "插件"],
  ["/admin/about", "关于"],
] as const;
const locales = ["en-US", "zh-CN"] as const;
type Locale = typeof locales[number];
const han = /[\u3400-\u9fff]/;
// Shared LoadMore summary bars and icon-only dialog close labels are excluded from page-specific checks.
const sharedPaginationSummarySelectors = ".flex.items-center.justify-between.gap-3.px-1.py-2.text-xs.text-muted-foreground";

async function visibleInterface(scope: Locator) {
  return scope.evaluate((element, sharedSelectors) => {
    const copy = element.cloneNode(true) as HTMLElement;
    copy.querySelectorAll('[data-interface-language-exempt],script,style,code,pre,iframe,[data-row-title],button[aria-label="Close"],button[aria-label="关闭"]').forEach(node => node.remove());
    copy.querySelectorAll("table tbody").forEach(node => node.remove());
    copy.querySelectorAll("input,textarea,[contenteditable=true]").forEach(node => node.remove());
    copy.querySelectorAll(sharedSelectors).forEach(node => node.remove());
    return copy.innerText;
  }, sharedPaginationSummarySelectors);
}

async function assertEnglish(scope: Locator, label: string, data: string[] = []) {
  const text = data.reduce((text, value) => text.replaceAll(value, ""), await visibleInterface(scope));
  expect(text, `${label} English interface contains Han text`).not.toMatch(han);
}

async function signIn(page: Page) {
  const response = await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
  expect(response.ok()).toBe(true);
}

function catalogs(locale: Locale) {
  return locale === "en-US"
    ? { keys: adminAPIKeysEnglish, storage: adminStorageEnglish, remote: remotesEnglish, models: modelsEnglish, skills: skillsEnglish, tools: toolsEnglish, system: adminSystemEnglish, shared: sharedEnglish, workspace: workspaceEnglish }
    : { keys: adminAPIKeysChinese, storage: adminStorageChinese, remote: remotesChinese, models: modelsChinese, skills: skillsChinese, tools: toolsChinese, system: adminSystemChinese, shared: sharedChinese, workspace: workspaceChinese };
}

async function openLanguageControls(page: Page) {
  const settings = await page.context().newPage();
  await settings.goto("/admin/system");
  let current: Locale = "en-US";
  return async (locale: Locale) => {
    await settings.bringToFront();
    await settings.getByRole("main").getByRole("combobox", { name: catalogs(current).system.changeLanguage, exact: true }).selectOption(locale === "en-US" ? "en" : "zh-Hans");
    await page.bringToFront();
    await expect(page.locator("html")).toHaveAttribute("lang", locale === "en-US" ? "en" : "zh-CN");
    current = locale;
  };
}

async function assertAlertFollowsLanguage(alert: Locator, changeLanguage: Awaited<ReturnType<typeof openLanguageControls>>, english: string, chinese: string) {
  await expect(alert).toHaveText(english);
  await changeLanguage("zh-CN");
  await expect(alert).toHaveText(chinese);
  await changeLanguage("en-US");
  await expect(alert).toHaveText(english);
}

test("all owned routes use English and Simplified Chinese in their empty states", async ({ browser }) => {
  for (const locale of locales) {
    const { keys, storage, remote, models, skills, tools, shared } = catalogs(locale);
    const createActions: Record<string, readonly [string, string]> = {
      "/admin/apikeys": [keys.createKey, keys.createTitle],
      "/admin/storage": [storage.add, storage.createTitle],
      "/admin/remotes": [remote.add, remote.addTitle],
      "/ai/skills": [skills.createSkill, skills.createSkill],
      "/ai/tools": [tools.create, tools.createTitle],
    };
    const context = await browser.newContext({ locale });
    try {
      const page = await context.newPage();
      await signIn(page);
      for (const [route, chineseLabel] of routes) {
        await page.goto(route);
        const main = page.getByRole("main");
        await expect(main.getByRole("heading", { level: 1 }).first()).toBeVisible();
        if (locale === "en-US") await assertEnglish(main, route, route === "/admin/apikeys" ? [rows.key] : undefined);
        else await expect(main).toContainText(chineseLabel);
        if (route === "/ai/models") {
          await expect(main.getByRole("heading", { level: 2, name: models.addFirstProvider, exact: true })).toBeVisible();
          await expect(main.getByRole("button", { name: "magpie", exact: true })).toBeVisible();
          await expect(main.getByRole("button", { name: models.customProvider, exact: true })).toBeVisible();
        }
        const action = createActions[route];
        if (action) {
          const [button, title] = action;
          await page.getByRole("button", { name: button, exact: true }).first().click();
          const dialog = page.getByRole("dialog", { name: title, exact: true });
          await expect(dialog).toBeVisible();
          if (locale === "en-US") await assertEnglish(dialog, `${route} creation dialog`);
          await dialog.getByRole("button", { name: shared.cancel, exact: true }).click();
          await expect(dialog).toBeHidden();
        }
      }
    } finally { await context.close(); }
  }
});

test.describe("open forms", () => {
  test.use({ locale: "en-US" });

  test("local validation matches baseline, follows live language changes, and recovers", async ({ page }) => {
    test.setTimeout(120_000);
    const en = catalogs("en-US");
    const zh = catalogs("zh-CN");
    await signIn(page);
    const changeLanguage = await openLanguageControls(page);

    async function verify({ branch, route, open, save, messages, prepare, readBack }: {
      branch: string;
      route: string;
      open: string;
      save: string;
      messages: readonly [string, string];
      prepare: (dialog: Locator) => Promise<() => Promise<void>>;
      readBack: () => Promise<void>;
    }) {
      await test.step(branch, async () => {
        await page.goto(route);
        await page.getByRole("button", { name: open, exact: true }).click();
        const dialog = page.getByRole("dialog");
        const submit = dialog.getByRole("button", { name: save, exact: true });
        const fix = await prepare(dialog);
        await submit.click();
        await assertAlertFollowsLanguage(dialog.getByRole("alert"), changeLanguage, ...messages);
        await fix();
        await expect(dialog, `${branch}: form stays open after correction`).toBeVisible();
        await submit.click();
        await expect(dialog).toBeHidden();
        await readBack();
      });
    }

    const assertRow = async (id: string, name: string) => {
      const row = page.getByRole("row").filter({ has: page.getByText(name, { exact: true }) });
      await expect(row.getByText(id, { exact: true })).toBeVisible();
    };

    const toolConfig = JSON.stringify({ method: "GET", url: "http://127.0.0.1:1/", inputSchema: { type: "object", properties: {} }, readOnly: true });
    const toolCases = [
      ["malformed JSON ({)", "configuration", "{", "invalidJSON"],
      ["non-object JSON ([])", "configuration", "[]", "objectJSON"],
      ["invalid ID", "id", "Invalid tool", "idRule"],
      ["missing tool type", "toolType", "", "toolTypeRequired"],
    ] as const;
    for (const [index, [branch, field, badValue, message]] of toolCases.entries()) {
      const id = `recovered_tool_${index}`;
      const name = `Recovered tool ${index}`;
      const valid = { id, configuration: toolConfig, toolType: "httptool" };
      await verify({
        branch: `Tools: ${branch}`, route: "/ai/tools", open: en.tools.create, save: en.tools.save,
        messages: [en.tools[message], zh.tools[message]],
        prepare: async (dialog) => {
          const set = async (key: keyof typeof valid, value: string) => {
            const options = { name: en.tools[key], exact: true };
            if (key === "toolType") await dialog.getByRole("combobox", options).selectOption(value);
            else await dialog.getByRole("textbox", options).fill(value);
          };
          await dialog.getByLabel(en.tools.name, { exact: true }).fill(name);
          await set("id", field === "id" ? badValue : id);
          await set("configuration", field === "configuration" ? badValue : toolConfig);
          await set("toolType", field === "toolType" ? badValue : valid.toolType);
          return () => set(field, valid[field]);
        },
        readBack: () => assertRow(id, name),
      });
    }

    const modelCases = [
      ["empty model ID", ""],
      ["invalid model ID", "bad*model"],
    ] as const;
    for (const [index, [branch, badValue]] of modelCases.entries()) {
      await test.step(`Models: ${branch}`, async () => {
        const id = `recovered-provider-${index}`;
        const name = `Recovered provider ${index}`;
        const modelID = `recovered-model-${index}`;
        const created = await page.request.post("/api/v1/modelproviders", {
          headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` },
          data: { id, name, preset: "custom-completions", baseURL: "http://127.0.0.1:1/v1", apiKey: "sk-fixture", disabled: true },
        });
        expect(created.ok()).toBe(true);
        await page.goto("/ai/models");
        const main = page.getByRole("main");
        const providerRow = main.locator(`[data-provider-id="${id}"]`);
        await providerRow.getByRole("button").filter({ hasText: name }).first().click();
        const dialog = page.getByRole("dialog", { name, exact: true });
        await expect(dialog).toBeVisible();
        await dialog.getByRole("button", { name: en.models.addManually, exact: true }).click();
        const modelInput = dialog.getByRole("textbox", { name: en.models.modelID, exact: true });
        if (badValue) await modelInput.fill(badValue);
        await dialog.getByRole("button", { name: en.models.addModel, exact: true }).click();
        await assertAlertFollowsLanguage(
          dialog.getByRole("alert"),
          changeLanguage,
          formatMessage(en.models.invalidModelID, { id: badValue || "—" }),
          formatMessage(zh.models.invalidModelID, { id: badValue || "—" }),
        );
        await modelInput.fill(modelID);
        await expect(modelInput, `Models: ${branch}: form stays open after correction`).toBeVisible();
        await dialog.getByRole("button", { name: en.models.addModel, exact: true }).click();
        await expect(dialog.getByRole("listitem").getByText(modelID, { exact: true })).toBeVisible();
        await dialog.getByRole("button", { name: en.models.save, exact: true }).click();
        await expect(dialog).toBeHidden();
        const response = await page.request.get(`/api/v1/modelproviders/${id}`, { headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` } });
        expect(response.ok()).toBe(true);
        expect(await response.json()).toMatchObject({ code: "ok", data: { id, models: [{ modelID }] } });
      });
    }

    await test.step("Models: moved API key warning", async () => {
      const main = page.getByRole("main");
      await main.locator('[data-provider-id="recovered-provider-1"]').getByRole("button").filter({ hasText: "Recovered provider 1" }).first().click();
      const dialog = page.getByRole("dialog", { name: "Recovered provider 1", exact: true });
      await expect(dialog).toBeVisible();
      await dialog.getByRole("tab", { name: en.models.tabConnection, exact: true }).click();
      const apiAddress = dialog.getByLabel(en.models.apiAddress, { exact: true });
      await apiAddress.fill("http://127.0.0.1:2/v1");
      await assertAlertFollowsLanguage(dialog.getByText(en.models.movedKeyHint, { exact: true }).or(dialog.getByText(zh.models.movedKeyHint, { exact: true })), changeLanguage, en.models.movedKeyHint, zh.models.movedKeyHint);
      await apiAddress.fill("http://127.0.0.1:1/v1");
      await dialog.getByRole("tab", { name: en.models.tabModels, exact: true }).click();
      await expect(dialog.getByRole("button", { name: en.models.selectAll, exact: true })).toBeVisible();
      await expect(dialog.getByRole("button", { name: en.models.clearSelection, exact: true })).toBeVisible();
      await expect(dialog.getByRole("button", { name: en.models.invertSelection, exact: true })).toBeVisible();
      await dialog.getByRole("button", { name: formatMessage(en.models.configureModelCapabilitiesFor, { id: "recovered-model-1" }), exact: true }).click();
      const overrideDialog = page.getByRole("dialog", { name: formatMessage(en.models.overrideTitle, { id: "recovered-model-1" }), exact: true });
      await expect(overrideDialog).toBeVisible();
      await assertEnglish(overrideDialog, "Model capabilities override dialog");
      await overrideDialog.getByRole("button", { name: en.shared.cancel, exact: true }).click();
      await expect(overrideDialog).toBeHidden();
      await dialog.getByRole("button", { name: en.shared.dialogClose, exact: true }).click();
      await expect(dialog).toBeHidden();
    });

    const credentials = { accessKey: "fixture-access", secretKey: "fixture-secret" };
    const storageConfigs = {
      local: { basePath: join(process.env.MORNING_HOME!, "validation-disk") },
      s3: { bucket: "fixture-bucket", region: "us-east-1" },
      oss: { endpoint: "http://127.0.0.1:1", bucket: "fixture-bucket", ...credentials },
      cos: { bucket: "fixture-bucket", appID: "1250000000", region: "ap-tokyo", secretID: "fixture-access", cosSecret: "fixture-secret" },
      qiniu: { bucket: "fixture-bucket", downloadDomain: "http://127.0.0.1:1", ...credentials },
    };
    type StorageField = keyof typeof adminStorageEnglish;
    const storageCases: [string, StorageField][] = [["local", "id"]];
    for (const [type, values] of Object.entries(storageConfigs)) {
      for (const field of Object.keys(values) as StorageField[]) storageCases.push([type, field]);
    }
    for (const [index, [type, field]] of storageCases.entries()) {
      const id = `recovered-storage-${index}`;
      const name = `Recovered storage ${index}`;
      const message = (text: typeof en.storage | typeof zh.storage) => field === "id"
        ? text.idInvalid : formatMessage(text.missing, { field: text[field] });
      await verify({
        branch: `Storage: ${type} ${field}`, route: "/admin/storage", open: en.storage.add, save: en.storage.create,
        messages: [message(en.storage), message(zh.storage)],
        prepare: async (dialog) => {
          const values: Partial<Record<StorageField, string>> = { id, ...storageConfigs[type as keyof typeof storageConfigs] };
          const input = (key: StorageField) => key === "secretKey" || key === "cosSecret"
            ? dialog.getByLabel(en.storage[key]).and(dialog.locator('input[type="password"]'))
            : dialog.getByRole("textbox", { name: en.storage[key], exact: true });
          await dialog.getByRole("combobox", { name: en.storage.type, exact: true }).selectOption(type);
          await dialog.getByLabel(en.storage.name, { exact: true }).fill(name);
          if (type === "s3") {
            await input("endpoint").fill("http://127.0.0.1:1");
            await input("accessKey").fill(credentials.accessKey);
            await input("secretKey").fill(credentials.secretKey);
          }
          for (const [key, value] of Object.entries(values)) {
            if (key !== field) await input(key as StorageField).fill(value);
          }
          return () => input(field).fill(values[field]!);
        },
        readBack: () => assertRow(id, name),
      });
    }
  });

  test("tool service errors remain verbatim across live language changes", async ({ page }) => {
    const { tools: en } = catalogs("en-US");
    await signIn(page);
    const message = "Fixture denied: 测试工具。";
    await page.route("**/api/v1/tools", route => route.request().method() === "POST"
      ? route.fulfill({ status: 400, json: { code: "common.invalid_argument", message } }) : route.continue());
    const changeLanguage = await openLanguageControls(page);
    await page.goto("/ai/tools");
    await page.getByRole("button", { name: en.create, exact: true }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("textbox", { name: en.id, exact: true }).fill("denied_tool");
    await dialog.getByRole("combobox", { name: en.toolType, exact: true }).selectOption("httptool");
    await dialog.getByRole("button", { name: en.save, exact: true }).click();
    await assertAlertFollowsLanguage(dialog.getByRole("alert"), changeLanguage, message, message);
  });

  test("skill ID validation follows live language changes", async ({ page }) => {
    const { skills: en } = catalogs("en-US");
    const { skills: zh } = catalogs("zh-CN");
    await signIn(page);
    const changeLanguage = await openLanguageControls(page);
    await page.goto("/ai/skills");
    await page.getByRole("button", { name: en.createSkill, exact: true }).click();
    const dialog = page.getByRole("dialog");
    await dialog.locator("input").nth(0).fill("invalid skill");
    await assertAlertFollowsLanguage(dialog.getByRole("alert"), changeLanguage, en.idRule, zh.idRule);
  });
});

test("API-backed rows expose localized editors and confirmations without changing data", async ({ browser }) => {
  await seedAdminLanguageRows();
  for (const locale of locales) {
    const { keys, storage, remote, models, skills, tools, shared } = catalogs(locale);
    const context = await browser.newContext({ locale });
    try {
      const page = await context.newPage();
      await signIn(page);
      const main = page.getByRole("main");
      const button = (name: string) => main.getByRole("button", { name, exact: true });
      const checkEnglish = async (scope: Locator, label: string, data?: string[]) => {
        if (locale === "en-US") await assertEnglish(scope, label, data);
      };
      const openRow = async (path: string, name: string, data?: string[]) => {
        await page.goto(path);
        const row = main.getByRole("row").filter({ hasText: name });
        await expect(row.getByText(name, { exact: true })).toBeVisible();
        await checkEnglish(main, path, data);
        return row;
      };
      const select = async (row: Locator, name: string, accessibleName?: string) => {
        await row.press("Shift+F10");
        const menu = page.getByRole("menu");
        await expect(menu).toBeVisible();
        await checkEnglish(menu, `${page.url()} row menu`);
        const item = accessibleName
          ? menu.getByRole("menuitem").filter({ hasText: name })
          : menu.getByRole("menuitem", { name, exact: true });
        if (accessibleName) await expect(item).toHaveAccessibleName(accessibleName);
        await item.click();
      };
      const closeDialog = async (title: string, options: { confirm?: string; hint?: string; field?: readonly [string, string]; data?: string[] } = {}) => {
        const dialog = page.getByRole(options.confirm ? "alertdialog" : "dialog", { name: title, exact: true });
        await expect(dialog).toBeVisible();
        if (options.hint) await expect(dialog.getByText(options.hint, { exact: true })).toBeVisible();
        if (options.confirm) await expect(dialog.getByRole("button", { name: options.confirm, exact: true })).toBeVisible();
        if (options.field) await expect(dialog.getByLabel(options.field[0], { exact: true })).toHaveValue(options.field[1]);
        await checkEnglish(dialog, title, options.data);
        await dialog.getByRole("button", { name: shared.cancel, exact: true }).click();
        await expect(dialog).toBeHidden();
      };

      const keyRow = await openRow("/admin/apikeys", rows.key, [rows.key]);
      await select(keyRow, keys.edit);
      await closeDialog(keys.editTitle, { field: [keys.name, rows.key] });
      await select(keyRow, keys.replaceAction);
      await closeDialog(keys.replaceTitle, { hint: keys.replaceHint });
      await select(keyRow, keys.deleteMore);
      await closeDialog(formatMessage(keys.deleteTitle, { name: rows.key }), { confirm: keys.delete, hint: keys.deleteHint, data: [rows.key] });

      const storageRow = await openRow("/admin/storage", rows.storage.name);
      await select(storageRow, storage.edit);
      await closeDialog(formatMessage(storage.editTitle, { id: rows.storage.id }), { field: [storage.name, rows.storage.name] });
      await select(storageRow, storage.deleteMore);
      await closeDialog(formatMessage(storage.deleteTitle, { id: rows.storage.id }), { confirm: storage.delete, hint: storage.deleteHint });

      const remoteRow = await openRow("/admin/remotes", rows.remote);
      await select(remoteRow, remote.aliasMenu, locale === "en-US" ? `Set ${rows.remote} alias` : `设置 ${rows.remote} 的别名`);
      await closeDialog(remote.aliasTitle, { field: [remote.localAlias, rows.alias] });
      await select(remoteRow, formatMessage(remote.shareAction, { name: rows.remote }));
      await closeDialog(remote.shareTitle, { hint: remote.shareHint });
      await select(remoteRow, remote.remove);
      const removeTitle = locale === "en-US" ? `Remove ${rows.remote}?` : `移除 ${rows.remote}？`;
      await expect(page.getByRole("alertdialog").getByRole("heading")).toHaveText(removeTitle);
      await closeDialog(removeTitle, { confirm: remote.removeLink, hint: remote.removeLinkHint });

      await page.goto("/ai/models");
      const providerRow = main.locator(`[data-provider-id="${rows.provider.id}"]`);
      const providerToggle = providerRow.getByRole("button").filter({ hasText: rows.provider.name }).first();
      await expect(providerToggle).toBeVisible();
      await checkEnglish(main, "/ai/models");
      await providerToggle.click();
      const providerDialog = page.getByRole("dialog", { name: rows.provider.name, exact: true });
      await expect(providerDialog).toBeVisible();
      await checkEnglish(providerDialog, `${rows.provider.name} dialog (models)`);
      await providerDialog.getByRole("tab", { name: models.tabConnection, exact: true }).click();
      await expect(providerDialog.getByLabel(models.name, { exact: true })).toHaveValue(rows.provider.name);
      await checkEnglish(providerDialog, `${rows.provider.name} dialog (connection)`);
      await providerDialog.getByRole("button", { name: shared.dialogClose, exact: true }).click();
      await expect(providerDialog).toBeHidden();
      await providerRow.getByRole("button", { name: models.delete, exact: true }).click();
      await closeDialog(formatMessage(models.deleteTitle, { name: rows.provider.name }), { confirm: models.delete, hint: models.deleteHint });

      await page.route("**/api/v1/model-discovery", async route => {
        await route.fulfill({
          status: 200,
          json: {
            code: "ok",
            data: {
              detectedPreset: "custom-completions",
              detectedBaseURL: "http://127.0.0.1:1/v1",
              items: [
                {
                  upstreamModelID: "locale-demo-model",
                  status: "new",
                  known: true,
                  model: { modelID: "locale-demo-model" },
                  info: {
                    id: "locale-demo-model",
                    name: "Locale Demo Model",
                    kind: "llm",
                    contextWindow: 128000,
                    maxOutputTokens: 16384,
                    thinking: true,
                    inputModalities: ["text", "image"],
                    streaming: true,
                    toolCalling: true,
                    structuredOutput: true,
                    assumed: [],
                  },
                },
              ],
              removed: [],
            },
          },
        });
      });
      try {
        await main.getByRole("button", { name: models.addProvider, exact: true }).click();
        await expect(page.getByRole("dialog", { name: models.addProvider, exact: true })).toBeVisible();
        const addDialog = page.getByRole("dialog");
        await addDialog.getByRole("button", { name: models.customProvider, exact: true }).click();
        await addDialog.getByRole("textbox", { name: models.apiAddress, exact: true }).fill("http://127.0.0.1:1/v1");
        await addDialog.getByRole("button", { name: models.connectProvider, exact: true }).click();
        await expect(addDialog.getByText(models.selectModelsToImport, { exact: true })).toBeVisible();
        await expect(addDialog.getByRole("button", { name: models.selectAll, exact: true })).toBeVisible();
        await expect(addDialog.getByRole("button", { name: models.clearSelection, exact: true })).toBeVisible();
        await expect(addDialog.getByRole("button", { name: models.invertSelection, exact: true })).toBeVisible();
        await expect(addDialog.getByRole("button", { name: models.confirmImport, exact: true })).toBeVisible();
        await checkEnglish(addDialog, "Add provider Step 2 dialog");
        await addDialog.getByRole("button", { name: shared.dialogClose, exact: true }).click();
        await expect(addDialog).toBeHidden();
      } finally {
        await page.unroute("**/api/v1/model-discovery");
      }

      const skillRow = await openRow("/ai/skills", rows.skill.name, [rows.skill.description]);
      await expect(skillRow.getByText(rows.skill.description, { exact: true })).toBeVisible();
      await button(formatMessage(skills.editRow, { name: rows.skill.name })).click();
      await closeDialog(formatMessage(skills.editSkill, { id: rows.skill.id }), { field: [skills.content, rows.skill.content] });
      await select(skillRow, skills.deleteAction);
      await closeDialog(formatMessage(skills.deleteSkill, { name: rows.skill.name }), { confirm: skills.delete, hint: skills.deleteHint, data: [rows.skill.name] });

      const toolRow = await openRow("/ai/tools", rows.tool.name);
      await select(toolRow, formatMessage(tools.edit, { id: rows.tool.id }));
      await closeDialog(formatMessage(tools.editTitle, { id: rows.tool.id }), { field: [tools.name, rows.tool.name] });
      await select(toolRow, formatMessage(tools.delete, { id: rows.tool.id }));
      await closeDialog(formatMessage(tools.deleteTitle, { name: rows.tool.name }), { confirm: tools.deleteAction, hint: tools.deleteHint });
    } finally { await context.close(); }
  }
});

test("owned pages follow live English, Simplified Chinese, and English changes", async ({ browser }) => {
  const context = await browser.newContext({ locale: "en-US" });
  try {
    const page = await context.newPage();
    await signIn(page);
    const main = page.getByRole("main");
    await page.goto("/admin/apikeys");
    await expect(main.getByRole("heading", { level: 1, name: workspaceEnglish.ShellAPIKeys, exact: true })).toBeVisible();
    await expect(main.getByRole("button", { name: adminAPIKeysEnglish.createKey, exact: true })).toBeVisible();
    const changeLanguage = await openLanguageControls(page);
    await changeLanguage("zh-CN");
    await expect(main.getByRole("heading", { level: 1, name: workspaceChinese.ShellAPIKeys, exact: true })).toBeVisible();
    await expect(main.getByRole("button", { name: adminAPIKeysChinese.createKey, exact: true })).toBeVisible();
    await page.goto("/ai/skills");
    await expect(main.getByRole("heading", { level: 1, name: skillsChinese.title, exact: true })).toBeVisible();
    await expect(main.getByRole("button", { name: skillsChinese.createSkill, exact: true })).toBeVisible();
    await page.getByRole("button", { name: workspaceChinese.ShellSettings, exact: true }).click();
    await main.getByRole("combobox", { name: adminSystemChinese.changeLanguage, exact: true }).selectOption("en");
    await page.goBack();
    await expect(main.getByRole("heading", { level: 1, name: skillsEnglish.title, exact: true })).toBeVisible();
    await expect(main.getByRole("button", { name: skillsEnglish.createSkill, exact: true })).toBeVisible();
    await page.goto("/admin/system");
    await expect(main.getByRole("heading", { level: 1, name: workspaceEnglish.ShellGeneral, exact: true })).toBeVisible();
  } finally { await context.close(); }
});

for (const locale of locales) {
  test(`plugin loading and error use ${locale}, preserving the service message`, async ({ browser }) => {
    const { shared, workspace } = catalogs(locale);
    const context = await browser.newContext({ locale });
    const release = Promise.withResolvers<void>();
    try {
      const page = await context.newPage();
      await signIn(page);
      const message = "测试服务暂不可用";
      await page.route(url => url.pathname === "/api/v1/plugins", async route => {
        await release.promise;
        await route.fulfill({ status: 503, json: { code: "common.unavailable", message } });
      });
      await page.goto("/plugins");
      const main = page.getByRole("main");
      await expect(main.getByRole("status").getByText(workspace.Loading, { exact: true })).toBeVisible();
      if (locale === "en-US") await assertEnglish(main, "Plugin loading");
      release.resolve();
      const alert = main.getByRole("alert");
      await expect(alert.getByText(shared.loadErrorTitle(shared.resources.plugins), { exact: true })).toBeVisible();
      await expect(alert.getByRole("button", { name: shared.retry, exact: true })).toBeVisible();
      await alert.getByText(shared.details, { exact: true }).click();
      await expect(alert.getByText(message, { exact: true })).toBeVisible();
      if (locale === "en-US") await assertEnglish(main, "Plugin load error");
    } finally {
      release.resolve();
      await context.close();
    }
  });
}
