import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useRouter } from "@tanstack/react-router";
import { Lock, MessageSquare, Pencil } from "lucide-react";
import { useEvidencePeek } from "@/components/evidence-peek";
import { avatarSrc } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import { Avatar } from "@/components/ui/display";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, unwrap, type Message } from "@/lib/api";
import { cn, formatRelative } from "@/lib/utils";
import { parseChannelReference, parseRouterTarget, workspaceLink } from "@/lib/workspace";
import { isRedactedURI, sessionURIFromReference, type WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import type { ReferenceCaption } from "./machine";

const MAX_MESSAGE_PREVIEW_CONCURRENCY = 4;

type MessagePreviewEntry = {
  status: "loading" | "loaded" | "error";
  senderName?: string;
  content?: string;
  time?: string;
};

const messagePreviewCache = new Map<string, MessagePreviewEntry>();

/** Clears the in-memory cache of on-demand message previews (for tests). */
export function clearMessagePreviewCache() {
  messagePreviewCache.clear();
}

function messageReferenceKey(uri: string): string {
  const parsed = parseChannelReference(uri);
  if (parsed?.kind === "message") {
    return `message:${parsed.channelID}/${parsed.sessionID}/${parsed.messageID}`;
  }
  if (parsed?.kind === "session") {
    return `session:${parsed.channelID}/${parsed.sessionID}`;
  }
  return uri;
}

/** Deduplicates message and session reference URIs while preserving first-seen order. */
export function dedupeMessageReferences(uris: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of uris) {
    if (typeof raw !== "string" || !raw.trim()) continue;
    const key = messageReferenceKey(raw);
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(raw);
  }
  return out;
}

function dedupeCaptions(captions: readonly ReferenceCaption[]): ReferenceCaption[] {
  const seen = new Set<string>();
  const out: ReferenceCaption[] = [];
  for (const item of captions) {
    if (!item.id || seen.has(item.id)) continue;
    seen.add(item.id);
    out.push(item);
  }
  return out;
}

function IdentityProfileRow({
  caption,
  refs,
  onNavigate,
}: {
  caption: ReferenceCaption;
  refs?: WorkspaceRefs;
  onNavigate: () => void;
}) {
  const router = useRouter({ warn: false });
  const unavailable = Boolean(caption.unavailable || isRedactedURI(caption.id));
  const ref = refs?.identities?.[caption.id];
  const displayName = unavailable ? wt("ReferenceUnavailable") : ref?.name?.trim() || caption.name || caption.id;
  const subtitle = unavailable ? "" : ref?.channelName?.trim() || "";
  const href = unavailable ? undefined : workspaceLink(caption.id);

  if (unavailable || !href) {
    return (
      <div
        data-identity-item={caption.id}
        className="flex h-8 items-center gap-2 rounded-control px-2 text-xs text-muted-foreground"
      >
        <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-muted text-muted-foreground">
          <Lock className="size-3" aria-hidden />
        </span>
        <span className="min-w-0 flex-1 truncate">{displayName}</span>
      </div>
    );
  }

  const rowBody = (
    <>
      <Avatar size={22} src={avatarSrc(ref?.avatarURL)} name={displayName} id={caption.id} />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-xs font-medium text-foreground">{displayName}</span>
        {subtitle && <span className="block truncate text-[11px] text-muted-foreground">{subtitle}</span>}
      </span>
    </>
  );

  const cls =
    "flex min-h-8 w-full items-center gap-2 rounded-control px-2 py-1 text-left transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none";

  if (router) {
    const target = parseRouterTarget(href);
    return (
      <Link
        to={target.to as never}
        search={target.search as never}
        hash={target.hash}
        data-identity-item={caption.id}
        className={cls}
        onClick={onNavigate}
      >
        {rowBody}
      </Link>
    );
  }

  return (
    <a href={href} data-identity-item={caption.id} className={cls} onClick={onNavigate}>
      {rowBody}
    </a>
  );
}

export type IdentityStackProps = {
  field: FieldInfo;
  captions: ReferenceCaption[];
  refs?: WorkspaceRefs;
  maxAvatars?: number;
  variant?: "peek" | "board";
  compact?: boolean;
  editable?: boolean;
  onEdit?: (trigger: HTMLElement) => void;
  className?: string;
};

/**
 * Renders a single-line overlapping avatar summary for identity references with a full
 * scrollable popover directory (supporting 33+ people without growing the parent row).
 */
