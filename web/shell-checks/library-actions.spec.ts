import { expect, test } from "@playwright/test";
import { randomBytes } from "node:crypto";

const requestID = () => {
  const bytes = randomBytes(16);
  bytes.writeUIntBE(Date.now(), 0, 6);
  bytes[6] = (bytes[6] & 15) | 112;
  bytes[8] = (bytes[8] & 63) | 128;
  return bytes.toString("hex").replace(/^(........)(....)(....)(....)(.*)$/, "$1-$2-$3-$4-$5");
};

test.use({ locale: "en-US", reducedMotion: "reduce" });

test("creates, renames, moves and deletes the right Library nodes", async ({ page, request }) => {
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const api = "/api/v1/workspace";
  const read = async (path: string) => request.get(`${api}/files`, { headers, params: { path } });
  const fixture = `/Library ${requestID().slice(19)}`;
  const projects = `${fixture}/Projects`;
  const notes = `${fixture}/Notes`;
  const archive = `${fixture}/Archive`;
  const handbook = `${projects}/Design handbook.md`;
  const login = await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } });
  expect(login.ok()).toBe(true);
  const spec = await request.get("/docs/openapi.json");
  expect((await spec.json()).paths[`${api}/files/apply-patch`].post).toBeTruthy();
  const seed = await request.post(`${api}/files/apply-patch`, {
    headers: { ...headers, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n*** Add Directory: ${fixture}\n*** Add Directory: ${projects}\n*** Add Directory: ${projects}/Reading\n*** Add Directory: ${notes}\n*** Add Directory: ${archive}\n*** Add File: ${notes}/Draft note.md\n+First draft\n*** Add File: ${handbook}\n+Design guidelines\n*** End Patch\n`,
  });
  expect((await seed.json()).data.status).toBe("committed");
  const createTable = async (name: string, table?: string) => {
    const reply = await request.post(`${api}/tables`, { headers, data: {
      path: `${projects}/${name}.data`, requestID: requestID(),
      fields: [{ name: "Name", kind: "text", primary: true }, ...(table ? [{ name: "Assignee", kind: "relation", config: { table } }] : [])],
    } });
    const receipt = (await reply.json()).data;
    expect(receipt.status).toBe("committed");
    return receipt.items[0].nodeID as string;
  };
  const people = await createTable("People");
  await createTable("Tasks", people);
  await createTable("Customers");
  await page.goto(`/workspace?${new URLSearchParams({ path: projects })}`);
  const tree = page.getByRole("tree", { name: "Library" });
  const fixtureRow = tree.getByRole("treeitem", { name: fixture.slice(1), exact: true });
  const row = (name: string) => fixtureRow.getByRole("treeitem", { name, exact: true });
  const expand = async (name: string) => {
    await row(name).focus();
    await page.keyboard.press("ArrowRight");
    await expect(row(name)).toHaveAttribute("aria-expanded", "true");
  };
  const rename = page.getByRole("textbox", { name: "Rename", exact: true });
  const writes: string[] = [];
  page.on("request", request => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith(api) || request.method() === "GET" || url.searchParams.get("preview") === "true") return;
    if (!url.pathname.endsWith("/rows/query")) writes.push(`${request.method()} ${url.pathname}`);
  });
  await fixtureRow.focus();
  await page.keyboard.press("ArrowRight");

  await test.step("1. Projects + → Document → type Kickoff → Enter", async () => {
    await row("Projects").getByRole("button", { name: "Projects", exact: true }).hover();
    await row("Projects").getByRole("button", { name: "New Projects", exact: true }).click();
    await page.getByRole("menuitem", { name: "Document", exact: true }).click();
    await expect(rename).toBeFocused();
    await expect(rename).toHaveValue("Untitled");
    await page.keyboard.type("Kickoff");
    await page.keyboard.press("Enter");
    await expect(row("Projects").getByRole("treeitem", { name: "Kickoff", exact: true })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Kickoff", exact: true })).toBeVisible();
    expect((await (await read(`${projects}/Kickoff.md`)).json()).data.path).toBe(`${projects}/Kickoff.md`);
  });

  await expand("Notes");
  await test.step("3. F2 → type X → Esc sends no write", async () => {
    const before = writes.length;
    await row("Draft note").focus();
    await page.keyboard.press("F2");
    await expect(rename).toBeFocused();
    await page.keyboard.type("X");
    await expect(rename).toHaveValue("X");
    await page.keyboard.press("Escape");
    await expect(rename).toHaveCount(0);
    expect(writes).toHaveLength(before);
    expect((await read(`${notes}/Draft note.md`)).status()).toBe(200);
  });

  await test.step("2. F2 → type Plan → Enter preserves .md", async () => {
    await row("Draft note").focus();
    await page.keyboard.press("F2");
    await expect(rename).toBeFocused();
    await expect(rename).toHaveValue("Draft note");
    await page.keyboard.type("Plan");
    await page.keyboard.press("Enter");
    await expect(row("Plan")).toBeVisible();
    expect((await (await read(`${notes}/Plan.md`)).json()).data.path).toBe(`${notes}/Plan.md`);
  });

  await test.step("4. Drag Tasks into Archive; refuse dropping Projects into Reading", async () => {
    await row("Tasks").getByRole("button", { name: "Tasks", exact: true }).dragTo(row("Archive").getByRole("button", { name: "Archive", exact: true }));
    await expect(row("Archive")).toHaveAttribute("aria-expanded", "true");
    await expect(row("Archive").getByRole("treeitem", { name: "Tasks", exact: true })).toBeVisible();
    expect((await (await read(`${archive}/Tasks.data`)).json()).data.path).toBe(`${archive}/Tasks.data`);
    const before = writes.length;
    await row("Projects").getByRole("button", { name: "Projects", exact: true }).dragTo(row("Reading").getByRole("button", { name: "Reading", exact: true }));
    expect(writes).toHaveLength(before);
    await expect(row("Projects")).toBeVisible();
  });

  await test.step("5. People deletion shows Tasks › Assignee and does not send a delete", async () => {
    const before = writes.length;
    await row("People").focus();
    await page.keyboard.press("Shift+F10");
    await page.getByRole("menuitem", { name: "Delete…" }).click();
    const dialog = page.getByRole("dialog", { name: "Delete “People”?" });
    await expect(dialog.getByText("“People” can’t be deleted: Tasks › Assignee links to it.", { exact: false })).toBeVisible();
    await expect(dialog.getByRole("link", { name: "Open Tasks" })).toBeVisible();
    await expect(dialog.getByRole("button", { name: "Delete table" })).toHaveCount(0);
    expect(writes).toHaveLength(before);
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toBeHidden();
    await expect(row("People")).toBeFocused();
  });

  await row("Design handbook").focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Design handbook", exact: true })).toBeVisible();
  const deleteHandbook = async () => {
    await row("Design handbook").focus();
    await page.keyboard.press("Delete");
    return page.getByRole("dialog", { name: "Delete “Design handbook”?" });
  };
  await test.step("6. Enter activates Cancel, not Delete document", async () => {
    const before = writes.length;
    const dialog = await deleteHandbook();
    await expect(dialog.getByRole("button", { name: "Cancel" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(row("Design handbook")).toBeFocused();
    expect(writes).toHaveLength(before);
    expect((await read(handbook)).status()).toBe(200);
  });
  await test.step("7. Delete document removes the row and leaves a missing page in the shell", async () => {
    const dialog = await deleteHandbook();
    await dialog.getByRole("button", { name: "Delete document" }).click();
    await expect(dialog).toBeHidden();
    await expect(row("Design handbook")).toHaveCount(0);
    expect((await read(handbook)).status()).toBe(404);
    await expect(page.getByText("This page doesn’t exist or was deleted.")).toBeVisible();
    await expect(tree).toBeVisible();
  });

  await test.step("Folder page creation reveals its tree row and blur saves the name", async () => {
    await page.goto(`/workspace?${new URLSearchParams({ path: archive })}`);
    await expect(page.getByRole("heading", { name: "Archive", exact: true })).toBeVisible();
    await page.setViewportSize({ width: 640, height: 480 });
    await page.getByRole("button", { name: "New folder", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Library" })).toBeVisible();
    await expect(rename).toBeFocused();
    await page.keyboard.type("Review");
    await page.keyboard.press("Tab");
    await expect(row("Archive").getByRole("treeitem", { name: "Review", exact: true })).toBeVisible();
    expect((await (await read(`${archive}/Review`)).json()).data.path).toBe(`${archive}/Review`);
  });

  await test.step("An empty folder keeps its actions, and a non-empty folder previews deletion", async () => {
    await row("Review").getByRole("button", { name: "Review", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Library" })).toBeHidden();
    await expect(page.getByText("This folder is empty.")).toBeVisible();
    for (const label of ["New document", "New table", "New folder"]) await expect(page.getByRole("button", { name: label, exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Toggle library tree", exact: true }).click();
    const before = writes.length;
    await row("Archive").focus();
    await page.keyboard.press("Delete");
    const dialog = page.getByRole("dialog", { name: "Delete “Archive” and 2 items in it?" });
    await expect(dialog.getByRole("button", { name: "Delete 3 items" })).toBeVisible();
    expect(writes).toHaveLength(before);
  });

  await test.step("A narrow folder page opens its new document without losing inline focus", async () => {
    const archiveDialog = page.getByRole("dialog", { name: "Delete “Archive” and 2 items in it?" });
    await archiveDialog.getByRole("button", { name: "Cancel" }).click();
    await expect(archiveDialog).toBeHidden();
    await expect(row("Archive")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Library" })).toBeHidden();
    await page.getByRole("button", { name: "New document", exact: true }).click();
    await expect(rename).toBeFocused();
    await page.keyboard.type("Brief");
    await page.keyboard.press("Enter");
    await expect(row("Brief")).toBeVisible();
    expect((await (await read(`${archive}/Review/Brief.md`)).json()).data.path).toBe(`${archive}/Review/Brief.md`);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("heading", { name: "Brief", exact: true })).toBeVisible();

  await test.step("breadcrumb leaf and Page actions rename persist from the 44 px header", async () => {
    const path = `${fixture}/Header source.md`;
    const create = await request.post(`${api}/files/apply-patch`, {
      headers: { ...headers, "Content-Type": "text/plain" },
      data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n*** Add File: ${path}\n+Header rename fixture\n*** End Patch\n`,
    });
    const created = (await create.json()).data;
    expect(created.status).toBe("committed");
    const nodeID = created.items[0].nodeID as string;
    await page.goto(`/workspace?${new URLSearchParams({ nodeID })}`);
    const header = page.getByRole("region", { name: "Page header" });
    await expect(header.getByRole("heading", { name: "Header source", exact: true })).toBeVisible();
    await expect(page.locator("h1")).toHaveCount(1);
    await expect(page.locator("details")).toHaveCount(0);
    await header.getByRole("button", { name: "Page actions" }).click();
    await page.getByRole("menuitem", { name: "Page info", exact: true }).click();
    const info = page.getByRole("dialog", { name: "Page info" });
    await expect(info.getByText(nodeID, { exact: true })).toBeVisible();
    await expect(info.getByText(path, { exact: true })).toBeVisible();
    await info.getByRole("button", { name: "Close" }).click();
    await header.getByRole("button", { name: "Header source", exact: true }).click();
    const input = page.locator("[data-library-rename]");
    await expect(input).toBeFocused();
    await input.fill("Breadcrumb rename");
    await input.press("Enter");
    await expect(input).toHaveCount(0);
    await expect(header.getByRole("heading", { name: "Breadcrumb rename", exact: true })).toBeVisible();
    await expect.poll(async () => (await (await request.get(`${api}/files`, { headers, params: { nodeID } })).json()).data.path).toBe(`${fixture}/Breadcrumb rename.md`);
    await page.reload();
    await expect(page.getByRole("region", { name: "Page header" }).getByRole("heading", { name: "Breadcrumb rename", exact: true })).toBeVisible();
    const currentHeader = page.getByRole("region", { name: "Page header" });
    await currentHeader.getByRole("button", { name: "Page actions" }).click();
    await page.getByRole("menuitem", { name: "Rename", exact: true }).click();
    await expect(input).toBeFocused();
    await input.fill("Menu rename");
    await input.press("Enter");
    await expect(input).toHaveCount(0);
    await expect(currentHeader.getByRole("heading", { name: "Menu rename", exact: true })).toBeVisible();
    const renamed = await request.get(`${api}/files`, { headers, params: { nodeID } });
    const renamedNode = (await renamed.json()).data;
    expect(renamedNode.path).toBe(`${fixture}/Menu rename.md`);
    expect((await read(path)).status()).toBe(404);
  });
  });
});
