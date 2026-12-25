import { randomUUID } from "node:crypto";
import { expect, test } from "@playwright/test";
import type { Schemas } from "../src/lib/api";

test("Duplicate displays a failed receipt and retries a lost committed response with the same identity", async ({ page }) => {
  const request = page.request;
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  const tables = "/api/v1/workspace/tables";
  const committed = async (path: string, data: unknown) => {
    const response = await request.post(path, { headers, data });
    expect(response.ok(), await response.text()).toBe(true);
    const { data: receipt } = await response.json() as { data: Schemas["http.WorkspaceWriteResp"] };
    expect(receipt.status).toBe("committed");
    return receipt.items[0];
  };
  const { nodeID } = await committed(tables, { path: `/duplicate-recovery-${randomUUID()}.data`, fields: [{ name: "Name", kind: "text", primary: true }] });
  const endpoint = `${tables}/${nodeID}`;
  const { rowID } = await committed(`${endpoint}/rows`, { rows: [{ Name: "Original" }] });
  expect((await request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  const ids = async () => {
    const response = await request.post(`${endpoint}/rows/query`, { headers, data: { fields: [] } });
    expect(response.ok(), await response.text()).toBe(true);
    const { data } = await response.json() as { data: Schemas["http.RowsPageResp"] };
    return data.items.map(item => item.rowID);
  };
  const attempts: { requestID: string; body: unknown }[] = [];
  const stored: string[] = [];
  await page.route(`**${endpoint}/rows`, async route => {
    const write = route.request();
    const requestID = write.headers()["idempotency-key"];
    attempts.push({ requestID, body: write.postDataJSON() });
    if (attempts.length === 1) {
      await route.fulfill({ status: 200, json: { code: "ok", data: { requestID, status: "failed", committed: false, items: [], error: { code: "schema_changed", message: "The source schema changed" } } } });
      return;
    }
    const response = await route.fetch();
    const { data: receipt } = await response.json() as { data: Schemas["http.WorkspaceWriteResp"] };
    expect(receipt.status).toBe("committed");
    stored.push(receipt.items[0].rowID!);
    if (attempts.length === 2) await route.abort("failed");
    else await route.fulfill({ response });
  });
  await page.goto(`/workspace?nodeID=${nodeID}`);
  const duplicate = async () => {
    await page.getByRole("button", { name: `行操作 ${rowID}`, exact: true }).click();
    await page.getByRole("menuitem", { name: "复制行", exact: true }).click();
  };
  await duplicate();
  await expect(page.getByRole("alert").filter({ hasText: "The source schema changed" })).toBeVisible();
  expect(await ids()).toEqual([rowID]);
  await duplicate();
  const unknown = page.getByRole("alert").filter({ hasText: "无法确认是否已复制此行。" });
  await expect(unknown).toBeVisible();
  expect(await ids()).toEqual([rowID, stored[0]]);
  await unknown.getByRole("button", { name: "重试", exact: true }).click();
  await expect(unknown).toHaveCount(0);
  await expect(page.getByRole("grid").getByRole("gridcell", { name: `Name · ${stored[0]}`, exact: true })).toContainText("Original");
  expect(await ids()).toEqual([rowID, stored[0]]);
  expect(stored).toEqual([stored[0], stored[0]]);
  expect(attempts[1].requestID).not.toBe(attempts[0].requestID);
  expect(attempts[1].requestID).toMatch(/\S/);
  expect(attempts).toHaveLength(3);
  expect(attempts[2]).toEqual(attempts[1]);
});

for (const shown of [false, true]) {
  test(`Duplicate saves a new row with Notes ${shown ? "shown again" : "hidden"}`, async ({ page }) => {
    const request = page.request;
    const auth = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
    const path = `/duplicate-web-${randomUUID()}.data`;
    const tables = "/api/v1/workspace/tables";
    const source = { Name: "Acme", Status: "Ready", Notes: "Source note" };
    const created = await request.post(tables, { headers: auth, data: {
      path, fields: Object.keys(source).map(name => ({ name, kind: "text", primary: name === "Name" })),
      initialView: { name: "All" },
    } });
    expect(created.ok(), await created.text()).toBe(true);
    const { items: [table] } = (await created.json()).data as Schemas["http.WorkspaceWriteResp"];
    const endpoint = `${tables}/${table.nodeID}`;
    const compact = await request.post(`${endpoint}/views`, { headers: auth, data: { name: "Compact", hidden: ["Notes"] } });
    expect(compact.ok(), await compact.text()).toBe(true);
    const { status, items: [view] } = (await compact.json()).data as Schemas["http.WorkspaceWriteResp"];
    expect(status).toBe("committed");
    const definitionResponse = await request.get(endpoint, { headers: auth });
    expect(definitionResponse.ok()).toBe(true);
    const { data: definition } = await definitionResponse.json() as { data: Schemas["http.TableReadResp"] };
    const ids = Object.fromEntries(definition.fields.map(field => [field.name, field.id]));
    const inserted = await request.post(`${endpoint}/rows`, { headers: auth, data: { rows: [source] } });
    expect(inserted.ok(), await inserted.text()).toBe(true);
    const { items: [{ rowID }] } = (await inserted.json()).data as Schemas["http.WorkspaceWriteResp"];
    if (shown) {
      const updated = await request.patch(`${endpoint}/views/${view.viewID}`, { headers: auth, data: { ifViewETag: view.viewETag, hidden: [] } });
      expect(updated.ok(), await updated.text()).toBe(true);
    }
    expect((await request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
    await page.goto(`/workspace?nodeID=${table.nodeID}&view=${view.viewID}`);
    const insertedResponse = page.waitForResponse(response => new URL(response.url()).pathname === `${endpoint}/rows` && response.request().method() === "POST");
    await page.getByRole("button", { name: `行操作 ${rowID}` }).click();
    await page.getByRole("menuitem", { name: "复制行", exact: true }).click();
    const receipt = (await (await insertedResponse).json()).data as Schemas["http.WorkspaceWriteResp"];
    expect(receipt.status).toBe("committed");
    const read = await request.post(`${endpoint}/rows/query`, { headers: auth, data: { fields: Object.values(ids) } });
    expect(read.ok()).toBe(true);
    const { items } = (await read.json()).data;
    expect(items.map((row: { rowID: string }) => row.rowID)).toEqual([rowID, receipt.items[0].rowID]);
    expect(items[1].values).toEqual({
      [ids.Name]: source.Name, [ids.Status]: source.Status, ...(shown ? { [ids.Notes]: source.Notes } : {}),
    });
  });
}
