import { Check, Copy, Search, X } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Badge, KeyValue, Skeleton, Spinner, StatusDot, type Tone } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import { copyTextToClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/utils";
import { shared } from "@/locales/shared";

/** Status vocabularies from the API mapped to a tone and a Chinese label. */
const statuses: Record<string, [Tone, keyof typeof shared]> = {
  // Runs, steps and agent executions.
  running: ["primary", "statusRunning"],
  in_progress: ["primary", "statusRunning"],
  pending: ["neutral", "statusQueued"],
  queued: ["neutral", "statusQueued"],
  claimed: ["primary", "statusClaimed"],
  evicted: ["warning", "statusEvicted"],
  succeeded: ["success", "statusSucceeded"],
  completed: ["success", "statusSucceeded"],
  committed: ["success", "statusSaved"],
  partial: ["warning", "statusPartial"],
  failed: ["danger", "statusFailed"],
  denied_by_plugin: ["danger", "statusDeniedByPlugin"],
  canceled: ["neutral", "statusCanceled"],
  skipped: ["neutral", "statusSkipped"],
  interrupted: ["warning", "statusInterrupted"],
  awaiting_input: ["warning", "statusNeedsReview"],
  // Outbox.
  done: ["success", "statusSucceeded"],
  scheduled: ["primary", "statusScheduled"],
  draft: ["warning", "statusNeedsReview"],
  // Files.
  success: ["success", "statusAvailable"],
  // Accounts.
  normal: ["success", "statusNormal"],
  banned: ["danger", "statusBanned"],
  // Webhooks.
  enabled: ["success", "statusEnabled"],
  disabled: ["outline", "statusDisabled"],
  online: ["success", "statusOnline"],
  offline: ["neutral", "statusOffline"],
  // Backup.
  waiting: ["neutral", "statusWaiting"],
  syncing: ["primary", "statusSyncing"],
  ready: ["success", "statusReady"],
  error: ["danger", "statusError"],
  // Issues.
  open: ["warning", "statusOpen"],
  resolved: ["success", "statusResolved"],
  dismissed: ["neutral", "statusDismissed"],
  unknown: ["warning", "statusOutcomeUnknown"],
  outcome_unknown: ["warning", "statusOutcomeUnknown"],
};

/** statusTone is the badge tone for an API status value; unknown values stay neutral. */
export function statusTone(status?: string): Tone {
  return status ? (statuses[status]?.[0] ?? "neutral") : "neutral";
}

/** statusLabel is the Chinese label for an API status value, reused outside of StatusBadge. */
export function statusLabel(status?: string): string {
  if (!status) return "";
  const catalogKey = statuses[status]?.[1];
  return catalogKey ? shared[catalogKey] as string : status;
}

export function StatusBadge({ status, className, reason, label, children }: { status?: string; className?: string; reason?: string; label?: string; children?: ReactNode }) {
  if (!status && !children) return null;
  if (status === "online" || status === "offline") return <StatusDot tone={statusTone(status)} label={statusLabel(status)} />;
  return (
    <Badge tone={status ? statusTone(status) : "primary"} className={className} title={reason}>
      {(status === "running" || status === "in_progress") && <Spinner className="size-3 text-current" />}
      {children}{children && status && " · "}
      {label ?? statusLabel(status)}
    </Badge>
  );
}

export const triggerLabels: Record<string, string> = new Proxy<Record<string, keyof typeof shared>>({
  manual: "triggerManual", message: "triggerMessage", event: "triggerEvent", once: "triggerOnce", interval: "triggerInterval", cron: "triggerCron",
}, { get: (labels, key: string | symbol) => typeof key === "string" && key in labels ? shared[labels[key] as keyof typeof shared] as string : undefined });

/** holdReasonLabels explains why an outbox record was held as a draft. */
export const holdReasonLabels: Record<string, string> = new Proxy<Record<string, keyof typeof shared>>({
  approval_required: "holdApproval", policy_draft: "holdPolicyDraft", not_authorized: "holdNotAuthorized", needs_selection: "holdNeedsSelection",
}, { get: (labels, key: string | symbol) => typeof key === "string" && key in labels ? shared[labels[key] as keyof typeof shared] as string : undefined });

/** authorKindLabels names the outbox author kind; the ID stays separate. */
export const authorKindLabels: Record<string, string> = new Proxy<Record<string, keyof typeof shared>>({
  run: "authorRun", chat_turn: "authorChat", external_agent: "authorExternal", principal: "authorPrincipal",
}, { get: (labels, key: string | symbol) => typeof key === "string" && key in labels ? shared[labels[key] as keyof typeof shared] as string : undefined });

/** CopyButton copies a value and confirms briefly without moving focus. */
export function CopyButton({ value, label = shared.copy, className }: { value: string; label?: string; className?: string }) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const t = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(t);
  }, [copied]);
  return (
    <Button
      variant="ghost"
      size="icon-sm"
      className={cn("size-7", className)}
      aria-label={copied ? shared.copied : label}
      title={copied ? shared.copied : label}
      onClick={async () => {
        try {
          await copyTextToClipboard(value);
          setCopied(true);
        } catch {
          const { toast } = await import("sonner");
          toast.error(shared.copyFailed);
        }
      }}
    >
      {copied ? <Check className="size-3.5 text-success" /> : <Copy className="size-3.5" />}
    </Button>
  );
}

