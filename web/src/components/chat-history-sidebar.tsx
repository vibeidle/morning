import { useInfiniteQuery, type InfiniteData } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRight, Ellipsis, MessageSquare, Pencil, Search, SquarePen, Trash2, X } from "lucide-react";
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
const QUICK_BOTS_LIMIT = 4;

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

/** sessionTime formats same-day timestamps as HH:mm and older dates with compact relative formatting. */
export function sessionTime(value?: string): string {
  const at = parseTime(value);
  if (!at) return "";
  if (at.toDateString() === new Date().toDateString()) {
    return `${String(at.getHours()).padStart(2, "0")}:${String(at.getMinutes()).padStart(2, "0")}`;
  }
  return formatRelative(value);
}

/**
 * sortBotsForQuickSection orders enabled Bots ahead of disabled Bots,
 * sorting each partition by latest activity in the loaded mixed timeline and then by API order.
 */
export function sortBotsForQuickSection(bots: readonly Bot[], sessions: readonly ChatSessionItem[]): Bot[] {
  const latestByBot = new Map<string, number>();
  for (const session of sessions) {
    if (!session.botID) continue;
    const ts = parseTime(session.lastMessageTime)?.getTime() ?? 0;
    const prev = latestByBot.get(session.botID) ?? -1;
    if (ts > prev) latestByBot.set(session.botID, ts);
  }
  const indexByID = new Map(bots.map((bot, index) => [bot.id, index]));
  return [...bots].sort((a, b) => {
    if (a.enabled !== b.enabled) return a.enabled ? -1 : 1;
    const ta = latestByBot.get(a.id) ?? -1;
    const tb = latestByBot.get(b.id) ?? -1;
    if (ta !== tb) return tb - ta;
    return (indexByID.get(a.id) ?? 0) - (indexByID.get(b.id) ?? 0);
  });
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
  bot,
  onNavigate,
  onRename,
  onDelete,
}: {
  session: ChatSessionItem;
  selected: boolean;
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
      <div className="flex h-7 items-center px-1">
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
          className="h-7 w-full rounded-control border border-primary/60 bg-background px-2 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
        />
      </div>
    );
  }

  return (
    <div
      data-chat-session-row={session.id}
      className={cn(
        "group relative flex h-7 items-center rounded-control text-xs transition-colors",
        selected ? "sidebar-active font-medium text-foreground" : "text-sidebar-foreground hover:bg-hover hover:text-foreground",
      )}
    >
      <Link
        to="/assistant/$sessionID"
        params={{ sessionID: session.id }}
        onClick={onNavigate}
        aria-current={selected ? "page" : undefined}
        className="flex h-full min-w-0 flex-1 items-center gap-2 px-2 outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <span className="inline-flex size-[18px] shrink-0 items-center justify-center">
          {session.botID ? (
            <BotAvatar
              id={bot?.id || session.botID}
              avatar={bot?.avatar}
              name={bot?.name || session.botID}
              disabled={bot ? !bot.enabled : false}
              size="xs"
            />
          ) : (
            <MessageSquare className="size-3.5 text-muted-foreground opacity-70" aria-hidden />
          )}
        </span>
        <span className={cn("min-w-0 flex-1 truncate", selected ? "font-medium text-foreground" : "text-sidebar-foreground")} title={title}>
          {title}
        </span>
        <span className="inline-flex shrink-0 items-center text-[11px] text-muted-foreground group-focus-within:opacity-0 group-hover:opacity-0">
          {session.running ? (
            <span className="inline-flex items-center gap-1 text-success">
              <span
                aria-label={assistantText.running}
                title={assistantText.running}
                className="size-1.5 animate-pulse rounded-full bg-success"
              />
              <span>{assistantText.replying}</span>
            </span>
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
  const [searchOpen, setSearchOpen] = useState(false);
  const [keyword, setKeyword] = useState("");
  const [debounced, setDebounced] = useState("");
  const [expandedAllBots, setExpandedAllBots] = useState(false);
  const mixedTracker = useRef(new CursorTracker("after"));
  const searchTracker = useRef(new CursorTracker("after"));

  const botsQuery = useBots(true);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const botsByID = useMemo(() => new Map(bots.map((bot) => [bot.id, bot])), [bots]);

  useEffect(() => {
    const trimmed = keyword.trim();
    if (!trimmed) {
      setDebounced("");
      return;
    }
    const timer = window.setTimeout(() => setDebounced(trimmed), 150);
    return () => window.clearTimeout(timer);
  }, [keyword]);

  const mixedSessions = useInfiniteQuery({
    queryKey: chatKeys.mixedSessions(),
    initialPageParam: undefined as string | undefined,
    enabled: !debounced,
    queryFn: async ({ pageParam, signal }) => {
      const page = await unwrap<Page<ChatSessionItem>>(
        client.GET("/api/v1/chat/sessions", {
          params: { query: { after: pageParam, limit: 100 } },
          signal,
        }),
      );
      if (!pageParam) mixedTracker.current.reset();
      return mixedTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const searchSessions = useInfiniteQuery({
    queryKey: chatKeys.searchSessions(debounced),
    initialPageParam: undefined as string | undefined,
    enabled: Boolean(debounced),
    queryFn: async ({ pageParam, signal }) => {
      const page = await unwrap<Page<ChatSessionItem>>(
        client.GET("/api/v1/chat/sessions", {
          params: { query: { after: pageParam, limit: 100, keyword: debounced } },
          signal,
        }),
      );
      if (!pageParam) searchTracker.current.reset();
      return searchTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const mixedItems = useMemo(
    () => mixedSessions.data?.pages.flatMap((p) => p.items ?? []) ?? [],
    [mixedSessions.data],
  );
  const displayMixedItems = useMemo(() => {
    if (
      selected &&
      selectedSession &&
      selectedSession.id === selected &&
      !mixedItems.some((item) => item.id === selected)
    ) {
      return [...mixedItems, selectedSession];
    }
    return mixedItems;
  }, [mixedItems, selected, selectedSession]);

  const searchItems = useMemo(
    () => searchSessions.data?.pages.flatMap((p) => p.items ?? []) ?? [],
    [searchSessions.data],
  );

  const sortedBots = useMemo(() => sortBotsForQuickSection(bots, displayMixedItems), [bots, displayMixedItems]);
  const visibleBots = expandedAllBots ? sortedBots : sortedBots.slice(0, QUICK_BOTS_LIMIT);
  const hasMoreBots = sortedBots.length > QUICK_BOTS_LIMIT;

  const groupedMixed = useMemo(() => {
    const buckets: Record<TimeGroup, ChatSessionItem[]> = { today: [], yesterday: [], earlier: [] };
    for (const item of displayMixedItems) buckets[sessionTimeGroup(item.lastMessageTime)].push(item);
    return (["today", "yesterday", "earlier"] as const)
      .filter((key) => buckets[key].length > 0)
      .map((group) => ({ group, items: buckets[group] }));
  }, [displayMixedItems]);

  const closeSearch = () => {
    setKeyword("");
    setDebounced("");
    setSearchOpen(false);
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-sidebar text-sidebar-foreground">
      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto overscroll-contain px-2 pt-3 pb-6">
        {searchOpen || keyword ? (
          <div
            data-chat-search-row=""
            className="flex h-7 shrink-0 items-center gap-1.5 rounded-control bg-background px-2 pr-1 ring-1 ring-ring"
          >
            <Search className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            <input
              autoFocus
              type="search"
              aria-label={assistantText.searchConversations}
              placeholder={assistantText.searchConversations}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  e.preventDefault();
                  e.stopPropagation();
                  closeSearch();
                }
              }}
              className="min-w-0 flex-1 bg-transparent text-xs text-foreground outline-none placeholder:text-faint"
            />
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={assistantText.clearAndExitSearch}
              title={assistantText.clearAndExitSearch}
              onClick={closeSearch}
              className="size-5 shrink-0 text-muted-foreground hover:bg-hover hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </Button>
          </div>
        ) : (
          <div data-chat-top-row="" className="flex shrink-0 items-center gap-1">
            <Link
              to="/assistant"
              onClick={onNavigate}
              className="flex h-7 min-w-0 flex-1 items-center gap-2 rounded-control border border-input bg-transparent px-2 text-xs font-medium text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
            >
              <span className="inline-flex size-[18px] shrink-0 items-center justify-center text-muted-foreground">
                <SquarePen className="size-3.5" aria-hidden />
              </span>
              <span className="truncate">{assistantText.newConversation}</span>
            </Link>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={assistantText.searchSessions}
              title={assistantText.searchSessions}
              onClick={() => setSearchOpen(true)}
              className="size-7 shrink-0 text-muted-foreground hover:bg-hover hover:text-foreground"
            >
              <Search className="size-3.5" aria-hidden />
            </Button>
          </div>
        )}

        {debounced ? (
          <section className="flex flex-col gap-0.5" aria-label={assistantText.searchResults}>
            <div className="px-2 pb-1 text-[11px] font-medium text-muted-foreground">
              {assistantText.searchResults}
            </div>
            {searchSessions.isPending && Array.from({ length: 4 }, (_, i) => <Skeleton key={i} className="my-0.5 h-7" />)}
            {searchSessions.error && <LoadError resource="sessions" error={searchSessions.error} onRetry={() => retryPage(searchSessions)} />}
            {!searchSessions.isPending && !searchItems.length && (
              <p className="px-2 py-4 text-center text-xs text-muted-foreground">
                {assistantText.noMatchingConversations}
              </p>
            )}
            <div className="flex flex-col gap-0.5">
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
                className="mt-1 w-full text-xs text-muted-foreground"
                disabled={searchSessions.isFetchingNextPage}
                onClick={() => searchSessions.fetchNextPage()}
              >
                {assistantText.loadMore}
              </Button>
            )}
          </section>
        ) : (
          <>
            {sortedBots.length > 0 && (
              <section data-agents-section="" aria-label={assistantText.botsSection} className="flex flex-col gap-0.5">
                <div className="px-2 pb-1 text-[11px] font-medium text-muted-foreground">
                  {assistantText.botsSection}
                </div>
                {visibleBots.map((bot) => {
                  const highlightedNew = !selected && selectedBotID === bot.id;
                  return (
                    <Link
                      key={bot.id}
                      to="/assistant"
                      search={{ botID: bot.id }}
                      onClick={onNavigate}
                      data-agent-bot-row={bot.id}
                      aria-current={highlightedNew ? "page" : undefined}
                      className={cn(
                        "flex h-7 items-center gap-2 rounded-control px-2 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        highlightedNew
                          ? "sidebar-active font-medium text-foreground"
                          : bot.enabled
                            ? "text-sidebar-foreground hover:bg-hover hover:text-foreground"
                            : "text-muted-foreground hover:bg-hover hover:text-foreground",
                      )}
                    >
                      <span className="inline-flex size-[18px] shrink-0 items-center justify-center">
                        <BotAvatar id={bot.id} avatar={bot.avatar} name={bot.name} disabled={!bot.enabled} size="xs" />
                      </span>
                      <span className={cn("min-w-0 flex-1 truncate", !bot.enabled && "text-muted-foreground")}>
                        {bot.name}
                      </span>
                      {!bot.enabled && (
                        <span className="shrink-0 text-[11px] text-muted-foreground">
                          {assistantText.botDisabledStatus}
                        </span>
                      )}
                    </Link>
                  );
                })}
                {hasMoreBots && (
                  <button
                    type="button"
                    data-chat-bots-toggle=""
                    aria-expanded={expandedAllBots}
                    onClick={() => setExpandedAllBots((prev) => !prev)}
                    className="flex h-7 w-full items-center gap-2 rounded-control px-2 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                  >
                    <span className="inline-flex size-[18px] shrink-0 items-center justify-center">
                      <ChevronRight
                        className={cn("size-3.5 transition-transform duration-150", expandedAllBots && "rotate-90")}
                        aria-hidden
                      />
                    </span>
                    <span className="truncate">
                      {expandedAllBots
                        ? assistantText.collapseBots
                        : formatMessage(assistantText.allNBots, { count: sortedBots.length })}
                    </span>
                  </button>
                )}
              </section>
            )}

            {mixedSessions.isPending && Array.from({ length: 6 }, (_, i) => <Skeleton key={i} className="my-0.5 h-7" />)}
            {mixedSessions.error && <LoadError resource="sessions" error={mixedSessions.error} onRetry={() => retryPage(mixedSessions)} />}
            {!mixedSessions.isPending && !displayMixedItems.length && (
              <p className="px-2 py-4 text-center text-xs text-muted-foreground">
                {assistantText.noConversationsYet}
              </p>
            )}
            {groupedMixed.map(({ group, items: rows }) => (
              <section key={group} data-chat-time-group={group} className="flex flex-col gap-0.5">
                <div className="px-2 pb-1 text-[11px] font-medium text-muted-foreground">
                  {groupLabel(group)}
                </div>
                {rows.map((session) => (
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
              </section>
            ))}
            {mixedSessions.hasNextPage && (
              <Button
                variant="ghost"
                size="sm"
                className="mt-1 w-full text-xs text-muted-foreground"
                disabled={mixedSessions.isFetchingNextPage}
                onClick={() => mixedSessions.fetchNextPage()}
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
