import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { formatMessage } from "../src/locales/format-message";
import { workspaceEnglish as labels } from "../src/locales/workspace";
import { ADMIN_KEY, apiJSON, loginAsAdmin } from "./helpers";
import { requestID } from "./request-id";

test.use({ locale: "en-US", reducedMotion: "reduce" });

type WorkspaceFixture = {
  root: string;
  projects: string;
  notes: string;
  archive: string;
  handbookPath: string;
  draftNotePath: string;
  searchNeedle: string;
  peopleTableID: string;
  tasksTableID: string;
  tasksViewID: string;
  highPriorityOptionID: string;
  taskFields: Record<string, string>;
  taskRows: string[];
};

async function seedWorkspace(request: APIRequestContext): Promise<WorkspaceFixture> {
  const suffix = requestID().slice(-8);
  const root = `/Journey03-${suffix}`;
  const projects = `${root}/Projects`;
  const notes = `${root}/Notes`;
  const archive = `${root}/Archive`;
  const handbookPath = `${projects}/Design handbook.md`;
  const draftNotePath = `${notes}/Draft note.md`;
  const searchNeedle = `uniqueBodyNeedle${suffix}`;

  const patchRes = await request.post("/api/v1/workspace/files/apply-patch", {
    headers: { Authorization: `Bearer ${ADMIN_KEY}`, "Content-Type": "text/plain" },
    data: [
      "*** Begin Patch",
      `*** Request ID: ${requestID()}`,
      "*** Atomic: patch",
      `*** Add Directory: ${root}`,
      `*** Add Directory: ${projects}`,
      `*** Add Directory: ${notes}`,
      `*** Add Directory: ${archive}`,
      `*** Add File: ${draftNotePath}`,
      `+First draft body with ${searchNeedle}`,
      `*** Add File: ${handbookPath}`,
      "+Design guidelines for the workspace journey.",
      "*** End Patch",
      "",
    ].join("\n"),
  });
  const patchBody = (await patchRes.json()) as { data: { status: string } };
  expect(patchRes.ok(), JSON.stringify(patchBody)).toBe(true);
  expect(patchBody.data.status).toBe("committed");

  const peopleReceipt = await apiJSON<{ status: string; items: Array<{ nodeID: string }> }>(request, "workspace/tables", {
    method: "POST",
    data: {
      requestID: requestID(),
      path: `${projects}/People.data`,
      name: "People",
      fields: [{ name: "Name", kind: "text", primary: true }],
    },
  });
  expect(peopleReceipt.status).toBe("committed");
  const peopleTableID = peopleReceipt.items[0].nodeID;

  const tasksReceipt = await apiJSON<{ status: string; items: Array<{ nodeID: string }> }>(request, "workspace/tables", {
    method: "POST",
    data: {
      requestID: requestID(),
      path: `${projects}/Tasks.data`,
      name: "Tasks",
      fields: [
        { name: "Name", kind: "text", primary: true },
        {
          name: "Priority",
          kind: "select",
          config: {
            options: [
              { name: "High", color: "red" },
              { name: "Low", color: "blue" },
            ],
          },
        },
        { name: "Estimate", kind: "number" },
        { name: "Assignee", kind: "relation", config: { table: peopleTableID } },
      ],
    },
  });
  expect(tasksReceipt.status).toBe("committed");
  const tasksTableID = tasksReceipt.items[0].nodeID;

  const tasksDef = await apiJSON<{
    defaultView: { view: { id: string } };
    fields: Array<{ id: string; name: string; config?: { options?: Array<{ id: string; name: string }> } }>;
  }>(request, `workspace/tables/${tasksTableID}`);

  const taskFields = Object.fromEntries(tasksDef.fields.map(field => [field.name, field.id]));
  const priorityOptions = tasksDef.fields.find(field => field.name === "Priority")!.config!.options!;
  const optionID = (name: string) => priorityOptions.find(opt => opt.name === name)!.id;

  const inserted = await apiJSON<{ status: string; items: Array<{ rowID: string }> }>(
    request,
    `workspace/tables/${tasksTableID}/rows`,
    {
      method: "POST",
      data: {
        requestID: requestID(),
        rows: [
          { [taskFields.Name]: "Alpha Spec", [taskFields.Priority]: optionID("High"), [taskFields.Estimate]: 12 },
          { [taskFields.Name]: "Beta Polish", [taskFields.Priority]: optionID("High"), [taskFields.Estimate]: 30 },
          { [taskFields.Name]: "Gamma Fix", [taskFields.Priority]: optionID("Low"), [taskFields.Estimate]: 5 },
        ],
      },
    },
  );
  expect(inserted.status).toBe("committed");

  return {
    root,
    projects,
    notes,
    archive,
    handbookPath,
    draftNotePath,
    searchNeedle,
    peopleTableID,
    tasksTableID,
    tasksViewID: tasksDef.defaultView.view.id,
    highPriorityOptionID: optionID("High"),
    taskFields,
    taskRows: inserted.items.map(item => item.rowID),
  };
}

