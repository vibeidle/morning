import {
  test,
  expect,
  type Page,
  type APIRequestContext,
} from "@playwright/test";
import fs from "node:fs/promises";
import type { Schemas } from "../src/lib/api";
import { requestID } from "../shell-checks/request-id";
const key = process.env.E2E_ADMIN_KEY ?? "issue-603-local-test-admin";
const evidence = process.env.LIBRARY_EVIDENCE ?? `${process.env.MORNING_HOME}/library-evidence`;
const rowDefinition = {
  name: "Collect",
  fields: [
    { name: "customer", kind: "text", primary: true },
    { name: "need", kind: "text" },
    { name: "size", kind: "number" },
    { name: "skills", kind: "text" },
  ],
  fullText: ["need"],
};
function fieldID(node: { definition: { fields: { name: string; id: string }[] } }, name: string) {
  const field = node.definition.fields.find((item) => item.name === name);
  if (!field) throw new Error(`Missing fixture field: ${name}`);
  return field.id;
}
async function dropFixture(request: APIRequestContext, id: string) {
  const path = `/api/v1/library/tables/${encodeURIComponent(id)}`;
  const table = await api(request, path);
  const guards = new URLSearchParams({
    expectedPath: table.path,
    ifTableMatch: table.tableETag,
    ifDefinitionETag: table.definitionETag,
  });
  const preview = await api(request, `${path}?${guards}&preview=true`, undefined, "DELETE");
  expect(preview.kind).toBe("preview");
  return api(request, `${path}?${guards}`, undefined, "DELETE");
}
async function patchCell(
  request: APIRequestContext,
  tableID: string,
  row: string,
  field: string,
  value: string,
  expected: string,
) {
  return api(
    request,
    `/api/v1/library/tables/${encodeURIComponent(tableID)}/rows`,
    { updates: [{ row, set: { [field]: value }, expect: { [field]: expected } }] },
    "PATCH",
    { "Idempotency-Key": requestID() },
  );
}
async function api(
  request: APIRequestContext,
  route: string,
  data?: unknown,
  method = data === undefined ? "GET" : "POST",
  extraHeaders: Record<string, string> = {},
) {
  const response = await request.fetch(route, {
    method,
    headers: {
      Authorization: `Bearer ${key}`,
      ...(method === "DELETE" && !route.includes("preview=true") ? { "Idempotency-Key": requestID() } : {}),
      ...extraHeaders,
    },
    data,
  });
  const body = await response.json();
  expect(response.ok(), JSON.stringify(body)).toBeTruthy();
  return body.data;
}
async function login(page: Page) {
  expect((await page.request.post("/api/v1/login", { data: { key } })).ok()).toBe(true);
}
async function shots(page: Page, name: string) {
  await fs.mkdir(evidence, { recursive: true });
  for (const [width, height] of [
    [1100, 800],
    [640, 480],
  ])
    for (const dark of [false, true]) {
      await page.setViewportSize({ width, height });
      await page.evaluate(
        (dark) => document.documentElement.classList.toggle("dark", dark),
        dark,
      );
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= window.innerWidth,
        ),
      ).toBe(true);
      await page.screenshot({
        path: `${evidence}/web-${name}-${width}-${dark ? "dark" : "light"}.png`,
      });
    }
  await page.setViewportSize({ width: 1100, height: 800 });
}

