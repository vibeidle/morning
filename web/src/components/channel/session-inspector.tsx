import { CloudOff, ExternalLink, FileText, Info, Link2, LocateFixed, Play, Users, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ContactProfile, GroupMemberList, GroupProfile } from "@/components/channel/directory-profiles";
import { CopyButton, TechInfo } from "@/components/common";
import { useConversationLightbox, type LightboxMediaItem } from "@/components/conversation/lightbox-context";
import { kindOfMedia } from "@/components/conversation/media/media-view";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, KeyValue, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { ApiError, client, unwrap, type Channel, type Media, type Message, type Page, type Session } from "@/lib/api";
import type { ChannelTraits } from "@/lib/channels";
import { sessionCwd, sessionTitle } from "@/lib/chat-history";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { durationText, hasValidLinkCard, hostOf, httpURL, payloadOf } from "@/lib/message-payload";
import { sessionPayloadOf } from "@/lib/session-payload";
import { enrichedMediaOf, isNoticeMessage, type EnrichedMedia } from "@/lib/timeline";
import { cn, compareTime, formatBytes, formatRelative, mediaHref, parseTime } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import { useLocale } from "@/locales/runtime";

export type InspectorTab = "info" | "members" | "media" | "files" | "links";

type StreamState = {
  items: Message[];
  oldestRawTime?: string;
  cursor?: string;
  hasMore: boolean;
  source: string;
  loading: boolean;
  error: unknown;
  emptyStreak: number;
  initialized: boolean;
};

const EMPTY_STREAM: StreamState = {
  items: [],
  hasMore: true,
  source: "",
  loading: false,
  error: null,
  emptyStreak: 0,
  initialized: false,
};

const MAX_EMPTY_PAGES = 3;

