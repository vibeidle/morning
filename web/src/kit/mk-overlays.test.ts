// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { resetTrackedTrigger } from "./core/trigger";
import "./index";

function mockRect(el: Element, r: { left: number; top: number; width: number; height: number }): void {
  el.getBoundingClientRect = () =>
    ({
      left: r.left,
      top: r.top,
      right: r.left + r.width,
      bottom: r.top + r.height,
      width: r.width,
      height: r.height,
      x: r.left,
      y: r.top,
      toJSON: () => ({}),
    }) as DOMRect;
}

afterEach(() => {
  document.body.innerHTML = "";
  document.documentElement.removeAttribute("data-mk-force-fallback");
  delete (window as { morning?: unknown }).morning;
  resetTrackedTrigger();
  vi.restoreAllMocks();
});

describe("<mk-menu> & <mk-popover> shared overlay engine (K2-AC3)", () => {
  it("keeps freshly mounted closed <mk-menu> and <mk-popover> surfaces hidden before any open/close call", () => {
    const menu = document.createElement("mk-menu") as MkMenuElement;
    const menuTrigger = document.createElement("button");
    menuTrigger.slot = "trigger";
    menuTrigger.textContent = "Menu";
    menu.append(menuTrigger);
    menu.items = [{ id: "one", label: "One" }];

    const pop = document.createElement("mk-popover") as MkPopoverElement;
    const popTrigger = document.createElement("button");
    popTrigger.slot = "trigger";
    popTrigger.textContent = "Popover";
    const popContent = document.createElement("div");
    popContent.textContent = "Content";
    pop.append(popTrigger, popContent);

    document.body.append(menu, pop);

    const menuSurface = menu.shadowRoot!.querySelector('[part="surface"]') as HTMLDivElement;
    const popSurface = pop.shadowRoot!.querySelector('[part="surface"]') as HTMLDivElement;

    expect(menu.open).toBe(false);
    expect(menuSurface.hidden).toBe(true);
    expect(menuSurface.hasAttribute("hidden")).toBe(true);
    expect(menuSurface.getAttribute("hidden")).toBe("");

    expect(pop.open).toBe(false);
    expect(popSurface.hidden).toBe(true);
    expect(popSurface.hasAttribute("hidden")).toBe(true);
    expect(popSurface.getAttribute("hidden")).toBe("");
  });

  it("clamps bottom-right overflow within 8px viewport margin (0 clipping) and restores focus via trigger tracker on Escape", () => {
    vi.spyOn(window, "innerWidth", "get").mockReturnValue(600);
    vi.spyOn(window, "innerHeight", "get").mockReturnValue(400);

    const menu = document.createElement("mk-menu") as MkMenuElement;
    const trigger = document.createElement("button");
    trigger.slot = "trigger";
    trigger.textContent = "More";
    menu.append(trigger);
    menu.items = [
      { id: "first", label: "First" },
      { type: "separator" },
      { id: "disabled", label: "Disabled", disabled: true },
      { id: "last", label: "Last", danger: true },
    ];
    document.body.append(menu);

    const surface = menu.shadowRoot!.querySelector('[part="surface"]') as HTMLDivElement;
    mockRect(trigger, { left: 550, top: 360, width: 42, height: 32 });
    mockRect(surface, { left: 0, top: 0, width: 200, height: 140 });

    expect(trigger.getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");

    trigger.dispatchEvent(new Event("pointerdown", { bubbles: true, composed: true }));
    expect(document.activeElement).toBe(document.body);
    trigger.click();

    expect(menu.open).toBe(true);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(surface.style.position).toBe("fixed");
    const left = Number.parseFloat(surface.style.left);
    const top = Number.parseFloat(surface.style.top);
    expect(left).toBeGreaterThanOrEqual(8);
    expect(top).toBeGreaterThanOrEqual(8);
    expect(left + 200).toBeLessThanOrEqual(600 - 8);
    expect(top + 140).toBeLessThanOrEqual(400 - 8);
    expect(surface.getAttribute("data-side")).toBe("top");

    const items = Array.from(menu.shadowRoot!.querySelectorAll<HTMLButtonElement>('[role="menuitem"]'));
    expect(menu.shadowRoot!.activeElement).toBe(items[0]);
    surface.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    expect(menu.shadowRoot!.activeElement).toBe(items[2]);
    surface.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true, cancelable: true }));
    expect(menu.shadowRoot!.activeElement).toBe(items[0]);
    surface.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true, cancelable: true }));
    expect(menu.shadowRoot!.activeElement).toBe(items[2]);

    const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    document.dispatchEvent(esc);
    expect(esc.defaultPrevented).toBe(true);
    expect(menu.open).toBe(false);
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(trigger);
  });

  it("invokes host actions synchronously with live contextRevision and prevents overwriting package or smuggling disallowed keys", () => {
    const invokeAction = vi.fn().mockResolvedValue(undefined);
    let currentCtx: MorningViewContext = {
      slot: "page",
      contextRevision: 10,
      actions: [
        { id: "summarize", package: "pkg-ai", placement: "message.menu", title: "Summarize", icon: "sparkles" },
        { id: "archive", package: "pkg-ops", placement: "session.menu", title: "Archive" },
      ],
    };
    const ctxListeners = new Set<(ctx: MorningViewContext) => void>();
    const bridge = {
      get context() {
        return currentCtx;
      },
      onContext(fn: (ctx: MorningViewContext) => void) {
        ctxListeners.add(fn);
        fn(currentCtx);
        return () => ctxListeners.delete(fn);
      },
      ui: { invokeAction },
    } as unknown as MorningViewBridge;
    Object.defineProperty(window, "morning", { value: bridge, configurable: true, writable: true });

    const menu = document.createElement("mk-menu") as MkMenuElement;
    menu.actionPlacement = "message.menu";
    menu.actionPayload = {
      sessionID: "sess_9",
      messageID: "msg_7",
      package: "forged-pkg",
      channelID: "ch_forged",
      contextRevision: 1,
    } as unknown as MkMenuActionPayload;
    document.body.append(menu);

    menu.openAt(40, 60);
    const rendered = Array.from(menu.shadowRoot!.querySelectorAll<HTMLButtonElement>('[role="menuitem"]'));
    expect(rendered).toHaveLength(1);
    expect(rendered[0].textContent).toContain("Summarize");
    expect(rendered[0].querySelector("mk-icon")).not.toBeNull();

    currentCtx = { ...currentCtx, contextRevision: 42 };
    rendered[0].click();

    expect(invokeAction).toHaveBeenCalledTimes(1);
    expect(invokeAction).toHaveBeenCalledWith("summarize", {
      sessionID: "sess_9",
      messageID: "msg_7",
      package: "pkg-ai",
      contextRevision: 42,
    });
    const sentPayload = invokeAction.mock.calls[0][1] as Record<string, unknown>;
    expect("channelID" in sentPayload).toBe(false);

    menu.addEventListener("mk-select", (e) => e.preventDefault(), { once: true });
    menu.openAt(40, 60);
    const btn2 = menu.shadowRoot!.querySelector<HTMLButtonElement>('[role="menuitem"]')!;
    btn2.click();
    expect(invokeAction).toHaveBeenCalledTimes(1);
  });

  it("keeps parent <mk-popover> open when nested <mk-menu> opens, closes only topmost on Escape, and enforces max 1 open <mk-menu>", () => {
    const pop = document.createElement("mk-popover") as MkPopoverElement;
    const popBtn = document.createElement("button");
    popBtn.slot = "trigger";
    popBtn.textContent = "Open Popover";

    const nestedMenu = document.createElement("mk-menu") as MkMenuElement;
    const menuBtn = document.createElement("button");
    menuBtn.slot = "trigger";
    menuBtn.textContent = "Nested Menu";
    nestedMenu.append(menuBtn);
    nestedMenu.items = [{ id: "opt", label: "Option" }];

    pop.append(popBtn, nestedMenu);

    const otherMenu = document.createElement("mk-menu") as MkMenuElement;
    otherMenu.items = [{ id: "other", label: "Other" }];
    document.body.append(pop, otherMenu);

    const popReasons: MkPopoverOpenReason[] = [];
    pop.addEventListener("mk-open-change", (e) => {
      if (e.target === pop) popReasons.push((e as CustomEvent<MkPopoverOpenChangeDetail>).detail.reason);
    });

    popBtn.click();
    expect(pop.open).toBe(true);

    menuBtn.click();
    expect(nestedMenu.open).toBe(true);
    expect(pop.open).toBe(true);

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(nestedMenu.open).toBe(false);
    expect(pop.open).toBe(true);

    nestedMenu.show();
    expect(nestedMenu.open).toBe(true);
    otherMenu.show();
    expect(otherMenu.open).toBe(true);
    expect(nestedMenu.open).toBe(false);
    otherMenu.close();

    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(pop.open).toBe(false);
    expect(popReasons).toEqual(["trigger", "escape"]);
  });
});