export function IdentityStack({
  field,
  captions,
  refs,
  maxAvatars,
  variant = "peek",
  compact = false,
  editable = false,
  onEdit,
  className,
}: IdentityStackProps) {
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const editingTriggeredRef = useRef(false);
  const items = useMemo(() => dedupeCaptions(captions), [captions]);
  if (items.length === 0) return null;

  const limit = maxAvatars ?? (variant === "board" ? 3 : 4);
  const shown = items.slice(0, limit);
  const overflow = items.length - shown.length;
  const first = items[0];
  const firstUnavailable = Boolean(first.unavailable || isRedactedURI(first.id));
  const firstName = firstUnavailable
    ? wt("ReferenceUnavailable")
    : refs?.identities?.[first.id]?.name?.trim() || first.name || first.id;

  const hoverNames = items
    .slice(0, 6)
    .map((item) => {
      if (item.unavailable || isRedactedURI(item.id)) return wt("ReferenceUnavailable");
      return refs?.identities?.[item.id]?.name?.trim() || item.name || item.id;
    })
    .join(" · ");
  const hoverTitle = items.length > 6 ? `${hoverNames} +${items.length - 6}` : hoverNames;

  const summaryText =
    items.length === 1
      ? firstName
      : formatMessage(wt("IdentityMoreOthers"), {
          name: firstName,
          count: items.length,
        });
  const [summaryPrefix, summarySuffix] =
    items.length === 1
      ? ["", ""]
      : formatMessage(wt("IdentityMoreOthers"), {
          name: "\u0000",
          count: items.length,
        }).split("\u0000");

  const avatarSize = variant === "board" ? 18 : 20;

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          ref={triggerRef}
          type="button"
          data-identity-stack={variant}
          data-identity-count={items.length}
          title={hoverTitle}
          aria-label={`${field.name}: ${summaryText}`}
          onClick={(event) => event.stopPropagation()}
          className={cn(
            "inline-flex max-w-full items-center gap-1.5 rounded-control text-left transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
            variant === "peek"
              ? compact
                ? "h-7 px-1.5 text-sm text-foreground"
                : "h-8 px-1.5 text-sm text-foreground"
              : "h-5 px-1 text-[11px] text-muted-foreground",
            className,
          )}
        >
          <span className="flex shrink-0 items-center" aria-hidden>
            {shown.map((item) => {
              const unavailable = Boolean(item.unavailable || isRedactedURI(item.id));
              const ref = refs?.identities?.[item.id];
              const label = unavailable ? wt("ReferenceUnavailable") : ref?.name?.trim() || item.name || item.id;
              return (
                <span
                  key={item.id}
                  data-identity-avatar=""
                  className="-ml-1.5 inline-flex shrink-0 rounded-full ring-2 ring-background first:ml-0"
                >
                  {unavailable ? (
                    <span
                      style={{ width: avatarSize, height: avatarSize }}
                      className="inline-flex items-center justify-center rounded-full bg-muted text-muted-foreground"
                    >
                      <Lock className="size-2.5" aria-hidden />
                    </span>
                  ) : (
                    <Avatar size={avatarSize} src={avatarSrc(ref?.avatarURL)} name={label} id={item.id} />
                  )}
                </span>
              );
            })}
          </span>
          {variant === "peek" ? (
            <span className="flex min-w-0 items-center text-xs font-medium text-foreground">
              {items.length === 1 ? (
                <span data-identity-primary-name="" className="min-w-0 truncate">
                  {firstName}
                </span>
              ) : (
                <>
                  {summaryPrefix && <span className="shrink-0 whitespace-pre">{summaryPrefix}</span>}
                  <span data-identity-primary-name="" className="min-w-0 truncate">
                    {firstName}
                  </span>
                  {summarySuffix && (
                    <span data-identity-count-suffix="" className="shrink-0 whitespace-pre tabular">
                      {summarySuffix}
                    </span>
                  )}
                </>
              )}
            </span>
          ) : (
            overflow > 0 && (
              <span className="shrink-0 text-[11px] font-medium text-muted-foreground tabular">
                +{overflow}
              </span>
            )
          )}
        </button>
      </PopoverTrigger>
      <PopoverContent
        align={variant === "board" ? "end" : "start"}
        sideOffset={6}
        onClick={(event) => event.stopPropagation()}
        onCloseAutoFocus={(event) => {
          if (editingTriggeredRef.current) {
            editingTriggeredRef.current = false;
            event.preventDefault();
          }
        }}
        className="w-72 p-2"
      >
        <div className="mb-1.5 flex items-center justify-between gap-2 border-b border-border-subtle px-1.5 pb-1.5">
          <div className="flex min-w-0 items-center gap-1.5">
            <span className="truncate text-xs font-medium text-foreground">{field.name}</span>
            <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
              {formatMessage(wt("IdentityStackLabel"), { count: items.length })}
            </span>
          </div>
          {editable && onEdit && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-6 gap-1 px-1.5 text-xs text-muted-foreground hover:text-foreground"
              onClick={() => {
                editingTriggeredRef.current = true;
                setOpen(false);
                if (triggerRef.current) onEdit(triggerRef.current);
              }}
            >
              <Pencil className="size-3" aria-hidden />
              <span>{wt("EditReferences")}</span>
            </Button>
          )}
        </div>
        <div className="max-h-72 space-y-0.5 overflow-y-auto" role="list" aria-label={field.name}>
          {items.map((item) => (
            <div key={item.id} role="listitem">
              <IdentityProfileRow caption={item} refs={refs} onNavigate={() => setOpen(false)} />
            </div>
          ))}
        </div>
      </PopoverContent>
    </Popover>
  );
}

