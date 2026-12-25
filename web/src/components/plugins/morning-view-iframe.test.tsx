// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  buildIframeAllowAttr,
  InlinePluginFrame,
  MorningViewIframe,
  ViewErrorBoundary,
} from "@/components/plugins/morning-view-iframe";
import { chooseLocale } from "@/locales/locale-state";
import { pt } from "@/locales/plugins";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
}));

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  start() {}
  close() { this.closed = true; }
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

const SHA_A = "a".repeat(64);

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("MorningViewIframe, ViewErrorBoundary, and InlinePluginFrame", () => {
  it("enforces opaque sandbox='allow-scripts' and maps allow capabilities cleanly", () => {
    expect(buildIframeAllowAttr()).toBeUndefined();
    expect(buildIframeAllowAttr([])).toBeUndefined();
    expect(buildIframeAllowAttr(["media", "pointerLock", "fullscreen", "clipboard"])).toBe(
      "camera; microphone; pointer-lock; fullscreen; clipboard-read; clipboard-write",
    );

    const onReload = vi.fn();
    const onSwitchToDefaultView = vi.fn();
    const { container } = render(
      <MorningViewIframe
        frameKey="k1"
        title="Sales Report"
        src={`/api/v1/views/plugin/sales/main/${SHA_A}`}
        capabilities={["media", "clipboard"]}
        hasUpdate
        onReload={onReload}
        onSwitchToDefaultView={onSwitchToDefaultView}
        showControls
      />,
    );

    const iframe = container.querySelector("iframe") as HTMLIFrameElement;
    expect(iframe).not.toBeNull();
    expect(iframe.getAttribute("sandbox")).toBe("allow-scripts");
    expect(iframe.getAttribute("sandbox")).not.toContain("allow-same-origin");
    expect(iframe.getAttribute("referrerpolicy")).toBe("no-referrer");
    expect(iframe.getAttribute("allow")).toBe("camera; microphone; clipboard-read; clipboard-write");

    fireEvent.click(screen.getByRole("button", { name: pt("Reload") }));
    expect(onReload).toHaveBeenCalledTimes(1);
  });

  it("isolates a single crashed panel in ViewErrorBoundary without affecting siblings, ignores ResizeObserver noise, and recovers on retry", () => {
    chooseLocale("zh-Hans");
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});

    expect(
      ViewErrorBoundary.getDerivedStateFromError(
        new Error("ResizeObserver loop completed with undelivered notifications."),
      ),
    ).toEqual({ error: null });
    expect(
      ViewErrorBoundary.getDerivedStateFromError(new Error("ResizeObserver loop limit exceeded")),
    ).toEqual({ error: null });

    let shouldThrow = true;
    function CrashingPanel() {
      if (shouldThrow) throw new Error("Render explosion");
      return <div data-testid="recovered-panel">Recovered</div>;
    }

    const onRetry = vi.fn(() => {
      shouldThrow = false;
    });

    render(
      <div>
        <div data-testid="healthy-sibling">Healthy Sibling</div>
        <ViewErrorBoundary fallbackTitle="Broken Card" onRetry={onRetry}>
          <CrashingPanel />
        </ViewErrorBoundary>
      </div>,
    );

    expect(screen.getByTestId("healthy-sibling").textContent).toBe("Healthy Sibling");
    expect(screen.getByRole("alert").textContent).toContain("页面已停止工作");
    expect(screen.getByRole("alert").textContent).toContain("Broken Card");

    fireEvent.click(screen.getByRole("button", { name: pt("Reopen") }));
    expect(onRetry).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("recovered-panel").textContent).toBe("Recovered");
    errSpy.mockRestore();
  });

  it("triggers 10s ready timeout fallback on InlinePluginFrame without affecting sibling cards and retries cleanly", async () => {
    vi.useFakeTimers();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <div data-testid="sibling-card">Sibling OK</div>
        <InlinePluginFrame
          target={{ kind: "plugin", name: "slow-plugin", entryID: "card", sha: SHA_A }}
          title="Slow Card"
          context={{ slot: "entity.detail", isAdmin: false }}
          handshakeTimeoutMs={10_000}
        />
      </QueryClientProvider>,
    );

    expect(document.querySelectorAll("iframe")).toHaveLength(1);
    act(() => {
      vi.advanceTimersByTime(10_000);
    });

    expect(screen.getByTestId("sibling-card").textContent).toBe("Sibling OK");
    expect(screen.getByRole("alert").textContent).toContain(pt("HandshakeTimeoutDescription"));
    expect(document.querySelectorAll("iframe")).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: pt("Reopen") }));
    expect(document.querySelectorAll("iframe")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("does not truncate inline panel heights beyond 2400px (supports 3600px+ long reports)", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <InlinePluginFrame
          target={{ kind: "plugin", name: "long-report", entryID: "summary", sha: SHA_A }}
          title="Long Report"
          context={{ slot: "record.detail", tableID: "node_t1", rowID: "row_1", isAdmin: false }}
          containerDataAttr={{ "data-long-panel": "true" }}
        />
      </QueryClientProvider>,
    );

    const iframe = container.querySelector("iframe") as HTMLIFrameElement;
    const wrapper = container.querySelector('[data-long-panel="true"]') as HTMLElement;
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; error?: string }> = [];
    port1.onmessage = (event) => replies.push(event.data as never);

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "lifecycle", action: "ready" });
      port1.postMessage({ id: "h1", op: "ui", action: "setHeight", height: 4250 });
    });

    await waitFor(() => {
      expect(wrapper.style.height).toBe("4250px");
      expect(iframe.style.height).toBe("4250px");
    });
  });
});
