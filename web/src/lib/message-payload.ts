import { parseFileReference } from "./file-reference";
/**
 * Readers for the standard message payload fields defined in internal/morning/model/payload.go.
 *
 * Content is the Channel-rendered Markdown text; payload holds the same facts as structured
 * fields. Every reader returns undefined when a field is absent or does not match, so callers
 * fall back to rendering content as Markdown. Nothing here interprets Channel-specific
 * payload keys: unrecognized shapes are simply not understood.
 */

export type Quote = { messageID?: string; senderID?: string; senderName?: string; time?: string; type?: string; content?: string };
export type Link = { url?: string; title?: string; description?: string; source?: string; thumbnail?: string };
export type Location = { latitude?: number; longitude?: number; name?: string; address?: string; scale?: number };
export type Contact = { contactID?: string; name?: string; avatar?: string };
export type Forward = { title?: string };
export type Payload = { quote?: Quote; link?: Link; location?: Location; contact?: Contact; forward?: Forward; transcript?: string };

function object(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined;
}

function count(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

/** payloadOf narrows a message payload to the standard fields it actually provides. */
export function payloadOf(payload: unknown): Payload {
  const raw = object(payload);
  if (!raw) return {};
  const quote = object(raw.quote);
  const link = object(raw.link);
  const location = object(raw.location);
  const contact = object(raw.contact);
  const forward = object(raw.forward);
  return {
    quote: quote && { messageID: text(quote.messageID), senderID: text(quote.senderID), senderName: text(quote.senderName), time: text(quote.time), type: text(quote.type), content: text(quote.content) },
    link: link && { url: httpURL(text(link.url)), title: text(link.title), description: text(link.description), source: text(link.source), thumbnail: mediaReference(text(link.thumbnail)) },
    location: location && { latitude: coordinate(location.latitude, 90), longitude: coordinate(location.longitude, 180), name: text(location.name), address: text(location.address), scale: count(location.scale) },
    contact: contact && { contactID: text(contact.contactID), name: text(contact.name), avatar: text(contact.avatar) },
    forward: forward && { title: text(forward.title) },
    transcript: text(raw.transcript),
  };
}

/** coordinate accepts a number in range; anything else means the point is unknown. */
function coordinate(value: unknown, limit: number): number | undefined {
  const n = count(value);
  return n === undefined || Math.abs(n) > limit ? undefined : n;
}

/** Preserve the complete reference after validating its file identity and description. */
export function mediaReference(url?: string): string | undefined {
 return url && parseFileReference(url) ? url : undefined;
}

/** httpURL accepts only absolute HTTP(S) links for opening in a new tab. */
export function httpURL(url?: string): string | undefined {
  return url && /^https?:\/\//i.test(url) ? url : undefined;
}

/** hostOf shows a URL by host; invalid URLs are shown as given. */
export function hostOf(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

/** durationText renders milliseconds as m:ss, or undefined when the duration is unknown. */
export function durationText(ms?: number): string | undefined {
  if (!ms || ms <= 0) return undefined;
  const total = Math.round(ms / 1000);
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, "0")}`;
}

/** OSM tile math for a point; zoom 15 shows street level. */
export function tileOf(lat: number, lng: number, zoom: number) {
  const n = 2 ** zoom;
  const x = ((lng + 180) / 360) * n;
  const rad = (lat * Math.PI) / 180;
  const y = ((1 - Math.log(Math.tan(rad) + 1 / Math.cos(rad)) / Math.PI) / 2) * n;
  return { x, y };
}
