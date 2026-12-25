import { Server, Sparkles } from "lucide-react";
import { BRAND_MARK_GEOMETRY } from "@/components/brand-marks";

export const VENDOR_ICON_KEYS = [
  "openai",
  "anthropic",
  "google",
  "deepseek",
  "alibaba",
  "bytedance",
  "zhipu",
  "moonshot",
  "minimax",
  "xai",
  "meta",
  "mistral",
  "tencent",
  "microsoft",
  "bedrock",
  "openrouter",
  "ollama",
  "magpie",
  "new-api",
] as const;

export type VendorIconKey = (typeof VENDOR_ICON_KEYS)[number];

const MODEL_VENDOR_RULES: readonly [VendorIconKey, RegExp][] = [
  ["anthropic", /(?:^|[^a-z0-9])(?:anthropic|claude)(?=$|[^a-z])/],
  ["openai", /(?:^|[^a-z0-9])(?:(?:openai|chatgpt|gpt|codex)(?=$|[^a-z])|o[134](?=$|[^a-z0-9]))/],
  ["google", /(?:^|[^a-z0-9])(?:google|gemini|gemma)(?=$|[^a-z])/],
  ["deepseek", /(?:^|[^a-z0-9])deepseek(?=$|[^a-z])/],
  ["alibaba", /(?:^|[^a-z0-9])(?:qwen|qwq|qvq|alibaba|dashscope|wanx)(?=$|[^a-z])/],
  ["bytedance", /(?:^|[^a-z0-9])(?:doubao|bytedance|volcengine|seed)(?=$|[^a-z])/],
  ["zhipu", /(?:^|[^a-z0-9])(?:zhipu(?:ai)?|chatglm|glm|bigmodel)(?=$|[^a-z])/],
  ["moonshot", /(?:^|[^a-z0-9])(?:moonshot(?:ai)?|kimi)(?=$|[^a-z])/],
  ["minimax", /(?:^|[^a-z0-9])(?:minimax|abab)(?=$|[^a-z])/],
  ["xai", /(?:^|[^a-z0-9])(?:x-ai|xai|grok)(?=$|[^a-z])/],
  ["meta", /(?:^|[^a-z0-9])(?:(?:meta-llama|llama)(?=$|[^a-z])|meta(?=$|[^a-z0-9]))/],
  ["mistral", /(?:^|[^a-z0-9])(?:mistral(?:ai)?|mixtral|codestral|pixtral|ministral|devstral|magistral)(?=$|[^a-z])/],
  ["tencent", /(?:^|[^a-z0-9])(?:tencent|hunyuan)(?=$|[^a-z])/],
  ["microsoft", /(?:^|[^a-z0-9])(?:microsoft|azure|phi)(?=$|[^a-z])/],
  ["bedrock", /(?:^|[^a-z0-9])(?:amazon|bedrock|nova|titan)(?=$|[^a-z])/],
];

const PROVIDER_PRESET_ALIASES: Readonly<Record<string, VendorIconKey>> = {
  openai: "openai",
  anthropic: "anthropic",
  claude: "anthropic",
  google: "google",
  gemini: "google",
  deepseek: "deepseek",
  dashscope: "alibaba",
  qwen: "alibaba",
  alibaba: "alibaba",
  aliyun: "alibaba",
  bailian: "alibaba",
  volcengine: "bytedance",
  ark: "bytedance",
  doubao: "bytedance",
  bytedance: "bytedance",
  volces: "bytedance",
  byteplus: "bytedance",
  zhipu: "zhipu",
  bigmodel: "zhipu",
  glm: "zhipu",
  zhipuai: "zhipu",
  moonshot: "moonshot",
  kimi: "moonshot",
  minimax: "minimax",
  xai: "xai",
  "x-ai": "xai",
  grok: "xai",
  openrouter: "openrouter",
  magpie: "magpie",
  ollama: "ollama",
  bedrock: "bedrock",
  aws: "bedrock",
  amazon: "bedrock",
  "new-api": "new-api",
  newapi: "new-api",
  "one-api": "new-api",
  oneapi: "new-api",
  azure: "microsoft",
  microsoft: "microsoft",
  mistral: "mistral",
  mistralai: "mistral",
  meta: "meta",
  tencent: "tencent",
  hunyuan: "tencent",
};

const COMPOUND_PROVIDER_PREFIXES: readonly [string, VendorIconKey][] = [
  ["new-api", "new-api"],
  ["one-api", "new-api"],
  ["x-ai", "xai"],
];

const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "::1", "[::1]"]);

function normalizeText(value?: string | null): string {
  return value ? value.normalize("NFKC").trim().toLowerCase() : "";
}

function matchModelVendorText(text: string): VendorIconKey | null {
  const normalized = normalizeText(text);
  if (!normalized) return null;
  for (const [vendor, pattern] of MODEL_VENDOR_RULES) {
    if (pattern.test(normalized)) return vendor;
  }
  return null;
}

/**
 * Resolves the model author/family vendor icon key from modelID and modelName.
 * Checks the terminal path segment first so relay prefixes (e.g. openrouter/anthropic/claude-opus-4.5
 * or pie/auto/gpt-6.3-astra) resolve to the model author rather than the relay platform.
 */
export function resolveModelVendorKey(modelID?: string | null, modelName?: string | null): VendorIconKey | null {
  const normalizedID = normalizeText(modelID);
  if (normalizedID) {
    const segments = normalizedID.split("/").filter(Boolean);
    for (let i = segments.length - 1; i >= 0; i--) {
      const hit = matchModelVendorText(segments[i]);
      if (hit) return hit;
    }
  }
  return modelName ? matchModelVendorText(modelName) : null;
}

function matchesHost(hostname: string, domain: string): boolean {
  return hostname === domain || hostname.endsWith(`.${domain}`);
}

