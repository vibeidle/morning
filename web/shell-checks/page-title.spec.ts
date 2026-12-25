import { expect, test } from "@playwright/test";
import { workspaceEnglish } from "../src/locales/workspace";
import { requestID } from "./request-id";

test.use({ locale: "en-US" });

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

test("table settings persist a title and breadcrumb independent of the filename", async ({ page }) => {
  const path = `/private-slug-${crypto.randomUUID()}.data`;
  const created = await page.request.post("/api/v1/workspace/tables", { data: { requestID: requestID(), path } });
  const { data: receipt } = await created.json();
  expect(receipt.status).toBe("committed");
  const nodeID = receipt.items[0].nodeID;
  const read = async () => (await (await page.request.get("/api/v1/workspace/files", { params: { nodeID } })).json()).data;
  await page.goto(`/workspace?nodeID=${nodeID}`);
  await page.getByRole("button", { name: workspaceEnglish.MoreActions, exact: true }).click();
  await page.getByRole("menuitem", { name: workspaceEnglish.TableSettings, exact: true }).click();
  const settings = page.getByRole("dialog");
  await expect(settings.getByRole("heading", { name: workspaceEnglish.TableSettings })).toBeVisible();
  await settings.getByRole("textbox", { name: "Name", exact: true }).fill("Public table label");
  await settings.getByRole("button", { name: "Save", exact: true }).click();
  await expect(settings).toHaveCount(0);
  expect(await read()).toMatchObject({ path, definition: { name: "Public table label" } });

  const heading = page.getByRole("heading", { level: 1 });
  const breadcrumb = page.getByRole("navigation", { name: "Breadcrumb" }).locator('[aria-current="page"]');
  await page.reload();
  await expect(heading).toHaveText("Public table label");
  await expect(breadcrumb).toHaveText("Public table label");

  const renamed = `Customer directory ${crypto.randomUUID()}`;
  const writes: { kind: "move" | "name"; value: string }[] = [];
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (request.method() === "POST" && path === "/api/v1/workspace/files/move") writes.push({ kind: "move", value: request.postDataJSON().destination });
    if (request.method() === "PATCH" && path === `/api/v1/workspace/tables/${nodeID}`) writes.push({ kind: "name", value: request.postDataJSON().name });
  });
  await heading.getByRole("button").click();
  const input = page.getByRole("textbox", { name: "Rename Public table label" });
  await expect(input).toHaveValue("Public table label");
  await input.fill(renamed + ".data");
  await input.press("Enter");
  await expect(heading).toHaveText(renamed);
  expect(writes).toEqual([{ kind: "move", value: `/${renamed}.data` }, { kind: "name", value: renamed }]);
  expect(await read()).toMatchObject({ id: nodeID, path: `/${renamed}.data`, definition: { name: renamed } });
  await page.reload();
  await expect(heading).toHaveText(renamed);
  await expect(breadcrumb).toHaveText(renamed);
});

test("document title saves once on blur, preserves .md, and keeps collisions beside the input", async ({ page }) => {
  const name = `Draft ${crypto.randomUUID()}`;
  const taken = `Existing ${crypto.randomUUID()}`;
  const create = async (name: string) => {
    const response = await page.request.put("/api/v1/workspace/files", { data: {
      requestID: requestID(), path: `/${name}.md`, content: name, ifNoneMatch: "*",
    } });
    const { data } = await response.json();
    expect(data.status).toBe("committed");
    return data.items[0].nodeID;
  };
  const nodeID = await create(name);
  await create(taken);
  await page.goto(`/workspace?nodeID=${nodeID}`);
  const read = async () => (await (await page.request.get("/api/v1/workspace/files", { params: { nodeID } })).json()).data;
  const heading = page.getByRole("heading", { level: 1 });
  const title = heading.getByRole("button");
  const input = heading.getByRole("textbox");
  const header = page.getByRole("region", { name: workspaceEnglish.ShellPageHeader, exact: true });
  const move = "**/api/v1/workspace/files/move";
  await header.getByRole("button", { name: workspaceEnglish.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "Rename", exact: true }).click();
  await expect(input).toBeFocused();
  await input.fill("not committed");
  await input.press("Escape");
  await expect(title).toHaveText(name);
  expect((await read()).path).toBe(`/${name}.md`);

  await title.click();
  await input.fill(taken);
  await input.blur();
  await expect(input).toHaveAccessibleDescription("This folder already has an item with that name.");
  await expect(input).toHaveValue(taken);
  expect((await read()).path).toBe(`/${name}.md`);

  const renamed = `Revised ${crypto.randomUUID()}`;
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  const destinations: string[] = [];
  await page.route(move, async route => {
    destinations.push(route.request().postDataJSON().destination);
    await held;
    await route.continue();
  });
  try {
    await input.fill(renamed + ".md");
    await input.blur();
    await expect(header.getByText("Saving…", { exact: true })).toBeVisible();
  } finally { release(); }
  await expect(title).toHaveText(renamed);
  expect(destinations).toEqual([`/${renamed}.md`]);
  expect(await read()).toMatchObject({ id: nodeID, path: `/${renamed}.md`, content: name });
  await page.reload();
  await expect(title).toHaveText(renamed);
});
