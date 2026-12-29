import {
  BookOpen,
  FilePenLine,
  Globe,
  History,
  MessageSquare,
  Radio,
  Send,
  Sparkles,
  Terminal,
  UserPen,
  Users,
  type LucideIcon,
} from "lucide-react";
import type { ReactNode } from "react";
import { PluginIcon, type PluginIconSpec } from "@/components/plugins/plugin-icon";
import {
  deterministicToneIndex,
  effectiveRiskLevel,
  formatRevisionLabel,
  sourceKindOf,
  trackInfoOf,
  type PluginAttentionItem,
  type PluginPackage,
  type PluginRiskLevel,
  type PluginSourceKind,
} from "@/lib/plugin-helpers";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

const OPTION_BG_VAR = [
  "var(--option-0-bg)",
  "var(--option-1-bg)",
  "var(--option-2-bg)",
  "var(--option-3-bg)",
  "var(--option-4-bg)",
  "var(--option-5-bg)",
  "var(--option-6-bg)",
  "var(--option-7-bg)",
  "var(--option-8-bg)",
  "var(--option-9-bg)",
] as const;

const OPTION_FG_VAR = [
  "var(--option-0-fg)",
  "var(--option-1-fg)",
  "var(--option-2-fg)",
  "var(--option-3-fg)",
  "var(--option-4-fg)",
  "var(--option-5-fg)",
  "var(--option-6-fg)",
  "var(--option-7-fg)",
  "var(--option-8-fg)",
  "var(--option-9-fg)",
] as const;

/** Square plugin icon tile tinted deterministically with Morning option-0..9 tokens (dark-mode aware). */
export function PluginIconTile({
  name,
  icon,
  size = "md",
  className,
}: {
  name: string;
  icon?: PluginIconSpec;
  size?: "sm" | "md" | "lg" | "xl";
  className?: string;
}) {
  const tone = deterministicToneIndex(name);
  const boxCls =
    size === "sm"
      ? "size-7 rounded-[7px]"
      : size === "md"
        ? "size-9 rounded-card"
        : size === "lg"
          ? "size-10 rounded-card"
          : "size-12 rounded-[10px]";
  const iconCls =
    size === "sm"
      ? "size-3.5"
      : size === "md"
        ? "size-5"
        : size === "lg"
          ? "size-[22px]"
          : "size-6";
  return (
    <span
      className={cn("inline-flex shrink-0 items-center justify-center", boxCls, className)}
      style={{ backgroundColor: OPTION_BG_VAR[tone], color: OPTION_FG_VAR[tone] }}
      aria-hidden="true"
    >
      <PluginIcon icon={icon} className={iconCls} />
    </span>
  );
}

/** Deterministic tinted initial avatar for plugin Bots. */
export function PluginBotAvatar({ name, className }: { name: string; className?: string }) {
  const tone = deterministicToneIndex(name);
  const initial = Array.from(name.trim())[0]?.toUpperCase() || "B";
  return (
    <span
      className={cn("inline-flex size-8 shrink-0 items-center justify-center rounded-full text-sm font-semibold select-none", className)}
      style={{ backgroundColor: OPTION_BG_VAR[tone], color: OPTION_FG_VAR[tone] }}
      aria-hidden="true"
    >
      {initial}
    </span>
  );
}

export function permissionMeta(key: string): {
  label: string;
  desc: string;
  Icon: LucideIcon;
  elevated: boolean;
} {
  switch (key) {
    case "library.read":
      return { label: pt("PermLibraryRead"), desc: pt("PermLibraryReadDesc"), Icon: BookOpen, elevated: false };
    case "library.write":
      return { label: pt("PermLibraryWrite"), desc: pt("PermLibraryWriteDesc"), Icon: FilePenLine, elevated: false };
    case "channels.read":
      return { label: pt("PermChannelsRead"), desc: pt("PermChannelsReadDesc"), Icon: MessageSquare, elevated: false };
    case "channels.write":
      return { label: pt("PermChannelsWrite"), desc: pt("PermChannelsWriteDesc"), Icon: Send, elevated: false };
    case "people.read":
      return { label: pt("PermPeopleRead"), desc: pt("PermPeopleReadDesc"), Icon: Users, elevated: false };
    case "people.write":
      return { label: pt("PermPeopleWrite"), desc: pt("PermPeopleWriteDesc"), Icon: UserPen, elevated: false };
    case "events.read":
      return { label: pt("PermEventsRead"), desc: pt("PermEventsReadDesc"), Icon: History, elevated: false };
    case "events.write":
      return { label: pt("PermEventsWrite"), desc: pt("PermEventsWriteDesc"), Icon: Radio, elevated: false };
    case "net":
      return { label: pt("PermNet"), desc: pt("PermNetDesc"), Icon: Globe, elevated: false };
    case "llm":
      return { label: pt("PermLlm"), desc: pt("PermLlmDesc"), Icon: Sparkles, elevated: false };
    case "exec":
      return { label: pt("PermExec"), desc: pt("PermExecDesc"), Icon: Terminal, elevated: true };
    default:
      return { label: key, desc: "", Icon: Terminal, elevated: false };
  }
}

