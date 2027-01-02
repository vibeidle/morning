import { useQuery } from "@tanstack/react-query";
import { Link, Outlet, useLocation, useNavigate } from "@tanstack/react-router";
import { Bell, Boxes, Cable, ChevronRight, Globe, HardDrive, Info, Puzzle, SlidersHorizontal, Wrench, type LucideIcon } from "lucide-react";
import { useCallback, useContext, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { RegisterSubnavToggleContext, LibraryCrumbsContext, type BreadcrumbSegment } from "@/components/layout/page";
import { settingsLeaf, settingsLinks, type SettingsLeaf } from "@/components/settings/settings-context";
import { useSession } from "@/lib/auth";
import { computePluginAttention } from "@/lib/plugin-helpers";
import { pluginListQuery } from "@/lib/plugins";
import { isPrimaryModifier } from "@/lib/platform";
import { pendingAttentionDevicesCount, remotesListQuery } from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/library";

const dockedQuery = "(min-width: 960px)";
const sidebarStorageKey = "morning-settings-sidebar-open";
const isDocked = () => window.matchMedia?.(dockedQuery).matches ?? true;

function subscribeDocked(update: () => void) {
  const media = window.matchMedia?.(dockedQuery);
  media?.addEventListener("change", update);
  return () => media?.removeEventListener("change", update);
}

function readDockedOpen() {
  try { return localStorage.getItem(sidebarStorageKey) !== "false"; } catch { return true; }
}

const labels: Record<SettingsLeaf, () => string> = {
  general: () => shellText("ShellGeneral"),
  alerts: () => shellText("ShellAlerts"),
  notifications: () => shellText("ShellNotifications"),
  gateway: () => shellText("ShellGateway"),
  apikeys: () => shellText("ShellAPIKeys"),
  remotes: () => shellText("ShellRemotes"),
  webhooks: () => shellText("ShellWebhooks"),
  channels: () => shellText("ShellChannels"),
  storage: () => shellText("ShellStorage"),
  models: () => shellText("ShellModels"),
  tools: () => shellText("ShellTools"),
  mcp: () => shellText("ShellMCPServers"),
  skills: () => shellText("ShellSkills"),
  "plugins-installed": () => pt("NavInstalled"),
  "plugins-discover": () => pt("NavDiscover"),
  "plugins-settings": () => pt("NavGlobalSettings"),
  about: () => shellText("ShellAbout"),
};

type Group = { id: string; label: () => string; icon: LucideIcon; children: [SettingsLeaf, ...SettingsLeaf[]] };
type Entry = Group | { leaf: SettingsLeaf; icon: LucideIcon };
const entries: Entry[] = [
  { leaf: "general", icon: SlidersHorizontal },
  { id: "alerts-notifications", label: () => shellText("ShellAlertsNotifications"), icon: Bell, children: ["alerts", "notifications"] },
  { id: "network", label: () => shellText("ShellNetwork"), icon: Globe, children: ["gateway", "apikeys", "remotes", "webhooks"] },
  { leaf: "channels", icon: Cable },
  { leaf: "storage", icon: HardDrive },
  { leaf: "models", icon: Boxes },
  { id: "tools-skills", label: () => shellText("ShellToolsSkills"), icon: Wrench, children: ["tools", "mcp", "skills"] },
  { id: "plugins", label: () => pt("Title"), icon: Puzzle, children: ["plugins-installed", "plugins-discover", "plugins-settings"] },
  { leaf: "about", icon: Info },
];

function navClass(active: boolean) {
  return cn(
    "flex h-7 items-center gap-2 rounded-control px-2 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
    active ? "sidebar-active font-medium text-foreground" : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
  );
}

/** SettingsShell leaves the scoped API-key Channels page outside the administrator library. */
export function SettingsShell() {
  const { isAdmin } = useSession();
  return isAdmin ? <AdminSettingsShell /> : <Outlet />;
}

function AdminSettingsShell() {
  useLocale();
  const { pathname } = useLocation();
  const leaf = settingsLeaf(pathname);
  const group = entries.find((entry): entry is Group => "children" in entry && !!leaf && entry.children.includes(leaf));
  const navigate = useNavigate();
  const registerSubnav = useContext(RegisterSubnavToggleContext);
  const docked = useSyncExternalStore(subscribeDocked, isDocked);
  const [dockedOpen, setDockedOpen] = useState(readDockedOpen);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [openGroup, setOpenGroup] = useState(group?.id);
  const [lastChild, setLastChild] = useState<Record<string, SettingsLeaf>>({});
  const remotesQuery = useQuery({ ...remotesListQuery(), retry: false });
  const pendingRemotes = pendingAttentionDevicesCount(remotesQuery.data?.items);

  const pluginCatalog = useQuery({ ...pluginListQuery(true), retry: false });
  const pluginAttentionCount = useMemo(
    () => (pluginCatalog.data ?? []).filter((pkg) => computePluginAttention(pkg).length > 0).length,
    [pluginCatalog.data],
  );

  useEffect(() => {
    if (!group || !leaf) return;
    setOpenGroup(group.id);
    setLastChild(last => ({ ...last, [group.id]: leaf }));
  }, [group, leaf, pathname]);

  const closeDrawer = useCallback(() => setDrawerOpen(false), []);
  useEffect(() => { if (docked) closeDrawer(); }, [docked, closeDrawer]);
  useEffect(() => {
    if (!drawerOpen) return;
    const escape = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.defaultPrevented && !event.isComposing && !document.querySelector('[role="dialog"], [role="alertdialog"], [data-state="open"][role="menu"]')) closeDrawer();
    };
    window.addEventListener("keydown", escape);
    return () => window.removeEventListener("keydown", escape);
  }, [drawerOpen, closeDrawer]);

  const toggle = useCallback(() => {
    if (!docked) { setDrawerOpen(open => !open); return; }
    setDockedOpen(current => {
      const next = !current;
      try { localStorage.setItem(sidebarStorageKey, String(next)); } catch { return next; }
      return next;
    });
  }, [docked]);

  useEffect(() => {
    const onShortcut = (event: KeyboardEvent) => {
      if (!isPrimaryModifier(event) || !event.shiftKey || event.altKey || event.isComposing) return;
      if (event.code !== "Backslash" && event.key !== "\\" && event.key !== "|") return;
      event.preventDefault();
      toggle();
    };
    window.addEventListener("keydown", onShortcut);
    return () => window.removeEventListener("keydown", onShortcut);
  }, [toggle]);
  const open = docked ? dockedOpen : drawerOpen;
  const subnav = useMemo(() => ({ label: () => shellText("ShellToggleSettings"), open, toggle, closeDrawer }), [open, toggle, closeDrawer]);
  useEffect(() => {
    registerSubnav(subnav);
    return () => registerSubnav(undefined);
  }, [registerSubnav, subnav]);

  const settings = shellText("ShellSettings");
  const crumbs: BreadcrumbSegment[] = [{ label: settings, link: settingsLinks.general }];
  if (group) crumbs.push({ label: group.label(), link: settingsLinks[group.children[0]] });

  const leafLink = (id: SettingsLeaf, Icon?: LucideIcon) => {
    const showPluginBadge = id === "plugins-installed" && pluginAttentionCount > 0;
    const showRemotesBadge = id === "remotes" && pendingRemotes > 0;
    return (
      <Link key={id} {...settingsLinks[id]} onClick={closeDrawer} activeOptions={{ exact: true }}
        aria-current={leaf === id ? "page" : undefined} className={navClass(leaf === id)}>
        {Icon && (
          <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
            <Icon aria-hidden className="size-3.5 shrink-0" />
          </span>
        )}
        <span className="min-w-0 flex-1 truncate">{labels[id]()}</span>
        {showRemotesBadge && (
          <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-warning-soft px-1 text-[11px] font-medium text-warning tabular">
            {pendingRemotes}
          </span>
        )}
        {showPluginBadge && (
          <span
            title={formatMessage(pt("NavInstalledBadgeTitle"), { count: pluginAttentionCount })}
            className="inline-flex h-[18px] min-w-[18px] items-center justify-center rounded-pill bg-warning-soft px-1 text-[11px] font-medium tabular text-warning whitespace-nowrap"
          >
            {pluginAttentionCount}
          </span>
        )}
      </Link>
    );
  };

  return (
    <LibraryCrumbsContext.Provider value={crumbs}>
      <div className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
        {drawerOpen && !docked && <div aria-hidden onClick={closeDrawer} className="absolute inset-0 z-30 bg-scrim" />}
        {open && (
          <aside aria-label={settings} className={cn("flex w-subnav max-w-[85%] shrink-0 flex-col border-r border-border-subtle bg-sidebar text-sidebar-foreground", !docked && "absolute inset-y-0 left-0 z-30 shadow-peek")}>
            <nav aria-label={settings} className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-2 pt-3 pb-6">
              <div className="grid gap-0.5">
                {entries.map(entry => {
                  if ("leaf" in entry) return leafLink(entry.leaf, entry.icon);
                  const expanded = openGroup === entry.id;
                  const groupBadge = entry.id === "network" ? pendingRemotes : entry.id === "plugins" ? pluginAttentionCount : 0;
                  const showGroupBadge = !expanded && groupBadge > 0;
                  return (
                    <div key={entry.id}>
                      <button type="button" aria-expanded={expanded} className={cn(navClass(!expanded && group === entry), expanded && group === entry && "text-foreground font-medium hover:bg-hover", "w-full text-left")} onClick={() => {
                        setOpenGroup(expanded ? undefined : entry.id);
                        if (!expanded) void navigate(settingsLinks[lastChild[entry.id] ?? entry.children[0]]);
                      }}>
                        <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                          <entry.icon aria-hidden className="size-3.5 shrink-0" />
                        </span>
                        <span className="min-w-0 flex-1 truncate">{entry.label()}</span>
                        {showGroupBadge && (
                          <span
                            title={entry.id === "plugins" ? formatMessage(pt("NavInstalledBadgeTitle"), { count: groupBadge }) : undefined}
                            className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-warning-soft px-1 text-[11px] font-medium text-warning tabular"
                          >
                            {groupBadge}
                          </span>
                        )}
                        <ChevronRight aria-hidden className={cn("size-3.5 shrink-0 transition-transform", expanded && "rotate-90")} />
                      </button>
                      {expanded && <div className="mt-1 mb-1 ml-[15px] grid gap-0.5 border-l border-border-subtle pl-2">{entry.children.map(child => leafLink(child))}</div>}
                    </div>
                  );
                })}
              </div>
            </nav>
          </aside>
        )}
        <div className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-auto overscroll-contain"><Outlet /></div>
      </div>
    </LibraryCrumbsContext.Provider>
  );
}
