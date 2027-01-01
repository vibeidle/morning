export const BOT_AVATAR_MASCOTS = [
  "fox",
  "cat",
  "bear",
  "rabbit",
  "dog",
  "koala",
  "penguin",
  "duck",
  "owl",
  "frog",
  "octopus",
  "ghost",
  "cloud",
  "sun",
  "mushroom",
  "robot",
] as const;

export const BOT_AVATAR_COLORS = [
  "sand",
  "peach",
  "rose",
  "lavender",
  "sky",
  "teal",
  "mint",
  "slate",
  "cocoa",
  "charcoal",
] as const;

export type BotAvatarMascot = (typeof BOT_AVATAR_MASCOTS)[number];
export type BotAvatarColor = (typeof BOT_AVATAR_COLORS)[number];

export interface BotAvatarPreset {
  mascot: BotAvatarMascot;
  color: BotAvatarColor;
}

export type ResolvedBotAvatar =
  | { kind: "image"; src: string; fallback: BotAvatarPreset }
  | { kind: "preset"; preset: BotAvatarPreset };

const MASCOT_SET: ReadonlySet<string> = new Set(BOT_AVATAR_MASCOTS);
const COLOR_SET: ReadonlySet<string> = new Set(BOT_AVATAR_COLORS);

/** Computes a deterministic unsigned 32-bit FNV-1a hash for avatar seed mapping. */
export function fnv1a32(input: string): number {
  let hash = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  return hash >>> 0;
}

/** Deterministically maps a Bot identifier (or fallback name) to a built-in mascot and background color. */
export function defaultBotAvatarPreset(seed?: string): BotAvatarPreset {
  const normalized = (seed ?? "").trim();
  const h = fnv1a32(normalized);
  return {
    mascot: BOT_AVATAR_MASCOTS[h % BOT_AVATAR_MASCOTS.length],
    color: BOT_AVATAR_COLORS[(h >>> 8) % BOT_AVATAR_COLORS.length],
  };
}

/** Serializes a preset pair into the persisted bots.avatar format `preset:<mascot>/<color>`. */
export function formatBotAvatarPreset(preset: BotAvatarPreset): string {
  return `preset:${preset.mascot}/${preset.color}`;
}

/** Parses `preset:<mascot>/<color>` into a validated preset pair, returning null for other or unknown values. */
export function parseBotAvatarPreset(raw?: string): BotAvatarPreset | null {
  const trimmed = (raw ?? "").trim();
  if (!trimmed.startsWith("preset:")) return null;
  const rest = trimmed.slice("preset:".length);
  const slash = rest.indexOf("/");
  if (slash <= 0 || slash !== rest.lastIndexOf("/")) return null;
  const mascot = rest.slice(0, slash);
  const color = rest.slice(slash + 1);
  if (!MASCOT_SET.has(mascot) || !COLOR_SET.has(color)) return null;
  return { mascot: mascot as BotAvatarMascot, color: color as BotAvatarColor };
}

/** Checks whether raw avatar text is an external/plugin image URL (`https://`, `http://`, or root-relative `/`). */
export function isExternalBotAvatarUrl(raw?: string): boolean {
  const trimmed = (raw ?? "").trim();
  return /^(?:https?:\/\/|\/(?!\/))/i.test(trimmed);
}

/** Resolves a Bot's avatar field into either an image URL (with deterministic preset fallback) or a preset. */
export function resolveBotAvatar(input: {
  id?: string;
  avatar?: string;
  name?: string;
}): ResolvedBotAvatar {
  const seed = input.id?.trim() || input.name?.trim() || "";
  const fallback = defaultBotAvatarPreset(seed);
  const parsed = parseBotAvatarPreset(input.avatar);
  if (parsed) {
    return { kind: "preset", preset: parsed };
  }
  if (isExternalBotAvatarUrl(input.avatar)) {
    return { kind: "image", src: input.avatar!.trim(), fallback };
  }
  return { kind: "preset", preset: fallback };
}

/** Returns a random preset combination, avoiding an identical repeat of `exclude` when provided. */
export function randomBotAvatarPreset(exclude?: BotAvatarPreset): BotAvatarPreset {
  for (let attempt = 0; attempt < 6; attempt++) {
    const mascot = BOT_AVATAR_MASCOTS[Math.floor(Math.random() * BOT_AVATAR_MASCOTS.length)];
    const color = BOT_AVATAR_COLORS[Math.floor(Math.random() * BOT_AVATAR_COLORS.length)];
    if (!exclude || mascot !== exclude.mascot || color !== exclude.color) {
      return { mascot, color };
    }
  }
  const nextMascotIdx = exclude ? (BOT_AVATAR_MASCOTS.indexOf(exclude.mascot) + 1) % BOT_AVATAR_MASCOTS.length : 0;
  const nextColorIdx = exclude ? (BOT_AVATAR_COLORS.indexOf(exclude.color) + 1) % BOT_AVATAR_COLORS.length : 0;
  return {
    mascot: BOT_AVATAR_MASCOTS[nextMascotIdx],
    color: BOT_AVATAR_COLORS[nextColorIdx],
  };
}