const STATIC_SCAN_FINDING_KEYS: Record<string, Parameters<typeof pt>[0]> = {
  "Package requests local OS process execution (permission: exec)": "ScanFindingExec",
  "Package declares lifecycle hooks": "ScanFindingHooks",
  "Package replaces built-in host views": "ScanFindingReplaces",
  "Package declares backend capabilities or permissions": "ScanFindingBackend",
  "Package bundles agent skills": "ScanFindingSkills",
  "Package declares automated bots or rules": "ScanFindingAutomation",
  "Hidden zero-width, bidi override, or tag Unicode character detected": "ScanFindingHiddenChars",
  "Suspicious hidden instruction comment detected": "ScanFindingHiddenComment",
  "Environment variable or credential file access detected": "ScanFindingCredentials",
  "Download-and-execute shell pattern detected": "ScanFindingDownloadExec",
  "Dynamic code evaluation pattern detected": "ScanFindingDynamicEval",
  "Large embedded base64 payload detected": "ScanFindingLargeBase64",
  "Unreadable binary file included in package": "ScanFindingBinaryUnreadable",
  "Binary media or font asset included in package": "ScanFindingBinaryMedia",
};

const EXTERNAL_NETWORK_PREFIX = "External network host referenced: ";

/** Localizes deterministic static security scan finding messages from internal/plugin/scan. */
export function localizeScanFindingMessage(message: string): string {
  const key = STATIC_SCAN_FINDING_KEYS[message];
  if (key) return pt(key);
  if (message.startsWith(EXTERNAL_NETWORK_PREFIX)) {
    const host = message.slice(EXTERNAL_NETWORK_PREFIX.length).trim();
    if (host) return formatMessage(pt("ScanFindingExternalNetwork"), { host });
  }
  return message;
}

export function riskLabel(level: PluginRiskLevel): string {
  switch (level) {
    case "declarative":
      return pt("RiskDeclarative");
    case "sandboxed":
      return pt("RiskSandboxed");
    case "standard":
      return pt("RiskStandard");
    case "elevated":
      return pt("RiskElevated");
  }
}

export function riskHint(level: PluginRiskLevel): string {
  switch (level) {
    case "declarative":
      return pt("RiskHintDeclarative");
    case "sandboxed":
      return pt("RiskHintSandboxed");
    case "standard":
      return pt("RiskHintStandard");
    case "elevated":
      return pt("RiskHintElevated");
  }
}

export function hostPageLabel(target: string): string {
  if (target === "workspace") return pt("HostPageWorkspace");
  if (target === "entities") return pt("HostPageEntities");
  if (target.startsWith("channel:")) {
    return formatMessage(pt("HostPageChannel"), { channel: target.slice("channel:".length) });
  }
  return target;
}

export function slotLabel(slot: string): string {
  switch (slot) {
    case "channel.aside":
      return pt("SlotChannelAside");
    case "entity.detail":
      return pt("SlotEntityDetail");
    case "table.view":
      return pt("SlotTableView");
    case "dashboard.widget":
      return pt("SlotDashboardWidget");
    case "record.detail":
      return pt("SlotRecordDetail");
    case "channel.header":
      return pt("SlotChannelHeader");
    case "session.menu":
      return pt("SlotSessionMenu");
    case "message.menu":
      return pt("SlotMessageMenu");
    case "table.toolbar":
      return pt("SlotTableToolbar");
    case "row.menu":
      return pt("SlotRowMenu");
    case "record.header":
      return pt("SlotRecordHeader");
    default:
      return slot;
  }
}

export function hookPointLabel(point: string): string {
  switch (point) {
    case "agent.prepare":
      return pt("HookAgentPrepare");
    case "tool.before":
      return pt("HookToolBefore");
    case "tool.after":
      return pt("HookToolAfter");
    case "message.before_send":
      return pt("HookMessageBeforeSend");
    default:
      return point;
  }
}

export function sourceKindLabel(kind: PluginSourceKind): string {
  switch (kind) {
    case "https":
      return pt("OriginHttps");
    case "github":
      return pt("OriginGitHub");
    case "npm":
      return pt("OriginNpm");
    case "local":
      return pt("OriginLocal");
    case "dev":
      return pt("OriginDev");
    case "builtin":
      return pt("OriginBuiltin");
  }
}

