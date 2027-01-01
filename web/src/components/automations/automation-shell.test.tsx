import * as DialogPrimitive from "@radix-ui/react-dialog";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { HeaderLocation, PageHeaderFrame, RegisterSubnavToggleContext, type SubnavToggle } from "@/components/layout/page";
import { chooseLocale } from "@/locales/locale-state";
import {
  AutomationWorkbenchLayout,
  RailItem,
  RailSection,
  useDetailEscapeBack,
} from "./automation-shell";
import { CollapsibleGroupBar, DetailStepper, WorkbenchTableToolbar, WorkbenchToolbarNewButton } from "./workbench-ui";

afterEach(() => {
  chooseLocale("zh-Hans");
  cleanup();
  vi.restoreAllMocks();
});

describe("AutomationWorkbenchLayout shell contract", () => {
  it("anchors the <960px slide-over drawer and backdrop inside the post-header body below the 44px PageHeader instead of viewport fixed y=0", async () => {
    const prevMatchMedia = window.matchMedia;
    Object.defineProperty(window, "matchMedia", {
      writable: true,
      configurable: true,
      value: (query: string) =>
        ({
          matches: false,
          media: query,
          onchange: null,
          addEventListener: vi.fn(),
          removeEventListener: vi.fn(),
          addListener: vi.fn(),
          removeListener: vi.fn(),
          dispatchEvent: vi.fn(),
        }) as unknown as MediaQueryList,
    });

    try {
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

      function Harness() {
        const [host, setHost] = useState<HTMLDivElement | null>(null);
        const [subnav, setSubnav] = useState<SubnavToggle | undefined>();
        return (
          <DialogPrimitive.Root>
            <RegisterSubnavToggleContext.Provider value={setSubnav}>
              <div className="flex h-[900px] w-[640px] flex-col">
                <PageHeaderFrame setHost={setHost} />
                <div className="min-h-0 flex-1 overflow-auto">
                  <HeaderLocation.Provider value={host}>
                    <AutomationWorkbenchLayout
                      activeView="attention"
                      mode="detail"
                      headerTitle="待确认"
                      headerActions={
                        <button type="button" onClick={() => subnav?.toggle()}>
                          展开导航
                        </button>
                      }
                      filterSections={<div>侧栏筛选</div>}
                    >
                      <div>工作区正文</div>
                    </AutomationWorkbenchLayout>
                  </HeaderLocation.Provider>
                </div>
              </div>
            </RegisterSubnavToggleContext.Provider>
          </DialogPrimitive.Root>
        );
      }

      const rootRoute = createRootRoute({ component: Harness });
      const attentionRoute = createRoute({ getParentRoute: () => rootRoute, path: "/attention", component: () => null });
      const outboxRoute = createRoute({ getParentRoute: () => rootRoute, path: "/outbox", component: () => null });
      const botsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/bots", component: () => null });
      const rulesRoute = createRoute({ getParentRoute: () => rootRoute, path: "/automations", component: () => null });
      const runsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/runs", component: () => null });
      const router = createRouter({
        routeTree: rootRoute.addChildren([attentionRoute, outboxRoute, botsRoute, rulesRoute, runsRoute]),
        history: createMemoryHistory({ initialEntries: ["/attention"] }),
      });

      render(
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      const trigger = await screen.findByRole("button", { name: "展开导航" });
      fireEvent.click(trigger);

      const drawer = await waitFor(() => {
        const el = document.querySelector<HTMLElement>("[data-automation-subnav-drawer]");
        expect(el).not.toBeNull();
        return el!;
      });
      const backdrop = document.querySelector<HTMLElement>("[data-automation-subnav-backdrop]");
      const body = document.querySelector<HTMLElement>("[data-automation-body]");
      const header = document.querySelector<HTMLElement>("header[role='region']");

      expect(body).not.toBeNull();
      expect(backdrop).not.toBeNull();
      expect(header).not.toBeNull();

      expect(body!.contains(drawer)).toBe(true);
      expect(body!.contains(backdrop)).toBe(true);
      expect(body!.className).toContain("relative");
      expect(drawer.className).toContain("absolute");
      expect(drawer.className).toContain("inset-y-0");
      expect(drawer.className).toContain("w-subnav");
      expect(drawer.className).not.toContain("top-11");
      expect(drawer.className).not.toContain("fixed");
      expect(backdrop!.className).toContain("absolute");
      expect(backdrop!.className).not.toContain("fixed");

      expect(header!.contains(drawer)).toBe(false);
      expect(header!.compareDocumentPosition(body!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    } finally {
      Object.defineProperty(window, "matchMedia", {
        writable: true,
        configurable: true,
        value: prevMatchMedia,
      });
    }
  });

  it("renders a 228px wide filter rail with 28px rows, 12px labels, list breadcrumb '自动化', and zero count fetches for non-admins", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    const prevMatchMedia = window.matchMedia;
    Object.defineProperty(window, "matchMedia", {
      writable: true,
      configurable: true,
      value: (query: string) =>
        ({
          matches: true,
          media: query,
          onchange: null,
          addEventListener: vi.fn(),
          removeEventListener: vi.fn(),
          addListener: vi.fn(),
          removeListener: vi.fn(),
          dispatchEvent: vi.fn(),
        }) as unknown as MediaQueryList,
    });
    try {
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      queryClient.setQueryData(["me"], { subject: "user-1", admin: false });
      function Harness() {
        return (
          <AutomationWorkbenchLayout
            activeView="outbox"
            mode="list"
            headerTitle="发件箱"
            filterSections={
              <RailSection title="发件箱">
                <RailItem label="全部" count={12} active onClick={() => {}} />
              </RailSection>
            }
          >
            <div>列表正文</div>
          </AutomationWorkbenchLayout>
        );
      }
      const rootRoute = createRootRoute({ component: Harness });
      const routes = ["/attention", "/outbox", "/bots", "/automations", "/runs"].map((path) =>
        createRoute({ getParentRoute: () => rootRoute, path, component: () => null }),
      );
      const router = createRouter({
        routeTree: rootRoute.addChildren(routes),
        history: createMemoryHistory({ initialEntries: ["/outbox"] }),
      });

      render(
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      const subnav = await waitFor(() => {
        const el = document.querySelector<HTMLElement>("[data-automation-subnav]");
        expect(el).not.toBeNull();
        return el!;
      });
      expect(subnav.className).toContain("w-subnav");
      const filterRow = screen.getByRole("button", { name: /全部/ });
      expect(filterRow.className).toContain("h-7");
      expect(filterRow.className).toContain("text-xs");

      const breadcrumbNav = screen.getByRole("navigation", { name: "面包屑导航" });
      expect(breadcrumbNav.textContent).toContain("自动化");
      expect(breadcrumbNav.textContent).not.toContain("自动化工作台");
      expect(fetchSpy).not.toHaveBeenCalled();
    } finally {
      Object.defineProperty(window, "matchMedia", {
        writable: true,
        configurable: true,
        value: prevMatchMedia,
      });
    }
  });

  it("ignores filterSections in create mode so only the Workbench section renders", async () => {
    const prevMatchMedia = window.matchMedia;
    Object.defineProperty(window, "matchMedia", {
      writable: true,
      configurable: true,
      value: (query: string) =>
        ({
          matches: true,
          media: query,
          onchange: null,
          addEventListener: vi.fn(),
          removeEventListener: vi.fn(),
          addListener: vi.fn(),
          removeListener: vi.fn(),
          dispatchEvent: vi.fn(),
        }) as unknown as MediaQueryList,
    });
    try {
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      function Harness() {
        return (
          <AutomationWorkbenchLayout
            activeView="bots"
            mode="create"
            headerTitle="新建 Bot"
            filterSections={
              <RailSection title="状态">
                <RailItem label="已启用" active onClick={() => {}} />
              </RailSection>
            }
          >
            <div>创建表单</div>
          </AutomationWorkbenchLayout>
        );
      }
      const rootRoute = createRootRoute({ component: Harness });
      const routes = ["/attention", "/outbox", "/bots", "/automations", "/runs"].map((path) =>
        createRoute({ getParentRoute: () => rootRoute, path, component: () => null }),
      );
      const router = createRouter({
        routeTree: rootRoute.addChildren(routes),
        history: createMemoryHistory({ initialEntries: ["/bots"] }),
      });

      render(
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );

      await waitFor(() => {
        expect(document.querySelector("[data-automation-subnav]")).not.toBeNull();
      });
      expect(screen.queryByText("工作台")).toBeNull();
      expect(screen.getByText("规则与定时")).toBeTruthy();
      expect(screen.queryByText("状态")).toBeNull();
      expect(document.querySelector("[data-automation-filters]")).toBeNull();
    } finally {
      Object.defineProperty(window, "matchMedia", {
        writable: true,
        configurable: true,
        value: prevMatchMedia,
      });
    }
  });
});

describe("workbench keyboard behavior and toolbar", () => {
  it("navigates back on Escape in detail view when no input or dialog is active", () => {
    const onBack = vi.fn();
    function DetailHarness() {
      useDetailEscapeBack(onBack, true);
      return <input aria-label="备注" />;
    }
    render(<DetailHarness />);
    const input = screen.getByLabelText("备注");
    fireEvent.keyDown(input, { key: "Escape" });
    expect(onBack).not.toHaveBeenCalled();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(onBack).toHaveBeenCalledTimes(1);
  });

  it("renders n/N stepper without J/K keyboard bindings or shortcut tooltips and shows out-of-list banner", () => {
    const onPrev = vi.fn();
    const onNext = vi.fn();
    const onBack = vi.fn();

    const { rerender } = render(
      <DetailStepper
        index={0}
        loadedCount={3}
        total={12}
        outOfList={false}
        onPrev={onPrev}
        onNext={onNext}
        onBackToList={onBack}
      />,
    );
    expect(screen.getByText("1 / 12")).toBeTruthy();
    const prevBtn = screen.getByRole("button", { name: "上一条" }) as HTMLButtonElement;
    const nextBtn = screen.getByRole("button", { name: "下一条" }) as HTMLButtonElement;
    expect(prevBtn.disabled).toBe(true);
    expect(nextBtn.disabled).toBe(false);
    expect(prevBtn.title).toBe("上一条");
    expect(nextBtn.title).toBe("下一条");

    fireEvent.keyDown(window, { key: "j" });
    fireEvent.keyDown(window, { key: "k" });
    expect(onNext).not.toHaveBeenCalled();
    expect(onPrev).not.toHaveBeenCalled();

    fireEvent.click(nextBtn);
    expect(onNext).toHaveBeenCalledTimes(1);

    rerender(
      <DetailStepper
        index={-1}
        loadedCount={3}
        total={12}
        outOfList
        onPrev={onPrev}
        onNext={onNext}
        onBackToList={onBack}
      />,
    );
    expect(screen.queryByRole("button", { name: "上一条" })).toBeNull();
    expect(screen.getByText("已不在当前列表中")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "返回列表" }));
    expect(onBack).toHaveBeenCalledTimes(1);
  });

  it("M13: renders English labels on DetailStepper, CollapsibleGroupBar, and WorkbenchTableToolbar without J/K hints", () => {
    chooseLocale("en");
    const onCreate = vi.fn();
    render(
      <div>
        <DetailStepper
          index={0}
          loadedCount={3}
          total={3}
          outOfList={false}
          onPrev={() => {}}
          onNext={() => {}}
          onBackToList={() => {}}
        />
        <DetailStepper
          index={-1}
          loadedCount={3}
          total={3}
          outOfList
          onPrev={() => {}}
          onNext={() => {}}
          onBackToList={() => {}}
        />
        <CollapsibleGroupBar
          label="Sent"
          count={12}
          expanded={false}
          hint="Routine deliveries"
          onToggle={() => {}}
        />
        <WorkbenchTableToolbar
          searchValue=""
          onSearchChange={() => {}}
          searchPlaceholder="Search items"
          action={<WorkbenchToolbarNewButton label="New Bot" onClick={onCreate} />}
        />
      </div>,
    );

    expect(screen.getByRole("button", { name: "Previous" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Next" })).toBeTruthy();
    expect(screen.getByText("No longer in current list")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Back to list" })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Sent\s*\(12, click to expand\)/ })).toBeTruthy();
    expect(screen.queryByText("Move ·")).toBeNull();
    expect(screen.queryByText("Open")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "New Bot" }));
    expect(onCreate).toHaveBeenCalledTimes(1);
  });
});
