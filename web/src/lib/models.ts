import { queryOptions } from "@tanstack/react-query";
import { client, unwrap, type AvailableModel, type ModelProvider, type Schemas } from "./api";

type ModelInfo = Schemas["http.ModelInfoResp"];
type Preset = Schemas["http.ModelPresetResp"];
type ProviderModel = Schemas["http.ProviderModelConfig"];

export const UNKNOWN_MODEL_DEFAULTS = {
  contextWindow: 128000,
  toolCalling: true,
  streaming: true,
  thinking: false,
  fast: false,
  inputModalities: ["text"] as string[],
};

export function protocolSupportsFast(protocol: string): boolean {
  return protocol === "openai-responses" || protocol === "openai-completions" || protocol === "anthropic-messages";
}

export const modelKeys = {
  all: () => ["models"] as const,
  providers: () => ["modelproviders"] as const,
  presets: () => ["modelpresets"] as const,
  catalog: () => ["model-catalog"] as const,
  businessSettings: () => ["business-settings"] as const,
  discovery: (source: unknown) => ["model-discovery", source] as const,
};

export function modelsQuery() {
  return queryOptions({
    queryKey: modelKeys.all(),
    queryFn: async () => (await unwrap<{ items: AvailableModel[] }>(client.GET("/api/v1/models"))).items ?? [],
  });
}

export function modelProvidersQuery() {
  return queryOptions({
    queryKey: modelKeys.providers(),
    queryFn: async () => (await unwrap<{ items: ModelProvider[] }>(client.GET("/api/v1/modelproviders"))).items ?? [],
  });
}

export function modelPresetsQuery() {
  return queryOptions({
    queryKey: modelKeys.presets(),
    queryFn: async () => (await unwrap<{ items: Preset[] }>(client.GET("/api/v1/modelpresets"))).items ?? [],
    staleTime: Infinity,
  });
}

export function modelCatalogQuery() {
  return queryOptions({
    queryKey: modelKeys.catalog(),
    queryFn: async () => (await unwrap<{ items: ModelInfo[] }>(client.GET("/api/v1/model-catalog"))).items ?? [],
    staleTime: Infinity,
  });
}

export function businessSettingsQuery() {
  return queryOptions({
    queryKey: modelKeys.businessSettings(),
    queryFn: () => unwrap<Schemas["http.BusinessSettingsResp"]>(client.GET("/api/v1/settings")),
  });
}

export function discoverModels(body: Schemas["http.ModelDiscoveryReq"]) {
  return unwrap<Schemas["http.ModelDiscoveryResp"]>(client.POST("/api/v1/model-discovery", { body }));
}

export function formatTokenCount(n?: number): string {
  if (!n) return "";
  if (n >= 1_000_000) {
    const m = n / 1_000_000;
    return `${Number.isInteger(m) ? m : m.toFixed(1)}M`;
  }
  if (n >= 1000) return `${Math.round(n / 1000)}K`;
  return String(n);
}

export type ExpandedAvailableModel = {
  /** Stable unique React/UI key per (providerID, rawModelID). */
  key: string;
  /** Routable model ID (providerID/rawModelID when multi-provider and uncolliding, rawModelID when single-provider, "" when non-routable). */
  id: string;
  /** Whether this row can be directly addressed by `id` in backend resolution without colliding with a literal model ID. */
  routable: boolean;
  /** Declared logical model ID inside its provider (for /api/v1/model-check and capability overrides). */
  rawModelID: string;
  providerID: string;
  providerName: string;
  providerDisabled: boolean;
  providerWeight: number;
  isMultiProvider: boolean;
  /** Provider-specific effective capabilities (conn.info ?? m.info). */
  info: ModelInfo;
  /** Raw model display name without provider prefix. */
  displayName: string;
  /** Provider-prefixed display name when multi-provider; displayName when single-provider. */
  prefixedName: string;
  /** Original AvailableModel response item. */
  source: AvailableModel;
};

export type ExpandedModelMatch =
  | { kind: "entry"; entry: ExpandedAvailableModel }
  | { kind: "legacy-bare"; entries: ExpandedAvailableModel[]; representative: ExpandedAvailableModel };

function compareStableText(a: string, b: string): number {
  const la = a.toLowerCase();
  const lb = b.toLowerCase();
  if (la !== lb) return la < lb ? -1 : 1;
  if (a !== b) return a < b ? -1 : 1;
  return 0;
}

