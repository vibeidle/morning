import { expect, test } from "@playwright/test";
import { automationsChinese as automationsLabels } from "../src/locales/automations";
import { eventsChinese as eventsLabels } from "../src/locales/events";
import { outboxChinese as outboxLabels } from "../src/locales/outbox";
import { runsChinese as runsLabels } from "../src/locales/runs";
import { sharedChinese as sharedLabels } from "../src/locales/shared";
import { webhooksChinese as webhooksLabels } from "../src/locales/webhooks";
import { workbenchChinese as workbenchLabels } from "../src/locales/workbench";
import {
  ADMIN_KEY,
  apiJSON,
  installInlinePlugin,
  loginAsAdmin,
  startWebhookReceiver,
  type WebhookReceiver,
} from "./helpers";
import { connectOnlineChannel, type OnlineChannel } from "./online-channel";
import { requestID } from "./request-id";

let channelID = "";
let finger = "";
let onlineChannel: OnlineChannel | undefined;
let webhookReceiver: WebhookReceiver | undefined;

test.beforeAll(async ({ request }) => {
  const suffix = requestID().slice(-8);
  finger = `auto-ops-finger-${suffix}`;

  await request.post("/api/v1/call", {
    headers: { Authorization: `Bearer ${ADMIN_KEY}` },
    data: { name: "plugin.control", args: { op: "uninstall", name: "e2e-echo" } },
  });

  await installInlinePlugin(request, {
    manifest: {
      name: "e2e-echo",
      version: "1.0.0",
      description: "E2E automation echo plugin",
      tools: {
        echo: {
          script: "echo.js",
          description: "Return deterministic automation marker",
          readOnly: true,
          inputSchema: { type: "object", additionalProperties: false },
          outputSchema: { type: "object" },
        },
      },
    },
    files: {
      "echo.js": 'export default () => ({ ok: true, marker: "auto-e2e" });',
    },
  });

  await apiJSON(request, "plugins/e2e-echo/approve", {
    method: "POST",
    data: { enable: true },
  });

  const registerRes = await request.post("/api/channel", {
    headers: { Authorization: `Bearer ${ADMIN_KEY}` },
    data: {
      protocolVersion: 1,
      finger,
      channelType: "mock",
      accountID: `auto-ops-${suffix}`,
      selfID: "self",
      displayName: "Ops Channel",
    },
  });
  const registerBody = (await registerRes.json()) as { data: { channelID: string } };
  expect(registerRes.ok(), JSON.stringify(registerBody)).toBe(true);
  channelID = registerBody.data.channelID;

  onlineChannel = await connectOnlineChannel(process.env.SHELL_BASE_URL!, ADMIN_KEY, channelID, finger, {
    sessions: [
      {
        id: "room/ops",
        name: "Ops Room",
        lastMessageTime: "2026-12-26T10:00:00Z",
        content: "Initial ops check-in",
      },
    ],
  });

  await expect.poll(async () => {
    const channel = await apiJSON<{ online: boolean }>(request, `channels/${channelID}`);
    return channel.online;
  }).toBe(true);

  webhookReceiver = await startWebhookReceiver();
});

test.afterAll(async () => {
  await onlineChannel?.close();
  await webhookReceiver?.close();
});

