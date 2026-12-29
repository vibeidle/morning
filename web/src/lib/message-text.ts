import type { Media, Message } from "./api";
import { payloadOf, type Entity, type Payload, type Quote } from "./message-payload";
import { shiftEntities } from "./rich-entities";

export type StrippedText = {
  text: string;
  strippedOffset: number;
};

type RawLine = {
  content: string;
  start: number;
  end: number;
  rawEnd: number;
};

function scanRawLines(raw: string): RawLine[] {
  const lines: RawLine[] = [];
  let start = 0;
  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i];
    if (ch === "\r" || ch === "\n") {
      const next = ch === "\r" && raw[i + 1] === "\n" ? i + 2 : i + 1;
      lines.push({ content: raw.slice(start, i), start, end: i, rawEnd: next });
      start = next;
      i = next - 1;
    }
  }
  if (start <= raw.length) {
    lines.push({ content: raw.slice(start), start, end: raw.length, rawEnd: raw.length });
  }
  return lines;
}

/**
 * Strip a leading standard-rendered quote blockquote from raw without rewriting CRLF,
 * returning an exact UTF-16 slice and its start offset so entity offsets stay aligned.
 */
export function withoutQuote(raw: string, quote: Quote): StrippedText {
  const lines = scanRawLines(raw);
  const first = lines[0]?.content ?? "";
  const header = /^> \[[^|]*\|(.*)\]$/.exec(first);
  if (!header) return { text: raw, strippedOffset: 0 };

  const attribution = [quote.senderName, quote.time]
    .filter(Boolean)
    .join(" ")
    .trim()
    .replace(/\r\n|\r|\n/g, " ")
    .replace(/[\\[\]]/g, "\\$&");
  const renderedAttribution =
    !quote.time && header[1] !== attribution
      ? header[1].replace(/ \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/, "")
      : header[1];
  if (attribution ? renderedAttribution !== attribution : !quote.content?.trim()) {
    return { text: raw, strippedOffset: 0 };
  }

  let end = 1;
  while (end < lines.length && lines[end].content.startsWith(">")) end += 1;
  const body = lines
    .slice(1, end)
    .map((line) => line.content.replace(/^> ?/, ""))
    .join("\n");
  const normalizedQuote = quote.content?.replace(/\r\n?/gu, "\n").trim() ?? "";
  if (normalizedQuote ? body !== normalizedQuote : end !== 2 || !/^\[.*\]$/.test(body)) {
    return { text: raw, strippedOffset: 0 };
  }

  const sliceStart = end < lines.length ? lines[end].start : raw.length;
  let trimStart = sliceStart;
  while (trimStart < raw.length && /\s/u.test(raw[trimStart])) trimStart += 1;
  let trimEnd = raw.length;
  while (trimEnd > trimStart && /\s/u.test(raw[trimEnd - 1])) trimEnd -= 1;
  return {
    text: raw.slice(trimStart, trimEnd),
    strippedOffset: trimStart,
  };
}

/** Parse a leading Channel-rendered quote block when structured payload.quote is absent (Markdown mode only). */
export function inlineQuote(text: string): { quote: Quote; text: string } | undefined {
  const lines = text.replace(/\r\n?/gu, "\n").split("\n");
  const header = /^\s*(>\s*)?\[([^\]|]+)\|([^\]]*)\]\s*$/u.exec(lines[0] ?? "");
  if (!header) return undefined;

  const isBlockquote = Boolean(header[1]);
  const attribution = header[3].trim();
  const timeMatch = /(?:^|\s)(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))$/u.exec(attribution);
  const time = timeMatch?.[1];
  const senderName = time ? attribution.slice(0, timeMatch!.index).trim() : attribution;
  let quoteLines: string[];
  let replyLines: string[];

  if (isBlockquote) {
    let end = 1;
    while (end < lines.length && /^\s*>/u.test(lines[end])) end += 1;
    quoteLines = lines.slice(1, end).map((line) => line.replace(/^\s*>\s?/u, ""));
    replyLines = lines.slice(end);
  } else {
    const separator = lines.indexOf("", 1);
    if (separator === -1) {
      quoteLines = lines.slice(1);
      replyLines = [];
    } else {
      quoteLines = lines.slice(1, separator);
      replyLines = lines.slice(separator + 1);
    }
  }

  return {
    quote: { senderName, time, type: "text", content: quoteLines.join("\n") },
    text: replyLines.join("\n").trim(),
  };
}

