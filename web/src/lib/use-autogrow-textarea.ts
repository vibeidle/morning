import { useLayoutEffect, type RefObject } from "react";

export function supportsNativeFieldSizing(): boolean {
  return (
    typeof CSS !== "undefined" &&
    typeof CSS.supports === "function" &&
    CSS.supports("field-sizing: content")
  );
}

function findScrollContainer(element: HTMLElement | null): HTMLElement | null {
  let node = element?.parentElement ?? null;
  while (node) {
    const style = typeof getComputedStyle === "function" ? getComputedStyle(node) : null;
    const overflowY = style?.overflowY ?? "";
    if (overflowY === "auto" || overflowY === "scroll" || overflowY === "overlay") {
      return node;
    }
    node = node.parentElement;
  }
  return null;
}

export function resizeTextareaToContent(
  element: HTMLTextAreaElement,
  options: {
    minHeight?: number;
    maxHeight?: number;
    forceFallback?: boolean;
  } = {},
): void {
  const { minHeight = 32, maxHeight, forceFallback = false } = options;
  if (!forceFallback && supportsNativeFieldSizing()) {
    element.style.height = "";
    element.style.overflowY = "";
    return;
  }
  const scroller = findScrollContainer(element);
  const savedScrollTop = scroller?.scrollTop ?? 0;
  element.style.height = "0px";
  const measured = element.scrollHeight || minHeight;
  const clamped = Math.max(minHeight, maxHeight ? Math.min(maxHeight, measured) : measured);
  element.style.height = `${clamped}px`;
  element.style.overflowY = maxHeight && measured > maxHeight ? "auto" : "hidden";
  if (scroller) {
    scroller.scrollTop = savedScrollTop;
  }
}

export function useAutogrowTextarea(
  ref: RefObject<HTMLTextAreaElement | null>,
  value: string,
  options: {
    enabled?: boolean;
    minHeight?: number;
    maxHeight?: number;
    forceFallback?: boolean;
  } = {},
): void {
  const { enabled = true, minHeight = 32, maxHeight, forceFallback = false } = options;
  useLayoutEffect(() => {
    if (!enabled) return;
    const element = ref.current;
    if (!element) return;
    resizeTextareaToContent(element, { minHeight, maxHeight, forceFallback });
  }, [ref, value, enabled, minHeight, maxHeight, forceFallback]);
}
