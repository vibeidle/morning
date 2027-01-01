import { parseIdentityReference } from "@/lib/library";

export type PromptMentionKind =
  | "bot"
  | "plugin"
  | "contact"
  | "group"
  | "directory"
  | "document"
  | "table"
  | "dashboard";

export type PromptMentionAttrs = {
  token: string;
  label: string;
  uri: string;
  kind: PromptMentionKind;
  avatarURL: string;
  channelID: string;
  sourceID: string;
};

export type PromptMentionMetadata = {
  label?: string;
  kind?: PromptMentionKind;
  avatarURL?: string;
  channelID?: string;
  sourceID?: string;
};

export type PromptMentionMetadataLookup = (uri: string) => PromptMentionMetadata | undefined;

export type PromptSegment =
  | { type: "text"; text: string }
  | { type: "mention"; attrs: PromptMentionAttrs };

export type ProseAutocompleteTrigger = {
  trigger: "@" | "/";
  start: number;
  end: number;
  pmFrom: number;
  pmTo: number;
  query: string;
};

function safeDecodeURIPath(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    try {
      return decodeURI(raw);
    } catch {
      return raw;
    }
  }
}

const LIBRARY_MENTION_SCHEME_RE = /^(?:library|workspace):\/\//i;

export function decodeLibraryMentionPath(uri: string): string | undefined {
  const match = LIBRARY_MENTION_SCHEME_RE.exec(uri);
  if (!match) return undefined;
  const raw = uri.slice(match[0].length);
  if (!raw) return undefined;
  const decoded = raw
    .split("/")
    .map((segment) => safeDecodeURIPath(segment))
    .join("/");
  return decoded.startsWith("/") ? decoded : `/${decoded}`;
}

function inferLibraryKind(uri: string, meta?: PromptMentionMetadata): PromptMentionKind {
  if (
    meta?.kind === "directory" ||
    meta?.kind === "document" ||
    meta?.kind === "table" ||
    meta?.kind === "dashboard"
  ) {
    return meta.kind;
  }
  const path = decodeLibraryMentionPath(uri) ?? "";
  if (path.endsWith(".data")) return "table";
  if (path.endsWith("/")) return "directory";
  return "document";
}

