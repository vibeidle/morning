import { Link, type LinkProps, useRouter, useRouterState } from "@tanstack/react-router";
import { Ellipsis, Menu, PanelLeft, PanelLeftDashed, Search, SquarePen, type LucideIcon } from "lucide-react";
import { createContext, Fragment, useContext, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { Dialog as DialogPrimitive } from "radix-ui";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger, Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { cn } from "@/lib/utils";
import { modShortcut } from "@/lib/platform";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";
import { hasLocalAdministrator } from "@/lib/bridge";

type Target = { link: LinkProps; onClick?: never } | { onClick: () => void; link?: never };
export type Action = Target & { label: string; icon: LucideIcon; disabled?: boolean; destructive?: boolean; separatorBefore?: boolean; afterClose?: boolean };

export type BreadcrumbSegment = {
  label: string;
  link?: LinkProps;
  onClick?: () => void;
  icon?: ReactNode;
};

export type SidebarControl = {
  sidebarVisible: boolean;
  toggleSidebar: () => void;
  openQuickOpen?: (trigger: HTMLElement | null) => void;
  quickOpenDisabled?: boolean;
};

export type SubnavToggle = {
  label: () => string;
  open: boolean;
  toggle: () => void;
  closeDrawer?: () => void;
};

export const HeaderLocation = createContext<HTMLDivElement | null | undefined>(undefined);
export const SidebarControlContext = createContext<SidebarControl | undefined>(undefined);
export const SubnavToggleContext = createContext<SubnavToggle | undefined>(undefined);
export const RegisterSubnavToggleContext = createContext<(control: SubnavToggle | undefined) => void>(() => {});
export const WorkspaceCrumbsContext = createContext<BreadcrumbSegment[]>([]);

type HistoryNavigationEntry = { getState: () => unknown };

function webNavigation() {
  return (window as Window & { navigation?: { canGoForward: boolean; entries: () => HistoryNavigationEntry[] } }).navigation;
}

function currentMaximumHistoryIndex(index: number) {
  const entries = webNavigation()?.entries() ?? [];
  return entries.reduce((maximum, entry) => {
    const state = entry.getState() as { __TSR_index?: number } | null;
    return Math.max(maximum, state?.__TSR_index ?? 0);
  }, index);
}

function readInitialHistoryIndex() {
  try {
    return (window.history.state as { __TSR_index?: number } | null)?.__TSR_index;
  } catch {
    return undefined;
  }
}

const maximumHistoryStorageKey = "morning:history-max-index";
const restoredHistoryIndex = readInitialHistoryIndex();
let maximumHistoryIndex: number | undefined;

function readStoredMaximumHistoryIndex() {
  try {
    return Number(sessionStorage.getItem(maximumHistoryStorageKey)) || 0;
  } catch {
    return 0;
  }
}

function writeStoredMaximumHistoryIndex(value: number) {
  try {
    sessionStorage.setItem(maximumHistoryStorageKey, String(value));
  } catch {
    return;
  }
}

function resolveMaximumHistoryIndex() {
  if (maximumHistoryIndex === undefined) {
    maximumHistoryIndex = currentMaximumHistoryIndex(restoredHistoryIndex === undefined ? 0 : readStoredMaximumHistoryIndex());
  }
  return maximumHistoryIndex;
}

/** useDesktopHistorySync keeps macOS Go -> Back/Forward menu state synchronized without visible header buttons. */
export function useDesktopHistorySync() {
  const router = useRouter();
  const index = useRouterState({ select: state => state.location.state.__TSR_index });
  const nextMaximum = Math.max(resolveMaximumHistoryIndex(), currentMaximumHistoryIndex(index));
  maximumHistoryIndex = nextMaximum;
  const [forward, setForward] = useState(index < nextMaximum);
  const [syncTick, setSyncTick] = useState(0);
  const nav = webNavigation();
  const canGoForward = nav ? nav.canGoForward : forward;

  useEffect(() => {
    writeStoredMaximumHistoryIndex(nextMaximum);
  }, [nextMaximum]);

  useEffect(() => {
    const goBack = (event: Event) => {
      event.preventDefault();
      router.history.back();
    };
    const goForward = (event: Event) => {
      event.preventDefault();
      router.history.forward();
    };
    const onPageShow = () => {
      setForward(router.history.location.state.__TSR_index < resolveMaximumHistoryIndex());
      setSyncTick(value => value + 1);
    };
    window.addEventListener("morning:history-back", goBack);
    window.addEventListener("morning:history-forward", goForward);
    window.addEventListener("pageshow", onPageShow);
    return () => {
      window.removeEventListener("morning:history-back", goBack);
      window.removeEventListener("morning:history-forward", goForward);
      window.removeEventListener("pageshow", onPageShow);
    };
  }, [router]);

  useEffect(() => router.history.subscribe(({ action }) => {
    if (action.type === "PUSH") {
      maximumHistoryIndex = router.history.location.state.__TSR_index;
      writeStoredMaximumHistoryIndex(maximumHistoryIndex);
    }
    setForward(router.history.location.state.__TSR_index < resolveMaximumHistoryIndex());
    setSyncTick(value => value + 1);
  }), [router]);

  useEffect(() => {
    if (hasLocalAdministrator()) {
      void (window.mygo as { call?: (method: string, back: boolean, next: boolean) => Promise<unknown> } | undefined)?.call?.("WebBridge.HistoryState", index > 0, canGoForward);
    }
  }, [index, canGoForward, syncTick]);

  return { canGoBack: index > 0, canGoForward };
}

function parentLabelForPath(to: unknown): string | undefined {
  if (typeof to !== "string") return undefined;
  switch (to) {
    case "/assistant":
    case "/chat":
      return shellText("ShellChat");
    case "/automations":
      return shellText("ShellAutomations");
    case "/runs":
      return shellText("ShellRuns");
    case "/entities":
      return shellText("ShellPeople");
    case "/channels":
      return shellText("ShellChannels");
    case "/webhooks":
      return shellText("ShellWebhooks");
    case "/admin/remotes":
      return shellText("ShellRemotes");
    case "/plugins":
    case "/settings/plugins":
      return shellText("ShellExtensions");
    case "/workspace":
      return shellText("ShellLibrary");
    default:
      return undefined;
  }
}

function derivedCrumbs(back: (Target & { label?: string }) | undefined, title: string): BreadcrumbSegment[] {
  if (!back) return [];
  const label = back.label ?? ("link" in back && back.link ? parentLabelForPath(back.link.to) : undefined);
  if (!label || label === title) return [];
  return "link" in back && back.link
    ? [{ label, link: back.link }]
    : "onClick" in back && back.onClick
      ? [{ label, onClick: back.onClick }]
      : [];
}

function ActionButton({ action, primary, className }: { action: Action; primary?: boolean; className?: string }) {
  const props = {
    variant: primary ? "default" as const : "ghost" as const,
    size: primary ? "default" as const : "icon-sm" as const,
    className: cn("app-no-drag", className, primary && "max-sm:size-8 max-sm:p-0"),
    "aria-label": action.label, title: action.label,
  };
  const content = <><action.icon />{primary && <span className="max-sm:sr-only">{action.label}</span>}</>;
  return action.link ? <Button asChild {...props}><Link {...action.link}>{content}</Link></Button> : <Button {...props} disabled={action.disabled} onClick={action.onClick}>{content}</Button>;
}

/** ShellNavCluster renders the primary sidebar toggle and administrator Search button with identical geometry in both the sidebar top bar and the collapsed header frame. */
export function ShellNavCluster({
  onToggleSidebar,
  className,
}: {
  onToggleSidebar?: () => void;
  className?: string;
}) {
  useLocale();
  const control = useContext(SidebarControlContext);
  if (!control) return null;
  const searchLabel = `${shellText("Search")} ${modShortcut("K")}`;
  return (
    <div
      className={cn("app-drag flex h-titlebar shrink-0 items-center gap-1 pr-2", className)}
      style={{ paddingLeft: "calc(var(--mygo-titlebar-inset-left, 0px) + 10px)" }}
    >
      <Button
        variant="ghost"
        size="icon-sm"
        className="app-no-drag size-6 shrink-0 text-muted-foreground hover:text-foreground"
        aria-label={shellText("ShellCollapseSidebar")}
        title={shellText("ShellCollapseSidebar")}
        onClick={onToggleSidebar ?? control.toggleSidebar}
      >
        <PanelLeft className="size-3.5" />
      </Button>
      {control.openQuickOpen && (
        <Button
          variant="ghost"
          size="icon-sm"
          className="app-no-drag size-6 shrink-0 text-muted-foreground hover:text-foreground"
          aria-label={searchLabel}
          title={searchLabel}
          aria-haspopup="dialog"
          aria-keyshortcuts="Meta+K Control+K"
          disabled={control.quickOpenDisabled}
          onClick={event => control.openQuickOpen?.(event.currentTarget)}
        >
          <Search className="size-3.5" />
        </Button>
      )}
    </div>
  );
}

/** PageBreadcrumbTitle renders the page's semantic <h1> leaf inside custom header breadcrumbs. */
export function PageBreadcrumbTitle({
  title,
  className,
}: {
  title: string;
  className?: string;
}) {
  return (
    <h1 title={title} className={cn("m-0 min-w-0 truncate font-semibold text-foreground", className)}>
      {title}
    </h1>
  );
}

/** PageHeaderFrame owns the shell's left controls (mobile drawer trigger and collapsed nav cluster) so they remain mounted across route transitions. */
export function PageHeaderFrame({ setHost }: { setHost: (host: HTMLDivElement | null) => void }) {
  useLocale();
  const sidebar = useContext(SidebarControlContext);
  const collapsed = Boolean(sidebar && !sidebar.sidebarVisible);
  return (
    <header role="region" aria-label={shellText("ShellPageHeader")} className="app-drag titlebar-inset-right sticky top-0 z-20 flex h-titlebar shrink-0 items-center border-b bg-background">
      <div
        className="app-drag flex h-full shrink-0 items-center pr-1 docked:hidden"
        style={{ paddingLeft: "calc(var(--mygo-titlebar-inset-left, 0px) + 12px)" }}
      >
        <DialogPrimitive.Trigger asChild>
          <Button title={shellText("ShellMenu")} aria-label={shellText("ShellMenu")} variant="ghost" size="icon-sm" className="app-no-drag"><Menu /></Button>
        </DialogPrimitive.Trigger>
      </div>
      {collapsed && <ShellNavCluster className="hidden docked:flex" />}
      <div ref={setHost} className="h-full min-w-0 flex-1" />
    </header>
  );
}

export function PageHeader({ title, breadcrumb, crumbs, back, status, view, secondary = [], more = [], primary, help, titleContent, hideTitle = false, onTitleRename, compact = false }: {
  title: string; breadcrumb?: ReactNode; crumbs?: BreadcrumbSegment[]; back?: Target & { label?: string }; status?: ReactNode; view?: ReactNode; secondary?: Action[]; more?: Action[]; primary?: Action; help?: ReactNode; titleContent?: ReactNode; hideTitle?: boolean; onTitleRename?: (name: string) => void | Promise<string | undefined>; compact?: boolean;
}) {
  const host = useContext(HeaderLocation);
  const workspaceCrumbs = useContext(WorkspaceCrumbsContext);
  const sidebarControl = useContext(SidebarControlContext);
  const subnavToggle = useContext(SubnavToggleContext);
  const [draft, setDraft] = useState<string>();
  const [error, setError] = useState<string>();
  const [saving, setSaving] = useState(false);
  const errorID = useId();
  const submitting = useRef(false);
  const pendingMenuAction = useRef<(() => void) | undefined>(undefined);
  const titleButton = useRef<HTMLButtonElement>(null);
  const titleInput = useRef<HTMLInputElement>(null);
  const startRename = () => {
    if (draft !== undefined) { titleInput.current?.focus(); return; }
    setDraft(title);
  };
  const closeRename = (restoreFocus: boolean) => {
    setDraft(undefined);
    setError(undefined);
    if (restoreFocus) requestAnimationFrame(() => titleButton.current?.focus({ preventScroll: true }));
  };
  const submitRename = async (name: string, restoreFocus: boolean) => {
    if (submitting.current) return;
    if (name === title) { closeRename(restoreFocus); return; }
    submitting.current = true;
    setSaving(true);
    setError(undefined);
    try {
      const failure = await onTitleRename?.(name);
      if (failure) setError(failure);
      else closeRename(restoreFocus);
    } finally {
      submitting.current = false;
      setSaving(false);
    }
  };
  const menuActions: Action[] = [...secondary, ...(onTitleRename ? [{ label: shellText("Rename"), icon: SquarePen, afterClose: true, onClick: startRename }] : []), ...more];
  const inline = secondary.slice(0, 3);
  const overflowClass = more.length || onTitleRename || secondary.length > inline.length ? undefined : inline.length === 1 ? "sm:hidden" : "docked:hidden";
  const headerLeaf = hideTitle
    ? <span className="truncate text-sm font-medium text-foreground" title={title}>{titleContent ?? title}</span>
    : onTitleRename
      ? <h1 className="relative min-w-0 text-sm font-semibold text-foreground" title={title}>
        {draft === undefined ? (
          <button ref={titleButton} type="button" className="max-w-full cursor-text truncate text-left" onClick={startRename}>{titleContent ?? title}</button>
        ) : (
          <input ref={titleInput} data-library-rename autoFocus aria-label={formatMessage(shellText("RenameTitle"), { name: title })} aria-invalid={!!error} aria-describedby={error ? errorID : undefined} className="h-7 w-[min(16rem,35vw)] min-w-20 rounded-control bg-transparent px-1 outline-none focus-visible:ring-2 focus-visible:ring-ring" readOnly={saving} value={draft} onFocus={event => event.currentTarget.select()} onChange={event => { setError(undefined); setDraft(event.target.value); }} onBlur={event => {
            if (!error) void submitRename(event.currentTarget.value.trim(), false);
          }} onKeyDown={event => {
            if (event.nativeEvent.isComposing || submitting.current) return;
            if (event.key === "Escape") { event.preventDefault(); closeRename(true); }
            if (event.key === "Enter") { event.preventDefault(); void submitRename(event.currentTarget.value.trim(), true); }
          }} />
        )}
        {error && <span id={errorID} role="alert" className="absolute left-0 top-full z-50 max-w-64 rounded-control border bg-background px-2 py-1 text-xs font-normal text-destructive shadow-popover">{error}</span>}
      </h1>
      : <h1 className="truncate text-sm font-semibold text-foreground" title={title}>{titleContent ?? title}</h1>;
  const activeCrumbs = [...workspaceCrumbs, ...(crumbs ?? derivedCrumbs(back, title))];
  const collapseMiddleCrumbs = compact ? activeCrumbs.length >= 3 : activeCrumbs.length >= 4;
  const hiddenMiddleCrumbs = collapseMiddleCrumbs ? activeCrumbs.slice(1, -1) : [];
  const crumbLinkClass = "app-no-drag inline-flex h-[26px] min-w-0 items-center gap-1.5 rounded-control px-1.5 text-sm text-muted-foreground hover:bg-hover hover:text-foreground";
  const renderCrumbSegment = (segment: BreadcrumbSegment, key: string) => (
    <span key={key} className="flex min-w-0 items-center gap-0.5">
      {segment.link ? (
        <Link {...segment.link} className={crumbLinkClass} title={segment.label}>
          {segment.icon}
          <span className="truncate">{segment.label}</span>
        </Link>
      ) : segment.onClick ? (
        <button type="button" className={crumbLinkClass} title={segment.label} onClick={segment.onClick}>
          {segment.icon}
          <span className="truncate">{segment.label}</span>
        </button>
      ) : (
        <span className="inline-flex h-[26px] min-w-0 items-center gap-1.5 px-1.5 text-muted-foreground">
          {segment.icon}
          <span className="truncate">{segment.label}</span>
        </span>
      )}
      <span aria-hidden className="shrink-0 text-faint">/</span>
    </span>
  );
  const defaultBreadcrumb = activeCrumbs.length > 0 ? (
    <nav aria-label={shellText("ShellBreadcrumb")} className="flex min-w-0 items-center gap-0.5 text-sm">
      {collapseMiddleCrumbs ? (
        <>
          {renderCrumbSegment(activeCrumbs[0], `${activeCrumbs[0].label}-0`)}
          <span className="flex shrink-0 items-center gap-0.5">
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <button
                  type="button"
                  data-breadcrumb-ellipsis=""
                  aria-label={shellText("BreadcrumbHiddenLevels")}
                  title={shellText("BreadcrumbHiddenLevels")}
                  className={crumbLinkClass}
                >
                  <Ellipsis className="size-3.5" aria-hidden />
                </button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start" className="min-w-44">
                {hiddenMiddleCrumbs.map((segment, idx) =>
                  segment.link ? (
                    <DropdownMenuItem key={`${segment.label}-${idx}`} asChild>
                      <Link {...segment.link}>{segment.label}</Link>
                    </DropdownMenuItem>
                  ) : (
                    <DropdownMenuItem
                      key={`${segment.label}-${idx}`}
                      disabled={!segment.onClick}
                      onSelect={() => segment.onClick?.()}
                    >
                      {segment.label}
                    </DropdownMenuItem>
                  ),
                )}
              </DropdownMenuContent>
            </DropdownMenu>
            <span aria-hidden className="shrink-0 text-faint">/</span>
          </span>
          {renderCrumbSegment(
            activeCrumbs[activeCrumbs.length - 1],
            `${activeCrumbs[activeCrumbs.length - 1].label}-${activeCrumbs.length - 1}`,
          )}
        </>
      ) : (
        activeCrumbs.map((segment, index) => renderCrumbSegment(segment, `${segment.label}-${index}`))
      )}
      <span aria-current="page" className="inline-flex h-[26px] min-w-0 items-center px-1.5">
        {headerLeaf}
      </span>
    </nav>
  ) : (
    <div className="min-w-0 truncate">{headerLeaf}</div>
  );
  const sidebarCollapsed = sidebarControl && !sidebarControl.sidebarVisible;
  const row = (
    <div
      role={host ? undefined : "region"}
      aria-label={host ? undefined : shellText("ShellPageHeader")}
      className={cn(
        "app-drag flex min-w-0 items-center bg-background",
        host ? "h-full" : "h-titlebar border-b",
        compact ? "gap-1.5 pr-3" : "gap-2 pr-4 docked:pr-5",
        compact ? (host ? "pl-1 docked:pl-3" : "pl-3") : (host ? (sidebarCollapsed ? "pl-1 docked:pl-2" : "pl-1 docked:pl-5") : "pl-4 docked:pl-5"),
      )}
    >
      {subnavToggle && (
        <Button
          variant="ghost"
          size="icon-sm"
          className="app-no-drag shrink-0"
          aria-label={subnavToggle.label()}
          title={subnavToggle.label()}
          aria-pressed={subnavToggle.open}
          onClick={subnavToggle.toggle}
        >
          <PanelLeftDashed />
        </Button>
      )}
      <div className="min-w-0 flex-1 truncate">{breadcrumb ?? defaultBreadcrumb}</div>
      {view && <div className="app-no-drag min-w-0 max-w-[55%] overflow-x-auto">{view}</div>}
      <div className={cn("app-no-drag flex shrink-0 items-center justify-end", compact ? "gap-2.5" : "gap-2", view && "docked:flex-1")}>
        {status}
        {inline.map((action, index) => <ActionButton key={action.label} action={action} className={index === 0 ? "hidden sm:inline-flex" : "hidden docked:inline-flex"} />)}
        {help && <Popover><PopoverTrigger asChild><Button variant="ghost" size="icon-sm" className="app-no-drag" aria-label={shellText("ShellHelp")} title={shellText("ShellHelp")}>?</Button></PopoverTrigger><PopoverContent align="end" className="max-h-[min(28rem,calc(100dvh-6rem))] w-[min(24rem,calc(100vw-2rem))] overflow-y-auto text-sm">{help}</PopoverContent></Popover>}
        {menuActions.length > 0 && <DropdownMenu>
          <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" title={shellText("ShellPageActions")} aria-label={shellText("ShellPageActions")} className={cn("app-no-drag", overflowClass, compact && "size-6 text-muted-foreground hover:bg-hover hover:text-foreground")}><Ellipsis /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end" sideOffset={compact ? 4 : undefined} collisionPadding={12} className={compact ? "w-[230px] border-0 p-1.5 leading-[1.45] shadow-popover" : undefined} onCloseAutoFocus={event => {
            const run = pendingMenuAction.current;
            if (!run) return;
            event.preventDefault();
            pendingMenuAction.current = undefined;
            run();
          }}>{menuActions.map((action, index) => {
            const className = cn(compact && "h-[30px] gap-2.5 py-0 text-base leading-[1.45] [&_svg]:size-3.5", index >= secondary.length || index >= 3 ? undefined : index === 0 ? "sm:hidden" : "docked:hidden");
            const content = <><action.icon />{action.label}</>;
            const separatorClass = cn(
              compact && "-mx-1.5 my-1.5",
              index === secondary.length && secondary.length > 0 && !onTitleRename && (secondary.length === 1 ? "sm:hidden" : "docked:hidden"),
            );
            return <Fragment key={action.label}>{action.separatorBefore && index > 0 && <DropdownMenuSeparator className={separatorClass} />}{action.link && !action.disabled ? <DropdownMenuItem asChild className={className}><Link {...action.link}>{content}</Link></DropdownMenuItem> :
              <DropdownMenuItem className={className} disabled={action.disabled} destructive={action.destructive} onSelect={() => {
                if (action.disabled || !action.onClick) return;
                if (action.afterClose) pendingMenuAction.current = action.onClick;
                else action.onClick();
              }}>{content}</DropdownMenuItem>}</Fragment>;
          })}</DropdownMenuContent>
        </DropdownMenu>}
        {primary && <ActionButton action={primary} primary />}
      </div>
    </div>
  );
  return <>{host === undefined ? row : host && createPortal(row, host)}</>;
}

export function Page({ children, className, width }: { children: ReactNode; className?: string; width?: "readable" | "settings" | "workspace" }) {
  return <div data-page-content="" className={cn("mx-auto grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-5 py-5 docked:py-6", width === "workspace" ? "w-full px-6" : "w-[calc(100%-2rem)] docked:w-[calc(100%-3rem)]", width === "readable" && "max-w-readable", width === "settings" && "max-w-(--container-settings)", className)}>{children}</div>;
}