test("Web preserves stale drafts, rejects atomic paste, and resolves original receipts", async ({
  page,
  request,
}) => {
  await fs.mkdir(evidence, { recursive: true });
  const stamp = Date.now();
  const dir = `/presale-${stamp}`;
  const created = await request.post("/api/v1/library/files/apply-patch", {
    headers: { Authorization: `Bearer ${key}`, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: ${dir}\n*** End Patch\n`,
  });
  expect(created.ok()).toBeTruthy();
  const seeded = await api(request, "/api/v1/library/tables", {
    requestID: requestID(),
    path: `${dir}/collect.data`,
    ...rowDefinition,
  });
  const table = await api(request, "/api/v1/library/files?nodeID=" + seeded.items[0].nodeID);
  expect(table.kind).toBe("table");
  const seededRow = await api(request, `/api/v1/library/tables/${table.id}/rows`, {
    requestID: requestID(),
    rows: [
      {
        [fieldID(table, "customer")]: "acme",
        [fieldID(table, "need")]: "CRM",
        [fieldID(table, "size")]: 120,
        [fieldID(table, "skills")]: "Go",
      },
    ],
  });
  expect(seededRow.status).toBe("committed");
  const rowID = seededRow.items[0].rowID as string;
  await login(page);
  await page.goto(`/library?path=${encodeURIComponent(dir)}`);
  const creation = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/api/v1/library/tables" &&
      response.request().method() === "POST",
  );
  await page.getByRole("button", { name: "新建", exact: true }).click();
  await page.getByRole("menuitem", { name: "数据表", exact: true }).click();
  const receipt = (await (await creation).json()).data;
  const item = receipt.items.find((entry: { action: string }) => entry.action === "createTable");
  expect(item).toBeTruthy();
  await expect(page.getByRole("tab", { selected: true })).toHaveText("Table");
  const opened = new URL(page.url()).searchParams;
  expect(opened.get("nodeID")).toBe(item.nodeID);
  expect(opened.get("view")).toBe(item.defaultViewID);
  expect(opened.get("viewETag")).toBe(item.defaultViewETag);
  await expect(page.getByRole("grid")).toBeVisible();
  const createdGridEditor = page.getByRole("grid").locator("textarea, input");
  await expect(createdGridEditor).toBeFocused();
  await expect(createdGridEditor).toHaveValue("");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("grid").locator("[data-cell-value]")).toHaveText([""]);
  const headerRegion = page.getByRole("region", { name: "页头", exact: true });
  await headerRegion.getByRole("button", { name: /^无标题/ }).click();
  const tableRename = headerRegion.getByRole("textbox");
  await expect(tableRename).toBeFocused();
  await tableRename.fill("web-collect");
  await tableRename.press("Enter");
  await expect(tableRename).toHaveCount(0);
  const renamedTable = await api(request, `/api/v1/library/files?nodeID=${item.nodeID}`);
  expect(renamedTable).toMatchObject({ id: item.nodeID, path: `${dir}/web-collect`, definition: { name: "web-collect" } });
  await page.goto(`/library?nodeID=${table.id}`);
  await expect(page.getByRole("grid")).toBeVisible();
  await expect(
    page.getByRole("gridcell", { name: `need · ${rowID}`, exact: true }).locator("[data-cell-value]"),
  ).toHaveText("CRM");
  await expect(
    page.getByRole("gridcell", { name: `size · ${rowID}`, exact: true }).locator("[data-cell-value]"),
  ).toHaveText("120");
  const notDocument = await request.get(
    `/api/v1/library/files?path=${encodeURIComponent(`${dir}/collect.data/acme.md`)}`,
    { headers: { Authorization: `Bearer ${key}` } },
  );
  expect(notDocument.status()).toBe(404);
  await shots(page, "table");
  await page.getByRole("gridcell", { name: `need · ${rowID}`, exact: true }).click();
  let writes = 0;
  page.on("request", (req) => {
    if (
      (req.method() === "POST" && req.url().endsWith("/library/batches")) ||
      (["PATCH", "POST"].includes(req.method()) && req.url().endsWith(`/tables/${table.id}/rows`))
    )
      writes++;
  });
  const selection = page.getByRole("textbox", { name: "表格选择" });
  await selection.focus();
  await selection.evaluate((el) => {
    const data = new DataTransfer();
    data.setData("text/plain", "invalid-paste\tbad-size");
    el.dispatchEvent(
      new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: data }),
    );
  });
  await expect(page.getByText(/此值不符合该属性格式|请输入数字|invalid_number/)).toBeVisible();
  expect(writes).toBe(0);
  expect(
    (await api(request, `/api/v1/library/tables/${table.id}/rows/query`, {})).items[0].values,
  ).toMatchObject({ [fieldID(table, "need")]: "CRM", [fieldID(table, "size")]: 120 });
  await shots(page, "atomic-paste-rejected");
  const doc = await api(
    request,
    "/api/v1/library/files",
    {
      requestID: requestID(),
      path: `${dir}/brief.md`,
      ifNoneMatch: "*",
      content: "# Original",
    },
    "PUT",
  );
  const docID = doc.items[0].nodeID;
  await page.goto(`/library?nodeID=${docID}`);
  await page.getByRole("button", { name: "页面操作", exact: true }).click();
  await page.getByRole("menuitem", { name: "查看 Markdown 源码", exact: true }).click();
  const source = page.getByRole("textbox", { name: "文档", exact: true });
  await expect(source).toHaveValue("# Original");
  await source.fill("# Web first");
  await page.keyboard.press("Meta+s");
  await expect.poll(async () => (await api(request, `/api/v1/library/files?nodeID=${docID}`)).content).toBe("# Web first");
  await expect(page.getByText("已保存", { exact: true })).toBeVisible();
  const latestDoc = await api(request, `/api/v1/library/files?nodeID=${docID}`);
  await source.fill("# Web stale draft");
  const concurrentWrite = await api(
    request,
    "/api/v1/library/files",
    {
      requestID: requestID(),
      path: `${dir}/brief.md`,
      ifMatch: latestDoc.etag,
      content: "# Concurrent after reading latest",
    },
    "PUT",
  );
  expect(concurrentWrite.status).toBe("committed");
  await page.keyboard.press("Meta+s");
  await expect(page.getByText("这篇文档已在别处修改。", { exact: true })).toBeVisible();
  await expect(source).toHaveValue("# Web stale draft");
  expect(
    (await api(request, `/api/v1/library/files?nodeID=${docID}`)).content,
  ).toBe("# Concurrent after reading latest");
  await shots(page, "document-conflict");
  await page.route("**/api/v1/library/files", async (route) => {
    if (route.request().method() !== "PUT") {
      await route.continue();
      return;
    }
    const reply = await route.fetch();
    expect((await reply.json()).data.status).toBe("committed");
    await route.abort("failed");
  });
  await page.getByRole("button", { name: "用我的覆盖", exact: true }).click();
  const checkReceipt = page.getByRole("button", { name: "查询原请求回执", exact: true });
  await expect(checkReceipt).toBeEnabled();
  expect(
    (await api(request, `/api/v1/library/files?nodeID=${docID}`)).content,
  ).toBe("# Web stale draft");
  await shots(page, "unknown-outcome");
  await checkReceipt.click();
  await expect(page.getByText("已保存", { exact: true })).toBeVisible();
  await fs.writeFile(
    `${evidence}/acceptance-table.json`,
    JSON.stringify({ tableID: table.id, docID, webPasteWrites: writes }, null, 2),
  );
});

test("field removal previews dependencies, keeps rows, and retains the damaged predicate", async ({
  page,
  request,
}) => {
  const path = `/definition-${Date.now()}.data`;
  const created = await api(request, "/api/v1/library/tables", {
    requestID: requestID(),
    path,
    name: "Dependencies",
    fields: [
      { name: "Customer", kind: "text", primary: true },
      { name: "Company size", kind: "number" },
      { name: "Age", kind: "text" },
    ],
    indexes: [{ name: "size", fields: ["Company size"] }],
  });
  expect(created.status).toBe("committed");
  const node = await api(request, "/api/v1/library/files?nodeID=" + created.items[0].nodeID),
    base = "/api/v1/library/tables/" + node.id;
  const size = fieldID(node, "Company size"),
    age = fieldID(node, "Age"),
    filter = {
      op: "and",
      args: [
        { op: "gte", field: size, value: 100 },
        { op: "eq", field: age, value: "unknown" },
      ],
    };
  const view = await api(request, base + "/views", { name: "large", filter });
  const inserted = await api(request, base + "/rows", {
    rows: [{ Customer: "A", "Company size": 150, Age: "unknown" }],
  });
  await login(page);
  await page.goto(`/library?nodeID=${node.id}`);
  await page.getByRole("button", { name: /^Company size · / }).click();
  await page.getByRole("menuitem", { name: "编辑字段", exact: true }).click();
  const fieldPanel = page.getByRole("complementary", { name: "编辑字段: Company size", exact: true });
  await expect(fieldPanel).toBeVisible();
  await fieldPanel.getByRole("button", { name: "删除字段", exact: true }).click();
  await expect(fieldPanel).toContainText("1");
  await shots(page, "definition-preview");
  const exact = async () =>
    (await api(request, base + "/rows/query", { rows: [inserted.items[0].rowID] })).items[0].row;
  expect((await exact()).values[size]).toBe(150);
  await fieldPanel.getByRole("button", { name: "删除字段", exact: true }).click();
  await expect.poll(async () => (await api(request, base)).fields.map((f: { id: string }) => f.id)).not.toContain(size);
  const final = await api(request, base);
  expect(final.indexes).toEqual([]);
  expect((await exact()).values).not.toHaveProperty(size);
  expect(await api(request, base + "/views/" + view.items[0].viewID)).toMatchObject({
    status: "needsRepair",
    view: { filter },
  });
  await page.getByRole("button", { name: /^Age · / }).click();
  await page.getByRole("menuitem", { name: /^类型/ }).click();
  await page.getByRole("menuitemradio", { name: "数字", exact: true }).click();
  const clear = page.getByRole("dialog").getByRole("button", { name: /清空 1 个单元格并修改|清除 1 个单元格并转换/ });
  await expect(clear).toBeEnabled();
  expect((await exact()).values[age]).toBe("unknown");
  await shots(page, "clear-invalid-preview");
  await clear.click();
  await expect.poll(async () => Object.hasOwn((await exact()).values, age)).toBe(false);
});

test("formal file and row refs survive moves and stay broken after path reuse; host roots reject writes", async ({
  page,
  request,
}) => {
  const stamp = Date.now(),
    srcDir = `/move-src-${stamp}`,
    dstDir = `/move-dst-${stamp}`,
    oldPath = `${srcDir}/move-${stamp}.data`,
    newPath = `${dstDir}/move-${stamp}.data`;
  const dirs = await request.post("/api/v1/library/files/apply-patch", {
    headers: { Authorization: `Bearer ${key}`, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: ${srcDir}\n*** Add Directory: ${dstDir}\n*** End Patch\n`,
  });
  expect(dirs.ok()).toBeTruthy();
  const made = await api(request, "/api/v1/library/tables", {
    requestID: requestID(),
    path: oldPath,
    ...rowDefinition,
  });
  expect(made.status).toBe("committed");
  let node = await api(
    request,
    "/api/v1/library/files?path=" + encodeURIComponent(oldPath),
  );
  const inserted = await api(request, `/api/v1/library/tables/${node.id}/rows`, {
    requestID: requestID(),
    rows: [{ customer: "identity", need: "moves", size: 100 }],
  });
  node = await api(request, "/api/v1/library/files?nodeID=" + node.id);
  const moved = await api(request, "/api/v1/library/files/move", {
    requestID: requestID(),
    ref: { nodeID: node.id, admissionPath: oldPath },
    ifMatch: node.etag,
    destination: newPath,
  });
  expect(moved.status).toBe("committed");
  await login(page);
  await page.goto(`/library?nodeID=${node.id}&row=${inserted.items[0].rowID}`);
  await expect(page.getByRole("region", { name: "行详情" })).toBeVisible();
  const breadcrumb = page.getByRole("navigation", { name: "面包屑导航" });
  const expandMid = breadcrumb.getByRole("button", { name: "展开中间路径", exact: true });
  if (await expandMid.isVisible().catch(() => false)) {
    await expandMid.click();
    await expect(page.getByRole("menuitem", { name: `move-dst-${stamp}`, exact: true })).toBeVisible();
    await page.keyboard.press("Escape");
  } else {
    await expect(breadcrumb.getByText(`move-dst-${stamp}`, { exact: true }).first()).toBeVisible();
  }
  await shots(page, "moved-ref");
  node = await api(request, "/api/v1/library/files?nodeID=" + node.id);
  const removed = await dropFixture(request, node.id);
  expect(removed.status).toBe("committed");
  await api(request, "/api/v1/library/tables", {
    requestID: requestID(),
    path: newPath,
    ...rowDefinition,
  });
  await page.reload();
  await expect(page.getByRole("grid")).not.toBeVisible();
  await expect(page.getByText(/这个页面不存在或已被删除|无法打开这个页面|找不到这个页面/)).toBeVisible();
  await shots(page, "broken-ref");
  const response = await request.put("/api/v1/library/files", {
    headers: { Authorization: `Bearer ${key}` },
    data: {
      requestID: requestID(),
      path: "/",
      ifNoneMatch: "*",
      content: "must not persist",
    },
  });
  const body = await response.json();
  expect(!response.ok() || body.data.status === "failed").toBeTruthy();
});

test("search locates the clicked off-page hidden field and evidence remains declared data", async ({
  page,
  request,
}) => {
  const path = `/evidence-${Date.now()}.data`;
  const spec = {
    name: "Evidence",
    fields: [
      { name: "Name", kind: "text", primary: true },
      { name: "Need", kind: "text", description: "HiddenDefinitionMarker" },
      { name: "Payload", kind: "text" },
      { name: "Evidence", kind: "text" },
    ],
    fullText: ["Need"],
    initialView: { name: "Shared", hidden: ["Need"] },
  };
  const created = await api(request, "/api/v1/library/tables", {
    requestID: requestID(),
    path,
    ...spec,
  });
  const node = await api(request, "/api/v1/library/files?nodeID=" + created.items[0].nodeID);
  const base = `/api/v1/library/tables/${node.id}`;
  const viewURL = base + "/views/" + created.items[0].defaultViewID;
  const saved = await api(request, viewURL);
  let sourceReads = 0;
  page.on("request", (event) => {
    if (/^\/api\/v1\/channels\/[^/]+\/sessions\/[^/]+\/messages(?:\/|$)/.test(new URL(event.url()).pathname))
      sourceReads++;
  });
  const message = "morning://channels/ch_0000000000e008000000000000/sessions/offline/messages/m1";
  const payloadWithEvidence = JSON.stringify({ confidence: 0.8, evidence: [message] });
  await api(request, base + "/rows", {
    requestID: requestID(),
    rows: Array.from({ length: 100 }, (_, index) => ({ Name: `Earlier ${index}` })),
  });
  const inserted = await api(request, base + "/rows", {
    requestID: requestID(),
    rows: [
      { Name: "A", Need: "NebulaCustomerNeed", Payload: "NeverIndexedPayload" },
      { Name: "B", Need: "NebulaCustomerNeed", Payload: payloadWithEvidence },
    ],
  });
  expect(inserted.status).toBe("committed");
  const firstPage = await api(request, base + "/rows/query", {
    view: saved.view.id,
    fields: [node.definition.primary],
    limit: 100,
  });
  expect(firstPage.items).toHaveLength(100);
  for (const entry of inserted.items)
    expect(firstPage.items.map((row: { rowID: string }) => row.rowID)).not.toContain(entry.rowID);
  const unindexed: Schemas["http.LibrarySearchResp"] = await api(request, "/api/v1/library/search", {
    query: "NeverIndexedPayload",
    path,
  });
  expect(unindexed.items).toHaveLength(0);
  const indexed: Schemas["http.LibrarySearchResp"] = await api(request, "/api/v1/library/search", {
    query: "NebulaCustomerNeed",
    path,
  });
  const apiMatches = indexed.items.filter((item) => item.kind === "row" && item.path === path);
  expect(apiMatches).toHaveLength(2);
  await login(page);
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto(`/library?search=${encodeURIComponent("NeverIndexedPayload")}`);
  await page.getByRole("textbox", { name: "路径范围（可选）" }).fill(path);
  await page.getByRole("textbox", { name: "搜索文本", exact: true }).fill("NeverIndexedPayload");
  await page.getByRole("button", { name: "搜索", exact: true }).click();
  await expect(page.getByText("没有匹配项", { exact: true })).toBeVisible();
  await page.getByRole("textbox", { name: "搜索文本", exact: true }).fill("HiddenDefinitionMarker");
  await page.getByRole("button", { name: "搜索", exact: true }).click();
  await page.getByRole("article").getByRole("button", { name: "打开命中位置" }).click();
  await expect(page.locator('[aria-current="location"]')).toContainText("HiddenDefinitionMarker");
  await expect(page.getByRole("columnheader", { name: "Need", exact: true })).toHaveCount(0);
  await page.goto(`/library?search=${encodeURIComponent("NebulaCustomerNeed")}`);
  await page.getByRole("textbox", { name: "路径范围（可选）" }).fill(path);
  await page.getByRole("textbox", { name: "搜索文本", exact: true }).fill("NebulaCustomerNeed");
  const searchResult = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/api/v1/library/search" &&
      response.request().method() === "POST" &&
      response.request().postDataJSON()?.query === "NebulaCustomerNeed" &&
      response.request().postDataJSON()?.path === path,
  );
  await page.getByRole("button", { name: "搜索", exact: true }).click();
  const response = await searchResult;
  expect(response.ok()).toBe(true);
  const { data }: { data: Schemas["http.LibrarySearchResp"] } = await response.json();
  const matches = data.items.filter((item) => item.kind === "row" && item.path === path);
  expect(matches).toEqual(apiMatches);
  const [clicked] = matches;
  expect(inserted.items.map((item: { rowID: string }) => item.rowID)).toContain(clicked.rowID);
  expect(clicked.reference).toBe(`morning://tables/${node.id}/rows/${clicked.rowID}`);
  const displayPath = path.replace(/\.(data|md)$/, "");
  const results = page
    .getByRole("article")
    .filter({ has: page.getByText(displayPath, { exact: true }) })
    .filter({ has: page.getByText("行", { exact: true }) });
  await expect(results).toHaveCount(matches.length);
  const hit = results.first();
  await expect(hit.locator("strong")).toHaveText(clicked.title);
  const hitField = clicked.hits[0].fieldID;
  await expect(hit.getByText(clicked.hits[0].field, { exact: true })).toBeVisible();
  await hit.getByRole("button", { name: "打开命中位置", exact: true }).first().click();
  const details = page.getByRole("region", { name: "行详情", exact: true });
  await expect(details).toBeVisible();
  await expect(page.getByRole("columnheader", { name: "Need", exact: true })).toHaveCount(0);
  const target = new URL(page.url()).searchParams;
  expect(target.get("nodeID")).toBe(node.id);
  expect(target.get("field")).toBe(hitField);
  expect(target.get("row")).toBe(clicked.rowID);
  const match = details.locator('[aria-current="location"]');
  await expect(match).toBeVisible();
  await expect(match).toHaveAttribute("data-record-property", hitField);
  await expect(match.locator("span.truncate").first()).toHaveText(/^need$/i);
  await expect(match.locator("small")).toHaveText("命中字段");
  await expect(match).toContainText("NebulaCustomerNeed");
  await details.getByRole("button", { name: "行操作", exact: true }).click();
  await page.getByRole("menuitem", { name: "复制链接", exact: true }).click();
  await expect
    .poll(async () => {
      const copied = new URL(await page.evaluate(() => navigator.clipboard.readText()));
      return {
        origin: copied.origin,
        pathname: copied.pathname,
        nodeID: copied.searchParams.get("nodeID"),
        row: copied.searchParams.get("row"),
      };
    })
    .toEqual({ origin: new URL(page.url()).origin, pathname: "/library", nodeID: node.id, row: clicked.rowID });
  const extra = await api(request, base + "/rows", {
    requestID: requestID(),
    rows: [{ Name: "C", Need: "RowEvidenceSample", Evidence: message }],
  });
  const need = fieldID(node, "Need"),
    evidenceField = fieldID(node, "Evidence"),
    payload = fieldID(node, "Payload");
  const exact = await api(request, base + "/rows/query", {
    rows: [...inserted.items, ...extra.items].map((entry: { rowID: string }) => entry.rowID),
    fields: [need, payload, evidenceField],
  });
  expect(exact.kind).toBe("exact");
  for (const { row } of exact.items) {
    await page.goto(`/library?nodeID=${node.id}&row=${row.rowID}`);
    await expect(details).toBeVisible();
    const hiddenToggle = details.getByRole("button", { name: /隐藏字段|隐藏属性/ });
    await expect(hiddenToggle).toBeVisible();
    await hiddenToggle.click();
    await expect(details.locator(`[data-peek-value="${need}"]`)).toContainText(row.values[need]);
    if (row.rowID === inserted.items[1].rowID) {
      expect(row.values[payload]).toBe(payloadWithEvidence);
      await expect(details.locator(`[data-peek-value="${payload}"]`)).toContainText(payloadWithEvidence);
    }
    if (row.rowID === extra.items[0].rowID) {
      expect(row.values[evidenceField]).toBe(message);
      await expect(details.locator(`[data-peek-value="${evidenceField}"]`)).toContainText(message);
    }
    expect(sourceReads).toBe(0);
    await shots(
      page,
      row.values[evidenceField]
        ? "row-evidence"
        : row.values[payload] !== payloadWithEvidence
          ? "no-evidence"
          : "field-evidence",
    );
  }
  expect(await api(request, viewURL)).toEqual(saved);
});