async function addSelectFilter(page: Page, property: string, value: string): Promise<void> {
  await page.getByRole("button", { name: "Filter", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Filter", exact: true });
  await dialog.getByRole("button", { name: "Field", exact: true }).click();
  await page.getByRole("menuitemradio", { name: property, exact: true }).click();

  await dialog.getByRole("button", { name: "Operator", exact: true }).click();
  await page.getByRole("menuitemradio", { name: "Is", exact: true }).click();

  await dialog.getByLabel("Value", { exact: true }).click();
  await page.getByRole("listbox", { name: property }).getByRole("option", { name: value, exact: true }).click();
  await expect(dialog.locator("[data-filter-rule-row]")).toContainText(value);
  await dialog.getByRole("button", { name: "Close", exact: true }).click();
  await expect(page.getByRole("button", { name: "Filter", exact: true }).locator("[data-filter-active-count]")).toHaveText("1");
}

test("manages Library items with create, list rename, drag-move, relation delete block, and delete 404", async ({ page, request }) => {
  const fixture = await seedWorkspace(request);
  await loginAsAdmin(page);
  const readFile = (path: string) => request.get("/api/v1/workspace/files", {
    headers: { Authorization: `Bearer ${ADMIN_KEY}` },
    params: { path },
  });

  await page.goto(`/workspace?${new URLSearchParams({ path: fixture.projects })}`);
  await page.getByRole("button", { name: labels.New, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.Document, exact: true }).click();
  const titleBtn = page.locator("[data-doc-page-title]");
  await expect(titleBtn).toBeVisible();
  await titleBtn.click();
  const titleInput = page.getByRole("textbox", { name: labels.Name, exact: true });
  await titleInput.fill("Kickoff");
  await titleInput.press("Enter");
  await expect(titleBtn).toHaveText("Kickoff");
  expect((await (await readFile(`${fixture.projects}/Kickoff`)).json()).data.path).toBe(`${fixture.projects}/Kickoff`);

  await page.goto(`/workspace?${new URLSearchParams({ path: fixture.notes })}`);
  const initialDraftRow = page.locator("tr[data-library-list-row]").filter({ hasText: "Draft note" });
  await expect(initialDraftRow).toBeVisible();
  const draftNodeID = await initialDraftRow.getAttribute("data-library-list-row");
  expect(draftNodeID).toBeTruthy();
  const draftRow = page.locator(`tr[data-library-list-row="${draftNodeID}"]`);
  await draftRow.hover();
  await draftRow.getByRole("button", { name: `${labels.Actions} Draft note`, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.Rename, exact: true }).click();
  const renameInput = draftRow.getByRole("textbox", { name: labels.Name, exact: true });
  await expect(renameInput).toBeFocused();
  await renameInput.fill("Plan");
  await renameInput.press("Enter");
  await expect(draftRow.getByRole("button", { name: "Plan", exact: true })).toBeVisible();
  expect((await (await readFile(`${fixture.notes}/Plan`)).json()).data.path).toBe(`${fixture.notes}/Plan`);

  await page.goto(`/workspace?${new URLSearchParams({ path: fixture.projects })}`);
  const rail = page.locator("[data-library-pinned-folders]");
  const rootRailBtn = rail.getByRole("button", { name: fixture.root.slice(1), exact: true });
  await expect(rootRailBtn).toBeVisible();
  if ((await rootRailBtn.getAttribute("aria-expanded")) !== "true") {
    await rootRailBtn.click();
  }
  await page.goto(`/workspace?${new URLSearchParams({ path: fixture.projects })}`);
  const archiveRailBtn = rail.getByRole("button", { name: "Archive", exact: true });
  await expect(archiveRailBtn).toBeVisible();
  const tasksRow = page.locator("tr[data-library-list-row]").filter({ hasText: "Tasks" });
  await tasksRow.dragTo(archiveRailBtn);
  await expect(tasksRow).toHaveCount(0);
  expect((await (await readFile(`${fixture.archive}/Tasks.data`)).json()).data.path).toBe(`${fixture.archive}/Tasks.data`);

  const writes: string[] = [];
  page.on("request", req => {
    const url = new URL(req.url());
    if (url.pathname.startsWith("/api/v1/workspace") && req.method() === "DELETE" && url.searchParams.get("preview") !== "true") {
      writes.push(`${req.method()} ${url.pathname}`);
    }
  });

  const peopleRow = page.locator("tr[data-library-list-row]").filter({ hasText: "People" });
  await peopleRow.hover();
  await peopleRow.getByRole("button", { name: `${labels.Actions} People`, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.DeleteEllipsis }).click();
  const blockedDialog = page.getByRole("dialog", { name: formatMessage(labels.DeleteItemTitle, { name: "People" }) });
  await expect(
    blockedDialog.getByText(
      formatMessage(labels.CannotDeleteLinked, { name: "People", reference: "Tasks › Assignee" }),
      { exact: false },
    ),
  ).toBeVisible();
  await expect(blockedDialog.getByRole("button", { name: labels.DeleteTable })).toHaveCount(0);
  expect(writes).toHaveLength(0);
  await blockedDialog.getByRole("button", { name: labels.Cancel }).click();
  await expect(blockedDialog).toBeHidden();

  await page.locator("tr[data-library-list-row]").getByRole("button", { name: "Design handbook", exact: true }).click();
  await expect(page.locator("[data-doc-page-title]")).toHaveText("Design handbook");
  await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.DeleteEllipsis }).click();
  const deleteDialog = page.getByRole("dialog", { name: formatMessage(labels.DeleteItemTitle, { name: "Design handbook" }) });
  await deleteDialog.getByRole("button", { name: labels.DeleteDocument }).click();
  await expect(deleteDialog).toBeHidden();
  expect((await readFile(fixture.handbookPath)).status()).toBe(404);
  await expect(page.getByText(labels.ThisPageDeleted)).toBeVisible();
});

