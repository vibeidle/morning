import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "../api";
import { ViewBridgeSession } from "./session";
import { viewKVScope, type LoadedViewInstance, type PluginViewContext, type UseStatelessViewOptions } from "./types";

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  readonly posted: unknown[] = [];
  start() {}
  close() {
    this.closed = true;
  }
  postMessage(data: unknown) {
    if (this.closed || !this.peer || this.peer.closed) return;
    this.posted.push(data);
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

const SHA_A = "c".repeat(64);
const bridgeSource = fs.readFileSync(
  path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../../internal/base/pluginview/bridge.js"),
  "utf8",
);

function mountBridgeInVM(onConnect: (hostPort: MockPort) => void): MorningViewBridge {
  const listeners = new Map<string, Array<(event: unknown) => void>>();
  class VMMessageChannel {
    port1: MockPort;
    port2: MockPort;
    constructor() {
      const pair = makePortPair();
      this.port1 = pair.port1;
      this.port2 = pair.port2;
    }
  }
  const win: Record<string, unknown> = {};
  const ctx = vm.createContext({
    window: win,
    parent: {
      postMessage(msg: { type?: string }, _origin: string, transfer?: unknown[]) {
        if (msg?.type === "morning-plugin-connect" && transfer?.[0]) {
          onConnect(transfer[0] as MockPort);
        }
      },
    },
    document: {
      baseURI: `https://morning.local/api/v1/views/plugin/obs-pkg/main/${SHA_A}`,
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
    MessageChannel: VMMessageChannel,
    console: { error() {} },
    addEventListener(name: string, fn: (event: unknown) => void) {
      const list = listeners.get(name) ?? [];
      list.push(fn);
      listeners.set(name, list);
    },
  });
  vm.runInContext(bridgeSource, ctx);
  for (const fn of listeners.get("DOMContentLoaded") ?? []) fn({});
  return win.morning as MorningViewBridge;
}

function createSession(params: {
  target: LoadedViewInstance["target"];
  context: PluginViewContext;
  options?: UseStatelessViewOptions;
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
      navigate: vi.fn(async () => {}),
      handshakeTimeoutMs: 10_000,
    },
    () => {},
  );
  session.start();
  return { session, frame };
}

describe("Wave B2 KV: SDK kv.set overwrite default and unified admin shared scope", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("M2 & M3: bridge.js kv.set -> ViewBridgeSession omits expectedRevision when undefined, uses plugin:<pkg>:shared for admin, and isolates non-admin user scope", async () => {
    expect(viewKVScope({ kind: "plugin", name: "obs-pkg", entryID: "main", sha: SHA_A }, "admin", true)).toBe("plugin:obs-pkg:shared");
    expect(viewKVScope({ kind: "plugin", name: "obs-pkg", entryID: "main", sha: SHA_A }, undefined, undefined)).toBe("plugin:obs-pkg:shared");
    expect(viewKVScope({ kind: "plugin", name: "obs-pkg", entryID: "main", sha: SHA_A }, "key_alice", false)).toBe("plugin:obs-pkg:u:key_alice");

    let revision = 0;
    const putSpy = vi.spyOn(client, "PUT").mockImplementation((async (_url: string, init?: { body?: { scope: string; key: string; value: string; expectedRevision?: number } }) => {
      const body = init?.body;
      if (body?.expectedRevision !== undefined && body.expectedRevision !== revision) {
        return {
          data: { code: "common.conflict", message: "conflict", data: { scope: body.scope, key: body.key, value: "prev", revision } },
          response: new Response(null, { status: 409 }),
        };
      }
      revision += 1;
      return {
        data: { code: "ok", data: { scope: body?.scope ?? "", key: body?.key ?? "", value: body?.value ?? "", revision } },
        response: new Response(null, { status: 200 }),
      };
    }) as never);
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { scope: "plugin:obs-pkg:shared", key: "counter", value: "two", revision: 2 } },
      response: new Response(null, { status: 200 }),
    } as never);

    const { session, frame } = createSession({
      target: { kind: "plugin", name: "obs-pkg", entryID: "main", sha: SHA_A },
      context: { slot: "page", isAdmin: true },
      options: { viewerKey: "admin" },
    });

    try {
      let hostPort: MockPort | undefined;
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

      const first = await morning.kv.set("counter", "one");
      const second = await morning.kv.set("counter", "two");
      expect(first).toEqual(expect.objectContaining({ scope: "plugin:obs-pkg:shared", key: "counter", value: "one", revision: 1 }));
      expect(second).toEqual(expect.objectContaining({ scope: "plugin:obs-pkg:shared", key: "counter", value: "two", revision: 2 }));

      await expect(morning.kv.set("counter", "create-only", 0)).rejects.toThrow();

      const fetched = await morning.kv.get("counter");
      expect(fetched).toEqual(expect.objectContaining({ scope: "plugin:obs-pkg:shared", key: "counter", value: "two", revision: 2 }));

      const bridgeMessages = (hostPort?.peer?.posted ?? []) as Array<Record<string, unknown>>;
      const kvSetMsgs = bridgeMessages.filter((m) => m.op === "http" && m.kind === "kv.set");
      expect(kvSetMsgs).toHaveLength(3);
      expect("expectedRevision" in kvSetMsgs[0]!).toBe(false);
      expect("expectedRevision" in kvSetMsgs[1]!).toBe(false);
      expect(kvSetMsgs[2]!.expectedRevision).toBe(0);

      expect(putSpy).toHaveBeenNthCalledWith(
        1,
        "/api/v1/views/kv",
        expect.objectContaining({
          body: { scope: "plugin:obs-pkg:shared", key: "counter", value: "one" },
        }),
      );
      expect(putSpy).toHaveBeenNthCalledWith(
        2,
        "/api/v1/views/kv",
        expect.objectContaining({
          body: { scope: "plugin:obs-pkg:shared", key: "counter", value: "two" },
        }),
      );
      expect(putSpy).toHaveBeenNthCalledWith(
        3,
        "/api/v1/views/kv",
        expect.objectContaining({
          body: { scope: "plugin:obs-pkg:shared", key: "counter", value: "create-only", expectedRevision: 0 },
        }),
      );
      expect(getSpy).toHaveBeenCalledWith(
        "/api/v1/views/kv",
        expect.objectContaining({
          params: { query: { scope: "plugin:obs-pkg:shared", key: "counter" } },
        }),
      );
    } finally {
      session.dispose();
      frame.remove();
    }
  });
});
