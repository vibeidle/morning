import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { toast, Toaster } from "sonner";
import ts from "typescript";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client, isChannelUpstreamAuthErrorData, onUnauthorized } from "./api";
import { events, EVENTS_GAP } from "./events";
import {
  collectPluginTheme,
  MAX_BRIDGE_CONCURRENT,
  sanitizePublishedContext,
  sanitizeViewHeader,
  useStatelessView,
  type PluginViewContext,
  type ViewHeaderSpec,
  type ViewTarget,
} from "./plugin-session";
import { setPluginActionConfirmHandler } from "./view-bridge/confirm";

const mockNavigate = vi.fn();

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mockNavigate,
}));

const ok = <T,>(data: T, headers?: HeadersInit) => ({
  data: { code: "ok", data },
  response: new Response(null, { status: 200, headers }),
});
const SHA_A = "a".repeat(64);
const SHA_B = "b".repeat(64);
const ASSET_SHA = "c".repeat(64);

function makeQueryClient() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(["me"], { kind: "apikey", admin: true, channelPermissions: [] });
  return qc;
}

function renderWithQuery(ui: React.ReactElement, queryClient = makeQueryClient()) {
  const result = render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>);
  return {
    ...result,
    queryClient,
    rerenderWithQuery: (next: React.ReactElement) =>
      result.rerender(<QueryClientProvider client={queryClient}>{next}</QueryClientProvider>),
  };
}

function Host({
  target,
  context,
  visible = true,
  allowSuggestions = false,
  zone = "main",
  ownPageIDs,
  handshakeTimeoutMs,
  hostLabel,
  onHeaderChange,
  onSubnavOpenChange,
  onInsertDraft,
}: {
  target: ViewTarget;
  context?: PluginViewContext;
  visible?: boolean;
  zone?: "main" | "aside";
  ownPageIDs?: readonly string[];
  allowSuggestions?: boolean;
  handshakeTimeoutMs?: number;
  hostLabel?: string;
  onHeaderChange?: (header: ViewHeaderSpec | null) => void;
  onSubnavOpenChange?: (open: boolean) => void;
  onInsertDraft?: (text: string, opts?: { channelID?: string; sessionID?: string }) => void | Promise<void>;
}) {
  const { documentUrl, frameKey, status, visualReady, error, hasUpdate, publishedContext, iframe, insertDraft, reload } = useStatelessView(
    target,
    {
      context,
      visible,
      zone,
      ownPageIDs,
      allowSuggestions,
      handshakeTimeoutMs,
      hostLabel,
      onHeaderChange,
      onSubnavOpenChange,
      onInsertDraft,
    },
  );
  return (
    <div>
      <span data-testid="view-status">{status}</span>
      <span data-testid="view-visual-ready">{String(visualReady)}</span>
      <span data-testid="view-frame-key">{frameKey}</span>
      <span data-testid="view-has-update">{String(hasUpdate)}</span>
      {error && <div role="alert">{error}</div>}
      {publishedContext && (
        <div data-testid="suggestions">
          {publishedContext.summary && <span data-testid="summary">{publishedContext.summary}</span>}
          {publishedContext.suggestions.map((s, idx) => (
            <button key={idx} type="button" onClick={() => insertDraft(s.text)}>
              {s.label}
            </button>
          ))}
        </div>
      )}
      <button type="button" onClick={reload}>
        reload-view
      </button>
      {documentUrl && <iframe ref={iframe} title="view-frame" src={documentUrl} />}
    </div>
  );
}

function ImmediateHandshakeHost() {
  const target: ViewTarget = { kind: "plugin", name: "local.alpha", entryID: "main", sha: SHA_A };
  const { documentUrl, status, iframe } = useStatelessView(target);
  useLayoutEffect(() => {
    const frame = iframe.current;
    if (!documentUrl || !frame) return;
    const { port1, port2 } = makePortPair();
    const messages: unknown[] = [];
    port1.onmessage = (event) => messages.push(event.data);
    window.dispatchEvent(
      new MessageEvent("message", {
        data: { type: "morning-plugin-connect" },
        source: frame.contentWindow,
        ports: [port2 as unknown as MessagePort],
      }),
    );
    port1.postMessage({ id: "ready", op: "ready" });
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    window.setTimeout(() => {
      document.dispatchEvent(new Event("visibilitychange"));
      window.setTimeout(() => {
        const events = messages.map((message) => message as { event?: string; value?: string });
        window.dispatchEvent(new CustomEvent("plugin-test-messages", { detail: events }));
      });
    });
  }, [documentUrl, iframe]);
  return (
    <>
      <span data-testid="plugin-status">{status}</span>
      {documentUrl && <iframe ref={iframe} title="plugin-frame" src={documentUrl} />}
    </>
  );
}

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  start() {}
  close() {
    this.closed = true;
  }
  postMessage(data: unknown) {
    if (this.closed || !this.peer || this.peer.closed) return;
    this.peer.onmessage?.({ data } as MessageEvent);
  }
}

function makePortPair() {
  const port1 = new MockPort();
  const port2 = new MockPort();
  port1.peer = port2;
  port2.peer = port1;
  return { port1, port2 };
}

