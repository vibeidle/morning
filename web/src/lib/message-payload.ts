import type { Message } from "./api";
import { parseFileReference } from "./file-reference";

/** Maximum counts accepted when reading untrusted message payloads. */
export const PAYLOAD_LIMITS = {
  entities: 1000,
  waveform: 48,
  pollOptions: 30,
  reactions: 50,
  noticeFields: 12,
  keyboardRows: 10,
  keyboardCols: 8,
  pinnedMessages: 50,
  forwardDepth: 8,
} as const;

export type EntityType =
  | "bold"
  | "italic"
  | "underline"
  | "strikethrough"
  | "code"
  | "pre"
  | "blockquote"
  | "spoiler"
  | "link"
  | "mention"
  | "hashtag"
  | "command"
  | "emoji";

export type Entity = {
  type: EntityType;
  offset: number;
  length: number;
  url?: string;
  language?: string;
  contactID?: string;
  image?: string;
};

export type Quote = {
  messageID?: string;
  senderID?: string;
  senderName?: string;
  time?: string;
  type?: string;
  content?: string;
  sessionID?: string;
  sessionName?: string;
  excerpt?: boolean;
  entities?: Entity[];
  thumbnail?: string;
  deleted?: boolean;
};

export type LinkKind = "article" | "video" | "live" | "product" | "post" | "music" | "app";
export type LiveStatus = "live" | "ended" | "scheduled";

export type LinkAuthor = {
  name?: string;
  handle?: string;
  avatar?: string;
};

export type LinkMetrics = {
  views?: number;
  likes?: number;
  comments?: number;
  shares?: number;
  viewers?: number;
  sold?: number;
};

export type Link = {
  url?: string;
  title?: string;
  description?: string;
  source?: string;
  thumbnail?: string;
  kind?: LinkKind;
  author?: LinkAuthor;
  icon?: string;
  durationMs?: number;
  aspectRatio?: number;
  price?: string;
  status?: LiveStatus;
  metrics?: LinkMetrics;
};

export type Location = {
  latitude?: number;
  longitude?: number;
  name?: string;
  address?: string;
  scale?: number;
  liveUntil?: string;
};

export type ContactKind = "user" | "bot" | "group" | "channel" | "organization";

export type Contact = {
  contactID?: string;
  name?: string;
  avatar?: string;
  handle?: string;
  description?: string;
  kind?: ContactKind;
};

export type Forward = {
  title?: string;
  count?: number;
};

export type ForwardOrigin = {
  senderID?: string;
  senderName?: string;
  senderHandle?: string;
  sessionID?: string;
  sessionName?: string;
  messageID?: string;
  time?: string;
};

export type MediaHintPresentation = "note" | "animation";

export type MediaHint = {
  presentation?: MediaHintPresentation;
  spoiler?: boolean;
  waveform?: number[];
  preview?: string;
};

export type Reaction = {
  emoji?: string;
  image?: string;
  name?: string;
  count: number;
  chosen?: boolean;
};

export type PollOption = {
  id: string;
  text: string;
  votes?: number;
  chosen?: boolean;
  correct?: boolean;
};

export type Poll = {
  id?: string;
  question: string;
  options: PollOption[];
  multiple?: boolean;
  quiz?: boolean;
  anonymous?: boolean;
  closed?: boolean;
  closesAt?: string;
  totalVoters?: number;
  explanation?: string;
};

export type KeyboardButtonKind = "url" | "copy" | "callback";

export type KeyboardButton = {
  text: string;
  kind: KeyboardButtonKind;
  url?: string;
  copyText?: string;
};

export type NoticeLevel = "info" | "success" | "warning" | "error";

export type NoticeField = {
  label: string;
  value: string;
  unit?: string;
};

export type Notice = {
  appName?: string;
  icon?: string;
  level?: NoticeLevel;
  title?: string;
  body?: string;
  fields?: NoticeField[];
  url?: string;
  urlLabel?: string;
};

export type Announcement = {
  title?: string;
  content?: string;
};

export type CallKind = "voice" | "video";
export type CallStatus = "completed" | "missed" | "declined" | "canceled" | "busy" | "ongoing";

