import { queryOptions, useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { ArrowDown, ArrowUp, Cable, CloudOff, Copy, Folder, Info, MessagesSquare, Sparkles, Users, X } from "lucide-react";
import { useCallback, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { toast } from "sonner";
import { channelPlatformActions } from "@/components/channel/channel-platform-actions";
import { ChannelPluginHeaderActions, useChannelDraftInserter, useChannelWorkspace } from "@/components/channel/channel-workspace";
import {
  INITIAL_SESSION_FIND_STATE,
  SessionFindBar,
  SessionFindButton,
  type SessionFindState,
} from "@/components/channel/session-find-bar";
import { SessionInspector } from "@/components/channel/session-inspector";
import { ChatTranscript, defaultTranscriptStyle } from "@/components/chat-transcript";
import { SearchInput } from "@/components/common";
import { ComposerBox } from "@/components/composer-box";
import {
  ConversationLightboxContext,
  FloatingPills,
  MediaLightbox,
  MessageRow,
  PinnedBar,
  SelectionBar,
  ThreadDrawer,
  type LightboxMediaItem,
  type OpenLightboxOptions,
} from "@/components/conversation";
import { PageHeader } from "@/components/layout/page";
import { SourceAvatar } from "@/components/source-avatar";
import { SummarizeDialog } from "@/components/summarize-dialog";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Tip } from "@/components/ui/menu";
import { ApiError, client, errorMessage, unwrap, type Channel, type Message, type Session } from "@/lib/api";
import { canWriteChannel, useSession } from "@/lib/auth";
import { channelLabel, channelToolsQuery, deriveChannelTraits, useChannels, useChannelsLive, useChannelsTraits, useReadOnlyChannels } from "@/lib/channels";
import { messagesKey, readSessionPage, resetLatestMessageWindow, sessionCwd, sessionPreview, sessionsKey, sessionTitle, useChatHistory, useLatestMessageWindowReset, useSessionListEvents, type MessagePages } from "@/lib/chat-history";
import { chatLink, type ChatSearchParams } from "@/lib/chat-link";
import { copyTextToClipboard } from "@/lib/clipboard";
import { useChatViewport } from "@/lib/chat-viewport";
import {
  sameSearchParams,
  useConversationSessionState,
  useConversationWindowLifecycle,
  type FlashTarget,
  type PendingRestore,
  type ReturnSpot,
  type RightPanelState,
} from "@/lib/conversation-state";
import { channelOf, useEvents, type CloudEvent } from "@/lib/events";
import { useComposerUploadQueue } from "@/lib/file-upload";
import { patchLive, refreshLive } from "@/lib/live-cache";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import type { Contact, Quote } from "@/lib/message-payload";
import { formatSelectionMarkdown, formatSelectionText } from "@/lib/message-text";
import { retryPage } from "@/lib/query";
import { sessionPayloadOf } from "@/lib/session-payload";
import { buildTimelineRows } from "@/lib/timeline";
import { useTransientFlag } from "@/lib/use-transient-flag";
import { cn, compareTime, formatDateTime, formatRelative } from "@/lib/utils";
import { formatIdentityURI } from "@/lib/workspace";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { shellText } from "@/locales/workspace";

type LightboxHostState = {
  items: LightboxMediaItem[];
  startIndex: number;
  options?: OpenLightboxOptions;
};

/** SessionAvatar uses the session's own avatarURL when supplied, falling back to the synced group or contact avatar. */
function SessionAvatar({ channelID, session, id, size }: { channelID: string; session?: Session; id: string; size: number }) {
  return (
    <SourceAvatar
      channelID={channelID}
      groupID={session?.groupID}
      contactID={session?.groupID ? undefined : session?.contactID}
      avatarURL={session?.avatarURL}
      prefetched={Boolean(session?.avatarURL)}
      name={session?.name || id}
      id={id}
      size={size}
    />
  );
}

type SessionRow = Session & { channel: Channel };

/** Aggregated sessions: the newest page of every external channel, merged by last message time. */
function useAggregatedSessions(channels: Channel[]) {
  const results = useQueries({
    queries: channels.map((c) => queryOptions({
      queryKey: sessionsKey(c.id),
      queryFn: readSessionPage,
      staleTime: 30_000,
      refetchInterval: (query) => query.state.data?.items?.some((session) => session.indexingState === "indexing") ? 3000 : false,
    })),
  });
  const rows = useMemo(() => {
    const out: SessionRow[] = [];
    results.forEach((r, i) => r.data?.items?.forEach((s) => out.push({ ...s, channel: channels[i] })));
    return out.sort((a, b) => compareTime(b.lastMessageTime, a.lastMessageTime) || a.id.localeCompare(b.id));
  }, [results, channels]);
  const errors = results.map((r, i) => (r.error ? { channel: channels[i], error: r.error, retry: r.refetch } : undefined)).filter((e) => e !== undefined);
  return { rows, loading: results.some((r) => r.isPending), errors, truncated: results.some((r) => r.data?.pagination.has_more_after) };
}

function SessionList({ channels, selected, filter }: { channels: Channel[]; filter: string; selected?: { channelID: string; sessionID: string } }) {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [keyword, setKeyword] = useState("");
  const visible = useMemo(() => channels.filter((c) => filter === "all" || c.id === filter), [channels, filter]);
  const { rows, loading, errors, truncated } = useAggregatedSessions(visible);
  const shown = keyword ? rows.filter((r) => sessionTitle(r).includes(keyword) || r.content.includes(keyword)) : rows;
  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="grid gap-2 border-b p-3">
        <SearchInput value={keyword} onChange={setKeyword} placeholder={chatText.filterLoadedSessions} />
        <div className="flex gap-1 overflow-x-auto pb-0.5" role="group" aria-label={chatText.channelFilter}>
          {[{ id: "all", label: chatText.all }, ...channels.map((c) => ({ id: c.id, label: channelLabel(c), online: c.online }))].map((c) => (
            <button
              key={c.id}
              type="button"
              aria-pressed={filter === c.id}
              onClick={() => navigate(c.id === "all" ? { to: "/chat", search: {} } : chatLink({ channelID: c.id }))}
              className={cn(
                "flex h-7 shrink-0 items-center gap-1.5 rounded-full border px-2.5 text-xs transition-colors duration-150",
                filter === c.id ? "border-primary/30 bg-primary/10 text-primary" : "text-muted-foreground hover:bg-accent",
              )}
            >
              {"online" in c && <span className={cn("size-1.5 rounded-full", c.online ? "bg-success" : "bg-muted-foreground/50")} aria-label={c.online ? chatText.online : chatText.offline} />}
              <span className="max-w-28 truncate">{c.label}</span>
            </button>
          ))}
        </div>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">
        {errors.map(({ channel, error, retry }) => (
          <LoadError key={channel.id} resource="sessions" error={error} onRetry={() => retry()}>{channelLabel(channel)}</LoadError>
        ))}
        {loading && !rows.length && (
          <div className="grid gap-3 p-3">
            {Array.from({ length: 6 }, (_, i) => (
              <div key={i} className="flex gap-3">
                <Skeleton className="size-9 rounded-full" />
                <div className="grid flex-1 gap-1.5">
                  <Skeleton className="h-3.5 w-1/2" />
                  <Skeleton className="h-3 w-3/4" />
                </div>
              </div>
            ))}
          </div>
        )}
        {!loading && !shown.length && !errors.length && <EmptyState icon={<MessagesSquare />} title={keyword ? chatText.noMatchingConversations : chatText.noConversationsYet} description={keyword ? undefined : chatText.conversationsAppearWhenAnAccountIsOnline} />}
        <ul>
          {shown.map((s) => {
            const active = selected?.channelID === s.channelID && selected.sessionID === s.id;
            const title = sessionTitle(s);
            return (
              <li key={`${s.channelID}/${s.id}`}>
                <Link
                  {...chatLink({ channelID: s.channelID, sessionID: s.id })}
                  onClick={() => {
                    if (!active) resetLatestMessageWindow(queryClient, s.channelID, s.id);
                  }}
                  aria-current={active ? "page" : undefined}
                  className={cn("flex gap-3 px-3 py-2.5 transition-colors duration-150 hover:bg-accent/60", active && "bg-accent")}
                >
                  <SessionAvatar channelID={s.channelID} session={s} id={s.id} size={36} />
                  <div className="min-w-0 flex-1">
                    <div className="flex items-baseline gap-2">
                      <span className="min-w-0 flex-1 truncate text-sm font-medium">{title}</span>
                      {s.indexingState === "indexing" && <span className="shrink-0 text-xs text-muted-foreground">{chatText.indexing}</span>}
                      <span className="shrink-0 text-[11px] text-muted-foreground tabular">{formatRelative(s.lastMessageTime)}</span>
                    </div>
                    <div className="flex items-center gap-1.5">
                      {s.groupID && <Users className="size-3 shrink-0 text-muted-foreground" aria-label={chatText.groupConversation} />}
                      <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{sessionPreview(s.content, title) || "\u00a0"}</span>
                    </div>
                    {filter === "all" && channels.length > 1 && <div className="mt-0.5 truncate text-[11px] text-muted-foreground/80">{channelLabel(s.channel)}</div>}
                  </div>
                </Link>
              </li>
            );
          })}
        </ul>
        {truncated && <p className="px-3 py-3 text-center text-xs text-muted-foreground">{chatText.onlyTheFirstBatchPer}</p>}
      </div>
    </div>
  );
}

