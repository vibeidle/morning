import { expect, request as playwrightRequest, test } from "@playwright/test";
import { channelsChinese as channelsLabels } from "../src/locales/channels";
import { chatChinese as chatLabels } from "../src/locales/chat";
import { formatMessage } from "../src/locales/format-message";
import { operationsControlsChinese as controlsLabels } from "../src/locales/operations-controls";
import { remotesChinese as remotesLabels } from "../src/locales/remotes";
import { ADMIN_KEY, apiJSON, loginAsAdmin } from "./helpers";
import { connectOnlineChannel, type OnlineChannel } from "./online-channel";
import { requestID } from "./request-id";

const PEER_URL = process.env.SHELL_PEER_URL!;
const PEER_ADMIN_KEY = process.env.E2E_PEER_ADMIN_KEY!;

let channelID = "";
let onlineChannel: OnlineChannel | undefined;
let peerLinkKey = "";
const peerName = "Peer Studio";

test.beforeAll(async ({ request }) => {
  if (!PEER_URL || !PEER_ADMIN_KEY) {
    throw new Error("06-channels-remotes.spec.ts requires SHELL_PEER_URL and E2E_PEER_ADMIN_KEY");
  }

  const suffix = requestID().slice(-8);
  const finger = `channels-peer-finger-${suffix}`;
  const registerRes = await request.post("/api/channel", {
    headers: { Authorization: `Bearer ${ADMIN_KEY}` },
    data: {
      protocolVersion: 1,
      finger,
      channelType: "mock",
      accountID: `team-chan-${suffix}`,
      selfID: "self",
      displayName: "Team Channel",
    },
  });
  const registerBody = (await registerRes.json()) as { data: { channelID: string } };
  expect(registerRes.ok(), JSON.stringify(registerBody)).toBe(true);
  channelID = registerBody.data.channelID;

  onlineChannel = await connectOnlineChannel(process.env.SHELL_BASE_URL!, ADMIN_KEY, channelID, finger, {
    sessions: [
      {
        id: "room/team",
        name: "Team Room",
        lastMessageTime: "2026-12-26T09:00:00Z",
        content: "Team standup notes from yesterday",
      },
    ],
    messages: [
      {
        id: `hist-${suffix}`,
        sessionID: "room/team",
        senderID: "alice",
        senderName: "Alice",
        type: "text",
        content: "Team standup notes from yesterday",
        time: "2026-12-26T09:00:00Z",
      },
    ],
  });

  await expect.poll(async () => {
    const channel = await apiJSON<{ online: boolean }>(request, `channels/${channelID}`);
    return channel.online;
  }).toBe(true);

  const peerAPI = await playwrightRequest.newContext({
    baseURL: PEER_URL,
    extraHTTPHeaders: { Authorization: `Bearer ${PEER_ADMIN_KEY}` },
  });
  try {
    const nameRes = await peerAPI.put("/api/v1/morning", { data: { name: peerName } });
    expect(nameRes.ok(), await nameRes.text()).toBe(true);

    const keyRes = await peerAPI.post("/api/v1/apikeys", {
      data: {
        name: `Peer Link ${suffix}`,
        morningAccess: true,
        allChannels: true,
        allChannelsReadOnly: true,
        status: 1,
      },
    });
    const keyBody = (await keyRes.json()) as { code?: string; data?: { key?: string } };
    expect(keyRes.ok(), JSON.stringify(keyBody)).toBe(true);
    expect(keyBody.code).toBe("ok");
    peerLinkKey = keyBody.data?.key ?? "";
    expect(peerLinkKey).toBeTruthy();
  } finally {
    await peerAPI.dispose();
  }
});

test.afterAll(async () => {
  await onlineChannel?.close();
});

