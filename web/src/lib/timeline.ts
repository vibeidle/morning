import type { Media, Message } from "./api";
import { payloadOf, type MediaHint, type Payload } from "./message-payload";
import type { SessionPayload } from "./session-payload";
import { parseTime } from "./utils";

const MEDIA_TYPES = new Set(["image", "sticker", "video", "voice", "file"]);
const NOTICE_TYPES = new Set(["system", "recall"]);

export type EnrichedMedia = {
  messageID: string;
  media: Media;
  hint?: MediaHint;
};

export type TimelineRow = {
  kind: "notice" | "message" | "album";
  key: string;
  primary: Message;
  messages: Message[];
  albumMedia: EnrichedMedia[];
  compact: boolean;
  showDayDivider: boolean;
  dayKey: string;
  showUnreadDivider: boolean;
};

/** Bind mediaHints[i] to message.media[i] before filtering out video covers or quoted references. */
export function enrichedMediaOf(message: Message, payload?: Payload): EnrichedMedia[] {
  const p = payload ?? payloadOf(message.payload);
  const hints = p.mediaHints;
  if (message.media?.length) {
    const bound: EnrichedMedia[] = message.media.map((m, idx) => ({
      messageID: message.id,
      media: m,
      hint: hints?.[idx],
    }));
    return withoutCoversEnriched(bound);
  }
  const content = message.content ?? "";
  if (MEDIA_TYPES.has(message.type) && content.startsWith("media://")) {
    return [{ messageID: message.id, media: { url: content, type: message.type }, hint: hints?.[0] }];
  }
  return [];
}

/** Drop image attachments that only serve as a sibling video cover while keeping bound hints aligned. */
export function withoutCoversEnriched(items: readonly EnrichedMedia[]): EnrichedMedia[] {
  const covers = new Set(
    items
      .filter((entry) => entry.media.type === "video" && entry.media.thumbnail)
      .map((entry) => entry.media.thumbnail),
  );
  if (covers.size === 0) return [...items];
  return items.filter((entry) => entry.media.type === "video" || !covers.has(entry.media.url));
}

/** Return the YYYY-MM-DD local calendar day key for a message timestamp. */
export function messageDayKey(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  return `${dt.getFullYear()}-${String(dt.getMonth() + 1).padStart(2, "0")}-${String(dt.getDate()).padStart(2, "0")}`;
}

/** Report whether a message renders as a centered system or recall notice line. */
export function isNoticeMessage(message: Message, payload?: Payload): boolean {
  if (NOTICE_TYPES.has(message.type)) return true;
  const p = payload ?? payloadOf(message.payload);
  return Boolean(p.meta?.recalled);
}

/** Report whether a message carries a group announcement card (breaks continuation grouping). */
export function isAnnouncementMessage(message: Message, payload?: Payload): boolean {
  const p = payload ?? payloadOf(message.payload);
  return Boolean(p.announcement);
}

/** Report whether consecutive messages from the same sender within five minutes should collapse headers. */
export function shouldGroupMessages(prev: Message | undefined, next: Message): boolean {
  if (!prev) return false;
  if (isNoticeMessage(prev) || isNoticeMessage(next)) return false;
  if (isAnnouncementMessage(prev) || isAnnouncementMessage(next)) return false;
  if (prev.senderID !== next.senderID || prev.isSelf !== next.isSelf) return false;
  const a = parseTime(prev.time);
  const b = parseTime(next.time);
  if (!a || !b) return false;
  if (messageDayKey(prev.time) !== messageDayKey(next.time)) return false;
  return b.getTime() - a.getTime() < 5 * 60_000;
}

function isAlbumEligible(message: Message, media: readonly EnrichedMedia[], payload: Payload): boolean {
  if (isNoticeMessage(message, payload) || payload.announcement) return false;
  if (!payload.meta?.albumID) return false;
  if (media.length === 0) return false;
  return media.every((entry) => entry.media.type === "image" || entry.media.type === "video");
}

/** Compute the first unread message ID once on session open from session payload. */
export function computeUnreadAnchorID(
  items: readonly Message[],
  sessionPayload: SessionPayload,
  options?: { atNewest?: boolean },
): string | undefined {
  if (items.length === 0) return undefined;
  if (sessionPayload.lastReadMessageID) {
    const idx = items.findIndex((m) => m.id === sessionPayload.lastReadMessageID);
    if (idx >= 0) {
      return idx + 1 < items.length ? items[idx + 1].id : undefined;
    }
  }
  if (options?.atNewest === false) return undefined;
  const unread = sessionPayload.unreadCount ?? 0;
  if (unread <= 0) return undefined;
  let seenNonSelf = 0;
  for (let i = items.length - 1; i >= 0; i -= 1) {
    if (!items[i].isSelf && !isNoticeMessage(items[i])) {
      seenNonSelf += 1;
      if (seenNonSelf === unread) return items[i].id;
    }
  }
  return undefined;
}

export type BuildTimelineResult = {
  rows: TimelineRow[];
  rowKeyByMessageID: Map<string, string>;
  albumKeyByMessageID: Map<string, string>;
};

