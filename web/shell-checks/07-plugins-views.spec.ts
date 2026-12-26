import { expect, test } from "@playwright/test";
import { formatMessage } from "../src/locales/format-message";
import { pluginsChinese as pluginsLabels } from "../src/locales/plugins";
import { workspaceChinese as workspaceLabels } from "../src/locales/workspace";
import { ADMIN_KEY, apiJSON, installInlinePlugin, loginAsAdmin } from "./helpers";

const PLUGIN_NAME = "e2e-board";
const PAGE_TITLE = "Demo Board";
const VIEW_MARKER = "E2E Sandboxed Board Content";
const ANCHOR_PLUGIN_NAME = "e2e-anchor";
const ANCHOR_PAGE_TITLE = "Anchor Board";
let anchorInstalled = false;

test.beforeAll(async ({ request }) => {
  for (const name of [PLUGIN_NAME, ANCHOR_PLUGIN_NAME]) {
    await request.post("/api/v1/call", {
      headers: { Authorization: `Bearer ${ADMIN_KEY}` },
      data: { name: "plugin.control", args: { op: "uninstall", name } },
    });
  }

  await installInlinePlugin(request, {
    manifest: {
      name: PLUGIN_NAME,
      version: "1.0.0",
      description: "Lightweight E2E sandboxed view plugin",
      ui: {
        pages: [
          {
            id: "main",
            title: PAGE_TITLE,
            entry: "view.html",
          },
        ],
      },
    },
    files: {
      "view.html": `<!doctype html><html><head><meta charset="utf-8"><title>${PAGE_TITLE}</title></head><body><main><h1>${PAGE_TITLE}</h1><p data-board-marker="ready">${VIEW_MARKER}</p></main></body></html>`,
    },
  });
});

test.afterAll(async ({ request }) => {
  if (anchorInstalled) {
    await apiJSON(request, `plugins/${ANCHOR_PLUGIN_NAME}`, { method: "DELETE" });
    anchorInstalled = false;
  }
});

