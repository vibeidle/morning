// @vitest-environment jsdom
import { chatText } from "@/locales/chat";
import { operationsControlsText } from "@/locales/operations-controls";
import { shellText } from "@/locales/library";
import { assistantText } from "@/locales/assistant";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { client, type AvailableModel, type ChatStreamEvent, type Message, type Pagination, type Schemas } from "@/lib/api";
import { ModelSelect } from "@/components/pickers";
import { events, type CloudEvent } from "@/lib/events";
import { sessionDisplayTitle } from "@/components/chat-history-sidebar";
import AssistantPage from "./assistant";

beforeEach(() => chooseLocale("zh-Hans"));

// jsdom lays nothing out, and the panel reads the colour-scheme media query at import time.
vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce") || query.includes("960px"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
/** message is both a stored message and the shape a sent frame carries for it. */
const message = (id: string, content: string, sessionID = "room"): Message & Schemas["http.SendDirectMessageResp"] => ({
  id,
  content,
  sessionID,
  type: "text",
  isSelf: true,
  time: id === "new" ? "2026-10-01T09:01:00Z" : "2026-10-01T09:00:00Z",
});

/**
 * History is served per session: a read snapshots the stored messages when it starts and the test
 * decides when it returns, so an input sent while it runs is exactly the race under test.
 */
type Read = { snapshot: Message[]; respond: (items?: Message[], pagination?: Partial<Pagination>) => void };
type Stream = { signal?: AbortSignal; frame?: (event: ChatStreamEvent) => void; finish?: () => void };

let stored: Record<string, Message[]>;
let reads: Read[];
let stream: Stream;
let respondWithNewSession: (() => void) | undefined;
/** autoRespond answers a history read as soon as it starts, once its timing no longer matters. */
let autoRespond: boolean;
const listeners = new Set<(event: CloudEvent) => void>();

