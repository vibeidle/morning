import { expect, test } from "@playwright/test";
import { assistantChinese } from "../src/locales/assistant";
import { channelsChinese } from "../src/locales/channels";
import { chatChinese } from "../src/locales/chat";
import { formatMessage } from "../src/locales/format-message";
import { workspaceChinese as labels } from "../src/locales/workspace";
import { MODEL_URL } from "./env";
import { emitSource, login, uniq } from "./helpers";

test.use({ locale: "zh-CN" });

test("receives messages from an online Channel and replies after login", async ({ page }) => {
  await login(page);
  await page.getByRole("button", { name: labels.ShellSettings, exact: true }).click();
  await page.getByRole("navigation", { name: labels.ShellSettings, exact: true }).getByRole("link", { name: labels.ShellChannels, exact: true }).click();
  const main = page.getByRole("main");
  const channelInfoLink = page.getByRole("link", { name: "Example Channel", exact: true });
  const openChannelLink = page.getByRole("link", {
    name: formatMessage(channelsChinese.openChannelAction, { name: "Example Channel" }),
    exact: true,
  });
  const row = main.locator("div").filter({ has: channelInfoLink }).filter({ has: openChannelLink }).last();
  await expect(row.getByText(channelsChinese.online, { exact: true })).toBeVisible();
  await row.getByRole("link", {
    name: formatMessage(channelsChinese.openChannelAction, { name: "Example Channel" }),
    exact: true,
  }).click();
  await page.getByRole("navigation", { name: labels.ShellMainNavigation }).getByRole("link", { name: "Example Channel", exact: true }).click();
  await page.getByRole("link", { name: /Example room/ }).click();
  await expect(page.getByRole("heading", { name: "Example room" })).toBeVisible();

  const incoming = uniq("来自 Alice");
  await emitSource("message.created", {
    id: uniq("message"), sessionID: "room/main", senderID: "alice", senderName: "Alice",
    time: new Date().toISOString(), type: "text", content: incoming,
  });
  await expect(page.getByRole("paragraph").filter({ hasText: incoming })).toHaveText(incoming);

  const outgoing = uniq("回复 Alice");
  const composer = page.getByRole("textbox", { name: chatChinese.messageContent });
  await composer.fill(outgoing);
  await page.getByRole("button", { name: chatChinese.send, exact: true }).click();
  await expect(composer).toHaveValue("");
  await expect(page.getByLabel(chatChinese.chatMessages, { exact: true }).getByRole("paragraph").last()).toHaveText(outgoing);
  await page.reload();
  await expect(page.getByRole("paragraph").filter({ hasText: outgoing })).toHaveText(outgoing);
});

/** The model holds the terminal frame until the browser has rendered the first delta. */
test("shows the assistant reply before the stream ends and saves the session", async ({ page, request }) => {
  await login(page);
  await page.getByRole("navigation", { name: labels.ShellMainNavigation }).getByRole("link", { name: labels.ShellChat, exact: true }).click();
  const prompt = uniq("ping");
  const composer = page.getByRole("textbox", { name: assistantChinese.message, exact: true });
  await composer.fill(prompt);
  await composer.press("Enter");
  try {
    await expect(page.locator(".prose").last()).toHaveText("E2E 助手回复：");
    await expect(page.locator(".prose").getByText(`E2E 助手回复：${prompt}`, { exact: true })).toHaveCount(0);
  } finally {
    const finished = await request.post(`${MODEL_URL}/finish?prompt=${encodeURIComponent(prompt)}`);
    expect(finished.ok(), await finished.text()).toBe(true);
  }
  await expect(page.locator(".prose").getByText(`E2E 助手回复：${prompt}`, { exact: true })).toBeVisible();
  await expect(page).toHaveURL(/\/assistant\/[^/]+$/);
  await expect(composer).toBeEnabled();
  await page.reload();
  await expect(page.locator(".prose").getByText(`E2E 助手回复：${prompt}`, { exact: true })).toBeVisible();
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toContainText(prompt.slice(0, 20));
});