/** Read a short bracketed placeholder label such as [Image] or [Sticker]. */
export function bubbleLabel(content: string): string | undefined {
  return /^\[([^\]|\n]{1,16})\]$/.exec(content.trim())?.[1];
}

/** Read Markdown image alt text, such as a sticker label when bytes are unavailable. */
export function imageAlt(content: string): string | undefined {
  const alt = /!\[([^\]]*)\]\([^)\s]+\)/.exec(content.trim())?.[1]?.trim();
  return alt || undefined;
}

function escapeMarkdownTarget(target: string): string {
  return target
    .replace(/\\/g, "%5C")
    .replace(/ /g, "%20")
    .replace(/\(/g, "%28")
    .replace(/\)/g, "%29")
    .replace(/</g, "%3C")
    .replace(/>/g, "%3E")
    .replace(/\n/g, "%0A")
    .replace(/\r/g, "%0D");
}

function isMediaRefLine(line: string, mediaTargets: ReadonlySet<string>): boolean {
  const trimmed = line.trim();
  if (!trimmed || mediaTargets.size === 0) return false;
  if (mediaTargets.has(trimmed)) return true;
  const mdMatch = /^!?\[(?:\\.|[^\]])*\]\(([^)\s]+)\)$/u.exec(trimmed);
  if (!mdMatch) return false;
  return mediaTargets.has(mdMatch[1]);
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

function stripTranscriptBlock(text: string, transcript?: string): string {
  const needle = transcript?.trim();
  if (!needle) return text;
  const pattern = new RegExp(`(?:^|[\\r\\n]+)(?:Transcript:|转写[：:])[ \\t]*${escapeRegExp(needle)}(?=$|[\\r\\n]+)`, "u");
  const match = pattern.exec(text);
  if (!match) return text;
  const before = text.slice(0, match.index).replace(/[\r\n]+$/u, "");
  const after = text.slice(match.index + match[0].length).replace(/^[\r\n]+/u, "");
  if (before && after) return `${before}\n${after}`;
  return before || after;
}

export type ExtractedMediaCaption = {
  text: string;
  entities?: Entity[];
};

/**
 * Extract non-redundant caption text for media messages by removing the quote block,
 * matching multiline transcript blocks, attachment reference lines, and sole bracket placeholders.
 */
export function extractMediaCaption(
  rawContent: string,
  media: readonly Media[],
  payload: Payload,
): ExtractedMediaCaption {
  if (!rawContent) return { text: "", entities: payload.entities };
  const hasEntities = Array.isArray(payload.entities);
  let working = rawContent;
  let offset = 0;

  if (payload.quote) {
    const stripped = withoutQuote(working, payload.quote);
    working = stripped.text;
    offset = stripped.strippedOffset;
  } else if (!hasEntities) {
    const parsed = inlineQuote(working);
    if (parsed) {
      working = parsed.text;
    }
  }

  const afterTranscript = stripTranscriptBlock(working, payload.transcript);
  const transcriptChanged = afterTranscript !== working;
  working = afterTranscript;

  const mediaTargets = new Set<string>();
  for (const item of media) {
    if (!item.url) continue;
    mediaTargets.add(item.url);
    mediaTargets.add(escapeMarkdownTarget(item.url));
  }

  const scanned = scanRawLines(working);
  const keptFlags = scanned.map((line) => !isMediaRefLine(line.content, mediaTargets));
  let firstKept = 0;
  while (firstKept < scanned.length && (!keptFlags[firstKept] || scanned[firstKept].content.trim() === "")) {
    firstKept += 1;
  }
  let lastKept = scanned.length - 1;
  while (lastKept >= firstKept && (!keptFlags[lastKept] || scanned[lastKept].content.trim() === "")) {
    lastKept -= 1;
  }
  if (firstKept > lastKept) {
    return { text: "", entities: hasEntities ? [] : undefined };
  }

  let middleDropped = false;
  const keptLines: RawLine[] = [];
  for (let i = firstKept; i <= lastKept; i += 1) {
    if (!keptFlags[i]) {
      middleDropped = true;
      continue;
    }
    keptLines.push(scanned[i]);
  }

  if (keptLines.length === 1 && bubbleLabel(keptLines[0].content) !== undefined) {
    return { text: "", entities: hasEntities ? [] : undefined };
  }

  if (!transcriptChanged && !middleDropped) {
    const sliceStart = scanned[firstKept].start;
    const sliceEnd = scanned[lastKept].end;
    const text = working.slice(sliceStart, sliceEnd);
    return {
      text,
      entities: hasEntities ? shiftEntities(payload.entities, offset + sliceStart, text) : undefined,
    };
  }

  const joined = keptLines.map((l) => l.content).join("\n").trim();
  return {
    text: joined,
    entities: hasEntities ? [] : undefined,
  };
}