function extractURLsFromText(text?: string): string[] {
  if (!text) return [];
  const matches = text.match(/https?:\/\/[^\s<>()[\]"']+/gu) ?? [];
  const out: string[] = [];
  for (const raw of matches) {
    const cleaned = raw.replace(/[.,!?;:]+$/u, "");
    const safe = httpURL(cleaned);
    if (safe) out.push(safe);
  }
  return out;
}

function matchesVisualMessage(m: Message): boolean {
  if (isNoticeMessage(m)) return false;
  const media = enrichedMediaOf(m);
  return media.some((entry) => {
    const k = kindOfMedia(entry.media);
    return k === "image" || k === "video";
  });
}

function fileMediaOf(m: Message): EnrichedMedia[] {
  if (isNoticeMessage(m)) return [];
  const media = enrichedMediaOf(m);
  if (m.type === "file") return media;
  return media.filter((entry) => kindOfMedia(entry.media) === "file");
}

function matchesFileMessage(m: Message): boolean {
  return fileMediaOf(m).length > 0;
}

function matchesLinkMessage(m: Message): boolean {
  if (isNoticeMessage(m)) return false;
  const p = payloadOf(m.payload);
  if (hasValidLinkCard(p.link)) return true;
  return extractURLsFromText(m.content).length > 0;
}

function useTypedMessageStream(
  channelID: string,
  sessionID: string,
  queryType: "image" | "video" | "file" | "link",
  enabled: boolean,
  predicate: (m: Message) => boolean,
  options?: { resetEpoch?: number; onSourceSwitch?: () => void },
) {
  const [state, setState] = useState<StreamState>(EMPTY_STREAM);
  const stateRef = useRef(state);
  stateRef.current = state;
  const reqSeqRef = useRef(0);
  const predicateRef = useRef(predicate);
  predicateRef.current = predicate;
  const onSourceSwitchRef = useRef(options?.onSourceSwitch);
  onSourceSwitchRef.current = options?.onSourceSwitch;
  const resetEpoch = options?.resetEpoch ?? 0;

  const reset = useCallback(() => {
    reqSeqRef.current += 1;
    setState(EMPTY_STREAM);
  }, []);

  useEffect(() => {
    reset();
  }, [channelID, sessionID, queryType, resetEpoch, reset]);

  const fetchNext = useCallback(
    async (resetEmptyStreak = false) => {
      const current = stateRef.current;
      if (current.loading) return;
      if (current.initialized && !current.hasMore) return;

      const seq = ++reqSeqRef.current;
      let cursor = current.initialized ? current.cursor : undefined;
      let source = current.source;
      let items = [...current.items];
      let oldestRawTime = current.oldestRawTime;
      let emptyStreak = resetEmptyStreak ? 0 : current.emptyStreak;
      let hasMore = current.hasMore;
      const seenIDs = new Set(items.map((m) => m.id));
      let retriedConflict = false;

      setState((prev) => ({
        ...prev,
        loading: true,
        error: null,
        emptyStreak: resetEmptyStreak ? 0 : prev.emptyStreak,
      }));

      try {
        while (emptyStreak < MAX_EMPTY_PAGES) {
          let result;
          try {
            result = await client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", {
              params: {
                path: { channelID, sessionID },
                query: {
                  type: queryType,
                  limit: 30,
                  ...(cursor ? { before: cursor } : { before: "END" }),
                },
              },
            });
            const page = await unwrap<Page<Message>>(Promise.resolve(result));
            if (reqSeqRef.current !== seq) return;

            const nextSource = result.response.headers.get("X-Morning-Source") === "backup" ? "backup" : "live";
            if (source && nextSource !== source) {
              if (onSourceSwitchRef.current) {
                onSourceSwitchRef.current();
                return;
              }
              source = nextSource;
              items = [];
              oldestRawTime = undefined;
              cursor = undefined;
              emptyStreak = 0;
              hasMore = true;
              seenIDs.clear();
              continue;
            }
            source = nextSource;

            const rawItems = page.items ?? [];
            for (const raw of rawItems) {
              if (raw.time && (!oldestRawTime || compareTime(raw.time, oldestRawTime) < 0)) {
                oldestRawTime = raw.time;
              }
            }

            let added = 0;
            for (const raw of rawItems) {
              if (seenIDs.has(raw.id)) continue;
              if (!predicateRef.current(raw)) continue;
              seenIDs.add(raw.id);
              items.push(raw);
              added += 1;
            }

            hasMore = Boolean(page.pagination?.has_more_before && page.pagination.before_cursor);
            cursor = hasMore ? page.pagination?.before_cursor : undefined;

            if (added > 0 || !hasMore) {
              emptyStreak = added > 0 ? 0 : emptyStreak + 1;
              break;
            }
            emptyStreak += 1;
          } catch (innerErr) {
            if (innerErr instanceof ApiError && innerErr.status === 409 && cursor && !retriedConflict) {
              retriedConflict = true;
              if (onSourceSwitchRef.current) {
                onSourceSwitchRef.current();
                return;
              }
              source = "";
              items = [];
              oldestRawTime = undefined;
              cursor = undefined;
              emptyStreak = 0;
              hasMore = true;
              seenIDs.clear();
              continue;
            }
            throw innerErr;
          }
        }

        if (reqSeqRef.current !== seq) return;
        setState({
          items,
          oldestRawTime,
          cursor,
          hasMore,
          source,
          loading: false,
          error: null,
          emptyStreak,
          initialized: true,
        });
      } catch (err) {
        if (reqSeqRef.current !== seq) return;
        setState((prev) => ({
          ...prev,
          loading: false,
          error: err,
          initialized: true,
        }));
      }
    },
    [channelID, sessionID, queryType],
  );

  useEffect(() => {
    if (enabled && !state.initialized && !state.loading && !state.error) {
      void fetchNext(false);
    }
  }, [enabled, state.initialized, state.loading, state.error, fetchNext]);

  return { state, fetchNext, reset };
}

