import { expect, test } from "@playwright/test";
import { adminSystemChinese, adminSystemEnglish } from "../src/locales/admin-system";
import { libraryChinese, libraryEnglish } from "../src/locales/library";
import { ADMIN_KEY, apiJSON, loginAsAdmin } from "./helpers";

test("rejects an invalid API key, logs in as admin, logs out, and guards protected routes", async ({ page }) => {
  await page.goto("/");
  await expect(page).toHaveURL(/\/login/);

  const keyInput = page.getByLabel("API Key");
  await keyInput.fill("sk-invalid-shell-check-key");
  await page.getByRole("button", { name: libraryChinese.LoginSubmit, exact: true }).click();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(page).toHaveURL(/\/login/);

  await keyInput.fill(ADMIN_KEY);
  await page.getByRole("button", { name: libraryChinese.LoginSubmit, exact: true }).click();
  await expect(page).toHaveURL(/\/assistant$/);
  await expect(page.getByRole("navigation", { name: libraryChinese.ShellMainNavigation, exact: true })).toBeVisible();

  await page.getByRole("button", { name: libraryChinese.ShellMore, exact: true }).click();
  await page.getByRole("menuitem", { name: libraryChinese.ShellLogout, exact: true }).click();
  await expect(page).toHaveURL(/\/login/);

  await page.goto("/automations");
  await expect(page).toHaveURL(/\/login/);
});

test("redirects a non-admin API key to Channels and hides Settings entry points", async ({ page, request }) => {
  const created = await apiJSON<{ id: string; key: string }>(request, "apikeys", {
    method: "POST",
    data: { name: "Scoped Reader", admin: false, status: 1 },
  });
  try {
    await loginAsAdmin(page, created.key);
    await page.goto("/admin/apikeys");
    await expect(page).toHaveURL(/\/channels$/);
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(libraryChinese.ShellChannels);
    await expect(page.getByRole("button", { name: libraryChinese.ShellSettings, exact: true })).toHaveCount(0);
    await expect(page.getByRole("navigation", { name: libraryChinese.ShellSettings, exact: true })).toHaveCount(0);
    await expect(page.getByRole("button", { name: libraryChinese.ShellToggleSettings, exact: true })).toHaveCount(0);

    await page.goto("/admin/system");
    await expect(page).toHaveURL(/\/channels$/);
  } finally {
    await apiJSON(request, `apikeys/${created.id}`, { method: "DELETE" });
  }
});

test("toggles Settings with ControlOrMeta+comma, persists locale across reload, and keeps the main shell on 404", async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto("/automations?source=journey#return");
  await page.getByRole("region", { name: libraryChinese.ShellPageHeader, exact: true }).waitFor();

  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/admin\/system$/);
  await expect(page.getByRole("dialog")).toHaveCount(0);

  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/automations\?source=journey#return$/);

  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/admin\/system$/);

  const html = page.locator("html");
  await expect(html).toHaveAttribute("lang", "zh-CN");

  const zhLanguageSelect = page.getByRole("combobox", { name: adminSystemChinese.changeLanguage, exact: true });
  await zhLanguageSelect.selectOption("en");
  await expect(html).toHaveAttribute("lang", "en");
  await expect(page.getByRole("navigation", { name: libraryEnglish.ShellMainNavigation, exact: true })).toBeVisible();

  await page.reload();
  await expect(html).toHaveAttribute("lang", "en");
  const enLanguageSelect = page.getByRole("combobox", { name: adminSystemEnglish.changeLanguage, exact: true });
  await expect(enLanguageSelect).toHaveValue("en");
  await expect(page.getByRole("navigation", { name: libraryEnglish.ShellMainNavigation, exact: true })).toBeVisible();

  await enLanguageSelect.selectOption("zh-Hans");
  await expect(html).toHaveAttribute("lang", "zh-CN");
  await page.reload();
  await expect(html).toHaveAttribute("lang", "zh-CN");
  await expect(page.getByRole("navigation", { name: libraryChinese.ShellMainNavigation, exact: true })).toBeVisible();

  await page.goto("/non-existent-shell-route");
  await expect(page.getByRole("heading", { level: 1, name: libraryChinese.NotFoundTitle, exact: true })).toBeVisible();
  await expect(page.getByRole("navigation", { name: libraryChinese.ShellMainNavigation, exact: true })).toBeVisible();
  await page.getByRole("link", { name: libraryChinese.NotFoundHome, exact: true }).click();
  await expect(page).toHaveURL(/\/assistant$/);
});
