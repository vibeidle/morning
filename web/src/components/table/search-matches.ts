import type { Schemas } from "@/lib/api";
import type { FieldInfo, Row } from "@/lib/workspace-rows";
import { displayedValue, optionKind, optionValue } from "./cell-surface";
import type { PendingCell } from "./writes";

export type TableSearchFilter = Schemas["http.TableFilterInput"];

export interface SearchMatch {
  rowIndex: number;
  colIndex: number;
  rowID: string;
  fieldID: string;
}

export type SearchFieldSpec =
  | {
      kind: "fullText";
      filter: TableSearchFilter;
      phraseLower: string;
      tokens: string[];
      cjkFallbackTerms: string[];
    }
  | { kind: "contains"; filter: TableSearchFilter; phraseExact: string }
  | { kind: "options"; filter: TableSearchFilter; optionIDs: Set<string> }
  | { kind: "numberEq"; filter: TableSearchFilter; numberValue: number };

export interface ResolvedTableSearch {
  filter: TableSearchFilter | undefined;
  hasSearchableFields: boolean;
  specs: Array<SearchFieldSpec | null>;
}

const STRICT_NUMBER_RE = /^-?\d+(?:\.\d+)?$/;
const SCRIPT_TOKEN_RE = /[A-Za-z0-9]+|[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]+|[\p{L}\p{N}]+/gu;
const CJK_ONLY_RE = /^[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]+$/u;
const HAS_CJK_RE = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]/u;

type WordSegmenter = {
  segment(input: string): Iterable<{ segment: string; isWordLike?: boolean }>;
};

let cachedZhWordSegmenter: WordSegmenter | null | undefined;

function getZhWordSegmenter(): WordSegmenter | null {
  if (cachedZhWordSegmenter !== undefined) return cachedZhWordSegmenter;
  try {
    const SegmenterCtor = (Intl as unknown as { Segmenter?: new (locale: string, opts: { granularity: "word" }) => WordSegmenter }).Segmenter;
    cachedZhWordSegmenter = typeof SegmenterCtor === "function" ? new SegmenterCtor("zh", { granularity: "word" }) : null;
  } catch {
    cachedZhWordSegmenter = null;
  }
  return cachedZhWordSegmenter;
}

function splitScriptTokens(input: string): string[] {
  const matches = input.match(SCRIPT_TOKEN_RE);
  return matches ? matches.map(token => token.toLocaleLowerCase()) : [];
}

function extractCjkFallbackTerms(query: string): string[] {
  const trimmed = query.trim();
  if (!trimmed || !HAS_CJK_RE.test(trimmed)) return [];
  const seen = new Set<string>();
  const terms: string[] = [];
  const add = (term: string) => {
    const normalized = term.toLocaleLowerCase();
    if (normalized && !seen.has(normalized)) {
      seen.add(normalized);
      terms.push(normalized);
    }
  };
  for (const chunk of splitScriptTokens(trimmed)) {
    if (CJK_ONLY_RE.test(chunk)) {
      for (const ch of chunk) {
        add(ch);
      }
    } else {
      add(chunk);
    }
  }
  return terms;
}

export function parseExactSearchNumber(query: string): number | undefined {
  const trimmed = query.trim();
  if (!STRICT_NUMBER_RE.test(trimmed)) return undefined;
  const parsed = Number(trimmed);
  return Number.isFinite(parsed) ? parsed : undefined;
}

export function isFullTextSearchField(field: FieldInfo): boolean {
  return field.kind === "text" && field.operators.includes("text.search") && Boolean(field.fullTextSelected);
}

export function tokenizeSearchQuery(query: string): string[] {
  const trimmed = query.trim();
  if (!trimmed) return [];
  const seen = new Set<string>();
  const tokens: string[] = [];
  const add = (token: string) => {
    const normalized = token.toLocaleLowerCase();
    if (normalized && !seen.has(normalized)) {
      seen.add(normalized);
      tokens.push(normalized);
    }
  };
  const segmenter = getZhWordSegmenter();
  for (const chunk of splitScriptTokens(trimmed)) {
    if (segmenter && CJK_ONLY_RE.test(chunk) && chunk.length > 2) {
      for (const part of segmenter.segment(chunk)) {
        if (part.isWordLike) add(part.segment);
      }
    } else {
      add(chunk);
    }
  }
  return tokens;
}