function MediaTabPanel({
  channelID,
  sessionID,
  loadedItems,
  active,
  onJumpToMessage,
}: {
  channelID: string;
  sessionID: string;
  loadedItems: readonly Message[];
  active: boolean;
  onJumpToMessage: (messageID: string, time?: string) => void;
}) {
  useLocale();
  const lightbox = useConversationLightbox();
  const [mediaResetEpoch, setMediaResetEpoch] = useState(0);
  const triggerMediaReset = useCallback(() => {
    setMediaResetEpoch((n) => n + 1);
  }, []);
  const images = useTypedMessageStream(channelID, sessionID, "image", active, matchesVisualMessage, {
    resetEpoch: mediaResetEpoch,
    onSourceSwitch: triggerMediaReset,
  });
  const videos = useTypedMessageStream(channelID, sessionID, "video", active, matchesVisualMessage, {
    resetEpoch: mediaResetEpoch,
    onSourceSwitch: triggerMediaReset,
  });

  const isBackup = images.state.source === "backup" || videos.state.source === "backup";
  const loadingInitial =
    (!images.state.initialized && images.state.loading) ||
    (!videos.state.initialized && videos.state.loading);
  const error = images.state.error ?? videos.state.error;

  const cutoffMs = useMemo(() => {
    const unfinishedBounds: number[] = [];
    if (images.state.hasMore && images.state.oldestRawTime) {
      const t = parseTime(images.state.oldestRawTime)?.getTime();
      if (t !== undefined) unfinishedBounds.push(t);
    }
    if (videos.state.hasMore && videos.state.oldestRawTime) {
      const t = parseTime(videos.state.oldestRawTime)?.getTime();
      if (t !== undefined) unfinishedBounds.push(t);
    }
    if (unfinishedBounds.length === 0) return undefined;
    return Math.max(...unfinishedBounds);
  }, [images.state.hasMore, images.state.oldestRawTime, videos.state.hasMore, videos.state.oldestRawTime]);

  const visualEntries = useMemo(() => {
    const byMsgID = new Map<string, Message>();
    for (const m of images.state.items) byMsgID.set(m.id, m);
    for (const m of videos.state.items) byMsgID.set(m.id, m);
    for (const m of loadedItems) {
      if (m.type === "mixed" && matchesVisualMessage(m)) {
        byMsgID.set(m.id, m);
      }
    }

    const sorted = [...byMsgID.values()]
      .filter((m) => {
        if (cutoffMs === undefined) return true;
        const t = parseTime(m.time)?.getTime();
        return t === undefined || t >= cutoffMs;
      })
      .sort((a, b) => compareTime(b.time, a.time));

    const out: { key: string; message: Message; media: Media; kind: "image" | "video"; src: string; poster?: string; spoiler?: boolean }[] = [];
    for (const m of sorted) {
      for (const entry of enrichedMediaOf(m)) {
        const k = kindOfMedia(entry.media);
        if (k !== "image" && k !== "video") continue;
        const src = mediaHref(entry.media.url);
        if (!src) continue;
        out.push({
          key: `${m.id}:${entry.media.url}`,
          message: m,
          media: entry.media,
          kind: k,
          src,
          poster: mediaHref(entry.media.thumbnail) ?? mediaHref(entry.hint?.preview),
          spoiler: Boolean(entry.hint?.spoiler),
        });
      }
    }
    return out;
  }, [images.state.items, videos.state.items, loadedItems, cutoffMs]);

  const lightboxItems = useMemo<LightboxMediaItem[]>(
    () =>
      visualEntries.map((item) => ({
        kind: item.kind,
        src: item.src,
        poster: item.poster,
        alt: item.media.name || (item.kind === "video" ? messageText.video : messageText.image),
        name: item.media.name,
        width: item.media.width,
        height: item.media.height,
        spoiler: item.spoiler,
        messageID: item.message.id,
        messageTime: item.message.time,
      })),
    [visualEntries],
  );

  const canLoadMore = images.state.hasMore || videos.state.hasMore;
  const pausedByEmpty =
    (images.state.emptyStreak >= MAX_EMPTY_PAGES && images.state.hasMore) ||
    (videos.state.emptyStreak >= MAX_EMPTY_PAGES && videos.state.hasMore);
  const fetchingMore = images.state.loading || videos.state.loading;

  const loadMore = () => {
    if (images.state.hasMore) void images.fetchNext(true);
    if (videos.state.hasMore) void videos.fetchNext(true);
  };

  if (loadingInitial && visualEntries.length === 0) {
    return (
      <div className="grid grid-cols-3 gap-1">
        {Array.from({ length: 9 }, (_, i) => (
          <Skeleton key={i} className="aspect-square rounded-chip" />
        ))}
      </div>
    );
  }

  if (error && visualEntries.length === 0) {
    return (
      <LoadError
        resource="messages"
        error={error}
        onRetry={() => {
          if (images.state.error) void images.fetchNext(true);
          if (videos.state.error) void videos.fetchNext(true);
        }}
      />
    );
  }

  return (
    <div className="grid gap-3">
      {isBackup && (
        <Badge tone="warning" className="w-fit">
          <CloudOff className="size-3" aria-hidden />
          {conversationText.inspectorBackupBadge}
        </Badge>
      )}

      {visualEntries.length === 0 ? (
        <EmptyState title={conversationText.inspectorEmptyMedia} />
      ) : (
        <div className="grid grid-cols-3 gap-1">
          {visualEntries.map((item, idx) => {
            const thumb = item.kind === "video" ? item.poster : item.src;
            const duration = durationText(item.media.durationMs);
            return (
              <button
                key={item.key}
                type="button"
                aria-label={item.media.name || (item.kind === "video" ? messageText.video : messageText.image)}
                onClick={() => {
                  if (lightbox) {
                    lightbox.openLightbox(lightboxItems, idx, { onJumpToMessage });
                  } else {
                    onJumpToMessage(item.message.id, item.message.time);
                  }
                }}
                className="group relative aspect-square overflow-hidden rounded-chip border bg-muted outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {thumb ? (
                  <img
                    src={thumb}
                    alt=""
                    referrerPolicy="no-referrer"
                    className={cn("size-full object-cover", item.spoiler && "blur-md scale-110")}
                  />
                ) : (
                  <span className="flex size-full items-center justify-center text-muted-foreground">
                    <Play className="size-5" aria-hidden />
                  </span>
                )}
                {item.kind === "video" && (
                  <span className="absolute right-1 bottom-1 inline-flex items-center gap-0.5 rounded-chip bg-media-overlay px-1 py-0.5 text-[10px] font-medium text-media-overlay-foreground tabular">
                    <Play className="size-2.5 fill-current" aria-hidden />
                    {duration && <span>{duration}</span>}
                  </span>
                )}
              </button>
            );
          })}
        </div>
      )}

      {Boolean(error) && visualEntries.length > 0 && (
        <LoadError
          resource="messages"
          error={error}
          onRetry={() => {
            if (images.state.error) void images.fetchNext(true);
            if (videos.state.error) void videos.fetchNext(true);
          }}
        />
      )}

      {canLoadMore && (
        <div className="flex justify-center">
          <Button type="button" variant="outline" size="sm" disabled={fetchingMore} onClick={loadMore}>
            {fetchingMore && <Spinner className="size-3.5" />}
            {pausedByEmpty ? conversationText.inspectorContinueSearching : conversationText.inspectorLoadMore}
          </Button>
        </div>
      )}

      <p className="text-[11px] leading-relaxed text-muted-foreground">{conversationText.inspectorMixedNotice}</p>
    </div>
  );
}

