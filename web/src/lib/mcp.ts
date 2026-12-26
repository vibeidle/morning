import { queryOptions } from "@tanstack/react-query";
import {
  ApiError,
  client,
  isPlainObject,
  unwrap,
  type MCPBindingReference,
  type MCPServer,
  type MCPServerDeleteConflict,
  type MCPServerDetail,
  type MCPServersResp,
} from "./api";

export type MCPMode = "disabled" | "enabled" | "on_demand";

export const MCP_TOOL_SNAPSHOT_LIMIT = 500;
export const MCP_MAX_HEADERS = 32;
export const MCP_MIN_TIMEOUT_SECONDS = 5;
export const MCP_MAX_TIMEOUT_SECONDS = 600;
export const MCP_DEFAULT_TIMEOUT_SECONDS = 60;

export const mcpKeys = {
  all: () => ["mcp-servers"] as const,
  list: () => ["mcp-servers", "list"] as const,
  detail: (id: string) => ["mcp-servers", "detail", id] as const,
};

export function mcpServersQuery() {
  return queryOptions({
    queryKey: mcpKeys.list(),
    staleTime: 15_000,
    queryFn: async (): Promise<MCPServer[]> => {
      const resp = await unwrap<MCPServersResp>(client.GET("/api/v1/mcp-servers"));
      return resp.items ?? [];
    },
  });
}

export function mcpServerDetailQuery(id: string) {
  return queryOptions({
    queryKey: mcpKeys.detail(id),
    staleTime: 15_000,
    queryFn: () =>
      unwrap<MCPServerDetail>(
        client.GET("/api/v1/mcp-servers/{id}", {
          params: { path: { id } },
        }),
      ),
  });
}

export function isMCPMode(value: string | undefined): value is MCPMode {
  return value === "disabled" || value === "enabled" || value === "on_demand";
}

/**
 * effectiveMCPToolMode mirrors backend EffectiveMCPToolMode:
 * a disabled server ALWAYS overrides all per-tool overrides.
 */
export function effectiveMCPToolMode(serverMode: string, overrideMode?: string): MCPMode {
  if (serverMode === "disabled") return "disabled";
  if (isMCPMode(overrideMode)) return overrideMode;
  if (isMCPMode(serverMode)) return serverMode;
  return "on_demand";
}

/**
 * isBindableMCPServer reports whether a server can be newly added in MCPBindingEditor.
 * Requires the server to be synced, not disabled, and to expose at least one on-demand tool
 * or be an on-demand server advertising resource support.
 */
export function isBindableMCPServer(
  server: Pick<MCPServer, "mode" | "onDemandToolCount" | "resourcesSupported" | "lastSyncedAt">,
): boolean {
  if (server.mode === "disabled") return false;
  if (!server.lastSyncedAt) return false;
  return server.onDemandToolCount > 0 || (server.mode === "on_demand" && server.resourcesSupported);
}

/**
 * serverAllowsResourceBinding reports whether binding "All on-demand tools and resources"
 * grants resource read capability on this server.
 */
export function serverAllowsResourceBinding(
  server: Pick<MCPServer, "mode" | "resourcesSupported">,
): boolean {
  return server.mode === "on_demand" && server.resourcesSupported;
}

export type BoundMCPToolStatus =
  | "on_demand"
  | "disabled"
  | "enabled"
  | "stale"
  | "maybe_stale"
  | "unsynced"
  | "missing_server";

/**
 * classifyBoundToolStatus classifies a bound tool name against a loaded server detail snapshot.
 * Never marks tools as stale when lastSyncedAt is empty.
 */
export function classifyBoundToolStatus(
  server: MCPServerDetail | undefined,
  toolName: string,
): BoundMCPToolStatus {
  if (!server) return "missing_server";
  if (!server.lastSyncedAt) return "unsynced";
  const found = server.tools.find((tool) => tool.name === toolName);
  if (found) {
    return effectiveMCPToolMode(server.mode, found.overrideMode || server.toolModes?.[found.name]);
  }
  return server.tools.length >= MCP_TOOL_SNAPSHOT_LIMIT ? "maybe_stale" : "stale";
}

export const FORBIDDEN_MCP_HEADERS: ReadonlySet<string> = new Set([
  "host",
  "content-length",
  "mcp-session-id",
  "mcp-protocol-version",
  "origin",
]);