beforeEach(() => {
  stored = {};
  reads = [];
  stream = {};
  respondWithNewSession = undefined;
  autoRespond = false;
  listeners.clear();
  localStorage.setItem("morning-chat-history-open", "true");
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    if (path.startsWith("/api/v1/channels")) throw new Error("assistant requested a Channel route");
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      const sessionID = opts.params?.path?.sessionID ?? "room";
      const isNewSession = sessionID === "new-room";
      return ok({ id: sessionID, name: isNewSession ? "" : "Quarterly follow-up", contactID: "", groupID: "", content: isNewSession ? stored[sessionID]?.at(-1)?.content ?? "" : "", lastMessageTime: isNewSession ? stored[sessionID]?.at(-1)?.time ?? "" : "" });
    }
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    if (path.endsWith("/submessages")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/sessions")) {
      const input = stored["new-room"]?.[0];
      if (!input) return ok({ items: [], pagination: {} });
      return new Promise((resolve) => {
        respondWithNewSession = () => resolve(ok({
          items: [{ id: input.sessionID, name: "", content: input.content, lastMessageTime: input.time, running: true }],
          pagination: {},
        }));
      });
    }
    if (path.endsWith("/messages")) {
      const sessionID = opts.params?.path?.sessionID ?? "";
      const snapshot = [...(stored[sessionID] ?? [])];
      return new Promise((resolve) => {
        const read: Read = { snapshot, respond: (items, pagination = {}) => resolve(ok({ items: items ?? snapshot, pagination })) };
        reads.push(read);
        if (autoRespond) read.respond();
      });
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  vi.spyOn(client, "POST").mockImplementation((async (_path: string, opts: { signal: AbortSignal }) => {
    stream.signal = opts.signal;
    const body = new ReadableStream<Uint8Array>({ start(controller) {
      const frame = (event: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(event)}\n\n`));
      stream.frame = frame;
      stream.finish = () => { frame({ type: "done" }); controller.close(); };
      opts.signal.addEventListener("abort", () => controller.error(opts.signal.reason));
    } });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);
});

afterEach(() => {
  cleanup();
  delete window.morningBridge;
  localStorage.removeItem("morning-chat-history-open");
  vi.restoreAllMocks();
});

/** setup mounts the page at `path` behind the same routes the app uses. */
function setup(path: string, history = createMemoryHistory({ initialEntries: [path] })) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const list = createRoute({ getParentRoute: () => root, path: "/assistant", component: AssistantPage });
  const session = createRoute({ getParentRoute: () => list, path: "$sessionID" });
  const router = createRouter({ routeTree: root.addChildren([list.addChildren([session])]), history });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return queryClient;
}

async function setPromptText(editor: HTMLElement, text: string) {
  await act(async () => {
    const p = editor.querySelector("p") ?? editor;
    p.textContent = text;
    const sel = window.getSelection();
    if (sel) {
      const range = document.createRange();
      if (p.firstChild) {
        range.setStart(p.firstChild, text.length);
        range.collapse(true);
      } else {
        range.setStart(p, 0);
        range.collapse(true);
      }
      sel.removeAllRanges();
      sel.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    }
    await Promise.resolve();
    await Promise.resolve();
  });
}

/** submit types an input and presses the send button. */
async function submit(text: string) {
  const editor = await waitFor(() => screen.getByRole("textbox", { name: assistantText.message }));
  await setPromptText(editor, text);
  const sendBtn = await waitFor(() => {
    const btn = screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement;
    expect(btn.disabled).toBe(false);
    return btn;
  });
  fireEvent.click(sendBtn);
  await waitFor(() => expect(stream.frame).toBeDefined());
}

/** publish hands a stored message to the socket subscribers. */
async function publish(data: Message) {
  await act(async () => listeners.forEach((fn) => fn({ id: `event-${data.id}`, source: `/chat/sessions/${data.sessionID}`, type: "message.created", data })));
}

it.each([false, true])("anchors the reading row while loading older messages then closes the stream on switch (reply grows=%s)", async (grows) => {
  stored.other = [message("other-input", "other history", "other")];
  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  setup("/assistant/room", history);
  await waitFor(() => expect(reads[0]).toBeDefined());
  const latest = message("latest", "current history");
  const reply = { ...message("reply", ""), isSelf: false, status: "running", replyTo: latest.id };
  await act(async () => reads[0].respond([latest], { has_more_before: true, before_cursor: "older" }));
  await submit("first pending input");
  const old = stream.signal!;
  expect(old.aborted).toBe(false);
  const delta = (text: string) => act(async () => stream.frame!({ type: "submessage.delta", messageID: "reply", submessageID: "text", blockType: "text", delta: text }));
  if (grows) {
    await act(async () => stream.frame!({ type: "message", messageID: "reply", message: reply }));
    await delta("partial reply");
    await screen.findByText("partial reply");
  } else expect(screen.getByText("first pending input")).toBeTruthy();
  const viewport = document.querySelector<HTMLDivElement>("[data-assistant-transcript]")!;
  const readingRow = () => [...viewport.firstElementChild!.children].find(row => row.contains(screen.getByText("current history")))!;
  const row = readingRow();
  const above = () => row.previousElementSibling?.textContent?.includes("older history") ? 180 : 0;
  vi.spyOn(row, "getBoundingClientRect").mockImplementation(() => DOMRect.fromRect({ y: 20 + above() - viewport.scrollTop, height: 80 }));
  Object.defineProperties(viewport, {
    scrollHeight: { get: () => 600 + above() + (screen.queryByText("partial reply grows") ? 72 : 0) }, clientHeight: { value: 160 },
  });
  viewport.scrollTop = 10;
  fireEvent.scroll(viewport);
  expect(row.getBoundingClientRect().top).toBe(10);
  await waitFor(() => expect(reads[1]).toBeDefined());
  if (grows) {
    await delta(" grows");
    await screen.findByText("partial reply grows");
    expect(row.getBoundingClientRect().top).toBe(10);
  }
  await act(async () => reads[1].respond([message("earlier", "older history")]));
  await screen.findByText("older history");
  expect(viewport.scrollTop).toBe(190);
  expect(readingRow()).toBe(row);
  expect(row.getBoundingClientRect().top).toBe(10);
  autoRespond = true;
  await act(async () => history.push("/assistant/other"));
  await screen.findByText("other history");
  expect(old.aborted).toBe(true);
  expect(screen.queryByText("first pending input")).toBeNull();
  await submit("second pending input");
  expect(await screen.findByText("second pending input")).toBeTruthy();
  expect(stream.signal!.aborted).toBe(false);
});

it("keeps the history read running while the stream sends input, and shows both", async () => {
  const old = message("old", "existing history");
  const sent = message("new", "new input");
  stored.room = [old];
  const queryClient = setup("/assistant/room");
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    await submit("new input");
    stored.room = [old, sent];
    await act(async () => stream.frame!({ type: "sent", messages: [sent] }));

    await waitFor(() => expect(screen.getByText("new input")).toBeTruthy());

    await publish(sent);

    await act(async () => reads[0].respond());
    autoRespond = true;
    await act(async () => reads.forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("existing history")).toBeTruthy());
    expect(screen.getByText("new input")).toBeTruthy();

    await act(async () => stream.finish!());
    await waitFor(() => expect(reads.length).toBeGreaterThanOrEqual(3));
    await act(async () => reads.forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("existing history")).toBeTruthy());
    expect(screen.getByText("new input")).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it("shows the first input of a new conversation before its history read exists", async () => {
  const sent = { ...message("new", "first input", "new-room"), time: new Date().toISOString() };
  const queryClient = setup("/assistant");
  try {
    await submit("first input");
    stored["new-room"] = [sent];
    await act(async () => stream.frame!({ type: "sent", messages: [{ ...sent, isSelf: false, media: undefined }] }));

    await waitFor(() => expect(document.querySelector('[data-mid="new"]')).toBeTruthy());
    expect(document.querySelector('[data-mid="new"]')?.firstElementChild?.className).toContain("items-end");
    const sessionLink = await screen.findByRole("link", { name: /first input/ });
    expect(sessionLink.parentElement?.className).toContain("sidebar-active");
    expect(sessionLink.parentElement?.className).not.toContain("hover:bg-hover");
    expect(within(sessionLink).getByLabelText(assistantText.running)).toBeTruthy();
    expect(sessionLink.textContent).not.toContain(assistantText.today);
    await act(async () => respondWithNewSession?.());
    await act(async () => stream.finish!());
    await waitFor(() => expect(reads.length).toBeGreaterThan(0));
    autoRespond = true;
    await act(async () => reads.forEach((read) => read.respond()));
    await waitFor(() => expect(document.querySelector('[data-mid="new"]')).toBeTruthy());
  } finally {
    queryClient.clear();
  }
});

it("keeps the focused composer editor mounted through the first send", async () => {
  const queryClient = setup("/assistant");
  try {
    const beforeEditor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(beforeEditor, "first focused message");
    beforeEditor.focus();
    expect(document.activeElement).toBe(beforeEditor);

    fireEvent.keyDown(beforeEditor, { key: "Enter" });
    await waitFor(() => expect(stream.frame).toBeDefined());
    expect(screen.getByRole("textbox", { name: assistantText.addInstruction })).toBe(beforeEditor);
    expect(document.activeElement).toBe(beforeEditor);
    await act(async () => stream.frame!({ type: "sent", messages: [{ ...message("first", "first focused message", "new-focused-room"), isSelf: true }] }));

    const afterEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    expect(afterEditor).toBe(beforeEditor);
    expect(document.activeElement).toBe(beforeEditor);
    expect(stream.signal?.aborted).toBe(false);
  } finally {
    await act(async () => stream.finish?.());
    queryClient.clear();
  }
});

it("defaults history sidebar closed on first visit, persists expansion, and shows one new conversation action in header when collapsed or sidebar when expanded", async () => {
  const originalPlatform = Object.getOwnPropertyDescriptor(window.navigator, "platform");
  const originalUAData = Object.getOwnPropertyDescriptor(window.navigator, "userAgentData");
  const setPlatform = (platform: string) => {
    Object.defineProperty(window.navigator, "userAgentData", { configurable: true, value: undefined });
    Object.defineProperty(window.navigator, "platform", { configurable: true, value: platform });
  };
  try {
    autoRespond = true;
    localStorage.removeItem("morning-chat-history-open");
    setPlatform("Win32");
    setup("/assistant");
    const initialHeaderAction = await screen.findByRole("link", { name: assistantText.newConversation });
    expect(initialHeaderAction.closest("aside")).toBeNull();
    expect(document.querySelector("aside")).toBeNull();

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", metaKey: true, shiftKey: true });
    expect(screen.getByRole("link", { name: assistantText.newConversation }).closest("aside")).toBeNull();

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    const sidebarAction = await screen.findByRole("link", { name: assistantText.newConversation });
    expect(sidebarAction.closest("aside")).toBeTruthy();
    expect(localStorage.getItem("morning-chat-history-open")).toBe("true");
    expect(screen.getAllByRole("link", { name: assistantText.newConversation })).toHaveLength(1);

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    const headerAction = await screen.findByRole("link", { name: assistantText.newConversation });
    expect(headerAction.closest("aside")).toBeNull();
    expect(localStorage.getItem("morning-chat-history-open")).toBe("false");
    expect(screen.getAllByRole("link", { name: assistantText.newConversation })).toHaveLength(1);

    setPlatform("MacIntel");
    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    expect(screen.getByRole("link", { name: assistantText.newConversation }).closest("aside")).toBeNull();

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", metaKey: true, shiftKey: true });
    const reopenedSidebarAction = await screen.findByRole("link", { name: assistantText.newConversation });
    expect(reopenedSidebarAction.closest("aside")).toBeTruthy();
    expect(localStorage.getItem("morning-chat-history-open")).toBe("true");
  } finally {
    if (originalPlatform) Object.defineProperty(window.navigator, "platform", originalPlatform);
    else delete (window.navigator as unknown as Record<string, unknown>).platform;
    if (originalUAData) Object.defineProperty(window.navigator, "userAgentData", originalUAData);
    else delete (window.navigator as unknown as Record<string, unknown>).userAgentData;
  }
});

it("keeps the input the stream shows while its history read runs, and confirms it without the socket", async () => {
  const old = message("old", "existing history");
  const sent = message("new", "new input");
  stored.room = [old];
  const queryClient = setup("/assistant/room");
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    await submit("new input");
    stored.room = [old, sent];
    await act(async () => stream.frame!({ type: "sent", messages: [sent] }));
    await waitFor(() => expect(screen.getByText("new input")).toBeTruthy());

    await act(async () => reads[0].respond());
    await waitFor(() => expect(reads).toHaveLength(2));
    await waitFor(() => expect(screen.getByText("existing history")).toBeTruthy());
    expect(screen.queryByText("new input")).toBeTruthy();

    await act(async () => reads[1].respond());
    await waitFor(() => expect(queryClient.isFetching({ queryKey: ["chat-messages", "room"] })).toBe(0));
    expect(screen.getByText("existing history")).toBeTruthy();
    expect(screen.queryByText("new input")).toBeTruthy();
  } finally {
    queryClient.clear();
  }
});

it("keeps the input displayed while the follow-up read runs, then takes that read's result", async () => {
  const old = message("old", "existing history");
  const sent = message("new", "new input");
  stored.room = [old];
  const queryClient = setup("/assistant/room");
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    await submit("new input");
    stored.room = [old, sent];
    await act(async () => stream.frame!({ type: "sent", messages: [sent] }));
    await waitFor(() => expect(screen.getByText("new input")).toBeTruthy());
    await publish(sent);

    await act(async () => reads[0].respond());
    await waitFor(() => expect(reads).toHaveLength(2));
    await waitFor(() => expect(screen.getByText("existing history")).toBeTruthy());
    expect(screen.queryByText("new input")).toBeTruthy();

    await act(async () => reads[1].respond([old]));
    await waitFor(() => expect(screen.getByText("existing history")).toBeTruthy());
    expect(queryClient.isFetching({ queryKey: ["chat-messages", "room"] })).toBe(0);
    expect(screen.queryByText("new input")).toBeNull();
  } finally {
    queryClient.clear();
  }
});

it("renders monochrome Morning logo and unified 896px empty state, hides More menu on blank /assistant, and keeps Rename + separator + Delete on session pages without settled turns", async () => {
  autoRespond = true;
  const blank = setup("/assistant");
  try {
    await screen.findByRole("textbox", { name: assistantText.message });
    const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
    expect(within(header).queryByRole("button", { name: shellText("ShellPageActions") })).toBeNull();
    expect(screen.queryByRole("button", { name: /Assistant settings|助手设置/ })).toBeNull();
    const logo = document.querySelector<SVGSVGElement>("[data-morning-logo]");
    expect(logo).toBeTruthy();
    expect(logo?.getAttribute("fill")).toBe("currentColor");
    const empty = document.querySelector<HTMLElement>("[data-assistant-empty]");
    expect(empty?.className).toContain("max-w-(--doc-width)");
  } finally {
    blank.clear();
    cleanup();
  }

  const sessionQC = setup("/assistant/room");
  try {
    expect(await screen.findByRole("heading", { name: "Quarterly follow-up" })).toBeTruthy();
    const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
    fireEvent.keyDown(within(header).getByRole("button", { name: shellText("ShellPageActions") }), { key: "ArrowDown" });
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((el) => el.textContent?.trim())).toEqual([assistantText.rename, assistantText.delete]);
    expect(screen.getByRole("separator")).toBeTruthy();
  } finally {
    sessionQC.clear();
  }
});

it("updates permission mode, model, and reasoning directly from the Assistant composer via shared chat-config cache", async () => {
  let currentConfig = {
    modelID: "",
    reasoning: "" as "" | "off" | "low" | "medium" | "high",
    permissionMode: "standard" as "read_only" | "standard" | "full_access",
    recentMessages: 20,
    maxSteps: 32,
    timeoutSeconds: 1800,
  };
  const opusInfo: AvailableModel["info"] = {
    id: "anthropic/claude-opus-4.5",
    name: "Claude Opus 4.5",
    kind: "llm",
    contextWindow: 200000,
    maxOutputTokens: 16384,
    streaming: true,
    structuredOutput: true,
    thinking: true,
    reasoningLevels: [],
    fast: false,
    toolCalling: true,
    inputModalities: ["text", "image"],
    assumed: [],
  };
  const models: AvailableModel[] = [{
    info: opusInfo,
    providers: [{ providerID: "anthropic", providerName: "Anthropic", weight: 1, disabled: false, info: opusInfo }],
  }];
  vi.mocked(client.GET).mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/config") return ok(currentConfig);
    if (path === "/api/v1/models") return ok({ items: models });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "anthropic/claude-opus-4.5" });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
    currentConfig = { ...currentConfig, ...opts.body } as typeof currentConfig;
    return ok(currentConfig);
  }) as never);

  const queryClient = setup("/assistant");
  try {
    const modelTrigger = await screen.findByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("Claude Opus 4.5"));

    const permTrigger = document.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    expect(permTrigger.getAttribute("data-value")).toBe("standard");
    fireEvent.click(permTrigger);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionReadOnly) }));
    await waitFor(() => expect(permTrigger.getAttribute("data-value")).toBe("read_only"));
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", { body: { permissionMode: "read_only" } });

    fireEvent.click(modelTrigger);
    const reasoningSlider = await screen.findByRole("slider", { name: assistantText.reasoningEffort });
    fireEvent.keyDown(reasoningSlider, { key: "End" });
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { reasoning: "high" } }));
    await waitFor(() => expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningHigh}`));
  } finally {
    queryClient.clear();
  }
});

it("shows unconsumed input and restores it for an explicit resend", async () => {
  stored.room = [{ ...message("unused", "also check yesterday"), status: "unconsumed", media: [{ type: "image", url: "media://image", name: "yesterday.png", mimeType: "image/png", size: 0 }] }];
  autoRespond = true;
  setup("/assistant/room");
  await screen.findByText(assistantText.notProcessed);
  fireEvent.click(screen.getByRole("button", { name: chatText.editAndResend }));
  expect(screen.getByRole("textbox", { name: assistantText.message }).textContent).toBe("also check yesterday");
  expect(stream.frame).toBeUndefined();
  fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
  await waitFor(() => expect(client.POST).toHaveBeenCalledWith("/api/v1/chat/messages", expect.objectContaining({ body: expect.objectContaining({ sessionID: "room", stream: true, contents: [{ type: "text", content: "also check yesterday", media: stored.room[0].media }] }) })));
  await act(async () => stream.finish?.());
});

it("uploads an Assistant attachment once and sends it in the message media", async () => {
  autoRespond = true;
  const file = { handle: "opaque-test-handle", name: "synthetic.pdf", size: 5 };
  const ref = "media://file_0000000000e008000000000017";
  const uploaded = { ref, name: file.name, mimeType: "application/pdf", size: file.size };
  const attachments = [{ type: "file", url: ref, name: file.name, mimeType: uploaded.mimeType, size: file.size }];
  const response = { status: 200, statusText: "OK", headers: { "content-type": "application/json" }, body: btoa(JSON.stringify({ code: "ok", data: uploaded })) };
  window.morningBridge = {
    version: 1, localAdministrator: true, request: vi.fn(), stream: vi.fn(), events: vi.fn(), chooseFiles: vi.fn(async () => ({ files: [file] })),
    uploadFile: vi.fn(async () => {}),
    channel: <T,>() => ({ close: vi.fn(), async *[Symbol.asyncIterator]() { yield { progress: file.size, total: file.size, response } as T; } }),
    uploadBytes: vi.fn(),
  };
  setup("/assistant/room");
  fireEvent.click(await screen.findByRole("button", { name: shellText("AssistantAttach") }));
  await screen.findByText("synthetic.pdf");
  await submit("summarize this");
  expect(client.POST).toHaveBeenCalledWith("/api/v1/chat/messages", expect.objectContaining({ body: expect.objectContaining({ sessionID: "room", stream: true, contents: [{ type: "text", content: "summarize this", media: attachments }] }) }));
  const sent = { ...message("w4-sent", "summarize this"), media: attachments };
  stored.room = [sent];
  await act(async () => stream.frame!({ type: "sent", messages: [{ ...sent, isSelf: false, media: undefined }] }));
  expect((await screen.findByRole("link", { name: /synthetic\.pdf/ })).getAttribute("href")).toBe("/files/file_0000000000e008000000000017");
  expect(window.morningBridge.uploadFile).toHaveBeenCalledTimes(1);
  await act(async () => stream.finish?.());
});

it("removes a rejected steer from events and keeps its draft on non-409 error", async () => {
  autoRespond = true;
  setup("/assistant/room");
  await submit("original");
  let rejectSend: (() => void) | undefined;
  vi.spyOn(client, "POST").mockImplementation((() => new Promise((resolve) => {
    rejectSend = () => resolve({ error: { code: "common.internal", message: "Backend failed" }, response: new Response(null, { status: 500 }) });
  })) as never);
  const draft = screen.getByRole("textbox", { name: assistantText.addInstruction });
  await setPromptText(draft, "late correction");
  fireEvent.keyDown(draft, { key: "Enter", metaKey: true });
  await waitFor(() => expect(rejectSend).toBeDefined());
  await publish(message("rejected", "late correction"));
  expect(screen.getByText("late correction", { selector: "div" })).toBeTruthy();
  await act(async () => listeners.forEach((fn) => fn({ id: "removed", source: "/chat/sessions/room", type: "message.removed", data: { sessionID: "room", id: "rejected" } })));
  await act(async () => rejectSend?.());
  await waitFor(() => expect(document.querySelector("[data-queue-state='failed']")?.textContent).toContain("late correction"));
  expect(screen.queryByText("late correction", { selector: "div" })).toBeNull();
  await act(async () => stream.finish?.());
});

it("keeps the unconsumed outcome when an older acceptance frame arrives late", async () => {
  autoRespond = true;
  setup("/assistant/room");
  await submit("start");
  const unused = { ...message("late", "also check yesterday"), status: "unconsumed" };
  await publish(unused);
  await screen.findByText(assistantText.notProcessed);
  await act(async () => stream.frame?.({ type: "sent", messages: [message("late", "also check yesterday")] }));
  expect(screen.getByText(assistantText.notProcessed)).toBeTruthy();
  await act(async () => stream.finish?.());
});

it.each(["picker-first", "assistant-first"] as const)("shares the ['models'] cache shape between ModelSelect and Assistant composer (%s)", async (order) => {
  const makeModel = (id: string, name: string): AvailableModel => ({
    info: {
      id,
      name,
      kind: "llm",
      contextWindow: 128000,
      maxOutputTokens: 8192,
      streaming: true,
      structuredOutput: true,
      thinking: false,
      reasoningLevels: [],
      fast: false,
      toolCalling: true,
      inputModalities: ["text"],
      assumed: [],
    },
    providers: [],
  });
  const models: AvailableModel[] = [
    makeModel("gpt-4.1", "GPT-4.1"),
    makeModel("claude-sonnet", "Claude Sonnet"),
  ];
  let config = { modelID: "", reasoning: "" as const, permissionMode: "standard" as const, recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 };
  let modelGets = 0;
  vi.mocked(client.GET).mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/config") return ok(config);
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/models") {
      modelGets++;
      return ok({ items: models });
    }
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/tools" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
    config = { ...config, ...opts.body } as typeof config;
    return ok(config);
  }) as never);

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const list = createRoute({ getParentRoute: () => root, path: "/assistant", component: AssistantPage });
  const session = createRoute({ getParentRoute: () => list, path: "$sessionID" });
  const router = createRouter({ routeTree: root.addChildren([list.addChildren([session])]), history: createMemoryHistory({ initialEntries: ["/assistant"] }) });

  const pickModel = async (trigger: HTMLElement, searchText: string, optionPattern: RegExp) => {
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);
    const searchInput = await screen.findByPlaceholderText(operationsControlsText.searchIdsOrNames);
    fireEvent.change(searchInput, { target: { value: searchText } });
    const option = await screen.findByRole("option", { name: optionPattern });
    fireEvent.click(option);
  };

  try {
    if (order === "picker-first") {
      const picker = render(
        <QueryClientProvider client={queryClient}>
          <ModelSelect aria-label="Standalone model" value="" onChange={() => {}} />
        </QueryClientProvider>,
      );
      const standaloneTrigger = screen.getByRole("combobox", { name: "Standalone model" });
      await waitFor(() => expect((standaloneTrigger as HTMLButtonElement).disabled).toBe(false));
      fireEvent.click(standaloneTrigger);
      expect(await screen.findByRole("option", { name: /GPT-4\.1.*gpt-4\.1/ })).toBeTruthy();
      picker.unmount();

      render(
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );
      const composerModel = await screen.findByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
      await pickModel(composerModel, "claude sonnet", /Claude Sonnet.*claude-sonnet/);
      await waitFor(() => expect(composerModel.getAttribute("data-value")).toBe("claude-sonnet"));
      expect(composerModel.textContent).toContain("Claude Sonnet");
    } else {
      const assistant = render(
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );
      const composerModel = await screen.findByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
      await pickModel(composerModel, "gpt 4.1", /GPT-4\.1.*gpt-4\.1/);
      await waitFor(() => expect(composerModel.getAttribute("data-value")).toBe("gpt-4.1"));
      expect(composerModel.textContent).toContain("GPT-4.1");
      assistant.unmount();

      const onChange = vi.fn();
      render(
        <QueryClientProvider client={queryClient}>
          <ModelSelect aria-label="Standalone model" value="" onChange={onChange} />
        </QueryClientProvider>,
      );
      const standaloneTrigger = screen.getByRole("combobox", { name: "Standalone model" });
      await pickModel(standaloneTrigger, "claude", /Claude Sonnet.*claude-sonnet/);
      expect(onChange).toHaveBeenCalledWith("claude-sonnet");
    }

    const cached = queryClient.getQueryData(["models"]);
    expect(Array.isArray(cached)).toBe(true);
    expect(cached).toEqual(models);
    expect(modelGets).toBe(1);
  } finally {
    queryClient.clear();
  }
});

