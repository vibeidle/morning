import { ChevronDown, ChevronRight, ChevronUp, Plus, Search, X } from "lucide-react";
import { useEffect, useRef, type ReactNode } from "react";
import { PageBreadcrumbTitle } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

/**
 * DetailBackBreadcrumb renders the unified `<listLabel> / <title>` breadcrumb inside PageHeader aligned to the 52px title baseline.
 */
export function DetailBackBreadcrumb({
  listLabel,
  title,
  onBack,
}: {
  listLabel: string;
  title: string;
  onBack: () => void;
}) {
  useLocale();
  return (
    <nav aria-label={workbenchText.breadcrumbAria} className="app-no-drag flex min-w-0 items-center gap-0.5 text-sm">
      <button
        type="button"
        onClick={onBack}
        className="inline-flex h-[26px] shrink-0 items-center rounded-control px-1.5 text-sm text-muted-foreground transition-colors hover:bg-hover hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring whitespace-nowrap"
      >
        <span>{listLabel}</span>
      </button>
      <span aria-hidden className="shrink-0 text-faint">
        /
      </span>
      <span aria-current="page" className="inline-flex h-[26px] min-w-0 items-center px-1.5">
        <PageBreadcrumbTitle title={title} className="max-w-[520px] text-sm leading-normal" />
      </span>
    </nav>
  );
}

/**
 * DetailStepper renders the compact `n / N [↑][↓]` group stepper inside PageHeader (SPEC §5.4).
 * When the opened item is not present in the currently loaded list, hides stepper buttons and
 * displays an out-of-list indicator with a direct return-to-list button.
 */
export function DetailStepper({
  index,
  loadedCount,
  total,
  outOfList,
  onPrev,
  onNext,
  onBackToList,
  disabled = false,
}: {
  index: number;
  loadedCount: number;
  total: number;
  outOfList: boolean;
  onPrev: () => void;
  onNext: () => void;
  onBackToList: () => void;
  disabled?: boolean;
}) {
  useLocale();
  const canPrev = !outOfList && !disabled && index > 0;
  const canNext = !outOfList && !disabled && index >= 0 && index < loadedCount - 1;

  if (outOfList) {
    return (
      <div
        data-stepper-out-of-list=""
        className="mr-1 flex items-center gap-2 border-r border-border-subtle pr-2.5 text-xs text-muted-foreground whitespace-nowrap"
      >
        <span>{workbenchText.outOfListLabel}</span>
        <span aria-hidden className="text-faint">
          ·
        </span>
        <button
          type="button"
          onClick={onBackToList}
          className="font-medium text-foreground underline-offset-2 hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-chip whitespace-nowrap"
        >
          {workbenchText.backToList}
        </button>
      </div>
    );
  }

  if (index < 0 || loadedCount <= 0) return null;

  const displayTotal = Math.max(total, loadedCount);

  return (
    <div
      data-detail-stepper=""
      className="mr-0.5 flex items-center gap-0.5 border-r border-border-subtle pr-2"
    >
      <span className="mr-1 font-mono text-[11px] text-muted-foreground tabular whitespace-nowrap">
        {index + 1} / {displayTotal}
      </span>
      <button
        type="button"
        disabled={!canPrev}
        aria-label={workbenchText.prevItem}
        title={workbenchText.prevItem}
        onClick={onPrev}
        className={cn(
          "inline-flex size-[26px] items-center justify-center rounded-control text-sidebar-foreground transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
          canPrev ? "hover:bg-hover hover:text-foreground" : "cursor-default opacity-35",
        )}
      >
        <ChevronUp aria-hidden className="size-3.5" />
      </button>
      <button
        type="button"
        disabled={!canNext}
        aria-label={workbenchText.nextItem}
        title={workbenchText.nextItem}
        onClick={onNext}
        className={cn(
          "inline-flex size-[26px] items-center justify-center rounded-control text-sidebar-foreground transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
          canNext ? "hover:bg-hover hover:text-foreground" : "cursor-default opacity-35",
        )}
      >
        <ChevronDown aria-hidden className="size-3.5" />
      </button>
    </div>
  );
}

/**
 * WorkbenchToolbarNewButton renders the unified primary creation action placed on the right side
 * of WorkbenchTableToolbar (D-45). Collapses to an icon-only button when the toolbar container is <640px.
 */
export function WorkbenchToolbarNewButton({
  label,
  onClick,
}: {
  label: string;
  onClick: () => void;
}) {
  return (
    <Button
      type="button"
      size="sm"
      aria-label={label}
      title={label}
      onClick={onClick}
      className="h-8 w-8 shrink-0 p-0 @min-[640px]:w-auto @min-[640px]:px-3"
    >
      <Plus className="size-3.5 shrink-0" aria-hidden />
      <span className="hidden @min-[640px]:inline">{label}</span>
    </Button>
  );
}

