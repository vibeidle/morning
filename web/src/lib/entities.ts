import type { QueryClient } from "@tanstack/react-query";
import type {
  Channel,
  DirectoryItem,
  EntityRelationItem,
  IdentityContentItem,
  IdentityDetail,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { entitiesText } from "@/locales/entities";

export type DirectoryView = "all" | "recorded" | "friends" | "contact" | "group" | "merge" | "archived";
export type ArchiveReason = "source_missing" | "channel_disabled" | "channel_removed";
export type DirectorySort = "default" | "activity" | "refs" | "name";
export type EntityDetailTab = "overview" | "messages" | "relations" | "content";
export type EntityScope = "all" | "account";
export type EntityContentKind = "all" | IdentityContentItem["kind"];
export type GroupMemberFilter = "all" | "friend" | "stranger";
export type RelationCategory = EntityRelationItem["category"];

export type RelationPreset = {
  category: Exclude<RelationCategory, "custom">;
  scope: "contact" | "group";
  symmetric: boolean;
};

export const RELATION_PRESETS: readonly RelationPreset[] = [
  { category: "referrer", scope: "contact", symmetric: false },
  { category: "colleague", scope: "contact", symmetric: true },
  { category: "partner", scope: "contact", symmetric: true },
  { category: "manager", scope: "contact", symmetric: false },
  { category: "mirror_group", scope: "group", symmetric: true },
  { category: "sub_group", scope: "group", symmetric: false },
];

/** resolveEntityMemberKey derives a stable visible-account fingerprint so membership changes isolate cached and in-flight child queries. */
export function resolveEntityMemberKey(
  detail: Pick<IdentityDetail, "identityURI" | "accounts" | "person"> | undefined,
  identityURI: string,
  scope: EntityScope,
): string {
  const baseURI = detail?.identityURI || identityURI;
  if (scope === "account" || !detail) {
    return baseURI;
  }
  const uris = new Set<string>([baseURI]);
  for (const acc of detail.accounts ?? []) {
    if (acc.identityURI) uris.add(acc.identityURI);
  }
  for (const acc of detail.person?.accounts ?? []) {
    if (acc.identityURI) uris.add(acc.identityURI);
  }
  return Array.from(uris).sort().join("|");
}

export const entityKeys = {
  summary: (collapsePersons: boolean, includeMembers = true) =>
    ["directory-summary", collapsePersons, includeMembers] as const,
  directory: (params: {
    view: DirectoryView;
    channelID: string;
    morningID: string;
    archiveReason: ArchiveReason | "";
    keyword: string;
    labelsKey: string;
    sort: DirectorySort;
    collapsePersons: boolean;
  }) => ["directory", params] as const,
  detail: (uri: string, scope: EntityScope) => ["identity-detail", uri, scope] as const,
  stats: (uri: string, scope: EntityScope, memberKey: string) =>
    ["identity-stats", uri, scope, memberKey] as const,
  groupsInfinite: (uri: string, scope: EntityScope, memberKey: string) =>
    ["identity-groups-infinite", uri, scope, memberKey] as const,
  messagesPreview: (uri: string, scope: EntityScope, limit: number, memberKey: string) =>
    ["identity-messages-preview", uri, scope, limit, memberKey] as const,
  messagesInfinite: (
    uri: string,
    scope: EntityScope,
    sessionKind: "all" | "dm" | "group",
    memberKey: string,
  ) => ["identity-messages-infinite", uri, scope, sessionKind, memberKey] as const,
  sessions: (uri: string, scope: EntityScope, limit: number, memberKey: string) =>
    ["identity-sessions", uri, scope, limit, memberKey] as const,
  relations: (uri: string, scope: EntityScope, memberKey: string) =>
    ["identity-relations", uri, scope, memberKey] as const,
  contentSummary: (uri: string, scope: EntityScope, memberKey: string) =>
    ["identity-content-summary", uri, scope, memberKey] as const,
  contentInfinite: (
    uri: string,
    scope: EntityScope,
    kind: EntityContentKind,
    keyword: string,
    memberKey: string,
  ) => ["identity-content-infinite", uri, scope, kind, keyword, memberKey] as const,
  suggestions: (uri?: string) => ["person-suggestions", uri ?? "all"] as const,
  exclusions: (uri?: string) => ["person-exclusions", uri ?? "all"] as const,
  groupMembers: (channelID: string, groupID: string, keyword: string, filter: GroupMemberFilter) =>
    ["group-members", channelID, groupID, keyword, filter] as const,
};

/** resolveLabelColorIndex maps any unified label deterministically to one of the 10 semantic option tokens. */
export function resolveLabelColorIndex(label: string): number {
  let hash = 0;
  for (let i = 0; i < label.length; i++) {
    hash = (hash * 31 + label.charCodeAt(i)) % 10;
  }
  return (hash + 10) % 10;
}

export type MatchProvenanceInfo = {
  kind: "pinyin" | "initials" | "field";
  field: string;
  value?: string;
};

/** extractMatchProvenance returns a compact provenance descriptor when a directory hit matched via pinyin, initials, or a secondary field. */
export function extractMatchProvenance(
  item: Pick<DirectoryItem, "matchField" | "matchKind" | "matchValue">,
): MatchProvenanceInfo | null {
  const field = item.matchField?.trim() ?? "";
  const kind = item.matchKind?.trim() ?? "";
  const value = item.matchValue?.trim() || undefined;
  if (!field && !kind) return null;
  if (kind === "pinyin") {
    return { kind: "pinyin", field: field || "displayName", value };
  }
  if (kind === "initials") {
    return { kind: "initials", field: field || "displayName", value };
  }
  if (field && field !== "displayName" && field !== "name") {
    return { kind: "field", field, value };
  }
  return null;
}

const ENTITY_CHILD_STANDARD_PREFIXES = [
  "identity-stats",
  "identity-messages-preview",
  "identity-sessions",
  "identity-relations",
  "identity-content-summary",
] as const;

const ENTITY_INFINITE_PREFIXES = [
  "identity-messages-infinite",
  "identity-groups-infinite",
  "identity-content-infinite",
] as const;

/** invalidateEntityQueries cancels in-flight child fetches, refreshes directory/summary/detail/standard queries, and resets infinite pagination cursors. */
export function invalidateEntityQueries(queryClient: QueryClient, uris?: string[]): void {
  void queryClient.invalidateQueries({ queryKey: ["directory"] });
  void queryClient.invalidateQueries({ queryKey: ["directory-summary"] });
  void queryClient.invalidateQueries({ queryKey: ["identity-labels"] });
  void queryClient.invalidateQueries({ queryKey: ["person-suggestions"] });
  void queryClient.invalidateQueries({ queryKey: ["person-exclusions"] });

  const uniqueURIs = uris ? Array.from(new Set(uris.filter(Boolean))) : [];
  if (uniqueURIs.length > 0) {
    for (const uri of uniqueURIs) {
      void queryClient.invalidateQueries({ queryKey: ["identity-detail", uri] });
      for (const prefix of ENTITY_CHILD_STANDARD_PREFIXES) {
        void queryClient.cancelQueries({ queryKey: [prefix, uri] });
        void queryClient.invalidateQueries({ queryKey: [prefix, uri] });
      }
      for (const prefix of ENTITY_INFINITE_PREFIXES) {
        void queryClient.cancelQueries({ queryKey: [prefix, uri] });
        void queryClient.resetQueries({ queryKey: [prefix, uri] });
      }
    }
  } else {
    void queryClient.invalidateQueries({ queryKey: ["identity-detail"] });
    for (const prefix of ENTITY_CHILD_STANDARD_PREFIXES) {
      void queryClient.cancelQueries({ queryKey: [prefix] });
      void queryClient.invalidateQueries({ queryKey: [prefix] });
    }
    for (const prefix of ENTITY_INFINITE_PREFIXES) {
      void queryClient.cancelQueries({ queryKey: [prefix] });
      void queryClient.resetQueries({ queryKey: [prefix] });
    }
  }
}

/** formatEntityContentText converts complete or truncated `@[Label](morning://...)` / `library://` / legacy `workspace://` mention markup into readable `@Label` text. */
export function formatEntityContentText(text: string | undefined): string {
  if (!text) return "";
  const formatted = formatPromptPlainText(text);
  if (!formatted.includes("@[")) return formatted;
  return formatted.replace(
    /@\[([^[\]\r\n]+)\]\((?:morning|library|workspace):\/\/[^)\s\r\n]*\)?/gi,
    "@$1",
  );
}

