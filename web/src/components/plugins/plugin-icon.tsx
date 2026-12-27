import { useEffect, useState } from "react";
import {
  Activity,
  BarChart3,
  Bell,
  Bookmark,
  Bot,
  Calendar,
  CheckCircle2,
  Clock,
  Code,
  Compass,
  Cpu,
  Database,
  FileText,
  Filter,
  Folder,
  Globe,
  Inbox,
  Layers,
  LayoutDashboard,
  MessageSquare,
  MessagesSquare,
  Plug,
  Puzzle,
  Search,
  Settings,
  Shield,
  Sparkles,
  Tag,
  Terminal,
  Users,
  Wrench,
  Zap,
  type LucideIcon,
} from "lucide-react";
import type { Schemas } from "@/lib/api";

export type PluginIconSpec = Schemas["http.PluginIconResp"];

const SVG_PATH_RE = /^[MmLlHhVvCcSsQqTtAaZz0-9.,+\-\s]+$/;
const SVG_VIEWBOX_RE = /^-?\d+(?:\.\d+)?\s+-?\d+(?:\.\d+)?\s+\d+(?:\.\d+)?\s+\d+(?:\.\d+)?$/;
const LUCIDE_ICON_NAME_RE = /^[a-z0-9][a-z0-9-]{0,48}$/;
const MAX_SVG_PATH_LENGTH = 2048;

export const PLUGIN_LUCIDE_ICONS: Record<string, LucideIcon> = {
  activity: Activity,
  "bar-chart-3": BarChart3,
  bell: Bell,
  bookmark: Bookmark,
  bot: Bot,
  calendar: Calendar,
  "check-circle": CheckCircle2,
  clock: Clock,
  code: Code,
  compass: Compass,
  cpu: Cpu,
  database: Database,
  "file-text": FileText,
  filter: Filter,
  folder: Folder,
  globe: Globe,
  inbox: Inbox,
  layers: Layers,
  "layout-dashboard": LayoutDashboard,
  "message-square": MessageSquare,
  "messages-square": MessagesSquare,
  plug: Plug,
  puzzle: Puzzle,
  search: Search,
  settings: Settings,
  shield: Shield,
  sparkles: Sparkles,
  tag: Tag,
  terminal: Terminal,
  users: Users,
  wrench: Wrench,
  zap: Zap,
};

const resolvedLucideCache = new Map<string, LucideIcon | null>();
let catalogPromise: Promise<typeof import("./plugin-icon-catalog")> | null = null;

function loadIconCatalog() {
  if (!catalogPromise) {
    catalogPromise = import("./plugin-icon-catalog");
  }
  return catalogPromise;
}

export type SafeSvgIconSpec = {
  path: string;
  viewBox: string;
  isFill: boolean;
};

/** Validates a single-path SVG icon object and normalizes viewBox/mode, returning null when unsafe or malformed. */
export function parseSafeSvgIcon(
  icon?: { name?: string; path?: string; viewBox?: string; mode?: string } | null,
): SafeSvgIconSpec | null {
  if (!icon || icon.name) return null;
  if (
    typeof icon.path !== "string" ||
    icon.path.trim().length === 0 ||
    icon.path.length > MAX_SVG_PATH_LENGTH ||
    !SVG_PATH_RE.test(icon.path)
  ) {
    return null;
  }
  if (icon.viewBox && !SVG_VIEWBOX_RE.test(icon.viewBox)) {
    return null;
  }
  if (icon.mode && icon.mode !== "stroke" && icon.mode !== "fill") {
    return null;
  }
  return {
    path: icon.path,
    viewBox: icon.viewBox || "0 0 24 24",
    isFill: icon.mode === "fill",
  };
}

/** Extracts a valid kebab-case Lucide icon name from an icon spec, rejecting mixed name+path objects. */
export function extractValidLucideIconName(
  icon?: { name?: string; path?: string; viewBox?: string; mode?: string } | string | null,
): string | undefined {
  if (!icon) return undefined;
  if (typeof icon === "string") {
    return LUCIDE_ICON_NAME_RE.test(icon) ? icon : undefined;
  }
  if (!icon.name || icon.path || icon.viewBox || icon.mode) return undefined;
  return LUCIDE_ICON_NAME_RE.test(icon.name) ? icon.name : undefined;
}

export function useDynamicLucideIcon(name: string | undefined): LucideIcon | null {
  const validName = name && LUCIDE_ICON_NAME_RE.test(name) ? name : undefined;
  const syncIcon = validName
    ? (Object.hasOwn(PLUGIN_LUCIDE_ICONS, validName) ? PLUGIN_LUCIDE_ICONS[validName] : undefined)
      ?? (resolvedLucideCache.has(validName) ? resolvedLucideCache.get(validName) ?? null : undefined)
    : null;
  const [loaded, setLoaded] = useState<{ name: string; icon: LucideIcon | null } | null>(null);

  useEffect(() => {
    if (!validName || syncIcon !== undefined) return;
    let active = true;
    void loadIconCatalog()
      .then((mod) => {
        const resolved = mod.resolveLucideIconFromCatalog(validName);
        resolvedLucideCache.set(validName, resolved);
        if (active) setLoaded({ name: validName, icon: resolved });
      })
      .catch(() => {
        if (active) setLoaded({ name: validName, icon: null });
      });
    return () => {
      active = false;
    };
  }, [validName, syncIcon]);

  if (!validName) return null;
  if (syncIcon !== undefined) return syncIcon;
  if (loaded && loaded.name === validName) return loaded.icon;
  return null;
}

/**
 * PluginIcon renders any valid Lucide icon name (fast-path for common icons, lazy catalog lookup
 * for all other Lucide icons) or a strictly sanitized single-<path> SVG.
 * Unknown or invalid icon specs fall back to the generic Puzzle icon.
 */
export function PluginIcon({
  icon,
  className = "size-4 shrink-0",
}: {
  icon?: PluginIconSpec | string | null;
  className?: string;
}) {
  const iconName = typeof icon === "string" ? icon : icon?.name;
  const resolvedIcon = useDynamicLucideIcon(iconName);

  if (!icon) {
    return <Puzzle aria-hidden className={className} />;
  }
  if (typeof icon === "string") {
    const Icon = resolvedIcon ?? Puzzle;
    return <Icon aria-hidden className={className} />;
  }
  if (icon.name) {
    const Icon = resolvedIcon ?? Puzzle;
    return <Icon aria-hidden className={className} />;
  }
  const svgSpec = parseSafeSvgIcon(icon);
  if (svgSpec) {
    return (
      <svg
        aria-hidden
        viewBox={svgSpec.viewBox}
        fill={svgSpec.isFill ? "currentColor" : "none"}
        stroke={svgSpec.isFill ? "none" : "currentColor"}
        strokeWidth={svgSpec.isFill ? undefined : 2}
        strokeLinecap={svgSpec.isFill ? undefined : "round"}
        strokeLinejoin={svgSpec.isFill ? undefined : "round"}
        className={className}
      >
        <path d={svgSpec.path} />
      </svg>
    );
  }
  return <Puzzle aria-hidden className={className} />;
}
