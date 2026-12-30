import { useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { Outlet, useMatches, useNavigate, useParams, useRouter, useRouterState, useSearch, type LinkProps } from "@tanstack/react-router";
import { PanelRight, Settings, X } from "lucide-react";
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { ChannelToolsList } from "@/components/channel/channel-tools-list";
import { DirectoryList } from "@/components/channel/directory-list";
import { SessionSidebar } from "@/components/channel/session-sidebar";
import { RegisterSubnavToggleContext } from "@/components/layout/page";
import { PluginIcon } from "@/components/plugins/plugin-icon";
import { SandboxedViewRuntime, type ViewRuntimeState } from "@/components/plugins/sandboxed-view-runtime";
import { Button } from "@/components/ui/button";
import { type Channel, type Schemas } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { isPrimaryModifier } from "@/lib/platform";
import {
  channelKeys,
  channelNavMode,
  deriveChannelView,
  isChannelDeleteGuarded,
  readChannel,
  readChannels,
  useChannelDeleteGuard,
  useChannelsLive,
  useChannelTraits,
  type ChannelNavMode,
  type ChannelTraits,
  type ChannelViewState,
} from "@/lib/channels";
import { useSessionListEvents } from "@/lib/chat-history";
import {
  useHostLayout,
  type InvokePluginActionRequest,
  type MorningContextAction,
  type ViewHeaderActionEvent,
  type ViewTarget,
} from "@/lib/plugin-session";
import { isActionMountAccepted, isPanelMountAccepted, localizePluginTitle, matchesChannelType, pluginListQuery } from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

export type ChannelSubnavSlot = "view" | "tools";

const STORAGE_KEYS: Record<ChannelSubnavSlot, string> = {
  view: "morning-channel-sessions-open",
  tools: "morning-channel-tools-open",
};

const subnavMediaQuery = "(min-width: 960px)";
const isSubnavDocked = () => typeof window !== "undefined" && (window.matchMedia?.(subnavMediaQuery).matches ?? true);

function subscribeSubnavDocked(update: () => void) {
  const media = typeof window !== "undefined" ? window.matchMedia?.(subnavMediaQuery) : undefined;
  media?.addEventListener("change", update);
  return () => media?.removeEventListener("change", update);
}

function readInitialOpen(slot: ChannelSubnavSlot): boolean {
  try {
    const stored = localStorage.getItem(STORAGE_KEYS[slot]);
    if (stored === "false") return false;
  } catch {
    return true;
  }
  return true;
}

function writeStoredOpen(slot: ChannelSubnavSlot, open: boolean) {
  try {
    localStorage.setItem(STORAGE_KEYS[slot], String(open));
  } catch {
    return;
  }
}

function ChannelNavSwitcher({
  channelID,
  modes,
  activeMode,
  lastHrefs,
}: {
  channelID: string;
  modes: ChannelNavMode[];
  activeMode: ChannelNavMode;
  lastHrefs?: Partial<Record<ChannelNavMode, string>>;
}) {
  const router = useRouter();
  return (
    <nav
      aria-label={channelsText.channelViews}
      className="flex h-8 shrink-0 items-center gap-0.5 border-b border-border-subtle px-1.5"
    >
      {modes.map((mode) => {
        const active = activeMode === mode;
        const label = mode === "sessions" ? channelsText.chatsMode : channelsText.contactsMode;
        const fallbackHref = mode === "sessions"
          ? `/channels/${encodeURIComponent(channelID)}`
          : `/channels/${encodeURIComponent(channelID)}?tab=directory`;
        const href = lastHrefs?.[mode] || fallbackHref;
        return (
          <a
            key={mode}
            href={href}
            aria-current={active ? "page" : undefined}
            onClick={(event) => {
              if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
              event.preventDefault();
              if (active) return;
              void router.navigate({ href });
            }}
            className={cn(
              "inline-flex h-6 flex-1 items-center justify-center rounded-control px-2 text-xs font-medium whitespace-nowrap transition-colors",
              active ? "bg-selected text-foreground" : "text-muted-foreground hover:bg-hover hover:text-foreground",
            )}
          >
            {label}
          </a>
        );
      })}
    </nav>
  );
}

export interface ResolvedAsidePanel {
  key: string;
  pluginName: string;
  digest: string;
  ownPageIDs: string[];
  panel: Schemas["http.PluginUIPanelResp"];
  title: string;
}

export interface ResolvedHeaderAction {
  key: string;
  pluginName: string;
  action: Schemas["http.PluginUIActionResp"];
  targetKind: "page" | "panel";
  title: string;
}

export type ResolvedPluginAction = ResolvedHeaderAction;

export type ChannelWorkspaceController = {
  channelID?: string;
  sessionID?: string;
  contextRevision: number;
  channel?: Channel;
  channelQuery: UseQueryResult<Channel, Error>;
  traits: ChannelTraits;
  toolsQuery: UseQueryResult<Schemas["http.ChannelToolSpecsResp"], Error>;
  view: ChannelViewState;
  activeMode: ChannelNavMode;
  subnavSlot?: ChannelSubnavSlot;
  subnavDocked: boolean;
  subnavOpen: boolean;
  lastViewLink?: LinkProps;
  setSubnavOpen: (open: boolean) => void;
  setCustomSubnavEnabled: (enabled: boolean) => void;
  applySessionFilter: (values: Record<string, unknown>, labels?: Record<string, string>) => void;
  setQuickKeyword: (keyword: string) => void;
  revealSidebar: () => void;
  registerDraftInserter: (handler: ((text: string) => boolean | Promise<boolean>) | null) => void;
  insertDraft: (text: string) => Promise<boolean>;
  asideOpen: boolean;
  asidePanels: ResolvedAsidePanel[];
  selectedAsideKey?: string;
  headerActions: ResolvedHeaderAction[];
  sessionMenuActions: ResolvedPluginAction[];
  messageMenuActions: ResolvedPluginAction[];
  contextActions: MorningContextAction[];
  toggleAside: () => void;
  closeAside: () => void;
  openAsidePanel: (pluginName: string, panelID: string, actionEvent?: ViewHeaderActionEvent) => void;
  invokeHeaderAction: (action: ResolvedHeaderAction) => void;
  invokePluginAction: (
    action: ResolvedPluginAction,
    opts?: { channelID?: string; sessionID?: string; messageID?: string },
  ) => void;
  invokeContextAction: (req: InvokePluginActionRequest) => void;
};

/**
 * ChannelPluginHeaderActions renders administrator-only plugin channel.header action buttons
 * and the collapsible channel.aside toggle inside any Channel route's 44 px PageHeader.
 */
export function ChannelPluginHeaderActions() {
  const { isAdmin } = useSession();
  const workspace = useChannelWorkspace();
  if (!isAdmin || !workspace) return null;
  const { headerActions, asidePanels, asideOpen, selectedAsideKey, toggleAside, invokeHeaderAction } = workspace;
  if (headerActions.length === 0 && asidePanels.length === 0) return null;
  return (
    <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
      {headerActions.map((item) => {
        const isActivePanel =
          item.targetKind === "panel" &&
          asideOpen &&
          selectedAsideKey === `${item.pluginName}/${item.action.open}`;
        return (
          <Button
            key={item.key}
            type="button"
            variant={isActivePanel ? "secondary" : "ghost"}
            size="sm"
            aria-pressed={item.targetKind === "panel" ? isActivePanel : undefined}
            aria-label={item.title}
            title={item.title}
            onClick={() => invokeHeaderAction(item)}
            className="app-no-drag h-7 gap-1 px-2 text-xs whitespace-nowrap"
          >
            <PluginIcon icon={item.action.icon} className="size-3.5 shrink-0" />
            <span className="hidden sm:inline">{item.title}</span>
          </Button>
        );
      })}
      {asidePanels.length > 0 && (
        <Button
          type="button"
          variant={asideOpen ? "secondary" : "ghost"}
          size="icon-sm"
          aria-pressed={asideOpen}
          aria-label={pt("ToggleAside")}
          title={pt("ToggleAside")}
          onClick={toggleAside}
          className="app-no-drag"
        >
          <PanelRight className="size-4" aria-hidden />
        </Button>
      )}
    </span>
  );
}

const ChannelWorkspaceContext = createContext<ChannelWorkspaceController | undefined>(undefined);

export function useChannelWorkspace() {
  return useContext(ChannelWorkspaceContext);
}

export function useRequiredChannelWorkspace(): ChannelWorkspaceController {
  const workspace = useContext(ChannelWorkspaceContext);
  if (!workspace) {
    throw new Error("Channel route must render inside ChannelWorkspace.");
  }
  return workspace;
}

/** useChannelCustomSubnav registers whether the active custom Channel view owns a 2nd-level subnav toggled by ChannelWorkspace. */
export function useChannelCustomSubnav(workspace: ChannelWorkspaceController | undefined, enabled: boolean) {
  const setCustomSubnavEnabled = workspace?.setCustomSubnavEnabled;
  useEffect(() => {
    setCustomSubnavEnabled?.(enabled);
    return () => {
      setCustomSubnavEnabled?.(false);
    };
  }, [setCustomSubnavEnabled, enabled]);
}

/** useChannelDraftInserter registers the active Channel composer or custom view handler for plugin insertDraft calls. */
export function useChannelDraftInserter(
  workspace: ChannelWorkspaceController | undefined,
  handler: ((text: string) => boolean | Promise<boolean>) | null,
) {
  const registerDraftInserter = workspace?.registerDraftInserter;
  useEffect(() => {
    if (!registerDraftInserter || !handler) return;
    registerDraftInserter(handler);
    return () => {
      registerDraftInserter(null);
    };
  }, [registerDraftInserter, handler]);
}

/**
 * ChannelWorkspace (ChannelShell) is the single pathless layout shared by all Channel routes:
 * /channels/$channelID, /chat/$channelID/$sessionID, and /channels/$channelID/{info,tools,events}.
 * It owns one channel detail query, traits, derived view state, per-mode last-URL memory, session
 * filter state, and the 2nd-level sidebar declared by the active child route's channelSubnav slot.
 */
export function ChannelWorkspace() {
  const locale = useLocale();
  const { isAdmin } = useSession();
  const hostLayout = useHostLayout();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const params = useParams({ strict: false });
  const location = useRouterState({ select: (state) => state.resolvedLocation ?? state.location });
  const search = useSearch({ strict: false }) as {
    tool?: string;
    tab?: string;
    dir?: "contacts" | "groups";
    contact?: string;
    group?: string;
    session?: string;
  };
  const matches = useMatches();
  const channelID = typeof params.channelID === "string" ? params.channelID : undefined;
  const routeSessionID = typeof params.sessionID === "string" ? params.sessionID : undefined;
  const sessionID = routeSessionID ?? (typeof search.session === "string" && search.session ? search.session : undefined);
  const registerSubnav = useContext(RegisterSubnavToggleContext);

  const contextRevisionRef = useRef(0);
  const prevContextKeyRef = useRef("");
  const contextKey = `${channelID ?? ""}|${sessionID ?? ""}`;
  if (prevContextKeyRef.current !== contextKey) {
    prevContextKeyRef.current = contextKey;
    contextRevisionRef.current += 1;
  }
  const contextRevision = contextRevisionRef.current;

  const subnavSlot = useMemo(() => {
    let resolved: ChannelSubnavSlot | undefined;
    for (const match of matches) {
      const candidate = (match.staticData as { channelSubnav?: ChannelSubnavSlot } | undefined)?.channelSubnav;
      if (candidate) resolved = candidate;
    }
    return resolved;
  }, [matches]);

  const deleteGuard = useChannelDeleteGuard(channelID);
  const channelDeleteGuarded = deleteGuard !== null;

  useEffect(() => {
    if (deleteGuard === "deleted" && channelID) {
      void navigate({ to: "/channels", replace: true });
    }
  }, [channelID, deleteGuard, navigate]);

  useChannelsLive();
  useSessionListEvents();

  const channelQuery = useQuery<Channel>({
    queryKey: channelKeys.detail(channelID ?? ""),
    enabled: Boolean(channelID) && !channelDeleteGuarded,
    placeholderData: () => {
      if (!channelID || channelDeleteGuarded) return undefined;
      const all = queryClient.getQueryData<Channel[]>(channelKeys.all());
      const sidebar = queryClient.getQueryData<Channel[]>(channelKeys.sidebar());
      return (all ?? sidebar)?.find((c) => c.id === channelID);
    },
    queryFn: ({ client: qc }) => readChannel(qc, channelID!),
    refetchInterval: (q) => {
      if (!channelID || isChannelDeleteGuarded(queryClient, channelID)) return false;
      return q.state.data?.remote || q.state.data?.messageBackup?.status === "syncing" ? 5000 : false;
    },
  });
  const cachedListChannel = useQuery<Channel[], Error, Channel | undefined>({
    queryKey: channelKeys.all(),
    queryFn: ({ client: qc }) => readChannels(qc),
    enabled: false,
    select: (list) => (channelID && !channelDeleteGuarded ? list.find((c) => c.id === channelID) : undefined),
  }).data;
  const channel = channelQuery.isError || deleteGuard === "deleted" ? undefined : (channelQuery.data ?? cachedListChannel);
  const { traits, toolsQuery } = useChannelTraits(channelDeleteGuarded ? undefined : channel, { includeOffline: subnavSlot === "tools" });
  const view = useMemo(() => deriveChannelView(channel, traits), [channel, traits]);
  const activeMode = useMemo(() => channelNavMode(location.pathname, search, view), [location.pathname, search, view]);

  const lastModeHrefRef = useRef<Map<string, Partial<Record<ChannelNavMode, string>>>>(new Map());
  const lastViewLinkRef = useRef<Map<string, LinkProps>>(new Map());
  useLayoutEffect(() => {
    if (!channelID || subnavSlot !== "view") return;
    const encodedID = encodeURIComponent(channelID);
    const isChannelRoot = location.pathname === `/channels/${encodedID}` || location.pathname === `/channels/${channelID}`;
    const isChatSession = Boolean(sessionID) && (location.pathname.startsWith(`/chat/${encodedID}/`) || location.pathname.startsWith(`/chat/${channelID}/`));
    if (!isChannelRoot && !isChatSession) return;
    const searchCopy = { ...(location.search as Record<string, unknown>) };
    const link: LinkProps = isChatSession && sessionID
      ? { to: "/chat/$channelID/$sessionID", params: { channelID, sessionID }, search: searchCopy as never }
      : { to: "/channels/$channelID", params: { channelID }, search: searchCopy as never };
    lastViewLinkRef.current.set(channelID, link);
    if (view.surface !== "builtin" || !view.modes.includes(activeMode)) return;
    const entry = lastModeHrefRef.current.get(channelID) ?? {};
    entry[activeMode] = location.href;
    lastModeHrefRef.current.set(channelID, entry);
  }, [channelID, sessionID, subnavSlot, view, activeMode, location.pathname, location.href, location.search]);

  const [customSubnav, setCustomSubnav] = useState<{ channelID?: string; enabled: boolean }>({ enabled: false });
  const customSubnavEnabled = customSubnav.channelID === channelID && customSubnav.enabled;
  const setCustomSubnavEnabled = useCallback((enabled: boolean) => {
    setCustomSubnav((prev) => (prev.channelID === channelID && prev.enabled === enabled ? prev : { channelID, enabled }));
  }, [channelID]);

  const showSidebar = Boolean(
    channelID
    && channel
    && !channelQuery.isError
    && (
      (subnavSlot === "view" && view.surface === "builtin" && view.showSubnav)
      || (subnavSlot === "tools" && (toolsQuery.data?.items?.length ?? 0) > 0)
    ),
  );
  const showSubnavControl = showSidebar || Boolean(
    channelID
    && channel
    && !channelQuery.isError
    && subnavSlot === "view"
    && view.surface === "custom"
    && customSubnavEnabled,
  );

  const subnavDocked = useSyncExternalStore(subscribeSubnavDocked, isSubnavDocked);
  const [dockedBySlot, setDockedBySlot] = useState<Record<ChannelSubnavSlot, boolean>>(() => ({
    view: readInitialOpen("view"),
    tools: readInitialOpen("tools"),
  }));
  const [drawerOpen, setDrawerOpen] = useState(false);
  const drawerRef = useRef<HTMLElement>(null);

  const activeSlot: ChannelSubnavSlot = subnavSlot ?? "view";
  const dockedOpen = dockedBySlot[activeSlot];
  const subnavOpen = subnavDocked ? dockedOpen : drawerOpen;

  const [filterState, setFilterState] = useState<{
    channelID?: string;
    values: Record<string, unknown>;
    labels: Record<string, string>;
    keyword: string;
  }>({ channelID, values: {}, labels: {}, keyword: "" });

  const activeFilters = filterState.channelID === channelID
    ? filterState
    : { channelID, values: {}, labels: {}, keyword: "" };

  const applySessionFilter = useCallback((values: Record<string, unknown>, labels: Record<string, string> = {}) => {
    setFilterState((prev) => ({
      channelID,
      values,
      labels,
      keyword: prev.channelID === channelID ? prev.keyword : "",
    }));
  }, [channelID]);

  const setQuickKeyword = useCallback((keyword: string) => {
    setFilterState((prev) => ({
      channelID,
      values: prev.channelID === channelID ? prev.values : {},
      labels: prev.channelID === channelID ? prev.labels : {},
      keyword,
    }));
  }, [channelID]);

  const setSubnavOpen = useCallback((open: boolean) => {
    if (typeof window !== "undefined" && window.matchMedia(subnavMediaQuery).matches) {
      setDockedBySlot((prev) => (prev[activeSlot] === open ? prev : { ...prev, [activeSlot]: open }));
      writeStoredOpen(activeSlot, open);
    } else {
      setDrawerOpen(open);
    }
  }, [activeSlot]);

  const revealSidebar = useCallback(() => {
    setSubnavOpen(true);
  }, [setSubnavOpen]);

  useEffect(() => {
    setDrawerOpen(false);
  }, [subnavSlot, channelID]);

  useEffect(() => {
    if (!drawerOpen) return;
    const wide = window.matchMedia(subnavMediaQuery);
    const dock = () => { if (wide.matches) setDrawerOpen(false); };
    wide.addEventListener("change", dock);
    return () => wide.removeEventListener("change", dock);
  }, [drawerOpen]);

  useEffect(() => {
    if (!drawerOpen) return;
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      const hasOverlay = Array.from(
        document.querySelectorAll('[data-state="open"][role="menu"], [role="alertdialog"], [role="dialog"]'),
      ).some((el) => el !== drawerRef.current);
      if (hasOverlay) return;
      setDrawerOpen(false);
    };
    window.addEventListener("keydown", onEscape);
    return () => window.removeEventListener("keydown", onEscape);
  }, [drawerOpen]);

  const toggleSubnav = useCallback(() => {
    if (window.matchMedia(subnavMediaQuery).matches) {
      setDockedBySlot((current) => {
        const next = !current[activeSlot];
        writeStoredOpen(activeSlot, next);
        return { ...current, [activeSlot]: next };
      });
    } else {
      setDrawerOpen((current) => !current);
    }
  }, [activeSlot]);

  useEffect(() => {
    if (!showSubnavControl) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (!isPrimaryModifier(event) || !event.shiftKey || event.altKey || event.isComposing) return;
      if (event.code !== "Backslash" && event.key !== "\\" && event.key !== "|") return;
      event.preventDefault();
      toggleSubnav();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [showSubnavControl, toggleSubnav]);

  const closeDrawer = useCallback(() => setDrawerOpen(false), []);

  const subnavControl = useMemo(() => ({
    label: () => (subnavSlot === "tools" ? channelsText.toggleTools : channelsText.toggleList),
    open: subnavOpen,
    toggle: toggleSubnav,
    closeDrawer,
  }), [subnavSlot, subnavOpen, toggleSubnav, closeDrawer]);

  useEffect(() => {
    registerSubnav(showSubnavControl ? subnavControl : undefined);
    return () => registerSubnav(undefined);
  }, [registerSubnav, showSubnavControl, subnavControl]);

  const lastViewLink = channelID ? lastViewLinkRef.current.get(channelID) : undefined;

  const pluginCatalog = useQuery({ ...pluginListQuery(true), enabled: isAdmin });

  const asidePanels = useMemo<ResolvedAsidePanel[]>(() => {
    if (!isAdmin || !pluginCatalog.data) return [];
    const out: ResolvedAsidePanel[] = [];
    for (const pkg of pluginCatalog.data) {
      if (!pkg.enabled || !pkg.ui?.digest || !pkg.ui.panels?.length) continue;
      const ownPageIDs = (pkg.ui.pages ?? []).map((p) => p.id);
      for (const panel of pkg.ui.panels) {
        if (panel.slot !== "channel.aside" || !isPanelMountAccepted(pkg, panel)) continue;
        if (!matchesChannelType(panel.channelTypes, channel?.type)) continue;
        out.push({
          key: `${pkg.name}/${panel.id}`,
          pluginName: pkg.name,
          digest: pkg.ui.digest,
          ownPageIDs,
          panel,
          title: localizePluginTitle(panel.title, panel.titles, locale),
        });
      }
    }
    return out;
  }, [isAdmin, pluginCatalog.data, channel?.type, locale]);

  const allPluginActions = useMemo<ResolvedPluginAction[]>(() => {
    if (!isAdmin || !pluginCatalog.data) return [];
    const out: ResolvedPluginAction[] = [];
    for (const pkg of pluginCatalog.data) {
      if (!pkg.enabled || !pkg.ui?.digest || !pkg.ui.actions?.length) continue;
      const pageIDs = new Set((pkg.ui.pages ?? []).map((p) => p.id));
      const panelIDs = new Set(
        (pkg.ui.panels ?? [])
          .filter((p) => p.slot === "channel.aside" && isPanelMountAccepted(pkg, p) && matchesChannelType(p.channelTypes, channel?.type))
          .map((p) => p.id),
      );
      for (const action of pkg.ui.actions) {
        if (!action.open || !isActionMountAccepted(pkg, action) || !matchesChannelType(action.channelTypes, channel?.type)) continue;
        const targetKind = panelIDs.has(action.open) ? "panel" : pageIDs.has(action.open) ? "page" : null;
        if (!targetKind) continue;
        out.push({
          key: `${pkg.name}/${action.id}`,
          pluginName: pkg.name,
          action,
          targetKind,
          title: localizePluginTitle(action.title, action.titles, locale),
        });
      }
    }
    return out;
  }, [isAdmin, pluginCatalog.data, channel?.type, locale]);

  const headerActions = useMemo<ResolvedHeaderAction[]>(
    () => allPluginActions.filter((item) => item.action.placement === "channel.header"),
    [allPluginActions],
  );
  const sessionMenuActions = useMemo<ResolvedPluginAction[]>(
    () => allPluginActions.filter((item) => item.action.placement === "session.menu"),
    [allPluginActions],
  );
  const messageMenuActions = useMemo<ResolvedPluginAction[]>(
    () => allPluginActions.filter((item) => item.action.placement === "message.menu"),
    [allPluginActions],
  );
  const contextActions = useMemo<MorningContextAction[]>(() => {
    if (!isAdmin) return [];
    return allPluginActions
      .filter((item) => item.action.placement === "session.menu" || item.action.placement === "message.menu")
      .map((item) => ({
        id: item.action.id,
        package: item.pluginName,
        placement: item.action.placement as "session.menu" | "message.menu",
        title: item.title,
        ...(item.action.icon ? { icon: item.action.icon } : {}),
      }));
  }, [isAdmin, allPluginActions]);

  const [asideOpen, setAsideOpen] = useState(false);
  const [selectedAsideKeyState, setSelectedAsideKeyState] = useState<string>("");
  const [asideStatus, setAsideStatus] = useState<ViewRuntimeState["status"]>("loading");
  const [pendingAsideAction, setPendingAsideAction] = useState<{
    panelKey: string;
    event: ViewHeaderActionEvent;
  } | null>(null);
  const asideActionRef = useRef<((event: ViewHeaderActionEvent) => void) | null>(null);
  const draftInserterRef = useRef<((text: string) => boolean | Promise<boolean>) | null>(null);

  const selectedAsidePanel = useMemo(() => {
    if (asidePanels.length === 0) return undefined;
    return asidePanels.find((item) => item.key === selectedAsideKeyState) ?? asidePanels[0];
  }, [asidePanels, selectedAsideKeyState]);
  const selectedAsideKey = selectedAsidePanel?.key;

  const showAsideDrawer = isAdmin && asideOpen && Boolean(selectedAsidePanel);

  useEffect(() => {
    if (!showAsideDrawer || !pendingAsideAction || !selectedAsidePanel) return;
    if (pendingAsideAction.panelKey !== selectedAsidePanel.key) return;
    if (asideStatus !== "ready" || !asideActionRef.current) return;
    asideActionRef.current(pendingAsideAction.event);
    setPendingAsideAction(null);
  }, [showAsideDrawer, pendingAsideAction, selectedAsidePanel, asideStatus]);

  const registerDraftInserter = useCallback((handler: ((text: string) => boolean | Promise<boolean>) | null) => {
    draftInserterRef.current = handler;
  }, []);

  const insertDraft = useCallback(async (text: string): Promise<boolean> => {
    if (!draftInserterRef.current) {
      return false;
    }
    return Boolean(await draftInserterRef.current(text));
  }, []);

  const toggleAside = useCallback(() => {
    setAsideOpen((prev) => !prev);
  }, []);

  const closeAside = useCallback(() => {
    setAsideOpen(false);
  }, []);

  const openAsidePanel = useCallback(
    (pluginName: string, panelID: string, actionEvent?: ViewHeaderActionEvent) => {
      const key = `${pluginName}/${panelID}`;
      setSelectedAsideKeyState(key);
      setAsideOpen(true);
      if (actionEvent) {
        if (asideOpen && selectedAsideKey === key && asideStatus === "ready" && asideActionRef.current) {
          asideActionRef.current(actionEvent);
        } else {
          setPendingAsideAction({ panelKey: key, event: actionEvent });
        }
      }
    },
    [asideOpen, selectedAsideKey, asideStatus],
  );

  const invokePluginAction = useCallback(
    (
      item: ResolvedPluginAction,
      opts?: { channelID?: string; sessionID?: string; messageID?: string },
    ) => {
      if (!isAdmin) return;
      const targetChannelID = opts?.channelID ?? channelID;
      const targetSessionID = opts?.sessionID ?? sessionID;
      const targetMessageID = opts?.messageID;
      const event: ViewHeaderActionEvent = {
        kind: "action",
        id: item.action.id,
        ...(targetChannelID ? { channelID: targetChannelID } : {}),
        ...(targetSessionID ? { sessionID: targetSessionID } : {}),
        ...(targetMessageID ? { messageID: targetMessageID } : {}),
      };
      if (!item.action.open) return;
      if (item.targetKind === "panel") {
        openAsidePanel(item.pluginName, item.action.open, event);
      } else {
        void navigate({
          to: "/plugins/$pluginName/$pageID",
          params: { pluginName: item.pluginName, pageID: item.action.open },
          search: {
            action: item.action.id,
            ...(targetChannelID ? { channelID: targetChannelID } : {}),
            ...(targetSessionID ? { session: targetSessionID } : {}),
            ...(targetMessageID ? { message: targetMessageID } : {}),
          },
        });
      }
    },
    [isAdmin, channelID, sessionID, openAsidePanel, navigate],
  );

  const invokeHeaderAction = useCallback(
    (item: ResolvedHeaderAction) => {
      invokePluginAction(item);
    },
    [invokePluginAction],
  );

  const invokeContextAction = useCallback(
    (req: InvokePluginActionRequest) => {
      if (!isAdmin) {
        throw new Error("Only administrators can invoke plugin actions.");
      }
      const matched = allPluginActions.find(
        (item) =>
          item.pluginName === req.package &&
          item.action.id === req.actionID &&
          (item.action.placement === "session.menu" || item.action.placement === "message.menu"),
      );
      if (!matched) {
        throw new Error(`Unknown plugin action: ${req.actionID}`);
      }
      invokePluginAction(matched, {
        channelID: req.channelID,
        sessionID: req.sessionID,
        messageID: req.messageID,
      });
    },
    [isAdmin, allPluginActions, invokePluginAction],
  );

  const handleAsideStateChange = useCallback((state: ViewRuntimeState) => {
    setAsideStatus(state.status);
  }, []);

  const handleAsideInsertDraft = useCallback(
    async (text: string): Promise<boolean> => {
      return await insertDraft(text);
    },
    [insertDraft],
  );

  const asideTarget = useMemo<ViewTarget | null>(() => {
    if (!selectedAsidePanel) return null;
    return {
      kind: "plugin",
      name: selectedAsidePanel.pluginName,
      entryID: selectedAsidePanel.panel.id,
      sha: selectedAsidePanel.digest,
    };
  }, [selectedAsidePanel]);

  const asideContext = useMemo(
    () => ({
      slot: "channel.aside" as const,
      channelID,
      channelType: channel?.type,
      sessionID,
      locale,
      isAdmin,
      contextRevision,
      layout: hostLayout,
    }),
    [channelID, channel?.type, sessionID, locale, isAdmin, contextRevision, hostLayout],
  );

  const controller = useMemo<ChannelWorkspaceController>(() => ({
    channelID,
    sessionID,
    contextRevision,
    channel,
    channelQuery,
    traits,
    toolsQuery,
    view,
    activeMode,
    subnavSlot,
    subnavDocked,
    subnavOpen,
    lastViewLink,
    setSubnavOpen,
    setCustomSubnavEnabled,
    applySessionFilter,
    setQuickKeyword,
    revealSidebar,
    registerDraftInserter,
    insertDraft,
    asideOpen: showAsideDrawer,
    asidePanels,
    selectedAsideKey,
    headerActions,
    sessionMenuActions,
    messageMenuActions,
    contextActions,
    toggleAside,
    closeAside,
    openAsidePanel,
    invokeHeaderAction,
    invokePluginAction,
    invokeContextAction,
  }), [
    channelID,
    sessionID,
    contextRevision,
    channel,
    channelQuery,
    traits,
    toolsQuery,
    view,
    activeMode,
    subnavSlot,
    subnavDocked,
    subnavOpen,
    lastViewLink,
    setSubnavOpen,
    setCustomSubnavEnabled,
    applySessionFilter,
    setQuickKeyword,
    revealSidebar,
    registerDraftInserter,
    insertDraft,
    showAsideDrawer,
    asidePanels,
    selectedAsideKey,
    headerActions,
    sessionMenuActions,
    messageMenuActions,
    contextActions,
    toggleAside,
    closeAside,
    openAsidePanel,
    invokeHeaderAction,
    invokePluginAction,
    invokeContextAction,
  ]);

  const sidebarAriaLabel = subnavSlot === "tools"
    ? channelsText.tools
    : activeMode === "directory"
      ? channelsText.directory
      : chatText.conversations;

  const renderSidebar = (onNavigate?: () => void) => {
    if (!channelID) return null;
    if (subnavSlot === "tools") {
      return (
        <ChannelToolsList
          channelID={channelID}
          online={Boolean(channel?.online && toolsQuery.data?.online !== false)}
          tools={toolsQuery.data?.items}
          toolsError={toolsQuery.data?.toolsError}
          isPending={toolsQuery.isPending}
          error={toolsQuery.error}
          onRetry={() => void toolsQuery.refetch()}
          selectedTool={typeof search.tool === "string" ? search.tool : undefined}
          onNavigate={onNavigate}
        />
      );
    }
    if (view.surface !== "builtin") return null;
    const hasSessionsMode = view.modes.includes("sessions");
    const hasDirectoryMode = view.modes.includes("directory");
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        {view.showSwitcher && (
          <ChannelNavSwitcher
            channelID={channelID}
            modes={view.modes}
            activeMode={activeMode}
            lastHrefs={lastModeHrefRef.current.get(channelID)}
          />
        )}
        {hasSessionsMode && (
          <div className={cn("min-h-0 flex-1 flex-col", activeMode === "sessions" ? "flex" : "hidden")}>
            <SessionSidebar
              key={channelID}
              channelID={channelID}
              channel={channel}
              selectedSessionID={sessionID}
              filterValues={activeFilters.values}
              filterLabels={activeFilters.labels}
              onFilterChange={applySessionFilter}
              quickKeyword={activeFilters.keyword}
              onQuickKeywordChange={setQuickKeyword}
              onNavigate={onNavigate}
              sessionMenuActions={isAdmin ? sessionMenuActions : undefined}
              onInvokeSessionAction={
                isAdmin
                  ? (actionKey, targetSessionID) => {
                      const matched = sessionMenuActions.find((item) => item.key === actionKey);
                      if (matched) {
                        invokePluginAction(matched, { channelID, sessionID: targetSessionID });
                      }
                    }
                  : undefined
              }
            />
          </div>
        )}
        {hasDirectoryMode && activeMode === "directory" && (
          <DirectoryList
            key={`dir-${channelID}`}
            channelID={channelID}
            traits={traits}
            selectedContactID={search.contact}
            selectedGroupID={search.group}
            initialSection={search.dir}
            onNavigate={onNavigate}
          />
        )}
      </div>
    );
  };

  return (
    <ChannelWorkspaceContext.Provider value={controller}>
      <div className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
        {showSidebar && dockedOpen && !drawerOpen && (
          <aside
            aria-label={sidebarAriaLabel}
            className="hidden w-[240px] shrink-0 flex-col border-r bg-sidebar text-sidebar-foreground subnav:flex wide:w-[240px]"
          >
            {renderSidebar()}
          </aside>
        )}
        {showSidebar && drawerOpen && (
          <>
            <div
              aria-hidden
              onClick={() => setDrawerOpen(false)}
              className="absolute inset-0 z-30 bg-scrim subnav:hidden"
            />
            <aside
              ref={drawerRef}
              role="dialog"
              aria-label={sidebarAriaLabel}
              className="absolute inset-y-0 left-0 z-40 flex w-[240px] max-w-[85%] flex-col border-r bg-sidebar text-sidebar-foreground shadow-peek subnav:hidden"
            >
              {renderSidebar(() => setDrawerOpen(false))}
            </aside>
          </>
        )}
        <div className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-auto overscroll-contain">
          <Outlet />
        </div>
        {showAsideDrawer && selectedAsidePanel && asideTarget && (
          <>
            <div
              aria-hidden
              onClick={() => setAsideOpen(false)}
              className="absolute inset-0 z-30 bg-scrim subnav:hidden"
            />
            <aside
              aria-label={pt("PluginPanels")}
              data-channel-aside="true"
              className="absolute inset-y-0 right-0 z-40 flex w-[320px] max-w-[90vw] shrink-0 flex-col border-l bg-background shadow-peek subnav:static subnav:z-auto subnav:shadow-none"
            >
              <div className="flex h-10 shrink-0 items-center justify-between gap-1 border-b px-2">
                {asidePanels.length > 1 ? (
                  <div
                    role="tablist"
                    aria-label={pt("PluginPanels")}
                    className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto"
                  >
                    {asidePanels.map((item) => {
                      const active = item.key === selectedAsidePanel.key;
                      return (
                        <button
                          key={item.key}
                          type="button"
                          role="tab"
                          aria-selected={active}
                          onClick={() => setSelectedAsideKeyState(item.key)}
                          className={cn(
                            "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-control px-2 text-xs font-medium whitespace-nowrap transition-colors",
                            active
                              ? "bg-selected text-foreground"
                              : "text-muted-foreground hover:bg-hover hover:text-foreground",
                          )}
                        >
                          <PluginIcon icon={item.panel.icon} className="size-3.5 shrink-0" />
                          <span className="max-w-28 truncate">{item.title}</span>
                        </button>
                      );
                    })}
                  </div>
                ) : (
                  <div className="flex min-w-0 flex-1 items-center gap-1.5 px-1 text-xs font-medium text-foreground">
                    <PluginIcon icon={selectedAsidePanel.panel.icon} className="size-3.5 shrink-0" />
                    <span className="truncate">{selectedAsidePanel.title}</span>
                  </div>
                )}
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={pt("PluginSettings")}
                  title={pt("PluginSettings")}
                  onClick={() =>
                    void navigate({
                      to: "/settings/plugins/installed/$name",
                      params: { name: selectedAsidePanel.pluginName },
                      search: { tab: "settings" },
                    })
                  }
                  className="shrink-0"
                >
                  <Settings className="size-3.5" aria-hidden />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={pt("CloseAside")}
                  title={pt("CloseAside")}
                  onClick={() => setAsideOpen(false)}
                  className="shrink-0"
                >
                  <X className="size-3.5" aria-hidden />
                </Button>
              </div>
              <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
                <SandboxedViewRuntime
                  target={asideTarget}
                  zone="aside"
                  ownPageIDs={selectedAsidePanel.ownPageIDs}
                  iframeTitle={formatMessage(pt("ViewTitle"), { name: selectedAsidePanel.title })}
                  hostLabel={selectedAsidePanel.title}
                  context={asideContext}
                  pinned={Boolean(selectedAsidePanel.panel.keepAlive)}
                  onInsertDraft={handleAsideInsertDraft}
                  onStateChange={handleAsideStateChange}
                  actionRef={asideActionRef}
                />
              </div>
            </aside>
          </>
        )}
      </div>
    </ChannelWorkspaceContext.Provider>
  );
}
