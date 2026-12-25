import http from "node:http";
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { connectOnlineChannel } from "./online-channel";
import { requestID } from "./request-id";

test.use({ reducedMotion: "reduce" });

type SeededFixture = {
  folderName: string;
  tableID: string;
  docID: string;
  nameFieldID: string;
  amountFieldID: string;
  rows: { rowID: string; name: string }[];
};

async function api<T>(
  request: APIRequestContext,
  path: string,
  method: "GET" | "POST" | "PUT" | "PATCH",
  data?: unknown,
  extraHeaders: Record<string, string> = {},
): Promise<T> {
  const key = process.env.E2E_ADMIN_KEY!;
  const response = await request.fetch(`/api/v1/${path}`, {
    method,
    headers: {
      Authorization: `Bearer ${key}`,
      ...(data !== undefined ? { "Content-Type": typeof data === "string" ? "text/plain" : "application/json" } : {}),
      ...extraHeaders,
    },
    ...(data !== undefined ? { data: typeof data === "string" ? data : JSON.stringify(data) } : {}),
  });
  expect(response.ok(), `${method} ${path} -> ${response.status()}`).toBe(true);
  const body = (await response.json()) as { data: T };
  return body.data;
}

async function seedFixture(request: APIRequestContext, suffix: string): Promise<SeededFixture> {
  const dir = `/DraftSafety-${suffix}`;
  await api(request, "workspace/files/apply-patch", "POST", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: ${dir}\n*** End Patch\n`);
  const created = await api<{ items: { nodeID: string }[] }>(request, "workspace/tables", "POST", {
    requestID: requestID(),
    path: `${dir}/Customers.data`,
    name: "Customers",
    fields: [
      { name: "Name", kind: "text", primary: true },
      { name: "Amount", kind: "number" },
    ],
  });
  const tableID = created.items[0].nodeID;
  const table = await api<{ definitionETag: string; fields: { id: string; name: string }[] }>(request, `workspace/tables/${tableID}`, "GET");
  const nameFieldID = table.fields.find(f => f.name === "Name")!.id;
  const amountFieldID = table.fields.find(f => f.name === "Amount")!.id;
  const inserted = await api<{ items: { rowID: string }[] }>(request, `workspace/tables/${tableID}/rows`, "POST", {
    requestID: requestID(),
    ifDefinitionETag: table.definitionETag,
    rows: [1, 2, 3, 4, 5, 6].map(i => ({ [nameFieldID]: `Customer ${i}`, [amountFieldID]: i * 100 })),
  });
  const doc = await api<{ items: { nodeID: string }[] }>(request, "workspace/files", "PUT", {
    requestID: requestID(),
    path: `${dir}/Notes.md`,
    content: "Stored document body",
  });
  return {
    folderName: `DraftSafety-${suffix}`,
    tableID,
    docID: doc.items[0].nodeID,
    nameFieldID,
    amountFieldID,
    rows: inserted.items.map((item, i) => ({ rowID: item.rowID, name: `Customer ${i + 1}` })),
  };
}

async function readStoredRow(request: APIRequestContext, tableID: string, rowID: string, fieldID: string): Promise<unknown> {
  const result = await api<{ items: { row?: { values: Record<string, unknown> } }[] }>(request, `workspace/tables/${tableID}/rows/query`, "POST", {
    rows: [rowID],
    fields: [fieldID],
  });
  return result.items[0]?.row?.values[fieldID];
}

const cell = (page: Page, field: string, rowID: string) => page.getByRole("grid").getByRole("gridcell", { name: `${field} · ${rowID}`, exact: true });
const cellValue = (page: Page, field: string, rowID: string) => cell(page, field, rowID).locator("[data-cell-value]");
const statusPopover = (page: Page) => page.getByRole("dialog", { name: "单元格写入状态" });

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

for (const commitPath of ["return", "tab", "click-away"] as const) {
  test(`A1/A4: keeps and retries or discards a failed cell write committed by ${commitPath}`, async ({ page }) => {
    const fixture = await seedFixture(page.request, `${commitPath}-${Date.now()}`);
    const targetRow = fixture.rows[4];
    const otherRow = fixture.rows[5];
    let blockWrites = false;
    await page.route(`**/api/v1/workspace/tables/${fixture.tableID}/rows`, route => {
      if (route.request().method() === "PATCH" && blockWrites) {
        return route.abort("connectionrefused");
      }
      return route.continue();
    });

    await page.goto(`/workspace?nodeID=${fixture.tableID}`);
    await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Customer 5");

    blockWrites = true;
    const draft = `Retry ${commitPath}`;
    await cell(page, "Name", targetRow.rowID).dblclick();
    const editor = cell(page, "Name", targetRow.rowID).locator("textarea, input");
    await expect(editor).toBeVisible();
    await editor.fill(draft);
    if (commitPath === "return") await editor.press("Enter");
    else if (commitPath === "tab") await editor.press("Tab");
    else await cell(page, "Amount", otherRow.rowID).click();

    await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText(draft);
    const mark = cell(page, "Name", targetRow.rowID).getByRole("button", { name: "未保存" });
    await expect(mark).toBeVisible();

    await cell(page, "Amount", otherRow.rowID).click();
    await expect(statusPopover(page)).toHaveCount(0);

    await mark.click();
    await expect(statusPopover(page)).toBeVisible();
    await expect(statusPopover(page).getByRole("button", { name: "重试" })).toBeVisible();
    await expect(statusPopover(page).getByRole("button", { name: "放弃" })).toBeVisible();

    await cell(page, "Amount", otherRow.rowID).click();
    await expect(statusPopover(page)).toHaveCount(0);

    await cell(page, "Name", targetRow.rowID).click();
    await expect(statusPopover(page)).toBeVisible();

    blockWrites = false;
    await statusPopover(page).getByRole("button", { name: "重试" }).click();
    await expect(mark).toHaveCount(0);
    await expect.poll(() => readStoredRow(page.request, fixture.tableID, targetRow.rowID, fixture.nameFieldID)).toBe(draft);
    await page.reload();
    await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText(draft);

    blockWrites = true;
    await cell(page, "Name", targetRow.rowID).dblclick();
    const editor2 = cell(page, "Name", targetRow.rowID).locator("textarea, input");
    await editor2.fill("Discard me");
    await cell(page, "Amount", otherRow.rowID).click();
    await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Discard me");
    await cell(page, "Amount", otherRow.rowID).click();
    await cell(page, "Name", targetRow.rowID).getByRole("button", { name: "未保存" }).click();
    await statusPopover(page).getByRole("button", { name: "放弃" }).click();
    await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText(draft);
    await expect(cell(page, "Name", targetRow.rowID).getByRole("button", { name: "未保存" })).toHaveCount(0);
    expect(await readStoredRow(page.request, fixture.tableID, targetRow.rowID, fixture.nameFieldID)).toBe(draft);
  });
}

test("A2/A4: leave guard covers reload, Back, leaving the page, and browser beforeunload for table and document drafts", async ({ page }) => {
  const fixture = await seedFixture(page.request, `leave-${Date.now()}`);
  const targetRow = fixture.rows[4];
  const otherRow = fixture.rows[5];
  await page.route(`**/api/v1/workspace/tables/${fixture.tableID}/rows`, route => {
    if (route.request().method() === "PATCH") return route.abort("connectionrefused");
    return route.continue();
  });

  await page.goto("/workspace");
  await page.locator("[data-page-content]").getByRole("button", { name: fixture.folderName, exact: true }).click();
  await page.locator("[data-page-content]").getByRole("button", { name: "Customers", exact: true }).click();
  await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Customer 5");

  await cell(page, "Name", targetRow.rowID).dblclick();
  const editor = cell(page, "Name", targetRow.rowID).locator("textarea, input");
  await editor.fill("Guarded table draft");
  await cell(page, "Amount", otherRow.rowID).click();
  await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Guarded table draft");
  await cell(page, "Amount", otherRow.rowID).click();

  const prevented = await page.evaluate(() => !window.dispatchEvent(new Event("morning:reload", { cancelable: true })));
  expect(prevented).toBe(true);
  const reloadDialog = page.getByRole("alertdialog");
  await expect(reloadDialog).toBeVisible();
  await reloadDialog.getByRole("button", { name: "继续编辑" }).click();
  await expect(reloadDialog).toHaveCount(0);
  await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Guarded table draft");

  await page.getByRole("link", { name: "聊天", exact: true }).click();
  await expect(page.getByRole("alertdialog")).toBeVisible();
  await page.getByRole("alertdialog").getByRole("button", { name: "继续编辑" }).click();
  await expect(page.getByRole("alertdialog")).toHaveCount(0);
  expect(page.url()).toContain(`nodeID=${fixture.tableID}`);
  await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Guarded table draft");

  await page.evaluate(() => window.history.back());
  await expect(page.getByRole("alertdialog")).toBeVisible();
  await page.getByRole("alertdialog").getByRole("button", { name: "继续编辑" }).click();
  await expect(page.getByRole("alertdialog")).toHaveCount(0);
  expect(page.url()).toContain(`nodeID=${fixture.tableID}`);
  await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Guarded table draft");

  const beforeUnloadFired = await page.evaluate(() => {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
  });
  expect(beforeUnloadFired).toBe(true);

  const reloaded = page.waitForEvent("load");
  await page.evaluate(() => { window.dispatchEvent(new Event("morning:reload", { cancelable: true })); });
  await expect(page.getByRole("alertdialog")).toBeVisible();
  await page.getByRole("alertdialog").getByRole("button", { name: "放弃更改" }).click();
  await reloaded;
  await expect(cellValue(page, "Name", targetRow.rowID)).toHaveText("Customer 5");

  await page.route("**/api/v1/workspace/files", route => {
    if (route.request().method() === "PUT") return route.abort("connectionrefused");
    return route.continue();
  });
  await page.goto(`/workspace?nodeID=${fixture.docID}`);
  const more = page.getByRole("button", { name: "页面操作" });
  await more.click();
  await page.getByRole("menuitem", { name: "查看 Markdown 源码" }).click();
  const docInput = page.getByRole("textbox", { name: "文档" });
  await expect(docInput).toHaveValue("Stored document body");
  await docInput.fill("Guarded document draft");

  const docPrevented = await page.evaluate(() => !window.dispatchEvent(new Event("morning:reload", { cancelable: true })));
  expect(docPrevented).toBe(true);
  const docDialog = page.getByRole("dialog");
  await expect(docDialog).toBeVisible();
  await docDialog.getByRole("button", { name: "继续编辑" }).click();
  await expect(docDialog).toHaveCount(0);
  await expect(docInput).toHaveValue("Guarded document draft");

  const docBeforeUnload = await page.evaluate(() => {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
  });
  expect(docBeforeUnload).toBe(true);
});

test("two clients preserve conflicting writes without silent overwrite", async ({ page, request }) => {
  const tableName = `conflict-${requestID().slice(-8)}`;
  const created = await api<{ status: string }>(request, "workspace/tables", "POST", {
    requestID: requestID(),
    path: `/${tableName}.data`,
    name: tableName,
    fields: [{ name: "名称", kind: "text", primary: true }],
  });
  expect(created.status).toBe("committed");

  const node = await api<{ id: string }>(request, `workspace/files?path=${encodeURIComponent(`/${tableName}.data`)}`, "GET");
  const tablePath = `workspace/tables/${node.id}`;
  const table = await api<{ primary: string; fields: { id: string; name: string; kind: string }[] }>(request, tablePath, "GET");
  const field = table.primary;
  expect(table.fields).toContainEqual(expect.objectContaining({ id: field, name: "名称", kind: "text" }));

  await api(request, `${tablePath}/rows`, "POST", { requestID: requestID(), rows: [{ [field]: "original" }] });
  const queryRows = () => api<{ items: { rowID: string; values: Record<string, unknown> }[] }>(request, `${tablePath}/rows/query`, "POST", { fields: [field] });
  const patchCell = (row: string, value: string, expected: string) =>
    api<{ status: string }>(
      request,
      `${tablePath}/rows`,
      "PATCH",
      { updates: [{ row, set: { [field]: value }, expect: { [field]: expected } }] },
      { "Idempotency-Key": requestID() },
    );

  const row = (await queryRows()).items[0];
  await page.goto(`/workspace?nodeID=${node.id}`);
  const targetCell = cell(page, "名称", row.rowID);
  await expect(targetCell.locator("[data-cell-value]")).toHaveText("original");

  await targetCell.dblclick();
  const editor = targetCell.locator("textarea, input");
  await editor.fill("stale Web edit");
  expect((await patchCell(row.rowID, "concurrent first", "original")).status).toBe("committed");
  await editor.press("Enter");

  const popover = statusPopover(page);
  await expect(popover).toBeVisible();
  await expect(popover).toContainText("另一处先保存了这个单元格。");
  expect((await queryRows()).items[0].values[field]).toBe("concurrent first");

  await popover.getByRole("button", { name: "保留我的值", exact: true }).click();
  await expect(popover).toHaveCount(0);
  await expect.poll(async () => (await queryRows()).items[0].values[field]).toBe("stale Web edit");

  await targetCell.dblclick();
  const editor2 = targetCell.locator("textarea, input");
  await editor2.fill("Web final");
  await editor2.press("Enter");
  await expect.poll(async () => (await queryRows()).items[0].values[field]).toBe("Web final");
  expect((await queryRows()).items[0]).toMatchObject({ rowID: row.rowID, values: { [field]: "Web final" } });

  expect((await patchCell(row.rowID, "stale concurrent edit", "concurrent first")).status).toBe("failed");
  expect((await queryRows()).items[0].values[field]).toBe("Web final");
});

test("session context reads real source and Automation state without creating execution or workspace data", async ({ request }) => {
  const key = process.env.E2E_ADMIN_KEY!;
  const modelRequests: string[] = [];
  const modelServer = http.createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    if (req.method === "GET" && url.pathname === "/models") {
      res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({ data: [{ id: "context-check-model" }] }));
      return;
    }
    modelRequests.push(`${req.method ?? "GET"} ${url.pathname}`);
    res.writeHead(500, { "Content-Type": "text/plain" }).end("Unexpected model call during session context read");
  });
  await new Promise<void>(resolve => modelServer.listen(0, "127.0.0.1", () => resolve()));
  try {
    const address = modelServer.address() as { port: number };
    await api(request, "modelproviders", "POST", {
      id: "context-check",
      name: "Context Check Loopback",
      preset: "custom-responses",
      baseURL: `http://127.0.0.1:${address.port}`,
      models: [{ modelID: "context-check-model", name: "Context Check Model", kind: "llm", contextWindow: 32768, toolCalling: true, streaming: true }],
    });
    await api(request, "settings", "PUT", { defaultModelID: "context-check-model" });

    const finger = `context-finger-${requestID().slice(-8)}`;
    const registerRes = await request.post("/api/channel", {
      headers: { Authorization: `Bearer ${key}` },
      data: {
        protocolVersion: 1,
        finger,
        channelType: "mock",
        accountID: `context-check-${requestID().slice(-8)}`,
        selfID: "self",
        displayName: "Context Fixture",
      },
    });
    const registerBody = (await registerRes.json()) as { data: { channelID: string } };
    expect(registerRes.ok(), JSON.stringify(registerBody)).toBe(true);
    const channelID = registerBody.data.channelID;
    const onlineChannel = await connectOnlineChannel(process.env.SHELL_BASE_URL!, key, channelID, finger);
    try {
      await expect.poll(async () => {
        const channel = await api<{ online: boolean; messageBackupEnabled: boolean }>(request, `channels/${channelID}`, "GET");
        return channel.online && !channel.messageBackupEnabled;
      }).toBe(true);

      const manifest = {
        name: "local.context",
        version: "1",
        description: "Fictional context fixture",
        functions: {
          run: {
            script: "run.js",
            description: "Return an admitted source marker",
            readOnly: true,
            inputSchema: { type: "object" },
            outputSchema: { type: "object" },
          },
        },
      };
      await api(request, "call", "POST", {
        name: "plugin.install",
        args: {
          op: "install",
          bundle: {
            manifest,
            files: { "run.js": Buffer.from('export default () => ({source:"accepted"})').toString("base64") },
          },
        },
      });

      const automation = await api<{ id: string }>(request, "automations", "POST", {
        name: "Context source state",
        trigger: "message",
        sessionRules: [{ channelID, sessionIDs: ["room/main"] }],
        action: { kind: "function", function: "local.context.run", input: {} },
      });

      const messageID = `context-${requestID()}`;
      const retainedMessage = {
        id: messageID,
        sessionID: "room/main",
        senderID: "alice",
        senderName: "Alice",
        type: "text",
        content: "Fictional retained source message",
        time: "2026-11-01T01:00:00Z",
      };
      onlineChannel.addMessage(retainedMessage);
      const eventRes = await request.post("/api/channel/events", {
        headers: { Authorization: `Bearer ${key}`, "X-Channel-ID": channelID, "X-Finger": finger },
        data: { events: [{ type: "message.created", data: retainedMessage }] },
      });
      expect(eventRes.ok(), await eventRes.text()).toBe(true);

      await expect.poll(async () => {
        const runs = await api<{ items: { status: string }[] }>(request, `runs?automationID=${automation.id}`, "GET");
        return runs.items[0]?.status;
      }).toBe("succeeded");

      const liveMessagesRes = await request.get(`/api/v1/channels/${channelID}/sessions/room%2Fmain/messages`, {
        headers: { Authorization: `Bearer ${key}` },
      });
      expect(liveMessagesRes.ok()).toBe(true);
      expect(liveMessagesRes.headers()["x-morning-source"]).not.toBe("backup");
      const liveMessagesBody = (await liveMessagesRes.json()) as { data: { items: { id: string }[] } };
      expect(liveMessagesBody.data.items.some(item => item.id === messageID)).toBe(true);
      expect(onlineChannel.listCalls).toBe(1);

      const listAllRuns = async () => {
        const items: unknown[] = [];
        let after = "";
        do {
          const page = await api<{ items: unknown[]; pagination: { after_cursor?: string } }>(
            request,
            `runs${after ? `?after=${encodeURIComponent(after)}` : ""}`,
            "GET",
          );
          items.push(...page.items);
          after = page.pagination.after_cursor ?? "";
        } while (after);
        return items;
      };
      const storedFileCount = async () => (await api<{ total: number }>(request, "files?limit=1", "GET")).total;

      const beforeRuns = await listAllRuns();
      const beforeFiles = await api(request, "workspace/files/list?path=/", "GET");
      const beforeStored = await storedFileCount();
      const beforeModel = modelRequests.length;
      const beforeListCalls = onlineChannel.listCalls;
      expect(beforeStored).toBeGreaterThanOrEqual(0);

      const route = `sessions/${channelID}/room%2Fmain/context`;
      const anonymous = await fetch(`${process.env.SHELL_BASE_URL}/api/v1/${route}`);
      expect(anonymous.status).toBe(401);

      for (let attempt = 0; attempt < 2; attempt++) {
        const ctx = await api<{
          channelID: string;
          sessionID: string;
          messages: { id: string; content: string }[];
          automations: { automationID: string; pendingMessageID: string; skippedCount: number }[];
        }>(request, route, "GET");
        expect(Object.keys(ctx).sort()).toEqual(["automations", "channelID", "messages", "sessionID"]);
        expect(ctx).toMatchObject({ channelID, sessionID: "room/main" });
        expect(ctx.messages.some(item => item.id === messageID && item.content === "Fictional retained source message")).toBe(true);
        const state = ctx.automations.find(item => item.automationID === automation.id);
        expect(state).toMatchObject({ pendingMessageID: "", skippedCount: 0 });
        expect(state).not.toHaveProperty("budgetTokensUsed");
        expect(onlineChannel.listCalls).toBe(beforeListCalls + attempt + 1);
      }

      expect(await listAllRuns()).toEqual(beforeRuns);
      expect(await api(request, "workspace/files/list?path=/", "GET")).toEqual(beforeFiles);
      expect(await storedFileCount()).toBe(beforeStored);
      expect(modelRequests.length).toBe(beforeModel);
    } finally {
      await onlineChannel.close();
    }
  } finally {
    await new Promise<void>(resolve => modelServer.close(() => resolve()));
  }
});