export type Call = {
  kind: CallKind;
  status: CallStatus;
  durationMs?: number;
  participants?: number;
};

export type PaymentKind = "red_packet" | "transfer" | "request" | "refund" | "payment";
export type PaymentStatus = "pending" | "accepted" | "opened" | "refunded" | "expired";

export type Payment = {
  kind: PaymentKind;
  amount?: string;
  currency?: string;
  note?: string;
  status?: PaymentStatus;
};

export type PostComments = {
  count: number;
  sessionID?: string;
  messageID?: string;
};

export type Post = {
  views?: number;
  forwards?: number;
  author?: string;
  comments?: PostComments;
};

export type EventActor = {
  id?: string;
  name?: string;
};

export type SystemEvent = {
  kind: string;
  actor?: EventActor;
  targets?: EventActor[];
  title?: string;
  messageID?: string;
  durationMs?: number;
};

export type SenderRole = "owner" | "admin";

export type Sender = {
  handle?: string;
  avatar?: string;
  role?: SenderRole;
  title?: string;
  bot?: boolean;
};

export type DeliveryStatus = "sending" | "sent" | "delivered" | "read" | "failed";

export type Meta = {
  editedAt?: string;
  pinned?: boolean;
  delivery?: DeliveryStatus;
  albumID?: string;
  recalled?: boolean;
};

export type Payload = {
  quote?: Quote;
  link?: Link;
  location?: Location;
  contact?: Contact;
  forward?: Forward;
  transcript?: string;
  transcriptState?: "pending" | "failed";
  entities?: Entity[];
  forwardOrigin?: ForwardOrigin;
  mediaHints?: MediaHint[];
  reactions?: Reaction[];
  poll?: Poll;
  inlineKeyboard?: KeyboardButton[][];
  notice?: Notice;
  announcement?: Announcement;
  call?: Call;
  payment?: Payment;
  post?: Post;
  event?: SystemEvent;
  sender?: Sender;
  meta?: Meta;
};

const ENTITY_TYPES = new Set<EntityType>([
  "bold",
  "italic",
  "underline",
  "strikethrough",
  "code",
  "pre",
  "blockquote",
  "spoiler",
  "link",
  "mention",
  "hashtag",
  "command",
  "emoji",
]);
const LINK_KINDS = new Set<LinkKind>(["article", "video", "live", "product", "post", "music", "app"]);
const LIVE_STATUSES = new Set<LiveStatus>(["live", "ended", "scheduled"]);
const CONTACT_KINDS = new Set<ContactKind>(["user", "bot", "group", "channel", "organization"]);
const MEDIA_PRESENTATIONS = new Set<MediaHintPresentation>(["note", "animation"]);
const KEYBOARD_KINDS = new Set<KeyboardButtonKind>(["url", "copy", "callback"]);
const NOTICE_LEVELS = new Set<NoticeLevel>(["info", "success", "warning", "error"]);
const CALL_KINDS = new Set<CallKind>(["voice", "video"]);
const CALL_STATUSES = new Set<CallStatus>(["completed", "missed", "declined", "canceled", "busy", "ongoing"]);
const PAYMENT_KINDS = new Set<PaymentKind>(["red_packet", "transfer", "request", "refund", "payment"]);
const PAYMENT_STATUSES = new Set<PaymentStatus>(["pending", "accepted", "opened", "refunded", "expired"]);
const SENDER_ROLES = new Set<SenderRole>(["owner", "admin"]);
const DELIVERY_STATUSES = new Set<DeliveryStatus>(["sending", "sent", "delivered", "read", "failed"]);

