import { expect, test } from "@playwright/test";
import { randomUUID } from "node:crypto";

test("a Library Retry accepts the new version only for its history entry on real SQLite", async ({ page }) => {
  const request = page.request;
  const headers = { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` };
  async function api(path: string, method = "GET", data?: unknown) {
    const response = await request.fetch(path, { method, headers, data });
    expect(response.ok(), `${method} ${path} ${await response.text()}`).toBe(true);
    const result = (await response.json()).data;
    if (method !== "GET") expect(result.status, JSON.stringify(result)).toBe("committed");
    return result;
  }
  const base = "/api/v1/workspace/tables";
  const created = await api(base, "POST", {
    path: `/pin-${randomUUID()}.data`,
    name: "Orders",
    initialView: { name: "All rows" },
    fields: [{ name: "Name", kind: "text", primary: true }, { name: "Amount", kind: "number" }],
  });
  const tableID = created.items[0].nodeID;
  const endpoint = `${base}/${tableID}`;
  const table = await api(endpoint);
  const follow = (await api(`${endpoint}/views`, "POST", { name: "Follow-up" })).items[0].viewID;
  const viewEndpoint = `${endpoint}/views/${follow}`;
  const initial = (await api(viewEndpoint)).viewETag;
  for (let start = 0; start < 501; start += 100) {
    await api(`${endpoint}/rows`, "POST", {
      rows: Array.from({ length: Math.min(501 - start, 100) }, (_, offset) => ({ Name: `Order ${start + offset}`, Amount: start + offset })),
    });
  }
  expect((await request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await page.goto(`/workspace?nodeID=${tableID}&view=${follow}&viewETag=${initial}`);
  await expect(page.getByRole("grid").getByText("Order 0", { exact: true })).toBeVisible();
  await page.getByRole("tab", { name: "All rows" }).click();
  await expect(page.getByRole("tab", { selected: true })).toContainText("All rows");
  const gate = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  let held = false;
  await page.route(`**${endpoint}/rows/query`, async route => {
    const body = route.request().postDataJSON();
    if (body.view === follow && body.after && !held) {
      held = true;
      started.resolve();
      await gate.promise;
    }
    await route.continue();
  });
  await page.getByRole("tab", { name: "Follow-up" }).click();
  await started.promise;
  expect(new URL(page.url()).searchParams.get("viewETag")).toBeNull();
  const newer = await api(viewEndpoint, "PATCH", {
    ifViewETag: initial,
    sort: [{ field: table.fields.find((field: { name: string }) => field.name === "Amount").id, desc: true }],
  });
  const latest = newer.items[0].viewETag;
  expect(latest).not.toBe(initial);
  const stale = page.waitForResponse(response => response.url().endsWith("/rows/query") && response.status() === 409);
  gate.resolve();
  await stale;
  const mismatch = page.getByRole("alert").filter({ hasText: "读取结果不一致" });
  const staleAlert = page.getByRole("alert").filter({ hasText: "View or query changed" });
  await expect(mismatch.or(staleAlert)).toBeVisible();
  if (await staleAlert.isVisible()) await staleAlert.getByRole("button", { name: "重试" }).click();
  await expect(mismatch).toBeVisible();
  await mismatch.getByRole("button", { name: "重试" }).click();
  await expect(page.getByRole("grid").getByText("Order 500", { exact: true })).toBeVisible();
  await expect.poll(() => new URL(page.url()).searchParams.get("viewETag")).toBe(latest);
  await page.goBack();
  await expect(page.getByRole("tab", { selected: true })).toContainText("All rows");
  await page.goBack();
  await expect.poll(async () => [
    new URL(page.url()).searchParams.get("viewETag"),
    await page.getByRole("grid").count(),
    await page.getByRole("alert").allTextContents(),
  ]).toEqual([initial, 0, ["读取结果不一致，刷新后才能编辑。"]]);
  await page.goForward();
  await expect(page.getByRole("tab", { selected: true })).toContainText("All rows");
  await page.goForward();
  await expect(page.getByRole("grid").getByText("Order 500", { exact: true })).toBeVisible();
  await expect.poll(() => new URL(page.url()).searchParams.get("viewETag")).toBe(latest);
});