/**
 * IDText shows a resource ID in mono with a copy affordance.
 *
 * Both min-width/max-width constraints are needed for truncation: min-w-0 lets the inner flex span shrink
 * below its content width (a monospace resource ID cannot wrap, so truncate otherwise never applies).
 * max-w-full keeps the outer inline-flex shrink-to-fit box within its cell; its min-content width is still
 * the full ID, which would otherwise overflow and widen the page. The title and copy button expose the full ID.
 */
export function IDText({ value, className }: { value?: string; className?: string }) {
  if (!value) return null;
  return (
    <span className={cn("inline-flex min-w-0 max-w-full items-center gap-0.5", className)}>
      <span className="min-w-0 truncate font-mono text-xs" title={value}>
        {value}
      </span>
      <CopyButton value={value} label={shared.copyID} className="size-6" />
    </span>
  );
}

export function TechInfo({ items, title = shared.techInfo, stacked = false, children }: { items: [field: string, value: string | undefined, display?: string][]; title?: string; stacked?: boolean; children?: ReactNode }) {
  const rows = items.filter((item): item is [string, string, string?] => !!item[1] || (item[1] === "" && item[2] !== undefined));
  if (!rows.length) return null;
  return <details className="min-w-0 max-w-full text-sm">
    <summary className="w-fit cursor-pointer font-medium text-muted-foreground">{title}</summary>
    <KeyValue stacked={stacked} className="mt-2" items={rows.map(([field, value, display]) => [field, <div className="flex min-w-0 max-w-full items-start gap-1"><pre className="max-h-64 min-w-0 flex-1 overflow-auto text-xs whitespace-pre-wrap wrap-anywhere">{display ?? value}</pre><CopyButton value={value} label={shared.copyValue(field)} className="shrink-0" /></div>])} />
    {children}
  </details>;
}

/** SearchInput debounces typing so list queries are not issued per keystroke. */
export function SearchInput({ value, onChange, placeholder = shared.search, className, delay = 300 }: { value: string; onChange: (value: string) => void; placeholder?: string; className?: string; delay?: number }) {
  const [text, setText] = useState(value);
  useEffect(() => setText(value), [value]);
  useEffect(() => {
    if (text === value) return;
    const t = setTimeout(() => onChange(text), delay);
    return () => clearTimeout(t);
  }, [text, value, onChange, delay]);
  return (
    <div className={cn("relative", className)}>
      <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
      <Input
        type="search"
        aria-label={placeholder}
        placeholder={placeholder}
        value={text}
        onChange={(e) => setText(e.target.value)}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        autoComplete="off"
        className="pr-8 pl-8"
      />
      {text && (
        <button type="button" aria-label={shared.clearSearch} onClick={() => (setText(""), onChange(""))} className="absolute top-1/2 right-2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground">
          <X className="size-3.5" />
        </button>
      )}
    </div>
  );
}