function asObject(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

function asText(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined;
}

function asFiniteNumber(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function asNonNegativeInt(value: unknown): number | undefined {
  const n = asFiniteNumber(value);
  return n !== undefined && n >= 0 ? Math.floor(n) : undefined;
}

function asBool(value: unknown): boolean | undefined {
  return typeof value === "boolean" ? value : undefined;
}

function asEnum<T extends string>(value: unknown, allowed: ReadonlySet<T>): T | undefined {
  return typeof value === "string" && allowed.has(value as T) ? (value as T) : undefined;
}

function coordinate(value: unknown, limit: number): number | undefined {
  const n = asFiniteNumber(value);
  return n === undefined || Math.abs(n) > limit ? undefined : n;
}

/** Preserve a validated media:// reference only. */
export function mediaReference(url?: string): string | undefined {
  return url && parseFileReference(url) ? url : undefined;
}

/** Accept only absolute HTTP(S) URLs for external links and contact avatars. */
export function httpURL(url?: string): string | undefined {
  if (!url || !/^https?:\/\//i.test(url)) return undefined;
  try {
    const parsed = new URL(url);
    return parsed.protocol === "http:" || parsed.protocol === "https:" ? url : undefined;
  } catch {
    return undefined;
  }
}

/** Validate an image URL that permits either a media:// reference or an HTTP(S) URL (contact.avatar only). */
export function contactAvatarURL(url?: string): string | undefined {
  return mediaReference(url) ?? httpURL(url);
}

/** Show a URL by host; invalid URLs are shown as given. */
export function hostOf(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

/** Render milliseconds as m:ss or h:mm:ss, or undefined when unknown. */
export function durationText(ms?: number): string | undefined {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return undefined;
  const total = Math.round(ms / 1000);
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const seconds = total % 60;
  if (hours > 0) return `${hours}:${String(minutes).padStart(2, "0")}:${String(seconds).padStart(2, "0")}`;
  return `${minutes}:${String(seconds).padStart(2, "0")}`;
}

/** OSM tile math for a point; zoom 15 shows street level. */
export function tileOf(lat: number, lng: number, zoom: number) {
  const n = 2 ** zoom;
  const x = ((lng + 180) / 360) * n;
  const rad = (lat * Math.PI) / 180;
  const y = ((1 - Math.log(Math.tan(rad) + 1 / Math.cos(rad)) / Math.PI) / 2) * n;
  return { x, y };
}

function parseEntities(raw: unknown): Entity[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const out: Entity[] = [];
  for (const item of raw) {
    if (out.length >= PAYLOAD_LIMITS.entities) break;
    const obj = asObject(item);
    if (!obj) continue;
    const type = asEnum(obj.type, ENTITY_TYPES);
    const offset = asNonNegativeInt(obj.offset);
    const length = asFiniteNumber(obj.length);
    if (!type || offset === undefined || length === undefined || length <= 0) continue;
    const entity: Entity = {
      type,
      offset,
      length: Math.floor(length),
    };
    const url = httpURL(asText(obj.url));
    if (url) entity.url = url;
    const language = asText(obj.language);
    if (language) entity.language = language;
    const contactID = asText(obj.contactID);
    if (contactID) entity.contactID = contactID;
    const image = mediaReference(asText(obj.image));
    if (image) entity.image = image;
    out.push(entity);
  }
  return out;
}

function downsampleWaveform(raw: unknown): number[] | undefined {
  if (!Array.isArray(raw) || raw.length === 0) return undefined;
  const nums: number[] = [];
  for (const v of raw) {
    const n = asFiniteNumber(v);
    if (n !== undefined) nums.push(Math.max(0, Math.min(100, Math.round(n))));
  }
  if (nums.length === 0) return undefined;
  if (nums.length <= PAYLOAD_LIMITS.waveform) return nums;
  const out: number[] = [];
  const step = nums.length / PAYLOAD_LIMITS.waveform;
  for (let i = 0; i < PAYLOAD_LIMITS.waveform; i += 1) {
    const start = Math.floor(i * step);
    const end = Math.max(start + 1, Math.floor((i + 1) * step));
    let peak = 0;
    for (let j = start; j < end && j < nums.length; j += 1) {
      if (nums[j] > peak) peak = nums[j];
    }
    out.push(peak);
  }
  return out;
}

function parseQuote(raw: unknown): Quote | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const quote: Quote = {
    messageID: asText(obj.messageID),
    senderID: asText(obj.senderID),
    senderName: asText(obj.senderName),
    time: asText(obj.time),
    type: asText(obj.type),
    content: asText(obj.content),
    sessionID: asText(obj.sessionID),
    sessionName: asText(obj.sessionName),
    excerpt: asBool(obj.excerpt),
    entities: parseEntities(obj.entities),
    thumbnail: mediaReference(asText(obj.thumbnail)),
    deleted: asBool(obj.deleted),
  };
  if (
    !quote.messageID &&
    !quote.senderID &&
    !quote.senderName &&
    !quote.content &&
    !quote.type &&
    !quote.thumbnail &&
    !quote.deleted
  ) {
    return undefined;
  }
  return quote;
}

function parseLink(raw: unknown): Link | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const authorObj = asObject(obj.author);
  const author: LinkAuthor | undefined = authorObj
    ? {
        name: asText(authorObj.name),
        handle: asText(authorObj.handle),
        avatar: mediaReference(asText(authorObj.avatar)),
      }
    : undefined;
  const metricsObj = asObject(obj.metrics);
  const metrics: LinkMetrics | undefined = metricsObj
    ? {
        views: asNonNegativeInt(metricsObj.views),
        likes: asNonNegativeInt(metricsObj.likes),
        comments: asNonNegativeInt(metricsObj.comments),
        shares: asNonNegativeInt(metricsObj.shares),
        viewers: asNonNegativeInt(metricsObj.viewers),
        sold: asNonNegativeInt(metricsObj.sold),
      }
    : undefined;
  const hasAuthor = Boolean(author && (author.name || author.handle || author.avatar));
  const hasMetrics = Boolean(
    metrics &&
      (metrics.views !== undefined ||
        metrics.likes !== undefined ||
        metrics.comments !== undefined ||
        metrics.shares !== undefined ||
        metrics.viewers !== undefined ||
        metrics.sold !== undefined),
  );
  const aspect = asFiniteNumber(obj.aspectRatio);
  const kind = asEnum(obj.kind, LINK_KINDS);
  const link: Link = {
    url: httpURL(asText(obj.url)),
    title: asText(obj.title),
    description: asText(obj.description),
    source: asText(obj.source),
    thumbnail: mediaReference(asText(obj.thumbnail)),
    kind,
    author: hasAuthor ? author : undefined,
    icon: mediaReference(asText(obj.icon)),
    durationMs: asNonNegativeInt(obj.durationMs),
    aspectRatio: aspect !== undefined && aspect > 0 ? aspect : undefined,
    price: asText(obj.price),
    status: kind === "live" ? asEnum(obj.status, LIVE_STATUSES) : undefined,
    metrics: hasMetrics ? metrics : undefined,
  };
  return hasValidLinkCard(link) ? link : undefined;
}

function parseLocation(raw: unknown): Location | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const loc: Location = {
    latitude: coordinate(obj.latitude, 90),
    longitude: coordinate(obj.longitude, 180),
    name: asText(obj.name),
    address: asText(obj.address),
    scale: asFiniteNumber(obj.scale),
    liveUntil: asText(obj.liveUntil),
  };
  return hasValidLocationCard(loc) ? loc : undefined;
}

function parseContact(raw: unknown): Contact | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const contact: Contact = {
    contactID: asText(obj.contactID),
    name: asText(obj.name),
    avatar: contactAvatarURL(asText(obj.avatar)),
    handle: asText(obj.handle),
    description: asText(obj.description),
    kind: asEnum(obj.kind, CONTACT_KINDS),
  };
  return hasValidContactCard(contact) ? contact : undefined;
}

