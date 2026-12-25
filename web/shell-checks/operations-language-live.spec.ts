import { expect, test, type Locator, type Page } from "@playwright/test";
import { mkdirSync, realpathSync } from "node:fs";
import { join, sep } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { automationsChinese, automationsEnglish } from "../src/locales/automations";
import { chatChinese, chatEnglish } from "../src/locales/chat";
import { operationsControlsChinese, operationsControlsEnglish } from "../src/locales/operations-controls";
import { sharedEnglish } from "../src/locales/shared";

const instant = "2026-11-26T10:00:00Z";
const storedTime = "2026-11-26 10:00:00+00:00";
const channelID = "ch_0000000000e008000000000000";
const sessionName = "合成会话 Fixture conversation";
const body = "合成消息 Fixture message";
const sender = "合成发件人 Fixture sender";

async function withBackedUpConversation(page: Page, baseURL: string, check: () => Promise<void>) {
  const home = realpathSync(process.env.MORNING_HOME!);
  if (!home.startsWith(`${realpathSync("/tmp")}${sep}morning-`)) throw new Error("Chat fixture requires a disposable SQLite home");
  const db = new DatabaseSync(join(home, "db", "morning.db"));
  db.exec("PRAGMA busy_timeout=5000");
  const directory = join(home, "backup", channelID, "db");
  const path = join(directory, "backup.db");
  try {
    db.prepare(`INSERT INTO channels (id, morning_id, type, account_id, name, message_backup_enabled, created_at, updated_at)
      SELECT ?, id, 'language-fixture', 'fixture', 'Fixture Channel', false, ?, ? FROM mornings`).run(channelID, storedTime, storedTime);
    try {
      mkdirSync(directory, { recursive: true });
      new DatabaseSync(path).close();
      const sessions = await page.request.get(`${baseURL}/api/v1/channels/${channelID}/sessions`);
      expect(sessions.ok()).toBe(true);
      const backup = new DatabaseSync(path);
      try {
        backup.exec("PRAGMA busy_timeout=5000");
        backup.prepare(`INSERT OR REPLACE INTO sessions (id, channel_id, name, last_message_time, content, backup_history_complete, backup_message_count)
          VALUES ('room', ?, ?, ?, ?, true, 1)`).run(channelID, sessionName, storedTime, body);
        backup.prepare(`INSERT OR REPLACE INTO messages (id, channel_id, session_id, session_name, sender_id, sender_name, content, type, time, is_mention_self)
          VALUES ('message', ?, 'room', ?, 'contact', ?, ?, 'text', ?, false)`).run(channelID, sessionName, sender, body, storedTime);
      } finally {
        backup.close();
      }
      await check();
    } finally {
      db.prepare("DELETE FROM channels WHERE id = ?").run(channelID);
    }
  } finally {
    db.close();
  }
}

async function switchLanguage(page: Page, choice: "English" | "简体中文") {
  const current = new URL(page.url());
  if (current.pathname !== "/admin/system") {
    await page.getByRole("button", { name: /^(Settings|设置)$/ }).first().click();
    await expect(page).toHaveURL(/\/admin\/system$/);
  }
  await page.getByRole("main").getByRole("button", { name: /^(Change interface language|更改界面语言)$/ }).click();
  await page.getByRole("menuitemradio", { name: choice, exact: true }).click();
  await expect(page.getByRole("menu")).toBeHidden();
  await expect(page.locator("html")).toHaveAttribute("lang", choice === "English" ? "en" : "zh-CN");
}

async function expectLiveSwitch(target: Locator, page: Page, english: string, chinese: string, languagePage?: Page) {
  const before = target.getByText(english, { exact: true });
  const after = target.getByText(chinese, { exact: true });
  const url = page.url();
  await expect(before).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  const navigations: string[] = [];
  page.on("framenavigated", frame => {
    if (frame === page.mainFrame()) navigations.push(frame.url());
  });
  const helperPage = languagePage ?? await page.context().newPage();
  try {
    if (!languagePage) await helperPage.goto("/admin/system");
    await switchLanguage(helperPage, "简体中文");
    await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");
    await expect(after).toBeVisible();
    await expect(before).toBeHidden();
    await switchLanguage(helperPage, "English");
    await expect(page.locator("html")).toHaveAttribute("lang", "en");
    await expect(before).toBeVisible();
    await expect(after).toBeHidden();
    expect(page.url()).toBe(url);
    expect(navigations).toEqual([]);
  } finally {
    if (!languagePage) await helperPage.close();
  }
}

test.use({ locale: "en-US", serviceWorkers: "block" });

test.beforeEach(async ({ context, baseURL }) => {
  await context.route("**/*", route => new URL(route.request().url()).origin === baseURL ? route.continue() : route.abort());
  const login = await context.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
  expect(login.ok()).toBe(true);
});

test("Chat time-target hint follows both language switches without reload", async ({ page, baseURL }) => {
  await withBackedUpConversation(page, baseURL!, async () => {
    await page.goto(`/chat/${channelID}/room?at=${encodeURIComponent(instant)}`);
    const message = page.getByLabel(/^(Chat messages|聊天消息)$/).getByText(body, { exact: true });
    await expect(message).toBeVisible();
    await expect(page.getByText(sender, { exact: true })).toBeVisible();
    await expect(page.getByText(sessionName, { exact: true }).first()).toBeVisible();
    await expectLiveSwitch(page.locator("main"), page, chatEnglish.openedMessagesNearThatTime, chatChinese.openedMessagesNearThatTime);
    await expect(message).toBeVisible();
    await expect(page.getByText(sender, { exact: true })).toBeVisible();
    await expect(page.getByText(sessionName, { exact: true }).first()).toBeVisible();
  });
});

test("Runs keeps the source error open while its explanation changes language", async ({ page }) => {
  await page.route("**/api/v1/runs*", route => route.fulfill({ json: { code: "ok", data: { items: [], pagination: { has_more_before: true } } } }));
  await page.goto("/runs");
  const error = page.getByRole("alert");
  await error.getByText(sharedEnglish.details, { exact: true }).click();
  await expectLiveSwitch(error, page, operationsControlsEnglish.theSourceReturnedAnIncompletePageCursor, operationsControlsChinese.theSourceReturnedAnIncompletePageCursor);
});

test("Automation validation changes language without closing the form", async ({ page, context }) => {
  await page.goto("/automations");
  const languagePage = await context.newPage();
  await languagePage.goto("/");
  await page.getByRole("button", { name: automationsEnglish.guidedNewTitle, exact: true }).click();
  await page.getByRole("dialog").locator("button[type=submit]").click();
  await expectLiveSwitch(page.locator('[data-field="name"]'), page, automationsEnglish.nameIsRequired, automationsChinese.nameIsRequired, languagePage);
  await expect(page.getByRole("dialog")).toBeVisible();
});
