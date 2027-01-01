import { useInfiniteQuery, type InfiniteData } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRight, Ellipsis, Pencil, Plus, Search, Trash2, X } from "lucide-react";
import { useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore, type KeyboardEvent } from "react";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { RegisterSubnavToggleContext } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
import { client, unwrap, type Page, type Schemas } from "@/lib/api";
import { useBots, type Bot } from "@/lib/bots";
import { chatKeys } from "@/lib/chat-session";
import { isPrimaryModifier } from "@/lib/platform";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { CursorTracker, retryPage } from "@/lib/query";
import { cn, formatRelative, parseTime } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";

export type ChatSessionItem = Schemas["http.ChatSessionResp"];
export type ChatSessionPages = InfiniteData<Page<ChatSessionItem>, string | undefined>;
type TimeGroup = "today" | "yesterday" | "earlier";

const historyStorageKey = "morning-chat-history-open";
const subnavMediaQuery = "(min-width: 960px)";

function subscribeToViewport(onChange: () => void): () => void {
  const media = window.matchMedia(subnavMediaQuery);
  media.addEventListener("change", onChange);
  return () => media.removeEventListener("change", onChange);
}

function isDockedViewport(): boolean {
  return window.matchMedia(subnavMediaQuery).matches;
}

function readInitialHistoryOpen(): boolean {
  try {
    const stored = localStorage.getItem(historyStorageKey);
    if (stored === "false") return false;
  } catch {
    return true;
  }
  return true;
}

function writeStoredHistoryOpen(open: boolean) {
  try {
    localStorage.setItem(historyStorageKey, String(open));
  } catch {
    return;
  }
}

export function sessionDisplayTitle(session?: Pick<ChatSessionItem, "name" | "content">): string {
  if (session?.name) return session.name;
  if (session?.content) return formatPromptPlainText(session.content);
  return assistantText.newConversation;
}

function sessionTimeGroup(value?: string): TimeGroup {
  const at = parseTime(value);
  if (!at) return "today";
  const now = new Date();
  const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const yesterdayStart = todayStart - 86_400_000;
  const ts = at.getTime();
  if (ts >= todayStart) return "today";
  if (ts >= yesterdayStart) return "yesterday";
  return "earlier";
}

function groupLabel(group: TimeGroup): string {
  if (group === "today") return assistantText.today;
  if (group === "yesterday") return assistantText.yesterday;
  return assistantText.earlier;
}

function sessionTime(value?: string): string {
  const at = parseTime(value);
  if (!at) return "";
  if (at.toDateString() === new Date().toDateString()) {
    return `${String(at.getHours()).padStart(2, "0")}:${String(at.getMinutes()).padStart(2, "0")}`;
  }
  return formatRelative(value);
}

function isImeConfirm(event: KeyboardEvent<HTMLInputElement>, lastCompositionEndAt: number | null): boolean {
  if (event.nativeEvent.isComposing || event.keyCode === 229) return true;
  return lastCompositionEndAt !== null && Math.abs(event.nativeEvent.timeStamp - lastCompositionEndAt) < 50;
}