function parseForward(raw: unknown): Forward | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const title = asText(obj.title);
  const count = asNonNegativeInt(obj.count);
  if (!title && count === undefined) return undefined;
  return { title, count };
}

function parseForwardOrigin(raw: unknown): ForwardOrigin | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const origin: ForwardOrigin = {
    senderID: asText(obj.senderID),
    senderName: asText(obj.senderName),
    senderHandle: asText(obj.senderHandle),
    sessionID: asText(obj.sessionID),
    sessionName: asText(obj.sessionName),
    messageID: asText(obj.messageID),
    time: asText(obj.time),
  };
  if (!origin.senderName && !origin.senderHandle && !origin.senderID && !origin.sessionName) return undefined;
  return origin;
}

function parseMediaHints(raw: unknown): MediaHint[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  return raw.map((item): MediaHint => {
    const obj = asObject(item);
    if (!obj) return {};
    return {
      presentation: asEnum(obj.presentation, MEDIA_PRESENTATIONS),
      spoiler: asBool(obj.spoiler),
      waveform: downsampleWaveform(obj.waveform),
      preview: mediaReference(asText(obj.preview)),
    };
  });
}

function parseReactions(raw: unknown): Reaction[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const out: Reaction[] = [];
  for (const item of raw) {
    if (out.length >= PAYLOAD_LIMITS.reactions) break;
    const obj = asObject(item);
    if (!obj) continue;
    const count = asNonNegativeInt(obj.count);
    const emoji = asText(obj.emoji);
    const image = mediaReference(asText(obj.image));
    if (count === undefined || count <= 0 || (!emoji && !image)) continue;
    out.push({
      emoji,
      image,
      name: asText(obj.name),
      count,
      chosen: asBool(obj.chosen),
    });
  }
  return out.length > 0 ? out : undefined;
}

