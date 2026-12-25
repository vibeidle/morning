import { createContext, createElement, Fragment, useContext, useMemo, type ReactNode } from "react";
import { QueryClientContext, useQuery, type QueryClient } from "@tanstack/react-query";
import { client, unwrap, type Schemas } from "./api";
import { formatSessionURI, parseChannelReference, parseIdentityReference } from "./workspace";

export type WorkspaceRefs = Schemas["http.WorkspaceRefsResp"];
export type IdentityRefSummary = Schemas["http.IdentityRefSummaryResp"];
export type SessionRefSummary = Schemas["http.SessionRefSummaryResp"];
export type FileRefSummary = Schemas["http.FileRefSummaryResp"];
export type AttachmentRefSummary = Schemas["http.AttachmentRefSummaryResp"];
export type RowRefSummary = Schemas["http.RowRefSummaryResp"];
export type PrincipalRefSummary = Schemas["http.PrincipalRefSummaryResp"];

export const emptyWorkspaceRefs: WorkspaceRefs = {};

export function mergeWorkspaceRefs(...list: (WorkspaceRefs | undefined)[]): WorkspaceRefs {
  let identities: WorkspaceRefs["identities"];
  let sessions: WorkspaceRefs["sessions"];
  let files: WorkspaceRefs["files"];
  let attachments: WorkspaceRefs["attachments"];
  let rows: WorkspaceRefs["rows"];
  let options: WorkspaceRefs["options"];
  let principals: WorkspaceRefs["principals"];

  for (const item of list) {
    if (!item) continue;
    if (item.identities) identities = identities ? { ...identities, ...item.identities } : { ...item.identities };
    if (item.sessions) sessions = sessions ? { ...sessions, ...item.sessions } : { ...item.sessions };
    if (item.files) files = files ? { ...files, ...item.files } : { ...item.files };
    if (item.attachments) attachments = attachments ? { ...attachments, ...item.attachments } : { ...item.attachments };
    if (item.rows) rows = rows ? { ...rows, ...item.rows } : { ...item.rows };
    if (item.options) options = options ? { ...options, ...item.options } : { ...item.options };
    if (item.principals) principals = principals ? { ...principals, ...item.principals } : { ...item.principals };
  }

  const merged: WorkspaceRefs = {};
  if (identities) merged.identities = identities;
  if (sessions) merged.sessions = sessions;
  if (files) merged.files = files;
  if (attachments) merged.attachments = attachments;
  if (rows) merged.rows = rows;
  if (options) merged.options = options;
  if (principals) merged.principals = principals;
  return merged;
}

export function isRedactedURI(value: string): boolean {
  return /^morning:\/\/redacted\//i.test(value);
}

export function sessionURIFromReference(value: string): string | undefined {
  const parsed = parseChannelReference(value);
  return parsed ? formatSessionURI(parsed.channelID, parsed.sessionID) : undefined;
}

export function captionToWorkspaceRefs(
  fieldKind: string,
  caption: { id: string; name?: string; path?: string; kind?: string },
  relationTableID?: string,
): WorkspaceRefs {
  if (fieldKind === "identity") {
    const parsed = parseIdentityReference(caption.id);
    if (!parsed) return emptyWorkspaceRefs;
    return {
      identities: {
        [caption.id]: {
          kind: caption.kind || parsed.kind,
          name: caption.name || parsed.sourceID,
          channelID: parsed.channelID,
          sourceID: parsed.sourceID,
        },
      },
    };
  }
  if (fieldKind === "message" || fieldKind === "session") {
    const parsed = parseChannelReference(caption.id);
    if (!parsed) return emptyWorkspaceRefs;
    const sessionURI = formatSessionURI(parsed.channelID, parsed.sessionID);
    return {
      sessions: {
        [sessionURI]: {
          channelID: parsed.channelID,
          sessionID: parsed.sessionID,
          name: caption.name || parsed.sessionID,
        },
      },
    };
  }
  if (fieldKind === "file" && caption.path) {
    return {
      files: {
        [caption.id]: {
          path: caption.path,
          kind: caption.kind || (caption.path.endsWith(".md") ? "document" : caption.path.endsWith(".data") ? "table" : "directory"),
        },
      },
    };
  }
  if (fieldKind === "relation") {
    return {
      rows: {
        [caption.id]: {
          tableID: relationTableID ?? "",
          title: caption.name ?? "",
        },
      },
    };
  }
  return emptyWorkspaceRefs;
}

export async function resolveWorkspaceRefs(uris: string[], signal?: AbortSignal): Promise<WorkspaceRefs> {
  const unique = [...new Set(uris.filter(Boolean))];
  if (!unique.length) return emptyWorkspaceRefs;
  const chunks: WorkspaceRefs[] = [];
  for (let i = 0; i < unique.length; i += 200) {
    const slice = unique.slice(i, i + 200);
    const resolved = await unwrap<WorkspaceRefs>(
      client.POST("/api/v1/refs", { body: { uris: slice }, signal }),
    );
    chunks.push(resolved);
  }
  return mergeWorkspaceRefs(...chunks);
}

