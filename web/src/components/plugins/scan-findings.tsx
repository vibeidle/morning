import {
  ChevronRight,
  Code2,
  EyeOff,
  FileWarning,
  Globe,
  Info,
  KeyRound,
  Shield,
  Terminal,
  type LucideIcon,
} from "lucide-react";
import { useMemo, useState } from "react";
import { localizeScanFindingMessage } from "@/components/plugins/plugin-ui-meta";
import { Badge } from "@/components/ui/display";
import { isWarningScanFinding } from "@/lib/plugin-helpers";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

export interface PluginScanFindingLocation {
  file: string;
  line?: number;
  snippet?: string;
}

export interface PluginScanFindingItem {
  severity: string;
  category?: string;
  file?: string;
  line?: number;
  snippet?: string;
  message: string;
  count?: number;
  target?: string;
  locations?: readonly PluginScanFindingLocation[];
}

const INITIAL_LOCATIONS_PER_GROUP = 6;
const EXTERNAL_NETWORK_PREFIX = "External network host referenced: ";

function isManifestDeclarationLocation(loc: PluginScanFindingLocation): boolean {
  const normalized = loc.file.trim().toLowerCase();
  const isManifest = normalized === "plugin.json" || normalized.endsWith(":plugin.json");
  return isManifest && (!loc.line || loc.line <= 0);
}

function categoryIconFor(category: string | undefined): LucideIcon {
  switch (category) {
    case "privileged_declaration":
    case "download_exec":
      return Terminal;
    case "credentials":
      return KeyRound;
    case "external_network":
      return Globe;
    case "dynamic_eval":
      return Code2;
    case "hidden_chars":
      return EyeOff;
    case "binary_file":
      return FileWarning;
    default:
      return Info;
  }
}

function extractExternalHost(finding: PluginScanFindingItem): string {
  if (finding.category === "external_network" && finding.target?.trim()) {
    return finding.target.trim();
  }
  if (finding.message.startsWith(EXTERNAL_NETWORK_PREFIX)) {
    return finding.message.slice(EXTERNAL_NETWORK_PREFIX.length).trim();
  }
  return "";
}

interface NormalizedFindingGroup {
  id: string;
  finding: PluginScanFindingItem;
  isWarn: boolean;
  Icon: LucideIcon;
  host: string;
  summaryText: string;
  codeLocations: PluginScanFindingLocation[];
  codeCount: number;
  displayCount: number;
}

function localizeFindingSummary(host: string, message: string, locale: string): string {
  if (!locale) return "";
  return host ? pt("ScanSummaryExternalDomain") : localizeScanFindingMessage(message);
}