function parsePoll(raw: unknown): Poll | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const question = asText(obj.question);
  if (!question || !Array.isArray(obj.options)) return undefined;
  const options: PollOption[] = [];
  for (const item of obj.options) {
    if (options.length >= PAYLOAD_LIMITS.pollOptions) break;
    const o = asObject(item);
    if (!o) continue;
    const id = asText(o.id);
    const text = asText(o.text);
    if (!id || !text) continue;
    options.push({
      id,
      text,
      votes: asNonNegativeInt(o.votes),
      chosen: asBool(o.chosen),
      correct: asBool(o.correct),
    });
  }
  if (options.length === 0) return undefined;
  return {
    id: asText(obj.id),
    question,
    options,
    multiple: asBool(obj.multiple),
    quiz: asBool(obj.quiz),
    anonymous: asBool(obj.anonymous),
    closed: asBool(obj.closed),
    closesAt: asText(obj.closesAt),
    totalVoters: asNonNegativeInt(obj.totalVoters),
    explanation: asText(obj.explanation),
  };
}

function parseInlineKeyboard(raw: unknown): KeyboardButton[][] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const rows: KeyboardButton[][] = [];
  for (const rowRaw of raw) {
    if (rows.length >= PAYLOAD_LIMITS.keyboardRows) break;
    if (!Array.isArray(rowRaw)) continue;
    const buttons: KeyboardButton[] = [];
    for (const item of rowRaw) {
      if (buttons.length >= PAYLOAD_LIMITS.keyboardCols) break;
      const obj = asObject(item);
      if (!obj) continue;
      const text = asText(obj.text);
      const kind = asEnum(obj.kind, KEYBOARD_KINDS);
      if (!text || !kind) continue;
      buttons.push({
        text,
        kind,
        url: kind === "url" ? httpURL(asText(obj.url)) : undefined,
        copyText: kind === "copy" ? asText(obj.copyText) : undefined,
      });
    }
    if (buttons.length > 0) rows.push(buttons);
  }
  return rows.length > 0 ? rows : undefined;
}

function parseNotice(raw: unknown): Notice | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const fields: NoticeField[] = [];
  if (Array.isArray(obj.fields)) {
    for (const item of obj.fields) {
      if (fields.length >= PAYLOAD_LIMITS.noticeFields) break;
      const f = asObject(item);
      if (!f) continue;
      const label = asText(f.label) ?? "";
      const value = asText(f.value) ?? "";
      if (!label && !value) continue;
      fields.push({ label, value, unit: asText(f.unit) });
    }
  }
  const notice: Notice = {
    appName: asText(obj.appName),
    icon: mediaReference(asText(obj.icon)),
    level: asEnum(obj.level, NOTICE_LEVELS),
    title: asText(obj.title),
    body: asText(obj.body),
    fields: fields.length > 0 ? fields : undefined,
    url: httpURL(asText(obj.url)),
    urlLabel: asText(obj.urlLabel),
  };
  return hasValidNoticeCard(notice) ? notice : undefined;
}

