import { Check, ChevronDown, ChevronRight } from "lucide-react";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { cn } from "@/lib/utils";

export type GuidedStepStatus = "done" | "current" | "todo";

export function computeStepStatuses(completed: boolean[]): GuidedStepStatus[] {
  const firstIncomplete = completed.indexOf(false);
  return completed.map((isDone, idx) => {
    if (isDone) return "done";
    if (idx === firstIncomplete) return "current";
    return "todo";
  });
}

/**
 * GuidedStep renders one numbered step in the dedicated-route guided form flow
 * (SPEC §5.6: 26px numbered badge + vertical rail + heading + content).
 */
export function GuidedStep({
  step,
  title,
  description,
  status,
  isLast = false,
  children,
}: {
  step: number;
  title: ReactNode;
  description?: ReactNode;
  status: GuidedStepStatus;
  isLast?: boolean;
  children: ReactNode;
}) {
  return (
    <section
      data-guided-step={step}
      data-step-status={status}
      className="grid min-w-0 grid-cols-[26px_minmax(0,1fr)] gap-x-4"
    >
      <div className="flex flex-col items-center">
        <span
          aria-hidden="true"
          className={cn(
            "flex size-[26px] shrink-0 items-center justify-center rounded-pill text-xs font-semibold tabular-nums transition-colors",
            status === "done" && "bg-primary text-primary-foreground",
            status === "current" && "bg-background text-foreground inset-ring-[1.5px] inset-ring-primary",
            status === "todo" && "bg-muted text-faint",
          )}
        >
          {status === "done" ? <Check className="size-3.5 stroke-[2.4]" aria-hidden /> : step}
        </span>
        {!isLast && <span aria-hidden="true" className="mt-1.5 w-px flex-1 bg-border" />}
      </div>
      <div className={cn("grid min-w-0 content-start gap-4", isLast ? "pb-2" : "pb-8")}>
        <div className="grid min-w-0 gap-0.5 pt-0.5">
          <h2 className="text-[15px] leading-[22px] font-semibold text-foreground">
            {title}
          </h2>
          {description && <p className="text-xs leading-relaxed text-muted-foreground">{description}</p>}
        </div>
        {children}
      </div>
    </section>
  );
}

export interface SegmentedOption<T extends string> {
  value: T;
  label: ReactNode;
  disabled?: boolean;
}

/**
 * SegmentedControl provides an accessible radiogroup pill switch aligned to app.css tokens.
 */