/**
 * expandAvailableModels splits models served by 2+ providers into distinct prefixed entries
 * (`providerID/modelID`, `Provider / Model Name`) using each connection's own capabilities,
 * while keeping single-provider models unprefixed and deterministically ordered.
 *
 * When a multi-provider entry's qualified `providerID/modelID` collides with another declared
 * literal model ID, backend resolution gives exact literal IDs precedence; the colliding split
 * entry is marked `routable: false` with `id: ""` instead of falling back to a bare ID or
 * synthesizing invalid separators.
 */
export function expandAvailableModels(models: readonly AvailableModel[]): ExpandedAvailableModel[] {
  const sortedModels = [...models].sort((a, b) => compareStableText(a.info.id, b.info.id));
  const rawIDSet = new Set(sortedModels.map((m) => m.info.id));

  const expanded: ExpandedAvailableModel[] = [];
  for (const m of sortedModels) {
    const providers = m.providers ?? [];
    if (providers.length === 0) {
      const displayName = m.info.name || m.info.id;
      expanded.push({
        key: `\0${m.info.id}`,
        id: m.info.id,
        routable: true,
        rawModelID: m.info.id,
        providerID: "",
        providerName: "",
        providerDisabled: false,
        providerWeight: 0,
        isMultiProvider: false,
        info: m.info,
        displayName,
        prefixedName: displayName,
        source: m,
      });
      continue;
    }

    if (providers.length === 1) {
      const conn = providers[0];
      const info = conn.info ?? m.info;
      const displayName = info.name || m.info.name || m.info.id;
      const providerName = conn.providerName || conn.providerID;
      expanded.push({
        key: `${conn.providerID}\0${m.info.id}`,
        id: m.info.id,
        routable: true,
        rawModelID: m.info.id,
        providerID: conn.providerID,
        providerName,
        providerDisabled: Boolean(conn.disabled),
        providerWeight: conn.weight ?? 0,
        isMultiProvider: false,
        info,
        displayName,
        prefixedName: displayName,
        source: m,
      });
      continue;
    }

    const sortedConns = [...providers].sort((a, b) => {
      const nameCmp = compareStableText(a.providerName || a.providerID, b.providerName || b.providerID);
      if (nameCmp !== 0) return nameCmp;
      return compareStableText(a.providerID, b.providerID);
    });

    for (const conn of sortedConns) {
      const info = conn.info ?? m.info;
      const displayName = info.name || m.info.name || m.info.id;
      const providerName = conn.providerName || conn.providerID;
      const qualifiedID = `${conn.providerID}/${m.info.id}`;
      const collidesWithLiteral = rawIDSet.has(qualifiedID);

      expanded.push({
        key: `${conn.providerID}\0${m.info.id}`,
        id: collidesWithLiteral ? "" : qualifiedID,
        routable: !collidesWithLiteral,
        rawModelID: m.info.id,
        providerID: conn.providerID,
        providerName,
        providerDisabled: Boolean(conn.disabled),
        providerWeight: conn.weight ?? 0,
        isMultiProvider: true,
        info,
        displayName,
        prefixedName: `${providerName} / ${displayName}`,
        source: m,
      });
    }
  }

  return expanded;
}

/**
 * matchExpandedModel mirrors backend exact-first then `providerID/rawModelID` resolution:
 * 1. Exact routable entry (`entry.routable && entry.id === value`).
 * 2. Legacy bare match when any entry declares `entry.rawModelID === value` (multi-provider auto-route,
 *    never falsely claiming one specific provider is pinned).
 * 3. Qualified single-provider match (`${entry.providerID}/${entry.rawModelID} === value`) when no entry
 *    declares literal `value` (e.g. saved `b/m` after multi-provider shrinks to single provider `b`).
 */
export function matchExpandedModel(
  entries: readonly ExpandedAvailableModel[],
  value: string,
): ExpandedModelMatch | undefined {
  if (!value) return undefined;

  const exact = entries.find((entry) => entry.routable && entry.id === value);
  if (exact) {
    return { kind: "entry", entry: exact };
  }

  const rawMatches = entries.filter((entry) => entry.rawModelID === value);
  if (rawMatches.length > 0) {
    return { kind: "legacy-bare", entries: rawMatches, representative: rawMatches[0] };
  }

  const qualifiedSingle = entries.find(
    (entry) =>
      entry.routable &&
      !entry.isMultiProvider &&
      entry.providerID !== "" &&
      `${entry.providerID}/${entry.rawModelID}` === value,
  );
  if (qualifiedSingle) {
    return { kind: "entry", entry: qualifiedSingle };
  }

  return undefined;
}