function parseAnnouncement(raw: unknown): Announcement | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const ann: Announcement = {
    title: asText(obj.title),
    content: asText(obj.content),
  };
  return hasValidAnnouncementCard(ann) ? ann : undefined;
}

function parseCall(raw: unknown): Call | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const kind = asEnum(obj.kind, CALL_KINDS);
  const status = asEnum(obj.status, CALL_STATUSES);
  if (!kind || !status) return undefined;
  return {
    kind,
    status,
    durationMs: asNonNegativeInt(obj.durationMs),
    participants: asNonNegativeInt(obj.participants),
  };
}

function parsePayment(raw: unknown): Payment | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const kind = asEnum(obj.kind, PAYMENT_KINDS);
  if (!kind) return undefined;
  return {
    kind,
    amount: asText(obj.amount),
    currency: asText(obj.currency),
    note: asText(obj.note),
    status: asEnum(obj.status, PAYMENT_STATUSES),
  };
}

function parsePost(raw: unknown): Post | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const commentsObj = asObject(obj.comments);
  const commentsCount = commentsObj ? asNonNegativeInt(commentsObj.count) : undefined;
  const comments: PostComments | undefined =
    commentsCount !== undefined
      ? {
          count: commentsCount,
          sessionID: asText(commentsObj?.sessionID),
          messageID: asText(commentsObj?.messageID),
        }
      : undefined;
  const post: Post = {
    views: asNonNegativeInt(obj.views),
    forwards: asNonNegativeInt(obj.forwards),
    author: asText(obj.author),
    comments,
  };
  if (post.views === undefined && post.forwards === undefined && !post.author && !post.comments) return undefined;
  return post;
}

function parseActor(raw: unknown): EventActor | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const id = asText(obj.id);
  const name = asText(obj.name);
  if (!id && !name) return undefined;
  return { id, name };
}

function parseEvent(raw: unknown): SystemEvent | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const kind = asText(obj.kind);
  if (!kind) return undefined;
  const targets: EventActor[] = [];
  if (Array.isArray(obj.targets)) {
    for (const t of obj.targets) {
      const actor = parseActor(t);
      if (actor) targets.push(actor);
    }
  }
  return {
    kind,
    actor: parseActor(obj.actor),
    targets: targets.length > 0 ? targets : undefined,
    title: asText(obj.title),
    messageID: asText(obj.messageID),
    durationMs: asNonNegativeInt(obj.durationMs),
  };
}

function parseSender(raw: unknown): Sender | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const sender: Sender = {
    handle: asText(obj.handle),
    avatar: mediaReference(asText(obj.avatar)),
    role: asEnum(obj.role, SENDER_ROLES),
    title: asText(obj.title),
    bot: asBool(obj.bot),
  };
  if (!sender.handle && !sender.avatar && !sender.role && !sender.title && !sender.bot) return undefined;
  return sender;
}

function parseMeta(raw: unknown): Meta | undefined {
  const obj = asObject(raw);
  if (!obj) return undefined;
  const meta: Meta = {
    editedAt: asText(obj.editedAt),
    pinned: asBool(obj.pinned),
    delivery: asEnum(obj.delivery, DELIVERY_STATUSES),
    albumID: asText(obj.albumID),
    recalled: asBool(obj.recalled),
  };
  if (!meta.editedAt && !meta.pinned && !meta.delivery && !meta.albumID && !meta.recalled) return undefined;
  return meta;
}

/** Check whether a link payload carries enough data to render a link card. */
export function hasValidLinkCard(link?: Link): link is Link {
  return Boolean(link && (link.url || link.title));
}

/** Check whether a location payload carries coordinates or a readable place label. */
export function hasValidLocationCard(loc?: Location): loc is Location {
  if (!loc) return false;
  const knownCoords = loc.latitude !== undefined && loc.longitude !== undefined && (loc.latitude !== 0 || loc.longitude !== 0);
  return Boolean(knownCoords || loc.name || loc.address);
}

/** Check whether a contact payload carries an identity or display name. */
export function hasValidContactCard(contact?: Contact): contact is Contact {
  return Boolean(contact && (contact.name || contact.contactID));
}

