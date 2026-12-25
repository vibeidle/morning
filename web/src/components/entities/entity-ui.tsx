import { Check, Copy, Info, X } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { optionClasses } from "@/components/table/editor-ui";
import type { Channel, DirectoryItem, EntityRelationItem, IdentityContentCoverage, IdentityDetail, IdentityDetailCoverage } from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { extractMatchProvenance, resolveLabelColorIndex, type RelationCategory } from "@/lib/entities";
import { cn } from "@/lib/utils";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

/** Unified colored tag pill shared across the sidebar rail, directory list, quick peek, and detail Hero. */
export function TagPill({
  label,
  onRemove,
  onClick,
  className,
}: {
  label: string;
  onRemove?: () => void;
  onClick?: () => void;
  className?: string;
}) {
  const colorClass = optionClasses[resolveLabelColorIndex(label)] ?? optionClasses[0];
  if (onClick && !onRemove) {
    return (
      <button
        type="button"
        onClick={onClick}
        className={cn(
          "inline-flex shrink-0 items-center whitespace-nowrap rounded-chip px-2 py-0.5 text-[11px] font-medium leading-tight transition-opacity hover:opacity-85",
          colorClass,
          className,
        )}
      >
        {label}
      </button>
    );
  }
  return (
    <span
      className={cn(
        "group/tag inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-chip px-2 py-0.5 text-[11px] font-medium leading-tight",
        colorClass,
        className,
      )}
    >
      <span>{label}</span>
      {onRemove && (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            onRemove();
          }}
          className="inline-flex size-3.5 items-center justify-center rounded-sm opacity-60 transition-opacity hover:opacity-100"
          aria-label={formatMessage(entitiesText.removeLabelAria, { label })}
        >
          <X className="size-2.5" aria-hidden />
        </button>
      )}
    </span>
  );
}

/** MatchFieldLabel maps a backend directory matchField name to concise localized display copy. */
export function matchFieldLabel(field: string, kind?: string): string {
  switch (field) {
    case "remark":
      return entitiesText.matchFieldRemark;
    case "company":
      return entitiesText.matchFieldCompany;
    case "department":
      return entitiesText.matchFieldDepartment;
    case "job":
      return entitiesText.matchFieldJob;
    case "phone":
      return entitiesText.matchFieldPhone;
    case "email":
      return entitiesText.matchFieldEmail;
    case "alias":
      return entitiesText.matchFieldAlias;
    case "sourceID":
      return kind === "group" ? entitiesText.groupId : entitiesText.matchFieldAlias;
    case "label":
      return entitiesText.matchFieldLabel;
    case "note":
      return entitiesText.matchFieldNote;
    case "groupAlias":
      return entitiesText.matchFieldGroupAlias;
    case "enterpriseName":
      return entitiesText.matchFieldEnterprise;
    case "signature":
      return entitiesText.matchFieldSignature;
    default:
      return "";
  }
}

/** MatchBadge displays a crisp pinyin, initials, or secondary-field provenance badge on matched directory hits. */
export function MatchBadge({
  item,
  className,
}: {
  item: Pick<DirectoryItem, "matchField" | "matchKind" | "matchValue"> & { kind?: string };
  className?: string;
}) {
  useLocale();
  const info = extractMatchProvenance(item);
  if (!info) return null;

  const fieldLabel = matchFieldLabel(info.field, item.kind);
  let text = "";
  if (info.kind === "pinyin") {
    text = fieldLabel ? `${fieldLabel} · ${entitiesText.matchPinyin}` : entitiesText.matchPinyin;
  } else if (info.kind === "initials") {
    text = fieldLabel ? `${fieldLabel} · ${entitiesText.matchInitials}` : entitiesText.matchInitials;
  } else {
    const val = info.value && info.value.length > 24 ? `${info.value.slice(0, 24)}…` : info.value;
    text = fieldLabel ? (val ? `${fieldLabel} · ${val}` : fieldLabel) : val ?? "";
  }
  if (!text) return null;

  return (
    <span
      data-match-badge=""
      data-match-kind={item.matchKind ?? ""}
      className={cn(
        "inline-flex shrink-0 items-center whitespace-nowrap rounded-chip px-1.5 py-0.5 text-[10px] font-medium leading-tight",
        optionClasses[6],
        className,
      )}
      title={info.value || text}
    >
      {text}
    </span>
  );
}

