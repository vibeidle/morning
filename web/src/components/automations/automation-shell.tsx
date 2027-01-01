import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Activity, Bot, History, Inbox, ListChecks, Send, X } from "lucide-react";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ComponentProps,
  type ReactNode,
} from "react";
import { PageHeader } from "@/components/layout/app-layout";
import { RegisterSubnavToggleContext } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { client, unwrap, type Automation, type Page as ListPage, type Principal } from "@/lib/api";
import { useAttention } from "@/lib/attention";
import { automationKeys } from "@/lib/automations";
import { useBots } from "@/lib/bots";
import { formatDraftCount } from "@/lib/outbox";
import { isPrimaryModifier } from "@/lib/platform";
import { compact, useCursorList } from "@/lib/query";
import { useRunGroup } from "@/lib/runs";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";
import { shellText } from "@/locales/library";

export type AutomationWorkbenchView = "attention" | "outbox" | "bots" | "automations" | "runs" | "events";

const WorkbenchOverlayContext = createContext<HTMLElement | null>(null);

/** Returns the positioned workbench body element below PageHeader for full-workbench overlays (sibling to the subnav rail). */
export function useWorkbenchOverlayHost(): HTMLElement | null {
  return useContext(WorkbenchOverlayContext);
}

const SUBNAV_MEDIA_QUERY = "(min-width: 960px)";
const SUBNAV_STORAGE_KEY = "morning-automation-workbench-subnav-open";

function readStoredSubnavOpen(): boolean {
  try {
    return localStorage.getItem(SUBNAV_STORAGE_KEY) !== "false";
  } catch {
    return true;
  }
}

function writeStoredSubnavOpen(open: boolean) {
  try {
    localStorage.setItem(SUBNAV_STORAGE_KEY, String(open));
  } catch {
    return;
  }
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  return (
    tag === "INPUT" ||
    tag === "TEXTAREA" ||
    tag === "SELECT" ||
    target.isContentEditable ||
    Boolean(target.closest("[contenteditable='true'], .ProseMirror"))
  );
}

function hasOpenOverlay(): boolean {
  return Boolean(
    document.querySelector(
      '[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"], [aria-modal="true"], [role="menu"][data-state="open"], [data-radix-popper-content-wrapper]',
    ),
  );
}

/**
 * useDetailEscapeBack navigates back to the parent list when Escape is pressed outside inputs/overlays.
 */
