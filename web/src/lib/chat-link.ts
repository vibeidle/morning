import { chatText } from "@/locales/chat";
import { LocalizedError } from "@/locales/localized-error";

/** Keep the source's offset and fractional seconds intact when using a time boundary. */
export function chatTime(value: unknown): string | undefined {
  return typeof value === "string" && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value)
    && Number(value.slice(0, 4)) > 1 && Number.isFinite(Date.parse(value)) ? value : undefined;
}

/** Validate a YYYY-MM-DD calendar date token. */
export function chatDate(value: unknown): string | undefined {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return undefined;
  const [y, m, d] = value.split("-").map(Number);
  const dt = new Date(y, m - 1, d);
  return dt.getFullYear() === y && dt.getMonth() === m - 1 && dt.getDate() === d ? value : undefined;
}

export type ChatSearchParams = {
  message?: string;
  at?: string;
  date?: string;
  start?: string;
  end?: string;
  sender?: string;
  type?: string;
};

export function chatSearch(search: Record<string, unknown>): ChatSearchParams {
  const str = (v: unknown) => typeof v === "string" && v ? v : undefined;
  return {
    message: str(search.message),
    at: chatTime(search.at),
    date: chatDate(search.date),
    start: chatDate(search.start) ?? chatTime(search.start),
    end: chatDate(search.end) ?? chatTime(search.end),
    sender: str(search.sender),
    type: str(search.type),
  };
}

/** Router props preserve opaque source IDs and clear any previous message selection. */
export function chatLink({ channelID, sessionID, messageID, at }: { channelID: string; sessionID?: string; messageID?: string; at?: string }) {
  if (sessionID) return { to: "/chat/$channelID/$sessionID" as const, params: { channelID, sessionID }, search: { message: messageID || undefined, at: chatTime(at) } };
  return { to: "/channels/$channelID" as const, params: { channelID }, search: {} };
}

/** Parse each reference component independently so opaque session/message IDs stay intact. */
export function pluginMessage(ref: string) {
  const u = new URL(ref);
  const parts = u.pathname.slice(1).split("/");
  if (u.protocol !== "morning:" || u.hostname !== "channels" || u.search || u.hash || parts.length !== 5 || parts[1] !== "sessions" || parts[3] !== "messages") throw new LocalizedError(() => chatText.enterACompleteChannelSessionMessageReference);
  const [channelID, sessionID, messageID] = [parts[0], parts[2], parts[4]].map(decodeURIComponent);
  if (!channelID || !sessionID || !messageID) throw new LocalizedError(() => chatText.theMessageReferenceIsIncomplete);
  return { channelID, sessionID, messageID };
}