test("a stale row never overwrites the first client and displayed document links keep identity", async ({
  page,
  request,
}) => {
  const stamp = Date.now(),
    path = `/stale-row-${stamp}.data`;
  await api(request, "/api/v1/library/tables", {
    requestID: requestID(),
    path,
    ...rowDefinition,
  });
  const node = await api(
    request,
    "/api/v1/library/files?path=" + encodeURIComponent(path),
  );
  const inserted = await api(request, `/api/v1/library/tables/${node.id}/rows`, {
    requestID: requestID(),
    rows: [{ customer: "A", need: "original", size: 100 }],
  });
  const rowID = inserted.items[0].rowID as string;
  const needField = fieldID(node, "need");
  await login(page);
  await page.goto(`/library?nodeID=${node.id}`);
  const cell = page.getByRole("grid").getByRole("gridcell", { name: `need · ${rowID}`, exact: true });
  await expect(cell.locator("[data-cell-value]")).toHaveText("original");
  await cell.dblclick();
  const editor = cell.locator("textarea, input");
  await editor.fill("web stale");
  expect((await patchCell(request, node.id, rowID, needField, "concurrent first", "original")).status).toBe("committed");
  await editor.press("Enter");
  const popover = page.getByRole("dialog", { name: "单元格写入状态" });
  await expect(popover).toBeVisible();
  await expect(popover).toContainText("另一处先保存了这个单元格。");
  expect(
    (await api(request, `/api/v1/library/tables/${node.id}/rows/query`, {})).items[0].values[needField],
  ).toBe("concurrent first");
  await popover.getByRole("button", { name: "保留我的值", exact: true }).click();
  await expect(popover).toHaveCount(0);
  await expect.poll(
    async () => (await api(request, `/api/v1/library/tables/${node.id}/rows/query`, {})).items[0].values[needField],
  ).toBe("web stale");
  await cell.dblclick();
  await cell.locator("textarea, input").fill("web first");
  await cell.locator("textarea, input").press("Enter");
  await expect.poll(
    async () => (await api(request, `/api/v1/library/tables/${node.id}/rows/query`, {})).items[0].values[needField],
  ).toBe("web first");
  expect((await patchCell(request, node.id, rowID, needField, "stale concurrent", "concurrent first")).status).toBe("failed");
  expect(
    (await api(request, `/api/v1/library/tables/${node.id}/rows/query`, {})).items[0].values[needField],
  ).toBe("web first");
  await shots(page, "row-conflict");
  const old = `/linked-${stamp}.md`,
    moved = `/moved-${stamp}.md`,
    report = `/report-${stamp}.md`;
  const created = await api(
    request,
    "/api/v1/library/files",
    {
      requestID: requestID(),
      path: old,
      content: "stable target",
      ifNoneMatch: "*",
    },
    "PUT",
  );
  const document = await api(
    request,
    "/api/v1/library/files",
    {
      requestID: requestID(),
      path: report,
      content: `[Target](${old})`,
      ifNoneMatch: "*",
    },
    "PUT",
  );
  await page.goto(`/library?nodeID=${document.items[0].nodeID}`);
  const visual = page.getByRole("textbox", { name: "文档可视编辑器" });
  await expect(visual.getByRole("link", { name: "Target", exact: true })).toBeVisible();
  await api(request, "/api/v1/library/files/move", {
    requestID: requestID(),
    ref: { nodeID: created.items[0].nodeID, admissionPath: old },
    ifMatch: created.items[0].etag,
    destination: moved,
  });
  await visual.getByRole("link", { name: "Target", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`nodeID=${created.items[0].nodeID}`));
  await expect(visual).toContainText("stable target");
  const current = await api(
    request,
    "/api/v1/library/files?nodeID=" + created.items[0].nodeID,
  );
  await request.post("/api/v1/library/files/apply-patch", {
    headers: { Authorization: `Bearer ${key}`, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Delete File: ${moved}\n*** If Match: ${current.etag}\n*** End Patch\n`,
  });
  await api(
    request,
    "/api/v1/library/files",
    {
      requestID: requestID(),
      path: moved,
      content: "replacement",
      ifNoneMatch: "*",
    },
    "PUT",
  );
  await page.reload();
  await expect(page.getByText(/这个页面不存在或已被删除|无法打开这个页面|找不到这个页面/)).toBeVisible();
  await expect(page.getByText("replacement", { exact: true })).toHaveCount(0);
});

test("file actions create documents, track the created identity, rename and delete explicitly", async ({
  page,
  request,
}) => {
  const folder = `files-${Date.now()}`,
    path = `/${folder}`;
  const createdFolder = await request.post("/api/v1/library/files/apply-patch", {
    headers: { Authorization: `Bearer ${key}`, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: ${path}\n*** End Patch\n`,
  });
  expect(createdFolder.ok()).toBeTruthy();
  await login(page);
  await page.goto("/library?path=" + encodeURIComponent(path));
  await page.getByRole("button", { name: "新建文档", exact: true }).click();
  await expect(page).toHaveURL(/nodeID=/);
  const titleBtn = page.locator("[data-doc-page-title]");
  await expect(titleBtn).toBeVisible();
  await titleBtn.click();
  const titleInput = page.getByRole("textbox", { name: "名称", exact: true });
  await expect(titleInput).toBeFocused();
  await titleInput.fill("web");
  await titleInput.press("Enter");
  await expect(titleBtn).toHaveText("web");
  const visual = page.getByRole("textbox", { name: "文档可视编辑器" });
  await expect(visual).toBeVisible();
  await visual.click();
  await page.keyboard.type("# Web created document");
  await expect(visual.getByRole("heading", { level: 1, name: "Web created document" })).toBeVisible();
  await page.keyboard.press("Meta+s");
  await expect(page.getByText("已保存", { exact: true })).toBeVisible();
  await expect
    .poll(async () => (await api(request, "/api/v1/library/files?path=" + encodeURIComponent(`${path}/web`))).content?.trim())
    .toBe("# Web created document");
  const webNode = await api(request, "/api/v1/library/files?path=" + encodeURIComponent(`${path}/web`));
  await page.reload();
  await expect(visual.getByRole("heading", { level: 1, name: "Web created document" })).toBeVisible();
  await page.getByRole("button", { name: "页面操作", exact: true }).click();
  await page.getByRole("menuitem", { name: "查看 Markdown 源码", exact: true }).click();
  await expect(page.getByRole("textbox", { name: "文档", exact: true })).toHaveValue(/^# Web created document\n?$/);

  await page.goto("/library?path=" + encodeURIComponent(path));
  const webRow = page.locator(`tr[data-library-list-row="${webNode.id}"]`);
  await expect(webRow).toBeVisible();
  await webRow.hover();
  await webRow.getByRole("button", { name: "操作 web", exact: true }).click();
  await page.getByRole("menuitem", { name: "重命名", exact: true }).click();
  const listRename = webRow.getByRole("textbox", { name: "名称", exact: true });
  await expect(listRename).toBeFocused();
  await listRename.fill("renamed");
  await listRename.press("Enter");
  await expect(webRow.getByRole("button", { name: "renamed", exact: true })).toBeVisible();
  const observed = await api(request, "/api/v1/library/files?path=" + encodeURIComponent(`${path}/renamed`));
  expect(observed.id).toBe(webNode.id);
  expect(observed.content?.trim()).toBe("# Web created document");
  await webRow.hover();
  await webRow.getByRole("button", { name: "操作 renamed", exact: true }).click();
  await page.getByRole("menuitem", { name: "删除…", exact: true }).click();
  const confirmation = page.getByRole("dialog");
  await expect(confirmation).toBeVisible();
  await expect(confirmation.getByRole("heading", { name: "删除“renamed”？", exact: true })).toBeVisible();
  await expect(confirmation).toContainText("文档会被永久删除，无法撤销。");
  await expect(confirmation).toContainText(`${folder} / renamed`);
  await expect(confirmation.getByRole("button", { name: "取消", exact: true })).toBeFocused();
  const deleteRequest = page.waitForRequest(
    (req) =>
      new URL(req.url()).pathname === "/api/v1/library/files/apply-patch" &&
      req.method() === "POST" &&
      (req.postData() ?? "").includes(`*** Delete File: ${observed.path}`),
  );
  await confirmation.getByRole("button", { name: "删除文档", exact: true }).click();
  expect((await deleteRequest).postData()).toContain(`*** If Match: ${observed.etag}`);
  await expect(webRow).toHaveCount(0);
  await expect.poll(async () => api(request, "/api/v1/library/files/list?path=" + encodeURIComponent(path))).toEqual([]);
});