function buildFallbackFieldSpec(
  field: FieldInfo,
  trimmedQuery: string,
  phraseLower: string,
  exactNum: number | undefined,
): SearchFieldSpec | null {
  if (field.kind === "text" || field.kind === "url") {
    if (field.operators.includes("contains")) {
      return {
        kind: "contains",
        filter: { field: field.id, op: "contains", value: trimmedQuery } as TableSearchFilter,
        phraseExact: trimmedQuery,
      };
    }
    return null;
  }

  if (optionKind(field)) {
    const op = field.kind === "multiSelect" ? "hasAny" : "in";
    if (!field.operators.includes(op) || !field.config.options?.length) return null;
    const matchedIDs = field.config.options
      .filter(option => option.name.toLocaleLowerCase().includes(phraseLower))
      .map(option => option.id);
    if (matchedIDs.length === 0) return null;
    return {
      kind: "options",
      filter: { field: field.id, op, values: matchedIDs } as TableSearchFilter,
      optionIDs: new Set(matchedIDs),
    };
  }

  if (field.kind === "number") {
    if (exactNum !== undefined && field.operators.includes("eq")) {
      return {
        kind: "numberEq",
        filter: { field: field.id, op: "eq", value: exactNum } as TableSearchFilter,
        numberValue: exactNum,
      };
    }
    return null;
  }

  return null;
}

export function buildSearchFieldSpecs(
  visibleFields: readonly FieldInfo[],
  query: string,
): Array<SearchFieldSpec | null> {
  const trimmed = query.trim();
  if (!trimmed) return visibleFields.map(() => null);
  const phraseLower = trimmed.toLocaleLowerCase();
  const hasVisibleFullText = visibleFields.some(isFullTextSearchField);

  if (hasVisibleFullText) {
    const tokens = tokenizeSearchQuery(trimmed);
    const cjkFallbackTerms = extractCjkFallbackTerms(trimmed);
    return visibleFields.map(field =>
      isFullTextSearchField(field)
        ? {
            kind: "fullText",
            filter: { field: field.id, op: "text.search", value: trimmed } as TableSearchFilter,
            phraseLower,
            tokens,
            cjkFallbackTerms,
          }
        : null,
    );
  }

  const exactNum = parseExactSearchNumber(trimmed);
  return visibleFields.map(field => buildFallbackFieldSpec(field, trimmed, phraseLower, exactNum));
}

export function resolveTableSearch(
  visibleFields: readonly FieldInfo[],
  query: string,
): ResolvedTableSearch {
  const trimmed = query.trim();
  if (!trimmed) {
    return { filter: undefined, hasSearchableFields: true, specs: [] };
  }
  const specs = buildSearchFieldSpecs(visibleFields, trimmed);
  const args: TableSearchFilter[] = [];
  for (const spec of specs) {
    if (spec) args.push(spec.filter);
  }
  if (args.length === 0) {
    return { filter: undefined, hasSearchableFields: false, specs };
  }
  return {
    filter: args.length === 1 ? args[0] : ({ op: "or", args } as TableSearchFilter),
    hasSearchableFields: true,
    specs,
  };
}

export function buildTableSearchFilter(
  visibleFields: readonly FieldInfo[],
  query: string,
): TableSearchFilter | undefined {
  return resolveTableSearch(visibleFields, query).filter;
}

function matchesSearchFieldSpec(field: FieldInfo, value: unknown, spec: SearchFieldSpec): boolean {
  if (value == null) return false;
  if (spec.kind === "fullText") {
    if (typeof value !== "string" || !value) return false;
    const lower = value.toLocaleLowerCase();
    if (lower.includes(spec.phraseLower)) return true;
    if (spec.tokens.length > 0 && spec.tokens.every(token => lower.includes(token))) return true;
    return spec.cjkFallbackTerms.length > 0 && spec.cjkFallbackTerms.every(term => lower.includes(term));
  }
  if (spec.kind === "contains") {
    if (typeof value !== "string" || !value) return false;
    return value.includes(spec.phraseExact);
  }
  if (spec.kind === "options") {
    const ids = optionValue(field, value);
    return ids.some(id => spec.optionIDs.has(id));
  }
  if (spec.kind === "numberEq") {
    if (typeof value === "number") return Number.isFinite(value) && value === spec.numberValue;
    if (typeof value === "string" && value.trim() !== "") {
      const parsed = Number(value.trim());
      return Number.isFinite(parsed) && parsed === spec.numberValue;
    }
    return false;
  }
  return false;
}

export function collectSearchMatches(
  rows: readonly Row[],
  hydrated: ReadonlyMap<string, Row>,
  visibleFields: readonly FieldInfo[],
  searchQuery: string,
  getPending?: (rowID: string, fieldID: string) => PendingCell | undefined,
): SearchMatch[] {
  const { hasSearchableFields, specs } = resolveTableSearch(visibleFields, searchQuery);
  if (!hasSearchableFields || specs.length === 0) return [];

  const matches: SearchMatch[] = [];
  for (let rowIndex = 0; rowIndex < rows.length; rowIndex++) {
    const base = rows[rowIndex];
    if (!base) continue;
    const visible = hydrated.get(base.rowID) ?? base;
    for (let colIndex = 0; colIndex < visibleFields.length; colIndex++) {
      const spec = specs[colIndex];
      if (!spec) continue;
      const field = visibleFields[colIndex];
      const pending = getPending?.(base.rowID, field.id);
      const value = displayedValue(field, visible.values[field.id], pending);
      if (matchesSearchFieldSpec(field, value, spec)) {
        matches.push({ rowIndex, colIndex, rowID: base.rowID, fieldID: field.id });
      }
    }
  }
  return matches;
}