it("keeps the Stop button visible from server running state and supports inline rename and delete", async () => {
  autoRespond = true;
  let runningState = true;
  vi.mocked(client.GET).mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string>; query?: Record<string, string> } }) => {
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "room", name: "Quarterly follow-up", running: runningState });
    if (path === "/api/v1/chat/sessions") return ok({ items: [{ id: "room", name: "Quarterly follow-up", content: "hi", running: runningState, lastMessageTime: new Date().toISOString() }], pagination: {} });
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    if (path.endsWith("/messages")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path} ${JSON.stringify(opts)}`);
  }) as never);
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({ id: "room", name: "Renamed plan", running: true }) as never);
  const del = vi.spyOn(client, "DELETE").mockResolvedValue(ok(null) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  setup("/assistant/room", history);

  expect(await screen.findByRole("button", { name: assistantText.stopReply })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "Quarterly follow-up" }));
  const renameInput = await screen.findByRole("textbox", { name: assistantText.renameConversation });
  fireEvent.change(renameInput, { target: { value: "Renamed plan" } });
  fireEvent.keyDown(renameInput, { key: "Enter" });
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", { params: { path: { sessionID: "room" } }, body: { name: "Renamed plan" } }));

  fireEvent.keyDown(screen.getByRole("button", { name: shellText("ShellPageActions") }), { key: "ArrowDown" });
  fireEvent.click(await screen.findByRole("menuitem", { name: assistantText.delete }));
  expect(await screen.findByText(assistantText.deleteRunningHint)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: assistantText.deleteConversationAction }));
  await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", { params: { path: { sessionID: "room" } } }));
  runningState = false;
});

it("keeps the inline rename input mounted and focused when started from the header More menu", async () => {
  autoRespond = true;
  vi.mocked(client.GET).mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string>; query?: Record<string, string> } }) => {
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "room", name: "Quarterly follow-up", running: false });
    if (path === "/api/v1/chat/sessions") return ok({ items: [{ id: "room", name: "Quarterly follow-up", content: "hi", running: false, lastMessageTime: new Date().toISOString() }], pagination: {} });
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    if (path.endsWith("/messages")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path} ${JSON.stringify(opts)}`);
  }) as never);
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({ id: "room", name: "Renamed from menu", running: false }) as never);

  const user = userEvent.setup();
  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  setup("/assistant/room", history);

  await screen.findByRole("button", { name: "Quarterly follow-up" });
  await user.click(screen.getByRole("button", { name: shellText("ShellPageActions") }));
  await user.click(await screen.findByRole("menuitem", { name: assistantText.rename }));

  const renameInput = await screen.findByRole("textbox", { name: assistantText.renameConversation });
  await waitFor(() => expect(document.activeElement).toBe(renameInput));
  await user.clear(renameInput);
  await user.type(renameInput, "Renamed from menu{Enter}");
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", { params: { path: { sessionID: "room" } }, body: { name: "Renamed from menu" } }));
});

it("selects an @ contact with avatar into an inline mention pill, submits canonical Markdown, and renders an avatar chip in the user bubble", async () => {
  autoRespond = true;
  const aliceURI = "morning://channels/work/contacts/alice";
  const avatarURL = "media://file_0000000000e008000000000007";
  vi.mocked(client.GET).mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/models" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: opts.params?.path?.sessionID ?? "room", name: "Team sync", running: false });
    if (path === "/api/v1/directory") {
      return ok({
        items: [
          {
            identityURI: aliceURI,
            channelID: "work",
            channelType: "lark",
            kind: "contact",
            sourceID: "alice",
            name: "Alice Chen",
            remark: "Design",
            avatarURL,
            refCount: 2,
            orphaned: false,
          },
        ],
        pagination: {},
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/library/nodes") return ok([]);
    if (path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/messages")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const queryClient = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    editor.focus();
    await setPromptText(editor, "Ask @");

    const aliceOpt = await screen.findByRole("option", { name: /Alice Chen/ });
    expect(aliceOpt.querySelector("img")?.getAttribute("src")).toBe("/files/file_0000000000e008000000000007");
    fireEvent.click(aliceOpt);

    const pill = editor.querySelector<HTMLElement>('[data-mention-pill][data-mention-kind="contact"]');
    expect(pill).toBeTruthy();
    expect(pill?.querySelector("img")?.getAttribute("src")).toBe("/files/file_0000000000e008000000000007");
    expect(editor.textContent).not.toContain("morning://");

    fireEvent.keyDown(editor, { key: "Enter" });
    await waitFor(() =>
      expect(client.POST).toHaveBeenCalledWith(
        "/api/v1/chat/messages",
        expect.objectContaining({
          body: expect.objectContaining({
            sessionID: "room",
            stream: true,
            contents: [{ type: "text", content: `Ask @[Alice Chen](${aliceURI})`, media: [] }],
          }),
        }),
      ),
    );

    const transcript = document.querySelector<HTMLElement>("[data-assistant-transcript]")!;
    await waitFor(() => {
      const chip = transcript.querySelector<HTMLElement>('[data-mention-kind="identity"]');
      expect(chip).toBeTruthy();
      expect(chip?.textContent).toContain("Alice Chen");
      expect(chip?.querySelector("img")?.getAttribute("src")).toBe("/files/file_0000000000e008000000000007");
    });
    expect(transcript.textContent).not.toContain("morning://");
  } finally {
    await act(async () => stream.finish?.());
    queryClient.clear();
  }
});

it("keeps visible editor text and next POST identical when IME commit collides with a steer failure recovery (M1)", async () => {
  autoRespond = true;
  const queryClient = setup("/assistant/room");
  try {
    await submit("original");

    const steerPayloads: string[] = [];
    let rejectFirstSteer: (() => void) | undefined;
    vi.spyOn(client, "POST").mockImplementation(((path: string, opts: { body?: { contents?: Array<{ content?: string }> } }) => {
      if (path === "/api/v1/chat/messages") {
        const content = opts?.body?.contents?.[0]?.content ?? "";
        steerPayloads.push(content);
        if (steerPayloads.length === 1) {
          return new Promise((resolve) => {
            rejectFirstSteer = () =>
              resolve({ error: { code: "common.internal", message: "Temporary failure" }, response: new Response(null, { status: 500 }) });
          });
        }
        return Promise.resolve(ok({ messages: [message("steer-ok", content)] }));
      }
      throw Error(`Unexpected POST ${path}`);
    }) as never);

    const draft = await screen.findByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(draft, "old failed request");
    fireEvent.keyDown(draft, { key: "Enter", metaKey: true });
    await waitFor(() => expect(rejectFirstSteer).toBeDefined());
    await waitFor(() => expect(draft.textContent).toBe(""));

    fireEvent(draft, new Event("compositionstart", { bubbles: true }));
    await act(async () => {
      rejectFirstSteer?.();
      await Promise.resolve();
    });

    await act(async () => {
      const p = draft.querySelector("p")!;
      p.textContent = "新的";
      const sel = window.getSelection();
      if (sel && p.firstChild) {
        const range = document.createRange();
        range.setStart(p.firstChild, 2);
        range.collapse(true);
        sel.removeAllRanges();
        sel.addRange(range);
      }
      const compEnd = new Event("compositionend", { bubbles: true });
      Object.defineProperty(compEnd, "timeStamp", { value: 1000 });
      fireEvent(draft, compEnd);
      await Promise.resolve();
      await Promise.resolve();
    });
    const afterCommit = Date.now();
    await waitFor(() => expect(Date.now() - afterCommit).toBeGreaterThanOrEqual(70));

    expect(draft.textContent).toBe("新的");
    const enterEvent = new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(enterEvent, "timeStamp", { value: 1100 });
    fireEvent(draft, enterEvent);

    await waitFor(() => expect(steerPayloads).toHaveLength(2));
    expect(steerPayloads).toEqual(["old failed request", "新的"]);

    let rejectThirdSteer: (() => void) | undefined;
    vi.spyOn(client, "POST").mockImplementation(((path: string) => {
      if (path === "/api/v1/chat/messages") {
        return new Promise((resolve) => {
          rejectThirdSteer = () =>
            resolve({ error: { code: "common.internal", message: "Temporary failure" }, response: new Response(null, { status: 500 }) });
        });
      }
      throw Error(`Unexpected POST ${path}`);
    }) as never);

    await setPromptText(draft, "restore me on cancel");
    const sendThird = new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(sendThird, "timeStamp", { value: 1200 });
    fireEvent(draft, sendThird);
    await waitFor(() => expect(rejectThirdSteer).toBeDefined());
    await waitFor(() => expect(draft.textContent).toBe(""));

    fireEvent(draft, new Event("compositionstart", { bubbles: true }));
    await act(async () => {
      rejectThirdSteer?.();
      await Promise.resolve();
    });
    expect(draft.textContent).toBe("");

    await act(async () => {
      const cancelCompEnd = new Event("compositionend", { bubbles: true });
      Object.defineProperty(cancelCompEnd, "timeStamp", { value: 1300 });
      fireEvent(draft, cancelCompEnd);
      await Promise.resolve();
      await Promise.resolve();
    });
    const afterCancel = Date.now();
    await waitFor(() => expect(Date.now() - afterCancel).toBeGreaterThanOrEqual(70));
    expect(draft.textContent).toBe("");
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("restore me on cancel"));
  } finally {
    await act(async () => stream.finish?.());
    queryClient.clear();
  }
});

it("submits exact canonical group and encoded-paren library mentions when steering a running turn (M6)", async () => {
  autoRespond = true;
  const queryClient = setup("/assistant/room");
  try {
    await submit("start run");
    const steerPost = vi.spyOn(client, "POST").mockResolvedValue(ok({ messages: [] }) as never);

    const draft = await screen.findByRole("textbox", { name: assistantText.addInstruction });
    const canonical =
      "Ask @[Morning Design](morning://channels/work/groups/design) about @[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md)";
    const paste = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(paste, "clipboardData", {
      value: { files: [], getData: (type: string) => (type === "text/plain" ? canonical : "") },
    });
    fireEvent(draft, paste);

    expect(draft.querySelectorAll("[data-mention-pill]")).toHaveLength(2);
    expect(draft.textContent).not.toContain("morning://");
    expect(draft.textContent).not.toContain("library://");

    fireEvent.keyDown(draft, { key: "Enter", metaKey: true });
    await waitFor(() =>
      expect(steerPost).toHaveBeenCalledWith(
        "/api/v1/chat/messages",
        expect.objectContaining({
          body: expect.objectContaining({
            sessionID: "room",
            contents: [{ type: "text", content: canonical, media: [] }],
          }),
        }),
      ),
    );
  } finally {
    await act(async () => stream.finish?.());
    queryClient.clear();
  }
});

it("cleans canonical and truncated mention Markdown in sessionDisplayTitle without eating ordinary text (M8)", () => {
  expect(
    sessionDisplayTitle({
      name: "",
      content:
        "Prepare a review brief for @[Alice Chen](morning://channels/work/contacts/alice) and @[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md)",
    }),
  ).toBe("Prepare a review brief for @Alice Chen and @Q4 Plan v2");

  expect(
    sessionDisplayTitle({
      name: "",
      content: "Prepare a review brief for @[Ali",
    }),
  ).toBe("Prepare a review brief for @Ali");

  expect(
    sessionDisplayTitle({
      name: "",
      content: "Prepare a review brief for @[Alice Chen](morning://channels/wo",
    }),
  ).toBe("Prepare a review brief for @Alice Chen");

  expect(
    sessionDisplayTitle({
      name: "",
      content: "Prepare a review brief for @[Alice Chen]…",
    }),
  ).toBe("Prepare a review brief for @Alice Chen…");

  expect(
    sessionDisplayTitle({
      name: "Explicit Custom Name",
      content: "Prepare a review brief for @[Ali",
    }),
  ).toBe("Explicit Custom Name");

  expect(
    sessionDisplayTitle({
      name: "",
      content: "Keep user@example.com and @[literal](https://example.com) untouched",
    }),
  ).toBe("Keep user@example.com and @[literal](https://example.com) untouched");
});

it("wires sessionID into ComposerBox so Session A edits call PUT /chat/sessions/{A} while blank /assistant updates /chat/config with zero success toasts", async () => {
  autoRespond = true;
  const models: AvailableModel[] = [
    {
      info: {
        id: "openai/gpt-6-sol",
        name: "GPT-6 Sol",
        kind: "llm",
        contextWindow: 200000,
        maxOutputTokens: 16384,
        streaming: true,
        structuredOutput: true,
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        toolCalling: true,
        inputModalities: ["text", "image", "file"],
        assumed: [],
      },
      providers: [
        {
          providerID: "openai",
          providerName: "OpenAI",
          weight: 1,
          disabled: false,
          info: {
            id: "openai/gpt-6-sol",
            name: "GPT-6 Sol",
            kind: "llm",
            contextWindow: 200000,
            maxOutputTokens: 16384,
            streaming: true,
            structuredOutput: true,
            thinking: true,
            reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
            fast: true,
            toolCalling: true,
            inputModalities: ["text", "image", "file"],
            assumed: [],
          },
        },
      ],
    },
    {
      info: {
        id: "anthropic/claude-opus-5.5",
        name: "Claude Opus 5.5",
        kind: "llm",
        contextWindow: 200000,
        maxOutputTokens: 16384,
        streaming: true,
        structuredOutput: true,
        thinking: true,
        reasoningLevels: ["low", "medium", "high", "xhigh", "max"],
        fast: true,
        toolCalling: true,
        inputModalities: ["text", "image", "file"],
        assumed: [],
      },
      providers: [
        {
          providerID: "anthropic",
          providerName: "Anthropic",
          weight: 1,
          disabled: false,
          info: {
            id: "anthropic/claude-opus-5.5",
            name: "Claude Opus 5.5",
            kind: "llm",
            contextWindow: 200000,
            maxOutputTokens: 16384,
            streaming: true,
            structuredOutput: true,
            thinking: true,
            reasoningLevels: ["low", "medium", "high", "xhigh", "max"],
            fast: true,
            toolCalling: true,
            inputModalities: ["text", "image", "file"],
            assumed: [],
          },
        },
      ],
    },
  ];
  const chatConfig = {
    modelID: "openai/gpt-6-sol",
    reasoning: "xhigh" as const,
    fastMode: false,
    permissionMode: "standard" as const,
    recentMessages: 20,
    maxSteps: 32,
    timeoutSeconds: 1800,
  };
  const sessionStore: Record<string, { id: string; name: string; content: string; modelID: string; reasoning: string; fastMode: boolean }> = {
    sess_a: { id: "sess_a", name: "Session A", content: "A", modelID: "anthropic/claude-opus-5.5", reasoning: "high", fastMode: false },
    sess_b: { id: "sess_b", name: "Session B", content: "B", modelID: "openai/gpt-6-sol", reasoning: "xhigh", fastMode: true },
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/chat/config") return ok(chatConfig);
    if (path === "/api/v1/models") return ok({ items: models });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "openai/gpt-6-sol" });
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/skills") return ok({ items: [] });
    if (path === "/api/v1/chat/sessions") return ok({ items: Object.values(sessionStore), pagination: {} });
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      const sid = opts?.params?.path?.sessionID ?? "sess_a";
      return ok(sessionStore[sid]);
    }
    if (path.endsWith("/messages")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation((async (
    path: string,
    opts: { params?: { path?: Record<string, string> }; body: Record<string, unknown> },
  ) => {
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      const sid = opts.params?.path?.sessionID ?? "";
      sessionStore[sid] = { ...sessionStore[sid], ...opts.body } as (typeof sessionStore)[string];
      return ok(sessionStore[sid]);
    }
    if (path === "/api/v1/chat/config") {
      Object.assign(chatConfig, opts.body);
      return ok({ ...chatConfig });
    }
    throw Error(`Unexpected PUT ${path}`);
  }) as never);
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-id");

  const qcA = setup("/assistant/sess_a");
  try {
    const modelBtn = await screen.findByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => {
      expect(modelBtn.textContent).toContain("Claude Opus 5.5");
      expect(modelBtn.textContent).toContain(`· ${assistantText.reasoningHigh}`);
    });
    fireEvent.click(modelBtn);
    const slider = await screen.findByRole("slider", { name: assistantText.reasoningEffort });
    fireEvent.keyDown(slider, { key: "ArrowLeft" });
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", {
        params: { path: { sessionID: "sess_a" } },
        body: { reasoning: "medium" },
      }),
    );
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", expect.anything());
    expect(sessionStore.sess_b.reasoning).toBe("xhigh");
    expect(chatConfig.reasoning).toBe("xhigh");
    expect(toastSuccess).not.toHaveBeenCalled();
  } finally {
    qcA.clear();
    cleanup();
  }

  const qcBlank = setup("/assistant");
  try {
    const modelBtn = await screen.findByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelBtn.textContent).toContain("GPT-6 Sol"));
    fireEvent.click(modelBtn);
    const fastChip = document.querySelector<HTMLButtonElement>("[data-composer-fast-toggle]")!;
    expect(fastChip).toBeTruthy();
    expect(fastChip.getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(fastChip);
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { fastMode: true } }));
    expect(toastSuccess).not.toHaveBeenCalled();
  } finally {
    qcBlank.clear();
  }
});

