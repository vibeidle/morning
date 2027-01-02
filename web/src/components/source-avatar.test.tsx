// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { SourceAvatar } from "./source-avatar";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("SourceAvatar shared IntersectionObserver", () => {
  it("shares a single IntersectionObserver across many avatars and unobserves on intersection and unmount", async () => {
    let instances = 0;
    let lastOptions: IntersectionObserverInit | undefined;
    let trigger!: IntersectionObserverCallback;
    const observed = new Set<Element>();
    const unobserved: Element[] = [];

    class FakeIntersectionObserver implements IntersectionObserver {
      readonly root = null;
      readonly rootMargin = "200px";
      readonly scrollMargin = "0px";
      readonly thresholds = [0];
      constructor(cb: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        instances += 1;
        trigger = cb;
        lastOptions = options;
      }
      observe(target: Element) {
        observed.add(target);
      }
      unobserve(target: Element) {
        observed.delete(target);
        unobserved.push(target);
      }
      disconnect() {
        observed.clear();
      }
      takeRecords(): IntersectionObserverEntry[] {
        return [];
      }
    }

    vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
    const get = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { id: "c1", avatarURL: "https://example.test/c1.png" } },
      response: new Response(null, { status: 200 }),
    } as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <SourceAvatar channelID="ch_1" contactID="c1" name="Alice" id="c1" size={28} />
        <SourceAvatar channelID="ch_1" contactID="c2" name="Bob" id="c2" size={28} />
        <SourceAvatar channelID="ch_1" groupID="g1" name="Team" id="g1" size={28} />
      </QueryClientProvider>,
    );

    expect(instances).toBe(1);
    expect(lastOptions).toEqual({ rootMargin: "200px" });
    expect(observed.size).toBe(3);
    expect(get).not.toHaveBeenCalled();

    const [firstEl] = Array.from(observed);
    act(() => {
      trigger([{ target: firstEl, isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver);
    });

    await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    expect(unobserved).toContain(firstEl);
    expect(observed.size).toBe(2);

    view.unmount();
    expect(observed.size).toBe(0);
    expect(unobserved.length).toBeGreaterThanOrEqual(3);
    queryClient.clear();
  });

  it("renders prefetched avatarURL directly without observer registration or directory requests", () => {
    let instances = 0;
    class FakeIntersectionObserver {
      constructor() {
        instances += 1;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
    const get = vi.spyOn(client, "GET");

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <SourceAvatar
          channelID="ch_1"
          contactID="c1"
          avatarURL="https://example.test/direct.png"
          prefetched
          name="Alice"
          id="s1"
          size={28}
        />
      </QueryClientProvider>,
    );

    expect(instances).toBe(0);
    expect(get).not.toHaveBeenCalled();
    expect(view.container.querySelector("img")?.getAttribute("src")).toBe("https://example.test/direct.png");
    queryClient.clear();
  });
});
