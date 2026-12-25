import { expect, test, type APIRequestContext, type Page, type Response } from "@playwright/test";
import type { Row, Table, View } from "../src/lib/workspace-rows";

let tableID: string, namedRow: string, unnamedRow: string, viewID: string;
const order = ["Industry", "Market", "Segment", "Region", "Notes", "Sales", "Owner", "Contact", "Address", "District", "Name"];
const tables = "/api/v1/workspace/tables";

async function create(request: APIRequestContext, path: string, data: unknown) {
  const response = await request.post(path, { data, headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` } });
  expect(response.ok(), await response.text()).toBe(true);
  const { data: receipt } = await response.json();
  expect(receipt.status, JSON.stringify(receipt)).toBe("committed");
  return receipt.items;
}

test.beforeAll(async ({ request }) => {
  const [table] = await create(request, tables, {
    path: `/customers-${crypto.randomUUID()}.data`, name: "Customers",
    fields: ["Name", ...order.slice(0, -1)].map(name => ({ name, kind: "text", primary: name === "Name" })),
  });
  tableID = table.nodeID;
  const [view] = await create(request, `${tables}/${tableID}/views`, { name: "Saved order", fieldOrder: order });
  viewID = view.viewID;
  const [named, unnamed] = await create(request, `${tables}/${tableID}/rows`, { rows: [{ Name: "Customer 001", Notes: "Follow-up" }, { Notes: "Return the call" }] });
  namedRow = named.rowID;
  unnamedRow = unnamed.rowID;
});

test.beforeEach(async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
});

test("a saved view keeps the same row's primary field hittable when Name follows Notes", async ({ page }) => {
  await page.goto(`/workspace?nodeID=${tableID}&view=${viewID}`);
  const grid = page.getByRole("grid"), viewport = grid.locator("..");
  const name = grid.getByRole("gridcell", { name: `Name · ${namedRow}`, exact: true }).locator("[data-cell-value]");
  const notes = grid.getByRole("gridcell", { name: `Notes · ${namedRow}`, exact: true });
  await expect(name).toHaveText("Customer 001");
  await expect(notes).toHaveText("Follow-up");
  const { data: definition }: { data: Table } = await (await page.request.get(`${tables}/${tableID}`)).json();
  const columns = await grid.getByRole("columnheader").evaluateAll(headers => headers.map(header => header.getAttribute("data-field")).filter((id): id is string => !!id));
  expect(columns.map(id => definition.fields.find(field => field.id === id)?.name)).toEqual(["Name", ...order.filter(field => field !== "Name")]);
  const { data: saved }: { data: { view: { fieldOrder: string[] } } } = await (await page.request.get(`${tables}/${tableID}/views/${viewID}`)).json();
  expect(saved.view.fieldOrder.map(id => definition.fields.find(field => field.id === id)?.name)).toEqual(order);
  const nameHeader = grid.getByRole("columnheader").filter({ has: page.getByRole("button", { name: /^Name · / }) });
  const scrollLeft = (await notes.boundingBox())!.x - (await nameHeader.boundingBox())!.x - (await nameHeader.boundingBox())!.width - 8;
  expect(scrollLeft).toBeGreaterThan(0);
  await viewport.evaluate((element, offset) => { element.scrollLeft = offset; }, scrollLeft);
  expect(await viewport.evaluate(element => element.scrollLeft)).toBe(scrollLeft);
  for (const target of [notes, name, nameHeader]) {
    const rect = (await target.boundingBox())!, bounds = (await viewport.boundingBox())!;
    expect(rect.x).toBeGreaterThanOrEqual(bounds.x);
    expect(rect.x + rect.width).toBeLessThanOrEqual(bounds.x + bounds.width);
    await expect(target).toBeInViewport({ ratio: 1 });
    expect(await target.evaluate(el => {
      const rect = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2));
    })).toBe(true);
  }
  const endpoint = `${tables}/${tableID}`;
  const { data: table }: { data: Table } = await (await page.request.get(endpoint)).json();
  const { data: reloadedView } = await (await page.request.get(`${endpoint}/views/${viewID}`)).json();
  expect(reloadedView.view.fieldOrder).toEqual(order.map(name => table.fields.find(field => field.name === name)!.id));
});

test("an unnamed row has a time-based title and its copied Library link reopens the same row", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto(`/workspace?nodeID=${tableID}`);
  const trigger = page.getByRole("button", { name: `行操作 ${unnamedRow}`, exact: true });
  await expect(trigger).toBeEnabled();
  await trigger.hover();
  const icon = trigger.locator("svg");
  await expect(icon).toBeInViewport({ ratio: 1 });
  await expect.poll(() => icon.evaluate(element => element.checkVisibility({ opacityProperty: true, visibilityProperty: true }))).toBe(true);
  await trigger.click();
  await page.getByRole("menuitem", { name: "行详情", exact: true }).click();
  const panel = page.getByRole("region", { name: "行详情" });
  await expect(panel.getByRole("heading", { level: 3 })).toHaveText(/^Customers · (今天|昨天) \d{2}:\d{2}$/);
  await expect(panel.getByText("Return the call", {exact:true})).toBeVisible();
  await expect(panel.getByText(/morning:\/\//)).toHaveCount(0);
  await panel.getByRole("button", { name: "行操作", exact: true }).click();
  await page.getByRole("menuitem", { name: "复制链接", exact: true }).click();
  const href = new URL(await page.evaluate(() => navigator.clipboard.readText()));
  expect(href.pathname).toBe("/workspace");
  expect(href.searchParams.get("nodeID")).toBe(tableID);
  expect(href.searchParams.get("row")).toBe(unnamedRow);
  await page.goto(href.href);
  await expect(panel.getByText("Return the call", {exact:true})).toBeVisible();
  await expect(panel.getByRole("heading", { level: 3 })).toHaveText(/^Customers · (今天|昨天) \d{2}:\d{2}$/);
});

async function rowFixture(page: Page, mode: "filtered" | "sorted") {
  const [table] = await create(page.request, tables, {
    path: `/row-parity-${crypto.randomUUID()}.data`,
    fields: [{ name: "Name", kind: "text", primary: true }, { name: "Rank", kind: "number" }],
  });
  const endpoint = `${tables}/${table.nodeID}`;
  const [bravo, delta, echo] = await create(page.request, `${endpoint}/rows`, { rows: [{ Name: "Bravo", Rank: 1 }, { Name: "Delta", Rank: 2 }, { Name: "Echo", Rank: 3 }] });
  const { data: definition }: { data: Table } = await (await page.request.get(endpoint)).json();
  const [name, rank] = definition.fields.map(field => field.id);
  const config: Pick<View["view"], "sort"> | Pick<View["view"], "filter"> = mode === "filtered" ? { filter: { field: name, op: "contains", value: "a" } } : { sort: [{ field: rank, desc: true }] };
  const [view] = await create(page.request, `${endpoint}/views`, { name: mode, ...config });
  const read = async () => {
    const response = await page.request.post(`${endpoint}/rows/query`, { data: { fields: [name] } });
    expect(response.ok(), await response.text()).toBe(true);
    const { data }: { data: { kind: string; items: Row[] } } = await response.json();
    expect(data.kind).toBe("rows");
    return data.items;
  };
  await page.goto(`/workspace?nodeID=${table.nodeID}&view=${view.viewID}`);
  return { endpoint, name, bravo: bravo.rowID as string, delta: delta.rowID as string, echo: echo.rowID as string, read };
}

function skeletonResponse(endpoint: string, response: Response) {
  return response.ok() && response.url().endsWith(`${endpoint}/rows/query`) && response.request().postDataJSON()?.includeCount === true;
}

test("batch deletion retains an externally filtered-out row and requires fresh confirmation", async ({ page, request }) => {
  const { endpoint, name, bravo, delta, echo, read } = await rowFixture(page, "filtered");
  const [beforeBravo, beforeDelta] = await read();
  for (const [label, id] of [["Bravo", bravo], ["Delta", delta]]) {
    await page.getByRole("gridcell", { name: `Name · ${id}`, exact: true }).hover();
    await page.getByRole("checkbox", { name: `选择行 ${label}`, exact: true }).click();
  }
  const peerEdit = await request.patch(`${endpoint}/rows`, {
    headers: { Authorization: `Bearer ${process.env.E2E_ADMIN_KEY}` },
    data: { updates: [{ row: delta, set: { [name]: "Gone" } }] },
  });
  expect((await peerEdit.json()).data.status).toBe("committed");
  const refresh = page.waitForResponse(response => skeletonResponse(endpoint, response));
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  await refresh;
  await expect(page.getByRole("gridcell", { name: `Name · ${delta}`, exact: true })).toHaveCount(0);
  await expect(page.getByText("已选 2 行", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "删除…", exact: true }).click();
  const confirm = page.getByRole("dialog", { name: "删除 2 行？" });
  await expect(confirm.getByRole("listitem")).toHaveCount(2);
  await expect(confirm.getByText(`Bravo · ${bravo}`, { exact: true })).toBeVisible();
  const changed = confirm.getByRole("listitem").filter({ hasText: `Delta · ${delta}` });
  await expect(changed.getByText("选中后已被修改", { exact: true })).toBeVisible();
  const refusal = page.waitForResponse(response => response.url().endsWith(`${endpoint}/rows/delete`));
  await confirm.getByRole("button", { name: "删除", exact: true }).click();
  const refused = await refusal;
  expect(refused.request().postDataJSON().rows).toEqual([{ row: bravo, etag: beforeBravo.etag }, { row: delta, etag: beforeDelta.etag }]);
  expect((await refused.json()).data).toMatchObject({ status: "failed", error: { code: "etag_conflict" } });
  await expect(confirm.getByRole("alert")).toHaveText("此项刚刚已更改，请查看当前版本并重新确认。");
  await expect(confirm.getByText(`Gone · ${delta}`, { exact: true })).toBeVisible();
  await expect(confirm.getByRole("button", { name: "取消" })).toBeFocused();
  const preserved = await read();
  expect(preserved.map(row => [row.rowID, row.values[name]])).toEqual([[bravo, "Bravo"], [delta, "Gone"], [echo, "Echo"]]);
  const accepted = page.waitForResponse(response => response.url().endsWith(`${endpoint}/rows/delete`));
  await confirm.getByRole("button", { name: "删除", exact: true }).click();
  const committed = await accepted;
  expect(committed.request().postDataJSON().rows).toEqual([{ row: bravo, etag: beforeBravo.etag }, { row: delta, etag: preserved[1].etag }]);
  expect((await committed.json()).data.status).toBe("committed");
  expect((await read()).map(row => row.rowID)).toEqual([echo]);
});

for (const mode of ["filtered", "sorted"] as const) {
  test(`Insert below stays in place through a ${mode} view refresh and writes the title once`, async ({ page }) => {
    const { endpoint, name, bravo, delta, echo, read } = await rowFixture(page, mode);
    const anchorID = mode === "filtered" ? bravo : delta;
    const anchor = page.getByRole("gridcell", { name: `Name · ${anchorID}`, exact: true });
    await expect(anchor.locator("[data-cell-value]")).toHaveText(mode === "filtered" ? "Bravo" : "Delta");
    const writes: string[] = [];
    page.on("request", req => { if (["POST", "PATCH"].includes(req.method()) && req.url().endsWith(`${endpoint}/rows`)) writes.push(req.method()); });
    const inserted = page.waitForResponse(response => response.url().endsWith(`${endpoint}/rows`) && response.request().method() === "POST");
    const refreshed = page.waitForResponse(response => skeletonResponse(endpoint, response));
    await anchor.hover();
    if (mode === "filtered") await page.getByRole("button", { name: "在下方插入一行 Bravo" }).click();
    else {
      await page.getByRole("button", { name: `行操作 ${anchorID}`, exact: true }).click();
      await page.getByRole("menuitem", { name: "在下方插入", exact: true }).click();
    }
    const { data: receipt } = await (await inserted).json();
    expect(receipt.status).toBe("committed");
    const rowID = receipt.items[0].rowID as string;
    const { data: viewRows }: { data: { items: Row[] } } = await (await refreshed).json();
    expect(viewRows.items.findIndex(row => row.rowID === rowID)).not.toBe(viewRows.items.findIndex(row => row.rowID === anchorID) + 1);
    const target = page.getByRole("gridcell", { name: `Name · ${rowID}`, exact: true });
    const title = target.getByRole("textbox", { name: "Name", exact: true });
    await expect(title).toBeFocused();
    expect(await target.evaluate(cell => cell.closest("tr")?.previousElementSibling?.querySelector("[data-row]")?.getAttribute("data-row"))).toBe(anchorID);
    await title.fill("Marta 新行");
    await title.press("Enter");
    const originalOrder = [[bravo, "Bravo"], [delta, "Delta"], [echo, "Echo"]];
    originalOrder.splice(mode === "filtered" ? 1 : 2, 0, [rowID, "Marta 新行"]);
    await expect.poll(async () => (await read()).map(row => [row.rowID, row.values[name]])).toEqual(originalOrder);
    const exact = await page.request.post(`${endpoint}/rows/query`, { data: { rows: [rowID], fields: [name] } });
    expect((await exact.json()).data).toMatchObject({ kind: "exact", items: [{ row: { rowID, values: { [name]: "Marta 新行" } } }] });
    await expect(title).toHaveCount(0);
    await expect(target.locator("[data-cell-value]")).toHaveText("Marta 新行");
    expect(writes).toEqual(["POST", "PATCH"]);
  });
}

test("a refused Insert below keeps the draft until Esc and makes no further writes", async ({ page, request }) => {
  const [table] = await create(request, tables, {
    path: `/insert-refusal-${crypto.randomUUID()}.data`,
    fields: [{ name: "Name", kind: "text", primary: true }],
  });
  const rowsPath = `${tables}/${table.nodeID}/rows`;
  const [anchor, survivor] = await create(request, rowsPath, { rows: [{ Name: "Anchor" }, { Name: "Survivor" }] });
  await page.goto(`/workspace?nodeID=${table.nodeID}`);
  const grid = page.getByRole("grid");
  const anchorCell = grid.getByRole("gridcell", { name: `Name · ${anchor.rowID}`, exact: true });
  await expect(anchorCell.locator("[data-cell-value]")).toHaveText("Anchor");

  const writes: string[] = [];
  page.on("request", req => { if (["POST", "PATCH"].includes(req.method()) && req.url().endsWith(rowsPath)) writes.push(req.method()); });
  const started = Promise.withResolvers<{ position: { after: string } }>();
  const release = Promise.withResolvers<void>();
  await page.route(`**${rowsPath}`, async route => {
    if (route.request().method() === "POST") {
      started.resolve(route.request().postDataJSON());
      await release.promise;
    }
    await route.continue();
  });
  const refused = page.waitForResponse(response => response.request().method() === "POST" && response.url().endsWith(rowsPath));
  const title = grid.getByRole("textbox", { name: "Name", exact: true });
  const draft = "Draft entered before receipt";
  try {
    await anchorCell.hover();
    await grid.getByRole("button", { name: "在下方插入一行 Anchor", exact: true }).click();
    expect((await started.promise).position).toEqual({ after: anchor.rowID });
    await expect(title).toBeFocused();
    await title.fill(draft);
    await create(request, `${rowsPath}/delete`, { rows: [{ row: anchor.rowID, etag: anchor.etag }] });
  } finally {
    release.resolve();
  }

  expect((await (await refused).json()).data).toMatchObject({ status: "failed", error: { code: "not_found" } });
  const failure = page.getByRole("alert").filter({ hasText: "无法保存更改。" });
  await expect(failure).toBeVisible();
  await expect(title).toHaveValue(draft);
  await expect(title).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(title).toHaveCount(0);
  await expect(failure).toHaveCount(0);
  const survivorCell = grid.getByRole("gridcell", { name: `Name · ${survivor.rowID}`, exact: true });
  await expect(survivorCell).toHaveAttribute("aria-selected", "true");
  const selection = page.getByRole("textbox", { name: "表格选择", exact: true });
  await expect(selection).toBeFocused();
  await expect(selection).toHaveAttribute("aria-activedescendant", new RegExp(`^table-cell-${survivor.rowID}-`));
  const read = await page.request.post(`${rowsPath}/query`, { data: { fields: ["Name"] } });
  expect(read.ok(), await read.text()).toBe(true);
  const { data: saved }: { data: { kind: string; items: Row[] } } = await read.json();
  expect(saved.kind).toBe("rows");
  expect(saved.items.map(row => [row.rowID, Object.values(row.values)])).toEqual([[survivor.rowID, ["Survivor"]]]);
  expect(writes).toEqual(["POST"]);
});
