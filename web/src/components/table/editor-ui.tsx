import type { ComponentProps, ReactNode, RefObject } from "react";
import { Link, useRouter } from "@tanstack/react-router";
import { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { tableText as wt } from "@/locales/workspace";
import { resolveOptionColorIndex } from "@/lib/workspace-fields";
import type { FieldInfo } from "@/lib/workspace-rows";

export function CellPopover({
  close,
  children,
  onKeyDown,
  virtualRef,
  ...props
}: ComponentProps<typeof PopoverContent> & {
  close: () => void;
  virtualRef?: RefObject<{ getBoundingClientRect: () => DOMRect }>;
}) {
  const { className, ...contentProps } = props;
  return <Popover open onOpenChange={open => { if (!open) close(); }}>
    {virtualRef
      ? <PopoverAnchor virtualRef={virtualRef} />
      : <PopoverTrigger asChild><span aria-hidden="true" className="pointer-events-none absolute inset-0 opacity-0" /></PopoverTrigger>}
    <PopoverContent {...contentProps} align="start" className={`max-h-(--radix-popover-content-available-height) w-[min(22rem,calc(100vw-1rem))] min-w-[min(var(--radix-popover-trigger-width),calc(100vw-1rem))] overflow-auto p-2 ${className ?? ""}`}
      onClick={event => event.stopPropagation()} onPointerDown={event => event.stopPropagation()} onKeyDown={event => { event.stopPropagation(); onKeyDown?.(event); }}>
      {children}
    </PopoverContent>
  </Popover>;
}

function ChipLink({ href, name, className = "truncate" }: { href: string; name: string; className?: string }) {
  const router = useRouter({ warn: false });
  const classes = `underline-offset-2 hover:underline focus-visible:underline ${className}`;
  return router ? <Link to={href} className={classes}>{name}</Link> : <a href={href} className={classes}>{name}</a>;
}

export function CellChip({ name, icon, detail, remove, href, onClick, color = "bg-muted text-foreground" }: { name: string; icon?: ReactNode; detail?: string; remove?: () => void; href?: string; onClick?: (event: React.MouseEvent<HTMLButtonElement>) => void; color?: string }) {
  const nameClass = detail ? "min-w-[2.5em] shrink-[2] truncate" : "truncate";
  return <span className={`inline-flex h-5 min-w-0 max-w-full items-center gap-1 overflow-hidden rounded-chip px-1.5 text-sm leading-none ${color}`}>
    {icon}{onClick ? <button type="button" onClick={onClick} className={`cursor-pointer underline-offset-2 hover:underline focus-visible:underline ${nameClass}`}>{name}</button> : href ? <ChipLink href={href} name={name} className={nameClass} /> : icon || detail || remove ? <span className={nameClass}>{name}</span> : name}
    {detail && <span className="min-w-0 shrink truncate text-muted-foreground">{detail}</span>}
    {remove && <button type="button" aria-label={`${wt("Remove")} ${name}`} onClick={remove} className="ml-0.5 shrink-0 leading-none">×</button>}
  </span>;
}

export const optionClasses = [
  "bg-option-0-bg text-option-0-fg",
  "bg-option-1-bg text-option-1-fg",
  "bg-option-2-bg text-option-2-fg",
  "bg-option-3-bg text-option-3-fg",
  "bg-option-4-bg text-option-4-fg",
  "bg-option-5-bg text-option-5-fg",
  "bg-option-6-bg text-option-6-fg",
  "bg-option-7-bg text-option-7-fg",
  "bg-option-8-bg text-option-8-fg",
  "bg-option-9-bg text-option-9-fg",
];

export function OptionChip({ field, id, remove }: { field: FieldInfo; id: string; remove?: () => void }) {
  const optIndex = field.config.options?.findIndex(item => item.id === id) ?? -1;
  const option = optIndex >= 0 ? field.config.options![optIndex] : undefined;
  const color = resolveOptionColorIndex(option ?? { id }, optIndex >= 0 ? optIndex : undefined);
  return <CellChip name={option?.name ?? id} color={optionClasses[color]} remove={remove} />;
}