const HEADER_TOKEN_RE = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/;
const MCP_SLUG_RE = /^[a-z0-9][a-z0-9_-]{0,31}$/;
const ENV_VAR_RE = /\$\{[^}]+\}/;

export function isValidMCPHeaderName(name: string): boolean {
  return name.length > 0 && HEADER_TOKEN_RE.test(name);
}

export function isForbiddenMCPHeaderName(name: string): boolean {
  const lower = name.trim().toLowerCase();
  if (!lower) return false;
  return FORBIDDEN_MCP_HEADERS.has(lower) || lower.startsWith("sec-fetch-");
}

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 32 || code === 127) return true;
  }
  return false;
}

/**
 * isValidMCPServerURL validates an http/https Streamable HTTP URL with a non-empty hostname
 * and no userinfo credentials.
 */
export function isValidMCPServerURL(raw: string): boolean {
  if (!raw || raw.trim() !== raw || hasControlChars(raw)) return false;
  let parsed: URL;
  try {
    parsed = new URL(raw);
  } catch {
    return false;
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return false;
  if (!parsed.hostname) return false;
  if (parsed.username || parsed.password) return false;
  const schemeEnd = raw.indexOf("://");
  if (schemeEnd < 0) return false;
  const rest = raw.slice(schemeEnd + 3);
  const authorityEnd = rest.search(/[/?#]/);
  const authority = authorityEnd >= 0 ? rest.slice(0, authorityEnd) : rest;
  if (authority.includes("@")) return false;
  return true;
}

export function isValidMCPSlug(slug: string): boolean {
  return MCP_SLUG_RE.test(slug);
}

function normalizeSlugText(raw: string): string {
  const slug = raw
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^[^a-z0-9]+/, "")
    .replace(/[-_]+$/, "")
    .slice(0, 32)
    .replace(/[-_]+$/, "");
  return isValidMCPSlug(slug) ? slug : "";
}

/**
 * suggestMCPSlug derives a valid lowercase slug from name or URL hostname/path.
 */
export function suggestMCPSlug(name: string, url: string): string {
  const fromName = normalizeSlugText(name);
  if (fromName) return fromName;

  const trimmedURL = url.trim();
  if (!trimmedURL) return "";
  try {
    const parsed = new URL(trimmedURL);
    const host = parsed.hostname.toLowerCase().replace(/^www\./, "");
    const isLoopback = host === "localhost" || host === "127.0.0.1" || host === "::1" || host === "[::1]";
    if (isLoopback) {
      const segments = parsed.pathname.split("/").filter(Boolean);
      for (let i = segments.length - 1; i >= 0; i -= 1) {
        const candidate = normalizeSlugText(segments[i]);
        if (candidate && candidate !== "mcp") return candidate;
      }
    }
    const fromHost = normalizeSlugText(host);
    if (fromHost) return fromHost;
  } catch {
    return "";
  }
  return "";
}

function parseBindingReferences(raw: unknown): MCPBindingReference[] {
  if (!Array.isArray(raw)) return [];
  const out: MCPBindingReference[] = [];
  for (const item of raw) {
    if (!isPlainObject(item) || typeof item.id !== "string" || typeof item.name !== "string") continue;
    const tools = Array.isArray(item.tools)
      ? item.tools.filter((tool): tool is string => typeof tool === "string")
      : undefined;
    out.push({
      id: item.id,
      name: item.name,
      allTools: typeof item.allTools === "boolean" ? item.allTools : undefined,
      tools,
    });
  }
  return out;
}

function parseStringArray(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  return raw.filter((item): item is string => typeof item === "string");
}

/**
 * extractMCPDeleteConflict extracts structured 409 conflict data returned by
 * DELETE /api/v1/mcp-servers/{id} when Bots or Automations still reference the server.
 */
export function extractMCPDeleteConflict(err: unknown): MCPServerDeleteConflict | null {
  if (!(err instanceof ApiError) || err.status !== 409 || !isPlainObject(err.data)) return null;
  const data = err.data;
  const hasConflictKeys =
    Array.isArray(data.botIDs) ||
    Array.isArray(data.automationIDs) ||
    Array.isArray(data.bots) ||
    Array.isArray(data.automations);
  if (!hasConflictKeys) return null;

  const bots = parseBindingReferences(data.bots);
  const automations = parseBindingReferences(data.automations);
  const botIDs = parseStringArray(data.botIDs);
  const automationIDs = parseStringArray(data.automationIDs);
  if (bots.length === 0 && automations.length === 0 && botIDs.length === 0 && automationIDs.length === 0) {
    return null;
  }
  return {
    botIDs: botIDs.length > 0 ? botIDs : bots.map((b) => b.id),
    automationIDs: automationIDs.length > 0 ? automationIDs : automations.map((a) => a.id),
    bots,
    automations,
  };
}

export type MCPImportSkipReason =
  | "stdio"
  | "sse"
  | "unsupported_type"
  | "missing_url"
  | "invalid_url"
  | "invalid_slug"
  | "existing_slug"
  | "duplicate_slug"
  | "invalid_entry";

export interface MCPImportCandidate {
  key: string;
  slug: string;
  name: string;
  url: string;
  headers: Record<string, string>;
  envVarHeaders: string[];
}

export interface MCPImportSkipped {
  key: string;
  slug?: string;
  reason: MCPImportSkipReason;
}

export type MCPImportParseResult =
  | { ok: true; importable: MCPImportCandidate[]; skipped: MCPImportSkipped[] }
  | { ok: false; errorCode: "empty" | "invalid_json" | "missing_mcp_servers"; errorLine?: number };

/**
 * findJSONSyntaxErrorLine locates the 1-based line number of the first JSON syntax error
 * deterministically across JS engines without inspecting SyntaxError.message.
 */
function findJSONSyntaxErrorLine(input: string): number {
  let i = 0;
  let line = 1;
  const len = input.length;

  const skipWS = () => {
    while (i < len) {
      const ch = input[i];
      if (ch === " " || ch === "\t" || ch === "\r") {
        i += 1;
      } else if (ch === "\n") {
        i += 1;
        line += 1;
      } else {
        break;
      }
    }
  };

  const fail = (): number => line;

  const parseString = (): boolean => {
    if (input[i] !== '"') return false;
    i += 1;
    while (i < len) {
      const ch = input[i];
      if (ch === '"') {
        i += 1;
        return true;
      }
      if (ch === "\\") {
        i += 1;
        if (i >= len) return false;
        const esc = input[i];
        if (esc === "u") {
          const hex = input.slice(i + 1, i + 5);
          if (!/^[0-9a-fA-F]{4}$/.test(hex)) return false;
          i += 5;
        } else if ('"\\/bfnrt'.includes(esc)) {
          i += 1;
        } else {
          return false;
        }
        continue;
      }
      if (ch.charCodeAt(0) < 0x20) return false;
      i += 1;
    }
    return false;
  };

  const parseNumber = (): boolean => {
    const start = i;
    if (input[i] === "-") i += 1;
    if (i >= len) return false;
    if (input[i] === "0") {
      i += 1;
    } else if (input[i] >= "1" && input[i] <= "9") {
      while (i < len && input[i] >= "0" && input[i] <= "9") i += 1;
    } else {
      return false;
    }
    if (input[i] === ".") {
      i += 1;
      if (i >= len || input[i] < "0" || input[i] > "9") return false;
      while (i < len && input[i] >= "0" && input[i] <= "9") i += 1;
    }
    if (input[i] === "e" || input[i] === "E") {
      i += 1;
      if (input[i] === "+" || input[i] === "-") i += 1;
      if (i >= len || input[i] < "0" || input[i] > "9") return false;
      while (i < len && input[i] >= "0" && input[i] <= "9") i += 1;
    }
    return i > start;
  };

  const parseValue = (): boolean => {
    skipWS();
    if (i >= len) return false;
    const ch = input[i];
    if (ch === "{") return parseObject();
    if (ch === "[") return parseArray();
    if (ch === '"') return parseString();
    if (ch === "-" || (ch >= "0" && ch <= "9")) return parseNumber();
    if (input.startsWith("true", i)) {
      i += 4;
      return true;
    }
    if (input.startsWith("false", i)) {
      i += 5;
      return true;
    }
    if (input.startsWith("null", i)) {
      i += 4;
      return true;
    }
    return false;
  };

  const parseObject = (): boolean => {
    i += 1;
    skipWS();
    if (input[i] === "}") {
      i += 1;
      return true;
    }
    while (true) {
      skipWS();
      if (!parseString()) return false;
      skipWS();
      if (input[i] !== ":") return false;
      i += 1;
      if (!parseValue()) return false;
      skipWS();
      if (input[i] === ",") {
        i += 1;
        continue;
      }
      if (input[i] === "}") {
        i += 1;
        return true;
      }
      return false;
    }
  };

  const parseArray = (): boolean => {
    i += 1;
    skipWS();
    if (input[i] === "]") {
      i += 1;
      return true;
    }
    while (true) {
      if (!parseValue()) return false;
      skipWS();
      if (input[i] === ",") {
        i += 1;
        continue;
      }
      if (input[i] === "]") {
        i += 1;
        return true;
      }
      return false;
    }
  };

  if (!parseValue()) return fail();
  skipWS();
  if (i < len) return fail();
  return line;
}

/**
 * parseMCPImportJSON parses an MCP client JSON document ({ mcpServers: { ... } })
 * into importable Streamable HTTP candidates and skipped items with reasons.
 * Never auto-substitutes ${VAR} placeholders in header values.
 */
export function parseMCPImportJSON(
  raw: string,
  existingSlugs: ReadonlySet<string>,
): MCPImportParseResult {
  if (!raw.trim()) {
    return { ok: false, errorCode: "empty" };
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return { ok: false, errorCode: "invalid_json", errorLine: findJSONSyntaxErrorLine(raw) };
  }

  if (!isPlainObject(parsed) || !isPlainObject(parsed.mcpServers)) {
    return { ok: false, errorCode: "missing_mcp_servers" };
  }

  const importable: MCPImportCandidate[] = [];
  const skipped: MCPImportSkipped[] = [];
  const seenSlugs = new Set<string>();

  for (const [key, cfg] of Object.entries(parsed.mcpServers)) {
    if (!isPlainObject(cfg)) {
      skipped.push({ key, reason: "invalid_entry" });
      continue;
    }

    if (cfg.command !== undefined && cfg.command !== null && String(cfg.command).trim() !== "") {
      skipped.push({ key, reason: "stdio" });
      continue;
    }

    if (cfg.type !== undefined && cfg.type !== null) {
      if (typeof cfg.type !== "string") {
        skipped.push({ key, reason: "unsupported_type" });
        continue;
      }
      const normalizedType = cfg.type.trim().toLowerCase();
      if (normalizedType === "sse") {
        skipped.push({ key, reason: "sse" });
        continue;
      }
      if (normalizedType !== "" && normalizedType !== "http" && normalizedType !== "streamable-http") {
        skipped.push({ key, reason: "unsupported_type" });
        continue;
      }
    }

    if (typeof cfg.url !== "string" || !cfg.url.trim()) {
      skipped.push({ key, reason: "missing_url" });
      continue;
    }
    const url = cfg.url.trim();
    if (!isValidMCPServerURL(url)) {
      skipped.push({ key, reason: "invalid_url" });
      continue;
    }

    const slug = normalizeSlugText(key);
    if (!slug) {
      skipped.push({ key, reason: "invalid_slug" });
      continue;
    }
    if (existingSlugs.has(slug)) {
      skipped.push({ key, slug, reason: "existing_slug" });
      continue;
    }
    if (seenSlugs.has(slug)) {
      skipped.push({ key, slug, reason: "duplicate_slug" });
      continue;
    }
    seenSlugs.add(slug);

    const headers: Record<string, string> = {};
    const envVarHeaders: string[] = [];
    if (isPlainObject(cfg.headers)) {
      for (const [headerName, headerValue] of Object.entries(cfg.headers)) {
        if (typeof headerValue !== "string") continue;
        headers[headerName] = headerValue;
        if (ENV_VAR_RE.test(headerValue)) {
          envVarHeaders.push(headerName);
        }
      }
    }

    const displayName = typeof cfg.name === "string" && cfg.name.trim() ? cfg.name.trim() : key;
    importable.push({
      key,
      slug,
      name: displayName,
      url,
      headers,
      envVarHeaders,
    });
  }

  return { ok: true, importable, skipped };
}

export interface MCPURITemplateParam {
  name: string;
  reserved: boolean;
}

export type ParsedMCPURITemplate =
  | { mode: "params"; params: MCPURITemplateParam[] }
  | { mode: "raw"; params: [] };

const RFC6570_VARNAME_RE = /^[A-Za-z0-9_](?:[A-Za-z0-9_.]|%[0-9A-Fa-f]{2})*$/;
const UNSUPPORTED_RFC6570_OPERATORS = new Set(["?", "&", "/", ".", ";", "#", "=", "!", "@", "|"]);

/**
 * parseMCPURITemplate parses an RFC 6570 URI template for inline parameter inputs.
 * Simple-split mode supports only {name} and {+name}; unsupported operators, modifiers,
 * multi-variable expressions, or unmatched braces fall back to raw URI input mode.
 */
export function parseMCPURITemplate(template: string): ParsedMCPURITemplate {
  const params: MCPURITemplateParam[] = [];
  const seen = new Set<string>();

  for (let i = 0; i < template.length; i += 1) {
    const ch = template[i];
    if (ch === "}") {
      return { mode: "raw", params: [] };
    }
    if (ch !== "{") continue;

    const close = template.indexOf("}", i + 1);
    if (close < 0) {
      return { mode: "raw", params: [] };
    }
    const expr = template.slice(i + 1, close);
    if (!expr || expr.includes("{") || expr.includes(",") || expr.includes("*") || expr.includes(":")) {
      return { mode: "raw", params: [] };
    }

    const first = expr[0];
    if (UNSUPPORTED_RFC6570_OPERATORS.has(first)) {
      return { mode: "raw", params: [] };
    }

    const reserved = first === "+";
    const name = reserved ? expr.slice(1) : expr;
    if (!name || !RFC6570_VARNAME_RE.test(name)) {
      return { mode: "raw", params: [] };
    }

    if (!seen.has(name)) {
      seen.add(name);
      params.push({ name, reserved });
    }
    i = close;
  }

  return { mode: "params", params };
}

function encodeReservedURIValue(value: string): string {
  return encodeURIComponent(value).replace(
    /%(?:3A|2F|3F|23|5B|5D|40|21|24|26|27|28|29|2A|2B|2C|3B|3D)/gi,
    (hex) => String.fromCharCode(Number.parseInt(hex.slice(1), 16)),
  );
}

/**
 * expandMCPURITemplate expands {name} via encodeURIComponent and {+name} via RFC 6570
 * reserved expansion preserving gen-delims and sub-delims.
 */
export function expandMCPURITemplate(
  template: string,
  values: Readonly<Record<string, string>>,
): string {
  let out = "";
  for (let i = 0; i < template.length; i += 1) {
    if (template[i] !== "{") {
      out += template[i];
      continue;
    }
    const close = template.indexOf("}", i + 1);
    if (close < 0) {
      out += template.slice(i);
      break;
    }
    const expr = template.slice(i + 1, close);
    const reserved = expr.startsWith("+");
    const name = reserved ? expr.slice(1) : expr;
    const raw = Object.hasOwn(values, name) ? values[name] : "";
    out += reserved ? encodeReservedURIValue(raw) : encodeURIComponent(raw);
    i = close;
  }
  return out;
}

/**
 * isDisallowedResourceURI rejects ui:// resource URIs.
 */
export function isDisallowedResourceURI(uri: string): boolean {
  return /^ui:\/\//i.test(uri.trim());
}

/**
 * formatMCPBytes formats byte counts using binary IEC units (B, KiB, MiB, GiB).
 */
export function formatMCPBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KiB", "MiB", "GiB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  if (unit === 0) return `${Math.round(value)} B`;
  return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`;
}

/**
 * formatMaskedHeaderDisplay shortens long masked header strings for UI display only.
 * Never pass its output to PUT payloads; always preserve the original savedMask for submission.
 */
export function formatMaskedHeaderDisplay(mask: string): string {
  if (mask.length <= 24) return mask;
  const prefix = /^[^*]{0,4}/.exec(mask)?.[0] ?? "";
  const suffix = /[^*]{0,4}$/.exec(mask)?.[0] ?? "";
  return `${prefix}••••${suffix}`;
}

/**
 * formatMCPHostPath extracts host and pathname from an MCP server URL for compact display.
 */
export function formatMCPHostPath(url: string): string {
  try {
    const parsed = new URL(url);
    return parsed.pathname === "/" ? parsed.host : `${parsed.host}${parsed.pathname}`;
  } catch {
    return url;
  }
}
