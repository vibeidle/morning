import { expect, test } from "@playwright/test";
import { entitiesChinese as entitiesLabels } from "../src/locales/entities";
import { workspaceChinese as workspaceLabels } from "../src/locales/workspace";
import { ADMIN_KEY, apiJSON, loginAsAdmin } from "./helpers";
import { connectOnlineChannel, type OnlineChannel } from "./online-channel";
import { requestID } from "./request-id";

let channelID = "";
let onlineChannel: OnlineChannel | undefined;

test.beforeAll(async ({ request }) => {
  const suffix = requestID().slice(-8);
  const finger = `people-finger-${suffix}`;
  const registerRes = await request.post("/api/channel", {
    headers: { Authorization: `Bearer ${ADMIN_KEY}` },
    data: {
      protocolVersion: 1,
      finger,
      channelType: "mock",
      accountID: `people-dir-${suffix}`,
      selfID: "self",
      displayName: "People Directory",
    },
  });
  const registerBody = (await registerRes.json()) as { data: { channelID: string } };
  expect(registerRes.ok(), JSON.stringify(registerBody)).toBe(true);
  channelID = registerBody.data.channelID;

  onlineChannel = await connectOnlineChannel(process.env.SHELL_BASE_URL!, ADMIN_KEY, channelID, finger, {
    contacts: [
      {
        id: "contact_alice",
        name: "Alice Chen",
        displayName: "Alice Chen",
        company: "Northwind",
        job: "Staff Designer",
        phones: ["+86-13800000001"],
        isContact: true,
      },
      {
        id: "contact_bob",
        name: "Bob Lin",
        displayName: "Bob Lin",
        company: "Contoso",
        job: "Systems Engineer",
        phones: ["+86-13800000002"],
        isContact: true,
      },
    ],
    groups: [
      {
        id: "group_design",
        name: "Design Room",
        displayName: "Design Room",
        announcement: "Weekly design reviews",
        ownerID: "contact_alice",
        members: [
          { contactID: "contact_alice", name: "Alice Chen", displayName: "Alice Chen" },
          { contactID: "contact_bob", name: "Bob Lin", displayName: "Bob Lin" },
        ],
      },
    ],
  });

  await expect.poll(async () => {
    const channel = await apiJSON<{ online: boolean }>(request, `channels/${channelID}`);
    return channel.online;
  }).toBe(true);

  await apiJSON(request, `channels/${channelID}/directory/sync`, { method: "POST" });
  expect(onlineChannel.syncCalls).toBeGreaterThanOrEqual(1);

  await expect.poll(async () => {
    const directory = await apiJSON<{ items: Array<{ name: string; kind: string }> }>(request, "directory", {
      params: { limit: 100 },
    });
    const names = directory.items.map(item => item.name).sort();
    return names;
  }).toEqual(["Alice Chen", "Bob Lin", "Design Room"]);
});

test.afterAll(async () => {
  await onlineChannel?.close();
});

test("browses synced directory, filters contacts vs groups, and searches by keyword", async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto("/assistant");
  await page.getByRole("link", { name: workspaceLabels.ShellPeople, exact: true }).click();
  await expect(page).toHaveURL(/\/entities$/);

  const rows = page.locator("tr[data-directory-row]");
  await expect(rows.filter({ hasText: "Alice Chen" })).toBeVisible();
  await expect(rows.filter({ hasText: "Bob Lin" })).toBeVisible();
  await expect(rows.filter({ hasText: "Design Room" })).toBeVisible();

  const railViews = page.locator("[data-rail-views]");
  await railViews.getByRole("button", { name: new RegExp(`^${entitiesLabels.contacts}`) }).click();
  await expect(page).toHaveURL(/\/entities\?.*view=contact/);
  await expect(rows.filter({ hasText: "Alice Chen" })).toBeVisible();
  await expect(rows.filter({ hasText: "Bob Lin" })).toBeVisible();
  await expect(rows.filter({ hasText: "Design Room" })).toHaveCount(0);

  await railViews.getByRole("button", { name: new RegExp(`^${entitiesLabels.groups}`) }).click();
  await expect(page).toHaveURL(/\/entities\?.*view=group/);
  await expect(rows.filter({ hasText: "Design Room" })).toBeVisible();
  await expect(rows.filter({ hasText: "Alice Chen" })).toHaveCount(0);
  await expect(rows.filter({ hasText: "Bob Lin" })).toHaveCount(0);

  await railViews.getByRole("button", { name: new RegExp(`^${entitiesLabels.all}`) }).click();
  await expect(page).toHaveURL(/\/entities$/);

  const searchInput = page.getByPlaceholder(entitiesLabels.searchDirectoryPlaceholder);
  await searchInput.fill("Alice");
  await expect(rows.filter({ hasText: "Alice Chen" })).toBeVisible();
  await expect(rows.filter({ hasText: "Bob Lin" })).toHaveCount(0);
  await expect(rows.filter({ hasText: "Design Room" })).toHaveCount(0);
});

test("opens entity detail, switches tabs, saves note across reload, and returns to directory list", async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto("/entities");

  const rows = page.locator("tr[data-directory-row]");
  await rows.filter({ hasText: "Alice Chen" }).click();
  await expect(page).toHaveURL(/\/entities\?.*uri=/);
  await expect(page.locator("[data-entity-breadcrumb]")).toContainText("Alice Chen");

  const tablist = page.getByRole("tablist", { name: entitiesLabels.detailTabsAria });
  await tablist.getByRole("tab", { name: new RegExp(`^${entitiesLabels.tabMessages}`) }).click();
  await expect(page).toHaveURL(/\/entities\?.*tab=messages/);
  await expect(page.getByRole("tabpanel").getByText(entitiesLabels.noRecentMessages, { exact: true })).toBeVisible();

  await tablist.getByRole("tab", { name: new RegExp(`^${entitiesLabels.tabRelations}`) }).click();
  await expect(page).toHaveURL(/\/entities\?.*tab=relations/);
  await expect(page.locator("[data-shared-groups-section]").getByRole("button", { name: /Design Room/ })).toBeVisible();
  await expect(page.locator("[data-entity-relations-section]").getByText(entitiesLabels.noRelationsYet, { exact: true })).toBeVisible();

  await tablist.getByRole("tab", { name: new RegExp(`^${entitiesLabels.tabOverview}`) }).click();
  await expect(page).not.toHaveURL(/tab=/);

  const noteSection = page.locator("[data-entity-note-section]");
  await noteSection.getByRole("button").click();
  const noteInput = noteSection.getByRole("textbox", { name: entitiesLabels.note, exact: true });
  const noteText = "Prefers async design critiques on Tuesdays.";
  await noteInput.fill(noteText);

  const noteSave = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/identities/note" && res.request().method() === "PUT",
  );
  await noteSection.getByRole("button", { name: entitiesLabels.save, exact: true }).click();
  expect((await noteSave).status()).toBe(200);
  await expect(noteSection).toContainText(noteText);

  const detailURL = page.url();
  await page.reload();
  await expect(page).toHaveURL(detailURL);
  await expect(page.locator("[data-entity-note-section]")).toContainText(noteText);

  await page.locator("[data-entity-breadcrumb]").getByRole("button", { name: entitiesLabels.peopleGroups, exact: true }).click();
  await expect(page).toHaveURL(/\/entities$/);
  await expect(page.locator("tr[data-directory-row]").filter({ hasText: "Alice Chen" })).toBeVisible();
});