/**
 * WorkbenchTableToolbar renders the search input, summary counter, optional filter pills,
 * and right-aligned creation action above every workbench table.
 */
export function WorkbenchTableToolbar({
  searchValue,
  onSearchChange,
  onClearSearch,
  searchPlaceholder,
  searchAriaLabel,
  summary,
  extra,
  action,
}: {
  searchValue: string;
  onSearchChange: (value: string) => void;
  onClearSearch?: () => void;
  searchPlaceholder: string;
  searchAriaLabel?: string;
  summary?: ReactNode;
  extra?: ReactNode;
  action?: ReactNode;
}) {
  useLocale();
  return (
    <div
      data-workbench-toolbar=""
      className="@container flex items-center gap-3 px-6 pt-3.5 pb-2.5"
    >
      <div className="relative flex h-8 min-w-0 flex-1 max-w-[300px] items-center rounded-control bg-muted px-2.5 text-muted-foreground focus-within:ring-2 focus-within:ring-ring">
        <Search aria-hidden className="mr-1.5 size-3.5 shrink-0" />
        <input
          type="search"
          aria-label={searchAriaLabel ?? searchPlaceholder}
          placeholder={searchPlaceholder}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          autoComplete="off"
          value={searchValue}
          onChange={(e) => onSearchChange(e.target.value)}
          className="h-full min-w-0 flex-1 border-0 bg-transparent text-[12.5px] text-foreground outline-none placeholder:text-faint"
        />
        {searchValue && (
          <button
            type="button"
            aria-label={shared.clearSearch}
            onClick={() => {
              onSearchChange("");
              onClearSearch?.();
            }}
            className="ml-1 rounded-chip p-0.5 text-muted-foreground hover:text-foreground"
          >
            <X aria-hidden className="size-3" />
          </button>
        )}
      </div>
      {summary && <span className="shrink-0 text-xs text-muted-foreground tabular">{summary}</span>}
      {extra}
      <span className="min-w-0 flex-1" />
      {action}
    </div>
  );
}

/** GroupSectionHeader renders the subtle section heading above an expanded table group. */
export function GroupSectionHeader({
  label,
  count,
  extra,
}: {
  label: string;
  count: number;
  extra?: ReactNode;
}) {
  return (
    <div className="flex items-baseline gap-2 px-4 pt-3.5 pb-1.5 text-[11.5px] font-semibold text-sidebar-foreground">
      <span>{label}</span>
      <span className="font-normal text-faint tabular">{count}</span>
      {extra && <span className="ml-auto font-normal">{extra}</span>}
    </div>
  );
}

/**
 * CollapsibleGroupBar renders the full-width toggle bar for anti-starvation collapsed groups
 * with expand/collapse chevron, count, and optional hint text.
 */
export function CollapsibleGroupBar({
  label,
  count,
  expanded,
  hint,
  onToggle,
  testAttr,
}: {
  label: string;
  count: number;
  expanded: boolean;
  hint?: string;
  onToggle: () => void;
  testAttr?: string;
}) {
  useLocale();
  const countText = formatMessage(
    expanded ? workbenchText.groupCountExpanded : workbenchText.groupCountCollapsed,
    { count },
  );
  return (
    <button
      type="button"
      aria-expanded={expanded}
      data-collapsible-group={testAttr}
      onClick={onToggle}
      className="mt-2 flex h-9 w-full items-center gap-1.5 rounded-card border border-border-subtle bg-sidebar/60 px-3 text-left text-[12.5px] text-sidebar-foreground transition-colors hover:bg-hover hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
    >
      {expanded ? (
        <ChevronDown aria-hidden className="size-3.5 shrink-0" />
      ) : (
        <ChevronRight aria-hidden className="size-3.5 shrink-0" />
      )}
      <span className="font-semibold text-foreground">{label}</span>
      <span className="tabular">{countText}</span>
      <span className="flex-1" />
      {hint && <span className="text-xs text-faint">{hint}</span>}
    </button>
  );
}

/**
 * useSaveShortcut binds Cmd/Ctrl+S to onSave while enabled, ignoring presses when a modal dialog is open.
 */
export function useSaveShortcut(enabled: boolean, onSave: () => void) {
  const saveRef = useRef(onSave);
  saveRef.current = onSave;
  useEffect(() => {
    if (!enabled) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (
        (event.metaKey || event.ctrlKey) &&
        event.key.toLowerCase() === "s" &&
        !event.altKey &&
        !event.shiftKey
      ) {
        if (document.querySelector('[role="dialog"], [role="alertdialog"]')) return;
        event.preventDefault();
        saveRef.current();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [enabled]);
}
