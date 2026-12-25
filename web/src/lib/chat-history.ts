import { chatText } from "@/locales/chat";
import { liveCopy } from "@/locales/operations-copy";
import { replaceEqualDeep, useInfiniteQuery, useQuery, useQueryClient, type InfiniteData, type QueryClient, type QueryFunctionContext } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { ApiError, client, unwrap, type Message, type Page, type Session } from "./api";
import { chatLink, chatTime } from "./chat-link";
import { channelOf, useEvents } from "./events";
import { refreshLive } from "./live-cache";
import { scopeLabels, sessionKey } from "./scope-labels";
import { CursorTracker, type CursorDirection } from "./query";

/** Messages per page. Small pages keep each load quick; scrolling loads the next one early. */
const MESSAGE_LIMIT = 30;
/**
 * Pages kept in memory. Scrolling far back drops the pages at the other end, and scrolling back
 * reloads them, so the DOM holds about MESSAGE_LIMIT × MESSAGE_PAGES rows however long the
 * history is; realtime messages add to the newest page until the next reload. The first context
 * block combines two adjacent pages, so a context window gets one fewer block.
 */
const MESSAGE_PAGES = 8;

export const sessionsKey = (channelID: string, filter = "") =>
  filter ? (["sessions", channelID, filter] as const) : (["sessions", channelID] as const);

export const messagesKey = (channelID: string, sessionID: string) => ["messages", channelID, sessionID, "latest"] as const;

/** needsLatestMessageReset reports whether cached latest-mode pages include evicted newest or extra older pages. */
export function needsLatestMessageReset(queryClient: QueryClient, channelID: string, sessionID: string): boolean {
  const data = queryClient.getQueryData<MessagePages>(messagesKey(channelID, sessionID));
  if (!data?.pages.length) return false;
  return Boolean(data.pages[0]?.newer) || data.pages.length > 1;
}

/** resetLatestMessageWindow drops evicted-newest cache or trims older pages so entering a session opens at the latest page. */
export function resetLatestMessageWindow(queryClient: QueryClient, channelID: string, sessionID: string): void {
  const queryKey = messagesKey(channelID, sessionID);
  const data = queryClient.getQueryData<MessagePages>(queryKey);
  if (!data?.pages.length) return;
  if (data.pages[0]?.newer) {
    queryClient.removeQueries({ queryKey, exact: true });
    return;
  }
  if (data.pages.length > 1) {
    queryClient.setQueryData<MessagePages>(queryKey, {
      pages: [data.pages[0]],
      pageParams: [data.pageParams[0]],
    });
  }
}

/** useLatestMessageWindowReset trims or clears stale cached history before a latest-mode conversation mounts. */
export function useLatestMessageWindowReset(channelID: string, sessionID: string, enabled: boolean): boolean {
  const queryClient = useQueryClient();
  const [ready, setReady] = useState(() => !enabled || !needsLatestMessageReset(queryClient, channelID, sessionID));
  useLayoutEffect(() => {
    if (ready) return;
    resetLatestMessageWindow(queryClient, channelID, sessionID);
    setReady(true);
  }, [ready, queryClient, channelID, sessionID]);
  return ready;
}

const sessionName = (session: Session) => session.name ?? "";

const harnessOpening = /^<(environment_context|permissions|collaboration_mode|system-reminder)(?:\s[^>]*)?>/u;

