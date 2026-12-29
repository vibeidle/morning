import { useQuery } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { ArrowLeft, CloudOff, ExternalLink, Lock, MessageSquareOff } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { MessageRow } from "@/components/conversation";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Spinner } from "@/components/ui/display";
import { ApiError, client, errorMessage, unwrap, type Message, type Page, type Schemas } from "@/lib/api";
import { chatLink } from "@/lib/chat-link";
import { EvidencePeekContext, type EvidencePeekContextValue } from "@/lib/evidence-peek-context";
import { cn, compareTime } from "@/lib/utils";
import { parseChannelReference } from "@/lib/workspace";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export { useEvidencePeek, type EvidencePeekContextValue } from "@/lib/evidence-peek-context";

type EvidenceWindow = {
  target?: Message;
  items: Message[];
  beforeBuffer: Message[];
  afterBuffer: Message[];
  source: string;
  beforeSource: string;
  afterSource: string;
  beforeCursor?: string;
  afterCursor?: string;
};

const CONTEXT_COUNT = 15;
const TOP_LAYER_SELECTOR =
  '[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"], [role="menu"][data-state="open"], [role="listbox"][data-state="open"]';

function hasExternalOpenOverlay(drawer: HTMLElement | null): boolean {
  const overlays = document.querySelectorAll(TOP_LAYER_SELECTOR);
  for (const el of overlays) {
    if (el === drawer) continue;
    if (drawer?.contains(el)) continue;
    return true;
  }
  return false;
}

function compareMessageID(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function mergeUniqueMessages(lists: Message[][]): Message[] {
  const byID = new Map<string, Message>();
  for (const list of lists) {
    for (const item of list) {
      if (!byID.has(item.id)) byID.set(item.id, item);
    }
  }
  return [...byID.values()].sort((a, b) => compareTime(a.time, b.time) || compareMessageID(a.id, b.id));
}

async function fetchEvidenceWindow(
  channelID: string,
  sessionID: string,
  messageID: string,
  signal?: AbortSignal,
): Promise<EvidenceWindow> {
  const result = await client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context", {
    params: {
      path: { channelID, sessionID, messageID },
      query: { before: CONTEXT_COUNT, after: CONTEXT_COUNT },
    },
    signal,
  });
  const payload = await unwrap<Schemas["http.MessageContextResp"]>(Promise.resolve(result));
  const headerSource = result.response.headers.get("X-Morning-Source") ?? "";
  const source = payload.fromBackup || headerSource === "backup" ? "backup" : headerSource;
  const items = mergeUniqueMessages([payload.items ?? [], payload.target ? [payload.target] : []]);

  return {
    target: payload.target,
    items,
    beforeBuffer: [],
    afterBuffer: [],
    source,
    beforeSource: source,
    afterSource: source,
    beforeCursor: payload.beforeCursor || undefined,
    afterCursor: payload.afterCursor || undefined,
  };
}

async function fetchSessionWindow(
  channelID: string,
  sessionID: string,
  signal?: AbortSignal,
): Promise<EvidenceWindow> {
  const result = await client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", {
    params: {
      path: { channelID, sessionID },
      query: { before: "END", limit: CONTEXT_COUNT * 2 },
    },
    signal,
  });
  const page = await unwrap<Page<Message>>(Promise.resolve(result));
  const headerSource = result.response.headers.get("X-Morning-Source") ?? "";
  const source = headerSource === "backup" ? "backup" : headerSource;
  const items = mergeUniqueMessages([page.items ?? []]);

  return {
    items,
    beforeBuffer: [],
    afterBuffer: [],
    source,
    beforeSource: source,
    afterSource: source,
    beforeCursor: page.pagination?.has_more_before ? page.pagination.before_cursor : undefined,
    afterCursor: page.pagination?.has_more_after ? page.pagination.after_cursor : undefined,
  };
}