afterEach(() => {
  toast.dismiss();
  cleanup();
  document.documentElement.classList.remove("dark");
  mockNavigate.mockReset();
  delete window.morningBridge;
  delete (navigator as { userActivation?: unknown }).userActivation;
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useStatelessView", () => {
  it("accepts a connect message during layout commit and syncs host visibility without session calls", async () => {
    const get = vi.spyOn(client, "GET").mockResolvedValue(ok({}) as never);
    const post = vi.spyOn(client, "POST").mockResolvedValue(ok({}) as never);
    const del = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}) as never);
    const receiveMessages = new Promise<unknown[]>((resolve) => {
      window.addEventListener(
        "plugin-test-messages",
        (event) => resolve((event as CustomEvent<unknown[]>).detail),
        { once: true },
      );
    });
    const view = renderWithQuery(<ImmediateHandshakeHost />);

    await waitFor(() => expect(view.getByTestId("plugin-status").textContent).toBe("ready"));
    const messages = (await receiveMessages) as Array<{ event?: string; value?: string }>;
    expect(messages).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ event: "visibility", value: "visible" }),
        expect.objectContaining({ event: "theme" }),
      ]),
    );
    expect(get).not.toHaveBeenCalled();
    expect(post).not.toHaveBeenCalled();
    expect(del).not.toHaveBeenCalled();
  });

  it("supports plugin stateless calls with zero preflight GET, bounded FIFO deduplication, openExternal, and 409 hasUpdate", async () => {
    const get = vi.spyOn(client, "GET").mockResolvedValue(ok({}) as never);
    let return409 = false;
    const post = vi.spyOn(client, "POST").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/views/plugin/{name}/call") {
        if (return409) {
          return {
            error: { code: "common.conflict", message: "plugin_view_changed" },
            response: new Response(null, { status: 409 }),
          };
        }
        return ok({ output: JSON.stringify({ pong: true }) });
      }
      return ok({});
    }) as never);
    const openSpy = vi.spyOn(window, "open").mockReturnValue(null);

    const view = renderWithQuery(
      <Host target={{ kind: "plugin", name: "local.alpha", entryID: "main", sha: SHA_A, reference: "morning://plugins/local.alpha/pages/main/p1" }} />,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    expect(iframe.getAttribute("src")).toBe(
      `/api/v1/views/plugin/local.alpha/main/${SHA_A}?reference=${encodeURIComponent("morning://plugins/local.alpha/pages/main/p1")}&scheme=light`,
    );
    expect(view.getByTestId("view-status").textContent).toBe("loading");

    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string; status?: number }> = [];
    port1.onmessage = (event) => replies.push(event.data as { id?: string; value?: unknown; error?: string; status?: number });

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });

    const sendAndWait = async (payload: Record<string, unknown>) => {
      const before = replies.length;
      port1.postMessage(payload);
      await waitFor(() => expect(replies.length).toBeGreaterThan(before));
      return replies[replies.length - 1];
    };

    for (let i = 1; i <= 4200; i++) {
      await act(async () => {
        port1.postMessage({ id: String(i), op: "ready" });
      });
    }
    await waitFor(() => expect(replies.length).toBe(4200));
    expect(view.getByTestId("view-status").textContent).toBe("ready");
    expect(view.queryByRole("alert")).toBeNull();

    const call5000 = await sendAndWait({ id: "5000", op: "call", name: "status", args: { ping: 1 } });
    expect(call5000).toMatchObject({ id: "5000", value: { pong: true }, error: undefined });
    expect(post).toHaveBeenCalledWith(
      "/api/v1/views/plugin/{name}/call",
      expect.objectContaining({
        params: { path: { name: "local.alpha" } },
        body: { name: "status", args: { ping: 1 }, reference: "morning://plugins/local.alpha/pages/main/p1" },
        headers: { "X-Morning-View": "plugin:local.alpha" },
        parseAs: "arrayBuffer",
      }),
    );
    expect(get).not.toHaveBeenCalled();

    const beforeDup = replies.length;
    await act(async () => {
      port1.postMessage({ id: "5000", op: "ready" });
    });
    expect(replies.length).toBe(beforeDup);

    return409 = true;
    const staleCall = await sendAndWait({ id: "5004", op: "call", name: "status", args: {} });
    expect(staleCall).toMatchObject({ id: "5004", error: "plugin_view_changed", status: 409 });
    expect(view.getByTestId("view-has-update").textContent).toBe("true");
    expect(view.getByTestId("view-status").textContent).toBe("ready");

    const confirmURL = "https://example.com/device/confirm#id=dev_1&secret=sec_1";
    iframe.tabIndex = 0;
    iframe.focus();
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { isActive: true, hasBeenActive: true },
    });
    const opened = await sendAndWait({ id: "5001", op: "openExternal", url: confirmURL });
    expect(opened).toMatchObject({ id: "5001", value: {}, error: undefined });
    expect(openSpy).toHaveBeenCalledWith(confirmURL, "_blank", "noopener,noreferrer");

    const badJS = await sendAndWait({ id: "5002", op: "openExternal", url: "javascript:alert(1)" });
    expect(badJS.error).toBeTruthy();
    const badFile = await sendAndWait({ id: "5003", op: "openExternal", url: "file:///etc/passwd" });
    expect(badFile.error).toBeTruthy();
    expect(openSpy).toHaveBeenCalledTimes(1);
  });

  it("handles Channel files.get as Blob, scoped kv CAS with 409 conflict, and forged-scope immunity", async () => {
    const fileBytes = new Blob(["wasm-binary-bytes"], { type: "application/wasm" });
    const get = vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/views/channel/{channelID}/file") {
        return { data: fileBytes, response: new Response(null, { status: 200 }) };
      }
      if (endpoint === "/api/v1/views/kv") {
        return ok({ scope: "channel:ch_1", key: "layout", value: '{"col":2}', revision: 1, updatedAt: "2026-12-03T00:00:00Z" });
      }
      return ok({});
    }) as never);
    const put = vi.spyOn(client, "PUT").mockImplementation((async (_endpoint: string, init?: { body?: { expectedRevision?: number } }) => {
      if (init?.body?.expectedRevision === 1) {
        return {
          error: {
            code: "common.conflict",
            message: "Revision mismatch",
            data: { scope: "channel:ch_1", key: "layout", value: '{"col":3}', revision: 2, updatedAt: "2026-12-03T00:01:00Z" },
          },
          response: new Response(null, { status: 409 }),
        };
      }
      return ok({ scope: "channel:ch_1", key: "layout", value: '{"col":4}', revision: 3, updatedAt: "2026-12-03T00:02:00Z" });
    }) as never);
    const del = vi.spyOn(client, "DELETE").mockResolvedValue(ok(null) as never);
    const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ ok: true, count: 3 }) as never);

    const target: ViewTarget = {
      kind: "channel",
      channelID: "ch_1",
      sha: SHA_A,
      documentRef: "media://ch_1/index.html",
      assets: { engine: { ref: "media://ch_1/engine.wasm", sha256: ASSET_SHA } },
    };
    const view = renderWithQuery(<Host target={target} />);
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    expect(iframe.getAttribute("src")).toBe(`/api/v1/views/channel/ch_1/${SHA_A}?scheme=light`);

    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string; status?: number; code?: string; current?: unknown }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    const sendAndWait = async (payload: Record<string, unknown>) => {
      const before = replies.length;
      port1.postMessage(payload);
      await waitFor(() => expect(replies.length).toBeGreaterThan(before));
      return replies[replies.length - 1];
    };

    await sendAndWait({ id: "1", op: "ready" });

    const callReply = await sendAndWait({ id: "2", op: "call", name: "board.list", args: { limit: 10 } });
    expect(callReply).toMatchObject({ id: "2", value: { ok: true, count: 3 } });
    expect(post).toHaveBeenCalledWith(
      "/api/v1/views/channel/{channelID}/call",
      expect.objectContaining({
        params: { path: { channelID: "ch_1" } },
        body: { name: "board.list", args: { limit: 10 } },
        headers: { "X-Morning-View": "channel:ch_1" },
        parseAs: "arrayBuffer",
      }),
    );

    const fileReply = await sendAndWait({ id: "3", op: "files.get", ref: "media://ch_1/engine.wasm" });
    expect(fileReply.value).toBeInstanceOf(Blob);
    expect(get).toHaveBeenCalledWith("/api/v1/views/channel/{channelID}/file", {
      params: { path: { channelID: "ch_1" }, query: { ref: "media://ch_1/engine.wasm", sha256: ASSET_SHA } },
      headers: { "X-Morning-View": "channel:ch_1" },
      parseAs: "blob",
    });

    const badRef = await sendAndWait({ id: "4", op: "files.get", ref: "https://evil.example/a.wasm" });
    expect(badRef.error).toBeTruthy();

    const kvGet = await sendAndWait({ id: "5", op: "kv.get", scope: "admin", key: "layout" });
    expect(kvGet.value).toMatchObject({ scope: "channel:ch_1", key: "layout", revision: 1 });
    expect(get).toHaveBeenCalledWith(
      "/api/v1/views/kv",
      expect.objectContaining({
        params: { query: { scope: "channel:ch_1", key: "layout" } },
        headers: { "X-Morning-View": "channel:ch_1" },
      }),
    );

    const kvConflict = await sendAndWait({ id: "6", op: "kv.set", scope: "admin", key: "layout", value: '{"col":4}', expectedRevision: 1 });
    expect(kvConflict).toMatchObject({
      id: "6",
      error: "Revision mismatch",
      status: 409,
      code: "common.conflict",
      current: { scope: "channel:ch_1", key: "layout", revision: 2 },
    });
    expect(put).toHaveBeenCalledWith(
      "/api/v1/views/kv",
      expect.objectContaining({
        body: { scope: "channel:ch_1", key: "layout", value: '{"col":4}', expectedRevision: 1 },
        headers: { "X-Morning-View": "channel:ch_1" },
      }),
    );

    const kvSet = await sendAndWait({ id: "7", op: "kv.set", scope: "plugin:other", key: "layout", value: '{"col":4}', expectedRevision: 2 });
    expect(kvSet.value).toMatchObject({ revision: 3 });

    const kvDel = await sendAndWait({ id: "8", op: "kv.delete", scope: "admin", key: "layout", expectedRevision: 3 });
    expect(kvDel.error).toBeUndefined();
    expect(del).toHaveBeenCalledWith(
      "/api/v1/views/kv",
      expect.objectContaining({
        params: { query: { scope: "channel:ch_1", key: "layout", expectedRevision: 3 } },
        headers: { "X-Morning-View": "channel:ch_1" },
      }),
    );
  });

  it("preserves live plugin iframe on sha change until reload, while auto-replacing Channel iframe on version-hash change", async () => {
    const pluginView = renderWithQuery(<Host target={{ kind: "plugin", name: "demo", entryID: "main", sha: SHA_A }} />);
    const pluginFrame = (await pluginView.findByTitle("view-frame")) as HTMLIFrameElement;
    expect(pluginFrame.getAttribute("src")).toBe(`/api/v1/views/plugin/demo/main/${SHA_A}?scheme=light`);

    pluginView.rerenderWithQuery(<Host target={{ kind: "plugin", name: "demo", entryID: "main", sha: SHA_B }} />);
    expect(pluginView.getByTestId("view-has-update").textContent).toBe("true");
    expect(pluginView.getByTitle("view-frame").getAttribute("src")).toBe(`/api/v1/views/plugin/demo/main/${SHA_A}?scheme=light`);

    act(() => {
      pluginView.getByText("reload-view").click();
    });
    expect(pluginView.getByTestId("view-has-update").textContent).toBe("false");
    expect(pluginView.getByTitle("view-frame").getAttribute("src")).toBe(`/api/v1/views/plugin/demo/main/${SHA_B}?scheme=light`);
    pluginView.unmount();

    const channelView = renderWithQuery(<Host target={{ kind: "channel", channelID: "ch_2", sha: SHA_A }} />);
    const channelFrame = (await channelView.findByTitle("view-frame")) as HTMLIFrameElement;
    expect(channelFrame.getAttribute("src")).toBe(`/api/v1/views/channel/ch_2/${SHA_A}?scheme=light`);

    channelView.rerenderWithQuery(<Host target={{ kind: "channel", channelID: "ch_2", sha: SHA_B }} />);
    expect(channelView.getByTestId("view-has-update").textContent).toBe("false");
    expect(channelView.getByTitle("view-frame").getAttribute("src")).toBe(`/api/v1/views/channel/ch_2/${SHA_B}?scheme=light`);
  });

  it("transitions loading -> error on handshake timeout and unmounts the iframe", async () => {
    vi.useFakeTimers();
    const view = renderWithQuery(<Host target={{ kind: "channel", channelID: "ch_3", sha: SHA_A }} handshakeTimeoutMs={500} />);
    expect(view.getByTestId("view-status").textContent).toBe("loading");
    expect(view.getByTitle("view-frame")).toBeTruthy();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    expect(view.getByTestId("view-status").textContent).toBe("error");
    expect(view.queryByTitle("view-frame")).toBeNull();
    expect(view.getByRole("alert")).toBeTruthy();
  });

  it("sanitizes publishContext strictly and restricts suggestion chips and draft.insert to admin", async () => {
    expect(
      sanitizePublishedContext({
        summary: "  Quick\u0007 reply  ",
        suggestions: [
          { label: "Confirm\u0000", text: "Sounds good" },
          { label: "", text: "dropped empty label" },
          { label: "Bad type", text: 123 },
          { label: "Too long " + "x".repeat(90), text: "dropped" },
          { label: "S2", text: "T2" },
          { label: "S3", text: "T3" },
          { label: "S4", text: "T4" },
          { label: "S5", text: "T5" },
          { label: "S6 overflow", text: "T6" },
        ],
      }),
    ).toEqual({
      summary: "Quick reply",
      suggestions: [
        { label: "Confirm", text: "Sounds good" },
        { label: "S2", text: "T2" },
        { label: "S3", text: "T3" },
        { label: "S4", text: "T4" },
        { label: "S5", text: "T5" },
      ],
    });

    const view = renderWithQuery(<Host target={{ kind: "channel", channelID: "ch_4", sha: SHA_A }} allowSuggestions />);
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const received: Array<{ event?: string; value?: unknown }> = [];
    port1.onmessage = (event) => received.push(event.data as { event?: string; value?: unknown });
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    act(() => {
      port1.postMessage({ id: "r1", op: "ready" });
      port1.postMessage({
        id: "p1",
        op: "publishContext",
        context: { summary: "Context ready", suggestions: [{ label: "Approve", text: "Approved for release." }] },
      });
    });

    const chip = await view.findByRole("button", { name: "Approve" });
    act(() => {
      chip.click();
    });
    expect(received).toContainEqual(
      expect.objectContaining({
        type: "morning-plugin",
        event: "draft.insert",
        value: "Approved for release.",
        ackID: expect.any(String),
      }),
    );

    view.rerenderWithQuery(<Host target={{ kind: "channel", channelID: "ch_4", sha: SHA_A }} allowSuggestions={false} />);
    expect(view.queryByTestId("suggestions")).toBeNull();
  });

  it("awaits draft.insert ack reply and returns false when unsubscribed or timed out", async () => {
    let insertDraftFn: ((text: string) => Promise<boolean>) | null = null;
    function AckHost() {
      const { documentUrl, iframe, insertDraft } = useStatelessView(
        { kind: "channel", channelID: "ch_ack", sha: SHA_A },
        { allowSuggestions: true, context: { slot: "page", channelID: "ch_ack" } },
      );
      insertDraftFn = insertDraft;
      return documentUrl ? <iframe ref={iframe} title="ack-host" src={documentUrl} /> : null;
    }
    const view = renderWithQuery(<AckHost />);
    const iframe = view.getByTitle("ack-host") as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    let mode: "accept" | "reject" | "silent" = "accept";
    port1.onmessage = (event) => {
      const msg = event.data as { event?: string; ackID?: string };
      if (msg?.event === "draft.insert" && typeof msg.ackID === "string") {
        if (mode === "accept") {
          port1.postMessage({ type: "morning-plugin", id: msg.ackID, value: { inserted: true } });
        } else if (mode === "reject") {
          port1.postMessage({ type: "morning-plugin", id: msg.ackID, value: { inserted: false } });
        }
      }
    };
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
    });

    await waitFor(() => expect(insertDraftFn).toBeTruthy());
    expect(await insertDraftFn!("accepted")).toBe(true);
    mode = "reject";
    expect(await insertDraftFn!("rejected")).toBe(false);
    mode = "silent";
    view.unmount();
    expect(await insertDraftFn!("after-unmount")).toBe(false);
  });

  it("AC-1 (B2): enforces exact 1:1 token parity with web/src/app.css :root and .dark custom properties and mirrors layout attributes in bridge.js", () => {
    const appCssPath = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../app.css");
    const appCss = fs.readFileSync(appCssPath, "utf8");
    const extractBlockVars = (selector: string): Set<string> => {
      const escaped = selector.replace(".", "\\.");
      const blockRegex = new RegExp(`(?:^|\\n)${escaped}\\s*\\{([\\s\\S]*?)\\n\\}`, "g");
      const vars = new Set<string>();
      for (const match of appCss.matchAll(blockRegex)) {
        for (const propMatch of match[1].matchAll(/(--[a-z0-9-]+)\s*:/gi)) {
          vars.add(propMatch[1].slice(2));
        }
      }
      return vars;
    };
    const expectedVars = new Set([...extractBlockVars(":root"), ...extractBlockVars(".dark")]);
    expect(expectedVars.size).toBeGreaterThan(80);

    document.documentElement.classList.remove("dark");
    const light = collectPluginTheme();
    const emittedKeys = Object.keys(light).filter((k) => k !== "colorScheme").sort();
    expect(emittedKeys).toEqual([...expectedVars].sort());
    expect(light.colorScheme).toBe("light");

    document.documentElement.classList.add("dark");
    const dark = collectPluginTheme();
    expect(Object.keys(dark).filter((k) => k !== "colorScheme").sort()).toEqual([...expectedVars].sort());
    expect(dark.colorScheme).toBe("dark");
    expect(dark.background).not.toBe(light.background);
    document.documentElement.classList.remove("dark");

    const bridgePath = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../internal/base/pluginview/bridge.js");
    const bridgeSource = fs.readFileSync(bridgePath, "utf8");
    const posted: unknown[] = [];
    const listeners = new Map<string, Array<(event: Event) => void>>();
    const sandboxWindow: Record<string, unknown> = {};
    const sandboxDoc = document.implementation.createHTMLDocument("bridge-test");
    let createdChannel: FakeChannel | undefined;
    class FakeChannel {
      port1 = {
        onmessage: null as ((event: MessageEvent) => void) | null,
        postMessage: (msg: unknown) => {
          posted.push(msg);
        },
      };
      port2 = {};
      constructor() {
        createdChannel = this;
      }
    }
    const sandboxAddListener = (type: string, fn: (event: Event) => void) => {
      const list = listeners.get(type) ?? [];
      list.push(fn);
      listeners.set(type, list);
    };
    const sandboxConsole = { error: vi.fn() };
    const runner = new Function(
      "window",
      "document",
      "parent",
      "MessageChannel",
      "addEventListener",
      "console",
      bridgeSource,
    );
    runner(
      sandboxWindow,
      sandboxDoc,
      { postMessage: vi.fn() },
      FakeChannel,
      sandboxAddListener,
      sandboxConsole,
    );
    expect(sandboxWindow.__morningReceive).toBeUndefined();
    const receiver = (msg: unknown) => createdChannel?.port1.onmessage?.({ data: msg } as MessageEvent);
    receiver({
      type: "morning-plugin",
      event: "theme",
      value: { colorScheme: "dark", background: "#19191b" },
      context: { slot: "page", layout: { docked: true, subnav: false, wide: true } },
    });
    expect(sandboxDoc.documentElement.hasAttribute("data-morning-docked")).toBe(true);
    expect(sandboxDoc.documentElement.hasAttribute("data-morning-subnav")).toBe(false);
    expect(sandboxDoc.documentElement.hasAttribute("data-morning-wide")).toBe(true);
    expect(sandboxDoc.documentElement.style.getPropertyValue("--morning-background")).toBe("#19191b");

    receiver({
      type: "morning-plugin",
      event: "context",
      value: { slot: "page", layout: { docked: false, subnav: true, wide: false } },
    });
    expect(sandboxDoc.documentElement.hasAttribute("data-morning-docked")).toBe(false);
    expect(sandboxDoc.documentElement.hasAttribute("data-morning-subnav")).toBe(true);
    expect(sandboxDoc.documentElement.hasAttribute("data-morning-wide")).toBe(false);

    const beforeMediaErr = posted.length;
    const errorHandlers = listeners.get("error") ?? [];
    for (const handler of errorHandlers) {
      handler(new Event("error"));
    }
    expect(posted.slice(beforeMediaErr).filter((m) => (m as { op?: string }).op === "console")).toHaveLength(0);

    for (const handler of errorHandlers) {
      handler(new ErrorEvent("error", { message: "Real script boom" }));
    }
    expect(posted.slice(beforeMediaErr)).toContainEqual(
      expect.objectContaining({ op: "lifecycle", action: "console", text: "Real script boom" }),
    );
  });

  it("AC-3 (B8): enforces 6-primitive api.get/post semantics, forces stream:false, queues 40 concurrent ops at max 16, handles openEntity, and rejects forged paths or plugin targets", async () => {

    const streamListeners = new Set<(event: { id: string; source: string; type: string; time?: string; data: unknown }) => void>();
    const resyncListeners = new Set<() => void>();
    const gapListeners = new Set<(event: { id: string; source: string; type: string; time?: string; data: unknown }) => void>();
    vi.spyOn(events, "subscribe").mockImplementation((fn) => {
      streamListeners.add(fn);
      return () => {
        streamListeners.delete(fn);
      };
    });
    vi.spyOn(events, "onResync").mockImplementation((fn) => {
      resyncListeners.add(fn);
      return () => {
        resyncListeners.delete(fn);
      };
    });
    vi.spyOn(events, "onGap").mockImplementation((fn) => {
      gapListeners.add(fn);
      return () => {
        gapListeners.delete(fn);
      };
    });

    const get = vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels/{channelID}") {
        return ok({ id: "chA", type: "discord", online: true });
      }
      if (endpoint === "/api/v1/channels/{channelID}/sessions") {
        return ok({ items: [{ id: "s1", name: "Alice" }], pagination: {} }, { "X-Morning-Source": "backup" });
      }
      if (endpoint === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/estimate") {
        return ok({ declared: true, items: [] });
      }
      if (endpoint === "/api/v1/channels/{channelID}/sessions/{sessionID}/subsessions/{subID}") {
        return ok({ id: "sub1" });
      }
      if (endpoint === "/api/v1/channels/{channelID}/tools/{name}") {
        return ok({ name: "search" });
      }
      return ok({ items: [], pagination: {} });
    }) as never);
    const post = vi.spyOn(client, "POST").mockImplementation((async (endpoint: string, init?: { body?: { sessionID?: string } }) => {
      if (endpoint === "/api/v1/channels/{channelID}/messages") {
        if (init?.body?.sessionID === "s-conflict") {
          return {
            error: { code: "busy", message: "Channel is already sending", data: { retryable: true } },
            response: new Response(null, { status: 409 }),
          };
        }
        return ok({ messages: [{ id: "m_sent" }] });
      }
      if (endpoint === "/api/v1/channels/{channelID}/sync") {
        return ok({ updated: 12 });
      }
      return ok({});
    }) as never);
    const put = vi.spyOn(client, "PUT").mockResolvedValue({
      error: { code: "common.permission_denied", message: "Read-only grant cannot write Channel state." },
      response: new Response(null, { status: 403 }),
    } as never);

    const view = renderWithQuery(
      <Host
        target={{ kind: "channel", channelID: "chA", sha: SHA_A }}
        context={{
          slot: "page",
          channelID: "chA",
          channelType: "discord",
          locale: "zh-Hans",
          sessionID: "s1",
          canWrite: true,
          isAdmin: true,
          layout: { docked: true, subnav: true, wide: true },
          subnav: { docked: true, open: true },
        }}
      />,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const messages: Array<{ id?: string; event?: string; value?: unknown; error?: string; status?: number; code?: string; data?: unknown }> = [];
    port1.onmessage = (event) => messages.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });

    const sendAndWait = async (payload: Record<string, unknown>) => {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(messages.some((m) => m.id === id)).toBe(true));
      return messages.find((m) => m.id === id)!;
    };

    const readyReply = await sendAndWait({ id: "r1", op: "ready" });
    expect(readyReply.value).toMatchObject({
      event: "theme",
      context: {
        slot: "page",
        channelID: "chA",
        channelType: "discord",
        locale: "zh-Hans",
        sessionID: "s1",
        canWrite: true,
        isAdmin: true,
        layout: { docked: true, subnav: true, wide: true },
        subnav: { docked: true, open: true },
      },
    });

    const sessionsReply = await sendAndWait({
      id: "g1",
      op: "api.get",
      path: "/sessions",
      options: { query: { limit: 20, filter: { kind: "chat" }, customFlag: true } },
    });
    expect(sessionsReply.value).toEqual({
      data: { items: [{ id: "s1", name: "Alice" }], pagination: {} },
      source: "backup",
    });
    expect(get).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/sessions",
      expect.objectContaining({
        params: { path: { channelID: "chA" }, query: { limit: 20, filter: '{"kind":"chat"}', customFlag: true } },
        headers: { "X-Morning-View": "channel:chA" },
      }),
    );

    const estimateReply = await sendAndWait({
      id: "g2",
      op: "api.get",
      path: "/sessions/{sessionID}/messages/estimate",
      options: { path: { sessionID: "s1" }, query: { g: "day" } },
    });
    expect(estimateReply.value).toEqual({ data: { declared: true, items: [] } });
    expect(get).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/estimate",
      expect.objectContaining({
        params: { path: { channelID: "chA", sessionID: "s1" }, query: { g: "day" } },
        headers: { "X-Morning-View": "channel:chA" },
      }),
    );

    const subReply = await sendAndWait({
      id: "g3",
      op: "api.get",
      path: "/sessions/{sessionID}/subsessions/{subID}",
      options: { path: { sessionID: "s1", subID: "sub1" } },
    });
    expect(subReply.value).toEqual({ data: { id: "sub1" } });

    const sendReply = await sendAndWait({
      id: "p1",
      op: "api.post",
      path: "/messages",
      options: { body: { sessionID: "s1", contents: [{ type: "text", content: "hi" }], stream: true } },
    });
    expect(sendReply.value).toEqual({ data: { messages: [{ id: "m_sent" }] } });
    expect(post).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/messages",
      expect.objectContaining({
        params: { path: { channelID: "chA" } },
        body: { sessionID: "s1", contents: [{ type: "text", content: "hi" }], stream: false },
        headers: { "X-Morning-View": "channel:chA" },
      }),
    );

    const conflictReply = await sendAndWait({
      id: "p2",
      op: "api.post",
      path: "/messages",
      options: { body: { sessionID: "s-conflict", contents: [{ type: "text", content: "hi" }] } },
    });
    expect(conflictReply).toMatchObject({
      id: "p2",
      error: "Channel is already sending",
      status: 409,
      code: "busy",
      data: { retryable: true },
    });

    const syncReply = await sendAndWait({
      id: "p3",
      op: "api.post",
      path: "/sync",
      options: { body: { refresh: true } },
    });
    expect(syncReply.value).toEqual({ data: { updated: 12 } });
    expect(post).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/sync",
      expect.objectContaining({
        params: { path: { channelID: "chA" } },
        body: { refresh: true },
        headers: { "X-Morning-View": "channel:chA" },
      }),
    );

    const callsBeforeBad = get.mock.calls.length + post.mock.calls.length;
    for (const [id, badPayload] of [
      ["bad1", { id: "bad1", op: "api.get", path: "/../settings" }],
      ["bad2", { id: "bad2", op: "api.get", path: "/sessions/../.." }],
      ["bad3", { id: "bad3", op: "api.get", path: "/sessions", options: { path: { channelID: "chB" } } }],
      ["bad4", { id: "bad4", op: "api.get", path: "/sessions", channelID: "chB" }],
      ["bad5", { id: "bad5", op: "api.post", path: "/messages", options: { body: { channelID: "chB", sessionID: "s1" } } }],
      ["bad6", { id: "bad6", op: "api.post", path: "//evil/call", options: { body: {} } }],
      ["bad7", { id: "bad7", op: "channel.sessions.list" }],
    ] as const) {
      const res = await sendAndWait(badPayload as Record<string, unknown>);
      expect(res.error, id).toBeTruthy();
    }
    expect(get.mock.calls.length + post.mock.calls.length).toBe(callsBeforeBad);

    const rejectedArchive = await sendAndWait({
      id: "e1",
      op: "entities.archive",
      input: { contactID: "c1" },
    });
    expect(rejectedArchive.error).toBeTruthy();

    const openEntityReply = await sendAndWait({ id: "e4", op: "openEntity", identityURI: "morning://channels/chA/contacts/c1" });
    expect(openEntityReply.error).toBeUndefined();
    expect(mockNavigate).toHaveBeenCalledWith({ to: "/entities", search: { uri: "morning://channels/chA/contacts/c1" } });

    let activeCount = 0;
    let peakCount = 0;
    const resolvers: Array<() => void> = [];
    get.mockImplementation((() => {
      activeCount++;
      peakCount = Math.max(peakCount, activeCount);
      return new Promise((resolve) => {
        resolvers.push(() => {
          activeCount--;
          resolve(ok({ ok: true }));
        });
      });
    }) as never);

    for (let i = 0; i < 40; i++) {
      port1.postMessage({ id: `burst-${i}`, op: "api.get", path: "" });
    }
    await waitFor(() => expect(resolvers.length).toBe(MAX_BRIDGE_CONCURRENT));
    expect(peakCount).toBe(MAX_BRIDGE_CONCURRENT);
    while (resolvers.length > 0 || messages.filter((m) => m.id?.startsWith("burst-")).length < 40) {
      const next = resolvers.shift();
      if (next) next();
      await act(async () => {
        await Promise.resolve();
      });
    }
    const burstReplies = messages.filter((m) => m.id?.startsWith("burst-"));
    expect(burstReplies).toHaveLength(40);
    expect(burstReplies.every((r) => !r.error)).toBe(true);
    expect(peakCount).toBe(MAX_BRIDGE_CONCURRENT);

    const kvDenied = await sendAndWait({ id: "op-kv403", op: "kv.set", key: "k", value: "v", expectedRevision: 0 });
    expect(kvDenied).toMatchObject({ status: 403 });
    expect(put).toHaveBeenCalledWith(
      "/api/v1/views/kv",
      expect.objectContaining({
        body: { scope: "channel:chA", key: "k", value: "v", expectedRevision: 0 },
        headers: { "X-Morning-View": "channel:chA" },
      }),
    );

    act(() => {
      for (const fn of streamListeners) {
        fn({ id: "evt-other", source: "/channels/chB", type: "message.created", time: "2026-12-03T10:00:00Z", data: { text: "secret" } });
        fn({ id: "evt-own", source: "/channels/chA", type: "message.created", time: "2026-12-03T10:00:01Z", data: { text: "hi" } });
      }
      for (const fn of resyncListeners) fn();
      for (const fn of gapListeners) {
        fn({ id: "gap-1", source: "/", type: EVENTS_GAP, time: "2026-12-03T10:00:02Z", data: { dropped: 5 } });
      }
    });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => {
      for (const fn of resyncListeners) fn();
    });
    await act(async () => {
      await Promise.resolve();
    });

    const forwardedEvents = messages.filter((m) => m.event === "channel.event").map((m) => m.value);
    expect(forwardedEvents).toEqual([
      { id: "evt-own", type: "message.created", time: "2026-12-03T10:00:01Z", data: { text: "hi" } },
      { id: "gap-1", type: "morning.resync", time: "2026-12-03T10:00:02Z", data: { reason: "gap", dropped: 5 } },
      { id: "", type: "morning.resync", data: { reason: "reconnect" } },
    ]);

    view.unmount();
    const pluginView = renderWithQuery(<Host target={{ kind: "plugin", name: "local.alpha", entryID: "main", sha: SHA_A }} />);
    const pluginFrame = (await pluginView.findByTitle("view-frame")) as HTMLIFrameElement;
    const pluginPorts = makePortPair();
    const pluginReplies: Array<{ id?: string; error?: string }> = [];
    pluginPorts.port1.onmessage = (event) => pluginReplies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: pluginFrame.contentWindow,
          ports: [pluginPorts.port2 as unknown as MessagePort],
        }),
      );
    });
    const callsBeforePluginOps = get.mock.calls.length + post.mock.calls.length;
    for (const [idx, opPayload] of [
      { id: "p-op1", op: "api.get", path: "/sessions" },
      { id: "p-op2", op: "api.post", path: "/messages", options: { body: {} } },
      { id: "p-op3", op: "entities.archive", input: { contactID: "c1" } },
      { id: "p-op4", op: "api.get", path: "/sessions", options: { package: "other", channelID: "ch_1" } },
      { id: "p-op5", op: "api.get", path: "/api/v1/me", options: { channelID: "ch_1" } },
    ].entries()) {
      pluginPorts.port1.postMessage(opPayload);
      await waitFor(() => expect(pluginReplies.some((r) => r.id === opPayload.id)).toBe(true));
      expect(pluginReplies.find((r) => r.id === opPayload.id)?.error, `op-${idx}`).toBeTruthy();
    }
    expect(get.mock.calls.length + post.mock.calls.length).toBe(callsBeforePluginOps);
  });

  it("AC-4 (B5 & B6): supports files.upload/cancel/save/drop, ui.copyText, ui.toast with channel prefix, ui.shortcut forwarding, and sanitizeViewHeader", async () => {
    expect(
      sanitizeViewHeader({
        title: "Room\u0007 A",
        crumbs: [{ id: "dir", label: "Contacts" }],
        badges: [
          { tone: "warning", icon: "cloud-off", label: "Backup" },
          { tone: "neutral", icon: "unknown-icon", label: "Info" },
        ],
        actions: [
          { id: "find", label: "Find", icon: "search", pressed: true, shortcut: "mod+f" },
          { id: "bad", label: "Bad", icon: "evil-svg" },
        ],
        subnav: true,
      }),
    ).toEqual({
      title: "Room A",
      crumbs: [{ id: "dir", label: "Contacts" }],
      badges: [
        { tone: "warning", icon: "cloud-off", label: "Backup" },
        { tone: "neutral", label: "Info" },
      ],
      actions: [{ id: "find", label: "Find", icon: "search", pressed: true, shortcut: "mod+f" }],
      subnav: true,
    });

    let resolveUpload!: (val: unknown) => void;
    let callCount = 0;
    vi.spyOn(client, "POST").mockImplementation(((endpoint: string) => {
      if (endpoint === "/api/v1/fileaction/upload") {
        callCount++;
        if (callCount === 1) {
          return Promise.resolve(ok({ ref: "media://file_1", mimeType: "image/png", size: 5 }));
        }
        return new Promise((resolve) => {
          resolveUpload = resolve;
        });
      }
      return Promise.resolve(ok({}));
    }) as never);
    const toastErrorSpy = vi.spyOn(toast, "error").mockImplementation(() => "");
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    const createObjectURL = vi.fn(() => "blob:download-1");
    const revokeObjectURL = vi.fn();
    Object.defineProperty(URL, "createObjectURL", { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: revokeObjectURL });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    const view = renderWithQuery(
      <Host
        target={{ kind: "channel", channelID: "ch_files", sha: SHA_A }}
        context={{ slot: "page", channelID: "ch_files", canWrite: true, isAdmin: true }}
        hostLabel="Discord"
      />,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const messages: Array<{ id?: string; event?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => messages.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });

    const sendAndWait = async (payload: Record<string, unknown>) => {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(messages.some((m) => m.id === id)).toBe(true));
      return messages.find((m) => m.id === id)!;
    };

    await sendAndWait({ id: "r1", op: "ready" });

    const up1 = await sendAndWait({
      id: "u1",
      op: "files.upload",
      blob: new Blob(["hello"], { type: "image/png" }),
      options: { name: "photo.png" },
    });
    expect(up1.value).toMatchObject({ name: "photo.png", size: 5 });
    await waitFor(() =>
      expect(messages).toContainEqual({
        type: "morning-plugin",
        event: "files.upload",
        value: expect.objectContaining({
          uploadID: (up1.value as { uploadID: string }).uploadID,
          origin: "upload",
          status: "ready",
          file: { ref: "media://file_1", name: "photo.png", mimeType: "image/png", size: 5 },
        }),
      }),
    );

    const up2 = await sendAndWait({
      id: "u2",
      op: "files.upload",
      blob: new Blob(["pending"], { type: "text/plain" }),
      options: { name: "slow.txt" },
    });
    const up2ID = (up2.value as { uploadID: string }).uploadID;
    await sendAndWait({ id: "u2-cancel", op: "files.cancel", uploadID: up2ID });
    expect(messages).toContainEqual({
      type: "morning-plugin",
      event: "files.upload",
      value: expect.objectContaining({ uploadID: up2ID, origin: "upload", status: "canceled" }),
    });
    resolveUpload?.(ok({ ref: "media://ignored" }));

    iframe.tabIndex = 0;
    iframe.focus();
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { isActive: true, hasBeenActive: true },
    });
    const saveReply = await sendAndWait({
      id: "s1",
      op: "files.save",
      options: { blob: new Blob(["pdf"], { type: "application/pdf" }), name: "../report.pdf" },
    });
    expect(saveReply.error).toBeUndefined();
    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(clickSpy).toHaveBeenCalledTimes(1);

    vi.spyOn(client, "GET").mockResolvedValue({
      data: new Blob(["media-bytes"], { type: "image/jpeg" }),
      response: new Response(null, { status: 200 }),
    } as never);
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { isActive: false, hasBeenActive: false },
    });
    const saveRefPromise = sendAndWait({
      id: "s2",
      op: "files.save",
      options: { ref: "media://file_ref_1", name: "photo.jpg" },
    });
    await waitFor(() => expect(toast.getToasts().length).toBeGreaterThan(0));
    const pendingToast = toast.getToasts().at(-1) as { action?: { onClick?: (e: unknown) => void } } | undefined;
    pendingToast?.action?.onClick?.({});
    const saveRefReply = await saveRefPromise;
    expect(saveRefReply.error).toBeUndefined();
    expect(createObjectURL).toHaveBeenCalledTimes(2);

    vi.spyOn(iframe, "getBoundingClientRect").mockReturnValue({
      left: 100,
      top: 50,
      right: 500,
      bottom: 450,
      width: 400,
      height: 400,
      x: 100,
      y: 50,
      toJSON: () => ({}),
    } as DOMRect);
    const fakeResponse = {
      status: 200,
      statusText: "OK",
      headers: { "content-type": "application/json" },
      body: btoa(JSON.stringify({ code: "ok", data: { ref: "media://drop_1", mimeType: "application/pdf", size: 1024 } })),
    };
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      request: vi.fn(),
      stream: vi.fn(),
      events: vi.fn(),
      chooseFiles: vi.fn().mockResolvedValue({ files: [{ handle: "h_choose", name: "picked.pdf", size: 1024 }] }),
      uploadFile: vi.fn().mockImplementation(async (_handle: string, ch: { push: (f: unknown) => void }) => {
        ch.push({ progress: 512, total: 1024 });
        ch.push({ progress: 1024, total: 1024, response: fakeResponse });
      }),
      channel: () => {
        const frames: unknown[] = [];
        let closed = false;
        let wake: (() => void) | null = null;
        return {
          push(frame: unknown) {
            frames.push(frame);
            wake?.();
            wake = null;
          },
          close() {
            closed = true;
            wake?.();
            wake = null;
          },
          [Symbol.asyncIterator]() {
            return {
              async next() {
                while (frames.length === 0 && !closed) {
                  await new Promise<void>((resolve) => {
                    wake = resolve;
                  });
                }
                if (frames.length > 0) return { done: false, value: frames.shift() };
                return { done: true, value: undefined };
              },
            };
          },
        };
      },
    } as unknown as NonNullable<Window["morningBridge"]>;

    const chooseReply = await sendAndWait({ id: "ch1", op: "files.choose", options: { multiple: true } });
    expect(chooseReply.value).toEqual([expect.objectContaining({ name: "picked.pdf", size: 1024 })]);
    await waitFor(() =>
      expect(messages).toContainEqual({
        type: "morning-plugin",
        event: "files.upload",
        value: expect.objectContaining({
          name: "picked.pdf",
          origin: "choose",
          status: "ready",
          file: expect.objectContaining({ ref: "media://drop_1" }),
        }),
      }),
    );

    act(() => {
      window.dispatchEvent(
        new CustomEvent("morning:file-drop-handles", {
          detail: { x: 20, y: 20, files: [{ handle: "h_out", name: "outside.pdf", size: 100 }] },
        }),
      );
      window.dispatchEvent(
        new CustomEvent("morning:file-drop-handles", {
          detail: { x: 200, y: 200, files: [{ handle: "h_in", name: "dropped.pdf", size: 1024 }] },
        }),
      );
    });
    await waitFor(() =>
      expect(messages).toContainEqual({
        type: "morning-plugin",
        event: "files.upload",
        value: expect.objectContaining({ name: "dropped.pdf", origin: "drop", status: "ready" }),
      }),
    );
    expect(messages.some((m) => (m.value as { name?: string } | undefined)?.name === "outside.pdf")).toBe(false);
    delete window.morningBridge;

    const copyReply = await sendAndWait({ id: "c1", op: "ui.copyText", text: "copied text" });
    expect(copyReply.error).toBeUndefined();
    expect(writeText).toHaveBeenCalledWith("copied text");

    const toastReply = await sendAndWait({
      id: "t1",
      op: "ui.toast",
      toast: { kind: "error", message: "Action required" },
    });
    expect(toastReply.error).toBeUndefined();
    expect(toastErrorSpy).toHaveBeenCalledWith("Discord: Action required");

    const keyEvents: KeyboardEvent[] = [];
    const onKey = (e: KeyboardEvent) => keyEvents.push(e);
    window.addEventListener("keydown", onKey);
    const originalPlatform = Object.getOwnPropertyDescriptor(window.navigator, "platform");
    const originalUAData = Object.getOwnPropertyDescriptor(window.navigator, "userAgentData");
    const setPlatform = (platform: string) => {
      Object.defineProperty(window.navigator, "userAgentData", { configurable: true, value: undefined });
      Object.defineProperty(window.navigator, "platform", { configurable: true, value: platform });
    };
    try {
      setPlatform("Win32");
      await sendAndWait({ id: "k1", op: "ui.shortcut", shortcut: "mod+k" });
      await sendAndWait({ id: "k2", op: "ui.shortcut", shortcut: "mod+\\" });
      await sendAndWait({ id: "k3", op: "ui.shortcut", shortcut: "mod+shift+\\" });
      expect(keyEvents.map((e) => [e.key, e.metaKey, e.ctrlKey, e.shiftKey])).toEqual([
        ["k", false, true, false],
        ["\\", false, true, false],
        ["\\", false, true, true],
      ]);

      keyEvents.length = 0;
      setPlatform("MacIntel");
      await sendAndWait({ id: "k1m", op: "ui.shortcut", shortcut: "mod+k" });
      await sendAndWait({ id: "k2m", op: "ui.shortcut", shortcut: "mod+\\" });
      await sendAndWait({ id: "k3m", op: "ui.shortcut", shortcut: "mod+shift+\\" });
      expect(keyEvents.map((e) => [e.key, e.metaKey, e.ctrlKey, e.shiftKey])).toEqual([
        ["k", true, false, false],
        ["\\", true, false, false],
        ["\\", true, false, true],
      ]);

      const badKey = await sendAndWait({ id: "k4", op: "ui.shortcut", shortcut: "mod+w" });
      expect(badKey.error).toBeTruthy();
    } finally {
      if (originalPlatform) Object.defineProperty(window.navigator, "platform", originalPlatform);
      else delete (window.navigator as unknown as Record<string, unknown>).platform;
      if (originalUAData) Object.defineProperty(window.navigator, "userAgentData", originalUAData);
      else delete (window.navigator as unknown as Record<string, unknown>).userAgentData;
      window.removeEventListener("keydown", onKey);
    }
  });

  it("closes a plugin view on 404 from plugin call but keeps Channel views open on sub-resource 404", async () => {
    vi.spyOn(client, "POST").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/views/plugin/{name}/call") {
        return {
          error: { code: "common.not_found", message: "Plugin not found" },
          response: new Response(null, { status: 404 }),
        };
      }
      return ok({});
    }) as never);

    const pluginView = renderWithQuery(
      <Host target={{ kind: "plugin", name: "local.gone", entryID: "main", sha: SHA_A }} />,
    );
    const pluginFrame = (await pluginView.findByTitle("view-frame")) as HTMLIFrameElement;
    const pluginChannel = new MessageChannel();
    const pluginReplies: Array<{ id?: string; error?: string; status?: number }> = [];
    pluginChannel.port1.onmessage = (event) => {
      pluginReplies.push(event.data as { id?: string; error?: string; status?: number });
    };
    pluginChannel.port1.start();
    const sendPlugin = (payload: Record<string, unknown>) =>
      new Promise<{ id?: string; error?: string; status?: number }>((resolve) => {
        const before = pluginReplies.length;
        pluginChannel.port1.postMessage(payload);
        const poll = () => {
          const hit = pluginReplies.slice(before).find((m) => m.id === payload.id);
          if (hit) resolve(hit);
          else setTimeout(poll, 5);
        };
        poll();
      });

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: pluginFrame.contentWindow,
          ports: [pluginChannel.port2],
        }),
      );
    });
    await sendPlugin({ id: "r1", op: "ready" });
    await waitFor(() => expect(pluginView.getByTestId("view-status").textContent).toBe("ready"));

    const callReply = await sendPlugin({ id: "c1", op: "call", name: "echo", args: {} });
    expect(callReply.status).toBe(404);
    await waitFor(() => {
      expect(pluginView.getByTestId("view-status").textContent).toBe("error");
      expect(pluginView.queryByTitle("view-frame")).toBeNull();
    });
    pluginChannel.port1.close();
    pluginView.unmount();

    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});
    vi.spyOn(client, "GET").mockResolvedValue({
      error: { code: "common.not_found", message: "Contact not found" },
      response: new Response(null, { status: 404 }),
    } as never);

    const channelView = renderWithQuery(
      <Host target={{ kind: "channel", channelID: "ch_1", sha: SHA_A }} />,
    );
    const channelFrame = (await channelView.findByTitle("view-frame")) as HTMLIFrameElement;
    const channelPort = new MessageChannel();
    const channelReplies: Array<{ id?: string; error?: string; status?: number }> = [];
    channelPort.port1.onmessage = (event) => {
      channelReplies.push(event.data as { id?: string; error?: string; status?: number });
    };
    channelPort.port1.start();
    const sendChannel = (payload: Record<string, unknown>) =>
      new Promise<{ id?: string; error?: string; status?: number }>((resolve) => {
        const before = channelReplies.length;
        channelPort.port1.postMessage(payload);
        const poll = () => {
          const hit = channelReplies.slice(before).find((m) => m.id === payload.id);
          if (hit) resolve(hit);
          else setTimeout(poll, 5);
        };
        poll();
      });

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: channelFrame.contentWindow,
          ports: [channelPort.port2],
        }),
      );
    });
    await sendChannel({ id: "r2", op: "ready" });
    await waitFor(() => expect(channelView.getByTestId("view-status").textContent).toBe("ready"));

    const missingContact = await sendChannel({
      id: "g1",
      op: "api.get",
      path: "/contacts/{contactID}",
      options: { path: { contactID: "missing_1" } },
    });
    expect(missingContact.status).toBe(404);
    expect(channelView.getByTestId("view-status").textContent).toBe("ready");
    expect(channelView.getByTitle("view-frame")).toBe(channelFrame);
    channelPort.port1.close();
  });

  it("B5: forwards Channel upstream 401 with data.errorCode without closing iframe, while Morning 401 still fails closed", async () => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});

    vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels/{channelID}/sessions") {
        return {
          error: {
            code: "common.unauthenticated",
            message: "License required",
            data: { errorCode: "license.not_authorized", hint: "Activate license" },
          },
          response: new Response(null, { status: 401 }),
        };
      }
      return {
        error: { code: "common.unauthenticated", message: "Authentication is required" },
        response: new Response(null, { status: 401 }),
      };
    }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/views/channel/{channelID}/call") {
        return {
          error: {
            code: "common.unauthenticated",
            message: "Upstream token expired",
            data: { errorCode: "license.not_authorized" },
          },
          response: new Response(null, { status: 401 }),
        };
      }
      return {
        error: { code: "common.unauthenticated", message: "Authentication is required" },
        response: new Response(null, { status: 401 }),
      };
    }) as never);

    const channelView = renderWithQuery(
      <Host target={{ kind: "channel", channelID: "ch_auth", sha: SHA_A }} />,
    );
    const channelFrame = (await channelView.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; error?: string; status?: number; code?: string; data?: unknown }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: channelFrame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    const sendAndWait = async (payload: Record<string, unknown>) => {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(replies.some((r) => r.id === id)).toBe(true));
      return replies.find((r) => r.id === id)!;
    };

    await sendAndWait({ id: "r1", op: "ready" });
    await waitFor(() => expect(channelView.getByTestId("view-status").textContent).toBe("ready"));

    const upstreamGet401 = await sendAndWait({ id: "g401", op: "api.get", path: "/sessions" });
    expect(upstreamGet401).toMatchObject({
      id: "g401",
      status: 401,
      code: "license.not_authorized",
      data: { errorCode: "license.not_authorized", hint: "Activate license" },
    });
    expect(channelView.getByTestId("view-status").textContent).toBe("ready");
    expect(channelView.getByTitle("view-frame")).toBe(channelFrame);

    const upstreamCall401 = await sendAndWait({ id: "c401", op: "call", name: "license.status", args: {} });
    expect(upstreamCall401).toMatchObject({
      id: "c401",
      status: 401,
      code: "license.not_authorized",
      data: { errorCode: "license.not_authorized" },
    });
    expect(channelView.getByTestId("view-status").textContent).toBe("ready");
    expect(channelView.getByTitle("view-frame")).toBe(channelFrame);

    const morning401 = await sendAndWait({ id: "m401", op: "api.get", path: "/contacts" });
    expect(morning401).toMatchObject({ id: "m401", status: 401, code: "common.unauthenticated" });
    await waitFor(() => {
      expect(channelView.getByTestId("view-status").textContent).toBe("error");
      expect(channelView.queryByTitle("view-frame")).toBeNull();
    });
    channelView.unmount();

    const pluginView = renderWithQuery(<Host target={{ kind: "plugin", name: "local.alpha", entryID: "main", sha: SHA_A }} />);
    const pluginFrame = (await pluginView.findByTitle("view-frame")) as HTMLIFrameElement;
    const pluginPorts = makePortPair();
    const pluginReplies: Array<{ id?: string; status?: number }> = [];
    pluginPorts.port1.onmessage = (event) => pluginReplies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: pluginFrame.contentWindow,
          ports: [pluginPorts.port2 as unknown as MessagePort],
        }),
      );
    });
    pluginPorts.port1.postMessage({ id: "pr1", op: "ready" });
    await waitFor(() => expect(pluginView.getByTestId("view-status").textContent).toBe("ready"));
    pluginPorts.port1.postMessage({ id: "pc401", op: "call", name: "status", args: {} });
    await waitFor(() => {
      expect(pluginView.getByTestId("view-status").textContent).toBe("error");
      expect(pluginView.queryByTitle("view-frame")).toBeNull();
    });
    expect(isChannelUpstreamAuthErrorData({ errorCode: "license.not_authorized" })).toBe(true);
    expect(isChannelUpstreamAuthErrorData({ errorCode: "" })).toBe(false);
    expect(isChannelUpstreamAuthErrorData({ code: "common.unauthenticated" })).toBe(false);
    expect(isChannelUpstreamAuthErrorData(null)).toBe(false);

    const unauthSpy = vi.fn();
    const offUnauth = onUnauthorized(unauthSpy);
    const fakeFetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/channels/ch_upstream/")) {
        return new Response(
          JSON.stringify({ code: "common.unauthenticated", message: "License required", data: { errorCode: "license.not_authorized" } }),
          { status: 401, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(
        JSON.stringify({ code: "common.unauthenticated", message: "Authentication is required" }),
        { status: 401, headers: { "Content-Type": "application/json" } },
      );
    });
    try {
      vi.restoreAllMocks();
      await client.GET("/api/v1/channels/{channelID}/sessions", {
        params: { path: { channelID: "ch_upstream" } },
        baseUrl: "http://localhost",
        fetch: fakeFetch,
      });
      expect(unauthSpy).not.toHaveBeenCalled();

      await client.GET("/api/v1/me", { baseUrl: "http://localhost", fetch: fakeFetch });
      expect(unauthSpy).toHaveBeenCalledTimes(1);
    } finally {
      offUnauth();
    }
  });

  it("B2/B4: ignores route, toast, shortcut, subnav, mod+f, and file drops while hidden, and rejects removed resize op", async () => {
    vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
    vi.spyOn(events, "onResync").mockImplementation(() => () => {});
    vi.spyOn(events, "onGap").mockImplementation(() => () => {});
    const toastInfoSpy = vi.spyOn(toast, "info").mockImplementation(() => "");
    const onHeaderChange = vi.fn();
    const onSubnavOpenChange = vi.fn();

    const view = renderWithQuery(
      <Host
        target={{ kind: "channel", channelID: "ch_bg", sha: SHA_A }}
        context={{ slot: "page", channelID: "ch_bg", canWrite: true, isAdmin: true }}
        visible
        onHeaderChange={onHeaderChange}
        onSubnavOpenChange={onSubnavOpenChange}
      />,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    vi.spyOn(iframe, "getBoundingClientRect").mockReturnValue({
      left: 0,
      top: 0,
      right: 400,
      bottom: 400,
      width: 400,
      height: 400,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    } as DOMRect);
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; event?: string; error?: string; value?: unknown }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    const sendAndWait = async (payload: Record<string, unknown>) => {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(replies.some((r) => r.id === id)).toBe(true));
      return replies.find((r) => r.id === id)!;
    };

    await sendAndWait({ id: "r1", op: "ready" });
    await sendAndWait({
      id: "h1",
      op: "ui.setHeader",
      header: { title: "Visible", actions: [{ id: "find", label: "Find", icon: "search", shortcut: "mod+f" }] },
    });
    const resizeReply = await sendAndWait({ id: "rs1", op: "resize", height: 420 });
    expect(resizeReply.error).toBeTruthy();

    onHeaderChange.mockClear();
    view.rerenderWithQuery(
      <Host
        target={{ kind: "channel", channelID: "ch_bg", sha: SHA_A }}
        context={{ slot: "page", channelID: "ch_bg", canWrite: true, isAdmin: true }}
        visible={false}
        onHeaderChange={onHeaderChange}
        onSubnavOpenChange={onSubnavOpenChange}
      />,
    );

    const keyEvents: KeyboardEvent[] = [];
    const onKey = (e: KeyboardEvent) => keyEvents.push(e);
    window.addEventListener("keydown", onKey);
    try {
      await sendAndWait({ id: "bg-route", op: "ui.setRoute", route: { sessionID: "s_hijack" } });
      await sendAndWait({ id: "bg-toast", op: "ui.toast", toast: { kind: "info", message: "Hidden toast" } });
      await sendAndWait({ id: "bg-shortcut", op: "ui.shortcut", shortcut: "mod+k" });
      await sendAndWait({ id: "bg-subnav", op: "ui.setSubnavOpen", open: true });
      await sendAndWait({ id: "bg-header", op: "ui.setHeader", header: { title: "Background Title" } });

      expect(mockNavigate).not.toHaveBeenCalled();
      expect(toastInfoSpy).not.toHaveBeenCalled();
      expect(keyEvents).toHaveLength(0);
      expect(onSubnavOpenChange).not.toHaveBeenCalled();
      expect(onHeaderChange).not.toHaveBeenCalled();

      const beforeModF = replies.filter((r) => r.event === "ui.action").length;
      act(() => {
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }));
      });
      expect(replies.filter((r) => r.event === "ui.action").length).toBe(beforeModF);

      const beforeDrop = replies.filter((r) => r.event === "files.upload").length;
      act(() => {
        window.dispatchEvent(
          new CustomEvent("morning:file-drop-handles", {
            detail: { x: 100, y: 100, files: [{ handle: "h_bg", name: "bg.pdf", size: 100 }] },
          }),
        );
      });
      expect(replies.filter((r) => r.event === "files.upload").length).toBe(beforeDrop);
    } finally {
      window.removeEventListener("keydown", onKey);
    }
  });
  it("Phase 1b: unlocks unified Channel API with X-Morning-View, B5 401, capabilities, fast-lane UI ops, and plugin onEvent", async () => {
    const streamListeners: Array<(e: { id: string; source: string; type: string; time?: string; data: unknown }) => void> = [];
    const resyncListeners: Array<() => void> = [];
    const gapListeners: Array<(e: { id: string; source: string; type: string; time?: string; data: unknown }) => void> = [];
    vi.spyOn(events, "subscribe").mockImplementation((onEvent) => {
      streamListeners.push(onEvent);
      return () => {};
    });
    vi.spyOn(events, "onResync").mockImplementation((onResync) => {
      resyncListeners.push(onResync);
      return () => {};
    });
    vi.spyOn(events, "onGap").mockImplementation((onGap) => {
      gapListeners.push(onGap);
      return () => {};
    });

    const pendingCallResolvers: Array<() => void> = [];
    const get = vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/channels/{channelID}/sessions") {
        return ok({ items: [{ id: "s1" }] }, { "X-Morning-Source": "backup" });
      }
      if (endpoint === "/api/v1/channels/{channelID}/contacts") {
        return {
          error: { message: "License required", data: { errorCode: "license.not_authorized" } },
          response: new Response(null, { status: 401 }),
        };
      }
      if (endpoint === "/api/v1/views/channel/{channelID}/file") {
        return { data: new Blob(["hello"], { type: "text/plain" }), response: new Response(null, { status: 200 }) };
      }
      return ok({});
    }) as never);
    const post = vi.spyOn(client, "POST").mockImplementation((async (endpoint: string) => {
      if (endpoint === "/api/v1/views/plugin/{name}/call") {
        await new Promise<void>((resolve) => pendingCallResolvers.push(resolve));
        return ok({ output: '{"done":true}' });
      }
      if (endpoint === "/api/v1/channels/{channelID}/messages") {
        return ok({ id: "m_1" });
      }
      return ok({});
    }) as never);

    const onHeaderChange = vi.fn();
    const onSubnavOpenChange = vi.fn();
    const view = renderWithQuery(
      <Host
        target={{ kind: "plugin", name: "local-unified", entryID: "main", sha: SHA_A, reference: "morning://plugins/local-unified/pages/main/node_1" }}
        allowSuggestions
        onHeaderChange={onHeaderChange}
        onSubnavOpenChange={onSubnavOpenChange}
      />,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const messages: Array<{ id?: string; event?: string; value?: unknown; error?: string; status?: number; code?: string; capabilities?: string[] }> = [];
    port1.onmessage = (event) => messages.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    const sendAndWait = async (payload: Record<string, unknown>) => {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(messages.some((m) => m.id === id)).toBe(true));
      return messages.find((m) => m.id === id)!;
    };

    const ready = await sendAndWait({ id: "r1", op: "ready" });
    const readyPayload = ready.value as { capabilities?: string[] };
    expect(readyPayload.capabilities).toEqual(
      expect.arrayContaining(["api.channel", "call", "events", "files.get", "files.choose", "files.upload", "files.save", "kv", "publishContext", "ui.setHeader", "ui.setRoute", "ui.setSubnavOpen", "ui.toast", "ui.copyText"]),
    );
    expect(readyPayload.capabilities).not.toContain("entities.archive");

    const sessions = await sendAndWait({ id: "g1", op: "api.get", path: "/sessions", options: { channelID: "ch_7" } });
    expect(sessions.value).toEqual({ data: { items: [{ id: "s1" }] }, source: "backup" });
    expect(get).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/sessions",
      expect.objectContaining({
        params: { path: { channelID: "ch_7" } },
        headers: { "X-Morning-View": "plugin:local-unified" },
      }),
    );

    const upstream401 = await sendAndWait({ id: "g2", op: "api.get", path: "/contacts", options: { channelID: "ch_7" } });
    expect(upstream401).toMatchObject({ status: 401, code: "license.not_authorized" });
    expect(view.getByTestId("view-status").textContent).toBe("ready");

    const confirmCleanup = setPluginActionConfirmHandler(async () => true);
    let sent: Record<string, unknown>;
    try {
      sent = await sendAndWait({
        id: "p1",
        op: "api.post",
        path: "/messages",
        options: { channelID: "ch_7", body: { sessionID: "s1", content: "hi", stream: true } },
      });
    } finally {
      confirmCleanup();
    }
    expect(sent.value).toEqual({ data: { id: "m_1" } });
    expect(post).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/messages",
      expect.objectContaining({
        params: { path: { channelID: "ch_7" } },
        body: { sessionID: "s1", content: "hi", stream: false },
        headers: { "X-Morning-View": "plugin:local-unified" },
      }),
    );

    const rejectedArchive = await sendAndWait({ id: "a1", op: "entities.archive", input: { channelID: "ch_7", contactID: "c_1" } });
    expect(rejectedArchive.error).toBeTruthy();

    const fileRes = await sendAndWait({ id: "f1", op: "files.get", ref: "media://file_1", options: { channelID: "ch_7" } });
    expect(fileRes.error).toBeUndefined();
    expect(get).toHaveBeenCalledWith("/api/v1/views/channel/{channelID}/file", {
      params: { path: { channelID: "ch_7" }, query: { ref: "media://file_1" } },
      headers: { "X-Morning-View": "plugin:local-unified" },
      parseAs: "blob",
    });

    for (let i = 0; i < MAX_BRIDGE_CONCURRENT; i += 1) {
      port1.postMessage({ id: `slow-${i}`, op: "call", name: "slow_op", args: {} });
    }
    await waitFor(() => expect(pendingCallResolvers.length).toBe(MAX_BRIDGE_CONCURRENT));

    const fastHeader = await sendAndWait({
      id: "fast-hdr",
      op: "ui.setHeader",
      header: { title: "Daemon", crumbs: [{ id: "logs", label: "Logs" }], actions: [{ id: "ref", label: "Refresh", icon: "refresh" }] },
    });
    expect(fastHeader.error).toBeUndefined();
    expect(onHeaderChange).toHaveBeenLastCalledWith({
      title: "Daemon",
      crumbs: [{ id: "logs", label: "Logs" }],
      actions: [{ id: "ref", label: "Refresh", icon: "refresh" }],
    });

    const fastSubnav = await sendAndWait({ id: "fast-sub", op: "ui.setSubnavOpen", open: true });
    expect(fastSubnav.error).toBeUndefined();
    expect(onSubnavOpenChange).toHaveBeenCalledWith(true);

    const fastRoute = await sendAndWait({ id: "fast-route", op: "ui.setRoute", route: { view: "logs" }, options: { replace: true } });
    expect(fastRoute.error).toBeUndefined();
    expect(mockNavigate).toHaveBeenCalledWith({
      to: "/plugins/$pluginName/$pageID",
      params: { pluginName: "local-unified", pageID: "main" },
      search: { reference: "morning://plugins/local-unified/pages/main/node_1", session: undefined, message: undefined, at: undefined, view: "logs" },
      replace: true,
    });

    while (pendingCallResolvers.length > 0) {
      pendingCallResolvers.shift()!();
    }
    await waitFor(() => expect(messages.filter((m) => m.id?.startsWith("slow-")).length).toBe(MAX_BRIDGE_CONCURRENT));

    act(() => {
      for (const fn of streamListeners) {
        fn({ id: "e1", source: "/plugins/other-pkg", type: "plugin.view_event", time: "2026-12-05T01:00:00Z", data: { plugin: "other-pkg", event: "status", data: { secret: true } } });
        fn({ id: "e2", source: "/plugins/local-unified", type: "plugin.view_event", time: "2026-12-05T01:00:01Z", data: { plugin: "local-unified", event: "daemon.ready", data: { port: 9000 } } });
        fn({ id: "e3", source: "/plugins/other-pkg", type: "plugin.config_changed", time: "2026-12-05T01:00:02Z", data: { name: "other-pkg" } });
        fn({ id: "e4", source: "/plugins/local-unified", type: "plugin.config_changed", time: "2026-12-05T01:00:03Z", data: { name: "local-unified" } });
        fn({ id: "e5", source: "/plugins/other-pkg", type: "view.kv_changed", time: "2026-12-05T01:00:04Z", data: { scope: "plugin:other-pkg", key: "k", revision: 1 } });
        fn({ id: "e6", source: "/plugins/local-unified", type: "view.kv_changed", time: "2026-12-05T01:00:05Z", data: { scope: "plugin:local-unified", key: "tab", revision: 2, deleted: true } });
      }
      for (const fn of gapListeners) {
        fn({ id: "gap-p", source: "/", type: EVENTS_GAP, time: "2026-12-05T01:00:06Z", data: { dropped: 3 } });
      }
    });
    act(() => {
      for (const fn of resyncListeners) fn();
    });
    await waitFor(() => expect(messages.filter((m) => m.event === "channel.event")).toHaveLength(5));

    const delivered = messages.filter((m) => m.event === "channel.event").map((m) => m.value);
    expect(delivered).toEqual([
      { id: "e2", type: "plugin.daemon.ready", time: "2026-12-05T01:00:01Z", data: { port: 9000 } },
      { id: "e4", type: "morning.config.changed", time: "2026-12-05T01:00:03Z", data: {} },
      { id: "e6", type: "morning.kv.changed", time: "2026-12-05T01:00:05Z", data: { key: "tab", revision: 2, deleted: true } },
      { id: "gap-p", type: "morning.resync", time: "2026-12-05T01:00:06Z", data: { reason: "gap", dropped: 3 } },
      { id: "", type: "morning.resync", data: { reason: "reconnect" } },
    ]);

    get.mockClear();
    post.mockClear();
    for (const [idx, badID] of ["../plugins", "ch1/../../plugins", "ch1\\bad", "ch 1", "ch1\n"].entries()) {
      const badGet = await sendAndWait({
        id: `bad-ch-get-${idx}`,
        op: "api.get",
        path: "/sessions",
        options: { channelID: badID },
      });
      expect(badGet.error).toMatch(/Invalid parameter: channelID/);
      const badPost = await sendAndWait({
        id: `bad-ch-post-${idx}`,
        op: "api.post",
        path: "/sync",
        options: { channelID: badID },
      });
      expect(badPost.error).toMatch(/Invalid parameter: channelID/);
      const badFile = await sendAndWait({
        id: `bad-ch-file-${idx}`,
        op: "files.get",
        ref: "media://f1",
        options: { channelID: badID },
      });
      expect(badFile.error).toMatch(/Invalid parameter: channelID/);
    }
    expect(get).not.toHaveBeenCalled();
    expect(post).not.toHaveBeenCalled();
  });
});

