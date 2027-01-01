// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";
import { KIT_ELEMENT_CONTRACTS } from "./contract-parity";
import { scanUndefinedMkElements } from "./core/diagnostics";
import { bindDialog } from "./core/dialog";
import { h } from "./core/dom";
import { registerEscapeHandler } from "./core/escape";
import { TOKEN_FALLBACK_CSS } from "./core/tokens";
import { resetTrackedTrigger } from "./core/trigger";

function patchJsdomDialog(dialog: HTMLDialogElement): {
  isModal: () => boolean;
} {
  let modal = false;
  dialog.showModal = () => {
    modal = true;
    dialog.setAttribute("open", "");
  };
  dialog.show = () => {
    modal = false;
    dialog.setAttribute("open", "");
  };
  dialog.close = (returnValue?: string) => {
    if (returnValue !== undefined) dialog.returnValue = returnValue;
    modal = false;
    dialog.removeAttribute("open");
    dialog.dispatchEvent(new Event("close"));
  };
  const originalMatches = dialog.matches.bind(dialog);
  dialog.matches = ((selector: string): boolean => {
    if (selector === ":modal") return modal;
    return originalMatches(selector);
  }) as Element["matches"];
  return { isModal: () => modal };
}

afterEach(() => {
  document.body.replaceChildren();
  resetTrackedTrigger();
  vi.restoreAllMocks();
});

describe("window.morningKit runtime and contract parity", () => {
  it("exposes a frozen runtime facade without version or createClient", () => {
    const kit = window.morningKit;
    expect(kit).toBeDefined();
    expect(Object.isFrozen(kit)).toBe(true);
    expect(Object.isFrozen(kit.elements)).toBe(true);
    expect(typeof kit.build).toBe("string");
    expect(kit.build.length).toBeGreaterThan(0);
    expect(kit.elements).toEqual([
      "mk-avatar",
      "mk-composer",
      "mk-drawer",
      "mk-icon",
      "mk-lightbox",
      "mk-markdown",
      "mk-media",
      "mk-menu",
      "mk-popover",
      "mk-scroll-view",
      "mk-split-pane",
      "mk-time",
    ]);
    for (const tag of kit.elements) {
      expect(kit.has(tag)).toBe(true);
    }
    expect(kit.has("mk-nonexistent")).toBe(false);
    expect(typeof kit.openLightbox).toBe("function");
    expect("version" in kit).toBe(false);
    expect("createClient" in kit).toBe(false);
    expect(kit.client.available).toBe(false);
  });

  it("declares prototype getter/setter accessors and methods for every JS member in morning.d.ts", () => {
    for (const contract of KIT_ELEMENT_CONTRACTS) {
      expect(customElements.get(contract.tag)).toBe(contract.ctor);
      for (const prop of contract.jsProps) {
        expect(prop in contract.ctor.prototype, `${contract.tag} missing ${prop} on prototype`).toBe(true);
        const desc = Object.getOwnPropertyDescriptor(contract.ctor.prototype, prop);
        expect(desc?.get, `${contract.tag}.${prop} missing getter`).toBeTypeOf("function");
        expect(desc?.set, `${contract.tag}.${prop} missing setter`).toBeTypeOf("function");
      }
      for (const prop of contract.jsReadonlyProps) {
        expect(prop in contract.ctor.prototype, `${contract.tag} missing readonly ${prop} on prototype`).toBe(true);
        const desc = Object.getOwnPropertyDescriptor(contract.ctor.prototype, prop);
        expect(desc?.get, `${contract.tag}.${prop} missing getter`).toBeTypeOf("function");
        expect(desc?.set, `${contract.tag}.${prop} should be readonly`).toBeUndefined();
      }
      for (const method of contract.jsMethods) {
        expect(method in contract.ctor.prototype, `${contract.tag} missing method ${method} on prototype`).toBe(true);
        const desc = Object.getOwnPropertyDescriptor(contract.ctor.prototype, method);
        expect(desc?.value, `${contract.tag}.${method} is not a function`).toBeTypeOf("function");
      }
    }
  });

  it("uses only the 33 frozen --morning-* semantic tokens in Shadow DOM fallback CSS", () => {
    const stable = new Set([
      "background", "foreground", "muted", "muted-foreground", "faint",
      "card", "card-foreground", "popover", "popover-foreground",
      "border", "border-subtle", "input", "ring",
      "hover", "active", "selected",
      "primary", "primary-foreground", "primary-soft",
      "destructive", "destructive-foreground", "destructive-soft",
      "success", "success-soft", "warning", "warning-soft",
      "scrim", "mark",
      "shadow-popover", "shadow-dialog",
      "radius-control", "radius-card", "radius-dialog",
    ]);
    const referenced = new Set([...TOKEN_FALLBACK_CSS.matchAll(/--morning-([a-z0-9-]+)/g)].map((m) => m[1]));
    expect(referenced.size).toBe(33);
    for (const name of referenced) {
      expect(stable.has(name), `unexpected token --morning-${name}`).toBe(true);
    }
  });
});