function resolveProviderFromURL(baseURL?: string | null): VendorIconKey | null {
  const raw = baseURL?.trim();
  if (!raw) return null;
  let parsed: URL;
  try {
    parsed = new URL(raw);
  } catch {
    return null;
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return null;
  const hostname = parsed.hostname.toLowerCase();
  const port = parsed.port;

  if (LOOPBACK_HOSTS.has(hostname)) {
    if (port === "11434") return "ollama";
    if (port === "3425") return "magpie";
    return null;
  }
  if (matchesHost(hostname, "openrouter.ai")) return "openrouter";
  if (matchesHost(hostname, "anthropic.com")) return "anthropic";
  if (matchesHost(hostname, "openai.com")) return "openai";
  if (matchesHost(hostname, "googleapis.com")) return "google";
  if (matchesHost(hostname, "deepseek.com")) return "deepseek";
  if (matchesHost(hostname, "dashscope.aliyuncs.com") || matchesHost(hostname, "dashscope-intl.aliyuncs.com")) return "alibaba";
  if (matchesHost(hostname, "volces.com") || matchesHost(hostname, "bytepluses.com") || matchesHost(hostname, "volcengine.com")) return "bytedance";
  if (matchesHost(hostname, "bigmodel.cn") || matchesHost(hostname, "zhipuai.cn") || matchesHost(hostname, "z.ai")) return "zhipu";
  if (matchesHost(hostname, "moonshot.cn") || matchesHost(hostname, "moonshot.ai")) return "moonshot";
  if (matchesHost(hostname, "minimax.chat") || matchesHost(hostname, "minimaxi.com") || matchesHost(hostname, "minimax.io")) return "minimax";
  if (matchesHost(hostname, "x.ai")) return "xai";
  if (matchesHost(hostname, "mistral.ai")) return "mistral";
  if (matchesHost(hostname, "amazonaws.com") && hostname.includes("bedrock")) return "bedrock";
  if (matchesHost(hostname, "azure.com")) return "microsoft";
  if (matchesHost(hostname, "hunyuan.cloud.tencent.com") || matchesHost(hostname, "lkeap.cloud.tencent.com")) return "tencent";
  if (matchesHost(hostname, "ollama.com") || (port === "11434" && hostname.includes("ollama"))) return "ollama";
  return null;
}

function resolveProviderToken(presetOrProviderID?: string | null): VendorIconKey | null {
  const raw = normalizeText(presetOrProviderID);
  if (!raw || raw === "custom" || raw === "auto" || raw.startsWith("custom-")) return null;
  if (Object.hasOwn(PROVIDER_PRESET_ALIASES, raw)) return PROVIDER_PRESET_ALIASES[raw];

  for (const [prefix, vendor] of COMPOUND_PROVIDER_PREFIXES) {
    if (raw.startsWith(`${prefix}-`) || raw.startsWith(`${prefix}_`) || raw.startsWith(`${prefix}.`)) {
      return vendor;
    }
  }

  const head = raw.split(/[-_.\s:/]+/)[0];
  if (head && Object.hasOwn(PROVIDER_PRESET_ALIASES, head)) {
    return PROVIDER_PRESET_ALIASES[head];
  }
  return null;
}

/**
 * Resolves the provider/relay platform icon key from a preset or provider ID,
 * falling back to the baseURL hostname when the ID is a custom slug.
 * Explicit preset/ID matches always win over baseURL.
 */
export function resolveProviderPresetKey(presetOrProviderID?: string | null, baseURL?: string | null): VendorIconKey | null {
  return resolveProviderToken(presetOrProviderID) ?? resolveProviderFromURL(baseURL);
}

export type VendorMarkProps = {
  vendor?: VendorIconKey | null;
  size?: number;
  fallback?: "model" | "provider";
  className?: string;
};

/** Renders a monochrome 24x24 SVG vendor mark or a semantic Lucide fallback icon. */
export function VendorMark({ vendor, size = 16, fallback = "model", className }: VendorMarkProps) {
  if (!vendor) {
    const Fallback = fallback === "provider" ? Server : Sparkles;
    return (
      <Fallback
        size={size}
        strokeWidth={1.75}
        aria-hidden="true"
        focusable="false"
        data-vendor-fallback={fallback}
        className={className}
      />
    );
  }
  const mark = BRAND_MARK_GEOMETRY[vendor];
  const content = mark.paths.map((d, idx) => <path key={idx} d={d} />);
  return (
    <svg
      data-vendor-icon={vendor}
      viewBox="0 0 24 24"
      width={size}
      height={size}
      fill="currentColor"
      fillRule="evenodd"
      aria-hidden="true"
      focusable="false"
      className={className}
    >
      {"transform" in mark && mark.transform ? <g transform={mark.transform}>{content}</g> : content}
    </svg>
  );
}

export type ModelVendorIconProps = {
  modelID?: string | null;
  modelName?: string | null;
  size?: number;
  className?: string;
};

/** Renders the model family vendor icon inferred from modelID and modelName. */
export function ModelVendorIcon({ modelID, modelName, size = 16, className }: ModelVendorIconProps) {
  return <VendorMark vendor={resolveModelVendorKey(modelID, modelName)} size={size} fallback="model" className={className} />;
}

export type ProviderVendorIconProps = {
  presetID?: string | null;
  baseURL?: string | null;
  size?: number;
  className?: string;
};

/** Renders the provider or relay platform icon inferred from presetID and baseURL. */
export function ProviderVendorIcon({ presetID, baseURL, size = 16, className }: ProviderVendorIconProps) {
  return <VendorMark vendor={resolveProviderPresetKey(presetID, baseURL)} size={size} fallback="provider" className={className} />;
}
