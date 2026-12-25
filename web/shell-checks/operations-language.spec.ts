import { expect, test, type Page } from "@playwright/test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { agentSessionChinese, agentSessionEnglish } from "../src/locales/agent-session";
import { assistantChinese, assistantEnglish } from "../src/locales/assistant";
import { automationsChinese, automationsEnglish } from "../src/locales/automations";
import { channelsChinese, channelsEnglish } from "../src/locales/channels";
import { chatChinese, chatEnglish } from "../src/locales/chat";
import { entitiesChinese, entitiesEnglish } from "../src/locales/entities";
import { filesChinese, filesEnglish } from "../src/locales/files";
import { operationsControlsChinese, operationsControlsEnglish } from "../src/locales/operations-controls";
import { formatMessage } from "../src/locales/format-message";
import { outboxChinese, outboxEnglish } from "../src/locales/outbox";
import { runsChinese, runsEnglish } from "../src/locales/runs";
import { sharedChinese, sharedEnglish } from "../src/locales/shared";
import { webhooksChinese, webhooksEnglish } from "../src/locales/webhooks";
import { workbenchChinese, workbenchEnglish } from "../src/locales/workbench";
import { workspaceChinese, workspaceEnglish } from "../src/locales/workspace";

const instant = "2026-11-26T10:00:00Z";
const session = { id: "room", channelID: "ch_fixture", name: "Fixture conversation", updatedAt: instant };
const channel = { id: "ch_fixture", name: "Fixture Channel", accountID: "local", type: "morning-cli", online: true, messageBackupEnabled: true };
const automation = { id: "am_fixture", name: "A $& B $' C $$ D", trigger: "manual", enabled: true, action: { function: "fixture.tools.read", arguments: {} }, sessionRules: [] };
const run = { id: "run_fixture", automationID: automation.id, status: "succeeded", stage: "completed", startedAt: instant, config: { name: automation.name }, steps: [{ id: "step_fixture", name: "Fixture step", status: "succeeded", startedAt: instant, input: { count: 1 }, output: { sample: 1 } }] };
const step = { id: "step_fixture", name: "Fixture step", status: "succeeded", startedAt: instant, input: { count: 1 }, output: { sample: 1 } };
const file = { id: "file_fixture", name: "fixture.txt", status: "success", size: 18, createdAt: instant };
const entity = { identityURI: `morning://channels/${channel.id}/contacts/contact`, channelID: channel.id, channelType: channel.type, kind: "contact", sourceID: "contact", name: "Fixture contact", refCount: 0, orphaned: false };
const contact = { id: "contact", name: entity.name };
const group = { id: "group", name: "Fixture group" };
const webhook = { id: "wh_fixture", url: "http://127.0.0.1:1/fixture", enabled: true, events: ["message.created"], sessionRules: [], createdAt: instant };
const draft = { id: "obx_draft", status: "draft", name: "Fixture draft", totalCount: 1, candidates: [{ position: 0, contents: [{ type: "text", content: "Fixture content" }] }], targets: [{ channelID: channel.id, sessionID: session.id, status: "pending" }] };
const scheduled = { ...draft, id: "obx_scheduled", status: "scheduled", name: "Fixture schedule", scheduledAt: "2099-11-26T10:00:00Z" };
const failed = { ...draft, id: "obx_failed", status: "failed", name: "Fixture failed task", failedCount: 1 };
const record = { id: "as_fixture", createdAt: instant, updatedAt: instant, entryCount: 1 };
const message = { id: "message", channelID: channel.id, sessionID: session.id, type: "text", content: "数据保留原样", senderName: "Fixture sender", time: instant };
const list = (...items: unknown[]) => ({ items, pagination: {} });

