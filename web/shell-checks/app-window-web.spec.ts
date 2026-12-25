import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { requestID } from "./request-id";

test.use({ locale: "zh-CN", reducedMotion: "reduce" });

const api = "/api/v1/workspace";
const adminKey = process.env.E2E_ADMIN_KEY!;
const authHeaders = () => ({ Authorization: `Bearer ${adminKey}` });

async function apiJSON(request: APIRequestContext, path: string, method = "GET", body?: unknown) {
  const response = await request.fetch(path, {
    method,
    headers: { ...authHeaders(), ...(typeof body === "string" ? { "Content-Type": "text/plain" } : {}) },
    ...(body === undefined ? {} : { data: body }),
  });
  expect(response.ok(), `${method} ${path}: ${await response.text()}`).toBe(true);
  const payload = await response.json();
  expect(payload.code, `${method} ${path}: ${JSON.stringify(payload)}`).toBe("ok");
  return payload.data;
}

async function loginEnglish(page: Page) {
  await page.addInitScript(() => { localStorage.setItem("morning-locale", "en"); });
  const response = await page.request.post("/api/v1/login", { data: { key: adminKey } });
  expect(response.ok()).toBe(true);
}

async function seedLargeTable(request: APIRequestContext, prefix: string) {
  const patchLines = [
    `*** Add Directory: ${prefix}`,
    `*** Add Directory: ${prefix}/Notes`,
    ...Array.from({ length: 24 }, (_, index) => `*** Add File: ${prefix}/Notes/Note-${String(index + 1).padStart(2, "0")}.md\n+Body ${index + 1}`),
  ];
  await apiJSON(request, `${api}/files/apply-patch`, "POST", `*** Begin Patch\n*** Request ID: ${requestID()}\n*** Atomic: patch\n${patchLines.join("\n")}\n*** End Patch\n`);
  const created = await apiJSON(request, `${api}/tables`, "POST", {
    requestID: requestID(),
    path: `${prefix}/Customers.data`,
    name: "Customers",
    fields: [
      { name: "Name", kind: "text", primary: true },
      { name: "Industry", kind: "select", config: { options: [{ name: "Technology", color: "blue" }, { name: "Manufacturing", color: "orange" }] } },
      { name: "Tags", kind: "multiSelect", config: { options: [{ name: "VIP", color: "red" }, { name: "Renewal", color: "green" }] } },
      { name: "Annual revenue", kind: "number", config: { format: "currency", currency: "CNY", decimals: 2 } },
      { name: "Signed date", kind: "date" },
      { name: "Next call", kind: "date", config: { withTime: true } },
      { name: "Active", kind: "checkbox" },
      { name: "Website", kind: "url" },
      { name: "Region", kind: "text" },
      { name: "Account code", kind: "text" },
      { name: "Owner name", kind: "text" },
      { name: "Stage", kind: "text" },
      { name: "Score", kind: "number", config: { decimals: 1 } },
      { name: "Notes", kind: "text" },
    ],
  });
  const tableID = created.items[0].nodeID as string;
  const table = await apiJSON(request, `${api}/tables/${tableID}`);
  const fields = Object.fromEntries(table.fields.map((field: { id: string; name: string }) => [field.name, field.id])) as Record<string, string>;
  const optionID = (fieldName: string, label: string) =>
    (table.fields as { name: string; config: { options?: { id: string; name: string }[] } }[])
      .find(field => field.name === fieldName)!.config.options!.find(option => option.name === label)!.id;
  const tech = optionID("Industry", "Technology");
  const mfg = optionID("Industry", "Manufacturing");
  const vip = optionID("Tags", "VIP");
  for (let batch = 0; batch < 3; batch++) {
    const rows = Array.from({ length: 100 }, (_, offset) => {
      const index = batch * 100 + offset;
      const number = String(index + 1).padStart(3, "0");
      return {
        [fields.Name]: `Customer ${number}`,
        [fields.Industry]: index % 2 === 0 ? tech : mfg,
        [fields.Tags]: [vip],
        [fields["Annual revenue"]]: index === 0 ? 10931.25 : (index + 1) * 1000.25,
        [fields["Signed date"]]: "2026-03-15",
        [fields["Next call"]]: "2026-01-01T00:15:00Z",
        [fields.Active]: index % 2 === 0,
        [fields.Website]: `https://customer-${number}.example.invalid`,
        [fields.Region]: `Region ${index % 6}`,
        [fields["Account code"]]: `ACCT-${number}`,
        [fields["Owner name"]]: `Owner ${index % 9}`,
        [fields.Stage]: index % 3 === 0 ? "Active" : "Negotiation",
        [fields.Score]: 8.5,
        [fields.Notes]: `Long customer notes for row ${number} across wide columns`,
      };
    });
    await apiJSON(request, `${api}/tables/${tableID}/rows`, "POST", { requestID: requestID(), rows });
  }
  const view = await apiJSON(request, `${api}/tables/${tableID}/views`, "POST", {
    requestID: requestID(),
    name: "Sorted view",
    sort: [{ field: fields["Annual revenue"], desc: true }],
  });
  return { tableID, defaultViewID: table.defaultView.view.id as string, sortedViewID: view.items[0].viewID as string, fields };
}

