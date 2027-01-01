import { Fragment, type ReactNode } from "react";
import type { Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";
import { automationsText } from "@/locales/automations";

export type MessageFilter = Schemas["http.MessageFilterReq"];

export type SingleFilterTarget = "all" | "at" | "direct" | "either";
export type GroupFilterTarget = "all" | "at" | "direct";

export interface FilterGroupDraft {
  uid: string;
  target: GroupFilterTarget;
  contains: string[];
  prefixes: string[];
  ignorePrefixes: string[];
  /** Preserves rare API-created filters where both mentionSelf and directOnly were true in one group. */
  bothMeta?: boolean;
}

export interface SingleFilterDraft {
  target: SingleFilterTarget;
  contains: string[];
  prefixes: string[];
  ignorePrefixes: string[];
  bothMeta?: boolean;
}

export type FilterEditorState =
  | { mode: "single"; single: SingleFilterDraft }
  | { mode: "multi"; groups: FilterGroupDraft[] };

let groupUidSeq = 1;
export function nextFilterGroupUid(): string {
  groupUidSeq += 1;
  return `fg_${groupUidSeq}`;
}

export function createBlankGroup(): FilterGroupDraft {
  return {
    uid: nextFilterGroupUid(),
    target: "all",
    contains: [],
    prefixes: [],
    ignorePrefixes: [],
  };
}

export function createDefaultFilterEditor(defaultMentionSelf: boolean): FilterEditorState {
  return {
    mode: "single",
    single: {
      target: defaultMentionSelf ? "at" : "all",
      contains: [],
      prefixes: [],
      ignorePrefixes: [],
    },
  };
}

function sameStringArray(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  const la = a ?? [];
  const lb = b ?? [];
  if (la.length !== lb.length) return false;
  for (let i = 0; i < la.length; i += 1) {
    if (la[i] !== lb[i]) return false;
  }
  return true;
}

/**
 * Checks whether exactly two raw filters represent the "Direct chats or mentions" preset:
 * one is mentionSelf-only, the other is directOnly-only, and both share identical content conditions.
 */
export function isEitherPresetPair(filters: readonly MessageFilter[]): boolean {
  if (filters.length !== 2) return false;
  const [a, b] = filters;
  const aIsAt = Boolean(a.mentionSelf) && !a.directOnly;
  const bIsAt = Boolean(b.mentionSelf) && !b.directOnly;
  const aIsDirect = Boolean(a.directOnly) && !a.mentionSelf;
  const bIsDirect = Boolean(b.directOnly) && !b.mentionSelf;
  if (!((aIsAt && bIsDirect) || (aIsDirect && bIsAt))) return false;
  return (
    sameStringArray(a.contains, b.contains) &&
    sameStringArray(a.prefixes, b.prefixes) &&
    sameStringArray(a.ignorePrefixes, b.ignorePrefixes)
  );
}

function toGroupDraft(f: MessageFilter): FilterGroupDraft {
  const bothMeta = Boolean(f.mentionSelf && f.directOnly);
  const target: GroupFilterTarget = f.mentionSelf ? "at" : f.directOnly ? "direct" : "all";
  return {
    uid: nextFilterGroupUid(),
    target,
    contains: [...(f.contains ?? [])],
    prefixes: [...(f.prefixes ?? [])],
    ignorePrefixes: [...(f.ignorePrefixes ?? [])],
    ...(bothMeta ? { bothMeta: true } : {}),
  };
}

/**
 * Deserializes saved MessageFilter[] into the editor state.
 * Only folds the 2-group "directOnly OR mentionSelf" preset at load time (`PROTOTYPE-SPEC.md` §3.4).
 */
export function deserializeMessageFilters(
  filters: readonly MessageFilter[] | undefined,
  defaultMentionSelf = false,
): FilterEditorState {
  if (!filters) {
    return createDefaultFilterEditor(defaultMentionSelf);
  }
  if (filters.length === 0) {
    return createDefaultFilterEditor(false);
  }
  if (filters.length === 1) {
    const f = filters[0];
    const g = toGroupDraft(f);
    return {
      mode: "single",
      single: {
        target: g.target,
        contains: g.contains,
        prefixes: g.prefixes,
        ignorePrefixes: g.ignorePrefixes,
        ...(g.bothMeta ? { bothMeta: true } : {}),
      },
    };
  }
  if (isEitherPresetPair(filters)) {
    const base = filters[0];
    return {
      mode: "single",
      single: {
        target: "either",
        contains: [...(base.contains ?? [])],
        prefixes: [...(base.prefixes ?? [])],
        ignorePrefixes: [...(base.ignorePrefixes ?? [])],
      },
    };
  }
  return {
    mode: "multi",
    groups: filters.map(toGroupDraft),
  };
}

function buildContentFields(src: { contains: string[]; prefixes: string[]; ignorePrefixes: string[] }): Partial<MessageFilter> {
  return {
    ...(src.contains.length > 0 ? { contains: src.contains } : {}),
    ...(src.prefixes.length > 0 ? { prefixes: src.prefixes } : {}),
    ...(src.ignorePrefixes.length > 0 ? { ignorePrefixes: src.ignorePrefixes } : {}),
  };
}

export function serializeMessageFilters(state: FilterEditorState): MessageFilter[] {
  if (state.mode === "single") {
    const s = state.single;
    const content = buildContentFields(s);
    if (s.target === "either") {
      return [
        { mentionSelf: true, ...content },
        { directOnly: true, ...content },
      ];
    }
    if (s.bothMeta && s.target === "at") {
      return [{ mentionSelf: true, directOnly: true, ...content }];
    }
    const hasContent = s.contains.length > 0 || s.prefixes.length > 0 || s.ignorePrefixes.length > 0;
    if (s.target === "all" && !hasContent) {
      return [];
    }
    return [
      {
        ...(s.target === "at" ? { mentionSelf: true } : {}),
        ...(s.target === "direct" ? { directOnly: true } : {}),
        ...content,
      },
    ];
  }
  return state.groups.map((g) => ({
    ...(g.bothMeta && g.target === "at"
      ? { mentionSelf: true, directOnly: true }
      : g.target === "at"
        ? { mentionSelf: true }
        : g.target === "direct"
          ? { directOnly: true }
          : {}),
    ...buildContentFields(g),
  }));
}

export function isFilterGroupEmpty(g: {
  target: string;
  contains: readonly string[];
  prefixes: readonly string[];
  ignorePrefixes: readonly string[];
}): boolean {
  return g.target === "all" && g.contains.length === 0 && g.prefixes.length === 0 && g.ignorePrefixes.length === 0;
}

export function filterEditorHasEmptyGroup(state: FilterEditorState): boolean {
  return state.mode === "multi" && state.groups.some(isFilterGroupEmpty);
}

export function filterTargetLabel(target: SingleFilterTarget): string {
  switch (target) {
    case "all":
      return automationsText.filterTargetAll;
    case "at":
      return automationsText.filterTargetAt;
    case "direct":
      return automationsText.filterTargetDirect;
    case "either":
      return automationsText.filterTargetEither;
  }
}

export function filterTargetHint(target: SingleFilterTarget): string {
  switch (target) {
    case "all":
      return automationsText.filterTargetAllHint;
    case "at":
      return automationsText.filterTargetAtHint;
    case "direct":
      return automationsText.filterTargetDirectHint;
    case "either":
      return automationsText.filterTargetEitherHint;
  }
}

export function messageFiltersSignature(filters: readonly MessageFilter[]): string {
  return JSON.stringify(
    filters.map((f) => ({
      m: Boolean(f.mentionSelf),
      d: Boolean(f.directOnly),
      c: f.contains ?? [],
      p: f.prefixes ?? [],
      i: f.ignorePrefixes ?? [],
    })),
  );
}

export const FILTER_BADGE_CLASS =
  "inline-flex max-w-full items-center gap-1 rounded-chip border bg-muted/60 px-2 py-0.5 text-xs leading-4 text-foreground";

function renderPrefixValuesWithSpaceMarker(values: readonly string[]): ReactNode {
  return values.map((val, idx) => {
    const match = /(\s+)$/.exec(val);
    const stem = match ? val.slice(0, val.length - match[1].length) : val;
    const markers = match ? "␣".repeat(match[1].length) : "";
    return (
      <Fragment key={`${val}-${idx}`}>
        {idx > 0 && ", "}
        {stem}
        {markers && (
          <span aria-hidden="true" className="text-muted-foreground">
            {markers}
          </span>
        )}
      </Fragment>
    );
  });
}

interface RenderBadgeItem {
  key: string;
  prefix?: string;
  value: ReactNode;
}

function badgesForFilterGroup(group: {
  target: SingleFilterTarget;
  contains: readonly string[];
  prefixes: readonly string[];
  ignorePrefixes: readonly string[];
  bothMeta?: boolean;
}): RenderBadgeItem[] {
  const out: RenderBadgeItem[] = [];
  if (group.bothMeta && group.target === "at") {
    out.push({ key: "at", value: automationsText.filterTargetAt });
    out.push({ key: "direct", value: automationsText.filterTargetDirect });
  } else if (group.target !== "all") {
    out.push({ key: `t-${group.target}`, value: filterTargetLabel(group.target) });
  }
  if (group.contains.length > 0) {
    out.push({
      key: "contains",
      prefix: automationsText.filterBadgeContainsPrefix,
      value: group.contains.join(", "),
    });
  }
  if (group.prefixes.length > 0) {
    out.push({
      key: "prefixes",
      prefix: automationsText.filterBadgePrefixesPrefix,
      value: renderPrefixValuesWithSpaceMarker(group.prefixes),
    });
  }
  if (group.ignorePrefixes.length > 0) {
    out.push({
      key: "ignore",
      prefix: automationsText.filterBadgeIgnorePrefix,
      value: renderPrefixValuesWithSpaceMarker(group.ignorePrefixes),
    });
  }
  return out;
}

/**
 * Shared filter badges display used by AutomationForm's rule summary, AutomationDetailPage, and TrialDrawer
 * (`PROTOTYPE-SPEC.md` §5.1).
 */
export function MessageFilterBadges({
  filters,
  editorState,
  orInline = false,
  showEmptyFallback = false,
}: {
  filters?: readonly MessageFilter[];
  editorState?: FilterEditorState;
  orInline?: boolean;
  showEmptyFallback?: boolean;
}) {
  type GroupRow = { id: string; badges: RenderBadgeItem[]; unset?: boolean };
  let rows: GroupRow[] = [];

  if (editorState) {
    if (editorState.mode === "single") {
      const b = badgesForFilterGroup(editorState.single);
      if (b.length > 0) rows = [{ id: "single", badges: b }];
    } else {
      rows = editorState.groups.map((g) => {
        if (isFilterGroupEmpty(g)) {
          return { id: g.uid, badges: [{ key: "unset", value: automationsText.filterSummaryUnset }], unset: true };
        }
        return { id: g.uid, badges: badgesForFilterGroup(g) };
      });
    }
  } else if (filters && filters.length > 0) {
    if (isEitherPresetPair(filters)) {
      const base = filters[0];
      const b = badgesForFilterGroup({
        target: "either",
        contains: base.contains ?? [],
        prefixes: base.prefixes ?? [],
        ignorePrefixes: base.ignorePrefixes ?? [],
      });
      if (b.length > 0) rows = [{ id: "either", badges: b }];
    } else {
      rows = filters
        .map((f, idx) => {
          const g = toGroupDraft(f);
          return { id: `f_${idx}`, badges: badgesForFilterGroup(g) };
        })
        .filter((r) => r.badges.length > 0);
    }
  }

  if (rows.length === 0) {
    if (!showEmptyFallback) return null;
    return <span className="leading-5 text-foreground">{automationsText.filterSummaryNoFilters}</span>;
  }

  return (
    <>
      {rows.map((row, idx) => (
        <div key={row.id} className="flex min-w-0 flex-wrap items-center gap-1.5">
          {idx > 0 && (
            <span className={cn("text-xs text-muted-foreground", orInline && "w-full")}>
              {automationsText.filterOrDivider}
            </span>
          )}
          {row.badges.map((badge) => (
            <span key={badge.key} data-filter-badge="" className={FILTER_BADGE_CLASS}>
              <span className="min-w-0 truncate">
                {badge.prefix && <span className="text-muted-foreground">{badge.prefix}</span>}
                {badge.value}
              </span>
            </span>
          ))}
        </div>
      ))}
    </>
  );
}
