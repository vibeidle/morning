import { expect, test } from "@playwright/test";
import { assistantChinese as assistantLabels } from "../src/locales/assistant";
import { apiJSON, loginAsAdmin, startFakeModelServer, type FakeModelServer } from "./helpers";

const PROVIDER_ID = "journey-chat-provider";
const ALPHA_MODEL_ID = "loopback/alpha";
const BETA_MODEL_ID = "loopback/beta";
const SKILL_ID = "journey-weekly-summary";

let fakeModel: FakeModelServer;
let originalSettings: Record<string, unknown>;
let originalChatConfig: Record<string, unknown>;

test.beforeAll(async ({ request }) => {
  originalSettings = await apiJSON<Record<string, unknown>>(request, "settings");
  originalChatConfig = await apiJSON<Record<string, unknown>>(request, "chat/config");
  fakeModel = await startFakeModelServer({
    models: [ALPHA_MODEL_ID, BETA_MODEL_ID],
    reply: (_body, index) => `Deterministic assistant reply #${index + 1}`,
  });

  await apiJSON(request, "modelproviders", {
    method: "POST",
    data: {
      id: PROVIDER_ID,
      name: "Journey Loopback Provider",
      preset: "custom-responses",
      baseURL: fakeModel.baseURL,
      models: [
        {
          modelID: ALPHA_MODEL_ID,
          name: "Loopback Alpha",
          kind: "llm",
          contextWindow: 32768,
          thinking: true,
          reasoningLevels: ["low", "high"],
          streaming: true,
          toolCalling: true,
        },
        {
          modelID: BETA_MODEL_ID,
          name: "Loopback Beta",
          kind: "llm",
          contextWindow: 32768,
          thinking: true,
          reasoningLevels: ["low", "high"],
          streaming: true,
          toolCalling: true,
        },
      ],
    },
  });
  await apiJSON(request, "settings", { method: "PUT", data: { defaultModelID: ALPHA_MODEL_ID } });
  await apiJSON(request, "chat/config", {
    method: "PUT",
    data: { modelID: "", reasoning: "", fastMode: false, permissionMode: "standard" },
  });
  await apiJSON(request, "skills", {
    method: "POST",
    data: {
      id: SKILL_ID,
      name: "周报汇总",
      description: "自动生成团队周报",
      content: "按项目汇总本周进展。",
    },
  });
});

test.afterAll(async ({ request }) => {
  await apiJSON(request, "chat/config", { method: "PUT", data: originalChatConfig }).catch(() => undefined);
  await apiJSON(request, "settings", { method: "PUT", data: originalSettings }).catch(() => undefined);
  await apiJSON(request, `modelproviders/${PROVIDER_ID}`, { method: "DELETE" }).catch(() => undefined);
  await apiJSON(request, `skills/${SKILL_ID}`, { method: "DELETE" }).catch(() => undefined);
  await fakeModel?.close();
});

