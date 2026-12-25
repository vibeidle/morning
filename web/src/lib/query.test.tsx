import { act, renderHook, waitFor } from "@testing-library/react";
import { InfiniteQueryObserver, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { expect, it, vi } from "vitest";
import type { PropsWithChildren } from "react";
import type { Page } from "./api";
import { CursorTracker, readAllPages, useCursorList, useNewestList } from "./query";

it("refetches evicted pages and navigates back through previously read cursors", async () => {
  const client = new QueryClient();
  const trackers = { before: new CursorTracker("before"), after: new CursorTracker("after") };
  type Param = { cursor: string; direction: "before" | "after" } | undefined;
  const observer = new InfiniteQueryObserver(client, {
    queryKey: ["eviction"], initialPageParam: undefined as Param, maxPages: 8, retry: false,
    queryFn: async ({ pageParam }) => {
      const n = Number(pageParam?.cursor ?? 0);
      const page = cursorPage([String(n)], {
        has_more_before: true, before_cursor: String(n + 1),
        has_more_after: n > 0, after_cursor: n > 0 ? String(n - 1) : undefined,
      });
      const tracker = trackers[pageParam?.direction ?? "before"];
      if (!pageParam) tracker.reset();
      return tracker.accept(page, pageParam?.cursor);
    },
    getNextPageParam: (p): Param => ({ cursor: p.pagination.before_cursor!, direction: "before" }),
    getPreviousPageParam: (p): Param => p.pagination.after_cursor ? { cursor: p.pagination.after_cursor, direction: "after" } : undefined,
  });
  try {
    await observer.refetch();
    for (let i = 0; i < 9; i++) await observer.fetchNextPage();
    expect(observer.getCurrentResult().data?.pages[0].items).toEqual(["2"]);
    await observer.refetch();
    expect(observer.getCurrentResult().error).toBeNull();
    for (let i = 0; i < 2; i++) await observer.fetchPreviousPage();
    expect(observer.getCurrentResult().data?.pages[0].items).toEqual(["0"]);
    for (let i = 0; i < 2; i++) await observer.fetchNextPage();
    for (let i = 0; i < 2; i++) await observer.fetchPreviousPage();
    expect(observer.getCurrentResult().error).toBeNull();
    expect(observer.getCurrentResult().data?.pages[0].items).toEqual(["0"]);
  } finally {
    client.clear();
  }
});

it("starts at END and reverses each ascending page while loading toward the beginning", async () => {
  const pages: Record<string, Page<string>> = {
    END: { items: ["c", "d"], pagination: { has_more_before: true, has_more_after: false, before_cursor: "before-c" } },
    "before-c": { items: ["a", "b"], pagination: { has_more_before: false, has_more_after: true, after_cursor: "after-b" } },
  };
  const fetchPage = vi.fn(async (before: string) => pages[before]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useNewestList(["test"], fetchPage), { wrapper });
  await waitFor(() => expect(result.current.items).toEqual(["d", "c"]));
  await act(() => result.current.fetchNextPage());
  await waitFor(() => expect(result.current.items).toEqual(["d", "c", "b", "a"]));
  expect(result.current.hasNextPage).toBe(false);
  expect(pages.END.items).toEqual(["c", "d"]);
  unmount();
  client.clear();
});

function cursorPage(items: string[], pagination: Partial<Page<string>["pagination"]>): Page<string> {
  return { items, pagination: { has_more_before: false, has_more_after: false, ...pagination } };
}

it("stops on a repeated cursor without dropping loaded pages", async () => {
  const pages: Record<string, Page<string>> = {
    END: cursorPage(["d"], { has_more_before: true, before_cursor: "A" }),
    A: cursorPage(["c"], { has_more_before: true, before_cursor: "A" }),
  };
  const fetchPage = vi.fn(async (before: string) => pages[before]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useNewestList(["repeat"], fetchPage), { wrapper });
  await waitFor(() => expect(result.current.items).toEqual(["d"]));
  await act(() => result.current.fetchNextPage());
  await waitFor(() => expect(result.current.isError).toBe(true));
  expect(result.current.items).toEqual(["d"]);
  unmount();
  client.clear();
});

it("stops on a multi-page loop A-B-A", async () => {
  const pages: Record<string, Page<string>> = {
    END: cursorPage(["d"], { has_more_before: true, before_cursor: "A" }),
    A: cursorPage(["c"], { has_more_before: true, before_cursor: "B" }),
    B: cursorPage(["b"], { has_more_before: true, before_cursor: "A" }),
  };
  const fetchPage = vi.fn(async (before: string) => pages[before]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useNewestList(["loop"], fetchPage), { wrapper });
  await waitFor(() => expect(result.current.items).toEqual(["d"]));
  await act(() => result.current.fetchNextPage());
  await waitFor(() => expect(result.current.items).toEqual(["d", "c"]));
  await act(() => result.current.fetchNextPage());
  await waitFor(() => expect(result.current.isError).toBe(true));
  expect(result.current.items).toEqual(["d", "c"]);
  unmount();
  client.clear();
});

it("stops on a longer loop A-B-C-B", async () => {
  const pages: Record<string, Page<string>> = {
    "": cursorPage(["a"], { has_more_after: true, after_cursor: "A" }),
    A: cursorPage(["b"], { has_more_after: true, after_cursor: "B" }),
    B: cursorPage(["c"], { has_more_after: true, after_cursor: "C" }),
    C: cursorPage(["x"], { has_more_after: true, after_cursor: "B" }),
  };
  const fetchPage = vi.fn(async (after?: string) => pages[after ?? ""]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useCursorList(["loop3"], fetchPage), { wrapper });
  await waitFor(() => expect(result.current.items).toEqual(["a"]));
  for (const expected of [["a", "b"], ["a", "b", "c"]]) {
    await act(() => result.current.fetchNextPage());
    await waitFor(() => expect(result.current.items).toEqual(expected));
  }
  await act(() => result.current.fetchNextPage());
  await waitFor(() => expect(result.current.isError).toBe(true));
  expect(result.current.items).toEqual(["a", "b", "c"]);
  unmount();
  client.clear();
});

it("rejects an empty continuation and keeps loaded items", async () => {
  const pages: Record<string, Page<string>> = {
    "": cursorPage(["a"], { has_more_after: true, after_cursor: "B" }),
    B: cursorPage([], { has_more_after: true, after_cursor: "C" }),
  };
  const fetchPage = vi.fn(async (after?: string) => pages[after ?? ""]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  const { result, unmount } = renderHook(() => useCursorList(["empty"], fetchPage), { wrapper });
  await waitFor(() => expect(result.current.items).toEqual(["a"]));
  await act(() => result.current.fetchNextPage());
  await waitFor(() => expect(result.current.isError).toBe(true));
  expect(result.current.items).toEqual(["a"]);
  unmount();
  client.clear();
});

it("readAllPages stops on a repeated cursor", async () => {
  const pages: Record<string, Page<string>> = {
    "": cursorPage(["a"], { has_more_after: true, after_cursor: "A" }),
    A: cursorPage(["b"], { has_more_after: true, after_cursor: "A" }),
  };
  const fetchPage = vi.fn(async (after?: string) => pages[after ?? ""]);
  await expect(readAllPages(fetchPage)).rejects.toThrow("来源分页游标重复或成环");
});
