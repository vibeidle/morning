import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ViewBridgeSession, type ViewSessionState } from "./session";
import { isIgnoredPluginConsoleError, type LoadedViewInstance, type PluginViewContext } from "./types";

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

class FakeErrorEvent {
  readonly type = "error";
  readonly message: string;
  readonly filename: string;
  readonly lineno: number;
  readonly colno: number;
  readonly error: unknown;
  defaultPrevented = false;

  constructor(init: { message?: string; filename?: string; lineno?: number; colno?: number; error?: unknown } = {}) {
    this.message = init.message ?? "";
    this.filename = init.filename ?? "";
    this.lineno = init.lineno ?? 0;
    this.colno = init.colno ?? 0;
    this.error = init.error ?? null;
  }

  preventDefault() {
    this.defaultPrevented = true;
  }
}

class FakePromiseRejectionEvent {
  readonly type = "unhandledrejection";
  readonly reason: unknown;
  defaultPrevented = false;

  constructor(reason: unknown) {
    this.reason = reason;
  }

  preventDefault() {
    this.defaultPrevented = true;
  }
}

const bridgePath = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../../../../internal/base/pluginview/bridge.js",
);
const bridgeSource = fs.readFileSync(bridgePath, "utf8");

function mountBridgeHarness() {
  const listeners = new Map<string, Array<(event: unknown) => void>>();
  const consoleMessages: Array<{ id?: string; op?: string; text?: string }> = [];
  let hostPort: MockPort | null = null;

  class HarnessMessageChannel {
    port1: MockPort;
    port2: MockPort;
    constructor() {
      const pair = makePortPair();
      this.port1 = pair.port1;
      this.port2 = pair.port2;
    }
  }

  const win: Record<string, unknown> = {};
  const consoleObj = { error(..._args: unknown[]) {} };
  const ctx = vm.createContext({
    window: win,
    parent: {
      postMessage(msg: { type?: string }, _origin: string, transfer?: unknown[]) {
        if (msg?.type === "morning-plugin-connect" && transfer?.[0]) {
          hostPort = transfer[0] as MockPort;
          hostPort.onmessage = (event) => {
            const payload = event.data as { id?: string; op?: string; action?: string; text?: string };
            if (payload?.op === "console" || (payload?.op === "lifecycle" && payload?.action === "console")) {
              consoleMessages.push(payload);
            }
            if (payload?.id) {
              hostPort?.postMessage({ type: "morning-plugin", id: payload.id, value: {} });
            }
          };
        }
      },
    },
    document: {
      baseURI: "https://morning.local/api/v1/views/channel/ch_1/" + "a".repeat(64),
      documentElement: {
        style: { setProperty() {} },
        dataset: {},
        classList: { toggle() {} },
        toggleAttribute() {},
      },
      addEventListener() {},
    },
    location: { origin: "null" },
    MessageChannel: HarnessMessageChannel,
    ErrorEvent: FakeErrorEvent,
    URL,
    TextEncoder,
    BigInt,
    console: consoleObj,
    addEventListener(type: string, fn: (event: unknown) => void) {
      const list = listeners.get(type) ?? [];
      list.push(fn);
      listeners.set(type, list);
    },
  });

  vm.runInContext(bridgeSource, ctx);
  expect(hostPort).not.toBeNull();

  return {
    consoleMessages,
    consoleError(...args: unknown[]) {
      consoleObj.error(...args);
    },
    dispatchUnhandledRejection(reason: unknown) {
      const event = new FakePromiseRejectionEvent(reason);
      for (const fn of listeners.get("unhandledrejection") ?? []) {
        fn(event);
      }
      return event;
    },
    dispatchErrorEvent(init: { message?: string; filename?: string; lineno?: number; colno?: number; error?: unknown }) {
      const event = new FakeErrorEvent(init);
      for (const fn of listeners.get("error") ?? []) {
        fn(event);
      }
      return event;
    },
  };
}