export function getSearchHighlightRanges(
  text: string,
  searchTerm: string,
  fullText: boolean,
): Array<[number, number]> {
  const trimmed = searchTerm.trim();
  if (!trimmed || !text) return [];
  const haystack = fullText ? text.toLocaleLowerCase() : text;
  const primaryNeedle = fullText ? trimmed.toLocaleLowerCase() : trimmed;

  const collectForNeedle = (needle: string, target: Array<[number, number]>) => {
    if (!needle) return;
    let pos = 0;
    while (pos < haystack.length) {
      const hit = haystack.indexOf(needle, pos);
      if (hit < 0) break;
      target.push([hit, hit + needle.length]);
      pos = hit + needle.length;
    }
  };

  const ranges: Array<[number, number]> = [];
  collectForNeedle(primaryNeedle, ranges);
  if (ranges.length === 0 && fullText) {
    const tokens = tokenizeSearchQuery(trimmed);
    if (tokens.length > 0 && tokens.every(token => haystack.includes(token))) {
      for (const token of tokens) {
        collectForNeedle(token, ranges);
      }
    } else {
      const fallbackTerms = extractCjkFallbackTerms(trimmed);
      if (fallbackTerms.length > 0 && fallbackTerms.every(term => haystack.includes(term))) {
        for (const term of fallbackTerms) {
          collectForNeedle(term, ranges);
        }
      }
    }
  }
  if (ranges.length <= 1) return ranges;

  ranges.sort((a, b) => a[0] - b[0] || b[1] - a[1]);
  const merged: Array<[number, number]> = [ranges[0]];
  for (let i = 1; i < ranges.length; i++) {
    const prev = merged[merged.length - 1];
    const curr = ranges[i];
    if (curr[0] <= prev[1]) {
      prev[1] = Math.max(prev[1], curr[1]);
    } else {
      merged.push(curr);
    }
  }
  return merged;
}

export interface ScrollTargetCellParams {
  colIndex: number;
  frozenCount: number;
  colLeft: number;
  colWidth: number;
  frozenRight: number;
  rowTop: number;
  rowHeight: number;
  headerHeight: number;
  currentScrollLeft: number;
  currentScrollTop: number;
  viewportWidth: number;
  viewportHeight: number;
  maxScrollLeft: number;
  maxScrollTop: number;
}

export function computeScrollTargetForCell(params: ScrollTargetCellParams): { left: number; top: number } {
  const {
    colIndex,
    frozenCount,
    colLeft,
    colWidth,
    frozenRight,
    rowTop,
    rowHeight,
    headerHeight,
    currentScrollLeft,
    currentScrollTop,
    viewportWidth,
    viewportHeight,
    maxScrollLeft,
    maxScrollTop,
  } = params;

  const safeMaxLeft = Math.max(0, maxScrollLeft);
  const safeMaxTop = Math.max(0, maxScrollTop);

  let targetTop = currentScrollTop;
  const rowBottom = rowTop + rowHeight;
  const visibleTop = currentScrollTop + headerHeight;
  const visibleBottom = currentScrollTop + viewportHeight;
  if (rowTop < visibleTop || rowBottom > visibleBottom) {
    const bodyH = Math.max(rowHeight, viewportHeight - headerHeight);
    const desiredTop = rowTop - headerHeight - Math.max(0, (bodyH - rowHeight) / 2);
    targetTop = Math.max(0, Math.min(safeMaxTop, Math.round(desiredTop)));
  }

  let targetLeft = currentScrollLeft;
  if (colIndex >= frozenCount) {
    const colRight = colLeft + colWidth;
    const availW = Math.max(0, viewportWidth - frozenRight);
    const visibleLeft = currentScrollLeft + frozenRight;
    const visibleRight = currentScrollLeft + viewportWidth;
    if (colLeft < visibleLeft || colRight > visibleRight) {
      if (colWidth <= availW) {
        const slack = availW - colWidth;
        const rightPad = Math.min(16, slack);
        const leftPad = Math.min(8, Math.max(0, slack - rightPad));
        let desiredLeft = colLeft - frozenRight - slack / 2;
        desiredLeft = Math.max(desiredLeft, colRight - (viewportWidth - rightPad));
        desiredLeft = Math.min(desiredLeft, colLeft - (frozenRight + leftPad));
        targetLeft = Math.max(0, Math.min(safeMaxLeft, Math.round(desiredLeft)));
      } else {
        targetLeft = Math.max(0, Math.min(safeMaxLeft, Math.round(colLeft - frozenRight)));
      }
    }
  }

  return { left: targetLeft, top: targetTop };
}