async function fetchMessagePreview(uri: string, signal: AbortSignal): Promise<MessagePreviewEntry> {
  const cached = messagePreviewCache.get(uri);
  if (cached && cached.status !== "loading") return cached;
  const parsed = parseChannelReference(uri);
  if (!parsed || parsed.kind !== "message") {
    return { status: "error" };
  }
  try {
    const msg = await unwrap<Message>(
      client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}", {
        params: {
          path: {
            channelID: parsed.channelID,
            sessionID: parsed.sessionID,
            messageID: parsed.messageID,
          },
        },
        signal,
      }),
    );
    const entry: MessagePreviewEntry = {
      status: "loaded",
      senderName: msg.senderName?.trim() || msg.senderID?.trim() || undefined,
      content: msg.content?.replace(/\s+/g, " ").trim() || undefined,
      time: msg.time || undefined,
    };
    messagePreviewCache.set(uri, entry);
    return entry;
  } catch {
    return { status: "error" };
  }
}

export type MessageCountProps = {
  uris: readonly string[];
  field?: FieldInfo;
  refs?: WorkspaceRefs;
  variant?: "peek" | "board";
  compact?: boolean;
  singleField?: boolean;
  editable?: boolean;
  onEdit?: (trigger: HTMLElement) => void;
  className?: string;
};

/**
 * Renders a deduplicated single-line count chip for message/session references and fetches
 * speaker and 2-line message previews on demand (max 4 concurrent requests) when opened.
 */