async function measureTableGeometry(page: Page) {
  return page.evaluate(() => {
    const grid = document.querySelector<HTMLElement>('[role="grid"]')!;
    const scrollWrap = grid.parentElement!;
    const tablist = document.querySelector<HTMLElement>('[role="tablist"]')!;
    const toolbar = tablist.parentElement!;
    const thead = grid.querySelector<HTMLElement>("thead")!;
    const nameHead = grid.querySelector<HTMLElement>('thead th[data-field]')!;
    const rows = Array.from(grid.querySelectorAll<HTMLElement>("tbody tr"));
    const theadRect = thead.getBoundingClientRect();
    const toolbarRect = toolbar.getBoundingClientRect();
    const wrapRect = scrollWrap.getBoundingClientRect();
    const firstVisibleRow = rows.find(row => row.getBoundingClientRect().bottom > theadRect.bottom + 2);
    const firstVisibleRect = firstVisibleRow?.getBoundingClientRect() ?? null;
    const firstVisibleName = firstVisibleRow?.querySelector<HTMLElement>('[role="gridcell"]') ?? null;
    const firstVisibleNameRect = firstVisibleName?.getBoundingClientRect() ?? null;
    const secondCellRect = firstVisibleRow?.querySelectorAll<HTMLElement>('[role="gridcell"]')[1]?.getBoundingClientRect() ?? null;
    const sortButton = Array.from(toolbar.querySelectorAll<HTMLElement>("button")).find(button => button.textContent?.trim() === "Sort") ?? null;
    const sortRect = sortButton?.getBoundingClientRect() ?? null;
    const hitSort = sortRect ? toolbar.contains(document.elementFromPoint(sortRect.left + sortRect.width / 2, sortRect.top + sortRect.height / 2)) : false;
    const headNameRect = nameHead.getBoundingClientRect();
    const hitHead = thead.contains(document.elementFromPoint(headNameRect.left + headNameRect.width / 2, headNameRect.top + headNameRect.height / 2));
    const hitNameCell = firstVisibleName && firstVisibleNameRect
      ? firstVisibleName.contains(document.elementFromPoint(firstVisibleNameRect.left + 12, Math.max(theadRect.bottom + 4, firstVisibleNameRect.top + firstVisibleNameRect.height / 2)))
      : false;
    return {
      scrollTop: scrollWrap.scrollTop,
      scrollLeft: scrollWrap.scrollLeft,
      toolbarBottom: toolbarRect.bottom,
      theadTop: theadRect.top,
      theadBottom: theadRect.bottom,
      wrapTop: wrapRect.top,
      wrapLeft: wrapRect.left,
      gutterWidth: nameHead.previousElementSibling?.getBoundingClientRect().width ?? 56,
      firstRowTop: rows[0]?.getBoundingClientRect().top ?? null,
      firstVisibleTop: firstVisibleRect?.top ?? null,
      firstVisibleBottom: firstVisibleRect?.bottom ?? null,
      nameHeadLeft: headNameRect.left,
      nameCellLeft: firstVisibleNameRect?.left ?? null,
      secondCellLeft: secondCellRect?.left ?? null,
      hitSort,
      hitHead,
      hitNameCell,
    };
  });
}

