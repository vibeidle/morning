export type ModelCapabilitiesLike = {
  thinking?: boolean;
  reasoningLevels?: readonly string[] | null;
  inputModalities?: readonly string[] | null;
  assumed?: readonly string[] | null;
};

/** Canonical 7-level wire reasoning vocabulary ordered weakest-first, matching backend internal/llm/resolve.go. */
export const REASONING_LEVEL_ORDER = [
  "off",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
] as const;

export type WireReasoningLevel = (typeof REASONING_LEVEL_ORDER)[number];
export type ReasoningPreference = "" | WireReasoningLevel;

/** Legacy 4-level fallback for thinking models without declared levels, matching backend defaultAssumedReasoningLevels. */
export const DEFAULT_ASSUMED_REASONING_LEVELS: readonly WireReasoningLevel[] = [
  "off",
  "low",
  "medium",
  "high",
];

export const ATTACHMENT_MODALITY_ORDER = ["image", "file", "audio", "video"] as const;
export type AttachmentModality = (typeof ATTACHMENT_MODALITY_ORDER)[number];

export type AttachmentUnreadReason = "unconfigured" | "unsupported_modality" | "unsupported_file_type";

export type AttachmentReadability = {
  readable: boolean;
  modality: AttachmentModality | null;
  reason: AttachmentUnreadReason | null;
};

export type AttachmentInspectable = {
  type?: string;
  mimeType?: string;
  media?: {
    type?: string;
    mimeType?: string;
  };
};

function reasoningRank(level: string): number {
  return REASONING_LEVEL_ORDER.indexOf(level as WireReasoningLevel);
}

/**
 * nearestReasoningLevel mirrors backend llm.NearestReasoningLevel:
 * returns the supported level closest to `want` in canonical rank order (0..6),
 * breaking ties toward the higher rank. Never auto-downgrades to "off" unless `want === "off"`.
 * Returns "" when `want` is invalid, `supported` is empty, or only "off" is available for a non-"off" preference.
 */
export function nearestReasoningLevel(
  want: string,
  supported?: readonly string[] | null,
): WireReasoningLevel | "" {
  const at = reasoningRank(want);
  if (at < 0 || !supported?.length) return "";
  if (supported.includes(want)) return want as WireReasoningLevel;

  let best: WireReasoningLevel | "" = "";
  let bestDist = REASONING_LEVEL_ORDER.length + 1;
  let bestRank = -1;

  for (const level of supported) {
    const rank = reasoningRank(level);
    if (rank < 0 || (level === "off" && want !== "off")) continue;
    const dist = Math.abs(rank - at);
    if (dist < bestDist || (dist === bestDist && rank > bestRank)) {
      best = level as WireReasoningLevel;
      bestDist = dist;
      bestRank = rank;
    }
  }
  return best;
}

/**
 * normalizeModelReasoningLevels filters, deduplicates, and sorts a model's declared wire reasoning levels.
 * Returns [] for non-thinking models, and falls back to the generic 4-level set when a thinking model has an empty list.
 */
export function normalizeModelReasoningLevels(
  info?: Pick<ModelCapabilitiesLike, "thinking" | "reasoningLevels"> | null,
): WireReasoningLevel[] {
  if (!info?.thinking) return [];
  const seen = new Set<WireReasoningLevel>();
  for (const raw of info.reasoningLevels ?? []) {
    if (reasoningRank(raw) >= 0) {
      seen.add(raw as WireReasoningLevel);
    }
  }
  if (seen.size === 0) {
    return [...DEFAULT_ASSUMED_REASONING_LEVELS];
  }
  return REASONING_LEVEL_ORDER.filter((level) => seen.has(level));
}

/**
 * effectiveInputModalities computes non-text attachment modalities readable by a model connection,
 * applying backend protocol limits (anthropic-messages strips audio and video) and reporting
 * whether inputModalities is unconfigured/assumed (treated as text-only).
 */
export function effectiveInputModalities(
  info?: Pick<ModelCapabilitiesLike, "inputModalities" | "assumed"> | null,
  protocol?: string,
): { modalities: AttachmentModality[]; assumed: boolean } {
  const assumed = !info || !Array.isArray(info.inputModalities) || Boolean(info.assumed?.includes("inputModalities"));
  if (!info || !Array.isArray(info.inputModalities)) {
    return { modalities: [], assumed: true };
  }
  const declared = new Set(info.inputModalities);
  const modalities = ATTACHMENT_MODALITY_ORDER.filter((mod) => {
    if (!declared.has(mod)) return false;
    if (protocol === "anthropic-messages" && (mod === "audio" || mod === "video")) return false;
    return true;
  });
  return { modalities, assumed };
}

/**
 * attachmentModalityFor maps a composer attachment or media descriptor to a model input modality.
 * Normalizes MIME type case and strips parameters (e.g. `APPLICATION/PDF; name=report.pdf` -> `file`)
 * per AC-1 so common MIME variants receive friendly pre-send hints, whereas backend
 * `internal/llm/media.go` (`modalityFor`) currently compares exact lowercase `"application/pdf"`.
 */
export function attachmentModalityFor(item: AttachmentInspectable): AttachmentModality | null {
  const rawMime = item.media?.mimeType ?? item.mimeType ?? "";
  const mime = rawMime.split(";", 1)[0]?.trim().toLowerCase() ?? "";
  const mediaType = (item.media?.type ?? item.type ?? "").trim().toLowerCase();

  if (mime.startsWith("image/") || mediaType === "image" || mediaType === "sticker") {
    return "image";
  }
  if (mime === "application/pdf") {
    return "file";
  }
  if (mime.startsWith("audio/") || mediaType === "voice") {
    return "audio";
  }
  if (mime.startsWith("video/") || mediaType === "video") {
    return "video";
  }
  return null;
}

/**
 * isAttachmentReadableByModel checks whether an attachment will be transmitted to the model
 * or replaced with an unread attachment reference notice by backend PrepareMedia.
 */
export function isAttachmentReadableByModel(
  item: AttachmentInspectable,
  info?: Pick<ModelCapabilitiesLike, "inputModalities" | "assumed"> | null,
  protocol?: string,
): AttachmentReadability {
  const modality = attachmentModalityFor(item);
  if (!modality) {
    return { readable: false, modality: null, reason: "unsupported_file_type" };
  }
  const { modalities, assumed } = effectiveInputModalities(info, protocol);
  if (modalities.includes(modality)) {
    return { readable: true, modality, reason: null };
  }
  if (assumed) {
    return { readable: false, modality, reason: "unconfigured" };
  }
  return { readable: false, modality, reason: "unsupported_modality" };
}