function FilesTabPanel({
  channelID,
  sessionID,
  active,
  onJumpToMessage,
}: {
  channelID: string;
  sessionID: string;
  active: boolean;
  onJumpToMessage: (messageID: string, time?: string) => void;
}) {
  useLocale();
  const stream = useTypedMessageStream(channelID, sessionID, "file", active, matchesFileMessage);

  const entries = useMemo(() => {
    const out: { key: string; message: Message; media: Media; href?: string }[] = [];
    for (const m of stream.state.items) {
      for (const entry of fileMediaOf(m)) {
        out.push({
          key: `${m.id}:${entry.media.url}`,
          message: m,
          media: entry.media,
          href: mediaHref(entry.media.url),
        });
      }
    }
    return out;
  }, [stream.state.items]);

  if (!stream.state.initialized && stream.state.loading) {
    return (
      <div className="grid gap-2">
        <Skeleton className="h-12" />
        <Skeleton className="h-12" />
        <Skeleton className="h-12" />
      </div>
    );
  }

  if (stream.state.error && entries.length === 0) {
    return <LoadError resource="messages" error={stream.state.error} onRetry={() => void stream.fetchNext(true)} />;
  }

  const pausedByEmpty = stream.state.emptyStreak >= MAX_EMPTY_PAGES && stream.state.hasMore;

  return (
    <div className="grid gap-3">
      {stream.state.source === "backup" && (
        <Badge tone="warning" className="w-fit">
          <CloudOff className="size-3" aria-hidden />
          {conversationText.inspectorBackupBadge}
        </Badge>
      )}

      {entries.length === 0 ? (
        <EmptyState title={conversationText.inspectorEmptyFiles} />
      ) : (
        <ul className="divide-y divide-border-subtle">
          {entries.map((entry) => {
            const name = entry.media.name || messageText.attachment;
            const detail = [
              entry.media.size ? formatBytes(entry.media.size) : undefined,
              formatRelative(entry.message.time) || undefined,
            ]
              .filter(Boolean)
              .join(" · ");
            return (
              <li key={entry.key} className="flex items-center gap-2 py-2">
                <span className="flex size-8 shrink-0 items-center justify-center rounded-control bg-muted text-muted-foreground">
                  <FileText className="size-4" aria-hidden />
                </span>
                <div className="min-w-0 flex-1">
                  {entry.href ? (
                    <a
                      href={entry.href}
                      target="_blank"
                      rel="noreferrer noopener"
                      referrerPolicy="no-referrer"
                      className="block truncate text-xs font-medium text-foreground hover:underline"
                    >
                      {name}
                    </a>
                  ) : (
                    <span className="block truncate text-xs font-medium text-muted-foreground">{name}</span>
                  )}
                  <span className="block truncate text-[11px] text-muted-foreground tabular">{detail}</span>
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={conversationText.jumpToMessage}
                  title={conversationText.jumpToMessage}
                  onClick={() => onJumpToMessage(entry.message.id, entry.message.time)}
                >
                  <LocateFixed className="size-3.5" aria-hidden />
                </Button>
              </li>
            );
          })}
        </ul>
      )}

      {Boolean(stream.state.error) && entries.length > 0 && (
        <LoadError resource="messages" error={stream.state.error} onRetry={() => void stream.fetchNext(true)} />
      )}

      {stream.state.hasMore && (
        <div className="flex justify-center">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={stream.state.loading}
            onClick={() => void stream.fetchNext(true)}
          >
            {stream.state.loading && <Spinner className="size-3.5" />}
            {pausedByEmpty ? conversationText.inspectorContinueSearching : conversationText.inspectorLoadMore}
          </Button>
        </div>
      )}
    </div>
  );
}

