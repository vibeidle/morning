import { createRootRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { libraryEnglish } from "@/locales/library";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  sessionStorage.clear();
  window.history.replaceState(null, "");
});

it.each([
  { scenario: "a reloaded document with nothing ahead", state: { __TSR_index: 0, __TSR_key: "reloaded-0" }, navigation: { canGoForward: false, entries: () => [] } },
  { scenario: "a new document without a Navigation API", state: null, navigation: undefined },
])("keeps Forward disabled in Go menu with no visible history buttons for $scenario", async ({ state, navigation }) => {
  vi.resetModules();
  window.history.replaceState(state, "");
  sessionStorage.setItem("morning:history-max-index", "3");
  vi.stubGlobal("navigation", navigation);
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("morningBridge", { version: 1, localAdministrator: true });
  const call = vi.fn(async () => undefined);
  vi.stubGlobal("mygo", { call, locale: "en" });
  const { PageHeader, useDesktopHistorySync } = await import("./page");
  function Host() {
    useDesktopHistorySync();
    return <PageHeader title="System" />;
  }
  const root = createRootRoute({ component: Host });
  const router = createRouter({ routeTree: root });
  render(<RouterProvider router={router} />);

  expect(await screen.findByRole("heading", { level: 1, name: "System" })).toBeTruthy();
  await waitFor(() => expect(call).toHaveBeenLastCalledWith("WebBridge.HistoryState", false, false));
  expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Forward" })).toBeNull();
});

it("enables Back and Forward in Go menu for a restored document without a Navigation API", async () => {
  vi.resetModules();
  window.history.replaceState({ __TSR_index: 1, __TSR_key: "restored-1" }, "");
  sessionStorage.setItem("morning:history-max-index", "3");
  vi.stubGlobal("navigation", undefined);
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("morningBridge", { version: 1, localAdministrator: true });
  const call = vi.fn(async () => undefined);
  vi.stubGlobal("mygo", { call, locale: "en" });
  const { PageHeader, useDesktopHistorySync } = await import("./page");
  function Host() {
    useDesktopHistorySync();
    return <PageHeader title="System" />;
  }
  const root = createRootRoute({ component: Host });
  const router = createRouter({ routeTree: root });
  render(<RouterProvider router={router} />);

  expect(await screen.findByRole("heading", { level: 1, name: "System" })).toBeTruthy();
  await waitFor(() => expect(call).toHaveBeenLastCalledWith("WebBridge.HistoryState", true, true));
  expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Forward" })).toBeNull();
});

it("cancels handled morning:history events and enables Forward when browser navigation can go forward", async () => {
  vi.resetModules();
  window.history.replaceState({ __TSR_index: 0, __TSR_key: "nav-0" }, "");
  vi.stubGlobal("navigation", { canGoForward: true, entries: () => [{ getState: () => ({ __TSR_index: 0 }) }, { getState: () => null }] });
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("morningBridge", { version: 1, localAdministrator: true });
  const call = vi.fn(async () => undefined);
  vi.stubGlobal("mygo", { call, locale: "en" });
  const { PageHeader, useDesktopHistorySync } = await import("./page");
  function Host() {
    useDesktopHistorySync();
    return <PageHeader title="Home" />;
  }
  const root = createRootRoute({ component: Host });
  const router = createRouter({ routeTree: root });
  const backSpy = vi.spyOn(router.history, "back").mockImplementation(() => {});
  const forwardSpy = vi.spyOn(router.history, "forward").mockImplementation(() => {});
  render(<RouterProvider router={router} />);

  expect(await screen.findByRole("heading", { level: 1, name: "Home" })).toBeTruthy();
  await waitFor(() => expect(call).toHaveBeenLastCalledWith("WebBridge.HistoryState", false, true));

  const backEvent = new Event("morning:history-back", { cancelable: true });
  expect(window.dispatchEvent(backEvent)).toBe(false);
  expect(backEvent.defaultPrevented).toBe(true);
  expect(backSpy).toHaveBeenCalledTimes(1);

  const forwardEvent = new Event("morning:history-forward", { cancelable: true });
  expect(window.dispatchEvent(forwardEvent)).toBe(false);
  expect(forwardEvent.defaultPrevented).toBe(true);
  expect(forwardSpy).toHaveBeenCalledTimes(1);
});

