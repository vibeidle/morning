import { lazy, Suspense, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type ComponentProps, type ReactNode, type RefObject } from "react";
import { QueryClientContext } from "@tanstack/react-query";
import { ChevronDown, ChevronUp, Code, Download, Info, ListTree, Plus, Search, X } from "lucide-react";
import { toast } from "sonner";
import { useEvidencePeek } from "@/components/evidence-peek";
import type { PageHeader } from "@/components/layout/page";
import Markdown, { evidenceMessageURI, resolveDocumentLink } from "@/components/markdown";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Timestamp } from "@/components/ui/display";
import { Textarea } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, unwrap, errorMessage } from "@/lib/api";
import { cn } from "@/lib/utils";
import {
  binding,
  basename,
  readNode,
  readOnly,
  libraryName,
  type WorkspaceNode,
  type Receipt,
} from "@/lib/workspace";
import {
  enqueueWorkspaceNodeMetaUpdate,
  hasPendingWorkspaceNodeMeta,
  workspaceKeys,
} from "@/lib/workspace-listing";
import { formatMessage } from "@/locales/format-message";
import { shellText as t } from "@/locales/workspace";
import { useAutogrowTextarea } from "@/lib/use-autogrow-textarea";
import { BacklinksSection } from "./backlinks-section";
import { NodeTagPill, NodeTagPopover } from "./node-tag-popover";
import { useWorkspaceWrite, WriteView } from "./write";
import { extractDocumentHeadings, markdownRoundTrips } from "@/lib/markdown-roundtrip";

const MarkdownEditor = lazy(() => import("./markdown-editor").then((module) => ({ default: module.MarkdownEditor })));
const writeConflict = (code?: string) => code === "etag_conflict" || code === "key_conflict";

function downloadMarkdown(path: string, text: string) {
  const anchor = document.createElement("a");
  const url = URL.createObjectURL(new Blob([text], { type: "text/markdown;charset=utf-8" }));
  anchor.href = url;
  anchor.download = basename(path);
  anchor.click();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}

function estimateWordCount(markdown: string): number {
  const stripped = markdown
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, " ")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/[#>*_`~|-]/g, " ")
    .trim();
  if (!stripped) return 0;
  const cjk = (stripped.match(/[\u4e00-\u9fff\u3400-\u4dbf\u3040-\u30ff\uac00-\ud7af]/g) ?? []).length;
  const latin = stripped
    .replace(/[\u4e00-\u9fff\u3400-\u4dbf\u3040-\u30ff\uac00-\ud7af]/g, " ")
    .split(/\s+/)
    .filter(Boolean).length;
  return cjk + latin;
}

export type DocumentLeave = {
  dirty: boolean;
  canSave: boolean;
  automatic: boolean;
  failed: boolean;
  canDiscard: boolean;
  save: (done: (ok: boolean) => void) => void;
  discard?: () => void;
};