/**
 * hasExecutableLLMCandidate mirrors backend ModelsConfig.Candidates(ref, Requirements{Kind: "llm"}):
 * 1. Exact literal model IDs take precedence over providerID/modelID splitting (checked across all providers).
 * 2. When no provider declares literal `ref`, splits on the first `/` if the prefix matches a configured provider ID.
 * 3. Returns true iff at least one matching candidate belongs to an enabled provider (with weight > 0 for
 *    unqualified refs) and resolves to `kind === "llm"` (rejecting `systemone` / `decision` models).
 */
export function hasExecutableLLMCandidate(
  providers: readonly {
    id: string;
    protocol: string;
    disabled?: boolean;
    weight?: number;
    models?: readonly ProviderModel[];
  }[],
  ref: string,
  catalogByID?: ReadonlyMap<string, ModelInfo>,
): boolean {
  if (!ref || !isValidModelID(ref)) return false;

  const hasExactModel = providers.some((p) => (p.models ?? []).some((m) => m.modelID === ref));
  let qualified = false;
  let targetProviderID = "";
  let targetModelID = ref;

  if (!hasExactModel) {
    const slash = ref.indexOf("/");
    if (slash > 0 && slash < ref.length - 1) {
      const pID = ref.slice(0, slash);
      const rest = ref.slice(slash + 1);
      if (isValidModelID(rest) && providers.some((p) => p.id === pID)) {
        qualified = true;
        targetProviderID = pID;
        targetModelID = rest;
      }
    }
  }

  for (const p of providers) {
    if (p.disabled) continue;
    if (qualified) {
      if (p.id !== targetProviderID) continue;
    } else if ((p.weight ?? 0) <= 0) {
      continue;
    }
    if (p.protocol === "systemone") continue;

    for (const m of p.models ?? []) {
      if (m.modelID !== targetModelID) continue;
      const catalogKind = catalogByID ? findCatalogInfo(catalogByID, m.modelID, m.upstreamModelID)?.kind : undefined;
      const effectiveKind = m.kind || catalogKind || "llm";
      if (effectiveKind === "llm") {
        return true;
      }
    }
  }

  return false;
}

export function uniqueProviderID(base: string, taken: string[]): string {
  const slug = base.toLowerCase().replace(/[^a-z0-9._-]+/g, "-").replace(/^-+|-+$/g, "") || "provider";
  let id = slug;
  for (let n = 2; taken.includes(id); n++) id = `${slug}-${n}`;
  return id;
}

const MODEL_ID_CHARS = /^[A-Za-z0-9._/:@-]+$/;

/**
 * isValidModelID mirrors backend llm.ValidModelID: allows non-empty ASCII [A-Za-z0-9._/:@-]
 * and rejects leading, trailing, or consecutive slashes as well as "." or ".." path segments.
 */
export function isValidModelID(id: string): boolean {
  if (!id || id.startsWith("/") || id.endsWith("/")) return false;
  if (!MODEL_ID_CHARS.test(id)) return false;
  for (const seg of id.split("/")) {
    if (!seg || seg === "." || seg === "..") return false;
  }
  return true;
}

const BEDROCK_VENDOR_PREFIX = /^(?:(?:us|eu|ap|global)\.)?(?:anthropic|amazon|meta|mistral|cohere|ai21|deepseek|openai|qwen)\./i;
const BEDROCK_VERSION_SUFFIX = /-v\d+(?::\d+)?$/i;
const DATED_SUFFIX = /-(?:20\d{6}|20\d{2}-\d{2}-\d{2}|\d{4})$/;
const DASHED_VERSION = /-(\d+)-(\d)\b/g;

function versionDots(id: string): string {
  return id.replace(DASHED_VERSION, "-$1.$2");
}

const catalogLowerIndexCache = new WeakMap<ReadonlyMap<string, ModelInfo>, Map<string, ModelInfo>>();

function getCatalogLowerIndex(catalogByID: ReadonlyMap<string, ModelInfo>): Map<string, ModelInfo> {
  let lowerMap = catalogLowerIndexCache.get(catalogByID);
  if (!lowerMap) {
    lowerMap = new Map<string, ModelInfo>();
    for (const [key, value] of catalogByID) {
      lowerMap.set(key.toLowerCase(), value);
    }
    catalogLowerIndexCache.set(catalogByID, lowerMap);
  }
  return lowerMap;
}

/**
 * findCatalogInfo matches a raw logical or upstream model ID against built-in catalog entries,
 * falling back across path prefixes (e.g. anthropic/claude-opus-4.5, pie/auto/claude-opus-4.5),
 * colon tags, Bedrock vendor/version suffixes, hyphenated version forms, and dated snapshots.
 */
