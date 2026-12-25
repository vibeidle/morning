// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider, useBlocker } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AppLayout } from "./app-layout";
import { LanguageMenu } from "./language-menu";
import { events } from "@/lib/events";
import { chooseLocale, getLocale } from "@/locales/locale-state";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
  window.matchMedia = ((media: string) => ({
    matches: true,
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("@/components/ui/menu", () => ({
  DropdownMenu: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  DropdownMenuTrigger: ({ children }: { children: React.ReactNode }) => children,
  DropdownMenuContent: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  DropdownMenuLabel: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  DropdownMenuItem: ({ children, onSelect }: { children: React.ReactNode; onSelect?: () => void }) => <button onClick={onSelect}>{children}</button>,
  DropdownMenuRadioGroup: ({ children, value, onValueChange }: { children: React.ReactNode; value: string; onValueChange?: (value: string) => void }) => (
    <div data-testid="radio-group" data-value={value} onClick={event => {
      const target = (event.target as HTMLElement).closest<HTMLElement>("[data-radio-value]");
      if (target) onValueChange?.(target.dataset.radioValue!);
    }}>{children}</div>
  ),
  DropdownMenuRadioItem: ({ children, value }: { children: React.ReactNode; value: string }) => (
    <button type="button" role="menuitemradio" data-radio-value={value}>{children}</button>
  ),
  DropdownMenuSeparator: () => <hr />,
}));

beforeEach(() => {
  delete (window as Window & { mygo?: unknown }).mygo;
  chooseLocale("zh-Hans");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  delete (window as Window & { mygo?: unknown }).mygo;
  delete window.__morningCheckLeave;
  chooseLocale("");
});

it("switches language live in a browser without calling WebBridge", () => {
  render(<LanguageMenu />);
  expect(getLocale()).toBe("zh-Hans");
  fireEvent.click(screen.getByRole("menuitemradio", { name: "English" }));
  expect(getLocale()).toBe("en");
  expect(document.documentElement.lang).toBe("en");
  expect(screen.getByTestId("radio-group").getAttribute("data-value")).toBe("en");
});

it("keeps the original choice in the app window when restart confirmation is cancelled", async () => {
  let storedChoice = "zh-Hans";
  const call = vi.fn(async (method: string) => {
    if (method === "WebBridge.LocaleChoice") return storedChoice;
    if (method === "WebBridge.SetLocale") return undefined;
    return undefined;
  });
  Object.defineProperty(window, "mygo", { configurable: true, value: { locale: "zh-Hans", call } });

  render(<LanguageMenu />);
  await waitFor(() => expect(screen.getByTestId("radio-group").getAttribute("data-value")).toBe("zh-Hans"));

  fireEvent.click(screen.getByRole("menuitemradio", { name: "English" }));
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.SetLocale", "en"));
  await waitFor(() => expect(screen.getByTestId("radio-group").getAttribute("data-value")).toBe("zh-Hans"));
  expect(document.documentElement.lang).toBe("zh-CN");
  expect(storedChoice).toBe("zh-Hans");
});

it("runs active route leave guards from window.__morningCheckLeave", async () => {
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  let blocked = true;
  function DirtyPage() {
    useBlocker({ shouldBlockFn: () => blocked, enableBeforeUnload: true });
    return <h1>Unsaved draft</h1>;
  }
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  query.setQueryData(["me"], { kind: "apikey", channelPermissions: [{ channelID: "ch_one", readOnly: true }] });
  query.setQueryData(["channels"], [{ id: "ch_one", type: "mock", name: "Account" }]);
  const root = createRootRoute({ component: AppLayout });
  const route = createRoute({ getParentRoute: () => root, path: "/channels", component: DirtyPage });
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: ["/channels"] }) });

  render(<QueryClientProvider client={query}><RouterProvider router={router} /></QueryClientProvider>);
  await screen.findByText("Unsaved draft");
  expect(typeof window.__morningCheckLeave).toBe("function");

  expect(await window.__morningCheckLeave!()).toBe(false);
  blocked = false;
  expect(await window.__morningCheckLeave!()).toBe(true);
});
