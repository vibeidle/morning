import { useLocation, useNavigate, type LinkProps } from "@tanstack/react-router";
import { createContext, useCallback, useContext, useEffect, useRef } from "react";

export type SettingsSection = "general" | "alerts" | "notifications" | "network" | "storage" | "channels" | "models" | "tools-skills" | "plugins" | "about";
export type NetworkLeaf = "gateway" | "apikeys" | "remotes" | "webhooks";
export type ToolsSkillsLeaf = "tools" | "mcp" | "skills";
export type PluginsLeaf = "plugins-installed" | "plugins-discover" | "plugins-settings";
type SettingsOptions = { networkLeaf?: NetworkLeaf; toolsSkillsLeaf?: ToolsSkillsLeaf; pluginsLeaf?: PluginsLeaf };

export type SettingsModalState = {
  open: boolean;
  section: SettingsSection;
  networkLeaf?: NetworkLeaf;
  toolsSkillsLeaf?: ToolsSkillsLeaf;
  pluginsLeaf?: PluginsLeaf;
};

export type SettingsModalController = {
  state: SettingsModalState;
  openSettings: (section?: SettingsSection, options?: SettingsOptions) => void;
};

const defaultController: SettingsModalController = {
  state: { open: false, section: "general" },
  openSettings: () => {},
};

export const SettingsModalContext = createContext<SettingsModalController>(defaultController);

export function useSettingsModal() {
  return useContext(SettingsModalContext);
}

export const settingsLinks = {
  general: { to: "/admin/system", search: {} },
  alerts: { to: "/admin/alerts" },
  notifications: { to: "/admin/notifications" },
  gateway: { to: "/admin/network" },
  apikeys: { to: "/admin/apikeys" },
  remotes: { to: "/admin/remotes" },
  webhooks: { to: "/webhooks" },
  storage: { to: "/admin/storage" },
  channels: { to: "/channels" },
  models: { to: "/ai/models" },
  tools: { to: "/ai/tools" },
  mcp: { to: "/ai/mcp" },
  skills: { to: "/ai/skills" },
  "plugins-installed": { to: "/settings/plugins" },
  "plugins-discover": { to: "/settings/plugins/discover" },
  "plugins-settings": { to: "/settings/plugins/settings" },
  about: { to: "/admin/about" },
} as const satisfies Record<string, LinkProps>;

export type SettingsLeaf = keyof typeof settingsLinks;

/** settingsLeaf matches management routes without classifying live Channel views or plugin views as Settings. */
export function settingsLeaf(pathname: string): SettingsLeaf | undefined {
  const path = pathname.replace(/\/$/, "");
  if (/^\/channels\/[^/]+\/info$/.test(path)) return "channels";
  if (path === "/ai/mcp" || /^\/ai\/mcp\/.+$/.test(path)) return "mcp";
  if (path === "/ai/models" || /^\/ai\/models\/.+$/.test(path)) return "models";
  if (path === "/ai/skills" || /^\/ai\/skills\/.+$/.test(path)) return "skills";
  if (path === "/ai/tools" || /^\/ai\/tools\/.+$/.test(path)) return "tools";
  if (path === "/webhooks" || /^\/webhooks\/.+$/.test(path)) return "webhooks";
  if (path === "/admin/storage" || /^\/admin\/storage\/.+$/.test(path)) return "storage";
  if (path === "/admin/apikeys" || /^\/admin\/apikeys\/.+$/.test(path)) return "apikeys";
  if (path === "/admin/remotes" || /^\/admin\/remotes\/.+$/.test(path)) return "remotes";
  if (path === "/settings/plugins/discover" || path === "/settings/plugins/review") return "plugins-discover";
  if (path === "/settings/plugins/settings") return "plugins-settings";
  if (path === "/settings/plugins" || /^\/settings\/plugins\/installed\/[^/]+$/.test(path) || path === "/plugins") {
    return "plugins-installed";
  }
  return (Object.keys(settingsLinks) as SettingsLeaf[]).find(leaf => settingsLinks[leaf].to === path);
}

export function settingsSection(leaf: SettingsLeaf): SettingsSection {
  switch (leaf) {
    case "gateway":
    case "apikeys":
    case "remotes":
    case "webhooks":
      return "network";
    case "tools":
    case "mcp":
    case "skills":
      return "tools-skills";
    case "plugins-installed":
    case "plugins-discover":
    case "plugins-settings":
      return "plugins";
    default:
      return leaf;
  }
}

/** useSettingsNavigation backs the existing settings controller with the current route and a return location. */
export function useSettingsNavigation(isAdmin: boolean, closeOverlays: () => void) {
  const location = useLocation();
  const navigate = useNavigate();
  const leaf = isAdmin ? settingsLeaf(location.pathname) : undefined;
  const returnToRef = useRef("/assistant");
  const lastSettingsRef = useRef<string>(settingsLinks.general.to);
  const lastNetwork = useRef<NetworkLeaf | undefined>(undefined);
  const lastToolsSkills = useRef<ToolsSkillsLeaf | undefined>(undefined);
  const lastPlugins = useRef<PluginsLeaf | undefined>(undefined);

  useEffect(() => {
    if (!leaf) return;
    lastSettingsRef.current = location.href;
    if (leaf === "tools" || leaf === "mcp" || leaf === "skills") lastToolsSkills.current = leaf;
    else if (leaf === "gateway" || leaf === "apikeys" || leaf === "remotes" || leaf === "webhooks") lastNetwork.current = leaf;
    else if (leaf === "plugins-installed" || leaf === "plugins-discover" || leaf === "plugins-settings") lastPlugins.current = leaf;
  }, [leaf, location.href]);

  const openSettings = useCallback((section: SettingsSection = "general", options?: SettingsOptions) => {
    if (!isAdmin) return;
    if (!leaf) returnToRef.current = location.href;
    closeOverlays();
    const target: SettingsLeaf = section === "network"
      ? (options?.networkLeaf ?? lastNetwork.current ?? "gateway")
      : section === "tools-skills"
        ? (options?.toolsSkillsLeaf ?? lastToolsSkills.current ?? "tools")
        : section === "plugins"
          ? (options?.pluginsLeaf ?? lastPlugins.current ?? "plugins-installed")
          : section;
    void navigate(settingsLinks[target]);
  }, [isAdmin, leaf, location.href, closeOverlays, navigate]);

  const toggleSettings = useCallback(() => {
    if (!isAdmin) return;
    closeOverlays();
    if (leaf) void navigate({ href: returnToRef.current });
    else {
      returnToRef.current = location.href;
      void navigate({ href: lastSettingsRef.current });
    }
  }, [isAdmin, leaf, location.href, closeOverlays, navigate]);

  const section = settingsSection(leaf ?? "general");
  const state: SettingsModalState = {
    open: !!leaf,
    section,
    networkLeaf: section === "network" ? leaf as NetworkLeaf : undefined,
    toolsSkillsLeaf: leaf === "tools" || leaf === "mcp" || leaf === "skills" ? leaf : undefined,
    pluginsLeaf: section === "plugins" ? leaf as PluginsLeaf : undefined,
  };
  return { controller: { state, openSettings }, toggleSettings };
}