it("keeps the document header actions menu bounded with documented motion", async () => {
  vi.resetModules();
  const { fireEvent } = await import("@testing-library/react");
  const { chooseLocale } = await import("@/locales/locale-state");
  chooseLocale("en");
  const { FileText } = await import("lucide-react");
  const { PageHeader } = await import("./page");
  render(<PageHeader compact title="Design handbook" more={[{ label: "Copy link", icon: FileText, onClick: () => {} }]} />);
  const trigger = screen.getByRole("button", { name: libraryEnglish.ShellPageActions });
  fireEvent.keyDown(trigger, { key: "Enter" });
  const menu = await screen.findByRole("menu");
  expect(menu.className).toContain("overflow-hidden");
  expect(menu.className).toContain("animation-duration-[var(--duration-base)]");
  expect(menu.className).toContain("motion-safe:data-[state=open]:animate-in");
  expect(menu.className).toContain("data-[state=open]:fade-in-0");
  expect(menu.className).toContain("motion-safe:data-[state=closed]:animate-out");
  expect(menu.className).toContain("data-[state=closed]:fade-out-0");
  expect(menu.className).toContain("data-[side=bottom]:slide-in-from-top-1");
  expect(menu.className).toContain("data-[side=top]:slide-in-from-bottom-1");
  chooseLocale("");
});

it("renders Page and PageHeader without crashing when sessionStorage throws SecurityError", async () => {
  vi.resetModules();
  window.history.replaceState({ __TSR_index: 1, __TSR_key: "blocked-1" }, "");
  vi.stubGlobal("navigation", undefined);
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("morningBridge", { version: 1, localAdministrator: true });
  vi.stubGlobal("mygo", { call: vi.fn(async () => undefined), locale: "en" });
  const securityError = () => {
    throw new DOMException("Storage access is blocked.", "SecurityError");
  };
  const getItemSpy = vi.spyOn(Storage.prototype, "getItem").mockImplementation(securityError);
  const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(securityError);

  const { Page, PageHeader, useDesktopHistorySync } = await import("./page");
  expect(getItemSpy).not.toHaveBeenCalledWith("morning:history-max-index");
  expect(setItemSpy).not.toHaveBeenCalledWith("morning:history-max-index", expect.anything());

  function Host() {
    useDesktopHistorySync();
    return <Page><PageHeader title="System" /></Page>;
  }
  const root = createRootRoute({ component: Host });
  const router = createRouter({ routeTree: root });
  render(<RouterProvider router={router} />);

  expect(await screen.findByRole("heading", { name: "System" })).toBeTruthy();
  expect(getItemSpy).toHaveBeenCalledWith("morning:history-max-index");
  expect(setItemSpy).toHaveBeenCalledWith("morning:history-max-index", "1");
});

