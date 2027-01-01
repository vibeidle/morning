import { wt } from "@/locales/library";
import { ApiError, client, unwrap, type Schemas } from "./api";
import { parseOriginalJSON } from "./source-json";
import { rawResponse, unwrapLibrary } from "./library-values";

export type LibraryNode = Schemas["http.LibraryNodeResp"];
export type Receipt = Schemas["http.LibraryWriteResp"];
export type Problem = Schemas["http.LibraryErrorResp"];
export type JSONValue = unknown;
export const readOnly = (path: string) => !path;
export const binding = (node: LibraryNode) => ({
  nodeID: node.id!,
  admissionPath: node.path!,
});
export const basename = (path: string) => path.split("/").at(-1)!;
export const libraryName = (node: LibraryNode) => {
  const name = basename(node.path ?? "");
  return node.kind === "document" ? name.replace(/\.md$/, "") : node.kind === "table" ? name.replace(/\.data$/, "") : name;
};
export function formatLibraryAtReference(item: { name: string; path: string }): string {
  const title = item.name.replace(/[[\]()]/g, "").trim() || item.path.split("/").filter(Boolean).at(-1) || "Library";
  const target = item.path.replace(/^\/+/, "");
  const encoded = encodeURI(target).replace(/\(/g, "%28").replace(/\)/g, "%29");
  return `@[${title}](library://${encoded})`;
}
export const parentPath = (path: string) =>
  path.slice(0, path.lastIndexOf("/")) || "/";
export const validBasename = (name: string) =>
  !!name && ![".", ".."].includes(name) && !/[\/\\\r\n\u0000]/.test(name);
export const moveTarget = (source: LibraryNode, directory: LibraryNode) =>
  directory.kind === "directory" &&
  !!directory.path &&
  !readOnly(directory.path) &&
  directory.path !== source.path &&
  directory.path !== parentPath(source.path!) &&
  !directory.path.startsWith(source.path + "/");

export async function observedNode(entry: LibraryNode) {
  if (!entry.id) throw new Error(wt("Reselect"));
  const current = await readNode({ nodeID: entry.id });
  if (
    entry.id !== current.id ||
    entry.kind !== current.kind ||
    entry.path !== current.path
  )
    throw new Error(
      `${wt("Reselect")} ${entry.path} → ${current.path} (${current.id})`,
    );
  return current;
}

export function moveLibraryNode(
  source: LibraryNode,
  directory: LibraryNode,
  name: string,
  requestID: string,
) {
  const body = {
    requestID,
    ref: binding(source),
    expectedPath: source.path!,
    ifMatch: source.etag!,
    destination: `${directory.path === "/" ? "" : directory.path}/${name}`,
    destinationParentID: directory.id!,
  };
  return () => unwrap<Receipt>(client.POST("/api/v1/library/files/move", { body }));
}
export const pointer = (key: string) =>
  "/" + key.replaceAll("~", "~0").replaceAll("/", "~1");
export const pretty = (value: unknown) => JSON.stringify(value, null, 2);
export const object = (v: unknown): Record<string, JSONValue> =>
  v !== null && typeof v === "object" && !Array.isArray(v)
    ? (v as Record<string, JSONValue>)
    : {};