/**
 * upsertMessage replaces a known ID in place. An unseen message is appended only on insertion
 * and only if the newest page is loaded; an older window reaches it by paging down instead.
 */
function upsertMessage(data: MessagePages | undefined, message: Message, insert: boolean): MessagePages | undefined {
  if (!data?.pages.length) return data;
  let found = false;
  const pages = data.pages.map((p) => ({
    ...p,
    items: p.items.map((m) => {
      if (m.id !== message.id) return m;
      found = true;
      return message;
    }),
  }));
  if (!found) {
    if (!insert || data.pages[0].newer) return data;
    const first = pages[0];
    pages[0] = { ...first, items: [...first.items, message].sort((a, b) => compareTime(a.time, b.time)) };
  }
  return { ...data, pages };
}

function removeMessage(data: MessagePages | undefined, id: string): MessagePages | undefined {
  if (!data) return data;
  return { ...data, pages: data.pages.map((p) => ({ ...p, items: p.items.filter((m) => m.id !== id) })) };
}

/**
 * Conversation hosts session-scoped persistent state above ConversationTarget so jumps,
 * filters, and return-stack restores preserve draft, search results, inspector/thread panel,
 * and the single top-level MediaLightbox.
 */
export function Conversation({ channel, sessionID }: { channel: Channel; sessionID: string }) {
  return <ConversationSession key={`${channel.id}/${sessionID}`} channel={channel} sessionID={sessionID} />;
}

function ConversationSession({ channel, sessionID }: { channel: Channel; sessionID: string }) {
  const search = useSearch({ strict: false }) as ChatSearchParams;
  const { message, at, date, start, end, sender, type } = search;
  const workspace = useChannelWorkspace();

  const [text, setText] = useState("");
  const [pendingSends, setPendingSends] = useState(0);
  const composerWritableRef = useRef(false);
  const composerFiles = useComposerUploadQueue(() => composerWritableRef.current, "[data-chat-composer]");
  const [replyTarget, setReplyTarget] = useState<Message>();
  const [senderLabels, setSenderLabels] = useState<Record<string, string>>({});
  const [findState, setFindState] = useState<SessionFindState>(INITIAL_SESSION_FIND_STATE);
  const [lightboxState, setLightboxState] = useState<LightboxHostState | null>(null);
  const lightboxStateRef = useRef<LightboxHostState | null>(null);
  lightboxStateRef.current = lightboxState;

  const sessionState = useConversationSessionState({
    channelID: channel.id,
    sessionID,
    asideOpen: workspace?.asideOpen,
    closeAside: workspace?.closeAside,
  });

  const openLightbox = useCallback(
    (items: LightboxMediaItem[], startIndex = 0, options?: OpenLightboxOptions) => {
      const next = { items, startIndex, options };
      lightboxStateRef.current = next;
      setLightboxState(next);
    },
    [],
  );

  const closeLightbox = useCallback(() => {
    const prev = lightboxStateRef.current;
    lightboxStateRef.current = null;
    setLightboxState(null);
    prev?.options?.onClose?.();
  }, []);

  const lightboxController = useMemo(
    () => ({ openLightbox, closeLightbox }),
    [openLightbox, closeLightbox],
  );

  const conversationKey = `${channel.id}/${sessionID}`;
  const windowKey = `${message ?? ""}/${at ?? ""}/${date ?? ""}/${start ?? ""}/${end ?? ""}/${sender ?? ""}/${type ?? ""}`;
  const handleSendStart = useCallback(() => setPendingSends((count) => count + 1), []);
  const handleSendEnd = useCallback(() => setPendingSends((count) => Math.max(0, count - 1)), []);

  return (
    <ConversationLightboxContext.Provider value={lightboxController}>
      <ConversationTarget
        key={`${conversationKey}/${windowKey}`}
        channel={channel}
        sessionID={sessionID}
        messageID={message}
        at={at}
        date={date}
        start={start}
        end={end}
        senderID={sender}
        type={type}
        text={text}
        setText={setText}
        composerFiles={composerFiles}
        composerWritableRef={composerWritableRef}
        isSending={pendingSends > 0}
        onSendStart={handleSendStart}
        onSendEnd={handleSendEnd}
        replyTarget={replyTarget}
        setReplyTarget={setReplyTarget}
        senderLabels={senderLabels}
        setSenderLabels={setSenderLabels}
        returnStack={sessionState.returnStack}
        pushReturnSpot={sessionState.pushReturnSpot}
        popReturnSpot={sessionState.popReturnSpot}
        clearReturnStack={sessionState.clearReturnStack}
        pendingRestore={sessionState.pendingRestore}
        beginRestore={sessionState.beginRestore}
        clearPendingRestore={sessionState.clearPendingRestore}
        findState={findState}
        setFindState={setFindState}
        activeRightPanel={sessionState.activeRightPanel}
        setRightPanel={sessionState.setRightPanel}
        flashTarget={sessionState.flashTarget}
        triggerFlash={sessionState.triggerFlash}
        queueFlash={sessionState.queueFlash}
        consumePendingFlash={sessionState.consumePendingFlash}
        pinnedIndex={sessionState.pinnedIndex}
        setPinnedIndex={sessionState.setPinnedIndex}
        unreadAnchorID={sessionState.unreadAnchorID}
        unreadComputedRef={sessionState.unreadComputedRef}
        setUnreadAnchorID={sessionState.setUnreadAnchorID}
      />

      {lightboxState && (
        <MediaLightbox
          open
          onOpenChange={(nextOpen) => {
            if (!nextOpen) closeLightbox();
          }}
          items={lightboxState.items}
          startIndex={lightboxState.startIndex}
          onJumpToMessage={lightboxState.options?.onJumpToMessage}
        />
      )}
    </ConversationLightboxContext.Provider>
  );
}

