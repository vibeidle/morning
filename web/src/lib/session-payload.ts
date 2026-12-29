import type { Session } from "./api";
import { PAYLOAD_LIMITS } from "./message-payload";

export type SessionChatType = "direct" | "group" | "channel" | "forum" | "bot";

export type PinnedMessageSummary = {
  messageID: string;
  senderName?: string;
  type?: string;
  content?: string;
  time?: string;
};

export type SessionPayload = {
  cwd?: string;
  chatType?: SessionChatType;
  handle?: string;
  description?: string;
  pinned?: boolean;
  muted?: boolean;
  archived?: boolean;
  unreadCount?: number;
  unreadMentionsCount?: number;
  lastReadMessageID?: string;
  memberCount?: number;
  onlineCount?: number;
  online?: boolean;
  pinnedMessages?: PinnedMessageSummary[];
  readOnlyReason?: string;
};

const CHAT_TYPES = new Set<SessionChatType>(["direct", "group", "channel", "forum", "bot"]);

function asObject(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

function asText(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value.trim() : undefined;
}

function asNonNegativeInt(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? Math.floor(value) : undefined;
}

function asBool(value: unknown): boolean | undefined {
  return typeof value === "boolean" ? value : undefined;
}

/** Narrow Session.payload to validated standard fields. */
export function sessionPayloadOf(payload: unknown): SessionPayload {
  const raw = asObject(payload);
  if (!raw) return {};
  const chatType = typeof raw.chatType === "string" && CHAT_TYPES.has(raw.chatType as SessionChatType)
    ? (raw.chatType as SessionChatType)
    : undefined;
  let pinnedMessages: PinnedMessageSummary[] | undefined;
  if (Array.isArray(raw.pinnedMessages)) {
    const out: PinnedMessageSummary[] = [];
    for (const item of raw.pinnedMessages) {
      if (out.length >= PAYLOAD_LIMITS.pinnedMessages) break;
      const obj = asObject(item);
      if (!obj) continue;
      const messageID = asText(obj.messageID);
      if (!messageID) continue;
      out.push({
        messageID,
        senderName: asText(obj.senderName),
        type: asText(obj.type),
        content: typeof obj.content === "string" && obj.content.trim() !== "" ? obj.content : undefined,
        time: asText(obj.time),
      });
    }
    if (out.length > 0) pinnedMessages = out;
  }
  return {
    cwd: asText(raw.cwd),
    chatType,
    handle: asText(raw.handle),
    description: asText(raw.description),
    pinned: asBool(raw.pinned),
    muted: asBool(raw.muted),
    archived: asBool(raw.archived),
    unreadCount: asNonNegativeInt(raw.unreadCount),
    unreadMentionsCount: asNonNegativeInt(raw.unreadMentionsCount),
    lastReadMessageID: asText(raw.lastReadMessageID),
    memberCount: asNonNegativeInt(raw.memberCount),
    onlineCount: asNonNegativeInt(raw.onlineCount),
    online: asBool(raw.online),
    pinnedMessages,
    readOnlyReason: asText(raw.readOnlyReason),
  };
}

/** Resolve the effective chat type, falling back to group when groupID is present and direct otherwise. */
export function resolveSessionChatType(session?: Pick<Session, "groupID" | "payload">): SessionChatType {
  if (!session) return "direct";
  const parsed = sessionPayloadOf(session.payload);
  if (parsed.chatType) return parsed.chatType;
  return session.groupID ? "group" : "direct";
}