it("does not restrict the Assistant file picker input with an accept attribute (AC-3)", async () => {
  autoRespond = true;
  for (const path of ["/assistant", "/assistant/room"]) {
    const queryClient = setup(path);
    try {
      await screen.findByRole("textbox", { name: assistantText.message });
      const composer = document.querySelector<HTMLElement>("[data-assistant-composer]");
      const fileInput = composer?.querySelector<HTMLInputElement>('input[type="file"]');
      expect(fileInput).toBeTruthy();
      expect(fileInput!.hasAttribute("accept")).toBe(false);
      expect(fileInput!.getAttribute("accept")).toBeNull();
    } finally {
      queryClient.clear();
      cleanup();
    }
  }
});

it("binds /assistant?botID= to Bot without banners or SOUL summary, creates session with botID, and replaces Composer with 44px read-only bar when disabled", async () => {
  autoRespond = true;
  let botEnabled = true;
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/bots/{botID}") {
      return ok({
        id: "bot_cs",
        slug: "customer-support",
        name: "客户支持",
        description: "售前客户答疑",
        avatar: "emerald",
        enabled: botEnabled,
        model: "",
        soulPath: "/bots/customer-support/SOUL",
        createdAt: "2026-12-17T00:00:00Z",
        updatedAt: "2026-12-17T00:00:00Z",
      });
    }
    if (path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: opts?.params?.path?.sessionID ?? "sess_bot_1", botID: "bot_cs", name: "", content: "" });
    }
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/models/available" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/messages")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    return ok({ items: [], pagination: {} });
  }) as never);

  const postCalls: Array<{ path: string; body: Record<string, unknown> }> = [];
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
    postCalls.push({ path, body: opts?.body ?? {} });
    if (path === "/api/v1/chat/sessions") {
      return ok({ id: "sess_bot_1", botID: "bot_cs", name: "", content: "" });
    }
    if (path === "/api/v1/chat/messages") {
      const encoder = new TextEncoder();
      const body = new ReadableStream({
        start(controller) {
          controller.enqueue(encoder.encode(`data: ${JSON.stringify({ type: "sent", data: { sessionID: "sess_bot_1" } })}\n\n`));
          controller.enqueue(encoder.encode(`data: ${JSON.stringify({ type: "done" })}\n\n`));
          controller.close();
        },
      });
      return { response: new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }) };
    }
    return ok({});
  }) as never);

  const qc1 = setup("/assistant?botID=bot_cs");
  try {
    expect((await screen.findAllByText("客户支持")).length).toBeGreaterThan(0);
    expect(document.querySelector("[data-bound-bot-banner]")).toBeNull();
    expect(document.querySelector("[data-bot-disabled-banner]")).toBeNull();
    expect(document.querySelector("[data-assistant-empty]")?.className).toContain("max-w-(--doc-width)");
    expect(document.querySelector("[data-assistant-composer]")?.firstElementChild?.className).toContain("max-w-(--doc-width)");
    expect(document.querySelector("[data-assistant-transcript]")?.firstElementChild?.className).toContain("max-w-(--doc-width)");
    const textbox = screen.getByRole("textbox", { name: assistantText.message });
    await setPromptText(textbox, "帮我查客户进度");
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postCalls.some((c) => c.path === "/api/v1/chat/sessions")).toBe(true));
    expect(postCalls.find((c) => c.path === "/api/v1/chat/sessions")?.body).toEqual({ name: "", botID: "bot_cs" });
    await waitFor(() => expect(postCalls.some((c) => c.path === "/api/v1/chat/messages")).toBe(true));
    expect(postCalls.find((c) => c.path === "/api/v1/chat/messages")?.body.sessionID).toBe("sess_bot_1");
  } finally {
    qc1.clear();
    cleanup();
  }

  botEnabled = false;
  const qc2 = setup("/assistant?botID=bot_cs");
  try {
    await screen.findByText(assistantText.botDisabledStatus);
    const bar = document.querySelector<HTMLElement>("[data-bot-disabled-bar]");
    expect(bar).toBeTruthy();
    expect(bar?.className).toContain("border-dashed");
    expect(screen.queryByRole("textbox", { name: assistantText.message })).toBeNull();
    expect(screen.queryByRole("button", { name: assistantText.send })).toBeNull();
    expect(screen.getByRole("link", { name: assistantText.botSettings }).getAttribute("href")).toBe("/bots/bot_cs");
  } finally {
    qc2.clear();
  }
});

it("aligns assistant reply prose and disabled Bot read-only bar to 896px with Bot header title", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/bots") return ok({ items: [] });
    if (path === "/api/v1/bots/{botID}") {
      return ok({
        id: "bot_disabled",
        slug: "customer-support",
        name: "客户支持",
        description: "售前客户答疑",
        avatar: "emerald",
        enabled: false,
        model: "",
        soulPath: "/bots/customer-support/SOUL",
        createdAt: "2026-12-17T00:00:00Z",
        updatedAt: "2026-12-17T00:00:00Z",
      });
    }
    if (path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: "sess_width", botID: "bot_disabled", name: "宽度验收", content: "" });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}/messages") {
      return ok({
        items: [
          { id: "m_user", sessionID: "sess_width", type: "text", isSelf: true, content: "请输出详细报告", time: "2026-10-01T09:00:00Z" },
          { id: "m_reply", sessionID: "sess_width", type: "text", isSelf: false, senderID: "assistant", content: "这是需要满宽对齐的助手回答正文。", time: "2026-10-01T09:00:05Z" },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    if (path === "/api/v1/models" || path === "/api/v1/models/available" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [] });
    return ok({ items: [], pagination: {} });
  }) as never);

  const qc = setup("/assistant/sess_width");
  try {
    await screen.findByText("这是需要满宽对齐的助手回答正文。");
    await screen.findByText(assistantText.botDisabledStatus);

    const header = screen.getByRole("region", { name: shellText("ShellPageHeader") });
    expect(header.textContent).toContain("客户支持");
    expect(header.textContent).toContain("宽度验收");

    const transcript = document.querySelector<HTMLElement>("[data-assistant-transcript]")!;
    expect(transcript.className).toContain("px-4");
    expect(transcript.className).toContain("sm:px-8");
    const transcriptInner = transcript.firstElementChild as HTMLElement;
    expect(transcriptInner.className).toContain("max-w-(--doc-width)");

    const replyRow = document.querySelector<HTMLElement>('[data-mid="m_reply"]')!;
    expect(replyRow.className).toContain("[&>div]:px-0");

    const answerProse = replyRow.querySelector<HTMLElement>(".prose")!;
    expect(answerProse.className).toContain("max-w-(--doc-width)");

    const disabledBar = document.querySelector<HTMLElement>("[data-bot-disabled-bar]")!;
    expect(disabledBar.className).toContain("max-w-(--doc-width)");
    expect(disabledBar.className).toContain("h-11");
    expect(document.querySelector("[data-bot-disabled-banner]")).toBeNull();
  } finally {
    qc.clear();
  }
});

