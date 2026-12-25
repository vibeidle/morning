import { expect, test } from "@playwright/test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";

test.beforeEach(async ({ page }) => {
  const response = await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
  expect(response.ok()).toBe(true);
});

for (const [languages, library] of [
  [["en-US", "zh-CN"], "Library"],
  [["fr-FR"], "Library"],
  [["zh-CN", "en-US"], "资料库"],
] as const) {
  test(`Follow system: ${languages.join(", ")}`, async ({ page }) => {
    await page.addInitScript(tags => Object.defineProperty(navigator, "languages", { value: tags }), [...languages]);
    await page.goto("/workspace");
    await expect(page.getByRole("complementary", { name: library, exact: true })).toBeVisible();
  });
}

test("language applies live from either entry and persists on reload", async ({ page }) => {
  await page.goto("/admin/system");
  const main = page.getByRole("main");
  await main.getByRole("button", { name: "更改界面语言", exact: true }).click();
  await page.getByRole("menuitemradio", { name: "跟随系统" }).click();
  await expect(page.getByRole("button", { name: "设置", exact: true })).toBeVisible();
  await main.getByRole("button", { name: "更改界面语言", exact: true }).click();
  await page.getByRole("menuitemradio", { name: "English" }).click();
  await expect(page.getByRole("button", { name: "Settings", exact: true })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await page.reload();
  await expect(page.getByRole("button", { name: "Settings", exact: true })).toBeVisible();
  await captureChoices(page, "en");
  await page.goto("/assistant");
  await page.getByRole("button", { name: "Settings", exact: true }).click();
  await page.getByRole("main").getByRole("button", { name: "Change interface language", exact: true }).click();
  await page.getByRole("menuitemradio", { name: "简体中文" }).click();
  await expect(page.getByRole("menu")).toBeHidden();
  await expect(page.getByRole("button", { name: "设置", exact: true })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");
  await page.reload();
  await expect(page.getByRole("button", { name: "设置", exact: true })).toBeVisible();
  await captureChoices(page, "zh-Hans");
});

async function captureChoices(page: import("@playwright/test").Page, locale: string) {
  const directory = process.env.MORNING_WEB_LOCALE_SHOTS;
  if (!directory) return;
  await mkdir(directory, { recursive: true });
  for (const theme of ["light", "dark"]) {
    await page.evaluate(dark => document.documentElement.classList.toggle("dark", dark), theme === "dark");
    await page.getByRole("main").getByRole("button", { name: locale === "en" ? "Change interface language" : "更改界面语言", exact: true }).click();
    await expect(page.getByRole("menuitemradio", { name: "English" })).toBeVisible();
    await page.waitForTimeout(250);
    await page.screenshot({ path: join(directory, `browser-${theme}-${locale}.png`) });
    await page.keyboard.press("Escape");
  }
}
