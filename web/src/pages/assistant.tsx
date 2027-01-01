import { useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import {
  ArrowDown,
  ClipboardList,
  Pencil,
  Plus,
  Settings,
  Trash2,
} from "lucide-react";
import { useCallback, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { AgentTranscript } from "@/components/agent-transcript";
import { AssistantFindBar, AssistantFindButton } from "@/components/assistant-find-bar";
import { BRAND_MARK_GEOMETRY } from "@/components/brand-marks";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { isApprovalActive, useChatApprovals, type ChatApprovalCardData } from "@/components/chat-approvals";
import { ChatDock, useDockFocusRestore } from "@/components/chat-dock";
import {
  ChatHistorySidebar,
  InlineSessionTitle,
  sessionDisplayTitle,
  sessionTime,
  useChatHistorySubnav,
  type ChatSessionItem,
  type ChatSessionPages,
} from "@/components/chat-history-sidebar";
import { ChatMessageRail } from "@/components/chat-message-rail";
import { isQuestionActive, useChatQuestions, type ChatQuestionCard } from "@/components/chat-questions";
import { ChatPluginPeek, ChatPluginPeekContext, useChatPluginPeekController } from "@/components/chat-plugin-peek";
import { ChatRunDetailsPeek, extractSettledTurns } from "@/components/chat-run-details-peek";
import { ComposerBox, type ComposerQueueItem } from "@/components/composer-box";
import { PageHeader, type Action } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { useLibraryPending, LibraryPending } from "@/components/library/write";
import { client, errorMessage, unwrap, type Message, type Page, type Schemas } from "@/lib/api";
import { useAssistantViewport } from "@/lib/assistant-viewport";
import { useSession } from "@/lib/auth";
import { botKeys, useBot, useBotsLive, type Bot } from "@/lib/bots";
import {
  chatConfigQuery,
  chatKeys,
  draftQueueKey,
  resolveConfigPermission,
  selectStopping,
  useBotRecentSessions,
  useChatMessages,
  useChatSession,
  useChatTurnCoordinator,
  type ChatPermissionMode,
  type ChatTurnCoordinatorPorts,
} from "@/lib/chat-session";
import { useEvents, type CloudEvent } from "@/lib/events";
import { useComposerUploadQueue } from "@/lib/file-upload";
import { patchLive, patchNow, refreshLive } from "@/lib/live-cache";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { useChatStream } from "@/lib/sse";
import { buildRows } from "@/lib/turn";
import { cn, compareTime, parseTime } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shellText as t } from "@/locales/library";

type MessagePages = InfiniteData<Page<Message>, string | undefined>;
type SessionUpdatedEventData = {
  sessionID?: string;
  botID?: string;
  name?: string;
  suggestion?: { text: string; messageID: string };
};

const messagesKey = chatKeys.messages;

function MorningLogoMark({ className }: { className?: string }) {
  const { paths } = BRAND_MARK_GEOMETRY.morning;
  return (
    <svg
      viewBox="0 0 24 24"
      fill="currentColor"
      fillRule="evenodd"
      aria-hidden="true"
      data-morning-logo=""
      className={cn("shrink-0 text-foreground", className)}
    >
      {paths.map((d, index) => (
        <path key={index} d={d} />
      ))}
    </svg>
  );
}

/**
 * upsert replaces a loaded message by ID or inserts it into the newest page. A late acceptance
 * frame cannot overwrite an input's terminal unconsumed status.
 */
function upsert(data: MessagePages | undefined, message: Message, acceptance = false): MessagePages | undefined {
  if (!data?.pages.length) return { pages: [{ items: [message], pagination: { has_more_before: false, has_more_after: false } }], pageParams: [undefined] };
  let found = false;
  const pages = data.pages.map((p) => ({
    ...p,
    items: p.items.map((m) => {
      if (m.id !== message.id) return m;
      found = true;
      const merged = acceptance ? { ...message, payload: message.payload ?? m.payload, replyTo: message.replyTo ?? m.replyTo } : message;
      return m.isSelf && m.status === "unconsumed" ? { ...merged, status: m.status } : merged;
    }),
  }));
  if (!found) pages[0] = { ...pages[0], items: [...pages[0].items, message].sort((a, b) => compareTime(a.time, b.time)) };
  return { ...data, pages };
}

function upsertSession(data: ChatSessionPages | undefined, session: ChatSessionItem): ChatSessionPages {
  if (!data?.pages.length) {
    return { pages: [{ items: [session], pagination: { has_more_before: false, has_more_after: false } }], pageParams: [undefined] };
  }
  const pages = data.pages.map((page, index) => ({
    ...page,
    items: index === 0
      ? [session, ...page.items.filter((item) => item.id !== session.id)]
      : page.items.filter((item) => item.id !== session.id),
  }));
  return { ...data, pages };
}

function insertSessionByRecency(items: readonly ChatSessionItem[], updated: ChatSessionItem): ChatSessionItem[] {
  const rest = items.filter((item) => item.id !== updated.id);
  const updatedMs = parseTime(updated.lastMessageTime)?.getTime();
  if (updatedMs === undefined) return [updated, ...rest];
  let insertAt = rest.length;
  for (let i = 0; i < rest.length; i++) {
    const itemMs = parseTime(rest[i].lastMessageTime)?.getTime();
    if (itemMs === undefined || updatedMs >= itemMs) {
      insertAt = i;
      break;
    }
  }
  return [...rest.slice(0, insertAt), updated, ...rest.slice(insertAt)];
}

function updateSessionInPages(
  data: ChatSessionPages | undefined,
  targetSessionID: string,
  patch: Partial<ChatSessionItem>,
  shouldPromote: boolean,
): { next: ChatSessionPages | undefined; matched: boolean; botID?: string } {
  if (!data?.pages.length) return { next: data, matched: false };
  let existing: ChatSessionItem | undefined;
  for (const page of data.pages) {
    existing = page.items.find((item) => item.id === targetSessionID);
    if (existing) break;
  }
  if (!existing) return { next: data, matched: false };
  const updated: ChatSessionItem = { ...existing, ...patch };
  const promote = shouldPromote && updated.lastMessageTime !== existing.lastMessageTime;
  const pages = promote
    ? data.pages.map((page, index) => ({
        ...page,
        items:
          index === 0
            ? insertSessionByRecency(page.items, updated)
            : page.items.filter((item) => item.id !== targetSessionID),
      }))
    : data.pages.map((page) => ({
        ...page,
        items: page.items.map((item) => (item.id === targetSessionID ? updated : item)),
      }));
  return { next: { ...data, pages }, matched: true, botID: updated.botID };
}

function updateSessionInList(
  items: ChatSessionItem[] | undefined,
  targetSessionID: string,
  patch: Partial<ChatSessionItem>,
  shouldPromote: boolean,
): { next: ChatSessionItem[] | undefined; matched: boolean } {
  if (!items) return { next: items, matched: false };
  const existing = items.find((item) => item.id === targetSessionID);
  if (!existing) return { next: items, matched: false };
  const updated: ChatSessionItem = { ...existing, ...patch };
  const promote = shouldPromote && updated.lastMessageTime !== existing.lastMessageTime;
  const next = promote
    ? insertSessionByRecency(items, updated)
    : items.map((item) => (item.id === targetSessionID ? updated : item));
  return { next, matched: true };
}

function removeSessionFromPages(data: ChatSessionPages | undefined, targetID: string): ChatSessionPages | undefined {
  if (!data?.pages.length) return data;
  return {
    ...data,
    pages: data.pages.map((page) => ({
      ...page,
      items: page.items.filter((item) => item.id !== targetID),
    })),
  };
}

function removeSessionFromList(items: ChatSessionItem[] | undefined, targetID: string): ChatSessionItem[] | undefined {
  if (!items) return items;
  return items.filter((item) => item.id !== targetID);
}

type PermissionMode = ChatPermissionMode;
type SessionSuggestion = Schemas["http.ChatSessionSuggestionResp"];

function Conversation({
  sessionID,
  sessionRunning,
  sessionPending,
  sessionError,
  sessionSuggestion,
  activeBotID,
  boundBot,
  boundBotPending,
  boundBotError,
  findOpen,
  onCloseFind,
  peekOpen,
  onClosePeek,
}: {
  sessionID?: string;
  sessionRunning?: boolean;
  sessionPending: boolean;
  sessionError: boolean;
  sessionSuggestion?: SessionSuggestion;
  activeBotID: string;
  boundBot?: Bot;
  boundBotPending: boolean;
  boundBotError: boolean;
  findOpen: boolean;
  onCloseFind: () => void;
  peekOpen: boolean;
  onClosePeek: () => void;
}) {
  const { isAdmin } = useSession();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [text, setText] = useState("");
  const textRef = useRef(text);
  const updateText = useCallback((next: string) => {
    textRef.current = next;
    setText(next);
  }, []);
  const { prompt: initialPrompt } = useSearch({ strict: false }) as { prompt?: string; botID?: string };
  const isBoundBotDisabled = Boolean(boundBot && !boundBot.enabled);
  const canWrite = isAdmin && !isBoundBotDisabled && !boundBotPending;
  const [appliedPrompt, setAppliedPrompt] = useState<string | undefined>(undefined);
  if (initialPrompt && appliedPrompt !== initialPrompt) {
    setAppliedPrompt(initialPrompt);
    textRef.current = initialPrompt;
    setText(initialPrompt);
  }
  const portsRef = useRef<ChatTurnCoordinatorPorts | null>(null);
  const { coordinator, snapshot: turnState } = useChatTurnCoordinator(portsRef);
  const { live, pending, busy, queue, queueEdits } = turnState;
  const [permissionOverride, setPermissionOverride] = useState<PermissionMode | undefined>(undefined);
  const { pluginPeekTarget, closePluginPeek, pluginPeekContext } = useChatPluginPeekController(sessionID, isAdmin);
  const [located, setLocated] = useState<{ sessionID?: string; id: string } | undefined>();
  const [locating, setLocating] = useState(false);
  const [locateError, setLocateError] = useState<
    | { sessionID?: string; kind: "not_found" }
    | { sessionID?: string; kind: "error"; error: unknown }
    | undefined
  >();
  const mainAreaRef = useRef<HTMLDivElement>(null);
  textRef.current = text;
  const composerFiles = useComposerUploadQueue(canWrite, "[data-assistant-composer]");
  const locatedID = located && located.sessionID === sessionID ? located.id : undefined;
  const activeLocateError =
    locateError && locateError.sessionID === sessionID
      ? locateError.kind === "not_found"
        ? assistantText.messageNotFoundInHistory
        : errorMessage(locateError.error)
      : undefined;

  const configQuery = useQuery({ ...chatConfigQuery(), enabled: isAdmin });
  const confirmedConfigPermission = resolveConfigPermission(configQuery.data);
  const effectivePermissionMode: PermissionMode | undefined = permissionOverride ?? confirmedConfigPermission;
  const permissionReady = Boolean(effectivePermissionMode);

  const messages = useChatMessages(isAdmin ? sessionID : undefined);
  const questionsQuery = useChatQuestions(isAdmin ? sessionID : undefined);
  const approvalsQuery = useChatApprovals(isAdmin ? sessionID : undefined);

  const items = useMemo(() => (messages.data ? [...messages.data.pages].reverse().flatMap((p) => p.items ?? []) : []), [messages.data]);
  const rows = useMemo(() => buildRows(items), [items]);
  const settledTurns = useMemo(() => extractSettledTurns(rows), [rows]);

  const activeQuestions = useMemo(
    () => (isBoundBotDisabled ? [] : questionsQuery.items.filter(isQuestionActive)),
    [isBoundBotDisabled, questionsQuery.items],
  );
  const activeApprovals = useMemo(
    () => (isBoundBotDisabled ? [] : approvalsQuery.items.filter(isApprovalActive)),
    [isBoundBotDisabled, approvalsQuery.items],
  );
  const hasActiveDock = activeQuestions.length > 0 || activeApprovals.length > 0;

  const questionsByMessageID = useMemo(() => {
    const map = new Map<string, ChatQuestionCard[]>();
    for (const item of questionsQuery.items) {
      if (!item.messageID) continue;
      const list = map.get(item.messageID);
      if (list) list.push(item);
      else map.set(item.messageID, [item]);
    }
    return map;
  }, [questionsQuery.items]);

  const approvalsByMessageID = useMemo(() => {
    const map = new Map<string, ChatApprovalCardData[]>();
    for (const item of approvalsQuery.items) {
      if (!item.messageID) continue;
      const list = map.get(item.messageID);
      if (list) list.push(item);
      else map.set(item.messageID, [item]);
    }
    return map;
  }, [approvalsQuery.items]);

  const activeDockKey = `${sessionID ?? ""}:${activeApprovals[0]?.id ?? ""}:${activeQuestions[0]?.id ?? ""}`;
  const [dockCollapsedFor, setDockCollapsedFor] = useState<string | undefined>(undefined);
  const dockCollapsed = hasActiveDock && dockCollapsedFor === activeDockKey;
  const setDockCollapsed = useCallback(
    (next: boolean) => setDockCollapsedFor(next ? activeDockKey : undefined),
    [activeDockKey],
  );

  const runningTurn = useMemo(
    () => rows.findLast((r): r is Extract<ReturnType<typeof buildRows>[number], { type: "turn" }> => r.type === "turn" && r.message.status === "running"),
    [rows],
  );
  const awaitingTurn = useMemo(
    () => rows.findLast((r): r is Extract<ReturnType<typeof buildRows>[number], { type: "turn" }> => r.type === "turn" && r.message.status === "awaiting_input"),
    [rows],
  );
  const dockLoadError =
    Boolean(sessionID) && !hasActiveDock && !isBoundBotDisabled && (questionsQuery.isError || approvalsQuery.isError);
  const awaitingCardPending =
    Boolean(awaitingTurn) &&
    !hasActiveDock &&
    !dockLoadError &&
    (questionsQuery.isPending || approvalsQuery.isPending);
  const hasBlockingDock = !isBoundBotDisabled && (hasActiveDock || dockLoadError || awaitingCardPending);
  const sessionQueriesReady =
    !sessionID ||
    (!sessionPending &&
      !sessionError &&
      !messages.isPending &&
      !messages.isError &&
      !questionsQuery.isPending &&
      !questionsQuery.isError &&
      !approvalsQuery.isPending &&
      !approvalsQuery.isError &&
      !boundBotPending &&
      !boundBotError &&
      !(messages.isStale && messages.isFetching) &&
      !(questionsQuery.isStale && questionsQuery.isFetching) &&
      !(approvalsQuery.isStale && approvalsQuery.isFetching));

  const serverRunning = Boolean(runningTurn) || Boolean(sessionRunning);
  const isRunning = busy || serverRunning;
  const stopping = selectStopping(turnState, sessionID, isRunning, runningTurn?.id);

  const activeQueueKey = sessionID ?? draftQueueKey(activeBotID || undefined);
  const visiblePending = pending && pending.sessionID === sessionID ? pending : undefined;

  useDockFocusRestore(mainAreaRef, hasBlockingDock, canWrite);

  const sessionQueue = useMemo(
    () => queue.filter((item) => item.sessionID === activeQueueKey),
    [queue, activeQueueKey],
  );
  const activeQueueEdit = queueEdits[activeQueueKey];
  const controlledQueueEdit =
    activeQueueEdit && sessionQueue.some((item) => item.id === activeQueueEdit.id) ? activeQueueEdit : null;
  const trayItems = useMemo<ComposerQueueItem[]>(
    () =>
      sessionQueue.map((item) => ({
        id: item.id,
        content: item.content,
        attachmentCount: item.media?.length ?? 0,
        state: item.state,
        error: item.error,
      })),
    [sessionQueue],
  );

  const lastRow = rows.at(-1);
  const latestAssistantMessageID = lastRow && lastRow.type !== "user" ? lastRow.id : undefined;
  const ghostSuggestion =
    !isRunning &&
    !hasBlockingDock &&
    !isBoundBotDisabled &&
    sessionSuggestion?.text &&
    latestAssistantMessageID &&
    sessionSuggestion.messageID === latestAssistantMessageID
      ? sessionSuggestion.text
      : undefined;

  const { scroller, content, showLatest, leaveBottom, scrollToLatest, scrollToMessage, loadEarlier, onScroll } = useAssistantViewport(
    rows,
    live,
    visiblePending,
    messages.isFetchingNextPage,
    messages.fetchNextPage,
    Boolean(messages.hasNextPage),
  );

  const startStream = useChatStream(
    sessionID,
    () => {
      coordinator.onScopeSwitch();
    },
    activeQueueKey,
  );

  useEvents(
    useCallback(
      (event: CloudEvent) => {
        if (event.source !== `/chat/sessions/${sessionID}` || !sessionID) return;
        if (event.type === "message.removed") {
          const data = event.data as { sessionID?: string; id?: string } | undefined;
          if (data?.sessionID !== sessionID || !data.id) return;
          patchLive<MessagePages>(queryClient, { queryKey: messagesKey(sessionID), exact: true }, (d) => d && ({ ...d, pages: d.pages.map((p) => ({ ...p, items: p.items.filter((m) => m.id !== data.id) })) }));
          return;
        }
        if (event.type !== "message.created" && event.type !== "message.updated") return;
        const data = event.data as Message | undefined;
        if (data?.sessionID !== sessionID || !data.id) return;
        patchLive<MessagePages>(queryClient, { queryKey: messagesKey(sessionID), exact: true }, (d) => upsert(d, { ...data }));
        coordinator.reconcileWSMessage(event.type, data);
      },
      [sessionID, queryClient, coordinator],
    ),
    () => sessionID && refreshLive(queryClient, { queryKey: messagesKey(sessionID), exact: true }),
  );

  const locateSearchHit = useCallback(
    async (hit: Message) => {
      if (!hit.id || !sessionID) return;
      leaveBottom();
      setLocateError(undefined);
      const loadedIDs = new Set(items.map((m) => m.id));
      if (loadedIDs.has(hit.id)) {
        setLocated({ sessionID, id: hit.id });
        scrollToMessage(hit.id, "center");
        return;
      }
      setLocating(true);
      try {
        const seenCursors = new Set<string>();
        let hasMore = Boolean(messages.hasNextPage);
        let prevCursor = messages.data?.pages.at(-1)?.pagination.before_cursor;
        if (prevCursor) seenCursors.add(prevCursor);
        while (hasMore) {
          const res = await messages.fetchNextPage();
          if (res.error) {
            setLocateError({ sessionID, kind: "error", error: res.error });
            return;
          }
          const all = res.data?.pages.flatMap((p) => p.items ?? []) ?? [];
          if (all.some((m) => m.id === hit.id)) {
            setLocated({ sessionID, id: hit.id });
            scrollToMessage(hit.id, "center");
            return;
          }
          const nextCursor = res.data?.pages.at(-1)?.pagination.before_cursor;
          if (!res.hasNextPage || !nextCursor || seenCursors.has(nextCursor)) break;
          seenCursors.add(nextCursor);
          prevCursor = nextCursor;
          hasMore = Boolean(res.hasNextPage);
        }
        setLocateError({ sessionID, kind: "not_found" });
      } finally {
        setLocating(false);
      }
    },
    [sessionID, items, leaveBottom, messages, scrollToMessage],
  );

  const normalSendBlocked =
    !canWrite ||
    !permissionReady ||
    hasBlockingDock ||
    Boolean(awaitingTurn) ||
    Boolean(sessionID && (sessionPending || sessionError || questionsQuery.isPending || approvalsQuery.isPending || boundBotError));

  portsRef.current = {
    transport: {
      startStream,
      createBotSession: (botID) =>
        unwrap<ChatSessionItem>(
          client.POST("/api/v1/chat/sessions", {
            body: { name: "", botID },
          }),
        ),
      sendSteer: (body) => unwrap(client.POST("/api/v1/chat/messages", { body })),
      cancelSession: (targetSessionID) =>
        unwrap<Schemas["http.ChatCancelResp"]>(
          client.POST("/api/v1/chat/sessions/{sessionID}/cancel", { params: { path: { sessionID: targetSessionID } } }),
        ),
    },
    reader: {
      getScope: () => ({
        sessionID,
        activeQueueKey,
        activeBotID,
        effectivePermissionMode,
        canWrite,
        isBoundBotDisabled,
        hasBlockingDock,
        awaitingTurn: Boolean(awaitingTurn),
        sessionQueriesReady,
        normalSendBlocked,
        serverRunning,
        runningTurnID: runningTurn?.id,
      }),
      getDraft: () => ({
        text: textRef.current,
        readyMedia: composerFiles.readyMedia,
        attachmentsCount: composerFiles.items.length,
        attachmentsLocked: composerFiles.locked(),
        attachmentsHasError: composerFiles.hasError,
      }),
      getSessionBotID: (targetSessionID) =>
        queryClient.getQueryData<ChatSessionItem>(chatKeys.library(targetSessionID))?.botID,
      isBotDisabled: (botID) => queryClient.getQueryData<Bot>(botKeys.detail(botID))?.enabled === false,
    },
    effects: {
      clearDraft: () => {
        composerFiles.clear();
        updateText("");
      },
      restoreDraft: (content, media) => {
        updateText(content);
        if (media.length) composerFiles.replaceMedia(media);
      },
      scrollToLatest,
      navigateToSession: (targetSessionID) => {
        void navigate({ to: "/assistant/$sessionID", params: { sessionID: targetSessionID }, replace: true });
      },
      saveMessage: (targetSessionID, message, acceptance = false) => {
        patchNow<MessagePages>(queryClient, messagesKey(targetSessionID), (d) => upsert(d, message, acceptance));
      },
      patchLibraryRunning: (targetSessionID, running) => {
        patchLive<ChatSessionItem>(queryClient, { queryKey: chatKeys.library(targetSessionID), exact: true }, (cur) =>
          cur ? { ...cur, running } : cur,
        );
      },
      refreshLibrary: (targetSessionID) => {
        refreshLive(queryClient, { queryKey: chatKeys.library(targetSessionID), exact: true });
      },
      onBotSessionCreated: (botID, created, content, stillActiveScope) => {
        const createdItem: ChatSessionItem = {
          ...created,
          botID,
          content: stillActiveScope ? content : "",
          running: stillActiveScope,
        };
        patchNow<ChatSessionPages>(queryClient, chatKeys.mixedSessions(), (data) => upsertSession(data, createdItem));
        refreshLive(queryClient, { queryKey: chatKeys.mixedSessions() });
        refreshLive(queryClient, { queryKey: chatKeys.botRecentSessions(botID) });
        queryClient.setQueryData(chatKeys.library(created.id), { ...created, botID, running: stillActiveScope });
      },
      onGeneralSessionCreated: (created) => {
        patchNow<ChatSessionPages>(queryClient, chatKeys.mixedSessions(), (data) => upsertSession(data, created));
        refreshLive(queryClient, { queryKey: chatKeys.mixedSessions() });
      },
      onStreamSettled: (targetSessionID, outcomeFinished) => {
        const refresh = () => {
          refreshLive(queryClient, { queryKey: messagesKey(targetSessionID), exact: true });
          refreshLive(queryClient, { queryKey: chatKeys.library(targetSessionID), exact: true });
          refreshLive(queryClient, { queryKey: chatKeys.sessionsPrefix() });
          refreshLive(queryClient, { queryKey: chatKeys.botRecentPrefix() });
          refreshLive(queryClient, { queryKey: ["chat-questions", targetSessionID], exact: true });
          refreshLive(queryClient, { queryKey: ["chat-approvals", targetSessionID], exact: true });
        };
        if (outcomeFinished) {
          refresh();
          return;
        }
        return queryClient.cancelQueries({ queryKey: messagesKey(targetSessionID) }, { revert: false }).then(refresh);
      },
      invalidateBotDetail: (botID) => {
        void queryClient.invalidateQueries({ queryKey: botKeys.detail(botID) });
      },
      invalidateAfterCancel: (targetSessionID) => {
        void queryClient.invalidateQueries({ queryKey: chatKeys.library(targetSessionID) });
        void queryClient.invalidateQueries({ queryKey: chatKeys.sessionsPrefix() });
        void queryClient.invalidateQueries({ queryKey: chatKeys.botRecentPrefix() });
      },
      notifyError: (message) => {
        toast.error(message);
      },
      notifyConnectionInterrupted: () => {
        toast.warning(liveCopy(() => assistantText.connectionInterruptedSavedMessagesHaveBeenRefreshed));
      },
      sendInterruptedText: () => assistantText.sendInterrupted,
      onScopeSwitch: () => {
        composerFiles.clear();
        scrollToLatest();
      },
    },
  };

  const canSubmit =
    !normalSendBlocked &&
    !composerFiles.attaching &&
    !composerFiles.hasError &&
    (Boolean(text.trim()) || composerFiles.readyMedia.length > 0);
  const canQueue = canWrite && permissionReady && !hasBlockingDock && Boolean(sessionID);
  const canSteer = canWrite && permissionReady && !hasBlockingDock && !stopping && Boolean(sessionID);
  const queueActionDisabled =
    !canWrite ||
    stopping ||
    Boolean(awaitingTurn) ||
    hasBlockingDock ||
    !sessionQueriesReady;
  const showEmptyState = rows.length === 0 && !isRunning && (!sessionID || !messages.isPending) && !messages.error;
  const botRecentQuery = useBotRecentSessions(activeBotID || undefined, showEmptyState && Boolean(activeBotID) && !sessionID);
  const recentBotSessions = botRecentQuery.data ?? [];
  const composerPlaceholder =
    activeBotID && boundBot?.name
      ? formatMessage(assistantText.messageBotPlaceholder, { name: boundBot.name })
      : showEmptyState
        ? assistantText.howCanIHelp
        : assistantText.continueConversation;

  const disabledBotBar = (
    <div
      key="assistant-composer"
      className={cn("shrink-0 bg-background", showEmptyState ? "w-full" : "px-4 pt-1 pb-4 sm:px-8")}
    >
      <div
        role="status"
        data-bot-disabled-bar=""
        className="mx-auto flex h-11 w-full max-w-(--doc-width) items-center justify-center gap-2.5 rounded-dialog border border-dashed border-border text-[13px] text-faint"
      >
        <span>{assistantText.botDisabledStatus}</span>
        <Link
          to="/bots/$botID"
          params={{ botID: activeBotID }}
          className="text-muted-foreground underline underline-offset-3 hover:text-foreground"
        >
          {assistantText.botSettings}
        </Link>
      </div>
    </div>
  );

  const composer = isBoundBotDisabled ? (
    disabledBotBar
  ) : hasBlockingDock ? (
    <ChatDock
      key="assistant-dock"
      activeQuestions={activeQuestions}
      activeApprovals={activeApprovals}
      collapsed={dockCollapsed}
      onCollapsedChange={setDockCollapsed}
      onQuestionsChanged={questionsQuery.refresh}
      onApprovalsChanged={approvalsQuery.refresh}
      loadError={
        dockLoadError
          ? errorMessage(questionsQuery.error ?? approvalsQuery.error)
          : undefined
      }
      retryingLoad={questionsQuery.isFetching || approvalsQuery.isFetching}
      onRetryLoad={
        dockLoadError
          ? () => {
              if (questionsQuery.isError) void questionsQuery.refetch();
              if (approvalsQuery.isError) void approvalsQuery.refetch();
            }
          : undefined
      }
      loadingPending={awaitingCardPending}
      className={showEmptyState ? "w-full px-0 sm:px-0" : undefined}
    />
  ) : (
    <div
      key="assistant-composer"
      data-assistant-composer=""
      className={cn(
        "shrink-0 bg-background",
        showEmptyState ? "w-full" : "px-4 pt-1 pb-4 sm:px-8",
      )}
    >
      <div className="mx-auto max-w-(--doc-width)">
        <input {...composerFiles.input} type="file" multiple hidden />
        <ComposerBox
          value={text}
          onChange={updateText}
          onSubmit={() => void coordinator.submit()}
          onQueue={() => { coordinator.enqueue(); }}
          onSteer={() => void coordinator.steer()}
          onStop={() => void coordinator.cancel()}
          disabled={!canWrite}
          isRunning={isRunning}
          stopping={stopping}
          canStop={Boolean(sessionID)}
          canSubmit={canSubmit}
          canQueue={canQueue}
          canSteer={canSteer}
          queueActionDisabled={queueActionDisabled}
          ariaLabel={isRunning ? assistantText.addInstruction : assistantText.message}
          placeholder={composerPlaceholder}
          attachments={composerFiles.items}
          attaching={composerFiles.attaching}
          onAttachClick={composerFiles.choose}
          onRemoveAttachment={composerFiles.remove}
          onRetryAttachment={composerFiles.retry}
          onPaste={composerFiles.paste}
          onDrop={composerFiles.drop}
          assistantMode
          sessionID={sessionID}
          permissionMode={effectivePermissionMode}
          onPermissionModeChange={setPermissionOverride}
          queue={trayItems}
          editingQueueItem={controlledQueueEdit}
          onStartEditQueueItem={(id, draft) => coordinator.startEditQueued(id, draft)}
          onChangeEditQueueDraft={(draft) => coordinator.changeEditQueuedDraft(draft)}
          onCancelEditQueueItem={() => coordinator.cancelEditQueued()}
          onEditQueueItem={(id, next) => coordinator.editQueued(id, next)}
          onRemoveQueueItem={(id) => coordinator.removeQueued(id)}
          onSteerQueueItem={(id) => { void coordinator.steerQueued(id); }}
          suggestion={ghostSuggestion}
        />
      </div>
    </div>
  );

  return (
    <div
      ref={mainAreaRef}
      className={showEmptyState ? "relative flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto overscroll-contain" : "relative flex min-h-0 min-w-0 flex-1 flex-col"}
    >
      {sessionID && (
        <AssistantFindBar
          key={sessionID}
          sessionID={sessionID}
          open={findOpen}
          locating={locating}
          locateError={activeLocateError}
          onSelectHit={(hit) => void locateSearchHit(hit)}
          onClose={() => {
            onCloseFind();
            setLocated(undefined);
            setLocateError(undefined);
          }}
        />
      )}

      <div
        className={
          showEmptyState
            ? "my-auto flex w-full shrink-0 flex-col items-center px-4 pt-5 pb-16 sm:px-8"
            : "flex min-h-0 flex-1 flex-col"
        }
      >
        <div
          data-assistant-empty={showEmptyState ? "" : undefined}
          className={
            showEmptyState
              ? "mx-auto flex w-full max-w-(--doc-width) flex-col items-center gap-[22px]"
              : "flex min-h-0 flex-1 flex-col"
          }
        >
        {showEmptyState ? (
          activeBotID ? (
            <div key="assistant-bot-greeting" className="flex flex-col items-center gap-2 text-center">
              <BotAvatar id={boundBot?.id || activeBotID} avatar={boundBot?.avatar} name={boundBot?.name || activeBotID} disabled={isBoundBotDisabled} size="lg" />
              <span className="text-[17px] font-semibold tracking-tight text-foreground">
                {boundBot?.name || activeBotID}
              </span>
              {boundBot?.description?.trim() && (
                <p className="max-w-md text-xs text-muted-foreground">
                  {formatPromptPlainText(boundBot.description.trim())}
                </p>
              )}
            </div>
          ) : (
            <MorningLogoMark className="size-10" />
          )
        ) : null}

        <div className={cn("relative min-h-0 flex-1", showEmptyState && "hidden")}>
          <div
            key="assistant-transcript"
            ref={scroller}
            onScroll={onScroll}
            data-assistant-transcript=""
            hidden={showEmptyState}
            className="h-full overflow-y-auto overscroll-contain px-4 [overflow-anchor:none] sm:px-8"
          >
            <div ref={content} className="mx-auto flex max-w-(--doc-width) flex-col gap-6 py-5">
              {messages.isFetchingNextPage && (
                <div className="flex justify-center py-1" role="status" aria-label={assistantText.loading}>
                  <Spinner className="size-4 text-faint" />
                </div>
              )}
              {messages.isPending && sessionID && Array.from({ length: 4 }, (_, i) => <Skeleton key={i} className="h-14" />)}
              {messages.error && <LoadError resource="messages" error={messages.error} onRetry={() => (messages.isFetchNextPageError ? loadEarlier() : messages.refetch())} />}

              <ChatPluginPeekContext.Provider value={pluginPeekContext}>
              <AgentTranscript
                mid
                flush
                rows={rows}
                live={live}
                streamActive={busy}
                pending={visiblePending}
                busy={busy}
                stopping={stopping}
                locatedID={locatedID}
                onToggleExpand={leaveBottom}
                questionsByMessageID={questionsByMessageID}
                approvalsByMessageID={approvalsByMessageID}
                dockCollapsed={dockCollapsed}
                onExpandDock={() => setDockCollapsed(false)}
                onResend={
                  canWrite
                    ? (message) => {
                      updateText(message.content ?? "");
                      composerFiles.replaceMedia(message.media ?? []);
                    }
                    : undefined
                }
              />
              </ChatPluginPeekContext.Provider>
            </div>
          </div>

          {!showEmptyState && (
            <ChatMessageRail
              rows={rows}
              containerRef={mainAreaRef}
              scrollerRef={scroller}
              onJump={scrollToMessage}
            />
          )}

          {!showEmptyState && showLatest && (
            <button
              type="button"
              data-assistant-latest-pill=""
              aria-label={assistantText.backToLatest}
              onMouseDown={(e) => e.preventDefault()}
              onClick={scrollToLatest}
              className="absolute bottom-3.5 left-1/2 z-10 inline-flex h-[30px] -translate-x-1/2 items-center gap-1.5 rounded-pill border border-border bg-background/80 pr-3 pl-2.5 text-xs text-foreground shadow-popover backdrop-blur-md transition-colors hover:bg-popover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <ArrowDown className="size-3.5 shrink-0" aria-hidden />
              <span>{assistantText.latest}</span>
            </button>
          )}
        </div>

        {composer}
        {showEmptyState && activeBotID && !sessionID && recentBotSessions.length > 0 && (
          <section
            data-bot-recent-sessions=""
            aria-label={formatMessage(assistantText.recentChatsWithBot, { name: boundBot?.name || activeBotID })}
            className="flex w-full flex-col gap-1 pt-2"
          >
            <h2 className="px-2.5 text-[11px] font-medium text-muted-foreground">
              {formatMessage(assistantText.recentChatsWithBot, { name: boundBot?.name || activeBotID })}
            </h2>
            <div className="flex flex-col gap-0.5">
              {recentBotSessions.map((item) => (
                <Link
                  key={item.id}
                  to="/assistant/$sessionID"
                  params={{ sessionID: item.id }}
                  className="flex h-9 items-center justify-between gap-3 rounded-control px-2.5 text-[13px] text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                >
                  <span className="min-w-0 truncate">{sessionDisplayTitle(item)}</span>
                  <span className="inline-flex shrink-0 items-center text-[11px] text-muted-foreground">
                    {item.running ? (
                      <span className="inline-flex items-center gap-1 text-success">
                        <span
                          aria-label={assistantText.running}
                          className="size-1.5 animate-pulse rounded-full bg-success"
                        />
                        <span>{assistantText.replying}</span>
                      </span>
                    ) : (
                      item.lastMessageTime && <span className="tabular">{sessionTime(item.lastMessageTime)}</span>
                    )}
                  </span>
                </Link>
              ))}
            </div>
          </section>
        )}
        </div>
        {pluginPeekTarget && (
          <ChatPluginPeek
            target={pluginPeekTarget}
            sessionID={sessionID}
            onClose={closePluginPeek}
            onSendToChat={(prompt) => {
              updateText(prompt);
            }}
          />
        )}
      </div>

      {sessionID && (
        <ChatRunDetailsPeek
          open={peekOpen}
          sessionID={sessionID}
          turns={settledTurns}
          returnFocusSelector={`button[aria-label="${t("ShellPageActions")}"]`}
          onClose={onClosePeek}
        />
      )}
    </div>
  );
}

export default function AssistantPage() {
  useLocale();
  const { isAdmin } = useSession();
  const { sessionID } = useParams({ strict: false });
  const { botID: urlBotID } = useSearch({ strict: false }) as { prompt?: string; botID?: string };
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { dockedOpen, drawerOpen, setDrawerOpen } = useChatHistorySubnav(isAdmin);
  const [editingTitle, setEditingTitle] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<ChatSessionItem | undefined>();
  const [deleting, setDeleting] = useState(false);
  const [findForSession, setFindForSession] = useState<string | undefined>();
  const [peekForSession, setPeekForSession] = useState<string | undefined>();
  const pending = useLibraryPending();
  const session = useChatSession(isAdmin ? sessionID : undefined);
  const messages = useChatMessages(isAdmin ? sessionID : undefined);
  const items = useMemo(() => (messages.data ? [...messages.data.pages].reverse().flatMap((p) => p.items ?? []) : []), [messages.data]);
  const rows = useMemo(() => buildRows(items), [items]);
  const settledTurns = useMemo(() => extractSettledTurns(rows), [rows]);
  const findOpen = Boolean(sessionID && findForSession === sessionID);
  const peekOpen = Boolean(sessionID && peekForSession === sessionID);
  const activeBotID = sessionID ? (session.data?.botID || "") : (urlBotID || "");
  useBotsLive(isAdmin);
  const boundBotQuery = useBot(activeBotID || undefined, isAdmin && Boolean(activeBotID));
  const boundBot = boundBotQuery.data;
  const isBoundBotDisabled = Boolean(boundBot && !boundBot.enabled);
  const cancelEditTitle = useCallback(() => setEditingTitle(false), []);

  useEvents(
    useCallback(
      (event: CloudEvent) => {
        if (!isAdmin || !event.source.startsWith("/chat/sessions/")) return;
        const sourceSessionID = event.source.slice("/chat/sessions/".length);
        if (event.type === "chat.session.updated") {
          const data = event.data as SessionUpdatedEventData | undefined;
          const targetSessionID = data?.sessionID || sourceSessionID;
          if (!targetSessionID) return;
          patchLive<ChatSessionItem>(queryClient, { queryKey: chatKeys.library(targetSessionID), exact: true }, (current) => {
            if (!current) return current;
            return {
              ...current,
              ...(data?.name !== undefined ? { name: data.name } : {}),
              ...(data?.botID !== undefined ? { botID: data.botID } : {}),
              ...(data?.suggestion !== undefined ? { suggestion: data.suggestion } : {}),
            };
          });
          if (targetSessionID !== sessionID) {
            void queryClient.invalidateQueries({ queryKey: chatKeys.library(targetSessionID), exact: true });
          }
          let matched = false;
          patchLive<ChatSessionPages>(queryClient, { queryKey: chatKeys.sessionsPrefix() }, (current) => {
            if (!current) return current;
            let localMatch = false;
            const pages = current.pages.map((page) => ({
              ...page,
              items: page.items.map((item) => {
                if (item.id !== targetSessionID) return item;
                localMatch = true;
                matched = true;
                return {
                  ...item,
                  ...(data?.name !== undefined ? { name: data.name } : {}),
                  ...(data?.botID !== undefined ? { botID: data.botID } : {}),
                  ...(data?.suggestion !== undefined ? { suggestion: data.suggestion } : {}),
                };
              }),
            }));
            return localMatch ? { ...current, pages } : current;
          });
          if (!matched) {
            refreshLive(queryClient, { queryKey: chatKeys.sessionsPrefix() });
          }
          refreshLive(queryClient, { queryKey: chatKeys.botRecentPrefix() });
          return;
        }
        if (event.type === "chat.approval.updated") {
          if (sourceSessionID && sourceSessionID !== sessionID) {
            void queryClient.invalidateQueries({ queryKey: ["chat-approvals", sourceSessionID], exact: true });
            void queryClient.invalidateQueries({ queryKey: messagesKey(sourceSessionID), exact: true });
            void queryClient.invalidateQueries({ queryKey: chatKeys.library(sourceSessionID), exact: true });
          }
          return;
        }
        if (event.type === "message.removed") {
          if (sourceSessionID && sourceSessionID !== sessionID) {
            void queryClient.invalidateQueries({ queryKey: messagesKey(sourceSessionID), exact: true });
          }
          return;
        }
        if (event.type !== "message.created" && event.type !== "message.updated") return;
        const data = event.data as Message | undefined;
        const targetSessionID = data?.sessionID || sourceSessionID;
        if (!targetSessionID) return;
        const isAssistantTurn = data?.isSelf === false && Boolean(data.status) && data.senderID !== "system";
        if (isAssistantTurn) {
          patchLive<ChatSessionItem>(queryClient, { queryKey: chatKeys.library(targetSessionID), exact: true }, (current) =>
            current ? { ...current, running: data.status === "running" } : current,
          );
        }
        if (targetSessionID !== sessionID) {
          void queryClient.invalidateQueries({ queryKey: messagesKey(targetSessionID), exact: true });
          void queryClient.invalidateQueries({ queryKey: chatKeys.library(targetSessionID), exact: true });
          void queryClient.invalidateQueries({ queryKey: ["chat-questions", targetSessionID], exact: true });
          void queryClient.invalidateQueries({ queryKey: ["chat-approvals", targetSessionID], exact: true });
        }
        const sessionPatch: Partial<ChatSessionItem> = {
          ...(data?.content ? { content: data.content } : {}),
          ...(data?.time ? { lastMessageTime: data.time } : {}),
          ...(isAssistantTurn ? { running: data.status === "running" } : {}),
        };
        const shouldPromote = Boolean(data?.time);
        let matchedMixed = false;
        let matchedBotID: string | undefined;
        patchLive<ChatSessionPages>(queryClient, { queryKey: chatKeys.mixedSessions(), exact: true }, (current) => {
          const result = updateSessionInPages(current, targetSessionID, sessionPatch, shouldPromote);
          if (result.matched) {
            matchedMixed = true;
            if (result.botID) matchedBotID = result.botID;
          }
          return result.next;
        });
        patchLive<ChatSessionPages>(
          queryClient,
          {
            queryKey: chatKeys.sessionsPrefix(),
            predicate: (query) => query.queryKey[1] !== "mixed",
          },
          (current) => {
            const result = updateSessionInPages(current, targetSessionID, sessionPatch, shouldPromote);
            if (result.matched && result.botID && !matchedBotID) {
              matchedBotID = result.botID;
            }
            return result.next;
          },
        );
        const knownBotID =
          matchedBotID || queryClient.getQueryData<ChatSessionItem>(chatKeys.library(targetSessionID))?.botID;
        if (!matchedMixed) {
          refreshLive(queryClient, { queryKey: chatKeys.mixedSessions() });
        }
        let matchedRecent = false;
        patchLive<ChatSessionItem[]>(queryClient, { queryKey: chatKeys.botRecentPrefix() }, (current) => {
          const result = updateSessionInList(current, targetSessionID, sessionPatch, shouldPromote);
          if (result.matched) matchedRecent = true;
          return result.next;
        });
        if (!matchedRecent) {
          if (knownBotID) {
            refreshLive(queryClient, { queryKey: chatKeys.botRecentSessions(knownBotID) });
          } else if (!matchedMixed) {
            refreshLive(queryClient, { queryKey: chatKeys.botRecentPrefix() });
          }
        }
      },
      [isAdmin, queryClient, sessionID],
    ),
    () => {
      if (!isAdmin) return;
      refreshLive(queryClient, { queryKey: chatKeys.sessionsPrefix() });
      refreshLive(queryClient, { queryKey: chatKeys.botRecentPrefix() });
      void queryClient.invalidateQueries({ queryKey: ["chat-messages"] });
      void queryClient.invalidateQueries({ queryKey: ["chat-questions"] });
      void queryClient.invalidateQueries({ queryKey: ["chat-approvals"] });
      if (sessionID) refreshLive(queryClient, { queryKey: chatKeys.library(sessionID), exact: true });
    },
  );

  const handleClosePeek = useCallback(() => {
    setPeekForSession(undefined);
  }, []);

  async function renameSession(targetID: string, name: string) {
    try {
      const updated = await unwrap<ChatSessionItem>(
        client.PUT("/api/v1/chat/sessions/{sessionID}", {
          params: { path: { sessionID: targetID } },
          body: { name },
        }),
      );
      queryClient.setQueryData(chatKeys.library(targetID), updated);
      patchLive<ChatSessionPages>(queryClient, { queryKey: chatKeys.sessionsPrefix() }, (current) => {
        if (!current) return current;
        return {
          ...current,
          pages: current.pages.map((page) => ({
            ...page,
            items: page.items.map((item) => (item.id === targetID ? { ...item, name: updated.name } : item)),
          })),
        };
      });
      void queryClient.invalidateQueries({ queryKey: chatKeys.sessionsPrefix() });
      void queryClient.invalidateQueries({ queryKey: chatKeys.botRecentPrefix() });
      toast.success(liveCopy(() => assistantText.conversationRenamed));
    } catch (e) {
      toast.error(errorMessage(e));
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return;
    const targetID = deleteTarget.id;
    setDeleting(true);
    try {
      await unwrap(client.DELETE("/api/v1/chat/sessions/{sessionID}", { params: { path: { sessionID: targetID } } }));
      setDeleteTarget(undefined);
      await queryClient.cancelQueries({ queryKey: chatKeys.sessionsPrefix() });
      await queryClient.cancelQueries({ queryKey: chatKeys.botRecentPrefix() });
      queryClient.removeQueries({ queryKey: chatKeys.library(targetID), exact: true });
      queryClient.removeQueries({ queryKey: messagesKey(targetID), exact: true });
      for (const query of queryClient.getQueryCache().findAll({ queryKey: chatKeys.sessionsPrefix() })) {
        if (query.state.data !== undefined) {
          patchNow<ChatSessionPages>(queryClient, query.queryKey, (current) => removeSessionFromPages(current, targetID));
        }
      }
      for (const query of queryClient.getQueryCache().findAll({ queryKey: chatKeys.botRecentPrefix() })) {
        if (query.state.data !== undefined) {
          patchNow<ChatSessionItem[]>(queryClient, query.queryKey, (current) => removeSessionFromList(current, targetID));
        }
      }
      void queryClient.invalidateQueries({ queryKey: chatKeys.sessionsPrefix() });
      void queryClient.invalidateQueries({ queryKey: chatKeys.botRecentPrefix() });
      toast.success(liveCopy(() => assistantText.conversationDeleted));
      if (sessionID === targetID) void navigate({ to: "/assistant", replace: true });
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setDeleting(false);
    }
  }

  if (!isAdmin) return null;

  const currentTitle = sessionID ? sessionDisplayTitle(session.data) : t("ShellChat");
  const botDisplayName = boundBot?.name || activeBotID;

  const moreActions: Action[] | undefined = sessionID
    ? [
        ...(settledTurns.length > 0
          ? [{
              label: assistantText.executionDetails,
              icon: ClipboardList,
              afterClose: true,
              onClick: () => setPeekForSession(sessionID),
            }]
          : []),
        { label: assistantText.rename, icon: Pencil, afterClose: true, onClick: () => setEditingTitle(true) },
        ...(activeBotID
          ? [{
              label: assistantText.botSettings,
              icon: Settings,
              link: { to: "/bots/$botID" as const, params: { botID: activeBotID } },
            }]
          : []),
        {
          label: assistantText.delete,
          icon: Trash2,
          destructive: true,
          separatorBefore: true,
          onClick: () => setDeleteTarget(session.data ?? { id: sessionID, content: "" }),
        },
      ]
    : activeBotID
      ? [{
          label: assistantText.botSettings,
          icon: Settings,
          link: { to: "/bots/$botID" as const, params: { botID: activeBotID } },
        }]
      : undefined;

  const canCreateWithActiveBot = Boolean(activeBotID) && !isBoundBotDisabled;
  const showHeaderNewButton = (!dockedOpen && !drawerOpen) || canCreateWithActiveBot;
  const newChatLabel = canCreateWithActiveBot && boundBot?.name
    ? formatMessage(assistantText.newChatWithBot, { name: boundBot.name })
    : assistantText.newConversation;

  const headerCrumbs = activeBotID
    ? [
        { label: t("ShellChat"), link: { to: "/assistant" as const } },
        {
          label: botDisplayName,
          link: { to: "/assistant" as const, search: { botID: activeBotID } },
          icon: (
            <BotAvatar
              id={boundBot?.id || activeBotID}
              avatar={boundBot?.avatar}
              name={botDisplayName}
              disabled={isBoundBotDisabled}
              size="sm"
            />
          ),
        },
      ]
    : sessionID
      ? [{ label: t("ShellChat"), link: { to: "/assistant" as const } }]
      : undefined;

  const headerTitle = activeBotID ? (sessionID ? currentTitle : assistantText.newConversation) : currentTitle;

  const headerTitleContent = sessionID ? (
    <InlineSessionTitle
      sessionID={sessionID}
      title={currentTitle}
      editing={editingTitle}
      onStartEdit={() => setEditingTitle(true)}
      onCancel={cancelEditTitle}
      onCommit={async (next) => {
        await renameSession(sessionID, next);
        setEditingTitle(false);
      }}
    />
  ) : undefined;

  return (
    <LibraryPending.Provider value={pending}>
      <div className="flex h-full min-h-0 flex-col">
        <PageHeader
          title={headerTitle}
          titleContent={headerTitleContent}
          crumbs={headerCrumbs}
          more={moreActions}
          status={
            <div className="flex items-center gap-1">
              {showHeaderNewButton && (
                <Button asChild variant="ghost" size="icon-sm" aria-label={newChatLabel} title={newChatLabel}>
                  <Link to="/assistant" search={canCreateWithActiveBot ? { botID: activeBotID } : undefined}>
                    <Plus />
                  </Link>
                </Button>
              )}
              {sessionID && (
                <AssistantFindButton
                  open={findOpen}
                  onToggle={() => setFindForSession((cur) => (cur === sessionID ? undefined : sessionID))}
                />
              )}
            </div>
          }
        />
        <div className="relative flex min-h-0 flex-1 overflow-hidden">
          {dockedOpen && !drawerOpen && (
            <aside
              aria-label={assistantText.conversationHistory}
              className="hidden w-subnav shrink-0 flex-col border-r border-border-subtle bg-sidebar text-sidebar-foreground subnav:flex"
            >
              <ChatHistorySidebar
                selected={sessionID}
                selectedBotID={activeBotID || undefined}
                selectedSession={session.data}
                onRenameSession={(item, next) => renameSession(item.id, next)}
                onRequestDelete={setDeleteTarget}
              />
            </aside>
          )}
          {drawerOpen && (
            <>
              <div
                aria-hidden
                onClick={() => setDrawerOpen(false)}
                className="absolute inset-0 z-30 bg-scrim subnav:hidden"
              />
              <aside
                data-history-drawer=""
                role="dialog"
                aria-label={assistantText.conversationHistory}
                aria-description={assistantText.chooseAPreviousAssistantConversation}
                className="absolute inset-y-0 left-0 z-40 flex w-subnav max-w-[85%] flex-col border-r border-border-subtle bg-sidebar text-sidebar-foreground shadow-peek subnav:hidden"
              >
                <ChatHistorySidebar
                  selected={sessionID}
                  selectedBotID={activeBotID || undefined}
                  selectedSession={session.data}
                  onNavigate={() => setDrawerOpen(false)}
                  onRenameSession={(item, next) => renameSession(item.id, next)}
                  onRequestDelete={setDeleteTarget}
                />
              </aside>
            </>
          )}
          <div className="flex min-w-0 flex-1 flex-col">
            <Conversation
              sessionID={sessionID}
              sessionRunning={session.data?.running}
              sessionPending={Boolean(sessionID && session.isPending)}
              sessionError={Boolean(sessionID && session.isError)}
              sessionSuggestion={session.data?.suggestion}
              activeBotID={activeBotID}
              boundBot={boundBot}
              boundBotPending={Boolean(activeBotID && boundBotQuery.isPending)}
              boundBotError={Boolean(activeBotID && boundBotQuery.isError)}
              findOpen={findOpen}
              onCloseFind={() => setFindForSession(undefined)}
              peekOpen={peekOpen}
              onClosePeek={handleClosePeek}
            />
          </div>
          <Dialog open={Boolean(deleteTarget)} onOpenChange={(open) => { if (!open && !deleting) setDeleteTarget(undefined); }}>
            <DialogContent>
              <DialogHeader
                title={assistantText.deleteConversationTitle}
                description={formatMessage(assistantText.deleteConversationDescription, { title: sessionDisplayTitle(deleteTarget) })}
              />
              {deleteTarget?.running && (
                <p className="text-sm text-warning">{assistantText.deleteRunningHint}</p>
              )}
              <DialogFooter>
                <Button variant="outline" disabled={deleting} onClick={() => setDeleteTarget(undefined)}>
                  {assistantText.cancel}
                </Button>
                <Button variant="destructive" loading={deleting} onClick={() => void confirmDelete()}>
                  {assistantText.deleteConversationAction}
                </Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>
        </div>
      </div>
    </LibraryPending.Provider>
  );
}
