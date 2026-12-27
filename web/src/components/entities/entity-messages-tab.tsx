import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRight, MessagesSquare } from "lucide-react";
import { useState } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { CoverageNotice, mergeCoverages } from "@/components/entities/entity-ui";
import { useEvidencePeek } from "@/components/evidence-peek";
import { LoadError, Skeleton, Timestamp } from "@/components/ui/display";
import {
  client,
  unwrap,
  type Channel,
  type IdentityDetailCoverage,
  type IdentityMessagesResp,
  type IdentitySessionsResp,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { chatLink } from "@/lib/chat-link";
import { entityKeys, type EntityScope } from "@/lib/entities";
import { compact } from "@/lib/query";
import { cn } from "@/lib/utils";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

/** EntityMessagesTab renders targeted sessions and cursor-paginated cross-session messages with honest coverage disclosure. */
export function EntityMessagesTab({
  identityURI,
  scope,
  memberKey,
  isGroup,
  channels,
  detailCoverage,
  excludeChannelIDs,
  fallbackChannelNames,
}: {
  identityURI: string;
  scope: EntityScope;
  memberKey: string;
  isGroup: boolean;
  channels?: readonly Channel[];
  detailCoverage?: IdentityDetailCoverage;
  excludeChannelIDs?: readonly string[];
  fallbackChannelNames?: Readonly<Record<string, string>>;
}) {
  useLocale();
  const evidencePeek = useEvidencePeek();
  const [sessionKind, setSessionKind] = useState<"all" | "group" | "dm">("all");

  const sessionsQuery = useQuery({
    queryKey: entityKeys.sessions(identityURI, scope, 20, memberKey),
    queryFn: () =>
      unwrap<IdentitySessionsResp>(
        client.GET("/api/v1/identities/sessions", {
          params: { query: { uri: identityURI, scope, limit: 20 } },
        }),
      ),
    retry: false,
  });

  const messagesQuery = useInfiniteQuery({
    queryKey: entityKeys.messagesInfinite(
      identityURI,
      scope,
      isGroup ? "all" : sessionKind,
      memberKey,
    ),
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<IdentityMessagesResp>(
        client.GET("/api/v1/identities/messages", {
          params: {
            query: {
              uri: identityURI,
              ...compact({
                scope,
                sessionKind: isGroup ? "all" : sessionKind,
                after: pageParam,
                limit: 30,
              }),
            },
          },
        }),
      ),
    getNextPageParam: (lastPage) =>
      lastPage.hasMoreAfter && lastPage.afterCursor ? lastPage.afterCursor : undefined,
    retry: false,
  });

  const messages = messagesQuery.data?.pages.flatMap((page) => page.items ?? []) ?? [];
  const sessions = sessionsQuery.data?.items ?? [];
  const messagesCoverage = mergeCoverages(
    ...(messagesQuery.data?.pages ?? []).map((page) => page.coverage),
  );
  const baseCoverage = mergeCoverages(detailCoverage, sessionsQuery.data?.coverage);
  const onlineUnbackedSet = new Set([
    ...(detailCoverage?.liveChannels ?? []),
    ...(sessionsQuery.data?.coverage?.liveChannels ?? []),
    ...(messagesCoverage?.liveChannels ?? []),
  ]);
  const offlineBaseUnbacked = (baseCoverage?.unbackedChannels ?? []).filter(
    (id) => !onlineUnbackedSet.has(id),
  );
  const mergedCoverage = mergeCoverages(
    {
      indexPending: baseCoverage?.indexPending,
      unbackedChannels: offlineBaseUnbacked,
      unavailableChannels: baseCoverage?.unavailableChannels,
      incompleteChannels: baseCoverage?.incompleteChannels,
    },
    messagesCoverage,
  );
  const coverage = mergedCoverage
    ? {
        ...mergedCoverage,
        liveChannels: undefined,
      }
    : undefined;

  const channelName = (channelID: string) => {
    const ch = channels?.find((c) => c.id === channelID);
    return ch ? channelLabel(ch) : channelID;
  };
  const channelIcon = (channelID: string) => channels?.find((c) => c.id === channelID)?.icon;

  return (
    <div role="tabpanel" aria-labelledby="tab-messages" className="mt-5 space-y-4">
      <CoverageNotice
        coverage={coverage}
        channels={channels}
        context="messages"
        excludeChannelIDs={excludeChannelIDs}
        fallbackNames={fallbackChannelNames}
      />

      {sessions.length > 0 && (
        <section
          data-entity-sessions=""
          className="rounded-card border border-border bg-card p-3.5"
        >
          <div className="mb-2 flex items-center gap-1.5 text-xs font-semibold text-foreground">
            <MessagesSquare className="size-3.5 text-muted-foreground" aria-hidden />
            <span>{entitiesText.sessionsHeading}</span>
          </div>
          <div className="flex flex-wrap gap-1.5">
            {sessions.map((ses) => {
              const target = chatLink({ channelID: ses.channelID, sessionID: ses.sessionID });
              return (
                <Link
                  key={ses.sessionURI}
                  to={target.to}
                  params={target.params}
                  search={target.search}
                  className="inline-flex max-w-full items-center gap-1.5 rounded-control border border-border-subtle bg-muted/20 px-2.5 py-1.5 text-xs text-foreground transition-colors hover:border-border hover:bg-hover"
                >
                  <ChannelIcon type={ses.channelType} icon={channelIcon(ses.channelID)} size={12} tone="tinted" />
                  <span className="max-w-44 truncate font-medium">
                    {ses.name || ses.sessionID}
                  </span>
                  <span className="shrink-0 text-[10px] text-faint">
                    {channelName(ses.channelID)}
                  </span>
                </Link>
              );
            })}
          </div>
        </section>
      )}

      <div className="flex items-center justify-between gap-2">
        {!isGroup ? (
          <div className="flex items-center gap-1 rounded-control bg-seg-track p-0.5 text-xs">
            {(
              [
                ["all", entitiesText.messageScopeAll],
                ["group", entitiesText.messageScopeGroup],
                ["dm", entitiesText.messageScopeDm],
              ] as const
            ).map(([key, label]) => (
              <button
                key={key}
                type="button"
                onClick={() => setSessionKind(key)}
                className={cn(
                  "rounded-[5px] px-2.5 py-1 transition-colors",
                  sessionKind === key
                    ? "bg-card font-medium text-foreground shadow-xs"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                {label}
              </button>
            ))}
          </div>
        ) : (
          <div />
        )}
        <span className="text-xs text-muted-foreground tabular">
          {formatMessage(entitiesText.messagesCount, { count: messages.length })}
        </span>
      </div>

      {messagesQuery.isPending ? (
        <div className="space-y-2">
          <Skeleton className="h-16" />
          <Skeleton className="h-16" />
          <Skeleton className="h-16" />
        </div>
      ) : messagesQuery.error ? (
        <LoadError
          resource="messages"
          error={messagesQuery.error}
          onRetry={() => void messagesQuery.refetch()}
        />
      ) : messages.length === 0 ? (
        <div className="rounded-card border border-border-subtle bg-card p-10 text-center text-xs text-muted-foreground">
          {entitiesText.noRecentMessages}
        </div>
      ) : (
        <div className="overflow-hidden rounded-card border border-border bg-card">
          <div className="divide-y divide-border-subtle">
            {messages.map((msg) => (
              <button
                key={`${msg.channelID}:${msg.sessionID}:${msg.messageID}`}
                type="button"
                onClick={() => {
                  if (evidencePeek.available && msg.messageURI) {
                    evidencePeek.openEvidence(msg.messageURI);
                  }
                }}
                className="group flex w-full items-start gap-3 px-4 py-3.5 text-left transition-colors hover:bg-hover/60"
              >
                <span className="mt-0.5 shrink-0">
                  <ChannelIcon type={msg.channelType} icon={channelIcon(msg.channelID)} size={15} tone="tinted" />
                </span>
                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <div className="flex min-w-0 items-center gap-2">
                      <span className="truncate font-medium text-foreground">
                        {msg.sessionName || msg.sessionID}
                      </span>
                      <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                        {msg.sessionKind === "dm"
                          ? entitiesText.directMessageTag
                          : entitiesText.groupMessageTag}
                      </span>
                      {msg.senderName && isGroup && (
                        <span className="truncate text-[11px] text-muted-foreground">
                          {msg.senderName}
                        </span>
                      )}
                    </div>
                    <span className="shrink-0 text-[11px] text-muted-foreground tabular">
                      <Timestamp value={msg.time} />
                    </span>
                  </div>
                  <p className="text-[13px] leading-relaxed text-foreground">
                    {msg.content || msg.type}
                  </p>
                </div>
                <ChevronRight
                  className="mt-1 size-4 shrink-0 text-faint opacity-0 transition-opacity group-hover:opacity-100"
                  aria-hidden
                />
              </button>
            ))}
          </div>

          {messagesQuery.hasNextPage && (
            <div className="border-t border-border-subtle px-4 py-2.5 text-center">
              <button
                type="button"
                disabled={messagesQuery.isFetchingNextPage}
                onClick={() => void messagesQuery.fetchNextPage()}
                className="inline-flex h-7 items-center rounded-control border border-border bg-background px-3 text-xs font-medium text-foreground transition-colors hover:bg-hover disabled:opacity-50"
              >
                {entitiesText.loadMoreMessages}
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