test("A1: 300-row 14-field table keeps chrome above rows, freezes first column and keeps sidebar navigation unclipped", async ({ page, request }) => {
  const prefix = `/A1-${requestID().slice(24)}`;
  const seeded = await seedLargeTable(request, prefix);
  await loginEnglish(page);
  await page.goto(`/workspace?nodeID=${seeded.tableID}&view=${seeded.defaultViewID}`);
  await expect(page.getByRole("gridcell", { name: /^Name ·/ }).first()).toContainText("Customer 001");

  for (const viewport of [{ width: 1440, height: 900 }, { width: 1024, height: 768 }]) {
    await page.setViewportSize(viewport);
    const scrollWrap = page.getByRole("grid").locator("..");
    await scrollWrap.evaluate(element => { element.scrollTop = 0; element.scrollLeft = 0; });
    const initial = await measureTableGeometry(page);
    expect(initial.toolbarBottom).toBeLessThanOrEqual(initial.theadTop + 1);
    expect(initial.theadBottom).toBeLessThanOrEqual((initial.firstRowTop ?? 0) + 1);
    expect(initial.hitSort).toBe(true);
    expect(initial.hitHead).toBe(true);
    expect(initial.hitNameCell).toBe(true);

    await expect.poll(() => scrollWrap.evaluate(element => element.scrollHeight)).toBeGreaterThan(2000);
    await scrollWrap.evaluate(element => { element.scrollTop = 640; });
    await expect.poll(async () => (await measureTableGeometry(page)).scrollTop).toBeGreaterThanOrEqual(600);
    const vscrolled = await measureTableGeometry(page);
    expect(vscrolled.toolbarBottom).toBeLessThanOrEqual(vscrolled.theadTop + 1);
    expect(Math.abs(vscrolled.theadTop - vscrolled.wrapTop)).toBeLessThanOrEqual(2);
    expect(vscrolled.firstVisibleBottom).toBeGreaterThan(vscrolled.theadBottom);
    expect(vscrolled.hitSort).toBe(true);
    expect(vscrolled.hitHead).toBe(true);
    expect(vscrolled.hitNameCell).toBe(true);

    await scrollWrap.evaluate(element => { element.scrollTop = 0; element.scrollLeft = 450; });
    await expect.poll(async () => (await measureTableGeometry(page)).scrollLeft).toBeGreaterThanOrEqual(400);
    const hscroll1 = await measureTableGeometry(page);
    await scrollWrap.evaluate(element => { element.scrollLeft = 900; });
    await expect.poll(async () => (await measureTableGeometry(page)).scrollLeft).toBeGreaterThanOrEqual(800);
    const hscroll2 = await measureTableGeometry(page);
    const pinnedLeft = hscroll1.wrapLeft + hscroll1.gutterWidth;
    expect(Math.abs(hscroll1.nameHeadLeft - pinnedLeft)).toBeLessThanOrEqual(1);
    expect(Math.abs(hscroll2.nameHeadLeft - hscroll1.nameHeadLeft)).toBeLessThanOrEqual(1);
    expect(Math.abs((hscroll1.nameCellLeft ?? 0) - pinnedLeft)).toBeLessThanOrEqual(1);
    expect(Math.abs((hscroll2.nameCellLeft ?? 0) - (hscroll1.nameCellLeft ?? 0))).toBeLessThanOrEqual(1);
    expect(hscroll2.secondCellLeft!).toBeLessThan(hscroll1.secondCellLeft!);
    expect(hscroll2.hitNameCell).toBe(true);

    await scrollWrap.evaluate(element => { element.scrollLeft = 0; });
    const rowMenuButton = page.getByRole("grid").getByRole("button", { name: /^Row actions / }).first();
    await rowMenuButton.click({ force: true });
    await page.getByRole("menuitem", { name: "Row details", exact: true }).click();
    await expect(page.getByRole("region", { name: "Row details" })).toBeVisible();
    await scrollWrap.evaluate(element => { element.scrollLeft = 360; });
    const withPeek = await measureTableGeometry(page);
    expect(withPeek.toolbarBottom).toBeLessThanOrEqual(withPeek.theadTop + 1);
    expect(withPeek.theadBottom).toBeLessThanOrEqual((withPeek.firstRowTop ?? 0) + 1);
    expect(Math.abs(withPeek.nameHeadLeft - (withPeek.wrapLeft + withPeek.gutterWidth))).toBeLessThanOrEqual(1);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("region", { name: "Row details" })).toHaveCount(0);
    const afterPeek = await measureTableGeometry(page);
    expect(afterPeek.toolbarBottom).toBeLessThanOrEqual(afterPeek.theadTop + 1);
    expect(afterPeek.theadBottom).toBeLessThanOrEqual((afterPeek.firstRowTop ?? 0) + 1);
    expect(afterPeek.hitSort).toBe(true);
    expect(afterPeek.hitHead).toBe(true);
  }

  await page.setViewportSize({ width: 1024, height: 768 });
  const libraryTree = page.getByRole("tree", { name: "Library" });
  const rootFolder = libraryTree.getByRole("treeitem", { name: prefix.slice(1), exact: true });
  if (await rootFolder.getAttribute("aria-expanded") !== "true") {
    await rootFolder.getByRole("button", { name: `Expand ${prefix.slice(1)}` }).click();
  }
  const notesFolder = rootFolder.getByRole("treeitem", { name: "Notes", exact: true });
  if (await notesFolder.getAttribute("aria-expanded") !== "true") {
    await notesFolder.getByRole("button", { name: "Expand Notes" }).click();
  }
  await expect(notesFolder.getByRole("treeitem", { name: "Note-24", exact: true })).toBeAttached();
  await libraryTree.evaluate(element => { element.scrollTop = element.scrollHeight; });
  const sidebarMetrics = await page.evaluate(() => {
    const topbar = document.querySelector<HTMLElement>('aside > div.app-drag')!;
    const nav = document.querySelector<HTMLElement>('aside nav[aria-label="Main navigation"]')!;
    const home = nav.querySelector<HTMLElement>('a')!;
    const assistant = nav.querySelectorAll<HTMLElement>('a')[1]!;
    const topbarRect = topbar.getBoundingClientRect();
    const homeRect = home.getBoundingClientRect();
    const assistantRect = assistant.getBoundingClientRect();
    return {
      topbarBottom: topbarRect.bottom,
      homeTop: homeRect.top,
      assistantTop: assistantRect.top,
      hitHome: home.contains(document.elementFromPoint(homeRect.left + 16, homeRect.top + homeRect.height / 2)),
      hitAssistant: assistant.contains(document.elementFromPoint(assistantRect.left + 16, assistantRect.top + assistantRect.height / 2)),
    };
  });
  expect(sidebarMetrics.homeTop).toBeGreaterThanOrEqual(sidebarMetrics.topbarBottom - 1);
  expect(sidebarMetrics.assistantTop).toBeGreaterThan(sidebarMetrics.homeTop);
  expect(sidebarMetrics.hitHome).toBe(true);
  expect(sidebarMetrics.hitAssistant).toBe(true);
});