test("creates automation rule, triggers real run from channel event, and persists run detail across reload", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);
  await page.goto("/automations");

  await page.getByRole("button", { name: automationsLabels.guidedNewTitle, exact: true }).first().click();
  await expect(page).toHaveURL(/\/automations\/new$/);

  const ruleName = "Ops Echo Rule";
  await page.locator('[data-field="name"] input').fill(ruleName);

  await page.getByRole("button", { name: automationsLabels.addAccount, exact: true }).click();
  await page.getByRole("combobox", { name: automationsLabels.channel, exact: true }).selectOption(channelID);

  await page.getByRole("button", { name: automationsLabels.allSessionsScope, exact: true }).click();
  await page.getByLabel(/Ops Room/).click();
  await page.getByRole("button", { name: automationsLabels.done, exact: true }).click();

  await page
    .getByRole("radiogroup", { name: automationsLabels.whenToTriggerLabel })
    .getByRole("radio", { name: automationsLabels.whenAllMessages, exact: true })
    .click();

  await page
    .getByRole("radiogroup", { name: automationsLabels.actionKind })
    .getByRole("radio", { name: automationsLabels.actionKindFunction, exact: true })
    .click();

  const toolSelect = page.locator('[data-field="functionName"] select');
  await expect(toolSelect).toBeEnabled();
  await expect(toolSelect.locator('option[value="e2e-echo.echo"]')).toHaveCount(1);
  await toolSelect.selectOption("e2e-echo.echo");

  const createResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/automations" && res.request().method() === "POST",
  );
  await page.getByRole("button", { name: new RegExp(automationsLabels.createRuleSubmit) }).click();
  expect((await createResponse).status()).toBe(200);
  await expect(page).toHaveURL(/\/automations\/[^/]+$/);

  await page.goto("/automations");
  const automationRow = page.locator("[data-automation-row]").filter({ hasText: ruleName });
  await expect(automationRow).toBeVisible();

  await page.reload();
  await expect(page.locator("[data-automation-row]").filter({ hasText: ruleName })).toBeVisible();

  const message = {
    id: `msg-auto-${requestID().slice(-8)}`,
    sessionID: "room/ops",
    senderID: "ops_alice",
    senderName: "Ops Alice",
    type: "text",
    content: "Trigger ops echo automation now",
    time: new Date().toISOString(),
  };
  onlineChannel!.addMessage(message);

  const eventRes = await request.post("/api/channel/events", {
    headers: {
      Authorization: `Bearer ${ADMIN_KEY}`,
      "X-Channel-ID": channelID,
      "X-Finger": finger,
    },
    data: { events: [{ type: "message.created", data: message }] },
  });
  expect(eventRes.ok(), await eventRes.text()).toBe(true);

  let runID = "";
  await expect.poll(async () => {
    const runs = await apiJSON<{ items: Array<{ id: string; status: string }> }>(request, "runs");
    const hit = runs.items.find(item => item.status === "succeeded");
    if (hit) runID = hit.id;
    return hit?.status ?? "";
  }).toBe("succeeded");

  await page.goto("/runs?status=succeeded&hideQuiet=false");
  const runRow = page.locator(`[data-run-row="${runID}"]`);
  await expect(runRow).toBeVisible();
  await expect(runRow.getByLabel(runsLabels.filterSucceeded, { exact: true })).toBeVisible();

  await runRow.getByRole("button").click();
  await expect(page).toHaveURL(new RegExp(`/runs/${runID}(\\?|$)`));
  await expect(page.locator("[data-run-status-label]")).toContainText(sharedLabels.statusSucceeded);

  const rawResult = page.locator("[data-run-raw-result]");
  await rawResult.locator("summary").click();
  await expect(rawResult).toContainText("auto-e2e");

  await page.reload();
  await expect(page).toHaveURL(new RegExp(`/runs/${runID}(\\?|$)`));
  await expect(page.locator("[data-run-status-label]")).toContainText(sharedLabels.statusSucceeded);
  await page.locator("[data-run-raw-result] summary").click();
  await expect(page.locator("[data-run-raw-result]")).toContainText("auto-e2e");
});