it("docks active question/approval at bottom replacing Composer, collapses preserving draft, restores Composer on settlement, and anchors receipts by messageID without pinning unmounted historical cards", async () => {
  autoRespond = true;
  let questionsData: Schemas["http.ChatQuestionResp"][] = [
    {
      id: "q_active",
      sessionID: "room",
      messageID: "turn_1",
      status: "pending",
      canAnswer: true,
      canResume: false,
      questions: [
        {
          id: "scope",
          header: "发布范围",
          question: "延期通告发布范围？",
          type: "single",
          options: [{ id: "ios", label: "仅 iOS 延期", description: "" }],
        },
      ],
    },
    {
      id: "q_old_unmounted",
      sessionID: "room",
      messageID: "turn_very_old",
      status: "answered",
      canAnswer: false,
      canResume: false,
      questions: [{ id: "old", header: "旧问题", question: "历史遗留问题", type: "text" }],
      answers: [{ questionID: "old", optionIDs: [], text: "历史回答" }],
    },
  ];
  let approvalsData: Schemas["http.ChatApprovalResp"][] = [];

  stored.room = [
    message("u1", "发延期通告"),
    { ...message("turn_1", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
  ];

  vi.mocked(client.GET).mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: "room", name: "延期通告", content: "", running: false });
    }
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/chat/sessions/{sessionID}/sessions") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/chat/sessions") return ok({ items: [], pagination: {} });
    if (path.endsWith("/questions")) return ok({ items: questionsData });
    if (path.endsWith("/approvals")) return ok({ items: approvalsData });
    if (path.endsWith("/messages")) return ok({ items: stored[opts.params?.path?.sessionID ?? "room"] ?? [], pagination: {} });
    if (path.endsWith("/submessages")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/questions/{questionID}/answer") {
      questionsData = [
        {
          ...questionsData[0],
          status: "answered",
          canAnswer: false,
          answers: [{ questionID: "scope", optionIDs: ["ios"], text: "" }],
        },
        questionsData[1],
      ];
      return ok({});
    }
    return ok({});
  }) as never);

  const qc = setup("/assistant/room");
  try {
    await screen.findByText("延期通告发布范围？");
    expect(document.querySelector("[data-chat-dock]")).toBeTruthy();
    expect(document.querySelector("[data-assistant-composer]")).toBeNull();
    expect(screen.queryByText("历史遗留问题")).toBeNull();
    expect(document.querySelector('[data-question-anchor="q_active"]')).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /仅 iOS 延期/ }));
    fireEvent.keyDown(document.querySelector("[data-chat-question-card]")!, { key: "Escape" });
    expect(document.querySelector('[data-dock-collapsed="question"]')).toBeTruthy();
    fireEvent.click(within(document.querySelector<HTMLElement>('[data-dock-collapsed="question"]')!).getByRole("button", { name: assistantText.expand }));
    expect(screen.getByRole("button", { name: /仅 iOS 延期/ }).getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: assistantText.submitAnswers }));
    await waitFor(() => expect(document.querySelector("[data-chat-dock]")).toBeNull());
    expect(document.querySelector("[data-assistant-composer]")).toBeTruthy();
    const turnEl = document.querySelector<HTMLElement>('[data-mid="turn_1"]')!;
    expect(turnEl.querySelector('[data-question-receipt="q_active"]')).toBeTruthy();
    expect(turnEl.textContent).toContain("仅 iOS 延期");
    expect(screen.queryByText("历史遗留问题")).toBeNull();

    approvalsData = [
      {
        id: "ap_err",
        sessionID: "room",
        messageID: "turn_1",
        toolID: "channel.send",
        toolTitle: "发送群消息",
        op: "send",
        args: {} as unknown as Schemas["http.ChatApprovalResp"]["args"],
        argsDigest: "a",
        descriptorDigest: "d",
        status: "answered",
        decisionMode: "approve_once",
        canDecide: false,
        canResume: true,
        resumeError: "upstream timeout",
        createdAt: "2026-12-21T09:00:00Z",
      },
    ];
    await act(async () => {
      listeners.forEach((fn) => fn({ id: "ev_ap", source: "/chat/sessions/room", type: "chat.approval.updated", data: {} }));
    });
    await waitFor(() => expect(document.querySelector('[data-approval-resume-bar="ap_err"]')).toBeTruthy());
    expect(document.querySelector("[data-assistant-composer]")).toBeNull();
  } finally {
    qc.clear();
  }
});

it("carries per-message permissionMode on normal send, serial queue dequeue, and steer POST; holds queue during awaiting_input/Dock and isolates across sessions", async () => {
  autoRespond = true;
  const postedBodies: Array<{ sessionID?: string; stream?: boolean; permissionMode?: string; content?: string }> = [];
  const streams: Array<{ finish: () => void; frame: (e: ChatStreamEvent) => void }> = [];
  let questionsForRoom: Schemas["http.ChatQuestionResp"][] = [];

  vi.mocked(client.GET).mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "room";
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: sid, name: sid, content: "", running: false });
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills" || path === "/api/v1/chat/sessions") {
      return ok({ items: [], pagination: {} });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/questions")) return ok({ items: sid === "room" ? questionsForRoom : [] });
    if (path.endsWith("/approvals")) return ok({ items: [] });
    if (path.endsWith("/messages")) return ok({ items: stored[sid] ?? [], pagination: {} });
    if (path.endsWith("/submessages")) return ok({ items: [], pagination: {} });
    throw Error(`Unexpected GET ${path}`);
  }) as never);

  const putSpy = vi.spyOn(client, "PUT");
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/messages") {
      const b = opts.body ?? { contents: [] };
      postedBodies.push({
        sessionID: b.sessionID,
        stream: b.stream,
        permissionMode: b.permissionMode,
        content: b.contents?.[0]?.content,
      });
      if (!b.stream) {
        return ok({ messages: [message("steer_m", b.contents?.[0]?.content ?? "")] });
      }
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          const frame = (event: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(event)}\n\n`));
          const finish = () => {
            frame({ type: "done" });
            controller.close();
          };
          streams.push({ frame, finish });
          opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
        },
      });
      return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    return ok({});
  }) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  const qc = setup("/assistant/room", history);
  try {
    const permBtn = await waitFor(() => {
      const btn = document.querySelector<HTMLButtonElement>("[data-composer-permission]");
      expect(btn?.getAttribute("data-value")).toBe("standard");
      return btn!;
    });

    fireEvent.click(permBtn);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionReadOnly) }));
    await waitFor(() => expect(permBtn.getAttribute("data-value")).toBe("read_only"));
    expect(putSpy).not.toHaveBeenCalled();

    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "turn one");
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedBodies).toHaveLength(1));
    expect(postedBodies[0]).toEqual({ sessionID: "room", stream: true, permissionMode: "read_only", content: "turn one" });

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "queued follow-up");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")).toBeTruthy());
    expect(postedBodies).toHaveLength(1);

    fireEvent.click(permBtn);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionFullAccess) }));
    await setPromptText(runningEditor, "urgent steer");
    fireEvent.keyDown(runningEditor, { key: "Enter", metaKey: true });
    await waitFor(() => expect(postedBodies).toHaveLength(2));
    expect(postedBodies[1]).toEqual({ sessionID: "room", stream: undefined, permissionMode: "full_access", content: "urgent steer" });

    questionsForRoom = [
      {
        id: "q_block",
        sessionID: "room",
        messageID: "t1_reply",
        status: "pending",
        canAnswer: true,
        canResume: false,
        questions: [{ id: "q1", header: "确认", question: "继续？", type: "text" }],
      },
    ];
    stored.room = [
      message("u1", "turn one"),
      { ...message("t1_reply", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
    ];
    await act(async () => {
      streams[0].frame({ type: "message", message: stored.room[1] as ChatStreamEvent["message"] });
      streams[0].finish();
    });
    await screen.findByText("继续？");
    expect(postedBodies).toHaveLength(2);

    await act(async () => history.push("/assistant/other"));
    await screen.findByRole("textbox", { name: assistantText.message });
    expect(postedBodies).toHaveLength(2);

    questionsForRoom = [];
    stored.room = [
      message("u1", "turn one"),
      { ...message("t1_reply", "done"), isSelf: false, senderID: "assistant", status: "succeeded", replyTo: "u1" },
    ];
    await act(async () => history.push("/assistant/room"));
    await waitFor(() => expect(postedBodies).toHaveLength(3));
    expect(postedBodies[2]).toEqual({ sessionID: "room", stream: true, permissionMode: "read_only", content: "queued follow-up" });
    await act(async () => streams[1]?.finish());
  } finally {
    qc.clear();
  }
});

it("silently prepends a 409 steer to queue and retries once when idle, then restores draft with error if retry fails", async () => {
  autoRespond = true;
  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "err-id");
  const streams: Array<{ finish: () => void }> = [];
  let postCount = 0;

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path !== "/api/v1/chat/messages") return ok({});
    postCount++;
    if (postCount === 1) {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          streams.push({
            finish: () => {
              controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "done" })}\n\n`));
              controller.close();
            },
          });
          opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
        },
      });
      return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    if (postCount === 2) {
      return { error: { code: "common.conflict", message: "Turn closing" }, response: new Response(null, { status: 409 }) };
    }
    return { error: { code: "common.internal", message: "Retry failed" }, response: new Response(null, { status: 500 }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "initial prompt");
    const sendBtn = await waitFor(() => {
      const btn = screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement;
      expect(btn.disabled).toBe(false);
      return btn;
    });
    fireEvent.click(sendBtn);
    await waitFor(() => expect(postCount).toBe(1));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "steer me");
    fireEvent.keyDown(runningEditor, { key: "Enter", metaKey: true });

    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("steer me"));
    expect(toastError).not.toHaveBeenCalled();

    await act(async () => streams[0].finish());
    await waitFor(() => expect(postCount).toBe(3));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("Retry failed"));
    await waitFor(() => expect(document.querySelector("[data-queue-state='failed']")?.textContent).toContain("steer me"));
  } finally {
    qc.clear();
  }
});

it("transitions Stop button into disabled Stopping state until turn completes and restores Stop on cancel error", async () => {
  autoRespond = true;
  let failCancel = true;
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/cancel") {
      if (failCancel) {
        return { error: { code: "common.internal", message: "Cancel failed" }, response: new Response(null, { status: 500 }) };
      }
      return ok({ canceled: true });
    }
    stream.signal = opts.signal;
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const frame = (event: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(event)}\n\n`));
        stream.frame = frame;
        stream.finish = () => {
          frame({ type: "done" });
          controller.close();
        };
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    await submit("run long task");
    const stopBtn = await screen.findByRole("button", { name: assistantText.stopReply });
    fireEvent.click(stopBtn, { detail: 1 });
    await waitFor(() => expect(screen.getByRole("button", { name: assistantText.stopReply })).toBeTruthy());

    failCancel = false;
    fireEvent.click(screen.getByRole("button", { name: assistantText.stopReply }), { detail: 1 });
    const stoppingBtn = await waitFor(() => {
      const el = document.querySelector<HTMLButtonElement>("[data-composer-stopping]");
      expect(el).toBeTruthy();
      return el!;
    });
    expect(stoppingBtn.disabled).toBe(true);
    await act(async () => stream.finish?.());
    await waitFor(() => expect(document.querySelector("[data-composer-stopping]")).toBeNull());
  } finally {
    qc.clear();
  }
});

it("displays ghost suggestion from live session.updated event when matching latest assistant messageID and fills on Tab without sending", async () => {
  autoRespond = true;
  stored.room = [
    message("u1", "汇总风险"),
    { ...message("a1", "已汇总 3 项风险"), isSelf: false, senderID: "assistant", status: "succeeded", replyTo: "u1" },
  ];
  const qc = setup("/assistant/room");
  try {
    await screen.findByText("已汇总 3 项风险");
    expect(document.querySelector("[data-composer-ghost-suggestion]")).toBeNull();

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_stale",
          source: "/chat/sessions/room",
          type: "chat.session.updated",
          data: { sessionID: "room", suggestion: { text: "旧建议", messageID: "older_msg" } },
        }),
      );
    });
    expect(document.querySelector("[data-composer-ghost-suggestion]")).toBeNull();

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_fresh",
          source: "/chat/sessions/room",
          type: "chat.session.updated",
          data: { sessionID: "room", suggestion: { text: "把 3 条风险分派给负责人", messageID: "a1" } },
        }),
      );
    });
    await waitFor(() => expect(document.querySelector("[data-composer-ghost-suggestion]")?.textContent).toContain("把 3 条风险分派给负责人"));

    const editor = screen.getByRole("textbox", { name: assistantText.message });
    fireEvent.keyDown(editor, { key: "Tab" });
    await waitFor(() => expect(editor.textContent).toBe("把 3 条风险分派给负责人"));
    expect(document.querySelector("[data-composer-ghost-suggestion]")).toBeNull();
    expect(client.POST).not.toHaveBeenCalled();
  } finally {
    qc.clear();
  }
});

it("blocks sending while chat config permission is pending, sends confirmed read_only once loaded, and does not deadlock on config error (M1)", async () => {
  autoRespond = true;
  let resolveConfig: ((value: unknown) => void) | undefined;
  let failConfig = false;
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    if (path === "/api/v1/chat/config") {
      if (failConfig) {
        return { error: { code: "common.internal", message: "Config down" }, response: new Response(null, { status: 500 }) };
      }
      return await new Promise((resolve) => {
        resolveConfig = resolve;
      });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: opts.params?.path?.sessionID ?? "room", name: "Room", contactID: "", groupID: "", content: "" });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/sessions") || path.endsWith("/messages")) {
      return ok({ items: [], pagination: {} });
    }
    return ok({});
  }) as never);

  const postedModes: Array<string | undefined> = [];
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/messages") {
      postedModes.push(opts.body?.permissionMode);
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "done" })}\n\n`));
        controller.close();
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "wait for config");
    const sendBtn = screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement;
    expect(sendBtn.disabled).toBe(true);
    fireEvent.keyDown(editor, { key: "Enter" });
    expect(postedModes).toHaveLength(0);

    await act(async () => {
      resolveConfig?.(ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 }));
    });
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedModes).toEqual(["read_only"]));
  } finally {
    qc.clear();
  }

  cleanup();
  failConfig = true;
  const qc2 = setup("/assistant/room");
  try {
    const editor2 = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor2, "retry config before send");
    await waitFor(() =>
      expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-status")).toBe("error"),
    );
    expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.keyDown(editor2, { key: "Enter" });
    expect(postedModes).toEqual(["read_only"]);

    failConfig = false;
    resolveConfig = undefined;
    fireEvent.click(document.querySelector<HTMLButtonElement>("[data-composer-permission]")!);
    await waitFor(() => expect(resolveConfig).toBeDefined());
    await act(async () => {
      resolveConfig?.(ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 }));
    });
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedModes).toEqual(["read_only", "read_only"]));
  } finally {
    qc2.clear();
  }
});

