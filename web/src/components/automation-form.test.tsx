// @vitest-environment jsdom
import { automationsText } from "@/locales/automations";
import { mcpText } from "@/locales/mcp";
import { operationsControlsText } from "@/locales/operations-controls";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, isInaccessible, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, afterAll, afterEach, beforeAll, expect, it, vi } from "vitest";
import { client, type Automation } from "@/lib/api";
import { setPromptEditorText } from "@/test/prompt-editor";
import { AutomationForm } from "./automation-form";

beforeEach(() => chooseLocale("zh-Hans"));

beforeAll(() => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  });
  Element.prototype.scrollIntoView = vi.fn();
});

afterAll(() => {
  vi.unstubAllGlobals();
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
const page = (items: unknown[]) => ok({ items, pagination: {} });

const fixtureFunction = { name: "local.fixture.run", description: "Run fixture", inputSchema: { type: "object" } };
const fixturePackage = { name: "local.fixture", description: "Fictional methods", enabled: true, version: "1", documents: [], tools: [fixtureFunction] };

it("uses the imperative English label for a new automation", () => {
  chooseLocale("en");
  expect(automationsText.createRuleSubmit).toBe("Create rule");
});

function mockApi(plugins: () => unknown = () => ok({ items: [fixturePackage] })) {
  return vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/plugins") return plugins();
    if (path === "/api/v1/channels")
      return page([{ id: "ch_ext", type: "morning-cli", name: "工作通知渠道", online: false }]);
    return ok({});
  }) as never);
}

/** taskFixture is the subset of AutomationResp the form reads; the API types are the contract, not the test. */
function taskFixture(overrides: Record<string, unknown>): Automation {
  return {
    id: "tsk_1",
    name: "每日整理",
    trigger: "message",
    enabled: true,
    sessionRules: [],
    action: { kind: "tool", tool: "local.fixture.run", input: {}, arguments: {} },
    senders: { allow: [], deny: [] },
    permissionMode: "standard",
    messageFilters: [],
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    subject: "local_admin",
    scheduleError: "",
    everySeconds: 0,
    cron: "",
    events: [],
    ...overrides,
  } as unknown as Automation;
}

function renderForm(task: Automation, onSubmit: (body: unknown) => Promise<unknown>, query = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  if (!query.getQueryData(["me"])) query.setQueryData(["me"], { kind: "apikey", admin: true });
  return render(
    <QueryClientProvider client={query}>
      <AutomationForm task={task} onSubmit={onSubmit} />
    </QueryClientProvider>,
  );
}

/** renderCreate mounts the create form, which defaults to function+manual when no overrides are passed. */
function renderCreate(onSubmit: (body: unknown) => Promise<unknown>) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  return render(
    <QueryClientProvider client={query}>
      <AutomationForm onSubmit={onSubmit} />
    </QueryClientProvider>,
  );
}

/** optionValues lists a select's offered values; the first option is the empty placeholder. */
const optionValues = (label: string | RegExp) => within(screen.getByRole("combobox", { name: label })).getAllByRole("option").map((option) => (option as HTMLOptionElement).value);

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("keeps an unavailable Channel rule visible without offering it as a new choice", async () => {
  mockApi();
  const onSubmit = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "message", sessionRules: [{ channelID: "ch_missing", sessionIDs: [] }] }), onSubmit);
  await waitFor(() => expect(optionValues(automationsText.channel)).toEqual(["", "ch_ext", "ch_missing"]));
  const builtin = (screen.getByLabelText(automationsText.channel) as HTMLSelectElement).options[2];
  expect(builtin.disabled).toBe(true);
  expect(builtin.textContent).toBe(`ch_missing${automationsText.unavailable}`);
  const saveBtn = screen.getByRole("button", { name: automationsText.save }) as HTMLButtonElement;
  expect(saveBtn.disabled).toBe(true);
  fireEvent.click(saveBtn);
  expect(onSubmit).not.toHaveBeenCalled();
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "保留原通道名" } });
  expect(saveBtn.disabled).toBe(false);
  fireEvent.click(saveBtn);
  await waitFor(() => expect(onSubmit).toHaveBeenCalledWith({ name: "保留原通道名" }));
});

it("accepts external chat as a message trigger source", async () => {
  mockApi();
  const onSubmit = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "message", sessionRules: [{ channelID: "ch_ext", sessionIDs: [] }] }), onSubmit);
  await waitFor(() => expect(optionValues(automationsText.channel)).toEqual(["", "ch_ext"]));
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "外部渠道整理" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(onSubmit).toHaveBeenCalledWith({ name: "外部渠道整理" }));
  expect(screen.queryByRole("alert")).toBeNull();
});