test("A1-Back: restores saved vertical and horizontal grid scroll offsets after navigating away and Back", async ({ page, request }) => {
  const created = await apiJSON(request, `${api}/tables`, "POST", {
    requestID: requestID(),
    path: `/A1-Back-${requestID().slice(24)}.data`,
    name: "BackScroll",
    fields: Array.from({ length: 14 }, (_, index) => ({
      name: index === 0 ? "Name" : `Column ${index}`,
      kind: "text",
      primary: index === 0,
    })),
  });
  const tableID = created.items[0].nodeID as string;
  const table = await apiJSON(request, `${api}/tables/${tableID}`);
  const fieldIDs = (table.fields as { id: string }[]).map(field => field.id);
  for (let batch = 0; batch < 10; batch++) {
    const rows = Array.from({ length: 100 }, (_, offset) => {
      const number = batch * 100 + offset + 1;
      const values: Record<string, string> = { [fieldIDs[0]]: `Row ${String(number).padStart(4, "0")}` };
      for (let col = 1; col < fieldIDs.length; col++) values[fieldIDs[col]] = `V-${number}-${col}`;
      return values;
    });
    await apiJSON(request, `${api}/tables/${tableID}/rows`, "POST", { requestID: requestID(), rows });
  }

  await loginEnglish(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`/workspace?nodeID=${tableID}&view=${table.defaultView.view.id}`);
  await expect(page.getByRole("gridcell", { name: /^Name ·/ }).first()).toContainText("Row 0001");

  const scrollWrap = page.getByRole("grid").locator("..");
  await expect.poll(() => scrollWrap.evaluate(element => element.scrollHeight)).toBeGreaterThan(20000);
  await scrollWrap.evaluate(element => {
    element.scrollTop = 2448;
    element.scrollLeft = 480;
  });
  await expect.poll(() => scrollWrap.evaluate(element => ({ top: element.scrollTop, left: element.scrollLeft }))).toEqual({ top: 2448, left: 480 });
  await expect(page.getByRole("gridcell", { name: /^Name ·/ }).filter({ hasText: "Row 0075" })).toBeVisible();

  await page.getByRole("link", { name: "Chat", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Chat", exact: true })).toBeVisible();

  await page.goBack();
  const returnedWrap = page.getByRole("grid").locator("..");
  await expect(returnedWrap).toBeVisible();
  await expect.poll(() => returnedWrap.evaluate(element => ({ top: Math.round(element.scrollTop), left: Math.round(element.scrollLeft) }))).toEqual({ top: 2448, left: 480 });
  await expect(page.getByRole("gridcell", { name: /^Name ·/ }).filter({ hasText: "Row 0075" })).toBeVisible();
  const geometry = await measureTableGeometry(page);
  expect(geometry.toolbarBottom).toBeLessThanOrEqual(geometry.theadTop + 1);
  expect(geometry.hitHead).toBe(true);
  expect(geometry.hitNameCell).toBe(true);
});

test("A2: Move chooser indents No items and No matches under parent folders and keeps move working", async ({ page, request }) => {
  const prefix = `/A2-${requestID().slice(24)}`;
  const notes = `${prefix}/Notes`;
  const projects = `${prefix}/Projects`;
  const reading = `${projects}/Reading`;
  const archive = `${prefix}/Archive`;
  const docName = "Draft.md";
  await apiJSON(request, `${api}/files/apply-patch`, "POST", [
    "*** Begin Patch",
    `*** Request ID: ${requestID()}`,
    "*** Atomic: patch",
    `*** Add Directory: ${prefix}`,
    `*** Add Directory: ${notes}`,
    `*** Add Directory: ${projects}`,
    `*** Add Directory: ${reading}`,
    `*** Add Directory: ${archive}`,
    `*** Add File: ${notes}/${docName}`,
    "+Move me",
    "*** End Patch",
  ].join("\n") + "\n");

  await loginEnglish(page);
  await page.goto(`/workspace?${new URLSearchParams({ path: `${notes}/${docName}` })}`);
  await expect(page.getByRole("heading", { name: "Draft", exact: true })).toBeVisible();

  const tree = page.getByRole("tree", { name: "Library" });
  const rootItem = tree.getByRole("treeitem", { name: prefix.slice(1), exact: true });
  const draftItem = rootItem.getByRole("treeitem", { name: "Draft", exact: true });
  await expect(draftItem).toBeVisible();

  await draftItem.focus();
  await page.keyboard.press("Shift+F10");
  await page.getByRole("menuitem", { name: "Move to…" }).click();
  const dialog = page.getByRole("dialog", { name: /Choose a folder/ });
  const moveButton = dialog.getByRole("button", { name: "Move", exact: true });
  await expect(moveButton).toBeDisabled();

  const pickerRoot = dialog.getByRole("treeitem", { name: prefix.slice(1), exact: true });
  await pickerRoot.getByRole("button", { name: `Expand ${prefix.slice(1)}` }).click();

  const pickerArchive = pickerRoot.getByRole("treeitem", { name: "Archive", exact: true });
  const archiveToggle = pickerArchive.getByRole("button", { name: "Expand Archive" });
  await archiveToggle.click();
  const noItems = pickerArchive.getByText("No items", { exact: true });
  await expect(noItems).toBeVisible();
  const archiveToggleBox = await pickerArchive.getByRole("button", { name: "Collapse Archive" }).boundingBox();
  const emptyIndent = await noItems.evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return {
      textLeft: range.getBoundingClientRect().left,
      padding: Number.parseFloat(getComputedStyle(element).paddingInlineStart),
    };
  });
  const archiveIndent = await pickerArchive.locator("> div").evaluate(element => Number.parseFloat(getComputedStyle(element).paddingInlineStart));
  expect(archiveToggleBox).not.toBeNull();
  expect(emptyIndent.textLeft).toBeGreaterThan(archiveToggleBox!.x + archiveToggleBox!.width);
  expect(emptyIndent.padding).toBeGreaterThan(archiveIndent + 20);
  await expect(moveButton).toBeDisabled();

  const pickerNotes = pickerRoot.getByRole("treeitem", { name: "Notes", exact: true });
  await pickerNotes.getByRole("button", { name: "Expand Notes" }).click();
  const noMatches = pickerNotes.getByText("No matches", { exact: true });
  await expect(noMatches).toBeVisible();
  const notesToggleBox = await pickerNotes.getByRole("button", { name: "Collapse Notes" }).boundingBox();
  const noMatchesLeft = await noMatches.evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return range.getBoundingClientRect().left;
  });
  expect(notesToggleBox).not.toBeNull();
  expect(noMatchesLeft).toBeGreaterThan(notesToggleBox!.x + notesToggleBox!.width);
  await expect(moveButton).toBeDisabled();

  const pickerProjects = pickerRoot.getByRole("treeitem", { name: "Projects", exact: true });
  await pickerProjects.getByRole("button", { name: "Expand Projects" }).click();
  const pickerReading = pickerProjects.getByRole("treeitem", { name: "Reading", exact: true });
  await expect(pickerReading).toBeVisible();
  await pickerReading.getByRole("button", { name: "Reading", exact: true }).click();
  await expect(pickerReading).toHaveAttribute("aria-selected", "true");
  await expect(moveButton).toBeEnabled();
  await moveButton.click();
  await expect(dialog).toHaveCount(0);

  await page.reload();
  const movedRead = await request.get(`${api}/files`, { headers: authHeaders(), params: { path: `${reading}/${docName}` } });
  expect(movedRead.status()).toBe(200);
  const oldRead = await request.get(`${api}/files`, { headers: authHeaders(), params: { path: `${notes}/${docName}` } });
  expect(oldRead.status()).toBe(404);

  const movedItem = rootItem.getByRole("treeitem", { name: "Draft", exact: true });
  await expect(movedItem).toBeVisible();
  await movedItem.focus();
  await page.keyboard.press("Shift+F10");
  await page.getByRole("menuitem", { name: "Move to…" }).click();
  const secondDialog = page.getByRole("dialog", { name: /Choose a folder/ });
  const secondMove = secondDialog.getByRole("button", { name: "Move", exact: true });
  const secondRoot = secondDialog.getByRole("treeitem", { name: prefix.slice(1), exact: true });
  await secondRoot.focus();
  await page.keyboard.press("ArrowRight");
  const secondArchive = secondRoot.getByRole("treeitem", { name: "Archive", exact: true });
  await expect(secondArchive).toBeVisible();
  await secondArchive.focus();
  await page.keyboard.press("Enter");
  await expect(secondArchive).toHaveAttribute("aria-selected", "true");
  await expect(secondMove).toBeEnabled();
  await secondMove.click();
  await expect(secondDialog).toHaveCount(0);

  await page.reload();
  const finalRead = await request.get(`${api}/files`, { headers: authHeaders(), params: { path: `${archive}/${docName}` } });
  expect(finalRead.status()).toBe(200);
  const previousRead = await request.get(`${api}/files`, { headers: authHeaders(), params: { path: `${reading}/${docName}` } });
  expect(previousRead.status()).toBe(404);
});