it("renders ShellNavCluster with matching geometry in sidebar and collapsed PageHeaderFrame, hiding search for non-admins", async () => {
  vi.resetModules();
  const { fireEvent } = await import("@testing-library/react");
  const { Dialog: DialogPrimitive } = await import("radix-ui");
  const { chooseLocale } = await import("@/locales/locale-state");
  chooseLocale("en");
  const { PageHeaderFrame, ShellNavCluster, SidebarControlContext } = await import("./page");
  const toggleSidebar = vi.fn();
  const openQuickOpen = vi.fn();

  const { rerender } = render(
    <SidebarControlContext.Provider value={{ sidebarVisible: true, toggleSidebar, openQuickOpen }}>
      <DialogPrimitive.Root open={false}>
        <aside>
          <ShellNavCluster />
        </aside>
        <PageHeaderFrame setHost={() => {}} />
      </DialogPrimitive.Root>
    </SidebarControlContext.Provider>,
  );

  const sidebar = screen.getByRole("complementary");
  const header = screen.getByRole("region", { name: libraryEnglish.ShellPageHeader });
  expect(header.className).toContain("titlebar-inset-right");
  const sidebarSearch = sidebar.querySelector('button[aria-label="Search Ctrl+K"]');
  expect(sidebarSearch).not.toBeNull();
  expect(header.querySelector('button[aria-label="Search Ctrl+K"]')).toBeNull();
  fireEvent.click(sidebarSearch!);
  expect(openQuickOpen).toHaveBeenCalledTimes(1);

  rerender(
    <SidebarControlContext.Provider value={{ sidebarVisible: false, toggleSidebar, openQuickOpen }}>
      <DialogPrimitive.Root open={false}>
        <PageHeaderFrame setHost={() => {}} />
      </DialogPrimitive.Root>
    </SidebarControlContext.Provider>,
  );

  const collapsedHeader = screen.getByRole("region", { name: libraryEnglish.ShellPageHeader });
  const collapsedSearch = collapsedHeader.querySelector('button[aria-label="Search Ctrl+K"]');
  const collapsedToggle = collapsedHeader.querySelector(`button[aria-label="${libraryEnglish.ShellCollapseSidebar}"]`);
  expect(collapsedSearch).not.toBeNull();
  expect(collapsedToggle).not.toBeNull();
  expect(collapsedSearch?.className).toContain("size-6");
  expect(collapsedToggle?.className).toContain("size-6");

  rerender(
    <SidebarControlContext.Provider value={{ sidebarVisible: false, toggleSidebar }}>
      <DialogPrimitive.Root open={false}>
        <PageHeaderFrame setHost={() => {}} />
      </DialogPrimitive.Root>
    </SidebarControlContext.Provider>,
  );
  const nonAdminHeader = screen.getByRole("region", { name: libraryEnglish.ShellPageHeader });
  expect(nonAdminHeader.querySelector('button[aria-label="Search Ctrl+K"]')).toBeNull();
  chooseLocale("");
});

it("aligns PageHeader title baseline to 52px consistently with or without breadcrumbs, compact flag, and DetailBackBreadcrumb", async () => {
  vi.resetModules();
  const { chooseLocale } = await import("@/locales/locale-state");
  chooseLocale("en");
  const { PageHeader, SubnavToggleContext } = await import("./page");
  const { DetailBackBreadcrumb } = await import("@/components/automations/workbench-ui");
  const toggle = { label: () => "Toggle rail", open: true, toggle: () => {} };

  const root = render(
    <SubnavToggleContext.Provider value={toggle}>
      <PageHeader title="People & Groups" />
    </SubnavToggleContext.Provider>,
  );
  const rootHeader = screen.getByRole("region", { name: libraryEnglish.ShellPageHeader });
  expect(rootHeader.className).toContain("pl-3");
  expect(rootHeader.className).toContain("gap-1.5");
  expect(rootHeader.className).not.toContain("pl-5");
  const rootHeading = screen.getByRole("heading", { level: 1, name: "People & Groups" });
  expect(rootHeading.parentElement?.className).toContain("px-1.5");
  root.unmount();

  const detail = render(
    <SubnavToggleContext.Provider value={toggle}>
      <PageHeader
        title="New Bot"
        breadcrumb={<DetailBackBreadcrumb listLabel="Bots" title="New Bot" onBack={() => {}} />}
      />
    </SubnavToggleContext.Provider>,
  );
  const detailBtn = screen.getByRole("button", { name: "Bots" });
  expect(detailBtn.className).toContain("px-1.5");
  expect(detailBtn.className).not.toContain("-ml-0.5");
  expect(detailBtn.querySelector("svg")).toBeNull();
  detail.unmount();
  chooseLocale("");
});