test("edits a Milkdown document, toggles Markdown source, persists across reload, and uploads a real file", async ({ page, request }) => {
  const fixture = await seedWorkspace(request);
  await loginAsAdmin(page);

  await page.goto(`/workspace?${new URLSearchParams({ path: fixture.handbookPath })}`);
  const editor = page.locator('[contenteditable="true"]');
  await expect(editor).toBeVisible();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();

  await editor.locator("p").first().click();
  await page.keyboard.press("End");
  await page.keyboard.type(" Persisted visual edit.");
  await expect(page.locator('[aria-live="polite"]').first()).toHaveText("Saved", { timeout: 10000 });

  await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.ViewMarkdownSource, exact: true }).click();
  await expect(page.getByRole("textbox", { name: "Document", exact: true })).toHaveValue(/Persisted visual edit\./);

  await page.getByRole("button", { name: labels.ShellPageActions, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.VisualEditor, exact: true }).click();
  await expect(editor).toContainText("Persisted visual edit.");

  await page.reload();
  await expect(page.locator('[contenteditable="true"]')).toContainText("Persisted visual edit.");

  await page.goto("/uploads");
  const uploadResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/fileaction/upload" && res.request().method() === "POST",
  );
  await page.locator("#file-upload").setInputFiles({
    name: "journey-upload.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("Synthetic upload content for journey 03.\n", "utf8"),
  });
  expect((await uploadResponse).ok()).toBe(true);
  await expect(page.getByText("journey-upload.txt")).toBeVisible();

  await page.reload();
  await expect(page.getByText("journey-upload.txt")).toBeVisible();
});