test("A3: pastes 3x2 CJK+English TSV at A9 with reload and API readback, and shows localized errors inside viewport", async ({ page, request }) => {
  const created = await apiJSON(request, `${api}/tables`, "POST", {
    requestID: requestID(),
    path: `/A3-Paste-${requestID().slice(24)}.data`,
    name: "Clipboard",
    fields: [
      { name: "A", kind: "text", primary: true },
      { name: "B", kind: "text" },
      { name: "C", kind: "text" },
    ],
  });
  const tableID = created.items[0].nodeID as string;
  const table = await apiJSON(request, `${api}/tables/${tableID}`);
  const fields = Object.fromEntries(table.fields.map((field: { id: string; name: string }) => [field.name, field.id])) as Record<string, string>;
  const inserted = await apiJSON(request, `${api}/tables/${tableID}/rows`, "POST", {
    requestID: requestID(),
    rows: Array.from({ length: 12 }, (_, index) => ({
      [fields.A]: `A${index + 1}`,
      [fields.B]: `B${index + 1}`,
      [fields.C]: `C${index + 1}`,
    })),
  });
  const rowIDs = inserted.items.map((item: { rowID: string }) => item.rowID) as string[];

  await loginEnglish(page);
  await page.goto(`/workspace?nodeID=${tableID}&view=${table.defaultView.view.id}`);
  const grid = page.getByRole("grid", { name: "Clipboard" });
  const cell = (col: string, rowIndex: number) => grid.getByRole("gridcell", { name: `${col} · ${rowIDs[rowIndex]}`, exact: true });
  const cellValue = (col: string, rowIndex: number) => cell(col, rowIndex).locator("[data-cell-value]");
  await expect(cellValue("A", 8)).toHaveText("A9");

  const dispatchPaste = async (text: string) => {
    await page.evaluate(value => {
      const target = document.activeElement as HTMLElement | null;
      const dt = new DataTransfer();
      dt.setData("text/plain", value);
      target?.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
    }, text);
  };

  await cell("A", 8).click();
  await dispatchPaste("b2中文\tEnglish-α\n第二行\tvalue-2\nlast中文\tEN-3");
  await expect(cellValue("A", 8)).toHaveText("b2中文");
  await expect(cellValue("B", 8)).toHaveText("English-α");
  await expect(cellValue("A", 9)).toHaveText("第二行");
  await expect(cellValue("B", 9)).toHaveText("value-2");
  await expect(cellValue("A", 10)).toHaveText("last中文");
  await expect(cellValue("B", 10)).toHaveText("EN-3");
  await expect(cellValue("C", 8)).toHaveText("C9");
  await expect(cellValue("C", 9)).toHaveText("C10");
  await expect(cellValue("C", 10)).toHaveText("C11");
  await expect(cellValue("A", 7)).toHaveText("A8");
  await expect(cellValue("A", 11)).toHaveText("A12");

  await page.reload();
  await expect(cellValue("A", 8)).toHaveText("b2中文");
  await expect(cellValue("B", 10)).toHaveText("EN-3");
  const queried = await apiJSON(request, `${api}/tables/${tableID}/rows/query`, "POST", {
    view: table.defaultView.view.id,
    fields: [fields.A, fields.B, fields.C],
    limit: 50,
  });
  const byRow = new Map<string, Record<string, string>>(queried.items.map((item: { rowID: string; values: Record<string, string> }) => [item.rowID, item.values]));
  expect(byRow.get(rowIDs[8])).toEqual({ [fields.A]: "b2中文", [fields.B]: "English-α", [fields.C]: "C9" });
  expect(byRow.get(rowIDs[9])).toEqual({ [fields.A]: "第二行", [fields.B]: "value-2", [fields.C]: "C10" });
  expect(byRow.get(rowIDs[10])).toEqual({ [fields.A]: "last中文", [fields.B]: "EN-3", [fields.C]: "C11" });
  expect(byRow.get(rowIDs[11])).toEqual({ [fields.A]: "A12", [fields.B]: "B12", [fields.C]: "C12" });

  await cell("A", 8).click();
  await dispatchPaste(Array.from({ length: 114 }, (_, index) => `line-${index + 1}`).join("\n"));
  const alert = page.getByRole("alert").last();
  await expect(alert).toBeVisible();
  const alertText = await alert.innerText();
  expect(alertText).toContain("100");
  expect(alertText).toContain("114");
  expect(alertText).not.toMatch(/limit_exceeded/i);
  const alertBox = await alert.boundingBox();
  expect(alertBox).not.toBeNull();
  expect(alertBox!.x).toBeGreaterThanOrEqual(0);
  expect(alertBox!.x + alertBox!.width).toBeLessThanOrEqual(1440);
  expect(alertBox!.y + alertBox!.height).toBeLessThanOrEqual(900);
  await expect(cellValue("A", 8)).toHaveText("b2中文");

  await cell("A", 10).click();
  await dispatchPaste("x1\ty1\nx2\ty2\nx3\ty3");
  await expect(page.getByRole("alert").last()).toContainText("Paste into existing rows only.");
  const fitBox = await page.getByRole("alert").last().boundingBox();
  expect(fitBox).not.toBeNull();
  expect(fitBox!.x + fitBox!.width).toBeLessThanOrEqual(1440);
  await expect(cellValue("A", 10)).toHaveText("last中文");
  await expect(cellValue("A", 11)).toHaveText("A12");
});