export function PluginScanFindingsList({
  findings,
  onOpenSource,
  title,
  compact = false,
  className,
}: {
  findings?: readonly PluginScanFindingItem[];
  onOpenSource?: (file: string) => void;
  title?: string;
  compact?: boolean;
  className?: string;
}) {
  const locale = useLocale();
  const [locationsOpen, setLocationsOpen] = useState(false);
  const [expandedGroups, setExpandedGroups] = useState<Record<string, boolean>>({});

  const groups = useMemo<NormalizedFindingGroup[]>(() => {
    if (!Array.isArray(findings) || findings.length === 0) return [];
    const sorted = [...findings].sort(
      (a, b) => Number(isWarningScanFinding(b)) - Number(isWarningScanFinding(a)),
    );
    return sorted.map((finding, idx) => {
      const host = extractExternalHost(finding);
      const rawLocations: PluginScanFindingLocation[] =
        Array.isArray(finding.locations) && finding.locations.length > 0
          ? [...finding.locations]
          : finding.file
            ? [{ file: finding.file, line: finding.line, snippet: finding.snippet }]
            : [];
      const codeLocations = rawLocations.filter(
        (loc) => Boolean(loc.file) && !isManifestDeclarationLocation(loc),
      );
      const codeCount =
        codeLocations.length === 0 ? 0 : Math.max(finding.count ?? 0, codeLocations.length);
      const displayCount = Math.max(finding.count ?? 0, codeLocations.length);
      return {
        id: `${finding.category ?? "finding"}:${host || finding.file || ""}:${idx}`,
        finding,
        isWarn: isWarningScanFinding(finding),
        Icon: categoryIconFor(finding.category),
        host,
        summaryText: localizeFindingSummary(host, finding.message, locale),
        codeLocations,
        codeCount,
        displayCount,
      };
    });
  }, [findings, locale]);

  const warnCount = useMemo(() => groups.filter((g) => g.isWarn).length, [groups]);
  const groupsWithCode = useMemo(() => groups.filter((g) => g.codeLocations.length > 0), [groups]);
  const totalCodeLocations = useMemo(
    () => groupsWithCode.reduce((sum, g) => sum + g.codeCount, 0),
    [groupsWithCode],
  );

  const headingTitle = title ?? pt("ScanSectionTitle");

  return (
    <div
      role="group"
      aria-label={headingTitle}
      className={cn("overflow-hidden rounded-card border border-border bg-card", className)}
    >
      <div
        className={cn(
          "flex items-center gap-2 text-sm",
          compact ? "min-h-8 px-3 py-1.5 text-xs" : "min-h-[38px] px-3 py-2 text-[13px]",
        )}
      >
        <Shield className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1 font-semibold text-foreground">{headingTitle}</span>
        {findings === undefined ? (
          <span className="shrink-0 text-xs text-muted-foreground">{pt("IntroTechScanUnavailable")}</span>
        ) : groups.length === 0 ? (
          <span className="shrink-0 text-xs text-muted-foreground">{pt("IntroTechScanClean")}</span>
        ) : warnCount > 0 ? (
          <Badge
            tone="warning"
            className="shrink-0 rounded-[4px] border-0 px-1.5 py-0 text-[11px] font-medium"
          >
            {formatMessage(pt("ScanWarnCountBadge"), { count: warnCount })}
          </Badge>
        ) : (
          <span className="shrink-0 text-xs text-muted-foreground">{pt("ScanNoWarningsNote")}</span>
        )}
      </div>

      {groups.length > 0 && (
        <ul className={cn("grid", compact ? "pb-1.5" : "pb-2")}>
          {groups.map((group) => (
            <li
              key={group.id}
              className={cn(
                "flex items-start gap-2",
                compact ? "px-3 py-1 text-xs" : "px-3 py-1.5 text-[13px]",
              )}
            >
              <group.Icon
                className="mt-0.5 size-3.5 shrink-0 text-muted-foreground"
                aria-hidden
              />
              <span className="min-w-0 flex-1 leading-relaxed text-foreground wrap-anywhere">
                <span>{group.summaryText}</span>
                {group.host && (
                  <span className="font-mono text-xs text-foreground">{group.host}</span>
                )}
                {group.displayCount > 1 && (
                  <span className="text-muted-foreground">
                    {formatMessage(pt("ScanCountSuffix"), { count: group.displayCount })}
                  </span>
                )}
              </span>
              {group.isWarn && (
                <Badge
                  tone="warning"
                  className="mt-0.5 shrink-0 rounded-[4px] border-0 px-1.5 py-0 text-[11px] font-medium"
                >
                  {pt("ScanWarnBadge")}
                </Badge>
              )}
            </li>
          ))}
        </ul>
      )}

      {totalCodeLocations > 0 && (
        <div className="border-t border-border-subtle">
          <button
            type="button"
            aria-expanded={locationsOpen}
            onClick={() => setLocationsOpen((open) => !open)}
            className="flex min-h-9 w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ChevronRight
              className={cn("size-3.5 shrink-0 transition-transform", locationsOpen && "rotate-90")}
              aria-hidden
            />
            <span>{formatMessage(pt("ScanViewCodeLocations"), { count: totalCodeLocations })}</span>
          </button>

          {locationsOpen && (
            <div className="grid grid-cols-1 gap-3 px-3 pt-1 pb-3 pl-8">
              {groupsWithCode.map((group) => {
                const expanded = Boolean(expandedGroups[group.id]);
                const visibleLocations = expanded
                  ? group.codeLocations
                  : group.codeLocations.slice(0, INITIAL_LOCATIONS_PER_GROUP);
                const hiddenCount = group.codeLocations.length - visibleLocations.length;
                const truncatedByBackend =
                  hiddenCount === 0 && group.codeCount > group.codeLocations.length;

                return (
                  <div key={`locs:${group.id}`} className="grid min-w-0 gap-1">
                    <div className="text-xs font-medium text-foreground wrap-anywhere">
                      <span>{group.summaryText}</span>
                      {group.host && <span className="font-mono text-[11.5px]">{group.host}</span>}
                    </div>
                    <div className="grid min-w-0 gap-0.5">
                      {visibleLocations.map((loc, locIdx) => {
                        const at = loc.line && loc.line > 0 ? `${loc.file}:${loc.line}` : loc.file;
                        if (onOpenSource) {
                          return (
                            <button
                              key={`${at}:${locIdx}`}
                              type="button"
                              aria-label={formatMessage(pt("ScanViewSourceAt"), { location: at })}
                              title={pt("ViewSource")}
                              onClick={() => onOpenSource(loc.file)}
                              className="-ml-1.5 grid w-full min-w-0 gap-0.5 rounded-[4px] px-1.5 py-1 text-left font-mono text-[11.5px] leading-snug text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                            >
                              <span className="wrap-anywhere">{at}</span>
                              {loc.snippet && (
                                <span className="truncate text-muted-foreground">{loc.snippet}</span>
                              )}
                            </button>
                          );
                        }
                        return (
                          <div
                            key={`${at}:${locIdx}`}
                            className="grid min-w-0 gap-0.5 py-0.5 font-mono text-[11.5px] leading-snug text-foreground"
                          >
                            <span className="wrap-anywhere">{at}</span>
                            {loc.snippet && (
                              <span className="truncate text-muted-foreground">{loc.snippet}</span>
                            )}
                          </div>
                        );
                      })}
                    </div>
                    {hiddenCount > 0 && (
                      <button
                        type="button"
                        onClick={() =>
                          setExpandedGroups((prev) => ({ ...prev, [group.id]: true }))
                        }
                        className="justify-self-start py-0.5 text-xs font-medium text-foreground underline decoration-input underline-offset-3 hover:decoration-current outline-none focus-visible:ring-2 focus-visible:ring-ring rounded"
                      >
                        {formatMessage(pt("ScanShowMoreLocations"), { count: hiddenCount })}
                      </button>
                    )}
                    {truncatedByBackend && (
                      <span className="text-[11px] text-muted-foreground">
                        {formatMessage(pt("ScanTruncatedLocationsHint"), {
                          shown: group.codeLocations.length,
                          total: group.codeCount,
                        })}
                      </span>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
