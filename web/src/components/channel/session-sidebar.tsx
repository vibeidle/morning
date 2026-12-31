import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Archive, BellOff, Bot, ChevronDown, ChevronRight, Folder, ListFilter, Loader2, Megaphone, MessagesSquare, MoreHorizontal, Pin, Search, SlidersHorizontal, User, Users, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { FunctionInput, objectInputErrors, type InputProblem, type InputSchema } from "@/components/function-input";
import { PluginIcon } from "@/components/plugins/plugin-icon";
import { SourceAvatar } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import { EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger, Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, unwrap, type Channel, type Contact, type Group, type Page, type Schemas, type Session } from "@/lib/api";
import { channelKeys, deriveChannelTraits, useChannelTraits } from "@/lib/channels";
import { readSessionPage, resetLatestMessageWindow, sessionCwd, sessionPreview, sessionsKey, sessionTitle } from "@/lib/chat-history";
import { chatLink } from "@/lib/chat-link";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { compact, CursorTracker, retryPage } from "@/lib/query";
import { resolveSessionChatType, sessionPayloadOf, type SessionChatType } from "@/lib/session-payload";
import { cn, formatRelative, parseTime } from "@/lib/utils";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

type ChannelTool = Schemas["http.ChannelToolSpecResp"];

type SchemaProperty = {
  type?: string;
  title?: string;
  enum?: unknown[];
};

type FilterSchema = {
  properties: Record<string, SchemaProperty>;
  raw: InputSchema;
};

/** canonicalFilterJSON encodes nonempty filter entries with lexicographically sorted keys. */
export function canonicalFilterJSON(values: Record<string, unknown>): string {
  const keys = Object.keys(values)
    .filter((k) => {
      const v = values[k];
      return v !== undefined && v !== null && v !== "";
    })
    .sort();
  if (!keys.length) return "";
  const sorted: Record<string, unknown> = {};
  for (const key of keys) sorted[key] = values[key];
  return JSON.stringify(sorted);
}

function extractSessionFilterSchema(tools?: ChannelTool[]): FilterSchema | undefined {
  const sessionList = tools?.find((item) => item.name === "session.list");
  const root = sessionList?.inputSchema as { properties?: Record<string, unknown> } | undefined;
  const filterNode = root?.properties?.filter as { properties?: Record<string, SchemaProperty>; type?: string } | undefined;
  const props = filterNode?.properties;
  if (!props || typeof props !== "object" || Object.keys(props).length === 0) return undefined;
  return {
    properties: props,
    raw: filterNode as InputSchema,
  };
}

function pathBasename(path: string): string {
  const trimmed = path.replace(/\/+$/, "");
  const parts = trimmed.split("/").filter(Boolean);
  return parts.at(-1) || path;
}

function pathParent(path: string): string {
  const trimmed = path.replace(/\/+$/, "");
  const idx = trimmed.lastIndexOf("/");
  if (idx <= 0) return "";
  return trimmed.slice(0, idx);
}