/** CopyableChip renders a Stripe-style click-to-copy metadata chip with inline confirmation feedback. */
export function CopyableChip({
  value,
  icon,
  mono = true,
}: {
  value: string;
  icon?: ReactNode;
  mono?: boolean;
}) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    };
  }, []);

  const handleCopy = () => {
    void copyTextToClipboard(value).catch(() => undefined);
    setCopied(true);
    toast.success(formatMessage(entitiesText.copiedValue, { value }));
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => setCopied(false), 1400);
  };

  return (
    <button
      type="button"
      onClick={handleCopy}
      title={formatMessage(entitiesText.copyValueAria, { value })}
      aria-label={formatMessage(entitiesText.copyValueAria, { value })}
      className={cn(
        "group/copy inline-flex max-w-full items-center gap-1.5 rounded-control border border-border-subtle bg-muted/35 px-2 py-0.5 text-left text-xs text-foreground transition-colors hover:border-border hover:bg-hover",
        mono && "font-mono text-[11.5px]",
      )}
    >
      {icon && <span className="shrink-0 text-muted-foreground">{icon}</span>}
      <span className="truncate">{value}</span>
      <span className="shrink-0 text-muted-foreground opacity-60 transition-opacity group-hover/copy:opacity-100">
        {copied ? (
          <Check className="size-3 text-success" aria-hidden />
        ) : (
          <Copy className="size-3" aria-hidden />
        )}
      </span>
    </button>
  );
}

/** formatChannelListNames formats channel IDs into a localized comma/enumeration list, preferring active channels then tombstone names. */
export function formatChannelListNames(
  ids: readonly string[] | undefined,
  channels: readonly Channel[] | undefined,
  locale: string,
  fallbackNames?: Readonly<Record<string, string>>,
): string {
  if (!ids || ids.length === 0) return "";
  const sep = locale === "zh-Hans" ? "、" : ", ";
  return Array.from(new Set(ids))
    .map((id) => {
      const ch = channels?.find((c) => c.id === id);
      if (ch) return channelLabel(ch);
      const fallback = fallbackNames?.[id]?.trim();
      return fallback || id;
    })
    .join(sep);
}

/** buildChannelFallbackNames extracts known channel display names (including tombstone names) from an identity detail payload. */
export function buildChannelFallbackNames(
  detail?: Pick<IdentityDetail, "channelID" | "channelName" | "accounts">,
): Record<string, string> {
  const names: Record<string, string> = {};
  if (!detail) return names;
  if (detail.channelID && detail.channelName?.trim()) {
    names[detail.channelID] = detail.channelName.trim();
  }
  for (const acc of detail.accounts ?? []) {
    if (acc.channelID && acc.channelName?.trim() && !names[acc.channelID]) {
      names[acc.channelID] = acc.channelName.trim();
    }
  }
  return names;
}

/** archivedCoverageExclusions returns channel IDs whose backup coverage banner is superseded by the top archived-source banner. */
export function archivedCoverageExclusions(
  detail?: Pick<IdentityDetail, "channelID" | "orphaned" | "archiveReason">,
): string[] {
  if (!detail?.orphaned || !detail.channelID) return [];
  if (detail.archiveReason === "channel_removed" || detail.archiveReason === "channel_disabled") {
    return [detail.channelID];
  }
  return [];
}

export type CombinedCoverage = {
  indexPending?: string[];
  unbackedChannels?: string[];
  liveChannels?: string[];
  unavailableChannels?: string[];
  incompleteChannels?: string[];
  unknownSessionBindings?: string[];
};