export function parseBotMentionURI(uri: string): { botID: string } | undefined {
  if (!/^morning:\/\/bots\//i.test(uri)) return undefined;
  try {
    const u = new URL(uri);
    if (u.hostname !== "bots" || u.username || u.password || u.port || u.search || u.hash) return undefined;
    const segments = u.pathname.slice(1).split("/").map(decodeURIComponent);
    if (segments.length !== 1 || !segments[0]) return undefined;
    return { botID: segments[0] };
  } catch {
    return undefined;
  }
}

export function parsePluginMentionURI(uri: string): { pluginName: string } | undefined {
  if (!/^morning:\/\/plugins\//i.test(uri)) return undefined;
  try {
    const u = new URL(uri);
    if (u.hostname !== "plugins" || u.username || u.password || u.port || u.search || u.hash) return undefined;
    const segments = u.pathname.slice(1).split("/").map(decodeURIComponent);
    if (segments.length !== 1 || !segments[0]) return undefined;
    return { pluginName: segments[0] };
  } catch {
    return undefined;
  }
}

function resolveMentionAttrs(
  token: string,
  label: string,
  uri: string,
  metadataLookup?: PromptMentionMetadataLookup,
): PromptMentionAttrs | null {
  const meta = metadataLookup?.(uri);
  const bot = parseBotMentionURI(uri);
  if (bot) {
    return {
      token,
      label,
      uri,
      kind: "bot",
      avatarURL: meta?.avatarURL ?? "",
      channelID: "",
      sourceID: bot.botID,
    };
  }
  const plugin = parsePluginMentionURI(uri);
  if (plugin) {
    return {
      token,
      label,
      uri,
      kind: "plugin",
      avatarURL: "",
      channelID: "",
      sourceID: plugin.pluginName,
    };
  }
  const identity = parseIdentityReference(uri);
  if (identity) {
    return {
      token,
      label,
      uri,
      kind: identity.kind,
      avatarURL: meta?.avatarURL ?? "",
      channelID: meta?.channelID ?? identity.channelID,
      sourceID: meta?.sourceID ?? identity.sourceID,
    };
  }
  const schemeMatch = LIBRARY_MENTION_SCHEME_RE.exec(uri);
  if (schemeMatch && uri.length > schemeMatch[0].length) {
    return {
      token,
      label,
      uri,
      kind: inferLibraryKind(uri, meta),
      avatarURL: "",
      channelID: "",
      sourceID: "",
    };
  }
  return null;
}

/**
 * parsePromptSegments splits text into literal text spans and canonical mention tokens
 * (`@[Label](morning://...)`, `@[Label](library://...)`, and legacy `@[Label](workspace://...)`), supporting balanced parentheses
 * and percent-encoded URIs without spanning across nested `@[` / `[` openers or line breaks.
 */
export function parsePromptSegments(
  text: string,
  metadataLookup?: PromptMentionMetadataLookup,
): PromptSegment[] {
  if (!text) return [];
  if (!text.includes("@[")) return [{ type: "text", text }];

  const segments: PromptSegment[] = [];
  let cursor = 0;
  let i = 0;

  while (i < text.length) {
    const start = text.indexOf("@[", i);
    if (start < 0) break;

    const labelStart = start + 2;
    let labelEnd = labelStart;
    let nestedAtOpen = -1;
    let nestedBracket = false;
    while (labelEnd < text.length) {
      const ch = text[labelEnd];
      if (ch === "]" || ch === "\n" || ch === "\r") break;
      if (ch === "@" && text[labelEnd + 1] === "[") {
        nestedAtOpen = labelEnd;
        break;
      }
      if (ch === "[") {
        nestedBracket = true;
        break;
      }
      labelEnd += 1;
    }
    if (nestedAtOpen >= 0) {
      i = nestedAtOpen;
      continue;
    }
    if (
      nestedBracket ||
      labelEnd >= text.length ||
      text[labelEnd] !== "]" ||
      labelEnd === labelStart ||
      text[labelEnd + 1] !== "("
    ) {
      i = labelEnd > labelStart ? labelEnd : start + 2;
      continue;
    }

    const uriStart = labelEnd + 2;
    let uriEnd = uriStart;
    let depth = 0;
    let validURI = true;
    while (uriEnd < text.length) {
      const ch = text[uriEnd];
      if (ch === "\n" || ch === "\r" || /\s/.test(ch)) {
        validURI = false;
        break;
      }
      if (ch === "(") {
        depth += 1;
      } else if (ch === ")") {
        if (depth === 0) break;
        depth -= 1;
      }
      uriEnd += 1;
    }

    if (!validURI || uriEnd >= text.length || text[uriEnd] !== ")" || uriEnd === uriStart) {
      i = start + 2;
      continue;
    }

    const label = text.slice(labelStart, labelEnd);
    const uri = text.slice(uriStart, uriEnd);
    const token = text.slice(start, uriEnd + 1);
    const attrs = resolveMentionAttrs(token, label, uri, metadataLookup);
    if (!attrs) {
      i = uriEnd + 1;
      continue;
    }

    if (start > cursor) {
      segments.push({ type: "text", text: text.slice(cursor, start) });
    }
    segments.push({ type: "mention", attrs });
    cursor = uriEnd + 1;
    i = cursor;
  }

  if (cursor < text.length) {
    segments.push({ type: "text", text: text.slice(cursor) });
  }
  return segments;
}

function isCanonicalMentionURIPrefix(partial: string): boolean {
  if (!partial) return true;
  const lower = partial.toLowerCase();
  return (
    "morning://".startsWith(lower) ||
    lower.startsWith("morning://") ||
    "library://".startsWith(lower) ||
    lower.startsWith("library://") ||
    "workspace://".startsWith(lower) ||
    lower.startsWith("workspace://")
  );
}

/**
 * formatPromptPlainText renders canonical `@[Label](morning://...)`, `@[Title](library://...)`,
 * and legacy `@[Title](workspace://...)` mentions as `@Label` / `@Title` and gracefully cleans
 * truncated trailing `@[Label...` previews without disturbing ordinary text or non-mention Markdown links.
 */
export function formatPromptPlainText(text: string): string {
  if (!text || !text.includes("@[")) return text;

  const segments = parsePromptSegments(text);
  let out = segments
    .map((seg) => (seg.type === "mention" ? `@${seg.attrs.label}` : seg.text))
    .join("");

  const truncatedURI = /@\[([^[\]\r\n]+)\]\(([^)\s\r\n]*?)(\.\.\.|…)?$/.exec(out);
  if (truncatedURI && isCanonicalMentionURIPrefix(truncatedURI[2])) {
    const [, label, , ellipsis = ""] = truncatedURI;
    return `${out.slice(0, truncatedURI.index)}@${label}${ellipsis}`;
  }

  const truncatedBracket = /@\[([^[\]\r\n]+)\](\.\.\.|…)?$/.exec(out);
  if (truncatedBracket) {
    const [, label, ellipsis = ""] = truncatedBracket;
    return `${out.slice(0, truncatedBracket.index)}@${label}${ellipsis}`;
  }

  const truncatedLabel = /@\[([^[\]\r\n]+?)(\.\.\.|…)?$/.exec(out);
  if (truncatedLabel) {
    const [, label, ellipsis = ""] = truncatedLabel;
    return `${out.slice(0, truncatedLabel.index)}@${label}${ellipsis}`;
  }

  return out;
}
