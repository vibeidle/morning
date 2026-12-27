import { Cable } from "lucide-react";
import { BRAND_MARK_GEOMETRY, type BrandMarkKey } from "@/components/brand-marks";
import {
  extractValidLucideIconName,
  parseSafeSvgIcon,
  useDynamicLucideIcon,
} from "@/components/plugins/plugin-icon";
import type { Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";

export type ChannelIconSpec = Schemas["http.ChannelIconResp"];

export const CHANNEL_ICON_KEYS = [
  "morning",
  "night",
  "feishu",
  "dingtalk",
  "slack",
  "telegram",
  "claude-code",
  "codex",
  "opencode",
  "pi",
  "cursor",
  "gemini-cli",
  "copilot",
  "windsurf",
  "cline",
  "aider",
  "qwen-code",
  "trae",
  "kiro",
  "amp",
  "goose",
  "antigravity",
  "openclaw",
  "discord",
  "whatsapp",
  "qq",
  "imessage",
  "signal",
  "line",
  "teams",
  "mattermost",
  "matrix",
  "messenger",
  "instagram",
  "x",
  "zulip",
  "email",
] as const;

export type ChannelIconKey = (typeof CHANNEL_ICON_KEYS)[number];

const CHANNEL_ICON_ALIASES: Readonly<Record<string, ChannelIconKey>> = {
  "morning-cli": "morning",
  "lark": "feishu",
  "tg": "telegram",
  "claude": "claude-code",
  "agy": "antigravity",
  "gemini": "gemini-cli",
  "github-copilot": "copilot",
  "codeium": "windsurf",
  "roo-code": "cline",
  "messages": "imessage",
  "microsoft-teams": "teams",
  "element": "matrix",
  "facebook-messenger": "messenger",
  "ig": "instagram",
  "twitter": "x",
  "mail": "email",
};

const CHANNEL_TO_BRAND_MARK: Readonly<Record<ChannelIconKey, BrandMarkKey>> = {
  morning: "morning",
  night: "night",
  feishu: "feishu",
  dingtalk: "dingtalk",
  slack: "slack",
  telegram: "telegram",
  "claude-code": "anthropic",
  codex: "openai",
  opencode: "opencode",
  pi: "pi",
  cursor: "cursor",
  "gemini-cli": "google",
  copilot: "copilot",
  windsurf: "windsurf",
  cline: "cline",
  aider: "aider",
  "qwen-code": "alibaba",
  trae: "trae",
  kiro: "kiro",
  amp: "amp",
  goose: "goose",
  antigravity: "antigravity",
  openclaw: "openclaw",
  discord: "discord",
  whatsapp: "whatsapp",
  qq: "qq",
  imessage: "imessage",
  signal: "signal",
  line: "line",
  teams: "teams",
  mattermost: "mattermost",
  matrix: "matrix",
  messenger: "messenger",
  instagram: "instagram",
  x: "x",
  zulip: "zulip",
  email: "email",
};

const CHANNEL_TINT_CLASSES: Readonly<Record<ChannelIconKey, string>> = {
  morning: "text-[#f97316] dark:text-[#ff9e38]",
  night: "text-[#4f46e5] dark:text-[#a5b8ff]",
  feishu: "text-[#285dd9] dark:text-[#86aaff]",
  dingtalk: "text-[#006edb] dark:text-[#66b2ff]",
  slack: "text-[#4a154b] dark:text-[#d48fd6]",
  telegram: "text-[#087cae] dark:text-[#5bc0eb]",
  "claude-code": "text-[#b74f2d] dark:text-[#f79b78]",
  codex: "text-[#087b61] dark:text-[#34d399]",
  opencode: "text-[#4858cf] dark:text-[#9eacff]",
  pi: "text-[#7444cd] dark:text-[#bfa7ff]",
  cursor: "text-[#25282e] dark:text-[#e2e5ec]",
  "gemini-cli": "text-[#3162cb] dark:text-[#91baff]",
  copilot: "text-[#252a33] dark:text-[#e1e6ee]",
  windsurf: "text-[#086965] dark:text-[#60ddd2]",
  cline: "text-[#2e425e] dark:text-[#c2d7f4]",
  aider: "text-[#216c45] dark:text-[#8ce6a8]",
  "qwen-code": "text-[#5b41d3] dark:text-[#aea0ff]",
  trae: "text-[#00734a] dark:text-[#51e19f]",
  kiro: "text-[#7140c6] dark:text-[#bfa0ff]",
  amp: "text-[#c03f18] dark:text-[#ff976a]",
  goose: "text-[#235b87] dark:text-[#8acbfc]",
  antigravity: "text-[#2859bd] dark:text-[#84b6ff]",
  openclaw: "text-[#cb353a] dark:text-[#ff8286]",
  discord: "text-[#4854d8] dark:text-[#9ca7ff]",
  whatsapp: "text-[#078048] dark:text-[#52db89]",
  qq: "text-[#0075ab] dark:text-[#60caff]",
  imessage: "text-[#167a36] dark:text-[#60df7d]",
  signal: "text-[#2862d7] dark:text-[#82abff]",
  line: "text-[#007e31] dark:text-[#43de79]",
  teams: "text-[#504baf] dark:text-[#aaa8ff]",
  mattermost: "text-[#165397] dark:text-[#80baff]",
  matrix: "text-[#1e293b] dark:text-[#e2e8f0]",
  messenger: "text-[#006adb] dark:text-[#74baff]",
  instagram: "text-[#be2566] dark:text-[#ff83bc]",
  x: "text-[#171717] dark:text-[#e5e7eb]",
  zulip: "text-[#00718b] dark:text-[#62d7e9]",
  email: "text-[#475569] dark:text-[#b5c5d9]",
};

type ChannelIconProps = {
  type?: string;
  icon?: ChannelIconSpec | string | null;
  size?: number;
  tone?: "mono" | "tinted";
  className?: string;
};

/** Resolves a raw channel type or known alias to its canonical icon key. */
export function resolveChannelIconKey(type?: string | null): ChannelIconKey | null {
  const raw = (type ?? "").trim().toLowerCase();
  if (!raw) return null;
  if (Object.hasOwn(CHANNEL_TO_BRAND_MARK, raw)) return raw as ChannelIconKey;
  if (Object.hasOwn(CHANNEL_ICON_ALIASES, raw)) return CHANNEL_ICON_ALIASES[raw];
  return null;
}

/**
 * ChannelIcon renders a Channel's icon in strict priority order:
 * 1) Channel-declared valid icon (Lucide icon name or sanitized single-path SVG with currentColor)
 * 2) Built-in BRAND_MARK_GEOMETRY[type] registry
 * 3) Default Lucide Cable fallback
 */
export function ChannelIcon({ type, icon, size = 16, tone = "mono", className }: ChannelIconProps) {
  const lucideName = extractValidLucideIconName(icon);
  const resolvedLucide = useDynamicLucideIcon(lucideName);
  const customSvg = typeof icon === "object" ? parseSafeSvgIcon(icon) : null;
  const key = resolveChannelIconKey(type);
  const tint = tone === "tinted" ? (key ? CHANNEL_TINT_CLASSES[key] : "text-muted-foreground") : undefined;
  const boxStyle = { width: size, height: size };
  const svgSize = Math.round(size * 0.9);

  const renderGlyph = () => {
    if (lucideName && resolvedLucide) {
      const CustomLucide = resolvedLucide;
      return (
        <CustomLucide
          data-channel-custom-icon={lucideName}
          style={{ width: size, height: size }}
          aria-hidden="true"
          focusable="false"
        />
      );
    }
    if (customSvg) {
      return (
        <svg
          data-channel-custom-icon="svg"
          viewBox={customSvg.viewBox}
          width={svgSize}
          height={svgSize}
          fill={customSvg.isFill ? "currentColor" : "none"}
          stroke={customSvg.isFill ? "none" : "currentColor"}
          strokeWidth={customSvg.isFill ? undefined : 2}
          strokeLinecap={customSvg.isFill ? undefined : "round"}
          strokeLinejoin={customSvg.isFill ? undefined : "round"}
          aria-hidden="true"
          focusable="false"
        >
          <path d={customSvg.path} />
        </svg>
      );
    }
    if (!key) {
      return <Cable data-channel-fallback="default" style={{ width: size, height: size }} aria-hidden="true" focusable="false" />;
    }
    const mark = BRAND_MARK_GEOMETRY[CHANNEL_TO_BRAND_MARK[key]];
    const content = mark.paths.map((d, idx) => <path key={idx} d={d} />);
    return (
      <svg
        data-channel-icon={key}
        viewBox="0 0 24 24"
        width={svgSize}
        height={svgSize}
        fill="currentColor"
        fillRule="evenodd"
        aria-hidden="true"
        focusable="false"
      >
        {"transform" in mark && mark.transform ? <g transform={mark.transform}>{content}</g> : content}
      </svg>
    );
  };

  return (
    <span className={cn("inline-flex shrink-0 items-center justify-center", tint, className)} style={boxStyle} aria-hidden="true">
      {renderGlyph()}
    </span>
  );
}