/**
 * Group chronological messages into renderable rows with stable album keys,
 * day dividers, unread divider, and continuation flags.
 */
export function buildTimelineRows(
  items: readonly Message[],
  options?: {
    unreadBeforeMessageID?: string;
    prevAlbumKeyByMessageID?: ReadonlyMap<string, string>;
  },
): BuildTimelineResult {
  const unreadTarget = options?.unreadBeforeMessageID;
  const prevKeys = options?.prevAlbumKeyByMessageID;

  type PendingRow = {
    kind: "notice" | "message" | "album";
    albumBaseKey?: string;
    primary: Message;
    messages: Message[];
    albumMedia: EnrichedMedia[];
    showDayDivider: boolean;
    dayKey: string;
    showUnreadDivider: boolean;
  };

  const pending: PendingRow[] = [];

  for (let i = 0; i < items.length; i += 1) {
    const msg = items[i];
    const prevMsg = i > 0 ? items[i - 1] : undefined;
    const payload = payloadOf(msg.payload);
    const currentDay = messageDayKey(msg.time);
    const prevDay = prevMsg ? messageDayKey(prevMsg.time) : "";
    const showDayDivider = Boolean(currentDay && currentDay !== prevDay && i > 0);
    const showUnreadDivider = Boolean(unreadTarget && msg.id === unreadTarget);

    if (isNoticeMessage(msg, payload)) {
      pending.push({
        kind: "notice",
        primary: msg,
        messages: [msg],
        albumMedia: [],
        showDayDivider,
        dayKey: currentDay,
        showUnreadDivider,
      });
      continue;
    }

    const media = enrichedMediaOf(msg, payload);
    const albumID = payload.meta?.albumID;
    const eligible = isAlbumEligible(msg, media, payload);
    const prevRow = pending[pending.length - 1];

    if (
      eligible &&
      albumID &&
      !showDayDivider &&
      !showUnreadDivider &&
      prevRow &&
      prevRow.kind === "album" &&
      prevRow.albumBaseKey === `album:${msg.senderID ?? ""}:${albumID}` &&
      Boolean(prevRow.primary.isSelf) === Boolean(msg.isSelf)
    ) {
      prevRow.messages.push(msg);
      prevRow.albumMedia.push(...media);
      continue;
    }

    pending.push({
      kind: eligible && albumID ? "album" : "message",
      albumBaseKey: eligible && albumID ? `album:${msg.senderID ?? ""}:${albumID}` : undefined,
      primary: msg,
      messages: [msg],
      albumMedia: media,
      showDayDivider,
      dayKey: currentDay,
      showUnreadDivider,
    });
  }

  const baseKeyCounts = new Map<string, number>();
  for (const row of pending) {
    if (row.albumBaseKey) {
      baseKeyCounts.set(row.albumBaseKey, (baseKeyCounts.get(row.albumBaseKey) ?? 0) + 1);
    }
  }

  const usedKeys = new Set<string>();
  const rows: TimelineRow[] = [];
  const rowKeyByMessageID = new Map<string, string>();
  const albumKeyByMessageID = new Map<string, string>();

  for (let i = 0; i < pending.length; i += 1) {
    const entry = pending[i];
    const prevRow = i > 0 ? rows[i - 1] : undefined;
    let key = entry.primary.id;

    if (entry.kind === "album" && entry.albumBaseKey) {
      let reused: string | undefined;
      if (prevKeys) {
        for (const m of entry.messages) {
          const candidate = prevKeys.get(m.id);
          if (candidate && !usedKeys.has(candidate)) {
            reused = candidate;
            break;
          }
        }
      }
      const splitCount = baseKeyCounts.get(entry.albumBaseKey) ?? 1;
      if (reused) {
        key = reused;
      } else if (splitCount === 1 && !usedKeys.has(entry.albumBaseKey)) {
        key = entry.albumBaseKey;
      } else {
        key = `${entry.albumBaseKey}#${entry.primary.id}`;
      }
      for (const m of entry.messages) {
        albumKeyByMessageID.set(m.id, key);
      }
    }

    usedKeys.add(key);

    const compact =
      entry.kind !== "notice" &&
      !entry.showDayDivider &&
      !entry.showUnreadDivider &&
      Boolean(prevRow && shouldGroupMessages(prevRow.primary, entry.primary));

    const row: TimelineRow = {
      kind: entry.kind,
      key,
      primary: entry.primary,
      messages: entry.messages,
      albumMedia: entry.albumMedia,
      compact,
      showDayDivider: entry.showDayDivider,
      dayKey: entry.dayKey,
      showUnreadDivider: entry.showUnreadDivider,
    };

    rows.push(row);
    for (const m of entry.messages) {
      rowKeyByMessageID.set(m.id, entry.primary.id);
    }
  }

  return { rows, rowKeyByMessageID, albumKeyByMessageID };
}

/** Pick the message inside a row that replies should anchor to (first with text, else primary). */
export function replyTargetOfRow(row: TimelineRow): Message {
  for (const m of row.messages) {
    if (m.content?.trim()) return m;
  }
  return row.primary;
}
