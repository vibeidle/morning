import { automationsText } from "@/locales/automations";
import { chooseLocale } from "@/locales/locale-state";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { AutomationForm } from "./automation-form";
import { FunctionInput } from "./function-input";
import { client, type Automation } from "@/lib/api";

beforeEach(() => {
  chooseLocale("zh-Hans");
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  });
});

HTMLElement.prototype.scrollIntoView = vi.fn();
const schema = {
  type: "object",
  required: ["text", "mode", "tags"],
  properties: {
    text: { type: "string" },
    count: { type: "integer", minimum: 1, maximum: 10 },
    mode: { enum: ["one", "two"] },
    tags: { type: "array", items: { type: "string" } },
    window: {
      type: "object",
      required: ["start"],
      properties: { start: { type: "string", format: "date-time" } },
    },
    custom: { type: ["object", "boolean"] },
    refresh: { type: "boolean" },
    sources: {
      type: "array",
      minItems: 1,
      items: {
        type: "object",
        required: ["channelID", "sessionID"],
        properties: {
          channelID: { type: "string" },
          sessionID: { type: "string" },
        },
      },
    },
  },
};
const functions = Array.from({ length: 25 }, (_, i) => ({
  name: `${i % 2 === 0 ? "builtin" : "plugin"}/local.fiction/run${i}`,
  description: `Fictional function ${i}`,
  inputSchema: schema,
}));
function mount(task?: Automation, catalog: { name: string; description: string; inputSchema: object }[] = functions) {
  const onSubmit = vi.fn(async (_body: unknown) => undefined);
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => ({
    data: {
      code: "ok",
      data:
        path === "/api/v1/plugins"
          ? {
              items: [
                {
                  name: "local.fiction",
                  description: "Fictional",
                  version: "1",
                  enabled: true,
                  documents: [],
                  tools: catalog,
                },
              ],
            }
          : { items: [] },
    },
    response: new Response(),
  })) as never);
  const query = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  query.setQueryData(["me"], { kind: "apikey", admin: true });
  render(
    <QueryClientProvider client={query}>
      <AutomationForm task={task} onSubmit={onSubmit} />
    </QueryClientProvider>,
  );
  return onSubmit;
}
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});
it("submits external table field selections to the Automation save endpoint unchanged", async () => {
  const submit = mount(undefined, [{ name: "local.fixture.fill", description: "Fill external table", inputSchema: schema }]);
  await screen.findByRole("option", { name: /Fill external table/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), { target: { value: "External fields" } });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), { target: { value: "local.fixture.fill" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.advancedJson }));
  const input = { text: "fictional request", mode: "one", tags: [], table: { path: "/data/external-sales.data" }, sources: [{ channelID: "ch_01jpw64m90e9zvd2h3x8x2g9h7", sessionID: "room" }], mergeRules: { Status: { rule: "fill_missing" } }, evidenceField: "Evidence" };
  fireEvent.change(screen.getByLabelText(automationsText.functionInputJsonObject), { target: { value: JSON.stringify(input) } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit.mock.calls[0][0]).toMatchObject({ action: { kind: "tool", tool: "local.fixture.fill", input } });
});