function propertyKeyName(name: ts.PropertyName): string | undefined {
  if (ts.isIdentifier(name) || ts.isStringLiteralLike(name)) return name.text;
  return undefined;
}

function walkAST(node: ts.Node, visit: (current: ts.Node) => void): void {
  visit(node);
  ts.forEachChild(node, (child) => walkAST(child, visit));
}

function isMessageEventAccess(expr: ts.Expression): boolean {
  return (
    ts.isPropertyAccessExpression(expr) &&
    ts.isIdentifier(expr.expression) &&
    expr.expression.text === "message" &&
    expr.name.text === "event"
  );
}

describe("bridge-protocol-parity", () => {
  const dir = path.dirname(fileURLToPath(import.meta.url));
  const bridgePath = path.resolve(dir, "../../../internal/base/pluginview/bridge.js");
  const validatorsPath = path.resolve(dir, "./view-bridge/validators.ts");
  const hostSourcePaths = [
    path.resolve(dir, "./plugin-session.ts"),
    path.resolve(dir, "./view-bridge/session.ts"),
    path.resolve(dir, "./view-bridge/types.ts"),
    path.resolve(dir, "./view-bridge/validators.ts"),
    path.resolve(dir, "./view-bridge/ops/http.ts"),
    path.resolve(dir, "./view-bridge/ops/files.ts"),
    path.resolve(dir, "./view-bridge/ops/ui.ts"),
    path.resolve(dir, "./view-bridge/ops/index.ts"),
  ];

  it("matches every send/post({op}) literal in bridge.js against the 6 PRIMITIVE_OPS bidirectionally", () => {
    const bridgeSource = fs.readFileSync(bridgePath, "utf8");
    const validatorsSource = fs.readFileSync(validatorsPath, "utf8");
    const bridgeAst = ts.createSourceFile("bridge.js", bridgeSource, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
    const hostAst = ts.createSourceFile("validators.ts", validatorsSource, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);

    const bridgeOps = new Set<string>();
    walkAST(bridgeAst, (node) => {
      if (
        !ts.isCallExpression(node) ||
        !ts.isIdentifier(node.expression) ||
        (node.expression.text !== "send" && node.expression.text !== "post")
      ) {
        return;
      }
      for (const arg of node.arguments) {
        walkAST(arg, (inner) => {
          if (!ts.isObjectLiteralExpression(inner)) return;
          for (const prop of inner.properties) {
            if (!ts.isPropertyAssignment(prop) || propertyKeyName(prop.name) !== "op") continue;
            expect(ts.isStringLiteralLike(prop.initializer)).toBe(true);
            if (ts.isStringLiteralLike(prop.initializer)) {
              bridgeOps.add(prop.initializer.text);
            }
          }
        });
      }
    });

    const hostOps = new Set<string>();
    let foundPrimitives = false;
    walkAST(hostAst, (node) => {
      if (
        !ts.isVariableDeclaration(node) ||
        !ts.isIdentifier(node.name) ||
        node.name.text !== "PRIMITIVE_OPS" ||
        !node.initializer
      ) {
        return;
      }
      const expr = ts.isSatisfiesExpression(node.initializer)
        ? ts.isAsExpression(node.initializer.expression)
          ? node.initializer.expression.expression
          : node.initializer.expression
        : node.initializer;
      if (!ts.isObjectLiteralExpression(expr)) return;
      foundPrimitives = true;
      for (const prop of expr.properties) {
        if (!ts.isPropertyAssignment(prop)) continue;
        const key = propertyKeyName(prop.name);
        if (key) hostOps.add(key);
      }
    });

    expect(foundPrimitives).toBe(true);
    expect([...bridgeOps].sort()).toEqual([...hostOps].sort());
    expect(bridgeOps.size).toBe(6);
  });

  it("matches every host event literal in view-bridge against receive() handlers in bridge.js bidirectionally", () => {
    const bridgeSource = fs.readFileSync(bridgePath, "utf8");
    const bridgeAst = ts.createSourceFile("bridge.js", bridgeSource, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);

    const hostEvents = new Set<string>();
    for (const filePath of hostSourcePaths) {
      const source = fs.readFileSync(filePath, "utf8");
      const hostAst = ts.createSourceFile(path.basename(filePath), source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
      walkAST(hostAst, (node) => {
        if (!ts.isObjectLiteralExpression(node)) return;
        let isMorningPlugin = false;
        let eventProp: ts.PropertyAssignment | undefined;
        for (const prop of node.properties) {
          if (!ts.isPropertyAssignment(prop)) continue;
          const key = propertyKeyName(prop.name);
          if (key === "type" && ts.isStringLiteralLike(prop.initializer) && prop.initializer.text === "morning-plugin") {
            isMorningPlugin = true;
          } else if (key === "event") {
            eventProp = prop;
          }
        }
        if (!isMorningPlugin || !eventProp) return;
        expect(ts.isStringLiteralLike(eventProp.initializer)).toBe(true);
        if (ts.isStringLiteralLike(eventProp.initializer)) {
          hostEvents.add(eventProp.initializer.text);
        }
      });
    }

    const bridgeEvents = new Set<string>();
    let foundReceive = false;
    walkAST(bridgeAst, (node) => {
      if (!ts.isFunctionDeclaration(node) || node.name?.text !== "receive" || !node.body) return;
      foundReceive = true;
      walkAST(node.body, (inner) => {
        if (
          !ts.isBinaryExpression(inner) ||
          (inner.operatorToken.kind !== ts.SyntaxKind.EqualsEqualsEqualsToken &&
            inner.operatorToken.kind !== ts.SyntaxKind.EqualsEqualsToken)
        ) {
          return;
        }
        if (isMessageEventAccess(inner.left) && ts.isStringLiteralLike(inner.right)) {
          bridgeEvents.add(inner.right.text);
        } else if (isMessageEventAccess(inner.right) && ts.isStringLiteralLike(inner.left)) {
          bridgeEvents.add(inner.left.text);
        }
      });
    });

    expect(foundReceive).toBe(true);
    expect([...hostEvents].sort()).toEqual([...bridgeEvents].sort());
    expect(hostEvents.size).toBeGreaterThan(0);
  });
});

describe("Phase 1c ui.insertDraft, ui.openPage, contextRevision stale_context, and aside zone isolation", () => {
  it("supports ui.insertDraft, validates own-package ui.openPage, rejects stale contextRevision, and isolates aside shortcuts", async () => {
    const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ ok: true }) as never);
    const onInsertDraft = vi.fn();
    const shortcutSpy = vi.fn();
    window.addEventListener("keydown", shortcutSpy);
    try {
      const view = renderWithQuery(
        <Host
          target={{ kind: "plugin", name: "copilot", entryID: "aside", sha: SHA_A }}
          zone="aside"
          ownPageIDs={["dashboard", "settings"]}
          onInsertDraft={onInsertDraft}
          context={{
            slot: "channel.aside",
            channelID: "ch_1",
            channelType: "discord",
            sessionID: "ses_1",
            contextRevision: 3,
            isAdmin: true,
          }}
        />,
      );
      const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);
      act(() => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: iframe.contentWindow,
            ports: [port2 as unknown as MessagePort],
          }),
        );
      });
      const exchange = async (payload: Record<string, unknown>) => {
        const id = String(payload.id);
        port1.postMessage(payload);
        await waitFor(() => expect(replies.some((m) => m.id === id)).toBe(true));
        return replies.find((m) => m.id === id)!;
      };

      const ready = await exchange({ id: "r1", op: "ready" });
      const readyPayload = ready.value as { capabilities?: string[]; context?: PluginViewContext };
      expect(readyPayload.capabilities).toContain("ui.insertDraft");
      expect(readyPayload.capabilities).toContain("ui.openPage");
      expect(readyPayload.context?.contextRevision).toBe(3);

      const goodDraft = await exchange({
        id: "d1",
        op: "ui.insertDraft",
        text: "Draft reply",
        options: { channelID: "ch_1", sessionID: "ses_1", contextRevision: 3 },
      });
      expect(goodDraft.error).toBeUndefined();
      expect(onInsertDraft).toHaveBeenCalledWith("Draft reply", { channelID: "ch_1", sessionID: "ses_1" });

      const staleDraft = await exchange({
        id: "d2",
        op: "ui.insertDraft",
        text: "Stale draft",
        options: { channelID: "ch_1", sessionID: "ses_1", contextRevision: 2 },
      });
      expect(staleDraft.code).toBe("stale_context");
      expect(onInsertDraft).toHaveBeenCalledTimes(1);

      const stalePost = await exchange({
        id: "p1",
        op: "api.post",
        path: "/sync",
        options: { body: { refresh: true }, contextRevision: 1 },
      });
      expect(stalePost.code).toBe("stale_context");
      expect(post).not.toHaveBeenCalled();

      const staleRoute = await exchange({
        id: "rt1",
        op: "ui.setRoute",
        route: { view: "logs" },
        options: { contextRevision: 1 },
      });
      expect(staleRoute.code).toBe("stale_context");

      const badPage = await exchange({ id: "op1", op: "ui.openPage", pageID: "undeclared" });
      expect(badPage.error).toMatch(/Unknown plugin page/);

      const goodPage = await exchange({
        id: "op2",
        op: "ui.openPage",
        pageID: "dashboard",
        options: { reference: "morning://plugins/copilot/pages/dashboard/node_1" },
      });
      expect(goodPage.error).toBeUndefined();
      expect(mockNavigate).toHaveBeenCalledWith({
        to: "/plugins/$pluginName/$pageID",
        params: { pluginName: "copilot", pageID: "dashboard" },
        search: { reference: "morning://plugins/copilot/pages/dashboard/node_1" },
      });

      shortcutSpy.mockClear();
      const asideShortcut = await exchange({ id: "sc1", op: "ui.shortcut", shortcut: "mod+k" });
      expect(asideShortcut.error).toBeUndefined();
      expect(shortcutSpy).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener("keydown", shortcutSpy);
    }
  });

  it("freezes ?scheme= on LoadedViewInstance so toggling dark/light theme never reloads the iframe", async () => {
    document.documentElement.classList.add("dark");
    const target: ViewTarget = { kind: "channel", channelID: "ch_theme", sha: SHA_A };
    const view = renderWithQuery(<Host target={target} />);
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const initialSrc = `/api/v1/views/channel/ch_theme/${SHA_A}?scheme=dark`;
    expect(iframe.getAttribute("src")).toBe(initialSrc);
    const initialKey = view.getByTestId("view-frame-key").textContent;

    const { port1, port2 } = makePortPair();
    const received: Array<{ id?: string; event?: string; value?: Record<string, string> }> = [];
    port1.onmessage = (event) => received.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
    });
    await waitFor(() => expect(view.getByTestId("view-status").textContent).toBe("ready"));

    act(() => {
      document.documentElement.classList.remove("dark");
    });
    view.rerenderWithQuery(<Host target={{ ...target }} />);
    await waitFor(() => {
      expect(received.some((m) => m.event === "theme" && m.value?.colorScheme === "light")).toBe(true);
    });
    expect(view.getByTitle("view-frame")).toBe(iframe);
    expect(iframe.getAttribute("src")).toBe(initialSrc);
    expect(view.getByTestId("view-frame-key").textContent).toBe(initialKey);

    act(() => {
      view.getByText("reload-view").click();
    });
    expect(view.getByTitle("view-frame").getAttribute("src")).toBe(`/api/v1/views/channel/ch_theme/${SHA_A}?scheme=light`);
  });

  it("reveals Channel views immediately on ready unless ui.header is 'view', which waits for ui.setHeader or 800ms fallback", async () => {
    vi.useFakeTimers();

    const immediateView = renderWithQuery(<Host target={{ kind: "channel", channelID: "ch_fast", sha: SHA_A }} />);
    const immediateFrame = immediateView.getByTitle("view-frame") as HTMLIFrameElement;
    expect(immediateView.getByTestId("view-visual-ready").textContent).toBe("false");
    const pairFast = makePortPair();
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: immediateFrame.contentWindow,
          ports: [pairFast.port2 as unknown as MessagePort],
        }),
      );
      pairFast.port1.postMessage({ id: "r1", op: "ready" });
    });
    expect(immediateView.getByTestId("view-status").textContent).toBe("ready");
    expect(immediateView.getByTestId("view-visual-ready").textContent).toBe("true");
    immediateView.unmount();

    const onHeader = vi.fn();
    const headerView = renderWithQuery(
      <Host target={{ kind: "channel", channelID: "ch_hdr", sha: SHA_A, header: "view" }} onHeaderChange={onHeader} />,
    );
    const headerFrame = headerView.getByTitle("view-frame") as HTMLIFrameElement;
    const pairHdr = makePortPair();
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: headerFrame.contentWindow,
          ports: [pairHdr.port2 as unknown as MessagePort],
        }),
      );
      pairHdr.port1.postMessage({ id: "r1", op: "ready" });
    });
    expect(headerView.getByTestId("view-status").textContent).toBe("ready");
    expect(headerView.getByTestId("view-visual-ready").textContent).toBe("false");
    act(() => {
      pairHdr.port1.postMessage({ id: "h1", op: "ui.setHeader", header: { title: "Discord" } });
    });
    expect(headerView.getByTestId("view-visual-ready").textContent).toBe("true");
    expect(onHeader).toHaveBeenCalledWith({ title: "Discord" });
    headerView.unmount();

    const fallbackView = renderWithQuery(<Host target={{ kind: "channel", channelID: "ch_fb", sha: SHA_A, header: "view" }} />);
    const fallbackFrame = fallbackView.getByTitle("view-frame") as HTMLIFrameElement;
    const pairFb = makePortPair();
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: fallbackFrame.contentWindow,
          ports: [pairFb.port2 as unknown as MessagePort],
        }),
      );
      pairFb.port1.postMessage({ id: "r1", op: "ready" });
    });
    expect(fallbackView.getByTestId("view-visual-ready").textContent).toBe("false");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(799);
    });
    expect(fallbackView.getByTestId("view-visual-ready").textContent).toBe("false");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(fallbackView.getByTestId("view-visual-ready").textContent).toBe("true");
  });

  it("handles ui.setHeader and api.get bridge calls sent before DOMContentLoaded / ready cleanly", async () => {
    const get = vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [{ id: "ses_early" }] }) as never);
    const onHeaderChange = vi.fn();
    const view = renderWithQuery(
      <Host
        target={{ kind: "channel", channelID: "ch_early", sha: SHA_A, header: "view" }}
        onHeaderChange={onHeaderChange}
      />,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "early-hdr", op: "ui.setHeader", header: { title: "Early Header" } });
      port1.postMessage({ id: "early-get", op: "api.get", path: "/sessions" });
    });

    await waitFor(() => {
      expect(replies.some((r) => r.id === "early-hdr")).toBe(true);
      expect(replies.some((r) => r.id === "early-get")).toBe(true);
    });
    expect(replies.find((r) => r.id === "early-hdr")?.error).toBeUndefined();
    expect(replies.find((r) => r.id === "early-get")?.value).toEqual({ data: { items: [{ id: "ses_early" }] } });
    expect(onHeaderChange).toHaveBeenCalledWith({ title: "Early Header" });
    expect(get).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/sessions",
      expect.objectContaining({
        params: { path: { channelID: "ch_early" } },
        headers: { "X-Morning-View": "channel:ch_early" },
      }),
    );

    act(() => {
      port1.postMessage({ id: "r1", op: "ready" });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "r1")).toBe(true));
    expect(view.getByTestId("view-status").textContent).toBe("ready");
    expect(view.getByTestId("view-visual-ready").textContent).toBe("true");
  });

  it("bridge.js morning.files.url resolves valid refs via document.baseURI (not location.origin) and rejects traversal", () => {
    const bridgePath = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../internal/base/pluginview/bridge.js");
    const bridgeSource = fs.readFileSync(bridgePath, "utf8");

    const createBridge = (baseURI: string) => {
      const win: Record<string, unknown> = {};
      const ctx = vm.createContext({
        window: win,
        parent: { postMessage() {} },
        document: {
          baseURI,
          documentElement: {
            style: { setProperty() {} },
            dataset: {},
            classList: { toggle() {} },
            toggleAttribute() {},
          },
        },
        location: { origin: "null" },
        MessageChannel: class {
          port1 = { postMessage() {}, onmessage: null };
          port2 = {};
        },
        URL,
        TextEncoder,
        BigInt,
        console: { error() {} },
        addEventListener() {},
      });
      vm.runInContext(bridgeSource, ctx);
      return win.morning as { files: { url: (ref: string) => string; get: unknown; save: unknown; choose: unknown } };
    };

    const fileID = "file_0000000000e008000000000000";
    const mygoBridge = createBridge("mygo://localhost/api/v1/views/channel/ch_1/" + SHA_A + "?scheme=dark");
    expect(mygoBridge.files.url(`media://${fileID}`)).toBe(`mygo://localhost/files/${fileID}`);
    expect(mygoBridge.files.url(fileID)).toBe(`mygo://localhost/files/${fileID}`);
    expect(mygoBridge.files.url(`media://${fileID}.jpg/cover.jpg?w=180`)).toBe(
      `mygo://localhost/files/${fileID}.jpg/cover.jpg?w=180`,
    );
    expect(typeof mygoBridge.files.get).toBe("function");
    expect(typeof mygoBridge.files.save).toBe("function");
    expect(typeof mygoBridge.files.choose).toBe("function");

    const httpsBridge = createBridge("https://morning.example.com/api/v1/views/channel/ch_1/" + SHA_A);
    expect(httpsBridge.files.url(`media://${fileID}`)).toBe(`https://morning.example.com/files/${fileID}`);

    for (const bad of [
      "",
      "../etc/passwd",
      "/files/" + fileID,
      `media://${fileID}/../secret`,
      `media://${fileID}/a/b`,
      `media://${fileID}/%2e%2e`,
      `media://${fileID}/a%2fb`,
      "media://file_invalid",
      "file_invalid",
      "https://evil.example/a.png",
      "javascript:alert(1)",
      `media://${fileID}#frag`,
    ]) {
      expect(() => mygoBridge.files.url(bad)).toThrow(/Invalid file reference/);
    }
  });

  it("handles real Sonner Toaster 200ms action exit race without dropping or hanging subsequent files.save prompts", async () => {
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      writable: true,
      value: () => ({
        matches: false,
        media: "",
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
      }),
    });
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { isActive: false, hasBeenActive: false },
    });

    type DeferredSave = {
      resolve: (value: { name: string; path: string }) => void;
      reject: (reason?: unknown) => void;
    };
    const pendingSaves: DeferredSave[] = [];
    const saveChannelFile = vi.fn(
      () =>
        new Promise<{ name: string; path: string }>((resolve, reject) => {
          pendingSaves.push({ resolve, reject });
        }),
    );
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: (() => ({ close: vi.fn(), [Symbol.asyncIterator]: () => ({ next: () => new Promise(() => {}) }) })) as never,
      stream: vi.fn(async () => {}),
      events: vi.fn(async () => {}),
      request: vi.fn(),
      saveChannelFile,
    };

    const view = renderWithQuery(
      <>
        <Toaster />
        <Host target={{ kind: "channel", channelID: "ch_race", sha: SHA_A }} />
      </>,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;

    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });

    port1.postMessage({ id: "ready", op: "ready" });
    await waitFor(() => expect(replies.some((r) => r.id === "ready")).toBe(true));

    port1.postMessage({ id: "save-1", op: "files.save", options: { ref: "media://f1", name: "first.mp4" } });
    const firstToastText = await view.findByText(/first\.mp4/);
    const firstToastItem = firstToastText.closest("li")!;
    const firstToastID = toast.getToasts().find((t) => "title" in t && String(t.title).includes("first.mp4"))?.id;
    expect(firstToastID).toBeDefined();

    const firstButton = firstToastItem.querySelector("button[data-button]") as HTMLButtonElement;
    expect(firstButton).not.toBeNull();
    fireEvent.click(firstButton);
    expect(saveChannelFile).toHaveBeenCalledTimes(1);
    expect(replies.some((r) => r.id === "save-1")).toBe(false);

    port1.postMessage({ id: "save-2", op: "files.save", options: { ref: "media://f2", name: "second.mp4" } });
    await view.findByText(/second\.mp4/);
    const secondToastID = toast.getToasts().find((t) => "title" in t && String(t.title).includes("second.mp4"))?.id;
    expect(secondToastID).toBeDefined();
    expect(secondToastID).not.toBe(firstToastID);

    await new Promise((resolve) => setTimeout(resolve, 260));

    const survivingSecondText = view.getByText(/second\.mp4/);
    const secondToastItem = survivingSecondText.closest("li")!;
    const secondButton = secondToastItem.querySelector("button[data-button]") as HTMLButtonElement;
    expect(secondButton).not.toBeNull();
    fireEvent.click(secondButton);
    expect(saveChannelFile).toHaveBeenCalledTimes(2);
    expect(replies.some((r) => r.id === "save-1")).toBe(false);
    expect(replies.some((r) => r.id === "save-2")).toBe(false);

    act(() => {
      pendingSaves[0].resolve({ name: "first.mp4", path: "/tmp/Downloads/first.mp4" });
      pendingSaves[1].resolve({ name: "second.mp4", path: "/tmp/Downloads/second.mp4" });
    });
    await waitFor(() => {
      expect(replies.some((r) => r.id === "save-1")).toBe(true);
      expect(replies.some((r) => r.id === "save-2")).toBe(true);
    });
    expect(replies.find((r) => r.id === "save-1")).toMatchObject({ value: {}, error: undefined });
    expect(replies.find((r) => r.id === "save-2")).toMatchObject({ value: {}, error: undefined });

    vi.useFakeTimers();
    try {
      await act(async () => {
        port1.postMessage({ id: "save-3", op: "files.save", options: { ref: "media://f3", name: "third.mp4" } });
        await vi.advanceTimersByTimeAsync(10);
      });
      const thirdToastText = view.getByText(/third\.mp4/);
      const thirdButton = thirdToastText.closest("li")!.querySelector("button[data-button]") as HTMLButtonElement;
      fireEvent.click(thirdButton);
      expect(saveChannelFile).toHaveBeenCalledTimes(3);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(50);
        port1.postMessage({ id: "save-4", op: "files.save", options: { ref: "media://f4", name: "fourth.mp4" } });
        await vi.advanceTimersByTimeAsync(10);
      });
      expect(view.getByText(/fourth\.mp4/)).toBeTruthy();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(250);
      });
      expect(view.getByText(/fourth\.mp4/)).toBeTruthy();
      expect(replies.some((r) => r.id === "save-4")).toBe(false);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_500);
      });
      expect(replies.find((r) => r.id === "save-4")).toMatchObject({ code: "canceled" });
      expect(replies.some((r) => r.id === "save-3")).toBe(false);

      await act(async () => {
        pendingSaves[2].resolve({ name: "third.mp4", path: "/tmp/Downloads/third.mp4" });
        await Promise.resolve();
      });
      expect(replies.find((r) => r.id === "save-3")).toMatchObject({ value: {}, error: undefined });
      expect(saveChannelFile).toHaveBeenCalledTimes(3);
    } finally {
      vi.useRealTimers();
    }
  });

  it("M1: cancels pending activation toast on hide, target switch, or unmount without affecting another session or in-flight clicked ops", async () => {
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      writable: true,
      value: () => ({
        matches: false,
        media: "",
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
      }),
    });
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { isActive: false, hasBeenActive: false },
    });

    type DeferredSave = { resolve: (value: { name: string; path: string }) => void };
    const inflight: DeferredSave[] = [];
    const saveChannelFile = vi.fn(
      () =>
        new Promise<{ name: string; path: string }>((resolve) => {
          inflight.push({ resolve });
        }),
    );
    const openExternal = vi.fn(async () => {});
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: (() => ({ close: vi.fn(), [Symbol.asyncIterator]: () => ({ next: () => new Promise(() => {}) }) })) as never,
      stream: vi.fn(async () => {}),
      events: vi.fn(async () => {}),
      request: vi.fn(),
      saveChannelFile,
      openExternal,
    };

    const connectIframe = async (frame: HTMLIFrameElement) => {
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);
      act(() => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: frame.contentWindow,
            ports: [port2 as unknown as MessagePort],
          }),
        );
      });
      port1.postMessage({ id: "ready", op: "ready" });
      await waitFor(() => expect(replies.some((r) => r.id === "ready")).toBe(true));
      return { port1, replies };
    };

    const targetA: ViewTarget = { kind: "channel", channelID: "ch_A", sha: SHA_A };
    const targetB: ViewTarget = { kind: "channel", channelID: "ch_B", sha: SHA_A };

    const view = renderWithQuery(
      <>
        <Toaster closeButton />
        <Host target={targetA} visible />
      </>,
    );
    const frameA = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const connA = await connectIframe(frameA);

    connA.port1.postMessage({ id: "hide-1", op: "files.save", options: { ref: "media://hide", name: "hide.mp4" } });
    const hideToastText = await view.findByText(/hide\.mp4/);
    const hideBtn = hideToastText.closest("li")!.querySelector("button[data-button]") as HTMLButtonElement;

    view.rerenderWithQuery(
      <>
        <Toaster closeButton />
        <Host target={targetA} visible={false} />
      </>,
    );
    await waitFor(() => expect(connA.replies.find((r) => r.id === "hide-1")).toMatchObject({ code: "canceled" }));
    fireEvent.click(hideBtn);
    await new Promise((resolve) => setTimeout(resolve, 250));
    expect(saveChannelFile).not.toHaveBeenCalled();
    expect(view.queryByText(/hide\.mp4/)).toBeNull();

    view.rerenderWithQuery(
      <>
        <Toaster closeButton />
        <Host target={targetA} visible />
      </>,
    );
    connA.port1.postMessage({ id: "switch-1", op: "files.save", options: { ref: "media://sw", name: "switch.mp4" } });
    const switchToastText = await view.findByText(/switch\.mp4/);
    const switchBtn = switchToastText.closest("li")!.querySelector("button[data-button]") as HTMLButtonElement;

    view.rerenderWithQuery(
      <>
        <Toaster closeButton />
        <Host target={targetB} visible />
      </>,
    );
    fireEvent.click(switchBtn);
    await new Promise((resolve) => setTimeout(resolve, 250));
    expect(saveChannelFile).not.toHaveBeenCalled();
    expect(view.queryByText(/switch\.mp4/)).toBeNull();

    const frameB = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const connB = await connectIframe(frameB);
    connB.port1.postMessage({ id: "unmount-1", op: "openExternal", url: "https://unmount.example/go" });
    const unmountToastText = await view.findByText(/unmount\.example/);
    const unmountBtn = unmountToastText.closest("li")!.querySelector("button[data-button]") as HTMLButtonElement;

    view.rerenderWithQuery(<Toaster closeButton />);
    fireEvent.click(unmountBtn);
    await new Promise((resolve) => setTimeout(resolve, 250));
    expect(openExternal).not.toHaveBeenCalled();
    expect(view.queryByText(/unmount\.example/)).toBeNull();

    view.rerenderWithQuery(
      <>
        <Toaster closeButton />
        <div data-testid="host-a">
          <Host target={targetA} visible />
        </div>
        <div data-testid="host-b">
          <Host target={targetB} visible />
        </div>
      </>,
    );
    const dualFrames = await view.findAllByTitle("view-frame");
    const dualA = await connectIframe(dualFrames[0] as HTMLIFrameElement);
    const dualB = await connectIframe(dualFrames[1] as HTMLIFrameElement);

    dualA.port1.postMessage({ id: "inflight-a", op: "files.save", options: { ref: "media://infa", name: "inflight-a.mp4" } });
    const inflightAText = await view.findByText(/inflight-a\.mp4/);
    fireEvent.click(inflightAText.closest("li")!.querySelector("button[data-button]") as HTMLButtonElement);
    expect(saveChannelFile).toHaveBeenCalledTimes(1);

    dualB.port1.postMessage({ id: "keep-b", op: "files.save", options: { ref: "media://keepb", name: "keep-b.mp4" } });
    await view.findByText(/keep-b\.mp4/);

    view.rerenderWithQuery(
      <>
        <Toaster closeButton />
        <div data-testid="host-a">
          <Host target={targetA} visible={false} />
        </div>
        <div data-testid="host-b">
          <Host target={targetB} visible />
        </div>
      </>,
    );
    await new Promise((resolve) => setTimeout(resolve, 250));

    const keepBText = view.getByText(/keep-b\.mp4/);
    fireEvent.click(keepBText.closest("li")!.querySelector("button[data-button]") as HTMLButtonElement);
    expect(saveChannelFile).toHaveBeenCalledTimes(2);
    expect(dualA.replies.some((r) => r.id === "inflight-a")).toBe(false);

    act(() => {
      inflight[0].resolve({ name: "inflight-a.mp4", path: "/tmp/Downloads/inflight-a.mp4" });
      inflight[1].resolve({ name: "keep-b.mp4", path: "/tmp/Downloads/keep-b.mp4" });
    });
    await waitFor(() => {
      expect(dualA.replies.find((r) => r.id === "inflight-a")).toMatchObject({ value: {}, error: undefined });
      expect(dualB.replies.find((r) => r.id === "keep-b")).toMatchObject({ value: {}, error: undefined });
    });
  });

  it("M2: replacing a pending toast allocates a new ID so stale clicks on old action or close button cannot delete or hang the new prompt", async () => {
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      writable: true,
      value: () => ({
        matches: false,
        media: "",
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
      }),
    });
    Object.defineProperty(navigator, "userActivation", {
      configurable: true,
      value: { isActive: false, hasBeenActive: false },
    });

    const saveChannelFile = vi.fn(async (_c: string, _r: string, _s: string, name: string) => ({
      name,
      path: `/tmp/Downloads/${name}`,
    }));
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: (() => ({ close: vi.fn(), [Symbol.asyncIterator]: () => ({ next: () => new Promise(() => {}) }) })) as never,
      stream: vi.fn(async () => {}),
      events: vi.fn(async () => {}),
      request: vi.fn(),
      saveChannelFile,
    };

    const view = renderWithQuery(
      <>
        <Toaster closeButton />
        <Host target={{ kind: "channel", channelID: "ch_m2", sha: SHA_A }} visible />
      </>,
    );
    const iframe = (await view.findByTitle("view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);
    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
    });
    port1.postMessage({ id: "ready", op: "ready" });
    await waitFor(() => expect(replies.some((r) => r.id === "ready")).toBe(true));

    port1.postMessage({ id: "a1", op: "files.save", options: { ref: "media://a1", name: "old-action.mp4" } });
    const a1Li = (await view.findByText(/old-action\.mp4/)).closest("li")!;
    const a1ActionBtn = a1Li.querySelector("button[data-button]") as HTMLButtonElement;

    act(() => {
      port1.postMessage({ id: "b1", op: "files.save", options: { ref: "media://b1", name: "new-after-action.mp4" } });
      fireEvent.click(a1ActionBtn);
    });
    await waitFor(() => expect(replies.find((r) => r.id === "a1")).toMatchObject({ code: "canceled" }));
    await view.findByText(/new-after-action\.mp4/);
    await new Promise((resolve) => setTimeout(resolve, 350));

    const b1Li = view.getByText(/new-after-action\.mp4/).closest("li")!;
    fireEvent.click(b1Li.querySelector("button[data-button]") as HTMLButtonElement);
    await waitFor(() => expect(replies.find((r) => r.id === "b1")).toMatchObject({ value: {}, error: undefined }));
    expect(saveChannelFile).toHaveBeenCalledTimes(1);
    expect(saveChannelFile).toHaveBeenCalledWith("ch_m2", "media://b1", "", "new-after-action.mp4", "channel:ch_m2", undefined);

    port1.postMessage({ id: "a2", op: "files.save", options: { ref: "media://a2", name: "old-close.mp4" } });
    const a2Li = (await view.findByText(/old-close\.mp4/)).closest("li")!;
    const a2CloseBtn = a2Li.querySelector("button[data-close-button]") as HTMLButtonElement;
    expect(a2CloseBtn).not.toBeNull();

    vi.useFakeTimers();
    try {
      await act(async () => {
        port1.postMessage({ id: "b2", op: "files.save", options: { ref: "media://b2", name: "new-after-close.mp4" } });
        fireEvent.click(a2CloseBtn);
        await vi.advanceTimersByTimeAsync(10);
      });
      expect(replies.find((r) => r.id === "a2")).toMatchObject({ code: "canceled" });
      expect(view.getByText(/new-after-close\.mp4/)).toBeTruthy();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(350);
      });
      expect(view.getByText(/new-after-close\.mp4/)).toBeTruthy();
      expect(replies.some((r) => r.id === "b2")).toBe(false);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_500);
      });
      expect(replies.find((r) => r.id === "b2")).toMatchObject({ code: "canceled" });
      expect(saveChannelFile).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });
});
