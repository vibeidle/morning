import { expect, test } from "@playwright/test";
import { adminAPIKeysChinese as apiKeysLabels } from "../src/locales/admin-apikeys";
import { adminSystemChinese as systemLabels } from "../src/locales/admin-system";
import { formatMessage } from "../src/locales/format-message";
import { modelsChinese as modelsLabels } from "../src/locales/models";
import { operationsControlsChinese as controlsLabels } from "../src/locales/operations-controls";
import { workspaceChinese as workspaceLabels } from "../src/locales/workspace";
import { apiJSON, loginAsAdmin, startFakeModelServer, type FakeModelServer } from "./helpers";

let fakeModel: FakeModelServer | undefined;
const MODEL_ID = "demo/model-a:v1";

test.beforeAll(async () => {
  fakeModel = await startFakeModelServer({ models: [MODEL_ID] });
});

test.afterAll(async () => {
  await fakeModel?.close();
});

test("persists General appearance theme and device name across reload, and navigates Gateway and About", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);
  await page.goto("/admin/system");

  const appearanceGroup = page.getByRole("radiogroup", { name: workspaceLabels.ShellAppearance });
  await appearanceGroup.getByRole("radio", { name: workspaceLabels.ShellDark, exact: true }).click();
  await expect(page.locator("html")).toHaveClass(/\bdark\b/);
  expect(await page.evaluate(() => localStorage.getItem("morning-theme"))).toBe("dark");

  await appearanceGroup.getByRole("radio", { name: workspaceLabels.ShellLight, exact: true }).click();
  await expect(page.locator("html")).not.toHaveClass(/\bdark\b/);
  expect(await page.evaluate(() => localStorage.getItem("morning-theme"))).toBe("light");

  await page.reload();
  await expect(page.locator("html")).not.toHaveClass(/\bdark\b/);
  expect(await page.evaluate(() => localStorage.getItem("morning-theme"))).toBe("light");
  await expect(
    page
      .getByRole("radiogroup", { name: workspaceLabels.ShellAppearance })
      .getByRole("radio", { name: workspaceLabels.ShellLight, exact: true }),
  ).toHaveAttribute("aria-checked", "true");

  const updatedDeviceName = "Morning Admin QA";
  const nameInput = page.getByLabel(systemLabels.instanceName, { exact: true });
  await nameInput.fill(updatedDeviceName);
  const saveNameResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/morning" && res.request().method() === "PUT",
  );
  await page.getByRole("button", { name: systemLabels.save, exact: true }).click();
  expect((await saveNameResponse).status()).toBe(200);

  await page.reload();
  await expect(page.getByLabel(systemLabels.instanceName, { exact: true })).toHaveValue(updatedDeviceName);

  const settingsNav = page.getByRole("navigation", { name: workspaceLabels.ShellSettings });
  await settingsNav.getByRole("button", { name: workspaceLabels.ShellNetwork, exact: true }).click();
  await settingsNav.getByRole("link", { name: workspaceLabels.ShellGateway, exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/network$/);
  await expect(page.getByRole("heading", { level: 1, name: systemLabels.httpGateway, exact: true })).toBeVisible();
  await expect(page.getByLabel(systemLabels.httpPort, { exact: true })).toBeVisible();

  const systemSettings = await apiJSON<{ version: string }>(request, "system-settings");
  const morningInfo = await apiJSON<{ id: string }>(request, "morning");
  expect(systemSettings.version.trim().length).toBeGreaterThan(0);
  expect(morningInfo.id.trim().length).toBeGreaterThan(0);

  await settingsNav.getByRole("link", { name: workspaceLabels.ShellAbout, exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/about$/);
  await expect(page.getByRole("heading", { name: systemLabels.version, exact: true })).toBeVisible();
  await expect(page.getByText(systemSettings.version, { exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: systemLabels.instanceID, exact: true })).toBeVisible();
  await expect(page.locator("code", { hasText: morningInfo.id })).toHaveText(morningInfo.id);
});