async function useFixtures(page: Page) {
  const responses: Record<string, unknown> = {
    "/api/v1/channels": list(channel),
    "/api/v1/channels/ch_fixture": channel,
    "/api/v1/channels/ch_fixture/contacts": list(contact),
    "/api/v1/channels/ch_fixture/contacts/contact": contact,
    "/api/v1/channels/ch_fixture/groups": list(group),
    "/api/v1/channels/ch_fixture/groups/group/members": list(),
    "/api/v1/channels/ch_fixture/sessions": list(session),
    "/api/v1/channels/ch_fixture/sessions/room": session,
    "/api/v1/channels/ch_fixture/sessions/room/messages": list(message),
    "/api/v1/channels/ch_fixture/tools": list({ name: "message.send", readOnly: false }, { name: "fixture.read", readOnly: true, description: "来源工具描述" }),
    "/api/v1/chat/config": { modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 },
    "/api/v1/models": list(),
    "/api/v1/settings": { defaultModelID: "" },
    "/api/v1/chat/sessions": list(session),
    "/api/v1/chat/sessions/room": session,
    "/api/v1/chat/sessions/room/messages": list({ ...message, isSelf: true }),
    "/api/v1/chat/sessions/room/questions": list(),
    "/api/v1/files": list(),
    "/api/v1/automations": list(automation),
    "/api/v1/automations/am_fixture": automation,
    "/api/v1/automations/am_fixture/sessions": list(),
    "/api/v1/runs": list(run),
    "/api/v1/runs/run_fixture": run,
    "/api/v1/runs/run_fixture/steps": list(step),
    "/api/v1/stepruns/step_fixture": step,
    "/api/v1/agentsessions": list(record),
    "/api/v1/agentsessions/as_fixture": record,
    "/api/v1/agentsessions/as_fixture/entries": list(),
    "/api/v1/directory": { ...list(entity), coverage: { excludedChannels: [] } },
    "/api/v1/identities/references": list(),
    "/api/v1/outbox": list(draft, scheduled, failed),
    "/api/v1/outbox/obx_draft": draft,
    "/api/v1/outbox/obx_scheduled": scheduled,
    "/api/v1/outbox/obx_failed": failed,
    "/api/v1/webhooks": list(webhook),
    "/api/v1/webhooks/wh_fixture": webhook,
    "/api/v1/webhooks/wh_fixture/calls": list(),
  };
  await page.route("**/api/v1/**", async route => {
    const request = route.request();
    if (request.method() !== "GET") return route.abort();
    const url = new URL(request.url());
    const pathname = url.pathname;
    if (pathname === "/api/v1/identities/detail" && url.searchParams.get("uri") === entity.identityURI) {
      return route.fulfill({ json: { code: "ok", data: { ...entity, note: "", hasIdentityRow: false } } });
    }
    if (pathname === "/api/v1/outbox") {
      const statusParam = url.searchParams.get("status");
      const allOutbox = [draft, scheduled, failed];
      const filtered = statusParam ? allOutbox.filter(item => statusParam.split(",").includes(item.status)) : allOutbox;
      return route.fulfill({ json: { code: "ok", data: { items: filtered, total: filtered.length, pagination: {} } } });
    }
    if (!(pathname in responses)) return route.fallback();
    return route.fulfill({ json: { code: "ok", data: responses[pathname] } });
  });
}

async function interfaceText(page: Page) {
  return page.locator("main, [role=dialog], [role=alertdialog], [role=menu], [data-sonner-toast]").evaluateAll(roots => {
    const text: string[] = [];
    for (const root of roots) {
      const eligible = (element: Element) => !element.closest("[data-locale-data]") && element.checkVisibility({ checkVisibilityCSS: true });
      const nodes = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = nodes.nextNode(); node; node = nodes.nextNode()) {
        if (node.parentElement && eligible(node.parentElement)) text.push(node.textContent ?? "");
      }
      for (const element of [root, ...root.querySelectorAll("[aria-label], [aria-description], [title], [placeholder], [alt]")]) {
        if (!eligible(element)) continue;
        for (const attribute of ["aria-label", "aria-description", "title", "placeholder", "alt"]) {
          const value = element.getAttribute(attribute);
          if (value) text.push(value);
        }
      }
    }
    return [...new Set(text.map(value => value.trim()).filter(Boolean))];
  });
}