export function SegmentedControl<T extends string>({
  ariaLabel,
  value,
  options,
  onChange,
  className,
}: {
  ariaLabel: string;
  value: T;
  options: readonly SegmentedOption<T>[];
  onChange: (next: T) => void;
  className?: string;
}) {
  return (
    <div
      role="radiogroup"
      aria-label={ariaLabel}
      className={cn(
        "inline-flex w-max max-w-full flex-wrap items-center gap-0.5 self-start rounded-card bg-seg-track p-0.5",
        className,
      )}
    >
      {options.map((opt) => {
        const selected = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            role="radio"
            aria-checked={selected}
            disabled={opt.disabled}
            onClick={() => {
              if (!selected) onChange(opt.value);
            }}
            className={cn(
              "inline-flex h-7 items-center justify-center rounded-control px-3 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-45",
              selected
                ? "bg-sidebar-active font-medium text-foreground shadow-xs"
                : "text-sidebar-foreground hover:text-foreground",
            )}
          >
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}

/**
 * GuidedFormLayout implements the SPEC §5.6 dedicated-route form container:
 * - Main scroll area with `@container/form`
 * - Single-column step flow capped at 896px (`--doc-width`)
 * - 296px sticky live preview panel (gap 32px), total content width cap 1224px, side-by-side at >=1008px and collapsing below form at <1008px
 * - Sticky bottom action bar with Cmd/Ctrl+Enter submission shortcut
 */
export function GuidedFormLayout({
  ariaLabel,
  title,
  description,
  previewAriaLabel,
  previewTitle,
  previewMeta,
  preview,
  footer,
  onSubmit,
  submitEnabled = true,
  children,
}: {
  ariaLabel: string;
  title?: ReactNode;
  description?: ReactNode;
  previewAriaLabel: string;
  previewTitle: ReactNode;
  previewMeta?: ReactNode;
  preview: ReactNode;
  footer: ReactNode;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  submitEnabled?: boolean;
  children: ReactNode;
}) {
  const [compactPreviewOpen, setCompactPreviewOpen] = useState(true);
  const formRef = useRef<HTMLFormElement>(null);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
        if (!submitEnabled) return;
        const form = formRef.current;
        if (!form) return;
        if (document.querySelector('[role="dialog"], [role="alertdialog"]')) return;
        event.preventDefault();
        form.requestSubmit();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [submitEnabled]);

  return (
    <form
      ref={formRef}
      aria-label={ariaLabel}
      noValidate
      onSubmit={onSubmit}
      data-guided-form=""
      className="flex min-h-0 flex-1 flex-col overflow-hidden"
    >
      <div
        data-automation-main-scroll=""
        className="@container/form min-h-0 flex-1 overflow-y-auto overscroll-contain"
      >
        <div
          className="mx-auto box-content flex max-w-[1224px] flex-col items-stretch gap-8 px-4 py-6 sm:px-8 sm:py-7 @[1008px]/form:flex-row @[1008px]/form:items-start"
        >
          <div className="flex min-w-0 flex-1 flex-col max-w-(--doc-width)">
            {(title || description) && (
              <div className="mb-6 grid gap-1">
                {title && <p className="m-0 text-lg font-semibold tracking-tight text-foreground">{title}</p>}
                {description && <p className="text-xs leading-relaxed text-muted-foreground">{description}</p>}
              </div>
            )}
            {children}
          </div>

          <aside
            aria-label={previewAriaLabel}
            data-guided-preview=""
            className="flex w-full min-w-0 shrink-0 flex-col gap-2.5 max-w-(--doc-width) @[1008px]/form:sticky @[1008px]/form:top-0 @[1008px]/form:w-[296px] @[1008px]/form:max-w-none"
          >
            <div className="hidden items-center justify-between gap-2 @[1008px]/form:flex">
              <h2 className="text-xs font-semibold text-foreground">{previewTitle}</h2>
              {previewMeta && <span className="truncate text-[11px] text-muted-foreground">{previewMeta}</span>}
            </div>

            <button
              type="button"
              aria-expanded={compactPreviewOpen}
              onClick={() => setCompactPreviewOpen((prev) => !prev)}
              className="flex h-8 w-full items-center justify-between gap-2 rounded-control border border-border-subtle bg-sidebar/70 px-3 text-xs font-semibold text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring @[1008px]/form:hidden"
            >
              <span className="inline-flex min-w-0 items-center gap-1.5">
                {compactPreviewOpen ? (
                  <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                ) : (
                  <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                )}
                <span className="truncate">{previewTitle}</span>
              </span>
              {previewMeta && <span className="truncate text-[11px] font-normal text-muted-foreground">{previewMeta}</span>}
            </button>

            <div
              data-guided-preview-body=""
              className={cn(
                "grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2.5",
                compactPreviewOpen ? "grid" : "hidden @[1008px]/form:grid",
              )}
            >
              {preview}
            </div>
          </aside>
        </div>
      </div>

      <div
        data-guided-footer=""
        className="shrink-0 border-t border-border-subtle bg-background/95 px-4 py-3 backdrop-blur sm:px-8"
      >
        <div className="mx-auto flex w-full max-w-[1224px] flex-wrap items-center gap-2">
          {footer}
        </div>
      </div>
    </form>
  );
}

/**
 * GuidedSuccessPanel renders the centered completion state after submitting a creation flow.
 */
export function GuidedSuccessPanel({
  ariaLabel,
  icon,
  title,
  description,
  actions,
}: {
  ariaLabel: string;
  icon: ReactNode;
  title: ReactNode;
  description: ReactNode;
  actions: ReactNode;
}) {
  return (
    <section
      aria-label={ariaLabel}
      data-guided-success=""
      className="flex min-h-0 flex-1 items-center justify-center overflow-y-auto p-6"
    >
      <div className="flex w-full max-w-[440px] flex-col items-center gap-2.5 text-center">
        {icon}
        <h2 className="mt-1 text-base font-semibold text-foreground">{title}</h2>
        <p className="text-xs leading-relaxed text-muted-foreground">{description}</p>
        <div className="mt-3 flex flex-wrap items-center justify-center gap-2">{actions}</div>
      </div>
    </section>
  );
}

/**
 * scheduleElementFocus reads a ref on the next animation frame so newly mounted error banners receive focus.
 */
export function scheduleElementFocus(ref: { current: HTMLElement | null }): void {
  requestAnimationFrame(() => ref.current?.focus());
}

/**
 * scheduleFirstInvalidFieldFocus expands any collapsed ancestor <details> for the first invalid
 * field inside a guided form and moves keyboard focus to its control.
 */
export function scheduleFirstInvalidFieldFocus(form: HTMLFormElement, fieldKeys: string[]): void {
  if (fieldKeys.length === 0) return;
  requestAnimationFrame(() => {
    const selector = fieldKeys.map((k) => `[data-field="${k}"]`).join(",");
    const wrapper = form.querySelector<HTMLElement>(selector);
    wrapper?.closest<HTMLDetailsElement>("details")?.setAttribute("open", "");
    const control =
      wrapper?.querySelector<HTMLElement>('[aria-invalid="true"]') ??
      wrapper?.querySelector<HTMLElement>("input, textarea, select, button");
    control?.focus();
    control?.scrollIntoView?.({ block: "center", behavior: "smooth" });
  });
}