const WorkspaceRefsContext = createContext<WorkspaceRefs>(emptyWorkspaceRefs);

export function RefsProvider({ refs, children }: { refs?: WorkspaceRefs; children: ReactNode }) {
  const parent = useContext(WorkspaceRefsContext);
  const value = useMemo(() => {
    if (!refs) return parent;
    if (parent === emptyWorkspaceRefs) return refs;
    return mergeWorkspaceRefs(parent, refs);
  }, [parent, refs]);
  return createElement(WorkspaceRefsContext.Provider, { value }, children);
}

export function useWorkspaceRefs(): WorkspaceRefs {
  return useContext(WorkspaceRefsContext);
}

const FENCED_CODE_RE = /```[\s\S]*?```|~~~[\s\S]*?~~~/g;
const INLINE_CODE_RE = /`[^`\n]+`/g;
const BARE_MORNING_URI_RE =
  /morning:\/\/(?:channels|files|tables|redacted)\/[^\s<>()[\]{}"'`“”‘’「」『』，。；：、（）【】《》！？]+/gi;
const TRAILING_PUNCT_RE = /[.,;:!?~'"]+$/;
const REF_CACHE_STALE_MS = 5 * 60_000;

export function safeDecodeURIComponent(value: string): string | undefined {
  try {
    return decodeURIComponent(value);
  } catch {
    return undefined;
  }
}

export function isResolvableMorningURI(uri: string): boolean {
  if (parseIdentityReference(uri)) return true;
  if (parseChannelReference(uri)) return true;
  const fileMatch = /^morning:\/\/files\/([^/?#\s]+)$/i.exec(uri);
  if (fileMatch) {
    return safeDecodeURIComponent(fileMatch[1]) !== undefined;
  }
  const rowMatch = /^morning:\/\/tables\/([^/?#\s]+)\/rows\/([^/?#\s]+)$/i.exec(uri);
  if (rowMatch) {
    return (
      safeDecodeURIComponent(rowMatch[1]) !== undefined &&
      safeDecodeURIComponent(rowMatch[2]) !== undefined
    );
  }
  return false;
}

export type BareMorningURIMatch = {
  start: number;
  end: number;
  uri: string;
};

/**
 * findBareMorningURIs locates valid bare morning:// URIs in plain text outside code spans,
 * stripping trailing English & Chinese quotes/punctuation identically across Markdown,
 * Milkdown decorations, and batch ref extraction.
 */
export function findBareMorningURIs(text: string, includeRedacted = true): BareMorningURIMatch[] {
  if (!text || !text.includes("morning://")) return [];
  BARE_MORNING_URI_RE.lastIndex = 0;
  const out: BareMorningURIMatch[] = [];
  let match: RegExpExecArray | null;
  while ((match = BARE_MORNING_URI_RE.exec(text)) !== null) {
    const candidate = match[0].replace(TRAILING_PUNCT_RE, "");
    if (!candidate) continue;
    const valid = includeRedacted
      ? isRedactedURI(candidate) || isResolvableMorningURI(candidate)
      : isResolvableMorningURI(candidate);
    if (!valid) continue;
    out.push({
      start: match.index,
      end: match.index + candidate.length,
      uri: candidate,
    });
  }
  return out;
}

/** extractMorningURIs collects sorted unique resolvable morning:// URIs outside code blocks. */
export function extractMorningURIs(texts: readonly (string | undefined)[]): string[] {
  const seen = new Set<string>();
  for (const raw of texts) {
    if (!raw || !raw.includes("morning://")) continue;
    const stripped = raw.replace(FENCED_CODE_RE, " ").replace(INLINE_CODE_RE, " ");
    for (const found of findBareMorningURIs(stripped, false)) {
      seen.add(found.uri);
    }
  }
  return seen.size > 0 ? [...seen].sort() : [];
}

function hasResolvedURI(refs: WorkspaceRefs, uri: string): boolean {
  if (refs.identities && uri in refs.identities) return true;
  const sessionURI = sessionURIFromReference(uri);
  if (sessionURI && refs.sessions && sessionURI in refs.sessions) return true;
  const fileMatch = /^morning:\/\/files\/([^/?#\s]+)$/i.exec(uri);
  if (fileMatch) {
    const id = safeDecodeURIComponent(fileMatch[1]);
    if (id !== undefined && refs.files && id in refs.files) return true;
  }
  const rowMatch = /^morning:\/\/tables\/[^/?#\s]+\/rows\/([^/?#\s]+)$/i.exec(uri);
  if (rowMatch) {
    const id = safeDecodeURIComponent(rowMatch[1]);
    if (id !== undefined && refs.rows && id in refs.rows) return true;
  }
  return false;
}

function uriCacheKey(uri: string): readonly [string, string] {
  return ["workspace-ref-uri", uri];
}

function sliceRefsForURI(refs: WorkspaceRefs, uri: string): WorkspaceRefs {
  if (refs.identities && uri in refs.identities) {
    return { identities: { [uri]: refs.identities[uri] } };
  }
  const sessionURI = sessionURIFromReference(uri);
  if (sessionURI && refs.sessions && sessionURI in refs.sessions) {
    return { sessions: { [sessionURI]: refs.sessions[sessionURI] } };
  }
  const fileMatch = /^morning:\/\/files\/([^/?#\s]+)$/i.exec(uri);
  if (fileMatch) {
    const id = safeDecodeURIComponent(fileMatch[1]);
    if (id !== undefined && refs.files && id in refs.files) {
      return { files: { [id]: refs.files[id] } };
    }
  }
  const rowMatch = /^morning:\/\/tables\/[^/?#\s]+\/rows\/([^/?#\s]+)$/i.exec(uri);
  if (rowMatch) {
    const id = safeDecodeURIComponent(rowMatch[1]);
    if (id !== undefined && refs.rows && id in refs.rows) {
      return { rows: { [id]: refs.rows[id] } };
    }
  }
  return emptyWorkspaceRefs;
}

function readCachedURIRef(queryClient: QueryClient, uri: string, now: number): WorkspaceRefs | undefined {
  const state = queryClient.getQueryState<WorkspaceRefs>(uriCacheKey(uri));
  if (!state || state.data === undefined) return undefined;
  if (now - state.dataUpdatedAt >= REF_CACHE_STALE_MS) return undefined;
  return state.data;
}

const CoveredURIsContext = createContext<ReadonlySet<string> | undefined>(undefined);

function MorningRefsLoader({
  queryClient,
  uris,
  children,
}: {
  queryClient: QueryClient;
  uris: string[];
  children: ReactNode;
}) {
  const parentRefs = useWorkspaceRefs();
  const parentCovered = useContext(CoveredURIsContext);

  const now = Date.now();
  const cacheStampParts: string[] = [];
  const cachedSlices: WorkspaceRefs[] = [];
  const missing: string[] = [];

  for (const uri of uris) {
    if (hasResolvedURI(parentRefs, uri)) continue;
    const state = queryClient.getQueryState<WorkspaceRefs>(uriCacheKey(uri));
    const fresh = state && state.data !== undefined && now - state.dataUpdatedAt < REF_CACHE_STALE_MS;
    if (fresh) {
      cacheStampParts.push(`${uri}:${state.dataUpdatedAt}`);
      if (state.data !== emptyWorkspaceRefs) {
        cachedSlices.push(state.data!);
      }
      continue;
    }
    if (parentCovered?.has(uri)) continue;
    missing.push(uri);
  }

  const missingKey = missing.join("\0");
  const query = useQuery({
    queryKey: ["workspace-refs-batch", missingKey],
    queryFn: async ({ signal }) => {
      const resolved = await resolveWorkspaceRefs(missing, signal);
      for (const uri of missing) {
        queryClient.setQueryData(uriCacheKey(uri), sliceRefsForURI(resolved, uri));
      }
      return resolved;
    },
    enabled: missing.length > 0,
    staleTime: REF_CACHE_STALE_MS,
    retry: false,
  });

  const cacheStamp = cacheStampParts.join("|");
  const resolvedRefs = useMemo(() => {
    const pieces: (WorkspaceRefs | undefined)[] = [];
    const ts = Date.now();
    for (const uri of uris) {
      const cached = readCachedURIRef(queryClient, uri, ts);
      if (cached && cached !== emptyWorkspaceRefs) pieces.push(cached);
    }
    if (query.data) pieces.push(query.data);
    return pieces.length > 0 ? mergeWorkspaceRefs(...pieces) : undefined;
  }, [cacheStamp, query.data, query.dataUpdatedAt, uris, queryClient]);

  const covered = useMemo(() => {
    const next = new Set<string>(parentCovered);
    for (const uri of uris) next.add(uri);
    return next;
  }, [parentCovered, uris]);

  return createElement(
    CoveredURIsContext.Provider,
    { value: covered },
    createElement(RefsProvider, { refs: resolvedRefs, children }),
  );
}

/**
 * MorningRefsBoundary extracts morning:// URIs from visible texts and batch-resolves missing URIs
 * via POST /api/v1/refs with a normalized per-URI react-query cache. Nested boundaries skip any
 * URI already covered by an ancestor boundary or already present in the per-URI cache.
 */
export function MorningRefsBoundary({ texts, children }: { texts: readonly (string | undefined)[]; children: ReactNode }) {
  const queryClient = useContext(QueryClientContext);
  const uris = useMemo(() => extractMorningURIs(texts), [texts]);
  if (!queryClient || uris.length === 0) {
    return createElement(Fragment, null, children);
  }
  return createElement(MorningRefsLoader, { queryClient, uris, children });
}