describe("bindDialog", () => {
  it("opens modally, restores focus to tracked trigger on close, and prevents drag-dismiss", () => {
    const trigger = document.createElement("button");
    trigger.type = "button";
    trigger.textContent = "Open";
    const focusSpy = vi.spyOn(trigger, "focus");

    const dialog = document.createElement("dialog");
    patchJsdomDialog(dialog);
    vi.spyOn(dialog, "getBoundingClientRect").mockReturnValue({
      left: 100,
      top: 100,
      right: 400,
      bottom: 300,
      width: 300,
      height: 200,
      x: 100,
      y: 100,
      toJSON: () => ({}),
    });
    document.body.append(trigger, dialog);

    const onClose = vi.fn();
    const ctrl = bindDialog(dialog, { onClose });

    trigger.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, composed: true }));
    ctrl.open();
    expect(dialog.open).toBe(true);

    dialog.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 200, clientY: 200 }));
    dialog.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: 20, clientY: 20 }));
    expect(dialog.open).toBe(true);

    dialog.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 20, clientY: 20 }));
    dialog.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: 200, clientY: 200 }));
    expect(dialog.open).toBe(true);

    dialog.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 20, clientY: 20 }));
    dialog.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: 20, clientY: 20 }));
    expect(dialog.open).toBe(false);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(focusSpy).toHaveBeenCalledWith({ preventScroll: true });

    ctrl.dispose();
  });

  it("logs a single console.error when a bound dialog is opened non-modally", async () => {
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    const dialog = document.createElement("dialog");
    patchJsdomDialog(dialog);
    document.body.append(dialog);

    const ctrl = bindDialog(dialog);
    dialog.show();
    await Promise.resolve();
    ctrl.open();

    expect(errSpy).toHaveBeenCalledTimes(1);
    expect(String(errSpy.mock.calls[0][0])).toContain("non-modal");
    ctrl.dispose();
  });

  it("preserves the original return-focus trigger when open() is called repeatedly while already open", () => {
    const outerTrigger = document.createElement("button");
    outerTrigger.type = "button";
    const outerFocusSpy = vi.spyOn(outerTrigger, "focus");

    const dialog = document.createElement("dialog");
    const innerButton = document.createElement("button");
    innerButton.type = "button";
    const innerFocusSpy = vi.spyOn(innerButton, "focus");
    dialog.append(innerButton);
    patchJsdomDialog(dialog);
    document.body.append(outerTrigger, dialog);

    const ctrl = bindDialog(dialog);
    ctrl.open(outerTrigger);
    expect(dialog.open).toBe(true);

    innerButton.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, composed: true }));
    ctrl.open(innerButton);
    ctrl.open();

    ctrl.close();
    expect(outerFocusSpy).toHaveBeenCalledWith({ preventScroll: true });
    expect(innerFocusSpy).not.toHaveBeenCalled();
    ctrl.dispose();
  });
});

describe("diagnostics and Escape arbitration", () => {
  it("reports each distinct undefined mk-* tag once via console.error", () => {
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    const container = document.createElement("div");
    container.append(
      document.createElement("mk-icon"),
      document.createElement("mk-future-widget"),
      document.createElement("mk-future-widget"),
      document.createElement("other-unknown"),
    );
    document.body.append(container);

    const reported = scanUndefinedMkElements("abcd1234", container);
    expect(reported).toEqual(["mk-future-widget"]);
    expect(errSpy).toHaveBeenCalledTimes(1);
    expect(errSpy).toHaveBeenCalledWith("morning-kit: <mk-future-widget> is not available in this Morning (build abcd1234)");
  });

  it("arbitrates Escape in capture-phase LIFO order and prevents default when consumed", () => {
    const calls: string[] = [];
    const disposeLow = registerEscapeHandler(() => {
      calls.push("low");
      return true;
    });
    const disposeHigh = registerEscapeHandler(() => {
      calls.push("high");
      return true;
    });

    const first = new KeyboardEvent("keydown", { key: "Escape", cancelable: true });
    document.dispatchEvent(first);
    expect(calls).toEqual(["high"]);
    expect(first.defaultPrevented).toBe(true);

    disposeHigh();
    const second = new KeyboardEvent("keydown", { key: "Escape", cancelable: true });
    document.dispatchEvent(second);
    expect(calls).toEqual(["high", "low"]);
    expect(second.defaultPrevented).toBe(true);

    disposeLow();
  });

  it("h() preserves empty-string boolean and accessibility attributes while omitting undefined attributes", () => {
    const el = h("div", { hidden: "", alt: "", title: undefined });
    expect(el.hasAttribute("hidden")).toBe(true);
    expect(el.getAttribute("hidden")).toBe("");
    expect(el.hidden).toBe(true);
    expect(el.hasAttribute("alt")).toBe(true);
    expect(el.getAttribute("alt")).toBe("");
    expect(el.hasAttribute("title")).toBe(false);
  });
});