export function DocumentEditor({
  initial,
  loadedNodes = [],
  creating = false,
  readOnly: readOnlyProp = false,
  unavailable = false,
  read,
  navigate,
  onCreated,
  onTitleRename,
  leave,
  renderHeader,
}: {
  initial: WorkspaceNode;
  loadedNodes?: WorkspaceNode[];
  creating?: boolean;
  readOnly?: boolean;
  unavailable?: boolean;
  read?: { completed: number; started: () => number };
  navigate: (path: string) => void;
  onCreated?: (nodeID: string) => void;
  onTitleRename?: (name: string) => Promise<string | undefined>;
  leave?: RefObject<DocumentLeave | undefined>;
  renderHeader: (props: Pick<ComponentProps<typeof PageHeader>, "status" | "more">) => ReactNode;
}) {
  const evidencePeek = useEvidencePeek();
  const handleNavigate = (path: string) => {
    const messageURI = evidenceMessageURI(path);
    if (messageURI && evidencePeek.available) {
      evidencePeek.openEvidence(messageURI);
      return;
    }
    navigate(path);
  };
  const headerRegion = useRef<HTMLDivElement>(null);
  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const [node, setNode] = useState(initial);
  const [text, setText] = useState(initial.content ?? "");
  const [saved, setSaved] = useState(initial.content ?? "");
  const [isNew, setNew] = useState(creating);
  const [pageInfoOpen, setPageInfoOpen] = useState(false);
  const [confirmLoadLatestOpen, setConfirmLoadLatestOpen] = useState(false);
  const [tocOpen, setTocOpen] = useState(false);
  const [activeHeadingID, setActiveHeadingID] = useState<string>("");
  const queryClient = useContext(QueryClientContext);
  const [editingTitle, setEditingTitle] = useState(false);
  const [titleDraft, setTitleDraft] = useState("");
  const [titleError, setTitleError] = useState("");
  const [metaTags, setMetaTags] = useState<string[]>(() => node.tags ?? []);
  const [metaDescription, setMetaDescription] = useState<string>(() => node.description ?? "");
  const [savingMetaDesc, setSavingMetaDesc] = useState(false);
  const lastMetaNodeIDRef = useRef(node.id);
  const savedMetaDescRef = useRef(node.description ?? "");
  const metaDescriptionRef = useRef(metaDescription);
  metaDescriptionRef.current = metaDescription;
  const metaDescTextareaRef = useRef<HTMLTextAreaElement>(null);
  const [metaCollapsed, setMetaCollapsed] = useState(false);
  useAutogrowTextarea(metaDescTextareaRef, metaDescription, {
    enabled: Boolean(node.id) && !metaCollapsed,
    minHeight: 28,
    maxHeight: 160,
    forceFallback: true,
  });
  useEffect(() => {
    if (lastMetaNodeIDRef.current !== node.id) {
      lastMetaNodeIDRef.current = node.id;
      setMetaTags(node.tags ?? []);
      setMetaDescription(node.description ?? "");
      savedMetaDescRef.current = node.description ?? "";
      return;
    }
    if (hasPendingWorkspaceNodeMeta({ nodeID: node.id })) return;
    setMetaTags(node.tags ?? []);
    if (metaDescriptionRef.current === savedMetaDescRef.current) {
      setMetaDescription(node.description ?? "");
    }
    savedMetaDescRef.current = node.description ?? "";
  }, [node.id, node.tags, node.description]);

  const commitMetaDescription = () => {
    if (locked || savingMetaDesc || !node.id) return;
    const normalized = metaDescription.trim();
    if (normalized === savedMetaDescRef.current) return;
    setSavingMetaDesc(true);
    enqueueWorkspaceNodeMetaUpdate(
      { nodeID: node.id },
      { description: normalized },
      {
        onSettled: (updated, isLatest) => {
          setSavingMetaDesc(false);
          if (!isLatest) return;
          const persisted = updated.description ?? normalized;
          savedMetaDescRef.current = persisted;
          if (metaDescriptionRef.current.trim() === normalized) {
            setMetaDescription(persisted);
          }
          if (queryClient) {
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
            void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
          }
        },
        onError: (err) => {
          setSavingMetaDesc(false);
          toast.error(errorMessage(err));
        },
      },
    );
  };
  const [findOpen, setFindOpen] = useState(false);
  const [findQuery, setFindQuery] = useState("");
  const [findActiveIndex, setFindActiveIndex] = useState(0);
  const [findScrollTrigger, setFindScrollTrigger] = useState(0);
  const [editorFindCount, setEditorFindCount] = useState(0);
  const findInputRef = useRef<HTMLInputElement>(null);
  const editorFocusRef = useRef<(() => void) | null>(null);
  const sourceTextareaRef = useRef<HTMLTextAreaElement>(null);
  const [error, setError] = useState("");
  const [sourceMode, setSourceMode] = useState(creating);
  const [guarded, setGuarded] = useState(() => !markdownRoundTrips(initial.content ?? ""));
  const [resolving, setResolving] = useState(false);
  const [editorVersion, setEditorVersion] = useState(0);
  const [editorSync, setEditorSync] = useState(0);
  const [editorReadySeq, setEditorReadySeq] = useState(0);
  const handledHashRef = useRef("");
  const pendingTocScrollRef = useRef<string | undefined>(undefined);
  const uploadPendingRef = useRef(false);
  const incoming = read?.completed ?? initial;
  const [snapshot, setSnapshot] = useState(incoming);
  const editedThroughRead = useRef(-1);
  const draftRevision = useRef(0);
  const locked = Boolean(readOnlyProp) || readOnly(node.path ?? "");
  const available = useRef(!unavailable);
  available.current = !unavailable;
  const sent = useRef("");
  const leaving = useRef<((ok: boolean) => void) | undefined>(undefined);
  const discarded = useRef(false);
  const pendingCreated = useRef(creating);
  const acceptedETag = useRef(node.etag);
  const write = useWorkspaceWrite(receipt => {
    const done = leaving.current;
    leaving.current = undefined;
    if (receipt?.status === "committed") {
      const item = receipt.items?.[0];
      const submitted = sent.current;
      acceptedETag.current = item?.etag;
      setSaved(submitted);
      setNew(false);
      setNode((previous) => ({
        ...previous,
        id: item?.nodeID ?? previous.id,
        etag: item?.etag ?? previous.etag,
      }));
      if (text === submitted && leave?.current) leave.current.dirty = false;
      done?.(text === submitted);
      if (done && text === submitted) return;
      if (
        pendingCreated.current &&
        text === submitted &&
        item?.nodeID &&
        onCreated
      ) {
        pendingCreated.current = false;
        onCreated(item.nodeID);
        return;
      }
      void readNode({ nodeID: item?.nodeID ?? node.id })
        .then((current) => {
          if (
            current.etag === acceptedETag.current &&
            current.etag === item?.etag
          ) {
            setNode(current);
            setSaved(current.content ?? "");
            setText((value) =>
              value === submitted ? (current.content ?? "") : value,
            );
          }
        })
        .catch((e) => setError(errorMessage(e)));
    } else {
      done?.(false);
    }
  });
  const { phase, problem, receipt } = write.state;
  const hasConflict = writeConflict(problem?.code) || writeConflict(receipt?.error?.code) || !!receipt?.items?.some(item => writeConflict(item.error?.code));
  const failed = phase === "unknown" || (phase === "settled" && receipt?.status !== "committed");
  const dirty = !locked && (isNew || text !== saved || phase === "unknown");
  if (snapshot !== incoming) {
    setSnapshot(incoming);
    if (initial.id && initial.id === node.id) {
      const settled = write.state.phase === "idle" || write.state.phase === "settled";
      if (text === saved && !isNew && settled && (!read || read.completed > editedThroughRead.current)) {
        setNode(initial);
        const current = initial.content ?? "";
        if (current !== saved) {
          setSaved(current);
          setText(current);
          setGuarded(!markdownRoundTrips(current));
          if (uploadPendingRef.current) setEditorSync(version => version + 1);
          else setEditorVersion(version => version + 1);
        }
      } else if (initial.path !== node.path)
        setNode({ ...node, path: initial.path });
    }
  }
  const save = (overwrite?: WorkspaceNode, keepalive = false) => {
    if (unavailable || !dirty || write.blocked || (!overwrite && hasConflict)) return;
    const target = overwrite ?? node;
    void write.begin((requestID) => {
      sent.current = text;
      const body = {
        requestID,
        content: text,
        ...(isNew && !overwrite
          ? { path: node.path!, ifNoneMatch: "*" }
          : { ref: binding(target), ifMatch: target.etag! }),
      };
      return () =>
        unwrap<Receipt>(client.PUT("/api/v1/workspace/files", keepalive ? { body, keepalive } : { body }));
    }, () => available.current);
  };
  useEffect(() => {
    if (!leave) return;
    leave.current = {
      dirty,
      failed,
      canDiscard: !isNew && failed,
      automatic: !isNew && !failed && !unavailable && (phase === "sending" || !write.blocked),
      canSave: !unavailable && !write.blocked && !hasConflict && dirty,
      save: (done) => {
        if (phase === "unknown" || unavailable || hasConflict) { done(false); return; }
        leaving.current = done;
        if (phase !== "sending") save();
      },
      discard: () => {
        discarded.current = true;
      },
    };
    return () => {
      leave.current = undefined;
    };
  });
  useEffect(() => {
    if (phase !== "unknown" || isNew) return;
    leaving.current?.(false);
    leaving.current = undefined;
  }, [phase, isNew]);
  const saveRef = useRef(save);
  saveRef.current = save;
  useEffect(() => {
    if (!dirty || (isNew && text === saved) || unavailable || failed || write.blocked) return;
    const timer = window.setTimeout(() => saveRef.current(), 800);
    return () => window.clearTimeout(timer);
  }, [text, saved, isNew, dirty, unavailable, failed, write.blocked]);
  useEffect(() => {
    const onDocumentKey = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return;
      if (event.isComposing || event.altKey || event.shiftKey) return;
      const mod = event.metaKey || event.ctrlKey;
      if (!mod) return;
      if (event.target instanceof Element && event.target.closest("[role='grid'], [data-table-grid], [data-table-beside], [data-record-mode], [data-record-page-designer]")) return;
      const key = event.key.toLowerCase();
      if (key === "s" || event.code === "KeyS") {
        event.preventDefault();
        saveRef.current();
        return;
      }
      if (!unavailable && !pageInfoOpen && (key === "f" || event.code === "KeyF")) {
        const inFind = findInputRef.current !== null && event.target === findInputRef.current;
        if (!inFind && document.querySelector('[role="dialog"], [role="alertdialog"]')) return;
        event.preventDefault();
        setFindOpen(true);
        if (findInputRef.current) {
          findInputRef.current.focus();
          findInputRef.current.select();
        }
      }
    };
    window.addEventListener("keydown", onDocumentKey);
    return () => window.removeEventListener("keydown", onDocumentKey);
  }, [pageInfoOpen, unavailable]);
  useEffect(() => {
    if (findOpen) {
      findInputRef.current?.focus();
      findInputRef.current?.select();
    }
  }, [findOpen]);
  useEffect(() => {
    if (failed || unavailable) return;
    const flush = () => { if (!discarded.current) saveRef.current(undefined, true); };
    window.addEventListener("pagehide", flush);
    return () => window.removeEventListener("pagehide", flush);
  }, [failed, unavailable]);

  const executeResolveConflict = async (overwrite: boolean) => {
    if (resolving) return;
    const confirmedRevision = draftRevision.current;
    setResolving(true);
    try {
      const current = await readNode(
        node.id ? { nodeID: node.id } : { path: node.path },
      );
      if (!overwrite && draftRevision.current !== confirmedRevision) return;
      setError("");
      setNode(current);
      if (overwrite) saveRef.current(current);
      else {
        write.dismiss();
        setText(current.content ?? "");
        setSaved(current.content ?? "");
        setNew(false);
        setGuarded(!markdownRoundTrips(current.content ?? ""));
        setEditorVersion(version => version + 1);
      }
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setResolving(false);
    }
  };

  const source = sourceMode || guarded;

  useLayoutEffect(() => {
    if (!source || locked) return;
    const el = sourceTextareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.max(320, el.scrollHeight)}px`;
  }, [text, source, locked]);

  const headings = useMemo(() => extractDocumentHeadings(text), [text]);
  const wordCount = useMemo(() => estimateWordCount(text), [text]);
  const docTitle = node.path ? libraryName(node) : t("Untitled");

  useEffect(() => {
    if (source || headings.length === 0) return;
    const container = scrollContainerRef.current;
    if (!container) return;
    const elements = headings
      .map((h) => container.querySelector<HTMLElement>(`[id="${h.id}"]`))
      .filter((el): el is HTMLElement => Boolean(el));
    if (elements.length === 0) return;

    const rawHash = typeof window !== "undefined" ? window.location.hash.replace(/^#/, "") : "";
    const hashTarget = rawHash ? elements.find((el) => el.id === rawHash) : undefined;
    const hashKey = `${node.id ?? node.path ?? ""}:${rawHash}`;
    if (hashTarget && handledHashRef.current !== hashKey) {
      handledHashRef.current = hashKey;
      hashTarget.scrollIntoView?.({ block: "start" });
      setActiveHeadingID(hashTarget.id);
    } else {
      setActiveHeadingID((prev) => (prev && headings.some((h) => h.id === prev) ? prev : elements[0].id));
    }

    if (typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries
          .filter((entry) => entry.isIntersecting)
          .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top);
        if (visible[0]?.target.id) {
          setActiveHeadingID(visible[0].target.id);
        }
      },
      { root: container, rootMargin: "-16px 0px -70% 0px", threshold: 0 },
    );
    for (const el of elements) observer.observe(el);
    return () => observer.disconnect();
  }, [headings, source, locked, editorVersion, editorReadySeq, node.id, node.path]);

  const scrollHeadingIntoView = (id: string) => {
    const el = scrollContainerRef.current?.querySelector<HTMLElement>(`[id="${id}"]`);
    el?.scrollIntoView?.({ behavior: "auto", block: "start" });
  };

  const scrollToHeading = (id: string, fromPopover = false) => {
    setActiveHeadingID(id);
    if (fromPopover) {
      pendingTocScrollRef.current = id;
      setTocOpen(false);
      return;
    }
    scrollHeadingIntoView(id);
  };

  const commitTitleRename = async () => {
    if (!onTitleRename || locked) {
      setEditingTitle(false);
      return;
    }
    const next = titleDraft.trim();
    if (!next || next === docTitle) {
      setEditingTitle(false);
      setTitleError("");
      return;
    }
    const err = await onTitleRename(next);
    if (err) {
      setTitleError(err);
    } else {
      setEditingTitle(false);
      setTitleError("");
    }
  };

  const sourceFindMatches = useMemo(() => {
    const trimmed = findQuery.trim().toLowerCase();
    if (!findOpen || !trimmed || (!source && !locked)) return [] as Array<{ start: number; end: number }>;
    const lower = text.toLowerCase();
    const out: Array<{ start: number; end: number }> = [];
    let cursor = 0;
    while (cursor <= lower.length - trimmed.length) {
      const idx = lower.indexOf(trimmed, cursor);
      if (idx < 0) break;
      out.push({ start: idx, end: idx + trimmed.length });
      cursor = idx + Math.max(1, trimmed.length);
    }
    return out;
  }, [findOpen, findQuery, locked, source, text]);
  const findMatchCount = !source && !locked ? editorFindCount : sourceFindMatches.length;
  const safeFindIndex = findMatchCount > 0 ? ((findActiveIndex % findMatchCount) + findMatchCount) % findMatchCount : -1;
  const stepFindMatch = (delta: 1 | -1) => {
    if (findMatchCount === 0) return;
    const nextIndex = ((safeFindIndex + delta) % findMatchCount + findMatchCount) % findMatchCount;
    setFindActiveIndex(nextIndex);
    setFindScrollTrigger(count => count + 1);
    if (source && !locked) {
      const match = sourceFindMatches[nextIndex];
      const textarea = sourceTextareaRef.current;
      if (match && textarea) {
        textarea.setSelectionRange(match.start, match.end);
      }
    }
  };
  const closeFindBar = () => {
    setFindOpen(false);
    setFindQuery("");
    setFindActiveIndex(0);
    if (!source && !locked) editorFocusRef.current?.();
    else sourceTextareaRef.current?.focus();
  };
  const switchMode = () => {
    if (!source) setSourceMode(true);
    else {
      setGuarded(!markdownRoundTrips(text));
      setSourceMode(false);
    }
  };
  const retry = async () => {
    if (phase !== "unknown") { save(); return; }
    if (!write.replayable()) await write.check();
    if (write.replayable()) await write.resend();
  };

  const status = (
    <span aria-live="polite" className="text-sm text-faint">
      {locked
        ? t("ReadOnly")
        : failed && !hasConflict
          ? <Button variant="ghost" size="sm" onClick={() => void retry()}>{t("NotSavedRetry")}</Button>
          : failed
            ? t("Failed")
            : phase === "sending" || phase === "checking"
              ? t("Sending")
              : text !== saved || isNew
                ? t("Unsaved")
                : t("Saved")}
    </span>
  );

  const header = renderHeader({
    status: unavailable ? undefined : status,
    more: unavailable ? [] : [
      ...(!locked ? [{
        icon: Code, label: t(source ? "VisualEditor" : "ViewMarkdownSource"), onClick: switchMode,
      }] : []),
      ...(node.path ? [{ icon: Download, label: t("DownloadMarkdown"), onClick: () => downloadMarkdown(node.path!, text) }] : []),
      { icon: Info, label: t("PageInfo"), onClick: () => setPageInfoOpen(true) },
    ],
  });

  if (unavailable) return <>{header}{write.blocked && <WriteView write={write} />}</>;

  const links = (node.links ?? []).map((link, index) => {
    let targetID: string | undefined;
    if (link.reference) {
      try {
        const url = new URL(link.reference);
        if (url.protocol === "morning:" && ["files", "tables"].includes(url.hostname)) targetID = decodeURIComponent(url.pathname.split("/")[1] ?? "");
      } catch {}
    }
    const loaded = loadedNodes.find(candidate => candidate.id === targetID || (!!link.path && candidate.path === link.path));
    return { key: `${link.input}-${index}`, title: loaded ? libraryName(loaded) : targetID || link.input };
  });

  const change = (value: string) => {
    discarded.current = false;
    draftRevision.current++;
    if (read) editedThroughRead.current = read.started();
    setText(value);
  };

  const renderTocItems = (fromPopover = false) => (
    <div className="flex flex-col gap-0.5">
      {headings.map((h) => {
        const active = activeHeadingID === h.id;
        return (
          <a
            key={h.id}
            href={`#${h.id}`}
            aria-current={active ? "location" : undefined}
            onClick={(event) => {
              event.preventDefault();
              scrollToHeading(h.id, fromPopover);
            }}
            className={cn(
              "block truncate rounded-control py-1.5 pr-2 text-[13px] leading-[1.4] transition-colors hover:bg-hover hover:text-foreground",
              h.level === 3 ? "pl-5" : h.level === 2 ? "pl-3" : "pl-2",
              active ? "bg-hover font-medium text-foreground" : "text-muted-foreground",
            )}
          >
            {h.text}
          </a>
        );
      })}
    </div>
  );

  const showToc = !source && headings.length > 0;

  return (
    <>
      <div ref={headerRegion} className="contents">{header}</div>
      <div
        ref={scrollContainerRef}
        data-document-scroll=""
        className="@container/doc relative min-h-0 flex-1 overflow-y-auto overscroll-contain scroll-smooth"
      >
        <div
          className={cn(
            "mx-auto grid grid-cols-[minmax(0,var(--doc-width))] justify-center px-4 pt-8 pb-40 @md/doc:px-8 @xl/doc:px-10",
            showToc && "@min-[1160px]/doc:grid-cols-[minmax(0,var(--doc-width))_200px] @min-[1160px]/doc:gap-x-10",
          )}
        >
          <section className="relative min-w-0 space-y-5">
            {findOpen && (
              <div className="pointer-events-none sticky top-3 z-30 -mb-5 flex justify-end">
                <div
                  data-document-find-bar=""
                  className="pointer-events-auto flex h-9 items-center gap-1 rounded-card border border-border-subtle bg-popover px-2 shadow-popover"
                >
                  <Search aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
                  <input
                    ref={findInputRef}
                    type="text"
                    aria-label={t("DocFindPlaceholder")}
                    placeholder={t("DocFindPlaceholder")}
                    value={findQuery}
                    onChange={event => {
                      setFindQuery(event.target.value);
                      setFindActiveIndex(0);
                      setFindScrollTrigger(count => count + 1);
                    }}
                    onKeyDown={event => {
                      if (event.nativeEvent.isComposing) return;
                      if (event.key === "Escape") {
                        event.preventDefault();
                        closeFindBar();
                      } else if (event.key === "Enter") {
                        event.preventDefault();
                        stepFindMatch(event.shiftKey ? -1 : 1);
                      }
                    }}
                    className="h-full w-44 min-w-0 bg-transparent px-1 text-xs text-foreground outline-none placeholder:text-muted-foreground"
                  />
                  <span
                    data-testid="doc-find-count"
                    className="shrink-0 px-1 text-[11px] tabular-nums text-muted-foreground"
                  >
                    {findQuery.trim()
                      ? (findMatchCount > 0 ? `${safeFindIndex + 1} / ${findMatchCount}` : "0 / 0")
                      : "0 / 0"}
                  </span>
                  <button
                    type="button"
                    aria-label={t("PreviousMatch")}
                    title={t("PreviousMatch")}
                    disabled={findMatchCount === 0}
                    onMouseDown={event => event.preventDefault()}
                    onClick={() => stepFindMatch(-1)}
                    className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
                  >
                    <ChevronUp className="size-3.5" aria-hidden />
                  </button>
                  <button
                    type="button"
                    aria-label={t("NextMatch")}
                    title={t("NextMatch")}
                    disabled={findMatchCount === 0}
                    onMouseDown={event => event.preventDefault()}
                    onClick={() => stepFindMatch(1)}
                    className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
                  >
                    <ChevronDown className="size-3.5" aria-hidden />
                  </button>
                  <button
                    type="button"
                    aria-label={t("DocFindClose")}
                    title={t("DocFindClose")}
                    onMouseDown={event => event.preventDefault()}
                    onClick={closeFindBar}
                    className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                  >
                    <X className="size-3.5" aria-hidden />
                  </button>
                </div>
              </div>
            )}

            <header className="space-y-2 border-b border-border-subtle pb-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0 flex-1">
                  {editingTitle ? (
                    <div className="space-y-1">
                      <input
                        autoFocus
                        type="text"
                        aria-label={t("Name")}
                        value={titleDraft}
                        onChange={(e) => {
                          setTitleDraft(e.target.value);
                          setTitleError("");
                        }}
                        onBlur={() => void commitTitleRename()}
                        onKeyDown={(e) => {
                          if (e.nativeEvent.isComposing) return;
                          if (e.key === "Enter") {
                            e.preventDefault();
                            void commitTitleRename();
                          } else if (e.key === "Escape") {
                            e.preventDefault();
                            setEditingTitle(false);
                            setTitleError("");
                          }
                        }}
                        className="h-auto w-full rounded-control bg-muted px-2 py-0.5 text-[28px] leading-[1.28] font-bold tracking-[-0.02em] text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring @md/doc:text-[32px]"
                      />
                      {titleError && <p role="alert" className="text-xs text-destructive">{titleError}</p>}
                    </div>
                  ) : !locked && onTitleRename ? (
                    <button
                      type="button"
                      data-doc-page-title=""
                      onClick={() => {
                        setTitleDraft(docTitle);
                        setTitleError("");
                        setEditingTitle(true);
                      }}
                      className="block w-full rounded-control text-left text-[28px] leading-[1.28] font-bold tracking-[-0.02em] text-foreground transition-colors hover:bg-hover/60 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none @md/doc:text-[32px]"
                    >
                      {docTitle}
                    </button>
                  ) : (
                    <div
                      data-doc-page-title=""
                      className="text-[28px] leading-[1.28] font-bold tracking-[-0.02em] text-foreground @md/doc:text-[32px]"
                    >
                      {docTitle}
                    </div>
                  )}
                </div>
                {showToc && (
                  <div className="shrink-0 @min-[1160px]/doc:hidden">
                    <Popover open={tocOpen} onOpenChange={setTocOpen}>
                      <PopoverTrigger asChild>
                        <Button variant="ghost" size="sm" className="h-7 gap-1.5 px-2 text-xs text-muted-foreground hover:text-foreground">
                          <ListTree aria-hidden className="size-3.5" />
                          <span>{t("DocTableOfContents")}</span>
                        </Button>
                      </PopoverTrigger>
                      <PopoverContent
                        align="end"
                        className="w-60 p-2"
                        onCloseAutoFocus={(event) => {
                          const targetID = pendingTocScrollRef.current;
                          if (!targetID) return;
                          event.preventDefault();
                          pendingTocScrollRef.current = undefined;
                          scrollHeadingIntoView(targetID);
                          requestAnimationFrame(() => scrollHeadingIntoView(targetID));
                        }}
                      >
                        <div className="px-2 pb-1 text-xs font-medium text-muted-foreground">{t("DocTableOfContents")}</div>
                        {renderTocItems(true)}
                      </PopoverContent>
                    </Popover>
                  </div>
                )}
              </div>
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground tabular">
                {node.updatedAt && (
                  <span>
                    {t("DocUpdatedAt")} <Timestamp value={node.updatedAt} />
                  </span>
                )}
                {node.updatedAt && <span aria-hidden className="text-faint">·</span>}
                <span>{formatMessage(t("DocWordCount"), { count: wordCount })}</span>
                {metaCollapsed && metaTags.length > 0 && (
                  <>
                    <span aria-hidden className="text-faint">·</span>
                    <span>{formatMessage(t("DocMetaTagsCount"), { count: metaTags.length })}</span>
                  </>
                )}
                {(!locked || metaTags.length > 0 || metaDescription) && (
                  <button
                    type="button"
                    data-doc-meta-toggle=""
                    aria-expanded={!metaCollapsed}
                    aria-label={t(metaCollapsed ? "DocMetaToggleExpand" : "DocMetaToggleCollapse")}
                    onClick={() => setMetaCollapsed((prev) => !prev)}
                    className="ml-auto inline-flex h-5 items-center gap-1 rounded-control px-1.5 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                  >
                    <span>{t(metaCollapsed ? "DocMetaToggleExpand" : "DocMetaToggleCollapse")}</span>
                    {metaCollapsed ? (
                      <ChevronDown className="size-3" aria-hidden />
                    ) : (
                      <ChevronUp className="size-3" aria-hidden />
                    )}
                  </button>
                )}
              </div>
              {!metaCollapsed && (!locked || metaTags.length > 0 || metaDescription) && (
                <div data-doc-meta-strip="" className="flex flex-col gap-1.5 pt-1">
                  <div className="flex items-start gap-2">
                    <span className="w-12 shrink-0 pt-0.5 text-[11px] font-medium text-muted-foreground">
                      {t("TableTagsLabel")}
                    </span>
                    <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
                      {metaTags.map((tag) => (
                        <NodeTagPill
                          key={tag}
                          tag={tag}
                          onRemove={
                            !locked && node.id
                              ? () => {
                                  const nextTags = metaTags.filter((item) => item !== tag);
                                  setMetaTags(nextTags);
                                  enqueueWorkspaceNodeMetaUpdate(
                                    { nodeID: node.id },
                                    { tags: nextTags },
                                    {
                                      onSettled: (updated, isLatest) => {
                                        if (!isLatest) return;
                                        setMetaTags(updated.tags ?? nextTags);
                                        if (queryClient) {
                                          void queryClient.invalidateQueries({ queryKey: workspaceKeys.summary() });
                                          void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
                                          void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
                                          void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
                                        }
                                      },
                                      onError: (err) => toast.error(errorMessage(err)),
                                    },
                                  );
                                }
                              : undefined
                          }
                        />
                      ))}
                      {!locked && node.id && (
                        <NodeTagPopover
                          nodeID={node.id}
                          tags={metaTags}
                          onSaved={setMetaTags}
                          trigger={
                            <button
                              type="button"
                              aria-label={t("LibraryEditTags")}
                              className="inline-flex h-5 items-center gap-1 rounded-pill border border-dashed border-border px-2 text-[11px] text-muted-foreground transition-colors hover:border-border-subtle hover:bg-hover hover:text-foreground"
                            >
                              <Plus className="size-3" aria-hidden />
                              <span>{t("LibraryNoTags")}</span>
                            </button>
                          }
                        />
                      )}
                    </div>
                  </div>
                  {(!locked && node.id) || metaDescription ? (
                    <div className="flex items-start gap-2">
                      <span className="w-12 shrink-0 pt-1 text-[11px] font-medium text-muted-foreground">
                        {t("LibrarySummaryLabel")}
                      </span>
                      <div className="min-w-0 flex-1">
                        {!locked && node.id ? (
                          <textarea
                            ref={metaDescTextareaRef}
                            rows={1}
                            aria-label={t("LibrarySummaryLabel")}
                            placeholder={t("LibrarySummaryPlaceholder")}
                            value={metaDescription}
                            disabled={savingMetaDesc}
                            onChange={(e) => setMetaDescription(e.target.value)}
                            onBlur={() => void commitMetaDescription()}
                            onKeyDown={(e) => {
                              if (e.nativeEvent.isComposing) return;
                              if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                                e.preventDefault();
                                e.currentTarget.blur();
                              }
                            }}
                            className="min-h-7 w-full resize-none rounded-control bg-transparent px-1.5 py-1 text-xs leading-5 text-muted-foreground transition-colors outline-none placeholder:text-faint hover:bg-hover/60 focus:bg-muted/60 focus:text-foreground focus-visible:ring-1 focus-visible:ring-ring"
                          />
                        ) : (
                          <p className="whitespace-pre-wrap py-1 text-xs leading-5 text-muted-foreground">
                            {metaDescription}
                          </p>
                        )}
                      </div>
                    </div>
                  ) : null}
                </div>
              )}
            </header>

            {guarded && <p role="status" className="rounded-card border bg-muted p-3 text-sm">{t("RoundTripNotice")}</p>}
            {hasConflict && (
              <div role="alert" className="space-y-2 rounded-card border bg-warning-soft p-3">
                <p>{t("DocumentConflict")}</p>
                <div className="flex flex-wrap gap-2">
                  <Button variant="outline" disabled={resolving} onClick={() => setConfirmLoadLatestOpen(true)}>
                    {t("LoadLatest")}
                  </Button>
                  <Button variant="outline" disabled={resolving} onClick={() => void executeResolveConflict(true)}>
                    {t("OverwriteMine")}
                  </Button>
                </div>
              </div>
            )}
            {!source && !locked ? (
              <Suspense fallback={<p>{t("LoadingEditor")}</p>}>
                <MarkdownEditor
                  key={editorVersion}
                  value={text}
                  syncVersion={editorSync}
                  headerRegion={headerRegion}
                  refs={node.refs}
                  workspaceLinks={node.links}
                  onChange={change}
                  onPendingUploads={pending => { uploadPendingRef.current = pending; }}
                  onBlur={() => { if (!failed) save(); }}
                  onSource={unsafe => {
                    if (unsafe) setGuarded(true); else setSourceMode(true);
                  }}
                  navigate={handleNavigate}
                  resolveLink={href => resolveDocumentLink(href, node.links)}
                  findQuery={findOpen ? findQuery : ""}
                  findActiveIndex={safeFindIndex >= 0 ? safeFindIndex : 0}
                  findScrollTrigger={findScrollTrigger}
                  onFindMatchesChange={setEditorFindCount}
                  onContentReady={() => setEditorReadySeq(n => n + 1)}
                  editorFocusRef={editorFocusRef}
                />
              </Suspense>
            ) : !locked ? (
              <Textarea
                ref={sourceTextareaRef}
                aria-label={t("Document")}
                value={text}
                onChange={e => change(e.target.value)}
                onBlur={() => { if (!failed) save(); }}
                rows={14}
                className="min-h-80 resize-none overflow-hidden bg-sidebar font-mono text-[13.5px] leading-[1.7]"
              />
            ) : (
              <Markdown text={text} variant="document" workspaceLinks={node.links} refs={node.refs} resolveWorkspacePaths onNavigate={handleNavigate} />
            )}
            {error && <p role="alert">{error}</p>}
            {phase === "unknown" && <WriteView write={write} />}
            {!isNew && !unavailable && node.id && (
              <BacklinksSection targetKind="node" targetID={node.id} onNavigate={handleNavigate} />
            )}
          </section>

          {showToc && (
            <nav
              aria-label={t("DocTableOfContents")}
              data-doc-toc=""
              className="hidden @min-[1160px]/doc:block"
            >
              <div className="sticky top-8 flex flex-col gap-1">
                <div className="px-2 pb-1 text-xs font-medium text-muted-foreground">{t("DocTableOfContents")}</div>
                {renderTocItems()}
              </div>
            </nav>
          )}
        </div>
      </div>

      <Dialog open={confirmLoadLatestOpen} onOpenChange={setConfirmLoadLatestOpen}>
        <DialogContent closeLabel={t("Close")} className="max-w-sm">
          <DialogHeader title={t("DocLoadLatestTitle")} description={t("LoseChangesConfirm")} />
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmLoadLatestOpen(false)}>
              {t("Cancel")}
            </Button>
            <Button
              variant="destructive"
              disabled={resolving}
              onClick={() => {
                setConfirmLoadLatestOpen(false);
                void executeResolveConflict(false);
              }}
            >
              {t("DocLoadLatestConfirm")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={pageInfoOpen} onOpenChange={setPageInfoOpen}>
        <DialogContent closeLabel={t("Close")} className="max-w-lg">
          <DialogHeader title={t("PageInfo")} />
          <dl className="grid min-w-0 grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm">
            <dt className="text-muted-foreground">{t("PageID")}</dt><dd className="break-all font-mono">{node.id || "—"}</dd>
            <dt className="text-muted-foreground">{t("PagePath")}</dt><dd className="break-all">{node.path || "—"}</dd>
            <dt className="text-muted-foreground">{t("PageETag")}</dt><dd className="break-all font-mono">{node.etag || "—"}</dd>
            <dt className="text-muted-foreground">{t("PageLinks")}</dt><dd>{links.length ? <ul className="grid gap-1">{links.map(link => <li key={link.key} className="break-all">{link.title}</li>)}</ul> : "0"}</dd>
          </dl>
        </DialogContent>
      </Dialog>
    </>
  );
}