test("supports multi-view table row CRUD, duplicate, peek-to-full-page, select filter, and numeric sort across reload", async ({ page, request }) => {
  const fixture = await seedWorkspace(request);
  await loginAsAdmin(page);
  const rowsEndpoint = `/api/v1/workspace/tables/${fixture.tasksTableID}/rows`;

  await page.goto(`/workspace?nodeID=${fixture.tasksTableID}&view=${fixture.tasksViewID}`);
  const grid = page.getByRole("grid", { name: "Tasks" });
  await expect(grid).toBeVisible();

  const insertResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === rowsEndpoint && res.request().method() === "POST",
  );
  await page.getByRole("button", { name: labels.NewRow, exact: true }).click();
  const insertBody = (await (await insertResponse).json()) as { data: { status: string; items: Array<{ rowID: string }> } };
  expect(insertBody.data.status).toBe("committed");
  const addedRowID = insertBody.data.items[0].rowID;

  const newNameCell = page.getByRole("gridcell", { name: `Name · ${addedRowID}`, exact: true });
  await expect(newNameCell).toBeVisible();
  await page.keyboard.press("Escape");
  await newNameCell.dblclick();
  const nameEditor = page.getByRole("textbox", { name: "Name", exact: true });
  await expect(nameEditor).toBeVisible();
  const editNameSave = page.waitForResponse(
    res => new URL(res.url()).pathname === rowsEndpoint && res.request().method() === "PATCH",
  );
  await nameEditor.fill("Delta Launch");
  await nameEditor.press("Enter");
  const editReceipt = (await (await editNameSave).json()) as { data: { status: string } };
  expect(editReceipt.data.status).toBe("committed");
  await expect(newNameCell).toContainText("Delta Launch");

  const existingCell = page.getByRole("gridcell", { name: `Name · ${fixture.taskRows[0]}`, exact: true });
  await existingCell.dblclick();
  const existingEditor = page.getByRole("textbox", { name: "Name", exact: true });
  const existingSave = page.waitForResponse(
    res => new URL(res.url()).pathname === rowsEndpoint && res.request().method() === "PATCH",
  );
  await existingEditor.press("ControlOrMeta+a");
  await existingEditor.fill("Alpha Spec Revised");
  await existingEditor.press("Enter");
  expect(((await (await existingSave).json()) as { data: { status: string } }).data.status).toBe("committed");
  await expect(existingCell).toContainText("Alpha Spec Revised");

  const estimateCell = page.getByRole("gridcell", { name: `Estimate · ${fixture.taskRows[0]}`, exact: true });
  await estimateCell.dblclick();
  const estimateEditor = page.getByRole("textbox", { name: "Estimate", exact: true });
  const estimateSave = page.waitForResponse(
    res => new URL(res.url()).pathname === rowsEndpoint && res.request().method() === "PATCH",
  );
  await estimateEditor.press("ControlOrMeta+a");
  await estimateEditor.fill("9");
  await estimateEditor.press("Enter");
  expect(((await (await estimateSave).json()) as { data: { status: string } }).data.status).toBe("committed");
  await expect(estimateCell).toContainText("9");

  await page.reload();
  await expect(grid).toBeVisible();
  await expect(page.getByRole("gridcell", { name: `Name · ${addedRowID}`, exact: true })).toContainText("Delta Launch");
  await expect(page.getByRole("gridcell", { name: `Name · ${fixture.taskRows[0]}`, exact: true })).toContainText("Alpha Spec Revised");
  await expect(page.getByRole("gridcell", { name: `Estimate · ${fixture.taskRows[0]}`, exact: true })).toContainText("9");

  const dupResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === rowsEndpoint && res.request().method() === "POST",
  );
  await page.getByRole("button", { name: `${labels.RowMenu} ${fixture.taskRows[0]}`, exact: true }).click();
  await page.getByRole("menuitem", { name: labels.Duplicate, exact: true }).click();
  const dupBody = (await (await dupResponse).json()) as { data: { status: string; items: Array<{ rowID: string }> } };
  expect(dupBody.data.status).toBe("committed");
  const duplicatedRowID = dupBody.data.items[0]?.rowID ?? "";
  expect(duplicatedRowID).toBeTruthy();
  expect(duplicatedRowID).not.toBe(fixture.taskRows[0]);

  await expect(page.getByRole("gridcell", { name: `Name · ${duplicatedRowID}`, exact: true })).toContainText("Alpha Spec Revised");
  await expect(page.getByRole("gridcell", { name: `Priority · ${duplicatedRowID}`, exact: true })).toContainText("High");
  await expect(page.getByRole("gridcell", { name: `Estimate · ${duplicatedRowID}`, exact: true })).toContainText("9");

  const queriedRows = await apiJSON<{ items: Array<{ rowID: string; values: Record<string, unknown> }> }>(
    request,
    `workspace/tables/${fixture.tasksTableID}/rows/query`,
    {
      method: "POST",
      data: { fields: [fixture.taskFields.Name, fixture.taskFields.Priority, fixture.taskFields.Estimate] },
    },
  );
  const duplicatedRow = queriedRows.items.find(item => item.rowID === duplicatedRowID);
  expect(duplicatedRow?.values).toEqual({
    [fixture.taskFields.Name]: "Alpha Spec Revised",
    [fixture.taskFields.Priority]: fixture.highPriorityOptionID,
    [fixture.taskFields.Estimate]: 9,
  });

  await page.getByRole("button", { name: `${labels.RowMenu} ${duplicatedRowID}`, exact: true }).click();
  await page.getByRole("menuitem", { name: "Row details", exact: true }).click();
  const peek = page.getByRole("region", { name: labels.Details, exact: true });
  await expect(peek).toBeVisible();
  await peek.getByRole("button", { name: labels.FullPage, exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`[?&]row=${duplicatedRowID}(?:&|$)`));
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Alpha Spec Revised");

  await page.getByRole("navigation", { name: "Breadcrumb" }).getByRole("button", { name: /^Tasks(\.data)?$/ }).click();
  await expect(grid).toBeVisible();

  await page.getByRole("button", { name: "New view", exact: true }).click();
  await page.getByRole("menuitem", { name: labels.NewTableView, exact: true }).click();
  const viewRename = page.locator('input[aria-label="Rename view"]');
  await expect(viewRename).toBeVisible();
  await viewRename.press("ControlOrMeta+a");
  await viewRename.fill("High Priority");
  await viewRename.press("Enter");
  const highPriorityTab = page.getByRole("tab", { name: "High Priority", exact: true });
  await expect(highPriorityTab).toHaveAttribute("aria-selected", "true");

  await addSelectFilter(page, "Priority", "High");
  await expect(grid.getByRole("gridcell", { name: `Name · ${fixture.taskRows[0]}`, exact: true })).toContainText("Alpha Spec Revised");
  await expect(grid.getByRole("gridcell", { name: `Name · ${duplicatedRowID}`, exact: true })).toContainText("Alpha Spec Revised");
  await expect(grid.getByRole("gridcell", { name: `Name · ${fixture.taskRows[1]}`, exact: true })).toContainText("Beta Polish");
  await expect(grid.getByText("Gamma Fix", { exact: true })).toHaveCount(0);
  await expect(grid.getByText("Delta Launch", { exact: true })).toHaveCount(0);

  await page.getByRole("button", { name: "Sort", exact: true }).click();
  const sortPicker = page.getByRole("combobox", { name: "Add sort" });
  await sortPicker.click();
  await page.getByRole("option", { name: "Estimate", exact: true }).click();
  await page.getByRole("button", { name: "9 → 1", exact: true }).click();
  await page.keyboard.press("Escape");

  const visibleNames = async () => grid.getByRole("gridcell", { name: /^Name · / }).locator("[data-cell-value]").allTextContents();
  const visibleEstimates = async () => grid.getByRole("gridcell", { name: /^Estimate · / }).locator("[data-cell-value]").allTextContents();
  const assertHighPrioritySortedView = async () => {
    await expect(grid.getByRole("gridcell", { name: /^Name · / })).toHaveCount(3);
    await expect.poll(visibleNames).toEqual(["Beta Polish", "Alpha Spec Revised", "Alpha Spec Revised"]);
    await expect.poll(visibleEstimates).toEqual(["30", "9", "9"]);
    await expect(grid.getByRole("gridcell", { name: `Name · ${fixture.taskRows[0]}`, exact: true })).toContainText("Alpha Spec Revised");
    await expect(grid.getByRole("gridcell", { name: `Name · ${duplicatedRowID}`, exact: true })).toContainText("Alpha Spec Revised");
    await expect(grid.getByText("Gamma Fix", { exact: true })).toHaveCount(0);
    await expect(grid.getByText("Delta Launch", { exact: true })).toHaveCount(0);
  };

  await assertHighPrioritySortedView();

  await page.reload();
  await expect(page.getByRole("tab", { name: "High Priority", exact: true })).toHaveAttribute("aria-selected", "true");
  await expect(grid).toBeVisible();
  await assertHighPrioritySortedView();
});