export function findCatalogInfo(
  catalogByID: ReadonlyMap<string, ModelInfo>,
  ...rawIDs: (string | undefined)[]
): ModelInfo | undefined {
  if (catalogByID.size === 0) return undefined;
  const lowerMap = getCatalogLowerIndex(catalogByID);

  for (const raw of rawIDs) {
    const trimmed = raw?.trim();
    if (!trimmed) continue;
    const direct = catalogByID.get(trimmed) ?? lowerMap.get(trimmed.toLowerCase());
    if (direct) return direct;

    const baseCandidates: string[] = [];
    const addBase = (s: string) => {
      const v = s.trim();
      if (v && !baseCandidates.includes(v)) baseCandidates.push(v);
    };
    addBase(trimmed);
    const firstSlash = trimmed.indexOf("/");
    if (firstSlash >= 0 && firstSlash + 1 < trimmed.length) {
      addBase(trimmed.slice(firstSlash + 1));
    }
    const lastSlash = trimmed.lastIndexOf("/");
    if (lastSlash >= 0 && lastSlash + 1 < trimmed.length) {
      addBase(trimmed.slice(lastSlash + 1));
    }

    const candidates: string[] = [];
    const add = (s: string) => {
      const v = s.trim();
      if (v && !candidates.includes(v)) candidates.push(v);
    };
    for (const base of baseCandidates) add(base);
    for (const base of baseCandidates) {
      const noTag = base.split(":")[0];
      add(noTag);
      const noBedrockVendor = noTag.toLowerCase().replace(BEDROCK_VENDOR_PREFIX, "");
      if (noBedrockVendor !== noTag.toLowerCase()) add(noBedrockVendor);
      for (const stem of [noTag, noBedrockVendor]) {
        const hyphenated = stem.replaceAll("_", "-");
        add(hyphenated);
        add(versionDots(hyphenated));

        const noVer = hyphenated.replace(BEDROCK_VERSION_SUFFIX, "");
        add(noVer);
        add(versionDots(noVer));

        const noDate = noVer.replace(DATED_SUFFIX, "");
        add(noDate);
        add(versionDots(noDate));

        const noPreview = noDate.replace(/-preview$/i, "").replace(DATED_SUFFIX, "");
        add(noPreview);
        add(versionDots(noPreview));
      }
    }

    for (const candidate of candidates) {
      const hit = lowerMap.get(candidate.toLowerCase());
      if (hit) return hit;
    }
  }
  return undefined;
}

export function inferModelCapabilities(
  model: ProviderModel,
  catalogItem: ModelInfo | undefined,
  discoveredInfo: ModelInfo | undefined,
  protocol: string,
  availableInfo?: ModelInfo,
) {
  const isDecision = protocol === "systemone" || model.kind === "decision";
  const supportsFast = !isDecision && protocolSupportsFast(protocol);
  const resolvedAvailableName = availableInfo?.name && availableInfo.name !== model.modelID ? availableInfo.name : undefined;
  const inferredContext =
    discoveredInfo?.contextWindow ||
    catalogItem?.contextWindow ||
    availableInfo?.contextWindow ||
    (isDecision ? 32000 : UNKNOWN_MODEL_DEFAULTS.contextWindow);
  const inferredMaxOutput = discoveredInfo?.maxOutputTokens || catalogItem?.maxOutputTokens || availableInfo?.maxOutputTokens || 0;
  const inferredThinking =
    discoveredInfo?.thinking ?? catalogItem?.thinking ?? availableInfo?.thinking ?? UNKNOWN_MODEL_DEFAULTS.thinking;
  const inferredFast = !supportsFast
    ? false
    : (catalogItem?.fast ??
        (model.fast == null ? (discoveredInfo?.fast ?? availableInfo?.fast) : undefined) ??
        UNKNOWN_MODEL_DEFAULTS.fast);
  const inferredModalities =
    discoveredInfo?.inputModalities ??
    catalogItem?.inputModalities ??
    availableInfo?.inputModalities ??
    UNKNOWN_MODEL_DEFAULTS.inputModalities;
  const inferredToolCalling = isDecision
    ? false
    : (discoveredInfo?.toolCalling ?? catalogItem?.toolCalling ?? availableInfo?.toolCalling ?? UNKNOWN_MODEL_DEFAULTS.toolCalling);

  return {
    name: model.name || discoveredInfo?.name || resolvedAvailableName || catalogItem?.name || model.modelID,
    kind: model.kind || discoveredInfo?.kind || catalogItem?.kind || availableInfo?.kind || (isDecision ? "decision" : "llm"),
    supportsFast,
    inferredContext,
    inferredMaxOutput,
    inferredThinking,
    inferredFast,
    inferredModalities,
    contextWindow: model.contextWindow || inferredContext,
    maxOutputTokens: model.maxOutputTokens || inferredMaxOutput,
    thinking: model.thinking ?? inferredThinking,
    fast: supportsFast ? (model.fast ?? inferredFast) : false,
    inputModalities: model.inputModalities ?? inferredModalities,
    toolCalling: model.toolCalling ?? inferredToolCalling,
  };
}