export function sourceDisplayLabel(pkg: Pick<PluginPackage, "origin" | "builtin" | "source">): string {
  const kind = sourceKindOf(pkg);
  if (kind === "https" && /^http:\/\//i.test(pkg.source?.spec?.trim() ?? "")) {
    return "HTTP";
  }
  return sourceKindLabel(kind);
}

export function sourceAndTrackLabel(pkg: Pick<PluginPackage, "origin" | "builtin" | "source" | "update">): string {
  const base = sourceDisplayLabel(pkg);
  const track = trackInfoOf(pkg);
  if (track.mode === "pinned") return `${base} · ${pt("TrackPinned")}`;
  if (track.mode === "channel") return track.channel ? `${base} · ${track.channel}` : base;
  if (track.mode === "archive") return `${base} · ${pt("TrackArchive")}`;
  return base;
}

export function riskWhyText(pkg: Pick<PluginPackage, "riskLevel" | "permissions" | "ui" | "tools" | "hooks" | "loadError">): string {
  if (pkg.loadError) return "";
  const perms = pkg.permissions ?? [];
  if (perms.includes("exec")) return pt("RiskWhyExec");
  const replaced = pkg.ui?.pages?.find((p) => Boolean(p.replaces))?.replaces;
  if (replaced) return formatMessage(pt("RiskWhyReplaces"), { target: hostPageLabel(replaced) });
  if (perms.length > 0) return formatMessage(pt("RiskWhyPermCount"), { count: perms.length });
  const level = effectiveRiskLevel(pkg);
  if (level === "elevated") return pt("RiskWhyExec");
  return "";
}

export function attentionDisplay(item: PluginAttentionItem): { text: string; action: string } {
  switch (item.kind) {
    case "load":
      return { text: pt("StatusLoadFailed"), action: pt("ViewError") };
    case "approve":
      return { text: pt("StatusPendingApproval"), action: pt("ApproveAndEnable") };
    case "dev":
      return { text: pt("StatusLoadFailed"), action: pt("ViewError") };
    case "config":
      return { text: pt("StatusMissingConfig"), action: pt("GoToFill") };
    case "update": {
      const displayVersion = formatRevisionLabel(item.updateVersion);
      return item.updateRequiresApproval
        ? {
            text: formatMessage(pt("StatusUpdatePendingApproval"), { version: displayVersion }).trim(),
            action: pt("ReviewAndUpdate"),
          }
        : {
            text: formatMessage(pt("StatusUpdateAvailable"), { version: displayVersion }).trim(),
            action: pt("Update"),
          };
    }
    case "mount":
      return {
        text: formatMessage(pt("StatusPendingMounts"), { count: item.unmountedCount ?? 1 }),
        action: pt("GoToConfirm"),
      };
    case "suspended":
      return {
        text: formatMessage(pt("StatusSuspendedRules"), { count: item.suspendedCount ?? 1 }),
        action: pt("ViewDetails"),
      };
  }
}

export function SegmentedControl<T extends string>({
  ariaLabel,
  value,
  onChange,
  options,
  className,
}: {
  ariaLabel: string;
  value: T;
  onChange: (next: T) => void;
  options: readonly { value: T; label: ReactNode; dot?: "danger" | "success" | "warning" }[];
  className?: string;
}) {
  return (
    <div
      role="group"
      aria-label={ariaLabel}
      className={cn(
        "inline-flex max-w-full items-center gap-0.5 overflow-x-auto rounded-lg bg-[var(--seg-track)] p-0.5",
        className,
      )}
    >
      {options.map((opt) => {
        const active = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            aria-pressed={active}
            onClick={() => onChange(opt.value)}
            className={cn(
              "inline-flex h-6 items-center gap-1.5 rounded-[6px] px-2.5 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
              active
                ? "bg-background font-medium text-foreground shadow-xs dark:bg-active"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            <span>{opt.label}</span>
            {opt.dot && (
              <span
                className={cn(
                  "size-1.5 rounded-full",
                  opt.dot === "danger"
                    ? "bg-destructive"
                    : opt.dot === "success"
                      ? "bg-success"
                      : "bg-warning",
                )}
              />
            )}
          </button>
        );
      })}
    </div>
  );
}

export function FilterPill({
  active,
  onClick,
  children,
  count,
}: {
  active: boolean;
  onClick: () => void;
  children: ReactNode;
  count?: number;
}) {
  return (
    <button
      type="button"
      aria-pressed={active}
      onClick={onClick}
      className={cn(
        "inline-flex h-7 items-center gap-1.5 rounded-control px-2.5 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
        active
          ? "bg-primary-soft font-medium text-foreground"
          : "text-muted-foreground hover:bg-hover hover:text-foreground",
      )}
    >
      <span>{children}</span>
      {count !== undefined && <span className="tabular opacity-75">{count}</span>}
    </button>
  );
}