it("creates an explicit installed action with typed workspace paths only when function declares parameters", async () => {
  const boundFn = {
    name: "local.fixture.bound",
    description: "Bound fixture",
    parameters: { file: "file", outputDir: "outputDir", table: "table" },
    inputSchema: { type: "object" },
  };
  mockApi(() => ok({ items: [{ ...fixturePackage, tools: [fixtureFunction, boundFn] }] }));
  const submit = vi.fn(async (_body: unknown) => undefined);
  renderCreate(submit);
  await screen.findByRole("option", { name: /Bound fixture/ });

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.run" } });
  expect(screen.queryByLabelText(automationsText.fileArgument)).toBeNull();
  expect(screen.queryByLabelText(automationsText.outputFolderArgument)).toBeNull();
  expect(screen.queryByLabelText(automationsText.tableArgument)).toBeNull();

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "Workspace action" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.bound" } });
  fireEvent.change(screen.getByLabelText(automationsText.fileArgument), { target: { value: "/data/report.md" } });
  fireEvent.change(screen.getByLabelText(automationsText.outputFolderArgument), { target: { value: "/data/reports" } });
  fireEvent.change(screen.getByLabelText(automationsText.tableArgument), { target: { value: "/data/items.data" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  const body = submit.mock.calls[0][0] as Record<string, unknown>;
  expect(body.action).toEqual({
    kind: "tool",
    tool: "local.fixture.bound",
    input: {},
    arguments: { file: { path: "/data/report.md" }, outputDir: { path: "/data/reports" }, table: { path: "/data/items.data" } },
  });
  expect(body.name).toBe("Workspace action");
});

it("changes self policy on one binding without changing other sources or Entity selection", async () => {
  mockApi();
  const submit = vi.fn(async (_body: unknown) => undefined);
  const aliceURI = "morning://channels/ch_ext/contacts/alice";
  const bobURI = "morning://channels/ch_ext/contacts/bob";
  renderForm(
    taskFixture({
      sessionRules: [{ channelID: "ch_ext", sessionIDs: ["X"] }, { channelID: "ch_ext", sessionIDs: ["Y"] }],
      senders: { allow: [aliceURI, bobURI], deny: [bobURI] },
    }),
    submit,
  );
  fireEvent.change(screen.getAllByLabelText(automationsText.ownMessages)[0], { target: { value: "only" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit).toHaveBeenCalledWith({
    sessionRules: [{ channelID: "ch_ext", sessionIDs: ["X"], self: "only" }, { channelID: "ch_ext", sessionIDs: ["Y"] }],
  });
});

it("renames an installed-function Automation without rewriting its action or accepted bindings", async () => {
  mockApi();
  const submit = vi.fn(async (_body: unknown) => undefined);
  const action = {
    kind: "tool" as const,
    tool: "local.todo.add",
    input: { text: "keep", table: { ref: { nodeID: "wsn_deleted", admissionPath: "/topic/demo/local.todo/items.data" } } },
    arguments: { file: { ref: { nodeID: "wsn_file", admissionPath: "/data/input.md" } } },
  };
  renderForm(taskFixture({ trigger: "manual", action }), submit);
  expect(screen.queryByLabelText("回复方式")).toBeNull();
  expect((screen.getByLabelText(new RegExp(automationsText.installedFunctions)) as HTMLInputElement).value).toBe(action.tool);
  expect((screen.getByLabelText(new RegExp(automationsText.installedFunctions)) as HTMLSelectElement).disabled).toBe(true);
  expect(screen.queryByLabelText(automationsText.fileArgument)).toBeNull();
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "Renamed installed action" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit).toHaveBeenCalledWith({ name: "Renamed installed action" });
  expect(submit.mock.calls[0][0]).not.toHaveProperty("action");
  expect(submit.mock.calls[0][0]).not.toHaveProperty("reply");
});

it("requires a function name and object input, then focuses a save rejection without blaming the function", async () => {
  mockApi();
  const submit = vi.fn(async (_body: unknown) => {
    throw new Error("Function is not installed");
  });
  renderCreate(submit);
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "Explicit action" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect(isInaccessible(await screen.findByText(automationsText.chooseAnAvailableFunction))).toBe(false);
  expect(submit).not.toHaveBeenCalled();
  await screen.findByRole("option", { name: /Run fixture/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.run" } });
  fireEvent.change(screen.getByLabelText(automationsText.functionInputJsonObject), { target: { value: "[]" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect(submit).not.toHaveBeenCalled();
  fireEvent.change(screen.getByLabelText(automationsText.functionInputJsonObject), { target: { value: '{"note":"fictional"}' } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  const rejection = await screen.findByText("Function is not installed");
  expect(isInaccessible(rejection)).toBe(false);
  await waitFor(() => expect(document.activeElement).toBe(rejection));
  expect(submit).toHaveBeenCalledWith(expect.objectContaining({ action: { kind: "tool", tool: "local.fixture.run", input: { note: "fictional" } } }));
  expect(screen.getByLabelText(new RegExp(automationsText.installedFunctions)).hasAttribute("aria-invalid")).toBe(false);
});

it("focuses invalid fields in reading order and reopens Advanced for invalid recentMessages", async () => {
  mockApi(() => ok({ items: [{ ...fixturePackage, tools: [{ ...fixtureFunction, inputSchema: { type: "object", required: ["message"], properties: { message: { type: "string" } } } }] }] }));
  const submit = vi.fn(async () => undefined);
  renderCreate(submit);
  await screen.findByRole("option", { name: /Run fixture/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: fixtureFunction.name } });
  fireEvent.click(screen.getByRole("radio", { name: /收到消息/ }));
  const advanced = screen.getByText(shared.advancedSettings);
  fireEvent.click(advanced);
  const recentMessages = screen.getByLabelText(automationsText.recentMessagesLabel);
  fireEvent.change(recentMessages, { target: { value: "-1" } });
  fireEvent.click(advanced);
  const save = screen.getByRole("button", { name: automationsText.save });
  const name = screen.getByRole("textbox", { name: automationsText.name });
  const message = screen.getByRole("textbox", { name: "message" });
  fireEvent.click(save);
  await waitFor(() => expect(document.activeElement).toBe(name));
  fireEvent.change(name, { target: { value: "Review" } });
  fireEvent.click(save);
  const scope = within(screen.getByRole("group", { name: automationsText.watchedSessionsLabel }));
  await waitFor(() => expect(document.activeElement).toBe(scope.getByRole("button", { name: automationsText.addAccount })));
  expect(scope.getByRole("alert").textContent).toBe(automationsText.chooseAtLeastOneChannel);
  fireEvent.click(scope.getByRole("button", { name: automationsText.addAccount }));
  fireEvent.change(scope.getByLabelText(automationsText.channel), { target: { value: "ch_ext" } });
  fireEvent.click(save);
  await waitFor(() => expect(document.activeElement).toBe(message));
  const messageError = screen.getByText(automationsText.thisFieldIsRequired);
  expect(isInaccessible(messageError)).toBe(false);
  expect(document.getElementById(message.getAttribute("aria-describedby")!)).toBe(messageError);
  fireEvent.change(message, { target: { value: "Follow up" } });
  fireEvent.click(save);
  await waitFor(() => expect(document.activeElement).toBe(recentMessages));
  expect(screen.getByRole("spinbutton", { name: automationsText.recentMessagesLabel })).toBe(recentMessages);
  expect(isInaccessible(screen.getByText(automationsText.errRecentMessagesInvalid))).toBe(false);
  expect(submit).not.toHaveBeenCalled();
  fireEvent.change(recentMessages, { target: { value: "5" } });
  fireEvent.click(save);
  await waitFor(() => expect(submit).toHaveBeenCalledWith(expect.objectContaining({ recentMessages: 5 })));
});

it("focuses an edit input's own error when its required object has no rendered control", async () => {
  const inputSchema = {
    type: "object",
    required: ["message", "metadata"],
    properties: {
      message: { type: "string" },
      metadata: { type: "object", properties: {} },
    },
  };
  mockApi(() => ok({ items: [{ ...fixturePackage, tools: [{ ...fixtureFunction, inputSchema }] }] }));
  const save = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "manual", action: { kind: "tool", tool: fixtureFunction.name, input: { message: "Saved" } } }), save);
  fireEvent.change(await screen.findByRole("textbox", { name: "message" }), { target: { value: "Edited" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  const error = screen.getByText(automationsText.thisFieldIsRequired);
  expect(isInaccessible(error)).toBe(false);
  await waitFor(() => expect(document.activeElement).toBe(error));
  expect(save).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: automationsText.advancedJson }));
  fireEvent.change(screen.getByLabelText(automationsText.functionInputJsonObject), { target: { value: '{"message":"Edited","metadata":{}}' } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(save).toHaveBeenCalledWith(expect.objectContaining({ action: expect.objectContaining({ input: { message: "Edited", metadata: {} } }) })));
});

it("keeps a function's table input separate from its workspace table argument", async () => {
  const table = {
    type: "object",
    additionalProperties: false,
    oneOf: [{ required: ["path"] }, { required: ["ref"] }],
    properties: {
      path: { type: "string" },
      ref: { type: "object", additionalProperties: false, required: ["nodeID", "admissionPath"], properties: { nodeID: { type: "string" }, admissionPath: { type: "string" } } },
    },
  };
  const method = { name: "demo.write", description: "Write a follow-up", parameters: { table: "table" }, inputSchema: { type: "object", required: ["message"], properties: { message: { type: "string" }, table } } };
  mockApi(() => ok({ items: [{ ...fixturePackage, name: "demo", tools: [method] }] }));
  const submit = vi.fn(async () => undefined);
  renderCreate(submit);
  await screen.findByRole("option", { name: /demo\.write/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "Review" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "demo.write" } });
  fireEvent.change(screen.getByRole("textbox", { name: "message" }), { target: { value: "Quarterly totals" } });
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.settings} table` }));
  fireEvent.change(screen.getByRole("textbox", { name: "table" }), { target: { value: '{"path":"/data/input.data"}' } });
  fireEvent.change(screen.getByLabelText(automationsText.tableArgument), { target: { value: "/data/output.data" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(submit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: {
          kind: "tool",
          tool: "demo.write",
          input: { message: "Quarterly totals", table: { path: "/data/input.data" } },
          arguments: { table: { path: "/data/output.data" } },
        },
      }),
    ),
  );
});

it.each([
  ["once", /一次性/, "运行时间", "2099-02-01T09:30", { at: new Date("2099-02-01T09:30").toISOString() }],
  ["interval", /间隔/, "运行间隔", "60", { everySeconds: 3600 }],
  ["cron", /定时 Cron/, "时间规则", "0 9 * * 1", { cron: "0 9 * * 1" }],
  ["event", /通道事件/, "事件名称", "slack.database.changed", { events: ["slack.database.changed"] }],
] as const)("renders the %s trigger parameters cleanly and submits them", async (trigger, radioName, label, value, parameters) => {
  mockApi();
  const submit = vi.fn(async () => undefined);
  renderCreate(submit);
  await screen.findByRole("option", { name: /Run fixture/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "Scheduled review" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: fixtureFunction.name } });
  fireEvent.click(screen.getByRole("radio", { name: radioName }));
  const field = screen.getByLabelText(label, { exact: false, selector: "input" });
  expect(isInaccessible(field)).toBe(false);
  fireEvent.change(field, { target: { value } });
  if (trigger === "event") fireEvent.keyDown(field, { key: "Enter" });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledWith(expect.objectContaining({ trigger, ...parameters })));
});

it.each([403, 503])("keeps the edit draft and saved identities through a pending catalog, HTTP %i and Retry", async (status) => {
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  let denied = true;
  mockApi(async () => {
    await pending;
    if (denied) return { error: { code: status, message: status === 403 ? "Administrator access required" : "Catalog unavailable" }, response: new Response(null, { status }) };
    return ok({ items: [fixturePackage] });
  });
  const submit = vi.fn(async () => undefined);
  const action = {
    kind: "tool",
    tool: fixtureFunction.name,
    input: { text: "memo", count: 0, on: false, tags: ["a"], extra: { note: null } },
    arguments: {
      file: { ref: { nodeID: "wsn_moved", admissionPath: "/topic/old.md" } },
      table: { ref: { nodeID: "wsn_deleted", admissionPath: "/topic/deleted.data" } },
    },
  };
  const senders = { allow: ["morning://channels/ch_ext/contacts/allowed"], deny: ["morning://channels/ch_ext/contacts/denied"] };
  const sessionRules = [{ channelID: "ch_ext", sessionIDs: [], self: "include" }, { channelID: "ch_gone", sessionIDs: ["old-room"], self: "only" }];
  renderForm(taskFixture({ action, argumentPaths: { file: "/topic/renamed.md" }, senders, sessionRules }), submit);
  const selector = screen.getByLabelText(new RegExp(automationsText.installedFunctions)) as HTMLSelectElement;
  expect(selector.disabled).toBe(true);
  expect(isInaccessible(screen.getByText(automationsText.loadingFunctions))).toBe(false);
  expect(screen.queryByText(automationsText.functionUnavailableItsSavedReference)).toBeNull();
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "New name" } });
  release();
  const failure = await screen.findByRole("alert");
  fireEvent.click(within(failure).getByText(shared.details));
  expect(isInaccessible(within(failure).getByText(status === 403 ? "Administrator access required" : "Catalog unavailable"))).toBe(false);
  expect(selector.value).toBe(fixtureFunction.name);
  expect(selector.disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledWith({ name: "New name" }));
  submit.mockClear();
  denied = false;
  fireEvent.click(within(failure).getByRole("button", { name: shared.retry }));
  await screen.findByRole("option", { name: /Run fixture/ });
  expect(selector.disabled).toBe(false);
  expect(screen.queryByRole("alert")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledWith({ name: "New name" }));
});

it("AC-5: explains that an online tool-only Channel has no sessions without calling /sessions or claiming it is offline", async () => {
  const requestedPaths: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, options?: { params?: { path?: { channelID?: string } } }) => {
    const channelID = options?.params?.path?.channelID;
    requestedPaths.push(channelID ? path.split("{channelID}").join(channelID) : path);
    if (path === "/api/v1/plugins") return ok({ items: [fixturePackage] });
    if (path === "/api/v1/channels") {
      return page([
        { id: "ch_rpa", type: "rpa", name: "RPA Node", online: true, messageBackupEnabled: false },
        { id: "ch_im", type: "discord", name: "Team IM", online: true, messageBackupEnabled: false },
      ]);
    }
    if (path === "/api/v1/channels/{channelID}/tools" && channelID === "ch_rpa") {
      return ok({ online: true, items: [{ name: "channel.info", readOnly: true }, { name: "rpa.click", readOnly: false }] });
    }
    if (path === "/api/v1/channels/{channelID}/tools" && channelID === "ch_im") {
      return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
    }
    if (path === "/api/v1/channels/{channelID}/sessions" && channelID === "ch_rpa") {
      return { error: { code: "channel.tool_not_found", message: "session.list not declared" }, response: new Response(null, { status: 404 }) };
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const submit = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "event", events: ["rpa.screen_changed"], sessionRules: [{ channelID: "ch_rpa", sessionIDs: [] }] }), submit);

  await waitFor(() => expect(requestedPaths).toContain("/api/v1/channels/ch_rpa/tools"));
  expect(screen.queryByRole("button", { name: automationsText.allSessionsScope })).toBeNull();
  expect(screen.getByText(automationsText.channelNoSessionsHint)).toBeTruthy();
  expect(screen.getByText(automationsText.channelNoSessionsBadge)).toBeTruthy();
  expect(screen.queryByText(automationsText.channelOfflineNoBackup)).toBeNull();
  expect(requestedPaths).not.toContain("/api/v1/channels/ch_rpa/sessions");

  fireEvent.change(screen.getByRole("combobox", { name: automationsText.channel }), { target: { value: "ch_im" } });
  await waitFor(() => expect(requestedPaths).toContain("/api/v1/channels/ch_im/tools"));
  expect(await screen.findByRole("button", { name: automationsText.allSessionsScope })).toBeTruthy();
  expect(screen.queryByText(automationsText.channelNoSessionsHint)).toBeNull();
});

it("M1: keeps session picker disabled while online tools load and blocks /sessions when an online tool-only Channel has messageBackupEnabled", async () => {
  let releaseTools!: () => void;
  const toolsReady = new Promise<void>((resolve) => {
    releaseTools = resolve;
  });
  const requestedPaths: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string, options?: { params?: { path?: { channelID?: string } } }) => {
    const channelID = options?.params?.path?.channelID;
    requestedPaths.push(channelID ? path.split("{channelID}").join(channelID) : path);
    if (path === "/api/v1/plugins") return ok({ items: [fixturePackage] });
    if (path === "/api/v1/channels") {
      return page([
        { id: "ch_rpa_bak", type: "rpa", name: "RPA Stale Backup", online: true, messageBackupEnabled: true },
      ]);
    }
    if (path === "/api/v1/channels/{channelID}/tools" && channelID === "ch_rpa_bak") {
      await toolsReady;
      return ok({ online: true, items: [{ name: "channel.info", readOnly: true }, { name: "rpa.click", readOnly: false }] });
    }
    if (path === "/api/v1/channels/{channelID}/sessions" && channelID === "ch_rpa_bak") {
      return { error: { code: "channel.tool_not_found", message: "session.list not declared" }, response: new Response(null, { status: 404 }) };
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  const submit = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "event", events: ["rpa.screen_changed"], sessionRules: [{ channelID: "ch_rpa_bak", sessionIDs: [] }] }), submit);

  await waitFor(() => expect(requestedPaths).toContain("/api/v1/channels/ch_rpa_bak/tools"));
  const pickerButton = screen.getByRole<HTMLButtonElement>("button", { name: automationsText.allSessionsScope });
  expect(pickerButton.disabled).toBe(true);

  releaseTools();
  expect(await screen.findByText(automationsText.channelNoSessionsHint)).toBeTruthy();
  expect(screen.queryByRole("button", { name: automationsText.allSessionsScope })).toBeNull();
  expect(requestedPaths).not.toContain("/api/v1/channels/ch_rpa_bak/sessions");
});

it("creates a script automation with inline code, static input, coalesce, and message debounceSeconds", async () => {
  mockApi();
  const submit = vi.fn(async () => undefined);
  renderCreate(submit);

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "消息防抖脚本" } });
  fireEvent.click(screen.getByRole("radio", { name: automationsText.actionKindScript }));
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.scriptCode)), {
    target: { value: "morning.log('received', input);" },
  });
  fireEvent.change(screen.getByLabelText(automationsText.scriptInputJson), {
    target: { value: '{"threshold":3}' },
  });
  fireEvent.click(screen.getByRole("radio", { name: automationsText.coalesceNone }));
  fireEvent.click(screen.getByRole("radio", { name: /收到消息/ }));
  fireEvent.change(screen.getByLabelText(automationsText.debounceSeconds), { target: { value: "6" } });
  const scope = within(screen.getByRole("group", { name: automationsText.watchedSessionsLabel }));
  fireEvent.click(scope.getByRole("button", { name: automationsText.addAccount }));
  await scope.findByRole("option", { name: /工作通知渠道/ });
  fireEvent.change(scope.getByLabelText(automationsText.channel), { target: { value: "ch_ext" } });

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(submit).toHaveBeenCalledWith(
      expect.objectContaining({
        name: "消息防抖脚本",
        trigger: "message",
        debounceSeconds: 6,
        messageFilters: [{ mentionSelf: true }],
        action: {
          kind: "script",
          code: "morning.log('received', input);",
          input: { threshold: 3 },
          coalesce: "none",
        },
      }),
    ),
  );
});

it("creates a Library scriptPath automation with dedupKey and an Agent automation with prompt/model/reasoning/maxSteps", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/models") return ok({ items: [{ info: { id: "fast", name: "Fast" } }] });
    if (path === "/api/v1/skills") return ok({ items: [{ id: "sk_1", name: "Sales", description: "Sales guide" }] });
    if (path === "/api/v1/channels") return page([{ id: "ch_ext", type: "morning-cli", name: "工作通知渠道", online: true }]);
    return ok({ items: [] });
  }) as never);

  const submitScript = vi.fn(async () => undefined);
  renderCreate(submitScript);
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "资料库脚本" } });
  fireEvent.click(screen.getByRole("radio", { name: automationsText.actionKindScript }));
  fireEvent.click(screen.getByRole("radio", { name: automationsText.scriptSourcePath }));
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.scriptPath)), {
    target: { value: "/scripts/冷场跟进" },
  });
  fireEvent.click(screen.getByText(shared.advancedSettings));
  fireEvent.change(screen.getByLabelText(automationsText.dedupKey), { target: { value: "followup:ch_ext:room" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(submitScript).toHaveBeenCalledWith(
      expect.objectContaining({
        dedupKey: "followup:ch_ext:room",
        action: {
          kind: "script",
          scriptPath: "/scripts/冷场跟进",
          coalesce: "latest",
        },
      }),
    ),
  );

  cleanup();
  const submitAgent = vi.fn(async () => undefined);
  renderCreate(submitAgent);
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "日报 Agent" } });
  fireEvent.click(screen.getByRole("radio", { name: automationsText.actionKindAgent }));
  await setPromptEditorText(
    await screen.findByLabelText(new RegExp(automationsText.agentPrompt)),
    "总结今日重点并写入资料库",
  );
  fireEvent.click(screen.getByText(shared.advancedSettings));
  const modelTrigger = screen.getByLabelText(automationsText.agentModel) as HTMLButtonElement;
  await waitFor(() => expect(modelTrigger.disabled).toBe(false));
  fireEvent.click(modelTrigger);
  const modelSearch = await screen.findByPlaceholderText(operationsControlsText.searchIdsOrNames);
  fireEvent.change(modelSearch, { target: { value: "fast" } });
  fireEvent.click(await screen.findByRole("option", { name: /Fast/ }));
  expect(modelTrigger.getAttribute("data-value")).toBe("fast");
  fireEvent.change(screen.getByLabelText(automationsText.agentMaxSteps), { target: { value: "20" } });
  fireEvent.change(screen.getByLabelText(automationsText.agentReasoningLabel), { target: { value: "high" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(submitAgent).toHaveBeenCalledWith(
      expect.objectContaining({
        name: "日报 Agent",
        action: {
          kind: "agent",
          prompt: "总结今日重点并写入资料库",
          model: "fast",
          reasoning: "high",
          maxSteps: 20,
        },
      }),
    ),
  );
});

it("rejects agent maxSteps above 256, auto-expands collapsed Advanced section on validation failure, and accepts 200", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/skills") return ok({ items: [] });
    if (path === "/api/v1/channels") return page([]);
    return ok({ items: [] });
  }) as never);

  const submitAgent = vi.fn(async () => undefined);
  renderCreate(submitAgent);
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "步数上限测试" } });
  fireEvent.click(screen.getByRole("radio", { name: automationsText.actionKindAgent }));
  await setPromptEditorText(
    await screen.findByLabelText(new RegExp(automationsText.agentPrompt)),
    "执行巡检",
  );

  const advSummary = screen.getByText(shared.advancedSettings);
  const details = advSummary.closest("details")!;
  fireEvent.click(advSummary);
  const maxStepsInput = screen.getByLabelText(automationsText.agentMaxSteps);
  expect(maxStepsInput.getAttribute("max")).toBe("256");

  fireEvent.change(maxStepsInput, { target: { value: "257" } });
  fireEvent.click(advSummary);
  expect(details.open).toBe(false);

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(screen.getByText(/0.*256/)).toBeTruthy());
  await waitFor(() => expect(details.open).toBe(true));
  await waitFor(() => expect(document.activeElement).toBe(maxStepsInput));
  expect(submitAgent).not.toHaveBeenCalled();

  fireEvent.change(maxStepsInput, { target: { value: "200" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(submitAgent).toHaveBeenCalledWith(
      expect.objectContaining({
        name: "步数上限测试",
        action: {
          kind: "agent",
          prompt: "执行巡检",
          maxSteps: 200,
        },
      }),
    ),
  );
});

it("edits optional SessionRules.labels in AutomationForm and includes them on submit", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/plugins") return ok({ items: [fixturePackage] });
    if (path === "/api/v1/channels")
      return page([{ id: "ch_ext", type: "discord", name: "Discord", online: false }]);
    if (path === "/api/v1/identities/labels")
      return ok({ items: [{ label: "售前", count: 4 }] });
    return ok({ items: [] });
  }) as never);

  const onSubmit = vi.fn(async () => undefined);
  renderForm(
    taskFixture({
      sessionRules: [{ channelID: "ch_ext", sessionIDs: [] }],
    }),
    onSubmit,
  );

  const labelInput = await screen.findByLabelText(automationsText.sessionLabels);
  fireEvent.change(labelInput, { target: { value: "重点" } });
  fireEvent.keyDown(labelInput, { key: "Enter" });
  expect(await screen.findByText("重点")).toBeTruthy();

  const suggestionChip = await screen.findByRole("button", { name: "售前" });
  fireEvent.click(suggestionChip);

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(onSubmit).toHaveBeenCalledWith({
      sessionRules: [{ channelID: "ch_ext", sessionIDs: [], labels: ["重点", "售前"] }],
    }),
  );
});

it("W3: shows inline 3 scenario starters, uses 3-tier permission cards, avoids direction words, and hides removed controls", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") {
      return ok({
        items: [{ id: "bot_sales", slug: "sales", name: "售前支持", enabled: true }],
      });
    }
    if (path === "/api/v1/channels") {
      return page([{ id: "ch_ext", type: "discord", name: "Mattermost", online: true }]);
    }
    if (path === "/api/v1/channels/{channelID}/tools") {
      return ok({ online: true, items: [{ name: "message.send" }] });
    }
    return ok({ items: [] });
  }) as never);

  const onSubmit = vi.fn(async () => undefined);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  render(
    <QueryClientProvider client={query}>
      <AutomationForm showTemplates defaultActionKind="agent" defaultTrigger="message" onSubmit={onSubmit} />
    </QueryClientProvider>,
  );

  for (const title of ["群聊自动回复", "定时汇总", "一次性跟进"]) {
    expect(screen.getByRole("button", { name: new RegExp(title) })).toBeTruthy();
  }
  expect(document.body.textContent).not.toMatch(/[上下左右][方侧]/);

  fireEvent.click(screen.getByRole("button", { name: /群聊自动回复/ }));
  expect(screen.getByRole("radio", { name: /收到消息/ }).getAttribute("aria-checked")).toBe("true");
  expect(screen.getByRole("radio", { name: /标准/ }).getAttribute("aria-checked")).toBe("true");
  expect(document.body.textContent).not.toContain("熔断保护状态");
  expect(document.body.textContent).not.toMatch(/[上下左右][方侧]/);

  await setPromptEditorText(
    await screen.findByLabelText(new RegExp(automationsText.agentPrompt)),
    "只回复当前群，并且发之前先确认草稿。",
  );
  expect(screen.queryByRole("status")).toBeNull();
  expect(document.body.textContent).not.toContain("提示词自检提醒");

  fireEvent.click(screen.getByRole("radio", { name: /定时 Cron/ }));

  await screen.findByRole("option", { name: /售前支持/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "周一巡检" } });
  fireEvent.change(screen.getByLabelText(automationsText.owningBotLabel), { target: { value: "bot_sales" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.scheduleExpression)), { target: { value: "0 9 * * 1" } });
  fireEvent.click(screen.getByRole("radio", { name: /只读/ }));

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        name: "周一巡检",
        botID: "bot_sales",
        trigger: "cron",
        cron: "0 9 * * 1",
        permissionMode: "read_only",
        recentMessages: 0,
      }),
    ),
  );
});

it("M12 & W3: advanced_script initialTemplate has valid export default and submits full_access with single warning", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/channels") return page([]);
    return ok({ items: [] });
  }) as never);

  const onSubmit = vi.fn(async () => undefined);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  render(
    <QueryClientProvider client={query}>
      <AutomationForm showTemplates initialTemplate="advanced_script" onSubmit={onSubmit} />
    </QueryClientProvider>,
  );

  const codeBox = screen.getByLabelText<HTMLTextAreaElement>(new RegExp(automationsText.scriptCode));
  expect(codeBox.value).toMatch(/export\s+default\s+/);
  expect(document.body.textContent).not.toContain("Wave 5");

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "高级脚本规则" } });
  fireEvent.click(screen.getByRole("radio", { name: /完全访问/ }));
  expect(screen.getAllByText(/风险较高：规则可以不经确认直接对外发送消息/)).toHaveLength(1);

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        permissionMode: "full_access",
        action: expect.objectContaining({
          kind: "script",
        }),
      }),
    ),
  );
});

it("Wave B M9: displays 0 maxSteps identically to empty as 默认 32 步 in advanced summary", async () => {
  mockApi();
  renderForm(
    taskFixture({
      trigger: "manual",
      action: { kind: "agent", prompt: "分析对话", maxSteps: 0 },
    }),
    vi.fn(async () => undefined),
  );

  const details = screen.getByText(shared.advancedSettings).closest("details")!;
  expect(details.textContent).toContain("默认 32 步");
  expect(details.textContent).not.toContain("最多 0 步");

  fireEvent.click(screen.getByText(shared.advancedSettings));
  const stepsInput = screen.getByLabelText<HTMLInputElement>(automationsText.agentMaxSteps);
  fireEvent.change(stepsInput, { target: { value: "0" } });
  expect(details.textContent).toContain("默认 32 步");
  expect(details.textContent).not.toContain("最多 0 步");

  fireEvent.change(stepsInput, { target: { value: "12" } });
  expect(details.textContent).toContain("最多 12 步");
});

it("Wave B M12 & W3: renders AutomationForm scenarios and 3-tier permission cards in English with zero leftover Chinese or spatial direction words", async () => {
  chooseLocale("en");
  mockApi();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  const view = render(
    <QueryClientProvider client={query}>
      <AutomationForm showTemplates defaultActionKind="agent" defaultTrigger="message" onSubmit={vi.fn(async () => undefined)} />
    </QueryClientProvider>,
  );

  expect(view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
  fireEvent.click(screen.getByRole("button", { name: /Group auto-reply/i }));
  expect(view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);

  fireEvent.click(screen.getByRole("radio", { name: /Read-only/i }));
  expect(view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);

  fireEvent.click(screen.getByRole("radio", { name: /Full access/i }));
  expect(view.container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
  expect(screen.getAllByText(/High risk: this rule can send external messages directly without confirmation/i)).toHaveLength(1);

  act(() => chooseLocale("zh-Hans"));
  expect(view.container.textContent).not.toMatch(/[上下左右][方侧]/);
});

it("M3: edits legacy 30s and 90s interval rules losslessly on rename while enforcing >=60s on interval modification", async () => {
  mockApi();
  const submit30 = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "interval", everySeconds: 30 }), submit30);

  const intervalInput = screen.getByRole("spinbutton", { name: new RegExp(automationsText.intervalLabel) }) as HTMLInputElement;
  expect(intervalInput.value).toBe("30");
  expect(screen.getByRole("radio", { name: automationsText.intervalUnitSec }).getAttribute("aria-checked")).toBe("true");
  expect(screen.getByLabelText("规则摘要").textContent).toContain("每 30 秒");

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "保留三十秒" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit30).toHaveBeenCalledWith({ name: "保留三十秒" }));

  fireEvent.change(intervalInput, { target: { value: "45" } });
  submit30.mockClear();
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect((await screen.findByRole("alert")).textContent).toContain(automationsText.intervalInvalidError);
  expect(submit30).not.toHaveBeenCalled();

  cleanup();
  mockApi();
  const submit90 = vi.fn(async () => undefined);
  renderForm(taskFixture({ trigger: "interval", everySeconds: 90 }), submit90);
  const input90 = screen.getByRole("spinbutton", { name: new RegExp(automationsText.intervalLabel) }) as HTMLInputElement;
  expect(input90.value).toBe("90");
  expect(screen.getByRole("radio", { name: automationsText.intervalUnitSec }).getAttribute("aria-checked")).toBe("true");
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "保留九十秒" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit90).toHaveBeenCalledWith({ name: "保留九十秒" }));
});

it("M5: prefills on blank click but asks confirmation before overwriting hand-edited scenario drafts", async () => {
  mockApi();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  render(
    <QueryClientProvider client={query}>
      <AutomationForm showTemplates defaultActionKind="agent" defaultTrigger="message" onSubmit={vi.fn(async () => undefined)} />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: /群聊自动回复/ }));
  const nameInput = screen.getByLabelText<HTMLInputElement>(new RegExp(automationsText.name));
  const promptInput = await screen.findByLabelText(new RegExp(automationsText.agentPrompt));
  expect(nameInput.value).toBe(automationsText.scenarioReplyName);

  fireEvent.change(nameInput, { target: { value: "我的专属规则名" } });
  await setPromptEditorText(promptInput, "我的手写长指令");

  fireEvent.click(screen.getByRole("button", { name: /定时汇总/ }));
  const confirmBar = await screen.findByRole("alertdialog", { name: automationsText.scenarioStarterLabel });
  fireEvent.click(within(confirmBar).getByRole("button", { name: automationsText.scenarioKeepDraftBtn }));
  expect(nameInput.value).toBe("我的专属规则名");
  expect(promptInput.textContent).toBe("我的手写长指令");

  fireEvent.click(screen.getByRole("button", { name: /群聊自动回复/ }));
  const confirmSame = await screen.findByRole("alertdialog", { name: automationsText.scenarioStarterLabel });
  fireEvent.click(within(confirmSame).getByRole("button", { name: automationsText.scenarioReplaceBtn }));
  expect(nameInput.value).toBe(automationsText.scenarioReplyName);
  expect(promptInput.textContent).toBe(automationsText.scenarioReplyPrompt);
});

it("M6: clears hidden function arguments when switching functions on create and binds declared parameter types on edit", async () => {
  const fileFn = {
    name: "local.fixture.fileFn",
    description: "Needs file",
    parameters: { file: "file" },
    inputSchema: { type: "object" },
  };
  const tableFn = {
    name: "local.fixture.tableFn",
    description: "Needs ledger table",
    parameters: { ledger: "table" },
    inputSchema: { type: "object" },
  };
  const plainFn = {
    name: "local.fixture.plainFn",
    description: "No workspace args",
    inputSchema: { type: "object" },
  };
  mockApi(() => ok({ items: [{ ...fixturePackage, tools: [fileFn, tableFn, plainFn] }] }));
  const createSubmit = vi.fn(async (_body: unknown) => undefined);
  renderCreate(createSubmit);
  await screen.findByRole("option", { name: /Needs file/ });

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "切换函数清理参数" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.fileFn" } });
  fireEvent.change(screen.getByLabelText(automationsText.fileArgument), { target: { value: "/team/plan.md" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.plainFn" } });
  expect(screen.queryByLabelText(automationsText.fileArgument)).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(createSubmit).toHaveBeenCalledOnce());
  expect((createSubmit.mock.calls[0][0] as { action: { arguments?: unknown } }).action.arguments).toBeUndefined();

  createSubmit.mockClear();
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.tableFn" } });
  fireEvent.change(screen.getByLabelText(automationsText.tableArgument), { target: { value: "/data/new.data" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(createSubmit).toHaveBeenCalledOnce());
  expect((createSubmit.mock.calls[0][0] as { action: { arguments: unknown } }).action.arguments).toEqual({
    table: { path: "/data/new.data" },
  });

  cleanup();
  mockApi(() => ok({ items: [{ ...fixturePackage, tools: [fileFn, tableFn, plainFn] }] }));
  const editSubmit = vi.fn(async (_body: unknown) => undefined);
  renderForm(
    taskFixture({
      trigger: "manual",
      action: {
        kind: "tool",
        tool: "local.fixture.fileFn",
        input: {},
        arguments: { file: { path: "/team/old.md" } },
      },
    }),
    editSubmit,
  );
  await screen.findByRole("option", { name: /Needs ledger table/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.tableFn" } });
  expect(screen.queryByLabelText(automationsText.fileArgument)).toBeNull();
  const tableInput = screen.getByLabelText(automationsText.tableArgument);
  fireEvent.change(tableInput, { target: { value: "/data/ledger.data" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(editSubmit).toHaveBeenCalledOnce());
  expect(editSubmit).toHaveBeenCalledWith({
    action: {
      kind: "tool",
      tool: "local.fixture.tableFn",
      input: {},
      arguments: { table: { path: "/data/ledger.data" } },
    },
  });

  editSubmit.mockClear();
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.plainFn" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(editSubmit).toHaveBeenCalledOnce());
  expect(editSubmit).toHaveBeenCalledWith({
    action: {
      kind: "tool",
      tool: "local.fixture.plainFn",
      input: {},
    },
  });
});

it("R2 M1: preserves saved sessionRules on existing cron rules without marking dirty or clearing on rename", async () => {
  mockApi();
  const onSubmit = vi.fn(async () => undefined);
  renderForm(
    taskFixture({
      trigger: "cron",
      cron: "0 21 * * *",
      sessionRules: [{ channelID: "ch_ext", sessionIDs: ["x", "y"] }],
    }),
    onSubmit,
  );
  const saveBtn = screen.getByRole("button", { name: automationsText.save }) as HTMLButtonElement;
  expect(saveBtn.disabled).toBe(true);
  fireEvent.click(saveBtn);
  expect(onSubmit).not.toHaveBeenCalled();

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "renamed" } });
  expect(saveBtn.disabled).toBe(false);
  fireEvent.click(saveBtn);
  await waitFor(() => expect(onSubmit).toHaveBeenCalledWith({ name: "renamed" }));
});

it("M14 & R2 M6: validates recentMessages upper bound (0..10000) inside collapsed Advanced and rejects invalid or impossible 5-field cron", async () => {
  mockApi();
  const onSubmit = vi.fn(async () => undefined);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  render(
    <QueryClientProvider client={query}>
      <AutomationForm defaultActionKind="agent" defaultTrigger="cron" onSubmit={onSubmit} />
    </QueryClientProvider>,
  );

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "边界校验规则" } });
  await setPromptEditorText(await screen.findByLabelText(new RegExp(automationsText.agentPrompt)), "执行巡检");
  const cronInput = screen.getByLabelText(new RegExp(automationsText.scheduleExpression));
  for (const invalidCron of ["99 99 * * *", "0 9 31 2 *", "0 9 31 2 */1", "0 9 * * 7"]) {
    fireEvent.change(cronInput, { target: { value: invalidCron } });
    fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
    expect((await screen.findByRole("alert")).textContent).toContain(automationsText.enterAFiveFieldSchedule);
    await waitFor(() => expect(document.activeElement).toBe(cronInput));
    expect(onSubmit).not.toHaveBeenCalled();
  }

  fireEvent.change(cronInput, { target: { value: "0 9 29 2 *" } });
  const advSummary = screen.getByText(shared.advancedSettings);
  const details = advSummary.closest("details")!;
  fireEvent.click(advSummary);
  const recentInput = screen.getByLabelText(automationsText.recentMessagesLabel);
  fireEvent.change(recentInput, { target: { value: "10001" } });
  fireEvent.click(advSummary);
  expect(details.open).toBe(false);

  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect((await screen.findByRole("alert")).textContent).toContain(automationsText.errRecentMessagesInvalid);
  await waitFor(() => expect(details.open).toBe(true));
  await waitFor(() => expect(document.activeElement).toBe(recentInput));
  expect(onSubmit).not.toHaveBeenCalled();

  fireEvent.change(recentInput, { target: { value: "10000" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() =>
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        cron: "0 9 29 2 *",
        recentMessages: 10000,
      }),
    ),
  );

  for (const orCron of ["0 9 31 2 MON", "0 9 31 2 */2", "0 9 31 2 ?/2"]) {
    onSubmit.mockClear();
    fireEvent.change(cronInput, { target: { value: orCron } });
    fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
    await waitFor(() =>
      expect(onSubmit).toHaveBeenCalledWith(
        expect.objectContaining({
          cron: orCron,
        }),
      ),
    );
  }

  for (const orCron of ["0 9 31 2 MON", "0 9 31 2 */2", "0 9 31 2 ?/2"]) {
    cleanup();
    mockApi();
    const editSubmit = vi.fn(async () => undefined);
    renderForm(taskFixture({ trigger: "cron", cron: orCron }), editSubmit);
    fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: `改名 ${orCron}` } });
    fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
    await waitFor(() => expect(editSubmit).toHaveBeenCalledWith({ name: `改名 ${orCron}` }));
  }
});

it("constrains guided preview rail and summary card against horizontal overflow on long mixed text", () => {
  mockApi();
  renderCreate(vi.fn(async () => undefined));

  const longName = "SuperLongUnbrokenAutomationRuleName_超长中英混排规则名称_20261220_ABCDEFGHIJKLMNOPQRSTUVWXYZ";
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: longName } });

  const previewAside = document.querySelector<HTMLElement>("[data-guided-preview]")!;
  const previewBody = document.querySelector<HTMLElement>("[data-guided-preview-body]")!;
  expect(previewAside.className).toContain("min-w-0");
  expect(previewBody.className).toContain("min-w-0");
  expect(previewBody.className).toContain("grid-cols-[minmax(0,1fr)]");

  const summaryCard = previewBody.firstElementChild as HTMLElement;
  expect(summaryCard.className).toContain("min-w-0");
  expect(summaryCard.className).toContain("grid-cols-[minmax(0,1fr)]");
  expect(summaryCard.className).toContain("overflow-hidden");

  const summaryParagraph = summaryCard.querySelector("p")!;
  expect(summaryParagraph.className).toContain("min-w-0");
  expect(summaryParagraph.className).toContain("wrap-anywhere");
  expect(within(summaryCard).getByText(longName).getAttribute("title")).toBe(longName);
  expect(within(summaryCard).getByText(automationsText.previewStandalone).getAttribute("title")).toBe(automationsText.previewStandalone);
});

it("Wave 2B: displays message.created-only notice when selecting a remote channel in automation trigger", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/plugins") return ok({ items: [fixturePackage] });
    if (path === "/api/v1/channels") {
      return page([
        { id: "ch_local", morningID: "mo_local", remote: false, type: "discord", name: "家庭Discord", online: true },
        { id: "ch_remote", morningID: "mo_hub", morningName: "Team Hub", remote: true, type: "discord", name: "客服一号", online: true, source: { viaMorningName: "Team Hub" } },
      ]);
    }
    return ok({ items: [] });
  }) as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  render(
    <QueryClientProvider client={query}>
      <AutomationForm defaultTrigger="event" onSubmit={vi.fn(async () => undefined)} />
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: automationsText.addAccount }));
  await screen.findByRole("option", { name: /客服一号/ });
  const select = screen.getByLabelText(automationsText.channel);
  fireEvent.change(select, { target: { value: "ch_remote" } });

  expect(await screen.findByText(automationsText.remoteChannelEventHint)).toBeTruthy();
});

it("updates MCP permission notices live without clearing bindings, merges global On + Bot bindings, updates when Bot changes, and hides MCP for actionKind=tool", async () => {
  const bitableServer = {
    id: "mcp_bitable",
    slug: "bitable",
    name: "飞书多维表格",
    description: "多维表格读写",
    url: "https://bitable.example.com/mcp",
    mode: "enabled",
    toolCount: 3,
    onDemandToolCount: 2,
    toolOverrideCount: 2,
    resourcesSupported: true,
    resourceCount: 1,
    resourceTemplateCount: 0,
    referenceCount: 1,
    timeoutSeconds: 60,
    configVersion: 1,
    lastSyncedAt: "2026-12-25T10:00:00Z",
    createdAt: "2026-12-20T00:00:00Z",
    updatedAt: "2026-12-25T10:00:00Z",
  };
  const bitableDetail = {
    ...bitableServer,
    toolModes: { append_record: "on_demand", update_record: "on_demand" },
    tools: [
      { name: "list_records", effectiveMode: "enabled", readOnlyHint: true },
      { name: "append_record", effectiveMode: "on_demand", overrideMode: "on_demand" },
      { name: "update_record", effectiveMode: "on_demand", overrideMode: "on_demand" },
    ],
    resources: [],
    resourceTemplates: [],
    bots: [],
    automations: [],
  };
  const ticketsServer = {
    id: "mcp_tickets",
    slug: "tickets",
    name: "客户工单系统",
    description: "工单系统",
    url: "https://tickets.example.com/mcp",
    mode: "on_demand",
    toolCount: 2,
    onDemandToolCount: 2,
    toolOverrideCount: 0,
    resourcesSupported: true,
    resourceCount: 1,
    resourceTemplateCount: 0,
    referenceCount: 1,
    timeoutSeconds: 60,
    configVersion: 1,
    lastSyncedAt: "2026-12-25T10:00:00Z",
    createdAt: "2026-12-20T00:00:00Z",
    updatedAt: "2026-12-25T10:00:00Z",
  };
  const ticketsDetail = {
    ...ticketsServer,
    toolModes: {},
    tools: [
      { name: "ticket_search", effectiveMode: "on_demand", readOnlyHint: true },
      { name: "ticket_create", effectiveMode: "on_demand" },
    ],
    resources: [],
    resourceTemplates: [],
    bots: [],
    automations: [],
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/plugins") return ok({ items: [fixturePackage] });
    if (path === "/api/v1/channels") return page([{ id: "ch_ext", type: "morning-cli", name: "工作通知渠道", online: true }]);
    if (path === "/api/v1/bots") {
      return ok({
        items: [
          {
            id: "bot_cs",
            slug: "customer-support",
            name: "客户支持",
            enabled: true,
            mcpBindings: [
              { serverID: "mcp_bitable", allTools: false, tools: ["append_record"] },
              { serverID: "mcp_tickets", allTools: true },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/mcp-servers") return ok({ items: [bitableServer, ticketsServer] });
    if (path === "/api/v1/mcp-servers/{id}") {
      return ok(init?.params?.path?.id === "mcp_bitable" ? bitableDetail : ticketsDetail);
    }
    return ok({ items: [] });
  }) as never);

  const onSubmit = vi.fn(async () => undefined);
  renderForm(
    taskFixture({
      name: "客户群自动跟进",
      botID: "bot_cs",
      trigger: "message",
      sessionRules: [{ channelID: "ch_ext", sessionIDs: [] }],
      permissionMode: "standard",
      action: { kind: "agent", prompt: "回复客户问题" },
      mcpBindings: [{ serverID: "mcp_bitable", allTools: false, tools: ["update_record"] }],
    }),
    onSubmit,
  );

  const mcpSection = await waitFor(() => {
    const el = document.querySelector<HTMLElement>("[data-automation-mcp-section]");
    expect(el).not.toBeNull();
    return el!;
  });

  expect(document.querySelector('[data-mcp-perm-notice="standard"]')?.textContent).toContain(
    mcpText.summaryStandardDirectNote,
  );
  expect(workbenchText.permStandardAllow).toContain("MCP");
  expect(workbenchText.permReadOnlyAllow).toContain("MCP");
  expect(workbenchText.permReadOnlyBlock).toContain("MCP");

  const inheritedList = document.querySelector<HTMLElement>("[data-mcp-inherited-list]")!;
  await waitFor(() => expect(inheritedList.textContent).toContain("开启 + 客户支持"));
  expect(inheritedList.textContent).toContain("客户工单系统");
  expect(within(inheritedList).getByRole("link", { name: /在 Bot 中修改/ })).toBeTruthy();

  const bitableCard = document.querySelector<HTMLElement>('[data-mcp-binding-card="mcp_bitable"]')!;
  await waitFor(() => expect(bitableCard.textContent).toContain(mcpText.botBoundBadge));
  expect(document.querySelector("[data-mcp-reactive-hint]")).not.toBeNull();

  fireEvent.click(screen.getByRole("radio", { name: /只读/ }));
  expect(document.querySelector('[data-mcp-perm-notice="read_only"]')?.textContent).toContain(
    mcpText.summaryReadOnlyBlockedNote,
  );
  expect(inheritedList.className).toContain("opacity-60");
  expect(document.querySelector('[data-mcp-binding-card="mcp_bitable"]')).not.toBeNull();

  fireEvent.click(screen.getByRole("radio", { name: /完全访问/ }));
  expect(document.querySelector('[data-mcp-perm-notice="full_access"]')?.textContent).toContain(
    mcpText.summaryFullAccessDirectNote,
  );

  fireEvent.click(screen.getByRole("radio", { name: /标准/ }));
  expect(document.querySelector('[data-mcp-perm-notice="standard"]')).not.toBeNull();
  expect(document.querySelector('[data-mcp-binding-card="mcp_bitable"]')).not.toBeNull();

  fireEvent.change(screen.getByLabelText(automationsText.owningBotLabel), { target: { value: "" } });
  await waitFor(() => expect(inheritedList.textContent).not.toContain("客户工单系统"));
  expect(inheritedList.textContent).toContain("飞书多维表格");
  expect(inheritedList.textContent).not.toContain("开启 + 客户支持");
  expect(within(inheritedList).queryByRole("link", { name: /在 Bot 中修改/ })).toBeNull();

  fireEvent.click(within(bitableCard).getByRole("button", { name: new RegExp(mcpText.bindingRemoveServer) }));
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));

  await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
  expect(onSubmit).toHaveBeenCalledWith({
    botID: "",
    mcpBindings: [],
  });

  fireEvent.click(screen.getByRole("radio", { name: automationsText.actionKindFunction }));
  expect(document.querySelector("[data-automation-mcp-section]")).toBeNull();
  expect(mcpSection.isConnected).toBe(false);
});

it("M8: hides MCP section and omits mcpBindings on submit for plugin-managed Agent and Script automations", async () => {
  const requestedPaths: string[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    requestedPaths.push(path);
    if (path === "/api/v1/plugins") return ok({ items: [fixturePackage] });
    if (path === "/api/v1/channels") return page([{ id: "ch_ext", type: "morning-cli", name: "工作通知渠道", online: true }]);
    if (path === "/api/v1/bots") return ok({ items: [] });
    return ok({ items: [] });
  }) as never);

  const onSubmitAgent = vi.fn(async (_body: unknown) => undefined);
  renderForm(
    taskFixture({
      name: "插件巡检规则",
      ownerPlugin: "pkg-demo",
      trigger: "manual",
      action: { kind: "agent", prompt: "检查状态" },
      mcpBindings: [{ serverID: "mcp_demo", allTools: true }],
    }),
    onSubmitAgent,
  );

  expect(document.querySelector("[data-automation-mcp-section]")).toBeNull();
  expect(document.querySelector("[data-guided-preview]")?.textContent).not.toContain("MCP");
  expect(requestedPaths).not.toContain("/api/v1/mcp-servers");

  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "插件巡检规则-改名" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(onSubmitAgent).toHaveBeenCalledOnce());
  expect(onSubmitAgent).toHaveBeenCalledWith({ name: "插件巡检规则-改名" });
  expect(onSubmitAgent.mock.calls[0][0]).not.toHaveProperty("mcpBindings");

  cleanup();
  const onSubmitScript = vi.fn(async (_body: unknown) => undefined);
  renderForm(
    taskFixture({
      name: "插件脚本规则",
      ownerPlugin: "pkg-demo",
      trigger: "manual",
      action: { kind: "script", code: "export default async function () { return { ok: true }; }" },
    }),
    onSubmitScript,
  );

  expect(document.querySelector("[data-automation-mcp-section]")).toBeNull();
  expect(document.querySelector("[data-guided-preview]")?.textContent).not.toContain("MCP");
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "插件脚本规则-改名" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(onSubmitScript).toHaveBeenCalledOnce());
  expect(onSubmitScript).toHaveBeenCalledWith({ name: "插件脚本规则-改名" });
  expect(onSubmitScript.mock.calls[0][0]).not.toHaveProperty("mcpBindings");
});