function CwdFilterChip({
  value,
  options,
  onChange,
}: {
  value?: string;
  options: string[];
  onChange: (next?: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [manual, setManual] = useState("");

  if (value) {
    return (
      <span className="inline-flex h-6 max-w-full items-center gap-1 rounded-pill border border-primary/30 bg-primary-soft/50 px-2 text-[11px] font-medium text-foreground">
        <Folder className="size-3 shrink-0 text-primary" aria-hidden />
        <span className="truncate" title={value}>{pathBasename(value)}</span>
        <button
          type="button"
          aria-label={chatText.clearFilters}
          onClick={() => onChange(undefined)}
          className="shrink-0 rounded-full p-0.5 text-muted-foreground hover:text-foreground"
        >
          <X className="size-3" aria-hidden />
        </button>
      </span>
    );
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          className="inline-flex h-6 shrink-0 items-center gap-1 rounded-pill border border-border-subtle bg-card/70 px-2 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
        >
          <Folder className="size-3 shrink-0" aria-hidden />
          <span>{chatText.filterByDirectory}</span>
          <ChevronDown className="size-3 shrink-0" aria-hidden />
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-72 p-2">
        <form
          className="flex gap-1.5"
          onSubmit={(event) => {
            event.preventDefault();
            const trimmed = manual.trim();
            if (!trimmed) return;
            onChange(trimmed);
            setManual("");
            setOpen(false);
          }}
        >
          <Input
            aria-label={chatText.filterByDirectory}
            placeholder={chatText.enterDirectoryPath}
            value={manual}
            onChange={(e) => setManual(e.target.value)}
            className="h-7 text-xs font-mono"
          />
          <Button type="submit" size="sm" variant="outline" disabled={!manual.trim()}>
            {chatText.apply}
          </Button>
        </form>
        {options.length > 0 && (
          <div className="mt-2 max-h-48 space-y-0.5 overflow-y-auto border-t pt-1.5">
            {options.map((dir) => {
              const parent = pathParent(dir);
              return (
                <button
                  key={dir}
                  type="button"
                  onClick={() => {
                    onChange(dir);
                    setOpen(false);
                  }}
                  className="flex w-full flex-col rounded-control px-2 py-1 text-left text-xs hover:bg-hover"
                >
                  <span className="truncate font-medium text-foreground">{pathBasename(dir)}</span>
                  {parent && <span className="truncate font-mono text-[11px] text-faint">{parent}</span>}
                </button>
              );
            })}
          </div>
        )}
      </PopoverContent>
    </Popover>
  );
}

function DirectoryEntityFilterChip({
  channelID,
  kind,
  value,
  label,
  onChange,
}: {
  channelID: string;
  kind: "contactID" | "groupID";
  value?: string;
  label?: string;
  onChange: (next?: string, nextLabel?: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [keyword, setKeyword] = useState("");
  const isContact = kind === "contactID";

  const contacts = useQuery({
    queryKey: channelKeys.contactsList(channelID, keyword),
    enabled: open && isContact,
    queryFn: () => unwrap<Page<Contact>>(client.GET("/api/v1/channels/{channelID}/contacts", {
      params: { path: { channelID }, query: compact({ keyword, limit: 50 }) },
    })),
  });
  const groups = useQuery({
    queryKey: channelKeys.groupsList(channelID, keyword),
    enabled: open && !isContact,
    queryFn: () => unwrap<Page<Group>>(client.GET("/api/v1/channels/{channelID}/groups", {
      params: { path: { channelID }, query: compact({ keyword, limit: 50 }) },
    })),
  });

  const Icon = isContact ? User : Users;
  const chipLabel = isContact ? chatText.filterByContact : chatText.filterByGroup;
  const items = isContact ? (contacts.data?.items ?? []) : (groups.data?.items ?? []);
  const pending = isContact ? contacts.isPending : groups.isPending;

  if (value) {
    return (
      <span className="inline-flex h-6 max-w-full items-center gap-1 rounded-pill border border-primary/30 bg-primary-soft/50 px-2 text-[11px] font-medium text-foreground">
        <Icon className="size-3 shrink-0 text-primary" aria-hidden />
        <span className="truncate">{label || value}</span>
        <button
          type="button"
          aria-label={chatText.clearFilters}
          onClick={() => onChange(undefined)}
          className="shrink-0 rounded-full p-0.5 text-muted-foreground hover:text-foreground"
        >
          <X className="size-3" aria-hidden />
        </button>
      </span>
    );
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          className="inline-flex h-6 shrink-0 items-center gap-1 rounded-pill border border-border-subtle bg-card/70 px-2 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
        >
          <Icon className="size-3 shrink-0" aria-hidden />
          <span>{chipLabel}</span>
          <ChevronDown className="size-3 shrink-0" aria-hidden />
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-64 p-2">
        <Input
          aria-label={chipLabel}
          placeholder={chipLabel}
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          className="h-7 text-xs"
        />
        <div className="mt-2 max-h-48 space-y-0.5 overflow-y-auto">
          {pending && <Skeleton className="h-14" />}
          {!pending && items.length === 0 && (
            <p className="px-2 py-3 text-center text-xs text-muted-foreground">{chatText.noMatchingConversations}</p>
          )}
          {items.map((entry) => {
            const title = entry.displayName || entry.name || entry.id;
            return (
              <button
                key={entry.id}
                type="button"
                onClick={() => {
                  onChange(entry.id, title);
                  setOpen(false);
                }}
                className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs hover:bg-hover"
              >
                <span className="min-w-0 flex-1 truncate text-foreground">{title}</span>
                {entry.remark && <span className="max-w-20 truncate text-[11px] text-faint">{entry.remark}</span>}
              </button>
            );
          })}
        </div>
      </PopoverContent>
    </Popover>
  );
}

function GenericFilterPopover({
  schema,
  values,
  onApply,
}: {
  schema: InputSchema;
  values: Record<string, unknown>;
  onApply: (next: Record<string, unknown>) => void;
}) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("{}");
  const [invalidFields, setInvalidFields] = useState<Record<string, InputProblem>>({});

  const openPopover = (nextOpen: boolean) => {
    if (nextOpen) {
      setText(JSON.stringify(values, null, 2));
      setInvalidFields({});
    }
    setOpen(nextOpen);
  };

  const validation = objectInputErrors(schema, text);
  const hasErrors = Object.keys(validation).length > 0 || Object.keys(invalidFields).length > 0;

  return (
    <Popover open={open} onOpenChange={openPopover}>
      <PopoverTrigger asChild>
        <button
          type="button"
          className="inline-flex h-6 shrink-0 items-center gap-1 rounded-pill border border-border-subtle bg-card/70 px-2 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
        >
          <SlidersHorizontal className="size-3 shrink-0" aria-hidden />
          <span>{chatText.filters}</span>
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-80 space-y-2 p-3">
        <FunctionInput
          schema={schema}
          text={text}
          onChange={setText}
          errors={validation}
          invalid={(path, err) => {
            setInvalidFields((prev) => {
              const next = { ...prev };
              if (err) next[path] = err;
              else delete next[path];
              return next;
            });
          }}
        />
        <div className="flex justify-end gap-1.5 pt-1">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => {
              onApply({});
              setOpen(false);
            }}
          >
            {chatText.clearFilters}
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={hasErrors}
            onClick={() => {
              try {
                const parsed = JSON.parse(text || "{}") as Record<string, unknown>;
                if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
                  onApply(parsed);
                  setOpen(false);
                }
              } catch {
                return;
              }
            }}
          >
            {chatText.apply}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}

export type SessionSidebarProps = {
  channelID: string;
  channel?: Channel;
  selectedSessionID?: string;
  filterValues: Record<string, unknown>;
  filterLabels: Record<string, string>;
  onFilterChange: (next: Record<string, unknown>, labels?: Record<string, string>) => void;
  quickKeyword: string;
  onQuickKeywordChange: (value: string) => void;
  onNavigate?: () => void;
  sessionMenuActions?: readonly { key: string; title: string; action: { icon?: Schemas["http.PluginIconResp"] } }[];
  onInvokeSessionAction?: (actionKey: string, sessionID: string) => void;
};

/**
 * SessionSidebar renders the persistent channel session list directly below the 44px
 * breadcrumb bar, with infinite cursor pagination, schema-driven session.list filter chips,
 * and zero fake "Overview" row.
 */
export function SessionSidebar({
  channelID,
  channel,
  selectedSessionID,
  filterValues,
  filterLabels,
  onFilterChange,
  quickKeyword,
  onQuickKeywordChange,
  onNavigate,
  sessionMenuActions,
  onInvokeSessionAction,
}: SessionSidebarProps) {
  useLocale();
  const queryClient = useQueryClient();
  const online = !!channel?.online;
  const localAgent = isLocalAgentChannelType(channel?.type);

  const { traits, toolsQuery } = useChannelTraits(channel);
  const toolsSettled = toolsQuery.isSuccess || toolsQuery.isError;
  const resolvedTraits = useMemo(
    () => (channel ? traits : deriveChannelTraits(undefined, toolsQuery.data, toolsQuery.isSuccess, toolsSettled)),
    [channel, traits, toolsQuery.data, toolsQuery.isSuccess, toolsSettled],
  );
  const filterSchema = useMemo(
    () => (online ? extractSessionFilterSchema(toolsQuery.data?.items) : undefined),
    [online, toolsQuery.data?.items],
  );

  const rawCanonicalFilter = useMemo(() => canonicalFilterJSON(filterValues), [filterValues]);
  const effectiveFilter = online ? rawCanonicalFilter : "";
  const filtersPausedOffline = !online && rawCanonicalFilter !== "";

  const tracker = useRef(new CursorTracker("after"));
  useEffect(() => {
    tracker.current.reset();
  }, [channelID, effectiveFilter]);

  const sessions = useInfiniteQuery({
    queryKey: sessionsKey(channelID, effectiveFilter),
    initialPageParam: undefined as string | undefined,
    enabled: Boolean(channelID && channel && resolvedTraits.hasSessions),
    staleTime: 30_000,
    queryFn: async (context): Promise<Page<Session>> => {
      const page = await readSessionPage(context);
      const after = typeof context.pageParam === "string" ? context.pageParam : undefined;
      if (!after) tracker.current.reset();
      return tracker.current.accept(page, after);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
    refetchInterval: (query) => {
      const pages = (query.state.data as { pages?: Page<Session>[] } | undefined)?.pages;
      return pages?.some((p) => p.items?.some((s) => s.indexingState === "indexing")) ? 3000 : false;
    },
  });

  const allItems = useMemo(() => {
    const seen = new Set<string>();
    const out: Session[] = [];
    for (const page of sessions.data?.pages ?? []) {
      for (const item of page.items ?? []) {
        if (!seen.has(item.id)) {
          seen.add(item.id);
          out.push(item);
        }
      }
    }
    return out;
  }, [sessions.data]);

  const cwdOptions = useMemo(() => {
    const counts = new Map<string, number>();
    for (const item of allItems) {
      const dir = sessionCwd(item);
      if (dir) counts.set(dir, (counts.get(dir) ?? 0) + 1);
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([dir]) => dir);
  }, [allItems]);

  const [scope, setScope] = useState<"all" | "unread" | "groups" | "direct" | "channels">("all");
  const [archivedOpen, setArchivedOpen] = useState(false);

  const enrichedItems = useMemo(
    () =>
      allItems.map((item) => {
        const sp = sessionPayloadOf(item.payload);
        const chatType = resolveSessionChatType(item);
        return { item, sp, chatType };
      }),
    [allItems],
  );

  const scopeCounts = useMemo(() => {
    let unread = 0;
    let groups = 0;
    let direct = 0;
    let channels = 0;
    for (const entry of enrichedItems) {
      if (entry.sp.archived) continue;
      if ((entry.sp.unreadCount ?? 0) > 0) unread += 1;
      if (entry.chatType === "group" || entry.chatType === "forum") groups += 1;
      else if (entry.chatType === "channel") channels += 1;
      else direct += 1;
    }
    return { unread, groups, direct, channels };
  }, [enrichedItems]);

  const availableScopes = useMemo(() => {
    if (localAgent) return [];
    const pills: { id: "all" | "unread" | "groups" | "direct" | "channels"; label: string }[] = [];
    const distinctTypes =
      (scopeCounts.groups > 0 ? 1 : 0) +
      (scopeCounts.direct > 0 ? 1 : 0) +
      (scopeCounts.channels > 0 ? 1 : 0);
    if (scopeCounts.unread === 0 && distinctTypes < 2) return [];
    pills.push({ id: "all", label: conversationText.scopeAll });
    if (scopeCounts.unread > 0) {
      pills.push({ id: "unread", label: `${conversationText.scopeUnread} ${scopeCounts.unread}` });
    }
    if (scopeCounts.groups > 0) pills.push({ id: "groups", label: conversationText.scopeGroups });
    if (scopeCounts.direct > 0) pills.push({ id: "direct", label: conversationText.scopeDirect });
    if (scopeCounts.channels > 0) pills.push({ id: "channels", label: conversationText.scopeChannels });
    return pills;
  }, [localAgent, scopeCounts]);

  const activeScope = availableScopes.some((p) => p.id === scope) ? scope : "all";

  const trimmedKeyword = quickKeyword.trim().toLowerCase();
  const { visibleItems, archivedItems } = useMemo(() => {
    const matchesKeyword = (entry: { item: Session; sp: ReturnType<typeof sessionPayloadOf> }) => {
      if (!trimmedKeyword) return true;
      const title = sessionTitle(entry.item).toLowerCase();
      const preview = (entry.item.content ?? "").toLowerCase();
      const cwd = (sessionCwd(entry.item) ?? "").toLowerCase();
      const handle = (entry.sp.handle ?? "").toLowerCase();
      return (
        title.includes(trimmedKeyword) ||
        preview.includes(trimmedKeyword) ||
        cwd.includes(trimmedKeyword) ||
        handle.includes(trimmedKeyword)
      );
    };
    const matchesScope = (entry: { sp: ReturnType<typeof sessionPayloadOf>; chatType: SessionChatType }) => {
      if (activeScope === "all") return true;
      if (activeScope === "unread") return (entry.sp.unreadCount ?? 0) > 0;
      if (activeScope === "groups") return entry.chatType === "group" || entry.chatType === "forum";
      if (activeScope === "channels") return entry.chatType === "channel";
      return entry.chatType === "direct" || entry.chatType === "bot";
    };

    const main: typeof enrichedItems = [];
    const archived: typeof enrichedItems = [];
    for (const entry of enrichedItems) {
      if (!matchesKeyword(entry)) continue;
      if (entry.sp.archived && !trimmedKeyword) {
        archived.push(entry);
        continue;
      }
      if (!matchesScope(entry)) continue;
      main.push(entry);
    }
    return { visibleItems: main, archivedItems: archived };
  }, [enrichedItems, trimmedKeyword, activeScope]);

  const scrollRef = useRef<HTMLDivElement>(null);
  const bottomSentinel = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const root = scrollRef.current;
    const target = bottomSentinel.current;
    if (!root || !target || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (
          entries.some((e) => e.isIntersecting)
          && root.scrollHeight > root.clientHeight
          && sessions.hasNextPage
          && !sessions.isFetchingNextPage
          && !sessions.isFetchNextPageError
        ) {
          void sessions.fetchNextPage();
        }
      },
      { root, rootMargin: "200px 0px" },
    );
    observer.observe(target);
    return () => observer.disconnect();
  }, [sessions.hasNextPage, sessions.isFetchingNextPage, sessions.isFetchNextPageError, sessions.fetchNextPage]);

  const filterProperties = filterSchema?.properties ?? {};
  const filterKeys = Object.keys(filterProperties);
  const smallEnumKeys = filterKeys.filter((k) => {
    const prop = filterProperties[k];
    return Array.isArray(prop.enum) && prop.enum.length > 0 && prop.enum.length <= 5 && k !== "cwd" && k !== "contactID" && k !== "groupID";
  });
  const genericKeys = filterKeys.filter((k) => k !== "cwd" && k !== "contactID" && k !== "groupID" && !smallEnumKeys.includes(k));
  const genericSchema: InputSchema | undefined = useMemo(() => {
    if (!genericKeys.length || !filterSchema) return undefined;
    const props: Record<string, SchemaProperty> = {};
    for (const k of genericKeys) props[k] = filterProperties[k];
    return { type: "object", properties: props } as InputSchema;
  }, [genericKeys, filterSchema, filterProperties]);

  const setKey = (key: string, value: unknown, label?: string) => {
    const next = { ...filterValues };
    const nextLabels = { ...filterLabels };
    if (value === undefined || value === "") {
      delete next[key];
      delete nextLabels[key];
    } else {
      next[key] = value;
      if (label) nextLabels[key] = label;
    }
    onFilterChange(next, nextLabels);
    void queryClient.invalidateQueries({ queryKey: sessionsKey(channelID, canonicalFilterJSON(next)) });
  };

  const locale = useLocale();
  const colon = locale === "zh-Hans" ? "：" : ": ";
  const [filterPopoverOpen, setFilterPopoverOpen] = useState(false);
  const activeFilterEntries = Object.entries(filterValues).filter(([, value]) => value !== undefined && value !== null && value !== "");
  const hasActiveFilters = activeFilterEntries.length > 0;

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-sidebar text-sidebar-foreground">
      <div className="flex h-[34px] shrink-0 items-center gap-1 border-b border-border-subtle px-2">
        <div className="relative flex min-w-0 flex-1 items-center">
          <Search className="pointer-events-none absolute left-1.5 size-3.5 text-faint" aria-hidden />
          <input
            type="search"
            aria-label={chatText.filterLoadedSessions}
            placeholder={chatText.filterSessions}
            value={quickKeyword}
            onChange={(e) => onQuickKeywordChange(e.target.value)}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className="h-6 w-full min-w-0 rounded-control bg-hover pr-5 pl-6 text-xs text-foreground inset-ring-1 inset-ring-border/70 transition-colors outline-none placeholder:text-faint hover:bg-hover/90 focus:bg-background focus:inset-ring-primary/60"
          />
          {quickKeyword && (
            <button
              type="button"
              aria-label={shared.clearSearch}
              onClick={() => onQuickKeywordChange("")}
              className="absolute right-1 rounded p-0.5 text-faint hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </button>
          )}
        </div>
        {filterSchema && filterKeys.length > 0 && (
          <Popover open={filterPopoverOpen} onOpenChange={setFilterPopoverOpen}>
            <PopoverTrigger asChild>
              <button
                type="button"
                aria-label={chatText.filters}
                title={chatText.filters}
                aria-pressed={hasActiveFilters}
                className={cn(
                  "inline-flex size-6 shrink-0 items-center justify-center rounded-control transition-colors",
                  hasActiveFilters ? "bg-primary-soft/60 text-primary" : "text-muted-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                <ListFilter className="size-3.5" aria-hidden />
              </button>
            </PopoverTrigger>
            <PopoverContent align="end" className="w-64 p-2.5">
              <div role="group" aria-label={chatText.filters} className="flex flex-wrap items-center gap-1.5">
                {"cwd" in filterProperties && (
                  <CwdFilterChip
                    value={typeof filterValues.cwd === "string" ? filterValues.cwd : undefined}
                    options={cwdOptions}
                    onChange={(next) => setKey("cwd", next)}
                  />
                )}
                {"contactID" in filterProperties && (
                  <DirectoryEntityFilterChip
                    channelID={channelID}
                    kind="contactID"
                    value={typeof filterValues.contactID === "string" ? filterValues.contactID : undefined}
                    label={filterLabels.contactID}
                    onChange={(next, label) => setKey("contactID", next, label)}
                  />
                )}
                {"groupID" in filterProperties && (
                  <DirectoryEntityFilterChip
                    channelID={channelID}
                    kind="groupID"
                    value={typeof filterValues.groupID === "string" ? filterValues.groupID : undefined}
                    label={filterLabels.groupID}
                    onChange={(next, label) => setKey("groupID", next, label)}
                  />
                )}
                {smallEnumKeys.map((key) => {
                  const options = (filterProperties[key].enum ?? []).map(String);
                  const activeValue = filterValues[key] === undefined ? undefined : String(filterValues[key]);
                  return (
                    <div key={key} className="flex flex-wrap items-center gap-1">
                      <button
                        type="button"
                        aria-pressed={!activeValue}
                        onClick={() => setKey(key, undefined)}
                        className={cn(
                          "h-6 rounded-pill border px-2 text-[11px] transition-colors",
                          !activeValue ? "border-primary/30 bg-primary-soft/50 font-medium text-foreground" : "border-border-subtle text-muted-foreground hover:bg-hover",
                        )}
                      >
                        {chatText.all}
                      </button>
                      {options.map((option) => (
                        <button
                          key={option}
                          type="button"
                          aria-pressed={activeValue === option}
                          onClick={() => setKey(key, activeValue === option ? undefined : option)}
                          className={cn(
                            "h-6 rounded-pill border px-2 text-[11px] transition-colors",
                            activeValue === option ? "border-primary/30 bg-primary-soft/50 font-medium text-foreground" : "border-border-subtle text-muted-foreground hover:bg-hover",
                          )}
                        >
                          {option}
                        </button>
                      ))}
                    </div>
                  );
                })}
                {genericSchema && (
                  <GenericFilterPopover
                    schema={genericSchema}
                    values={Object.fromEntries(genericKeys.filter((k) => filterValues[k] !== undefined).map((k) => [k, filterValues[k]]))}
                    onApply={(next) => {
                      const merged = { ...filterValues };
                      for (const k of genericKeys) delete merged[k];
                      for (const [k, v] of Object.entries(next)) {
                        if (v !== undefined && v !== null && v !== "") merged[k] = v;
                      }
                      onFilterChange(merged, filterLabels);
                    }}
                  />
                )}
              </div>
            </PopoverContent>
          </Popover>
        )}
      </div>

      {availableScopes.length > 0 && (
        <div role="tablist" aria-label={chatText.filterSessions} className="flex shrink-0 items-center gap-1 overflow-x-auto border-b border-border-subtle px-2 py-1.5">
          {availableScopes.map((pill) => {
            const active = activeScope === pill.id;
            return (
              <button
                key={pill.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => setScope(pill.id)}
                className={cn(
                  "h-6 shrink-0 rounded-pill px-2 text-[11px] font-medium whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  active
                    ? "bg-primary text-primary-foreground"
                    : "text-muted-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                {pill.label}
              </button>
            );
          })}
        </div>
      )}

      {filtersPausedOffline && (
        <div className="flex items-center justify-between gap-2 border-b border-border-subtle bg-warning-soft/50 px-2.5 py-1.5 text-[11px] text-muted-foreground">
          <span className="min-w-0 truncate">{chatText.offlineFiltersPaused}</span>
          <button
            type="button"
            onClick={() => onFilterChange({}, {})}
            className="shrink-0 font-medium text-foreground hover:underline"
          >
            {chatText.clearFilters}
          </button>
        </div>
      )}

      {hasActiveFilters && (
        <div role="group" aria-label={chatText.filters} className="flex flex-wrap items-center gap-1 border-b border-border-subtle px-2 py-1.5">
          {activeFilterEntries.map(([key, value]) => {
            const text = key === "cwd"
              ? `${chatText.filterByDirectory}${colon}${pathBasename(String(value))}`
              : key === "contactID"
                ? `${chatText.filterByContact}${colon}${filterLabels.contactID || String(value)}`
                : key === "groupID"
                  ? `${chatText.filterByGroup}${colon}${filterLabels.groupID || String(value)}`
                  : `${key}${colon}${String(value)}`;
            return (
              <span key={key} className="inline-flex h-6 max-w-full items-center gap-1 rounded-pill border border-primary/30 bg-primary-soft/50 px-2 text-[11px] font-medium text-foreground">
                <span className="truncate">{text}</span>
                <button
                  type="button"
                  aria-label={chatText.clearFilters}
                  onClick={() => setKey(key, undefined)}
                  className="shrink-0 rounded-full p-0.5 text-muted-foreground hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                </button>
              </span>
            );
          })}
        </div>
      )}

      <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-1.5">
        {sessions.error && (
          <LoadError resource="sessions" error={sessions.error} onRetry={() => retryPage(sessions)} />
        )}
        {sessions.isPending && !allItems.length && (
          <div className="grid gap-1.5 p-1">
            {Array.from({ length: 6 }, (_, i) => (
              <div key={i} className="flex items-center gap-2 px-1 py-1.5">
                {!localAgent && <Skeleton className="size-7 shrink-0 rounded-full" />}
                <div className="grid flex-1 gap-1">
                  <Skeleton className="h-3.5 w-3/4" />
                  <Skeleton className="h-3 w-1/2" />
                </div>
              </div>
            ))}
          </div>
        )}
        {!sessions.isPending && !sessions.error && visibleItems.length === 0 && archivedItems.length === 0 && (
          <EmptyState
            title={trimmedKeyword || effectiveFilter || activeScope !== "all" ? chatText.noMatchingConversations : chatText.noConversationsYet}
            description={trimmedKeyword || effectiveFilter || activeScope !== "all" ? undefined : chatText.conversationsAppearWhenAnAccountIsOnline}
          />
        )}
        <ul className="space-y-0.5">
          {visibleItems.map(({ item, sp, chatType }) => {
            const active = selectedSessionID === item.id;
            const title = sessionTitle(item);
            const cwd = sessionCwd(item);
            const subtitle = sessionPreview(item.content, title, localAgent && cwd ? pathBasename(cwd) : undefined);
            const messageTime = parseTime(item.lastMessageTime);
            const sameDayTime = messageTime && messageTime.toDateString() === new Date().toDateString()
              ? `${String(messageTime.getHours()).padStart(2, "0")}:${String(messageTime.getMinutes()).padStart(2, "0")}`
              : undefined;
            const unread = sp.unreadCount ?? 0;
            const mentions = sp.unreadMentionsCount ?? 0;
            return (
              <li key={item.id} className="group/session relative flex items-center">
                <Link
                  {...chatLink({ channelID, sessionID: item.id })}
                  onClick={() => {
                    if (!active) resetLatestMessageWindow(queryClient, channelID, item.id);
                    onNavigate?.();
                  }}
                  aria-current={active ? "page" : undefined}
                  className={cn(
                    "flex min-h-[52px] min-w-0 flex-1 items-center gap-2.5 rounded-control px-2 py-[7px] transition-colors",
                    sessionMenuActions && sessionMenuActions.length > 0 && "pr-7",
                    active ? "sidebar-active text-foreground font-medium" : "text-muted-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  {!localAgent && (
                    <span className="relative shrink-0">
                      <SourceAvatar
                        channelID={channelID}
                        groupID={item.groupID}
                        contactID={item.groupID ? undefined : item.contactID}
                        avatarURL={item.avatarURL}
                        prefetched={Boolean(item.avatarURL)}
                        name={title}
                        id={item.id}
                        size={36}
                      />
                      {sp.online && chatType === "direct" && (
                        <span
                          aria-label={chatText.online}
                          className="absolute right-0 bottom-0 size-2.5 rounded-full bg-success ring-2 ring-sidebar"
                        />
                      )}
                    </span>
                  )}
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className={cn("min-w-0 flex-1 truncate text-sm", active ? "font-medium text-foreground" : "font-medium text-sidebar-foreground")} title={title}>
                        {title}
                      </span>
                      {sp.muted && <BellOff className="size-3 shrink-0 text-muted-foreground" aria-hidden />}
                      {sp.pinned && <Pin className="size-3 shrink-0 text-muted-foreground" aria-hidden />}
                      {item.indexingState === "indexing" ? (
                        <span className="inline-flex shrink-0 items-center gap-1 text-[11px] text-primary">
                          <Loader2 className="size-2.5 animate-spin" aria-hidden />
                          {chatText.indexing}
                        </span>
                      ) : item.lastMessageTime ? (
                        <span className="shrink-0 text-[11px] text-sidebar-foreground/70 tabular">
                          {sameDayTime ?? formatRelative(item.lastMessageTime)}
                        </span>
                      ) : null}
                    </div>
                    <div className="mt-0.5 flex items-center gap-1.5">
                      {chatType === "group" && <Users className="size-3 shrink-0 text-muted-foreground" aria-label={chatText.groupConversation} />}
                      {chatType === "channel" && <Megaphone className="size-3 shrink-0 text-muted-foreground" aria-hidden />}
                      {chatType === "forum" && <MessagesSquare className="size-3 shrink-0 text-muted-foreground" aria-hidden />}
                      {chatType === "bot" && <Bot className="size-3 shrink-0 text-muted-foreground" aria-hidden />}
                      <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
                        {subtitle || "\u00a0"}
                      </span>
                      {mentions > 0 && (
                        <span className="inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-pill bg-primary px-1 text-[11px] font-semibold text-primary-foreground">
                          @
                        </span>
                      )}
                      {unread > 0 && (
                        <span
                          className={cn(
                            "inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-pill px-1.5 text-[11px] font-semibold tabular",
                            sp.muted ? "bg-muted text-muted-foreground" : "bg-primary text-primary-foreground",
                          )}
                        >
                          {unread > 99 ? "99+" : unread}
                        </span>
                      )}
                    </div>
                  </div>
                </Link>
                {sessionMenuActions && sessionMenuActions.length > 0 && onInvokeSessionAction && (
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <button
                        type="button"
                        aria-label={`${pt("PluginActions")}: ${title}`}
                        title={pt("PluginActions")}
                        onClick={(event) => event.stopPropagation()}
                        className="pointer-events-none absolute right-1 inline-flex size-6 items-center justify-center rounded-control text-muted-foreground opacity-0 transition-opacity hover:bg-hover hover:text-foreground focus-visible:pointer-events-auto focus-visible:opacity-100 group-hover/session:pointer-events-auto group-hover/session:opacity-100 data-[state=open]:pointer-events-auto data-[state=open]:opacity-100"
                      >
                        <MoreHorizontal className="size-3.5" aria-hidden />
                      </button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      {sessionMenuActions.map((actionItem) => (
                        <DropdownMenuItem
                          key={actionItem.key}
                          onSelect={() => onInvokeSessionAction(actionItem.key, item.id)}
                        >
                          <PluginIcon icon={actionItem.action.icon} className="size-3.5 shrink-0" />
                          <span>{actionItem.title}</span>
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuContent>
                  </DropdownMenu>
                )}
              </li>
            );
          })}
        </ul>
        {archivedItems.length > 0 && (
          <div className="mt-2 border-t border-border-subtle pt-1.5">
            <button
              type="button"
              onClick={() => setArchivedOpen((prev) => !prev)}
              aria-expanded={archivedOpen}
              className="flex w-full items-center gap-1.5 rounded-control px-2 py-1.5 text-xs font-medium text-muted-foreground hover:bg-hover hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              {archivedOpen ? <ChevronDown className="size-3.5 shrink-0" aria-hidden /> : <ChevronRight className="size-3.5 shrink-0" aria-hidden />}
              <Archive className="size-3.5 shrink-0" aria-hidden />
              <span>{formatMessage(conversationText.archivedSection, { count: archivedItems.length })}</span>
            </button>
            {archivedOpen && (
              <ul className="mt-0.5 space-y-0.5">
                {archivedItems.map(({ item }) => {
                  const active = selectedSessionID === item.id;
                  const title = sessionTitle(item);
                  return (
                    <li key={item.id}>
                      <Link
                        {...chatLink({ channelID, sessionID: item.id })}
                        onClick={() => {
                          if (!active) resetLatestMessageWindow(queryClient, channelID, item.id);
                          onNavigate?.();
                        }}
                        aria-current={active ? "page" : undefined}
                        className={cn(
                          "flex min-w-0 items-center gap-2 rounded-control px-2 py-1.5 text-xs transition-colors",
                          active ? "sidebar-active text-foreground font-medium" : "text-muted-foreground hover:bg-hover hover:text-foreground",
                        )}
                      >
                        <span className="min-w-0 flex-1 truncate">{title}</span>
                      </Link>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        )}
        <div ref={bottomSentinel} aria-hidden className="h-1" />
        {sessions.hasNextPage && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="mt-1 w-full text-xs text-muted-foreground"
            disabled={sessions.isFetchingNextPage}
            onClick={() => void sessions.fetchNextPage()}
          >
            {sessions.isFetchingNextPage ? chatText.loadingMore : chatText.loadMoreSessions}
          </Button>
        )}
      </div>
    </div>
  );
}