type ConversationProps = {
  channel: Channel;
  sessionID: string;
  messageID?: string;
  at?: string;
  date?: string;
  start?: string;
  end?: string;
  senderID?: string;
  type?: string;
  text: string;
  setText: Dispatch<SetStateAction<string>>;
  composerFiles: ReturnType<typeof useComposerUploadQueue>;
  composerWritableRef: React.MutableRefObject<boolean>;
  isSending: boolean;
  onSendStart: () => void;
  onSendEnd: () => void;
  replyTarget?: Message;
  setReplyTarget: Dispatch<SetStateAction<Message | undefined>>;
  senderLabels: Record<string, string>;
  setSenderLabels: Dispatch<SetStateAction<Record<string, string>>>;
  returnStack: ReturnSpot[];
  pushReturnSpot: (spot: ReturnSpot) => void;
  popReturnSpot: () => ReturnSpot | undefined;
  clearReturnStack: () => void;
  pendingRestore: PendingRestore | null;
  beginRestore: (spot: ReturnSpot) => void;
  clearPendingRestore: () => void;
  findState: SessionFindState;
  setFindState: Dispatch<SetStateAction<SessionFindState>>;
  activeRightPanel: RightPanelState;
  setRightPanel: (updater: RightPanelState | ((prev: RightPanelState) => RightPanelState)) => void;
  flashTarget: FlashTarget | null;
  triggerFlash: (messageID: string, excerpt?: string) => void;
  queueFlash: (messageID: string, excerpt?: string) => void;
  consumePendingFlash: (messageID: string) => string | undefined;
  pinnedIndex: number;
  setPinnedIndex: Dispatch<SetStateAction<number>>;
  unreadAnchorID?: string;
  unreadComputedRef: React.MutableRefObject<boolean>;
  setUnreadAnchorID: Dispatch<SetStateAction<string | undefined>>;
};

function ConversationTarget(props: ConversationProps) {
  const queryClient = useQueryClient();
  const isLatest = !props.messageID && !props.at && !props.date && !props.start && !props.end && !props.senderID && !props.type;
  const ready = useLatestMessageWindowReset(props.channel.id, props.sessionID, isLatest);
  const [attempt, setAttempt] = useState(0);
  const [sourceChanged, setSourceChanged] = useState(false);
  const recovered = useRef(false);
  const restart = useCallback((automatic = false) => {
    if (automatic) setSourceChanged(true);
    if (automatic && recovered.current) return;
    if (automatic) recovered.current = true;
    if (isLatest) {
      queryClient.removeQueries({ queryKey: messagesKey(props.channel.id, props.sessionID), exact: true });
    }
    setAttempt((n) => n + 1);
  }, [isLatest, props.channel.id, props.sessionID, queryClient]);
  if (!ready) return null;
  return <ConversationWindow key={attempt} {...props} attempt={attempt} sourceChanged={sourceChanged} restart={restart} />;
}

/**
 * ConversationWindow renders the v2 IM conversation stream with pinned bar, return-stack
 * navigation, multi-select copy, unified right panel (Inspector / Thread), and Esc arbitration.
 */
