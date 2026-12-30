import { useInfiniteQuery } from "@tanstack/react-query";
import { MessageSquare, X } from "lucide-react";
import { useState } from "react";
import { useLocale } from "@/locales/runtime";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { client, unwrap, type Message, type Page } from "@/lib/api";
import { compareTime } from "@/lib/utils";
import { MessageRow } from "./message-row";

/**
 * ThreadDrawer displays replies in a message's child subsession inside the unified 320px
 * right panel slot (docked at >=1240px, overlay below).
 */
export function ThreadDrawer({
  channelID,
  sessionID,
  anchor,
  onClose,
}: {
  channelID: string;
  sessionID: string;
  anchor: Message;
  onClose: () => void;
}) {
  useLocale();
  const subsessions = anchor.subsessions ?? [];
  const [selectedSubID, setSelectedSubID] = useState(subsessions[0]?.id ?? "");
  const activeSub = subsessions.find((s) => s.id === selectedSubID) ?? subsessions[0];
  const subsessionID = activeSub?.id ?? "";

  const query = useInfiniteQuery({
    queryKey: ["thread-messages", channelID, sessionID, subsessionID],
    enabled: Boolean(subsessionID),
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<Page<Message>>(
        client.GET("/api/v1/channels/{channelID}/sessions/{sessionID}/messages", {
          params: {
            path: { channelID, sessionID },
            query: {
              subsessionID,
              limit: 40,
              ...(pageParam ? { before: pageParam } : {}),
            },
          },
        }),
      ),
    getNextPageParam: (lastPage) =>
      lastPage.pagination?.has_more_before ? lastPage.pagination.before_cursor : undefined,
  });

  const repliesByID = new Map<string, Message>();
  for (const page of [...(query.data?.pages ?? [])].reverse()) {
    for (const item of page?.items ?? []) {
      repliesByID.set(item.id, item);
    }
  }
  const replies = [...repliesByID.values()].sort(
    (a, b) => compareTime(a.time, b.time) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0),
  );

  return (
    <>
      <div aria-hidden onClick={onClose} className="absolute inset-0 z-20 bg-scrim/40 wide:hidden" />
      <aside
        role="region"
        aria-label={conversationText.threadTitle}
        className="absolute inset-y-0 right-0 z-30 flex w-80 max-w-full shrink-0 flex-col border-l bg-background shadow-peek wide:static wide:z-auto wide:shadow-none"
      >
        <div className="flex h-11 shrink-0 items-center justify-between gap-2 border-b px-3">
          <div className="flex min-w-0 items-center gap-1.5">
            <MessageSquare className="size-4 shrink-0 text-muted-foreground" aria-hidden />
            <h2 className="truncate text-sm font-semibold text-foreground">
              {activeSub?.name || conversationText.threadTitle}
            </h2>
          </div>
          <Button type="button" variant="ghost" size="icon-sm" aria-label={chatText.closeDrawer} onClick={onClose}>
            <X className="size-4" aria-hidden />
          </Button>
        </div>

        {subsessions.length > 1 && (
          <div className="flex gap-1 overflow-x-auto border-b px-3 py-1.5">
            {subsessions.map((sub, idx) => (
              <button
                key={sub.id || idx}
                type="button"
                onClick={() => setSelectedSubID(sub.id ?? "")}
                className={
                  sub.id === subsessionID
                    ? "shrink-0 rounded-pill bg-selected px-2.5 py-1 text-xs font-medium text-foreground"
                    : "shrink-0 rounded-pill px-2.5 py-1 text-xs text-muted-foreground hover:bg-hover hover:text-foreground"
                }
              >
                {sub.name || `${conversationText.threadTitle} ${idx + 1}`}
              </button>
            ))}
          </div>
        )}

        <div className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden">
          <div className="border-b border-border-subtle bg-muted/25 py-2">
            <MessageRow message={anchor} avatars readOnly />
          </div>

          {query.isLoading ? (
            <div className="grid gap-3 p-3">
              <Skeleton className="h-12 w-full" />
              <Skeleton className="h-12 w-full" />
            </div>
          ) : query.isError ? (
            <div className="p-3">
              <LoadError resource="messages" error={query.error} onRetry={() => void query.refetch()} />
            </div>
          ) : replies.length === 0 ? (
            <p className="p-4 text-center text-xs text-muted-foreground">{conversationText.threadEmpty}</p>
          ) : (
            <div className="py-1">
              {replies.map((reply) => (
                <MessageRow key={reply.id} message={reply} avatars readOnly />
              ))}
            </div>
          )}

          {query.hasNextPage && (
            <div className="p-3 text-center">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={query.isFetchingNextPage}
                onClick={() => void query.fetchNextPage()}
              >
                {query.isFetchingNextPage ? chatText.loadingMore : conversationText.inspectorLoadMore}
              </Button>
            </div>
          )}
        </div>
      </aside>
    </>
  );
}