/** normalizeChannelTypeLabel returns a clean human-readable short channel adapter label. */
export function channelTypeShort(channelType: string | undefined, zh: boolean): string {
  switch (channelType) {
    case "feishu":
      return zh ? "飞书" : "Feishu";
    case "email":
      return zh ? "邮箱" : "Email";
    case "telegram":
      return "Telegram";
    case "slack":
      return "Slack";
    case "discord":
      return "Discord";
    case "dingtalk":
      return zh ? "钉钉" : "DingTalk";
    default:
      return channelType || "";
  }
}

/** archiveReasonLabel maps backend archiveReason values to localized user-facing labels. */
export function archiveReasonLabel(reason?: string): string {
  switch (reason) {
    case "channel_disabled":
      return entitiesText.archiveReasonChannelDisabled;
    case "channel_removed":
      return entitiesText.archiveReasonChannelRemoved;
    case "source_missing":
    default:
      return entitiesText.archiveReasonSourceMissing;
  }
}

/** formatDirectoryChannelContext builds disambiguated "<channelName> · <originMorningName>" text for pickers and rows. */
export function formatDirectoryChannelContext(
  item: Pick<DirectoryItem, "channelID" | "channelType" | "remote" | "originMorningName"> & { channelName?: string },
  channels?: readonly Channel[],
): { channelName: string; originName: string; full: string } {
  const ch = channels?.find((c) => c.id === item.channelID);
  const channelName = ch
    ? channelLabel(ch, item.channelName?.trim() || item.channelID)
    : item.channelName?.trim() || item.channelID;
  const originName = item.originMorningName?.trim()
    || (ch?.remote ? (ch.source?.viaMorningName?.trim() || ch.source?.ownerMorningName?.trim() || ch.morningName?.trim() || "") : "");
  const full = originName ? `${channelName} · ${originName}` : channelName;
  return { channelName, originName, full };
}
