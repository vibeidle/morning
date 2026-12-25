import { expect, test } from "@playwright/test";

const path = "/设备巡检.data";

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

test("shared plain Library fixture exposes its default projection and searchable rows", async ({ page }) => {
  const file = await page.request.get("/api/v1/workspace/files", { params: { path } });
  expect(file.ok()).toBe(true);
  const { id, definition } = (await file.json()).data;
  expect(definition.fields.map((field: { name: string; kind: string }) => [field.name, field.kind])).toEqual([
    ["设备", "text"], ["工时", "number"], ["进度", "select"], ["到期", "date"], ["复核", "checkbox"],
    ["手册", "url"], ["附件", "file"], ["依赖", "relation"], ["备注", "text"], ["工单", "text"],
  ]);
  const hidden = definition.fields.filter((field: { id: string; name: string }) => definition.defaultView.view.hidden.includes(field.id)).map((field: { name: string }) => field.name);
  expect(hidden).toEqual(expect.arrayContaining(["复核", "手册", "附件", "依赖", "备注", "工单"]));
  const pageData = await page.request.post(`/api/v1/workspace/tables/${id}/rows/query`, { data: { limit: 100 } });
  expect(pageData.ok()).toBe(true);
  const { items } = (await pageData.json()).data;
  expect(items).toHaveLength(6);
  expect(items[0].values).toMatchObject({
    [definition.fields.find((field: { name: string }) => field.name === "设备").id]: "北楼换气机",
    [definition.fields.find((field: { name: string }) => field.name === "工时").id]: 2.5,
  });
  expect((await page.request.post("/api/v1/workspace/search", { data: { query: "压差", kinds: ["row"], table: { path } } })).ok()).toBe(true);
  await page.goto(`/workspace?path=${encodeURIComponent(path)}`);
  await expect(page.getByRole("grid")).toBeVisible();
  await expect(page.getByRole("gridcell", { name: /^设备 · / }).first().locator("[data-cell-value]")).toHaveText("北楼换气机");
  await page.getByRole("button", { name: "搜索此表", exact: true }).click();
  const search = page.getByRole("textbox", { name: "搜索此表" });
  await search.fill("压差");
  await expect(page.getByRole("gridcell", { name: /^设备 · / }).locator("[data-cell-value]")).toHaveText(["北楼换气机"]);
});

test("duplicate row saves visible cells and omits fields hidden by its view", async ({ page }) => {
  const file = await page.request.get("/api/v1/workspace/files", { params: { path } });
  expect(file.ok()).toBe(true);
  const { id, definition } = (await file.json()).data;
  const endpoint = `/api/v1/workspace/tables/${id}/rows`;
  const fields = definition.fields.map((field: { id: string }) => field.id);
  const read = async () => {
    const response = await page.request.post(`${endpoint}/query`, { data: { fields, limit: 100 } });
    expect(response.ok(), await response.text()).toBe(true);
    return (await response.json()).data.items;
  };
  const before = new Set((await read()).map((row: { rowID: string }) => row.rowID));
  const source = (await read())[0];
  await page.goto(`/workspace?path=${encodeURIComponent(path)}`);
  const responsePromise = page.waitForResponse(response => new URL(response.url()).pathname === endpoint && response.request().method() === "POST");
  await page.getByRole("button", { name: `行操作 ${source.rowID}` }).click();
  await page.getByRole("menuitem", { name: "复制行", exact: true }).click();
  const receipt = (await (await responsePromise).json()).data;
  const rowID = receipt.items.find((item: { action: string; status: string }) => item.action === "insert" && item.status === "applied")?.rowID;
  try {
    expect(receipt.status).toBe("committed");
    expect(rowID).toBeTruthy();
    expect(before.has(rowID)).toBe(false);
    const copies = await read();
    expect(copies).toHaveLength(before.size + 1);
    const copy = copies.find((row: { rowID: string }) => row.rowID === rowID);
    expect(copy.values).toEqual(Object.fromEntries(Object.entries(source.values).filter(([field]) => !definition.defaultView.view.hidden.includes(field))));
  } finally {
    if (rowID) {
      const copy = (await read()).find((row: { rowID: string }) => row.rowID === rowID);
      if (copy) {
        const removed = await page.request.post(`${endpoint}/delete`, { data: { rows: [{ row: rowID, etag: copy.etag }] } });
        expect(removed.ok()).toBe(true);
        expect((await removed.json()).data.status).toBe("committed");
      }
    }
  }
});

