import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useNavigate, useRouter, useRouterState } from "@tanstack/react-router";
import {
  BookOpen,
  CheckCircle2,
  ExternalLink,
  Keyboard,
  ListChecks,
  LogOut,
  MessageSquare,
  MoreHorizontal,
  Plus,
  RefreshCw,
  Settings,
  SlidersHorizontal,
  Users,
  WifiOff,
} from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { ChannelIcon } from "@/components/channel-icon";
import {
  HeaderLocation,
  PageHeaderFrame,
  RegisterSubnavToggleContext,
  ShellNavCluster,
  SidebarControlContext,
  SubnavToggleContext,
  useDesktopHistorySync,
  type SubnavToggle,
} from "@/components/layout/page";
import { ShortcutHelpDialog, isMacPlatform } from "@/components/layout/shortcut-help-dialog";
import { SidebarHealthIndicator } from "@/components/notifications/sidebar-health-indicator";
import { PluginIcon, type PluginIconSpec } from "@/components/plugins/plugin-icon";
import { PluginViewPoolProvider } from "@/components/plugins/plugin-view-pool";
import { SettingsModalContext, useSettingsNavigation } from "@/components/settings/settings-context";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { QuickOpen } from "@/components/library/quick-open";
import { LibraryPending, useLibraryPending } from "@/components/library/write";
import { canReadAnyChannel, useSession } from "@/lib/auth";
import { openAPIDocs } from "@/lib/bridge";
import { errorMessage } from "@/lib/api";
import { channelLabel, channelSourceDeviceName, sortSidebarChannels, useSidebarChannels } from "@/lib/channels";
import { morningQuery } from "@/lib/instance";
import { channelClaimsQuery, claimTargetRemoteID, isLocalRestoreClaim, remoteKeys, type ChannelOwnershipClaim } from "@/lib/remotes";
import { events, useEvents } from "@/lib/events";
import { refreshLive } from "@/lib/live-cache";
import { formatDraftCount } from "@/lib/outbox";
import { useAttention, useAttentionLiveRefresh } from "@/lib/attention";
import { sortSidebarItems } from "@/lib/plugin-helpers";
import { canAccessPluginViews, isPagePinned, localizePluginTitle, pluginListQuery, pluginViewCatalogQuery, usePluginEvents, usePluginSidebarOrder, useVisiblePluginCatalog } from "@/lib/plugins";
import { pt } from "@/locales/plugins";
import { RUN_LIVE_COALESCE_MS, useRunEvents } from "@/lib/runs";
import { useTheme } from "@/lib/theme";
import { cn } from "@/lib/utils";
import type { LibraryNode } from "@/lib/library";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/library";
import { toast } from "sonner";

export { Page, PageHeader } from "./page";

const TableBeside = lazy(() => import("@/components/library/table-beside"));
const dockedMediaQuery = "(min-width: 720px)";

type PluginNavItem = {
  pluginName: string;
  pageID: string;
  label: string;
  icon?: PluginIconSpec;
  hasViewError?: boolean;
};

const subscribeConnection = (update: () => void) => events.onState(update);
const subscribeBanner = (update: () => void) => events.onBannerState(update);

function isInsideDocumentEditor(target: EventTarget | null): boolean {
  const el =
    target instanceof HTMLElement
      ? target
      : document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
  return Boolean(el?.closest("[data-document-editor], .ProseMirror"));
}

function ConnectionStatusPill() {
  const banner = useSyncExternalStore(subscribeBanner, () => events.bannerState);
  if (banner === "hidden") return null;
  if (banner === "recovered") {
    return (
      <div role="status" className="flex items-center gap-1.5 rounded-control bg-success-soft px-2 py-1 text-xs text-success">
        <CheckCircle2 aria-hidden className="size-3.5 shrink-0" />
        <span className="truncate">{shellText("ShellRecoveredPill")}</span>
      </div>
    );
  }
  return (
    <div role="status" className="flex items-center gap-1.5 rounded-control bg-warning-soft px-2 py-1 text-xs text-foreground">
      <WifiOff aria-hidden className="size-3.5 shrink-0 text-warning" />
      <span className="min-w-0 flex-1 truncate">{shellText("ShellOfflinePill")}</span>
      <button
        type="button"
        onClick={() => events.retryNow()}
        aria-label={shellText("Retry")}
        className="inline-flex shrink-0 items-center gap-1 rounded px-1 py-0.5 text-[11px] font-medium text-foreground hover:bg-hover"
      >
        <RefreshCw aria-hidden className="size-3" />
        <span>{shellText("Retry")}</span>
      </button>
    </div>
  );
}