/** Build a compact one-line plain text summary for replies, pins, or copy output. */
export function messageSummaryText(
  message: { type?: string; content?: string; media?: Message["media"]; payload?: unknown },
  typeLabelFn?: (type: string) => string,
): string {
  const payload = payloadOf(message.payload);
  const raw = message.content?.trim() ?? "";
  const msgType = message.type ?? "";
  if (msgType === "voice" && payload.transcript) {
    return `[${typeLabelFn?.("voice") ?? "Voice"}] ${payload.transcript}`;
  }
  if (payload.poll?.question) {
    return `[${typeLabelFn?.("poll") ?? "Poll"}] ${payload.poll.question}`;
  }
  if (payload.link?.title) {
    return payload.link.title;
  }
  if (payload.notice?.title || payload.notice?.body) {
    return [payload.notice.title, payload.notice.body].filter(Boolean).join(": ");
  }
  if (payload.announcement?.title || payload.announcement?.content) {
    return [payload.announcement.title, payload.announcement.content].filter(Boolean).join(": ");
  }
  if (raw) {
    const cleaned = payload.quote ? withoutQuote(raw, payload.quote).text : raw;
    if (cleaned) return cleaned;
  }
  const firstMedia = message.media?.[0];
  if (firstMedia) {
    const label = typeLabelFn?.(firstMedia.type || msgType) ?? (firstMedia.type || msgType || "Media");
    return firstMedia.name ? `[${label}] ${firstMedia.name}` : `[${label}]`;
  }
  return `[${typeLabelFn?.(msgType) ?? (msgType || "Message")}]`;
}

/** Format the body of one message for clipboard copy, preserving real text before card summaries. */
export function formatMessageCopyBody(message: Message): string {
  const payload = payloadOf(message.payload);
  const raw = message.content?.trim() ?? "";
  const msgType = message.type || "text";
  if ((msgType === "text" || msgType === "mixed") && raw) {
    const cleaned = payload.quote ? withoutQuote(raw, payload.quote).text : raw;
    if (cleaned) return cleaned;
  }
  return messageSummaryText(message);
}

/** Format selected messages as chronological plain text for clipboard copy. */
export function formatSelectionText(messages: readonly Message[], formatTime: (raw?: string) => string): string {
  return messages
    .map((m) => {
      const sender = m.senderName || m.senderID || "Unknown";
      const time = formatTime(m.time);
      const header = time ? `${sender} ${time}` : sender;
      const body = formatMessageCopyBody(m);
      return `${header}\n${body}`;
    })
    .join("\n\n");
}

/** Format selected messages as chronological Markdown for clipboard copy. */
export function formatSelectionMarkdown(messages: readonly Message[], formatTime: (raw?: string) => string): string {
  return messages
    .map((m) => {
      const sender = m.senderName || m.senderID || "Unknown";
      const time = formatTime(m.time);
      const header = time ? `**${sender}** (${time})` : `**${sender}**`;
      const body = formatMessageCopyBody(m);
      return `${header}\n${body}`;
    })
    .join("\n\n");
}