function ConversationWindow({
  channel,
  sessionID,
  messageID,
  at,
  date,
  start,
  end,
  senderID,
  type,
  text,
  setText,
  composerFiles,
  composerWritableRef,
  isSending,
  onSendStart,
  onSendEnd,
  replyTarget,
  setReplyTarget,
  senderLabels,
  setSenderLabels,
  returnStack,
  pushReturnSpot,
  popReturnSpot,
  clearReturnStack,
  pendingRestore,
  beginRestore,
  clearPendingRestore,
  findState,
  setFindState,
  activeRightPanel,
  setRightPanel,
  flashTarget,
  triggerFlash,
  queueFlash,
  consumePendingFlash,
  pinnedIndex,
  setPinnedIndex,
  unreadAnchorID,
  unreadComputedRef,
  setUnreadAnchorID,
  attempt,
  sourceChanged,
  restart,
}: ConversationProps & { attempt: number; sourceChanged: boolean; restart: (automatic?: boolean) => void }) {
  const channelID = channel.id;
  const locale = useLocale();
  const colon = locale === "zh-Hans" ? "：" : ": ";
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const { user, isAdmin } = useSession();
  const workspace = useChannelWorkspace();
  const [summarizeOpen, setSummarizeOpen] = useState(false);

  const [selectMode, setSelectMode] = useState(false);
  const [selectedIDs, setSelectedIDs] = useState<Set<string>>(() => new Set());
  const lastSelectedIDRef = useRef<string | undefined>(undefined);

  const localAgent = isLocalAgentChannelType(channel.type);
  const builtinView = channel.uiManifest?.builtinView;
  const transcriptStyle = defaultTranscriptStyle(channel.type, builtinView);

  const [newMessage, setNewMessage] = useState(false);
  const [newMessageCount, setNewMessageCount] = useState(0);
  const [announcement, setAnnouncement] = useState<{ sender?: string; content: string }>();

  const toolsQuery = useQuery({
    ...channelToolsQuery(channelID),
    enabled: !!channel.online,
  });
  const toolsSettled = toolsQuery.isSuccess || toolsQuery.isError;
  const traits = useMemo(
    () => deriveChannelTraits(channel, toolsQuery.data, toolsQuery.isSuccess, toolsSettled),
    [channel, toolsQuery.data, toolsQuery.isSuccess, toolsSettled],
  );

  const history = useChatHistory(channelID, sessionID, messageID, at, attempt, restart, {
    date,
    start,
    end,
    senderID,
    type,
  });
  const { locating, jumpingDate, strictRange, filtered, dateFallback, target, session, messages, items, source, atNewest, failure, sourceConflict, key } = history;
  const isFilteredOrJumped = locating || filtered;
  const sessionPayload = useMemo(() => sessionPayloadOf(session.data?.payload), [session.data?.payload]);

  const prevAlbumKeysRef = useRef<Map<string, string>>(new Map());
  const timelineResult = useMemo(() => {
    if (transcriptStyle !== "im") return undefined;
    const res = buildTimelineRows(items, {
      unreadBeforeMessageID: unreadAnchorID,
      prevAlbumKeyByMessageID: prevAlbumKeysRef.current,
    });
    prevAlbumKeysRef.current = res.albumKeyByMessageID;
    return res;
  }, [transcriptStyle, items, unreadAnchorID]);

  const resolveRowID = useCallback(
    (id: string) => timelineResult?.rowKeyByMessageID.get(id) ?? id,
    [timelineResult],
  );

  const currentSearchParams = useMemo<ChatSearchParams>(
    () => ({ message: messageID, at, date, start, end, sender: senderID, type }),
    [messageID, at, date, start, end, senderID, type],
  );

  const senderOptions = useMemo(() => {
    const map = new Map<string, string>();
    for (const [id, label] of Object.entries(senderLabels)) map.set(id, label);
    for (const item of items) {
      if (item.senderID && !map.has(item.senderID)) {
        map.set(item.senderID, item.senderName || item.senderID);
      }
    }
    return [...map.entries()].map(([id, label]) => ({ id, label }));
  }, [items, senderLabels]);

  const notice = target.data?.notice;
  const noticeText = notice === "near-time" ? chatText.openedMessagesNearThatTime
    : notice === "no-time" ? chatText.theOriginalMessageTimeIs
    : notice === "original-unavailable" ? formatMessage(chatText.originalUnavailable, { fallback: target.data?.time ? chatText.showingMessagesNearThatTime : chatText.openedTheLatestMessages })
    : undefined;
  const retryMessages = () => target.error || sourceConflict ? restart() : retryPage(messages, locating ? restart : messages.refetch);

  const restoreTarget = useMemo(() => {
    if (!pendingRestore) return null;
    const onSpotWindow = sameSearchParams(pendingRestore.spot.searchParams, currentSearchParams);
    const onFallbackLocate = locating && messageID === pendingRestore.spot.messageID;
    if (!onSpotWindow && !onFallbackLocate) return null;
    return {
      messageID: pendingRestore.spot.messageID,
      offsetTopPx: pendingRestore.spot.offsetTopPx,
      seq: pendingRestore.seq,
    };
  }, [pendingRestore, currentSearchParams, locating, messageID]);

  const handleRestoreApplied = useCallback(() => {
    clearPendingRestore();
  }, [clearPendingRestore]);

  const {
    scroller,
    content,
    topSentinel,
    bottomSentinel,
    located,
    detached,
    scrollEvents,
    followLatest,
    scanExhausted,
    continueScan,
    captureSpot,
    scrollToMessage,
  } = useChatViewport(history, messageID, {
    resolveRowID,
    restoreTarget,
    onRestoreApplied: handleRestoreApplied,
    onUserScroll: clearPendingRestore,
  });

  const atNewestRef = useRef(atNewest);
  atNewestRef.current = atNewest;
  const detachedRef = useRef(detached);
  detachedRef.current = detached;

  const handleClearNewMessages = useCallback(() => {
    setNewMessage(false);
    setNewMessageCount(0);
  }, []);

  const handleFallbackLocate = useCallback(
    (targetID: string, targetTime?: string) => {
      void navigate({
        ...chatLink({ channelID, sessionID, messageID: targetID, at: targetTime }),
        replace: true,
      });
    },
    [navigate, channelID, sessionID],
  );

  const handleClearReply = useCallback(() => setReplyTarget(undefined), [setReplyTarget]);
  const handleCloseFind = useCallback(() => setFindState((prev) => ({ ...prev, open: false })), [setFindState]);
  const handleCloseRightPanel = useCallback(() => setRightPanel({ kind: "none" }), [setRightPanel]);

  useConversationWindowLifecycle({
    items,
    messagesSuccess: messages.isSuccess,
    messagesFetching: messages.isFetching,
    hasPreviousPage: Boolean(messages.hasPreviousPage),
    atNewest,
    detached,
    isFilteredOrJumped,
    onClearNewMessages: handleClearNewMessages,
    filtered,
    sessionLoaded: Boolean(session.data),
    sessionFetching: session.isFetching,
    sessionPayload,
    unreadComputedRef,
    setUnreadAnchorID,
    pendingRestore,
    currentSearchParams,
    locating,
    located,
    messageID,
    failure,
    scanExhausted,
    onFallbackLocate: handleFallbackLocate,
    clearPendingRestore,
    flashTarget,
    triggerFlash,
    consumePendingFlash,
    selectMode,
    setSelectMode,
    setSelectedIDs,
    hasReplyTarget: Boolean(replyTarget),
    clearReplyTarget: handleClearReply,
    findOpen: findState.open,
    closeFind: handleCloseFind,
    rightPanelOpen: activeRightPanel.kind !== "none",
    closeRightPanel: handleCloseRightPanel,
  });

  const updateSearch = useCallback((patch: Partial<ChatSearchParams>) => {
    const next: ChatSearchParams = {
      message: messageID,
      at,
      date,
      start,
      end,
      sender: senderID,
      type,
      ...patch,
    };
    void navigate({
      to: "/chat/$channelID/$sessionID",
      params: { channelID, sessionID },
      search: next,
      replace: true,
    });
  }, [navigate, channelID, sessionID, messageID, at, date, start, end, senderID, type]);

  const jumpToTarget = useCallback(
    (opts: {
      messageID: string;
      time?: string;
      excerpt?: string;
      pushReturn?: boolean;
      targetSessionID?: string;
      forceNavigate?: boolean;
    }) => {
      clearPendingRestore();
      if (opts.targetSessionID && opts.targetSessionID !== sessionID) {
        clearReturnStack();
        void navigate({
          ...chatLink({
            channelID,
            sessionID: opts.targetSessionID,
            messageID: opts.messageID,
            at: opts.time,
          }),
        });
        return;
      }

      if (opts.pushReturn) {
        const spot = captureSpot();
        if (spot) {
          const spotMsg = items.find((m) => m.id === spot.messageID);
          pushReturnSpot({
            messageID: spot.messageID,
            time: spotMsg?.time,
            offsetTopPx: spot.offsetTopPx,
            searchParams: currentSearchParams,
          });
        }
      }

      const loaded = !opts.forceNavigate && items.some((m) => m.id === opts.messageID);
      if (loaded && scrollToMessage(opts.messageID)) {
        triggerFlash(opts.messageID, opts.excerpt);
        return;
      }

      queueFlash(opts.messageID, opts.excerpt);
      void navigate({
        ...chatLink({ channelID, sessionID, messageID: opts.messageID, at: opts.time }),
        replace: true,
      });
    },
    [
      clearPendingRestore,
      clearReturnStack,
      sessionID,
      channelID,
      navigate,
      captureSpot,
      items,
      pushReturnSpot,
      currentSearchParams,
      scrollToMessage,
      triggerFlash,
      queueFlash,
    ],
  );

  const handleReturnToSpot = useCallback(() => {
    const spot = popReturnSpot();
    if (!spot) return;
    beginRestore(spot);
    if (!sameSearchParams(spot.searchParams, currentSearchParams)) {
      void navigate({
        to: "/chat/$channelID/$sessionID",
        params: { channelID, sessionID },
        search: spot.searchParams,
        replace: true,
      });
    }
  }, [popReturnSpot, beginRestore, currentSearchParams, navigate, channelID, sessionID]);

  /** jumpToLatest clears all jump/filter windows and returns to the live tail. */
  const jumpToLatest = () => {
    setNewMessage(false);
    setNewMessageCount(0);
    clearReturnStack();
    clearPendingRestore();
    if (isFilteredOrJumped) {
      setFindState((prev) => (prev.open ? { ...prev, open: false } : prev));
      void queryClient.resetQueries({ queryKey: messagesKey(channelID, sessionID), exact: true });
      void navigate({ ...chatLink({ channelID, sessionID }), replace: true });
      return;
    }
    followLatest();
    if (!atNewestRef.current) void queryClient.resetQueries({ queryKey: messagesKey(channelID, sessionID) });
  };

  useEvents(
    useCallback(
      (event: CloudEvent) => {
        if (channelOf(event) !== channelID || !event.type.startsWith("message.")) return;
        const data = event.data as Partial<Message> | undefined;
        if (!data || data.sessionID !== sessionID || !data.id) return;
        patchLive<MessagePages>(queryClient, { queryKey: ["messages", channelID, sessionID] }, (d) => {
          if (event.type === "message.removed") return removeMessage(d, data.id!);
          return upsertMessage(d, { ...(data as Message), channelID }, false);
        });
        if (event.type === "message.created") {
          if (isFilteredOrJumped || !atNewestRef.current) {
            setNewMessage(true);
            setNewMessageCount((n) => n + 1);
          } else if (source !== "backup") {
            patchLive<MessagePages>(queryClient, { queryKey: messagesKey(channelID, sessionID), exact: true }, (d) => upsertMessage(d, { ...(data as Message), channelID }, true));
            if (detachedRef.current && !data.isSelf) {
              setNewMessage(true);
              setNewMessageCount((n) => n + 1);
            }
            if (atNewestRef.current && !data.isSelf) setAnnouncement({ sender: data.senderName || data.senderID, content: data.content ?? "" });
          }
        }
      },
      [channelID, sessionID, queryClient, isFilteredOrJumped, source],
    ),
    () => refreshLive(queryClient, { queryKey: key, exact: true }),
  );

  const send = useMutation({
    mutationFn: ({ content: bodyText, media: attachments, anchorMessageID }: { content: string; media: Message["media"]; attachmentIDs: string[]; anchorMessageID?: string }) =>
      unwrap(client.POST("/api/v1/channels/{channelID}/messages", {
        params: { path: { channelID } },
        body: {
          sessionID,
          ...(anchorMessageID ? { anchorMessageID } : {}),
          contents: [{ type: "text", content: bodyText, ...(attachments?.length ? { media: attachments } : {}) }],
        },
      })),
    onMutate: () => {
      onSendStart();
    },
    onSuccess: (_data, variables) => {
      setText("");
      composerFiles.removeMany(variables.attachmentIDs);
      setReplyTarget(undefined);
      jumpToLatest();
      if (!isFilteredOrJumped && atNewestRef.current) void queryClient.invalidateQueries({ queryKey: messagesKey(channelID, sessionID) });
      void queryClient.invalidateQueries({ queryKey: ["sessions", channelID] });
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        toast.error(liveCopy(() => chatText.thisAccountIsSendingAnother));
        return;
      }
      const message = errorMessage(error);
      if (error instanceof ApiError && error.status === 403) {
        toast.error(error.code === "plugin.denied" ? error.message : message);
        return;
      }
      toast.error(liveCopy(() => formatMessage(chatText.failedToSend, { error: message })), { description: liveCopy(() => chatText.theOutcomeMayBeUnknown) });
    },
    onSettled: () => {
      onSendEnd();
    },
  });

  const readOnlyChannels = useReadOnlyChannels([channel]);
  const readOnly = localAgent || readOnlyChannels.has(channel.id) || Boolean(sessionPayload.readOnlyReason);
  const sending = send.isPending || isSending;
  const writable = !!channel?.online && !readOnly && !sending;
  composerWritableRef.current = writable;

  const [draftFilled, pulseDraftFilled] = useTransientFlag(900);

  const handleInsertDraft = useMemo(
    () =>
      readOnly
        ? null
        : (draft: string): boolean => {
            setText((prev) => (prev ? `${prev}${prev.endsWith("\n") ? "" : "\n"}${draft}` : draft));
            pulseDraftFilled();
            toast.success(pt("DraftInsertedToast"));
            return true;
          },
    [pulseDraftFilled, readOnly, setText],
  );
  useChannelDraftInserter(workspace, handleInsertDraft);
  const canSend = writable && !composerFiles.attaching && !composerFiles.hasError && (!!text.trim() || composerFiles.readyMedia.length > 0);
  const submit = () => {
    if (!canSend || composerFiles.locked()) return;
    const submittedItems = composerFiles.items.filter((item) => item.status === "ready" && item.media);
    send.mutate({
      content: text.trim(),
      media: submittedItems.map((item) => item.media!),
      attachmentIDs: submittedItems.map((item) => item.localID),
      anchorMessageID: replyTarget?.id,
    });
  };

  const handleToggleSelect = useCallback(
    (targetID: string, shiftKey: boolean, orderedSelectableIDs: string[]) => {
      const rowOf = (id: string) =>
        timelineResult?.rows.find((r) => r.primary.id === id || r.messages.some((m) => m.id === id));
      const idsOfRow = (id: string): string[] => {
        const row = rowOf(id);
        return row ? row.messages.map((m) => m.id) : [id];
      };
      setSelectedIDs((prev) => {
        const next = new Set(prev);
        if (shiftKey && lastSelectedIDRef.current) {
          const lastPrimary = rowOf(lastSelectedIDRef.current)?.primary.id ?? lastSelectedIDRef.current;
          const currPrimary = rowOf(targetID)?.primary.id ?? targetID;
          const a = orderedSelectableIDs.indexOf(lastPrimary);
          const b = orderedSelectableIDs.indexOf(currPrimary);
          if (a >= 0 && b >= 0) {
            const [lo, hi] = a < b ? [a, b] : [b, a];
            for (let i = lo; i <= hi; i += 1) {
              for (const memberID of idsOfRow(orderedSelectableIDs[i])) {
                next.add(memberID);
              }
            }
            lastSelectedIDRef.current = currPrimary;
            return next;
          }
        }
        const rowIDs = idsOfRow(targetID);
        const alreadySelected = rowIDs.some((id) => next.has(id));
        if (alreadySelected) {
          for (const id of rowIDs) next.delete(id);
        } else {
          for (const id of rowIDs) next.add(id);
        }
        lastSelectedIDRef.current = rowOf(targetID)?.primary.id ?? targetID;
        return next;
      });
    },
    [timelineResult],
  );

  const handleEnterSelectMode = useCallback(
    (m: Message) => {
      const row = timelineResult?.rows.find((r) => r.messages.some((item) => item.id === m.id));
      const initialIDs = row ? row.messages.map((item) => item.id) : [m.id];
      setSelectMode(true);
      setSelectedIDs(new Set(initialIDs));
      lastSelectedIDRef.current = row?.primary.id ?? m.id;
    },
    [timelineResult],
  );

  const selectedRows = useMemo(() => {
    if (!timelineResult) return [];
    return timelineResult.rows.filter(
      (r) => r.kind !== "notice" && r.messages.some((m) => selectedIDs.has(m.id)),
    );
  }, [timelineResult, selectedIDs]);

  const selectedMessages = useMemo(
    () => selectedRows.flatMap((r) => r.messages),
    [selectedRows],
  );

  const handleCopySelected = useCallback(
    (markdownMode: boolean) => {
      if (selectedMessages.length === 0) return;
      const formatted = markdownMode
        ? formatSelectionMarkdown(selectedMessages, (t) => formatDateTime(t))
        : formatSelectionText(selectedMessages, (t) => formatDateTime(t));
      void copyTextToClipboard(formatted)
        .then(() => {
          toast.success(conversationText.copied);
          setSelectMode(false);
          setSelectedIDs(new Set());
        })
        .catch(() => {
          toast.error(liveCopy(() => shared.copyFailed));
        });
    },
    [selectedMessages],
  );

  const handleJumpToQuote = useCallback(
    (quote: Quote) => {
      if (!quote.messageID) return;
      jumpToTarget({
        messageID: quote.messageID,
        time: quote.time,
        excerpt: quote.excerpt ? quote.content : undefined,
        pushReturn: true,
        targetSessionID: quote.sessionID,
      });
    },
    [jumpToTarget],
  );

  const handleFilterSender = useCallback(
    (contactID: string, displayName: string) => {
      setSenderLabels((prev) => ({ ...prev, [contactID]: displayName }));
      updateSearch({ sender: contactID, message: undefined, at: undefined });
    },
    [setSenderLabels, updateSearch],
  );

  const handleViewInDirectory = useCallback(
    (contactID: string) => {
      const uri = formatIdentityURI(channelID, "contact", contactID);
      void navigate({ to: "/entities", search: { uri, scope: "all", tab: "overview" } });
    },
    [channelID, navigate],
  );

  const handleSelectContact = useCallback(
    (contact: Contact) => {
      if (!contact.contactID) return;
      handleViewInDirectory(contact.contactID);
    },
    [handleViewInDirectory],
  );

  const handleJumpToMessage = useCallback(
    (targetID: string, targetTime?: string) => {
      jumpToTarget({ messageID: targetID, time: targetTime, pushReturn: true });
    },
    [jumpToTarget],
  );

  const handleOpenThread = useCallback(
    (anchorMsg: Message) => {
      setRightPanel({ kind: "thread", message: anchorMsg });
    },
    [setRightPanel],
  );

  const handleOpenComments = useCallback(
    (targetSessionID: string, targetMessageID?: string) => {
      void navigate({
        ...chatLink({ channelID, sessionID: targetSessionID, messageID: targetMessageID }),
      });
    },
    [channelID, navigate],
  );

  const handleViewEvents = useCallback(
    (targetMessage: Message) => {
      void navigate({
        to: "/events",
        search: { view: "any", channelID, messageID: targetMessage.id },
      });
    },
    [channelID, navigate],
  );

  const messagePluginActions = useMemo(
    () =>
      isAdmin && workspace?.messageMenuActions.length
        ? workspace.messageMenuActions.map((item) => ({
            key: item.key,
            title: item.title,
            icon: item.action.icon,
          }))
        : undefined,
    [isAdmin, workspace?.messageMenuActions],
  );

  const handleInvokePluginAction = useCallback(
    (actionKey: string, targetMessage: Message) => {
      const matched = workspace?.messageMenuActions.find((item) => item.key === actionKey);
      if (matched) {
        workspace?.invokePluginAction(matched, {
          channelID,
          sessionID,
          messageID: targetMessage.id,
        });
      }
    },
    [workspace, channelID, sessionID],
  );

  const headingTitle = session.data ? sessionTitle(session.data) : chatText.chatConversations;
  const memberSubtitle =
    sessionPayload.memberCount !== undefined
      ? sessionPayload.onlineCount !== undefined
        ? formatMessage(conversationText.memberOnlineSummary, {
            count: sessionPayload.memberCount,
            online: sessionPayload.onlineCount,
          })
        : formatMessage(conversationText.memberCountSummary, { count: sessionPayload.memberCount })
      : undefined;
  const cwd = sessionCwd(session.data);
  const showFloatingLatest = (isFilteredOrJumped || detached) && (items.length > 0 || isFilteredOrJumped);
  const inspectorOpen = activeRightPanel.kind === "inspector";

  const headerControls = (
    <div className="flex shrink-0 items-center gap-1">
      {memberSubtitle && (
        <span className="mr-1 hidden text-xs text-muted-foreground tabular wide:inline">
          {memberSubtitle}
        </span>
      )}
      {isAdmin && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => setSummarizeOpen(true)}
          className="app-no-drag h-7 gap-1.5 px-2.5 text-xs"
        >
          <Sparkles className="size-3.5" aria-hidden />
          {channelsText.analyzeSummarize}
        </Button>
      )}
      <SessionFindButton
        open={findState.open}
        onToggle={() => setFindState((prev) => ({ ...prev, open: !prev.open }))}
      />
      <Button
        type="button"
        variant={inspectorOpen ? "secondary" : "ghost"}
        size="icon-sm"
        aria-label={chatText.sessionDetails}
        title={chatText.sessionDetails}
        aria-pressed={inspectorOpen}
        onClick={() =>
          setRightPanel((prev) =>
            prev.kind === "inspector" ? { kind: "none" } : { kind: "inspector", tab: "info" },
          )
        }
        className="app-no-drag"
      >
        <Info className="size-4" aria-hidden />
      </Button>
    </div>
  );

  return (
    <div className="relative flex h-full min-h-0 flex-col">
      <div className="sr-only" aria-live="polite" aria-atomic="true">
        {announcement && `${announcement.sender || chatText.newMessage}${colon}${announcement.content}`}
      </div>
      <PageHeader
        title={headingTitle}
        crumbs={[{ label: channelLabel(channel, shellText("ShellChannels")), link: { to: "/channels/$channelID", params: { channelID } } }]}
        status={
          <div className="flex shrink-0 items-center gap-1">
            {source === "backup" && (
              <Tip content={chatText.channelOfflineTheBackupMayBeIncomplete}>
                <Badge tone="warning"><CloudOff /> {chatText.backup}</Badge>
              </Tip>
            )}
            {headerControls}
            <ChannelPluginHeaderActions />
          </div>
        }
        more={channelPlatformActions(channelID, undefined, { isAdmin })}
      />

      <div className="relative flex min-h-0 flex-1 overflow-hidden">
        <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
          <SessionFindBar
            channel={channel}
            sessionID={sessionID}
            tools={toolsQuery.data?.items}
            source={source}
            localAgent={localAgent}
            open={findState.open}
            findState={findState}
            onFindStateChange={setFindState}
            senderID={senderID}
            senders={senderOptions}
            type={type}
            date={date}
            start={start}
            end={end}
            onChangeSender={(next) => updateSearch({ sender: next, message: undefined, at: undefined })}
            onChangeType={(next) => updateSearch({ type: next, message: undefined, at: undefined })}
            onJumpDate={(nextDate) => updateSearch({ date: nextDate, start: undefined, end: undefined, message: undefined, at: undefined })}
            onSelectDateRange={(nextStart, nextEnd) => updateSearch({ date: undefined, start: nextStart, end: nextEnd, message: undefined, at: undefined })}
            onClearDate={() => updateSearch({ date: undefined, start: undefined, end: undefined })}
            onClearAllFilters={() => updateSearch({ sender: undefined, type: undefined, date: undefined, start: undefined, end: undefined })}
            onSelectHit={(hit) => {
              if (hit.id) {
                jumpToTarget({
                  messageID: hit.id,
                  time: hit.time,
                  pushReturn: true,
                  targetSessionID: hit.sessionID || sessionID,
                  forceNavigate: localAgent,
                });
              }
            }}
            onStepHit={(hit) => {
              if (hit.id) {
                jumpToTarget({
                  messageID: hit.id,
                  time: hit.time,
                  pushReturn: false,
                  targetSessionID: hit.sessionID || sessionID,
                  forceNavigate: localAgent,
                });
              }
            }}
            onClose={() => setFindState((prev) => ({ ...prev, open: false }))}
          />

          {!localAgent && sessionPayload.pinnedMessages && sessionPayload.pinnedMessages.length > 0 && (
            <PinnedBar
              pins={sessionPayload.pinnedMessages}
              index={pinnedIndex}
              onIndexChange={setPinnedIndex}
              onJumpToPinned={(pin) =>
                jumpToTarget({
                  messageID: pin.messageID,
                  time: pin.time,
                  pushReturn: false,
                })
              }
            />
          )}

          {session.isError && <p className="px-3 py-2 text-xs text-muted-foreground">{chatText.conversationDetailsUnavailable} {sessionID}</p>}
          {locating && (
            <div className="flex flex-wrap items-center gap-2 border-b px-3 py-2 text-xs" role="status">
              <span className="min-w-0 flex-1">{sourceChanged && !located ? chatText.messageSourceChangedLocateTheMessageAgain : newMessage ? chatText.newMessages : located && target.data?.message ? chatText.originalMessageContext : located ? chatText.nearbyMessages : chatText.locatingMessage}</span>
              <Button variant="outline" size="sm" aria-label={chatText.backToLatestMessage} onClick={jumpToLatest}>{chatText.backToLatest} <ArrowDown /></Button>
            </div>
          )}
          {jumpingDate && dateFallback && date && (
            <div className="flex flex-wrap items-center gap-2 border-b bg-muted/40 px-3 py-1.5 text-xs text-muted-foreground" role="status">
              <span className="min-w-0 flex-1">{formatMessage(chatText.noMessagesOnDateShowingEarlier, { date })}</span>
            </div>
          )}

          <div className="relative min-h-0 flex-1">
            <div
              ref={scroller}
              className="h-full overflow-y-auto pb-6 [overflow-anchor:none] outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-ring/40"
              {...scrollEvents}
              tabIndex={0}
              aria-label={chatText.chatMessages}
              aria-busy={messages.isFetching || (locating && target.isPending)}
            >
              {noticeText && <p className="px-4 py-3 text-xs text-muted-foreground docked:px-6">{noticeText}</p>}
              {locating && target.isPending && <div className="flex justify-center p-4"><Spinner /></div>}
              {failure && !(sourceConflict || failure instanceof ApiError && [403, 503].includes(failure.status)) ? (
                <div className="px-4 docked:px-6">
                  <LoadError resource="messages" error={failure} onRetry={retryMessages}>{[channelID, sessionID, messageID].filter(Boolean).join(" / ")}</LoadError>
                </div>
              ) : failure && (
                <div className="grid gap-2 px-4 py-3 docked:px-6">
                  <p className="text-sm">{sourceConflict ? chatText.messageSourceChangedLocateTheMessageAgain : failure instanceof ApiError && failure.status === 403 ? chatText.youCannotViewThisConversation : chatText.theSourceIsTemporarilyUnavailable}</p>
                  <p className="break-all text-xs text-muted-foreground">{channelID} / {sessionID}{messageID && ` / ${messageID}`}</p>
                  <Button variant="outline" size="sm" className="justify-self-start" onClick={retryMessages}>{chatText.retry}</Button>
                </div>
              )}
              {locating && target.data?.message && !located && !messages.isFetching && (scanExhausted || !messages.hasPreviousPage) && (
                <div className="mx-4 my-3 rounded-card border p-3 docked:mx-6" aria-label={chatText.originalMessagePreview}>
                  {target.data.time && <p className="mb-1 text-xs text-muted-foreground">{chatText.thisMessageWasNotFound}</p>}
                  <MessageRow message={target.data.message} readOnly />
                  {messages.hasPreviousPage && <Button variant="outline" size="sm" onClick={continueScan}>{chatText.continueLocating}</Button>}
                </div>
              )}
              <div ref={topSentinel} aria-hidden />
              {messages.hasNextPage && (
                <div className="flex h-10 items-center justify-center text-xs text-muted-foreground">
                  {messages.isFetchingNextPage ? <Spinner /> : messages.isFetchNextPageError ? (
                    <Button variant="ghost" size="sm" onClick={() => void messages.fetchNextPage()}>
                      <ArrowUp /> {chatText.reloadEarlierMessages}
                    </Button>
                  ) : (
                    chatText.scrollUpToLoadEarlierMessages
                  )}
                </div>
              )}
              {!messages.hasNextPage && messages.isSuccess && items.length > 0 && !locating && !strictRange && <p className="py-3 text-center text-xs text-muted-foreground">{chatText.noEarlierMessages}</p>}
              {messages.isPending && (!locating || !!target.data?.time || !!target.data?.latest) && (
                <div className="flex h-full items-center justify-center text-muted-foreground">
                  <Spinner />
                </div>
              )}
              {messages.isSuccess && !items.length && <EmptyState title={chatText.noMessagesYet} />}
              <div ref={content} className={cn(transcriptStyle === "agent" && "px-3 md:px-5 [&>div]:py-2")}>
                <ChatTranscript
                  channelID={channelID}
                  channelType={channel.type}
                  builtinView={builtinView}
                  items={items}
                  timelineRows={timelineResult?.rows}
                  groupID={session.data?.groupID}
                  locating={locating}
                  messageID={messageID}
                  highlightID={flashTarget?.messageID}
                  highlightExcerpt={flashTarget?.excerpt}
                  unreadBeforeMessageID={unreadAnchorID}
                  selectMode={selectMode}
                  selectedIDs={selectedIDs}
                  onToggleSelect={handleToggleSelect}
                  onEnterSelectMode={!localAgent ? handleEnterSelectMode : undefined}
                  onReply={writable && !localAgent ? setReplyTarget : undefined}
                  onJumpToQuote={handleJumpToQuote}
                  onJumpToMessage={handleJumpToMessage}
                  onFilterBySender={!localAgent ? handleFilterSender : undefined}
                  onViewInDirectory={!localAgent ? handleViewInDirectory : undefined}
                  onSelectContact={!localAgent ? handleSelectContact : undefined}
                  onMentionClick={!localAgent ? handleViewInDirectory : undefined}
                  onOpenThread={!localAgent ? handleOpenThread : undefined}
                  onOpenComments={handleOpenComments}
                  onViewEvents={isAdmin && !localAgent ? handleViewEvents : undefined}
                  pluginActions={messagePluginActions}
                  onInvokePluginAction={messagePluginActions ? handleInvokePluginAction : undefined}
                />
              </div>
              {messages.hasPreviousPage && (
                <div className="flex h-10 items-center justify-center text-xs text-muted-foreground">
                  {messages.isFetchingPreviousPage ? <Spinner /> : messages.isFetchPreviousPageError ? (
                    <Button variant="ghost" size="sm" onClick={() => void messages.fetchPreviousPage()}>
                      <ArrowDown /> {chatText.reloadNewerMessages}
                    </Button>
                  ) : (
                    chatText.scrollDownToLoadNewerMessages
                  )}
                </div>
              )}
              <div ref={bottomSentinel} aria-hidden />
            </div>

            <FloatingPills
              canReturn={returnStack.length > 0}
              showBackToLatest={showFloatingLatest && !locating}
              unreadCount={newMessageCount}
              hasNewMessages={newMessage}
              onReturn={handleReturnToSpot}
              onBackToLatest={jumpToLatest}
            />
          </div>

          {selectMode ? (
            <SelectionBar
              count={selectedRows.length}
              onCopyText={() => handleCopySelected(false)}
              onCopyMarkdown={() => handleCopySelected(true)}
              onCancel={() => {
                setSelectMode(false);
                setSelectedIDs(new Set());
              }}
            />
          ) : localAgent ? (
            <div className="flex h-8 shrink-0 items-center justify-between gap-2 border-t bg-muted/30 px-4 text-xs text-muted-foreground">
              <span className="shrink-0">{chatText.readOnlyLocalSession}</span>
              {cwd && (
                <div className="flex min-w-0 items-center gap-1.5">
                  <Folder className="size-3 shrink-0 text-faint" aria-hidden />
                  <span className="truncate font-mono text-[11px]" title={cwd}>{cwd}</span>
                  <button
                    type="button"
                    aria-label={chatText.copyWorkingDirectory}
                    title={chatText.copyWorkingDirectory}
                    onClick={async () => {
                      try {
                        await copyTextToClipboard(cwd);
                        toast.success(liveCopy(() => channelsText.copied));
                      } catch {
                        toast.error(liveCopy(() => shared.copyFailed));
                      }
                    }}
                    className="shrink-0 rounded p-0.5 text-muted-foreground hover:bg-hover hover:text-foreground"
                  >
                    <Copy className="size-3" aria-hidden />
                  </button>
                </div>
              )}
            </div>
          ) : readOnly ? (
            <div data-chat-composer="" className="flex min-h-9 shrink-0 items-center border-t bg-muted/20 px-4 py-2">
              <p className="text-xs text-muted-foreground">
                {sessionPayload.readOnlyReason ||
                  (!canWriteChannel(user, channelID) ? chatText.thisChannelCannotSendMessages : chatText.sourceReadOnly)}
              </p>
            </div>
          ) : (
            <div
              data-chat-composer=""
              data-draft-filled={draftFilled ? "true" : undefined}
              className={cn(
                "shrink-0 bg-background px-3 pt-1 pb-3 transition-shadow duration-200 docked:px-6",
                draftFilled && "ring-2 ring-inset ring-primary/40",
              )}
            >
              <input {...composerFiles.input} hidden type="file" multiple />
              <ComposerBox
                value={text}
                onChange={setText}
                onSubmit={submit}
                disabled={!channel?.online}
                canSubmit={canSend}
                placeholder={channel?.online ? chatText.enterToSendShiftEnter : chatText.channelOffline}
                ariaLabel={chatText.messageContent}
                submitLabel={chatText.send}
                attachments={composerFiles.items}
                attachmentsDisabled={sending}
                attaching={composerFiles.attaching}
                onAttachClick={composerFiles.choose}
                onRemoveAttachment={(id) => {
                  if (!sending) composerFiles.remove(id);
                }}
                onRetryAttachment={(id) => {
                  if (!sending) composerFiles.retry(id);
                }}
                onPaste={composerFiles.paste}
                onDrop={composerFiles.drop}
                onEscape={replyTarget ? () => setReplyTarget(undefined) : undefined}
                notice={!channel?.online ? (
                  <p className="mb-1.5 text-xs text-muted-foreground">{chatText.accountOfflineSendingIsUnavailable}</p>
                ) : undefined}
                quote={replyTarget ? (
                  <div className="flex items-center justify-between gap-2 border-b border-border-subtle bg-muted/40 px-3 py-1.5 text-xs">
                    <span className="min-w-0 flex-1 truncate text-muted-foreground">
                      <strong className="font-medium text-foreground">
                        {formatMessage(chatText.replyingTo, { name: replyTarget.senderName || replyTarget.senderID || chatText.sender })}
                      </strong>
                      {replyTarget.content ? `${colon}${replyTarget.content}` : ""}
                    </span>
                    <button
                      type="button"
                      aria-label={chatText.cancelReply}
                      onClick={() => setReplyTarget(undefined)}
                      className="shrink-0 rounded p-0.5 text-muted-foreground hover:bg-hover hover:text-foreground"
                    >
                      <X className="size-3.5" aria-hidden />
                    </button>
                  </div>
                ) : undefined}
              />
            </div>
          )}
        </div>

        {activeRightPanel.kind === "inspector" && (
          <SessionInspector
            channel={channel}
            sessionID={sessionID}
            session={session.data}
            traits={traits}
            isAdmin={isAdmin}
            tab={activeRightPanel.tab}
            onTabChange={(nextTab) => setRightPanel({ kind: "inspector", tab: nextTab })}
            loadedItems={items}
            onClose={() => setRightPanel({ kind: "none" })}
            onFilterSender={(contactID, displayName) => {
              handleFilterSender(contactID, displayName);
            }}
            onJumpToMessage={(targetID, targetTime) => {
              jumpToTarget({ messageID: targetID, time: targetTime, pushReturn: true });
            }}
          />
        )}

        {activeRightPanel.kind === "thread" && (
          <ThreadDrawer
            channelID={channelID}
            sessionID={sessionID}
            anchor={activeRightPanel.message}
            onClose={() => setRightPanel({ kind: "none" })}
          />
        )}

        {isAdmin && (
          <SummarizeDialog
            open={summarizeOpen}
            onOpenChange={setSummarizeOpen}
            channelID={channelID}
            sessionID={sessionID}
            targetName={headingTitle}
          />
        )}
      </div>
    </div>
  );
}