test("lists inbound event in events log and delivers, displays, and toggles loopback webhook", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);

  const eventMarker = `event-log-${requestID().slice(-8)}`;
  const eventMessage = {
    id: `msg-ev-${requestID().slice(-8)}`,
    sessionID: "room/ops",
    senderID: "ops_carol",
    senderName: "Ops Carol",
    type: "text",
    content: eventMarker,
    time: new Date().toISOString(),
  };
  onlineChannel!.addMessage(eventMessage);

  const emitEventRes = await request.post("/api/channel/events", {
    headers: {
      Authorization: `Bearer ${ADMIN_KEY}`,
      "X-Channel-ID": channelID,
      "X-Finger": finger,
    },
    data: { events: [{ type: "message.created", data: eventMessage }] },
  });
  expect(emitEventRes.ok(), await emitEventRes.text()).toBe(true);

  let targetEventID = "";
  await expect.poll(async () => {
    const log = await apiJSON<{ items: Array<{ eventID: string; messageID?: string }> }>(request, "events/log", {
      params: { outcome: "acted", messageID: eventMessage.id },
    });
    const match = log.items.find(item => item.messageID === eventMessage.id);
    if (match) targetEventID = match.eventID;
    return targetEventID;
  }).toBeTruthy();

  await page.goto(`/events?messageID=${encodeURIComponent(eventMessage.id)}`);

  const workspace = page.locator("[data-events-workspace]");
  await expect(workspace).toBeVisible();

  const targetEventRow = workspace.locator(`[data-ev="${targetEventID}"]`);
  await expect(targetEventRow).toBeVisible();

  await targetEventRow.getByRole("button").first().click();
  const drawer = page.locator(`[data-event-drawer="${targetEventID}"]`);
  await expect(drawer).toBeVisible();
  await expect(drawer).toContainText(targetEventID);
  await expect(drawer).toContainText(/room\/ops|Ops Room/);
  await expect(drawer).toContainText("Ops Carol");
  await expect(drawer.getByRole("link", { name: eventsLabels.viewOriginalMessage, exact: true })).toHaveAttribute(
    "href",
    new RegExp(`message=${eventMessage.id}(?:&|$)`),
  );
  await expect(drawer).toContainText(eventsLabels.sectionAutomation);
  await expect(drawer).toContainText("Ops Echo Rule");
  await expect(drawer.locator('a[href^="/runs/"]')).toBeVisible();
  await drawer.getByRole("button", { name: eventsLabels.closeDrawer, exact: true }).click();
  await expect(drawer).toHaveCount(0);

  await page.goto("/webhooks");
  await page.getByRole("link", { name: webhooksLabels.newWebhook, exact: true }).first().click();
  await expect(page).toHaveURL(/\/webhooks\/new(\?|$)/);

  const formScope = page.getByRole("main");
  const targetUrlInput = formScope.getByRole("textbox", { name: webhooksLabels.targetUrl, exact: true });
  await expect(targetUrlInput).toBeFocused();
  await targetUrlInput.fill(webhookReceiver!.url);
  await expect(targetUrlInput).toHaveValue(webhookReceiver!.url);
  await formScope.getByLabel(webhooksLabels.nameLabel, { exact: true }).fill("Ops Loopback Hook");

  const createHookBtn = formScope.getByRole("button", { name: webhooksLabels.createBtn, exact: true });
  await expect(createHookBtn).toBeEnabled();
  const createHookResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/webhooks" && res.request().method() === "POST",
  );
  await createHookBtn.click();
  const createHookRes = await createHookResponse;
  expect(createHookRes.status()).toBe(200);
  const createdHook = (await createHookRes.json()) as { data?: { id?: string } };
  const webhookID = createdHook.data?.id ?? "";
  expect(webhookID).toBeTruthy();
  await expect(page).toHaveURL(new RegExp(`/webhooks/${webhookID}(\\?|$)`));

  const webhookDetailURL = page.url();
  await page.reload();
  await expect(page).toHaveURL(webhookDetailURL);
  await expect(page.getByText(webhookReceiver!.url)).toBeVisible();

  const hookMarker = `webhook-ping-${requestID().slice(-8)}`;
  const secondMessage = {
    id: `msg-hook-${requestID().slice(-8)}`,
    sessionID: "room/ops",
    senderID: "ops_bob",
    senderName: "Ops Bob",
    type: "text",
    content: hookMarker,
    time: new Date().toISOString(),
  };
  onlineChannel!.addMessage(secondMessage);

  const eventRes = await request.post("/api/channel/events", {
    headers: {
      Authorization: `Bearer ${ADMIN_KEY}`,
      "X-Channel-ID": channelID,
      "X-Finger": finger,
    },
    data: { events: [{ type: "message.created", data: secondMessage }] },
  });
  expect(eventRes.ok(), await eventRes.text()).toBe(true);

  let webhookEventID = "";
  await expect.poll(() => {
    const delivered = webhookReceiver!.deliveries.find(item => item.rawBody.includes(hookMarker));
    if (!delivered || delivered.method !== "POST") return "";
    const headerID = delivered.headers["webhook-id"];
    webhookEventID = Array.isArray(headerID) ? (headerID[0] ?? "") : (headerID ?? "");
    return webhookEventID;
  }).toBeTruthy();

  await expect.poll(async () => {
    const calls = await apiJSON<{ items: Array<{ eventID?: string; status?: string; statusCode?: number }> }>(
      request,
      `webhooks/${webhookID}/calls`,
    );
    const match = calls.items.find(item => item.eventID === webhookEventID);
    return match ? `${match.status}:${match.statusCode}` : "";
  }).toBe("succeeded:200");

  const callsReload = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/webhooks/${webhookID}/calls`
      && res.request().method() === "GET"
      && res.status() === 200,
  );
  await page.reload();
  await callsReload;
  await expect(page.getByRole("heading", { name: webhooksLabels.deliveriesHeading, exact: true })).toBeVisible();
  const deliveryLink = page.locator(`a[href*="eventID=${webhookEventID}"]`);
  await expect(deliveryLink).toBeVisible();
  await expect(deliveryLink.locator("xpath=ancestor::div[contains(@class,'grid')][1]")).toContainText("200");

  const enabledSwitch = page.getByRole("switch", { name: webhooksLabels.enabledLabel, exact: true });
  await expect(enabledSwitch).toHaveAttribute("aria-checked", "true");
  const toggleResponse = page.waitForResponse(
    res => /\/api\/v1\/webhooks\/[^/]+$/.test(new URL(res.url()).pathname) && res.request().method() === "PUT",
  );
  await enabledSwitch.click();
  expect((await toggleResponse).status()).toBe(200);
  await expect(enabledSwitch).toHaveAttribute("aria-checked", "false");

  await page.reload();
  await expect(page.getByRole("switch", { name: webhooksLabels.enabledLabel, exact: true })).toHaveAttribute(
    "aria-checked",
    "false",
  );
});

test("creates outbox draft and scheduled send for room/ops, verifies reload persistence, and discards or cancels", async ({
  page,
  request,
}) => {
  await loginAsAdmin(page);

  const draftSubject = "Ops Shift Handoff Draft";
  const draft = await apiJSON<{ id: string }>(request, "outbox", {
    method: "POST",
    data: {
      name: draftSubject,
      targets: [{ channelID, sessionID: "room/ops" }],
      requested: "draft",
      candidates: [{ contents: [{ type: "text", content: "Draft handoff checklist for ops room" }] }],
    },
  });

  await page.goto("/outbox");
  const draftGroup = page.locator('[data-outbox-group="draft"]');
  await expect(draftGroup.locator(`[data-outbox-row="${draft.id}"]`)).toBeVisible();

  await page.reload();
  await expect(page.locator(`[data-outbox-group="draft"] [data-outbox-row="${draft.id}"]`)).toBeVisible();

  await page.locator(`[data-outbox-row="${draft.id}"]`).click();
  await expect(page).toHaveURL(new RegExp(`/outbox/${draft.id}(\\?|$)`));
  await expect(page.locator("[data-outbox-detail]")).toContainText(draftSubject);

  await page.getByRole("button", { name: workbenchLabels.outboxDiscard, exact: true }).click();
  const discardBar = page.locator('[data-outbox-confirm-bar="discard"]');
  await expect(discardBar).toBeVisible();
  const discardResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/outbox/${draft.id}/discard` && res.request().method() === "POST",
  );
  await discardBar.getByRole("button", { name: outboxLabels.confirmDiscardInline, exact: true }).click();
  expect((await discardResponse).status()).toBe(200);

  const discardedDraft = await apiJSON<{ status: string }>(request, `outbox/${draft.id}`);
  expect(discardedDraft.status).toBe("canceled");

  await page.goto("/outbox");
  const draftGroupReload = page.waitForResponse(res => {
    const url = new URL(res.url());
    return url.pathname === "/api/v1/outbox"
      && res.request().method() === "GET"
      && url.searchParams.get("status") === "draft"
      && res.status() === 200;
  });
  await page.reload();
  await draftGroupReload;
  const canceledBarAfterDiscard = page.locator('[data-collapsible-group="outbox-canceled"]');
  await expect(canceledBarAfterDiscard).toBeVisible();
  if ((await canceledBarAfterDiscard.getAttribute("aria-expanded")) !== "true") {
    await canceledBarAfterDiscard.click();
  }
  await expect(page.locator(`[data-outbox-group="canceled"] [data-outbox-row="${draft.id}"]`)).toBeVisible();
  await expect(page.locator('[data-outbox-group="draft"]')).toHaveCount(0);
  await expect(page.locator(`[data-outbox-group="draft"] [data-outbox-row="${draft.id}"]`)).toHaveCount(0);

  await page.goto("/outbox/new");
  await page.getByRole("button", { name: "Ops Room", exact: true }).click();

  const scheduledSubject = "Scheduled Ops Digest";
  await page.getByPlaceholder(outboxLabels.composeSubjectPlaceholder).fill(scheduledSubject);
  await page.getByPlaceholder(outboxLabels.composeBubblePlaceholder).fill("Scheduled reminder for ops room");
  await page
    .getByRole("radiogroup", { name: outboxLabels.composeTimingAria })
    .getByRole("radio", { name: outboxLabels.composeTimingLater, exact: true })
    .click();

  const createOutboxResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/outbox" && res.request().method() === "POST",
  );
  await page.getByRole("button", { name: new RegExp(outboxLabels.composeSubmitLater) }).click();
  const outboxBody = (await (await createOutboxResponse).json()) as { data: { id: string } };
  const scheduledID = outboxBody.data.id;
  expect(scheduledID).toBeTruthy();

  await page.getByRole("button", { name: outboxLabels.composeDoneViewBtn, exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/outbox/${scheduledID}(\\?|$)`));

  await page.goto("/outbox");
  await expect(page.locator(`[data-outbox-group="active"] [data-outbox-row="${scheduledID}"]`)).toBeVisible();
  await page.reload();
  await expect(page.locator(`[data-outbox-group="active"] [data-outbox-row="${scheduledID}"]`)).toBeVisible();

  await page.locator(`[data-outbox-row="${scheduledID}"]`).click();
  await expect(page).toHaveURL(new RegExp(`/outbox/${scheduledID}(\\?|$)`));
  await page.getByRole("button", { name: workbenchLabels.outboxCancelSend, exact: true }).click();
  const cancelBar = page.locator('[data-outbox-confirm-bar="cancel"]');
  await expect(cancelBar).toBeVisible();
  const cancelResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/outbox/${scheduledID}/cancel` && res.request().method() === "POST",
  );
  await cancelBar.getByRole("button", { name: outboxLabels.confirmCancelInline, exact: true }).click();
  expect((await cancelResponse).status()).toBe(200);

  const canceledScheduled = await apiJSON<{ status: string }>(request, `outbox/${scheduledID}`);
  expect(canceledScheduled.status).toBe("canceled");

  await page.goto("/outbox");
  const activeGroupReload = page.waitForResponse(res => {
    const url = new URL(res.url());
    return url.pathname === "/api/v1/outbox"
      && res.request().method() === "GET"
      && url.searchParams.get("status") === "scheduled,pending,running"
      && res.status() === 200;
  });
  await page.reload();
  await activeGroupReload;
  const canceledBarAfterCancel = page.locator('[data-collapsible-group="outbox-canceled"]');
  await expect(canceledBarAfterCancel).toBeVisible();
  if ((await canceledBarAfterCancel.getAttribute("aria-expanded")) !== "true") {
    await canceledBarAfterCancel.click();
  }
  await expect(page.locator(`[data-outbox-group="canceled"] [data-outbox-row="${scheduledID}"]`)).toBeVisible();
  await expect(page.locator('[data-outbox-group="active"]')).toHaveCount(0);
  await expect(page.locator(`[data-outbox-group="active"] [data-outbox-row="${scheduledID}"]`)).toHaveCount(0);
});