test("supports Library full-text search and blocks browser Back on an unsaved table-cell draft", async ({ page, request }) => {
  const fixture = await seedWorkspace(request);
  await loginAsAdmin(page);

  const searchResponse = page.waitForResponse(
    res => new URL(res.url()).pathname === "/api/v1/workspace/search" && res.request().method() === "POST",
  );
  await page.goto(`/workspace?search=${encodeURIComponent(fixture.searchNeedle)}`);
  expect((await searchResponse).ok()).toBe(true);
  await expect(page.getByRole("article").filter({ hasText: "Draft note" })).toBeVisible();

  await page.goto("/workspace");
  await page.locator("tr[data-library-list-row]").getByRole("button", { name: fixture.root.slice(1), exact: true }).click();
  await page.locator("tr[data-library-list-row]").getByRole("button", { name: "Projects", exact: true }).click();
  await expect(page.locator("tr[data-library-list-row]").getByRole("button", { name: "Tasks", exact: true })).toBeVisible();
  const projectsURL = page.url();
  await page.locator("tr[data-library-list-row]").getByRole("button", { name: "Tasks", exact: true }).click();
  await expect(page.getByRole("grid", { name: "Tasks" })).toBeVisible();

  const firstCell = page.getByRole("gridcell", { name: /^Name · / }).first();
  await firstCell.dblclick();
  const cellEditor = page.getByRole("textbox", { name: "Name", exact: true });
  await cellEditor.press("ControlOrMeta+a");
  await cellEditor.fill("unsaved navigation draft");
  await expect(cellEditor).toHaveValue("unsaved navigation draft");

  await page.goBack();
  const leaveDialog = page.getByRole("alertdialog");
  await expect(leaveDialog).toBeVisible();
  await leaveDialog.getByRole("button", { name: labels.KeepEditing, exact: true }).click();
  await expect(leaveDialog).toHaveCount(0);
  await expect(cellEditor).toHaveValue("unsaved navigation draft");

  await page.goBack();
  await expect(leaveDialog).toBeVisible();
  await leaveDialog.getByRole("button", { name: labels.Discard, exact: true }).click();
  await expect(page).toHaveURL(projectsURL);
  await expect(page.getByRole("grid", { name: "Tasks" })).toHaveCount(0);
});
