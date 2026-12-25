import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "../api";
import { ViewBridgeSession, type ViewSessionState } from "./session";
import { MAX_BRIDGE_CONCURRENT, TRANSFER_THRESHOLD_BYTES, type LoadedViewInstance, type NavigateFn, type PluginViewContext, type UseStatelessViewOptions } from "./types";

class TransferMockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: TransferMockPort;
  closed = false;
  readonly transfers: Array<Transferable[] | undefined> = [];
  start() {}
  close() { this.closed = true; }
  postMessage(data: unknown, transfer?: Transferable[]) {
    if (this.closed || !this.peer || this.peer.closed) return;
    this.transfers.push(transfer);
    this.peer.onmessage?.({ data } as MessageEvent);
  }
}

function makePortPair() {
  const port1 = new TransferMockPort();
  const port2 = new TransferMockPort();
  port1.peer = port2;
  port2.peer = port1;
  return { port1, port2 };
}

const SHA_A = "c".repeat(64);
const bridgePath = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../../../../internal/base/pluginview/bridge.js",
);
const bridgeSource = fs.readFileSync(bridgePath, "utf8");

function mountBridgeControlInVM(onConnect: (hostPort: TransferMockPort) => void) {
  const listeners = new Map<string, Array<(event: unknown) => void>>();
  class VMMessageChannel {
    port1: TransferMockPort;
    port2: TransferMockPort;
    constructor() {
      const pair = makePortPair();
      this.port1 = pair.port1;
      this.port2 = pair.port2;
    }
  }
  class VMErrorEvent {
    readonly message: string;
    readonly filename: string;
    readonly lineno: number;
    readonly colno: number;
    readonly error: unknown;
    constructor(init: { message?: string; filename?: string; lineno?: number; colno?: number; error?: unknown }) {
      this.message = init.message ?? "";
      this.filename = init.filename ?? "";
      this.lineno = init.lineno ?? 0;
      this.colno = init.colno ?? 0;
      this.error = init.error;
    }
  }
  const win: Record<string, unknown> = {};
  const consoleObj = { error(..._args: unknown[]) {} };
  const ctx = vm.createContext({
    window: win,
    parent: {
      postMessage(msg: { type?: string }, _origin: string, transfer?: unknown[]) {
        if (msg?.type === "morning-plugin-connect" && transfer?.[0]) {
          onConnect(transfer[0] as TransferMockPort);
        }
      },
    },
    document: {
      baseURI: `https://morning.local/api/v1/views/plugin/big-table/main/${SHA_A}`,
      documentElement: { style: { setProperty() {} }, dataset: {}, classList: { toggle() {} }, toggleAttribute() {} },
      addEventListener(name: string, fn: (event: unknown) => void) {
        const list = listeners.get(name) ?? [];
        list.push(fn);
        listeners.set(name, list);
      },
    },
    URL,
    TextDecoder,
    TextEncoder,
    Uint8Array,
    ArrayBuffer,
    Blob,
    DOMException,
    ErrorEvent: VMErrorEvent,
    MessageChannel: VMMessageChannel,
    console: consoleObj,
    addEventListener(name: string, fn: (event: unknown) => void) {
      const list = listeners.get(name) ?? [];
      list.push(fn);
      listeners.set(name, list);
    },
  });
  vm.runInContext(bridgeSource, ctx);
  return {
    morning: win.morning as MorningViewBridge,
    fireDOMContentLoaded() {
      for (const fn of listeners.get("DOMContentLoaded") ?? []) fn({});
    },
    dispatchError(init: { message?: string; filename?: string; lineno?: number; colno?: number; error?: unknown }) {
      const event = new VMErrorEvent(init);
      for (const fn of listeners.get("error") ?? []) fn(event);
    },
    consoleError(...args: unknown[]) {
      consoleObj.error(...args);
    },
  };
}

function mountBridgeInVM(onConnect: (hostPort: TransferMockPort) => void) {
  const mounted = mountBridgeControlInVM(onConnect);
  mounted.fireDOMContentLoaded();
  return mounted.morning;
}

