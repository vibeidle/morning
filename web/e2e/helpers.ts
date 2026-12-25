import { expect, type Page } from "@playwright/test";
import { workspaceChinese } from "../src/locales/workspace";
import { ADMIN_KEY, TEST_SOURCE_EVENTS_URL } from "./env";

export function uniq(prefix: string): string {
  return `${prefix}-${crypto.randomUUID()}`;
}

export async function login(page: Page) {
  await page.goto("/");
  await expect(page).toHaveURL(/\/login/);
  await page.getByRole("textbox", { name: "API Key", exact: true }).fill(ADMIN_KEY);
  await page.getByRole("button", { name: workspaceChinese.LoginSubmit }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(workspaceChinese.ShellChat);
}

/** Reports a native fact through the real test-only Channel source. */
export async function emitSource(type: string, data: unknown) {
  const response = await fetch(TEST_SOURCE_EVENTS_URL, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ type, data }) });
  if (!response.ok) throw new Error(`source emit ${type}: ${response.status} ${await response.text()}`);
}
