const CONTROL_CHARS_RE = /[\u0000-\u001f\u007f]/;
const CONTROL_OR_SPACE_RE = /[\u0000-\u0020\u007f]/;

/**
 * externalHref accepts a stable public HTTP(S) media URL with a host and without credentials,
 * control characters, or fragment, matching the server's Media.url rule. Callers load it with no referrer.
 */
export function externalHref(url?: string): string | undefined {
  if (!url || !/^https?:\/\//i.test(url) || url.includes("#") || CONTROL_CHARS_RE.test(url)) return undefined;
  try {
    const u = new URL(url);
    if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.hostname || u.username || u.password) return undefined;
    return url;
  } catch {
    return undefined;
  }
}

/**
 * externalNavigationHref accepts an HTTP(S) browser URL with a host and without credentials
 * or control characters, allowing URL fragments for external navigation.
 */
export function externalNavigationHref(url?: string): string | undefined {
  if (!url || !/^https?:\/\//i.test(url) || CONTROL_OR_SPACE_RE.test(url)) return undefined;
  try {
    const u = new URL(url);
    if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.hostname || u.username || u.password) return undefined;
    return url;
  } catch {
    return undefined;
  }
}
