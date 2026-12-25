import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "../api";
import { ViewBridgeSession } from "./session";
import type { LoadedViewInstance, PluginViewContext } from "./types";

interface JSXRuntimeModule {
  createElement: (type: unknown, props: Record<string, unknown> | null, ...children: unknown[]) => unknown;
  createRoot: (container: HTMLElement) => { render: (vnode: unknown) => void; unmount: () => void };
  PureComponent: new (props: Record<string, unknown>) => {
    props: Record<string, unknown>;
    state: Record<string, unknown>;
    setState: (
      update: Record<string, unknown> | ((prev: Record<string, unknown>) => Record<string, unknown>),
      cb?: () => void,
    ) => void;
    render(): unknown;
  };
  useState: <T>(initial: T) => [T, (next: T | ((prev: T) => T)) => void];
}

async function loadBuiltinJSXRuntime(): Promise<JSXRuntimeModule> {
  const source = readFileSync(
    resolve(process.cwd(), "../internal/base/pluginview/jsx_runtime.js"),
    "utf8",
  );
  const dataURL = `data:text/javascript;base64,${Buffer.from(source, "utf8").toString("base64")}`;
  return (await import(/* @vite-ignore */ dataURL)) as unknown as JSXRuntimeModule;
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

function createPortPair(): [MockPort, MockPort] {
  const a = new MockPort();
  const b = new MockPort();
  a.peer = b;
  b.peer = a;
  return [a, b];
}

describe("Phase 3D M3: ViewBridgeSession forwards iframe console errors to plugin logs API", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("posts duplicate iframe console errors with frame and file:line:col to POST /api/v1/plugins/{name}/logs", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: { code: "ok" },
      error: undefined,
      response: new Response(JSON.stringify({ code: "ok" }), { status: 200 }),
    } as never);

    const iframe = document.createElement("iframe");
    document.body.appendChild(iframe);
    const context: PluginViewContext = { slot: "page", contextRevision: 1, isAdmin: true };
    const instance: LoadedViewInstance = {
      targetKey: "plugin:demo-logs/main",
      target: { kind: "plugin", name: "demo-logs", entryID: "main", sha: "a".repeat(64) },
      sha: "a".repeat(64),
      reloadCount: 0,
      scheme: "light",
    };

    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => iframe,
        getLive: () => ({
          context,
          visible: true,
          zone: "main",
          allowSuggestions: false,
          options: {},
        }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        handshakeTimeoutMs: 0,
      },
      () => {},
    );
    session.start();

    const [hostPort, childPort] = createPortPair();
    window.dispatchEvent(
      new MessageEvent("message", {
        data: { type: "morning-plugin-connect" },
        source: iframe.contentWindow,
        ports: [hostPort as unknown as MessagePort],
      }),
    );

    childPort.postMessage({ id: "1", op: "lifecycle", action: "ready" });
    childPort.postMessage({ id: "2", op: "lifecycle", action: "console", text: "src/app.tsx:4:2 boom" });
    childPort.postMessage({ id: "3", op: "lifecycle", action: "console", text: "src/app.tsx:4:2 boom" });

    await new Promise((r) => setTimeout(r, 10));

    expect(postSpy).toHaveBeenCalledTimes(2);
    for (const call of postSpy.mock.calls) {
      expect(call[0]).toBe("/api/v1/plugins/{name}/logs");
      expect(call[1]).toEqual({
        params: { path: { name: "demo-logs" } },
        body: {
          level: "error",
          frame: "main",
          location: "src/app.tsx:4:2",
          message: "src/app.tsx:4:2 boom",
        },
      });
    }

    session.dispose();
    iframe.remove();
  });
});

describe("Phase 3D M5: Built-in jsx_runtime PureComponent state updates", () => {
  it("updates PureComponent counter from 0 to 1 on click and skips no-op updates", async () => {
    const { createElement, createRoot, PureComponent } = await loadBuiltinJSXRuntime();
    let renders = 0;

    class PureCounter extends PureComponent {
      constructor(props: Record<string, unknown>) {
        super(props);
        this.state = { count: 0 };
      }
      render() {
        renders += 1;
        return createElement(
          "div",
          null,
          createElement("span", { id: "pure-val" }, String((this.state as { count: number }).count)),
          createElement(
            "button",
            {
              id: "pure-inc",
              onClick: () =>
                this.setState((prev) => ({ count: Number(prev.count) + 1 })),
            },
            "Inc",
          ),
          createElement(
            "button",
            {
              id: "pure-noop",
              onClick: () =>
                this.setState((prev) => ({ count: Number(prev.count) })),
            },
            "Noop",
          ),
        );
      }
    }

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    root.render(createElement(PureCounter, null));

    expect(container.querySelector("#pure-val")?.textContent).toBe("0");
    expect(renders).toBe(1);

    (container.querySelector("#pure-inc") as HTMLButtonElement).click();
    await Promise.resolve();
    await Promise.resolve();

    expect(container.querySelector("#pure-val")?.textContent).toBe("1");
    expect(renders).toBe(2);

    (container.querySelector("#pure-noop") as HTMLButtonElement).click();
    await Promise.resolve();
    await Promise.resolve();

    expect(container.querySelector("#pure-val")?.textContent).toBe("1");
    expect(renders).toBe(2);

    root.unmount();
    container.remove();
  });

  it("updates function component counter with useState from 0 to 1 on click", async () => {
    const { createElement, createRoot, useState } = await loadBuiltinJSXRuntime();
    function FnCounter() {
      const [count, setCount] = useState(0);
      return createElement(
        "button",
        { id: "fn-inc", onClick: () => setCount((c) => c + 1) },
        String(count),
      );
    }

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    root.render(createElement(FnCounter, null));

    const btn = container.querySelector("#fn-inc") as HTMLButtonElement;
    expect(btn.textContent).toBe("0");

    btn.click();
    await Promise.resolve();
    await Promise.resolve();

    expect(btn.textContent).toBe("1");

    root.unmount();
    container.remove();
  });
});