it("invalidates background session caches on events under 15s staleTime and disables tray sends while switching or errored (M2)", async () => {
  autoRespond = true;
  const posted: Array<{ sessionID: string; content: string }> = [];
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  let roomRunning = true;
  let roomMessages: Message[] = [
    message("u1", "running work"),
    { ...message("a1", ""), isSelf: false, senderID: "assistant", status: "running", replyTo: "u1" },
  ];
  let delayRoomFetch = false;
  let releaseRoomFetch: (() => void) | undefined;
  let failRoomFetch = false;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: sid, name: sid, running: sid === "room" ? roomRunning : false, contactID: "", groupID: "", content: "" });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/approvals")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/messages")) {
      if (sid === "room" && failRoomFetch) {
        return { error: { code: "common.internal", message: "Messages down" }, response: new Response(null, { status: 500 }) };
      }
      if (sid === "room" && delayRoomFetch) {
        await new Promise<void>((resolve) => {
          releaseRoomFetch = resolve;
        });
      }
      return ok({ items: sid === "room" ? roomMessages : [], pagination: {} });
    }
    if (path.endsWith("/questions")) {
      if (sid === "room" && failRoomFetch) {
        return { error: { code: "common.internal", message: "Questions down" }, response: new Response(null, { status: 500 }) };
      }
      return ok({ items: [] });
    }
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/messages") {
      posted.push({ sessionID: opts.body?.sessionID ?? "", content: opts.body?.contents?.[0]?.content ?? "" });
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
        streams.push({
          frame,
          finish: () => {
            frame({ type: "done" });
            controller.close();
          },
        });
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } });
  qc.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const list = createRoute({ getParentRoute: () => root, path: "/assistant", component: AssistantPage });
  const session = createRoute({ getParentRoute: () => list, path: "$sessionID" });
  const router = createRouter({ routeTree: root.addChildren([list.addChildren([session])]), history });
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  try {
    const runningEditor = await screen.findByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "pending-followup");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")).toBeTruthy());

    await act(async () => history.push("/assistant/other"));
    await screen.findByRole("textbox", { name: assistantText.message });

    roomRunning = false;
    roomMessages = [
      message("u1", "running work"),
      { ...message("a1", "finished"), isSelf: false, senderID: "assistant", status: "succeeded", replyTo: "u1" },
    ];
    delayRoomFetch = true;
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_bg_done",
          source: "/chat/sessions/room",
          type: "message.updated",
          data: roomMessages[1],
        }),
      );
    });

    await act(async () => history.push("/assistant/room"));
    await waitFor(() => expect(releaseRoomFetch).toBeDefined());
    const tray = document.querySelector<HTMLElement>("[data-composer-queue-tray]")!;
    const trayActionBtn = within(tray).getByRole("button", {
      name: new RegExp(`^(${assistantText.send}|${assistantText.steer})$`),
    }) as HTMLButtonElement;
    expect(trayActionBtn.disabled).toBe(true);
    expect(posted).toHaveLength(0);

    delayRoomFetch = false;
    await act(async () => releaseRoomFetch?.());
    await waitFor(() => expect(posted).toEqual([{ sessionID: "room", content: "pending-followup" }]));
    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u2", "pending-followup")] });
      streams[0].finish();
    });

    await act(async () => history.push("/assistant/other"));
    await screen.findByRole("textbox", { name: assistantText.message });
    failRoomFetch = true;
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_bg_dirty",
          source: "/chat/sessions/room",
          type: "message.updated",
          data: { ...roomMessages[1], content: "updated" },
        }),
      );
    });
    await act(async () => history.push("/assistant/room"));
    await waitFor(() => expect(document.querySelector("[data-dock-load-error]")).toBeTruthy());
    expect(posted).toHaveLength(1);
  } finally {
    qc.clear();
  }
});

it("transitions queue item to failed immediately on SSE EOF before sent instead of locking in sending (M3)", async () => {
  autoRespond = true;
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  let postIndex = 0;

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { signal?: AbortSignal }) => {
    if (path !== "/api/v1/chat/messages") return ok({});
    postIndex++;
    if (postIndex === 2) {
      const eofBody = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.close();
        },
      });
      return { data: eofBody, response: new Response(eofBody, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
        streams.push({
          frame,
          finish: () => {
            frame({ type: "done" });
            controller.close();
          },
        });
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "initial");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postIndex).toBe(1));
    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "earlyEOF");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("earlyEOF"));

    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u1", "initial")] });
      streams[0].finish();
    });
    await waitFor(() => expect(postIndex).toBe(2));
    await waitFor(() => expect(document.querySelector("[data-queue-state='failed']")?.textContent).toContain("earlyEOF"));
    const tray = document.querySelector<HTMLElement>("[data-composer-queue-tray]")!;
    expect((within(tray).getByRole("button", { name: assistantText.edit }) as HTMLButtonElement).disabled).toBe(false);
    expect((within(tray).getByRole("button", { name: assistantText.delete }) as HTMLButtonElement).disabled).toBe(false);
    expect((within(tray).getByRole("button", { name: assistantText.retry }) as HTMLButtonElement).disabled).toBe(false);
  } finally {
    qc.clear();
  }
});

it("synchronously prepends 409 steer ahead of older queued item with zero probe GETs (D-07)", async () => {
  autoRespond = true;
  const postedContents: string[] = [];
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  let questionsReads = 0;

  const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: sid, name: "Room", contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/approvals") || path.endsWith("/messages")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/questions")) {
      questionsReads++;
      return ok({ items: [] });
    }
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path !== "/api/v1/chat/messages") return ok({});
    const content = opts.body?.contents?.[0]?.content ?? "";
    postedContents.push(content);
    if (postedContents.length === 2) {
      return { error: { code: "common.conflict", message: "Turn ending" }, response: new Response(null, { status: 409 }) };
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
        streams.push({
          frame,
          finish: () => {
            frame({ type: "done" });
            controller.close();
          },
        });
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "initial");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedContents).toEqual(["initial"]));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "older");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("older"));

    const readsBeforeSteer = questionsReads;
    const getCallsBeforeSteer = getSpy.mock.calls.length;
    await setPromptText(runningEditor, "urgent");
    fireEvent.keyDown(runningEditor, { key: "Enter", ctrlKey: true });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("urgent"));
    expect(questionsReads).toBe(readsBeforeSteer);
    expect(getSpy.mock.calls.slice(getCallsBeforeSteer)).toEqual([]);

    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u1", "initial")] });
      streams[0].finish();
    });
    await waitFor(() => expect(postedContents).toEqual(["initial", "urgent", "urgent"]));
    await act(async () => {
      streams[1].frame({ type: "sent", messages: [message("u2", "urgent")] });
      streams[1].finish();
    });
    await waitFor(() => expect(postedContents).toEqual(["initial", "urgent", "urgent", "older"]));
    await act(async () => {
      streams[2].frame({ type: "sent", messages: [message("u3", "older")] });
      streams[2].finish();
    });
  } finally {
    qc.clear();
  }
});

it("keeps concurrent failed steers independently in tray and preserves original permissionMode on retry (M5)", async () => {
  autoRespond = true;
  vi.spyOn(toast, "error").mockImplementation(() => "err-id");
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  const posted: Array<{ content: string; permissionMode?: string }> = [];
  const resolvers: Array<() => void> = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: sid, name: "Room", contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/messages")) {
      return ok({ items: [], pagination: {} });
    }
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path !== "/api/v1/chat/messages") return ok({});
    const content = opts.body?.contents?.[0]?.content ?? "";
    posted.push({ content, permissionMode: opts.body?.permissionMode });
    if (posted.length === 1 || posted.length >= 4) {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
          streams.push({
            frame,
            finish: () => {
              frame({ type: "done" });
              controller.close();
            },
          });
          opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
        },
      });
      return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    return await new Promise((resolve) => {
      resolvers.push(() => resolve({ error: { code: "common.internal", message: "Steer 500" }, response: new Response(null, { status: 500 }) }));
    });
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "init");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(posted).toHaveLength(1));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "first-steer");
    fireEvent.keyDown(runningEditor, { key: "Enter", ctrlKey: true });
    await setPromptText(runningEditor, "second-steer");
    fireEvent.keyDown(runningEditor, { key: "Enter", ctrlKey: true });
    await waitFor(() => expect(resolvers).toHaveLength(2));

    await act(async () => {
      resolvers[0]();
      resolvers[1]();
    });
    await waitFor(() => expect(document.querySelectorAll("[data-queue-state='failed']")).toHaveLength(2));
    const trayText = document.querySelector("[data-composer-queue-tray]")?.textContent ?? "";
    expect(trayText).toContain("first-steer");
    expect(trayText).toContain("second-steer");

    const permBtn = document.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    fireEvent.click(permBtn);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionFullAccess) }));
    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u1", "initial")] });
      streams[0].finish();
    });

    const retryButtons = within(document.querySelector<HTMLElement>("[data-composer-queue-tray]")!).getAllByRole("button", { name: assistantText.retry });
    await waitFor(() => expect((retryButtons[0] as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(retryButtons[0]);
    await waitFor(() => expect(posted).toHaveLength(4));
    expect(posted[3]).toEqual({ content: "first-steer", permissionMode: "read_only" });
    await act(async () => {
      streams[1].frame({ type: "sent", messages: [message("u2", "first-steer")] });
      streams[1].finish();
    });
  } finally {
    qc.clear();
  }
});

it("preserves unsaved queue inline edit across Dock replacement and session switching without sending obsolete text (M6)", async () => {
  autoRespond = true;
  let questions: Schemas["http.ChatQuestionResp"][] = [];
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  const postedContents: string[] = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: sid, name: sid, contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/approvals")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/messages")) return ok({ items: stored[sid] ?? [], pagination: {} });
    if (path.endsWith("/questions")) return ok({ items: sid === "room" ? questions : [] });
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/messages") {
      postedContents.push(opts.body?.contents?.[0]?.content ?? "");
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
        streams.push({
          frame,
          finish: () => {
            frame({ type: "done" });
            controller.close();
          },
        });
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  const qc = setup("/assistant/room", history);
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "initial");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedContents).toEqual(["initial"]));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "obsolete");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    const tray = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-composer-queue-tray]");
      expect(el).toBeTruthy();
      return el!;
    });
    fireEvent.click(within(tray).getByRole("button", { name: assistantText.edit }));
    fireEvent.change(within(tray).getByRole("textbox", { name: assistantText.editQueuedMessage }), { target: { value: "replacement" } });

    questions = [
      {
        id: "q_ask",
        sessionID: "room",
        messageID: "m_ask",
        status: "pending",
        canAnswer: true,
        canResume: false,
        questions: [{ id: "q1", header: "确认", question: "继续吗？", type: "text" }],
      },
    ];
    stored.room = [
      message("u1", "initial"),
      { ...message("m_ask", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
    ];
    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u1", "initial")] });
      streams[0].finish();
    });
    await screen.findByText("继续吗？");

    questions = [];
    stored.room = [
      message("u1", "initial"),
      { ...message("m_ask", "done"), isSelf: false, senderID: "assistant", status: "succeeded", replyTo: "u1" },
    ];
    await act(async () => history.push("/assistant/other"));
    await screen.findByRole("textbox", { name: assistantText.message });
    await act(async () => history.push("/assistant/room"));

    const restoredEdit = await screen.findByRole("textbox", { name: assistantText.editQueuedMessage }) as HTMLInputElement;
    expect(restoredEdit.value).toBe("replacement");
    expect(postedContents).toEqual(["initial"]);

    fireEvent.click(screen.getByRole("button", { name: assistantText.save }));
    await waitFor(() => expect(postedContents).toEqual(["initial", "replacement"]));
    await act(async () => {
      streams[1].frame({ type: "sent", messages: [message("u2", "replacement")] });
      streams[1].finish();
    });
  } finally {
    qc.clear();
  }
});

it("disables Queue and Steer before blank-page session creation and never hijacks Bot B when Bot A create settles late", async () => {
  autoRespond = true;
  let resolveCreateA: ((val: unknown) => void) | undefined;
  const posted: Array<{ sessionID: string; content: string }> = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    const bid = opts.params?.path?.botID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/bots/{botID}") {
      return ok({ id: bid, name: bid === "bot_A" ? "Bot A" : "Bot B", enabled: true });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: sid, name: sid, botID: sid === "madeA" ? "bot_A" : "bot_B", contactID: "", groupID: "", content: "" });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/messages")) {
      return ok({ items: [], pagination: {} });
    }
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Record<string, unknown> }) => {
    if (path === "/api/v1/chat/sessions") {
      if (opts.body?.botID === "bot_A") {
        return await new Promise((resolve) => {
          resolveCreateA = resolve;
        });
      }
      return ok({ id: "madeB", botID: "bot_B", name: "", content: "" });
    }
    if (path === "/api/v1/chat/messages") {
      const req = opts.body as Schemas["http.ChatSendReq"];
      posted.push({ sessionID: req.sessionID ?? "", content: req.contents?.[0]?.content ?? "" });
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "sent", messages: [message("u1", req.contents?.[0]?.content ?? "", req.sessionID)] })}\n\n`));
          controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "done" })}\n\n`));
          controller.close();
        },
      });
      return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    return ok({});
  }) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant?botID=bot_A"] });
  const qc = setup("/assistant?botID=bot_A", history);
  try {
    await screen.findAllByText("Bot A");
    const editorA = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editorA, "bot-first");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(resolveCreateA).toBeDefined());

    const runningA = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningA, "draft-before-id");
    expect((screen.getByRole("button", { name: assistantText.steer }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: assistantText.queue }) as HTMLButtonElement).disabled).toBe(true);
    expect(document.querySelector("[data-composer-queue-tray]")).toBeNull();

    await act(async () => history.push("/assistant?botID=bot_B"));
    await screen.findAllByText("Bot B");

    await act(async () => {
      resolveCreateA?.(ok({ id: "madeA", botID: "bot_A", name: "", content: "" }));
    });
    expect(history.location.pathname).toBe("/assistant");

    const editorB = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editorB, "bot-B-msg");
    fireEvent.keyDown(editorB, { key: "Enter" });
    await waitFor(() => expect(posted).toEqual([{ sessionID: "madeB", content: "bot-B-msg" }]));
  } finally {
    qc.clear();
  }
});