/** Check whether a message renders a merged forward card (driven by submessages or forward type). */
export function hasValidForwardCard(message: Pick<Message, "type" | "submessages">, forward?: Forward): boolean {
  const count = message.submessages?.length ?? 0;
  if (message.type === "forward") return count > 0 || Boolean(forward?.title);
  return count > 0;
}

/** Return the best known total record count for a merged forward card. */
export function forwardRecordCount(message: Pick<Message, "submessages" | "submessageCount">, forward?: Forward): number {
  if (forward?.count !== undefined) return forward.count;
  if (typeof message.submessageCount === "number" && message.submessageCount > 0) return message.submessageCount;
  return message.submessages?.length ?? 0;
}

/** Check whether a poll payload has a question and at least one valid option. */
export function hasValidPollCard(poll?: Poll): poll is Poll {
  return Boolean(poll && poll.question && poll.options.length > 0);
}

/** Check whether a notice payload carries at least one displayable field. */
export function hasValidNoticeCard(notice?: Notice): notice is Notice {
  return Boolean(notice && (notice.title || notice.body || notice.appName || (notice.fields && notice.fields.length > 0)));
}

/** Check whether an announcement payload carries a title or body. */
export function hasValidAnnouncementCard(ann?: Announcement): ann is Announcement {
  return Boolean(ann && (ann.title || ann.content));
}

/** Check whether a call payload has valid kind and status. */
export function hasValidCallCard(call?: Call): call is Call {
  return Boolean(call && call.kind && call.status);
}

/** Check whether a payment payload has a valid kind. */
export function hasValidPaymentCard(payment?: Payment): payment is Payment {
  return Boolean(payment && payment.kind);
}

/** Report whether a message carries any valid structured card. */
export function hasAnyStructuredCard(message: Pick<Message, "type" | "submessages">, payload: Payload): boolean {
  return Boolean(
    hasValidLinkCard(payload.link) ||
      hasValidLocationCard(payload.location) ||
      hasValidContactCard(payload.contact) ||
      hasValidForwardCard(message, payload.forward) ||
      hasValidPollCard(payload.poll) ||
      hasValidNoticeCard(payload.notice) ||
      hasValidAnnouncementCard(payload.announcement) ||
      hasValidCallCard(payload.call) ||
      hasValidPaymentCard(payload.payment),
  );
}

/** Narrow an arbitrary message payload to validated standard fields without discarding valid siblings. */
export function payloadOf(payload: unknown): Payload {
  const raw = asObject(payload);
  if (!raw) return {};
  const transcriptState = raw.transcriptState === "pending" || raw.transcriptState === "failed" ? raw.transcriptState : undefined;
  return {
    quote: parseQuote(raw.quote),
    link: parseLink(raw.link),
    location: parseLocation(raw.location),
    contact: parseContact(raw.contact),
    forward: parseForward(raw.forward),
    transcript: asText(raw.transcript),
    transcriptState,
    entities: parseEntities(raw.entities),
    forwardOrigin: parseForwardOrigin(raw.forwardOrigin),
    mediaHints: parseMediaHints(raw.mediaHints),
    reactions: parseReactions(raw.reactions),
    poll: parsePoll(raw.poll),
    inlineKeyboard: parseInlineKeyboard(raw.inlineKeyboard),
    notice: parseNotice(raw.notice),
    announcement: parseAnnouncement(raw.announcement),
    call: parseCall(raw.call),
    payment: parsePayment(raw.payment),
    post: parsePost(raw.post),
    event: parseEvent(raw.event),
    sender: parseSender(raw.sender),
    meta: parseMeta(raw.meta),
  };
}

/** Read an optional handle from Contact.payload. */
export function contactHandleOf(payload: unknown): string | undefined {
  const obj = asObject(payload);
  return obj ? asText(obj.handle) : undefined;
}

/** Read an optional custom role/title from GroupMember.payload. */
export function memberTitleOf(payload: unknown): string | undefined {
  const obj = asObject(payload);
  return obj ? asText(obj.title) : undefined;
}
