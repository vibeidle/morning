import { expect, test } from "@playwright/test";
import { workspaceChinese as labels } from "../src/locales/workspace";

test("browser history traverses Library entries without app controls", async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await page.goto("/workspace");
  const library = page.url();
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  await expect(header.getByRole("button", { name: /^(后退|前进|Back|Forward)$/ })).toHaveCount(0);
  await page.getByRole("treeitem", { name: "巡检清单" }).click();
  await expect(header).toContainText("已保存");
  const document = page.url();
  await page.getByRole("treeitem", { name: "设备巡检" }).click();
  await expect(page.getByRole("grid")).toBeVisible();
  await expect(header).toHaveCount(1);
  await expect(header.getByRole("navigation", { name: "面包屑导航" })).toContainText("设备巡检");
  await expect(header).toContainText("已保存");
  await expect(header.getByRole("button", { name: labels.ShellPageActions })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("设备巡检");
  await expect(header.getByRole("button", { name: /^(后退|前进|Back|Forward)$/ })).toHaveCount(0);
  const selected = page.getByRole("gridcell", { name: /^设备 · / }).first();
  await selected.click();
  await expect(selected).toHaveAttribute("aria-selected", "true");
  const table = page.url();
  await page.getByRole("button", { name: /^行操作 / }).first().click();
  await page.getByRole("menuitem", { name: "行详情", exact: true }).click();
  await page.getByRole("button", { name: "整页", exact: true }).click();
  await expect(page).toHaveURL(/[?&]row=/);
  await expect(header).toHaveCount(1);
  const rowBreadcrumb = header.getByRole("navigation", { name: "面包屑导航" });
  await expect(rowBreadcrumb.getByRole("button", { name: "设备巡检" })).toBeVisible();
  await expect(rowBreadcrumb).toContainText("北楼换气机");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("北楼换气机");
  const row = page.url();
  for (const [index, url] of [table, document, library].entries()) {
    await page.goBack();
    await expect(page).toHaveURL(url);
    if (index === 0) await expect(page.getByRole("gridcell", { name: /^设备 · / }).first()).toHaveAttribute("aria-selected", "true");
  }
  for (const url of [document, table, row]) {
    await page.goForward();
    await expect(page).toHaveURL(url);
  }
  await expect(header.getByRole("button", { name: /^(后退|前进|Back|Forward)$/ })).toHaveCount(0);
});

test("document header keeps breadcrumb, Saved and overflow without a parent arrow", async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await page.goto(`/workspace?path=${encodeURIComponent("/巡检清单.md")}`);
  const header = page.getByRole("region", { name: labels.ShellPageHeader, exact: true });
  await expect(header).toHaveCount(1);
  const headings = page.getByRole("heading", { level: 1 });
  await expect(page.getByLabel("文档可视编辑器").getByRole("heading", { level: 1 })).toHaveText("巡检清单");
  await expect(headings.and(page.locator(":not([contenteditable] *)"))).toHaveText("巡检清单");
  await expect(header.getByRole("navigation", { name: "面包屑导航" })).toContainText("巡检清单");
  await expect(header).toContainText("已保存");
  await expect(header.getByRole("button", { name: labels.ShellPageActions })).toBeVisible();
  await expect(header.getByRole("button", { name: "返回", exact: true })).toHaveCount(0);
});

test("browser Back asks before leaving an unsaved table-cell draft", async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await page.goto("/workspace");
  await page.getByRole("tree").getByRole("treeitem", { name: "设备巡检" }).click();
  await expect(page.getByRole("grid")).toBeVisible();
  const cell = page.getByRole("gridcell", { name: /^设备 · / }).first();
  await cell.dblclick();
  const editor = page.getByRole("textbox", { name: "设备", exact: true });
  await editor.press("Control+A");
  await editor.fill("unsaved navigation draft");
  await expect(editor).toHaveValue("unsaved navigation draft");
  await page.goBack();
  await expect(page.getByRole("alertdialog")).toContainText("未保存");
  await page.getByRole("button", { name: "继续编辑", exact: true }).click();
  await expect(page.getByRole("alertdialog")).toHaveCount(0);
  await page.goBack();
  await page.getByRole("button", { name: "放弃更改", exact: true }).click();
  await expect(page).toHaveURL(/\/workspace$/);
});