it("lists the complete function catalog and saves typed fields without unset optional values", async () => {
  const submit = mount();
  await screen.findByRole("option", { name: /Fictional function 24/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), {
    target: { value: "Fictional automation" },
  });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), {
    target: { value: functions[24].name },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect(await screen.findAllByText(automationsText.thisFieldIsRequired)).toHaveLength(3);
  expect(submit).not.toHaveBeenCalled();
  fireEvent.change(screen.getByLabelText(/text/), {
    target: { value: "hello" },
  });
  fireEvent.change(screen.getByLabelText(/mode/), { target: { value: "1" } });
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.add} tags` }));
  fireEvent.change(screen.getByLabelText(/tags 1/), {
    target: { value: "alpha" },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.advancedJson }));
  expect(
    JSON.parse(
      (screen.getByLabelText(automationsText.functionInputJsonObject) as HTMLTextAreaElement)
        .value,
    ),
  ).toEqual({ text: "hello", mode: "two", tags: ["alpha"] });
  fireEvent.click(screen.getByRole("button", { name: automationsText.formMode }));
  expect((screen.getByLabelText(/text/) as HTMLInputElement).value).toBe(
    "hello",
  );
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit.mock.calls[0][0]).toMatchObject({
    action: {
      kind: "tool",
      tool: functions[24].name,
      input: { text: "hello", mode: "two", tags: ["alpha"] },
    },
  });
  expect(
    (submit.mock.calls[0][0] as { action: { input: unknown } }).action.input,
  ).not.toHaveProperty("count");
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.settings} count` }));
  fireEvent.change(screen.getByLabelText("count"), { target: { value: "3" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledTimes(2));
  expect(submit.mock.calls[1][0]).toMatchObject({
    action: {
      input: { text: "hello", count: 3, mode: "two", tags: ["alpha"] },
    },
  });
  fireEvent.change(screen.getByLabelText("count"), { target: { value: "" } });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect(submit).toHaveBeenCalledTimes(2);
  expect(
    (screen.getByRole("button", { name: automationsText.advancedJson }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.notSet} count` }));
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledTimes(3));
  expect(
    (submit.mock.calls[2][0] as { action: { input: unknown } }).action.input,
  ).not.toHaveProperty("count");
});
it("preserves unsupported and unknown fields through form edits, with visible JSON fallback", async () => {
  const submit = mount();
  await screen.findByRole("option", { name: /Fictional function 24/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), {
    target: { value: "Fictional" },
  });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), {
    target: { value: functions[0].name },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.advancedJson }));
  fireEvent.change(screen.getByLabelText(automationsText.functionInputJsonObject), {
    target: {
      value: JSON.stringify({
        text: "before",
        mode: "one",
        tags: [],
        custom: { nested: [1, true] },
        extension: { keep: "yes" },
      }),
    },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.formMode }));
  expect(screen.getAllByText(/此字段使用 JSON 编辑/).length).toBe(2);
  fireEvent.change(screen.getByLabelText(/text/), {
    target: { value: "after" },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit.mock.calls[0][0]).toMatchObject({
    action: {
      input: {
        text: "after",
        mode: "one",
        tags: [],
        custom: { nested: [1, true] },
        extension: { keep: "yes" },
      },
    },
  });
});
it("edits an available saved function input and retains an unavailable action exactly", async () => {
  const action = {
    kind: "tool",
    tool: functions[0].name,
    input: { text: "saved", mode: "one", tags: ["a"] },
    arguments: {},
  };
  const task = {
    id: "fixture",
    name: "Saved",
    trigger: "manual",
    enabled: true,
    action,
  } as unknown as Automation;
  const submit = mount(task);
  await screen.findByRole("option", { name: /Fictional function 24/ });
  expect((screen.getByLabelText(/text/) as HTMLInputElement).value).toBe(
    "saved",
  );
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), {
    target: { value: "" },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  expect(submit).not.toHaveBeenCalled();
  expect(
    (screen.getByLabelText(new RegExp(automationsText.installedFunctions)) as HTMLSelectElement).disabled,
  ).toBe(false);
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), {
    target: { value: functions[0].name },
  });
  fireEvent.change(screen.getByLabelText(/text/), {
    target: { value: "edited" },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit.mock.calls[0][0]).toMatchObject({
    action: { input: { text: "edited", mode: "one", tags: ["a"] } },
  });
  cleanup();
  vi.restoreAllMocks();
  const unavailable = {
    ...task,
    action: {
      ...action,
      tool: "removed.run",
      input: { unknown: { preserve: true } },
    },
  };
  const save = mount(unavailable as unknown as Automation);
  await screen.findByRole("option", { name: /Fictional function 24/ });
  expect(screen.getByText(automationsText.functionUnavailableItsSavedReference)).toBeTruthy();
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), {
    target: { value: "Renamed" },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(save).toHaveBeenCalledOnce());
  expect(save.mock.calls[0][0]).toEqual({ name: "Renamed" });
  expect(save.mock.calls[0][0]).not.toHaveProperty("action");
});

it("fills nested objects, object arrays, date-time and boolean fields without inventing other values", async () => {
  const submit = mount();
  await screen.findByRole("option", { name: /Fictional function 24/ });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.name)), {
    target: { value: "Nested" },
  });
  fireEvent.change(screen.getByLabelText(new RegExp(automationsText.installedFunctions)), {
    target: { value: functions[0].name },
  });
  fireEvent.change(screen.getByLabelText(/text/), {
    target: { value: "hello" },
  });
  fireEvent.change(screen.getByLabelText(/mode/), { target: { value: "0" } });
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.add} tags` }));
  fireEvent.change(screen.getByLabelText(/tags 1/), {
    target: { value: "alpha" },
  });
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.settings} window` }));
  fireEvent.change(screen.getByLabelText(/start/), {
    target: { value: "2030-01-01T09:00:00+08:00" },
  });
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.settings} sources` }));
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.add} sources` }));
  fireEvent.change(screen.getByLabelText(/channelID/), {
    target: { value: "fictional-channel" },
  });
  fireEvent.change(screen.getByLabelText(/sessionID/), {
    target: { value: "fictional-room" },
  });
  fireEvent.click(screen.getByRole("button", { name: `${automationsText.settings} refresh` }));
  fireEvent.change(screen.getByLabelText("refresh"), {
    target: { value: "true" },
  });
  fireEvent.click(screen.getByRole("button", { name: automationsText.save }));
  await waitFor(() => expect(submit).toHaveBeenCalledOnce());
  expect(submit.mock.calls[0][0]).toMatchObject({
    action: {
      input: {
        text: "hello",
        mode: "one",
        tags: ["alpha"],
        window: { start: "2030-01-01T09:00:00+08:00" },
        sources: [
          { channelID: "fictional-channel", sessionID: "fictional-room" },
        ],
        refresh: true,
      },
    },
  });
});

it("renders writeOnly string fields as password inputs without falling back to JSON", () => {
  const onChange = vi.fn();
  render(
    <FunctionInput
      schema={{
        type: "object",
        properties: {
          endpoint: { type: "string" },
          token: { type: "string", writeOnly: true },
        },
      }}
      text={JSON.stringify({ endpoint: "http://default", token: "****" })}
      onChange={onChange}
      errors={{}}
      invalid={() => undefined}
    />,
  );
  expect(screen.queryByText(automationsText.editThisFieldAsJson)).toBeNull();
  const tokenInput = screen.getByLabelText("token") as HTMLInputElement;
  expect(tokenInput.type).toBe("password");
  expect(tokenInput.autocomplete).toBe("off");
  fireEvent.change(tokenInput, { target: { value: "new-secret" } });
  expect(onChange).toHaveBeenCalledWith(JSON.stringify({ endpoint: "http://default", token: "new-secret" }, null, 2));
});
