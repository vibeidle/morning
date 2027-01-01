// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";
import { registerEscapeHandler } from "./core/escape";

interface MockResizeObserverController {
  emit: (width: number) => void;
  restore: () => void;
}

function installMockResizeObserver(): MockResizeObserverController {
  const Original = globalThis.ResizeObserver;
  let callback: ResizeObserverCallback | null = null;
  let observedTarget: Element | null = null;

  class MockResizeObserver {
    constructor(cb: ResizeObserverCallback) {
      callback = cb;
    }
    observe(target: Element): void {
      observedTarget = target;
    }
    unobserve(): void {}
    disconnect(): void {
      observedTarget = null;
    }
  }
  globalThis.ResizeObserver = MockResizeObserver as unknown as typeof ResizeObserver;
  return {
    emit(width: number): void {
      if (!callback || !observedTarget) return;
      callback(
        [{ target: observedTarget, contentRect: { width, height: 600 } } as ResizeObserverEntry],
        {} as ResizeObserver,
      );
    },
    restore(): void {
      globalThis.ResizeObserver = Original;
    },
  };
}

function removeMockBridge(): void {
  delete (window as { morning?: unknown }).morning;
}

afterEach(() => {
  document.body.replaceChildren();
  removeMockBridge();
  vi.restoreAllMocks();
});