const PURE_EXTENSION_STACKS: ReadonlyArray<readonly [label: string, stack: string]> = [
  [
    "Chrome/V8 single frame",
    "i: Failed to connect to MetaMask\n    at Object.connect (chrome-extension://nkbihfbeogaeaoehlefnkodbefgpgknn/scripts/inpage.js:9:5361)",
  ],
  [
    "Chrome/V8 bare URL and async frames",
    "Error: connect failed\n    at chrome-extension://abcdef/scripts/inpage.js:1:2\n    at async init (chrome-extension://abcdef/scripts/inpage.js:10:5)",
  ],
  [
    "Chrome/V8 bare async URL frame",
    "Error: connect failed\n    at async chrome-extension://abcdef/scripts/inpage.js:10:5",
  ],
  [
    "Chrome/V8 extension frames with native Promise (<anonymous>) builtin",
    "Error: connect failed\n    at chrome-extension://abcdef/scripts/inpage.js:9:5361\n    at new Promise (<anonymous>)\n    at Object.connect (chrome-extension://abcdef/scripts/inpage.js:9:5300)",
  ],
  [
    "Firefox moz-extension stack",
    "connect@moz-extension://1234-5678/scripts/inpage.js:9:5361\n@moz-extension://1234-5678/scripts/inpage.js:1:10",
  ],
  [
    "Safari web extension stack",
    "connect@safari-web-extension://ABCD-1234/inpage.js:9:5361",
  ],
  [
    "Safari web extension stack with [native code]",
    "connect@safari-web-extension://ABCD-1234/inpage.js:9:5361\nPromise@[native code]",
  ],
  [
    "Safari extension V8-style frame",
    "at boot (safari-extension://com.example/inpage.js:2:3)",
  ],
  [
    "Edge extension V8-style frame",
    "at boot (edge-extension://abcdef/inpage.js:2:3)",
  ],
  [
    "Uppercase scheme case-insensitivity",
    "Error: boom\n    at Object.connect (CHROME-EXTENSION://ABCDEF/scripts/inpage.js:9:5361)",
  ],
];

const NON_IGNORED_ERRORS: ReadonlyArray<readonly [label: string, text: string]> = [
  [
    "Mixed V8 stack (extension + https view frame)",
    "TypeError: fetch failed\n    at wrappedFetch (chrome-extension://ext/hook.js:10:4)\n    at loadMessages (https://morning.local/api/v1/views/channel/ch_1/abc:88:12)",
  ],
  [
    "Mixed V8 stack (extension + http frame)",
    "Error: boom\n    at wrapped (chrome-extension://ext/hook.js:10:4)\n    at run (http://localhost:8080/api/v1/views/channel/ch_1/abc:12:3)",
  ],
  [
    "Mixed V8 stack (extension + blob frame)",
    "Error: boom\n    at wrapped (chrome-extension://ext/hook.js:10:4)\n    at run (blob:https://morning.local/550e8400-e29b-41d4-a716-446655440000:4:9)",
  ],
  [
    "Mixed V8 stack (extension + mygo desktop view frame)",
    "Error: boom\n    at wrapped (chrome-extension://ext/hook.js:10:4)\n    at run (mygo://localhost/api/v1/views/channel/ch_1/abc:12:3)",
  ],
  [
    "Mixed V8 stack (extension + bare <anonymous>:1:1)",
    "Error: boom\n    at wrapped (chrome-extension://ext/hook.js:10:4)\n    at <anonymous>:1:1",
  ],
  [
    "Mixed V8 stack (extension + eval (<anonymous>:1:1))",
    "Error: boom\n    at wrapped (chrome-extension://ext/hook.js:10:4)\n    at eval (<anonymous>:1:1)",
  ],
  [
    "Mixed Firefox/Safari stack (extension + https view frame)",
    "wrappedFetch@moz-extension://ext/hook.js:10:4\n@https://morning.local/api/v1/views/channel/ch_1/abc:88:12",
  ],
  [
    "Mixed Firefox/Safari stack (extension + mygo view frame)",
    "wrappedFetch@safari-web-extension://ext/hook.js:10:4\nload@mygo://localhost/api/v1/views/channel/ch_1/abc:88:12",
  ],
  [
    "Plain text mentioning extension name without stack frames",
    "Failed to connect to MetaMask",
  ],
  [
    "Plain text mentioning extension URL without stack frames",
    "See chrome-extension://abc/page.html for help",
  ],
  [
    "Plain normal view error without stack",
    "TypeError: Cannot read properties of undefined",
  ],
  [
    "Normal view error with view stack",
    "Error: boom\n    at handleClick (https://morning.local/api/v1/views/plugin/p/main/sha:12:3)",
  ],
  [
    "Builtin-only stack without any extension frame",
    "Error: boom\n    at new Promise (<anonymous>)",
  ],
  [
    "Multiline business error prose followed by extension frame line",
    "plugin operation failed\n    at chrome-extension://ext/injected.js:1:2",
  ],
  [
    "Multiline business error prose followed by parenthesized extension frame",
    "plugin operation failed\n    at Object.connect (chrome-extension://nkbihfbeogaeaoehlefnkodbefgpgknn/scripts/inpage.js:9:5361)",
  ],
  [
    "Error header with extra prose line before extension frame",
    "Error: boom\nextra business context\n    at chrome-extension://ext/injected.js:1:2",
  ],
  [
    "Extension stack followed by trailing prose line",
    "Error: boom\n    at chrome-extension://ext/injected.js:1:2\nextra trailing text",
  ],
  [
    "Blank line separating header and extension frame",
    "Error: boom\n\n    at chrome-extension://ext/injected.js:1:2",
  ],
  [
    "Multiline business error prose before Firefox extension frame",
    "plugin operation failed\nconnect@moz-extension://1234-5678/scripts/inpage.js:9:5361",
  ],
  [
    "V8 error header before Firefox @ extension frame",
    "Error: boom\nconnect@moz-extension://1234-5678/scripts/inpage.js:9:5361",
  ],
  [
    "Business prose line containing @extension-url:line:col",
    "plugin operation failed @chrome-extension://ext/injected.js:1:2",
  ],
];