function promptText(content: string): string {
  const raw = `\n${content.replace(/\r\n/g, "\n")}`;
  const taskDelimiter = raw.lastIndexOf("\n=== TASK ===\n");
  const requestDelimiter = raw.lastIndexOf("<USER_REQUEST>");
  const task = taskDelimiter > requestDelimiter
    ? raw.slice(taskDelimiter + "\n=== TASK ===\n".length)
    : requestDelimiter >= 0
      ? raw.slice(requestDelimiter + "<USER_REQUEST>".length).split("</USER_REQUEST>", 1)[0]
      : raw;
  let text = task.trim();
  for (let opening = harnessOpening.exec(text); opening; opening = harnessOpening.exec(text)) {
    const close = `</${opening[1]}>`;
    const end = text.indexOf(close, opening[0].length);
    if (end < 0) return content.split("\n", 1)[0].trim();
    text = text.slice(end + close.length).trimStart();
  }
  return text.replace(/^#{1,6}\s+/u, "");
}

export function sessionPreview(content: string | undefined, title: string, directory?: string): string {
  const text = promptText(content ?? "").replace(/\s+/gu, " ");
  const displayTitle = title.replace(/…$/u, "").replace(/\s+/gu, " ");
  const remaining = text.startsWith(displayTitle) ? text.slice(displayTitle.length).replace(/^[\s·:：-]+/u, "") : text;
  return Array.from([directory, remaining].filter(Boolean).join(" · ").replace(/\s+/gu, " ")).slice(0, 120).join("").trimEnd();
}

/** sessionTitle returns a readable title for a session without exposing raw internal IDs. */
export function sessionTitle(session?: Pick<Session, "name" | "content" | "groupID">): string {
  const name = session?.name?.trim();
  const title = name && !harnessOpening.test(name) && !name.startsWith("<USER_REQUEST>") && !/^You +are +working +inside +Orca\b/iu.test(name)
    ? promptText(name)
    : "";
  const preview = (title || promptText(session?.content ?? "")).split("\n", 1)[0].trim();
  if (preview) {
    const chars = Array.from(preview);
    return chars.length > 80 ? `${chars.slice(0, 79).join("")}…` : preview;
  }
  return session?.groupID ? chatText.groupConversation : chatText.untitledConversation;
}

/** sessionCwd reads the optional working directory from a local Agent session payload. */
export function sessionCwd(session?: Pick<Session, "payload">): string | undefined {
  const raw = session?.payload && typeof session.payload === "object" ? (session.payload as Record<string, unknown>).cwd : undefined;
  return typeof raw === "string" && raw.trim() ? raw.trim() : undefined;
}

export async function readSessionPage({ client: queryClient, queryKey, pageParam }: QueryFunctionContext<readonly unknown[]>) {
  const channelID = String(queryKey[1] ?? "");
  const filter = typeof queryKey[2] === "string" && queryKey[2] ? queryKey[2] : undefined;
  const record = scopeLabels(queryClient).onPage((session: Session) => [sessionKey(channelID, session.id), sessionName(session)]);
  const after = typeof pageParam === "string" ? pageParam : undefined;
  const page = await unwrap<Page<Session>>(client.GET("/api/v1/channels/{channelID}/sessions", {
    params: { path: { channelID }, query: { after, limit: 100, ...(filter ? { filter } : {}) } },
  }));
  record(page.items);
  return page;
}

/** Every continuation retains its original range; crossing the boundary starts a fresh range unless strict bounds apply. */
export type PageParam = { before?: string; after?: string; start?: string; end?: string } | undefined;
type MessagePage = Page<Message> & { source: string; boundaryID?: string; dateFallback?: boolean; older?: PageParam; newer?: PageParam };
export type MessagePages = InfiniteData<MessagePage, PageParam>;
type Target = { message?: Message; time?: string; source?: string; notice?: "near-time" | "no-time" | "original-unavailable"; latest?: boolean };

export type HistoryFilters = {
  date?: string;
  start?: string;
  end?: string;
  senderID?: string;
  type?: string;
};

class ChatSourceChangedError extends Error {}

export function pageEdges(page: Page<Message>, range: PageParam, strictBounds = false): Pick<MessagePage, "older" | "newer"> {
  return {
    older: page.pagination.has_more_before ? { start: range?.start, end: range?.end, before: page.pagination.before_cursor }
      : !strictBounds && range?.start ? { end: range.start } : undefined,
    newer: page.pagination.has_more_after ? { start: range?.start, end: range?.end, after: page.pagination.after_cursor }
      : !strictBounds && range?.end ? { start: range.end } : undefined,
  };
}

/** useChatHistory shares loaded pages and reuses unchanged messages by ID even when their position shifts on refetch. */
export function useChatHistory(
  channelID: string,
  sessionID: string,
  messageID: string | undefined,
  at: string | undefined,
  attempt: number,
  restart: (automatic?: boolean) => void,
  filters: HistoryFilters = {},
) {
  const { date, start, end, senderID, type } = filters;
  const locating = !!(messageID || at);
  const jumpingDate = !locating && !!date;
  const strictRange = !locating && !jumpingDate && !!(start || end);
  const filtered = !!(senderID || type || jumpingDate || strictRange);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const scanned = useRef(1);
  const expectedSource = useRef<string | undefined>(undefined);
  const contextKey = ["messages", channelID, sessionID, "context", messageID, at, attempt] as const;
  const filteredKey = ["messages", channelID, sessionID, "window", date ?? "", start ?? "", end ?? "", senderID ?? "", type ?? "", attempt] as const;
  const key = locating ? contextKey : filtered ? filteredKey : messagesKey(channelID, sessionID);

  const target = useQuery({
    queryKey: ["message-target", channelID, sessionID, messageID, at, attempt],
    enabled: locating,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }): Promise<Target> => {
      if (!messageID) return { time: at, notice: "near-time" };
      try {
        const result = await client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}", {
          params: { path: { channelID, sessionID, messageID } }, signal,
        });
        const message = await unwrap<Message>(Promise.resolve(result));
        const time = chatTime(message.time) ?? at;
        return { message, time, source: result.response.headers.get("X-Morning-Source") ?? "", notice: time ? undefined : "no-time" };
      } catch (error) {
        if (!(error instanceof ApiError) || error.status !== 404) throw error;
        return { time: at, latest: !at, notice: "original-unavailable" };
      }
    },
  });

  const session = useQuery({
    queryKey: sessionKey(channelID, sessionID),
    queryFn: ({ queryKey }) => scopeLabels(queryClient).read(queryKey,
      unwrap<Session>(client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}", { params: { path: { channelID, sessionID } } })), sessionName),
    enabled: !!channelID,
    refetchInterval: (query) => query.state.data?.indexingState === "indexing" ? 3000 : false,
  });

  const wasIndexing = useRef(false);
  useEffect(() => {
    const indexing = session.data?.indexingState === "indexing";
    if (wasIndexing.current && session.data?.indexingState === "indexed") {
      void refreshLive(queryClient, { queryKey: ["messages", channelID, sessionID] });
    }
    wasIndexing.current = indexing;
  }, [session.data?.indexingState, queryClient, channelID, sessionID]);

  const initialPageParam: PageParam = jumpingDate
    ? { start: date }
    : strictRange
      ? { ...(start ? { start } : {}), ...(end ? { end } : {}) }
      : undefined;

  const pageTrackers = useRef({ after: new CursorTracker("after"), before: new CursorTracker("before") });
  const messages = useInfiniteQuery({
    queryKey: key,
    initialPageParam,
    enabled: !locating || !!target.data?.time || !!target.data?.latest,
    maxPages: locating ? MESSAGE_PAGES - 1 : MESSAGE_PAGES,
    structuralSharing: (oldData, newData) => {
      const previous = oldData as MessagePages | undefined;
      const next = newData as MessagePages;
      if (!previous) return next;
      const byID = new Map(previous.pages.flatMap((p) => p.items.map((m) => [m.id, m] as const)));
      return {
        ...next,
        pages: next.pages.map((p) => previous.pages.includes(p) ? p : {
          ...p,
          items: p.items.map((m) => replaceEqualDeep(byID.get(m.id), m)),
        }),
      };
    },
    gcTime: locating || filtered ? 0 : 5 * 60_000,
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ pageParam, signal }): Promise<MessagePage> => {
      const read = async (range: PageParam, limit = MESSAGE_LIMIT): Promise<MessagePage> => {
        const direction: CursorDirection = range?.after || range?.start && !range?.before ? "after" : "before";
        const requested = direction === "after" ? range?.after : range?.before;
        const result = await client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", {
          params: {
            path: { channelID, sessionID },
            query: {
              ...range,
              ...(senderID ? { senderID } : {}),
              ...(type ? { type } : {}),
              limit,
            },
          },
          signal,
        });
        const page = await unwrap<Page<Message>>(Promise.resolve(result));
        const source = result.response.headers.get("X-Morning-Source") ?? "";
        const expected = expectedSource.current ?? target.data?.source;
        if (expected !== undefined && expected !== source) throw new ChatSourceChangedError();
        expectedSource.current = source;
        if (!requested) pageTrackers.current[direction].reset();
        pageTrackers.current[direction].accept(page, requested);
        return { ...page, source, ...pageEdges(page, range, strictRange) };
      };
      if (!pageParam && target.data?.time) {
        const time = target.data.time;
        const [before, after] = await Promise.all([read({ end: time }), read({ start: time })]);
        return { ...after, items: [...before.items, ...after.items], older: before.older, boundaryID: after.items[0]?.id };
      }
      if (jumpingDate && pageParam?.start === date && !pageParam.after && !pageParam.before) {
        const forward = await read({ start: date }, 50);
        if (forward.items.length > 0) {
          return { ...forward, boundaryID: forward.items[0]?.id };
        }
        const earlier = await read({ end: date }, 50);
        return { ...earlier, dateFallback: true, boundaryID: earlier.items.at(-1)?.id };
      }
      const page = await read(pageParam);
      if (locating && pageParam?.after) scanned.current++;
      return page;
    },
    getNextPageParam: (last): PageParam => last.older,
    getPreviousPageParam: (first): PageParam => first.newer,
  });

  const items = useMemo(() => {
    const seen = new Set<string>();
    return (messages.data ? [...messages.data.pages].reverse().flatMap((p) => p.items ?? []) : [])
      .filter((m) => !seen.has(m.id) && !!seen.add(m.id));
  }, [messages.data]);
  const source = messages.data?.pages[0]?.source ?? target.data?.source;
  const dateFallback = Boolean(messages.data?.pages.some((p) => p.dateFallback));
  const atNewest = !locating && !filtered && messages.isSuccess && !messages.hasPreviousPage;
  const failure = target.error ?? messages.error;
  const sourceConflict = failure instanceof ChatSourceChangedError || failure instanceof ApiError && failure.status === 409;
  useEffect(() => {
    if (sourceConflict) restart(true);
  }, [sourceConflict, restart]);

  useEffect(() => {
    if ((locating || jumpingDate || strictRange) && failure instanceof ApiError && failure.status === 400) {
      toast.error(liveCopy(() => chatText.invalidLocationOpenedTheConversationInstead));
      void queryClient.resetQueries({ queryKey: messagesKey(channelID, sessionID), exact: true });
      void navigate({ ...chatLink({ channelID, sessionID }), replace: true });
    }
  }, [failure, locating, jumpingDate, strictRange, channelID, sessionID, navigate, queryClient]);

  return { locating, jumpingDate, strictRange, filtered, dateFallback, target, session, messages, items, source, atNewest, failure, sourceConflict, scanned, key };
}

/** useSessionListEvents batches message changes for three seconds before refreshing each affected Channel's session order. */
export function useSessionListEvents() {
  const queryClient = useQueryClient();
  const pending = useRef(new Set<string>());
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => {
    clearTimeout(timer.current);
    timer.current = undefined;
    pending.current.clear();
  }, []);
  useEvents(
    (event) => {
      if (event.type !== "message.created" && event.type !== "message.removed") return;
      const id = channelOf(event);
      if (!id) return;
      pending.current.add(id);
      if (timer.current) return;
      timer.current = setTimeout(() => {
        pending.current.forEach((c) => refreshLive(queryClient, { queryKey: ["sessions", c] }));
        pending.current.clear();
        timer.current = undefined;
      }, 3000);
    },
    () => refreshLive(queryClient, { queryKey: ["sessions"] }),
  );
}