for (const locale of ["en-US", "zh-CN"]) {
  const english = locale === "en-US";
  const agent = english ? agentSessionEnglish : agentSessionChinese;
  const assistant = english ? assistantEnglish : assistantChinese;
  const automations = english ? automationsEnglish : automationsChinese;
  const channels = english ? channelsEnglish : channelsChinese;
  const chat = english ? chatEnglish : chatChinese;
  const controls = english ? operationsControlsEnglish : operationsControlsChinese;
  const entities = english ? entitiesEnglish : entitiesChinese;
  const files = english ? filesEnglish : filesChinese;
  const outbox = english ? outboxEnglish : outboxChinese;
  const runs = english ? runsEnglish : runsChinese;
  const shared = english ? sharedEnglish : sharedChinese;
  const webhooks = english ? webhooksEnglish : webhooksChinese;
  const workbench = english ? workbenchEnglish : workbenchChinese;
  const routes = [
    ["/", assistant.howCanIHelp], ["/chat", chat.noChatAccountsConnected], ["/assistant", assistant.howCanIHelp],
    ["/channels", channels.noChannelsYet], ["/uploads", files.noFiles], ["/automations", automations.noAutomationsYet],
    ["/runs", runs.noRunsYet], ["/agent-sessions", agent.noAgentRecordsYet], ["/entities", entities.noDirectoryYet],
    ["/outbox", workbench.outboxEmptyDefault], ["/webhooks", webhooks.noWebhooksYet],
    ["/channels/ch_missing", shared.loadErrorTitle(shared.resources.channel)],
    ["/automations/am_missing", shared.loadErrorTitle(shared.resources.automation)],
    ["/runs/run_missing", shared.loadErrorTitle(shared.resources.run)],
    ["/agent-sessions/as_missing", shared.loadErrorTitle(shared.resources.agentSessions)],
    [`/entities?uri=${encodeURIComponent(`morning://channels/${channel.id}/contacts/missing`)}`, shared.loadErrorTitle(shared.resources.entity)],
    ["/webhooks/wh_missing", shared.loadErrorTitle(shared.resources.webhook)],
  ] as const;

  async function assertCopy(page: Page, label: string) {
    await expect(page.locator("main, [role=dialog], [role=alertdialog], [role=menu]").filter({ hasText: label }).first()).toBeVisible();
    const strings = await interfaceText(page);
    if (english) expect(strings.filter(value => /\p{Script=Han}/u.test(value))).toEqual([]);
  }

  async function openMenu(page: Page, item: string) {
    const header = page.getByRole("region", { name: english ? workspaceEnglish.ShellPageHeader : workspaceChinese.ShellPageHeader, exact: true });
    await header.getByRole("button", { name: english ? workspaceEnglish.ShellPageActions : workspaceChinese.ShellPageActions, exact: true }).click();
    await assertCopy(page, item);
    await page.getByRole("menuitem", { name: item, exact: true }).click();
  }

  async function dialog(page: Page, label: string, close = true) {
    const panel = page.getByRole("dialog").or(page.getByRole("alertdialog")).last();
    await expect(panel).toBeVisible();
    await expect(panel).toContainText(label);
    await assertCopy(page, label);
    if (close) {
      const id = await panel.getAttribute("id");
      expect(id).toBeTruthy();
      await page.keyboard.press("Escape");
      await expect(page.locator(`[id="${id}"]`)).toBeHidden();
    }
  }

  async function capture(page: Page, name: string, theme = "light") {
    const directory = process.env.MORNING_WEB_LOCALE_SHOTS;
    if (!directory) return;
    await mkdir(directory, { recursive: true });
    await page.screenshot({ path: join(directory, `${name}-${theme}-${english ? "en" : "zh-Hans"}.png`), fullPage: true });
  }

  test.describe(locale, () => {
    test.use({ locale, colorScheme: "light" });
    test.beforeEach(async ({ page }) => {
      await page.route("**/*", route => new URL(route.request().url()).origin === process.env.SHELL_BASE_URL ? route.continue() : route.abort());
      const response = await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
      expect(response.ok()).toBe(true);
    });

    for (const [path, label] of routes) {
      test(path, async ({ page }, info) => {
        await page.goto(path);
        await expect(page.locator("html")).toHaveAttribute("lang", english ? "en" : locale);
        await assertCopy(page, label);
        const strings = await interfaceText(page);
        await info.attach("interface", { body: JSON.stringify(strings), contentType: "application/json" });
        await capture(page, path === "/" ? "home" : path.slice(1).replaceAll("/", "-"));
        if (path === "/") {
          await page.evaluate(() => document.documentElement.classList.add("dark"));
          await capture(page, "home", "dark");
        }
      });
    }

    test("Assistant history, composer controls, and session actions", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/assistant");
      await assertCopy(page, assistant.howCanIHelp);
      const historySidebar = page.getByRole("complementary", { name: assistant.conversationHistory, exact: true });
      await expect(historySidebar).toBeVisible();
      await expect(historySidebar).toContainText(session.name);
      await assertCopy(page, session.name);

      const header = page.getByRole("region", { name: english ? workspaceEnglish.ShellPageHeader : workspaceChinese.ShellPageHeader, exact: true });
      await expect(header.getByRole("button", { name: english ? workspaceEnglish.ShellPageActions : workspaceChinese.ShellPageActions, exact: true })).toHaveCount(0);

      await expect(page.locator("[data-composer-model]")).toContainText(assistant.noModelConfigured);

      await page.locator("[data-composer-permission]").click();
      await assertCopy(page, assistant.permissionStandard);
      await expect(page.getByRole("menuitemradio", { name: new RegExp(assistant.permissionReadOnly) })).toBeVisible();
      await expect(page.getByRole("menuitemradio", { name: new RegExp(assistant.permissionFullAccess) })).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(page.getByRole("menu", { name: assistant.permissionMode })).toBeHidden();

      await page.locator("[data-composer-model]").click();
      const reasoningSlider = page.getByRole("slider", { name: assistant.reasoningEffort });
      await expect(reasoningSlider).toBeVisible();
      if (english) {
        const popoverText = await reasoningSlider.locator("xpath=ancestor::*[@data-align][1]").innerText();
        expect(/\p{Script=Han}/u.test(popoverText)).toBe(false);
      }
      await page.keyboard.press("Escape");
      await expect(page.getByRole("listbox", { name: assistant.model })).toBeHidden();
      await expect(reasoningSlider).toBeHidden();

      await page.goto("/assistant/room");
      await assertCopy(page, session.name);
      await header.getByRole("button", { name: english ? workspaceEnglish.ShellPageActions : workspaceChinese.ShellPageActions, exact: true }).click();
      await assertCopy(page, assistant.rename);
      await expect(page.getByRole("menuitem", { name: assistant.delete, exact: true })).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(page.getByRole("menuitem", { name: assistant.delete, exact: true })).toBeHidden();
    });

    test("Chat conversation and view switch", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/chat/ch_fixture/room");
      await expect(page.getByLabel(chat.messageContent, { exact: true })).toBeVisible();
      await expect(page.getByText(message.content, { exact: true })).toBeVisible();
      await capture(page, "chat-conversation");
      for (const label of [chat.switchToChatView, chat.switchToAssistantView]) {
        await expect(page.getByText(message.content, { exact: true })).toBeVisible();
        await assertCopy(page, session.name);
        await page.getByRole("button", { name: label }).click();
      }
    });

    test("Channel settings, backup confirmation and tool call", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/channels/ch_fixture");
      await assertCopy(page, channels.connectionAndSource);
      await capture(page, "channel-detail");
      await page.getByRole("button", { name: channels.channelSettings, exact: true }).click();
      await dialog(page, channels.accountNames);
      await page.getByRole("button", { name: channels.clearCopies, exact: true }).click();
      await dialog(page, channels.deleteCopies);
      await page.getByRole("tab", { name: channels.directory, exact: true }).click();
      for (const [tab, name] of [[channels.contact, contact.name], [channels.group, group.name]]) {
        await page.getByRole("tab", { name: tab, exact: true }).click();
        await page.getByRole("row", { name: new RegExp(name) }).click();
        await dialog(page, channels.refreshFromSource);
      }
      await page.getByRole("tab", { name: channels.tools, exact: true }).click();
      await page.getByRole("listitem").filter({ hasText: "fixture.read" }).getByRole("button", { name: channels.run, exact: true }).click();
      await dialog(page, formatMessage(channels.runTool, { name: "fixture.read" }));
    });

    test("Files import and delete confirmation", async ({ page }) => {
      await useFixtures(page);
      await page.unroute("**/api/v1/**");
      await page.route("**/api/v1/**", async route => {
        if (route.request().method() !== "GET") return route.abort();
        const pathname = new URL(route.request().url()).pathname;
        if (pathname === "/api/v1/files") return route.fulfill({ json: { code: "ok", data: list(file) } });
        return route.fallback();
      });
      await page.goto("/uploads");
      await assertCopy(page, file.name);
      await openMenu(page, files.importFromUrl);
      await dialog(page, files.importFromUrl);
      await page.getByRole("button", { name: formatMessage(controls.actionsFor, { name: file.name }) }).click();
      await page.getByRole("menuitem", { name: files.deleteMenu, exact: true }).click();
      await dialog(page, formatMessage(files.deleteFile, { name: file.name }));
    });

    test("Files loading and error keep the server message intact", async ({ page }) => {
      const requested = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const serverMessage = "文件服务暂时不可用";
      await page.route("**/api/v1/files?*", async route => {
        requested.resolve();
        await release.promise;
        await route.fulfill({ status: 503, json: { code: "common.unavailable", message: serverMessage } });
      });
      await page.goto("/uploads");
      await requested.promise;
      try {
        await assertCopy(page, english ? workspaceEnglish.ShellFilesAttachments : workspaceChinese.ShellFilesAttachments);
        await expect(page.getByText(files.noFiles, { exact: true })).toBeHidden();
      } finally {
        release.resolve();
      }
      await assertCopy(page, shared.loadErrorTitle(shared.resources.files));
      await page.getByRole("alert").getByText(shared.details, { exact: true }).click();
      await expect(page.getByRole("alert").getByText(serverMessage, { exact: true })).toBeVisible();
      await assertCopy(page, shared.retry);
    });

    test("Automation create, edit and delete confirmation", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/automations");
      await assertCopy(page, automation.name);
      await page.getByRole("button", { name: automations.guidedNewTitle, exact: true }).click();
      await expect(page).toHaveURL(/\/automations\/new$/);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await assertCopy(page, automations.guidedNewTitle);
      await page.getByRole("radiogroup", { name: automations.actionKind }).getByRole("radio", { name: automations.actionKindFunction, exact: true }).click();
      await assertCopy(page, automations.installedFunctions);
      await page.goto("/automations");
      await page.locator(`[data-automation-row="${automation.id}"]`).getByText(automation.name, { exact: true }).click();
      await assertCopy(page, automations.recentRuns);
      await capture(page, "automation-detail");
      await openMenu(page, automations.edit);
      await expect(page).toHaveURL(new RegExp(`/automations/${automation.id}/edit$`));
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await assertCopy(page, automations.guidedEditTitle);
      await page.getByRole("button", { name: automations.cancel, exact: true }).click();
      await expect(page).toHaveURL(new RegExp(`/automations/${automation.id}$`));
      await openMenu(page, workbench.actionDeleteRule);
      const confirm = page.getByRole("alertdialog");
      const title = formatMessage(automations.deleteAutomation, { name: automation.name });
      const heading = confirm.getByRole("heading");
      await expect.soft(heading).toHaveText(title);
      await expect.soft(confirm).toHaveAccessibleName(title);
      await expect(heading).toContainText(automation.name);
      await dialog(page, title);
    });

    test("Run report, configuration, step details and delete confirmation", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/runs/run_fixture");
      await assertCopy(page, runs.reportText);
      await capture(page, "run-detail");
      await page.getByRole("button", { name: new RegExp(step.name) }).click();
      await page.getByRole("button", { name: runs.viewStepPayload, exact: true }).click();
      await assertCopy(page, runs.input);
      await openMenu(page, runs.delete);
      await dialog(page, formatMessage(runs.deleteRunTitle, { title: automation.name }));
    });

    test("Agent record and identity detail", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/agent-sessions/as_fixture");
      await assertCopy(page, agent.noEntriesYet);
      await capture(page, "agent-session-detail");
      await page.goto("/entities");
      await page.getByRole("link", { name: entity.name, exact: true }).click();
      await assertCopy(page, entities.sourceDirectory);
      await capture(page, "entity-detail");
    });

    test("Outbox broadcast, draft approval, reschedule and confirmations", async ({ page }) => {
      await useFixtures(page);
      await page.route(`**/api/v1/outbox/${draft.id}/candidates`, route => {
        if (route.request().method() !== "POST") return route.fallback();
        return route.fulfill({
          json: {
            code: "ok",
            data: {
              position: 1,
              authorKind: "principal",
              candidateDigest: "dig_working",
              editVersion: 1,
              contents: draft.candidates[0].contents,
            },
          },
        });
      });
      await page.goto("/outbox");
      await assertCopy(page, draft.name);
      await page.locator("[data-workbench-toolbar]").getByRole("button", { name: workbench.outboxNewMessage, exact: true }).click();
      await expect(page).toHaveURL(/\/outbox\/new$/);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await assertCopy(page, outbox.composeTitle);
      await assertCopy(page, outbox.composeStep1Title);
      await page.goto("/outbox");
      await page.locator(`[data-outbox-row="${draft.id}"]`).click();
      await expect(page).toHaveURL(new RegExp(`/outbox/${draft.id}$`));
      const detail = page.locator("[data-outbox-detail]");
      await expect(detail).toBeVisible();
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await assertCopy(page, workbench.outboxSendToHeading);
      await detail.getByRole("button", { name: workbench.outboxEditMessage, exact: true }).click();
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await assertCopy(page, workbench.outboxEditingDraft);
      await detail.getByRole("button", { name: workbench.outboxCancelAndRestore, exact: true }).click();
      await page.getByRole("button", { name: workbench.outboxDiscard, exact: true }).click();
      await assertCopy(page, outbox.confirmDiscardHint);
      await detail.getByRole("button", { name: outbox.cancel, exact: true }).click();
      await page.goto(`/outbox/${scheduled.id}`);
      await expect(detail).toBeVisible();
      await page.getByRole("button", { name: workbench.outboxCancelSend, exact: true }).click();
      await assertCopy(page, outbox.onlyTargetsThatHaveNot);
      await detail.getByRole("button", { name: outbox.cancel, exact: true }).click();
      await page.getByRole("button", { name: workbench.outboxEditSchedule, exact: true }).click();
      await assertCopy(page, outbox.theNewSendTimeMust);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await page.goto(`/outbox/${failed.id}`);
      await expect(detail).toBeVisible();
      await page.getByRole("button", { name: workbench.outboxRetryFailed, exact: true }).click();
      await assertCopy(page, outbox.allContentWillBeSent);
      await detail.getByRole("button", { name: outbox.cancel, exact: true }).click();
    });

    test("Webhook create, edit and delete confirmation", async ({ page }) => {
      await useFixtures(page);
      await page.goto("/webhooks");
      await assertCopy(page, "127.0.0.1:1/fixture");
      await page.getByRole("button", { name: webhooks.newWebhook, exact: true }).click();
      await dialog(page, webhooks.newWebhook);
      await page.getByRole("link", { name: "127.0.0.1:1/fixture", exact: true }).click();
      await assertCopy(page, webhooks.deliveryHistory);
      await capture(page, "webhook-detail");
      await page.getByRole("button", { name: webhooks.edit, exact: true }).click();
      await dialog(page, webhooks.editWebhook);
      await openMenu(page, webhooks.delete);
      await dialog(page, shared.webhooksDeleteTitle(webhook.url));
    });
  });
}
