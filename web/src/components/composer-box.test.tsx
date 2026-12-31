// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ComposerBox } from "@/components/composer-box";
import { client, type AvailableModel, type DirectoryItem, type Skill } from "@/lib/api";
import { chatKeys } from "@/lib/chat-session";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { operationsControlsText } from "@/locales/operations-controls";
import { shellText } from "@/locales/workspace";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

function makeModel(
  id: string,
  name: string,
  opts?: {
    thinking?: boolean;
    reasoningLevels?: string[];
    fast?: boolean;
    vision?: boolean;
    inputModalities?: string[];
    assumed?: AvailableModel["info"]["assumed"];
    contextWindow?: number;
    providerID?: string;
    providerName?: string;
  },
): AvailableModel {
  const info: AvailableModel["info"] = {
    id,
    name,
    kind: "llm",
    contextWindow: opts?.contextWindow ?? 200000,
    maxOutputTokens: 8192,
    streaming: true,
    structuredOutput: true,
    thinking: opts?.thinking ?? false,
    reasoningLevels: opts?.reasoningLevels ?? [],
    fast: opts?.fast ?? false,
    toolCalling: true,
    inputModalities: opts?.inputModalities ?? (opts?.vision ? ["text", "image"] : ["text"]),
    assumed: opts?.assumed ?? [],
  };
  return {
    info,
    providers: opts?.providerName
      ? [{ providerID: opts.providerID ?? "p1", providerName: opts.providerName, weight: 1, disabled: false, info }]
      : [],
  };
}

function makeSkill(id: string, name: string, description: string, disabled = false): Skill {
  return {
    id,
    name,
    description,
    content: `# ${name}`,
    disabled,
    overridden: false,
    readOnly: false,
    source: "user",
  };
}

function makeDirectoryItem(
  kind: "contact" | "group",
  sourceID: string,
  name: string,
  opts?: { channelID?: string; channelType?: string; remark?: string; summary?: string; avatarURL?: string },
): DirectoryItem {
  const channelID = opts?.channelID ?? "ch_dc";
  const segment = kind === "contact" ? "contacts" : "groups";
  return {
    identityURI: `morning://channels/${channelID}/${segment}/${encodeURIComponent(sourceID)}`,
    channelID,
    channelType: opts?.channelType ?? "discord",
    kind,
    sourceID,
    name,
    remark: opts?.remark,
    summary: opts?.summary,
    avatarURL: opts?.avatarURL,
    refCount: 1,
    orphaned: false,
  };
}

function setSelectionAt(node: Node, offset: number) {
  const sel = window.getSelection();
  if (!sel) return;
  const range = document.createRange();
  range.setStart(node, offset);
  range.collapse(true);
  sel.removeAllRanges();
  sel.addRange(range);
  document.dispatchEvent(new Event("selectionchange"));
}

async function setPromptText(editor: HTMLElement, text: string) {
  await act(async () => {
    const paragraphs = Array.from(editor.querySelectorAll("p"));
    for (const extra of paragraphs.slice(1)) extra.remove();
    const p = paragraphs[0] ?? editor;
    p.textContent = text;
    if (p.firstChild) {
      setSelectionAt(p.firstChild, text.length);
    } else {
      setSelectionAt(p, 0);
    }
    await Promise.resolve();
    await Promise.resolve();
  });
}

async function appendPromptText(editor: HTMLElement, text: string) {
  await act(async () => {
    const p = editor.querySelector("p")!;
    const last = p.lastChild;
    if (last && last.nodeType === Node.TEXT_NODE) {
      last.textContent = `${last.textContent ?? ""}${text}`;
      setSelectionAt(last, (last.textContent ?? "").length);
    } else {
      const node = document.createTextNode(text);
      p.appendChild(node);
      setSelectionAt(node, text.length);
    }
    await Promise.resolve();
    await Promise.resolve();
  });
}

async function moveCaretToOffset(editor: HTMLElement, offset: number) {
  await new Promise((r) => setTimeout(r, offset === 0 ? 220 : 60));
  await act(async () => {
    const p = editor.querySelector("p")!;
    const textNode = p.firstChild;
    if (textNode && textNode.nodeType === Node.TEXT_NODE) {
      const clamped = Math.max(0, Math.min(offset, (textNode.textContent ?? "").length));
      setSelectionAt(textNode, clamped);
    } else {
      setSelectionAt(p, 0);
    }
    await Promise.resolve();
    await Promise.resolve();
  });
}

function clickEffortStop(slider: HTMLElement, stopIndex: number, stopCount: number) {
  vi.spyOn(slider, "getBoundingClientRect").mockReturnValue({
    x: 0,
    y: 0,
    left: 0,
    top: 0,
    right: 222,
    bottom: 28,
    width: 222,
    height: 28,
    toJSON: () => ({}),
  });
  const fraction = stopCount <= 1 ? 0 : stopIndex / (stopCount - 1);
  const clientX = 11 + fraction * 200;
  fireEvent.pointerDown(slider, { pointerId: 1, button: 0, clientX });
  fireEvent.pointerUp(slider, { pointerId: 1, button: 0, clientX });
}