function LinksTabPanel({
  channelID,
  sessionID,
  active,
  onJumpToMessage,
}: {
  channelID: string;
  sessionID: string;
  active: boolean;
  onJumpToMessage: (messageID: string, time?: string) => void;
}) {
  useLocale();
  const stream = useTypedMessageStream(channelID, sessionID, "link", active, matchesLinkMessage);

  const entries = useMemo(() => {
    const out: { key: string; message: Message; title: string; url?: string; host: string }[] = [];
    for (const m of stream.state.items) {
      const p = payloadOf(m.payload);
      if (hasValidLinkCard(p.link)) {
        out.push({
          key: `${m.id}:card`,
          message: m,
          title: p.link.title || p.link.url || conversationText.linkCard,
          url: p.link.url,
          host: p.link.url ? hostOf(p.link.url) : p.link.source || "",
        });
        continue;
      }
      const urls = extractURLsFromText(m.content);
      for (let i = 0; i < urls.length; i += 1) {
        out.push({
          key: `${m.id}:url:${i}`,
          message: m,
          title: urls[i],
          url: urls[i],
          host: hostOf(urls[i]),
        });
      }
    }
    return out;
  }, [stream.state.items]);

  if (!stream.state.initialized && stream.state.loading) {
    return (
      <div className="grid gap-2">
        <Skeleton className="h-12" />
        <Skeleton className="h-12" />
        <Skeleton className="h-12" />
      </div>
    );
  }

  if (stream.state.error && entries.length === 0) {
    return <LoadError resource="messages" error={stream.state.error} onRetry={() => void stream.fetchNext(true)} />;
  }

  const pausedByEmpty = stream.state.emptyStreak >= MAX_EMPTY_PAGES && stream.state.hasMore;

  return (
    <div className="grid gap-3">
      {stream.state.source === "backup" && (
        <Badge tone="warning" className="w-fit">
          <CloudOff className="size-3" aria-hidden />
          {conversationText.inspectorBackupBadge}
        </Badge>
      )}

      {entries.length === 0 ? (
        <EmptyState title={conversationText.inspectorEmptyLinks} />
      ) : (
        <ul className="divide-y divide-border-subtle">
          {entries.map((entry) => (
            <li key={entry.key} className="flex items-start gap-2 py-2">
              <span className="mt-0.5 flex size-7 shrink-0 items-center justify-center rounded-control bg-muted text-muted-foreground">
                <Link2 className="size-3.5" aria-hidden />
              </span>
              <div className="min-w-0 flex-1">
                {entry.url ? (
                  <a
                    href={entry.url}
                    target="_blank"
                    rel="noreferrer noopener"
                    className="line-clamp-2 text-xs font-medium text-foreground hover:underline wrap-anywhere"
                  >
                    {entry.title}
                  </a>
                ) : (
                  <span className="line-clamp-2 text-xs font-medium text-foreground wrap-anywhere">{entry.title}</span>
                )}
                <span className="block truncate text-[11px] text-muted-foreground">
                  {[entry.host, formatRelative(entry.message.time)].filter(Boolean).join(" · ")}
                </span>
              </div>
              <div className="flex shrink-0 items-center gap-0.5">
                {entry.url && (
                  <a
                    href={entry.url}
                    target="_blank"
                    rel="noreferrer noopener"
                    aria-label={conversationText.openLink}
                    title={conversationText.openLink}
                    className="inline-flex size-6 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground"
                  >
                    <ExternalLink className="size-3" aria-hidden />
                  </a>
                )}
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={conversationText.jumpToMessage}
                  title={conversationText.jumpToMessage}
                  onClick={() => onJumpToMessage(entry.message.id, entry.message.time)}
                >
                  <LocateFixed className="size-3.5" aria-hidden />
                </Button>
              </div>
            </li>
          ))}
        </ul>
      )}

      {Boolean(stream.state.error) && entries.length > 0 && (
        <LoadError resource="messages" error={stream.state.error} onRetry={() => void stream.fetchNext(true)} />
      )}

      {stream.state.hasMore && (
        <div className="flex justify-center">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={stream.state.loading}
            onClick={() => void stream.fetchNext(true)}
          >
            {stream.state.loading && <Spinner className="size-3.5" />}
            {pausedByEmpty ? conversationText.inspectorContinueSearching : conversationText.inspectorLoadMore}
          </Button>
        </div>
      )}
    </div>
  );
}