export function useChatHistorySubnav(enabled: boolean) {
  const registerSubnav = useContext(RegisterSubnavToggleContext);
  const [dockedOpen, setDockedOpen] = useState(readInitialHistoryOpen);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const dockedViewport = useSyncExternalStore(subscribeToViewport, isDockedViewport, () => false);

  useEffect(() => {
    if (!drawerOpen) return;
    const wide = window.matchMedia(subnavMediaQuery);
    const dock = () => {
      if (wide.matches) setDrawerOpen(false);
    };
    wide.addEventListener("change", dock);
    return () => wide.removeEventListener("change", dock);
  }, [drawerOpen]);

  useEffect(() => {
    if (!drawerOpen) return;
    const onEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      const hasOverlay = Array.from(
        document.querySelectorAll('[data-state="open"][role="menu"], [role="alertdialog"], [role="dialog"]'),
      ).some((el) => !el.hasAttribute("data-history-drawer"));
      if (hasOverlay) return;
      setDrawerOpen(false);
    };
    window.addEventListener("keydown", onEscape);
    return () => window.removeEventListener("keydown", onEscape);
  }, [drawerOpen]);

  const toggleSubnav = useCallback(() => {
    if (isDockedViewport()) {
      setDockedOpen((current) => {
        const next = !current;
        writeStoredHistoryOpen(next);
        return next;
      });
    } else {
      setDrawerOpen((current) => !current);
    }
  }, []);

  useEffect(() => {
    if (!enabled) return;
    const onKeyDown = (event: globalThis.KeyboardEvent) => {
      if (!isPrimaryModifier(event) || !event.shiftKey || event.altKey || event.isComposing) return;
      if (event.code !== "Backslash" && event.key !== "\\" && event.key !== "|") return;
      event.preventDefault();
      toggleSubnav();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [enabled, toggleSubnav]);

  const closeDrawer = useCallback(() => setDrawerOpen(false), []);

  const subnavControl = useMemo(
    () => ({
      label: () => assistantText.toggleHistory,
      open: dockedViewport ? dockedOpen : drawerOpen,
      toggle: toggleSubnav,
      closeDrawer,
    }),
    [dockedViewport, dockedOpen, drawerOpen, toggleSubnav, closeDrawer],
  );

  useEffect(() => {
    if (!enabled) return;
    registerSubnav(subnavControl);
    return () => registerSubnav(undefined);
  }, [enabled, registerSubnav, subnavControl]);

  return { dockedOpen: dockedViewport && dockedOpen, drawerOpen: !dockedViewport && drawerOpen, setDrawerOpen };
}

export function InlineSessionTitle({
  sessionID,
  title,
  editing,
  onStartEdit,
  onCancel,
  onCommit,
  className,
}: {
  sessionID: string;
  title: string;
  editing: boolean;
  onStartEdit: () => void;
  onCancel: () => void;
  onCommit: (next: string) => Promise<void>;
  className?: string;
}) {
  const [draft, setDraft] = useState(title);
  const [saving, setSaving] = useState(false);
  const lastCompEnd = useRef<number | null>(null);
  const submitting = useRef(false);
  const wasEditing = useRef(false);

  useEffect(() => {
    onCancel();
  }, [sessionID, onCancel]);

  useEffect(() => {
    if (editing && !wasEditing.current) {
      setDraft(title);
    }
    wasEditing.current = editing;
  }, [editing, title]);

  async function save(raw: string) {
    if (submitting.current) return;
    const trimmed = raw.trim();
    if (!trimmed || trimmed === title) {
      onCancel();
      return;
    }
    submitting.current = true;
    setSaving(true);
    try {
      await onCommit(trimmed);
    } finally {
      submitting.current = false;
      setSaving(false);
    }
  }

  if (!editing) {
    return (
      <button
        type="button"
        onClick={onStartEdit}
        title={assistantText.renameConversation}
        className={cn(
          "app-no-drag block max-w-full cursor-text truncate rounded-control px-1 text-left text-sm font-semibold text-foreground hover:bg-hover",
          className,
        )}
      >
        {title}
      </button>
    );
  }

  return (
    <input
      autoFocus
      type="text"
      aria-label={assistantText.renameConversation}
      disabled={saving}
      value={draft}
      onFocus={(e) => e.currentTarget.select()}
      onChange={(e) => setDraft(e.target.value)}
      onCompositionEnd={(e) => {
        lastCompEnd.current = e.nativeEvent.timeStamp;
      }}
      onBlur={(e) => void save(e.currentTarget.value)}
      onKeyDown={(e) => {
        if (e.key === "Escape") {
          e.preventDefault();
          onCancel();
        } else if (e.key === "Enter") {
          e.preventDefault();
          if (!isImeConfirm(e, lastCompEnd.current)) void save(e.currentTarget.value);
        }
      }}
      className="app-no-drag h-6 w-52 max-w-full rounded-control border border-primary/60 bg-background px-1.5 text-sm font-semibold text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
    />
  );
}

function SessionRow({
  session,
  selected,
  indented = false,
  bot,
  onNavigate,
  onRename,
  onDelete,
}: {
  session: ChatSessionItem;
  selected: boolean;
  indented?: boolean;
  bot?: Bot;
  onNavigate?: () => void;
  onRename: (session: ChatSessionItem, name: string) => Promise<void>;
  onDelete: (session: ChatSessionItem) => void;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [saving, setSaving] = useState(false);
  const lastCompEnd = useRef<number | null>(null);
  const submitting = useRef(false);
  const title = sessionDisplayTitle(session);

  function startEdit() {
    setDraft(session.name || session.content || "");
    setEditing(true);
  }

  async function save(raw: string) {
    if (submitting.current) return;
    const trimmed = raw.trim();
    if (!trimmed || trimmed === (session.name || "")) {
      setEditing(false);
      return;
    }
    submitting.current = true;
    setSaving(true);
    try {
      await onRename(session, trimmed);
      setEditing(false);
    } finally {
      submitting.current = false;
      setSaving(false);
    }
  }

  if (editing) {
    return (
      <div className={cn("flex h-[30px] items-center px-1.5", indented && "pl-8")}>
        <input
          autoFocus
          type="text"
          aria-label={assistantText.renameConversation}
          disabled={saving}
          value={draft}
          onFocus={(e) => e.currentTarget.select()}
          onChange={(e) => setDraft(e.target.value)}
          onCompositionEnd={(e) => {
            lastCompEnd.current = e.nativeEvent.timeStamp;
          }}
          onBlur={(e) => void save(e.currentTarget.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              e.preventDefault();
              e.stopPropagation();
              setEditing(false);
            } else if (e.key === "Enter") {
              e.preventDefault();
              if (!isImeConfirm(e, lastCompEnd.current)) void save(e.currentTarget.value);
            }
          }}
          className="h-7 w-full rounded-control border border-primary/60 bg-background px-2 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
        />
      </div>
    );
  }

  return (
    <div
      className={cn(
        "group relative flex h-[30px] items-center rounded-[7px] text-[13px] transition-colors",
        selected ? "sidebar-active font-medium text-foreground" : "text-muted-foreground hover:bg-hover hover:text-foreground",
      )}
    >
      <Link
        to="/assistant/$sessionID"
        params={{ sessionID: session.id }}
        onClick={onNavigate}
        aria-current={selected ? "page" : undefined}
        className={cn("flex h-full min-w-0 flex-1 items-center gap-2 pr-2", indented ? "pl-8" : "pl-2")}
      >
        {bot && <BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="xs" />}
        <span className={cn("min-w-0 flex-1 truncate", selected ? "font-medium text-foreground" : "text-sidebar-foreground")} title={title}>
          {title}
        </span>
        <span className="inline-flex shrink-0 items-center text-[11px] text-faint group-focus-within:opacity-0 group-hover:opacity-0">
          {session.running ? (
            <span
              aria-label={assistantText.running}
              title={assistantText.running}
              className="size-1.5 animate-pulse rounded-full bg-muted-foreground"
            />
          ) : (
            session.lastMessageTime && <span className="tabular">{sessionTime(session.lastMessageTime)}</span>
          )}
        </span>
      </Link>
      <div className="pointer-events-none absolute right-1 flex items-center opacity-0 transition-opacity group-focus-within:pointer-events-auto group-focus-within:opacity-100 group-hover:pointer-events-auto group-hover:opacity-100">
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={assistantText.sessionActions}
              className="size-6 text-muted-foreground hover:bg-active hover:text-foreground"
            >
              <Ellipsis className="size-3.5" aria-hidden />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onSelect={startEdit}>
              <Pencil className="size-3.5" aria-hidden />
              {assistantText.rename}
            </DropdownMenuItem>
            <DropdownMenuItem destructive onSelect={() => onDelete(session)}>
              <Trash2 className="size-3.5" aria-hidden />
              {assistantText.delete}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    </div>
  );
}

function BotAgentRow({
  bot,
  expanded,
  highlightedNew,
  selectedSessionID,
  selectedSession,
  onToggle,
  onNavigate,
  onRenameSession,
  onRequestDelete,
}: {
  bot: Bot;
  expanded: boolean;
  highlightedNew: boolean;
  selectedSessionID?: string;
  selectedSession?: ChatSessionItem;
  onToggle: () => void;
  onNavigate?: () => void;
  onRenameSession: (session: ChatSessionItem, name: string) => Promise<void>;
  onRequestDelete: (session: ChatSessionItem) => void;
}) {
  const pageTracker = useRef(new CursorTracker("after"));
  const botSessions = useInfiniteQuery({
    queryKey: chatKeys.botSessions(bot.id),
    initialPageParam: undefined as string | undefined,
    enabled: expanded,
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<Page<ChatSessionItem>>(
        client.GET("/api/v1/chat/sessions", {
          params: { query: { after: pageParam, limit: 20, botID: bot.id } },
        }),
      );
      if (!pageParam) pageTracker.current.reset();
      return pageTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const items = botSessions.data?.pages.flatMap((p) => p.items ?? []) ?? [];
  const pinnedSelected =
    expanded &&
    selectedSessionID &&
    selectedSession &&
    selectedSession.id === selectedSessionID &&
    selectedSession.botID === bot.id &&
    !items.some((item) => item.id === selectedSessionID)
      ? selectedSession
      : undefined;
  const displayItems = pinnedSelected ? [...items, pinnedSelected] : items;
  const newLabel = formatMessage(assistantText.newChatWithBot, { name: bot.name });

  return (
    <div data-agent-bot-row={bot.id} className="flex flex-col gap-0.5">
      <div
        className={cn(
          "group/bot flex h-8 items-center rounded-[7px] transition-colors hover:bg-hover",
          highlightedNew && "sidebar-active",
        )}
      >
        <button
          type="button"
          aria-expanded={expanded}
          onClick={onToggle}
          className="flex h-full min-w-0 flex-1 items-center gap-2 pr-1 pl-1.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <ChevronRight
            className={cn("size-3 shrink-0 text-faint transition-transform duration-150", expanded && "rotate-90")}
            aria-hidden
          />
          <BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="sm" />
          <span
            className={cn(
              "min-w-0 flex-1 truncate text-[13px] font-medium",
              bot.enabled ? "text-foreground" : "text-faint",
            )}
          >
            {bot.name}
          </span>
        </button>
        {bot.enabled && (
          <Link
            to="/assistant"
            search={{ botID: bot.id }}
            onClick={onNavigate}
            aria-label={newLabel}
            title={newLabel}
            className="mr-1 grid size-[26px] shrink-0 place-items-center rounded-[6px] text-muted-foreground opacity-0 transition-opacity group-focus-within/bot:opacity-100 group-hover/bot:opacity-100 hover:bg-active hover:text-foreground focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
          >
            <Plus className="size-3.5" aria-hidden />
          </Link>
        )}
      </div>

      {expanded && (
        <div className="flex flex-col gap-0.5">
          {botSessions.isPending && <Skeleton className="my-0.5 ml-8 h-6" />}
          {botSessions.error && <LoadError resource="sessions" error={botSessions.error} onRetry={() => retryPage(botSessions)} />}
          {!botSessions.isPending && !botSessions.error && displayItems.length === 0 && (
            <p className="py-1 pl-8 text-xs text-faint">{assistantText.noBotConversations}</p>
          )}
          {displayItems.map((session) => (
            <SessionRow
              key={session.id}
              session={session}
              selected={session.id === selectedSessionID}
              indented
              onNavigate={onNavigate}
              onRename={onRenameSession}
              onDelete={onRequestDelete}
            />
          ))}
          {botSessions.hasNextPage && (
            <Button
              variant="ghost"
              size="sm"
              className="mt-0.5 h-7 justify-start pl-8 text-xs text-muted-foreground"
              disabled={botSessions.isFetchingNextPage}
              onClick={() => botSessions.fetchNextPage()}
            >
              {assistantText.loadMore}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

export function ChatHistorySidebar({
  selected,
  selectedBotID,
  selectedSession,
  onNavigate,
  onRenameSession,
  onRequestDelete,
}: {
  selected?: string;
  selectedBotID?: string;
  selectedSession?: ChatSessionItem;
  onNavigate?: () => void;
  onRenameSession: (session: ChatSessionItem, name: string) => Promise<void>;
  onRequestDelete: (session: ChatSessionItem) => void;
}) {
  const [keyword, setKeyword] = useState("");
  const [debounced, setDebounced] = useState("");
  const [expandedBots, setExpandedBots] = useState<Record<string, boolean>>({});
  const generalTracker = useRef(new CursorTracker("after"));
  const searchTracker = useRef(new CursorTracker("after"));

  const botsQuery = useBots(true);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const botsByID = useMemo(() => new Map(bots.map((bot) => [bot.id, bot])), [bots]);

  useEffect(() => {
    if (!selectedBotID) return;
    setExpandedBots((prev) => (prev[selectedBotID] ? prev : { ...prev, [selectedBotID]: true }));
  }, [selectedBotID]);

  useEffect(() => {
    const trimmed = keyword.trim();
    if (!trimmed) {
      setDebounced("");
      return;
    }
    const timer = window.setTimeout(() => setDebounced(trimmed), 150);
    return () => window.clearTimeout(timer);
  }, [keyword]);

  const generalSessions = useInfiniteQuery({
    queryKey: chatKeys.generalSessions(),
    initialPageParam: undefined as string | undefined,
    enabled: !debounced,
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<Page<ChatSessionItem>>(
        client.GET("/api/v1/chat/sessions", {
          params: { query: { after: pageParam, limit: 100, general: true } },
        }),
      );
      if (!pageParam) generalTracker.current.reset();
      return generalTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const searchSessions = useInfiniteQuery({
    queryKey: chatKeys.searchSessions(debounced),
    initialPageParam: undefined as string | undefined,
    enabled: Boolean(debounced),
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<Page<ChatSessionItem>>(
        client.GET("/api/v1/chat/sessions", {
          params: { query: { after: pageParam, limit: 100, keyword: debounced } },
        }),
      );
      if (!pageParam) searchTracker.current.reset();
      return searchTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const generalItems = useMemo(
    () => generalSessions.data?.pages.flatMap((p) => p.items ?? []) ?? [],
    [generalSessions.data],
  );
  const searchItems = useMemo(
    () => searchSessions.data?.pages.flatMap((p) => p.items ?? []) ?? [],
    [searchSessions.data],
  );

  const groupedGeneral = useMemo(() => {
    const buckets: Record<TimeGroup, ChatSessionItem[]> = { today: [], yesterday: [], earlier: [] };
    for (const item of generalItems) buckets[sessionTimeGroup(item.lastMessageTime)].push(item);
    return (["today", "yesterday", "earlier"] as const)
      .filter((key) => buckets[key].length > 0)
      .map((group) => ({ group, items: buckets[group] }));
  }, [generalItems]);

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-sidebar text-sidebar-foreground">
      <div className="flex h-[34px] shrink-0 items-center gap-1 border-b border-border-subtle px-2">
        <div className="relative flex min-w-0 flex-1 items-center">
          <Search className="pointer-events-none absolute left-1.5 size-3.5 text-faint" aria-hidden />
          <input
            type="search"
            aria-label={assistantText.searchConversations}
            placeholder={assistantText.searchConversations}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            className="h-6 w-full min-w-0 rounded-control bg-transparent pr-5 pl-6 text-xs text-foreground outline-none placeholder:text-faint focus:bg-background/80"
          />
          {keyword && (
            <button
              type="button"
              aria-label={assistantText.clear}
              onClick={() => setKeyword("")}
              className="absolute right-1 rounded p-0.5 text-faint hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </button>
          )}
        </div>
        <Button
          asChild
          variant="ghost"
          size="icon-sm"
          aria-label={assistantText.newConversation}
          title={assistantText.newConversation}
          className="size-6 shrink-0 text-muted-foreground hover:text-foreground"
        >
          <Link to="/assistant" onClick={onNavigate}>
            <Plus className="size-3.5" aria-hidden />
          </Link>
        </Button>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto p-1.5">
        {debounced ? (
          <>
            {searchSessions.isPending && Array.from({ length: 4 }, (_, i) => <Skeleton key={i} className="m-1 h-7" />)}
            {searchSessions.error && <LoadError resource="sessions" error={searchSessions.error} onRetry={() => retryPage(searchSessions)} />}
            {!searchSessions.isPending && !searchItems.length && (
              <p className="px-3 py-6 text-center text-xs text-muted-foreground">
                {assistantText.noMatchingConversations}
              </p>
            )}
            <div className="space-y-0.5">
              {searchItems.map((session) => (
                <SessionRow
                  key={session.id}
                  session={session}
                  selected={session.id === selected}
                  bot={session.botID ? botsByID.get(session.botID) : undefined}
                  onNavigate={onNavigate}
                  onRename={onRenameSession}
                  onDelete={onRequestDelete}
                />
              ))}
            </div>
            {searchSessions.hasNextPage && (
              <Button
                variant="ghost"
                size="sm"
                className="mt-1 w-full"
                disabled={searchSessions.isFetchingNextPage}
                onClick={() => searchSessions.fetchNextPage()}
              >
                {assistantText.loadMore}
              </Button>
            )}
          </>
        ) : (
          <>
            {bots.length > 0 && (
              <div data-agents-section="">
                <p className="px-2 pt-1 pb-1 text-xs text-faint">{assistantText.agentsSection}</p>
                <div className="flex flex-col gap-0.5">
                  {bots.map((bot) => (
                    <BotAgentRow
                      key={bot.id}
                      bot={bot}
                      expanded={Boolean(expandedBots[bot.id])}
                      highlightedNew={!selected && selectedBotID === bot.id}
                      selectedSessionID={selected}
                      selectedSession={selectedSession}
                      onToggle={() =>
                        setExpandedBots((prev) => ({ ...prev, [bot.id]: !prev[bot.id] }))
                      }
                      onNavigate={onNavigate}
                      onRenameSession={onRenameSession}
                      onRequestDelete={onRequestDelete}
                    />
                  ))}
                </div>
                <div className="mx-2 my-2 h-px bg-border-subtle" />
              </div>
            )}

            {generalSessions.isPending && Array.from({ length: 6 }, (_, i) => <Skeleton key={i} className="m-1 h-7" />)}
            {generalSessions.error && <LoadError resource="sessions" error={generalSessions.error} onRetry={() => retryPage(generalSessions)} />}
            {!generalSessions.isPending && !generalItems.length && (
              <p className="px-3 py-6 text-center text-xs text-muted-foreground">
                {assistantText.noConversationsYet}
              </p>
            )}
            {groupedGeneral.map(({ group, items: rows }) => (
              <div key={group} className="mb-2 last:mb-0">
                <p className="px-2 pt-1.5 pb-1 text-xs text-faint">{groupLabel(group)}</p>
                <div className="space-y-0.5">
                  {rows.map((session) => (
                    <SessionRow
                      key={session.id}
                      session={session}
                      selected={session.id === selected}
                      onNavigate={onNavigate}
                      onRename={onRenameSession}
                      onDelete={onRequestDelete}
                    />
                  ))}
                </div>
              </div>
            ))}
            {generalSessions.hasNextPage && (
              <Button
                variant="ghost"
                size="sm"
                className="mt-1 w-full"
                disabled={generalSessions.isFetchingNextPage}
                onClick={() => generalSessions.fetchNextPage()}
              >
                {assistantText.loadMore}
              </Button>
            )}
          </>
        )}
      </div>
    </div>
  );
}