export function MessageCount({
  uris,
  field,
  refs,
  variant = "peek",
  compact = false,
  singleField = false,
  editable = false,
  onEdit,
  className,
}: MessageCountProps) {
  const router = useRouter({ warn: false });
  const evidencePeek = useEvidencePeek();
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const editingTriggeredRef = useRef(false);
  const items = useMemo(() => dedupeMessageReferences(uris), [uris]);
  const [previews, setPreviews] = useState<Record<string, MessagePreviewEntry>>({});

  useEffect(() => {
    if (!open || items.length === 0) return;
    const controller = new AbortController();
    const initial: Record<string, MessagePreviewEntry> = {};
    const queue: string[] = [];

    for (const uri of items) {
      if (isRedactedURI(uri)) continue;
      const parsed = parseChannelReference(uri);
      if (!parsed || parsed.kind !== "message") continue;
      const cached = messagePreviewCache.get(uri);
      if (cached && cached.status !== "loading") {
        initial[uri] = cached;
      } else {
        initial[uri] = { status: "loading" };
        queue.push(uri);
      }
    }
    setPreviews((prev) => ({ ...prev, ...initial }));

    if (queue.length === 0) return () => controller.abort();

    let cursor = 0;
    const worker = async () => {
      while (!controller.signal.aborted && cursor < queue.length) {
        const uri = queue[cursor++];
        const entry = await fetchMessagePreview(uri, controller.signal);
        if (!controller.signal.aborted) {
          setPreviews((prev) => ({ ...prev, [uri]: entry }));
        }
      }
    };

    const workerCount = Math.min(MAX_MESSAGE_PREVIEW_CONCURRENCY, queue.length);
    for (let i = 0; i < workerCount; i++) {
      void worker();
    }

    return () => controller.abort();
  }, [open, items]);

  if (items.length === 0) return null;

  const allRedacted = items.every((uri) => isRedactedURI(uri));
  const isSingleViewMessage = variant === "peek" && singleField && items.length === 1;
  const triggerText =
    variant === "board"
      ? String(items.length)
      : isSingleViewMessage
        ? wt("ViewMessage")
        : formatMessage(wt("MessageCountLabel"), { count: items.length });

  const ariaLabel = field
    ? `${field.name}: ${isSingleViewMessage ? wt("ViewMessage") : formatMessage(wt("MessageCountLabel"), { count: items.length })}`
    : formatMessage(wt("MessageCountLabel"), { count: items.length });

  if (allRedacted && !editable) {
    return (
      <span
        data-message-count={items.length}
        data-message-unavailable="true"
        className={cn(
          "inline-flex items-center gap-1 rounded-control text-xs text-muted-foreground",
          variant === "peek" ? (compact ? "h-7 px-1.5" : "h-8 px-1.5") : "h-5 px-1 text-[11px]",
          className,
        )}
      >
        <Lock className="size-3 shrink-0" aria-hidden />
        <span className="truncate">{wt("ReferenceUnavailable")}</span>
      </span>
    );
  }

  const openEvidenceItem = (uri: string) => {
    setOpen(false);
    if (evidencePeek.available) {
      evidencePeek.openEvidence(uri);
      return;
    }
    const href = workspaceLink(uri);
    if (!href) return;
    if (router) {
      const target = parseRouterTarget(href);
      void router.navigate({ to: target.to as never, search: target.search as never, hash: target.hash });
      return;
    }
    window.location.assign(href);
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          ref={triggerRef}
          type="button"
          data-message-count={items.length}
          data-message-variant={variant}
          aria-label={ariaLabel}
          onClick={(event) => event.stopPropagation()}
          className={cn(
            "inline-flex max-w-full items-center gap-1.5 rounded-control text-left transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
            variant === "peek"
              ? compact
                ? "h-7 px-1.5 text-xs font-medium text-foreground"
                : "h-8 px-1.5 text-xs font-medium text-foreground"
              : "h-5 px-1.5 text-[11px] font-medium text-muted-foreground tabular hover:text-foreground",
            className,
          )}
        >
          <MessageSquare className={cn("shrink-0 text-muted-foreground", variant === "peek" ? "size-3.5" : "size-3")} aria-hidden />
          <span className="truncate whitespace-nowrap tabular">{triggerText}</span>
        </button>
      </PopoverTrigger>
      <PopoverContent
        align={variant === "board" ? "start" : "start"}
        sideOffset={6}
        onClick={(event) => event.stopPropagation()}
        onCloseAutoFocus={(event) => {
          if (editingTriggeredRef.current) {
            editingTriggeredRef.current = false;
            event.preventDefault();
          }
        }}
        className="w-80 p-2"
      >
        <div className="mb-1.5 flex items-center justify-between gap-2 border-b border-border-subtle px-1.5 pb-1.5">
          <div className="flex min-w-0 items-center gap-1.5">
            <span className="truncate text-xs font-medium text-foreground">
              {field?.name ?? wt("EvidencePeekTitle")}
            </span>
            <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
              {formatMessage(wt("MessageCountLabel"), { count: items.length })}
            </span>
          </div>
          {editable && onEdit && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-6 gap-1 px-1.5 text-xs text-muted-foreground hover:text-foreground"
              onClick={() => {
                editingTriggeredRef.current = true;
                setOpen(false);
                if (triggerRef.current) onEdit(triggerRef.current);
              }}
            >
              <Pencil className="size-3" aria-hidden />
              <span>{wt("EditReferences")}</span>
            </Button>
          )}
        </div>
        <div className="max-h-72 space-y-1 overflow-y-auto" role="list" aria-label={field?.name ?? wt("EvidencePeekTitle")}>
          {items.map((uri, index) => {
            const fallbackLabel = formatMessage(wt("MessageFallbackLabel"), { n: index + 1 });
            if (isRedactedURI(uri)) {
              return (
                <div
                  key={uri}
                  role="listitem"
                  data-message-preview-item={uri}
                  className="flex items-center gap-2 rounded-control px-2 py-1.5 text-xs text-muted-foreground"
                >
                  <Lock className="size-3.5 shrink-0" aria-hidden />
                  <span className="truncate">{wt("ReferenceUnavailable")}</span>
                </div>
              );
            }
            const parsed = parseChannelReference(uri);
            const preview = previews[uri];
            const sessionURI = sessionURIFromReference(uri);
            const sessionRef = sessionURI ? refs?.sessions?.[sessionURI] : undefined;
            const headerLabel =
              parsed?.kind === "session"
                ? sessionRef?.name?.trim() || sessionRef?.channelName?.trim() || fallbackLabel
                : preview?.status === "loaded" && preview.senderName
                  ? preview.senderName
                  : fallbackLabel;
            const relativeTime = preview?.time ? formatRelative(preview.time) : "";
            const bodyText =
              preview?.status === "loading"
                ? wt("Loading")
                : preview?.status === "loaded" && preview.content
                  ? preview.content
                  : wt("OpenSourceMessage");

            return (
              <div key={uri} role="listitem">
                <button
                  type="button"
                  data-message-preview-item={uri}
                  onClick={() => openEvidenceItem(uri)}
                  className="flex w-full flex-col gap-0.5 rounded-control px-2 py-1.5 text-left transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate text-xs font-medium text-foreground">{headerLabel}</span>
                    {relativeTime && (
                      <span className="shrink-0 text-[10.5px] text-faint tabular">{relativeTime}</span>
                    )}
                  </div>
                  <p className="line-clamp-2 text-xs leading-[1.45] text-muted-foreground break-words">
                    {bodyText}
                  </p>
                </button>
              </div>
            );
          })}
        </div>
      </PopoverContent>
    </Popover>
  );
}