/**
 * SessionInspector replaces SessionDetailDrawer with a tabbed 320px right panel supporting
 * Info, Members (groups), Media, Files, and Links (docked at >=1240px, overlay below).
 */
function inspectorTabLabel(tab: InspectorTab): string {
  switch (tab) {
    case "info":
      return conversationText.inspectorInfo;
    case "members":
      return conversationText.inspectorMembers;
    case "media":
      return conversationText.inspectorMedia;
    case "files":
      return conversationText.inspectorFiles;
    case "links":
      return conversationText.inspectorLinks;
  }
}

export function SessionInspector({
  channel,
  sessionID,
  session,
  traits,
  isAdmin,
  tab,
  onTabChange,
  loadedItems,
  onClose,
  onFilterSender,
  onJumpToMessage,
}: {
  channel: Channel;
  sessionID: string;
  session?: Session;
  traits: ChannelTraits;
  isAdmin: boolean;
  tab: InspectorTab;
  onTabChange: (tab: InspectorTab) => void;
  loadedItems: readonly Message[];
  onClose: () => void;
  onFilterSender: (contactID: string, displayName: string) => void;
  onJumpToMessage: (messageID: string, time?: string) => void;
}) {
  useLocale();
  const groupID = session?.groupID;
  const contactID = !groupID ? session?.contactID : undefined;
  const localAgent = isLocalAgentChannelType(channel.type);
  const title = session ? sessionTitle(session) : sessionID;
  const cwd = sessionCwd(session);
  const sp = sessionPayloadOf(session?.payload);
  const backup = session?.backup;
  const backupSummary = backup
    ? `${backup.messageCount ?? 0} ${channelsText.messages} · ${backup.historyComplete ? chatText.backupComplete : chatText.backupInProgress}`
    : undefined;

  const tabs: InspectorTab[] = useMemo(() => {
    const base: InspectorTab[] = ["info"];
    if (groupID) base.push("members");
    if (!localAgent) base.push("media", "files", "links");
    return base;
  }, [groupID, localAgent]);

  const activeTab: InspectorTab = tabs.includes(tab) ? tab : "info";

  return (
    <>
      <div aria-hidden onClick={onClose} className="absolute inset-0 z-20 bg-scrim/40 wide:hidden" />
      <aside
        role="dialog"
        aria-label={chatText.sessionDetails}
        className="absolute inset-y-0 right-0 z-30 flex w-80 max-w-full shrink-0 flex-col border-l bg-background shadow-peek wide:static wide:z-auto wide:shadow-none"
      >
        <div className="flex h-11 shrink-0 items-center justify-between gap-2 border-b px-3">
          <div className="flex min-w-0 items-center gap-1.5">
            {activeTab === "members" ? (
              <Users className="size-4 shrink-0 text-muted-foreground" aria-hidden />
            ) : (
              <Info className="size-4 shrink-0 text-muted-foreground" aria-hidden />
            )}
            <h2 className="truncate text-sm font-semibold text-foreground">{chatText.sessionDetails}</h2>
          </div>
          <Button type="button" variant="ghost" size="icon-sm" aria-label={chatText.closeDrawer} onClick={onClose}>
            <X className="size-4" aria-hidden />
          </Button>
        </div>

        {tabs.length > 1 && (
          <div role="tablist" aria-label={chatText.sessionDetails} className="flex shrink-0 items-center gap-0.5 border-b px-2 py-1.5">
            {tabs.map((item) => {
              const selected = item === activeTab;
              return (
                <button
                  key={item}
                  type="button"
                  role="tab"
                  aria-selected={selected}
                  onClick={() => onTabChange(item)}
                  className={cn(
                    "h-7 flex-1 rounded-control px-1.5 text-xs font-medium whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    selected
                      ? "bg-selected text-foreground"
                      : "text-muted-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  {inspectorTabLabel(item)}
                </button>
              );
            })}
          </div>
        )}

        <div className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden p-3">
          {activeTab === "info" && (
            <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
              {groupID ? (
                <GroupProfile
                  channel={channel}
                  groupID={groupID}
                  fallbackName={title}
                  canRefresh={Boolean(channel.online && (traits.hasGroupGet || channel.remote))}
                  isAdmin={isAdmin}
                  dense
                  extraTechItems={[[chatText.sessionId, sessionID]]}
                  onFilterSender={(memberContactID, displayName) => {
                    onFilterSender(memberContactID, displayName);
                    onClose();
                  }}
                />
              ) : contactID ? (
                <ContactProfile
                  channel={channel}
                  contactID={contactID}
                  fallbackName={title}
                  canRefresh={Boolean(channel.online && (traits.hasContactGet || channel.remote))}
                  isAdmin={isAdmin}
                  dense
                  extraTechItems={[[chatText.sessionId, sessionID]]}
                />
              ) : localAgent ? (
                <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
                  <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-1">
                    <h3 className="text-sm font-semibold text-foreground break-words">{title}</h3>
                    <div>
                      <Badge>{channel.type}</Badge>
                    </div>
                  </div>
                  <KeyValue
                    stacked
                    items={[
                      [
                        chatText.workingDirectory,
                        cwd ? (
                          <div className="flex min-w-0 items-center gap-1">
                            <span className="min-w-0 truncate font-mono text-xs" title={cwd}>
                              {cwd}
                            </span>
                            <CopyButton value={cwd} label={chatText.copyWorkingDirectory} className="size-6 shrink-0" />
                          </div>
                        ) : undefined,
                      ],
                      [chatText.lastActivity, session?.lastMessageTime ? formatRelative(session.lastMessageTime) : undefined],
                      [chatText.backupProgress, backupSummary],
                    ]}
                  />
                  <TechInfo stacked items={[[chatText.sessionId, sessionID]]} />
                </div>
              ) : (
                <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
                  <div className="grid gap-1">
                    <h3 className="text-sm font-semibold text-foreground break-words">{title}</h3>
                    {sp.handle && <p className="text-xs text-muted-foreground">{sp.handle}</p>}
                    {sp.description && (
                      <p className="text-xs leading-relaxed text-muted-foreground whitespace-pre-wrap wrap-anywhere">
                        {sp.description}
                      </p>
                    )}
                  </div>
                  {session?.lastMessageTime && (
                    <KeyValue stacked items={[[chatText.lastActivity, formatRelative(session.lastMessageTime)]]} />
                  )}
                  <TechInfo stacked items={[[chatText.sessionId, sessionID]]} />
                </div>
              )}
            </div>
          )}

          {activeTab === "members" && groupID && (
            <GroupMemberList
              channelID={channel.id}
              groupID={groupID}
              dense
              onFilterSender={(memberContactID, displayName) => {
                onFilterSender(memberContactID, displayName);
              }}
            />
          )}

          {activeTab === "media" && (
            <MediaTabPanel
              channelID={channel.id}
              sessionID={sessionID}
              loadedItems={loadedItems}
              active={activeTab === "media"}
              onJumpToMessage={onJumpToMessage}
            />
          )}

          {activeTab === "files" && (
            <FilesTabPanel
              channelID={channel.id}
              sessionID={sessionID}
              active={activeTab === "files"}
              onJumpToMessage={onJumpToMessage}
            />
          )}

          {activeTab === "links" && (
            <LinksTabPanel
              channelID={channel.id}
              sessionID={sessionID}
              active={activeTab === "links"}
              onJumpToMessage={onJumpToMessage}
            />
          )}
        </div>
      </aside>
    </>
  );
}