it("never steals focus from Find Bar when an approval Dock arrives so Enter searches instead of approving (M8)", async () => {
  autoRespond = true;
  const user = userEvent.setup();
  let approvals: Schemas["http.ChatApprovalResp"][] = [];
  stored.room = [
    message("u1", "look at this log"),
    { ...message("a1", "working"), isSelf: false, senderID: "assistant", status: "running", replyTo: "u1" },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "room", name: "Room", contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/messages")) return ok({ items: stored.room, pagination: {} });
    if (path.endsWith("/approvals")) return ok({ items: approvals });
    if (path.endsWith("/messages/search")) return ok({ items: [stored.room[0]], pagination: {} });
    return ok({});
  }) as never);

  const postSpy = vi.spyOn(client, "POST");
  const qc = setup("/assistant/room");
  try {
    await screen.findByText("look at this log");
    await user.click(screen.getByRole("button", { name: assistantText.searchInConversation }));
    const searchInput = await screen.findByPlaceholderText(assistantText.searchPlaceholder);
    await user.type(searchInput, "look");
    expect(document.activeElement).toBe(searchInput);

    approvals = [
      {
        id: "ap_focus",
        sessionID: "room",
        messageID: "a1",
        toolID: "channel.send",
        toolTitle: "危险外发操作",
        op: "send",
        args: {} as unknown as Schemas["http.ChatApprovalResp"]["args"],
        argsDigest: "a1",
        descriptorDigest: "d1",
        status: "pending",
        canDecide: true,
        canResume: false,
        createdAt: "2026-12-21T09:00:00Z",
      },
    ];
    stored.room = [
      message("u1", "look at this log"),
      { ...message("a1", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
    ];
    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_ap",
          source: "/chat/sessions/room",
          type: "message.updated",
          data: stored.room[1],
        }),
      );
    });
    await screen.findByText("危险外发操作");
    expect(document.activeElement).toBe(searchInput);

    await user.keyboard("{Enter}");
    expect(postSpy).not.toHaveBeenCalled();
  } finally {
    qc.clear();
  }
});

it("clears id-less Stopping flag when history confirms canceled after stream drop so next external turn is stoppable (M11)", async () => {
  autoRespond = true;
  let roomMessages: Message[] = [];
  let dropStream: (() => void) | undefined;

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "room", name: "Room", running: false, contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions") || path.endsWith("/approvals")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/messages")) return ok({ items: roomMessages, pagination: {} });
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/cancel") {
      return ok({ canceled: true });
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "sent", messages: [message("u1", "start")] })}\n\n`));
        dropStream = () => controller.close();
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "start");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    const stopBtn = await screen.findByRole("button", { name: assistantText.stopReply });

    fireEvent.click(stopBtn, { detail: 1 });
    await waitFor(() => expect(document.querySelector("[data-composer-stopping]")).toBeTruthy());

    roomMessages = [
      message("u1", "start"),
      { ...message("turn_1", ""), isSelf: false, senderID: "assistant", status: "canceled", replyTo: "u1" },
    ];
    await act(async () => dropStream?.());
    await waitFor(() => expect(screen.getByRole("button", { name: assistantText.send })).toBeTruthy());

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_new_turn",
          source: "/chat/sessions/room",
          type: "message.created",
          data: { ...message("turn_2", ""), isSelf: false, senderID: "assistant", status: "running", replyTo: "u2" },
        }),
      );
    });
    await waitFor(() => expect(screen.getByRole("button", { name: assistantText.stopReply })).toBeTruthy());
    expect(document.querySelector("[data-composer-stopping]")).toBeNull();
  } finally {
    qc.clear();
  }
});

it("waits for session refetches before auto-dequeue on return and renders Dock retry bar when awaiting cards fail to load (M2)", async () => {
  autoRespond = true;
  let roomQuestionsGate: (() => void) | undefined;
  let roomQuestionsMode: "empty" | "delayed-pending" | "error" | "pending" = "empty";
  const pendingQuestion: Schemas["http.ChatQuestionResp"] = {
    id: "q_gate",
    sessionID: "room",
    messageID: "m_wait",
    status: "pending",
    canAnswer: true,
    canResume: false,
    questions: [{ id: "q1", header: "审批", question: "是否继续发布？", type: "text" }],
  };
  const streams: Array<{ finish: () => void }> = [];
  const postedContents: string[] = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: sid || "room", name: sid, contactID: "", groupID: "", content: "" });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/approvals")) return ok({ items: [] });
    if (path.endsWith("/messages")) return ok({ items: stored[sid] ?? [], pagination: {} });
    if (path.endsWith("/questions")) {
      if (sid !== "room" || roomQuestionsMode === "empty") return ok({ items: [] });
      if (roomQuestionsMode === "error") {
        return { error: { code: "common.internal", message: "Questions unavailable" }, response: new Response(null, { status: 500 }) };
      }
      if (roomQuestionsMode === "pending") return ok({ items: [pendingQuestion] });
      return await new Promise((resolve) => {
        roomQuestionsGate = () => resolve(ok({ items: [pendingQuestion] }));
      });
    }
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/messages") {
      postedContents.push(opts.body?.contents?.[0]?.content ?? "");
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        streams.push({
          finish: () => {
            controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "done" })}\n\n`));
            controller.close();
          },
        });
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant/room"] });
  const qc = setup("/assistant/room", history);
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "turn 1");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedContents).toEqual(["turn 1"]));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "queued follow-up");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")).toBeTruthy());

    await act(async () => history.push("/assistant/other"));
    await screen.findByRole("textbox", { name: assistantText.message });

    roomQuestionsMode = "delayed-pending";
    stored.room = [
      message("u1", "turn 1"),
      { ...message("m_wait", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
    ];
    await act(async () => history.push("/assistant/room"));
    await waitFor(() => expect(roomQuestionsGate).toBeDefined());
    expect(postedContents).toEqual(["turn 1"]);

    await act(async () => roomQuestionsGate?.());
    await screen.findByText("是否继续发布？");
    expect(postedContents).toEqual(["turn 1"]);
  } finally {
    qc.clear();
  }

  cleanup();
  roomQuestionsMode = "error";
  stored.room = [
    message("u1", "turn 1"),
    { ...message("m_wait", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
  ];
  const qc2 = setup("/assistant/room");
  try {
    await waitFor(() => expect(document.querySelector("[data-dock-load-error]")).toBeTruthy());
    expect(screen.queryByRole("textbox", { name: assistantText.message })).toBeNull();
    roomQuestionsMode = "pending";
    fireEvent.click(screen.getByRole("button", { name: assistantText.retry }));
    await screen.findByText("是否继续发布？");
  } finally {
    qc2.clear();
  }
});

it("preserves aborted-before-sent queue items, isolates cross-session late steer errors, and protects fresh-draft on 409 retry failure (M3 & M5)", async () => {
  autoRespond = true;
  vi.spyOn(toast, "error").mockImplementation(() => "err-id");
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  let rejectLateSteer: (() => void) | undefined;
  let postIndex = 0;

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path !== "/api/v1/chat/messages") return ok({});
    postIndex++;
    if (postIndex === 1) {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
          streams.push({
            frame,
            finish: () => {
              frame({ type: "done" });
              controller.close();
            },
          });
          opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
        },
      });
      return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    if (postIndex === 2) {
      return await new Promise((resolve) => {
        rejectLateSteer = () => resolve({ error: { code: "common.internal", message: "Late steer failed" }, response: new Response(null, { status: 500 }) });
      });
    }
    if (postIndex === 3) {
      return { error: { code: "common.conflict", message: "Turn ending" }, response: new Response(null, { status: 409 }) };
    }
    if (postIndex === 4) {
      return { error: { code: "common.internal", message: "Retry boom" }, response: new Response(null, { status: 500 }) };
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const history = createMemoryHistory({ initialEntries: ["/assistant/roomA"] });
  const qc = setup("/assistant/roomA", history);
  try {
    const editorA = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editorA, "start A");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postIndex).toBe(1));

    const runningA = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningA, "late-steer-A");
    fireEvent.keyDown(runningA, { key: "Enter", metaKey: true });
    await waitFor(() => expect(rejectLateSteer).toBeDefined());

    await act(async () => history.push("/assistant/roomB"));
    const editorB = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editorB, "draft-in-B");

    await act(async () => rejectLateSteer?.());
    expect(editorB.textContent).toBe("draft-in-B");

    await act(async () => history.push("/assistant/roomA"));
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("late-steer-A"));
    expect(document.querySelector("[data-queue-state='failed']")).toBeTruthy();

    fireEvent.click(within(document.querySelector<HTMLElement>("[data-composer-queue-tray]")!).getByRole("button", { name: assistantText.delete }));
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")).toBeNull());
  } finally {
    qc.clear();
  }

  cleanup();
  postIndex = 0;
  streams.length = 0;
  const qc2 = setup("/assistant/roomC");
  try {
    const editorC = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editorC, "turn C");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postIndex).toBe(1));

    postIndex = 2;
    const runningC = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningC, "retry-this");
    fireEvent.keyDown(runningC, { key: "Enter", metaKey: true });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("retry-this"));

    await setPromptText(runningC, "fresh-draft");
    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u1", "initial")] });
      streams[0].finish();
    });

    await waitFor(() => expect(postIndex).toBe(4));
    await waitFor(() => expect(document.querySelector("[data-queue-state='failed']")?.textContent).toContain("retry-this"));
    expect(screen.getByRole("textbox", { name: assistantText.message }).textContent).toBe("fresh-draft");
  } finally {
    qc2.clear();
  }

  cleanup();
  postIndex = 4;
  const history3 = createMemoryHistory({ initialEntries: ["/assistant/roomD"] });
  const qc3 = setup("/assistant/roomD", history3);
  try {
    const editorD = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editorD, "turn D");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postIndex).toBe(5));

    const runningD = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningD, "keep-on-abort");
    fireEvent.keyDown(runningD, { key: "Enter" });
    await waitFor(() => expect(document.querySelector("[data-composer-queue-tray]")?.textContent).toContain("keep-on-abort"));

    await act(async () => history3.push("/assistant/roomE"));
    await screen.findByRole("textbox", { name: assistantText.message });
    await act(async () => history3.push("/assistant/roomD"));
    await waitFor(() => expect(postIndex).toBe(6));

    await act(async () => history3.push("/assistant/roomE"));
    await screen.findByRole("textbox", { name: assistantText.message });
    await act(async () => history3.push("/assistant/roomD"));
    await waitFor(() => expect(document.querySelector("[data-queue-state='failed']")?.textContent).toContain("keep-on-abort"));
    expect(document.querySelector("[data-queue-state='failed']")?.textContent).toContain(assistantText.sendInterrupted);
    expect(postIndex).toBe(6);
  } finally {
    qc3.clear();
  }
});