test("adds custom model provider with slash/colon model ID, persists default model, and restores empty state on delete", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);
  await page.goto("/ai/models");

  const main = page.getByRole("main");
  await expect(main.locator('[data-section="add-provider"]')).toBeVisible();
  await main.getByRole("button", { name: modelsLabels.customProvider, exact: true }).click();

  await main.getByLabel(modelsLabels.apiAddress).fill(fakeModel!.baseURL);
  await main.getByLabel(modelsLabels.apiKey).fill("sk-loopback-test");

  await main.getByRole("button", { name: modelsLabels.connectProvider, exact: true }).click();
  await expect(main.getByText(MODEL_ID, { exact: true })).toBeVisible();

  await main.getByRole("button", { name: modelsLabels.selectAll, exact: true }).click();
  const createProviderResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/modelproviders" && res.request().method() === "POST",
  );
  await main.getByRole("button", { name: modelsLabels.confirmImport, exact: true }).click();
  expect((await createProviderResponse).status()).toBe(200);

  const availableSection = main.locator('[data-section="available-models"]');
  const providersSection = main.locator('[data-section="providers"]');
  const defaultSection = main.locator('[data-section="default-model"]');
  await expect(availableSection).toContainText(MODEL_ID);
  await expect(providersSection).toBeVisible();

  const defaultCombo = defaultSection.getByRole("combobox");
  const currentDefault = await defaultCombo.getAttribute("data-value");
  if (currentDefault !== MODEL_ID) {
    const starBtn = availableSection.getByRole("button", {
      name: formatMessage(modelsLabels.setDefaultModelFor, { id: MODEL_ID }),
      exact: true,
    });
    const setDefaultResponse = page.waitForResponse(
      res => new URL(res.url()).pathname === "/api/v1/settings" && res.request().method() === "PUT",
    );
    await starBtn.click();
    expect((await setDefaultResponse).status()).toBe(200);
  }
  await expect(defaultCombo).toHaveAttribute("data-value", MODEL_ID);

  await page.reload();
  await expect(main.locator('[data-section="available-models"]')).toContainText(MODEL_ID);
  await expect(main.locator('[data-section="default-model"]').getByRole("combobox")).toHaveAttribute(
    "data-value",
    MODEL_ID,
  );

  await main
    .locator('[data-section="providers"]')
    .getByRole("button", { name: modelsLabels.delete, exact: true })
    .first()
    .click();
  const confirmDialog = page.getByRole("alertdialog");
  await expect(confirmDialog).toBeVisible();
  const deleteProviderResponse = page.waitForResponse(
    res => /^\/api\/v1\/modelproviders\/[^/]+$/.test(new URL(res.url()).pathname) && res.request().method() === "DELETE",
  );
  await confirmDialog.getByRole("button", { name: modelsLabels.delete, exact: true }).click();
  expect((await deleteProviderResponse).status()).toBe(200);
  await expect(confirmDialog).toBeHidden();

  await page.reload();
  await expect(main.locator('[data-section="add-provider"]')).toBeVisible();
  await expect(main.locator('[data-section="providers"]')).toHaveCount(0);
  const afterDeleteSettings = await apiJSON<{ defaultModelID?: string }>(request, "settings");
  expect(afterDeleteSettings.defaultModelID ?? "").toBe("");
});

test("creates API key, verifies live auth, masks in list across reload, and revokes access on delete", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);
  await page.goto("/admin/apikeys");

  await page.getByRole("button", { name: apiKeysLabels.createKey, exact: true }).first().click();
  const createDialog = page.getByRole("dialog");
  await expect(createDialog).toBeVisible();

  const keyName = "E2E Audit Key";
  await createDialog
    .getByRole("radiogroup", { name: apiKeysLabels.presetLabel })
    .getByRole("radio", { name: apiKeysLabels.presetCustom, exact: true })
    .click();
  await createDialog.getByLabel(apiKeysLabels.name, { exact: true }).fill(keyName);
  await createDialog.getByLabel(apiKeysLabels.allowWorkspaceRead).click();

  const createKeyResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/apikeys" && res.request().method() === "POST",
  );
  await createDialog.getByRole("button", { name: apiKeysLabels.create, exact: true }).click();
  expect((await createKeyResponse).status()).toBe(201);

  const secretDialog = page.getByRole("dialog");
  const plaintextSecret = (await secretDialog.locator("code").first().textContent())?.trim() ?? "";
  expect(plaintextSecret.length).toBeGreaterThan(12);
  await secretDialog.getByRole("button", { name: apiKeysLabels.done, exact: true }).click();
  await expect(secretDialog).toBeHidden();

  const keyRow = page.locator("tbody tr").filter({ hasText: keyName });
  await expect(keyRow).toBeVisible();
  await expect(keyRow).not.toContainText(plaintextSecret);
  await expect(keyRow.locator("code")).toContainText("…");

  const authOK = await request.get("/api/v1/me", {
    headers: { Authorization: `Bearer ${plaintextSecret}` },
  });
  expect(authOK.status()).toBe(200);

  await page.reload();
  const reloadedRow = page.locator("tbody tr").filter({ hasText: keyName });
  await expect(reloadedRow).toBeVisible();
  await expect(reloadedRow).not.toContainText(plaintextSecret);

  await reloadedRow
    .getByRole("button", { name: formatMessage(controlsLabels.actionsFor, { name: keyName }), exact: true })
    .click();
  await page.getByRole("menuitem", { name: apiKeysLabels.deleteMore, exact: true }).click();

  const confirmDialog = page.getByRole("alertdialog");
  await expect(confirmDialog).toBeVisible();
  const deleteKeyResponse = page.waitForResponse(
    res => /^\/api\/v1\/apikeys\/[^/]+$/.test(new URL(res.url()).pathname) && res.request().method() === "DELETE",
  );
  await confirmDialog.getByRole("button", { name: apiKeysLabels.delete, exact: true }).click();
  expect((await deleteKeyResponse).status()).toBe(200);

  const apiKeysReload = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/apikeys"
      && res.request().method() === "GET"
      && res.status() === 200,
  );
  await page.reload();
  await apiKeysReload;
  await expect(
    page.getByText(apiKeysLabels.currentSession, { exact: true }).or(page.getByText(apiKeysLabels.noKeys, { exact: true })),
  ).toBeVisible();
  await expect(page.locator("tbody tr").filter({ hasText: keyName })).toHaveCount(0);

  const authRevoked = await request.get("/api/v1/me", {
    headers: { Authorization: `Bearer ${plaintextSecret}` },
  });
  expect(authRevoked.status()).toBe(401);
});