test("plain Library supports empty rows, sparse paste and clearing values", async ({ page }) => {
  const file = await page.request.get("/api/v1/workspace/files", { params: { path } });
  expect(file.ok()).toBe(true);
  const { id, definition } = (await file.json()).data;
  const endpoint = `/api/v1/workspace/tables/${id}/rows`;
  const field = definition.fields.find((column: { name: string }) => column.name === "设备").id;
  const read = async () => {
    const response = await page.request.post(`${endpoint}/query`, { data: { fields: [field], limit: 100 } });
    expect(response.ok()).toBe(true);
    return (await response.json()).data.items;
  };
  const before = (await read()).map((row: { rowID: string }) => row.rowID);
  await page.goto(`/workspace?path=${encodeURIComponent(path)}`);
  const [response] = await Promise.all([
    page.waitForResponse(candidate => new URL(candidate.url()).pathname === endpoint && candidate.request().method() === "POST"),
    page.getByRole("button", { name: "新建行", exact: true }).click(),
  ]);
  const receipt = (await response.json()).data;
  expect(receipt.status).toBe("committed");
  const ids = receipt.items.filter((item: { action: string; status: string }) => item.action === "insert" && item.status === "applied").map((item: { rowID: string }) => item.rowID);
  expect(ids).toHaveLength(1);
  const [emptyID] = ids;
  expect((await read()).filter((row: { rowID: string }) => !before.includes(row.rowID))).toEqual([{ rowID: emptyID, etag: expect.any(String), values: {} }]);
  await expect(page.getByRole("region", { name: "行详情" })).toHaveCount(0);
  await page.keyboard.press("Escape");
  const previous = before.at(-1);
  const anchor = page.getByRole("gridcell", { name: `设备 · ${previous}`, exact: true });
  await anchor.click();
  const pasteResponse = page.waitForResponse(response => new URL(response.url()).pathname === endpoint && response.request().method() === "PATCH");
  const selection = page.getByRole("textbox", { name: "表格选择" });
  await selection.focus();
  await selection.evaluate(element => {
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/plain", "首条巡检\n待确认设备");
    const event = new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData });
    element.dispatchEvent(event);
  });
  expect((await (await pasteResponse).json()).data.status).toBe("committed");
  const pasted = await read();
  expect(pasted.map((row: { rowID: string }) => row.rowID)).toEqual([...before, emptyID]);
  expect(pasted.find((row: { rowID: string }) => row.rowID === previous)?.values).toEqual({ [field]: "首条巡检" });
  const added = async () => (await read()).find((row: { rowID: string }) => row.rowID === emptyID)?.values;
  expect(await added()).toEqual({ [field]: "待确认设备" });
  await page.getByRole("button", { name: `行操作 ${emptyID}` }).click();
  await page.getByRole("menuitem", { name: "行详情", exact: true }).click();
  await page.getByRole("region", { name: "行详情" }).getByRole("button", { name: "行操作", exact: true }).click();
  await page.getByRole("menuitem", { name: "关于此值", exact: true }).click();
  await page.getByRole("button", { name: "设为 null", exact: true }).click();
  await expect.poll(added).toEqual({ [field]: null });
  await page.keyboard.press("Escape");
  await page.getByRole("region", { name: "行详情" }).getByRole("button", { name: "关闭" }).click();
  const value = page.getByRole("gridcell", { name: `设备 · ${emptyID}`, exact: true });
  await value.click();
  await page.keyboard.press("Backspace");
  await expect.poll(added).toEqual({});
});
