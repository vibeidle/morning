// @vitest-environment jsdom
import { act, cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { AppLayout } from "./app-layout";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({
    matches: media.includes("min-width: 720px"),
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

beforeEach(() => {
  chooseLocale("en");
  events.setState("closed", false);
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  events.setState("closed", false);
  delete window.morningBridge;
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("debounces the offline pill, preserves page drafts, and fades recovery after reconnect", async () => {
  let receive = (_value: string) => {};
  const channel = { close: vi.fn(), [Symbol.asyncIterator]: () => (async function* () {})() };
  window.morningBridge = {
    version: 1,
    localAdministrator: true,
    request: vi.fn(),
    stream: vi.fn(),
    channel: vi.fn((handler?: (value: string) => void) => {
      receive = handler ?? (() => {});
      return channel;
    }) as unknown as NonNullable<Window["morningBridge"]>["channel"],
    events: vi.fn(async () => {}),
  };
  vi.spyOn(client, "GET").mockResolvedValue({ data: { code: "ok", data: { items: [], pagination: {} } }, response: new Response() } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true, apiKeyID: "key_admin" });
  query.setQueryData(["morning"], { name: "Studio Mac" });

  function DraftChild() {
    return <textarea aria-label="Draft field" defaultValue="Kept during outage" />;
  }
  const root = createRootRoute({ component: AppLayout });
  const index = createRoute({ getParentRoute: () => root, path: "/", component: DraftChild });
  const router = createRouter({ routeTree: root.addChildren([index]), history: createMemoryHistory({ initialEntries: ["/"] }) });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  const input = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Draft field" });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });

  act(() => receive('{"type":"mygo:open"}'));
  expect(screen.queryByText(shellText("ShellOfflinePill"))).toBeNull();

  act(() => receive('{"type":"mygo:close"}'));
  act(() => { vi.advanceTimersByTime(1000); });
  expect(screen.queryByText(shellText("ShellOfflinePill"))).toBeNull();

  act(() => { vi.advanceTimersByTime(600); });
  expect(screen.getByText(shellText("ShellOfflinePill"))).toBeTruthy();
  expect(input.isConnected).toBe(true);
  expect(input.value).toBe("Kept during outage");

  act(() => receive('{"type":"mygo:open"}'));
  expect(screen.getByText(shellText("ShellRecoveredPill"))).toBeTruthy();
  expect(input.isConnected).toBe(true);
  expect(input.value).toBe("Kept during outage");

  act(() => { vi.advanceTimersByTime(2100); });
  expect(screen.queryByText(shellText("ShellRecoveredPill"))).toBeNull();
  expect(screen.queryByText(shellText("ShellOfflinePill"))).toBeNull();
});
