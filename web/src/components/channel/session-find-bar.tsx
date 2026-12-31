import { useMutation } from "@tanstack/react-query";
import { ChevronDown, ChevronUp, Database, Filter, Search, TextSearch, User, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { DateJumpPopover } from "@/components/channel/date-jump-popover";
import { Button } from "@/components/ui/button";
import { Badge, Spinner } from "@/components/ui/display";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { ApiError, client, errorMessage, jsonObject, unwrap, type Channel, type Message, type Page, type Schemas } from "@/lib/api";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { modShortcut } from "@/lib/platform";
import { cn, formatRelative } from "@/lib/utils";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

type ChannelTool = Schemas["http.ChannelToolSpecResp"];

type FieldSchema = boolean | {
  type?: string | string[];
  enum?: unknown[];
  const?: unknown;
  maximum?: number;
};
type SearchSchema = {
  type?: string;
  properties?: Record<string, FieldSchema>;
  required?: string[];
  additionalProperties?: FieldSchema;
};
type ToolSearch = { name: string; argumentsFor: (term: string) => Record<string, string | number> };
export type SearchItem = {
  id?: string;
  sessionID: string;
  senderID?: string;
  senderName?: string;
  content?: string;
  time?: string;
};

export type SessionFindState = {
  open: boolean;
  keyword: string;
  submitted: boolean;
  hits: SearchItem[];
  activeIndex: number;
};

export const INITIAL_SESSION_FIND_STATE: SessionFindState = {
  open: false,
  keyword: "",
  submitted: false,
  hits: [],
  activeIndex: -1,
};
type SearchMode =
  | { mode: "local-agent-tool" | "external-tool"; tool: ToolSearch }
  | { mode: "backup" | "unavailable" };

const MESSAGE_TYPE_OPTIONS = [
  { value: "text", label: () => chatText.typeText },
  { value: "image", label: () => chatText.typeImage },
  { value: "file", label: () => chatText.typeFile },
  { value: "video", label: () => chatText.typeVideo },
  { value: "voice", label: () => chatText.typeVoice },
  { value: "link", label: () => chatText.typeLink },
  { value: "forward", label: () => chatText.typeForward },
] as const;

function acceptsType(schema: FieldSchema, ...types: string[]): boolean {
  if (typeof schema === "boolean") return schema;
  const declared = schema.type;
  return declared === undefined || types.some((type) =>
    Array.isArray(declared) ? declared.includes(type) : declared === type,
  );
}

function hasValueConstraint(schema: FieldSchema): boolean {
  return typeof schema === "object" && (schema.const !== undefined || Array.isArray(schema.enum));
}

function acceptsFreeString(schema: FieldSchema): boolean {
  return acceptsType(schema, "string") && !hasValueConstraint(schema);
}

function acceptsLiteral(schema: FieldSchema, literal: string | number): boolean {
  if (typeof schema === "boolean") return schema;
  if (schema.const !== undefined) return schema.const === literal;
  if (Array.isArray(schema.enum)) return schema.enum.includes(literal);
  return acceptsType(schema, typeof literal);
}

function toolSearch(tool: ChannelTool, sessionID?: string): ToolSearch | undefined {
  if ((tool.name !== "message.search" && tool.name !== "search") || tool.readOnly === false) return;
  const schema = tool.inputSchema as SearchSchema | undefined;
  if (schema?.type !== "object") return;

  const properties = schema.properties ?? {};
  const required = schema.required ?? [];
  const fieldSchema = (key: string): FieldSchema => properties[key] ?? schema.additionalProperties ?? true;
  const includes = (key: string) => Object.hasOwn(properties, key) || required.includes(key);
  const termFields = ["query", "keyword"].filter((key) => acceptsFreeString(fieldSchema(key)));
  if (!termFields.length) return;
  const terms = termFields.filter((key) => required.includes(key));
  if (!terms.length) terms.push(termFields.find((key) => Object.hasOwn(properties, key)) ?? termFields[0]);

  const options: Record<string, string | number> = {};
  if (sessionID && includes("sessionID") && acceptsFreeString(fieldSchema("sessionID"))) {
    options.sessionID = sessionID;
  }
  if (includes("target")) {
    const targetSchema = fieldSchema("target");
    if (hasValueConstraint(targetSchema)) {
      if (acceptsLiteral(targetSchema, "message")) {
        options.target = "message";
      } else if (required.includes("target")) {
        return;
      }
    } else if (sessionID && !Object.hasOwn(options, "sessionID") && acceptsFreeString(targetSchema)) {
      options.target = sessionID;
    }
  }
  if (includes("limit") && acceptsType(fieldSchema("limit"), "integer", "number")) {
    const limitSchema = fieldSchema("limit");
    const maxLimit = typeof limitSchema === "object" && typeof limitSchema.maximum === "number" ? limitSchema.maximum : undefined;
    const limit = maxLimit !== undefined ? Math.min(30, Math.floor(maxLimit)) : 30;
    if (limit >= 1) options.limit = limit;
  }
  if (required.some((key) => !terms.includes(key) && !Object.hasOwn(options, key))) return;

  return {
    name: tool.name,
    argumentsFor: (term) => ({ ...options, ...Object.fromEntries(terms.map((key) => [key, term])) }),
  };
}

function resolveSearchMode(
  channel: Channel,
  tools: ChannelTool[] | undefined,
  source: string | undefined,
  sessionID?: string,
): SearchMode {
  if (channel.online) {
    for (const tool of tools ?? []) {
      const search = toolSearch(tool, sessionID);
      if (search) {
        return { mode: isLocalAgentChannelType(channel.type) ? "local-agent-tool" : "external-tool", tool: search };
      }
    }
  }
  if (sessionID && (source === "backup" || (channel.messageBackup?.messageCount ?? 0) > 0 || channel.messageBackupEnabled)) {
    return { mode: "backup" };
  }
  return { mode: "unavailable" };
}

function extractToolSearchItems(raw: unknown, sessionID: string): SearchItem[] {
  if (!raw || typeof raw !== "object") return [];
  const obj = raw as Record<string, unknown>;
  const nested = obj.result && typeof obj.result === "object" ? obj.result as Record<string, unknown> : undefined;
  const candidates = [obj.items, obj.messages, obj.results, nested?.items, nested?.messages, nested?.results];
  const values = candidates.find((value) => Array.isArray(value) && value.length > 0)
    ?? candidates.find(Array.isArray);
  if (!Array.isArray(values)) return [];
  return values.flatMap((value): SearchItem[] => {
    if (!value || typeof value !== "object") return [];
    const item = value as Record<string, unknown>;
    return [{
      id: typeof item.id === "string" && item.id ? item.id : undefined,
      sessionID: typeof item.sessionID === "string" ? item.sessionID : sessionID,
      senderID: typeof item.senderID === "string" ? item.senderID : undefined,
      senderName: (typeof item.senderName === "string" && item.senderName) || (typeof item.title === "string" ? item.title : undefined),
      content: typeof item.content === "string" ? item.content : typeof item.snippet === "string" ? item.snippet : typeof item.text === "string" ? item.text : "",
      time: typeof item.time === "string" ? item.time : undefined,
    }];
  });
}

function SenderFilterPopover({
  value,
  senders,
  onChange,
  alwaysShowLabel = false,
}: {
  value?: string;
  senders: { id: string; label: string }[];
  onChange: (senderID?: string) => void;
  alwaysShowLabel?: boolean;
}) {
  const locale = useLocale();
  const colon = locale === "zh-Hans" ? "：" : ": ";
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const current = senders.find((s) => s.id === value);
  const filtered = q.trim()
    ? senders.filter((s) => s.label.toLowerCase().includes(q.trim().toLowerCase()) || s.id.toLowerCase().includes(q.trim().toLowerCase()))
    : senders;
  const labelText = value ? `${chatText.sender}${colon}${current?.label || value}` : chatText.sender;

  return (
    <div className="inline-flex items-center gap-0.5">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button
            type="button"
            variant={value ? "secondary" : "ghost"}
            size="sm"
            aria-label={chatText.sender}
            className="app-no-drag h-7 max-w-44 gap-1 px-2 text-xs whitespace-nowrap"
          >
            <User className="size-3.5 shrink-0" aria-hidden />
            <span className={cn("truncate", !alwaysShowLabel && "hidden sm:inline")}>{labelText}</span>
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" className="w-60 p-2">
          {senders.length > 5 && (
            <div className="relative mb-1.5 flex items-center">
              <input
                type="search"
                aria-label={chatText.sender}
                placeholder={chatText.filterMembers}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                autoComplete="off"
                value={q}
                onChange={(e) => setQ(e.target.value)}
                className="h-7 w-full rounded-control border border-input bg-card pr-6 pl-2 text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring"
              />
              {q && (
                <button
                  type="button"
                  aria-label={chatText.clearSearch}
                  onClick={() => setQ("")}
                  className="absolute right-1.5 rounded p-0.5 text-faint hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                </button>
              )}
            </div>
          )}
          <div className="max-h-52 space-y-0.5 overflow-y-auto">
            <button
              type="button"
              aria-pressed={!value}
              onClick={() => { onChange(undefined); setOpen(false); }}
              className={cn("flex w-full items-center rounded-control px-2 py-1.5 text-left text-xs hover:bg-hover", !value && "bg-hover font-medium")}
            >
              {chatText.allSenders}
            </button>
            {filtered.map((s) => (
              <button
                key={s.id}
                type="button"
                aria-pressed={value === s.id}
                onClick={() => { onChange(s.id); setOpen(false); }}
                className={cn("flex w-full items-center rounded-control px-2 py-1.5 text-left text-xs hover:bg-hover", value === s.id && "bg-hover font-medium")}
              >
                <span className="truncate">{s.label}</span>
              </button>
            ))}
          </div>
        </PopoverContent>
      </Popover>
      {value && (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={chatText.clearFilters}
          onClick={() => onChange(undefined)}
          className="app-no-drag size-6 text-muted-foreground hover:text-foreground"
        >
          <X className="size-3" aria-hidden />
        </Button>
      )}
    </div>
  );
}

function TypeFilterPopover({
  value,
  onChange,
  alwaysShowLabel = false,
}: {
  value?: string;
  onChange: (next?: string) => void;
  alwaysShowLabel?: boolean;
}) {
  const locale = useLocale();
  const colon = locale === "zh-Hans" ? "：" : ": ";
  const [open, setOpen] = useState(false);
  const current = MESSAGE_TYPE_OPTIONS.find((item) => item.value === value);
  const labelText = current ? `${chatText.messageType}${colon}${current.label()}` : chatText.messageType;

  return (
    <div className="inline-flex items-center gap-0.5">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button
            type="button"
            variant={value ? "secondary" : "ghost"}
            size="sm"
            aria-label={chatText.messageType}
            className="app-no-drag h-7 gap-1 px-2 text-xs whitespace-nowrap"
          >
            <Filter className="size-3.5 shrink-0" aria-hidden />
            <span className={cn(!alwaysShowLabel && "hidden sm:inline")}>{labelText}</span>
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" className="w-44 space-y-0.5 p-1.5">
          <button
            type="button"
            aria-pressed={!value}
            onClick={() => { onChange(undefined); setOpen(false); }}
            className={cn("flex w-full items-center rounded-control px-2 py-1.5 text-left text-xs hover:bg-hover", !value && "bg-hover font-medium")}
          >
            {chatText.allTypes}
          </button>
          {MESSAGE_TYPE_OPTIONS.map((item) => (
            <button
              key={item.value}
              type="button"
              aria-pressed={value === item.value}
              onClick={() => { onChange(item.value); setOpen(false); }}
              className={cn("flex w-full items-center rounded-control px-2 py-1.5 text-left text-xs hover:bg-hover", value === item.value && "bg-hover font-medium")}
            >
              {item.label()}
            </button>
          ))}
        </PopoverContent>
      </Popover>
      {value && (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={chatText.clearFilters}
          onClick={() => onChange(undefined)}
          className="app-no-drag size-6 text-muted-foreground hover:text-foreground"
        >
          <X className="size-3" aria-hidden />
        </Button>
      )}
    </div>
  );
}

/** SessionFindButton toggles the conversation find-and-filter bar and binds Cmd/Ctrl+F. */
export function SessionFindButton({
  open,
  onToggle,
}: {
  open: boolean;
  onToggle: () => void;
}) {
  useLocale();

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === "f") {
        event.preventDefault();
        if (!open) onToggle();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onToggle]);

  return (
    <Button
      type="button"
      variant={open ? "secondary" : "ghost"}
      size="icon-sm"
      aria-label={chatText.findInConversation}
      title={`${chatText.findInConversation} (${modShortcut("F")})`}
      aria-pressed={open}
      onClick={onToggle}
      className="app-no-drag"
    >
      <TextSearch className="size-4" aria-hidden />
    </Button>
  );
}

