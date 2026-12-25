// @vitest-environment jsdom
import { act, render, screen } from "@testing-library/react";
import { useState, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { onUnauthorized } from "./api";
import { events, useEvents, type CloudEvent } from "./events";

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

/**
 * FakeSocket is the browser WebSocket edge: the test decides when the handshake opens, when a
 * frame arrives and when the connection drops, so no assertion depends on a real network or a sleep.
 */
class FakeSocket {
  static instances: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((message: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;

  constructor(readonly url: string) {
    FakeSocket.instances.push(this);
  }

  close() {}

  /** open is the server accepting the handshake. */
  open() {
    this.onopen?.();
  }

  emit(event: CloudEvent) {
    this.onmessage?.({ data: JSON.stringify(event) });
  }

  /** drop is the connection going away without a client-side close. */
  drop() {
    this.onclose?.();
  }
}

const cleanups: Array<() => void> = [];
let query: QueryClient;
function Session({children}: {children: ReactNode}) { return <QueryClientProvider client={query}>{children}</QueryClientProvider>; }

function subscribe(refetch: () => void) {
  const received: CloudEvent[] = [];
  function Subscriber() {
    useEvents(event => received.push(event), refetch);
    return null;
  }
  const view = render(<Subscriber />, { wrapper: Session });
  cleanups.push(view.unmount);
  return { received };
}

beforeEach(() => {
  delete window.morningBridge;
  query = new QueryClient({defaultOptions:{queries:{retry:false,staleTime:Infinity}}});
  query.setQueryData(["me"],{kind:"apikey",admin:true,apiKeyID:"key_admin"});
  FakeSocket.instances = [];
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", FakeSocket);
});

afterEach(() => {
  delete window.morningBridge;
  cleanups.splice(0).forEach((fn) => fn());
  query.clear();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

/** An event between the subscriber's first query and the socket handshake is not replayed by the socket. */
describe("EventStream", () => {
  it("refetches on the first open so an event published before it is not lost", () => {
    const server: string[] = ["m1"];
    let loaded: string[] = [];
    subscribe(() => {
      loaded = [...server];
    });

    loaded = [...server];
    server.push("m2");
    expect(loaded).toEqual(["m1"]);

    FakeSocket.instances[0].open();

    expect(loaded).toEqual(["m1", "m2"]);
  });

  it("re-reads when the server reports events dropped for a slow connection", () => {
    const server: string[] = ["m1"];
    let loaded: string[] = [];
    const { received } = subscribe(() => {
      loaded = [...server];
    });
    const gaps: CloudEvent[] = [];
    const offGap = events.onGap((event) => gaps.push(event));
    cleanups.push(offGap);
    const socket = FakeSocket.instances[0];
    socket.open();
    server.push("m2", "m3");

    socket.emit({ id: "gap-1", source: "/", type: "morning.events.gap", data: { dropped: 2 } });

    expect(loaded).toEqual(["m1", "m2", "m3"]);
    expect(received).toEqual([]);
    expect(gaps).toEqual([{ id: "gap-1", source: "/", type: "morning.events.gap", data: { dropped: 2 } }]);
    offGap();
    socket.emit({ id: "gap-2", source: "/", type: "morning.events.gap", data: { dropped: 4 } });
    expect(gaps).toHaveLength(1);
  });

  it("delivers messages while the connection stays open", () => {
    const { received } = subscribe(() => {});
    const socket = FakeSocket.instances[0];
    socket.open();

    socket.emit({ id: "e1", source: "/channels/ch_1", type: "message.created", data: { id: "m1" } });
    socket.emit({ id: "e2", source: "/channels/ch_1", type: "message.created", data: { id: "m2" } });

    expect(received.map((event) => event.id)).toEqual(["e1", "e2"]);
  });

  it("uses the bridge event channel in the app window", () => {
    let receive = (_value: string) => {};
    const channel = { close: vi.fn(), [Symbol.asyncIterator]: () => (async function* () {})() };
    window.morningBridge = {
      version: 1, localAdministrator: true, request: vi.fn(), stream: vi.fn(),
      channel: vi.fn((handler?: (value: string) => void) => { receive = handler ?? (() => {}); return channel; }) as unknown as NonNullable<Window["morningBridge"]>["channel"],
      events: vi.fn(async () => {}),
    };
    const { received } = subscribe(() => {});
    act(() => receive('{"type":"mygo:open"}'));
    expect(events.state).toBe("open");
    expect(events.offline).toBe(false);
    act(() => receive(JSON.stringify({ id: "bridge-event", source: "/channels/ch_1", type: "message.created", data: { id: "m1" } })));
    expect(received.map((event) => event.id)).toEqual(["bridge-event"]);
    act(() => receive('{"type":"mygo:close"}'));
    expect(events.state).toBe("closed");
    expect(events.offline).toBe(true);
    act(() => receive('{"type":"mygo:open"}'));
    expect(events.state).toBe("open");
    expect(events.offline).toBe(false);
    expect(FakeSocket.instances).toHaveLength(0);
  });

  it("marks download notices to appear without an entrance fade", () => {
    let receive = (_value: string) => {};
    const channel = { close: vi.fn(), [Symbol.asyncIterator]: () => (async function* () {})() };
    window.morningBridge = {
      version: 1, localAdministrator: true, request: vi.fn(), stream: vi.fn(),
      channel: vi.fn((handler?: (value: string) => void) => { receive = handler ?? (() => {}); return channel; }) as unknown as NonNullable<Window["morningBridge"]>["channel"],
      events: vi.fn(async () => {}),
    };
    subscribe(() => {});
    act(() => receive(JSON.stringify({ type: "mygo:download", message: "Downloaded report.pdf", action: "Show in Finder", path: "/tmp/Downloads/report.pdf" })));
    expect(toast.success).toHaveBeenCalledWith("Downloaded report.pdf", expect.objectContaining({ className: "download-notice" }));
  });

  it("recovers from an unavailable handshake, stops reconnecting on logout and opens again on login", async () => {
    let server = "before disconnect";
    function Conversation() {
      const [message, setMessage] = useState("waiting");
      useEvents(() => {}, () => setMessage(server));
      return <p>{message}</p>;
    }
    const view = render(<Conversation />, {wrapper: Session});
    act(() => FakeSocket.instances[0].drop());
    act(() => vi.advanceTimersByTime(2000));
    act(() => FakeSocket.instances.at(-1)!.open());
    expect(screen.getByText("before disconnect")).toBeTruthy();

    act(() => FakeSocket.instances.at(-1)!.drop());
    server = "published while disconnected";
    act(() => vi.advanceTimersByTime(2000));
    act(() => FakeSocket.instances.at(-1)!.open());
    expect(screen.getByText("published while disconnected")).toBeTruthy();
    expect(screen.queryByText("before disconnect")).toBeNull();
    act(() => FakeSocket.instances.at(-1)!.drop());
    await act(async () => { query.setQueryData(["me"], null); await vi.advanceTimersByTimeAsync(1); });
    const connections = FakeSocket.instances.length;
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(FakeSocket.instances).toHaveLength(connections);
    await act(async () => { query.setQueryData(["me"], { kind: "apikey", admin: true }); await vi.advanceTimersByTimeAsync(1); });
    server = "signed back in";
    act(() => FakeSocket.instances.at(-1)!.open());
    expect(screen.getByText("signed back in")).toBeTruthy();
    view.unmount();
  });

  it("shows events after the subscriber rerenders", () => {
    function Counted() {
      const [message, setMessage] = useState("waiting");
      useEvents(
        (event) => setMessage(event.id),
      );
      return <p>{message}</p>;
    }
    const view = render(<Counted />, {wrapper: Session});
    const socket = FakeSocket.instances[0];

    view.rerender(<Counted />);
    view.rerender(<Counted />);

    socket.open();

    view.rerender(<Counted />);
    act(() => socket.emit({ id: "visible-message", source: "/channels/ch_1", type: "message.created", data: { id: "m1" } }));
    expect(screen.getByText("visible-message")).toBeTruthy();
    view.unmount();
  });

  it("stops reconnecting and notifies unauthorized listeners when 2 consecutive handshake failures probe /api/v1/me -> 401", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 401 }));
    vi.stubGlobal("fetch", fetchMock);
    const unauthSpy = vi.fn();
    const offUnauth = onUnauthorized(unauthSpy);
    cleanups.push(offUnauth);

    subscribe(() => {});
    expect(FakeSocket.instances).toHaveLength(1);

    act(() => FakeSocket.instances[0].drop());
    expect(fetchMock).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(FakeSocket.instances).toHaveLength(2);

    await act(async () => {
      FakeSocket.instances[1].drop();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/v1/me",
      expect.objectContaining({ credentials: "include", signal: expect.any(AbortSignal) }),
    );
    expect(unauthSpy).toHaveBeenCalledTimes(1);
    expect(events.state).toBe("closed");
    expect(events.offline).toBe(false);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(FakeSocket.instances).toHaveLength(2);
  });

  it("continues exponential backoff reconnect when /api/v1/me returns 200 and resets handshake counter on open", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ code: "ok", data: { admin: true } }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const unauthSpy = vi.fn();
    const offUnauth = onUnauthorized(unauthSpy);
    cleanups.push(offUnauth);

    subscribe(() => {});
    expect(FakeSocket.instances).toHaveLength(1);

    act(() => FakeSocket.instances[0].drop());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(FakeSocket.instances).toHaveLength(2);

    await act(async () => {
      FakeSocket.instances[1].drop();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(unauthSpy).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(4000);
    });
    expect(FakeSocket.instances).toHaveLength(3);

    act(() => FakeSocket.instances[2].open());
    expect(events.state).toBe("open");

    act(() => FakeSocket.instances[2].drop());
    expect(fetchMock).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(FakeSocket.instances).toHaveLength(4);

    act(() => FakeSocket.instances[3].drop());
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("Wave B M3: aborts and ignores stale /api/v1/me 200 settlement after retryNow() opens connection #3", async () => {
    let resolveProbe!: (res: Response) => void;
    const signals: AbortSignal[] = [];
    const fetchMock = vi.fn((_url: string, init?: RequestInit) => {
      if (init?.signal) signals.push(init.signal);
      return new Promise<Response>((resolve) => {
        resolveProbe = resolve;
      });
    });
    vi.stubGlobal("fetch", fetchMock);
    const unauthSpy = vi.fn();
    cleanups.push(onUnauthorized(unauthSpy));

    subscribe(() => {});
    act(() => FakeSocket.instances[0].drop());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    expect(FakeSocket.instances).toHaveLength(2);

    act(() => FakeSocket.instances[1].drop());
    expect(fetchMock).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1600);
    });
    expect(events.bannerState).toBe("offline");

    act(() => events.retryNow());
    expect(FakeSocket.instances).toHaveLength(3);
    expect(signals[0]?.aborted).toBe(true);

    act(() => FakeSocket.instances[2].open());
    expect(events.state).toBe("open");

    await act(async () => {
      resolveProbe(new Response(JSON.stringify({ code: "ok", data: { admin: true } }), { status: 200 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });

    expect(FakeSocket.instances).toHaveLength(3);
    expect(events.state).toBe("open");
    expect(unauthSpy).not.toHaveBeenCalled();
  });

  it("Wave B M3: ignores stale /api/v1/me 401 settlement after retryNow() opens connection #3", async () => {
    let resolveProbe!: (res: Response) => void;
    const signals: AbortSignal[] = [];
    const fetchMock = vi.fn((_url: string, init?: RequestInit) => {
      if (init?.signal) signals.push(init.signal);
      return new Promise<Response>((resolve) => {
        resolveProbe = resolve;
      });
    });
    vi.stubGlobal("fetch", fetchMock);
    const unauthSpy = vi.fn();
    cleanups.push(onUnauthorized(unauthSpy));

    subscribe(() => {});
    act(() => FakeSocket.instances[0].drop());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    act(() => FakeSocket.instances[1].drop());
    expect(fetchMock).toHaveBeenCalledTimes(1);

    act(() => events.retryNow());
    expect(FakeSocket.instances).toHaveLength(3);
    expect(signals[0]?.aborted).toBe(true);

    act(() => FakeSocket.instances[2].open());
    expect(events.state).toBe("open");

    await act(async () => {
      resolveProbe(new Response(null, { status: 401 }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(events.state).toBe("open");
    expect(unauthSpy).not.toHaveBeenCalled();
  });

  it("Wave B M3: prevents concurrent duplicate /api/v1/me probes and aborts prior probe on retryNow() failure cycle", async () => {
    const signals: AbortSignal[] = [];
    const fetchMock = vi.fn((_url: string, init?: RequestInit) => {
      if (init?.signal) signals.push(init.signal);
      return new Promise<Response>(() => {});
    });
    vi.stubGlobal("fetch", fetchMock);

    subscribe(() => {});
    act(() => FakeSocket.instances[0].drop());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    act(() => FakeSocket.instances[1].drop());
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(signals).toHaveLength(1);
    expect(signals[0].aborted).toBe(false);

    act(() => events.retryNow());
    expect(signals[0].aborted).toBe(true);
    expect(FakeSocket.instances).toHaveLength(3);

    act(() => FakeSocket.instances[2].drop());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });
    act(() => FakeSocket.instances[3].drop());
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(signals[0].aborted).toBe(true);
    expect(signals[1].aborted).toBe(false);
  });
});