function createSession(params: {
  target: LoadedViewInstance["target"];
  context: PluginViewContext;
  options?: UseStatelessViewOptions;
  navigate?: NavigateFn;
  onStateChange?: (state: ViewSessionState) => void;
}) {
  const frame = document.createElement("iframe");
  document.body.appendChild(frame);
  const instance: LoadedViewInstance = {
    targetKey: params.target.kind === "plugin" ? `plugin::${params.target.name}::${params.target.entryID}::` : `channel::${params.target.channelID}`,
    target: params.target,
    sha: SHA_A,
    reloadCount: 0,
    scheme: "light",
  };
  const navigate: NavigateFn = params.navigate ?? vi.fn(async () => {});
  const states: ViewSessionState[] = [];
  const session = new ViewBridgeSession(
    instance,
    {
      getIframe: () => frame,
      getLive: () => ({
        context: params.context,
        visible: true,
        zone: "main",
        allowSuggestions: false,
        options: params.options,
      }),
      getLocation: () => undefined,
      navigate,
      handshakeTimeoutMs: 10_000,
    },
    (next) => {
      states.push(next);
      params.onStateChange?.(next);
    },
  );
  session.start();
  return { session, frame, navigate, states };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("Phase 2 bridge primitives: Transferable ArrayBuffer, X-Morning-View-Scope, abort, openPage, and :u:<viewerKey> KV", () => {
  it("transfers 5,000-row table query responses (>32 KiB) zero-copy via Transferable ArrayBuffer into bridge.js without host JSON parsing", async () => {
    const rows = Array.from({ length: 5000 }, (_, i) => ({
      rowID: `row_${i}`,
      etag: `e_${i}`,
      values: {
        fld_name: `Customer Record #${i} — Quarterly Renewal Pipeline`,
        fld_amount: i * 125.5,
        fld_region: i % 2 === 0 ? "APAC" : "EMEA",
        fld_notes: "Long structured note payload to simulate real multi-column table window rows",
      },
    }));
    const rawJSON = JSON.stringify({ code: "ok", data: { tableID: "node_tbl_big", items: rows, total: 5000, hasMore: false } });
    const encoded = new TextEncoder().encode(rawJSON);
    const arrayBuffer = encoded.buffer.slice(encoded.byteOffset, encoded.byteOffset + encoded.byteLength);
    expect(arrayBuffer.byteLength).toBeGreaterThan(TRANSFER_THRESHOLD_BYTES);
    expect(arrayBuffer.byteLength).toBeGreaterThan(500_000);

    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: arrayBuffer,
      response: new Response(null, { status: 200 }),
    } as never);

    const { session, frame } = createSession({
      target: { kind: "plugin", name: "big-table", entryID: "main", sha: SHA_A },
      context: { slot: "table.view", tableID: "node_tbl_big", isAdmin: false, canWrite: false },
      options: { allowedTableIDs: ["node_tbl_big"], allowTableWrite: false },
    });

    try {
      let hostPort: TransferMockPort | null = null;
      const morning = mountBridgeInVM((port) => {
        hostPort = port;
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: frame.contentWindow,
            ports: [port as unknown as MessagePort],
          }),
        );
      });

      const result = (await morning.table.queryWindow({
        limit: 5000,
        joins: [{ alias: "owner", viaField: "Owner" }],
        expand: ["Owner"],
      })) as { tableID: string; total: number; items: Array<{ rowID: string; values: { fld_amount: number } }> };

      expect(result.tableID).toBe("node_tbl_big");
      expect(result.total).toBe(5000);
      expect(result.items).toHaveLength(5000);
      expect(result.items[0].rowID).toBe("row_0");
      expect(result.items[2499].values.fld_amount).toBe(2499 * 125.5);
      expect(result.items[4999].rowID).toBe("row_4999");

      expect(hostPort).not.toBeNull();
      const transferCalls = hostPort!.transfers.filter((t) => Array.isArray(t) && t.length === 1);
      expect(transferCalls).toHaveLength(1);
      expect(transferCalls[0]![0]).toBe(arrayBuffer);

      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/workspace/tables/{id}/rows/window",
        expect.objectContaining({
          headers: {
            "X-Morning-View": "plugin:big-table",
            "X-Morning-View-Scope": "table=node_tbl_big;write=0",
          },
          parseAs: "arrayBuffer",
        }),
      );
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("supports the abort primitive for in-flight http requests via AbortSignal", async () => {
    let observedSignal: AbortSignal | undefined;
    vi.spyOn(client, "GET").mockImplementation(((_url: string, init?: { signal?: AbortSignal }) => {
      observedSignal = init?.signal;
      return new Promise(() => {});
    }) as never);

    const { session, frame } = createSession({
      target: { kind: "channel", channelID: "ch_abort", sha: SHA_A },
      context: { slot: "page", channelID: "ch_abort" },
    });

    try {
      const morning = mountBridgeInVM((port) => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: frame.contentWindow,
            ports: [port as unknown as MessagePort],
          }),
        );
      });

      const controller = new AbortController();
      const pending = morning.api.get("/sessions", { signal: controller.signal });
      await vi.waitFor(() => expect(observedSignal).toBeDefined());
      expect(observedSignal?.aborted).toBe(false);

      controller.abort();
      await expect(pending).rejects.toThrow(/Aborted/);
      await vi.waitFor(() => expect(observedSignal?.aborted).toBe(true));
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("relaxes ui.openPage to authorized workspace docs/tables, plugin pages, and channels while blocking admin/external URLs", async () => {
    const { session, frame, navigate } = createSession({
      target: { kind: "plugin", name: "sales", entryID: "main", sha: SHA_A },
      context: { slot: "page", isAdmin: false },
      options: { ownPageIDs: ["main", "detail"] },
    });

    try {
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; error?: string }> = [];
      port1.onmessage = (e) => replies.push(e.data as never);
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      const exchange = async (msg: Record<string, unknown>) => {
        port1.postMessage(msg);
        await vi.waitFor(() => expect(replies.some((r) => r.id === msg.id)).toBe(true));
        return replies.find((r) => r.id === msg.id)!;
      };

      await exchange({ id: "r1", op: "lifecycle", action: "ready" });

      expect((await exchange({ id: "p1", op: "ui", action: "openPage", pageID: "node_doc_123" })).error).toBeUndefined();
      expect(navigate).toHaveBeenLastCalledWith({ to: "/workspace", search: { nodeID: "node_doc_123" } });

      expect((await exchange({ id: "p2", op: "ui", action: "openPage", pageID: "/workspace", options: { nodeID: "node_tbl_1", row: "row_9" } })).error).toBeUndefined();
      expect(navigate).toHaveBeenLastCalledWith({ to: "/workspace", search: { nodeID: "node_tbl_1", row: "row_9" } });

      expect((await exchange({ id: "p3", op: "ui", action: "openPage", pageID: "plugin:analytics/overview" })).error).toBeUndefined();
      expect(navigate).toHaveBeenLastCalledWith({ to: "/plugins/$pluginName/$pageID", params: { pluginName: "analytics", pageID: "overview" }, search: {} });

      expect((await exchange({ id: "p4", op: "ui", action: "openPage", pageID: "channel:ch_dc" })).error).toBeUndefined();
      expect(navigate).toHaveBeenLastCalledWith({ to: "/channels/$channelID", params: { channelID: "ch_dc" } });

      expect((await exchange({ id: "b1", op: "ui", action: "openPage", pageID: "https://evil.example/phish" })).error).toBeTruthy();
      expect((await exchange({ id: "b2", op: "ui", action: "openPage", pageID: "/admin/apikeys" })).error).toBeTruthy();
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("delivers plugin:<name>:u:<viewerKey> and :shared KV change events while isolating other viewers (C1)", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { scope: "plugin:notes:u:key_alice", key: "draft", value: "hi", revision: 1 } },
      response: new Response(null, { status: 200 }),
    } as never);

    const { session, frame } = createSession({
      target: { kind: "plugin", name: "notes", entryID: "main", sha: SHA_A },
      context: { slot: "page", isAdmin: false },
      options: { viewerKey: "key_alice" },
    });

    try {
      const { port1, port2 } = makePortPair();
      const received: Array<{ id?: string; event?: string; value?: unknown }> = [];
      port1.onmessage = (e) => received.push(e.data as never);
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "lifecycle", action: "ready" });
      await vi.waitFor(() => expect(received.some((m) => m.id === "r1")).toBe(true));

      port1.postMessage({ id: "kv1", op: "http", kind: "kv.get", key: "draft" });
      await vi.waitFor(() => expect(received.some((m) => m.id === "kv1")).toBe(true));
      expect(getSpy).toHaveBeenCalledWith(
        "/api/v1/views/kv",
        expect.objectContaining({
          params: { query: { scope: "plugin:notes:u:key_alice", key: "draft" } },
          headers: { "X-Morning-View": "plugin:notes" },
        }),
      );

      session.handleCloudEvent({
        id: "e_bob",
        source: "/views/kv",
        type: "view.kv_changed",
        time: "2026-12-23T10:00:00Z",
        data: { scope: "plugin:notes:u:key_bob", key: "secret", revision: 1 },
      });
      session.handleCloudEvent({
        id: "e_alice",
        source: "/views/kv",
        type: "view.kv_changed",
        time: "2026-12-23T10:00:01Z",
        data: { scope: "plugin:notes:u:key_alice", key: "draft", revision: 2 },
      });
      session.handleCloudEvent({
        id: "e_shared",
        source: "/views/kv",
        type: "view.kv_changed",
        time: "2026-12-23T10:00:02Z",
        data: { scope: "plugin:notes:shared", key: "banner", revision: 3 },
      });

      const kvEvents = received
        .filter((m) => m.event === "channel.event")
        .map((m) => m.value);
      expect(kvEvents).toEqual([
        { id: "e_alice", type: "morning.kv.changed", time: "2026-12-23T10:00:01Z", data: { key: "draft", revision: 2 } },
        { id: "e_shared", type: "morning.kv.changed", time: "2026-12-23T10:00:02Z", data: { key: "banner", revision: 3 } },
      ]);
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("drops aborted queued requests after all 16 slots fill while still aborting in-flight requests (M2)", async () => {
    const resolvers: Array<() => void> = [];
    const signals: Array<AbortSignal | undefined> = [];
    vi.spyOn(client, "GET").mockImplementation((async (_url: string, init?: { signal?: AbortSignal }) => {
      signals.push(init?.signal);
      await new Promise<void>((resolve) => resolvers.push(resolve));
      return {
        data: new TextEncoder().encode(JSON.stringify({ code: "ok", data: { items: [] } })).buffer,
        response: new Response(null, { status: 200 }),
      };
    }) as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: new TextEncoder().encode(JSON.stringify({ code: "ok", data: { id: "msg_1" } })).buffer,
      response: new Response(null, { status: 200 }),
    } as never);

    const { session, frame } = createSession({
      target: { kind: "channel", channelID: "ch_queue", sha: SHA_A },
      context: { slot: "page", channelID: "ch_queue", canWrite: true, contextRevision: 1 },
    });

    try {
      const morning = mountBridgeInVM((hostPort) => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: frame.contentWindow,
            ports: [hostPort as unknown as MessagePort],
          }),
        );
      });
      await vi.waitFor(() => expect(session.getState().status).toBe("ready"));

      const inFlightAbort = new AbortController();
      const inFlightPromises = Array.from({ length: MAX_BRIDGE_CONCURRENT }, (_, idx) =>
        morning.api.get("/messages", idx === 0 ? { signal: inFlightAbort.signal } : undefined),
      );
      await vi.waitFor(() => expect(resolvers).toHaveLength(MAX_BRIDGE_CONCURRENT));

      const queuedAbort = new AbortController();
      const queuedPost = morning.api.post("/messages", { body: { text: "must-not-send" }, signal: queuedAbort.signal });
      queuedAbort.abort();
      await expect(queuedPost).rejects.toMatchObject({ name: "AbortError" });

      inFlightAbort.abort();
      await expect(inFlightPromises[0]).rejects.toMatchObject({ name: "AbortError" });
      await vi.waitFor(() => expect(signals[0]?.aborted).toBe(true));

      for (const resolve of resolvers) resolve();
      await Promise.allSettled(inFlightPromises);
      await new Promise((r) => setTimeout(r, 20));
      expect(postSpy).not.toHaveBeenCalled();
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("forwards X-Morning-View and X-Morning-View-Scope to desktop morningBridge uploadBytes, uploadFile, and saveChannelFile (M3)", async () => {
    const prevBridge = window.morningBridge;
    const prevActivation = Object.getOwnPropertyDescriptor(navigator, "userActivation");
    const uploadBytes = vi.fn(async () => ({
      status: 403,
      statusText: "Forbidden",
      headers: { "content-type": "application/json" },
      body: btoa(JSON.stringify({ code: "common.permission_denied", message: "Read-only view cannot upload" })),
    }));
    const uploadFile = vi.fn(async (_handle: string, channel: unknown) => {
      (channel as { close: () => void }).close();
    });
    const chooseFiles = vi.fn(async () => ({ files: [{ handle: "h_ro_1", name: "pick.txt", size: 4 }] }));
    const saveChannelFile = vi.fn(async () => ({ name: "clip.mp4", path: "/tmp/Downloads/clip.mp4" }));
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      request: vi.fn(),
      stream: vi.fn(),
      events: vi.fn(),
      chooseFiles,
      uploadFile,
      uploadBytes,
      saveChannelFile,
      channel: () => {
        let closed = false;
        return {
          close() { closed = true; },
          [Symbol.asyncIterator]() {
            return {
              next: async () => (closed ? { done: true as const, value: undefined } : { done: true as const, value: undefined }),
            };
          },
        };
      },
    };
    Object.defineProperty(navigator, "userActivation", { configurable: true, value: { isActive: true } });

    const { session, frame } = createSession({
      target: { kind: "plugin", name: "board-widget", entryID: "kpi", sha: SHA_A },
      context: { slot: "dashboard.widget", channelID: "ch_1", isAdmin: false, contextRevision: 1 },
      options: { allowedTableIDs: ["node_table_a"], allowTableWrite: false },
    });

    try {
      const { port1, port2 } = makePortPair();
      const received: Array<{ id?: string; error?: string; event?: string; value?: unknown }> = [];
      port1.onmessage = (e) => received.push(e.data as never);
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "lifecycle", action: "ready" });
      await vi.waitFor(() => expect(received.some((m) => m.id === "r1")).toBe(true));

      const blob = new Blob(["hello"], { type: "text/plain" });
      port1.postMessage({ id: "u1", op: "files", action: "upload", blob, options: { name: "note.txt" } });
      await vi.waitFor(() => expect(uploadBytes).toHaveBeenCalledTimes(1));
      expect(uploadBytes).toHaveBeenCalledWith(
        "note.txt",
        "text/plain",
        expect.any(String),
        expect.any(AbortSignal),
        "plugin:board-widget",
        "table=node_table_a;write=0",
      );

      port1.postMessage({ id: "c1", op: "files", action: "choose" });
      await vi.waitFor(() => expect(uploadFile).toHaveBeenCalledTimes(1));
      expect(uploadFile).toHaveBeenCalledWith(
        "h_ro_1",
        expect.any(Object),
        "plugin:board-widget",
        "table=node_table_a;write=0",
      );

      frame.focus();
      Object.defineProperty(document, "activeElement", { configurable: true, value: frame });
      port1.postMessage({ id: "s1", op: "files", action: "save", options: { ref: "media://f_1", name: "clip.mp4", channelID: "ch_1" } });
      await vi.waitFor(() => expect(saveChannelFile).toHaveBeenCalledTimes(1));
      expect(saveChannelFile).toHaveBeenCalledWith(
        "ch_1",
        "media://f_1",
        "",
        "clip.mp4",
        "plugin:board-widget",
        undefined,
        "table=node_table_a;write=0",
      );
    } finally {
      Object.defineProperty(document, "activeElement", { configurable: true, value: document.body });
      if (prevActivation) Object.defineProperty(navigator, "userActivation", prevActivation);
      else delete (navigator as { userActivation?: unknown }).userActivation;
      window.morningBridge = prevBridge;
      session.dispose();
      frame.remove();
    }
  });

  it("closes session into error state without sending ready when startup script throws, while keeping ResizeObserver noise and console.error non-fatal (M4)", async () => {
    const crashed = createSession({
      target: { kind: "plugin", name: "broken-view", entryID: "main", sha: SHA_A },
      context: { slot: "page", isAdmin: false },
    });
    try {
      const vmBridge = mountBridgeControlInVM((hostPort) => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: crashed.frame.contentWindow,
            ports: [hostPort as unknown as MessagePort],
          }),
        );
      });
      vmBridge.dispatchError({
        filename: `https://morning.local/api/v1/views/plugin/broken-view/main/${SHA_A}`,
        message: "Uncaught ReferenceError: bootFailed is not defined",
      });
      vmBridge.fireDOMContentLoaded();

      await vi.waitFor(() => expect(crashed.session.getState().status).toBe("error"));
      const finalState = crashed.session.getState();
      expect(finalState.closed).toBe(true);
      expect(finalState.rawError).toContain("bootFailed is not defined");
      expect(finalState.logs.filter((line) => line.includes("bootFailed"))).toHaveLength(1);
    } finally {
      crashed.session.dispose();
      crashed.frame.remove();
    }

    const noisy = createSession({
      target: { kind: "plugin", name: "noisy-view", entryID: "main", sha: SHA_A },
      context: { slot: "page", isAdmin: false },
    });
    try {
      const vmBridge = mountBridgeControlInVM((hostPort) => {
        window.dispatchEvent(
          new MessageEvent("message", {
            data: { type: "morning-plugin-connect" },
            source: noisy.frame.contentWindow,
            ports: [hostPort as unknown as MessagePort],
          }),
        );
      });
      vmBridge.dispatchError({
        filename: `https://morning.local/api/v1/views/plugin/noisy-view/main/${SHA_A}`,
        message: "ResizeObserver loop completed with undelivered notifications.",
      });
      vmBridge.consoleError("non-fatal boot warning");
      vmBridge.fireDOMContentLoaded();

      await vi.waitFor(() => expect(noisy.session.getState().status).toBe("ready"));
      const finalState = noisy.session.getState();
      expect(finalState.closed).toBe(false);
      expect(finalState.logs).toEqual(["non-fatal boot warning"]);
    } finally {
      noisy.session.dispose();
      noisy.frame.remove();
    }
  });
});
