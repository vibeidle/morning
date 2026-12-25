export type ModelSearchItem = {
  id: string;
  name?: string;
  upstreamModelID?: string;
  providerIDs?: readonly string[];
  providerNames?: readonly string[];
  maker?: string;
  released?: string;
  contextWindow?: number;
  thinking?: boolean;
  vision?: boolean;
  index?: number;
};

export type ModelGroup<T> = {
  key: string;
  label: string;
  items: T[];
};

const MAKER_ORDER = [
  "OpenAI",
  "Anthropic",
  "Google",
  "DeepSeek",
  "Qwen",
  "Meta",
  "xAI",
  "Mistral",
  "Moonshot AI",
  "Zhipu",
  "MiniMax",
  "ByteDance",
  "Amazon",
  "Cohere",
] as const;

const MAKER_RANK = new Map<string, number>(MAKER_ORDER.map((m, i) => [m, i]));

const MAKER_RULES: readonly [string, RegExp][] = [
  ["OpenAI", /(?:^|[-_/:@.\s])(?:openai|gpt|chatgpt|codex|o[134](?:[-_.:@\s]|$))/],
  ["Anthropic", /(?:^|[-_/:@.\s])(?:anthropic|claude)/],
  ["Google", /(?:^|[-_/:@.\s])(?:google|gemini|gemma)/],
  ["DeepSeek", /(?:^|[-_/:@.\s])deepseek/],
  ["Qwen", /(?:^|[-_/:@.\s])(?:qwen|qwq|qvq|alibaba|dashscope|wanx)/],
  ["Meta", /(?:^|[-_/:@.\s])(?:meta-llama|llama|meta(?=[/:]|$))/],
  ["xAI", /(?:^|[-_/:@.\s])(?:x-ai|xai|grok)/],
  ["Mistral", /(?:^|[-_/:@.\s])(?:mistral|mixtral|codestral|pixtral|ministral)/],
  ["Moonshot AI", /(?:^|[-_/:@.\s])(?:moonshot|kimi)/],
  ["Zhipu", /(?:^|[-_/:@.\s])(?:zhipu|chatglm|glm|bigmodel)/],
  ["MiniMax", /(?:^|[-_/:@.\s])(?:minimax|abab)/],
  ["ByteDance", /(?:^|[-_/:@.\s])(?:doubao|bytedance|volcengine|seed-)/],
  ["Amazon", /(?:^|[-_/:@.\s])(?:amazon|nova|titan)/],
  ["Cohere", /(?:^|[-_/:@.\s])(?:cohere|command-r|command-a)/],
];

/**
 * normalizeModelSearchText applies Unicode NFKC normalization, trims, lowercases,
 * and collapses consecutive whitespace into single spaces while preserving
 * model ID punctuation (/, :, ., @, -, _).
 */
export function normalizeModelSearchText(value: string): string {
  return value.normalize("NFKC").trim().toLowerCase().replace(/\s+/g, " ");
}

/** modelSearchTokens splits a normalized search query on whitespace; empty query returns []. */
export function modelSearchTokens(query: string): string[] {
  const normalized = normalizeModelSearchText(query);
  return normalized ? normalized.split(" ") : [];
}

function matchMakerText(text: string): string {
  const normalized = normalizeModelSearchText(text);
  if (!normalized) return "";
  for (const [maker, pattern] of MAKER_RULES) {
    if (pattern.test(normalized)) return maker;
  }
  return "";
}

/**
 * inferModelMaker derives a stable vendor/maker name from a model's ID and display name.
 * Checks the terminal path segment first (e.g. pie/auto/gpt-6.3-astra -> OpenAI),
 * then earlier segments, then display name. Returns "" when unknown.
 */
export function inferModelMaker(id: string, name?: string): string {
  const segments = id.split("/").filter(Boolean);
  if (segments.length > 0) {
    const lastHit = matchMakerText(segments[segments.length - 1]);
    if (lastHit) return lastHit;
    for (let i = segments.length - 2; i >= 0; i--) {
      const segHit = matchMakerText(segments[i]);
      if (segHit) return segHit;
    }
  }
  if (name) {
    const nameHit = matchMakerText(name);
    if (nameHit) return nameHit;
  }
  return "";
}

function makerRank(maker: string): number {
  if (!maker) return MAKER_ORDER.length;
  return MAKER_RANK.get(maker) ?? MAKER_ORDER.length;
}

const NUMERIC_CHUNK = /(\d+)/;

/**
 * Locale-independent numeric-aware comparator (similar to numeric: true) so ordering
 * stays deterministic across browsers, OSes, and locales.
 */
function compareNumericText(a: string, b: string): number {
  if (a === b) return 0;
  const partsA = a.split(NUMERIC_CHUNK);
  const partsB = b.split(NUMERIC_CHUNK);
  const len = Math.min(partsA.length, partsB.length);
  for (let i = 0; i < len; i++) {
    const pa = partsA[i];
    const pb = partsB[i];
    if (pa === pb) continue;
    if (i % 2 === 1) {
      const na = Number.parseInt(pa, 10);
      const nb = Number.parseInt(pb, 10);
      if (na !== nb) return na - nb;
      if (pa.length !== pb.length) return pa.length - pb.length;
    } else {
      return pa < pb ? -1 : 1;
    }
  }
  return partsA.length - partsB.length;
}