test("shows online channel, updates alias across reload, renders history, and sends message end-to-end", async ({
  page,
}) => {
  await loginAsAdmin(page);
  await page.goto("/channels");

  const localGroup = page.locator('[data-channels-group="local"]');
  await expect(localGroup).toBeVisible();
  await expect(localGroup).toContainText("Team Channel");
  await expect(localGroup).toContainText(channelsLabels.online);

  await page.goto(`/channels/${channelID}/info`);
  const newAlias = "Core Team Alias";
  await page.getByLabel(channelsLabels.alias, { exact: true }).fill(newAlias);

  const saveNamesResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/channels/${channelID}` && res.request().method() === "PUT",
  );
  await page.getByRole("button", { name: channelsLabels.saveButton, exact: true }).click();
  expect((await saveNamesResponse).status()).toBe(200);

  await page.reload();
  const sidebarChannel = page.locator(`[data-sidebar-channel="${channelID}"]`);
  await expect(sidebarChannel).toBeVisible();
  await expect(sidebarChannel).toHaveAttribute("data-sidebar-state", "local");
  await expect(sidebarChannel).toContainText(newAlias);
  await expect(page.getByRole("heading", { level: 1 }).or(page.locator("header")).filter({ hasText: newAlias }).first()).toBeVisible();

  await page.goto(`/chat/${channelID}/${encodeURIComponent("room/team")}`);
  const transcript = page.getByLabel(chatLabels.chatMessages);
  await expect(transcript.getByText("Team standup notes from yesterday")).toBeVisible();

  const composer = page.locator("[data-chat-composer]");
  await expect(composer).toBeVisible();
  const outboundText = `Live channel reply ${requestID().slice(-6)}`;
  const input = composer.getByRole("textbox", { name: chatLabels.messageContent, exact: true });
  await input.fill(outboundText);
  await composer.getByRole("button", { name: chatLabels.send, exact: true }).click();

  await expect.poll(() => onlineChannel!.sentMessages.length).toBeGreaterThanOrEqual(1);
  expect(onlineChannel!.sentMessages.some(record => record.sessionID === "room/team" && record.contents.some(item => item.content === outboundText))).toBe(true);
  await expect(transcript.getByText(outboundText)).toBeVisible();
});

test("connects real peer Morning instance, persists alias and detail tabs across reload, and removes remote", async ({
  page,
}) => {
  await loginAsAdmin(page);
  await page.goto("/admin/remotes");

  await page.getByRole("link", { name: remotesLabels.connectDevice }).first().click();
  await expect(page).toHaveURL(/\/admin\/remotes\/new(\?|$)/);
  const connectPage = page.getByRole("main");

  await connectPage.getByRole("textbox", { name: remotesLabels.addressLabel, exact: true }).fill(PEER_URL);
  await connectPage.getByLabel(remotesLabels.keyLabel).fill(peerLinkKey);

  const addRemoteResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/remotes" && res.request().method() === "POST",
  );
  await connectPage.getByRole("button", { name: remotesLabels.connectAction, exact: true }).click();
  const addedBody = (await (await addRemoteResponse).json()) as { data?: { id?: string } };
  const remoteID = addedBody.data?.id ?? "";
  expect(remoteID).toBeTruthy();
  await expect(page).toHaveURL(new RegExp(`/admin/remotes/${remoteID}(\\?|$)`));
  await expect(page.getByText(remotesLabels.statusConnected, { exact: true })).toBeVisible();

  await page.goto("/admin/remotes");
  await expect(page.getByText(peerName, { exact: true })).toBeVisible();
  await expect(page.getByText(remotesLabels.statusConnected, { exact: true })).toBeVisible();

  const customAlias = "Peer Lab Alias";
  await page.getByRole("button", { name: formatMessage(controlsLabels.actionsFor, { name: peerName }), exact: true }).click();
  await page.getByRole("menuitem", { name: remotesLabels.setAlias, exact: true }).click();

  const aliasDialog = page.getByRole("dialog");
  await expect(aliasDialog).toBeVisible();
  await aliasDialog.getByLabel(remotesLabels.localAlias, { exact: true }).fill(customAlias);
  const saveAliasResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/remotes/${remoteID}` && res.request().method() === "PUT",
  );
  await aliasDialog.getByRole("button", { name: remotesLabels.saveAlias, exact: true }).click();
  expect((await saveAliasResponse).status()).toBe(200);
  await expect(aliasDialog).toBeHidden();

  await expect(page.getByText(customAlias, { exact: true })).toBeVisible();
  await page.reload();
  await expect(page.getByText(customAlias, { exact: true })).toBeVisible();
  await expect(page.getByText(remotesLabels.statusConnected, { exact: true })).toBeVisible();

  await page.getByRole("link", { name: new RegExp(customAlias) }).click();
  await expect(page).toHaveURL(new RegExp(`/admin/remotes/${remoteID}(\\?|$)`));

  const tablist = page.getByRole("tablist");
  await expect(tablist).toBeVisible();
  const offeredTab = tablist.getByRole("tab", { name: new RegExp(remotesLabels.tabOffered) });
  const sharedTab = tablist.getByRole("tab", { name: new RegExp(remotesLabels.tabShared) });
  await expect(offeredTab).toHaveAttribute("aria-selected", "true");
  await expect(page.getByText(remotesLabels.newChannelPolicyLabel, { exact: true })).toBeVisible();
  await expect(page.getByText(remotesLabels.noMatchingChannels, { exact: true })).toBeVisible();

  await sharedTab.click();
  await expect(sharedTab).toHaveAttribute("aria-selected", "true");
  await expect(page.getByText(remotesLabels.outboundShareIntro, { exact: true })).toBeVisible();
  await expect(page.locator("code", { hasText: channelID })).toBeVisible();

  await offeredTab.click();
  await expect(offeredTab).toHaveAttribute("aria-selected", "true");
  await expect(page.getByText(remotesLabels.noMatchingChannels, { exact: true })).toBeVisible();

  await page.getByRole("button", { name: remotesLabels.removeDevice, exact: true }).click();
  const removeDialog = page.getByRole("dialog");
  await expect(removeDialog).toBeVisible();
  const confirmRemoveBtn = removeDialog.getByRole("button", { name: remotesLabels.removeConfirmStandard, exact: true });
  await expect(confirmRemoveBtn).toBeEnabled();
  const removeResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === `/api/v1/remotes/${remoteID}` && res.request().method() === "DELETE",
  );
  await confirmRemoveBtn.click();
  expect((await removeResponse).status()).toBe(200);

  await expect(page).toHaveURL(/\/admin\/remotes$/);
  await page.reload();
  await expect(page.getByText(customAlias, { exact: true })).toHaveCount(0);
  await expect(page.getByText(remotesLabels.emptyTitle, { exact: true })).toBeVisible();
});
