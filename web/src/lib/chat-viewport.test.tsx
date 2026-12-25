// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Message } from "@/lib/api";
import type { useChatHistory } from "@/lib/chat-history";
import { useChatViewport } from "@/lib/chat-viewport";

vi.hoisted(() => {
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

type HistoryShape = ReturnType<typeof useChatHistory>;

function makeMessage(id: string): Message {
  return {
    id,
    channelID: "ch_1",
    sessionID: "room",
    type: "text",
    content: `msg-${id}`,
    time: "2026-10-01T09:00:00Z",
    isSelf: false,
  };
}

function makeHistory(overrides: {
  items: Message[];
  isSuccess: boolean;
  hasNextPage: boolean;
  atNewest?: boolean;
  fetchNextPage: ReturnType<typeof vi.fn>;
}): HistoryShape {
  return {
    locating: false,
    jumpingDate: false,
    strictRange: false,
    filtered: false,
    dateFallback: false,
    target: { data: undefined, error: null, isPending: false } as unknown as HistoryShape["target"],
    session: { data: undefined, isError: false } as unknown as HistoryShape["session"],
    messages: {
      isSuccess: overrides.isSuccess,
      isFetching: false,
      isError: false,
      isFetchNextPageError: false,
      isFetchPreviousPageError: false,
      hasNextPage: overrides.hasNextPage,
      hasPreviousPage: false,
      fetchNextPage: overrides.fetchNextPage,
      fetchPreviousPage: vi.fn(),
      data: { pages: [] },
    } as unknown as HistoryShape["messages"],
    items: overrides.items,
    source: "",
    atNewest: overrides.atNewest ?? overrides.isSuccess,
    failure: null,
    sourceConflict: false,
    scanned: { current: 1 },
    key: ["messages", "ch_1", "room", "latest"],
  };
}

function ViewportHarness({ history }: { history: HistoryShape }) {
  const { scroller, content, topSentinel, bottomSentinel, scrollEvents } = useChatViewport(history, undefined);
  return (
    <div ref={scroller} aria-label="viewport" {...scrollEvents}>
      <div ref={topSentinel} data-testid="top-sentinel" />
      <div ref={content}>
        {history.items.map((item) => (
          <div key={item.id} data-mid={item.id}>
            {item.content}
          </div>
        ))}
      </div>
      <div ref={bottomSentinel} data-testid="bottom-sentinel" />
    </div>
  );
}

describe("useChatViewport", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("ignores stale edge.top on initial load when anchored at the bottom of a tall scroller, and fetches once scrolled near top", () => {
    let emit!: (entries: Partial<IntersectionObserverEntry>[]) => void;
    vi.stubGlobal("IntersectionObserver", class {
      constructor(callback: (entries: Partial<IntersectionObserverEntry>[]) => void) {
        emit = callback;
      }
      observe() {}
      disconnect() {}
    });

    const fetchNextPage = vi.fn();
    const pendingHistory = makeHistory({ items: [], isSuccess: false, hasNextPage: false, fetchNextPage });
    const { rerender } = render(<ViewportHarness history={pendingHistory} />);

    const viewport = screen.getByLabelText("viewport");
    const topSentinel = screen.getByTestId("top-sentinel");
    Object.defineProperties(viewport, {
      scrollHeight: { configurable: true, value: 2400 },
      clientHeight: { configurable: true, value: 600 },
    });

    act(() => emit([{ target: topSentinel, isIntersecting: true }]));
    expect(fetchNextPage).not.toHaveBeenCalled();

    const loadedHistory = makeHistory({
      items: [makeMessage("m1"), makeMessage("m2")],
      isSuccess: true,
      hasNextPage: true,
      fetchNextPage,
    });
    rerender(<ViewportHarness history={loadedHistory} />);

    expect(viewport.scrollTop).toBe(2400);
    expect(fetchNextPage).not.toHaveBeenCalled();

    act(() => emit([{ target: topSentinel, isIntersecting: false }]));
    viewport.scrollTop = 400;
    fireEvent.scroll(viewport);
    act(() => emit([{ target: topSentinel, isIntersecting: true }]));

    expect(fetchNextPage).toHaveBeenCalledTimes(1);
  });

  it("still fetches older pages when a single page is shorter than the viewport", () => {
    let emit!: (entries: Partial<IntersectionObserverEntry>[]) => void;
    vi.stubGlobal("IntersectionObserver", class {
      constructor(callback: (entries: Partial<IntersectionObserverEntry>[]) => void) {
        emit = callback;
      }
      observe() {}
      disconnect() {}
    });

    const fetchNextPage = vi.fn();
    const pendingHistory = makeHistory({ items: [], isSuccess: false, hasNextPage: false, fetchNextPage });
    const { rerender } = render(<ViewportHarness history={pendingHistory} />);

    const viewport = screen.getByLabelText("viewport");
    const topSentinel = screen.getByTestId("top-sentinel");
    Object.defineProperties(viewport, {
      scrollHeight: { configurable: true, value: 400 },
      clientHeight: { configurable: true, value: 600 },
    });

    act(() => emit([{ target: topSentinel, isIntersecting: true }]));

    const loadedHistory = makeHistory({
      items: [makeMessage("m1")],
      isSuccess: true,
      hasNextPage: true,
      fetchNextPage,
    });
    rerender(<ViewportHarness history={loadedHistory} />);

    expect(fetchNextPage).toHaveBeenCalledTimes(1);
  });
});