/** mergeCoverages combines and deduplicates channel lists across multiple coverage payloads. */
export function mergeCoverages(
  ...coverages: Array<IdentityDetailCoverage | IdentityContentCoverage | CombinedCoverage | undefined>
): CombinedCoverage | undefined {
  const indexPending = new Set<string>();
  const unbackedChannels = new Set<string>();
  const liveChannels = new Set<string>();
  const unavailableChannels = new Set<string>();
  const incompleteChannels = new Set<string>();
  const unknownSessionBindings = new Set<string>();

  for (const cov of coverages) {
    if (!cov) continue;
    for (const id of cov.indexPending ?? []) indexPending.add(id);
    for (const id of cov.unbackedChannels ?? []) unbackedChannels.add(id);
    if ("liveChannels" in cov) {
      for (const id of cov.liveChannels ?? []) liveChannels.add(id);
    }
    if ("unavailableChannels" in cov) {
      for (const id of cov.unavailableChannels ?? []) unavailableChannels.add(id);
    }
    if ("incompleteChannels" in cov) {
      for (const id of cov.incompleteChannels ?? []) incompleteChannels.add(id);
    }
    if ("unknownSessionBindings" in cov) {
      for (const id of cov.unknownSessionBindings ?? []) unknownSessionBindings.add(id);
    }
  }

  if (
    indexPending.size === 0 &&
    unbackedChannels.size === 0 &&
    liveChannels.size === 0 &&
    unavailableChannels.size === 0 &&
    incompleteChannels.size === 0 &&
    unknownSessionBindings.size === 0
  ) {
    return undefined;
  }

  return {
    indexPending: indexPending.size > 0 ? Array.from(indexPending) : undefined,
    unbackedChannels: unbackedChannels.size > 0 ? Array.from(unbackedChannels) : undefined,
    liveChannels: liveChannels.size > 0 ? Array.from(liveChannels) : undefined,
    unavailableChannels: unavailableChannels.size > 0 ? Array.from(unavailableChannels) : undefined,
    incompleteChannels: incompleteChannels.size > 0 ? Array.from(incompleteChannels) : undefined,
    unknownSessionBindings:
      unknownSessionBindings.size > 0 ? Array.from(unknownSessionBindings) : undefined,
  };
}

/** formatMessageCount30d renders the 30-day message metric, supporting exact counts, lower-bound approx counts, and pending index state without showing Not backed up on online channels. */
export function formatMessageCount30d(
  count: number | null | undefined,
  coverage: Pick<IdentityDetailCoverage, "indexPending" | "unbackedChannels" | "liveChannels"> | undefined,
  approx?: boolean,
): string {
  if (typeof count === "number") return approx ? `${count}+` : String(count);
  if (count === null) {
    if ((coverage?.indexPending?.length ?? 0) > 0) return entitiesText.metricIndexPending;
    return "—";
  }
  return "0";
}