// RFC 9562: millisecond timestamp, version 7, random payload and RFC variant.
export function requestID() {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  let time = Date.now();
  for (let i = 5; i >= 0; i--) {
    bytes[i] = time % 256;
    time = Math.floor(time / 256);
  }
  bytes[6] = (bytes[6] & 15) | 0x70;
  bytes[8] = (bytes[8] & 63) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join(
    "",
  );
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export async function listPackages() {
  return (await unwrap<Schemas["http.PluginListResp"]>(client.GET("/api/v1/plugins"))).items;
}

export async function readNode(query: {
  path?: string;
  nodeID?: string;
}, signal?: AbortSignal): Promise<LibraryNode> {
  const node = await unwrap<LibraryNode>(
    client.GET("/api/v1/library/files", { params: { query }, signal }),
  );
  if (query.nodeID && node.id !== query.nodeID) throw new Error(wt("ReadMismatch"));
  return node;
}

export function readReceipt(requestID: string) {
  return unwrapLibrary<Receipt>(client.GET("/api/v1/library/writes/{requestID}", {
    ...rawResponse, params: { path: { requestID } },
  }), parseOriginalJSON);
}

export function missingResource(error: unknown) {
  return error instanceof ApiError && (error.status === 404 || ["not_found", "expired_request"].includes(String(object(error.data).code)));
}

const PLUGIN_PACKAGE_RE = /^[a-z0-9][a-z0-9._-]{0,127}$/;
const PLUGIN_PAGE_ID_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/;

export function parseRouterTarget(href: string): { to: string; search?: Record<string, string>; hash?: string } {
  try {
    const u = new URL(href, "https://morning.local");
    const search = Object.fromEntries(u.searchParams.entries());
    const hasSearch = Object.keys(search).length > 0;
    const hash = u.hash ? u.hash.slice(1) : undefined;
    return { to: u.pathname, ...(hasSearch ? { search } : {}), ...(hash ? { hash } : {}) };
  } catch {
    return { to: href };
  }
}

function resolveOrigin(origin?: string): string {
  if (origin !== undefined) return origin;
  if (typeof location === "undefined") return "";
  if (location.origin && location.origin !== "null") return location.origin;
  if (location.protocol && location.host) return `${location.protocol}//${location.host}`;
  return "";
}

/** isInternalDesktopOrigin detects the embedded desktop WebView origin where raw mygo:// URLs must not be shared. */
export function isInternalDesktopOrigin(origin?: string): boolean {
  const value = resolveOrigin(origin).trim().toLowerCase();
  return value === "mygo://localhost" || value === "http://mygo.localhost";
}

/** shareableLibraryURL formats a shareable URL for Web origins or a canonical morning:// URI on desktop internal origins. */
export function shareableLibraryURL(
  target: { id?: string; path?: string; kind?: string; view?: string; row?: string; hash?: string },
  origin?: string,
): string {
  const resolvedOrigin = resolveOrigin(origin);
  const cleanHash = target.hash?.replace(/^#/, "") ?? "";
  const hashSuffix = cleanHash ? `#${encodeURIComponent(cleanHash)}` : "";
  if (isInternalDesktopOrigin(resolvedOrigin)) {
    if (target.id) {
      if (target.row && !hashSuffix) {
        return `morning://tables/${encodeURIComponent(target.id)}/rows/${encodeURIComponent(target.row)}`;
      }
      if (target.view || hashSuffix) {
        const params = new URLSearchParams({ nodeID: target.id });
        if (target.view) params.set("view", target.view);
        if (target.row) params.set("row", target.row);
        return `morning://library?${params}${hashSuffix}`;
      }
      return `morning://files/${encodeURIComponent(target.id)}`;
    }
    return `morning://library?${new URLSearchParams({ path: target.path ?? "/" })}${hashSuffix}`;
  }
  const params = new URLSearchParams();
  if (target.id) {
    params.set("nodeID", target.id);
  } else {
    params.set("path", target.path ?? "/");
  }
  if (target.view) params.set("view", target.view);
  if (target.row) params.set("row", target.row);
  return `${resolvedOrigin}/library?${params}${hashSuffix}`;
}

/** shareableFileURL formats a Web /files/<id> URL or a canonical morning://uploads/<id> URI on desktop internal origins. */
export function shareableFileURL(fileID: string, origin?: string): string {
  const resolvedOrigin = resolveOrigin(origin);
  const encodedID = encodeURIComponent(fileID);
  if (isInternalDesktopOrigin(resolvedOrigin)) {
    return `morning://uploads/${encodedID}`;
  }
  return `${resolvedOrigin}/files/${encodedID}`;
}

/** shareableHeadingAnchorURL formats a heading anchor link, emitting canonical morning:// URIs on desktop internal origins. */
export function shareableHeadingAnchorURL(hash: string, currentHref?: string): string {
  const href = currentHref ?? (typeof window !== "undefined" ? window.location.href : "http://localhost/");
  const url = new URL(href);
  const effectiveOrigin = url.origin && url.origin !== "null" ? url.origin : `${url.protocol}//${url.host}`;
  const cleanHash = hash.replace(/^#/, "");
  if (!isInternalDesktopOrigin(effectiveOrigin)) {
    url.hash = cleanHash;
    return url.toString();
  }
  const hashSuffix = cleanHash ? `#${encodeURIComponent(cleanHash)}` : "";
  if (url.pathname === "/library") {
    if (hashSuffix) {
      const params = new URLSearchParams();
      for (const key of ["nodeID", "path", "view", "row"] as const) {
        const value = url.searchParams.get(key);
        if (value) params.set(key, value);
      }
      if (!params.has("nodeID") && !params.has("path")) {
        params.set("path", "/");
      }
      return `morning://library?${params}${hashSuffix}`;
    }
    return shareableLibraryURL(
      {
        id: url.searchParams.get("nodeID") ?? undefined,
        path: url.searchParams.get("path") ?? undefined,
        view: url.searchParams.get("view") ?? undefined,
        row: url.searchParams.get("row") ?? undefined,
      },
      effectiveOrigin,
    );
  }
  const pathPart = url.pathname.startsWith("/") ? url.pathname : `/${url.pathname}`;
  return `morning://app${pathPart}${url.search}${hashSuffix}`;
}

export function libraryLink(reference: string): string | undefined {
  const pluginPage = /^\/plugins\/([^/?#]+)\/([^/?#]+)$/.exec(reference);
  if (pluginPage) {
    let pkg = "";
    let page = "";
    try {
      pkg = decodeURIComponent(pluginPage[1]);
      page = decodeURIComponent(pluginPage[2]);
    } catch {
      return undefined;
    }
    if (PLUGIN_PACKAGE_RE.test(pkg) && PLUGIN_PAGE_ID_RE.test(page)) {
      return `/plugins/${encodeURIComponent(pkg)}/${encodeURIComponent(page)}`;
    }
  }
  if (
    reference.startsWith("/") && !reference.startsWith("//")
  ) {
    const [path, row] = reference.split("#");
    return (
      "/library?" + new URLSearchParams({ path, ...(row ? { row } : {}) })
    );
  }
  if (!/^morning:\/\//i.test(reference)) return undefined;
  let u: URL, p: string[];
  try {
    u = new URL(reference);
    p = u.pathname.slice(1).split("/").map(decodeURIComponent);
  } catch { return undefined; }
  const hashSuffix = u.hash && !/[\s<>"]/.test(u.hash) ? u.hash : "";
  if (
    u.hostname === "library" &&
    !u.username &&
    !u.password &&
    !u.port &&
    (u.pathname === "" || u.pathname === "/")
  ) {
    const allowed = new URLSearchParams();
    for (const key of ["nodeID", "path", "view", "row"] as const) {
      const value = u.searchParams.get(key);
      if (value) allowed.set(key, value);
    }
    if (allowed.has("nodeID") || allowed.has("path")) {
      return `/library?${allowed}${hashSuffix}`;
    }
    return undefined;
  }
  if (
    u.hostname === "app" &&
    !u.username &&
    !u.password &&
    !u.port &&
    u.pathname.startsWith("/") &&
    !u.pathname.startsWith("//") &&
    u.pathname.length > 1
  ) {
    const rawAppPath = /^morning:\/\/app(\/[^?#]*)/i.exec(reference)?.[1];
    if (!rawAppPath || rawAppPath.startsWith("//")) return undefined;
    const rawSegments = rawAppPath.slice(1).split("/");
    const safeRaw = rawSegments.every((seg) => {
      if (!seg || seg === ".." || seg === "." || seg.includes("\\")) return false;
      try {
        const decoded = decodeURIComponent(seg);
        return decoded !== ".." && decoded !== "." && !decoded.includes("\\") && !decoded.includes("/");
      } catch {
        return false;
      }
    });
    if (!safeRaw) return undefined;
    return `${u.pathname}${u.search}${hashSuffix}`;
  }
  if (
    !u.search &&
    !u.username &&
    !u.password &&
    !u.port &&
    p[0] &&
    (u.hostname === "files" && p.length === 1)
  ) {
    return `/library?${new URLSearchParams({ nodeID: p[0] })}${hashSuffix}`;
  }
  if (
    !u.search &&
    !u.username &&
    !u.password &&
    !u.port &&
    p[0] &&
    u.hostname === "tables" &&
    (p.length === 1 || (p.length === 3 && (p[1] === "rows" || p[1] === "views") && Boolean(p[2])))
  ) {
    const params = new URLSearchParams({ nodeID: p[0] });
    if (p.length === 3 && p[1] === "rows" && p[2]) params.set("row", p[2]);
    if (p.length === 3 && p[1] === "views" && p[2]) params.set("view", p[2]);
    return `/library?${params}${hashSuffix}`;
  }
  if (u.search || u.hash || !p[0]) return undefined;
  if (
    u.host === "plugins" &&
    !u.username &&
    !u.password &&
    !u.port &&
    p.length >= 4 &&
    PLUGIN_PACKAGE_RE.test(p[0]) &&
    p[1] === "pages" &&
    PLUGIN_PAGE_ID_RE.test(p[2]) &&
    p[3] &&
    !/[?#]/.test(reference)
  )
    return (
      `/plugins/${encodeURIComponent(p[0])}/${encodeURIComponent(p[2])}?` +
      new URLSearchParams({ reference })
    );
  if (
    u.hostname === "bots" &&
    !u.username &&
    !u.password &&
    !u.port &&
    p.length === 1 &&
    p[0]
  )
    return `/bots/${encodeURIComponent(p[0])}`;
  if (u.hostname === "uploads" && !u.username && !u.password && !u.port && p.length === 1 && p[0]) {
    return `/files/${encodeURIComponent(p[0])}`;
  }
  if (u.hostname === "plugins" && !u.username && !u.password && !u.port && p.length === 3 && p[1] === "docs" && p[2])
    return `/settings/plugins/installed/${encodeURIComponent(p[0])}?` + new URLSearchParams({ tab: "intro", doc: p[2] });
  if (
    u.hostname === "channels" &&
    !u.username &&
    !u.password &&
    !u.port &&
    p.length === 3 &&
    p[0] &&
    (p[1] === "contacts" || p[1] === "groups") &&
    p[2]
  )
    return "/entities?" + new URLSearchParams({ uri: reference });
  if (
    u.hostname === "channels" &&
    !u.username &&
    !u.password &&
    !u.port &&
    p[1] === "sessions" &&
    p[2] &&
    (p.length === 3 || (p.length === 5 && p[3] === "messages" && p[4]))
  )
    return (
      `/chat/${encodeURIComponent(p[0])}/${encodeURIComponent(p[2])}` +
      (p.length === 5 && p[3] === "messages"
        ? "?message=" + encodeURIComponent(p[4])
        : "")
    );
  return undefined;
}

function escapeURIComponent(value: string): string {
  return encodeURIComponent(value).replace(/[!'()*]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase());
}

export function formatIdentityURI(channelID: string, kind: "contact" | "group", sourceID: string): string {
  const segment = kind === "group" ? "groups" : "contacts";
  return `morning://channels/${escapeURIComponent(channelID)}/${segment}/${escapeURIComponent(sourceID)}`;
}

export function formatSessionURI(channelID: string, sessionID: string): string {
  return `morning://channels/${escapeURIComponent(channelID)}/sessions/${escapeURIComponent(sessionID)}`;
}

export function parseIdentityReference(value: string): { channelID: string; kind: "contact" | "group"; sourceID: string } | undefined {
  if (!/^morning:\/\//i.test(value) || /[?#\\<>"{}|^`\s]/.test(value)) return undefined;
  try {
    const u = new URL(value);
    if (u.hostname !== "channels" || u.username || u.password || u.port || u.search || u.hash) return undefined;
    const rawParts = u.pathname.slice(1).split("/");
    if (rawParts.length !== 3 || !rawParts[0] || !rawParts[2]) return undefined;
    if (rawParts[1] !== "contacts" && rawParts[1] !== "groups") return undefined;
    const channelID = decodeURIComponent(rawParts[0]);
    const sourceID = decodeURIComponent(rawParts[2]);
    if (!channelID || channelID.includes("/") || channelID === "." || channelID === "..") return undefined;
    if (!sourceID || sourceID === "." || sourceID === ".." || sourceID.includes("\\")) return undefined;
    if (sourceID.split("/").some((part) => part === "." || part === "..")) return undefined;
    return { channelID, kind: rawParts[1] === "groups" ? "group" : "contact", sourceID };
  } catch {
    return undefined;
  }
}

export function validIdentityReference(value: string): boolean {
  return parseIdentityReference(value) !== undefined;
}

export function parseChannelReference(value: string): { kind: "session"; channelID: string; sessionID: string } | { kind: "message"; channelID: string; sessionID: string; messageID: string } | undefined {
  if (!/^morning:\/\//i.test(value) || /[?#\\<>"{}|^`\s]/.test(value)) return undefined;
  try {
    const u = new URL(value);
    if (u.hostname !== "channels" || u.username || u.password || u.port || u.search || u.hash) return undefined;
    const p = u.pathname.slice(1).split("/").map(decodeURIComponent);
    if (p.length === 3 && p[0] && p[1] === "sessions" && p[2]) {
      return { kind: "session", channelID: p[0], sessionID: p[2] };
    }
    if (p.length === 5 && p[0] && p[1] === "sessions" && p[2] && p[3] === "messages" && p[4]) {
      return { kind: "message", channelID: p[0], sessionID: p[2], messageID: p[4] };
    }
    return undefined;
  } catch {
    return undefined;
  }
}
