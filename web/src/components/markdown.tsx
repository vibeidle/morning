import { Children, cloneElement, isValidElement, useContext, useMemo, type MouseEvent, type ReactNode } from "react";
import { Link, useRouter } from "@tanstack/react-router";
import { AlertCircle, AlertTriangle, Copy, Flame, Info, Lightbulb } from "lucide-react";
import ReactMarkdown, { defaultUrlTransform, type Components } from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { toast } from "sonner";
import { useChatPluginPeek } from "@/components/chat-plugin-peek";
import { EntityMentionChip, type EntityMentionKind } from "@/components/entity-mention-chip";
import { useEvidencePeek } from "@/components/evidence-peek";
import { MediaView, MessageMedia } from "@/components/conversation/media/media-view";
import { Button } from "@/components/ui/button";
import { codeLanguageLabel, highlightCodeText } from "@/components/library/document-code";
import { DocumentFile, DocumentImage } from "@/components/library/document-file";
import type { Media } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { cn, externalHref, fileHref } from "@/lib/utils";
import {
  parseChannelReference,
  parseIdentityReference,
  parseRouterTarget,
  libraryLink,
  shareableHeadingAnchorURL,
  type LibraryNode,
} from "@/lib/library";
import {
  findBareMorningURIs,
  isRedactedURI,
  mergeLibraryRefs,
  safeDecodeURIComponent,
  useLibraryRefs,
  type LibraryRefs,
} from "@/lib/library-refs";
import { messageText } from "@/locales/message";
import { shellText as t } from "@/locales/library";

const LIBRARY_SCHEME_RE = /^(?:library|workspace):\/\//i;

export type MarkdownVariant = "document" | "prose" | "im";

export type MarkdownProps = {
  text: string;
  variant?: MarkdownVariant;
  className?: string;
  channelID?: string;
  mediaType?: string;
  libraryLinks?: LibraryNode["links"];
  refs?: LibraryRefs;
  resolveLibraryPaths?: boolean;
  blockRemoteImages?: boolean;
  onNavigate?: (path: string) => void;
};

const serverPrefixes = ["/api", "/docs", "/files", "/health"];

function sameOriginAppRoute(href: string): string | undefined {
  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(href)) return undefined;
  try {
    const url = new URL(href);
    if (url.origin !== window.location.origin) return undefined;
    if (serverPrefixes.some((prefix) => url.pathname === prefix || url.pathname.startsWith(`${prefix}/`))) return undefined;
    return `${url.pathname}${url.search}${url.hash}`;
  } catch {
    return undefined;
  }
}

function decodeLibraryPath(raw: string): string {
  const hashIdx = raw.indexOf("#");
  const pathPart = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw;
  const fragment = hashIdx >= 0 ? raw.slice(hashIdx) : "";
  const decodedSegments: string[] = [];
  for (const segment of pathPart.split("/")) {
    const decoded = safeDecodeURIComponent(segment);
    if (decoded === undefined) {
      try {
        return decodeURI(raw);
      } catch {
        return raw;
      }
    }
    decodedSegments.push(decoded);
  }
  return decodedSegments.join("/") + fragment;
}

function storedLibraryLink(url: string, libraryLinks?: LibraryNode["links"]) {
  if (!libraryLinks?.length) return undefined;
  const decoded = decodeLibraryPath(url);
  return libraryLinks.find((link) => link.input === url || link.reference === url || link.path === decoded);
}

/** resolveDocumentLink maps a stored document link, morning:// reference, or same-origin route to an in-app path. */
export function resolveDocumentLink(href: string, libraryLinks?: LibraryNode["links"]): string | undefined {
  const stored = storedLibraryLink(href, libraryLinks);
  if (stored?.reference) return libraryLink(stored.reference);
  const candidate = href.startsWith("/") && !href.startsWith("//") ? decodeLibraryPath(href) : href;
  return libraryLink(candidate) ?? sameOriginAppRoute(href);
}