/** CoverageNotice discloses incomplete backup indexing, unbacked channels, live online reads, unavailable/incomplete channels, or unknown session mappings cleanly. */
export function CoverageNotice({
  coverage,
  channels,
  context = "detail",
  excludeChannelIDs,
  fallbackNames,
  className,
}: {
  coverage?: IdentityDetailCoverage | IdentityContentCoverage | CombinedCoverage;
  channels?: readonly Channel[];
  context?: "detail" | "messages" | "content";
  excludeChannelIDs?: readonly string[];
  fallbackNames?: Readonly<Record<string, string>>;
  className?: string;
}) {
  const locale = useLocale();
  if (!coverage) return null;

  const excluded = excludeChannelIDs && excludeChannelIDs.length > 0 ? new Set(excludeChannelIDs) : null;
  const keep = (ids?: readonly string[]) => (excluded ? (ids ?? []).filter((id) => !excluded.has(id)) : (ids ?? []));

  const indexPending = keep(coverage.indexPending);
  const unavailableChannels =
    "unavailableChannels" in coverage ? keep(coverage.unavailableChannels) : [];
  const unavailableSet = new Set(unavailableChannels);
  const rawLiveChannels = "liveChannels" in coverage ? keep(coverage.liveChannels) : [];
  const liveChannels = rawLiveChannels.filter((id) => !unavailableSet.has(id));
  const liveSet = new Set(liveChannels);
  const unbackedAll = keep(coverage.unbackedChannels);
  const offlineUnbacked = unbackedAll.filter(
    (id) => !liveSet.has(id) && !unavailableSet.has(id),
  );
  const incompleteChannels =
    "incompleteChannels" in coverage ? keep(coverage.incompleteChannels) : [];
  const unknownSessionBindings =
    "unknownSessionBindings" in coverage ? keep(coverage.unknownSessionBindings) : [];

  const messages: string[] = [];
  if (indexPending.length > 0) {
    messages.push(
      formatMessage(entitiesText.coverageIndexPending, {
        channels: formatChannelListNames(indexPending, channels, locale, fallbackNames),
      }),
    );
  }
  if (context === "content") {
    if (unbackedAll.length > 0) {
      messages.push(
        formatMessage(entitiesText.coverageUnbackedContent, {
          channels: formatChannelListNames(unbackedAll, channels, locale, fallbackNames),
        }),
      );
    }
  } else {
    if (offlineUnbacked.length > 0) {
      messages.push(
        formatMessage(entitiesText.coverageUnbacked, {
          channels: formatChannelListNames(offlineUnbacked, channels, locale, fallbackNames),
        }),
      );
    }
  }
  if (unavailableChannels.length > 0) {
    messages.push(
      formatMessage(entitiesText.coverageUnavailable, {
        channels: formatChannelListNames(unavailableChannels, channels, locale, fallbackNames),
      }),
    );
  }
  if (incompleteChannels.length > 0) {
    messages.push(
      formatMessage(entitiesText.coverageIncomplete, {
        channels: formatChannelListNames(incompleteChannels, channels, locale, fallbackNames),
      }),
    );
  }
  if (unknownSessionBindings.length > 0) {
    messages.push(
      formatMessage(entitiesText.coverageUnknownSessions, {
        channels: formatChannelListNames(unknownSessionBindings, channels, locale, fallbackNames),
      }),
    );
  }
  if (messages.length === 0) return null;

  return (
    <div
      role="status"
      data-coverage-notice=""
      className={cn(
        "flex items-start gap-2 rounded-card border border-border-subtle bg-muted/35 px-3 py-2 text-xs text-muted-foreground",
        className,
      )}
    >
      <Info className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      <div className="space-y-0.5">
        {messages.map((msg) => (
          <p key={msg}>{msg}</p>
        ))}
      </div>
    </div>
  );
}

/** presetRelationLabel returns the localized label for a relation preset category and direction. */
export function presetRelationLabel(
  category: RelationCategory,
  direction: EntityRelationItem["direction"] = "outgoing",
  customLabel?: string,
): string {
  if (category === "custom") {
    return customLabel?.trim() || "";
  }
  switch (category) {
    case "referrer":
      return direction === "incoming" ? entitiesText.relReferrerRev : entitiesText.relReferrerFwd;
    case "colleague":
      return entitiesText.relColleague;
    case "partner":
      return entitiesText.relPartner;
    case "manager":
      return direction === "incoming" ? entitiesText.relManagerRev : entitiesText.relManagerFwd;
    case "mirror_group":
      return entitiesText.relMirrorGroup;
    case "sub_group":
      return direction === "incoming" ? entitiesText.relSubGroupRev : entitiesText.relSubGroupFwd;
  }
}

/** mergeReasonText formats a person merge suggestion reason and matched value. */
export function mergeReasonText(reason: string, matchedValue: string): string {
  switch (reason) {
    case "phone":
      return formatMessage(entitiesText.mergeReasonPhone, { value: matchedValue });
    case "email":
      return formatMessage(entitiesText.mergeReasonEmail, { value: matchedValue });
    case "remark":
      return formatMessage(entitiesText.mergeReasonRemark, { value: matchedValue });
    default:
      return formatMessage(entitiesText.mergeReasonName, { value: matchedValue });
  }
}
