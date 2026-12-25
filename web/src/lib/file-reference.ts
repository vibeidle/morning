/**
 * File identity is FileID; the optional `.ext`, `/name` and Channel-defined query
 * are descriptions only. `path` keeps them verbatim so `/files/<path>` mirrors the `media://` reference.
 */
export interface FileReference { fileID: string; ext: string; name: string; path: string }

const alphabet = "0123456789abcdefghjkmnpqrstvwxyz";
const bytes = (value: string) => new TextEncoder().encode(value).length;
const control = /[\u0000-\u001f\u007f]/;

export function validShortID(value: string, prefix: string): boolean {
  return value.startsWith(prefix + "_") && /^[0-9a-hjkmnp-tv-z]{12}[02468acegjmprtwy]$/.test(value.slice(prefix.length + 1));
}

export function validTypeID(value: string, prefix: string): boolean {
  if (!value.startsWith(prefix + "_")) return false;
  const suffix = value.slice(prefix.length + 1);
  if (!/^[0-7][0-9a-hjkmnp-tv-z]{25}$/.test(suffix)) return false;
  let bits = 0n;
  for (const char of suffix) bits = (bits << 5n) | BigInt(alphabet.indexOf(char));
  return ((bits >> 76n) & 15n) === 7n && ((bits >> 62n) & 3n) === 2n;
}

/**
 * parseFileReference requires a complete file ID before the first dot. The extension uses the
 * server's path-safe ASCII alphabet so it is valid in both the media authority and the file path.
 */
export function parseFileReference(raw: string): FileReference | undefined {
  if (bytes(raw) > 4096 || control.test(raw)) return undefined;
  const match = /^media:\/\/([^/?#]+)((?:\/[^?#]*)?)(?:\?([^#]+))?$/.exec(raw);
  if (!match) return undefined;
  const [, authority, path, query] = match;
  const parts = path ? path.slice(1).split("/") : [];
  let id = authority;
  let ext = "";
  const dot = id.indexOf(".");
  if (dot >= 0) {
    ext = id.slice(dot + 1);
    id = id.slice(0, dot);
    if (!ext || bytes(ext) > 255 || ext === "." || ext === ".." || !/^[A-Za-z0-9._+-]+$/.test(ext)) return undefined;
  }
  if (!validTypeID(id, "file") || parts.length > 1) return undefined;
  try {
    const name = parts.length ? decodeURIComponent(parts[0]) : "";
    if ((parts.length && !name) || bytes(name) > 255 || /[/\\]/.test(name) || name === "." || name === ".." || control.test(name)) return undefined;
    if (query !== undefined) {
      if (query.includes(";")) return undefined;
      if (control.test(decodeURIComponent(query.replace(/\+/g, " ")))) return undefined;
    }
    return { fileID: id, ext, name, path: raw.slice("media://".length) };
  } catch { return undefined; }
}