describe("ComposerBox", () => {
  beforeEach(() => {
    localStorage.clear();
    chooseLocale("en");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("blocks Enter during IME composition, keyCode 229, and within 50ms of compositionend", () => {
    const onSubmit = vi.fn();
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ComposerBox
          value="你好"
          onChange={() => {}}
          onSubmit={onSubmit}
          canSubmit
          ariaLabel="Message"
          placeholder="Type a message"
        />
      </QueryClientProvider>,
    );
    const textarea = screen.getByRole("textbox", { name: "Message" });

    const composing = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(composing, "isComposing", { value: true });
    textarea.dispatchEvent(composing);
    expect(onSubmit).not.toHaveBeenCalled();

    const processKey = new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true });
    textarea.dispatchEvent(processKey);
    expect(onSubmit).not.toHaveBeenCalled();

    const compEnd = new Event("compositionend", { bubbles: true });
    Object.defineProperty(compEnd, "timeStamp", { value: 1000 });
    textarea.dispatchEvent(compEnd);

    const immediateEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(immediateEnter, "timeStamp", { value: 1020 });
    textarea.dispatchEvent(immediateEnter);
    expect(onSubmit).not.toHaveBeenCalled();

    const shiftEnter = new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(shiftEnter, "timeStamp", { value: 1100 });
    textarea.dispatchEvent(shiftEnter);
    expect(onSubmit).not.toHaveBeenCalled();

    const realEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(realEnter, "timeStamp", { value: 1100 });
    textarea.dispatchEvent(realEnter);
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });

  it("preserves Cmd/Ctrl/Alt+Enter send shortcuts on default external channel textarea (assistantMode=false) while Shift+Enter inserts newline (M4)", () => {
    const onSubmit = vi.fn();
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ComposerBox
          value="a"
          onChange={() => {}}
          onSubmit={onSubmit}
          canSubmit
          ariaLabel="Message"
          placeholder="Type a message"
        />
      </QueryClientProvider>,
    );
    const textarea = screen.getByRole("textbox", { name: "Message" });
    expect(textarea.tagName).toBe("TEXTAREA");

    const combos = [
      { key: "Enter", metaKey: true },
      { key: "Enter", ctrlKey: true },
      { key: "Enter", altKey: true },
      { key: "Enter" },
    ];
    for (const [idx, init] of combos.entries()) {
      const ev = new KeyboardEvent("keydown", { ...init, bubbles: true, cancelable: true });
      textarea.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      expect(onSubmit).toHaveBeenCalledTimes(idx + 1);
    }

    const shiftEnter = new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true, cancelable: true });
    textarea.dispatchEvent(shiftEnter);
    expect(shiftEnter.defaultPrevented).toBe(false);
    expect(onSubmit).toHaveBeenCalledTimes(4);
  });

  it("submits once on Cmd/Ctrl/Alt+Enter in assistantMode (idle and running steer) while preserving Shift+Enter newline and IME guards", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const onSubmit = vi.fn();
    const onSteer = vi.fn();
    let latestValue = "hello";
    function Harness({ running = false }: { running?: boolean }) {
      const [value, setValue] = useState("hello");
      latestValue = value;
      return (
        <ComposerBox
          value={value}
          onChange={setValue}
          onSubmit={onSubmit}
          onSteer={onSteer}
          isRunning={running}
          canSubmit={Boolean(value.trim())}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      );
    }

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <Harness />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    editor.focus();
    await setPromptText(editor, "hello");

    const combos = [
      { key: "Enter", metaKey: true },
      { key: "Enter", ctrlKey: true },
      { key: "Enter", altKey: true },
      { key: "Enter" },
    ];
    for (const [idx, init] of combos.entries()) {
      const ev = new KeyboardEvent("keydown", { ...init, keyCode: 13, bubbles: true, cancelable: true });
      Object.defineProperty(ev, "timeStamp", { value: 2000 + idx * 100 });
      fireEvent(editor, ev);
      expect(onSubmit).toHaveBeenCalledTimes(idx + 1);
      expect(onSteer).toHaveBeenCalledTimes(0);
      expect(ev.defaultPrevented).toBe(true);
      expect(editor.querySelectorAll("p")).toHaveLength(1);
    }

    rerender(
      <QueryClientProvider client={qc}>
        <Harness running />
      </QueryClientProvider>,
    );
    for (const [idx, init] of combos.entries()) {
      const ev = new KeyboardEvent("keydown", { ...init, keyCode: 13, bubbles: true, cancelable: true });
      Object.defineProperty(ev, "timeStamp", { value: 3000 + idx * 100 });
      fireEvent(editor, ev);
      expect(onSteer).toHaveBeenCalledTimes(idx + 1);
      expect(onSubmit).toHaveBeenCalledTimes(4);
      expect(ev.defaultPrevented).toBe(true);
      expect(editor.querySelectorAll("p")).toHaveLength(1);
    }

    rerender(
      <QueryClientProvider client={qc}>
        <Harness running={false} />
      </QueryClientProvider>,
    );
    const composing = new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(composing, "isComposing", { value: true });
    Object.defineProperty(composing, "timeStamp", { value: 4000 });
    fireEvent(editor, composing);
    expect(onSubmit).toHaveBeenCalledTimes(4);

    const processKey = new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true });
    Object.defineProperty(processKey, "timeStamp", { value: 4100 });
    fireEvent(editor, processKey);
    expect(processKey.defaultPrevented).toBe(false);
    expect(editor.querySelectorAll("p")).toHaveLength(1);
    expect(onSubmit).toHaveBeenCalledTimes(4);

    const compEnd = new Event("compositionend", { bubbles: true });
    Object.defineProperty(compEnd, "timeStamp", { value: 5000 });
    fireEvent(editor, compEnd);
    const immediateCmdEnter = new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(immediateCmdEnter, "timeStamp", { value: 5020 });
    fireEvent(editor, immediateCmdEnter);
    expect(onSubmit).toHaveBeenCalledTimes(4);

    await moveCaretToOffset(editor, 2);
    const shiftEnter = new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(shiftEnter, "timeStamp", { value: 5200 });
    fireEvent(editor, shiftEnter);
    expect(editor.querySelectorAll("p")).toHaveLength(2);
    expect(latestValue).toBe("he\nllo");
    expect(onSubmit).toHaveBeenCalledTimes(4);
    expect(onSteer).toHaveBeenCalledTimes(4);
  });

  it("keeps assistantMode ProseMirror paragraph intact on keyCode 229 Enter, sends exact canonical steer payload, and shows empty hint for empty @ and / directories (M3, M6, Consider)", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/directory") return ok({ items: [], pagination: {}, coverage: { excludedChannels: [] } });
      if (path === "/api/v1/workspace/nodes") return ok([]);
      if (path === "/api/v1/skills") return ok({ items: [], pagination: {} });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const submitted: string[] = [];
    const steered: string[] = [];
    let latestValue = "文字";
    function Harness({ running = false }: { running?: boolean }) {
      const [value, setValue] = useState("文字");
      latestValue = value;
      return (
        <ComposerBox
          value={value}
          onChange={setValue}
          onSubmit={() => submitted.push(value)}
          onSteer={() => steered.push(value)}
          isRunning={running}
          canSubmit={Boolean(value.trim())}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      );
    }

    const { rerender } = render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    editor.focus();

    await setPromptText(editor, "文字");
    const imeEnd = new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true });
    fireEvent(editor, imeEnd);
    expect(imeEnd.defaultPrevented).toBe(false);
    expect(editor.querySelectorAll("p")).toHaveLength(1);
    expect(editor.textContent).toBe("文字");
    expect(latestValue).toBe("文字");
    expect(submitted).toHaveLength(0);

    await setPromptText(editor, "Hi");
    await moveCaretToOffset(editor, 1);
    const imeMid = new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true });
    fireEvent(editor, imeMid);
    expect(imeMid.defaultPrevented).toBe(false);
    expect(editor.querySelectorAll("p")).toHaveLength(1);
    expect(editor.textContent).toBe("Hi");
    expect(latestValue).toBe("Hi");
    expect(submitted).toHaveLength(0);

    fireEvent.keyDown(editor, { key: "Enter", shiftKey: true });
    expect(editor.querySelectorAll("p")).toHaveLength(2);
    expect(latestValue).toBe("H\ni");

    await setPromptText(editor, "@");
    await waitFor(() => {
      expect(document.querySelector('[data-composer-autocomplete-status="empty"]')).toBeTruthy();
    });
    const atEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(atEnter, "timeStamp", { value: 3000 });
    fireEvent(editor, atEnter);
    expect(submitted).toEqual(["@"]);

    await setPromptText(editor, "/");
    await waitFor(() => {
      expect(document.querySelector('[data-composer-autocomplete-status="empty"]')).toBeTruthy();
    });
    const slashEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(slashEnter, "timeStamp", { value: 3100 });
    fireEvent(editor, slashEnter);
    expect(submitted).toEqual(["@", "/"]);

    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness running />
      </QueryClientProvider>,
    );
    const canonicalSteer =
      "Sync @[Morning Design](morning://channels/work/groups/design) on @[Q4 Plan v2](workspace://Projects/Q4%20Plan%20%28v2%29.md)";
    await setPromptText(editor, "");
    const pasteSteer = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(pasteSteer, "clipboardData", {
      value: { files: [], getData: (t: string) => (t === "text/plain" ? canonicalSteer : "") },
    });
    fireEvent(editor, pasteSteer);
    expect(editor.querySelectorAll("[data-mention-pill]")).toHaveLength(2);
    const steerEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(steerEnter, "timeStamp", { value: 3200 });
    fireEvent(editor, steerEnter);
    expect(steered).toEqual([canonicalSteer]);
  });

  it("renders strict 4-control single-row Orca footer in assistantMode (Attach + Permissions | Model+Reasoning + Send) with no Reference/Settings/Reasoning/Skills buttons", async () => {
    const config = {
      modelID: "",
      reasoning: "medium" as const,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("anthropic/claude-opus-4.5", "Claude Opus 4.5", { thinking: true, vision: true, contextWindow: 200000, providerName: "Anthropic" }),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "anthropic/claude-opus-4.5" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const { container } = render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox
          value="hello"
          onChange={() => {}}
          onSubmit={() => {}}
          canSubmit
          onAttachClick={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const footer = container.querySelector<HTMLElement>("[data-composer-footer]")!;
    expect(footer).toBeTruthy();
    expect(footer.className).not.toContain("flex-wrap");

    const buttons = within(footer).getAllByRole("button").concat(within(footer).queryAllByRole("combobox"));
    expect(buttons).toHaveLength(4);
    expect(within(footer).getByRole("button", { name: shellText("AssistantAttach") })).toBeTruthy();
    expect(footer.querySelector("[data-composer-permission]")).toBeTruthy();
    expect(footer.querySelector("[data-composer-model]")).toBeTruthy();
    expect(within(footer).getByRole("button", { name: assistantText.send })).toBeTruthy();

    expect(footer.querySelector("[data-composer-reasoning]")).toBeNull();
    expect(footer.querySelector("[data-composer-skills]")).toBeNull();
    expect(within(footer).queryByRole("button", { name: /Reference|引用/i })).toBeNull();
    expect(within(footer).queryByRole("button", { name: /Settings|设置/i })).toBeNull();

    const modelPill = footer.querySelector<HTMLElement>("[data-composer-model]")!;
    await waitFor(() => expect(modelPill.textContent).toContain("Claude Opus 4.5"));
    expect(modelPill.querySelector('[data-vendor-icon="anthropic"]')).toBeTruthy();
    expect(modelPill.textContent).toContain(`· ${assistantText.reasoningMedium}`);
    expect(modelPill.textContent).not.toContain("Default");
  });

  it("switches permission tiers locally via the icon-only Permissions switcher with zero PUT /chat/config calls, updates visible Lucide icon and tooltip, and keeps global chat-config untouched", async () => {
    const config = {
      modelID: "",
      reasoning: "" as "" | "off" | "low" | "medium" | "high",
      permissionMode: "standard" as "read_only" | "standard" | "full_access",
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(config)) as never);
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-id");

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          isRunning
          canStop
          onStop={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const permTrigger = await waitFor(() => {
      const btn = document.querySelector<HTMLButtonElement>("[data-composer-permission]");
      expect(btn).toBeTruthy();
      expect(btn?.getAttribute("data-value")).toBe("standard");
      return btn!;
    });
    expect(permTrigger.querySelector("svg.lucide-shield")).toBeTruthy();
    fireEvent.focus(permTrigger);
    expect((await screen.findByRole("tooltip")).textContent).toContain(
      formatMessage(assistantText.permissionTooltip, { label: assistantText.permissionStandard }),
    );
    fireEvent.blur(permTrigger);

    fireEvent.click(permTrigger);
    const readOnlyOpt = await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionReadOnly) });
    const standardOpt = screen.getByRole("menuitemradio", { name: new RegExp(assistantText.permissionStandard) });
    const fullAccessOpt = screen.getByRole("menuitemradio", { name: new RegExp(assistantText.permissionFullAccess) });
    expect(standardOpt.getAttribute("aria-checked")).toBe("true");
    expect(readOnlyOpt.getAttribute("aria-checked")).toBe("false");
    expect(fullAccessOpt.getAttribute("aria-checked")).toBe("false");

    fireEvent.click(fullAccessOpt);
    await waitFor(() => expect(permTrigger.getAttribute("data-value")).toBe("full_access"));
    expect(put).not.toHaveBeenCalled();
    expect(permTrigger.querySelector("svg.lucide-shield-alert")).toBeTruthy();
    expect(permTrigger.getAttribute("aria-label")).toBe(
      formatMessage(assistantText.permissionTooltip, { label: assistantText.permissionFullAccess }),
    );
    expect((queryClient.getQueryData(chatKeys.config()) as typeof config | undefined)?.permissionMode).toBe("standard");
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.focus(permTrigger);
    expect((await screen.findByRole("tooltip")).textContent).toContain(
      formatMessage(assistantText.permissionTooltip, { label: assistantText.permissionFullAccess }),
    );
    fireEvent.blur(permTrigger);

    act(() => chooseLocale("zh-Hans"));
    fireEvent.click(permTrigger);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionReadOnly) }));
    await waitFor(() => expect(permTrigger.getAttribute("data-value")).toBe("read_only"));
    expect(put).not.toHaveBeenCalled();
    expect(permTrigger.querySelector("svg.lucide-eye")).toBeTruthy();
    expect(permTrigger.getAttribute("aria-label")).toBe(
      formatMessage(assistantText.permissionTooltip, { label: assistantText.permissionReadOnly }),
    );
    expect(toastSuccess).not.toHaveBeenCalled();

    fireEvent.focus(permTrigger);
    expect((await screen.findByRole("tooltip")).textContent).toContain(
      formatMessage(assistantText.permissionTooltip, { label: assistantText.permissionReadOnly }),
    );
  });

  it("distinguishes pending and failed chat config from confirmed standard and prevents stale GET from overwriting fresh PUT", async () => {
    const firstGet = new Promise<ReturnType<typeof ok>>(() => {});
    let getMode: "pending" | "error" | "stale-race" = "pending";
    let staleGetResolver: ((value: ReturnType<typeof ok>) => void) | undefined;

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/chat/config") {
        if (getMode === "pending") return firstGet;
        if (getMode === "error") throw new Error("config read failed");
        return new Promise<ReturnType<typeof ok>>((resolve) => {
          staleGetResolver = resolve;
        });
      }
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) =>
      ok({
        modelID: "",
        reasoning: "",
        permissionMode: "full_access",
        recentMessages: 20,
        maxSteps: 32,
        timeoutSeconds: 1800,
        ...opts.body,
      })) as never);

    const pendingQC = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const pendingView = render(
      <QueryClientProvider client={pendingQC}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );
    const pendingBtn = pendingView.container.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    expect(pendingBtn.disabled).toBe(true);
    expect(pendingBtn.getAttribute("data-value")).toBe("");
    expect(pendingBtn.querySelector("svg.lucide-shield")).toBeNull();
    fireEvent.click(pendingBtn);
    expect(screen.queryByRole("menu", { name: assistantText.permissionMode })).toBeNull();
    pendingView.unmount();

    getMode = "error";
    const errQC = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const errView = render(
      <QueryClientProvider client={errQC}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );
    const errBtn = errView.container.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    await waitFor(() => expect(errBtn.getAttribute("data-status")).toBe("error"));
    expect(errBtn.getAttribute("data-value")).toBe("");
    expect(errBtn.querySelector("svg.lucide-shield")).toBeNull();

    getMode = "stale-race";
    fireEvent.click(errBtn);
    expect(screen.queryByRole("menu", { name: assistantText.permissionMode })).toBeNull();
    expect(put).not.toHaveBeenCalled();
    await waitFor(() => expect(staleGetResolver).toBeDefined());
    await act(async () => {
      staleGetResolver?.(
        ok({
          modelID: "",
          reasoning: "",
          permissionMode: "full_access",
          recentMessages: 20,
          maxSteps: 32,
          timeoutSeconds: 1800,
        }),
      );
      await Promise.resolve();
    });
    await waitFor(() => {
      const recovered = errView.container.querySelector<HTMLButtonElement>("[data-composer-permission]");
      expect(recovered?.getAttribute("data-value")).toBe("full_access");
      expect(recovered?.querySelector("svg.lucide-shield-alert")).toBeTruthy();
    });
    errView.unmount();

    staleGetResolver = undefined;
    getMode = "stale-race";
    const raceQC = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    raceQC.setQueryData(chatKeys.config(), {
      modelID: "",
      reasoning: "",
      permissionMode: "standard",
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    });
    render(
      <QueryClientProvider client={raceQC}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );
    await waitFor(() => expect(staleGetResolver).toBeDefined());
    const raceBtn = document.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    fireEvent.click(raceBtn);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionFullAccess) }));
    await waitFor(() => expect(raceBtn.getAttribute("data-value")).toBe("full_access"));

    await act(async () => {
      staleGetResolver?.(
        ok({
          modelID: "",
          reasoning: "",
          permissionMode: "standard",
          recentMessages: 20,
          maxSteps: 32,
          timeoutSeconds: 1800,
        }),
      );
      await Promise.resolve();
    });
    expect(raceBtn.getAttribute("data-value")).toBe("full_access");
    expect(put).not.toHaveBeenCalled();
  });

  it("renders dual-state running controls (Queue/Steer with draft, Stop/Stopping without draft), guards double-click stop, and allows Model+Reasoning trigger to shrink", async () => {
    const longModel = makeModel("anthropic/claude-opus-4.5-enterprise-long-edition", "Claude Opus 4.5 Enterprise Long Model Name", {
      thinking: true,
      providerName: "Anthropic",
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "high", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [longModel] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: longModel.info.id });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const onQueue = vi.fn();
    const onSteer = vi.fn();
    const onStop = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container, rerender } = render(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          onQueue={onQueue}
          onSteer={onSteer}
          onStop={onStop}
          isRunning={false}
          canStop={false}
          canSubmit={false}
          onAttachClick={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const countFooterControls = () => {
      const footer = container.querySelector<HTMLElement>("[data-composer-footer]")!;
      return within(footer).getAllByRole("button").concat(within(footer).queryAllByRole("combobox"));
    };

    expect(countFooterControls()).toHaveLength(4);
    const modelBtn = container.querySelector<HTMLButtonElement>("[data-composer-model]")!;
    await waitFor(() => expect(modelBtn.textContent).toContain("Claude Opus 4.5 Enterprise Long Model Name"));
    expect(modelBtn.className.split(/\s+/)).toContain("shrink");
    expect(modelBtn.className.split(/\s+/)).toContain("min-w-0");
    expect(modelBtn.className.split(/\s+/)).not.toContain("shrink-0");
    expect(modelBtn.parentElement?.className.split(/\s+/)).toEqual(expect.arrayContaining(["min-w-0", "flex-1", "justify-end"]));

    rerender(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          onQueue={onQueue}
          onSteer={onSteer}
          onStop={onStop}
          isRunning
          canStop
          canSubmit={false}
          onAttachClick={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );
    expect(countFooterControls()).toHaveLength(4);
    expect(container.querySelector("[data-composer-steer-bar]")).toBeNull();
    const stopBtn = within(container.querySelector<HTMLElement>("[data-composer-footer]")!).getByRole("button", { name: assistantText.stopReply });
    fireEvent.click(stopBtn, { detail: 2 });
    expect(onStop).not.toHaveBeenCalled();
    fireEvent.click(stopBtn, { detail: 1 });
    expect(onStop).toHaveBeenCalledTimes(1);

    rerender(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          onQueue={onQueue}
          onSteer={onSteer}
          onStop={onStop}
          isRunning
          stopping
          canStop
          canSubmit={false}
          onAttachClick={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );
    const stoppingBtn = container.querySelector<HTMLButtonElement>("[data-composer-stopping]")!;
    expect(stoppingBtn).toBeTruthy();
    expect(stoppingBtn.disabled).toBe(true);
    expect(stoppingBtn.textContent).toContain(assistantText.stopping);

    rerender(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value="follow-up instruction"
          onChange={() => {}}
          onSubmit={() => {}}
          onQueue={onQueue}
          onSteer={onSteer}
          onStop={onStop}
          isRunning
          canStop
          canSubmit
          onAttachClick={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );
    const footer = container.querySelector<HTMLElement>("[data-composer-footer]")!;
    expect(container.querySelector("[data-composer-steer-bar]")).toBeNull();
    fireEvent.click(within(footer).getByRole("button", { name: assistantText.queue }));
    expect(onQueue).toHaveBeenCalledTimes(1);
    fireEvent.click(within(footer).getByRole("button", { name: assistantText.steer }));
    expect(onSteer).toHaveBeenCalledTimes(1);

    const editor = await screen.findByRole("textbox", { name: "Message" });
    fireEvent.keyDown(editor, { key: "Enter" });
    expect(onQueue).toHaveBeenCalledTimes(2);
    fireEvent.keyDown(editor, { key: "Enter", metaKey: true });
    expect(onSteer).toHaveBeenCalledTimes(2);
    fireEvent.keyDown(editor, { key: "Enter", ctrlKey: true });
    expect(onSteer).toHaveBeenCalledTimes(3);
  });

  it("shows an explicit unconfigured model label when no model is configured, then displays the actual model name once default is configured", async () => {
    let defaultModelID = "";
    let models: AvailableModel[] = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("No model configured"));
    expect(modelTrigger.textContent).not.toContain(assistantText.defaultModel);
    fireEvent.focus(modelTrigger);
    expect((await screen.findByRole("tooltip")).textContent).toContain("No model configured");
    fireEvent.blur(modelTrigger);

    act(() => chooseLocale("zh-Hans"));
    await waitFor(() => expect(modelTrigger.textContent).toContain("未配置模型"));
    expect(modelTrigger.textContent).not.toContain("默认模型");
    fireEvent.focus(modelTrigger);
    expect((await screen.findByRole("tooltip")).textContent).toContain("未配置模型");
    fireEvent.blur(modelTrigger);

    defaultModelID = "anthropic/claude-opus-4.5";
    models = [makeModel("anthropic/claude-opus-4.5", "Claude Opus 4.5", { thinking: true, providerName: "Anthropic" })];
    await act(async () => {
      await qc.invalidateQueries();
    });
    await waitFor(() => expect(modelTrigger.textContent).toContain("Claude Opus 4.5"));
  });

  it("keeps combined Model+Reasoning popover open on model selection, aligns end, adjusts reasoning, and disables reasoning cleanly on non-thinking models without clearing saved value", async () => {
    let config = {
      modelID: "anthropic/claude-opus-4.5",
      reasoning: "high" as "" | "off" | "low" | "medium" | "high",
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("anthropic/claude-opus-4.5", "Claude Opus 4.5", { thinking: true, vision: true, contextWindow: 200000, providerName: "Anthropic" }),
      makeModel("openai/gpt-4o", "GPT-4o", { thinking: false, vision: true, contextWindow: 128000, providerName: "OpenAI" }),
      makeModel("deepseek/deepseek-r1", "DeepSeek R1", { thinking: true, contextWindow: 128000, providerName: "DeepSeek" }),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "anthropic/claude-opus-4.5" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-id");

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("Claude Opus 4.5");
      expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningHigh}`);
    });

    fireEvent.click(modelTrigger);
    const searchInput = await screen.findByPlaceholderText(operationsControlsText.searchIdsOrNames);
    const popoverContent = searchInput.closest<HTMLElement>("[data-align]")!;
    expect(popoverContent.getAttribute("data-align")).toBe("end");

    const listbox = screen.getByRole("listbox", { name: assistantText.model });
    expect(within(listbox).getAllByRole("group").length).toBeGreaterThanOrEqual(2);
    expect(listbox.querySelector('[data-vendor-icon="anthropic"]')).toBeTruthy();
    expect(listbox.querySelector('[data-vendor-icon="openai"]')).toBeTruthy();

    fireEvent.change(searchInput, { target: { value: "gpt 4o" } });
    fireEvent.keyDown(searchInput, { key: "Enter" });
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "openai/gpt-4o" } }));

    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();
    await waitFor(() => expect(modelTrigger.textContent).toContain("GPT-4o"));
    expect(modelTrigger.textContent).not.toContain(`· ${assistantText.reasoningHigh}`);
    expect(screen.queryByRole("radiogroup", { name: assistantText.reasoningEffort })).toBeNull();
    const disabledSlider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(disabledSlider.getAttribute("aria-disabled")).toBe("true");
    expect(disabledSlider.getAttribute("aria-valuetext")).toBe(assistantText.reasoningUnsupported);
    expect(disabledSlider.getAttribute("title")).toBe(assistantText.reasoningUnsupported);
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("—");
    expect(document.querySelector("[data-effort-thumb]")).toBeNull();
    expect(screen.queryByText(assistantText.reasoningEffort)).toBeNull();
    expect(document.querySelector("[data-composer-fast-slot]")).toBeTruthy();
    expect(document.querySelector("[data-composer-fast-toggle]")).toBeNull();
    expect(config.reasoning).toBe("high");

    fireEvent.keyDown(searchInput, { key: "Escape" });
    expect((searchInput as HTMLInputElement).value).toBe("");
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();

    fireEvent.click(within(listbox).getByRole("option", { name: /DeepSeek R1/ }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "deepseek/deepseek-r1" } }));
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();

    const reasoningSlider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(reasoningSlider.getAttribute("aria-disabled")).toBeNull();
    expect(reasoningSlider.getAttribute("aria-valuetext")).toBe(assistantText.reasoningHigh);
    clickEffortStop(reasoningSlider, 2, 5);
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { reasoning: "low" } }));
    await waitFor(() => expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningLow}`));
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("keeps vendor group headers visible for short cross-vendor model search results and supports Home/End/Arrow navigation", async () => {
    const config = {
      modelID: "",
      reasoning: "" as const,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/o3-pro", "o3 Pro", { thinking: true, providerName: "OpenAI" }),
      makeModel("google/gemini-2.5-pro", "Gemini 2.5 Pro", { thinking: true, providerName: "Google" }),
      makeModel("anthropic/claude-opus-4.5", "Claude Opus 4.5", { thinking: true, providerName: "Anthropic" }),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => ok({ ...config, ...opts.body })) as never);

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("No model configured"));

    fireEvent.click(modelTrigger);
    const searchInput = await screen.findByPlaceholderText(operationsControlsText.searchIdsOrNames);
    const listbox = screen.getByRole("listbox", { name: assistantText.model });
    expect(within(listbox).getByRole("option", { name: assistantText.defaultModel })).toBeTruthy();

    fireEvent.change(searchInput, { target: { value: "pro" } });
    expect(within(listbox).getAllByRole("option")).toHaveLength(2);
    expect(within(listbox).getAllByRole("group")).toHaveLength(2);
    const openAIGroup = within(listbox).getByRole("group", { name: "OpenAI" });
    expect(within(openAIGroup).getByText("OpenAI")).toBeTruthy();
    expect(within(openAIGroup).getByRole("option", { name: /o3 Pro/ })).toBeTruthy();
    const googleGroup = within(listbox).getByRole("group", { name: "Google" });
    expect(within(googleGroup).getByText("Google")).toBeTruthy();
    expect(within(googleGroup).getByRole("option", { name: /Gemini 2\.5 Pro/ })).toBeTruthy();

    fireEvent.keyDown(searchInput, { key: "End" });
    fireEvent.keyDown(searchInput, { key: "Home" });
    fireEvent.keyDown(searchInput, { key: "ArrowDown" });
    fireEvent.keyDown(searchInput, { key: "Enter" });
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "google/gemini-2.5-pro" } }));

    fireEvent.change(searchInput, { target: { value: "gemini" } });
    expect(within(listbox).getAllByRole("option")).toHaveLength(1);
    expect(within(listbox).queryAllByRole("group")).toHaveLength(0);
  });

  it("guards keyboard Enter model selection while saving is pending and persists final selection cleanly", async () => {
    const config = {
      modelID: "",
      reasoning: "" as const,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/o3-pro", "o3 Pro", { thinking: true, providerName: "OpenAI" }),
      makeModel("google/gemini-2.5-pro", "Gemini 2.5 Pro", { thinking: true, providerName: "Google" }),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    let resolveFirstPut: ((value: ReturnType<typeof ok>) => void) | undefined;
    const firstPut = new Promise<ReturnType<typeof ok>>((resolve) => {
      resolveFirstPut = resolve;
    });
    let putCount = 0;
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      putCount += 1;
      if (putCount === 1) return firstPut;
      return ok({ ...config, ...opts.body });
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("No model configured"));
    fireEvent.click(modelTrigger);
    const searchInput = await screen.findByPlaceholderText(operationsControlsText.searchIdsOrNames);
    fireEvent.change(searchInput, { target: { value: "pro" } });

    fireEvent.keyDown(searchInput, { key: "Enter" });
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "openai/o3-pro" } });

    fireEvent.keyDown(searchInput, { key: "ArrowDown" });
    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(put).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolveFirstPut?.(ok({ ...config, modelID: "openai/o3-pro" }));
      await Promise.resolve();
    });
    await waitFor(() => expect(modelTrigger.getAttribute("data-value")).toBe("openai/o3-pro"));

    fireEvent.keyDown(searchInput, { key: "Enter" });
    await waitFor(() => expect(put).toHaveBeenCalledTimes(2));
    expect(put).toHaveBeenLastCalledWith("/api/v1/chat/config", { body: { modelID: "google/gemini-2.5-pro" } });
    await waitFor(() => expect(modelTrigger.getAttribute("data-value")).toBe("google/gemini-2.5-pro"));
    expect((qc.getQueryData(chatKeys.config()) as { modelID?: string } | undefined)?.modelID).toBe("google/gemini-2.5-pro");
  });

  it("provides non-focus-stealing @ autocomplete with SourceAvatar, inline avatar/icon mention pills (zero raw URIs), atomic Backspace+Undo, copy/paste round-trip, Escape site-dismiss, 0-match Enter submit, and IME guard", async () => {
    localStorage.setItem(
      "morning-library-recent",
      JSON.stringify([{ id: "node_1", path: "/Projects/Q4 Plan (v2).md", kind: "document", name: "Q4 Plan (v2)" }]),
    );
    const alice = makeDirectoryItem("contact", "dc_alice", "Alice [PM]", {
      channelType: "discord",
      remark: "Product",
      avatarURL: "media://file_0000000000e008000000000001",
    });
    const engGroup = makeDirectoryItem("group", "grp_eng", "Engineering", {
      channelType: "slack",
      summary: "Core team",
    });
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
      if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/directory") {
        const kw = String(opts?.params?.query?.keyword ?? "").toLowerCase();
        const all = [alice, engGroup];
        const items = kw ? all.filter((i) => i.name.toLowerCase().includes(kw)) : all;
        return ok({ items, pagination: {}, coverage: { excludedChannels: [] } });
      }
      if (path === "/api/v1/workspace/nodes") {
        const kw = String(opts?.params?.query?.nameContains ?? "").toLowerCase();
        const items = kw && "q4 plan (v2)".includes(kw)
          ? [{ id: "node_1", path: "/Projects/Q4 Plan (v2).md", kind: "document", name: "Q4 Plan (v2)" }]
          : [];
        return ok(items);
      }
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const submitted: string[] = [];
    const onSubmit = vi.fn();
    const onEscape = vi.fn();
    let latestValue = "";
    function Harness() {
      const [value, setValue] = useState("");
      latestValue = value;
      return (
        <ComposerBox
          value={value}
          onChange={setValue}
          onSubmit={() => {
            submitted.push(value);
            onSubmit();
          }}
          onEscape={onEscape}
          canSubmit={Boolean(value.trim())}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      );
    }

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    expect(editor.tagName).toBe("DIV");
    editor.focus();
    expect(document.activeElement).toBe(editor);

    await setPromptText(editor, "Review @");
    const listbox = await screen.findByRole("listbox", { name: assistantText.autocompleteMentions });
    expect(document.activeElement).toBe(editor);
    expect(await within(listbox).findByText(assistantText.autocompletePeopleAndGroups)).toBeTruthy();
    expect(within(listbox).getByText(assistantText.autocompleteLibrary)).toBeTruthy();

    const aliceOpt = within(listbox).getByRole("option", { name: /Alice \[PM\]/ });
    const aliceImg = aliceOpt.querySelector("img");
    expect(aliceImg).toBeTruthy();
    expect(aliceImg?.getAttribute("src")).toBe("/files/file_0000000000e008000000000001");

    const engOpt = within(listbox).getByRole("option", { name: /Engineering/ });
    expect(engOpt.querySelector("img")).toBeNull();
    expect(engOpt.querySelector("[data-group-badge]")).toBeTruthy();
    expect((getSpy.mock.calls as unknown[][]).some((call) => String(call[0]).includes("/api/v1/channels/"))).toBe(false);

    fireEvent.keyDown(editor, { key: "End" });
    expect(within(listbox).getByRole("option", { name: /Q4 Plan \(v2\)/ }).getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editor, { key: "Home" });
    expect(aliceOpt.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editor, { key: "ArrowDown" });
    expect(engOpt.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editor, { key: "ArrowUp" });
    expect(aliceOpt.getAttribute("aria-selected")).toBe("true");

    const libOpt = within(listbox).getByRole("option", { name: /Q4 Plan \(v2\)/ });
    const md = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    libOpt.dispatchEvent(md);
    expect(md.defaultPrevented).toBe(true);
    fireEvent.click(libOpt);
    expect(document.activeElement).toBe(editor);
    expect(latestValue).toBe("Review @[Q4 Plan v2](workspace://Projects/Q4%20Plan%20%28v2%29.md) ");
    expect(editor.textContent).not.toContain("workspace://");
    const docPill = editor.querySelector<HTMLElement>('[data-mention-pill][data-mention-kind="document"]');
    expect(docPill).toBeTruthy();
    expect(docPill?.querySelector("[data-mention-label]")?.textContent).toBe("Q4 Plan v2");

    await appendPromptText(editor, "with @Ali");
    await screen.findByRole("option", { name: /Alice \[PM\]/ });

    fireEvent(editor, new Event("compositionstart", { bubbles: true }));
    const compEnd = new Event("compositionend", { bubbles: true });
    Object.defineProperty(compEnd, "timeStamp", { value: 2000 });
    fireEvent(editor, compEnd);
    const imeEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(imeEnter, "timeStamp", { value: 2020 });
    fireEvent(editor, imeEnter);
    expect(latestValue).toContain("with @Ali");
    expect(onSubmit).not.toHaveBeenCalled();
    const imeEsc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    Object.defineProperty(imeEsc, "timeStamp", { value: 2030 });
    fireEvent(editor, imeEsc);
    expect(screen.getByRole("listbox", { name: assistantText.autocompleteMentions })).toBeTruthy();

    const realEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(realEnter, "timeStamp", { value: 2100 });
    fireEvent(editor, realEnter);
    expect(latestValue).toBe(
      "Review @[Q4 Plan v2](workspace://Projects/Q4%20Plan%20%28v2%29.md) with @[Alice PM](morning://channels/ch_dc/contacts/dc_alice) ",
    );
    expect(editor.textContent).not.toContain("morning://");
    expect(editor.textContent).not.toContain("workspace://");
    const contactPill = editor.querySelector<HTMLElement>('[data-mention-pill][data-mention-kind="contact"]');
    expect(contactPill).toBeTruthy();
    expect(contactPill?.querySelector("img")?.getAttribute("src")).toBe("/files/file_0000000000e008000000000001");

    await new Promise((r) => setTimeout(r, 60));
    await act(async () => {
      const p = editor.querySelector("p")!;
      const trailingSpace = p.lastChild;
      if (trailingSpace && trailingSpace.nodeType === Node.TEXT_NODE) {
        setSelectionAt(trailingSpace, 0);
      }
      await Promise.resolve();
      await Promise.resolve();
    });
    fireEvent.keyDown(editor, { key: "Backspace" });
    expect(editor.querySelectorAll("[data-mention-pill]")).toHaveLength(1);
    expect(latestValue).not.toContain("morning://channels/ch_dc/contacts/dc_alice");
    fireEvent.keyDown(editor, { key: "z", metaKey: true });
    expect(editor.querySelectorAll("[data-mention-pill]")).toHaveLength(2);

    const submitEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(submitEnter, "timeStamp", { value: 2150 });
    fireEvent(editor, submitEnter);
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(submitted[0]).toContain("@[Q4 Plan v2](workspace://Projects/Q4%20Plan%20%28v2%29.md)");
    expect(submitted[0]).toContain("@[Alice PM](morning://channels/ch_dc/contacts/dc_alice)");

    await setPromptText(editor, "@Eng");
    const groupOpt = await screen.findByRole("option", { name: /Engineering/ });
    fireEvent.click(groupOpt);
    expect(latestValue).toBe("@[Engineering](morning://channels/ch_dc/groups/grp_eng) ");
    expect(editor.querySelector('[data-mention-pill][data-mention-kind="group"]')).toBeTruthy();

    await setPromptText(editor, "@Al");
    await screen.findByRole("option", { name: /Alice \[PM\]/ });
    const escEvent = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    Object.defineProperty(escEvent, "timeStamp", { value: 2200 });
    fireEvent(editor, escEvent);
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();
    expect(onEscape).not.toHaveBeenCalled();
    await setPromptText(editor, "@Ali");
    await new Promise((r) => setTimeout(r, 150));
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();

    await setPromptText(editor, "Ask @zzzz_nobody");
    await new Promise((r) => setTimeout(r, 180));
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();
    expect(document.querySelector('[data-composer-autocomplete-status="empty"]')).toBeTruthy();
    const sendEnter = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(sendEnter, "timeStamp", { value: 2500 });
    fireEvent(editor, sendEnter);
    expect(onSubmit).toHaveBeenCalledTimes(2);

    await setPromptText(editor, "");
    const pastePlain = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(pastePlain, "clipboardData", {
      value: { files: [], getData: (t: string) => (t === "text/plain" ? "cc @Alice" : "") },
    });
    fireEvent(editor, pastePlain);
    await new Promise((r) => setTimeout(r, 160));
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();

    await setPromptText(editor, "");
    const pasteMention = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(pasteMention, "clipboardData", {
      value: {
        files: [],
        getData: (t: string) => (t === "text/plain" ? "Ping @[Alice PM](morning://channels/ch_dc/contacts/dc_alice)" : ""),
      },
    });
    fireEvent(editor, pasteMention);
    expect(editor.querySelector('[data-mention-pill][data-mention-kind="contact"] img')?.getAttribute("src")).toBe(
      "/files/file_0000000000e008000000000001",
    );
    expect(editor.textContent).not.toContain("morning://");
  });

  it("provides / skill autocomplete for enabled skills only, closes on second slash, inserts /<skillID> , and lets Enter send on 0 matches", async () => {
    const skills: Skill[] = [
      makeSkill("weekly-report", "Weekly Report", "Draft a team weekly summary", false),
      makeSkill("acme.triage", "Issue Triage", "Categorize incoming bug reports", false),
      makeSkill("archived-skill", "Archived Skill", "Should be hidden", true),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/skills") return ok({ items: skills, pagination: {} });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const onSubmit = vi.fn();
    let latestValue = "";
    function Harness() {
      const [value, setValue] = useState("");
      latestValue = value;
      return (
        <ComposerBox
          value={value}
          onChange={setValue}
          onSubmit={onSubmit}
          canSubmit={Boolean(value.trim())}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      );
    }

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    editor.focus();

    await setPromptText(editor, "/");
    const listbox = await screen.findByRole("listbox", { name: assistantText.autocompleteSkills });
    expect(within(listbox).getByRole("option", { name: /Weekly Report.*\/weekly-report/ })).toBeTruthy();
    expect(within(listbox).getByRole("option", { name: /Issue Triage.*\/acme\.triage/ })).toBeTruthy();
    expect(within(listbox).queryByRole("option", { name: /Archived Skill/ })).toBeNull();

    await setPromptText(editor, "/bug");
    expect(within(listbox).getAllByRole("option")).toHaveLength(1);
    fireEvent.keyDown(editor, { key: "Tab" });
    expect(latestValue).toBe("/acme.triage ");
    expect(document.activeElement).toBe(editor);

    await setPromptText(editor, "/week");
    await screen.findByRole("listbox", { name: assistantText.autocompleteSkills });
    await setPromptText(editor, "/week/sub");
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteSkills })).toBeNull();

    await setPromptText(editor, "/no-such-skill");
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteSkills })).toBeNull();
    fireEvent.keyDown(editor, { key: "Enter" });
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });

  it("resets Escape dismissed trigger on caret move-away and parent value clear for both @ and /", async () => {
    const alice = makeDirectoryItem("contact", "dc_alice", "Alice", { channelType: "discord" });
    const skills: Skill[] = [makeSkill("weekly-report", "Weekly Report", "Draft weekly summary", false)];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/directory") return ok({ items: [alice], pagination: {}, coverage: { excludedChannels: [] } });
      if (path === "/api/v1/workspace/nodes") return ok([]);
      if (path === "/api/v1/skills") return ok({ items: skills, pagination: {} });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    let latestValue = "";
    function Harness() {
      const [value, setValue] = useState("");
      latestValue = value;
      return (
        <ComposerBox
          value={value}
          onChange={setValue}
          onSubmit={() => setValue("")}
          canSubmit={Boolean(value.trim())}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      );
    }

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    editor.focus();

    await setPromptText(editor, "/week");
    await screen.findByRole("listbox", { name: assistantText.autocompleteSkills });
    fireEvent.keyDown(editor, { key: "Escape" });
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteSkills })).toBeNull();

    await setPromptText(editor, "/weekl");
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteSkills })).toBeNull();

    await moveCaretToOffset(editor, 0);
    await moveCaretToOffset(editor, 6);
    await screen.findByRole("listbox", { name: assistantText.autocompleteSkills });

    fireEvent.keyDown(editor, { key: "Escape" });
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteSkills })).toBeNull();
    fireEvent.keyDown(editor, { key: "Enter" });
    expect(latestValue).toBe("");
    await setPromptText(editor, "/week");
    await screen.findByRole("listbox", { name: assistantText.autocompleteSkills });

    fireEvent.keyDown(editor, { key: "Escape" });
    fireEvent.keyDown(editor, { key: "Enter" });
    expect(latestValue).toBe("");

    await setPromptText(editor, "@Al");
    await screen.findByRole("listbox", { name: assistantText.autocompleteMentions });
    fireEvent.keyDown(editor, { key: "Escape" });
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();

    await setPromptText(editor, "@Ali");
    await new Promise((r) => setTimeout(r, 150));
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();

    await moveCaretToOffset(editor, 0);
    await moveCaretToOffset(editor, 4);
    await screen.findByRole("listbox", { name: assistantText.autocompleteMentions });

    fireEvent.keyDown(editor, { key: "Escape" });
    expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();
    fireEvent.keyDown(editor, { key: "Enter" });
    expect(latestValue).toBe("");
    await setPromptText(editor, "@Al");
    await screen.findByRole("listbox", { name: assistantText.autocompleteMentions });
  });

  it("never inserts stale pre-debounce @ candidates on Tab or Enter within the 120ms debounce window and submits after 0-match resolution", async () => {
    vi.useFakeTimers();
    try {
      const alice = makeDirectoryItem("contact", "dc_alice", "Alice", { channelType: "discord" });
      const eng = makeDirectoryItem("group", "grp_eng", "Engineering", { channelType: "slack" });
      vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
        if (path === "/api/v1/chat/config") {
          return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
        }
        if (path === "/api/v1/models") return ok({ items: [] });
        if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
        if (path === "/api/v1/directory") {
          const kw = String(opts?.params?.query?.keyword ?? "").toLowerCase();
          const items = kw ? [alice, eng].filter((i) => i.name.toLowerCase().includes(kw)) : [alice, eng];
          return ok({ items, pagination: {}, coverage: { excludedChannels: [] } });
        }
        if (path === "/api/v1/workspace/nodes") return ok([]);
        throw Error(`Unexpected GET ${path}`);
      }) as never);

      const onSubmit = vi.fn();
      let latestValue = "";
      function Harness() {
        const [value, setValue] = useState("");
        latestValue = value;
        return (
          <ComposerBox
            value={value}
            onChange={setValue}
            onSubmit={onSubmit}
            canSubmit={Boolean(value.trim())}
            ariaLabel="Message"
            placeholder="Type"
            assistantMode
          />
        );
      }

      render(
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <Harness />
        </QueryClientProvider>,
      );

      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      const editor = screen.getByRole("textbox", { name: "Message" });
      editor.focus();

      await setPromptText(editor, "@");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(screen.getByRole("option", { name: /Alice/ })).toBeTruthy();

      await setPromptText(editor, "@z");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(30);
      });
      expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();

      fireEvent.keyDown(editor, { key: "Tab" });
      expect(latestValue).toBe("@z");
      fireEvent.keyDown(editor, { key: "Enter" });
      expect(latestValue).toBe("@z");
      expect(onSubmit).not.toHaveBeenCalled();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(120);
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(screen.queryByRole("listbox", { name: assistantText.autocompleteMentions })).toBeNull();
      fireEvent.keyDown(editor, { key: "Enter" });
      expect(onSubmit).toHaveBeenCalledTimes(1);

      await setPromptText(editor, "@");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(screen.getByRole("option", { name: /Alice/ })).toBeTruthy();
      expect(screen.getByRole("option", { name: /Engineering/ })).toBeTruthy();

      await setPromptText(editor, "@al");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(30);
      });
      expect(screen.getByRole("option", { name: /Alice/ })).toBeTruthy();
      expect(screen.queryByRole("option", { name: /Engineering/ })).toBeNull();
      fireEvent.keyDown(editor, { key: "Tab" });
      expect(latestValue).toBe("@[Alice](morning://channels/ch_dc/contacts/dc_alice) ");
      expect(editor.textContent).not.toContain("morning://");
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps external Channel ChatPage completely isolated with plain textarea when assistantMode is false", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      throw Error(`Channel composer must not call assistant endpoint ${path}`);
    }) as never);

    function Harness() {
      const [value, setValue] = useState("");
      return (
        <ComposerBox
          value={value}
          onChange={setValue}
          onSubmit={() => {}}
          canSubmit={Boolean(value.trim())}
          onAttachClick={() => {}}
          ariaLabel="Message"
          placeholder="Type"
        />
      );
    }

    const { container } = render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness />
      </QueryClientProvider>,
    );

    expect(container.querySelector("[data-composer-permission]")).toBeNull();
    expect(container.querySelector("[data-composer-model]")).toBeNull();
    expect(container.querySelector("[data-composer-reasoning]")).toBeNull();
    expect(container.querySelector(".ProseMirror")).toBeNull();

    const textarea = screen.getByRole("textbox", { name: "Message" });
    expect(textarea.tagName).toBe("TEXTAREA");
    fireEvent.change(textarea, { target: { value: "@alice" } });
    fireEvent.change(textarea, { target: { value: "/weekly" } });
    expect(screen.queryByRole("listbox")).toBeNull();
    await act(async () => {
      await Promise.resolve();
    });
    expect(getSpy).not.toHaveBeenCalledWith("/api/v1/modelproviders");
    expect(getSpy).not.toHaveBeenCalled();
  });

  it("expands multi-provider models with provider prefix and per-provider badges/thinking, keeps single-provider unprefixed, and searches across prefixed/provider fields", async () => {
    const anthropicInfo: AvailableModel["info"] = {
      id: "claude-sonnet-4.5",
      name: "Claude Sonnet 4.5",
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
    const openrouterInfo: AvailableModel["info"] = {
      ...anthropicInfo,
      contextWindow: 1000000,
      thinking: false,
      inputModalities: ["text"],
    };
    const models: AvailableModel[] = [
      {
        info: anthropicInfo,
        providers: [
          { providerID: "anthropic", providerName: "Anthropic", weight: 1, disabled: false, info: anthropicInfo },
          { providerID: "openrouter", providerName: "OpenRouter", weight: 1, disabled: false, info: openrouterInfo },
        ],
      },
      {
        ...makeModel("gpt-5-mini", "GPT-5 Mini", { thinking: false, contextWindow: 128000 }),
        providers: [
          {
            providerID: "openai",
            providerName: "OpenAI",
            weight: 1,
            disabled: false,
            info: makeModel("gpt-5-mini", "GPT-5 Mini", { thinking: false, contextWindow: 128000 }).info,
          },
        ],
      },
    ];
    let config = {
      modelID: "anthropic/claude-sonnet-4.5",
      reasoning: "high" as "" | "off" | "low" | "medium" | "high",
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "anthropic/claude-sonnet-4.5" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("Anthropic / Claude Sonnet 4.5");
      expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningHigh}`);
    });
    expect(modelTrigger.querySelector('[data-vendor-icon="anthropic"]')).toBeTruthy();

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const searchInput = screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames);

    const defaultOpt = within(listbox).getByRole("option", { name: /^Follow default \(Anthropic \/ Claude Sonnet 4\.5\)$/ });
    expect(defaultOpt).toBeTruthy();

    const anthropicOpt = within(listbox).getByRole("option", { name: /^Anthropic \/ Claude Sonnet 4\.5/ });
    const openrouterOpt = within(listbox).getByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ });
    const gptOpt = within(listbox).getByRole("option", { name: /^GPT-5 Mini/ });

    expect(anthropicOpt.textContent).toContain("anthropic/claude-sonnet-4.5");
    expect(anthropicOpt.textContent).toContain("200K");
    expect(anthropicOpt.textContent).toContain(operationsControlsText.reasoning);
    expect(anthropicOpt.querySelector('[data-vendor-icon="anthropic"]')).toBeTruthy();
    expect(anthropicOpt.getAttribute("aria-selected")).toBe("true");

    expect(openrouterOpt.textContent).toContain("openrouter/claude-sonnet-4.5");
    expect(openrouterOpt.textContent).toContain("1M");
    expect(openrouterOpt.textContent).not.toContain(operationsControlsText.reasoning);
    expect(openrouterOpt.querySelector('[data-vendor-icon="anthropic"]')).toBeTruthy();
    expect(openrouterOpt.getAttribute("aria-selected")).toBe("false");

    expect(gptOpt.textContent).not.toContain("OpenAI /");
    expect(gptOpt.textContent).toContain("gpt-5-mini");

    fireEvent.change(searchInput, { target: { value: "OpenRouter / Claude" } });
    expect(within(listbox).getByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ })).toBeTruthy();
    expect(within(listbox).queryByRole("option", { name: /^Anthropic \/ Claude Sonnet 4\.5/ })).toBeNull();

    fireEvent.change(searchInput, { target: { value: "openrouter" } });
    expect(within(listbox).getByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ })).toBeTruthy();
    expect(within(listbox).queryByRole("option", { name: /^GPT-5 Mini/ })).toBeNull();

    fireEvent.change(searchInput, { target: { value: "" } });

    fireEvent.click(within(listbox).getByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ }));
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "openrouter/claude-sonnet-4.5" } }),
    );
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();
    await waitFor(() => expect(modelTrigger.textContent).toContain("OpenRouter / Claude Sonnet 4.5"));
    expect(modelTrigger.querySelector('[data-vendor-icon="anthropic"]')).toBeTruthy();
    expect(modelTrigger.textContent).not.toContain(`· ${assistantText.reasoningHigh}`);

    expect(screen.queryByRole("radiogroup", { name: assistantText.reasoningEffort })).toBeNull();
    const openrouterSlider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(openrouterSlider.getAttribute("aria-disabled")).toBe("true");
    expect(openrouterSlider.getAttribute("aria-valuetext")).toBe(assistantText.reasoningUnsupported);
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("—");

    fireEvent.click(within(listbox).getByRole("option", { name: /^Anthropic \/ Claude Sonnet 4\.5/ }));
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "anthropic/claude-sonnet-4.5" } }),
    );
    const restoredSlider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(restoredSlider.getAttribute("aria-disabled")).toBeNull();
    expect(restoredSlider.getAttribute("aria-valuetext")).toBe(assistantText.reasoningHigh);
    expect(document.querySelector("[data-effort-thumb]")).toBeTruthy();
    expect(modelTrigger.textContent).toContain("Anthropic / Claude Sonnet 4.5");
    expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningHigh}`);
  });

  it("matches shrunk multi-provider b/m to single provider b cleanly for both explicit config and instance default, and marks deleted provider as unconfigured", async () => {
    const modelInfo = makeModel("m", "Model M", { thinking: true, contextWindow: 128000 }).info;
    let models: AvailableModel[] = [
      {
        info: modelInfo,
        providers: [{ providerID: "b", providerName: "Provider B", weight: 1, disabled: false, info: modelInfo }],
      },
    ];
    let config = {
      modelID: "b/m",
      reasoning: "medium" as const,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    let defaultModelID = "b/m";

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("Model M"));
    expect(modelTrigger.textContent).not.toContain("b/m");
    expect(modelTrigger.textContent).not.toContain(operationsControlsText.notCurrentlyConfigured);
    expect(modelTrigger.textContent).not.toContain(assistantText.noModelConfigured);
    expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningMedium}`);

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    expect(within(listbox).queryByText(new RegExp(operationsControlsText.notCurrentlyConfigured.replace(/[()]/g, "\\$&")))).toBeNull();
    expect(within(listbox).getByRole("option", { name: /^Follow default \(Model M\)$/ })).toBeTruthy();
    const rowB = within(listbox).getByRole("option", { name: /^Model M/ });
    expect(rowB.getAttribute("aria-selected")).toBe("true");
    fireEvent.click(rowB);
    expect(put).not.toHaveBeenCalled();

    config = { ...config, modelID: "" };
    await act(async () => {
      await qc.invalidateQueries();
    });
    await waitFor(() => expect(modelTrigger.textContent).toContain("Model M"));
    expect(modelTrigger.textContent).not.toContain("b/m");
    expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningMedium}`);

    config = { ...config, modelID: "b/m" };
    defaultModelID = "";
    models = [
      {
        info: modelInfo,
        providers: [{ providerID: "a", providerName: "Provider A", weight: 1, disabled: false, info: modelInfo }],
      },
    ];
    await act(async () => {
      await qc.invalidateQueries();
    });
    await waitFor(() => {
      expect(within(listbox).getByText(`b/m${operationsControlsText.notCurrentlyConfigured}`)).toBeTruthy();
    });
  });

  it("blocks click and Enter selection on colliding non-routable multi-provider rows with route-conflict tooltip while keeping literal and non-colliding rows selectable", async () => {
    const mInfo = makeModel("m", "Model M", { thinking: false }).info;
    const literalInfo = makeModel("a/m", "Literal A/M", { thinking: true }).info;
    const models: AvailableModel[] = [
      {
        info: mInfo,
        providers: [
          { providerID: "a", providerName: "Provider A", weight: 1, disabled: false, info: mInfo },
          { providerID: "b", providerName: "Provider B", weight: 1, disabled: false, info: mInfo },
        ],
      },
      {
        info: literalInfo,
        providers: [{ providerID: "b", providerName: "Provider B", weight: 1, disabled: false, info: literalInfo }],
      },
    ];
    let config = {
      modelID: "m",
      reasoning: "" as const,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("Model M"));
    expect(modelTrigger.textContent).not.toContain("Provider A /");

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const searchInput = screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames);

    const expectedConflict = formatMessage(operationsControlsText.modelRouteConflict, { id: "a/m" });
    const collisionOpt = within(listbox).getByRole("option", { name: /Provider A \/ Model M/ });
    expect(collisionOpt.getAttribute("aria-disabled")).toBe("true");
    expect(collisionOpt.getAttribute("aria-selected")).toBe("false");
    expect(collisionOpt.getAttribute("title")).toBe(expectedConflict);

    fireEvent.click(collisionOpt);
    expect(put).not.toHaveBeenCalled();
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();

    fireEvent.mouseEnter(collisionOpt);
    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(put).not.toHaveBeenCalled();
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();

    const literalOpt = within(listbox).getByRole("option", { name: /Literal A\/M/ });
    expect(literalOpt.getAttribute("aria-disabled")).not.toBe("true");
    fireEvent.click(literalOpt);
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "a/m" } }));

    const providerBOpt = within(listbox).getByRole("option", { name: /Provider B \/ Model M/ });
    expect(providerBOpt.getAttribute("aria-disabled")).not.toBe("true");
    fireEvent.click(providerBOpt);
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "b/m" } }));
  });

  it("selects a routable multi-provider row via keyboard navigation and Enter with the provider-qualified modelID while keeping the popover open", async () => {
    const anthropicInfo = makeModel("claude-sonnet-4.5", "Claude Sonnet 4.5", { thinking: true, contextWindow: 200000 }).info;
    const openrouterInfo = { ...anthropicInfo, contextWindow: 1000000, thinking: false };
    const models: AvailableModel[] = [
      {
        info: anthropicInfo,
        providers: [
          { providerID: "anthropic", providerName: "Anthropic", weight: 1, disabled: false, info: anthropicInfo },
          { providerID: "openrouter", providerName: "OpenRouter", weight: 1, disabled: false, info: openrouterInfo },
        ],
      },
      {
        ...makeModel("gpt-5-mini", "GPT-5 Mini", { thinking: false, contextWindow: 128000 }),
        providers: [
          {
            providerID: "openai",
            providerName: "OpenAI",
            weight: 1,
            disabled: false,
            info: makeModel("gpt-5-mini", "GPT-5 Mini", { thinking: false, contextWindow: 128000 }).info,
          },
        ],
      },
    ];
    let config = {
      modelID: "anthropic/claude-sonnet-4.5",
      reasoning: "high" as "" | "off" | "low" | "medium" | "high",
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("Anthropic / Claude Sonnet 4.5"));

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const searchInput = screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames);

    fireEvent.keyDown(searchInput, { key: "ArrowDown" });
    const openrouterOpt = within(listbox).getByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ });
    expect(openrouterOpt.getAttribute("data-highlighted")).toBe("");
    fireEvent.keyDown(searchInput, { key: "Enter" });

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(put).toHaveBeenLastCalledWith("/api/v1/chat/config", { body: { modelID: "openrouter/claude-sonnet-4.5" } });
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "claude-sonnet-4.5" } });
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();
    await waitFor(() => expect(modelTrigger.textContent).toContain("OpenRouter / Claude Sonnet 4.5"));

    put.mockClear();
    fireEvent.change(searchInput, { target: { value: "anthropic/" } });
    const anthropicOpt = within(listbox).getByRole("option", { name: /^Anthropic \/ Claude Sonnet 4\.5/ });
    expect(within(listbox).queryByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ })).toBeNull();
    expect(anthropicOpt.getAttribute("data-highlighted")).toBe("");
    fireEvent.keyDown(searchInput, { key: "Enter" });

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(put).toHaveBeenLastCalledWith("/api/v1/chat/config", { body: { modelID: "anthropic/claude-sonnet-4.5" } });
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "claude-sonnet-4.5" } });
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();
    await waitFor(() => expect(modelTrigger.textContent).toContain("Anthropic / Claude Sonnet 4.5"));

    put.mockClear();
    fireEvent.change(searchInput, { target: { value: "OpenRouter" } });
    const searchedOpenrouterOpt = within(listbox).getByRole("option", { name: /^OpenRouter \/ Claude Sonnet 4\.5/ });
    expect(within(listbox).queryByRole("option", { name: /^Anthropic \/ Claude Sonnet 4\.5/ })).toBeNull();
    expect(searchedOpenrouterOpt.getAttribute("data-highlighted")).toBe("");
    fireEvent.keyDown(searchInput, { key: "Enter" });

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(put).toHaveBeenLastCalledWith("/api/v1/chat/config", { body: { modelID: "openrouter/claude-sonnet-4.5" } });
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "claude-sonnet-4.5" } });
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();
    await waitFor(() => expect(modelTrigger.textContent).toContain("OpenRouter / Claude Sonnet 4.5"));
  });

  it("finds a single-provider model when searching by either distinct providerID or providerName", async () => {
    const novaInfo = makeModel("nova-lite", "Nova Lite", { thinking: false, contextWindow: 128000 }).info;
    const gptInfo = makeModel("gpt-5-mini", "GPT-5 Mini", { thinking: false, contextWindow: 128000 }).info;
    const models: AvailableModel[] = [
      {
        info: novaInfo,
        providers: [{ providerID: "relay-acme", providerName: "Acme Gateway", weight: 1, disabled: false, info: novaInfo }],
      },
      {
        info: gptInfo,
        providers: [{ providerID: "openai", providerName: "OpenAI", weight: 1, disabled: false, info: gptInfo }],
      },
    ];
    const config = {
      modelID: "",
      reasoning: "" as const,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain(assistantText.noModelConfigured));

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const searchInput = screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames);

    const initialNovaOpt = within(listbox).getByRole("option", { name: /^Nova Lite/ });
    expect(initialNovaOpt.textContent).not.toContain("Acme Gateway /");

    fireEvent.change(searchInput, { target: { value: "relay-acme" } });
    expect(within(listbox).getByRole("option", { name: /^Nova Lite/ })).toBeTruthy();
    expect(within(listbox).queryByRole("option", { name: /^GPT-5 Mini/ })).toBeNull();

    fireEvent.change(searchInput, { target: { value: "Acme Gateway" } });
    expect(within(listbox).getByRole("option", { name: /^Nova Lite/ })).toBeTruthy();
    expect(within(listbox).queryByRole("option", { name: /^GPT-5 Mini/ })).toBeNull();
  });

  it("renders unified EffortSlider for all models (7-stop, 4-stop, disabled non-thinking alongside active Fast chip, assumed badge, and unlisted fitted hint without mutating stored value)", async () => {
    let config = {
      modelID: "openai/gpt-6-sol",
      reasoning: "max" as "" | "off" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max",
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        inputModalities: ["text", "image", "file"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
      makeModel("openai/o3", "o3", {
        thinking: true,
        reasoningLevels: ["low", "medium", "high"],
        fast: false,
        inputModalities: ["text", "image"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
      makeModel("openai/gpt-4.1", "GPT-4.1", {
        thinking: false,
        reasoningLevels: [],
        fast: true,
        inputModalities: ["text", "image"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
      makeModel("custom/mystery", "Mystery Model", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high"],
        assumed: ["reasoningLevels"],
        inputModalities: ["text"],
        providerID: "custom",
        providerName: "Custom",
      }),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-id");

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("GPT-6 Sol");
      expect(modelTrigger.textContent).toContain(`· ${assistantText.reasoningMax}`);
    });

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    expect(screen.queryByRole("radiogroup", { name: assistantText.reasoningEffort })).toBeNull();
    const slider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(slider.hasAttribute("data-reasoning-slider")).toBe(true);
    expect(slider.getAttribute("aria-valuemin")).toBe("0");
    expect(slider.getAttribute("aria-valuemax")).toBe("6");
    expect(slider.getAttribute("aria-valuenow")).toBe("6");
    expect(slider.getAttribute("aria-valuetext")).toBe("Max");
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("Max");
    expect(Array.from(document.querySelectorAll("[data-effort-stop]")).map((el) => el.getAttribute("data-effort-stop"))).toEqual([
      "",
      "off",
      "low",
      "medium",
      "high",
      "xhigh",
      "max",
    ]);
    expect(document.querySelector("[data-reasoning-heading]")).toBeNull();
    expect(screen.queryByText(assistantText.reasoningEffort)).toBeNull();
    expect(document.querySelector("[data-reasoning-fitted-hint]")).toBeNull();
    expect(document.querySelector("[data-reasoning-assumed]")).toBeNull();
    expect(document.querySelector("[data-composer-fast-slot]")).toBeTruthy();
    expect(document.querySelector("[data-composer-fast-toggle]")?.getAttribute("aria-pressed")).toBe("false");

    fireEvent.click(within(listbox).getByRole("option", { name: /^o3/ }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "openai/o3" } }));
    expect(screen.queryByRole("radiogroup", { name: assistantText.reasoningEffort })).toBeNull();
    const o3Slider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(o3Slider.getAttribute("aria-valuemax")).toBe("3");
    expect(o3Slider.getAttribute("aria-valuenow")).toBe("3");
    expect(o3Slider.getAttribute("aria-valuetext")).toBe("High");
    expect(Array.from(document.querySelectorAll("[data-effort-stop]")).map((el) => el.getAttribute("data-effort-stop"))).toEqual([
      "",
      "low",
      "medium",
      "high",
    ]);
    expect(document.querySelector("[data-composer-fast-slot]")).toBeTruthy();
    expect(document.querySelector("[data-composer-fast-toggle]")).toBeNull();
    expect(screen.queryByText(assistantText.reasoningEffort)).toBeNull();
    expect(modelTrigger.textContent).toContain("· High");
    expect(modelTrigger.getAttribute("data-reasoning")).toBe("max");
    expect(modelTrigger.getAttribute("data-fitted-reasoning")).toBe("high");
    expect(document.querySelector("[data-reasoning-fitted-hint]")).toBeNull();
    expect(config.reasoning).toBe("max");

    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-4\.1/ }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "openai/gpt-4.1" } }));
    expect(screen.queryByRole("radiogroup", { name: assistantText.reasoningEffort })).toBeNull();
    const gpt41Slider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(gpt41Slider.getAttribute("aria-disabled")).toBe("true");
    expect(gpt41Slider.getAttribute("tabindex")).toBeNull();
    expect(gpt41Slider.getAttribute("aria-valuetext")).toBe(assistantText.reasoningUnsupported);
    expect(gpt41Slider.getAttribute("title")).toBe(assistantText.reasoningUnsupported);
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("—");
    expect(document.querySelector("[data-effort-thumb]")).toBeNull();
    expect(screen.queryByText(assistantText.reasoningEffort)).toBeNull();
    const gpt41FastChip = document.querySelector<HTMLButtonElement>("[data-composer-fast-toggle]")!;
    expect(gpt41FastChip).toBeTruthy();
    expect(gpt41FastChip.disabled).toBe(false);
    expect(gpt41FastChip.getAttribute("aria-pressed")).toBe("false");
    expect(gpt41Slider.closest("[data-composer-effort-footer]")?.contains(gpt41FastChip)).toBe(true);
    fireEvent.click(gpt41FastChip);
    await waitFor(() => expect(gpt41FastChip.getAttribute("aria-pressed")).toBe("true"));
    fireEvent.click(gpt41FastChip);
    await waitFor(() => expect(gpt41FastChip.getAttribute("aria-pressed")).toBe("false"));

    fireEvent.click(within(listbox).getByRole("option", { name: /^Mystery Model/ }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { modelID: "custom/mystery" } }));
    const assumedBadge = document.querySelector<HTMLElement>("[data-reasoning-assumed]");
    expect(assumedBadge?.textContent).toBe(assistantText.reasoningAssumedBadge);
    fireEvent.focus(assumedBadge!);
    expect((await screen.findByRole("tooltip")).textContent).toContain(assistantText.reasoningAssumedTooltip);
    fireEvent.blur(assumedBadge!);

    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-6 Sol/ }));
    await waitFor(() => expect(modelTrigger.textContent).toContain("· Max"));
    expect(document.querySelector("[data-reasoning-fitted-hint]")).toBeNull();

    const sliderAgain = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    fireEvent.keyDown(sliderAgain, { key: "ArrowLeft" });
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { reasoning: "xhigh" } }));
    expect(modelTrigger.textContent).toContain("· XHigh");
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("shows Fast mode toggle and pill indicator only for fast-capable models, preserves preference across model switches, and emits zero success toasts", async () => {
    let config = {
      modelID: "openai/gpt-6-sol",
      reasoning: "high" as const,
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        providerName: "OpenAI",
      }),
      makeModel("google/gemini-3.5-flash", "Gemini 3.5 Flash", {
        thinking: true,
        reasoningLevels: ["minimal", "low", "medium", "high"],
        fast: false,
        providerName: "Google",
      }),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-id");

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("GPT-6 Sol"));
    expect(modelTrigger.querySelector("[data-composer-fast-indicator]")).toBeNull();
    expect(modelTrigger.getAttribute("data-fast")).toBe("false");

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const activeCaps = document.querySelector("[data-active-model-capabilities]");
    expect(activeCaps?.querySelector(".lucide-zap")).toBeTruthy();
    expect(modelTrigger.querySelector("[data-composer-fast-indicator]")).toBeNull();
    const fastChip = document.querySelector<HTMLButtonElement>("[data-composer-fast-toggle]")!;
    expect(fastChip).toBeTruthy();
    expect(fastChip.getAttribute("aria-pressed")).toBe("false");
    expect(fastChip.getAttribute("data-state")).toBe("off");

    fireEvent.click(fastChip);
    await waitFor(() => {
      expect(fastChip.getAttribute("aria-pressed")).toBe("true");
      expect(fastChip.getAttribute("data-state")).toBe("on");
      expect(modelTrigger.querySelector("[data-composer-fast-indicator]")).toBeTruthy();
      expect(modelTrigger.getAttribute("data-fast")).toBe("true");
    });
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/chat/config", { body: { fastMode: true } }));
    expect(screen.getByRole("listbox", { name: assistantText.model })).toBeTruthy();

    fireEvent.click(within(listbox).getByRole("option", { name: /^Gemini 3\.5 Flash/ }));
    await waitFor(() => expect(modelTrigger.textContent).toContain("Gemini 3.5 Flash"));
    expect(document.querySelector("[data-composer-fast-slot]")).toBeTruthy();
    expect(document.querySelector("[data-composer-fast-toggle]")).toBeNull();
    expect(screen.queryByText(assistantText.reasoningEffort)).toBeNull();
    expect(modelTrigger.querySelector("[data-composer-fast-indicator]")).toBeNull();
    expect(modelTrigger.getAttribute("data-fast")).toBe("false");
    expect(config.fastMode).toBe(true);

    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-6 Sol/ }));
    await waitFor(() => expect(modelTrigger.querySelector("[data-composer-fast-indicator]")).toBeTruthy());
    expect(document.querySelector("[data-composer-fast-toggle]")?.getAttribute("aria-pressed")).toBe("true");
    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("shows per-model modality icons, dynamic Attach tooltip, non-blocking amber warnings on unreadable attachments, and Change model shortcut", async () => {
    let config = {
      modelID: "openai/gpt-6-sol",
      reasoning: "" as const,
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["low", "high"],
        fast: true,
        inputModalities: ["text", "image", "file"],
        providerName: "OpenAI",
      }),
      makeModel("google/gemini-3.5-flash", "Gemini 3.5 Flash", {
        thinking: true,
        reasoningLevels: ["low", "high"],
        inputModalities: ["text", "image", "file", "audio", "video"],
        providerName: "Google",
      }),
      makeModel("deepseek/deepseek-v4", "DeepSeek V4", {
        thinking: true,
        reasoningLevels: ["off", "high"],
        inputModalities: ["text"],
        providerName: "DeepSeek",
      }),
      makeModel("custom/unknown", "Unknown Cap Model", {
        thinking: false,
        inputModalities: ["text"],
        assumed: ["inputModalities"],
        providerName: "Custom",
      }),
    ];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    const attachments = [
      {
        localID: "att_img",
        name: "chart.png",
        size: 1200,
        mimeType: "image/png",
        previewURL: "blob:chart",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://1", name: "chart.png", mimeType: "image/png", type: "image" as const, size: 1200 },
      },
      {
        localID: "att_pdf",
        name: "spec.pdf",
        size: 2400,
        mimeType: "application/pdf",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://2", name: "spec.pdf", mimeType: "application/pdf", type: "file" as const, size: 2400 },
      },
      {
        localID: "att_audio",
        name: "note.mp3",
        size: 3600,
        mimeType: "audio/mpeg",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://3", name: "note.mp3", mimeType: "audio/mpeg", type: "voice" as const, size: 3600 },
      },
      {
        localID: "att_txt",
        name: "notes.txt",
        size: 200,
        mimeType: "text/plain",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://4", name: "notes.txt", mimeType: "text/plain", type: "file" as const, size: 200 },
      },
    ];

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          canSubmit
          attachments={attachments}
          onAttachClick={() => {}}
          onRemoveAttachment={() => {}}
          onRetryAttachment={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const attachBtn = screen.getByRole("button", { name: shellText("AssistantAttach") });
    const sendBtn = screen.getByRole("button", { name: assistantText.send }) as HTMLButtonElement;
    expect(sendBtn.disabled).toBe(false);

    await waitFor(() => {
      const banner = document.querySelector("[data-attachment-unread-banner]");
      expect(banner?.textContent).toContain("2 attachments cannot be read by this model (unread reference only)");
    });

    fireEvent.focus(attachBtn);
    expect((await screen.findByRole("tooltip")).textContent).toBe("Attach files · Model reads: Images, PDF");
    fireEvent.blur(attachBtn);

    const warnings = document.querySelectorAll("[data-attachment-warning]");
    expect(warnings).toHaveLength(2);
    expect(warnings[0].getAttribute("aria-label")).toBe(
      "Current model cannot read this Audio attachment; only an unread reference will be sent.",
    );
    expect(warnings[1].getAttribute("aria-label")).toBe(
      "Current model cannot read this file type; only an unread reference will be sent.",
    );

    fireEvent.click(screen.getByRole("button", { name: assistantText.changeModel }));
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const geminiRow = within(listbox).getByRole("option", { name: /^Gemini 3\.5 Flash/ });
    expect(geminiRow.querySelector('[data-modality-icon="image"]')).toBeTruthy();
    expect(geminiRow.querySelector('[data-modality-icon="file"]')).toBeTruthy();
    expect(geminiRow.querySelector('[data-modality-icon="audio"]')).toBeTruthy();
    expect(geminiRow.querySelector('[data-modality-icon="video"]')).toBeTruthy();
    expect(geminiRow.textContent).not.toContain(operationsControlsText.vision);
    const gptRow = within(listbox).getByRole("option", { name: /^GPT-6 Sol/ });
    expect(gptRow.querySelector("[data-fast-icon]")).toBeTruthy();
    expect(document.querySelector("[data-active-model-capabilities]")?.textContent).toContain("Images");
    expect(document.querySelector("[data-active-model-capabilities]")?.textContent).toContain("PDF");

    fireEvent.click(geminiRow);
    await waitFor(() => {
      expect(document.querySelectorAll("[data-attachment-warning]")).toHaveLength(1);
    });
    expect(document.querySelector("[data-attachment-unread-banner]")?.textContent).toContain(
      "1 attachment cannot be read by this model (unread reference only)",
    );

    fireEvent.click(within(listbox).getByRole("option", { name: /^DeepSeek V4/ }));
    await waitFor(() => {
      expect(document.querySelectorAll("[data-attachment-warning]")).toHaveLength(4);
    });
    expect(sendBtn.disabled).toBe(false);
    fireEvent.keyDown(screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames), { key: "Escape" });
    fireEvent.focus(attachBtn);
    expect((await screen.findByRole("tooltip")).textContent).toBe(assistantText.attachTooltipTextOnly);
    fireEvent.blur(attachBtn);

    fireEvent.click(screen.getByRole("button", { name: assistantText.changeModel }));
    const listbox2 = await screen.findByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(listbox2).getByRole("option", { name: /^Unknown Cap Model/ }));
    await waitFor(() => {
      const imageWarning = document.querySelector('[data-attachment-chip][data-unreadable="true"] [data-attachment-warning]');
      expect(imageWarning?.getAttribute("aria-label")).toBe(assistantText.attachmentUnreadUnconfigured);
    });
    fireEvent.keyDown(screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames), { key: "Escape" });
    fireEvent.focus(attachBtn);
    expect((await screen.findByRole("tooltip")).textContent).toBe(assistantText.attachTooltipUnconfigured);
  });

  it("persists per-session model/reasoning/fast via PUT /chat/sessions/{id} independently from ChatConfig, supports optimistic rollback on 4xx, and handles concurrent rapid clicks safely", async () => {
    const chatConfig = {
      modelID: "openai/o3",
      reasoning: "high" as const,
      fastMode: true,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const sessions: Record<string, { id: string; name: string; content: string; modelID: string; reasoning: string; fastMode: boolean }> = {
      sess_a: { id: "sess_a", name: "Session A", content: "hi", modelID: "openai/gpt-6-sol", reasoning: "xhigh", fastMode: true },
      sess_b: { id: "sess_b", name: "Session B", content: "yo", modelID: "openai/o3", reasoning: "", fastMode: false },
      sess_legacy: { id: "sess_legacy", name: "Legacy", content: "old", modelID: "", reasoning: "", fastMode: false },
    };
    const models: AvailableModel[] = [
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        providerName: "OpenAI",
      }),
      makeModel("openai/o3", "o3", {
        thinking: true,
        reasoningLevels: ["low", "medium", "high"],
        fast: true,
        providerName: "OpenAI",
      }),
      makeModel("bad/model", "Broken Model", {
        thinking: false,
        providerName: "Bad",
      }),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: Record<string, string> } }) => {
      if (path === "/api/v1/chat/config") return ok(chatConfig);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/chat/sessions/{sessionID}") {
        const sid = opts?.params?.path?.sessionID ?? "";
        return ok(sessions[sid]);
      }
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    let failNextSessionPut = false;
    let deferredFirstReasoningResolve: ((val: ReturnType<typeof ok>) => void) | undefined;
    let holdFirstReasoningPut = false;

    const put = vi.spyOn(client, "PUT").mockImplementation((async (
      path: string,
      opts: { params?: { path?: Record<string, string> }; body: Record<string, unknown> },
    ) => {
      if (path === "/api/v1/chat/sessions/{sessionID}") {
        const sid = opts.params?.path?.sessionID ?? "";
        if (failNextSessionPut) {
          failNextSessionPut = false;
          return {
            data: undefined,
            error: { code: "common.invalid_argument", message: "No enabled provider can run this model" },
            response: new Response(null, { status: 400 }),
          };
        }
        if (holdFirstReasoningPut) {
          holdFirstReasoningPut = false;
          const snapshot = { ...sessions[sid], ...opts.body };
          return new Promise((resolve) => {
            deferredFirstReasoningResolve = () => resolve(ok(snapshot));
          });
        }
        sessions[sid] = { ...sessions[sid], ...opts.body } as (typeof sessions)[string];
        return ok(sessions[sid]);
      }
      if (path === "/api/v1/chat/config") {
        Object.assign(chatConfig, opts.body);
        return ok({ ...chatConfig });
      }
      throw Error(`Unexpected PUT ${path}`);
    }) as never);
    const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-id");
    const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-err");

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(chatKeys.sessions(), {
      pages: [{ items: [sessions.sess_a, sessions.sess_b], pagination: { has_more_before: false, has_more_after: false } }],
      pageParams: [undefined],
    });

    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode sessionID="sess_a" />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("GPT-6 Sol");
      expect(modelTrigger.textContent).toContain("· XHigh");
      expect(modelTrigger.getAttribute("data-fast")).toBe("true");
    });

    fireEvent.click(modelTrigger);
    const slider = await screen.findByRole("slider", { name: assistantText.reasoningEffort });
    holdFirstReasoningPut = true;
    clickEffortStop(slider, 3, 7);
    await waitFor(() => expect(modelTrigger.textContent).toContain("· Med"));
    expect(sessions.sess_a.reasoning).toBe("xhigh");
    await act(async () => {
      sessions.sess_a = { ...sessions.sess_a, reasoning: "medium" };
      deferredFirstReasoningResolve?.(ok(sessions.sess_a));
      await Promise.resolve();
    });
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", {
        params: { path: { sessionID: "sess_a" } },
        body: { reasoning: "medium" },
      }),
    );
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", expect.anything());
    const cachedList = qc.getQueryData<{ pages: Array<{ items: Array<{ id: string; reasoning?: string }> }> }>(chatKeys.sessions());
    expect(cachedList?.pages[0].items.find((s) => s.id === "sess_a")?.reasoning).toBe("medium");

    holdFirstReasoningPut = true;
    clickEffortStop(slider, 2, 7);
    await waitFor(() => expect(modelTrigger.textContent).toContain("· Low"));
    clickEffortStop(slider, 6, 7);
    await waitFor(() => expect(modelTrigger.textContent).toContain("· Max"));
    await act(async () => {
      sessions.sess_a = { ...sessions.sess_a, reasoning: "low" };
      deferredFirstReasoningResolve?.(ok(sessions.sess_a));
      await Promise.resolve();
    });
    await waitFor(() => expect(sessions.sess_a.reasoning).toBe("max"));
    expect(modelTrigger.textContent).toContain("· Max");
    expect((qc.getQueryData(chatKeys.workspace("sess_a")) as { reasoning?: string } | undefined)?.reasoning).toBe("max");

    failNextSessionPut = true;
    const listbox = screen.getByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(listbox).getByRole("option", { name: /^Broken Model/ }));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("No enabled provider can run this model"));
    await waitFor(() => expect(modelTrigger.textContent).toContain("GPT-6 Sol"));
    expect(modelTrigger.getAttribute("data-value")).toBe("openai/gpt-6-sol");

    fireEvent.keyDown(screen.getByPlaceholderText(operationsControlsText.searchIdsOrNames), { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("listbox", { name: assistantText.model })).toBeNull());
    const permBtn = document.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    fireEvent.click(permBtn);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: new RegExp(assistantText.permissionReadOnly) }));
    await waitFor(() => expect(permBtn.getAttribute("data-value")).toBe("read_only"));
    expect(put).not.toHaveBeenCalledWith("/api/v1/chat/config", { body: { permissionMode: "read_only" } });

    rerender(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode sessionID="sess_b" />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("o3");
      expect(modelTrigger.getAttribute("data-reasoning")).toBe("");
      expect(modelTrigger.getAttribute("data-fast")).toBe("false");
    });

    rerender(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode sessionID="sess_legacy" />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("o3");
      expect(modelTrigger.textContent).toContain("· High");
      expect(modelTrigger.getAttribute("data-fast")).toBe("true");
    });

    expect(toastSuccess).not.toHaveBeenCalled();
  });

  it("M1: serializes same-resource writes so independent fields survive concurrency and single-write 4xx only rolls back that write across detail and sidebar (session and blank config)", async () => {
    const models: AvailableModel[] = [
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        providerName: "OpenAI",
      }),
      makeModel("bad/model", "Broken Model", {
        thinking: false,
        providerName: "Bad",
      }),
    ];

    const sessionState = {
      id: "sess_m1",
      name: "M1 Session",
      content: "hi",
      modelID: "openai/gpt-6-sol",
      reasoning: "high",
      fastMode: false,
    };
    const configState = {
      modelID: "openai/gpt-6-sol",
      reasoning: "high",
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok({ ...configState });
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/chat/sessions/{sessionID}") return ok({ ...sessionState });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    type PendingPut = {
      path: string;
      body: Record<string, unknown>;
      resolve: () => void;
    };
    const pendingPuts: PendingPut[] = [];
    vi.spyOn(client, "PUT").mockImplementation(((
      path: string,
      opts: { params?: { path?: Record<string, string> }; body: Record<string, unknown> },
    ) => {
      return new Promise((resolve) => {
        pendingPuts.push({
          path,
          body: opts.body,
          resolve: () => {
            if (opts.body.modelID === "bad/model") {
              resolve({
                data: undefined,
                error: { code: "common.invalid_argument", message: "No enabled provider can run this model" },
                response: new Response(null, { status: 400 }),
              });
              return;
            }
            if (path === "/api/v1/chat/sessions/{sessionID}") {
              Object.assign(sessionState, opts.body);
              resolve(ok({ ...sessionState }));
              return;
            }
            Object.assign(configState, opts.body);
            resolve(ok({ ...configState }));
          },
        });
      });
    }) as never);
    const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-err");

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(chatKeys.sessions(), {
      pages: [{ items: [{ ...sessionState }], pagination: { has_more_before: false, has_more_after: false } }],
      pageParams: [undefined],
    });

    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode sessionID="sess_m1" />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("· High"));
    fireEvent.click(modelTrigger);
    const slider = await screen.findByRole("slider", { name: assistantText.reasoningEffort });
    const fastChip = document.querySelector<HTMLButtonElement>("[data-composer-fast-toggle]")!;

    clickEffortStop(slider, 3, 7);
    fireEvent.click(fastChip);
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("· Med");
      expect(modelTrigger.getAttribute("data-fast")).toBe("true");
    });

    await waitFor(() => expect(pendingPuts).toHaveLength(1));
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(pendingPuts).toHaveLength(1);
    expect(pendingPuts[0].body).toEqual({ reasoning: "medium" });

    const medSessionPut = pendingPuts.shift()!;
    await act(async () => {
      medSessionPut.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    await waitFor(() => expect(pendingPuts).toHaveLength(1));
    expect(pendingPuts[0].body).toEqual({ fastMode: true });
    expect(modelTrigger.getAttribute("data-fast")).toBe("true");

    const fastSessionPut = pendingPuts.shift()!;
    await act(async () => {
      fastSessionPut.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(pendingPuts).toHaveLength(0);
    await waitFor(() => {
      expect(sessionState.reasoning).toBe("medium");
      expect(sessionState.fastMode).toBe(true);
    });
    const detailAfterBoth = qc.getQueryData<{ reasoning?: string; fastMode?: boolean }>(chatKeys.workspace("sess_m1"));
    const listAfterBoth = qc.getQueryData<{ pages: Array<{ items: Array<{ id: string; reasoning?: string; fastMode?: boolean }> }> }>(chatKeys.sessions());
    expect(detailAfterBoth?.reasoning).toBe("medium");
    expect(detailAfterBoth?.fastMode).toBe(true);
    expect(listAfterBoth?.pages[0].items[0].reasoning).toBe("medium");
    expect(listAfterBoth?.pages[0].items[0].fastMode).toBe(true);

    clickEffortStop(slider, 2, 7);
    const listbox = screen.getByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(listbox).getByRole("option", { name: /^Broken Model/ }));
    await waitFor(() => expect(pendingPuts.length).toBeGreaterThanOrEqual(1));
    while (pendingPuts.length > 0) {
      const next = pendingPuts.shift()!;
      await act(async () => {
        next.resolve();
        await Promise.resolve();
        await Promise.resolve();
      });
    }
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("No enabled provider can run this model"));
    await waitFor(() => {
      const d = qc.getQueryData<{ modelID?: string; reasoning?: string }>(chatKeys.workspace("sess_m1"));
      const l = qc.getQueryData<{ pages: Array<{ items: Array<{ id: string; modelID?: string; reasoning?: string }> }> }>(chatKeys.sessions());
      expect(d?.modelID).toBe("openai/gpt-6-sol");
      expect(d?.reasoning).toBe("low");
      expect(l?.pages[0].items[0].modelID).toBe("openai/gpt-6-sol");
      expect(l?.pages[0].items[0].reasoning).toBe("low");
    });
    unmount();

    toastError.mockClear();
    const blankQC = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={blankQC}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );
    const blankTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(blankTrigger.textContent).toContain("· High"));
    fireEvent.click(blankTrigger);
    const blankSlider = await screen.findByRole("slider", { name: assistantText.reasoningEffort });
    const blankFast = document.querySelector<HTMLButtonElement>("[data-composer-fast-toggle]")!;

    clickEffortStop(blankSlider, 3, 7);
    fireEvent.click(blankFast);
    await waitFor(() => expect(pendingPuts).toHaveLength(1));
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(pendingPuts).toHaveLength(1);
    expect(pendingPuts[0].body).toEqual({ reasoning: "medium" });

    const medConfigPut = pendingPuts.shift()!;
    await act(async () => {
      medConfigPut.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    await waitFor(() => expect(pendingPuts).toHaveLength(1));
    expect(pendingPuts[0].body).toEqual({ fastMode: true });
    expect(blankTrigger.getAttribute("data-fast")).toBe("true");

    const fastConfigPut = pendingPuts.shift()!;
    await act(async () => {
      fastConfigPut.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(pendingPuts).toHaveLength(0);
    await waitFor(() => {
      expect(configState.reasoning).toBe("medium");
      expect(configState.fastMode).toBe(true);
      const c = blankQC.getQueryData<{ reasoning?: string; fastMode?: boolean }>(chatKeys.config());
      expect(c?.reasoning).toBe("medium");
      expect(c?.fastMode).toBe(true);
    });

    clickEffortStop(blankSlider, 2, 7);
    const blankListbox = screen.getByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(blankListbox).getByRole("option", { name: /^Broken Model/ }));
    await waitFor(() => expect(pendingPuts.length).toBeGreaterThanOrEqual(1));
    while (pendingPuts.length > 0) {
      const next = pendingPuts.shift()!;
      await act(async () => {
        next.resolve();
        await Promise.resolve();
        await Promise.resolve();
      });
    }
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("No enabled provider can run this model"));
    await waitFor(() => {
      const c = blankQC.getQueryData<{ modelID?: string; reasoning?: string }>(chatKeys.config());
      expect(c?.modelID).toBe("openai/gpt-6-sol");
      expect(c?.reasoning).toBe("low");
    });
  });

  it("M2: purges temporary optimistic object on 4xx when initial session or config GET has not yet settled and recovers real server model", async () => {
    const models: AvailableModel[] = [
      makeModel("alpha", "Alpha Model", { thinking: true, reasoningLevels: ["low", "high"], providerName: "P1" }),
      makeModel("beta", "Beta Model", { thinking: false, providerName: "P1" }),
    ];

    let sessionReady = false;
    const sessionResolvers: Array<() => void> = [];
    let configReady = false;
    const configResolvers: Array<() => void> = [];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "beta" });
      if (path === "/api/v1/chat/config") {
        const payload = { modelID: "beta", reasoning: "", fastMode: false, permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 };
        if (!configReady) {
          return new Promise((resolve) => {
            configResolvers.push(() => resolve(ok(payload)));
          });
        }
        return ok(payload);
      }
      if (path === "/api/v1/chat/sessions/{sessionID}") {
        const payload = { id: "sess_cold", name: "Cold", content: "", modelID: "beta", reasoning: "", fastMode: false };
        if (!sessionReady) {
          return new Promise((resolve) => {
            sessionResolvers.push(() => resolve(ok(payload)));
          });
        }
        return ok(payload);
      }
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async () => ({
      data: undefined,
      error: { code: "common.invalid_argument", message: "Rejected" },
      response: new Response(null, { status: 400 }),
    })) as never);
    const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-err");

    const sessQC = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const sessView = render(
      <QueryClientProvider client={sessQC}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode sessionID="sess_cold" />
      </QueryClientProvider>,
    );
    const sessTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(sessionResolvers.length).toBeGreaterThanOrEqual(1));
    fireEvent.click(sessTrigger);
    const sessList = await screen.findByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(sessList).getByRole("option", { name: /^Alpha Model/ }));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("Rejected"));
    await waitFor(() => {
      expect(sessQC.getQueryData(chatKeys.workspace("sess_cold"))).toBeUndefined();
      expect(sessTrigger.textContent).not.toContain("Alpha Model");
    });
    await act(async () => {
      sessionReady = true;
      while (sessionResolvers.length > 0) sessionResolvers.shift()?.();
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(sessTrigger.textContent).toContain("Beta Model");
      expect((sessQC.getQueryData<{ modelID?: string }>(chatKeys.workspace("sess_cold")))?.modelID).toBe("beta");
    });
    sessView.unmount();

    toastError.mockClear();
    configReady = false;
    configResolvers.length = 0;
    const blankQC = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={blankQC}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );
    const blankTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(configResolvers.length).toBeGreaterThanOrEqual(1));
    fireEvent.click(blankTrigger);
    const blankList = await screen.findByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(blankList).getByRole("option", { name: /^Alpha Model/ }));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("Rejected"));
    await waitFor(() => {
      expect(blankQC.getQueryData(chatKeys.config())).toBeUndefined();
      expect(blankTrigger.textContent).not.toContain("Alpha Model");
    });
    await act(async () => {
      configReady = true;
      while (configResolvers.length > 0) configResolvers.shift()?.();
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(blankTrigger.textContent).toContain("Beta Model");
      expect((blankQC.getQueryData<{ modelID?: string }>(chatKeys.config()))?.modelID).toBe("beta");
    });
  });

  it("M3: existing session Follow default points to ChatConfig.modelID || settings.defaultModelID while blank page points to settings.defaultModelID", async () => {
    const models: AvailableModel[] = [
      makeModel("alpha", "Alpha", { thinking: true, reasoningLevels: ["low", "high"], providerName: "P1" }),
      makeModel("beta", "Beta", { thinking: true, reasoningLevels: ["low", "high"], providerName: "P1" }),
    ];
    const config = {
      modelID: "beta",
      reasoning: "",
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    let session = { id: "sess_m3", name: "M3", content: "hi", modelID: "alpha", reasoning: "", fastMode: false };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "alpha" });
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/chat/sessions/{sessionID}") return ok(session);
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
      if (path === "/api/v1/chat/sessions/{sessionID}") {
        session = { ...session, ...opts.body } as typeof session;
        return ok(session);
      }
      return ok({ ...config, ...opts.body });
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode sessionID="sess_m3" />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(trigger.textContent).toContain("Alpha"));
    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const defaultOpt = within(listbox).getByRole("option", { name: "Follow default (Beta)" });
    expect(defaultOpt.getAttribute("aria-selected")).toBe("false");
    expect(within(listbox).getByRole("option", { name: /^Alpha/ }).getAttribute("aria-selected")).toBe("true");

    fireEvent.click(defaultOpt);
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", {
        params: { path: { sessionID: "sess_m3" } },
        body: { modelID: "" },
      }),
    );
    await waitFor(() => {
      expect(defaultOpt.getAttribute("aria-selected")).toBe("true");
      expect(trigger.textContent).toContain("Beta");
    });

    const betaRow = within(listbox).getByRole("option", { name: /^Beta/ });
    fireEvent.click(betaRow);
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/chat/sessions/{sessionID}", {
        params: { path: { sessionID: "sess_m3" } },
        body: { modelID: "beta" },
      }),
    );
    await waitFor(() => {
      expect(betaRow.getAttribute("aria-selected")).toBe("true");
      expect(defaultOpt.getAttribute("aria-selected")).toBe("false");
    });

    rerender(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(within(listbox).getByRole("option", { name: "Follow default (Alpha)" })).toBeTruthy();
    });
  });

  it("M4: filters out zero-weight/non-routable connections for bare multi-provider IDs while honoring explicit providerID/modelID", async () => {
    const infoA: AvailableModel["info"] = {
      id: "shared-model",
      name: "Shared Model",
      kind: "llm",
      contextWindow: 200000,
      maxOutputTokens: 8192,
      streaming: true,
      structuredOutput: true,
      thinking: true,
      reasoningLevels: ["low", "high"],
      fast: true,
      toolCalling: true,
      inputModalities: ["text", "audio"],
      assumed: [],
    };
    const infoB: AvailableModel["info"] = {
      ...infoA,
      thinking: false,
      reasoningLevels: [],
      fast: false,
      inputModalities: ["text"],
    };
    const models: AvailableModel[] = [
      {
        info: infoA,
        providers: [
          { providerID: "prov-a", providerName: "Alpha Provider", weight: 0, disabled: false, info: infoA },
          { providerID: "prov-b", providerName: "Beta Provider", weight: 1, disabled: false, info: infoB },
        ],
      },
    ];
    let config = {
      modelID: "shared-model",
      reasoning: "high",
      fastMode: true,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/chat/config") return ok(config);
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    const wavAttachment = [
      {
        localID: "att_wav",
        name: "clip.wav",
        size: 1024,
        mimeType: "audio/wav",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://wav", name: "clip.wav", mimeType: "audio/wav", type: "voice" as const, size: 1024 },
      },
    ];

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          attachments={wavAttachment}
          onRemoveAttachment={() => {}}
          onRetryAttachment={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(trigger.textContent).toContain("Shared Model"));

    expect(trigger.querySelector("[data-composer-fast-indicator]")).toBeNull();
    expect(document.querySelectorAll("[data-attachment-warning]")).toHaveLength(1);
    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    expect(document.querySelector("[data-composer-fast-slot]")).toBeTruthy();
    expect(document.querySelector("[data-composer-fast-toggle]")).toBeNull();
    expect(screen.queryByText(assistantText.reasoningEffort)).toBeNull();
    expect(screen.queryByRole("radiogroup", { name: assistantText.reasoningEffort })).toBeNull();
    const m4Slider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    expect(m4Slider.getAttribute("aria-disabled")).toBe("true");
    expect(m4Slider.getAttribute("aria-valuetext")).toBe(assistantText.reasoningUnsupported);

    fireEvent.click(within(listbox).getByRole("option", { name: /Alpha Provider \/ Shared Model/ }));
    await waitFor(() => {
      expect(trigger.querySelector("[data-composer-fast-indicator]")).toBeTruthy();
      expect(document.querySelector("[data-composer-fast-toggle]")?.getAttribute("aria-pressed")).toBe("true");
      expect(screen.getByRole("slider", { name: assistantText.reasoningEffort }).getAttribute("aria-disabled")).toBeNull();
      expect(document.querySelectorAll("[data-attachment-warning]")).toHaveLength(0);
    });
  });

  it("M5: cold-loads provider protocols in assistantMode so Anthropic audio/video are stripped consistently across all 5 surfaces while Gemini keeps them", async () => {
    const models: AvailableModel[] = [
      makeModel("anthropic/claude-omni", "Claude Omni", {
        thinking: true,
        reasoningLevels: ["low", "high"],
        inputModalities: ["text", "image", "file", "audio", "video"],
        providerID: "anth",
        providerName: "Anthropic",
      }),
      makeModel("google/gemini-omni", "Gemini Omni", {
        thinking: true,
        reasoningLevels: ["low", "high"],
        inputModalities: ["text", "image", "file", "audio", "video"],
        providerID: "gem",
        providerName: "Google",
      }),
    ];
    let config = {
      modelID: "anthropic/claude-omni",
      reasoning: "",
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/modelproviders") {
        return ok({
          items: [
            { id: "anth", name: "Anthropic", protocol: "anthropic-messages", disabled: false, weight: 1 },
            { id: "gem", name: "Google", protocol: "google-gemini", disabled: false, weight: 1 },
          ],
        });
      }
      throw Error(`Unexpected GET ${path}`);
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    const mediaAttachments = [
      {
        localID: "att_wav",
        name: "voice.wav",
        size: 1024,
        mimeType: "audio/wav",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://wav", name: "voice.wav", mimeType: "audio/wav", type: "voice" as const, size: 1024 },
      },
      {
        localID: "att_mp4",
        name: "demo.mp4",
        size: 2048,
        mimeType: "video/mp4",
        status: "ready" as const,
        progress: 100,
        media: { url: "media://mp4", name: "demo.mp4", mimeType: "video/mp4", type: "video" as const, size: 2048 },
      },
    ];

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          attachments={mediaAttachments}
          onAttachClick={() => {}}
          onRemoveAttachment={() => {}}
          onRetryAttachment={() => {}}
          ariaLabel="Message"
          placeholder="Type"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const attachBtn = screen.getByRole("button", { name: shellText("AssistantAttach") });
    await waitFor(() => {
      expect(document.querySelectorAll("[data-attachment-warning]")).toHaveLength(2);
      expect(document.querySelector("[data-attachment-unread-banner]")).toBeTruthy();
    });

    fireEvent.focus(attachBtn);
    expect((await screen.findByRole("tooltip")).textContent).toBe("Attach files · Model reads: Images, PDF");
    fireEvent.blur(attachBtn);

    const trigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    const anthRow = within(listbox).getByRole("option", { name: /^Claude Omni/ });
    expect(anthRow.querySelector('[data-modality-icon="image"]')).toBeTruthy();
    expect(anthRow.querySelector('[data-modality-icon="file"]')).toBeTruthy();
    expect(anthRow.querySelector('[data-modality-icon="audio"]')).toBeNull();
    expect(anthRow.querySelector('[data-modality-icon="video"]')).toBeNull();

    const activeCaps = document.querySelector("[data-active-model-capabilities]");
    expect(activeCaps?.querySelector('[data-active-modality="image"]')).toBeTruthy();
    expect(activeCaps?.querySelector('[data-active-modality="file"]')).toBeTruthy();
    expect(activeCaps?.querySelector('[data-active-modality="audio"]')).toBeNull();
    expect(activeCaps?.querySelector('[data-active-modality="video"]')).toBeNull();

    const gemRow = within(listbox).getByRole("option", { name: /^Gemini Omni/ });
    expect(gemRow.querySelector('[data-modality-icon="audio"]')).toBeTruthy();
    expect(gemRow.querySelector('[data-modality-icon="video"]')).toBeTruthy();
    fireEvent.click(gemRow);
    await waitFor(() => {
      expect(document.querySelectorAll("[data-attachment-warning]")).toHaveLength(0);
      expect(document.querySelector("[data-attachment-unread-banner]")).toBeNull();
      expect(document.querySelector('[data-active-model-capabilities] [data-active-modality="audio"]')).toBeTruthy();
      expect(document.querySelector('[data-active-model-capabilities] [data-active-modality="video"]')).toBeTruthy();
    });
  });

  it("clears active EffortSlider drag cleanly on optimistic rollback to a non-thinking model without unmounting the slider", async () => {
    let config = {
      modelID: "openai/gpt-4.1",
      reasoning: "medium" as "" | "off" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max",
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/gpt-4.1", "GPT-4.1", {
        thinking: false,
        reasoningLevels: [],
        fast: true,
        inputModalities: ["text", "image"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        inputModalities: ["text", "image", "file"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const putBodies: Array<Record<string, unknown>> = [];
    let releaseFirstModelPut: (() => void) | undefined;
    let modelPutCount = 0;
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      putBodies.push(opts.body);
      if ("modelID" in opts.body) {
        modelPutCount += 1;
        if (modelPutCount === 1) {
          await new Promise<void>((resolve) => {
            releaseFirstModelPut = resolve;
          });
          return {
            data: undefined,
            error: { code: "common.invalid_argument", message: "Model switch failed" },
            response: new Response(null, { status: 400 }),
          };
        }
      }
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);
    const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-err");

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("GPT-4.1"));

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-6 Sol/ }));

    await waitFor(() => {
      expect(screen.getByRole("slider", { name: assistantText.reasoningEffort }).getAttribute("aria-disabled")).toBeNull();
    });
    const slider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    vi.spyOn(slider, "getBoundingClientRect").mockReturnValue({
      x: 0,
      y: 0,
      left: 0,
      top: 0,
      right: 222,
      bottom: 28,
      width: 222,
      height: 28,
      toJSON: () => ({}),
    });

    fireEvent.pointerDown(slider, { pointerId: 1, button: 0, clientX: 111 });
    fireEvent.pointerMove(slider, { pointerId: 1, clientX: 211 });
    expect(slider.hasAttribute("data-dragging")).toBe(true);
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("Max");

    await act(async () => {
      releaseFirstModelPut?.();
      await Promise.resolve();
    });

    await waitFor(() => expect(toastError).toHaveBeenCalledWith("Model switch failed"));
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("GPT-4.1");
      expect(screen.getByRole("slider", { name: assistantText.reasoningEffort }).getAttribute("aria-disabled")).toBe("true");
    });

    expect(slider.isConnected).toBe(true);
    expect(screen.getByRole("slider", { name: assistantText.reasoningEffort })).toBe(slider);
    expect(slider.hasAttribute("data-dragging")).toBe(false);

    fireEvent.pointerUp(document.body, { pointerId: 1, clientX: 500 });
    expect(putBodies.filter((body) => "reasoning" in body)).toHaveLength(0);

    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-6 Sol/ }));
    await waitFor(() => {
      expect(modelTrigger.textContent).toContain("GPT-6 Sol");
      expect(slider.getAttribute("aria-disabled")).toBeNull();
    });

    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("Med");
    expect(config.reasoning).toBe("medium");

    fireEvent.pointerMove(slider, { pointerId: 1, buttons: 0, clientX: 11 });
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("Med");

    fireEvent.pointerDown(slider, { pointerId: 2, button: 0, clientX: 78 });
    fireEvent.pointerUp(slider, { pointerId: 2, clientX: 78 });
    await waitFor(() => {
      expect(putBodies.filter((body) => "reasoning" in body)).toEqual([{ reasoning: "low" }]);
    });
    expect(config.reasoning).toBe("low");
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("Low");
  });

  it("commits fitted highest level via keyboard End once, clears fitted hint, and avoids duplicate PUT on stored high", async () => {
    let config = {
      modelID: "openai/gpt-6-sol",
      reasoning: "max" as "" | "off" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max",
      fastMode: false,
      permissionMode: "standard" as const,
      recentMessages: 20,
      maxSteps: 32,
      timeoutSeconds: 1800,
    };
    const models: AvailableModel[] = [
      makeModel("openai/gpt-6-sol", "GPT-6 Sol", {
        thinking: true,
        reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
        fast: true,
        inputModalities: ["text", "image", "file"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
      makeModel("openai/o3", "o3", {
        thinking: true,
        reasoningLevels: ["low", "medium", "high"],
        fast: false,
        inputModalities: ["text", "image"],
        providerID: "openai",
        providerName: "OpenAI",
      }),
    ];

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") return ok(config);
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      throw Error(`Unexpected GET ${path}`);
    }) as never);

    const putBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
      putBodies.push(opts.body);
      config = { ...config, ...opts.body } as typeof config;
      return ok(config);
    }) as never);

    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    await waitFor(() => expect(modelTrigger.textContent).toContain("GPT-6 Sol"));

    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    fireEvent.click(within(listbox).getByRole("option", { name: /^o3/ }));
    await waitFor(() => expect(putBodies).toEqual([{ modelID: "openai/o3" }]));
    expect(config.reasoning).toBe("max");
    expect(document.querySelector("[data-reasoning-fitted-hint]")).toBeNull();
    expect(modelTrigger.getAttribute("data-fitted-reasoning")).toBe("high");

    const slider = screen.getByRole("slider", { name: assistantText.reasoningEffort });
    slider.focus();
    fireEvent.keyDown(slider, { key: "End" });

    await waitFor(() => {
      expect(putBodies.filter((body) => "reasoning" in body)).toEqual([{ reasoning: "high" }]);
    });
    expect(config.reasoning).toBe("high");
    expect(document.querySelector("[data-reasoning-fitted-hint]")).toBeNull();

    fireEvent.keyDown(slider, { key: "End" });
    await act(async () => {
      await Promise.resolve();
    });
    expect(putBodies.filter((body) => "reasoning" in body)).toEqual([{ reasoning: "high" }]);

    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-6 Sol/ }));
    await waitFor(() => expect(modelTrigger.textContent).toContain("GPT-6 Sol"));
    expect(config.reasoning).toBe("high");
    expect(modelTrigger.textContent).toContain("· High");
    expect(document.querySelector("[data-effort-label]")?.textContent).toBe("High");
  });

  it("renders ProseMirror ghost suggestion with Tab keycap, respects IME & autocomplete priority, and accepts via Tab/ArrowRight/click without auto-sending (R2-M10)", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      if (path === "/api/v1/skills") {
        return ok({ items: [makeSkill("release-notes", "Release Notes", "Draft notes", false)], pagination: {} });
      }
      if (path === "/api/v1/bots") return ok({ items: [] });
      return ok({ items: [], pagination: {} });
    }) as never);

    const onSubmit = vi.fn();
    function SuggestionHarness() {
      const [val, setVal] = useState("");
      return (
        <ComposerBox
          value={val}
          onChange={setVal}
          onSubmit={onSubmit}
          canSubmit={Boolean(val.trim())}
          ariaLabel="Message"
          placeholder="Continue"
          suggestion="Assign the 3 risks to owners"
          assistantMode
        />
      );
    }

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <SuggestionHarness />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    const ghost = container.querySelector<HTMLElement>("[data-composer-ghost-suggestion]")!;
    expect(ghost).toBeTruthy();
    expect(ghost.textContent).toContain("Assign the 3 risks to owners");
    expect(ghost.getAttribute("aria-hidden")).toBe("true");
    expect(editor.getAttribute("data-placeholder")).toBe("");
    const describedBy = editor.getAttribute("aria-describedby");
    expect(describedBy).toBeTruthy();
    expect(document.getElementById(describedBy!)?.textContent).toContain("Assign the 3 risks to owners");

    fireEvent(editor, new Event("compositionstart", { bubbles: true }));
    expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeNull();
    const compEnd = new Event("compositionend", { bubbles: true });
    Object.defineProperty(compEnd, "timeStamp", { value: 100 });
    fireEvent(editor, compEnd);
    expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeTruthy();

    const shiftTab = new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(shiftTab, "timeStamp", { value: 500 });
    fireEvent(editor, shiftTab);
    expect(editor.textContent).toBe("");
    expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeTruthy();

    const plainTab = new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true });
    Object.defineProperty(plainTab, "timeStamp", { value: 600 });
    fireEvent(editor, plainTab);
    await waitFor(() => expect(editor.textContent).toBe("Assign the 3 risks to owners"));
    expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeNull();
    expect(onSubmit).not.toHaveBeenCalled();

    await setPromptText(editor, "");
    await waitFor(() => expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeTruthy());
    editor.focus();
    const tabBtn = container.querySelector<HTMLButtonElement>("[data-composer-ghost-tab]")!;
    expect(tabBtn.tabIndex).toBe(-1);
    const md = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    tabBtn.dispatchEvent(md);
    expect(md.defaultPrevented).toBe(true);
    fireEvent.click(tabBtn);
    await waitFor(() => expect(editor.textContent).toBe("Assign the 3 risks to owners"));
    expect(document.activeElement).toBe(editor);
    expect(onSubmit).not.toHaveBeenCalled();

    await setPromptText(editor, "");
    await waitFor(() => expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeTruthy());
    const rightKey = new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true });
    Object.defineProperty(rightKey, "timeStamp", { value: 900 });
    fireEvent(editor, rightKey);
    await waitFor(() => expect(editor.textContent).toBe("Assign the 3 risks to owners"));

    await setPromptText(editor, "/");
    await screen.findByRole("option", { name: /Release Notes/ });
    expect(container.querySelector("[data-composer-ghost-suggestion]")).toBeNull();
    const autoTab = new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true });
    Object.defineProperty(autoTab, "timeStamp", { value: 1200 });
    fireEvent(editor, autoTab);
    await waitFor(() => expect(editor.textContent).toContain("/release-notes"));
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("renders negative-margin Queue Tray with inline edit, delete, and steer actions outside single-border shell", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      return ok({ items: [], pagination: {} });
    }) as never);

    const onEdit = vi.fn();
    const onRemove = vi.fn();
    const onSteerItem = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value=""
          onChange={() => {}}
          onSubmit={() => {}}
          isRunning
          canStop
          onStop={() => {}}
          queue={[{ id: "q1", content: "List VIP invoice complaints" }]}
          onEditQueueItem={onEdit}
          onRemoveQueueItem={onRemove}
          onSteerQueueItem={onSteerItem}
          ariaLabel="Message"
          placeholder="Message"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const tray = container.querySelector<HTMLElement>("[data-composer-queue-tray]")!;
    const shell = container.querySelector<HTMLElement>("[data-composer-shell]")!;
    expect(tray).toBeTruthy();
    expect(shell.contains(tray)).toBe(false);
    expect(tray.textContent).toContain(formatMessage(assistantText.queuedCount, { count: 1 }));

    fireEvent.click(within(tray).getByRole("button", { name: assistantText.edit }));
    const editInput = within(tray).getByRole("textbox", { name: assistantText.editQueuedMessage });
    fireEvent.change(editInput, { target: { value: "Updated follow-up" } });
    fireEvent.click(within(tray).getByRole("button", { name: assistantText.save }));
    expect(onEdit).toHaveBeenCalledWith("q1", "Updated follow-up");

    fireEvent.click(within(tray).getByRole("button", { name: assistantText.steer }));
    expect(onSteerItem).toHaveBeenCalledWith("q1");
    fireEvent.click(within(tray).getByRole("button", { name: assistantText.delete }));
    expect(onRemove).toHaveBeenCalledWith("q1");
  });

  it("never fabricates permissionMode standard when changing model before chat config GET settles (M1)", async () => {
    const models: AvailableModel[] = [
      makeModel("openai/gpt-5", "GPT-5", { thinking: false, providerID: "openai", providerName: "OpenAI" }),
    ];
    let resolvePut: ((val: unknown) => void) | undefined;
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return await new Promise(() => {});
      }
      if (path === "/api/v1/models") return ok({ items: models });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      return ok({ items: [], pagination: {} });
    }) as never);
    vi.spyOn(client, "PUT").mockImplementation((async () => {
      return await new Promise((resolve) => {
        resolvePut = resolve;
      });
    }) as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <ComposerBox value="" onChange={() => {}} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />
      </QueryClientProvider>,
    );

    const permBtn = document.querySelector<HTMLButtonElement>("[data-composer-permission]")!;
    expect(permBtn.getAttribute("data-status")).toBe("loading");
    expect(permBtn.getAttribute("data-value")).toBe("");

    const modelTrigger = screen.getByRole("combobox", { name: new RegExp(`^${assistantText.model}:`) });
    fireEvent.click(modelTrigger);
    const listbox = await screen.findByRole("listbox", { name: assistantText.model });
    fireEvent.click(await within(listbox).findByRole("option", { name: /^GPT-5/ }));

    const cached = qc.getQueryData<{ permissionMode?: string }>(chatKeys.config());
    expect(cached?.permissionMode).toBeUndefined();
    expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-status")).toBe("loading");
    expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-value")).toBe("");

    await waitFor(() => expect(resolvePut).toBeDefined());
    fireEvent.click(within(listbox).getByRole("option", { name: /^GPT-5/ }));
    const cachedAfterSecondWrite = qc.getQueryData<{ permissionMode?: string }>(chatKeys.config());
    expect(cachedAfterSecondWrite?.permissionMode).toBeUndefined();
    expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-status")).toBe("loading");
    expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-value")).toBe("");

    await act(async () => {
      resolvePut?.(
        ok({
          modelID: "openai/gpt-5",
          reasoning: "",
          fastMode: false,
          permissionMode: "read_only",
          recentMessages: 20,
          maxSteps: 32,
          timeoutSeconds: 1800,
        }),
      );
    });
    await waitFor(() => expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-status")).toBe("loaded"));
    expect(document.querySelector("[data-composer-permission]")?.getAttribute("data-value")).toBe("read_only");
  });

  it("removes Esc instructional copy from empty @ and / autocomplete in ZH and EN while keeping Escape dismiss (M12)", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      return ok({ items: [], pagination: {} });
    }) as never);

    for (const locale of ["zh-Hans", "en"] as const) {
      chooseLocale(locale);
      function EmptyAutoHarness() {
        const [val, setVal] = useState("");
        return <ComposerBox value={val} onChange={setVal} onSubmit={() => {}} ariaLabel="Message" placeholder="Type" assistantMode />;
      }
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const view = render(
        <QueryClientProvider client={qc}>
          <EmptyAutoHarness />
        </QueryClientProvider>,
      );
      const editor = await screen.findByRole("textbox", { name: "Message" });
      await setPromptText(editor, "/zzz_none");
      const emptyBox = await screen.findByText(assistantText.autocompleteEmpty);
      expect(emptyBox.textContent).not.toMatch(/Esc/i);
      fireEvent.keyDown(editor, { key: "Escape" });
      await waitFor(() => expect(screen.queryByText(assistantText.autocompleteEmpty)).toBeNull());
      view.unmount();
    }
    chooseLocale("zh-Hans");
  });

  it("tracks queue inline editing state, disables controls during sending/blocked states, and disables steer when canSteer is false (M3/M6/M7)", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/chat/config") {
        return ok({ modelID: "", reasoning: "", permissionMode: "standard", recentMessages: 20, maxSteps: 32, timeoutSeconds: 1800 });
      }
      if (path === "/api/v1/models") return ok({ items: [] });
      if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
      return ok({ items: [], pagination: {} });
    }) as never);

    const onEditingChange = vi.fn();
    const onSteer = vi.fn();
    const onQueue = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value="next follow-up"
          onChange={() => {}}
          onSubmit={() => {}}
          onQueue={onQueue}
          onSteer={onSteer}
          isRunning
          canSubmit
          canQueue
          canSteer={false}
          queue={[
            { id: "q1", content: "first queued" },
            { id: "q2", content: "failed queued", state: "failed", error: "Upstream 500" },
          ]}
          onEditQueueItem={vi.fn()}
          onRemoveQueueItem={vi.fn()}
          onSteerQueueItem={vi.fn()}
          onQueueEditingChange={onEditingChange}
          ariaLabel="Message"
          placeholder="Message"
          assistantMode
        />
      </QueryClientProvider>,
    );

    const editor = await screen.findByRole("textbox", { name: "Message" });
    const steerBtn = screen.getAllByRole("button", { name: assistantText.steer }).at(-1) as HTMLButtonElement;
    expect(steerBtn.disabled).toBe(true);
    fireEvent.keyDown(editor, { key: "Enter", metaKey: true });
    expect(onSteer).not.toHaveBeenCalled();

    fireEvent.keyDown(editor, { key: "Enter" });
    expect(onQueue).toHaveBeenCalledTimes(1);

    const tray = container.querySelector<HTMLElement>("[data-composer-queue-tray]")!;
    expect(within(tray).getByRole("alert").textContent).toContain("Upstream 500");

    fireEvent.click(within(tray).getAllByRole("button", { name: assistantText.edit })[0]);
    await waitFor(() => expect(onEditingChange).toHaveBeenCalledWith("q1"));
    fireEvent.click(within(tray).getByRole("button", { name: assistantText.cancel }));
    await waitFor(() => expect(onEditingChange).toHaveBeenLastCalledWith(null));
  });

  it("disables remove/retry buttons for both image and file chips when attachmentsDisabled and omits retry for non-retryable items", () => {
    const onRemove = vi.fn();
    const onRetry = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <ComposerBox
          value=""
          onChange={vi.fn()}
          onSubmit={vi.fn()}
          placeholder="Message"
          ariaLabel="Message"
          attachmentsDisabled
          attachments={[
            {
              localID: "img-err",
              name: "preview.png",
              size: 12,
              mimeType: "image/png",
              previewURL: "blob:preview",
              status: "error",
              progress: 0,
              error: "Upload failed",
              retryable: false,
            },
            {
              localID: "doc-err",
              name: "report.pdf",
              size: 20,
              mimeType: "application/pdf",
              status: "error",
              progress: 0,
              error: "Network error",
              retryable: true,
            },
          ]}
          onRemoveAttachment={onRemove}
          onRetryAttachment={onRetry}
        />
      </QueryClientProvider>,
    );

    const removeImage = screen.getByRole("button", { name: /Remove preview\.png|移除 preview\.png/ }) as HTMLButtonElement;
    const removeDoc = screen.getByRole("button", { name: /Remove report\.pdf|移除 report\.pdf/ }) as HTMLButtonElement;
    expect(removeImage.disabled).toBe(true);
    expect(removeDoc.disabled).toBe(true);

    const retryButtons = screen.getAllByRole("button", { name: assistantText.retryUpload }) as HTMLButtonElement[];
    expect(retryButtons).toHaveLength(1);
    expect(retryButtons[0].disabled).toBe(true);
    expect(screen.getByRole("img", { name: "Upload failed" })).toBeTruthy();

    fireEvent.click(removeImage);
    fireEvent.click(removeDoc);
    fireEvent.click(retryButtons[0]);
    expect(onRemove).not.toHaveBeenCalled();
    expect(onRetry).not.toHaveBeenCalled();
  });
});