export default function ChatPage() {
  useLocale();
  const params = useParams({ strict: false });
  const workspace = useChannelWorkspace();
  const channels = useChannels();
  useChannelsLive();
  useSessionListEvents();

  const external = useMemo(() => (channels.data ?? []), [channels.data]);
  const selected = params.channelID && params.sessionID ? { channelID: params.channelID, sessionID: params.sessionID } : undefined;
  const channel = (workspace?.channel && workspace.channel.id === params.channelID ? workspace.channel : undefined)
    ?? external.find((c) => c.id === params.channelID);
  const listChannels = workspace && selected ? [] : external;
  const { traitsByID, pending: traitsPending } = useChannelsTraits(listChannels);
  const sessionChannels = useMemo(
    () => external.filter((c) => traitsByID.get(c.id)?.hasSessions),
    [external, traitsByID],
  );

  if (workspace && selected) {
    if (!channel && channels.isPending) {
      return (
        <div className="flex h-full items-center justify-center text-muted-foreground">
          <Spinner />
        </div>
      );
    }
    if (!channel) {
      return (
        <>
          <PageHeader title={chatText.chat} />
          <EmptyState className="h-full" title={chatText.accountUnavailable} description={chatText.thisAccountDoesNotExistOrIs} />
        </>
      );
    }
    return <Conversation key={`${selected.channelID}/${selected.sessionID}`} channel={channel} sessionID={selected.sessionID} />;
  }

  const header = <PageHeader title={channelLabel(channel, chatText.chat)} back={params.channelID ? { link: { to: "/chat" } } : undefined} />;

  if (channels.isPending || (!selected && !sessionChannels.length && traitsPending)) {
    return (
      <>{header}<div className="flex h-full items-center justify-center text-muted-foreground">
        <Spinner />
      </div></>
    );
  }
  if (channels.isError) return <>{header}<LoadError resource="channels" error={channels.error} onRetry={() => void channels.refetch()} /></>;
  if (params.channelID && !external.some((c) => c.id === params.channelID)) {
    return <>{header}<EmptyState className="h-full" title={chatText.accountUnavailable} description={chatText.thisAccountDoesNotExistOrIs} /></>;
  }
  if (!selected && !sessionChannels.length) {
    return (
      <>{header}<EmptyState
        className="h-full"
        icon={<Cable />}
        title={chatText.noChatAccountsConnected}
        description={chatText.connectAnAccountToSeeItsConversations}
        action={
          <Button asChild variant="outline" size="sm">
            <Link to="/channels">{chatText.viewAccounts}</Link>
          </Button>
        }
      /></>
    );
  }

  return (
    <>{!selected && header}<div className="grid h-full min-h-0 md:grid-cols-[20rem_minmax(0,1fr)]">
      <aside className={cn("min-h-0 border-r", selected && "hidden md:block")} aria-label={chatText.conversations}>
        <SessionList channels={sessionChannels} selected={selected} filter={params.channelID ?? "all"} />
      </aside>
      <section className={cn("min-h-0", !selected && "hidden md:block")}>
        {selected ? (
          channel ? (
            <Conversation key={`${selected.channelID}/${selected.sessionID}`} channel={channel} sessionID={selected.sessionID} />
          ) : (
            <EmptyState className="h-full" title={chatText.accountUnavailable} description={chatText.thisAccountDoesNotExistOrIs} />
          )
        ) : (
          <EmptyState className="h-full" icon={<MessagesSquare />} title={chatText.chooseAConversation} description={params.channelID ? chatText.recentConversationsForThisChannel : chatText.recentConversationsFromAllChannels} />
        )}
      </section>
    </div></>
  );
}
