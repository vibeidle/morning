// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { EffortSlider, type EffortStop } from "@/components/effort-slider";
import { TooltipProvider } from "@/components/ui/menu";

const STOPS: readonly EffortStop[] = [
  { value: "", label: "Auto" },
  { value: "low", label: "Low" },
  { value: "medium", label: "Med" },
  { value: "high", label: "High" },
  { value: "xhigh", label: "XHigh" },
  { value: "max", label: "Max" },
];

const SIZERS = ["—", "Auto", "Off", "Min", "Low", "Med", "High", "XHigh", "Max"];

function mockTrackRect(el: HTMLElement, left = 0, width = 222) {
  vi.spyOn(el, "getBoundingClientRect").mockReturnValue({
    x: left,
    y: 0,
    left,
    top: 0,
    right: left + width,
    bottom: 28,
    width,
    height: 28,
    toJSON: () => ({}),
  });
}

describe("EffortSlider", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders accessible slider attributes, stop dots, fixed-width label sizers, and thumb", () => {
    const { container } = render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="medium"
          onValueChange={() => {}}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    expect(slider.hasAttribute("data-reasoning-slider")).toBe(true);
    expect(slider.getAttribute("aria-orientation")).toBe("horizontal");
    expect(slider.getAttribute("aria-valuemin")).toBe("0");
    expect(slider.getAttribute("aria-valuemax")).toBe("5");
    expect(slider.getAttribute("aria-valuenow")).toBe("2");
    expect(slider.getAttribute("aria-valuetext")).toBe("Med");
    expect(slider.getAttribute("aria-disabled")).toBeNull();
    expect(slider.getAttribute("tabindex")).toBe("0");

    const label = container.querySelector<HTMLElement>("[data-effort-label]");
    expect(label?.textContent).toBe("Med");

    const dots = container.querySelectorAll<HTMLElement>("[data-effort-stop]");
    expect(dots).toHaveLength(6);
    expect(Array.from(dots).map((d) => d.getAttribute("data-effort-stop"))).toEqual([
      "",
      "low",
      "medium",
      "high",
      "xhigh",
      "max",
    ]);
    expect(Array.from(dots).map((d) => d.hasAttribute("data-on"))).toEqual([
      true,
      true,
      true,
      false,
      false,
      false,
    ]);
    expect(container.querySelector("[data-effort-thumb]")).toBeTruthy();
  });

  it("commits clicked stop on pointerdown+pointerup and ignores non-primary buttons", () => {
    const onValueChange = vi.fn();
    render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="low"
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    mockTrackRect(slider, 100, 222);

    fireEvent.pointerDown(slider, { pointerId: 1, button: 2, clientX: 311 });
    fireEvent.pointerUp(slider, { pointerId: 1, button: 2, clientX: 311 });
    expect(onValueChange).not.toHaveBeenCalled();

    fireEvent.pointerDown(slider, { pointerId: 2, button: 0, clientX: 311 });
    fireEvent.pointerUp(slider, { pointerId: 2, button: 0, clientX: 311 });
    expect(onValueChange).toHaveBeenCalledTimes(1);
    expect(onValueChange).toHaveBeenLastCalledWith("max");

    fireEvent.pointerDown(slider, { pointerId: 3, button: 0, clientX: 111 });
    fireEvent.pointerUp(slider, { pointerId: 3, button: 0, clientX: 111 });
    expect(onValueChange).toHaveBeenCalledTimes(2);
    expect(onValueChange).toHaveBeenLastCalledWith("");
  });

  it("previews label live during smooth drag (>3px) and commits released stop, while aborting cleanly on pointercancel and lostpointercapture", () => {
    const onValueChange = vi.fn();
    const { container } = render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value=""
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    const label = container.querySelector<HTMLElement>("[data-effort-label]")!;
    mockTrackRect(slider, 0, 222);

    fireEvent.pointerDown(slider, { pointerId: 10, button: 0, clientX: 11 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    fireEvent.pointerMove(slider, { pointerId: 10, clientX: 171 });
    expect(slider.hasAttribute("data-dragging")).toBe(true);
    expect(label.textContent).toBe("XHigh");
    expect(slider.getAttribute("aria-valuetext")).toBe("XHigh");
    expect(onValueChange).not.toHaveBeenCalled();

    fireEvent.pointerUp(slider, { pointerId: 10, clientX: 171 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(onValueChange).toHaveBeenCalledTimes(1);
    expect(onValueChange).toHaveBeenLastCalledWith("xhigh");

    onValueChange.mockClear();
    fireEvent.pointerDown(slider, { pointerId: 11, button: 0, clientX: 11 });
    fireEvent.pointerMove(slider, { pointerId: 11, clientX: 211 });
    expect(label.textContent).toBe("Max");
    fireEvent.pointerCancel(slider, { pointerId: 11 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(label.textContent).toBe("Auto");
    expect(onValueChange).not.toHaveBeenCalled();

    fireEvent.pointerDown(slider, { pointerId: 12, button: 0, clientX: 11 });
    fireEvent.pointerMove(slider, { pointerId: 12, clientX: 211 });
    expect(label.textContent).toBe("Max");
    fireEvent.lostPointerCapture(slider, { pointerId: 12 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(label.textContent).toBe("Auto");
    expect(onValueChange).not.toHaveBeenCalled();
  });

  it("enforces the 3px drag threshold before previewing and commits only on pointerup", () => {
    const onValueChange = vi.fn();
    const { container } = render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value=""
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    const label = container.querySelector<HTMLElement>("[data-effort-label]")!;
    mockTrackRect(slider, 0, 222);

    fireEvent.pointerDown(slider, { pointerId: 20, button: 0, clientX: 29 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(label.textContent).toBe("Auto");

    fireEvent.pointerMove(slider, { pointerId: 20, clientX: 30 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(label.textContent).toBe("Auto");
    expect(onValueChange).not.toHaveBeenCalled();

    fireEvent.pointerMove(slider, { pointerId: 20, clientX: 31 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(label.textContent).toBe("Auto");
    expect(onValueChange).not.toHaveBeenCalled();

    fireEvent.pointerMove(slider, { pointerId: 20, clientX: 32 });
    expect(slider.hasAttribute("data-dragging")).toBe(true);
    expect(label.textContent).toBe("Low");
    expect(slider.getAttribute("aria-valuetext")).toBe("Low");
    expect(onValueChange).not.toHaveBeenCalled();

    fireEvent.pointerUp(slider, { pointerId: 20, clientX: 32 });
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(onValueChange).toHaveBeenCalledTimes(1);
    expect(onValueChange).toHaveBeenLastCalledWith("low");
  });

  it("clamps ArrowLeft at index 0 (Auto) with preventDefault and zero callbacks", () => {
    const onValueChange = vi.fn();
    render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value=""
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    const clampLeft = new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true });
    slider.dispatchEvent(clampLeft);
    expect(clampLeft.defaultPrevented).toBe(true);
    expect(onValueChange).not.toHaveBeenCalled();
  });

  it("keeps the slider DOM node mounted and clears active drag when switching to empty and back", () => {
    const onValueChange = vi.fn();
    const reason = "This model does not support reasoning effort.";
    const { container, rerender } = render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="medium"
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    mockTrackRect(slider, 0, 222);

    fireEvent.pointerDown(slider, { pointerId: 31, button: 0, clientX: 91 });
    fireEvent.pointerMove(slider, { pointerId: 31, clientX: 211 });
    expect(slider.hasAttribute("data-dragging")).toBe(true);
    expect(container.querySelector("[data-effort-label]")?.textContent).toBe("Max");

    rerender(
      <TooltipProvider>
        <EffortSlider
          stops={[]}
          value={undefined}
          disabled
          emptyReason={reason}
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    expect(slider.isConnected).toBe(true);
    expect(screen.getByRole("slider", { name: "Reasoning effort" })).toBe(slider);
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(container.querySelector("[data-effort-label]")?.textContent).toBe("—");

    fireEvent.pointerUp(document.body, { pointerId: 31, clientX: 500 });
    expect(onValueChange).not.toHaveBeenCalled();

    rerender(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="medium"
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    expect(slider.isConnected).toBe(true);
    expect(slider.hasAttribute("data-dragging")).toBe(false);
    expect(container.querySelector("[data-effort-label]")?.textContent).toBe("Med");

    fireEvent.pointerMove(slider, { pointerId: 31, buttons: 0, clientX: 11 });
    expect(container.querySelector("[data-effort-label]")?.textContent).toBe("Med");

    fireEvent.pointerDown(slider, { pointerId: 32, button: 0, clientX: 51 });
    fireEvent.pointerUp(slider, { pointerId: 32, clientX: 51 });
    expect(onValueChange).toHaveBeenCalledTimes(1);
    expect(onValueChange).toHaveBeenLastCalledWith("low");
  });

  it("supports ArrowRight/ArrowUp/PageUp, ArrowLeft/ArrowDown/PageDown, Home, End with preventDefault and boundary clamping", () => {
    const onValueChange = vi.fn();
    const { rerender } = render(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="medium"
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });

    for (const key of ["ArrowRight", "ArrowUp", "PageUp"]) {
      onValueChange.mockClear();
      const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
      slider.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      expect(onValueChange).toHaveBeenCalledTimes(1);
      expect(onValueChange).toHaveBeenCalledWith("high");
    }

    for (const key of ["ArrowLeft", "ArrowDown", "PageDown"]) {
      onValueChange.mockClear();
      const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
      slider.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      expect(onValueChange).toHaveBeenCalledTimes(1);
      expect(onValueChange).toHaveBeenCalledWith("low");
    }

    onValueChange.mockClear();
    const homeEv = new KeyboardEvent("keydown", { key: "Home", bubbles: true, cancelable: true });
    slider.dispatchEvent(homeEv);
    expect(homeEv.defaultPrevented).toBe(true);
    expect(onValueChange).toHaveBeenCalledWith("");

    onValueChange.mockClear();
    const endEv = new KeyboardEvent("keydown", { key: "End", bubbles: true, cancelable: true });
    slider.dispatchEvent(endEv);
    expect(endEv.defaultPrevented).toBe(true);
    expect(onValueChange).toHaveBeenCalledWith("max");

    rerender(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="max"
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );
    onValueChange.mockClear();
    const clampRight = new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true });
    slider.dispatchEvent(clampRight);
    expect(clampRight.defaultPrevented).toBe(true);
    expect(onValueChange).not.toHaveBeenCalled();

    rerender(
      <TooltipProvider>
        <EffortSlider
          stops={STOPS}
          value="medium"
          disabled
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );
    expect(slider.getAttribute("aria-disabled")).toBe("true");
    expect(slider.getAttribute("tabindex")).toBeNull();
    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.pointerDown(slider, { pointerId: 1, button: 0, clientX: 200 });
    fireEvent.pointerUp(slider, { pointerId: 1, button: 0, clientX: 200 });
    expect(onValueChange).not.toHaveBeenCalled();
  });

  it("renders disabled empty track without thumb, with em-dash label and emptyReason tooltip/valuetext", () => {
    const onValueChange = vi.fn();
    const reason = "This model does not support reasoning effort.";
    const { container } = render(
      <TooltipProvider>
        <EffortSlider
          stops={[]}
          value={undefined}
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          emptyReason={reason}
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    expect(slider.getAttribute("aria-disabled")).toBe("true");
    expect(slider.getAttribute("tabindex")).toBeNull();
    expect(slider.getAttribute("aria-valuemin")).toBeNull();
    expect(slider.getAttribute("aria-valuemax")).toBeNull();
    expect(slider.getAttribute("aria-valuenow")).toBeNull();
    expect(slider.getAttribute("aria-valuetext")).toBe(reason);
    expect(slider.getAttribute("title")).toBe(reason);
    expect(slider.className).toContain("cursor-not-allowed");
    expect(slider.className).toContain("opacity-50");

    expect(container.querySelector("[data-effort-label]")?.textContent).toBe("—");
    expect(container.querySelector("[data-effort-thumb]")).toBeNull();
    expect(container.querySelectorAll("[data-effort-stop]")).toHaveLength(0);

    fireEvent.keyDown(slider, { key: "ArrowRight" });
    fireEvent.pointerDown(slider, { pointerId: 1, button: 0, clientX: 100 });
    fireEvent.pointerUp(slider, { pointerId: 1, button: 0, clientX: 100 });
    expect(onValueChange).not.toHaveBeenCalled();
  });

  it("allows recommitting the current stop on pointer click and keyboard End when allowRecommit is true, and avoids duplicate emit when false", () => {
    const onValueChange = vi.fn();
    const o3Stops: readonly EffortStop[] = [
      { value: "", label: "Auto" },
      { value: "low", label: "Low" },
      { value: "medium", label: "Med" },
      { value: "high", label: "High" },
    ];
    const { rerender } = render(
      <TooltipProvider>
        <EffortSlider
          stops={o3Stops}
          value="high"
          allowRecommit
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );

    const slider = screen.getByRole("slider", { name: "Reasoning effort" });
    mockTrackRect(slider, 0, 222);

    fireEvent.pointerDown(slider, { pointerId: 1, button: 0, clientX: 211 });
    fireEvent.pointerUp(slider, { pointerId: 1, button: 0, clientX: 211 });
    expect(onValueChange).toHaveBeenCalledTimes(1);
    expect(onValueChange).toHaveBeenCalledWith("high");

    onValueChange.mockClear();
    const endConfirm = new KeyboardEvent("keydown", { key: "End", bubbles: true, cancelable: true });
    slider.dispatchEvent(endConfirm);
    expect(endConfirm.defaultPrevented).toBe(true);
    expect(onValueChange).toHaveBeenCalledTimes(1);
    expect(onValueChange).toHaveBeenCalledWith("high");

    rerender(
      <TooltipProvider>
        <EffortSlider
          stops={o3Stops}
          value="high"
          allowRecommit={false}
          onValueChange={onValueChange}
          ariaLabel="Reasoning effort"
          labelSizers={SIZERS}
        />
      </TooltipProvider>,
    );
    onValueChange.mockClear();
    const endStored = new KeyboardEvent("keydown", { key: "End", bubbles: true, cancelable: true });
    slider.dispatchEvent(endStored);
    expect(endStored.defaultPrevented).toBe(true);
    expect(onValueChange).not.toHaveBeenCalled();
  });
});
