import { Popover as PopoverPrimitive } from "radix-ui";
import type { ReactNode, Ref } from "react";
import { Popover, PopoverContent } from "@/components/ui/menu";

export function CommandMenu({ anchor, label, close, children, className, contentRef, side = "bottom", neutralFocus = false }: {
  anchor: HTMLElement; label: string; close: () => void; children: ReactNode; className?: string;
  contentRef?: Ref<HTMLDivElement>; side?: "bottom" | "right"; neutralFocus?: boolean;
}) {
  return <Popover open onOpenChange={open => { if (!open) close(); }}>
    <PopoverPrimitive.Anchor virtualRef={{ current: anchor }} />
    <PopoverContent ref={contentRef} role="menu" aria-label={label} side={side} sideOffset={2} alignOffset={side === "right" ? 67 : 0} collisionPadding={4}
      className={`grid max-h-(--radix-popover-content-available-height) w-max min-w-40 overflow-y-auto p-1.5 [&>button]:flex [&>button]:h-[30px] [&>button]:items-center [&>button]:gap-2.5 [&>button]:rounded-control [&>button]:px-2 [&>button]:text-left [&>button:focus-visible]:bg-hover [&>button:hover]:bg-hover [&>button:disabled]:opacity-50 ${className ?? ""}`}
      onOpenAutoFocus={neutralFocus ? event => { event.preventDefault(); (event.target as HTMLElement).focus({ preventScroll: true }); } : undefined}
      onCloseAutoFocus={event => event.preventDefault()} onEscapeKeyDown={() => {
        const source = anchor.matches("th") ? anchor.querySelector("button") : anchor;
        source?.focus({ preventScroll: true });
      }}
      onKeyDown={event => {
        if (event.defaultPrevented || event.target instanceof HTMLInputElement || !["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
        const items = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"));
        if (!items.length) return;
        event.preventDefault();
        const index = items.indexOf(document.activeElement as HTMLButtonElement);
        const next = event.key === "Home" ? 0 : event.key === "End" ? items.length - 1 : (index + (event.key === "ArrowUp" ? -1 : 1) + items.length) % items.length;
        items[next].focus();
      }}>{children}</PopoverContent>
  </Popover>;
}
