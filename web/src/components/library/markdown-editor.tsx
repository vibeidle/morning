import { useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { createRoot } from "react-dom/client";
import { QueryClientContext, type InfiniteData, type QueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Check, ChevronDown, Code, Columns3, Copy, FileText, GripVertical, Heading1, Heading2, Heading3, Image, LayoutDashboard, Link, List, ListOrdered, ListTodo, Minus, Paperclip, Plus, Rows3, Table, Table2, TextAlignStart, TextQuote, Trash2, Upload, X } from "lucide-react";
import { Editor, defaultValueCtx, editorViewCtx, parserCtx, remarkStringifyOptionsCtx, rootCtx, serializerCtx } from "@milkdown/kit/core";
import { codeBlockSchema, commonmark, linkSchema, toggleEmphasisCommand, toggleInlineCodeCommand, toggleStrongCommand, wrapInBlockquoteCommand, wrapInHeadingCommand } from "@milkdown/kit/preset/commonmark";
import { gfm, toggleStrikethroughCommand } from "@milkdown/kit/preset/gfm";
import { history, redoCommand } from "@milkdown/kit/plugin/history";
import { lift, setBlockType } from "@milkdown/kit/prose/commands";
import { liftListItem, sinkListItem, wrapInList } from "@milkdown/kit/prose/schema-list";
import { addColumnAfter, addRowAfter, deleteColumn, deleteRow, deleteTable, isInTable } from "@milkdown/kit/prose/tables";
import { Plugin, PluginKey, Selection, TextSelection, type EditorState } from "@milkdown/kit/prose/state";
import { DOMSerializer, type Node as ProseNode, type NodeType } from "@milkdown/kit/prose/model";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { InputRule, textblockTypeInputRule } from "@milkdown/kit/prose/inputrules";
import { $inputRule, $prose, callCommand, getMarkdown } from "@milkdown/kit/utils";
import { defaultUrlTransform } from "react-markdown";
import { MatchBadge } from "@/components/entities/entity-ui";
import { EntityMentionChip, type EntityMentionKind } from "@/components/entity-mention-chip";
import { parseMentionTarget, resolveInternalHref } from "@/components/markdown";
import { avatarSrc } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import { Avatar, Badge } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/menu";
import { Progress } from "@/components/ui/progress";
import { documentMarkdownOptions, markdownRoundTrips, unescapeGitHubCallouts } from "@/lib/markdown-roundtrip";
import { client, errorMessage, unwrap, type Channel, type DirectoryExcludedChannel, type DirectoryItem, type DirectoryPage, type Schemas } from "@/lib/api";
import { channelKeys, channelLabel } from "@/lib/channels";
import { formatDirectoryChannelContext } from "@/lib/entities";
import { copyTextToClipboard } from "@/lib/clipboard";
import { browserDropFiles, chooseFiles, uploadDropError, uploadFile, useFileDropHandles, type UploadSource } from "@/lib/file-upload";
import { cn, fileHref } from "@/lib/utils";
import { basename, libraryName, parentPath, requestID, libraryLink, type LibraryNode } from "@/lib/library";
import { libraryKeys } from "@/lib/library-listing";
import { findBareMorningURIs, mergeLibraryRefs, type LibraryRefs } from "@/lib/library-refs";
import { assistantText } from "@/locales/assistant";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { shellText as t, tableText as wt } from "@/locales/library";
import { CODE_LANGUAGE_OPTIONS, codeLanguageLabel, documentCodeColors } from "./document-code";
import { DocumentFile, DocumentFileCard, DocumentImage } from "./document-file";
import "@milkdown/kit/prose/view/style/prosemirror.css";
import "@milkdown/kit/prose/tables/style/tables.css";

const textStyles = [
  { label: "DocText", level: 0, icon: TextAlignStart },
  { label: "DocHeading1", level: 1, icon: Heading1 },
  { label: "DocHeading2", level: 2, icon: Heading2 },
  { label: "DocHeading3", level: 3, icon: Heading3 },
] as const;
const blocks = [
  ...textStyles,
  { label: "DocBullet", icon: List, aliases: "bulleted list" },
  { label: "DocNumbered", icon: ListOrdered, aliases: "numbered list" },
  { label: "DocTodo", icon: ListTodo, aliases: "to-do list task" },
  { label: "DocQuote", icon: TextQuote },
  { label: "DocCodeBlock", icon: Code },
  { label: "DocTable", icon: Table },
  { label: "DocDivider", icon: Minus },
  { label: "DocImageURL", icon: Image },
  { label: "DocImageUpload", icon: Upload, upload: "image/*" },
  { label: "DocFile", icon: Paperclip, upload: "" },
] as const;
const marks = [
  ["DocBold", <b aria-hidden>B</b>, toggleStrongCommand], ["DocItalic", <i aria-hidden>I</i>, toggleEmphasisCommand],
  ["DocStrike", <s aria-hidden>S</s>, toggleStrikethroughCommand], ["DocInlineCode", <Code aria-hidden className="icon-size-compact" />, toggleInlineCodeCommand],
] as const;

const taskRule = $inputRule(() => new InputRule(/^\[\] $/, (state, _match, from, to) => {
  const { bullet_list, list_item, paragraph } = state.schema.nodes;
  return state.tr.replaceWith(from - 1, to + 1, bullet_list.create(null, list_item.create({ checked: false }, paragraph.create())));
}));
const fenceRule = $inputRule(ctx => textblockTypeInputRule(/^```$/, codeBlockSchema.type(ctx)));

type ActiveMarks = {
  strong: boolean;
  emphasis: boolean;
  strike: boolean;
  inlineCode: boolean;
  link: boolean;
};

type Popup = {
  mode: "format" | "slash" | "mention" | "link" | "image";
  x: number;
  above: number;
  below: number;
  query?: string;
  from?: number;
  to?: number;
  level?: number;
  activeMarks?: ActiveMarks;
};

function readActiveMarks(state: EditorState): ActiveMarks {
  const { selection, storedMarks, schema } = state;
  const hasMark = (name: string) => {
    const type = schema.marks[name];
    if (!type) return false;
    if (selection.empty) {
      return Boolean(type.isInSet(storedMarks ?? selection.$from.marks()));
    }
    return state.doc.rangeHasMark(selection.from, selection.to, type);
  };
  return {
    strong: hasMark("strong"),
    emphasis: hasMark("emphasis"),
    strike: hasMark("strike_through"),
    inlineCode: hasMark("inlineCode") || hasMark("code"),
    link: hasMark("link"),
  };
}

const CALLOUT_DECO_RE = /^\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:\s|$)/i;

const documentStructureDecorations = $prose(() => {
  const decorate = (doc: ProseNode) => {
    const decos: Decoration[] = [];
    let headingIndex = 0;
    doc.descendants((node, pos) => {
      if (node.type.name === "heading") {
        const level = Number(node.attrs.level);
        if (level >= 1 && level <= 3) {
          decos.push(Decoration.node(pos, pos + node.nodeSize, {
            id: `doc-h-${headingIndex++}`,
            "data-doc-heading-level": String(level),
          }));
        }
        return false;
      }
      if (node.type.name === "blockquote") {
        const match = CALLOUT_DECO_RE.exec(node.textContent);
        if (match) {
          const kind = match[1].toLowerCase();
          decos.push(Decoration.node(pos, pos + node.nodeSize, {
            class: `doc-callout doc-callout-${kind}`,
            "data-callout": kind,
          }));
        }
      }
      return true;
    });
    return DecorationSet.create(doc, decos);
  };
  const plugin: Plugin<DecorationSet> = new Plugin({
    state: {
      init: (_config, state) => decorate(state.doc),
      apply: (tr, prev) => (tr.docChanged ? decorate(tr.doc) : prev),
    },
    props: {
      decorations: state => plugin.getState(state),
      attributes: (state): Record<string, string> => {
        const empty = state.doc.childCount === 1 && state.doc.firstChild?.type.name === "paragraph" && state.doc.firstChild.content.size === 0;
        return empty
          ? { "data-empty": "true", "data-placeholder": t("DocEmptyPlaceholder") }
          : { "data-empty": "false" };
      },
    },
  });
  return plugin;
});
type Props = {
  value: string;
  syncVersion?: number;
  headerRegion?: RefObject<HTMLDivElement | null>;
  refs?: LibraryRefs;
  libraryLinks?: LibraryNode["links"];
  onChange: (value: string) => void;
  onPendingUploads?: (pending: boolean) => void;
  onBlur: () => void;
  onSource: (guarded: boolean) => void;
  navigate: (path: string) => void;
  resolveLink: (href: string) => string | undefined;
  findQuery?: string;
  findActiveIndex?: number;
  findScrollTrigger?: number;
  onFindMatchesChange?: (count: number) => void;
  onContentReady?: () => void;
  editorFocusRef?: RefObject<(() => void) | null>;
};

type UploadDecoration = { add?: Decoration; remove?: string; replace?: Decoration[] };
const uploadDecorations = new PluginKey<DecorationSet>("document-uploads");

type FindRange = { from: number; to: number };
type FindPluginState = {
  query: string;
  activeIndex: number;
  matches: FindRange[];
  decorations: DecorationSet;
};
type FindPluginMeta = {
  query: string;
  activeIndex: number;
};
const findDecorations = new PluginKey<FindPluginState>("document-find");

function collectDocumentFindMatches(doc: ProseNode, rawQuery: string): FindRange[] {
  const query = rawQuery.trim().toLowerCase();
  if (!query) return [];
  const matches: FindRange[] = [];
  doc.descendants((node, pos) => {
    if (!node.isTextblock) return true;
    let blockText = "";
    const segments: Array<{ textOffset: number; docPos: number; length: number }> = [];
    let offset = pos + 1;
    for (let i = 0; i < node.childCount; i += 1) {
      const child = node.child(i);
      if (child.isText && child.text) {
        segments.push({ textOffset: blockText.length, docPos: offset, length: child.text.length });
        blockText += child.text;
      } else {
        blockText += "\uFFFC";
      }
      offset += child.nodeSize;
    }
    if (!blockText) return false;
    const lower = blockText.toLowerCase();
    const mapOffset = (targetOffset: number, isEnd: boolean): number | null => {
      for (const seg of segments) {
        const segEnd = seg.textOffset + seg.length;
        if (isEnd ? (targetOffset > seg.textOffset && targetOffset <= segEnd) : (targetOffset >= seg.textOffset && targetOffset < segEnd)) {
          return seg.docPos + (targetOffset - seg.textOffset);
        }
      }
      return null;
    };
    let cursor = 0;
    while (cursor <= lower.length - query.length) {
      const idx = lower.indexOf(query, cursor);
      if (idx < 0) break;
      const from = mapOffset(idx, false);
      const to = mapOffset(idx + query.length, true);
      if (from !== null && to !== null && from < to) {
        matches.push({ from, to });
      }
      cursor = idx + Math.max(1, query.length);
    }
    return false;
  });
  return matches;
}

function buildFindPluginState(doc: ProseNode, query: string, activeIndex: number): FindPluginState {
  const matches = collectDocumentFindMatches(doc, query);
  if (!matches.length) {
    return { query, activeIndex: 0, matches: [], decorations: DecorationSet.empty };
  }
  const safeActive = ((activeIndex % matches.length) + matches.length) % matches.length;
  const decos = matches.map((match, index) =>
    Decoration.inline(
      match.from,
      match.to,
      index === safeActive
        ? { class: "doc-find-match doc-find-match-active", "data-doc-find-match": "true", "data-doc-find-active": "true" }
        : { class: "doc-find-match", "data-doc-find-match": "true" },
    ),
  );
  return {
    query,
    activeIndex: safeActive,
    matches,
    decorations: DecorationSet.create(doc, decos),
  };
}

function isInsideNodeType(state: EditorState, nodeType: NodeType | undefined): boolean {
  if (!nodeType) return false;
  const { $from } = state.selection;
  for (let depth = $from.depth; depth > 0; depth -= 1) {
    if ($from.node(depth).type === nodeType) return true;
  }
  return false;
}

function applyHeadingLevel(view: EditorView, level: 0 | 1 | 2 | 3): boolean {
  const { state, dispatch } = view;
  const { heading, paragraph } = state.schema.nodes;
  if (!paragraph || !heading) return false;
  if (level === 0) {
    return setBlockType(paragraph)(state, dispatch);
  }
  const current = state.selection.$from.parent;
  if (current.type === heading && Number(current.attrs.level) === level) {
    return setBlockType(paragraph)(state, dispatch);
  }
  return setBlockType(heading, { level })(state, dispatch);
}

function toggleListBlock(view: EditorView, kind: "ordered" | "bullet" | "todo"): boolean {
  const { state, dispatch } = view;
  const { ordered_list, bullet_list, list_item } = state.schema.nodes;
  if (!ordered_list || !bullet_list || !list_item) return false;
  const { $from } = state.selection;
  let itemDepth = -1;
  for (let depth = $from.depth; depth > 0; depth -= 1) {
    if ($from.node(depth).type === list_item) {
      itemDepth = depth;
      break;
    }
  }
  if (itemDepth > 0) {
    const listDepth = itemDepth - 1;
    const itemNode = $from.node(itemDepth);
    const parentList = listDepth > 0 ? $from.node(listDepth) : null;
    const currentKind: "ordered" | "bullet" | "todo" | null =
      parentList?.type === ordered_list
        ? "ordered"
        : parentList?.type === bullet_list
          ? itemNode.attrs.checked != null
            ? "todo"
            : "bullet"
          : null;
    if (currentKind === kind) {
      return liftListItem(list_item)(state, dispatch);
    }
    if (parentList && listDepth > 0) {
      const tr = state.tr;
      const listPos = $from.before(listDepth);
      if (kind === "ordered") {
        tr.setNodeMarkup(listPos, ordered_list, { order: 1 });
      } else if (parentList.type === ordered_list) {
        tr.setNodeMarkup(listPos, bullet_list, null);
      }
      let childPos = listPos + 1;
      for (let i = 0; i < parentList.childCount; i += 1) {
        const child = parentList.child(i);
        if (child.type === list_item) {
          tr.setNodeMarkup(childPos, undefined, {
            ...child.attrs,
            checked: kind === "todo" ? false : null,
            listType: kind === "ordered" ? "ordered" : "bullet",
            label: kind === "ordered" ? `${i + 1}.` : "•",
          });
        }
        childPos += child.nodeSize;
      }
      dispatch(tr.scrollIntoView());
      return true;
    }
  }
  const targetList = kind === "ordered" ? ordered_list : bullet_list;
  const listAttrs = kind === "ordered" ? { order: 1 } : undefined;
  return wrapInList(targetList, listAttrs)(state, tr => {
    let orderIndex = 1;
    tr.doc.nodesBetween(tr.selection.from, tr.selection.to, (node, pos) => {
      if (node.type === list_item) {
        tr.setNodeMarkup(pos, undefined, {
          ...node.attrs,
          checked: kind === "todo" ? false : null,
          listType: kind === "ordered" ? "ordered" : "bullet",
          label: kind === "ordered" ? `${orderIndex}.` : "•",
        });
        orderIndex += 1;
      }
    });
    dispatch(tr.scrollIntoView());
  });
}

function resolveLinkSelection(view: EditorView): { from: number; to: number; existingHref: string } {
  const { state } = view;
  const { selection, doc } = state;
  const linkMarkType = state.schema.marks.link;
  if (!linkMarkType) return { from: selection.from, to: selection.to, existingHref: "" };

  const expandLinkAt = (pos: number): { from: number; to: number; existingHref: string } | null => {
    const resolved = doc.resolve(pos);
    const parent = resolved.parent;
    if (!parent.isTextblock) return null;
    const parentStart = resolved.start();
    let offset = parentStart;
    for (let i = 0; i < parent.childCount; i += 1) {
      const child = parent.child(i);
      const childStart = offset;
      const childEnd = offset + child.nodeSize;
      offset = childEnd;
      if (!child.isText) continue;
      if (pos >= childStart && pos <= childEnd) {
        const mark = child.marks.find(entry => entry.type === linkMarkType);
        if (mark) {
          const href = String(mark.attrs.href ?? "");
          let from = childStart;
          let to = childEnd;
          let prevOffset = childStart;
          for (let j = i - 1; j >= 0; j -= 1) {
            const prev = parent.child(j);
            const prevMark = prev.isText ? prev.marks.find(entry => entry.type === linkMarkType) : undefined;
            if (!prevMark || String(prevMark.attrs.href ?? "") !== href) break;
            prevOffset -= prev.nodeSize;
            from = prevOffset;
          }
          let nextOffset = childEnd;
          for (let j = i + 1; j < parent.childCount; j += 1) {
            const next = parent.child(j);
            const nextMark = next.isText ? next.marks.find(entry => entry.type === linkMarkType) : undefined;
            if (!nextMark || String(nextMark.attrs.href ?? "") !== href) break;
            nextOffset += next.nodeSize;
            to = nextOffset;
          }
          return { from, to, existingHref: href };
        }
      }
    }
    return null;
  };

  if (selection.empty) {
    const expanded = expandLinkAt(selection.from);
    if (expanded) return expanded;
    return { from: selection.from, to: selection.to, existingHref: "" };
  }

  let existingHref = "";
  doc.nodesBetween(selection.from, selection.to, node => {
    if (existingHref || !node.isText) return;
    const mark = node.marks.find(entry => entry.type === linkMarkType);
    if (mark) existingHref = String(mark.attrs.href ?? "");
  });
  return { from: selection.from, to: selection.to, existingHref };
}

type MentionPortalEntry = {
  key: string;
  container: HTMLSpanElement;
  kind: EntityMentionKind;
  id: string;
  name?: string;
  path?: string;
  itemKind?: string;
  tableID?: string;
  unavailable?: boolean;
};

type LibraryNodeMatch = Schemas["http.LibraryNodeMatchResp"] & { id?: string };

type LibraryMentionItem = {
  id?: string;
  path: string;
  kind: "document" | "table" | "dashboard";
  name: string;
};

type MentionOption =
  | { group: "people"; key: string; item: DirectoryItem }
  | { group: "library"; key: string; item: LibraryMentionItem };

const recentLibraryStorageKey = "morning-library-recent";

function encodeLibraryHref(rawPath: string): string {
  return rawPath
    .split("/")
    .map(segment => encodeURIComponent(segment).replaceAll("(", "%28").replaceAll(")", "%29"))
    .join("/");
}

function readRecentLibraryMentionItems(): LibraryMentionItem[] {
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(recentLibraryStorageKey) ?? "[]");
    if (!Array.isArray(raw)) return [];
    const out: LibraryMentionItem[] = [];
    for (const entry of raw) {
      if (!entry || typeof entry !== "object") continue;
      const value = entry as Record<string, unknown>;
      if (
        typeof value.path === "string" &&
        typeof value.name === "string" &&
        (value.kind === "document" || value.kind === "table" || value.kind === "dashboard")
      ) {
        out.push({
          id: typeof value.id === "string" && value.id ? value.id : undefined,
          path: value.path,
          kind: value.kind,
          name: value.name,
        });
      }
    }
    return out;
  } catch {
    return [];
  }
}

function collectCachedLibraryItems(queryClient: QueryClient | undefined): LibraryMentionItem[] {
  const byPath = new Map<string, LibraryMentionItem>();
  for (const recent of readRecentLibraryMentionItems()) {
    byPath.set(recent.path, recent);
  }
  const cachedTrees = queryClient?.getQueriesData<InfiniteData<LibraryNode[]>>({
    queryKey: libraryKeys.childrenPrefix(),
  }) ?? [];
  for (const [, data] of cachedTrees) {
    if (!data?.pages) continue;
    for (const page of data.pages) {
      for (const node of page) {
        if (!node.path || (node.kind !== "document" && node.kind !== "table" && node.kind !== "dashboard")) continue;
        const existing = byPath.get(node.path);
        if (!existing) {
          byPath.set(node.path, {
            id: node.id,
            path: node.path,
            kind: node.kind,
            name: node.definition?.name || libraryName(node),
          });
        } else if (!existing.id && node.id) {
          existing.id = node.id;
        }
      }
    }
  }
  return [...byPath.values()];
}

type MentionPluginState = {
  decorations: DecorationSet;
  portals: MentionPortalEntry[];
  focused: boolean;
};

type MentionPluginMeta = {
  focused?: boolean;
  refresh?: boolean;
};

const mentionDecorations = new PluginKey<MentionPluginState>("document-mentions");

function hasCodeMark(node: ProseNode): boolean {
  return node.marks.some(mark => mark.type.name === "inlineCode" || mark.type.name === "code");
}

function buildMentionDecorations(
  doc: ProseNode,
  selection: Selection,
  focused: boolean,
  libraryLinks: LibraryNode["links"] | undefined,
  refs: LibraryRefs | undefined,
  containers: Map<string, HTMLSpanElement>,
): MentionPluginState {
  const decos: Decoration[] = [];
  const portals: MentionPortalEntry[] = [];
  const activeKeys = new Set<string>();

  const pushMention = (
    from: number,
    to: number,
    kind: EntityMentionKind,
    id: string,
    overrideName?: string,
    path?: string,
    itemKind?: string,
    tableID?: string,
    unavailable?: boolean,
  ) => {
    if (focused && selection.from < to && selection.to > from) {
      return;
    }
    const key = `${from}:${to}:${kind}:${id}:${overrideName ?? ""}:${path ?? ""}:${itemKind ?? ""}:${unavailable ? 1 : 0}`;
    activeKeys.add(key);
    let container = containers.get(key);
    if (!container) {
      container = document.createElement("span");
      container.contentEditable = "false";
      container.setAttribute("data-mention-portal", "");
      container.className = "inline-flex h-5 items-center align-[-0.32em] leading-none";
      container.addEventListener("mousedown", event => {
        if (event.button === 0) event.preventDefault();
      });
      containers.set(key, container);
    }
    decos.push(
      Decoration.inline(from, to, { class: "hidden", "aria-hidden": "true" }),
      Decoration.widget(from, () => container, {
        key,
        side: -1,
        stopEvent: () => true,
        ignoreSelection: true,
      }),
    );
    portals.push({ key, container, kind, id, name: overrideName, path, itemKind, tableID, unavailable });
  };

  doc.descendants((node, pos) => {
    if (node.type.name === "code_block") return false;
    if (!node.inlineContent) return true;
    if (node.type.name === "paragraph" && standaloneFile(node)) return false;

    let offset = pos + 1;
    let i = 0;
    while (i < node.childCount) {
      const child = node.child(i);
      if (!child.isText || !child.text || hasCodeMark(child)) {
        offset += child.nodeSize;
        i += 1;
        continue;
      }
      const linkMark = child.marks.find(mark => mark.type.name === "link");
      if (linkMark) {
        const href = String(linkMark.attrs.href ?? "");
        const startPos = offset;
        let endPos = offset + child.nodeSize;
        let labelText = child.text;
        let j = i + 1;
        while (j < node.childCount) {
          const next = node.child(j);
          if (!next.isText || !next.text || hasCodeMark(next)) break;
          const nextLink = next.marks.find(mark => mark.type.name === "link");
          if (!nextLink || String(nextLink.attrs.href ?? "") !== href) break;
          labelText += next.text;
          endPos += next.nodeSize;
          j += 1;
        }
        const internal = resolveInternalHref(href, libraryLinks, true);
        if (internal) {
          const mention = parseMentionTarget(internal.rawReference, internal.href, internal.storedPath, refs);
          if (mention) {
            const trimmed = labelText.trim();
            const overrideName =
              !trimmed || trimmed === internal.rawReference || trimmed === href ? undefined : trimmed;
            pushMention(startPos, endPos, mention.kind, mention.id, overrideName, mention.path, mention.itemKind, mention.tableID, mention.unavailable);
          }
        }
        offset = endPos;
        i = j;
        continue;
      }

      const bareMatches = findBareMorningURIs(child.text, true);
      for (const found of bareMatches) {
        const internal = resolveInternalHref(found.uri, libraryLinks, true);
        if (!internal) continue;
        const mention = parseMentionTarget(internal.rawReference, internal.href, internal.storedPath, refs);
        if (mention) {
          pushMention(
            offset + found.start,
            offset + found.end,
            mention.kind,
            mention.id,
            undefined,
            mention.path,
            mention.itemKind,
            mention.tableID,
            mention.unavailable,
          );
          continue;
        }
        const from = offset + found.start;
        const to = offset + found.end;
        if (focused && selection.from < to && selection.to > from) {
          continue;
        }
        const linkKey = `bare:${from}:${to}:${found.uri}:${internal.href}`;
        activeKeys.add(linkKey);
        let linkEl = containers.get(linkKey);
        if (!linkEl) {
          const anchor = document.createElement("a");
          anchor.href = internal.href;
          anchor.setAttribute("data-bare-morning-uri", "true");
          anchor.setAttribute("data-document-link", found.uri);
          anchor.contentEditable = "false";
          anchor.className = "underline decoration-faint underline-offset-[3px] hover:decoration-foreground";
          if (internal.href.startsWith("/files/")) {
            anchor.target = "_blank";
            anchor.rel = "noreferrer noopener";
          }
          anchor.addEventListener("mousedown", (event) => {
            if (event.button === 0) event.preventDefault();
          });
          anchor.textContent = found.uri;
          linkEl = anchor;
          containers.set(linkKey, linkEl);
        }
        decos.push(
          Decoration.inline(from, to, { class: "hidden", "aria-hidden": "true" }),
          Decoration.widget(from, () => linkEl, {
            key: linkKey,
            side: -1,
            stopEvent: () => false,
            ignoreSelection: true,
          }),
        );
      }
      offset += child.nodeSize;
      i += 1;
    }
    return false;
  });

  for (const key of containers.keys()) {
    if (!activeKeys.has(key)) containers.delete(key);
  }

  return {
    decorations: decos.length > 0 ? DecorationSet.create(doc, decos) : DecorationSet.empty,
    portals,
    focused,
  };
}

function sameMentionPortals(a: readonly MentionPortalEntry[], b: readonly MentionPortalEntry[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (a[i].key !== b[i].key || a[i].container !== b[i].container) return false;
  }
  return true;
}

function mountBlock(tag: "span" | "div") {
  const dom = document.createElement(tag);
  dom.contentEditable = "false";
  const root = createRoot(dom);
  return { dom, render: (child: ReactNode) => root.render(child), destroy: () => queueMicrotask(() => root.unmount()), stopEvent: () => true, ignoreMutation: () => true };
}

function CodeBlockToolbar({
  language,
  onSelectLanguage,
  onCopy,
}: {
  language: string;
  onSelectLanguage: (lang: string) => void;
  onCopy: () => void;
}) {
  const label = codeLanguageLabel(language, t("DocCodePlainText"));
  return (
    <div className="pointer-events-none flex h-8 items-center justify-between px-2 font-sans select-none">
      <div className="pointer-events-auto relative">
        <DropdownMenu modal={false}>
          <DropdownMenuTrigger asChild>
            <button
              type="button"
              aria-label={t("DocCodeLanguage")}
              onMouseDown={(event) => event.preventDefault()}
              className="inline-flex h-6 items-center gap-1 rounded-control px-2 text-xs font-medium text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
            >
              <span className="max-w-36 truncate">{label}</span>
              <ChevronDown aria-hidden className="size-3 shrink-0 opacity-75" />
            </button>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align="start"
            className="max-h-56 w-40 overflow-y-auto p-1"
            onCloseAutoFocus={(event) => event.preventDefault()}
          >
            {CODE_LANGUAGE_OPTIONS.map((option) => {
              const active = option.value === language.trim().toLowerCase();
              const optLabel = option.label || t("DocCodePlainText");
              return (
                <DropdownMenuItem
                  key={option.value || "__plain"}
                  onSelect={() => onSelectLanguage(option.value)}
                  className={cn(
                    "flex h-7 items-center gap-2 px-2 text-xs",
                    active ? "font-medium text-foreground" : "text-muted-foreground",
                  )}
                >
                  <span className="min-w-0 flex-1 truncate">{optLabel}</span>
                  {active && <Check aria-hidden className="size-3.5 shrink-0" />}
                </DropdownMenuItem>
              );
            })}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <Button
        variant="ghost"
        size="icon-sm"
        className="pointer-events-auto size-6 text-muted-foreground hover:bg-hover hover:text-foreground"
        aria-label={t("DocCopyCode")}
        title={t("DocCopyCode")}
        onClick={onCopy}
      >
        <Copy className="icon-size-compact" />
      </Button>
    </div>
  );
}

function codeBlockView(node: ProseNode, view: EditorView, getPos: () => number | undefined) {
  const { dom, contentDOM } = DOMSerializer.renderSpec(document, node.type.spec.toDOM!(node));
  const actions = mountBlock("div");
  actions.dom.className = "document-code-actions pointer-events-none absolute inset-x-0 top-0 select-none font-sans";
  let current = node;
  const renderActions = () => {
    const language = String(current.attrs.language ?? "");
    actions.render(
      <CodeBlockToolbar
        language={language}
        onSelectLanguage={(nextLang) => {
          const pos = getPos();
          if (pos === undefined) return;
          view.dispatch(view.state.tr.setNodeMarkup(pos, undefined, { ...current.attrs, language: nextLang }));
          view.focus();
        }}
        onCopy={() => {
          void (async () => {
            try {
              await copyTextToClipboard(current.textContent);
              toast.success(t("DocCodeCopied"));
            } catch {
              toast.error(t("DocCopyCodeFailed"));
            }
          })();
        }}
      />,
    );
  };
  renderActions();
  dom.insertBefore(actions.dom, contentDOM ?? null);
  return {
    dom,
    contentDOM,
    destroy: actions.destroy,
    stopEvent: (event: Event) => event.target instanceof Node && actions.dom.contains(event.target),
    ignoreMutation: (mutation: { target: Node }) => actions.dom.contains(mutation.target),
    update: (next: ProseNode) => {
      if (next.type !== node.type) return false;
      const langChanged = next.attrs.language !== current.attrs.language;
      current = next;
      if (langChanged) renderActions();
      return true;
    },
  };
}

function externalDocumentURL(raw: string): string | undefined {
  if (!raw || raw.trim() !== raw) return undefined;
  if (raw.startsWith("/files/") || raw === "/docs" || raw === "/docs/") return raw;
  try {
    const parsed = new URL(raw);
    const protocol = parsed.protocol.toLowerCase();
    if (protocol === "http:" || protocol === "https:") return parsed.host ? parsed.toString() : undefined;
    if (protocol === "mailto:") return parsed.pathname ? parsed.toString() : undefined;
  } catch {
    return undefined;
  }
  return undefined;
}

function standaloneFile(node: ProseNode) {
  const text = node.childCount === 1 ? node.firstChild : null;
  const link = text?.isText && text.marks.length === 1 && text.marks.find(mark => mark.type.name === "link");
  return link && fileHref({ url: link.attrs.href }) ? { reference: link.attrs.href as string, label: text?.text ?? "" } : undefined;
}

function slashQuery(view: EditorView) {
  const { empty, $from } = view.state.selection;
  return empty && $from.parent.type.name === "paragraph" && $from.parentOffset === $from.parent.content.size
    ? /^\/([^/\n]*)$/.exec($from.parent.textContent)?.[1] : undefined;
}

const MENTION_TRIGGER_RE =
  /(?:^|[\s([{\u3000-\u303F\uFF00-\uFFEF,;:'"“”‘’「」『』（）、。！？：])@([^\s@\0\n]{0,40})$/;

function mentionQuery(view: EditorView): { query: string; from: number; to: number } | undefined {
  const { selection, storedMarks } = view.state;
  if (!(selection instanceof TextSelection) || !selection.empty) return undefined;
  const { $from } = selection;
  if (!$from.parent.isTextblock || $from.parent.type.name === "code_block") return undefined;
  const activeMarks = storedMarks ?? $from.marks();
  const isBlockedMark = (name: string) => name === "inlineCode" || name === "code" || name === "link";
  if (activeMarks.some(mark => isBlockedMark(mark.type.name))) return undefined;
  if ($from.nodeBefore?.isText && $from.nodeBefore.marks.some(mark => isBlockedMark(mark.type.name))) return undefined;
  const before = $from.parent.textBetween(0, $from.parentOffset, "\0", "\0");
  const match = MENTION_TRIGGER_RE.exec(before);
  if (!match) return undefined;
  const query = match[1];
  const from = $from.pos - (query.length + 1);
  return { query, from, to: $from.pos };
}

const matchingBlocks = (query: string) => {
  const normalized = query.trim().toLowerCase();
  return blocks.filter(item => t(item.label).toLowerCase().includes(normalized) || item.label.slice(3).toLowerCase().includes(normalized) || ("aliases" in item && item.aliases.includes(normalized)));
};

function insertSlashBlock(view: EditorView, block: ProseNode) {
  if (slashQuery(view) === undefined) return;
  const canReplace = ({ $from }: Selection) => $from.node(-1).canReplaceWith($from.index(-1), $from.indexAfter(-1), block.type);
  let change = view.state.tr;
  const listItem = view.state.schema.nodes.list_item;
  if (!canReplace(change.selection) && change.selection.$from.node(-1).type === listItem) {
    liftListItem(listItem)(view.state, lifted => { change = lifted; });
  }
  if (!canReplace(change.selection)) return;
  const { $from } = change.selection;
  const start = $from.before();
  change.replaceWith(start, $from.after(), block);
  if (block.type.name === "hr" && start + block.nodeSize === change.doc.content.size) {
    change.insert(change.doc.content.size, view.state.schema.nodes.paragraph.create());
  }
  const selection = Selection.findFrom(change.doc.resolve(start), 1, true);
  if (selection) change.setSelection(selection);
  view.dispatch(change.scrollIntoView());
  view.focus();
}

export function MarkdownEditor(props: Props) {
  const queryClient = useContext(QueryClientContext);
  const initial = useRef(props.value);
  const [optimisticRefs, setOptimisticRefs] = useState<LibraryRefs | undefined>(undefined);
  const effectiveRefs = useMemo(
    () => (optimisticRefs ? mergeLibraryRefs(props.refs, optimisticRefs) : props.refs),
    [props.refs, optimisticRefs],
  );
  const latest = useRef({ ...props, refs: effectiveRefs });
  const root = useRef<HTMLDivElement>(null);
  const chooser = useRef<HTMLInputElement>(null);
  const popupBox = useRef<HTMLDivElement>(null);
  const chooseForSlash = useRef(false);
  const queue = useRef<(view: EditorView, files: UploadSource[], position?: number) => void>(undefined);
  const editor = useRef<Editor | undefined>(undefined);
  const syncDocument = useRef<(value: string) => void>(undefined);
  const linkInputRef = useRef<HTMLInputElement>(null);
  const imageInputRef = useRef<HTMLInputElement>(null);
  const linkRangeRef = useRef<{ from: number; to: number; hadLink: boolean } | null>(null);
  const openLinkEditorRef = useRef<(view: EditorView) => void>(() => {});
  const [popup, setPopup] = useState<Popup>();
  const [linkDraft, setLinkDraft] = useState("");
  const [imageDraft, setImageDraft] = useState("");
  const [styleMenuOpen, setStyleMenuOpen] = useState(false);
  const [tableActive, setTableActive] = useState<{ top: number; left: number } | undefined>(undefined);
  const [hoveredBlock, setHoveredBlock] = useState<{ index: number; top: number } | undefined>(undefined);
  const [blockMenuOpen, setBlockMenuOpen] = useState(false);
  const [selected, select] = useState(0);
  const [dragging, setDragging] = useState(false);
  const [mentionPortals, setMentionPortals] = useState<MentionPortalEntry[]>([]);
  const [mentionResult, setMentionResult] = useState<{
    keyword: string;
    people: DirectoryItem[];
    excludedChannels: DirectoryExcludedChannel[];
    library: LibraryMentionItem[];
  } | undefined>(undefined);
  const [mentionLoading, setMentionLoading] = useState(false);
  const active = useRef(0);
  const dismissed = useRef<string | undefined>(undefined);
  const dismissedMention = useRef<string | undefined>(undefined);
  latest.current = { ...props, refs: effectiveRefs };
  useEffect(() => {
    syncDocument.current?.(props.value);
  }, [props.syncVersion]);
  useEffect(() => {
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      view.dispatch(view.state.tr.setMeta(mentionDecorations, { refresh: true } satisfies MentionPluginMeta));
    });
  }, [effectiveRefs, props.libraryLinks]);
  useEffect(() => {
    const query = props.findQuery ?? "";
    const activeIndex = props.findActiveIndex ?? 0;
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      view.dispatch(view.state.tr.setMeta(findDecorations, { query, activeIndex } satisfies FindPluginMeta));
      if (query.trim()) {
        const activeMatchEl = root.current?.querySelector<HTMLElement>('[data-doc-find-active="true"]');
        activeMatchEl?.scrollIntoView({ block: "center", behavior: "smooth" });
      }
    });
  }, [props.findQuery, props.findActiveIndex, props.findScrollTrigger]);
  useLayoutEffect(() => {
    if (popup?.mode === "link") {
      linkInputRef.current?.focus({ preventScroll: true });
      linkInputRef.current?.select();
    } else if (popup?.mode === "image") {
      imageInputRef.current?.focus({ preventScroll: true });
    }
    if (popup?.mode !== "format") setStyleMenuOpen(false);
  }, [popup?.mode, popup?.from, popup?.to]);
  const mentionMode = popup?.mode === "mention";
  const mentionKeyword = mentionMode ? (popup.query ?? "") : "";
  const mentionReady = mentionMode && !mentionLoading && mentionResult?.keyword === mentionKeyword;
  const mentionPeople = mentionReady ? mentionResult.people : [];
  const mentionExcludedChannels = mentionReady ? mentionResult.excludedChannels : [];
  const mentionLibrary = mentionReady ? mentionResult.library : [];
  const mentionOptions = useMemo<MentionOption[]>(() => [
    ...mentionPeople.map(item => ({ group: "people" as const, key: `person:${item.identityURI}`, item })),
    ...mentionLibrary.map(item => ({ group: "library" as const, key: `lib:${item.id ?? item.path}`, item })),
  ], [mentionPeople, mentionLibrary]);
  const mentionPending = mentionMode && (mentionLoading || mentionResult?.keyword !== mentionKeyword);
  useEffect(() => {
    if (!mentionMode) {
      setMentionResult(undefined);
      setMentionLoading(false);
      return;
    }
    const controller = new AbortController();
    const keyword = mentionKeyword;
    const trimmed = keyword.trim();
    setMentionResult(undefined);
    setMentionLoading(true);
    const timer = window.setTimeout(() => {
      const cachedLibrary = collectCachedLibraryItems(queryClient);
      const cachedByPath = new Map(cachedLibrary.map(item => [item.path, item]));
      const peoplePromise = unwrap<DirectoryPage>(
        client.GET("/api/v1/directory", {
          params: { query: { keyword: trimmed || undefined, limit: 8 } },
          signal: controller.signal,
        }),
      ).then(page => ({
        items: page.items ?? [],
        excludedChannels: page.coverage?.excludedChannels ?? [],
      })).catch(() => ({ items: [] as DirectoryItem[], excludedChannels: [] as DirectoryExcludedChannel[] }));
      const libraryPromise: Promise<LibraryMentionItem[]> = trimmed
        ? unwrap<LibraryNodeMatch[]>(
            client.GET("/api/v1/library/nodes", {
              params: { query: { nameContains: trimmed, limit: 8 } },
              signal: controller.signal,
            }),
          ).then(matches =>
            matches
              .filter((match): match is LibraryNodeMatch & { kind: "document" | "table" | "dashboard" } =>
                match.kind === "document" || match.kind === "table" || match.kind === "dashboard",
              )
              .map(match => ({
                id: match.id ?? cachedByPath.get(match.path)?.id,
                path: match.path,
                kind: match.kind,
                name: match.name,
              })),
          ).catch(() => [] as LibraryMentionItem[])
        : cachedLibrary.length > 0
          ? Promise.resolve(cachedLibrary.slice(0, 8))
          : unwrap<LibraryNode[]>(
              client.GET("/api/v1/library/files/list", {
                params: { query: { path: "/", limit: 20 } },
                signal: controller.signal,
              }),
            ).then(nodes =>
              nodes
                .filter((node): node is LibraryNode & { path: string; kind: "document" | "table" | "dashboard" } =>
                  Boolean(node.path) && (node.kind === "document" || node.kind === "table" || node.kind === "dashboard"),
                )
                .slice(0, 8)
                .map(node => ({
                  id: node.id,
                  path: node.path,
                  kind: node.kind,
                  name: node.definition?.name || libraryName(node),
                })),
            ).catch(() => [] as LibraryMentionItem[]);

      void Promise.all([peoplePromise, libraryPromise]).then(([peopleRes, library]) => {
        if (controller.signal.aborted) return;
        setMentionResult({ keyword, people: peopleRes.items, excludedChannels: peopleRes.excludedChannels, library });
        active.current = 0;
        select(0);
        setMentionLoading(false);
      });
    }, 150);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [mentionMode, mentionKeyword, queryClient]);
  useLayoutEffect(() => {
    const box = popupBox.current;
    const host = root.current;
    if (!popup || !box || !host) return;
    const bounds = host.getBoundingClientRect();
    const format = popup.mode === "format" || popup.mode === "link" || popup.mode === "image";
    const top = format ? popup.above - box.offsetHeight - 10 : popup.below + 4;
    const fallback = format ? popup.below + 4 : popup.above - box.offsetHeight - 4;
    const fits = (y: number) => y + bounds.top >= 8 && y + bounds.top + box.offsetHeight <= window.innerHeight - 8;
    const maxLeft = bounds.width - box.offsetWidth;
    let left = Math.max(0, Math.min(popup.x, maxLeft));
    let y = fits(top) ? top : fits(fallback) ? fallback : Math.max(8 - bounds.top, Math.min(top, window.innerHeight - 8 - bounds.top - box.offsetHeight));
    const title = format && props.headerRegion?.current?.querySelector("h1");
    if (title) {
      const control = (title.querySelector("button, input") ?? title).getBoundingClientRect();
      const titleRight = control.right - bounds.left;
      const titleLeft = control.left - bounds.left;
      if (y + bounds.top < control.bottom && y + bounds.top + box.offsetHeight > control.top && left < titleRight && left + box.offsetWidth > titleLeft) {
        if (titleRight + 8 <= maxLeft) left = titleRight + 8;
        else if (titleLeft >= box.offsetWidth + 8) left = titleLeft - box.offsetWidth - 8;
        else y = fallback;
      }
    }
    box.style.left = `${left}px`;
    box.style.top = `${y}px`;
    const activeItem = box.querySelector<HTMLElement>('[aria-current="true"]');
    if (activeItem && activeItem.offsetTop < box.scrollTop) box.scrollTop = activeItem.offsetTop;
    else if (activeItem && activeItem.offsetTop + activeItem.offsetHeight > box.scrollTop + box.clientHeight) {
      box.scrollTop = activeItem.offsetTop + activeItem.offsetHeight - box.clientHeight;
    }
  }, [popup, props.headerRegion, selected, mentionOptions.length, mentionLoading]);

  useFileDropHandles(detail => {
    const target = document.elementFromPoint(detail.x, detail.y);
    if (!target || !root.current?.contains(target)) return;
    if (detail.error) { toast.error(uploadDropError(detail.error)); return; }
    const files = detail.files;
    if (!files?.length) return;
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      queue.current?.(view, files, view.posAtCoords({ left: detail.x, top: detail.y })?.pos);
    });
  });

  const choose = async (accept = "", slash = false) => {
    if (!chooser.current) return;
    chooseForSlash.current = slash;
    const files = await chooseFiles(chooser.current, accept);
    if (!files.length) return;
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      if (chooseForSlash.current && slashQuery(view) !== undefined) {
        const { $from } = view.state.selection;
        view.dispatch(view.state.tr.delete($from.start(), $from.end()));
      }
      queue.current?.(view, files);
      view.focus();
    });
    setPopup(undefined);
  };

  const openImageURLPopover = () => {
    setImageDraft("");
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      const bounds = root.current?.getBoundingClientRect();
      const coords = view.coordsAtPos(view.state.selection.from);
      setPopup({
        mode: "image",
        x: bounds ? Math.max(0, coords.left - bounds.left) : 0,
        above: bounds ? coords.top - bounds.top : 0,
        below: bounds ? coords.bottom - bounds.top : 32,
      });
    });
  };

  const applyImageURLPopover = () => {
    const href = imageDraft.trim();
    if (href && (fileHref({ url: href }) || (defaultUrlTransform(href) && /^https?:\/\//i.test(href)))) {
      editor.current?.action(ctx => {
        const view = ctx.get(editorViewCtx);
        const { paragraph, image } = view.state.schema.nodes;
        if (slashQuery(view) !== undefined) {
          insertSlashBlock(view, paragraph.create(null, image.create({ src: href })));
        } else {
          const pos = view.state.selection.to;
          view.dispatch(view.state.tr.insert(pos, paragraph.create(null, image.create({ src: href }))).scrollIntoView());
          view.focus();
        }
      });
    }
    setImageDraft("");
    setPopup(undefined);
  };

  const pick = (item: (typeof blocks)[number]) => {
    if (item.label === "DocImageURL") {
      openImageURLPopover();
      return;
    }
    if ("upload" in item) { choose(item.upload, true); return; }
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      if (slashQuery(view) === undefined) return;
      const { schema } = view.state;
      const paragraph = schema.nodes.paragraph.create();
      let block: ProseNode;
      if ("level" in item) block = item.level ? schema.nodes.heading.create({ level: item.level }) : paragraph;
      else if (item.label === "DocBullet" || item.label === "DocTodo") block = schema.nodes.bullet_list.create(null, schema.nodes.list_item.create({ checked: item.label === "DocTodo" ? false : null }, paragraph));
      else if (item.label === "DocNumbered") block = schema.nodes.ordered_list.create({ order: 1 }, schema.nodes.list_item.create({ label: "1.", listType: "ordered", checked: null }, paragraph));
      else if (item.label === "DocQuote") block = schema.nodes.blockquote.create(null, paragraph);
      else if (item.label === "DocCodeBlock") block = schema.nodes.code_block.create();
      else if (item.label === "DocDivider") block = schema.nodes.hr.create();
      else if (item.label === "DocTable") {
        const headerCells = Array.from({ length: 3 }, () => schema.nodes.table_header.createAndFill()!);
        const cells = Array.from({ length: 3 }, () => schema.nodes.table_cell.createAndFill()!);
        block = schema.nodes.table.create(null, [
          schema.nodes.table_header_row.create(null, headerCells),
          schema.nodes.table_row.create(null, cells),
          schema.nodes.table_row.create(null, cells),
        ]);
      } else return;
      insertSlashBlock(view, block);
    });
  };

  const cachedChannels =
    queryClient?.getQueryData<Channel[]>(channelKeys.all()) ??
    queryClient?.getQueryData<Channel[]>(channelKeys.sidebar());
  const mentionChannelName = (item: DirectoryItem) => {
    return formatDirectoryChannelContext(item, cachedChannels).full;
  };

  const insertMentionLink = (displayName: string, href: string, addedRefs: LibraryRefs) => {
    const mergedRefs = mergeLibraryRefs(latest.current.refs, addedRefs);
    latest.current = { ...latest.current, refs: mergedRefs };
    setOptimisticRefs(prev => mergeLibraryRefs(prev, addedRefs));
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      const match = mentionQuery(view);
      if (!match) return;
      const { schema } = view.state;
      const linkMark = schema.marks.link.create({ href });
      const mentionNode = schema.text(displayName, [linkMark]);
      const spaceNode = schema.text(" ");
      const tr = view.state.tr.replaceWith(match.from, match.to, [mentionNode, spaceNode]);
      tr.setSelection(TextSelection.create(tr.doc, match.from + displayName.length + 1));
      tr.setStoredMarks([]);
      view.dispatch(tr.scrollIntoView());
      view.focus();
    });
    setPopup(undefined);
  };

  const pickMention = (option: MentionOption) => {
    if (option.group === "people") {
      const item = option.item;
      const displayName = item.name?.trim() || item.remark?.trim() || item.sourceID;
      const identityURI = item.identityURI
        || `morning://channels/${encodeURIComponent(item.channelID)}/${item.kind === "group" ? "groups" : "contacts"}/${encodeURIComponent(item.sourceID)}`;
      const chName = mentionChannelName(item);
      insertMentionLink(displayName, identityURI, {
        identities: {
          [identityURI]: {
            kind: item.kind,
            name: displayName,
            channelID: item.channelID,
            channelName: chName,
            sourceID: item.sourceID,
            avatarURL: item.avatarURL || undefined,
          },
        },
      });
      return;
    }
    const item = option.item;
    const displayName = item.name.trim() || basename(item.path);
    const hasID = Boolean(item.id);
    const href = hasID
      ? `morning://files/${encodeURIComponent(item.id!)}`
      : encodeLibraryHref(item.path);
    const refKey = hasID ? item.id! : item.path;
    insertMentionLink(displayName, href, {
      files: {
        [refKey]: {
          path: item.path,
          kind: item.kind,
        },
      },
    });
  };

  useEffect(() => {
    let alive = true;
    let admitted = false;
    const host = root.current!;
    const uploads = new Map<string, { abort: AbortController; destroy: () => void; dom: HTMLElement }>();
    const mentionContainers = new Map<string, HTMLSpanElement>();
    const syncMentionPortals = (next: MentionPortalEntry[]) => {
      if (!alive) return;
      setMentionPortals(prev => (sameMentionPortals(prev, next) ? prev : next));
    };
    syncDocument.current = value => {
      linkRangeRef.current = null;
      setPopup(prev => (prev?.mode === "link" ? undefined : prev));
      editor.current?.action(ctx => {
        const view = ctx.get(editorViewCtx);
        const doc = ctx.get(parserCtx)(value);
        if (doc) view.dispatch(view.state.tr.replaceWith(0, view.state.doc.content.size, doc.content).setMeta(uploadDecorations, {
          replace: [...uploads.entries()].map(([id, upload]) => Decoration.widget(doc.content.size, upload.dom, { key: id, stopEvent: () => true })),
        } satisfies UploadDecoration));
      });
    };
    queue.current = (view, files, position = view.state.selection.to) => {
      if (!admitted) return;
      const point = view.state.doc.resolve(position);
      const anchor = point.depth === 0 ? point.pos
        : point.depth === 1 && point.parent.type.name === "paragraph" && !point.parent.content.size ? point.before(1) : point.after(1);
      for (const file of files) {
        const id = requestID();
        const card = mountBlock("div");
        const abort = new AbortController();
        uploads.set(id, { abort, destroy: card.destroy, dom: card.dom });
        latest.current.onPendingUploads?.(true);
        const locate = () => uploadDecorations.getState(view.state)?.find(undefined, undefined, spec => spec.key === id)[0]?.from;
        const finish = (block?: ProseNode) => {
          const at = locate();
          uploads.delete(id);
          latest.current.onPendingUploads?.(uploads.size > 0);
          if (at !== undefined) {
            const change = view.state.tr.setMeta(uploadDecorations, { remove: id } satisfies UploadDecoration);
            if (block) {
              change.insert(at, block);
              if (at + block.nodeSize === change.doc.content.size) change.insert(change.doc.content.size, view.state.schema.nodes.paragraph.create());
            }
            view.dispatch(change);
          }
          card.destroy();
        };
        const fail = (detail: string) => card.render(<DocumentFileCard name={file.name} detail={detail} actions={<>
          {file instanceof File && <Button size="sm" variant="ghost" onClick={() => void start()}>{t("Retry")}</Button>}
          <Button size="sm" variant="ghost" onClick={() => finish()}>{t("DocRemoveFile")}</Button>
        </>} />);
        const start = async () => {
          card.render(<DocumentFileCard name={file.name} detail={t("DocUpload")}>
            <Progress aria-label={`${t("DocUpload")} ${file.name}`} />
          </DocumentFileCard>);
          try {
            const result = await uploadFile(file, abort.signal);
            if (abort.signal.aborted) return;
            const name = file.name.replace(/[\r\n]+/g, " ");
            const reference = `${result.ref}/${encodeURIComponent(name).replaceAll("(", "%28").replaceAll(")", "%29")}`;
            if (!fileHref({ url: reference })) { fail(t("DocUploadFailed")); return; }
            const { schema } = view.state;
            const image = result.mimeType?.startsWith("image/");
            const content = image ? schema.nodes.image.create({ src: reference, alt: name })
              : schema.text(name, [schema.marks.link.create({ href: reference })]);
            finish(schema.nodes.paragraph.create(null, content));
          } catch (error) {
            if (!abort.signal.aborted) fail(`${t("DocUploadFailed")} · ${errorMessage(error)}`);
          }
        };
        view.dispatch(view.state.tr.setMeta(uploadDecorations, { add: Decoration.widget(anchor, card.dom, { key: id, stopEvent: card.stopEvent }) } satisfies UploadDecoration));
        void start();
      }
    };
    const safeLink = linkSchema.extendSchema(previous => ctx => {
      const schema = previous(ctx);
      return { ...schema, parseDOM: [{ tag: "a[data-document-link]", getAttrs: element => ({
        href: element.getAttribute("data-document-link"), title: element.getAttribute("title"),
      }) }, ...(schema.parseDOM ?? [])], toDOM: mark => {
        const target = latest.current.resolveLink(mark.attrs.href) ?? fileHref({ url: mark.attrs.href });
        return target ? ["a", { href: target, "data-document-link": mark.attrs.href, title: mark.attrs.title }, 0] : schema.toDOM!(mark, false);
      } };
    });
    const openLinkEditor = (view: EditorView) => {
      const resolved = resolveLinkSelection(view);
      linkRangeRef.current = { from: resolved.from, to: resolved.to, hadLink: Boolean(resolved.existingHref) };
      setLinkDraft(resolved.existingHref);
      const bounds = host.getBoundingClientRect();
      const coords = view.coordsAtPos(resolved.from);
      setPopup({
        mode: "link",
        x: Math.max(0, coords.left - bounds.left),
        above: coords.top - bounds.top,
        below: coords.bottom - bounds.top,
        from: resolved.from,
        to: resolved.to,
      });
    };
    openLinkEditorRef.current = openLinkEditor;
    const instance = Editor.make().config(ctx => {
      ctx.set(rootCtx, host);
      ctx.set(defaultValueCtx, initial.current);
      ctx.update(remarkStringifyOptionsCtx, options => ({ ...options, ...documentMarkdownOptions }));
    }).use(commonmark).use(safeLink).use(gfm).use(history).use(taskRule).use(fenceRule)
      .use(documentCodeColors).use(documentStructureDecorations).use($prose(() => new Plugin({
      key: uploadDecorations,
      state: {
        init: () => DecorationSet.empty,
        apply: (change, previous: DecorationSet) => {
          const current = previous.map(change.mapping, change.doc);
          const action = change.getMeta(uploadDecorations) as UploadDecoration | undefined;
          if (action?.replace) return DecorationSet.create(change.doc, action.replace);
          if (action?.add) return current.add(change.doc, [action.add]);
          if (action?.remove) return current.remove(current.find(undefined, undefined, spec => spec.key === action.remove));
          return current;
        },
      },
      props: { decorations: state => uploadDecorations.getState(state) },
    }))).use($prose(() => new Plugin<FindPluginState>({
      key: findDecorations,
      state: {
        init: (_config, state) => buildFindPluginState(state.doc, latest.current.findQuery ?? "", latest.current.findActiveIndex ?? 0),
        apply: (tr, prev) => {
          const meta = tr.getMeta(findDecorations) as FindPluginMeta | undefined;
          if (meta) {
            return buildFindPluginState(tr.doc, meta.query, meta.activeIndex);
          }
          if (tr.docChanged && prev.query.trim()) {
            return buildFindPluginState(tr.doc, prev.query, prev.activeIndex);
          }
          return prev;
        },
      },
      props: {
        decorations: state => findDecorations.getState(state)?.decorations ?? DecorationSet.empty,
      },
      view: editorView => {
        let lastReportedCount = -1;
        const report = (view: EditorView) => {
          const count = findDecorations.getState(view.state)?.matches.length ?? 0;
          if (count !== lastReportedCount) {
            lastReportedCount = count;
            latest.current.onFindMatchesChange?.(count);
          }
        };
        report(editorView);
        return {
          update: view => report(view),
        };
      },
    }))).use($prose(() => new Plugin<MentionPluginState>({
      key: mentionDecorations,
      state: {
        init: (_config, state) =>
          buildMentionDecorations(state.doc, state.selection, false, latest.current.libraryLinks, latest.current.refs, mentionContainers),
        apply: (tr, prev) => {
          const meta = tr.getMeta(mentionDecorations) as MentionPluginMeta | undefined;
          const nextFocused = meta?.focused ?? prev.focused;
          if (!tr.docChanged && !tr.selectionSet && !meta?.refresh && nextFocused === prev.focused) {
            return prev;
          }
          return buildMentionDecorations(
            tr.doc,
            tr.selection,
            nextFocused,
            latest.current.libraryLinks,
            latest.current.refs,
            mentionContainers,
          );
        },
      },
      props: {
        decorations: state => mentionDecorations.getState(state)?.decorations ?? DecorationSet.empty,
        handleDOMEvents: {
          focus: view => {
            view.dispatch(view.state.tr.setMeta(mentionDecorations, { focused: true } satisfies MentionPluginMeta));
            return false;
          },
          blur: view => {
            view.dispatch(view.state.tr.setMeta(mentionDecorations, { focused: false } satisfies MentionPluginMeta));
            return false;
          },
        },
      },
      view: editorView => {
        syncMentionPortals(mentionDecorations.getState(editorView.state)?.portals ?? []);
        return {
          update: view => {
            syncMentionPortals(mentionDecorations.getState(view.state)?.portals ?? []);
          },
          destroy: () => {
            mentionContainers.clear();
            syncMentionPortals([]);
          },
        };
      },
    }))).use($prose(ctx => new Plugin({
      props: {
        attributes: { "aria-label": t("DocVisualBody"), "aria-multiline": "true" },
        handleKeyDown: (view, event) => {
          if (event.isComposing || event.keyCode === 229) return false;
          const mod = event.metaKey || event.ctrlKey;
          const key = event.key.toLowerCase();
          const code = event.code;

          if (!mod && !event.altKey && event.key === "Tab") {
            const listItemType = view.state.schema.nodes.list_item;
            if (isInsideNodeType(view.state, listItemType)) {
              event.preventDefault();
              if (event.shiftKey) liftListItem(listItemType)(view.state, view.dispatch);
              else sinkListItem(listItemType)(view.state, view.dispatch);
              return true;
            }
            return false;
          }

          if (!mod) return false;

          if (!event.shiftKey && !event.altKey) {
            if (code === "KeyB" || key === "b") {
              event.preventDefault();
              callCommand(toggleStrongCommand.key)(ctx);
              return true;
            }
            if (code === "KeyI" || key === "i") {
              event.preventDefault();
              callCommand(toggleEmphasisCommand.key)(ctx);
              return true;
            }
            if (code === "KeyE" || key === "e") {
              event.preventDefault();
              callCommand(toggleInlineCodeCommand.key)(ctx);
              return true;
            }
            if (code === "KeyK" || key === "k") {
              event.preventDefault();
              openLinkEditorRef.current(view);
              return true;
            }
            if (event.ctrlKey && !event.metaKey && (code === "KeyY" || key === "y")) {
              event.preventDefault();
              callCommand(redoCommand.key)(ctx);
              return true;
            }
            return false;
          }

          if (event.altKey && !event.shiftKey) {
            if (code === "Digit1" || key === "1") {
              event.preventDefault();
              return applyHeadingLevel(view, 1);
            }
            if (code === "Digit2" || key === "2") {
              event.preventDefault();
              return applyHeadingLevel(view, 2);
            }
            if (code === "Digit3" || key === "3") {
              event.preventDefault();
              return applyHeadingLevel(view, 3);
            }
            if (code === "Digit0" || key === "0") {
              event.preventDefault();
              return applyHeadingLevel(view, 0);
            }
            return false;
          }

          if (event.shiftKey && !event.altKey) {
            if (code === "KeyX" || key === "x") {
              event.preventDefault();
              callCommand(toggleStrikethroughCommand.key)(ctx);
              return true;
            }
            if (code === "Digit7" || key === "7" || event.key === "&") {
              event.preventDefault();
              return toggleListBlock(view, "ordered");
            }
            if (code === "Digit8" || key === "8" || event.key === "*") {
              event.preventDefault();
              return toggleListBlock(view, "bullet");
            }
            if (code === "Digit9" || key === "9" || event.key === "(") {
              event.preventDefault();
              return toggleListBlock(view, "todo");
            }
            if (code === "KeyB" || key === "b") {
              event.preventDefault();
              if (isInsideNodeType(view.state, view.state.schema.nodes.blockquote)) {
                return lift(view.state, view.dispatch);
              }
              callCommand(wrapInBlockquoteCommand.key)(ctx);
              return true;
            }
          }
          return false;
        },
        nodeViews: {
          code_block: codeBlockView,
          table: node => {
            const { dom: tableDom, contentDOM } = DOMSerializer.renderSpec(document, node.type.spec.toDOM!(node));
            const wrapper = document.createElement("div");
            wrapper.className = "document-table-scroll";
            wrapper.appendChild(tableDom);
            return { dom: wrapper, contentDOM };
          },
          image: node => {
            const image = mountBlock("span");
            image.render(<DocumentImage reference={node.attrs.src} alt={node.attrs.alt} title={node.attrs.title} />);
            return image;
          },
          paragraph: node => {
            const file = standaloneFile(node);
            if (file) {
              const card = mountBlock("div");
              card.render(<DocumentFile {...file} />);
              return { ...card, update: (next: ProseNode) => next.eq(node) };
            }
            const { dom, contentDOM } = DOMSerializer.renderSpec(document, node.type.spec.toDOM!(node));
            return { dom, contentDOM, update: (next: ProseNode) => !standaloneFile(next) };
          },
          html: () => {
            const dom = document.createElement("button");
            dom.type = "button";
            dom.contentEditable = "false";
            dom.className = "rounded-control bg-muted px-2 text-sm text-muted-foreground";
            dom.textContent = t("DocHTML");
            dom.addEventListener("click", () => latest.current.onSource(false));
            return { dom, stopEvent: () => true };
          },
          list_item: (node, view, getPos) => {
            const { dom, contentDOM } = DOMSerializer.renderSpec(document, node.type.spec.toDOM!(node));
            if (!(dom instanceof HTMLElement) || node.attrs.checked == null) return { dom, contentDOM };
            const field = document.createElement("input");
            field.type = "checkbox";
            field.checked = node.attrs.checked;
            field.setAttribute("aria-label", `${t("DocToggleTask")}: ${node.textContent}`);
            field.contentEditable = "false";
            field.addEventListener("change", () => {
              const pos = getPos();
              if (pos !== undefined) view.dispatch(view.state.tr.setNodeMarkup(pos, undefined, { ...node.attrs, checked: field.checked }));
            });
            const body = document.createElement("div");
            body.className = "min-w-0 flex-1";
            dom.classList.add("flex", "items-start", "gap-2");
            dom.append(field, body);
            return { dom, contentDOM: body, stopEvent: event => event.target === field };
          },
        },
        handleDOMEvents: {
          paste: (view, event) => {
            const files = event.clipboardData?.files;
            if (!files?.length) return false;
            event.preventDefault();
            if (admitted) queue.current?.(view, [...files]);
            return true;
          },
          dragover: (_view, event) => {
            if (!event.dataTransfer?.types.includes("Files")) return false;
            event.preventDefault();
            event.dataTransfer.dropEffect = "copy";
            setDragging(true);
            return true;
          },
          dragleave: (_view, event) => {
            if (!(event.relatedTarget instanceof Node) || !host.contains(event.relatedTarget)) setDragging(false);
            return false;
          },
          drop: (view, event) => {
            setDragging(false);
            const transfer = event.dataTransfer;
            if (!transfer?.types.includes("Files")) return false;
            event.preventDefault();
            if (!admitted) return true;
            try {
              const files = browserDropFiles(transfer);
              const at = view.posAtCoords({ left: event.clientX, top: event.clientY })?.pos;
              if (files.length) queue.current?.(view, files, at);
            } catch (error) {
              toast.error(errorMessage(error));
            }
            return true;
          },
          click: (_view, event) => {
            if (event.button !== 0) return false;
            const link = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>("a[href]") : null;
            if (!link) return false;
            const isBareMorning = link.dataset.bareMorningUri === "true";
            if (!isBareMorning && !event.metaKey && !event.ctrlKey) return false;
            const raw = link.dataset.documentLink ?? link.getAttribute("href") ?? "";
            const target = latest.current.resolveLink(raw);
            if (target) {
              event.preventDefault();
              if (target.startsWith("/files/")) {
                window.open(target, "_blank", "noopener,noreferrer");
              } else {
                latest.current.navigate(target);
              }
              return true;
            }
            const external = externalDocumentURL(link.getAttribute("href") ?? raw);
            if (!external) return false;
            event.preventDefault();
            window.open(external, "_blank", "noopener,noreferrer");
            return true;
          },
          blur: (_view, event) => {
            if (!(event.relatedTarget instanceof Node) || !host.parentElement?.contains(event.relatedTarget)) setPopup(undefined);
            latest.current.onBlur();
            return false;
          },
        },
      },
      view: () => ({ update: (view, previous) => {
        if (!alive || !admitted) return;
        const docChanged = !previous.doc.eq(view.state.doc);
        if (docChanged) {
          linkRangeRef.current = null;
          const value = unescapeGitHubCallouts(ctx.get(serializerCtx)(view.state.doc));
          const ending = initial.current.match(/[\r\n]*$/)?.[0] || (initial.current ? "" : "\n");
          latest.current.onChange(value.replace(/[\r\n]*$/, ending));
        }
        const query = slashQuery(view);
        if (query !== dismissed.current) dismissed.current = undefined;
        const mention = query === undefined ? mentionQuery(view) : undefined;
        const mentionKey = mention ? `${mention.from}:${mention.query}` : undefined;
        if (mentionKey !== dismissedMention.current) dismissedMention.current = undefined;
        const { selection } = view.state;
        if (isInTable(view.state)) {
          const domAt = view.domAtPos(selection.from).node;
          const el = domAt instanceof Element ? domAt : domAt.parentElement;
          const tableEl = el?.closest(".document-table-scroll, table");
          if (tableEl) {
            const hostBounds = host.getBoundingClientRect();
            const tableBounds = tableEl.getBoundingClientRect();
            setTableActive({
              top: Math.max(0, tableBounds.top - hostBounds.top - 34),
              left: Math.max(0, tableBounds.left - hostBounds.left),
            });
          }
        } else {
          setTableActive(undefined);
        }
        const selectedText = selection instanceof TextSelection && !selection.empty;
        const hasSlash = query !== undefined && query !== dismissed.current;
        const hasMention = mention !== undefined && mentionKey !== dismissedMention.current;
        if ((!view.hasFocus() && !host.parentElement?.contains(document.activeElement)) || (!selectedText && !hasSlash && !hasMention)) {
          setPopup(prev => ((prev?.mode === "link" || prev?.mode === "image") && !docChanged ? prev : undefined));
          return;
        }
        const bounds = host.getBoundingClientRect();
        if (hasSlash) {
          const pos = view.coordsAtPos(selection.$from.start());
          if (query !== (previous.selection.$from.parent.textContent.match(/^\/(.*)$/)?.[1])) {
            active.current = 0;
            select(0);
          }
          setPopup({ mode: "slash", x: Math.max(0, pos.left - bounds.left), above: pos.top - bounds.top, below: pos.bottom - bounds.top, query });
          return;
        }
        if (hasMention && mention) {
          const pos = view.coordsAtPos(mention.from);
          setPopup(prev => {
            if (prev?.mode === "mention" && prev.from === mention.from && prev.to === mention.to && prev.query === mention.query) {
              return prev;
            }
            return {
              mode: "mention",
              x: Math.max(0, pos.left - bounds.left),
              above: pos.top - bounds.top,
              below: pos.bottom - bounds.top,
              query: mention.query,
              from: mention.from,
              to: mention.to,
            };
          });
          return;
        }
        const pos = view.coordsAtPos(selection.from);
        const nativeSelection = view.dom.ownerDocument.getSelection();
        const textRange = nativeSelection?.rangeCount ? nativeSelection.getRangeAt(0).getBoundingClientRect() : undefined;
        const left = textRange?.width ? textRange.left : pos.left;
        const level = selection.$from.parent.type.name === "heading" ? Number(selection.$from.parent.attrs.level) : 0;
        setPopup({
          mode: "format",
          x: Math.max(0, left - bounds.left),
          above: pos.top - bounds.top,
          below: pos.bottom - bounds.top,
          level,
          activeMarks: readActiveMarks(view.state),
        });
      } }),
    })));
    void instance.create().then(created => {
      if (!alive) { void created.destroy(); return; }
      if (!markdownRoundTrips(initial.current, () => unescapeGitHubCallouts(created.action(getMarkdown())))) {
        latest.current.onSource(true);
        void created.destroy();
        return;
      }
      created.action(ctx => {
        const view = ctx.get(editorViewCtx);
        const last = view.state.doc.lastChild;
        if (last?.type.name === "paragraph" && standaloneFile(last)) {
          view.dispatch(view.state.tr.insert(view.state.doc.content.size, last.type.create()).setMeta("addToHistory", false));
        }
      });
      editor.current = created;
      admitted = true;
      latest.current.onContentReady?.();
      if (latest.current.editorFocusRef) {
        latest.current.editorFocusRef.current = () => {
          editor.current?.action(ctx => ctx.get(editorViewCtx).focus());
        };
      }
      const initialFindQuery = latest.current.findQuery ?? "";
      if (initialFindQuery.trim()) {
        created.action(ctx => {
          const view = ctx.get(editorViewCtx);
          view.dispatch(
            view.state.tr.setMeta(findDecorations, {
              query: initialFindQuery,
              activeIndex: latest.current.findActiveIndex ?? 0,
            } satisfies FindPluginMeta),
          );
        });
      }
    }).catch(() => { if (alive) latest.current.onSource(true); });
    return () => {
      alive = false;
      queue.current = undefined;
      syncDocument.current = undefined;
      if (latest.current.editorFocusRef) {
        latest.current.editorFocusRef.current = null;
      }
      for (const upload of uploads.values()) { upload.abort.abort(); upload.destroy(); }
      uploads.clear();
      latest.current.onPendingUploads?.(false);
      if (editor.current) void editor.current.destroy();
      editor.current = undefined;
    };
  }, []);

  const choices = popup?.mode === "slash" && popup.query !== undefined ? matchingBlocks(popup.query) : [];
  const openLinkPopover = () => {
    editor.current?.action(ctx => {
      openLinkEditorRef.current(ctx.get(editorViewCtx));
    });
  };
  const closeLinkPopover = () => {
    linkRangeRef.current = null;
    setPopup(undefined);
    editor.current?.action(ctx => {
      ctx.get(editorViewCtx).focus();
    });
  };
  const applyLinkPopover = (remove = false) => {
    const href = remove ? "" : linkDraft.trim();
    const savedRange = linkRangeRef.current;
    linkRangeRef.current = null;
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      const { schema, doc } = view.state;
      const linkMarkType = schema.marks.link;
      if (!linkMarkType || !savedRange) return;
      const from = Math.max(0, Math.min(savedRange.from, doc.content.size));
      const to = Math.max(from, Math.min(savedRange.to, doc.content.size));
      if (!href) {
        if (savedRange.hadLink && from < to) {
          view.dispatch(view.state.tr.removeMark(from, to, linkMarkType).scrollIntoView());
        }
        view.focus();
        return;
      }
      if (!libraryLink(href) && !defaultUrlTransform(href)) return;
      const mark = linkMarkType.create({ href });
      const tr = view.state.tr;
      if (from < to) {
        tr.removeMark(from, to, linkMarkType);
        tr.addMark(from, to, mark);
        tr.setSelection(TextSelection.create(tr.doc, from, to));
      } else {
        tr.insert(from, schema.text(href, [mark]));
        tr.setSelection(TextSelection.create(tr.doc, from + href.length));
      }
      view.dispatch(tr.scrollIntoView());
      view.focus();
    });
    setPopup(undefined);
  };

  const runTableCommand = (command: (state: EditorState, dispatch?: EditorView["dispatch"]) => boolean) => {
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      command(view.state, view.dispatch);
      view.focus();
    });
  };

  const resolveTopLevelBlockPos = (doc: ProseNode, index: number): { pos: number; node: ProseNode } | undefined => {
    if (index < 0 || index >= doc.childCount) return undefined;
    let pos = 0;
    for (let i = 0; i < index; i += 1) {
      pos += doc.child(i).nodeSize;
    }
    return { pos, node: doc.child(index) };
  };

  const insertParagraphAfterBlock = (index: number) => {
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      const found = resolveTopLevelBlockPos(view.state.doc, index);
      if (!found) return;
      const insertAt = found.pos + found.node.nodeSize;
      const paragraph = view.state.schema.nodes.paragraph.create();
      const tr = view.state.tr.insert(insertAt, paragraph);
      tr.setSelection(TextSelection.create(tr.doc, insertAt + 1));
      view.dispatch(tr.scrollIntoView());
      view.focus();
    });
  };

  const duplicateBlock = (index: number) => {
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      const found = resolveTopLevelBlockPos(view.state.doc, index);
      if (!found) return;
      const insertAt = found.pos + found.node.nodeSize;
      const tr = view.state.tr.insert(insertAt, found.node.copy(found.node.content));
      view.dispatch(tr.scrollIntoView());
      view.focus();
    });
    setBlockMenuOpen(false);
    setHoveredBlock(undefined);
  };

  const deleteTopBlock = (index: number) => {
    editor.current?.action(ctx => {
      const view = ctx.get(editorViewCtx);
      const found = resolveTopLevelBlockPos(view.state.doc, index);
      if (!found) return;
      let tr = view.state.tr.delete(found.pos, found.pos + found.node.nodeSize);
      if (tr.doc.childCount === 0) {
        tr = tr.insert(0, view.state.schema.nodes.paragraph.create());
      }
      view.dispatch(tr.scrollIntoView());
      view.focus();
    });
    setBlockMenuOpen(false);
    setHoveredBlock(undefined);
  };

  const handleBlockPointerMove = (event: React.MouseEvent<HTMLDivElement>) => {
    if (blockMenuOpen) return;
    const pm = root.current?.querySelector<HTMLElement>(".ProseMirror");
    if (!pm || !root.current) return;
    const hostBounds = root.current.getBoundingClientRect();
    const y = event.clientY;
    const children = Array.from(pm.children) as HTMLElement[];
    for (let i = 0; i < children.length; i += 1) {
      const rect = children[i].getBoundingClientRect();
      if (y >= rect.top - 4 && y <= rect.bottom + 4) {
        const nextTop = Math.max(0, rect.top - hostBounds.top + 2);
        setHoveredBlock(prev => (prev?.index === i && Math.abs(prev.top - nextTop) < 2 ? prev : { index: i, top: nextTop }));
        return;
      }
    }
  };

  const activeStyleItem = textStyles.find(item => item.level === (popup?.level ?? 0)) ?? textStyles[0];
  const markActiveMap: Record<string, boolean> = {
    DocBold: Boolean(popup?.activeMarks?.strong),
    DocItalic: Boolean(popup?.activeMarks?.emphasis),
    DocStrike: Boolean(popup?.activeMarks?.strike),
    DocInlineCode: Boolean(popup?.activeMarks?.inlineCode),
  };

  return <div
    data-document-editor=""
    className="relative min-h-40"
    onMouseMove={handleBlockPointerMove}
    onMouseLeave={() => {
      if (!blockMenuOpen) setHoveredBlock(undefined);
    }}
    onKeyDownCapture={event => {
    if (event.nativeEvent.isComposing || !popup || popup.mode === "format" || popup.mode === "link" || popup.mode === "image") return;
    if (popup.mode === "slash") {
      if (event.key === "Escape") { dismissed.current = popup.query; setPopup(undefined); event.preventDefault(); event.stopPropagation(); return; }
      if (!choices.length || !["ArrowDown", "ArrowUp", "Enter"].includes(event.key)) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === "Enter") pick(choices[active.current % choices.length]);
      else { active.current = (active.current + (event.key === "ArrowDown" ? 1 : choices.length - 1)) % choices.length; select(active.current); }
      return;
    }
    if (popup.mode === "mention") {
      if (event.key === "Escape") { dismissedMention.current = `${popup.from}:${popup.query ?? ""}`; setPopup(undefined); event.preventDefault(); event.stopPropagation(); return; }
      if (!mentionOptions.length || !["ArrowDown", "ArrowUp", "Enter"].includes(event.key)) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === "Enter") pickMention(mentionOptions[active.current % mentionOptions.length]);
      else { active.current = (active.current + (event.key === "ArrowDown" ? 1 : mentionOptions.length - 1)) % mentionOptions.length; select(active.current); }
    }
  }}>
    {hoveredBlock && (
      <div
        data-doc-block-handle=""
        style={{ top: hoveredBlock.top }}
        className="absolute -left-11 z-20 hidden items-center gap-0.5 @md/doc:flex"
      >
        <Button
          type="button"
          size="icon-sm"
          variant="ghost"
          aria-label={t("DocBlockInsertBelow")}
          title={t("DocBlockInsertBelow")}
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => insertParagraphAfterBlock(hoveredBlock.index)}
          className="size-5.5 text-faint hover:bg-hover hover:text-foreground"
        >
          <Plus aria-hidden className="size-3.5" />
        </Button>
        <DropdownMenu
          open={blockMenuOpen}
          onOpenChange={(open) => {
            setBlockMenuOpen(open);
            if (!open) setHoveredBlock(undefined);
          }}
        >
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              aria-label={t("DocBlockActions")}
              title={t("DocBlockActions")}
              onMouseDown={(e) => e.preventDefault()}
              className="size-5.5 text-faint hover:bg-hover hover:text-foreground"
            >
              <GripVertical aria-hidden className="size-3.5" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="w-40">
            <DropdownMenuItem onSelect={() => duplicateBlock(hoveredBlock.index)}>
              <Copy aria-hidden className="size-3.5" />
              <span>{t("DocBlockDuplicate")}</span>
            </DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem destructive onSelect={() => deleteTopBlock(hoveredBlock.index)}>
              <Trash2 aria-hidden className="size-3.5" />
              <span>{t("DocBlockDelete")}</span>
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    )}
    {tableActive && (
      <div
        role="toolbar"
        aria-label={t("DocTableControls")}
        data-doc-table-controls=""
        style={{ top: tableActive.top, left: tableActive.left }}
        className="absolute z-20 flex items-center gap-0.5 rounded-card border border-border-subtle bg-popover px-1 py-0.5 text-xs shadow-popover"
      >
        <Button type="button" size="sm" variant="ghost" className="h-6 gap-1 px-1.5 text-xs" onMouseDown={e => e.preventDefault()} onClick={() => runTableCommand(addRowAfter)}>
          <Rows3 aria-hidden className="size-3" />
          <span>{t("DocTableAddRowAfter")}</span>
        </Button>
        <Button type="button" size="sm" variant="ghost" className="h-6 gap-1 px-1.5 text-xs" onMouseDown={e => e.preventDefault()} onClick={() => runTableCommand(addColumnAfter)}>
          <Columns3 aria-hidden className="size-3" />
          <span>{t("DocTableAddColAfter")}</span>
        </Button>
        <span className="mx-0.5 h-3.5 w-px bg-border" />
        <Button type="button" size="sm" variant="ghost" className="h-6 px-1.5 text-xs text-muted-foreground hover:text-destructive" onMouseDown={e => e.preventDefault()} onClick={() => runTableCommand(deleteRow)}>
          {t("DocTableDeleteRow")}
        </Button>
        <Button type="button" size="sm" variant="ghost" className="h-6 px-1.5 text-xs text-muted-foreground hover:text-destructive" onMouseDown={e => e.preventDefault()} onClick={() => runTableCommand(deleteColumn)}>
          {t("DocTableDeleteCol")}
        </Button>
        <Button type="button" size="icon-sm" variant="ghost" aria-label={t("DocTableDeleteTable")} title={t("DocTableDeleteTable")} className="size-6 text-muted-foreground hover:text-destructive" onMouseDown={e => e.preventDefault()} onClick={() => runTableCommand(deleteTable)}>
          <Trash2 aria-hidden className="size-3" />
        </Button>
      </div>
    )}
    {popup?.mode === "format" && <div ref={popupBox} role="toolbar" aria-label={t("FormatBar")} className="absolute z-30 flex w-max max-w-full flex-wrap items-center gap-0.5 rounded-card border border-border-subtle bg-popover p-1 text-sm leading-[1.45] shadow-popover">
      <div className="relative flex items-center">
        <button
          type="button"
          aria-haspopup="menu"
          aria-expanded={styleMenuOpen}
          aria-label={t("FormatBar")}
          onMouseDown={(event) => event.preventDefault()}
          onClick={() => setStyleMenuOpen((open) => !open)}
          className="inline-flex h-7 items-center gap-1 rounded-control px-2 text-xs font-medium text-foreground transition-colors hover:bg-hover"
        >
          <span>{t(activeStyleItem.label)}</span>
          <ChevronDown aria-hidden className="size-3 text-muted-foreground" />
        </button>
        {styleMenuOpen && (
          <div
            role="menu"
            aria-label={t("FormatBar")}
            className="absolute top-8 left-0 z-40 flex w-40 flex-col rounded-card border border-border-subtle bg-popover p-1 shadow-popover"
          >
            {textStyles.map((item) => {
              const Icon = item.icon;
              const isCurrent = item.level === (popup.level ?? 0);
              return (
                <button
                  key={item.label}
                  type="button"
                  role="menuitemradio"
                  aria-checked={isCurrent}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => {
                    setStyleMenuOpen(false);
                    editor.current?.action(ctx => {
                      const view = ctx.get(editorViewCtx);
                      if (item.level === 0) applyHeadingLevel(view, 0);
                      else callCommand(wrapInHeadingCommand.key, item.level)(ctx);
                      view.focus();
                    });
                  }}
                  className={cn(
                    "flex h-7 items-center gap-2 rounded-control px-2 text-left text-xs transition-colors hover:bg-hover",
                    isCurrent ? "font-medium text-foreground" : "text-muted-foreground",
                  )}
                >
                  <Icon aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
                  <span className="min-w-0 flex-1 truncate">{t(item.label)}</span>
                  {isCurrent && <Check aria-hidden className="size-3.5 shrink-0" />}
                </button>
              );
            })}
          </div>
        )}
      </div>
      <span className="mx-1 h-[18px] w-px bg-border" />
      {marks.map(([label, glyph, command]) => {
        const active = markActiveMap[label];
        return (
          <Button
            key={label}
            size="icon-sm"
            variant="ghost"
            aria-pressed={active}
            className={cn("font-normal", active && "bg-active text-foreground")}
            aria-label={t(label)}
            title={t(label)}
            onMouseDown={event => event.preventDefault()}
            onClick={() => editor.current?.action(callCommand(command.key))}
          >
            {glyph}
          </Button>
        );
      })}
      <Button
        size="icon-sm"
        variant="ghost"
        aria-pressed={Boolean(popup.activeMarks?.link)}
        className={cn(popup.activeMarks?.link && "bg-active text-foreground")}
        aria-label={t("DocLinkURL")}
        title={t("DocLinkURL")}
        onMouseDown={event => event.preventDefault()}
        onClick={openLinkPopover}
      >
        <Link aria-hidden className="icon-size-compact" />
      </Button>
      <span className="mx-1 h-[18px] w-px bg-border" />
      <Button size="icon-sm" variant="ghost" aria-label={t("DocQuote")} title={t("DocQuote")} onMouseDown={event => event.preventDefault()} onClick={() => editor.current?.action(callCommand(wrapInBlockquoteCommand.key))}><TextQuote /></Button>
      <Button size="icon-sm" variant="ghost" aria-label={t("DocAttach")} title={t("DocAttach")} onMouseDown={event => event.preventDefault()} onClick={() => choose()}><Paperclip /></Button>
    </div>}
    {popup?.mode === "image" && (
      <div
        ref={popupBox}
        role="dialog"
        aria-label={t("DocInsertImage")}
        data-doc-image-popover=""
        className="absolute z-30 flex w-[min(340px,calc(100vw-2rem))] items-center gap-1 rounded-card border border-border-subtle bg-popover p-1.5 text-sm shadow-popover"
      >
        <input
          ref={imageInputRef}
          type="text"
          aria-label={t("DocImageURL")}
          placeholder={t("DocImageURLPlaceholder")}
          value={imageDraft}
          onChange={event => setImageDraft(event.target.value)}
          onKeyDown={event => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "Enter") {
              event.preventDefault();
              applyImageURLPopover();
            } else if (event.key === "Escape") {
              event.preventDefault();
              setImageDraft("");
              setPopup(undefined);
            }
          }}
          className="h-7 min-w-0 flex-1 rounded-control border border-input bg-background px-2 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
        />
        <Button
          type="button"
          size="sm"
          className="h-7 shrink-0 px-2 text-xs"
          onMouseDown={event => event.preventDefault()}
          onClick={applyImageURLPopover}
        >
          {t("DocInsert")}
        </Button>
        <Button
          type="button"
          size="icon-sm"
          variant="ghost"
          aria-label={t("Cancel")}
          title={t("Cancel")}
          onMouseDown={event => event.preventDefault()}
          onClick={() => {
            setImageDraft("");
            setPopup(undefined);
          }}
          className="size-7 shrink-0 text-muted-foreground hover:bg-hover hover:text-foreground"
        >
          <X aria-hidden className="size-3.5" />
        </Button>
      </div>
    )}
    {popup?.mode === "link" && (
      <div
        ref={popupBox}
        role="dialog"
        aria-label={t("DocLinkURL")}
        data-doc-link-popover=""
        className="absolute z-30 flex w-[min(320px,calc(100vw-2rem))] items-center gap-1 rounded-card border border-border-subtle bg-popover p-1.5 text-sm shadow-popover"
      >
        <input
          ref={linkInputRef}
          type="text"
          aria-label={t("DocLinkURL")}
          placeholder="https://…"
          value={linkDraft}
          onChange={event => setLinkDraft(event.target.value)}
          onKeyDown={event => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "Enter") {
              event.preventDefault();
              applyLinkPopover(false);
            } else if (event.key === "Escape") {
              event.preventDefault();
              closeLinkPopover();
            }
          }}
          className="h-7 min-w-0 flex-1 rounded-control border border-input bg-background px-2 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
        />
        <Button
          type="button"
          size="icon-sm"
          variant="ghost"
          aria-label={t("DocApplyLink")}
          title={t("DocApplyLink")}
          onMouseDown={event => event.preventDefault()}
          onClick={() => applyLinkPopover(false)}
          className="size-7 shrink-0 text-primary hover:bg-hover"
        >
          <Check aria-hidden className="size-3.5" />
        </Button>
        {linkRangeRef.current?.hadLink && (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            onMouseDown={event => event.preventDefault()}
            onClick={() => applyLinkPopover(true)}
            className="h-7 shrink-0 px-1.5 text-xs text-muted-foreground hover:text-destructive"
          >
            {t("DocRemoveLink")}
          </Button>
        )}
        <Button
          type="button"
          size="icon-sm"
          variant="ghost"
          aria-label={t("Cancel")}
          title={t("Cancel")}
          onMouseDown={event => event.preventDefault()}
          onClick={closeLinkPopover}
          className="size-7 shrink-0 text-muted-foreground hover:bg-hover hover:text-foreground"
        >
          <X aria-hidden className="size-3.5" />
        </Button>
      </div>
    )}
    {popup?.mode === "slash" && !!choices.length && <div ref={popupBox} role="menu" aria-label={t("DocBlocks")} className="absolute z-30 max-h-[60dvh] w-[260px] max-w-full overflow-auto rounded-card bg-popover p-1.5 shadow-popover">
      <p className="px-2 pt-1.5 pb-1 text-xs font-medium text-faint">{t("DocBlocks")}</p>
      {choices.map((item, index) => <Button key={item.label} role="menuitem" aria-current={index === selected || undefined} variant="ghost" className={`h-[30px] w-full justify-start gap-2.5 px-2 text-base font-normal ${index === selected ? "bg-hover" : ""}`} onMouseDown={event => event.preventDefault()} onClick={() => pick(item)}><item.icon className="icon-size-compact icon-muted" />{t(item.label)}</Button>)}
    </div>}
    {popup?.mode === "mention" && <div ref={popupBox} role="listbox" aria-label={entitiesText.peopleGroups} className="absolute z-30 max-h-[300px] w-[320px] max-w-full overflow-auto rounded-card border border-border-subtle bg-popover p-1.5 shadow-popover">
      {mentionPending && !mentionOptions.length ? (
        <p role="status" className="px-2 py-2 text-xs text-muted-foreground">{wt("Loading")}</p>
      ) : !mentionOptions.length ? (
        <p className="px-2 py-2 text-xs text-faint">{wt("NoMatches")}</p>
      ) : (
        mentionOptions.map((option, index) => {
          const prevGroup = index > 0 ? mentionOptions[index - 1].group : undefined;
          const showHeading = option.group !== prevGroup;
          const heading = option.group === "people" ? entitiesText.peopleGroups : t("ShellLibrary");
          return (
            <div key={option.key}>
              {showHeading && (
                <p className={`px-2 pb-1 text-[11px] font-medium text-faint ${index === 0 ? "pt-1" : "mt-1 border-t border-border-subtle pt-1.5"}`}>
                  {heading}
                </p>
              )}
              {option.group === "people" ? (() => {
                const item = option.item;
                const displayName = item.name?.trim() || item.remark?.trim() || item.sourceID;
                const kindLabel = item.kind === "group" ? entitiesText.groupIdentity : entitiesText.contactIdentity;
                const chName = mentionChannelName(item);
                return (
                  <button
                    type="button"
                    role="option"
                    aria-selected={index === selected}
                    aria-current={index === selected || undefined}
                    className={`flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-[13px] transition-colors ${index === selected ? "bg-hover" : "hover:bg-hover"}`}
                    onMouseDown={event => event.preventDefault()}
                    onMouseEnter={() => { active.current = index; select(index); }}
                    onClick={() => pickMention(option)}
                  >
                    <Avatar size={20} src={avatarSrc(item.avatarURL)} name={displayName} id={item.identityURI} />
                    <span className="min-w-0 flex-1">
                      <span className="flex items-center gap-1.5">
                        <span className="truncate font-medium text-foreground">{displayName}</span>
                        <MatchBadge item={item} />
                      </span>
                      {chName && <span className="block truncate text-[11px] text-muted-foreground">{chName}</span>}
                    </span>
                    <Badge tone="neutral" className="shrink-0 px-1.5 py-0 text-[10px]">{kindLabel}</Badge>
                    {item.orphaned ? (
                      <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">{assistantText.autocompleteArchived}</span>
                    ) : item.channelOnline === false ? (
                      <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">{assistantText.autocompleteOffline}</span>
                    ) : null}
                  </button>
                );
              })() : (() => {
                const item = option.item;
                const Icon = item.kind === "table" ? Table2 : item.kind === "dashboard" ? LayoutDashboard : FileText;
                const parent = parentPath(item.path).slice(1).split("/").join(" / ");
                return (
                  <button
                    type="button"
                    role="option"
                    aria-selected={index === selected}
                    aria-current={index === selected || undefined}
                    className={`flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-[13px] transition-colors ${index === selected ? "bg-hover" : "hover:bg-hover"}`}
                    onMouseDown={event => event.preventDefault()}
                    onMouseEnter={() => { active.current = index; select(index); }}
                    onClick={() => pickMention(option)}
                  >
                    <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 flex-1 truncate font-medium text-foreground">{item.name}</span>
                    {parent && <span className="max-w-28 shrink-0 truncate text-[11px] text-faint" title={parent}>{parent}</span>}
                  </button>
                );
              })()}
            </div>
          );
        })
      )}
      {mentionExcludedChannels.length > 0 && (
        <div
          role="status"
          data-doc-mention-unsynced=""
          className="mt-1 border-t border-border-subtle px-2 pt-1.5 text-[11px] text-muted-foreground"
        >
          {mentionExcludedChannels.length === 1
            ? formatMessage(assistantText.autocompleteInitialSyncOne, {
                channel: (() => {
                  const id = mentionExcludedChannels[0]!.channelID;
                  const ch = cachedChannels?.find(c => c.id === id);
                  return ch ? channelLabel(ch) : id;
                })(),
              })
            : formatMessage(assistantText.autocompleteInitialSyncMany, {
                count: mentionExcludedChannels.length,
              })}
        </div>
      )}
    </div>}
    <input ref={chooser} type="file" hidden multiple aria-label={t("DocAttach")} onChange={event => {
      const input = event.currentTarget;
      if (input.files?.length) editor.current?.action(ctx => {
        const view = ctx.get(editorViewCtx);
        const { $from } = view.state.selection;
        if (chooseForSlash.current && slashQuery(view) !== undefined) view.dispatch(view.state.tr.delete($from.start(), $from.end()));
        queue.current?.(view, [...input.files!]);
        view.focus();
      });
      input.value = "";
      setPopup(undefined);
    }} />
    {dragging && <p className="pointer-events-none absolute inset-0 z-20 grid place-items-center rounded-card border border-dashed border-primary bg-primary-soft/70 text-sm font-medium">{t("DocDropFile")}</p>}
    <div ref={root} className="document-editor prose-document" />
    {mentionPortals.map(entry =>
      createPortal(
        <EntityMentionChip
          key={entry.key}
          kind={entry.kind}
          id={entry.id}
          refs={effectiveRefs}
          name={entry.name}
          path={entry.path}
          itemKind={entry.itemKind}
          tableID={entry.tableID}
          unavailable={entry.unavailable}
          follow
          onNavigate={props.navigate}
        />,
        entry.container,
      ),
    )}
  </div>;
}