/** LoadMore continues a cursor list; it never claims completeness beyond has_more_after. */
export function LoadMore({ hasNextPage, isFetchingNextPage, fetchNextPage, count, total }: { hasNextPage?: boolean; isFetchingNextPage?: boolean; fetchNextPage: () => unknown; count: number; total?: number }) {
  if (!hasNextPage && count === 0) return null;
  return (
    <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-3 px-1 py-2 text-xs text-muted-foreground">
      <span className="tabular">
        {shared.shown} {count}
        {total !== undefined && ` / ${total}`}
      </span>
      {hasNextPage && (
        <Button variant="outline" size="sm" disabled={isFetchingNextPage} onClick={() => fetchNextPage()}>
          {isFetchingNextPage ? shared.loading : shared.loadMore}
        </Button>
      )}
    </div>
  );
}

/** Table primitives keep data tables visually consistent and horizontally scrollable on narrow screens. */
export function Table({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div className={cn("@container overflow-x-auto rounded-card border bg-card", className)}>
      <table className="w-full border-collapse text-sm">{children}</table>
    </div>
  );
}

export function Th({ children, className }: { children?: ReactNode; className?: string }) {
  return <th className={cn("h-9 border-b bg-muted/40 px-3 text-left text-xs font-medium whitespace-nowrap text-muted-foreground", className)}>{children}</th>;
}

export function Td({ children, className, colSpan }: { children?: ReactNode; className?: string; colSpan?: number }) {
  return (
    <td colSpan={colSpan} className={cn("border-b px-3 py-2.5 align-middle [tr:last-child_&]:border-b-0", className)}>
      {children}
    </td>
  );
}

export function TableSkeleton({ rows = 5, cols = 4 }: { rows?: number; cols?: number }) {
  return (
    <>
      {Array.from({ length: rows }, (_, r) => (
        <tr key={r}>
          {Array.from({ length: cols }, (_, c) => (
            <Td key={c}>
              <Skeleton className="h-4 w-full max-w-40" />
            </Td>
          ))}
        </tr>
      ))}
    </>
  );
}

/**
 * Section is a titled card region inside detail pages.
 *
 * min-w-0 handles Section as a grid/flex cell: its automatic minimum width (min-width: auto) uses min-content.
 * A nested Table (min-w-[640px]) would widen the track and make the entire page scroll on narrow screens,
 * leaving no constrained container for the table's overflow-x-auto. Zero lets the cell shrink and keeps scrolling inside the table.
 * Outside a grid/flex cell, min-width does not affect this layout and geometry stays unchanged.
 */
export function Section({ title, description, actions, children, className }: { title: ReactNode; description?: ReactNode; actions?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={cn("min-w-0 rounded-lg border bg-card", className)}>
      <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3">
        <div className="min-w-0">
          <h2 className="text-sm font-semibold">{title}</h2>
          {description && <p className="mt-0.5 text-xs text-muted-foreground">{description}</p>}
        </div>
        {actions && <div className="flex items-center gap-2">{actions}</div>}
      </div>
      <div className="p-4">{children}</div>
    </section>
  );
}

/** TagList renders string chips that wrap instead of truncating. */
export function TagList({ items, empty }: { items?: string[]; empty?: ReactNode }) {
  if (!items?.length) return <span className="text-muted-foreground">{empty}</span>;
  return (
    <span className="flex flex-wrap gap-1">
      {items.map((item) => (
        <Badge key={item} tone="outline" className="font-mono font-normal">
          {item}
        </Badge>
      ))}
    </span>
  );
}