describe("<mk-split-pane>", () => {
  it("syncs bidirectionally with window.morning.context.subnav and forwards scrim/Escape/API closes to setSubnavOpen", () => {
    let listener: ((ctx: MorningViewContext) => void) | undefined;
    const setSubnavOpen = vi.fn(async () => {});
    const ctx: MorningViewContext = { slot: "page", contextRevision: 1, subnav: { docked: true, open: true } };

    Object.defineProperty(window, "morning", {
      configurable: true,
      value: {
        context: ctx,
        onContext: (fn: (c: MorningViewContext) => void) => {
          listener = fn;
          fn(ctx);
          return () => {
            listener = undefined;
          };
        },
        ui: { setSubnavOpen },
      },
    });

    const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
    document.body.append(el);

    const events: MkSidebarChangeDetail[] = [];
    el.addEventListener("mk-sidebar-change", (e) => events.push((e as CustomEvent<MkSidebarChangeDetail>).detail));

    expect(el.sidebarOpen).toBe(true);
    expect(el.shadowRoot?.querySelector('[part="root"]')?.getAttribute("data-docked")).toBe("true");
    expect(events).toHaveLength(0);

    listener?.({ slot: "page", contextRevision: 2, subnav: { docked: false, open: true } });
    expect(el.sidebarOpen).toBe(true);
    expect(el.shadowRoot?.querySelector('[part="root"]')?.getAttribute("data-docked")).toBe("false");
    expect(events).toEqual([{ open: true, docked: false, source: "host" }]);

    (el.shadowRoot?.querySelector('[part="scrim"]') as HTMLElement).click();
    expect(setSubnavOpen).toHaveBeenCalledWith(false);
    expect(el.sidebarOpen).toBe(false);
    expect(events[1]).toEqual({ open: false, docked: false, source: "scrim" });

    listener?.({ slot: "page", contextRevision: 3, subnav: { docked: false, open: true } });
    expect(el.sidebarOpen).toBe(true);

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    expect(setSubnavOpen).toHaveBeenCalledTimes(2);
    expect(el.sidebarOpen).toBe(false);
    expect(events[3]).toEqual({ open: false, docked: false, source: "escape" });

      el.setSidebarOpen(true);
      expect(setSubnavOpen).toHaveBeenLastCalledWith(true);
      expect(events[4]).toEqual({ open: true, docked: false, source: "api" });
  });

  it("M2: syncs sidebarOpen property setter with Shadow visibility and host setSubnavOpen without duplicate echo events", () => {
    let listener: ((ctx: MorningViewContext) => void) | undefined;
    const setSubnavOpen = vi.fn(async () => {});
    const ctx: MorningViewContext = { slot: "page", contextRevision: 1, subnav: { docked: false, open: false } };

    Object.defineProperty(window, "morning", {
      configurable: true,
      value: {
        context: ctx,
        onContext: (fn: (c: MorningViewContext) => void) => {
          listener = fn;
          fn(ctx);
          return () => {
            listener = undefined;
          };
        },
        ui: { setSubnavOpen },
      },
    });

    const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
    document.body.append(el);
    const sidebar = el.shadowRoot?.querySelector('[part="sidebar"]') as HTMLElement;
    const events: MkSidebarChangeDetail[] = [];
    el.addEventListener("mk-sidebar-change", (e) => events.push((e as CustomEvent<MkSidebarChangeDetail>).detail));

    expect(el.hasAttribute("sidebar-open")).toBe(false);
    expect(el.sidebarOpen).toBe(false);
    expect(sidebar.hidden).toBe(true);

    el.sidebarOpen = true;
    expect(el.sidebarOpen).toBe(true);
    expect(sidebar.hidden).toBe(false);
    expect(setSubnavOpen).toHaveBeenCalledTimes(1);
    expect(setSubnavOpen).toHaveBeenLastCalledWith(true);
    expect(events).toEqual([{ open: true, docked: false, source: "api" }]);

    listener?.({ slot: "page", contextRevision: 2, subnav: { docked: false, open: true } });
    expect(events).toHaveLength(1);

    el.setSidebarOpen(false);
    expect(el.sidebarOpen).toBe(false);
    expect(sidebar.hidden).toBe(true);
    expect(setSubnavOpen).toHaveBeenCalledTimes(2);
    expect(setSubnavOpen).toHaveBeenLastCalledWith(false);
    expect(events[1]).toEqual({ open: false, docked: false, source: "api" });

    listener?.({ slot: "page", contextRevision: 3, subnav: { docked: false, open: true } });
    expect(el.sidebarOpen).toBe(true);
    expect(sidebar.hidden).toBe(false);
    expect(events[2]).toEqual({ open: true, docked: false, source: "host" });
  });

  it("M3: skips Escape when an author open Shadow Root holds a modal <dialog>", () => {
    const ro = installMockResizeObserver();
    try {
      const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
      document.body.append(el);
      ro.emit(600);
      expect(el.sidebarOpen).toBe(true);

      const authorHost = document.createElement("div");
      const authorShadow = authorHost.attachShadow({ mode: "open" });
      const authorModal = document.createElement("dialog");
      authorModal.setAttribute("open", "");
      authorModal.matches = ((sel: string): boolean => sel === ":modal") as Element["matches"];
      authorShadow.append(authorModal);
      document.body.append(authorHost);

      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      expect(el.sidebarOpen).toBe(true);

      authorModal.removeAttribute("open");
      authorModal.matches = ((_sel: string): boolean => false) as Element["matches"];
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      expect(el.sidebarOpen).toBe(false);
    } finally {
      ro.restore();
    }
  });

  it("M7 & M8: overrides static 'false' default-false attributes and clamps resetSidebarWidth consistently", () => {
    const ro = installMockResizeObserver();
    try {
      const wrap = document.createElement("div");
      wrap.innerHTML = `<mk-split-pane aside-open="false" resizable="false" min-sidebar-width="300" sidebar-width="340px"></mk-split-pane>`;
      document.body.append(wrap);
      const el = wrap.querySelector("mk-split-pane") as MkSplitPaneElement;
      ro.emit(1200);

      const aside = el.shadowRoot?.querySelector('[part="aside"]') as HTMLElement;
      const handle = el.shadowRoot?.querySelector('[part="handle"]') as HTMLElement;
      const root = el.shadowRoot?.querySelector('[part="root"]') as HTMLElement;

      expect(el.asideOpen).toBe(false);
      expect(el.resizable).toBe(false);
      expect(aside.hidden).toBe(true);
      expect(handle.hidden).toBe(true);

      el.setAsideOpen(true);
      el.resizable = true;
      expect(el.asideOpen).toBe(true);
      expect(el.resizable).toBe(true);
      expect(aside.hidden).toBe(false);
      expect(handle.hidden).toBe(false);

      const resized: number[] = [];
      el.addEventListener("mk-resize", (e) => resized.push((e as CustomEvent<MkResizeDetail>).detail.sidebarWidth));
      el.resetSidebarWidth();
      expect(el.sidebarWidth).toBe("300px");
      expect(root.style.getPropertyValue("--_sw")).toBe("300px");
      expect(handle.getAttribute("aria-valuenow")).toBe("300");
      expect(resized).toEqual([300]);
    } finally {
      ro.restore();
    }
  });

  it("falls back to ResizeObserver against dockBreakpoint when window.morning is absent", () => {
    const ro = installMockResizeObserver();
    try {
      const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
      (el as unknown as { dockBreakpoint: string | number }).dockBreakpoint = "800";
      expect(el.dockBreakpoint).toBe(800);
      document.body.append(el);

      ro.emit(1000);
      expect(el.shadowRoot?.querySelector('[part="root"]')?.getAttribute("data-docked")).toBe("true");
      expect((el.shadowRoot?.querySelector('[part="scrim"]') as HTMLElement).hidden).toBe(true);

      ro.emit(640);
      expect(el.shadowRoot?.querySelector('[part="root"]')?.getAttribute("data-docked")).toBe("false");
      expect((el.shadowRoot?.querySelector('[part="scrim"]') as HTMLElement).hidden).toBe(false);

      const events: MkSidebarChangeDetail[] = [];
      el.addEventListener("mk-sidebar-change", (e) => events.push((e as CustomEvent<MkSidebarChangeDetail>).detail));
      (el.shadowRoot?.querySelector('[part="scrim"]') as HTMLElement).click();
      expect(el.sidebarOpen).toBe(false);
      expect(events).toEqual([{ open: false, docked: false, source: "scrim" }]);
    } finally {
      ro.restore();
    }
  });

  it("clamps pointer drag and ArrowLeft/ArrowRight 16px keyboard resize steps and resets width", () => {
    const ro = installMockResizeObserver();
    try {
      const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
      el.resizable = true;
      (el as unknown as { minSidebarWidth: string | number; maxSidebarWidth: string | number }).minSidebarWidth = "200";
      (el as unknown as { minSidebarWidth: string | number; maxSidebarWidth: string | number }).maxSidebarWidth = "300";
      el.sidebarWidth = "240px";
      document.body.append(el);
      ro.emit(1200);

      const handle = el.shadowRoot?.querySelector('[part="handle"]') as HTMLElement;
      expect(handle.hidden).toBe(false);
      expect(handle.getAttribute("role")).toBe("separator");
      expect(handle.getAttribute("aria-orientation")).toBe("vertical");

      const widths: number[] = [];
      el.addEventListener("mk-resize", (e) => widths.push((e as CustomEvent<MkResizeDetail>).detail.sidebarWidth));

      handle.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }));
      expect(el.sidebarWidth).toBe("256px");
      handle.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
      expect(el.sidebarWidth).toBe("240px");

      const pd = new MouseEvent("pointerdown", { clientX: 240, button: 0, bubbles: true, cancelable: true });
      handle.dispatchEvent(pd);
      window.dispatchEvent(new MouseEvent("pointermove", { clientX: 500, bubbles: true }));
      expect(el.sidebarWidth).toBe("300px");
      window.dispatchEvent(new MouseEvent("pointermove", { clientX: 50, bubbles: true }));
      expect(el.sidebarWidth).toBe("200px");
      window.dispatchEvent(new MouseEvent("pointerup", { bubbles: true }));

      el.resetSidebarWidth();
      expect(el.sidebarWidth).toBe("236px");
      expect(widths).toEqual([256, 240, 300, 200, 236]);
    } finally {
      ro.restore();
    }
  });

  it("enforces C-13 Escape arbitration across defaultPrevented, native modal dialog, and lightbox overlay dialog", () => {
    const ro = installMockResizeObserver();
    const origShowModal = HTMLDialogElement.prototype.showModal;
    const origMatches = HTMLDialogElement.prototype.matches;
    HTMLDialogElement.prototype.showModal = function () {
      this.setAttribute("open", "");
    };
    HTMLDialogElement.prototype.matches = (function (this: HTMLDialogElement, sel: string): boolean {
      if (sel === ":modal") return this.hasAttribute("open");
      return origMatches.call(this, sel);
    }) as Element["matches"];
    try {
      const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
      document.body.append(el);
      ro.emit(600);
      el.setAsideOpen(true);
      expect(el.sidebarOpen).toBe(true);
      expect(el.asideOpen).toBe(true);

      const disposeCapture = registerEscapeHandler(() => true);
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      expect(el.asideOpen).toBe(true);
      expect(el.sidebarOpen).toBe(true);
      disposeCapture();

      const modal = document.createElement("dialog");
      modal.setAttribute("open", "");
      modal.matches = ((sel: string): boolean => sel === ":modal") as Element["matches"];
      document.body.append(modal);
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      expect(el.asideOpen).toBe(true);
      modal.remove();

      window.morningKit.openLightbox({ src: "https://example.com/pic.png", kind: "image" });
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      expect(el.asideOpen).toBe(true);
      document.querySelector('[data-mk-overlay-host="lightbox"]')?.remove();

      const asideEvents: MkAsideChangeDetail[] = [];
      const sidebarEvents: MkSidebarChangeDetail[] = [];
      el.addEventListener("mk-aside-change", (e) => asideEvents.push((e as CustomEvent<MkAsideChangeDetail>).detail));
      el.addEventListener("mk-sidebar-change", (e) => sidebarEvents.push((e as CustomEvent<MkSidebarChangeDetail>).detail));

      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      expect(el.asideOpen).toBe(false);
      expect(el.sidebarOpen).toBe(true);
      expect(asideEvents).toEqual([{ open: false, source: "escape" }]);

      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      expect(el.sidebarOpen).toBe(false);
      expect(sidebarEvents).toEqual([{ open: false, docked: false, source: "escape" }]);
    } finally {
      HTMLDialogElement.prototype.showModal = origShowModal;
      HTMLDialogElement.prototype.matches = origMatches;
      ro.restore();
    }
  });

  it("only sets aria-modal='true' on narrow-screen drawers when main is simultaneously marked inert", () => {
    const ro = installMockResizeObserver();
    try {
      const el = document.createElement("mk-split-pane") as MkSplitPaneElement;
      const main = el.shadowRoot?.querySelector('[part="main"]') as HTMLElement;
      const sidebar = el.shadowRoot?.querySelector('[part="sidebar"]') as HTMLElement;

      let inertVal = false;
      Object.defineProperty(main, "inert", {
        configurable: true,
        get: () => inertVal,
        set: (v: boolean) => {
          inertVal = Boolean(v);
        },
      });
      document.body.append(el);
      ro.emit(600);
      expect(main.inert).toBe(true);
      expect(main.hasAttribute("inert")).toBe(true);
      expect(sidebar.getAttribute("role")).toBe("dialog");
      expect(sidebar.getAttribute("aria-modal")).toBe("true");

      Object.defineProperty(main, "inert", {
        configurable: true,
        get: () => false,
        set: () => {},
      });
      el.setSidebarOpen(false);
      el.setSidebarOpen(true);
      expect(main.hasAttribute("inert")).toBe(false);
      expect(sidebar.getAttribute("role")).toBe("dialog");
      expect(sidebar.getAttribute("aria-modal")).toBeNull();
    } finally {
      ro.restore();
    }
  });
});