function EvidencePeekDrawer({ uri, onClose }: { uri: string; onClose: () => void }) {
  useLocale();
  const router = useRouter({ warn: false });
  const parsed = useMemo(() => {
    const ref = parseChannelReference(uri);
    return ref?.kind === "message" || ref?.kind === "session" ? ref : undefined;
  }, [uri]);

  const drawerRef = useRef<HTMLElement>(null);
  const targetRef = useRef<HTMLDivElement>(null);
  const activeUriRef = useRef(uri);
  const edgeSeqRef = useRef(0);
  const edgeAbortRef = useRef<AbortController | null>(null);
  const [extraEarlier, setExtraEarlier] = useState<Message[]>([]);
  const [extraNewer, setExtraNewer] = useState<Message[]>([]);
  const [beforeBuffer, setBeforeBuffer] = useState<Message[]>([]);
  const [afterBuffer, setAfterBuffer] = useState<Message[]>([]);
  const [beforeCursor, setBeforeCursor] = useState<string | undefined>();
  const [afterCursor, setAfterCursor] = useState<string | undefined>();
  const [beforeSource, setBeforeSource] = useState<string>("");
  const [afterSource, setAfterSource] = useState<string>("");
  const [loadingEdge, setLoadingEdge] = useState<"before" | "after" | null>(null);
  const [edgeError, setEdgeError] = useState<unknown>(null);

  useEffect(() => {
    activeUriRef.current = uri;
    edgeSeqRef.current += 1;
    edgeAbortRef.current?.abort();
    edgeAbortRef.current = null;
    setExtraEarlier([]);
    setExtraNewer([]);
    setBeforeBuffer([]);
    setAfterBuffer([]);
    setBeforeCursor(undefined);
    setAfterCursor(undefined);
    setBeforeSource("");
    setAfterSource("");
    setLoadingEdge(null);
    setEdgeError(null);
    return () => {
      edgeSeqRef.current += 1;
      edgeAbortRef.current?.abort();
      edgeAbortRef.current = null;
    };
  }, [uri]);

  const evidence = useQuery({
    queryKey: [
      "evidence-peek",
      parsed?.kind,
      parsed?.channelID,
      parsed?.sessionID,
      parsed?.kind === "message" ? parsed.messageID : undefined,
    ],
    enabled: Boolean(parsed),
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: ({ signal }) =>
      parsed!.kind === "message"
        ? fetchEvidenceWindow(parsed!.channelID, parsed!.sessionID, parsed!.messageID, signal)
        : fetchSessionWindow(parsed!.channelID, parsed!.sessionID, signal),
  });

  useEffect(() => {
    if (evidence.data) {
      setBeforeBuffer(evidence.data.beforeBuffer);
      setAfterBuffer(evidence.data.afterBuffer);
      setBeforeCursor(evidence.data.beforeCursor);
      setAfterCursor(evidence.data.afterCursor);
      setBeforeSource(evidence.data.beforeSource);
      setAfterSource(evidence.data.afterSource);
    }
  }, [evidence.data]);

  useEffect(() => {
    drawerRef.current?.focus({ preventScroll: true });
  }, [uri]);

  useEffect(() => {
    const onCaptureKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      if (hasExternalOpenOverlay(drawerRef.current)) return;
      event.preventDefault();
      event.stopPropagation();
      event.stopImmediatePropagation();
      onClose();
    };
    window.addEventListener("keydown", onCaptureKeyDown, true);
    return () => window.removeEventListener("keydown", onCaptureKeyDown, true);
  }, [onClose]);

  const items = useMemo(
    () => (evidence.data ? mergeUniqueMessages([extraEarlier, evidence.data.items, extraNewer]) : []),
    [evidence.data, extraEarlier, extraNewer],
  );

  useEffect(() => {
    if (items.length > 0) {
      targetRef.current?.scrollIntoView?.({ block: "center" });
    }
  }, [uri, items.length]);

  const loadEdge = async (direction: "before" | "after") => {
    if (!parsed || loadingEdge) return;
    if (direction === "before" && beforeBuffer.length > 0) {
      const nextSlice = beforeBuffer.slice(-CONTEXT_COUNT);
      setBeforeBuffer(prev => prev.slice(0, Math.max(0, prev.length - CONTEXT_COUNT)));
      setExtraEarlier(prev => mergeUniqueMessages([nextSlice, prev]));
      return;
    }
    if (direction === "after" && afterBuffer.length > 0) {
      const nextSlice = afterBuffer.slice(0, CONTEXT_COUNT);
      setAfterBuffer(prev => prev.slice(CONTEXT_COUNT));
      setExtraNewer(prev => mergeUniqueMessages([prev, nextSlice]));
      return;
    }
    const cursor = direction === "before" ? beforeCursor : afterCursor;
    if (!cursor) return;
    const reqUri = uri;
    const reqSeq = ++edgeSeqRef.current;
    edgeAbortRef.current?.abort();
    const controller = new AbortController();
    edgeAbortRef.current = controller;
    setLoadingEdge(direction);
    setEdgeError(null);
    try {
      const edgeSource = direction === "before" ? beforeSource : afterSource;
      const sourceParam = edgeSource === "backup" ? ("backup" as const) : undefined;
      const subsessionID = evidence.data?.target?.subsessionID;
      const result = await client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", {
        params: {
          path: { channelID: parsed.channelID, sessionID: parsed.sessionID },
          query: {
            ...(direction === "before" ? { before: cursor } : { after: cursor }),
            limit: CONTEXT_COUNT,
            ...(subsessionID ? { subsessionID } : {}),
            ...(sourceParam ? { source: sourceParam } : {}),
          },
        },
        signal: controller.signal,
      });
      const page = await unwrap<Page<Message>>(Promise.resolve(result));
      if (edgeSeqRef.current !== reqSeq || activeUriRef.current !== reqUri) return;
      const nextSource = result.response.headers.get("X-Morning-Source");
      if (direction === "before") {
        if (nextSource) setBeforeSource(nextSource);
        setExtraEarlier(prev => mergeUniqueMessages([page.items ?? [], prev]));
        setBeforeCursor(page.pagination?.has_more_before ? page.pagination.before_cursor : undefined);
      } else {
        if (nextSource) setAfterSource(nextSource);
        setExtraNewer(prev => mergeUniqueMessages([prev, page.items ?? []]));
        setAfterCursor(page.pagination?.has_more_after ? page.pagination.after_cursor : undefined);
      }
    } catch (error) {
      if (edgeSeqRef.current !== reqSeq || activeUriRef.current !== reqUri) return;
      setEdgeError(error);
    } finally {
      if (edgeSeqRef.current === reqSeq && activeUriRef.current === reqUri) {
        if (edgeAbortRef.current === controller) edgeAbortRef.current = null;
        setLoadingEdge(null);
      }
    }
  };

  const hasEarlier = beforeBuffer.length > 0 || Boolean(beforeCursor);
  const hasNewer = afterBuffer.length > 0 || Boolean(afterCursor);

  const status = evidence.error instanceof ApiError ? evidence.error.status : undefined;
  const isForbidden = status === 403;
  const isNotFound = !parsed || status === 404;

  const openOriginalSession = () => {
    if (!parsed) return;
    const messageID = parsed.kind === "message" ? parsed.messageID : undefined;
    const target = chatLink({ channelID: parsed.channelID, sessionID: parsed.sessionID, messageID });
    onClose();
    if (router) {
      void router.navigate(target);
    } else {
      const query = target.search.message ? `?message=${encodeURIComponent(target.search.message)}` : "";
      window.location.assign(`/chat/${encodeURIComponent(parsed.channelID)}/${encodeURIComponent(parsed.sessionID)}${query}`);
    }
  };

  return (
    <aside
      ref={drawerRef}
      tabIndex={-1}
      role="dialog"
      aria-label={shellText("EvidencePeekTitle")}
      data-evidence-peek=""
      onKeyDown={event => {
        if (event.key === "Escape" && !event.defaultPrevented && !event.nativeEvent.isComposing) {
          if (hasExternalOpenOverlay(drawerRef.current)) return;
          event.preventDefault();
          event.stopPropagation();
          onClose();
        }
      }}
      className="fixed inset-y-0 right-0 z-50 flex w-full max-w-[400px] flex-col border-l bg-background shadow-peek outline-none"
    >
      <header className="titlebar-inset-right flex h-titlebar shrink-0 items-center gap-2 border-b pl-3 [--titlebar-right-pad:0.75rem]">
        <Button type="button" variant="ghost" size="sm" onClick={onClose} className="gap-1 px-2">
          <ArrowLeft className="size-3.5" aria-hidden />
          <span>{shellText("EvidencePeekBack")}</span>
        </Button>
        <h2 className="min-w-0 flex-1 truncate text-sm font-semibold">{shellText("EvidencePeekTitle")}</h2>
        {parsed && !isForbidden && (
          <Button type="button" variant="outline" size="sm" onClick={openOriginalSession} className="shrink-0 gap-1">
            <ExternalLink className="size-3.5" aria-hidden />
            <span className="truncate">{shellText("EvidencePeekOpenInSession")}</span>
          </Button>
        )}
      </header>

      {evidence.data?.source === "backup" && !isForbidden && !isNotFound && (
        <div className="flex shrink-0 items-center gap-1.5 border-b bg-muted/40 px-3 py-1.5 text-xs text-muted-foreground">
          <Badge tone="warning">
            <CloudOff className="size-3" aria-hidden />
            {shellText("EvidencePeekBackupSource")}
          </Badge>
        </div>
      )}

      <div className="min-h-0 flex-1 overflow-y-auto px-3 py-3">
        {evidence.isPending ? (
          <div role="status" className="flex h-32 items-center justify-center gap-2 text-sm text-muted-foreground">
            <Spinner />
            <span>{shellText("Loading")}</span>
          </div>
        ) : isForbidden ? (
          <div role="alert" className="flex flex-col items-center justify-center gap-2 rounded-card border bg-muted/30 px-4 py-8 text-center">
            <Lock className="size-5 text-muted-foreground" aria-hidden />
            <p className="text-sm font-medium text-foreground">{shellText("EvidencePeekPermissionDenied")}</p>
          </div>
        ) : isNotFound ? (
          <div role="alert" className="flex flex-col items-center justify-center gap-2 rounded-card border bg-muted/30 px-4 py-8 text-center">
            <MessageSquareOff className="size-5 text-muted-foreground" aria-hidden />
            <p className="text-sm font-medium text-foreground">{shellText("EvidencePeekUnavailable")}</p>
          </div>
        ) : evidence.error ? (
          <LoadError resource="messages" error={evidence.error} onRetry={() => void evidence.refetch()} />
        ) : (
          <div className="space-y-2">
            {hasEarlier && (
              <div className="flex justify-center">
                <Button type="button" size="sm" variant="ghost" disabled={loadingEdge === "before"} onClick={() => void loadEdge("before")}>
                  {loadingEdge === "before" ? <Spinner className="size-3" /> : shellText("EvidencePeekEarlier")}
                </Button>
              </div>
            )}
            {items.length === 0 && !hasEarlier && !hasNewer && (
              <div className="flex flex-col items-center justify-center gap-2 rounded-card border bg-muted/30 px-4 py-8 text-center">
                <MessageSquareOff className="size-5 text-muted-foreground" aria-hidden />
                <p className="text-sm font-medium text-foreground">{shellText("EvidencePeekUnavailable")}</p>
              </div>
            )}
            {items.map(message => {
              const isTarget = parsed?.kind === "message" && parsed.messageID === message.id;
              return (
                <div
                  key={message.id}
                  ref={isTarget ? targetRef : undefined}
                  data-evidence-target={isTarget ? "true" : undefined}
                  className={cn(
                    "rounded-card px-2 py-1 transition-colors",
                    isTarget && "border border-primary/50 bg-primary-soft ring-1 ring-primary/25",
                  )}
                >
                  <MessageRow message={message} readOnly />
                </div>
              );
            })}
            {Boolean(edgeError) && (
              <p role="alert" className="rounded-card border border-destructive/30 bg-destructive/5 px-3 py-2 text-xs text-destructive">
                {errorMessage(edgeError)}
              </p>
            )}
            {hasNewer && (
              <div className="flex justify-center">
                <Button type="button" size="sm" variant="ghost" disabled={loadingEdge === "after"} onClick={() => void loadEdge("after")}>
                  {loadingEdge === "after" ? <Spinner className="size-3" /> : shellText("EvidencePeekNewer")}
                </Button>
              </div>
            )}
          </div>
        )}
      </div>
    </aside>
  );
}

/** EvidencePeekProvider mounts the single stack-top z-50 evidence drawer for canonical message URIs. */
export function EvidencePeekProvider({ children }: { children: ReactNode }) {
  const [activeURI, setActiveURI] = useState<string>();
  const restoreFocusRef = useRef<HTMLElement | null>(null);

  const openEvidence = useCallback((uri: string) => {
    if (!activeURI && document.activeElement instanceof HTMLElement) {
      restoreFocusRef.current = document.activeElement;
    }
    setActiveURI(uri);
  }, [activeURI]);

  const closeEvidence = useCallback(() => {
    setActiveURI(undefined);
    const target = restoreFocusRef.current;
    restoreFocusRef.current = null;
    if (target?.isConnected) {
      queueMicrotask(() => target.focus({ preventScroll: true }));
    }
  }, []);

  const value = useMemo<EvidencePeekContextValue>(
    () => ({ available: true, activeURI, openEvidence, closeEvidence }),
    [activeURI, openEvidence, closeEvidence],
  );

  return (
    <EvidencePeekContext.Provider value={value}>
      {children}
      {activeURI && <EvidencePeekDrawer uri={activeURI} onClose={closeEvidence} />}
    </EvidencePeekContext.Provider>
  );
}