export type TileGroupKey = "local" | "relays" | "vendors";

const LOCAL_ORDER = ["magpie", "ollama"];
const RELAY_ORDER = ["openrouter", "new-api"];
const VENDOR_ORDER = ["openai", "anthropic", "gemini", "deepseek", "volcengine", "dashscope", "bedrock"];

function sortByOrder(items: Preset[], order: string[]): Preset[] {
  return [...items].sort((a, b) => {
    const ia = order.indexOf(a.id);
    const ib = order.indexOf(b.id);
    if (ia === -1 && ib === -1) return a.name.localeCompare(b.name);
    if (ia === -1) return 1;
    if (ib === -1) return -1;
    return ia - ib;
  });
}

export function groupTilePresets(presets: Preset[]): { key: TileGroupKey; items: Preset[] }[] {
  const buckets: Record<TileGroupKey, Preset[]> = { local: [], relays: [], vendors: [] };
  for (const p of presets) {
    if (p.id.startsWith("custom-")) continue;
    if (LOCAL_ORDER.includes(p.id)) buckets.local.push(p);
    else if (RELAY_ORDER.includes(p.id)) buckets.relays.push(p);
    else buckets.vendors.push(p);
  }
  const orderMap: Record<TileGroupKey, string[]> = {
    local: LOCAL_ORDER,
    relays: RELAY_ORDER,
    vendors: VENDOR_ORDER,
  };
  return (["local", "relays", "vendors"] as const)
    .filter((key) => buckets[key].length > 0)
    .map((key) => ({ key, items: sortByOrder(buckets[key], orderMap[key]) }));
}

export function customProtocolPresets(presets: Preset[]): Preset[] {
  return presets.filter((p) => p.id.startsWith("custom-"));
}

export function hostOfURL(raw?: string): string {
  if (!raw) return "";
  try {
    return new URL(raw).host;
  } catch {
    return raw;
  }
}

export type SmartPasteResult =
  | { kind: "preset"; presetID: string; regionIndex: number; baseURL: string; apiKey: string }
  | { kind: "custom"; baseURL: string; apiKey: string };

const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "::1", "[::1]"]);

export function parseSmartPaste(raw: string, presets: Preset[]): SmartPasteResult | null {
  const urlMatch = raw.match(/https?:\/\/[^\s"'<>]+/i);
  if (!urlMatch) return null;
  const cleanURL = urlMatch[0].replace(/[,;).]+$/, "");
  let parsed: URL;
  try {
    parsed = new URL(cleanURL);
  } catch {
    return null;
  }

  const remainder = `${raw.slice(0, urlMatch.index)} ${raw.slice((urlMatch.index ?? 0) + urlMatch[0].length)}`;
  let apiKey = "";
  const skMatch = remainder.match(/\bsk-[^\s"'<>,;]+/);
  if (skMatch) {
    apiKey = skMatch[0];
  } else {
    const bearerMatch = remainder.match(/\bBearer\s+([^\s"'<>,;]+)/i);
    if (bearerMatch) {
      apiKey = bearerMatch[1];
    } else {
      for (const token of remainder.split(/[\s,;'"=]+/)) {
        if (token.length >= 20 && !/^https?:\/\//i.test(token) && /^[A-Za-z0-9._:/-]+$/.test(token)) {
          apiKey = token;
          break;
        }
      }
    }
  }

  const targetHostname = parsed.hostname.toLowerCase();
  const targetHost = parsed.host.toLowerCase();
  const isLoopback = LOOPBACK_HOSTS.has(targetHostname);

  for (const p of presets) {
    if (p.id.startsWith("custom-")) continue;
    for (let i = 0; i < (p.baseURLs ?? []).length; i++) {
      try {
        const candidate = new URL(p.baseURLs[i]);
        const matched = isLoopback
          ? candidate.host.toLowerCase() === targetHost
          : candidate.hostname.toLowerCase() === targetHostname;
        if (matched) {
          return { kind: "preset", presetID: p.id, regionIndex: i, baseURL: cleanURL, apiKey };
        }
      } catch {
        continue;
      }
    }
  }

  return { kind: "custom", baseURL: cleanURL, apiKey };
}