test("manages installed plugin, pins sidebar view, renders sandboxed iframe across reload, and uninstalls cleanly", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);

  await page.goto("/plugins");
  await expect(page).toHaveURL(/\/settings\/plugins$/);

  const pluginRow = page.locator("tbody tr").filter({ hasText: PLUGIN_NAME });
  await expect(pluginRow).toBeVisible();

  await pluginRow.getByRole("button", { name: PLUGIN_NAME, exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/settings/plugins/installed/${PLUGIN_NAME}$`));

  const tablist = page.getByRole("tablist", { name: pluginsLabels.DetailTabsLabel });
  await expect(tablist).toBeVisible();
  const settingsTab = tablist.getByRole("tab", { name: pluginsLabels.TabSettings, exact: true });
  const activityTab = tablist.getByRole("tab", { name: pluginsLabels.TabActivity, exact: true });
  const introTab = tablist.getByRole("tab", { name: pluginsLabels.TabIntro, exact: true });

  await settingsTab.click();
  await expect(settingsTab).toHaveAttribute("aria-selected", "true");
  await activityTab.click();
  await expect(activityTab).toHaveAttribute("aria-selected", "true");
  await introTab.click();
  await expect(introTab).toHaveAttribute("aria-selected", "true");

  await page.goto("/settings/plugins");
  const installedRow = page.locator("tbody tr").filter({ hasText: PLUGIN_NAME });
  const pinSwitch = installedRow.getByRole("switch", {
    name: formatMessage(pluginsLabels.ShowInPrimaryMenuLabel, { name: PLUGIN_NAME }),
    exact: true,
  });
  await expect(pinSwitch).toBeVisible();

  const initialPinned = (await pinSwitch.getAttribute("aria-checked")) === "true";
  if (!initialPinned) {
    const pinSave = page.waitForResponse(
      res => new URL(res.url()).pathname === `/api/v1/plugins/${PLUGIN_NAME}/pin` && res.request().method() === "PUT",
    );
    await pinSwitch.click();
    expect((await pinSave).status()).toBe(200);
  }
  await expect(pinSwitch).toHaveAttribute("aria-checked", "true");

  await page.reload();
  await expect(
    page.locator("tbody tr").filter({ hasText: PLUGIN_NAME }).getByRole("switch", {
      name: formatMessage(pluginsLabels.ShowInPrimaryMenuLabel, { name: PLUGIN_NAME }),
      exact: true,
    }),
  ).toHaveAttribute("aria-checked", "true");

  await page.goto("/assistant");
  const extensionsGroup = page.getByRole("group", { name: workspaceLabels.ShellExtensions });
  await expect(extensionsGroup).toBeVisible();
  await extensionsGroup.getByRole("link", { name: PAGE_TITLE, exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/plugins/${PLUGIN_NAME}/main$`));

  const iframe = page.locator('iframe[sandbox="allow-scripts"]');
  await expect(iframe).toBeVisible();
  const initialSrc = await iframe.getAttribute("src");
  expect(initialSrc).toMatch(/^\/api\/v1\/views\/plugin\/e2e-board\/main\/[0-9a-f]{64}/);

  const frame = page.frameLocator('iframe[sandbox="allow-scripts"]');
  await expect(frame.getByRole("heading", { name: PAGE_TITLE, exact: true })).toBeVisible();
  await expect(frame.locator('[data-board-marker="ready"]')).toHaveText(VIEW_MARKER);

  await page.reload();
  await expect(page).toHaveURL(new RegExp(`/plugins/${PLUGIN_NAME}/main$`));
  await expect(page.locator('iframe[sandbox="allow-scripts"]')).toHaveAttribute("src", initialSrc!);
  await expect(page.frameLocator('iframe[sandbox="allow-scripts"]').locator('[data-board-marker="ready"]')).toHaveText(
    VIEW_MARKER,
  );

  await installInlinePlugin(request, {
    manifest: {
      name: ANCHOR_PLUGIN_NAME,
      version: "1.0.0",
      description: "Control plugin to verify sidebar hydration after uninstall",
      ui: {
        pages: [
          {
            id: "main",
            title: ANCHOR_PAGE_TITLE,
            entry: "view.html",
          },
        ],
      },
    },
    files: {
      "view.html": `<!doctype html><html><head><meta charset="utf-8"><title>${ANCHOR_PAGE_TITLE}</title></head><body><main><h1>${ANCHOR_PAGE_TITLE}</h1></main></body></html>`,
    },
  });
  anchorInstalled = true;
  await apiJSON(request, `plugins/${ANCHOR_PLUGIN_NAME}/pin`, {
    method: "PUT",
    data: { pinnedPages: ["main"] },
  });

  await page.goto(`/settings/plugins/installed/${PLUGIN_NAME}`);
  await page.getByRole("button", { name: pluginsLabels.MoreActions, exact: true }).click();
  await page.getByRole("menuitem", { name: pluginsLabels.Uninstall, exact: true }).click();

  const uninstallDialog = page.getByRole("dialog");
  await expect(uninstallDialog).toBeVisible();
  const uninstallResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/plugins/${PLUGIN_NAME}` && res.request().method() === "DELETE",
  );
  await uninstallDialog.getByRole("button", { name: pluginsLabels.Uninstall, exact: true }).click();
  expect((await uninstallResponse).status()).toBe(200);

  await expect(page).toHaveURL(/\/settings\/plugins$/);
  const pluginsListReload = page.waitForResponse(res => {
    const url = new URL(res.url());
    return url.pathname === "/api/v1/plugins"
      && res.request().method() === "GET"
      && url.searchParams.get("management") === "true"
      && res.status() === 200;
  });
  await page.reload();
  await pluginsListReload;
  await expect(page.locator("tbody tr").filter({ hasText: ANCHOR_PLUGIN_NAME })).toBeVisible();
  await expect(page.locator("tbody tr").filter({ hasText: PLUGIN_NAME })).toHaveCount(0);

  const sidebarCatalogLoad = page.waitForResponse(res => {
    const url = new URL(res.url());
    return url.pathname === "/api/v1/plugins"
      && res.request().method() === "GET"
      && url.searchParams.get("management") === "true"
      && res.status() === 200;
  });
  await page.goto("/assistant");
  await sidebarCatalogLoad;
  await expect(page.locator("[data-assistant-empty]")).toBeVisible();
  await expect(page.getByRole("link", { name: workspaceLabels.ShellChat, exact: true })).toBeVisible();
  const hydratedExtensionsGroup = page.getByRole("group", { name: workspaceLabels.ShellExtensions });
  await expect(hydratedExtensionsGroup).toBeVisible();
  await expect(hydratedExtensionsGroup.getByRole("link", { name: ANCHOR_PAGE_TITLE, exact: true })).toBeVisible();
  await expect(hydratedExtensionsGroup.getByRole("link", { name: PAGE_TITLE, exact: true })).toHaveCount(0);
  await expect(page.getByRole("link", { name: PAGE_TITLE, exact: true })).toHaveCount(0);
});