it("invalidates Bot on Steer 409 and skips silent retry once local state knows Bot is disabled or Dock is active (D-07)", async () => {
  autoRespond = true;
  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "err-id");
  let botEnabled = true;
  const streams: Array<{ finish: () => void }> = [];
  let postCount = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") {
      return ok({ id: sid, name: "Bot Room", botID: "bot_1", contactID: "", groupID: "", content: "" });
    }
    if (path === "/api/v1/bots/{botID}") {
      return ok({ id: "bot_1", name: "Ops Bot", enabled: botEnabled });
    }
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/messages")) {
      return ok({ items: [], pagination: {} });
    }
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { signal?: AbortSignal }) => {
    if (path !== "/api/v1/chat/messages") return ok({});
    postCount++;
    if (postCount === 1) {
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          streams.push({
            finish: () => {
              controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "done" })}\n\n`));
              controller.close();
            },
          });
          opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
        },
      });
      return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
    }
    return { error: { code: "common.conflict", message: "Bot is disabled." }, response: new Response(null, { status: 409 }) };
  }) as never);

  const qc = setup("/assistant/bot-room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "turn 1");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postCount).toBe(1));

    botEnabled = false;
    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "steer while disabled");
    fireEvent.keyDown(runningEditor, { key: "Enter", metaKey: true });

    await waitFor(() => expect(document.querySelector("[data-bot-disabled-bar]")).toBeTruthy());
    await act(async () => streams[0].finish());
    expect(postCount).toBe(2);
    expect(toastError).not.toHaveBeenCalled();
  } finally {
    qc.clear();
  }
});

it("pauses auto-dequeue while inline-editing head queue item and sends only the saved text once (M6)", async () => {
  autoRespond = true;
  const streams: Array<{ frame: (e: ChatStreamEvent) => void; finish: () => void }> = [];
  const postedContents: string[] = [];

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/messages") {
      postedContents.push(opts.body?.contents?.[0]?.content ?? "");
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const frame = (e: ChatStreamEvent) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(e)}\n\n`));
        streams.push({
          frame,
          finish: () => {
            frame({ type: "done" });
            controller.close();
          },
        });
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "turn 1");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedContents).toEqual(["turn 1"]));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "old follow-up");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    const tray = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-composer-queue-tray]");
      expect(el).toBeTruthy();
      return el!;
    });

    fireEvent.click(within(tray).getByRole("button", { name: assistantText.edit }));
    const editInput = within(tray).getByRole("textbox", { name: assistantText.editQueuedMessage });
    fireEvent.change(editInput, { target: { value: "new edited follow-up" } });

    await act(async () => {
      streams[0].frame({ type: "sent", messages: [message("u1", "initial")] });
      streams[0].finish();
    });
    await waitFor(() => expect(screen.getByRole("textbox", { name: assistantText.message })).toBeTruthy());
    expect(postedContents).toEqual(["turn 1"]);

    fireEvent.click(within(tray).getByRole("button", { name: assistantText.save }));
    await waitFor(() => expect(postedContents).toEqual(["turn 1", "new edited follow-up"]));
    await act(async () => {
      streams[1].frame({ type: "sent", messages: [message("u2", "new edited follow-up")] });
      streams[1].finish();
    });
    expect(postedContents).toEqual(["turn 1", "new edited follow-up"]);
  } finally {
    qc.clear();
  }
});

it("uses prototype placeholders, keeps Bot Settings in blank Bot header menu, and slides Side Peek from right", async () => {
  autoRespond = true;
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts: { params?: { path?: Record<string, string> } }) => {
    const bid = opts.params?.path?.botID ?? "";
    const sid = opts.params?.path?.sessionID ?? "";
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/bots/{botID}") return ok({ id: bid, name: "Ops Bot", enabled: true });
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: sid, name: "Existing", contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions") || path.endsWith("/approvals") || path.endsWith("/submessages")) {
      return ok({ items: [], pagination: {} });
    }
    if (path.endsWith("/messages")) return ok({ items: stored[sid] ?? [], pagination: {} });
    return ok({});
  }) as never);

  const qc1 = setup("/assistant");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    expect(editor.getAttribute("data-placeholder")).toBe(assistantText.howCanIHelp);
    expect(screen.queryByRole("button", { name: shellText("ShellPageActions") })).toBeNull();
  } finally {
    qc1.clear();
  }

  cleanup();
  const qc2 = setup("/assistant?botID=bot_ops");
  try {
    await screen.findAllByText("Ops Bot");
    const moreBtn = await screen.findByRole("button", { name: shellText("ShellPageActions") });
    fireEvent.pointerDown(moreBtn, { button: 0, ctrlKey: false });
    fireEvent.click(moreBtn);
    expect(await screen.findByText(assistantText.botSettings)).toBeTruthy();
    expect(screen.queryByText(assistantText.rename)).toBeNull();
    expect(screen.queryByText(assistantText.delete)).toBeNull();
  } finally {
    qc2.clear();
  }

  cleanup();
  stored.room = [
    message("u1", "hi"),
    { ...message("a1", "hello"), isSelf: false, senderID: "assistant", status: "succeeded", replyTo: "u1" },
  ];
  const qc3 = setup("/assistant/room");
  try {
    await screen.findByText("hello");
    const editor = screen.getByRole("textbox", { name: assistantText.message });
    expect(editor.getAttribute("data-placeholder")).toBe(assistantText.continueConversation);
    const moreBtn = screen.getByRole("button", { name: shellText("ShellPageActions") });
    fireEvent.pointerDown(moreBtn, { button: 0, ctrlKey: false });
    fireEvent.click(moreBtn);
    fireEvent.click(await screen.findByText(assistantText.executionDetails));
    const peek = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-run-details-peek]");
      expect(el).toBeTruthy();
      return el!;
    });
    expect(peek.className).toContain("motion-safe:slide-in-from-right-6");
    expect(peek.className).toContain("motion-safe:duration-200");
  } finally {
    qc3.clear();
  }
});

it("keeps Find Bar focus when approval Dock closes with an active queue inline edit and ignores late cancel responses on a new turn (R3 M8 & M11)", async () => {
  autoRespond = true;
  const user = userEvent.setup();
  let approvals: Schemas["http.ChatApprovalResp"][] = [];
  let roomMessages: Message[] = [];
  let resolveCancel: ((val: unknown) => void) | undefined;
  let dropStream: (() => void) | undefined;
  const postedContents: string[] = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "read_only", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "room", name: "Room", running: false, contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions") || path.endsWith("/questions")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/approvals")) return ok({ items: approvals });
    if (path.endsWith("/messages")) return ok({ items: roomMessages, pagination: {} });
    return ok({});
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body?: Schemas["http.ChatSendReq"]; signal?: AbortSignal }) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/cancel") {
      return await new Promise((resolve) => {
        resolveCancel = resolve;
      });
    }
    if (path === "/api/v1/chat/messages") {
      postedContents.push(opts.body?.contents?.[0]?.content ?? "");
    }
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ type: "sent", messages: [message("u1", "start")] })}\n\n`));
        dropStream = () => controller.close();
        opts.signal?.addEventListener("abort", () => controller.error(opts.signal?.reason));
      },
    });
    return { data: body, response: new Response(body, { headers: { "Content-Type": "text/event-stream" } }) };
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const editor = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor, "start");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    await waitFor(() => expect(postedContents).toEqual(["start"]));

    const runningEditor = screen.getByRole("textbox", { name: assistantText.addInstruction });
    await setPromptText(runningEditor, "obsolete");
    fireEvent.keyDown(runningEditor, { key: "Enter" });
    const tray = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-composer-queue-tray]");
      expect(el).toBeTruthy();
      return el!;
    });
    await setPromptText(runningEditor, "do not send yet");
    fireEvent.click(within(tray).getByRole("button", { name: assistantText.edit }));
    fireEvent.change(within(tray).getByRole("textbox", { name: assistantText.editQueuedMessage }), { target: { value: "replacement" } });

    approvals = [
      {
        id: "ap_r3",
        sessionID: "room",
        messageID: "a1",
        toolID: "channel.send",
        toolTitle: "发送确认",
        op: "send",
        args: {} as unknown as Schemas["http.ChatApprovalResp"]["args"],
        argsDigest: "a1",
        descriptorDigest: "d1",
        status: "pending",
        canDecide: true,
        canResume: false,
        createdAt: "2026-12-21T09:00:00Z",
      },
    ];
    roomMessages = [
      message("u1", "start"),
      { ...message("a1", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
    ];
    await act(async () => dropStream?.());
    await screen.findByText("发送确认");

    await user.click(screen.getByRole("button", { name: assistantText.searchInConversation }));
    const searchInput = await screen.findByPlaceholderText(assistantText.searchPlaceholder);
    await user.type(searchInput, "look");
    expect(document.activeElement).toBe(searchInput);

    approvals = [];
    roomMessages = [
      message("u1", "start"),
      { ...message("a1", "done"), isSelf: false, senderID: "assistant", status: "succeeded", replyTo: "u1" },
    ];
    await act(async () => {
      listeners.forEach((fn) =>
        fn({ id: "ev_done", source: "/chat/sessions/room", type: "message.updated", data: roomMessages[1] }),
      );
    });
    await screen.findByRole("textbox", { name: assistantText.editQueuedMessage });
    expect(document.activeElement).toBe(searchInput);

    await user.keyboard("{Enter}");
    expect(postedContents).toEqual(["start"]);
  } finally {
    qc.clear();
  }

  cleanup();
  postedContents.length = 0;
  resolveCancel = undefined;
  roomMessages = [];
  const qc2 = setup("/assistant/room");
  try {
    const editor2 = await screen.findByRole("textbox", { name: assistantText.message });
    await setPromptText(editor2, "start");
    await waitFor(() => expect((screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: assistantText.send }));
    const stopBtn = await screen.findByRole("button", { name: assistantText.stopReply });

    fireEvent.click(stopBtn, { detail: 1 });
    await waitFor(() => expect(document.querySelector("[data-composer-stopping]")).toBeTruthy());

    roomMessages = [
      message("u1", "start"),
      { ...message("turn_1", ""), isSelf: false, senderID: "assistant", status: "canceled", replyTo: "u1" },
    ];
    await act(async () => dropStream?.());
    await waitFor(() => expect(screen.getByRole("button", { name: assistantText.send })).toBeTruthy());

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_turn2",
          source: "/chat/sessions/room",
          type: "message.created",
          data: { ...message("turn_2", ""), isSelf: false, senderID: "assistant", status: "running", replyTo: "u2" },
        }),
      );
    });
    await act(async () => {
      resolveCancel?.(ok({ canceled: true }));
    });
    await waitFor(() => expect(screen.getByRole("button", { name: assistantText.stopReply })).toBeTruthy());
    expect(document.querySelector("[data-composer-stopping]")).toBeNull();
  } finally {
    qc2.clear();
  }
});

it("renders exactly one accurate waiting line per awaiting_input turn for approval vs question (M9)", async () => {
  autoRespond = true;
  let questions: Schemas["http.ChatQuestionResp"][] = [];
  let approvals: Schemas["http.ChatApprovalResp"][] = [
    {
      id: "ap_wait",
      sessionID: "room",
      messageID: "a_wait",
      toolID: "channel.send",
      toolTitle: "发送群公告",
      op: "send",
      args: {} as unknown as Schemas["http.ChatApprovalResp"]["args"],
      argsDigest: "a1",
      descriptorDigest: "d1",
      status: "pending",
      canDecide: true,
      canResume: false,
      createdAt: "2026-12-21T09:00:00Z",
    },
  ];
  stored.room = [
    message("u1", "发公告"),
    { ...message("a_wait", ""), isSelf: false, senderID: "assistant", status: "awaiting_input", replyTo: "u1" },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/config") {
      return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
    }
    if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ id: "room", name: "Room", contactID: "", groupID: "", content: "" });
    if (path === "/api/v1/bots" || path === "/api/v1/models" || path === "/api/v1/skills") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path.endsWith("/sessions")) return ok({ items: [], pagination: {} });
    if (path.endsWith("/messages")) return ok({ items: stored.room, pagination: {} });
    if (path.endsWith("/questions")) return ok({ items: questions });
    if (path.endsWith("/approvals")) return ok({ items: approvals });
    return ok({});
  }) as never);

  const qc = setup("/assistant/room");
  try {
    await screen.findByText("发送群公告");
    const transcript = document.querySelector<HTMLElement>("[data-assistant-transcript]")!;
    expect(within(transcript).getAllByText(assistantText.waitingForApproval)).toHaveLength(1);
    expect(within(transcript).queryByText(assistantText.waitingForYourAnswer)).toBeNull();
  } finally {
    qc.clear();
  }

  cleanup();
  approvals = [];
  questions = [
    {
      id: "q_wait",
      sessionID: "room",
      messageID: "a_wait",
      status: "pending",
      canAnswer: true,
      canResume: false,
      questions: [{ id: "q1", header: "范围", question: "选哪个范围？", type: "text" }],
    },
  ];
  const qc2 = setup("/assistant/room");
  try {
    await screen.findByText("选哪个范围？");
    const transcript = document.querySelector<HTMLElement>("[data-assistant-transcript]")!;
    expect(within(transcript).getAllByText(assistantText.waitingForYourAnswer)).toHaveLength(1);
    expect(within(transcript).queryByText(assistantText.waitingForApproval)).toBeNull();
  } finally {
    qc2.clear();
  }
});

it("scopes Stopping state to target turn messageID and clears immediately on canceled:false or new external turn (M11)", async () => {
  autoRespond = true;
  let cancelResult = { canceled: false };
  stored.room = [
    message("u1", "run 1"),
    { ...message("turn_1", ""), isSelf: false, senderID: "assistant", status: "running", replyTo: "u1" },
  ];

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/cancel") {
      return ok(cancelResult);
    }
    return ok({});
  }) as never);

  const qc = setup("/assistant/room");
  try {
    const stopBtn = await screen.findByRole("button", { name: assistantText.stopReply });
    fireEvent.click(stopBtn, { detail: 1 });
    await waitFor(() => expect(screen.getByRole("button", { name: assistantText.stopReply })).toBeTruthy());
    expect(document.querySelector("[data-composer-stopping]")).toBeNull();

    cancelResult = { canceled: true };
    fireEvent.click(screen.getByRole("button", { name: assistantText.stopReply }), { detail: 1 });
    await waitFor(() => expect(document.querySelector("[data-composer-stopping]")).toBeTruthy());

    await act(async () => {
      listeners.forEach((fn) =>
        fn({
          id: "ev_turn2",
          source: "/chat/sessions/room",
          type: "message.created",
          data: {
            ...message("turn_2", ""),
            isSelf: false,
            senderID: "assistant",
            status: "running",
            replyTo: "u2",
          },
        }),
      );
    });
    await waitFor(() => expect(document.querySelector("[data-composer-stopping]")).toBeNull());
    expect(screen.getByRole("button", { name: assistantText.stopReply })).toBeTruthy();
  } finally {
    qc.clear();
  }
});