export function useDetailEscapeBack(onBack: () => void, enabled = true) {
  const onBackRef = useRef(onBack);
  onBackRef.current = onBack;

  useEffect(() => {
    if (!enabled) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      if (isEditableTarget(event.target)) return;
      if (hasOpenOverlay()) return;
      event.preventDefault();
      onBackRef.current();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [enabled]);
}

/** RailSection groups vertical filter items inside the 228px DirectoryRail. */
export function RailSection({
  title,
  children,
}: {
  title: string;
  children: ReactNode;
}) {
  return (
    <section className="flex flex-col gap-0.5">
      <div className="flex items-center justify-between px-2 pb-1 text-[11px] font-medium text-muted-foreground">
        <span>{title}</span>
      </div>
      {children}
    </section>
  );
}

/** RailItem renders a single 28px (h-7) vertical filter row inside the 228px DirectoryRail. */
export function RailItem({
  label,
  icon,
  count,
  countTone = "plain",
  countClassName,
  title,
  active = false,
  onClick,
}: {
  label: string;
  icon?: ReactNode;
  count?: string | number;
  countTone?: "plain" | "warning" | "danger";
  countClassName?: string;
  title?: string;
  active?: boolean;
  onClick: () => void;
}) {
  const showCount = count !== undefined && count !== "";
  return (
    <button
      type="button"
      aria-pressed={active}
      title={title}
      onClick={onClick}
      className={cn(
        "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
        active
          ? "sidebar-active font-medium text-foreground"
          : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
      )}
    >
      {icon && <span className="inline-flex size-4 shrink-0 items-center justify-center">{icon}</span>}
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {showCount && (
        countTone === "warning" ? (
          <span className={cn("inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-pill bg-warning-soft px-1.5 text-[10.5px] font-semibold text-warning tabular whitespace-nowrap", countClassName)}>
            {count}
          </span>
        ) : countTone === "danger" ? (
          <span className={cn("inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-pill bg-destructive-soft px-1.5 text-[10.5px] font-semibold text-destructive tabular whitespace-nowrap", countClassName)}>
            {count}
          </span>
        ) : (
          <span className={cn("shrink-0 font-mono text-[11px] text-muted-foreground tabular whitespace-nowrap", countClassName)}>
            {count}
          </span>
        )
      )}
    </button>
  );
}

type HeaderProps = Omit<ComponentProps<typeof PageHeader>, "view">;

export interface AutomationWorkbenchLayoutProps {
  activeView: AutomationWorkbenchView;
  mode: "list" | "detail" | "create";
  headerTitle: string;
  headerBreadcrumb?: HeaderProps["breadcrumb"];
  headerActions?: HeaderProps["status"];
  headerMore?: HeaderProps["more"];
  /** Pure vertical filter sections rendered below the 6 workbench views inside the 228px rail (ignored in create mode). */
  filterSections?: ReactNode;
  children: ReactNode;
}

type PrimaryViewLabelKey = "navAttention" | "navOutbox" | "navBots" | "navAutomations" | "navRuns" | "navEvents";

const PRIMARY_VIEWS: {
  id: AutomationWorkbenchView;
  to: "/attention" | "/outbox" | "/bots" | "/automations" | "/runs" | "/events";
  labelKey: PrimaryViewLabelKey;
  icon: typeof Inbox;
}[] = [
  { id: "attention", to: "/attention", labelKey: "navAttention", icon: Inbox },
  { id: "outbox", to: "/outbox", labelKey: "navOutbox", icon: Send },
  { id: "bots", to: "/bots", labelKey: "navBots", icon: Bot },
  { id: "automations", to: "/automations", labelKey: "navAutomations", icon: ListChecks },
  { id: "runs", to: "/runs", labelKey: "navRuns", icon: History },
  { id: "events", to: "/events", labelKey: "navEvents", icon: Activity },
];

/**
 * AutomationWorkbenchLayout renders the two-layer automation workbench shell (SPEC §5.1):
 * - Full-width 44px PageHeader WITHOUT tabs (subnav toggle on the left, breadcrumb/title, stepper/actions on the right)
 * - Below the 44px header, a collapsible 228px pure-filter DirectoryRail (overlay drawer on <960px anchored at inset-y-0)
 *   with two segments: primary workbench views and current-view vertical filter sections.
 * - Flexible right main library rendering either a full-width list table, full-page detail, or dedicated create form.
 */
export function AutomationWorkbenchLayout({
  activeView,
  mode,
  headerTitle,
  headerBreadcrumb,
  headerActions,
  headerMore,
  filterSections,
  children,
}: AutomationWorkbenchLayoutProps) {
  useLocale();
  const registerSubnav = useContext(RegisterSubnavToggleContext);
  const [dockedOpen, setDockedOpen] = useState(readStoredSubnavOpen);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [isWide, setIsWide] = useState(() =>
    typeof window !== "undefined" ? Boolean(window.matchMedia?.(SUBNAV_MEDIA_QUERY).matches) : true,
  );
  const drawerRef = useRef<HTMLElement>(null);
  const [overlayHost, setOverlayHost] = useState<HTMLDivElement | null>(null);

  const { data: me } = useQuery<Principal | null>({
    queryKey: ["me"],
    queryFn: async () => null,
    enabled: false,
  });
  const isAdmin = Boolean(me?.admin);
  const attention = useAttention("all", isAdmin);
  const pendingCount = attention.data?.counts?.all ?? 0;
  const attentionTruncated = Boolean(attention.data?.truncated);
  const botsQuery = useBots(isAdmin);
  const automationsQuery = useCursorList<Automation>(
    automationKeys.list(),
    (after) =>
      unwrap<ListPage<Automation>>(
        client.GET("/api/v1/automations", { params: { query: compact({ after, limit: 100 }) } }),
      ),
    { enabled: isAdmin },
  );
  const activeRunsQuery = useRunGroup("active", {}, { expanded: false, enabled: isAdmin });
  const botsCount = botsQuery.data !== undefined ? botsQuery.data.length : undefined;
  const automationsCountText =
    automationsQuery.data !== undefined
      ? automationsQuery.hasNextPage
        ? `${automationsQuery.items.length}+`
        : String(automationsQuery.items.length)
      : undefined;
  const activeRunsCount = activeRunsQuery.data !== undefined ? activeRunsQuery.total : 0;

  const closeDrawer = useCallback(() => setDrawerOpen(false), []);

  const toggleSubnav = useCallback(() => {
    const wide = typeof window !== "undefined" && Boolean(window.matchMedia?.(SUBNAV_MEDIA_QUERY).matches);
    if (wide) {
      setDockedOpen((prev) => {
        const next = !prev;
        writeStoredSubnavOpen(next);
        return next;
      });
    } else {
      setDrawerOpen((prev) => !prev);
    }
  }, []);

  useEffect(() => {
    const media = typeof window !== "undefined" ? window.matchMedia?.(SUBNAV_MEDIA_QUERY) : undefined;
    if (!media) return;
    const sync = () => {
      setIsWide(media.matches);
      if (media.matches) setDrawerOpen(false);
    };
    sync();
    media.addEventListener("change", sync);
    return () => media.removeEventListener("change", sync);
  }, []);

  useEffect(() => {
    if (!drawerOpen) return;
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      const hasOtherOverlay = Array.from(
        document.querySelectorAll('[data-state="open"][role="menu"], [role="alertdialog"], [role="dialog"]'),
      ).some((el) => el !== drawerRef.current);
      if (hasOtherOverlay) return;
      event.preventDefault();
      setDrawerOpen(false);
    };
    window.addEventListener("keydown", onEscape);
    return () => window.removeEventListener("keydown", onEscape);
  }, [drawerOpen]);

  useEffect(() => {
    const onShortcut = (event: KeyboardEvent) => {
      if (!isPrimaryModifier(event) || !event.shiftKey || event.altKey || event.isComposing) return;
      if (event.code !== "Backslash" && event.key !== "\\" && event.key !== "|") return;
      event.preventDefault();
      toggleSubnav();
    };
    window.addEventListener("keydown", onShortcut);
    return () => window.removeEventListener("keydown", onShortcut);
  }, [toggleSubnav]);

  const subnavOpen = isWide ? dockedOpen : drawerOpen;
  const subnavControl = useMemo(
    () => ({
      label: () => (subnavOpen ? workbenchText.shellCollapseNav : workbenchText.shellExpandNav),
      open: subnavOpen,
      toggle: toggleSubnav,
      closeDrawer,
    }),
    [subnavOpen, toggleSubnav, closeDrawer],
  );

  useEffect(() => {
    registerSubnav(subnavControl);
    return () => registerSubnav(undefined);
  }, [registerSubnav, subnavControl]);

  const renderPrimaryBadge = (id: AutomationWorkbenchView, active: boolean) => {
    if (id === "attention" && pendingCount > 0) {
      const text = attentionTruncated ? "500+" : formatDraftCount(pendingCount);
      return (
        <span
          data-attention-badge=""
          className={cn(
            "inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-pill px-1.5 text-[10.5px] font-semibold tabular whitespace-nowrap",
            active ? "bg-foreground text-background" : "bg-warning-soft text-warning",
          )}
        >
          {text}
        </span>
      );
    }
    if (id === "bots" && botsCount !== undefined) {
      return (
        <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular whitespace-nowrap">
          {botsCount}
        </span>
      );
    }
    if (id === "automations" && automationsCountText !== undefined) {
      return (
        <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular whitespace-nowrap">
          {automationsCountText}
        </span>
      );
    }
    if (id === "runs" && activeRunsCount > 0) {
      return (
        <span className="inline-flex shrink-0 items-center gap-1 text-[11px] text-success tabular whitespace-nowrap">
          <span className="size-1.5 rounded-full bg-success" aria-hidden />
          {formatMessage(workbenchText.shellActiveRunsCount, { count: activeRunsCount })}
        </span>
      );
    }
    return null;
  };

  const renderSidebarBody = (isDrawer: boolean) => (
    <>
      {isDrawer && (
        <div className="flex h-10 shrink-0 items-center justify-between border-b border-border-subtle px-3">
          <span className="text-xs font-semibold text-foreground">{workbenchText.shellTitle}</span>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={workbenchText.shellCloseNav}
            onClick={closeDrawer}
          >
            <X className="size-3.5" />
          </Button>
        </div>
      )}

      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto overscroll-contain px-2 pt-3 pb-6">
        <nav
          aria-label={workbenchText.shellViewsAria}
          data-automation-primary-tabs=""
          className="flex flex-col gap-0.5"
        >
          {PRIMARY_VIEWS.map((item) => {
            const active = item.id === activeView;
            const Icon = item.icon;
            return (
              <Link
                key={item.id}
                to={item.to}
                onClick={isDrawer ? closeDrawer : undefined}
                aria-current={active ? "page" : undefined}
                className={cn(
                  "flex h-7 items-center gap-2 rounded-control px-2 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  active
                    ? "sidebar-active font-medium text-foreground"
                    : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                  <Icon aria-hidden className="size-3.5 shrink-0" />
                </span>
                <span className="min-w-0 flex-1 truncate">{workbenchText[item.labelKey]}</span>
                {renderPrimaryBadge(item.id, active)}
              </Link>
            );
          })}
        </nav>

        {mode !== "create" && filterSections && (
          <div
            data-automation-filters=""
            onClick={isDrawer ? closeDrawer : undefined}
            className="flex flex-col gap-5"
          >
            {filterSections}
          </div>
        )}
      </div>
    </>
  );

  return (
    <div
      data-page-content=""
      data-automation-workbench={activeView}
      className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background"
    >
      <PageHeader
        title={headerTitle}
        breadcrumb={headerBreadcrumb}
        crumbs={mode === "list" ? [{ label: shellText("ShellAutomations") }] : undefined}
        status={mode === "detail" ? headerActions : undefined}
        more={headerMore}
      />

      <div
        ref={setOverlayHost}
        data-automation-body=""
        className="relative flex min-h-0 min-w-0 flex-1 overflow-hidden"
      >
        {dockedOpen && (
          <aside
            aria-label={workbenchText.shellNavAria}
            data-automation-subnav=""
            className="hidden min-[960px]:flex w-subnav shrink-0 flex-col overflow-hidden border-r border-border-subtle bg-sidebar text-sidebar-foreground"
          >
            {renderSidebarBody(false)}
          </aside>
        )}

        {drawerOpen && (
          <>
            <div
              aria-hidden
              data-automation-subnav-backdrop=""
              onClick={closeDrawer}
              className="absolute inset-0 z-30 bg-scrim min-[960px]:hidden"
            />
            <aside
              ref={drawerRef}
              role="dialog"
              aria-modal="true"
              aria-label={workbenchText.shellNavAria}
              data-automation-subnav-drawer=""
              className="absolute inset-y-0 left-0 z-40 flex w-subnav max-w-[85vw] flex-col overflow-hidden border-r border-border-subtle bg-sidebar text-sidebar-foreground shadow-peek min-[960px]:hidden"
            >
              {renderSidebarBody(true)}
            </aside>
          </>
        )}

        <div
          data-automation-library=""
          className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background"
        >
          <WorkbenchOverlayContext.Provider value={overlayHost}>
            {children}
          </WorkbenchOverlayContext.Provider>
        </div>
      </div>
    </div>
  );
}
