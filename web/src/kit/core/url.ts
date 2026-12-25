import { externalHref, externalNavigationHref } from "../../lib/url-policy";
import { getMorningBridge } from "./dom";

const CONTROL_OR_SPACE_RE = /[\u0000-\u0020\u007f]/;
const ENCODED_CONTROL_RE = /%(?:0[0-9a-f]|1[0-9a-f]|7f)/i;

/** Returns true when a raw reference targets a Morning media:// or bare file_ reference. */
export function isMediaReferenceCandidate(ref: string): boolean {
  return ref.startsWith("media://") || ref.startsWith("file_");
}

/** Validates and resolves a media:// or file_ reference exclusively through window.morning.files.url(). */
export function resolveMediaUrl(ref: string): string | undefined {
  const bridge = isMediaReferenceCandidate(ref) ? getMorningBridge() : undefined;
  if (!bridge?.files || typeof bridge.files.url !== "function") return undefined;
  try {
    const resolved = bridge.files.url(ref);
    return typeof resolved === "string" && resolved.length > 0 ? resolved : undefined;
  } catch {
    return undefined;
  }
}

/** Resolved media source descriptor distinguishing Morning bridge file references from external HTTP(S) URLs. */
export interface ResolvedMediaSource {
  readonly url: string;
  readonly isMediaRef: boolean;
}

/** Validates a media or avatar src using morning.files.url() for media refs and externalHref() for HTTP(S). */
export function resolveMediaSource(raw: string | undefined): ResolvedMediaSource | undefined {
  if (!raw) return undefined;
  if (isMediaReferenceCandidate(raw)) {
    const resolved = resolveMediaUrl(raw);
    return resolved ? { url: resolved, isMediaRef: true } : undefined;
  }
  const external = externalHref(raw);
  return external ? { url: external, isMediaRef: false } : undefined;
}

/** Validates a mailto: URI while rejecting control characters, whitespace, and header-injection sequences. */
export function safeMailtoHref(url?: string): string | undefined {
  if (!url || !/^mailto:/i.test(url) || CONTROL_OR_SPACE_RE.test(url) || ENCODED_CONTROL_RE.test(url)) {
    return undefined;
  }
  const rest = url.slice(7);
  if (!rest || rest.startsWith("//") || !rest.includes("@")) return undefined;
  try {
    const parsed = new URL(url);
    return parsed.protocol === "mailto:" ? url : undefined;
  } catch {
    return undefined;
  }
}

/** Classified safe link target admitted by <mk-markdown>. */
export type ResolvedMarkdownLink =
  | { readonly kind: "media"; readonly href: string; readonly resolvedUrl: string }
  | { readonly kind: "external"; readonly href: string }
  | { readonly kind: "mailto"; readonly href: string };

/** Admits a decoded Markdown link href using the canonical consumer validators (media://, HTTP(S), or mailto:). */
export function resolveMarkdownLink(decodedHref: string): ResolvedMarkdownLink | undefined {
  if (!decodedHref) return undefined;
  if (isMediaReferenceCandidate(decodedHref)) {
    const resolvedUrl = resolveMediaUrl(decodedHref);
    return resolvedUrl ? { kind: "media", href: decodedHref, resolvedUrl } : undefined;
  }
  const external = externalNavigationHref(decodedHref);
  if (external) return { kind: "external", href: external };
  const mailto = safeMailtoHref(decodedHref);
  if (mailto) return { kind: "mailto", href: mailto };
  return undefined;
}
