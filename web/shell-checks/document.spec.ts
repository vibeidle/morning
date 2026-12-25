import { expect, test } from "@playwright/test";
import { workspaceChinese as labels } from "../src/locales/workspace";
import { report, serveReport } from "./document-fixture";
import { requestID } from "./request-id";

test("TestDocumentFirstReadAndEdit", async ({ page }) => {
  expect((await page.request.post("/api/v1/login", { data: { key: process.env.E2E_ADMIN_KEY } })).ok()).toBe(true);
  await serveReport(page);
  const writes: string[] = [], reads: string[] = [];
  page.on("request", request => {
    if (request.method() === "PUT") writes.push(request.url());
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname === "/api/v1/workspace/files") reads.push(url.search);
  });
  await page.goto("/workspace?nodeID=node_report");
  const source = page.getByRole("textbox", { name: "文档", exact: true });
  const editor = page.getByRole("textbox", { name: "文档可视编辑器" });
  const switchMode = async (name: string) => {
    await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
    await page.getByRole("menuitem", { name, exact: true }).click();
  };
  const rendered = async () => {
    await expect(source).toHaveCount(0);
    for (const [index, name] of ["Quarterly report", "Summary", "Next steps"].entries()) {
      const heading = editor.getByRole("heading", { level: index + 1, name, exact: true });
      await expect(heading).toBeVisible();
      await expect(heading).toHaveCSS("font-size", ["26px", "21px", "17px"][index]);
    }
    await expect(page.getByText("The team reviewed customer activity for the first quarter.", { exact: true })).toBeVisible();
    await expect(page.locator("blockquote")).toHaveText("Renewals led the quarter.");
    await expect(page.getByRole("table").getByRole("row").nth(1).getByRole("cell")).toHaveText(["North", "24"]);
    await expect(page.getByRole("listitem").filter({ hasText: "Verify totals" }).getByRole("checkbox")).toBeChecked();
    const unchecked = page.getByRole("listitem").filter({ hasText: "Contact customers" }).getByRole("checkbox");
    await expect(unchecked).toBeVisible();
    await expect(unchecked).not.toBeChecked();
  };
  await rendered();
  await switchMode("查看 Markdown 源码");
  await expect(source).toHaveValue(report.content);
  await switchMode("可视化编辑器");
  await rendered();
  await editor.getByRole("link", { name: "Customer table", exact: true }).click();
  await expect(page).toHaveURL(/\/workspace\?nodeID=node_customers$/);
  await expect(page.getByRole("heading", { name: "Customer directory" })).toBeVisible();
  await page.goBack();
  await editor.getByRole("link", { name: "Deleted report", exact: true }).click();
  await expect(page).toHaveURL(/\/workspace\?nodeID=node_missing$/);
  await expect(page.getByText("这个页面不存在或已被删除。", { exact: true })).toBeVisible();
  expect(reads).toContain("?nodeID=node_customers");
  expect(reads).toContain("?nodeID=node_missing");
  const pathReads = reads.flatMap(query => new URLSearchParams(query).getAll("path"));
  expect(pathReads.filter(path => !["/topic", "/topic/reports", "/topic/tables"].includes(path))).toEqual([]);
  await expect(page.getByText("Replacement document", { exact: true })).toHaveCount(0);
  expect(writes).toEqual([]);
});

test("renaming a document keeps its identity and a lost save reply keeps newer input", async ({ page }) => {
  const key = process.env.E2E_ADMIN_KEY!;
  expect((await page.request.post("/api/v1/login", { data: { key } })).ok()).toBe(true);
  const headers = { Authorization: `Bearer ${key}` };
  const suffix = crypto.randomUUID();
  const fixtureFolder = `/issue-902-${suffix}`;
  const folder = await page.request.post("/api/v1/workspace/files/apply-patch", {
    headers: { ...headers, "Content-Type": "text/plain" },
    data: `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Add Directory: ${fixtureFolder}\n*** End Patch\n`,
  });
  expect((await folder.json()).data.status).toBe("committed");
  const createDocument = async (path: string, content: string) => {
    const response = await page.request.put("/api/v1/workspace/files", {
      headers,
      data: { requestID: requestID(), path, content, ifNoneMatch: "*" },
    });
    const body = await response.json();
    expect(response.ok(), JSON.stringify(body)).toBe(true);
    expect(body.data.status).toBe("committed");
    return body.data.items[0].nodeID as string;
  };
  const nodeID = await createDocument(`${fixtureFolder}/draft.md`, "original");
  await page.goto(`/workspace?nodeID=${nodeID}`);
  await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: "查看 Markdown 源码" }).click();
  const source = page.getByRole("textbox", { name: "文档", exact: true });
  await expect(source).toHaveValue("original");

  const tree = page.getByRole("tree", { name: "资料" });
  await tree.getByRole("treeitem", { name: fixtureFolder.slice(1), exact: true }).press("ArrowRight");
  await tree.getByRole("treeitem", { name: "draft", exact: true }).press("F2");
  const rename = page.getByRole("textbox", { name: "重命名" });
  await rename.fill(`renamed-${suffix}`);
  await rename.press("Enter");
  const renamedPath = `${fixtureFolder}/renamed-${suffix}.md`;
  const read = async () => (await (await page.request.get(`/api/v1/workspace/files?nodeID=${nodeID}`)).json()).data;
  await expect.poll(async () => (await read()).path).toBe(renamedPath);
  const renamed = await read();
  expect(renamed.path).toBe(renamedPath);
  await expect(page.getByRole("heading", { name: `renamed-${suffix}` })).toBeVisible();

  const puts: string[] = [];
  await page.route("**/api/v1/workspace/files", async route => {
    if (route.request().method() !== "PUT") return route.continue();
    puts.push(route.request().postDataJSON().content);
    const response = await route.fetch();
    expect((await response.json()).data.status).toBe("committed");
    await route.abort();
  });
  await source.fill("submitted");
  const checkReceipt = page.getByRole("button", { name: "查询原请求回执", exact: true });
  await page.keyboard.press("ControlOrMeta+s");
  await expect(checkReceipt).toBeEnabled();
  await source.fill("original");
  const settled = await page.request.get("/api/v1/workspace/files", { params: { nodeID } });
  expect((await settled.json()).data.content).toBe("submitted");
  expect(await source.inputValue()).toBe("original");
  await expect(checkReceipt).toBeEnabled();
  expect(puts).toEqual(["submitted"]);
});