/**
 * SessionFindBar renders the 3-state conversation find-and-filter bar below PageHeader:
 * closed (hidden), expanded (keyword search + sender/type/date filters + overlay hit list),
 * or collapsed (active filter chips + clear all).
 */
export function SessionFindBar({
  channel,
  sessionID,
  tools,
  source,
  localAgent = false,
  open,
  findState,
  onFindStateChange,
  senderID,
  senders = [],
  type,
  date,
  start,
  end,
  onChangeSender,
  onChangeType,
  onJumpDate,
  onSelectDateRange,
  onClearDate,
  onClearAllFilters,
  onSelectHit,
  onStepHit,
  onClose,
}: {
  channel: Channel;
  sessionID?: string;
  tools?: ChannelTool[];
  source?: string;
  localAgent?: boolean;
  open: boolean;
  findState?: SessionFindState;
  onFindStateChange?: (updater: (prev: SessionFindState) => SessionFindState) => void;
  senderID?: string;
  senders?: { id: string; label: string }[];
  type?: string;
  date?: string;
  start?: string;
  end?: string;
  onChangeSender?: (senderID?: string) => void;
  onChangeType?: (type?: string) => void;
  onJumpDate?: (date: string) => void;
  onSelectDateRange?: (start: string, endExclusive: string) => void;
  onClearDate?: () => void;
  onClearAllFilters?: () => void;
  onSelectHit: (hit: Message) => void;
  onStepHit?: (hit: Message) => void;
  onClose: () => void;
}) {
  useLocale();
  const inputRef = useRef<HTMLInputElement>(null);
  const [localKeyword, setLocalKeyword] = useState("");
  const [localSubmitted, setLocalSubmitted] = useState(false);
  const [localHits, setLocalHits] = useState<SearchItem[]>([]);
  const [localActiveIndex, setLocalActiveIndex] = useState(-1);
  const [backupNotReady, setBackupNotReady] = useState(false);

  const controlled = Boolean(findState && onFindStateChange);
  const keyword = controlled ? findState!.keyword : localKeyword;
  const submitted = controlled ? findState!.submitted : localSubmitted;
  const hits = controlled ? findState!.hits : localHits;
  const activeIndex = controlled ? findState!.activeIndex : localActiveIndex;

  const setKeyword = (next: string) => {
    if (controlled) {
      onFindStateChange!((prev) => ({ ...prev, keyword: next }));
    } else {
      setLocalKeyword(next);
    }
  };

  const setSubmitted = (next: boolean) => {
    if (controlled) {
      onFindStateChange!((prev) => ({ ...prev, submitted: next }));
    } else {
      setLocalSubmitted(next);
    }
  };

  const setHitsAndIndex = (nextHits: SearchItem[], nextIndex: number) => {
    if (controlled) {
      onFindStateChange!((prev) => ({ ...prev, hits: nextHits, activeIndex: nextIndex }));
    } else {
      setLocalHits(nextHits);
      setLocalActiveIndex(nextIndex);
    }
  };

  const searchMode = resolveSearchMode(channel, tools, source, sessionID);
  const { mode } = searchMode;
  const unavailable = mode === "unavailable";
  const hasDateFilter = Boolean(date || start || end);
  const hasActiveFilters = Boolean((!localAgent && (senderID || type)) || hasDateFilter);

  useEffect(() => {
    if (open && !unavailable) inputRef.current?.focus();
  }, [open, unavailable]);

  const search = useMutation({
    mutationFn: async (term: string): Promise<SearchItem[]> => {
      setBackupNotReady(false);
      if (mode === "local-agent-tool" || mode === "external-tool") {
        const res = await unwrap<Schemas["http.ChannelToolResultResp"]>(
          client.POST("/api/v1/channels/{channelID}/call", {
            params: { path: { channelID: channel.id } },
            body: {
              name: searchMode.tool.name,
              arguments: jsonObject(searchMode.tool.argumentsFor(term)),
              stream: false,
            },
          }),
        );
        return extractToolSearchItems(res.result ?? res, sessionID ?? "");
      }
      if (mode === "backup" && sessionID) {
        try {
          const page = await unwrap<Page<Message>>(
            client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", {
              params: {
                path: { channelID: channel.id, sessionID },
                query: { source: "backup", keyword: term, limit: 50 },
              },
            }),
          );
          return page.items ?? [];
        } catch (err) {
          if (err instanceof ApiError && err.status === 404) {
            setBackupNotReady(true);
            return [];
          }
          throw err;
        }
      }
      return [];
    },
    onSuccess: (found) => {
      setHitsAndIndex(found, found.length > 0 ? 0 : -1);
    },
  });

  if (!open && !hasActiveFilters) return null;

  if (!open) {
    return (
      <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b bg-muted/25 px-3 py-1.5">
        {!localAgent && senderID && onChangeSender && (
          <SenderFilterPopover value={senderID} senders={senders} onChange={onChangeSender} alwaysShowLabel />
        )}
        {!localAgent && type && onChangeType && (
          <TypeFilterPopover value={type} onChange={onChangeType} alwaysShowLabel />
        )}
        {hasDateFilter && sessionID && onJumpDate && onSelectDateRange && onClearDate && (
          <DateJumpPopover
            channelID={channel.id}
            sessionID={sessionID}
            activeDate={date}
            activeStart={start}
            activeEnd={end}
            onJumpDate={onJumpDate}
            onSelectRange={onSelectDateRange}
            onClear={onClearDate}
            alwaysShowLabel
          />
        )}
        {onClearAllFilters && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={onClearAllFilters}
            className="ml-auto h-6 px-2 text-xs text-muted-foreground hover:text-foreground"
          >
            {chatText.clearAllFilters}
          </Button>
        )}
      </div>
    );
  }

  const placeholder = unavailable
    ? chatText.fullTextSearchUnavailable
    : mode === "local-agent-tool"
      ? chatText.searchInTranscript
      : mode === "external-tool"
        ? chatText.searchViaChannelTool
        : chatText.searchInBackup;

  const selectableHits = hits.filter((h) => Boolean(h.id));
  const stepHit = (delta: number) => {
    if (selectableHits.length === 0) return;
    const base = activeIndex >= 0 && activeIndex < selectableHits.length ? activeIndex : 0;
    const nextIdx = (base + delta + selectableHits.length) % selectableHits.length;
    setHitsAndIndex(hits, nextIdx);
    const hit = selectableHits[nextIdx];
    if (hit?.id) {
      const msg = { ...hit, type: "text" } as Message;
      if (onStepHit) onStepHit(msg);
      else onSelectHit(msg);
    }
  };

  return (
    <div className="relative shrink-0 border-b bg-background">
      <div className="flex flex-wrap items-center gap-1.5 px-3 py-1.5">
        <form
          className="flex min-w-36 flex-1 items-center gap-1.5"
          onSubmit={(event) => {
            event.preventDefault();
            if (unavailable) return;
            const trimmed = keyword.trim();
            if (!trimmed) return;
            setSubmitted(true);
            search.mutate(trimmed);
          }}
        >
          <div className="relative flex min-w-28 flex-1 items-center">
            <Search className="pointer-events-none absolute left-2.5 size-3.5 text-faint" aria-hidden />
            <input
              ref={inputRef}
              type="search"
              aria-label={chatText.searchMessages}
              placeholder={placeholder}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              disabled={unavailable}
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              onKeyDown={(e) => {
                if (!controlled && e.key === "Escape" && !e.nativeEvent.isComposing) {
                  e.preventDefault();
                  onClose();
                }
              }}
              className={cn(
                "h-7 w-full rounded-control border border-input bg-card pr-7 pl-8 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring",
                unavailable && "cursor-not-allowed opacity-60",
              )}
            />
            {keyword && !unavailable && (
              <button
                type="button"
                aria-label={chatText.clearSearch}
                onClick={() => {
                  setKeyword("");
                  setSubmitted(false);
                  setHitsAndIndex([], -1);
                  search.reset();
                }}
                className="absolute right-2 rounded p-0.5 text-faint hover:text-foreground"
              >
                <X className="size-3" aria-hidden />
              </button>
            )}
          </div>
          {mode === "backup" && (
            <Badge className="hidden gap-1 whitespace-nowrap md:inline-flex">
              <Database className="size-3" aria-hidden />
              {chatText.scopeLocalBackup}
            </Badge>
          )}
          {!unavailable && (
            <Button type="submit" size="sm" variant="outline" className="h-7 px-2 text-xs" disabled={!keyword.trim() || search.isPending}>
              {search.isPending && <Spinner className="size-3.5" />}
              {chatText.searchMessages}
            </Button>
          )}
        </form>

        {submitted && selectableHits.length > 0 && (
          <div className="flex shrink-0 items-center gap-0.5 text-xs text-muted-foreground">
            <span className="px-1 tabular">
              {formatMessage(conversationText.searchHitCounter, {
                current: Math.max(1, (activeIndex >= 0 ? activeIndex : 0) + 1),
                total: selectableHits.length,
              })}
            </span>
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              aria-label={conversationText.searchPrevHit}
              title={conversationText.searchPrevHit}
              onClick={() => stepHit(-1)}
            >
              <ChevronUp className="size-3.5" aria-hidden />
            </Button>
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              aria-label={conversationText.searchNextHit}
              title={conversationText.searchNextHit}
              onClick={() => stepHit(1)}
            >
              <ChevronDown className="size-3.5" aria-hidden />
            </Button>
          </div>
        )}

        <div className="flex shrink-0 items-center gap-1">
          {!localAgent && onChangeSender && (
            <SenderFilterPopover value={senderID} senders={senders} onChange={onChangeSender} />
          )}
          {!localAgent && onChangeType && (
            <TypeFilterPopover value={type} onChange={onChangeType} />
          )}
          {sessionID && onJumpDate && onSelectDateRange && onClearDate && (
            <DateJumpPopover
              channelID={channel.id}
              sessionID={sessionID}
              activeDate={date}
              activeStart={start}
              activeEnd={end}
              onJumpDate={onJumpDate}
              onSelectRange={onSelectDateRange}
              onClear={onClearDate}
            />
          )}
          {hasActiveFilters && onClearAllFilters && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={onClearAllFilters}
              className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
            >
              {chatText.clearAllFilters}
            </Button>
          )}
          <Button type="button" size="icon-sm" variant="ghost" aria-label={chatText.closeDrawer} onClick={onClose}>
            <X className="size-4" aria-hidden />
          </Button>
        </div>
      </div>

      {search.error && (
        <div className="absolute right-0 left-0 top-full z-20 border-b bg-background px-3 py-2 shadow-popover">
          <p role="alert" className="text-xs text-destructive">
            {errorMessage(search.error)}
          </p>
        </div>
      )}

      {submitted && !search.isPending && !search.error && (
        <div className="absolute right-0 left-0 top-full z-20 border-b bg-background shadow-popover">
          <div className="flex items-center justify-between border-b bg-muted/40 px-3 py-1 text-[11px] text-muted-foreground">
            <span>{chatText.resultsAcrossEntireSession}</span>
            <button
              type="button"
              aria-label={chatText.clearSearch}
              onClick={() => {
                setSubmitted(false);
                setHitsAndIndex([], -1);
                search.reset();
              }}
              className="rounded p-0.5 text-faint hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </button>
          </div>
          <div className="max-h-[min(15rem,40vh)] overflow-y-auto">
            {hits.length === 0 ? (
              <p className="px-3 py-3 text-xs text-muted-foreground">
                {backupNotReady ? chatText.backupNotReadyYet : chatText.noSearchResults}
              </p>
            ) : (
              <ul className="divide-y">
                {hits.map((hit, index) => {
                  const isActiveHit = index === activeIndex;
                  const content = (
                    <>
                      <div className="flex items-baseline justify-between gap-2 text-xs">
                        <span className="truncate font-medium text-foreground">{hit.senderName || hit.senderID}</span>
                        {hit.time && <span className="shrink-0 text-[11px] text-muted-foreground tabular">{formatRelative(hit.time)}</span>}
                      </div>
                      <p className="line-clamp-2 text-xs text-muted-foreground">{hit.content}</p>
                    </>
                  );
                  return (
                    <li key={hit.id || `${hit.senderName}-${hit.content}-${index}`}>
                      {hit.id ? (
                        <button
                          type="button"
                          onClick={() => {
                            setHitsAndIndex(hits, index);
                            onSelectHit({ ...hit, type: "text" } as Message);
                          }}
                          className={cn(
                            "flex w-full flex-col gap-0.5 px-3 py-2 text-left transition-colors hover:bg-hover",
                            isActiveHit && "bg-selected",
                          )}
                        >
                          {content}
                        </button>
                      ) : (
                        <div className="flex flex-col gap-0.5 px-3 py-2">{content}</div>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
