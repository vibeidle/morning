import { cva, type VariantProps } from "class-variance-authority";
import { AlertTriangle, Inbox, Loader2, RotateCw } from "lucide-react";
import { useState, type ComponentProps, type CSSProperties, type ReactNode } from "react";
import { errorMessage } from "@/lib/api";
import { avatarPalette, cn, formatDateTime, formatRelative, hueOf, initials } from "@/lib/utils";
import { shared } from "@/locales/shared";
import { Button } from "./button";

export const badgeVariants = cva("inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs font-medium whitespace-nowrap [&_svg]:size-3", {
  variants: {
    tone: {
      neutral: "border-border bg-muted text-muted-foreground",
      primary: "border-primary/20 bg-primary-soft text-primary",
      success: "border-success/25 bg-success-soft text-success",
      warning: "border-warning/30 bg-warning-soft text-warning",
      danger: "border-destructive/25 bg-destructive-soft text-destructive",
      outline: "border-border text-foreground",
    },
  },
  defaultVariants: { tone: "neutral" },
});

export function Badge({ className, tone, ...props }: ComponentProps<"span"> & VariantProps<typeof badgeVariants>) {
  return <span className={cn(badgeVariants({ tone }), className)} {...props} />;
}

export type Tone = NonNullable<VariantProps<typeof badgeVariants>["tone"]>;

/** StatusDot pairs a coloured shape with text so colour is never the only signal. */
export function StatusDot({ tone, label, pulse }: { tone: Tone; label: ReactNode; pulse?: boolean }) {
  const color = { neutral: "bg-muted-foreground/60", primary: "bg-primary", success: "bg-success", warning: "bg-warning", danger: "bg-destructive", outline: "bg-border" }[tone];
  return (
    <span className="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap text-xs text-muted-foreground">
      {tone === "danger" ? (
        <svg viewBox="0 0 10 10" className="size-2.5 shrink-0 text-destructive" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
          <path d="M2.2 2.2l5.6 5.6M7.8 2.2l-5.6 5.6" />
        </svg>
      ) : (
        <span className="relative flex size-2 shrink-0">
          {pulse && <span className={cn("absolute inline-flex size-full animate-ping rounded-full opacity-60", color)} />}
          <span className={cn("relative inline-flex size-2 rounded-full", color)} />
        </span>
      )}
      {label}
    </span>
  );
}

export function Skeleton({ className, ...props }: ComponentProps<"div">) {
  return <div className={cn("animate-pulse rounded-md bg-muted", className)} {...props} />;
}

export function Spinner({ className }: { className?: string }) {
  return <Loader2 className={cn("size-4 animate-spin text-muted-foreground", className)} aria-hidden="true" />;
}

export function Avatar({ name, id, src, size = 32, className }: { name?: string; id?: string; src?: string; size?: number; className?: string }) {
  const [failedSrc, setFailedSrc] = useState<string | undefined>(undefined);
  const hue = hueOf(id ?? name);
  const light = avatarPalette(hue, false);
  const dark = avatarPalette(hue, true);
  return (
    <span
      className={cn(
        "relative inline-flex shrink-0 items-center justify-center overflow-hidden rounded-full bg-[var(--avatar-bg-light)] font-medium leading-none text-[var(--avatar-fg-light)] select-none dark:bg-[var(--avatar-bg-dark)] dark:text-[var(--avatar-fg-dark)]",
        className,
      )}
      style={{
        width: size,
        height: size,
        fontSize: Math.max(10, size * 0.38),
        "--avatar-bg-light": light.bg,
        "--avatar-fg-light": light.fg,
        "--avatar-bg-dark": dark.bg,
        "--avatar-fg-dark": dark.fg,
      } as CSSProperties}
      aria-hidden="true"
    >
      {initials(name)}
      {src && failedSrc !== src && (
        <img
          src={src}
          alt=""
          loading="lazy"
          referrerPolicy="no-referrer"
          className="absolute inset-0 size-full object-cover"
          onError={() => setFailedSrc(src)}
        />
      )}
    </span>
  );
}

export function EmptyState({ icon, title, description, action, className }: { icon?: ReactNode; title: ReactNode; description?: ReactNode; action?: ReactNode; className?: string }) {
  return (
    <div className={cn("flex flex-col items-center justify-center gap-2 px-6 py-12 text-center", className)}>
      <div aria-hidden="true" className="mb-1 flex size-10 items-center justify-center rounded-full bg-muted text-muted-foreground [&_svg]:size-5">{icon ?? <Inbox />}</div>
      <p className="text-base font-semibold">{title}</p>
      {description && <p className="max-w-sm text-sm text-muted-foreground">{description}</p>}
      {action && <div className="mt-2">{action}</div>}
    </div>
  );
}

export function LoadError({ resource, error, onRetry, disabled, children }: { resource: keyof typeof shared.resources; error: unknown; onRetry: () => void; disabled?: boolean; children?: ReactNode }) {
  return (
    <div role="alert" className="grid min-w-0 justify-items-start gap-2 rounded-card border p-4 text-sm">
      <p className="flex items-center gap-2 font-medium"><AlertTriangle aria-hidden="true" className="size-4 shrink-0 text-destructive" />{shared.loadErrorTitle(shared.resources[resource])}</p>
      {children}
      <Button variant="outline" size="sm" disabled={disabled} onClick={onRetry}><RotateCw />{shared.retry}</Button>
      <details className="w-full text-xs text-muted-foreground"><summary className="w-fit cursor-pointer">{shared.details}</summary><pre data-locale-data className="mt-1 whitespace-pre-wrap wrap-anywhere">{errorMessage(error)}</pre></details>
    </div>
  );
}

export function ErrorState({ error }: { error: unknown }) {
  return <p role="alert" data-locale-data className="text-sm text-destructive wrap-anywhere">{errorMessage(error)}</p>;
}

export function Timestamp({ value }: { value?: string }) {
  const text = formatRelative(value);
  return text ? <time dateTime={value} title={formatDateTime(value, true)}>{text}</time> : null;
}

/** KeyValue renders a compact definition list for detail panes, either two-column or stacked single-column. */
export function KeyValue({ items, className, stacked = false }: { items: [ReactNode, ReactNode][]; className?: string; stacked?: boolean }) {
  return (
    <dl className={cn(stacked ? "grid grid-cols-[minmax(0,1fr)] min-w-0 gap-y-2.5 text-sm" : "grid grid-cols-[minmax(6rem,auto)_1fr] gap-x-4 gap-y-2 text-sm", className)}>
      {items.map(([k, v], i) => v !== undefined && v !== null && v !== "" && v !== false && (
        <div key={i} className={stacked ? "grid grid-cols-[minmax(0,1fr)] min-w-0 gap-0.5" : "contents"}>
          <dt className={stacked ? "text-[11px] font-medium text-muted-foreground" : "text-muted-foreground"}>{k}</dt>
          <dd className={stacked ? "min-w-0 text-xs text-foreground wrap-anywhere" : "min-w-0 wrap-anywhere"}>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

export function Code({ className, ...props }: ComponentProps<"pre">) {
  return <pre className={cn("max-h-96 overflow-auto rounded-md bg-muted p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere", className)} {...props} />;
}