export function AppLayout() {
  const locale = useLocale();
  useTheme();
  useDesktopHistorySync();
  const [drawer, setDrawer] = useState(false);
  const [sidebarVisible, setSidebarVisible] = useState(true);
  const [quickOpen, setQuickOpen] = useState(false);
  const [shortcutHelpOpen, setShortcutHelpOpen] = useState(false);
  const openingShortcutHelp = useRef(false);
  const [beside, setBeside] = useState<string>();
  const [besidePending, setBesidePending] = useState(false);
  const [subnavToggle, setSubnavToggle] = useState<SubnavToggle | undefined>();
  const onBesidePending = useCallback((_unresolved: number, active: number) => setBesidePending(active > 0), []);
  const libraryWrite = useLibraryPending();
  const libraryPending = libraryWrite.count > 0;
  const [host, setHost] = useState<HTMLDivElement | null>(null);
  const session = useSession();
  const { isAdmin } = session;
  const queryClient = useQueryClient();

  const closeSettingsOverlays = useCallback(() => {
    setDrawer(false);
    setQuickOpen(false);
    setShortcutHelpOpen(false);
  }, []);
  const { controller: settingsController, toggleSettings } = useSettingsNavigation(isAdmin, closeSettingsOverlays);
  const { state: settingsState, openSettings } = settingsController;

  const channels = useSidebarChannels();
  const channelList = useMemo(() => sortSidebarChannels(channels.data ?? []), [channels.data]);
  const morning = useQuery({
    ...morningQuery,
    enabled: isAdmin,
    retry: false,
  });
  const localMorningID = morning.data?.id;
  const pendingClaimsQuery = useQuery({
    ...channelClaimsQuery("pending"),
    enabled: isAdmin,
    retry: false,
  });
  const pendingClaimByChannel = useMemo(() => {
    const map = new Map<string, ChannelOwnershipClaim>();
    for (const claim of pendingClaimsQuery.data?.items ?? []) {
      if (claim.channelID && !map.has(claim.channelID)) {
        map.set(claim.channelID, claim);
      }
    }
    return map;
  }, [pendingClaimsQuery.data]);
  useEvents((event) => {
    if (isAdmin && (event.type.startsWith("channel.") || event.type.startsWith("remote."))) {
      refreshLive(queryClient, { queryKey: remoteKeys.claims("pending") });
    }
  });

  const attentionSummary = useAttention("all", isAdmin);
  const attentionCount = attentionSummary.data?.counts?.all ?? 0;
  const attentionTruncated = Boolean(attentionSummary.data?.truncated);
  const attentionBadge =
    attentionCount > 0 ? (attentionTruncated ? "500+" : formatDraftCount(attentionCount)) : undefined;

  const canViewPlugins = canAccessPluginViews(session.user, isAdmin);
  const catalog = useVisiblePluginCatalog({ isAdmin, user: session.user, enabled: canViewPlugins });
  const sidebarOrder = usePluginSidebarOrder({ isAdmin, user: session.user, enabled: canViewPlugins });
  const refreshPlugins = () => {
    if (isAdmin) refreshLive(queryClient, { queryKey: pluginListQuery(true).queryKey, exact: true });
    else if (canViewPlugins) refreshLive(queryClient, { queryKey: pluginViewCatalogQuery().queryKey, exact: true });
  };
  useEvents((event) => {
    if (event.type !== "message.updated" || !event.source.startsWith("/chat/sessions/")) return;
    const status = (event.data as { status?: string } | undefined)?.status;
    if (status && ["awaiting_input", "succeeded", "failed", "canceled", "interrupted"].includes(status)) refreshPlugins();
  }, () => {
    refreshPlugins();
  });

  useAttentionLiveRefresh(RUN_LIVE_COALESCE_MS, isAdmin);

  const plugins: PluginNavItem[] = canViewPlugins && !catalog.isError
    ? sortSidebarItems(
        (catalog.data ?? []).flatMap((pkg) =>
          pkg.enabled && !pkg.approvalRequired && pkg.ui?.pages?.length
            ? pkg.ui.pages
                .filter((page) => !page.replaces && isPagePinned(pkg, page.id))
                .map((page) => ({
                  pluginName: pkg.name,
                  pageID: page.id,
                  label: localizePluginTitle(page.title, page.titles, locale),
                  icon: page.icon,
                  hasViewError: Boolean(pkg.viewError),
                }))
            : [],
        ),
        sidebarOrder,
      )
    : [];

  usePluginEvents(canViewPlugins);
  useRunEvents();
  const location = useRouterState({ select: (s) => s.location });
  const pathname = location.pathname;
  const navigate = useNavigate();
  const router = useRouter();
  const main = useRef<HTMLElement>(null);

  useEffect(() => {
    const checkLeave = async (): Promise<boolean> => {
      const history = router.history;
      const blockers = history._getBlockers();
      if (!blockers.length) return true;
      const currentLocation = history.location;
      const nextLocation = {
        href: "/__morning_restart",
        pathname: "/__morning_restart",
        search: "",
        hash: "",
        state: { __TSR_index: currentLocation.state.__TSR_index + 1 },
      };
      for (const blocker of blockers) {
        if (await blocker.blockerFn({ currentLocation, nextLocation, action: "BACK" })) {
          return false;
        }
      }
      return true;
    };
    window.__morningCheckLeave = checkLeave;
    return () => {
      if (window.__morningCheckLeave === checkLeave) delete window.__morningCheckLeave;
    };
  }, [router]);

  const quickOpenFrom = useRef<HTMLElement | null>(null);
  const restoreQuickOpenFocus = () => (quickOpenFrom.current?.isConnected ? quickOpenFrom.current : main.current)?.focus({ preventScroll: true });
  const closeBeside = () => { setBeside(undefined); restoreQuickOpenFocus(); };

  const triggerQuickOpen = useCallback((trigger: HTMLElement | null) => {
    if (libraryPending || besidePending) return;
    quickOpenFrom.current = trigger;
    setDrawer(false);
    setQuickOpen(true);
  }, [libraryPending, besidePending]);

  const setMobileDrawer = useCallback((open: boolean) => {
    if (open) subnavToggle?.closeDrawer?.();
    setDrawer(open);
  }, [subnavToggle]);

  const toggleSidebar = useCallback(() => {
    const wide = window.matchMedia(dockedMediaQuery).matches;
    if (wide) setSidebarVisible(value => !value);
    else setMobileDrawer(!drawer);
  }, [drawer, setMobileDrawer]);

  const sidebarControl = useMemo(() => ({
    sidebarVisible,
    toggleSidebar,
    openQuickOpen: isAdmin ? triggerQuickOpen : undefined,
    quickOpenDisabled: libraryPending || besidePending,
  }), [sidebarVisible, toggleSidebar, isAdmin, triggerQuickOpen, libraryPending, besidePending]);

  useEffect(() => {
    const active = document.activeElement;
    if (!active?.hasAttribute("data-library-rename") && !active?.hasAttribute("data-composer-input")) {
      main.current?.focus({ preventScroll: true });
    }
  }, [pathname]);

  useEffect(() => {
    if (!drawer || libraryPending) return;
    const wide = window.matchMedia(dockedMediaQuery);
    const dock = () => { if (wide.matches) setDrawer(false); };
    wide.addEventListener("change", dock);
    return () => wide.removeEventListener("change", dock);
  }, [drawer, libraryPending]);

  useEffect(() => {
    const shortcut = (event: KeyboardEvent) => {
      if (event.metaKey === event.ctrlKey || event.altKey || event.shiftKey || event.isComposing) return;
      const key = event.key.toLowerCase();
      const code = event.code;
      if (key === "/" || code === "Slash") {
        const hasOtherModal = !shortcutHelpOpen && Boolean(document.querySelector('[role="dialog"], [role="alertdialog"]'));
        if (hasOtherModal) return;
        event.preventDefault();
        setShortcutHelpOpen(open => !open);
        return;
      }
      if (besidePending) return;
      if (isAdmin && (key === "p" || code === "KeyP")) {
        if (libraryPending) return;
        event.preventDefault();
        if (quickOpen) return;
        setShortcutHelpOpen(false);
        quickOpenFrom.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        setDrawer(false);
        setQuickOpen(true);
      } else if (isAdmin && (key === "k" || code === "KeyK")) {
        if (libraryPending || isInsideDocumentEditor(event.target)) return;
        event.preventDefault();
        if (quickOpen) return;
        setShortcutHelpOpen(false);
        quickOpenFrom.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        setDrawer(false);
        setQuickOpen(true);
      } else if (isAdmin && (key === "," || code === "Comma")) {
        if (libraryPending) return;
        event.preventDefault();
        toggleSettings();
      } else if (event.key === "\\" || code === "Backslash") {
        const wide = window.matchMedia(dockedMediaQuery).matches;
        const navigationOpen = drawer || (wide && sidebarVisible);
        if (libraryPending && navigationOpen) return;
        event.preventDefault();
        if (wide) setSidebarVisible(value => !value);
        else setMobileDrawer(!drawer);
      }
    };
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, [isAdmin, libraryPending, sidebarVisible, drawer, besidePending, quickOpen, shortcutHelpOpen, setMobileDrawer, toggleSettings]);

  const openLibraryNode = async (entry: LibraryNode) => {
    if (libraryWrite.blocked()) return;
    const query = new URLSearchParams();
    if (entry.id) query.set("nodeID", entry.id);
    else if (entry.path && entry.path !== "/") query.set("path", entry.path);
    await navigate({ href: query.size ? "/library?" + query : "/library" });
    setDrawer(false);
  };

  const navItemClass = (active: boolean) => cn(
    "flex min-h-(--tree-row) w-full min-w-0 max-w-full items-center gap-2 overflow-hidden rounded-control px-2 text-sm transition-colors",
    active ? "sidebar-active text-foreground font-medium" : "text-muted-foreground hover:bg-hover hover:text-foreground",
  );

  const chatActive = pathname === "/assistant" || pathname.startsWith("/assistant/");
  const automationsActive = /^\/(attention|automations|bots|runs|outbox|events|agent-sessions)(?:\/|$)/.test(pathname);
  const libraryActive = pathname === "/library" || pathname === "/uploads";
  const peopleActive = pathname === "/entities" || pathname.startsWith("/entities/");
  const connection = useSyncExternalStore(subscribeConnection, () => events.state);
  const connectionLabel = connection === "open" ? shellText("ShellConnected") : connection === "connecting" ? shellText("ShellConnecting") : shellText("ShellDisconnected");

  const shortcutMenuItem = (
    <DropdownMenuItem
      aria-keyshortcuts="Meta+/ Control+/"
      onSelect={() => {
        openingShortcutHelp.current = true;
        setShortcutHelpOpen(true);
      }}
    >
      <Keyboard aria-hidden />
      <span className="flex-1">{shellText("ShellKeyboardShortcuts")}</span>
      <span aria-hidden className="ml-auto text-xs text-muted-foreground">{isMacPlatform() ? "⌘/" : "Ctrl+/"}</span>
    </DropdownMenuItem>
  );

  const sidebar = (onNavigate?: () => void) => (
    <>
      <ShellNavCluster
        onToggleSidebar={() => {
          if (onNavigate) onNavigate();
          else setSidebarVisible(false);
        }}
      />

      <nav aria-label={shellText("ShellMainNavigation")} className="min-h-0 flex-1 space-y-4 overflow-x-hidden overflow-y-auto overscroll-contain px-2 py-1">
        {isAdmin && (
          <div className="grid gap-0.5">
            <Link to="/assistant" onClick={onNavigate} aria-current={chatActive ? "page" : undefined} className={navItemClass(chatActive)}>
              <MessageSquare aria-hidden className="size-4 shrink-0" />
              <span className="min-w-0 flex-1 truncate">{shellText("ShellChat")}</span>
            </Link>
            <Link to="/automations" onClick={onNavigate} aria-current={automationsActive ? "page" : undefined} className={navItemClass(automationsActive)}>
              <ListChecks aria-hidden className="size-4 shrink-0" />
              <span className="min-w-0 flex-1 truncate">{shellText("ShellAutomations")}</span>
              {attentionBadge && (
                <span className="inline-flex h-[18px] min-w-[18px] items-center justify-center rounded-pill bg-warning-soft px-1 text-[11px] font-medium tabular text-warning whitespace-nowrap">
                  {attentionBadge}
                </span>
              )}
            </Link>
          </div>
        )}

        {(isAdmin || Boolean(session.user?.libraryRead) || canReadAnyChannel(session.user)) && (
          <div role="group" aria-label={shellText("ShellLibraryGroup")} className="grid gap-0.5">
            <div className="px-2 pb-0.5 text-[11px] font-medium text-faint">{shellText("ShellLibraryGroup")}</div>
            {(isAdmin || Boolean(session.user?.libraryRead)) && (
              <Link to="/library" onClick={onNavigate} aria-current={libraryActive ? "page" : undefined} className={navItemClass(libraryActive)}>
                <BookOpen aria-hidden className="size-4 shrink-0" />
                <span className="min-w-0 flex-1 truncate">{shellText("ShellLibrary")}</span>
              </Link>
            )}
            {canReadAnyChannel(session.user) && (
              <Link to="/entities" onClick={onNavigate} aria-current={peopleActive ? "page" : undefined} className={navItemClass(peopleActive)}>
                <Users aria-hidden className="size-4 shrink-0" />
                <span className="min-w-0 flex-1 truncate">{shellText("ShellPeople")}</span>
              </Link>
            )}
          </div>
        )}

        <div role="group" aria-label={shellText("ShellChannels")} className="grid min-w-0 overflow-hidden gap-0.5">
          <div className="flex items-center justify-between px-2 pb-0.5">
            <span className="text-[11px] font-medium text-faint">{shellText("ShellChannels")}</span>
            {isAdmin && (
              <button
                type="button"
                aria-label={shellText("ShellAddChannel")}
                title={shellText("ShellAddChannel")}
                onClick={() => openSettings("channels")}
                className="inline-flex size-5 items-center justify-center rounded-control text-faint hover:bg-hover hover:text-foreground"
              >
                <Plus aria-hidden className="size-3.5" />
              </button>
            )}
          </div>
          {channelList.map((channel) => {
            const channelPrefix = `/channels/${channel.id}`;
            const isChannelInfoPath = pathname === `${channelPrefix}/info` || pathname.startsWith(`${channelPrefix}/info/`);
            const active =
              !isChannelInfoPath &&
              (pathname === channelPrefix ||
                pathname.startsWith(`${channelPrefix}/`) ||
                pathname === `/chat/${channel.id}` ||
                pathname.startsWith(`/chat/${channel.id}/`));
            const label = channelLabel(channel);
            const sourceDevice = channelSourceDeviceName(channel);
            const pendingClaim = pendingClaimByChannel.get(channel.id);
            const isPendingClaim = channel.ownershipState === "pending_claim" || channel.ownershipState === "moved_to_local" || Boolean(pendingClaim);
            const isLocalConflict = Boolean(
              channel.ownershipState === "moved_to_local"
              || (pendingClaim && isLocalRestoreClaim(pendingClaim, localMorningID))
              || (!pendingClaim && !channel.remote),
            );
            const claimRemoteID = channel.source?.detachedReason
              ? ""
              : pendingClaim
                ? claimTargetRemoteID(pendingClaim, localMorningID)
                : (channel.source?.viaMorningID && channel.source.viaMorningID !== localMorningID ? channel.source.viaMorningID : "");

            if (isPendingClaim && isAdmin && (isLocalConflict || claimRemoteID)) {
              const titleText = sourceDevice
                ? `${label} · ${sourceDevice} (${shellText("ShellPendingShort")})`
                : `${label} (${shellText("ShellPendingShort")})`;
              if (isLocalConflict) {
                return (
                  <Link
                    key={channel.id}
                    to="/channels"
                    activeOptions={{ exact: true }}
                    onClick={onNavigate}
                    title={titleText}
                    aria-current={pathname === "/channels" ? "page" : undefined}
                    data-sidebar-channel={channel.id}
                    data-sidebar-state="pending"
                    className={navItemClass(pathname === "/channels")}
                  >
                    <ChannelIcon type={channel.type} icon={channel.icon} size={16} tone="mono" />
                    <span className="min-w-0 flex-1 truncate">{label}</span>
                    <span className="shrink-0 text-[11px] font-medium text-warning whitespace-nowrap">
                      {shellText("ShellPendingShort")}
                    </span>
                  </Link>
                );
              }
              return (
                <Link
                  key={channel.id}
                  to="/admin/remotes/$remoteID"
                  params={{ remoteID: claimRemoteID }}
                  onClick={onNavigate}
                  title={titleText}
                  data-sidebar-channel={channel.id}
                  data-sidebar-state="pending"
                  className={navItemClass(pathname === `/admin/remotes/${claimRemoteID}`)}
                >
                  <ChannelIcon type={channel.type} icon={channel.icon} size={16} tone="mono" />
                  <span className="min-w-0 flex-1 truncate">{label}</span>
                  <span className="shrink-0 text-[11px] font-medium text-warning whitespace-nowrap">
                    {shellText("ShellPendingShort")}
                  </span>
                </Link>
              );
            }

            const offline = !channel.online;
            const titleText = sourceDevice
              ? offline
                ? `${label} · ${sourceDevice} (${shellText("ShellOfflineShort")})`
                : `${label} · ${sourceDevice}`
              : offline
                ? `${label} (${shellText("ShellOfflineShort")})`
                : label;

            return (
              <Link
                key={channel.id}
                to="/channels/$channelID"
                params={{ channelID: channel.id }}
                activeOptions={{ exact: true }}
                onClick={onNavigate}
                title={titleText}
                aria-current={active ? "page" : undefined}
                data-sidebar-channel={channel.id}
                data-sidebar-state={offline ? "offline" : channel.remote ? "remote" : "local"}
                className={navItemClass(active)}
              >
                <ChannelIcon type={channel.type} icon={channel.icon} size={16} tone="mono" />
                <span className={cn("min-w-0 flex-1 truncate", offline && "opacity-65")}>{label}</span>
                {offline && channel.remote ? (
                  <span className="shrink-0 text-[11px] text-faint whitespace-nowrap">{shellText("ShellOfflineShort")}</span>
                ) : channel.remote && sourceDevice ? (
                  <span title={sourceDevice} className="min-w-0 max-w-[42%] shrink-0 truncate text-[11px] text-faint">{sourceDevice}</span>
                ) : null}
              </Link>
            );
          })}
          {!isAdmin && channelList.length === 0 && (
            <Link to="/channels" activeOptions={{ exact: true }} onClick={onNavigate} aria-current={pathname === "/channels" ? "page" : undefined} className={navItemClass(pathname === "/channels")}>
              <span className="min-w-0 flex-1 truncate">{shellText("ShellChannels")}</span>
            </Link>
          )}
        </div>

        {plugins.length > 0 && (
          <div role="group" aria-label={shellText("ShellExtensions")} className="grid gap-0.5">
            <div className="flex items-center justify-between px-2 pb-0.5">
              <span className="text-[11px] font-medium text-faint">{shellText("ShellExtensions")}</span>
              {isAdmin && (
                <button
                  type="button"
                  aria-label={pt("AdjustPrimaryMenu")}
                  title={pt("AdjustPrimaryMenu")}
                  onClick={() => openSettings("plugins", { pluginsLeaf: "plugins-settings" })}
                  className="inline-flex size-5 items-center justify-center rounded-control text-faint hover:bg-hover hover:text-foreground"
                >
                  <SlidersHorizontal aria-hidden className="size-3" />
                </button>
              )}
            </div>
            {plugins.map((item) => {
              const targetPath = `/plugins/${encodeURIComponent(item.pluginName)}/${encodeURIComponent(item.pageID)}`;
              const active = pathname === targetPath || pathname === `/plugins/${item.pluginName}/${item.pageID}`;
              return (
                <Link
                  key={`${item.pluginName}/${item.pageID}`}
                  to="/plugins/$pluginName/$pageID"
                  params={{ pluginName: item.pluginName, pageID: item.pageID }}
                  onClick={onNavigate}
                  title={item.label}
                  aria-current={active ? "page" : undefined}
                  className={navItemClass(active)}
                >
                  <PluginIcon icon={item.icon} className="size-4 shrink-0" />
                  <span className="min-w-0 flex-1 truncate">{item.label}</span>
                  {item.hasViewError && (
                    <span className="size-1.5 shrink-0 rounded-full bg-destructive" title={pt("ActivityViewErrorTitle")} />
                  )}
                </Link>
              );
            })}
          </div>
        )}
      </nav>

      <div className="grid shrink-0 gap-1 border-t border-border-subtle px-2 py-2">
        <ConnectionStatusPill />
        <div className="flex items-center gap-1 text-sm">
          {isAdmin && <button
            type="button"
            aria-label={shellText("ShellSettings")}
            title={shellText("ShellSettings")}
            aria-keyshortcuts="Meta+, Control+,"
            aria-current={settingsState.open ? "page" : undefined}
            onClick={() => openSettings("general")}
            className={cn("inline-flex size-7 items-center justify-center rounded-control transition-colors", settingsState.open ? "sidebar-active text-foreground" : "text-muted-foreground hover:bg-hover hover:text-foreground")}
          ><Settings aria-hidden className="size-4" /></button>}
          <DropdownMenu onOpenChange={(open) => { if (open) openingShortcutHelp.current = false; }}>
            <DropdownMenuTrigger asChild>
              <button type="button" aria-label={shellText("ShellMore")} title={shellText("ShellMore")} className="inline-flex size-7 items-center justify-center rounded-control text-muted-foreground transition-colors hover:bg-hover hover:text-foreground data-[state=open]:bg-hover data-[state=open]:text-foreground">
                <MoreHorizontal aria-hidden className="size-4" />
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent
              side="top"
              align="start"
              sideOffset={6}
              className="w-56"
              onCloseAutoFocus={(event) => {
                if (!openingShortcutHelp.current) return;
                openingShortcutHelp.current = false;
                event.preventDefault();
              }}
            >
              {session.localAdministrator ? (
                <>
                  {shortcutMenuItem}
                  <DropdownMenuItem onSelect={() => { void openAPIDocs()?.catch(err => toast.error(errorMessage(err))); }}><ExternalLink />{shellText("ShellAPIDocs")}</DropdownMenuItem>
                </>
              ) : (
                <>
                  <DropdownMenuLabel className="grid">
                    <span className="truncate text-sm font-medium text-foreground">{session.isAdmin ? shellText("ShellAdministrator") : "API Key"}</span>
                    <span className="truncate text-xs font-normal">{session.user?.kind}</span>
                    <span className="text-xs font-normal text-muted-foreground">{connectionLabel}</span>
                  </DropdownMenuLabel>
                  <DropdownMenuSeparator />
                  {shortcutMenuItem}
                  <DropdownMenuItem asChild><a href="/docs" target="_blank" rel="noreferrer"><ExternalLink />{shellText("ShellAPIDocs")}</a></DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem destructive onSelect={async () => { await session.logout(); void navigate({ to: "/login", search: {}, replace: true }); }}>
                    <LogOut />{shellText("ShellLogout")}
                  </DropdownMenuItem>
                </>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
          <SidebarHealthIndicator isAdmin={isAdmin} onNavigate={onNavigate} />
        </div>
      </div>
    </>
  );

  return (
    <EvidencePeekProvider>
      <SettingsModalContext.Provider value={settingsController}>
      <LibraryPending.Provider value={libraryWrite}>
        <SidebarControlContext.Provider value={sidebarControl}>
          <RegisterSubnavToggleContext.Provider value={setSubnavToggle}>
            <SubnavToggleContext.Provider value={subnavToggle}>
              <div className="flex h-dvh overflow-hidden bg-background">
                <a href="#main" className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 focus:rounded-md focus:bg-card focus:px-3 focus:py-2 focus:shadow">
                  {shellText("ShellSkipMain")}
                </a>
                {!drawer && sidebarVisible && (
                  <aside className="hidden shrink-0 flex-col border-r bg-sidebar text-sidebar-foreground docked:flex docked:w-[var(--sidebar-width-medium)] wide:w-sidebar">
                    {sidebar()}
                  </aside>
                )}

                <DialogPrimitive.Root open={drawer} onOpenChange={open => { if (open || !libraryWrite.blocked()) setMobileDrawer(open); }}>
                  <DialogPrimitive.Portal>
                    <DialogPrimitive.Overlay className="fixed inset-0 z-40 bg-scrim docked:hidden" />
                    <DialogPrimitive.Content
                      className="fixed inset-y-0 left-0 z-50 flex w-sidebar max-w-full flex-col border-r bg-sidebar text-sidebar-foreground shadow-peek docked:hidden"
                      onOpenAutoFocus={event => {
                        const current = event.target instanceof HTMLElement && event.target.querySelector<HTMLElement>("[aria-current=page]");
                        if (current) { event.preventDefault(); current.focus(); }
                      }}
                      onCloseAutoFocus={event => { if (main.current === document.activeElement) event.preventDefault(); }}
                    >
                      <DialogPrimitive.Title className="sr-only">{shellText("ShellNavigation")}</DialogPrimitive.Title>
                      <DialogPrimitive.Description className="sr-only">{shellText("ShellChoosePage")}</DialogPrimitive.Description>
                      {sidebar(() => { if (!libraryWrite.blocked()) setDrawer(false); })}
                    </DialogPrimitive.Content>
                  </DialogPrimitive.Portal>
                  <main id="main" ref={main} tabIndex={-1} className="relative flex min-w-0 flex-1 flex-col outline-none">
                    <PageHeaderFrame setHost={setHost} />
                    <div className="min-h-0 flex-1 overflow-auto overscroll-contain">
                      <PluginViewPoolProvider>
                        <HeaderLocation.Provider value={host}>
                          <Outlet />
                        </HeaderLocation.Provider>
                      </PluginViewPoolProvider>
                    </div>
                    {isAdmin && beside && (
                      <Suspense>
                        <TableBeside
                          id={beside}
                          close={closeBeside}
                          pending={besidePending}
                          onPendingChange={onBesidePending}
                          open={() => { closeBeside(); void openLibraryNode({ id: beside }); }}
                        />
                      </Suspense>
                    )}
                  </main>
                </DialogPrimitive.Root>

                {isAdmin && quickOpen && (
                  <QuickOpen
                    close={() => setQuickOpen(false)}
                    restoreFocus={restoreQuickOpenFocus}
                    openNode={(id, openBeside) => {
                      if (openBeside) setBeside(id);
                      else { setBeside(undefined); void openLibraryNode({ id }); }
                    }}
                    openSearch={text => {
                      if (!libraryWrite.blocked()) void navigate({ href: "/library?" + new URLSearchParams({ search: text }) });
                    }}
                    navigateTo={href => {
                      if (!libraryWrite.blocked()) void navigate({ href });
                    }}
                  />
                )}
                <ShortcutHelpDialog
                  open={shortcutHelpOpen}
                  onOpenChange={setShortcutHelpOpen}
                  isAdmin={isAdmin}
                  canAccessLibrary={isAdmin || Boolean(session.user?.libraryRead)}
                />
              </div>
            </SubnavToggleContext.Provider>
          </RegisterSubnavToggleContext.Provider>
        </SidebarControlContext.Provider>
      </LibraryPending.Provider>
    </SettingsModalContext.Provider>
    </EvidencePeekProvider>
  );
}