test("A4: date, time and money cells follow live interface language switches regardless of browser locale", async ({ page, request }) => {
  const created = await apiJSON(request, `${api}/tables`, "POST", {
    requestID: requestID(),
    path: `/A4-Locale-${requestID().slice(24)}.data`,
    name: "Formats",
    fields: [
      { name: "Name", kind: "text", primary: true },
      { name: "Annual revenue", kind: "number", config: { format: "currency", currency: "CNY", decimals: 2 } },
      { name: "Signed date", kind: "date" },
      { name: "Next call", kind: "date", config: { withTime: true, timezone: "Asia/Shanghai" } },
    ],
  });
  const tableID = created.items[0].nodeID as string;
  const table = await apiJSON(request, `${api}/tables/${tableID}`);
  const fields = Object.fromEntries(table.fields.map((field: { id: string; name: string }) => [field.name, field.id])) as Record<string, string>;
  const inserted = await apiJSON(request, `${api}/tables/${tableID}/rows`, "POST", {
    requestID: requestID(),
    rows: [{
      [fields.Name]: "Acme",
      [fields["Annual revenue"]]: 10931.25,
      [fields["Signed date"]]: "2026-03-15",
      [fields["Next call"]]: "2026-01-01T00:15:00Z",
    }],
  });
  const rowID = inserted.items[0].rowID as string;

  await loginEnglish(page);
  await page.goto(`/workspace?nodeID=${tableID}&view=${table.defaultView.view.id}`);
  const grid = page.getByRole("grid", { name: "Formats" });
  const money = grid.getByRole("gridcell", { name: `Annual revenue · ${rowID}`, exact: true });
  const dateOnly = grid.getByRole("gridcell", { name: `Signed date · ${rowID}`, exact: true });
  const dateTime = grid.getByRole("gridcell", { name: `Next call · ${rowID}`, exact: true });
  await page.evaluate(() => { (window as unknown as Record<string, unknown>).__sameDocument = "a4"; });

  const enMoney = new Intl.NumberFormat("en-US", { style: "currency", currency: "CNY", minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(10931.25);
  const zhMoney = new Intl.NumberFormat("zh-CN", { style: "currency", currency: "CNY", minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(10931.25);
  await expect(money).toHaveText(enMoney);
  await expect(dateOnly).toHaveText("15 Mar 2026");
  await expect(dateTime).toHaveText("1 Jan 2026 08:15");

  await page.keyboard.press("ControlOrMeta+,");
  await expect(page).toHaveURL(/\/admin\/system$/);
  await page.getByRole("button", { name: "Change interface language", exact: true }).click();
  await page.getByRole("menuitemradio", { name: "简体中文", exact: true }).click();
  await expect(page.getByRole("menu")).toBeHidden();
  await page.keyboard.press("ControlOrMeta+,");
  expect(await page.evaluate(() => (window as unknown as Record<string, unknown>).__sameDocument)).toBe("a4");
  await expect(money).toHaveText(zhMoney);
  await expect(dateOnly).toHaveText("2026年3月15日");
  await expect(dateTime).toHaveText("2026年1月1日 08:15");

  await page.keyboard.press("ControlOrMeta+,");
  await page.getByRole("button", { name: "更改界面语言", exact: true }).click();
  await page.getByRole("menuitemradio", { name: "English", exact: true }).click();
  await expect(page.getByRole("menu")).toBeHidden();
  await page.keyboard.press("ControlOrMeta+,");
  expect(await page.evaluate(() => (window as unknown as Record<string, unknown>).__sameDocument)).toBe("a4");
  await expect(money).toHaveText(enMoney);
  await expect(dateOnly).toHaveText("15 Mar 2026");
  await expect(dateTime).toHaveText("1 Jan 2026 08:15");
});

test("A5: Add sort adds a second sort on a sorted view and persists after reload", async ({ page, request }) => {
  const prefix = `/A5-${requestID().slice(24)}`;
  const seeded = await seedLargeTable(request, prefix);
  await loginEnglish(page);
  await page.goto(`/workspace?nodeID=${seeded.tableID}&view=${seeded.sortedViewID}`);
  await expect(page.getByRole("img", { name: "Annual revenue · Descending", exact: true })).toBeVisible();

  await page.getByRole("button", { name: "Sort", exact: true }).click();
  const addSort = page.getByRole("combobox", { name: "Add sort", exact: true });
  await expect(addSort).toBeEnabled();
  await addSort.selectOption({ label: "Name" });
  await expect(page.getByRole("img", { name: "Name · Ascending", exact: true })).toBeVisible();

  await page.reload();
  await expect(page.getByRole("img", { name: "Annual revenue · Descending", exact: true })).toBeVisible();
  await expect(page.getByRole("img", { name: "Name · Ascending", exact: true })).toBeVisible();
  const view = await apiJSON(request, `${api}/tables/${seeded.tableID}/views/${seeded.sortedViewID}`);
  expect(view.view.sort.map((entry: { field: string; desc?: boolean }) => ({ field: entry.field, desc: Boolean(entry.desc) }))).toEqual([
    { field: seeded.fields["Annual revenue"], desc: true },
    { field: seeded.fields.Name, desc: false },
  ]);
});