function scoreMatch(
  normQuery: string,
  tokens: readonly string[],
  normID: string,
  normName: string,
  normUpstream: string,
): number {
  if (normID === normQuery) return 800;
  if (normName && normName === normQuery) return 700;
  if (normID.startsWith(normQuery)) return 600;
  if (normName && normName.startsWith(normQuery)) return 500;
  if (normID.includes(normQuery)) return 420;
  if (tokens.every((t) => normID.includes(t))) return 400;
  if (normName && normName.includes(normQuery)) return 320;
  if (normName && tokens.every((t) => normName.includes(t))) return 300;
  if (normUpstream) {
    if (normUpstream === normQuery) return 240;
    if (normUpstream.startsWith(normQuery)) return 220;
    if (normUpstream.includes(normQuery) || tokens.every((t) => normUpstream.includes(t))) return 200;
  }
  if (tokens.every((t) => normID.includes(t) || (normName !== "" && normName.includes(t)))) return 160;
  if (normUpstream && tokens.some((t) => normUpstream.includes(t))) return 140;
  return 100;
}

/**
 * searchModels filters items with multi-word AND matching across id, name, upstreamModelID,
 * providerIDs/providerNames, and maker, then ranks by selectedID pinning, match relevance,
 * stable maker order, numeric-aware name/id, and original index.
 */
export function searchModels<T>(
  items: readonly T[],
  toItem: (raw: T, index: number) => ModelSearchItem,
  query: string,
  selectedID?: string,
): T[] {
  const tokens = modelSearchTokens(query);
  const normQuery = tokens.join(" ");
  const hasQuery = tokens.length > 0;

  type Candidate = {
    raw: T;
    selected: boolean;
    score: number;
    makerPos: number;
    sortLabel: string;
    normID: string;
    index: number;
  };

  const matched: Candidate[] = [];

  for (let i = 0; i < items.length; i++) {
    const raw = items[i];
    const meta = toItem(raw, i);
    const normID = normalizeModelSearchText(meta.id);
    const normName = normalizeModelSearchText(meta.name ?? "");
    const normUpstream = normalizeModelSearchText(meta.upstreamModelID ?? "");
    const maker = meta.maker ? meta.maker : inferModelMaker(meta.id, meta.name);
    const normMaker = normalizeModelSearchText(maker);

    let score = 0;
    if (hasQuery) {
      const providerTokens = [
        ...(meta.providerIDs ?? []),
        ...(meta.providerNames ?? []),
      ]
        .map(normalizeModelSearchText)
        .filter(Boolean);
      const haystack = [normID, normName, normUpstream, ...providerTokens, normMaker]
        .filter(Boolean)
        .join(" ");
      if (!tokens.every((tok) => haystack.includes(tok))) {
        continue;
      }
      score = scoreMatch(normQuery, tokens, normID, normName, normUpstream);
    }

    matched.push({
      raw,
      selected: !!selectedID && meta.id === selectedID,
      score,
      makerPos: makerRank(maker),
      sortLabel: normName || normID,
      normID,
      index: meta.index ?? i,
    });
  }

  matched.sort((a, b) => {
    if (a.selected !== b.selected) return a.selected ? -1 : 1;
    if (a.score !== b.score) return b.score - a.score;
    if (a.makerPos !== b.makerPos) return a.makerPos - b.makerPos;
    const labelCmp = compareNumericText(a.sortLabel, b.sortLabel);
    if (labelCmp !== 0) return labelCmp;
    const idCmp = compareNumericText(a.normID, b.normID);
    if (idCmp !== 0) return idCmp;
    return a.index - b.index;
  });

  return matched.map((c) => c.raw);
}

/**
 * groupModels groups items by maker in stable vendor order with unknown makers placed last
 * under otherLabel. Preserves item ordering within each group.
 */
export function groupModels<T>(
  items: readonly T[],
  toItem: (raw: T, index: number) => ModelSearchItem,
  options?: { otherLabel?: string },
): ModelGroup<T>[] {
  const otherLabel = options?.otherLabel ?? "Other";
  const buckets = new Map<string, T[]>();

  for (let i = 0; i < items.length; i++) {
    const raw = items[i];
    const meta = toItem(raw, i);
    const maker = meta.maker ? meta.maker : inferModelMaker(meta.id, meta.name);
    const key = maker || "";
    const list = buckets.get(key);
    if (list) list.push(raw);
    else buckets.set(key, [raw]);
  }

  const keys = [...buckets.keys()].sort((a, b) => {
    const ra = makerRank(a);
    const rb = makerRank(b);
    if (ra !== rb) return ra - rb;
    if (!a && !b) return 0;
    if (!a) return 1;
    if (!b) return -1;
    return compareNumericText(a.toLowerCase(), b.toLowerCase());
  });

  return keys.map((key) => ({
    key: key || "other",
    label: key || otherLabel,
    items: buckets.get(key)!,
  }));
}