/** evidenceMessageURI extracts a canonical morning:// message URI from either a message URI or /chat/...?message=... route. */
export function evidenceMessageURI(target: string): string | undefined {
  if (parseChannelReference(target)?.kind === "message") return target;
  if (!target.startsWith("/chat/")) return undefined;
  try {
    const url = new URL(target, "https://morning.local");
    const parts = url.pathname.slice(1).split("/");
    if (parts.length !== 3 || parts[0] !== "chat" || !parts[1] || !parts[2]) return undefined;
    const messageID = url.searchParams.get("message");
    if (!messageID) return undefined;
    const channelID = decodeURIComponent(parts[1]);
    const sessionID = decodeURIComponent(parts[2]);
    if (!channelID || !sessionID) return undefined;
    const uri = `morning://channels/${encodeURIComponent(channelID)}/sessions/${encodeURIComponent(sessionID)}/messages/${encodeURIComponent(messageID)}`;
    return parseChannelReference(uri)?.kind === "message" ? uri : undefined;
  } catch {
    return undefined;
  }
}

function parsePluginPageHref(href: string): { pluginName: string; pageID: string } | undefined {
  if (!href.startsWith("/plugins/")) return undefined;
  try {
    const url = new URL(href, "https://morning.local");
    const parts = url.pathname.slice(1).split("/");
    if (parts.length !== 3 || parts[0] !== "plugins" || !parts[1] || !parts[2]) return undefined;
    const pluginName = safeDecodeURIComponent(parts[1]);
    const pageID = safeDecodeURIComponent(parts[2]);
    if (!pluginName || !pageID) return undefined;
    return { pluginName, pageID };
  } catch {
    return undefined;
  }
}

export function resolveInternalHref(
  url: string,
  libraryLinks?: LibraryNode["links"],
  resolveLibraryPaths?: boolean,
): { href: string; rawReference: string; storedPath?: string } | undefined {
  const stored = storedLibraryLink(url, libraryLinks);
  if (stored?.reference) {
    const target = libraryLink(stored.reference);
    if (target) return { href: target, rawReference: stored.reference, storedPath: stored.path };
  }
  if (/^morning:\/\//i.test(url)) {
    if (isRedactedURI(url)) {
      return { href: "", rawReference: url };
    }
    const target = libraryLink(url);
    if (target) return { href: target, rawReference: url };
  }
  const librarySchemeMatch = LIBRARY_SCHEME_RE.exec(url);
  if (librarySchemeMatch) {
    const rawPath = url.slice(librarySchemeMatch[0].length);
    if (rawPath) {
      const decoded = decodeLibraryPath(rawPath);
      const normalized = decoded.startsWith("/") ? decoded : `/${decoded}`;
      const target = libraryLink(normalized);
      if (target) return { href: target, rawReference: url, storedPath: normalized };
    }
  }
  const sameOrigin = sameOriginAppRoute(url);
  if (sameOrigin) {
    return { href: sameOrigin, rawReference: url };
  }
  if (parsePluginPageHref(url)) {
    return { href: url, rawReference: url };
  }
  if (resolveLibraryPaths && url.startsWith("/") && !url.startsWith("//")) {
    const isServer = serverPrefixes.some((prefix) => url === prefix || url.startsWith(`${prefix}/`));
    if (!isServer) {
      const decoded = decodeLibraryPath(url);
      const target = libraryLink(decoded);
      if (target) return { href: target, rawReference: decoded };
    }
  }
  return undefined;
}

export type MentionTarget = {
  kind: EntityMentionKind;
  id: string;
  path?: string;
  itemKind?: string;
  tableID?: string;
  unavailable?: boolean;
};