test("creates a conversation, verifies reload persistence, and renames, searches, and deletes it in history", async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto("/assistant");
  await expect(page.locator("[data-assistant-empty]")).toBeVisible();

  const prompt = "Summarize Q4 engineering milestone alpha";
  const input = page.locator("[data-assistant-composer] [data-composer-input]");
  await input.fill(prompt);
  await input.press("Enter");

  await expect(page).toHaveURL(/\/assistant\/session_[^/]+$/);
  const transcript = page.locator("[data-assistant-transcript]");
  await expect(transcript).toContainText(prompt);
  await expect(transcript).toContainText("Deterministic assistant reply #1");

  const sessionURL = page.url();
  const sessionID = sessionURL.split("/").pop()!;

  await page.reload();
  await expect(page).toHaveURL(sessionURL);
  await expect(transcript).toContainText(prompt);
  await expect(transcript).toContainText("Deterministic assistant reply #1");

  const history = page.getByRole("complementary", { name: assistantLabels.conversationHistory });
  const sessionLink = history.locator(`a[href="/assistant/${sessionID}"]`);
  await expect(sessionLink).toBeVisible();
  const sessionRow = sessionLink.locator("..");
  await sessionRow.hover();
  await sessionRow.getByRole("button", { name: assistantLabels.sessionActions, exact: true }).click();
  await page.getByRole("menuitem", { name: assistantLabels.rename, exact: true }).click();

  const renameInput = history.getByRole("textbox", { name: assistantLabels.renameConversation, exact: true });
  await expect(renameInput).toBeVisible();
  await renameInput.fill("Renamed Milestone Thread");
  await renameInput.press("Enter");
  await expect(sessionLink).toContainText("Renamed Milestone Thread");

  await page.reload();
  await expect(history.locator(`a[href="/assistant/${sessionID}"]`)).toContainText("Renamed Milestone Thread");

  const searchInput = history.getByPlaceholder(assistantLabels.searchConversations);
  await searchInput.fill("Renamed Milestone");
  await expect(history.locator(`a[href="/assistant/${sessionID}"]`)).toBeVisible();
  await searchInput.fill("NoSuchThreadXYZ");
  await expect(history.locator(`a[href="/assistant/${sessionID}"]`)).toHaveCount(0);
  await searchInput.fill("");
  await expect(history.locator(`a[href="/assistant/${sessionID}"]`)).toBeVisible();

  const updatedRow = history.locator(`a[href="/assistant/${sessionID}"]`).locator("..");
  await updatedRow.hover();
  await updatedRow.getByRole("button", { name: assistantLabels.sessionActions, exact: true }).click();
  await page.getByRole("menuitem", { name: assistantLabels.delete, exact: true }).click();
  await page.getByRole("button", { name: assistantLabels.deleteConversationAction, exact: true }).click();
  await expect(history.locator(`a[href="/assistant/${sessionID}"]`)).toHaveCount(0);

  await page.reload();
  await expect(history.locator(`a[href="/assistant/${sessionID}"]`)).toHaveCount(0);
});

test("persists Composer model switch via chat/config across reload, applies permission mode switch, and completes slash skills", async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto("/assistant");

  const composer = page.locator("[data-assistant-composer]");
  const footer = composer.locator("[data-composer-footer]");
  const permBtn = footer.locator("[data-composer-permission]");
  const modelBtn = footer.locator("[data-composer-model]");

  await expect(permBtn).toHaveAttribute("data-value", "standard");
  await expect(modelBtn).toContainText("Loopback Alpha");

  const modelSave = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/chat/config" && res.request().method() === "PUT",
  );
  await modelBtn.click();
  const listbox = page.getByRole("listbox", { name: assistantLabels.model });
  await listbox.getByRole("option", { name: /Loopback Beta/ }).click();
  expect((await modelSave).status()).toBe(200);
  await expect(modelBtn).toContainText("Loopback Beta");
  await page.keyboard.press("Escape");

  await page.reload();
  await expect(modelBtn).toContainText("Loopback Beta");
  const persisted = await apiJSON<{ modelID: string; permissionMode: string }>(page.request, "chat/config");
  expect(persisted.modelID).toBe(BETA_MODEL_ID);

  await permBtn.click();
  await page.getByRole("menuitemradio", { name: new RegExp(assistantLabels.permissionFullAccess) }).click();
  await expect(permBtn).toHaveAttribute("data-value", "full_access");

  const editor = composer.locator("[data-composer-input]");
  await editor.click();
  await editor.pressSequentially("/周报");
  const skillMenu = composer.locator('[data-composer-autocomplete="/"]');
  await expect(skillMenu).toBeVisible();
  await skillMenu.getByRole("option", { name: new RegExp(`周报汇总.*/${SKILL_ID}`) }).click();
  await expect(editor).toBeFocused();
  await expect(editor).toContainText(`/${SKILL_ID}`);

  const sendReq = page.waitForRequest(
    req => new URL(req.url()).pathname === "/api/v1/chat/messages" && req.method() === "POST",
  );
  await editor.press("Enter");
  expect((await sendReq).postDataJSON()).toMatchObject({ permissionMode: "full_access" });
  await expect(page).toHaveURL(/\/assistant\/session_[^/]+$/);
});
