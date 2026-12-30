import { operationsControlsText } from "@/locales/operations-controls";
import { formatMessage } from "@/locales/format-message";
import { MoreHorizontal } from "lucide-react";
import { createContext, useContext, useState, type ComponentProps, type KeyboardEvent, type MouseEvent as ReactMouseEvent, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
import { cn } from "@/lib/utils";

function moveRow(event: KeyboardEvent<HTMLElement>) {
  if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
  const row = (event.target as HTMLElement).closest("li, tr");
  const next = event.key === "ArrowDown" ? row?.nextElementSibling : row?.previousElementSibling;
  const focus = next?.querySelector<HTMLElement>("[data-row-title] > a, [data-row-title] > button") ?? (next instanceof HTMLElement && next.tabIndex === 0 ? next : null);
  if (focus) { event.preventDefault(); focus.focus(); }
}

export function ObjectList(props: ComponentProps<"ul">) {
  return <ul className="min-w-0 divide-y rounded-card border bg-card" onKeyDown={moveRow} {...props} />;
}

export function RowDescription({ description, suffix }: { description?: ReactNode; suffix?: string }) {
  return <div className="flex min-w-0 items-baseline text-[13px] text-muted-foreground"><span className="truncate">{description}</span>{suffix && <span className="shrink-0 whitespace-pre text-faint">{description ? " · " : ""}{suffix}</span>}</div>;
}

export function ObjectRow({ title, icon, description, suffix, status, action, ...row }: Omit<ComponentProps<"li">, "title"> & { title: ReactNode; icon: ReactNode; description?: ReactNode; suffix?: string; status?: ReactNode; action?: ReactNode }) {
  return <li className="relative flex min-h-[52px] items-center gap-3 px-3 py-1.5 hover:bg-muted/40 focus-within:bg-muted/40" {...row}>
    <span aria-hidden className="shrink-0 text-muted-foreground [&_svg]:size-4">{icon}</span>
    <div className="min-w-0 flex-1">
      <div data-row-title className="truncate text-sm font-medium [&>:is(a,button)]:after:absolute [&>:is(a,button)]:after:inset-0">{title}</div>
      <RowDescription description={description} suffix={suffix} />
    </div>
    {status && <div className="flex shrink-0 items-center gap-1.5">{status}</div>}
    {action && <div className="relative shrink-0">{action}</div>}
  </li>;
}

export function duplicateTitles(titles: string[]) {
  const seen = new Set<string>();
  const duplicates = new Set<string>();
  for (const title of titles) {
    if (seen.has(title)) duplicates.add(title);
    seen.add(title);
  }
  return duplicates;
}

/**
 * shouldIgnoreRowClick reports whether a click event inside a table row originated
 * from an interactive child control, modifier click, or an active text selection.
 */
export function shouldIgnoreRowClick(
  event: Pick<ReactMouseEvent, "defaultPrevented" | "button" | "metaKey" | "ctrlKey" | "shiftKey" | "altKey" | "target">,
): boolean {
  if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
    return true;
  }
  const target = event.target as HTMLElement | null;
  if (
    target?.closest(
      "a, button, input, select, textarea, summary, [role='button'], [role='switch'], [role='checkbox'], [role='menuitem'], [data-row-interactive]",
    )
  ) {
    return true;
  }
  const selection = typeof window !== "undefined" ? window.getSelection?.() : null;
  if (selection && !selection.isCollapsed && selection.toString().trim().length > 0) {
    return true;
  }
  return false;
}

type Confirmation = Pick<ComponentProps<typeof ConfirmDialog>, "title" | "description" | "confirmLabel" | "destructive" | "onConfirm">;
const RowConfirmation = createContext<((confirmation: Confirmation) => void) | null>(null);

export function MenuRow({ menu = true, children, className, ...row }: ComponentProps<"tr"> & { menu?: boolean }) {
  const [open, setOpen] = useState(false);
  const [confirmation, setConfirmation] = useState<Confirmation>();
  return <RowConfirmation.Provider value={setConfirmation}><DropdownMenu open={open} onOpenChange={setOpen}>
    <tr {...row} tabIndex={0} className={cn("group relative hover:bg-muted/40 focus-within:bg-muted/40", className)}
      onContextMenu={event => { if (menu) { event.preventDefault(); setOpen(true); } }}
      onKeyDown={event => {
        if (menu && event.shiftKey && event.key === "F10") { event.preventDefault(); setOpen(true); }
        else if (event.key === "Enter" && event.target === event.currentTarget) event.currentTarget.querySelector<HTMLElement>("[data-row-title] > a, [data-row-title] > button")?.click();
        else if (event.currentTarget.contains(event.target as Node)) moveRow(event);
      }}>{children}</tr>
  </DropdownMenu>{confirmation && <ConfirmDialog {...confirmation} open onOpenChange={next => !next && setConfirmation(undefined)} />}</RowConfirmation.Provider>;
}

export function ConfirmRowAction({ children, ...confirmation }: Confirmation & { children: ReactNode }) {
  const confirm = useContext(RowConfirmation)!;
  return <DropdownMenuItem destructive={confirmation.destructive !== false} onSelect={() => confirm(confirmation)}>{children}</DropdownMenuItem>;
}

export function RowMenu({ name, children, loading }: { name: string; children: ReactNode; loading?: boolean }) {
  const label = formatMessage(operationsControlsText.actionsFor, { name });
  return <><DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" loading={loading} aria-label={label} title={label} className="relative [@media(hover:hover)_and_(min-width:900px)]:opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 data-[state=open]:opacity-100"><MoreHorizontal /></Button></DropdownMenuTrigger>
    <DropdownMenuContent align="end">{children}</DropdownMenuContent></>;
}