export function parseMentionTarget(
  rawReference: string,
  href: string,
  storedPath?: string,
  refs?: LibraryRefs,
): MentionTarget | undefined {
  if (isRedactedURI(rawReference)) {
    return { kind: "identity", id: rawReference, unavailable: true };
  }
  if (parseIdentityReference(rawReference)) {
    return { kind: "identity", id: rawReference };
  }
  const channelRef = parseChannelReference(rawReference);
  if (channelRef?.kind === "message") {
    return { kind: "message", id: rawReference };
  }
  if (channelRef?.kind === "session") {
    return { kind: "session", id: rawReference };
  }
  const messageURI = evidenceMessageURI(href);
  if (messageURI) {
    return { kind: "message", id: messageURI };
  }
  const fileMatch = /^morning:\/\/files\/([^/?#\s]+)$/i.exec(rawReference);
  if (fileMatch) {
    const id = safeDecodeURIComponent(fileMatch[1]);
    if (id === undefined) return undefined;
    return { kind: "file", id, path: storedPath ?? refs?.files?.[id]?.path, itemKind: refs?.files?.[id]?.kind };
  }
  if (LIBRARY_SCHEME_RE.test(rawReference) && storedPath) {
    const inferredKind = storedPath.endsWith(".data") ? "table" : storedPath.endsWith("/") ? "directory" : "document";
    return { kind: "file", id: storedPath, path: storedPath, itemKind: inferredKind };
  }
  const tableMatch = /^morning:\/\/tables\/([^/?#\s]+)$/i.exec(rawReference);
  if (tableMatch) {
    const id = safeDecodeURIComponent(tableMatch[1]);
    if (id === undefined) return undefined;
    return { kind: "file", id, path: storedPath ?? refs?.files?.[id]?.path, itemKind: refs?.files?.[id]?.kind ?? "table" };
  }
  const rowMatch = /^morning:\/\/tables\/([^/?#\s]+)\/rows\/([^/?#\s]+)$/i.exec(rawReference);
  if (rowMatch) {
    const tableID = safeDecodeURIComponent(rowMatch[1]);
    const id = safeDecodeURIComponent(rowMatch[2]);
    if (tableID === undefined || id === undefined) return undefined;
    return {
      kind: "relation",
      tableID,
      id,
    };
  }
  if (rawReference.startsWith("/") && !rawReference.startsWith("//") && !rawReference.includes("#") && refs?.files) {
    const direct = refs.files[rawReference];
    if (direct) {
      return { kind: "file", id: rawReference, path: direct.path, itemKind: direct.kind };
    }
    for (const [fileID, fileRef] of Object.entries(refs.files)) {
      if (fileRef.path === rawReference) {
        return { kind: "file", id: fileID, path: fileRef.path, itemKind: fileRef.kind };
      }
    }
  }
  return undefined;
}

function extractPlainLabel(children: ReactNode): string | null {
  let text = "";
  for (const child of Children.toArray(children)) {
    if (typeof child === "string" || typeof child === "number") {
      text += String(child);
    } else if (isValidElement(child)) {
      return null;
    }
  }
  return text.trim();
}

type MdastNode = {
  type: string;
  value?: string;
  url?: string;
  children?: MdastNode[];
  data?: { hProperties?: Record<string, string> };
};

const SKIP_AST_NODES = new Set([
  "code",
  "inlineCode",
  "link",
  "linkReference",
  "definition",
  "html",
  "image",
  "imageReference",
]);
function splitBareMorningURIs(value: string): MdastNode[] | null {
  const matches = findBareMorningURIs(value, true);
  if (matches.length === 0) return null;
  let cursor = 0;
  const out: MdastNode[] = [];
  for (const found of matches) {
    if (found.start > cursor) {
      out.push({ type: "text", value: value.slice(cursor, found.start) });
    }
    out.push({
      type: "link",
      url: found.uri,
      data: { hProperties: { "data-bare-morning-uri": "true" } },
      children: [{ type: "text", value: found.uri }],
    });
    cursor = found.end;
  }
  if (cursor < value.length) {
    out.push({ type: "text", value: value.slice(cursor) });
  }
  return out;
}

function walkMorningURIs(node: MdastNode) {
  if (!node.children || SKIP_AST_NODES.has(node.type)) return;
  for (let i = 0; i < node.children.length; i += 1) {
    const child = node.children[i];
    if (child.type === "text" && typeof child.value === "string") {
      const next = node.children[i + 1];
      if (
        next?.type === "link" &&
        typeof next.url === "string" &&
        child.value.endsWith("@") &&
        (Boolean(parseIdentityReference(next.url)) || LIBRARY_SCHEME_RE.test(next.url))
      ) {
        child.value = child.value.slice(0, -1);
      }
      const replacement = splitBareMorningURIs(child.value);
      if (replacement) {
        node.children.splice(i, 1, ...replacement);
        i += replacement.length - 1;
      }
      continue;
    }
    walkMorningURIs(child);
  }
}

function remarkMorningURIs() {
  return (tree: MdastNode) => {
    walkMorningURIs(tree);
  };
}

const BARE_LIBRARY_PATH_RE =
  /(^|[\s([{\u3000-\u303F\uFF00-\uFFEF,;:'"“”‘’「」『』（）、。！？：])(\/collections\/[^\s<>()[\]{}"'`“”‘’「」『』，。；：、（）【】《》！？]+|\/(?!(?:api|docs|files|health|chat|runs|automations|entities|outbox|settings|library|assistant)(?:\/|$))[^\s/<>()[\]{}"'`“”‘’「」『』，。；：、（）【】《》！？]+(?:\/[^\s/<>()[\]{}"'`“”‘’「」『』，。；：、（）【】《》！？]+)*\.(?:md|data))/g;
const PATH_TRAILING_PUNCT_RE = /[.,;:!?~'"]+$/;

function splitBareLibraryPaths(value: string): MdastNode[] | null {
  if (!value.includes("/")) return null;
  BARE_LIBRARY_PATH_RE.lastIndex = 0;
  let cursor = 0;
  const out: MdastNode[] = [];
  let match: RegExpExecArray | null;
  while ((match = BARE_LIBRARY_PATH_RE.exec(value)) !== null) {
    const prefix = match[1];
    const candidate = match[2].replace(PATH_TRAILING_PUNCT_RE, "");
    if (!candidate || candidate === "/collections/") continue;
    const start = match.index + prefix.length;
    const end = start + candidate.length;
    if (start > cursor) {
      out.push({ type: "text", value: value.slice(cursor, start) });
    }
    out.push({
      type: "link",
      url: candidate,
      children: [{ type: "text", value: candidate }],
    });
    cursor = end;
  }
  if (out.length === 0) return null;
  if (cursor < value.length) {
    out.push({ type: "text", value: value.slice(cursor) });
  }
  return out;
}

function walkLibraryPaths(node: MdastNode) {
  if (!node.children || SKIP_AST_NODES.has(node.type)) return;
  for (let i = 0; i < node.children.length; i += 1) {
    const child = node.children[i];
    if (child.type === "text" && typeof child.value === "string") {
      const replacement = splitBareLibraryPaths(child.value);
      if (replacement) {
        node.children.splice(i, 1, ...replacement);
        i += replacement.length - 1;
      }
      continue;
    }
    walkLibraryPaths(child);
  }
}

function remarkLibraryPaths() {
  return (tree: MdastNode) => {
    walkLibraryPaths(tree);
  };
}

function InternalLink({
  href,
  rawUrl,
  children,
  className,
  onNavigate,
}: {
  href: string;
  rawUrl?: string;
  children?: ReactNode;
  className?: string;
  onNavigate?: (path: string) => void;
}) {
  const router = useRouter({ warn: false });
  const evidencePeek = useEvidencePeek();
  const pluginPeek = useChatPluginPeek();
  const messageURI = (rawUrl && parseChannelReference(rawUrl)?.kind === "message" ? rawUrl : undefined) ?? evidenceMessageURI(href);
  if (messageURI && evidencePeek.available) {
    return (
      <a
        href={href}
        className={className}
        onClick={(event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
          event.preventDefault();
          event.stopPropagation();
          evidencePeek.openEvidence(messageURI);
        }}
      >
        {children}
      </a>
    );
  }
  const pluginPage = parsePluginPageHref(href);
  if (pluginPage && pluginPeek.available) {
    return (
      <a
        href={href}
        className={className}
        onClick={(event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
          event.preventDefault();
          event.stopPropagation();
          pluginPeek.openPluginPeek({
            pluginName: pluginPage.pluginName,
            pageID: pluginPage.pageID,
          });
        }}
      >
        {children}
      </a>
    );
  }
  if (href.startsWith("/files/")) {
    return (
      <a href={href} target="_blank" rel="noreferrer noopener" className={className}>
        {children}
      </a>
    );
  }
  if (onNavigate) {
    const handleClick = (event: MouseEvent<HTMLAnchorElement>) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
      event.preventDefault();
      onNavigate(href);
    };
    return <a href={href} className={className} onClick={handleClick}>{children}</a>;
  }
  if (router) {
    const target = parseRouterTarget(href);
    return (
      <Link to={target.to as never} search={target.search as never} hash={target.hash} className={className}>
        {children}
      </Link>
    );
  }
  return <a href={href} className={className}>{children}</a>;
}

/**
 * InlineMedia renders a media:// reference from the text. The message's own media item with the
 * same URL is preferred, so a video keeps its cover, duration and size; a reference that is only
 * a video's cover is left to that video's card. Without metadata or a media message type,
 * MediaView infers image/video/audio only from the media.url extension and otherwise keeps a
 * neutral attachment instead of guessing a type from its display label.
 */
function InlineMedia({ url, alt, mediaType }: { url: string; alt: string; mediaType?: string }) {
  const media = useContext(MessageMedia);
  const name = alt || undefined;
  if (media.some((m) => m.type === "video" && m.thumbnail === url)) return null;
  const known: Media | undefined = media.find((m) => m.url === url);
  return <MediaView media={known ? { ...known, name: known.name || name } : { url, type: mediaType || "file", name }} />;
}

type AnchorExtraProps = {
  "data-bare-morning-uri"?: string;
};

function renderMentionOrInternalLink({
  url,
  children,
  className,
  isBare,
  libraryLinks,
  refs,
  resolveLibraryPaths,
  onNavigate,
}: {
  url: string;
  children: ReactNode;
  className?: string;
  isBare: boolean;
  libraryLinks?: LibraryNode["links"];
  refs?: LibraryRefs;
  resolveLibraryPaths?: boolean;
  onNavigate?: (path: string) => void;
}): ReactNode | undefined {
  const internal = resolveInternalHref(url, libraryLinks, resolveLibraryPaths);
  if (!internal) return undefined;

  const plainLabel = extractPlainLabel(children);
  const mention = parseMentionTarget(internal.rawReference, internal.href, internal.storedPath, refs);
  if (mention && (isBare || plainLabel !== null)) {
    const overrideName =
      isBare || !plainLabel || plainLabel === internal.rawReference || plainLabel === url
        ? undefined
        : plainLabel;
    return (
      <EntityMentionChip
        kind={mention.kind}
        id={mention.id}
        refs={refs}
        name={overrideName}
        path={mention.path}
        itemKind={mention.itemKind}
        tableID={mention.tableID}
        unavailable={mention.unavailable}
        follow
        onNavigate={onNavigate}
      />
    );
  }
  if (!internal.href) {
    return <span>{children}</span>;
  }
  return (
    <InternalLink href={internal.href} rawUrl={internal.rawReference} className={className} onNavigate={onNavigate}>
      {children}
    </InternalLink>
  );
}

/**
 * imComponents gives image previews a block container. HTTP(S) images load inline only when
 * listed in the message's media; other remote images are links the reader can choose to open.
 * Source links labeled [type|title] show both the type and the title.
 */
function imComponents(media: Media[], refs: LibraryRefs | undefined, mediaType?: string, onNavigate?: (path: string) => void): Components {
  return {
    p: ({ node, ...props }) =>
      node?.children.some((c) => c.type === "element" && c.tagName === "img") ? <div {...props} /> : <p {...props} />,
    img: ({ src, alt }) => {
      const url = typeof src === "string" ? src : "";
      if (url.startsWith("media://")) return <InlineMedia url={url} alt={alt ?? ""} mediaType={mediaType} />;
      if (media.some((m) => m.url === url) && externalHref(url)) return <InlineMedia url={url} alt={alt ?? ""} mediaType={mediaType} />;
      return url ? (
        <a href={url} target="_blank" rel="noreferrer noopener">
          [{alt || messageText.image}]
        </a>
      ) : (
        <span>[{alt || messageText.image}]</span>
      );
    },
    a: ({ node: _node, href, children, ...props }) => {
      const url = href ?? "";
      const isBare = (props as AnchorExtraProps)["data-bare-morning-uri"] === "true";
      const parts = typeof children === "string" ? children.split("|") : [];
      const text = parts.length === 2 && parts[0].length <= 8 ? `${parts[0]}：${parts[1]}` : children;
      const resolved = renderMentionOrInternalLink({
        url,
        children: text,
        isBare,
        refs,
        onNavigate,
      });
      if (resolved) return resolved;
      const target = url.startsWith("media://") ? fileHref({ url }) : url;
      if (!target) return <span>{text}</span>;
      return (
        <a href={target} target="_blank" rel="noreferrer noopener">
          {text}
        </a>
      );
    },
  };
}

const CALLOUT_MARKER_RE = /^\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:\s*\n|\s+|$)/i;

type CalloutKind = "note" | "tip" | "important" | "warning" | "caution";

const CALLOUT_META: Record<CalloutKind, { icon: typeof Info; labelKey: "DocCalloutNote" | "DocCalloutTip" | "DocCalloutImportant" | "DocCalloutWarning" | "DocCalloutCaution"; accentClass: string }> = {
  note: { icon: Info, labelKey: "DocCalloutNote", accentClass: "text-running" },
  tip: { icon: Lightbulb, labelKey: "DocCalloutTip", accentClass: "text-success" },
  important: { icon: AlertCircle, labelKey: "DocCalloutImportant", accentClass: "text-event-run" },
  warning: { icon: AlertTriangle, labelKey: "DocCalloutWarning", accentClass: "text-warning" },
  caution: { icon: Flame, labelKey: "DocCalloutCaution", accentClass: "text-destructive" },
};

function extractCallout(children: ReactNode): { kind: CalloutKind; body: ReactNode } | undefined {
  const list = Children.toArray(children);
  const firstIdx = list.findIndex((child) => isValidElement(child));
  if (firstIdx < 0) return undefined;
  const first = list[firstIdx];
  if (!isValidElement<{ children?: ReactNode }>(first)) return undefined;
  const pChildren = Children.toArray(first.props.children);
  if (pChildren.length === 0) return undefined;
  const head = pChildren[0];
  if (typeof head !== "string") return undefined;
  const match = CALLOUT_MARKER_RE.exec(head);
  if (!match) return undefined;
  const kind = match[1].toLowerCase() as CalloutKind;
  const restHead = head.slice(match[0].length);
  const nextPChildren = restHead ? [restHead, ...pChildren.slice(1)] : pChildren.slice(1);
  const nextList = [...list];
  if (nextPChildren.length > 0) {
    nextList[firstIdx] = cloneElement(first, { key: first.key }, nextPChildren);
  } else {
    nextList.splice(firstIdx, 1);
  }
  return { kind, body: nextList };
}

function renderHighlightedCode(code: string, language: string): ReactNode {
  const tokens = highlightCodeText(code, language);
  if (tokens.length === 0) return code;
  const out: ReactNode[] = [];
  let cursor = 0;
  for (let i = 0; i < tokens.length; i += 1) {
    const tok = tokens[i];
    if (tok.from > cursor) out.push(code.slice(cursor, tok.from));
    out.push(
      <span key={i} className={tok.className}>
        {code.slice(tok.from, tok.to)}
      </span>,
    );
    cursor = tok.to;
  }
  if (cursor < code.length) out.push(code.slice(cursor));
  return out;
}

function extractTextFromChildren(children: ReactNode): string {
  let out = "";
  for (const child of Children.toArray(children)) {
    if (typeof child === "string" || typeof child === "number") out += String(child);
    else if (isValidElement<{ children?: ReactNode }>(child)) out += extractTextFromChildren(child.props.children);
  }
  return out;
}

function DocumentCodePre({ children }: { children?: ReactNode }) {
  const codeEl = Children.toArray(children).find(
    (child): child is React.ReactElement<{ className?: string; children?: ReactNode }> =>
      isValidElement(child),
  );
  const className = codeEl?.props?.className ?? "";
  const langMatch = /language-([^\s]+)/.exec(className);
  const language = langMatch ? langMatch[1] : "";
  const rawCode = extractTextFromChildren(codeEl?.props?.children ?? children).replace(/\n$/, "");
  const tokens = highlightCodeText(rawCode, language);
  const label = codeLanguageLabel(language, t("DocCodeBlock"));
  return (
    <pre className={cn("pt-9", tokens.length > 0 && "document-code-highlighted")}>
      <div className="pointer-events-none absolute inset-x-0 top-0 flex h-8 items-center justify-between px-3.5 font-sans select-none">
        <span className="truncate text-xs font-medium text-faint">{label}</span>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={t("DocCopyCode")}
          title={t("DocCopyCode")}
          className="pointer-events-auto size-6 text-muted-foreground hover:bg-hover hover:text-foreground"
          onClick={async () => {
            try {
              await copyTextToClipboard(rawCode);
              toast.success(t("DocCodeCopied"));
            } catch {
              toast.error(t("DocCopyCodeFailed"));
            }
          }}
        >
          <Copy aria-hidden className="icon-size-compact" />
        </Button>
      </div>
      <code className={className || undefined}>
        {tokens.length > 0 ? renderHighlightedCode(rawCode, language) : rawCode}
      </code>
    </pre>
  );
}

function proseComponents({
  variant,
  libraryLinks,
  refs,
  resolveLibraryPaths,
  blockRemoteImages,
  onNavigate,
}: {
  variant: "document" | "prose";
  libraryLinks?: LibraryNode["links"];
  refs?: LibraryRefs;
  resolveLibraryPaths?: boolean;
  blockRemoteImages?: boolean;
  onNavigate?: (path: string) => void;
}): Components {
  const isDoc = variant === "document";
  let headingCounter = 0;
  const docHeading = (Tag: "h2" | "h3" | "h4", level: number) =>
    ({ children }: { children?: ReactNode }) => {
      const id = `doc-h-${headingCounter++}`;
      const copyAnchor = () => {
        void copyTextToClipboard(shareableHeadingAnchorURL(id))
          .then(() => toast.success(t("DocHeadingLinkCopied")))
          .catch(() => {});
      };
      return (
        <Tag id={id} data-doc-heading-level={level} className="group/heading relative">
          {children}
          <button
            type="button"
            aria-label={t("DocCopyHeadingLink")}
            title={t("DocCopyHeadingLink")}
            onClick={copyAnchor}
            className="ml-1.5 inline-flex align-baseline font-normal text-faint opacity-0 transition-opacity hover:text-foreground focus-visible:opacity-100 group-hover/heading:opacity-100"
          >
            #
          </button>
        </Tag>
      );
    };
  return {
    p: ({ node, children, ...props }) => {
      if (isDoc) {
        const anchor = node?.children.length === 1 ? node.children[0] : undefined;
        const label =
          anchor?.type === "element" && anchor.tagName === "a" && anchor.children.length === 1
            ? anchor.children[0]
            : undefined;
        const reference = anchor?.type === "element" ? anchor.properties.href : undefined;
        if (label?.type === "text" && typeof reference === "string" && fileHref({ url: reference })) {
          return <DocumentFile key={reference} reference={reference} label={label.value} />;
        }
        return <p {...props}>{children}</p>;
      }
      return node?.children.some((c) => c.type === "element" && c.tagName === "img") ? (
        <div {...props}>{children}</div>
      ) : (
        <p {...props}>{children}</p>
      );
    },
    img: ({ node: _node, src, alt, title, ...props }) => {
      const url = typeof src === "string" ? src : "";
      if (blockRemoteImages) {
        const label = `[${alt || messageText.image}]`;
        if (url && externalHref(url)) {
          return (
            <a href={url} target="_blank" rel="noreferrer noopener" title={title}>
              {label}
            </a>
          );
        }
        return <span>{label}</span>;
      }
      if (isDoc) {
        return <DocumentImage key={url} reference={url} alt={alt} title={title} />;
      }
      if (url.startsWith("media://")) {
        if (fileHref({ url })) return <InlineMedia url={url} alt={alt ?? ""} />;
        return <span>[{alt || messageText.image}]</span>;
      }
      return <img {...props} src={src} alt={alt} title={title} />;
    },
    ...(isDoc
      ? {
          h1: docHeading("h2", 1),
          h2: docHeading("h2", 2),
          h3: docHeading("h3", 3),
          pre: ({ children }) => <DocumentCodePre>{children}</DocumentCodePre>,
          blockquote: ({ children, ...props }) => {
            const callout = extractCallout(children);
            if (!callout) return <blockquote {...props}>{children}</blockquote>;
            const meta = CALLOUT_META[callout.kind];
            const Icon = meta.icon;
            return (
              <aside data-callout={callout.kind} className={cn("doc-callout", `doc-callout-${callout.kind}`)}>
                <div className="flex items-start gap-2.5">
                  <Icon aria-hidden className={cn("mt-1 size-4 shrink-0", meta.accentClass)} />
                  <div className="min-w-0 flex-1">
                    <div className={cn("text-sm font-semibold", meta.accentClass)}>{t(meta.labelKey)}</div>
                    <div className="mt-0.5 [&>p:first-child]:mt-0 [&>p:last-child]:mb-0">{callout.body}</div>
                  </div>
                </div>
              </aside>
            );
          },
          table: ({ children }) => (
            <div className="document-table-scroll">
              <table>{children}</table>
            </div>
          ),
        }
      : {}),
    a: ({ node: _node, href, children, ...props }) => {
      const url = href ?? "";
      const isBare = (props as AnchorExtraProps)["data-bare-morning-uri"] === "true";
      const resolved = renderMentionOrInternalLink({
        url,
        children,
        className: props.className,
        isBare,
        libraryLinks,
        refs,
        resolveLibraryPaths,
        onNavigate,
      });
      if (resolved) return resolved;
      if (url.startsWith("media://")) {
        const target = fileHref({ url });
        if (!target) return <span>{children}</span>;
        return (
          <a {...props} href={target} target="_blank" rel="noreferrer noopener">
            {children}
          </a>
        );
      }
      if (!url) return <span>{children}</span>;
      return (
        <a {...props} href={href} target="_blank" rel="noreferrer noopener">
          {children}
        </a>
      );
    },
  };
}

const prosePlugins = [remarkGfm, remarkMorningURIs];
const proseLibraryPathPlugins = [remarkGfm, remarkMorningURIs, remarkLibraryPaths];
const imPlugins = [remarkGfm, remarkBreaks, remarkMorningURIs];

/**
 * Markdown is the single unified Markdown renderer across Library documents ("document"),
 * reports / assistant replies ("prose"), and IM messages ("im"). Explicit links and bare
 * morning:// URIs outside code blocks render as EntityMentionChip with EvidencePeek and HoverCard.
 */
export default function Markdown({
  text,
  variant,
  className,
  channelID,
  mediaType,
  libraryLinks,
  refs: propRefs,
  resolveLibraryPaths,
  blockRemoteImages = false,
  onNavigate,
}: MarkdownProps) {
  const resolvedVariant: MarkdownVariant = variant ?? (channelID !== undefined ? "im" : "prose");
  const media = useContext(MessageMedia);
  const contextRefs = useLibraryRefs();
  const effectiveRefs = useMemo(
    () => (propRefs && contextRefs !== propRefs ? mergeLibraryRefs(contextRefs, propRefs) : propRefs ?? contextRefs),
    [contextRefs, propRefs],
  );
  const transformUrl = (url: string) =>
    url.startsWith("media://") || resolveInternalHref(url, libraryLinks, resolveLibraryPaths)
      ? url
      : defaultUrlTransform(url);

  const components =
    resolvedVariant === "im"
      ? imComponents(media, effectiveRefs, mediaType, onNavigate)
      : proseComponents({
          variant: resolvedVariant,
          libraryLinks,
          refs: effectiveRefs,
          resolveLibraryPaths,
          blockRemoteImages,
          onNavigate,
        });

  const content = (
    <ReactMarkdown
      remarkPlugins={resolvedVariant === "im" ? imPlugins : resolveLibraryPaths ? proseLibraryPathPlugins : prosePlugins}
      urlTransform={transformUrl}
      components={components}
    >
      {text}
    </ReactMarkdown>
  );

  if (resolvedVariant === "document") {
    return <article className={cn("prose-document", className)}>{content}</article>;
  }
  return <div className={className ?? "prose-morning"}>{content}</div>;
}