afterEach(() => {
  vi.restoreAllMocks();
});

describe("sandboxed view browser-extension error filtering", () => {
  it("AC-1: bridge.js ignores pure browser-extension unhandledrejection without preventDefault or consuming error quota", () => {
    const harness = mountBridgeHarness();

    for (const [, stack] of PURE_EXTENSION_STACKS) {
      const err = new Error("ext error");
      err.stack = stack;
      const ev = harness.dispatchUnhandledRejection(err);
      expect(ev.defaultPrevented).toBe(false);
    }
    expect(harness.consoleMessages).toHaveLength(0);

    for (let i = 0; i < 105; i += 1) {
      const err = new Error("ext noise");
      err.stack = PURE_EXTENSION_STACKS[0][1];
      const ev = harness.dispatchUnhandledRejection(err);
      expect(ev.defaultPrevented).toBe(false);
    }
    expect(harness.consoleMessages).toHaveLength(0);

    const viewErr = new Error("real view error");
    viewErr.stack = "Error: real view error\n    at handleClick (https://morning.local/api/v1/views/plugin/p/main/sha:12:3)";
    harness.dispatchUnhandledRejection(viewErr);
    expect(harness.consoleMessages).toHaveLength(1);
    expect(harness.consoleMessages[0]?.text).toContain("real view error");
  });

  it("AC-2: bridge.js ignores pure extension ErrorEvent while preserving mixed-stack and view ErrorEvents", () => {
    const harness = mountBridgeHarness();

    const ev1 = harness.dispatchErrorEvent({
      filename: "chrome-extension://nkbihfbeogaeaoehlefnkodbefgpgknn/scripts/inpage.js",
      message: "Uncaught Error: boom",
      lineno: 9,
      colno: 5361,
    });
    expect(ev1.defaultPrevented).toBe(false);
    const pureChromeErr = new Error("boom");
    pureChromeErr.stack = PURE_EXTENSION_STACKS[0][1];
    const ev2 = harness.dispatchErrorEvent({
      filename: "chrome-extension://nkbihfbeogaeaoehlefnkodbefgpgknn/scripts/inpage.js",
      message: "Uncaught Error: boom",
      error: pureChromeErr,
    });
    expect(ev2.defaultPrevented).toBe(false);
    const pureMozErr = new Error("boom");
    pureMozErr.stack = "connect@moz-extension://1234-5678/scripts/inpage.js:9:5361\n@moz-extension://1234-5678/scripts/inpage.js:1:10";
    const ev3 = harness.dispatchErrorEvent({
      filename: "",
      message: "Uncaught Error: boom",
      error: pureMozErr,
    });
    expect(ev3.defaultPrevented).toBe(false);
    const ev4 = harness.dispatchErrorEvent({
      filename: "",
      message: "",
      error: pureMozErr,
    });
    expect(ev4.defaultPrevented).toBe(false);
    expect(harness.consoleMessages).toHaveLength(0);

    const mixedErr = new Error("mixed boom");
    mixedErr.stack =
      "Error: mixed boom\n" +
      "    at wrap (chrome-extension://ext/wrapper.js:1:2)\n" +
      "    at renderView (https://morning.local/api/v1/views/channel/ch_1/sha:42:10)";
    harness.dispatchErrorEvent({
      filename: "chrome-extension://ext/wrapper.js",
      message: "Uncaught Error: mixed boom",
      error: mixedErr,
    });
    expect(harness.consoleMessages).toHaveLength(1);
    expect(harness.consoleMessages[0]?.text).toContain("mixed boom");

    harness.dispatchErrorEvent({
      filename: "https://morning.local/api/v1/views/channel/ch_1/sha",
      message: "Uncaught ReferenceError: x is not defined",
      lineno: 42,
      colno: 10,
    });
    expect(harness.consoleMessages).toHaveLength(2);

    harness.dispatchErrorEvent({
      filename: "",
      message: "TypeError: Cannot read properties of undefined",
    });
    expect(harness.consoleMessages).toHaveLength(3);

    const proseMixedErr = new Error("prose mixed");
    proseMixedErr.stack =
      "plugin operation failed\n" +
      "    at wrap (chrome-extension://ext/wrapper.js:1:2)\n" +
      "    at renderView (https://morning.local/api/v1/views/channel/ch_1/sha:42:10)";
    harness.dispatchErrorEvent({
      filename: "chrome-extension://ext/wrapper.js",
      message: "Uncaught Error: prose mixed",
      error: proseMixedErr,
    });
    expect(harness.consoleMessages).toHaveLength(4);
  });

  it("AC-3 & AC-4: keeps 100% parity between bridge.js and host isIgnoredPluginConsoleError across the full matrix", () => {
    for (const [label, stack] of PURE_EXTENSION_STACKS) {
      expect(isIgnoredPluginConsoleError(stack), `host should ignore: ${label}`).toBe(true);

      const harness = mountBridgeHarness();
      harness.dispatchUnhandledRejection(stack);
      expect(harness.consoleMessages, `bridge.js should ignore: ${label}`).toHaveLength(0);
    }

    for (const [label, text] of NON_IGNORED_ERRORS) {
      expect(isIgnoredPluginConsoleError(text), `host must preserve: ${label}`).toBe(false);

      const harness = mountBridgeHarness();
      harness.dispatchUnhandledRejection(text);
      expect(harness.consoleMessages, `bridge.js unhandledrejection must report: ${label}`).toHaveLength(1);

      const err = new Error(text);
      err.stack = text;
      harness.dispatchErrorEvent({
        filename: "",
        message: text,
        error: err,
      });
      expect(harness.consoleMessages, `bridge.js error event must report: ${label}`).toHaveLength(2);

      harness.consoleError(text);
      expect(harness.consoleMessages, `bridge.js console.error must report: ${label}`).toHaveLength(3);
    }
  });

  it("AC-4: ViewBridgeSession filters pure extension console logs while keeping ResizeObserver filtering and real errors", async () => {
    const SHA_A = "a".repeat(64);
    const frame = document.createElement("iframe");
    document.body.appendChild(frame);
    const states: ViewSessionState[] = [];
    const context: PluginViewContext = { slot: "page", channelID: "ch_1", contextRevision: 1 };
    const instance: LoadedViewInstance = {
      targetKey: "channel::ch_1",
      target: { kind: "channel", channelID: "ch_1", sha: SHA_A },
      sha: SHA_A,
      reloadCount: 0,
      scheme: "light",
    };
    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => frame,
        getLive: () => ({ context, visible: true, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        handshakeTimeoutMs: 10_000,
      },
      (next) => states.push(next),
    );
    session.start();

    try {
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);

      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );

      const exchange = async (payload: Record<string, unknown>) => {
        const id = String(payload.id);
        port1.postMessage(payload);
        await vi.waitFor(() => {
          expect(replies.some((r) => r.id === id)).toBe(true);
        });
        return replies.find((r) => r.id === id)!;
      };

      await exchange({ id: "r1", op: "ready" });

      let seq = 0;
      for (const [, stack] of PURE_EXTENSION_STACKS) {
        await exchange({ id: `ext-${++seq}`, op: "console", text: stack });
      }
      await exchange({ id: "ro-1", op: "console", text: "ResizeObserver loop completed with undelivered notifications." });
      await exchange({ id: "ro-2", op: "console", text: "ResizeObserver loop limit exceeded" });
      expect(states.at(-1)?.logs).toEqual([]);

      const mixed = NON_IGNORED_ERRORS[0][1];
      const realErr = "TypeError: Cannot read properties of undefined";
      const multilineProse = "plugin operation failed\n    at chrome-extension://ext/injected.js:1:2";
      await exchange({ id: "mix-1", op: "console", text: mixed });
      await exchange({ id: "real-1", op: "console", text: realErr });
      await exchange({ id: "prose-1", op: "console", text: multilineProse });
      expect(states.at(-1)?.logs).toEqual([mixed, realErr, multilineProse]);
    } finally {
      session.dispose();
      frame.remove();
    }
  });
});
