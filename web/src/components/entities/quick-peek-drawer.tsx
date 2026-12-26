import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowUpRight, X } from "lucide-react";
import { ChannelIcon } from "@/components/channel-icon";
import { formatMessageCount30d, TagPill } from "@/components/entities/entity-ui";
import { useEvidencePeek } from "@/components/evidence-peek";
import { SourceAvatar } from "@/components/source-avatar";
import { Skeleton, Timestamp } from "@/components/ui/display";
import {
  client,
  unwrap,
  type Channel,
  type DirectoryItem,
  type IdentityDetail,
  type IdentityMessagesResp,
  type IdentityStatsResp,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { archiveReasonLabel, entityKeys, formatDirectoryChannelContext, resolveEntityMemberKey } from "@/lib/entities";
import { isRemoteConnected, remotesListQuery } from "@/lib/remotes";
import { parseIdentityReference } from "@/lib/workspace";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

/** QuickPeekDrawer provides a lightweight Space-bar side preview for the highlighted directory row. */
export function QuickPeekDrawer({
  identityURI,
  directoryItem,
  channels,
  isAdmin,
  onClose,
  onOpenFull,
}: {
  identityURI: string;
  directoryItem?: DirectoryItem;
  channels?: readonly Channel[];
  isAdmin: boolean;
  onClose: () => void;
  onOpenFull: (uri: string) => void;
}) {
  useLocale();
  const evidencePeek = useEvidencePeek();
  const parsed = parseIdentityReference(identityURI);

  const detailQuery = useQuery({
    queryKey: entityKeys.detail(identityURI, "all"),
    queryFn: () =>
      unwrap<IdentityDetail>(
        client.GET("/api/v1/identities/detail", {
          params: { query: { uri: identityURI, scope: "all" } },
        }),
      ),
    retry: false,
  });

  const detail = detailQuery.data;
  const memberKey = resolveEntityMemberKey(detail, identityURI, "all");

  const messagesQuery = useQuery({
    queryKey: entityKeys.messagesPreview(identityURI, "all", 3, memberKey),
    enabled: Boolean(detail),
    queryFn: () =>
      unwrap<IdentityMessagesResp>(
        client.GET("/api/v1/identities/messages", {
          params: { query: { uri: identityURI, scope: "all", sessionKind: "all", limit: 3 } },
        }),
      ),
    retry: false,
  });

  const statsQuery = useQuery({
    queryKey: entityKeys.stats(identityURI, "all", memberKey),
    enabled: Boolean(detail?.stats?.messageCount30dPending),
    queryFn: () =>
      unwrap<IdentityStatsResp>(
        client.GET("/api/v1/identities/stats", {
          params: { query: { uri: identityURI, scope: "all" } },
        }),
      ),
    retry: false,
  });

  const useAsyncStats = Boolean(detail?.stats?.messageCount30dPending);
  const statsPending = useAsyncStats && statsQuery.isPending;
  const resolvedMessageCount30d = useAsyncStats
    ? (statsQuery.data?.messageCount30d ?? null)
    : detail?.stats?.messageCount30d;
  const resolvedMessageCount30dApprox = useAsyncStats
    ? Boolean(statsQuery.data?.messageCount30dApprox)
    : Boolean(detail?.stats?.messageCount30dApprox);
  const resolvedMessageCount30dCoverage = useAsyncStats
    ? (statsQuery.data?.coverage ?? detail?.coverage)
    : detail?.coverage;

  const kind = detail?.kind ?? directoryItem?.kind ?? parsed?.kind ?? "contact";
  const isGroup = kind === "group";
  const channelID = detail?.channelID ?? directoryItem?.channelID ?? parsed?.channelID ?? "";
  const sourceID = detail?.sourceID ?? directoryItem?.sourceID ?? parsed?.sourceID ?? "";
  const name = detail?.name || directoryItem?.name || sourceID || entitiesText.unknownName;
  const labels = detail?.labels ?? directoryItem?.labels ?? [];
  const accountCount = detail?.person?.accountCount ?? directoryItem?.accountCount ?? 1;
  const channel = channels?.find((c) => c.id === channelID);
  const originMorningName = detail?.originMorningName || directoryItem?.originMorningName || "";
  const originMorningID = directoryItem?.originMorningID || "";
  const isOrphaned = Boolean(detail?.orphaned ?? directoryItem?.orphaned);
  const resolvedArchiveReason = detail?.archiveReason ?? directoryItem?.archiveReason;
  const remotesQuery = useQuery({
    ...remotesListQuery(),
    enabled: isAdmin && Boolean(isOrphaned && resolvedArchiveReason === "channel_removed"),
    retry: false,
  });
  const matchedRemote = (originMorningID || originMorningName)
    ? remotesQuery.data?.items?.find(
        (r) =>
          !r.local
          && (
            (originMorningID && r.id === originMorningID)
            || (originMorningName && (r.name === originMorningName || r.alias === originMorningName))
          ),
      )
    : undefined;
  const originConnected = Boolean(matchedRemote && isRemoteConnected(matchedRemote));
  const confirmedDisconnected = Boolean(matchedRemote && !originConnected);
  const archivedChannelName =
    detail?.channelName || directoryItem?.channelName || detail?.accounts?.[0]?.channelName || channelID;
  const chCtx = formatDirectoryChannelContext(
    {
      channelID,
      channelType: channel?.type ?? directoryItem?.channelType ?? "",
      remote: detail?.channelRemote ?? directoryItem?.remote,
      originMorningName,
    },
    channels,
  );
  const subtitle =
    detail?.aggregatedProfile?.company
      ? [detail.aggregatedProfile.company, detail.aggregatedProfile.job].filter(Boolean).join(" · ")
      : detail?.summary || directoryItem?.summary || chCtx.full || channelLabel(channel, channelID);
  const recentMessages = messagesQuery.data?.items ?? [];

  return (
    <aside
      role="region"
      aria-label={name}
      data-quick-peek-drawer=""
      className="fixed inset-y-0 right-0 z-40 flex w-full max-w-[380px] flex-col border-l border-border bg-background shadow-peek"
    >
      <div className="titlebar-inset-right flex h-titlebar shrink-0 items-center justify-between border-b border-border pl-3.5 [--titlebar-right-pad:0.875rem]">
        <span className="truncate text-xs font-medium text-muted-foreground">{name}</span>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => onOpenFull(identityURI)}
            className="inline-flex h-7 items-center gap-1 rounded-control border border-border bg-card px-2.5 text-xs font-medium text-foreground transition-colors hover:bg-hover"
          >
            <span>{entitiesText.openFullDetail}</span>
            <ArrowUpRight className="size-3.5" aria-hidden />
          </button>
          <button
            type="button"
            onClick={onClose}
            aria-label={entitiesText.closeDetails}
            title={`${entitiesText.closeDetails} (Space / Esc)`}
            className="flex size-7 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
          >
            <X className="size-4" aria-hidden />
          </button>
        </div>
      </div>

      <div className="flex-1 space-y-4 overflow-y-auto p-4 pb-16">
        <div className="flex items-start gap-3">
          <SourceAvatar
            channelID={channelID}
            contactID={isGroup ? undefined : sourceID}
            groupID={isGroup ? sourceID : undefined}
            name={name}
            id={identityURI}
            avatarURL={detail?.avatarURL ?? directoryItem?.avatarURL}
            size={44}
            prefetched
          />
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="truncate text-[15px] font-semibold text-foreground">{name}</span>
              {accountCount >= 2 && (
                <span className="shrink-0 rounded-pill bg-muted px-2 py-0.5 text-[10px] font-medium text-muted-foreground tabular">
                  {formatMessage(entitiesText.accountsCount, { count: accountCount })}
                </span>
              )}
              {isOrphaned && (
                <span className="shrink-0 rounded bg-warning-soft px-1.5 py-0.5 text-[10px] font-medium text-warning">
                  {archiveReasonLabel(resolvedArchiveReason)}
                </span>
              )}
              {directoryItem?.isGroupMemberOnly && (
                <span className="shrink-0 rounded border border-border px-1.5 py-0.5 text-[10px] text-muted-foreground">
                  {entitiesText.groupStranger}
                </span>
              )}
            </div>
            <p className="mt-0.5 truncate text-xs text-muted-foreground">{subtitle}</p>
            {labels.length > 0 && (
              <div className="mt-2 flex flex-wrap gap-1">
                {labels.map((label) => (
                  <TagPill key={label} label={label} />
                ))}
              </div>
            )}
          </div>
        </div>

        {isOrphaned && (
          <div
            role="status"
            data-quick-peek-archived=""
            className="grid gap-1.5 rounded-card border border-border-subtle bg-muted/40 p-3 text-xs"
          >
            <span className="font-medium text-foreground">
              {resolvedArchiveReason === "channel_disabled"
                ? entitiesText.archivedSourceDisabledTitle
                : resolvedArchiveReason === "channel_removed"
                  ? entitiesText.archivedSourceRemovedTitle
                  : entitiesText.archivedSourceMissingTitle}
            </span>
            <span className="text-muted-foreground">
              {resolvedArchiveReason === "channel_disabled"
                ? formatMessage(entitiesText.archivedSourceDisabledDesc, {
                    channelID: archivedChannelName,
                  })
                : resolvedArchiveReason === "channel_removed"
                  ? originConnected && originMorningName
                    ? formatMessage(entitiesText.archivedSourceRemovedConnectedDesc, {
                        channelID: archivedChannelName,
                        device: originMorningName,
                      })
                    : formatMessage(entitiesText.archivedSourceRemovedDesc, {
                        channelID: archivedChannelName,
                      })
                  : entitiesText.archivedSourceMissingDesc}
            </span>
            {isAdmin && resolvedArchiveReason === "channel_disabled" && channelID && (
              <Link
                to="/channels/$channelID/info"
                params={{ channelID }}
                className="font-medium text-primary hover:underline"
              >
                {entitiesText.goEnableChannel}
              </Link>
            )}
            {isAdmin && resolvedArchiveReason === "channel_removed" && (
              originConnected && matchedRemote ? (
                <Link
                  to="/admin/remotes/$remoteID"
                  params={{ remoteID: matchedRemote.id }}
                  className="font-medium text-primary hover:underline"
                >
                  {entitiesText.goRemoteDevices}
                </Link>
              ) : (
                <Link to="/admin/remotes" className="font-medium text-primary hover:underline">
                  {confirmedDisconnected && originMorningName
                    ? formatMessage(entitiesText.reconnectDevice, { device: originMorningName })
                    : entitiesText.goRemoteDevices}
                </Link>
              )
            )}
          </div>
        )}

        {detailQuery.isPending ? (
          <Skeleton className="h-16" />
        ) : (
          <div className="grid grid-cols-3 gap-px overflow-hidden rounded-card border border-border bg-border">
            <div className="bg-card px-3 py-2">
              <div className="text-[11px] text-muted-foreground">{entitiesText.metricMessages30d}</div>
              <div className="mt-0.5 text-sm font-semibold text-foreground tabular">
                {statsPending ? (
                  <Skeleton className="h-4 w-8" />
                ) : (
                  formatMessageCount30d(
                    resolvedMessageCount30d,
                    resolvedMessageCount30dCoverage,
                    resolvedMessageCount30dApprox,
                  )
                )}
              </div>
            </div>
            <div className="bg-card px-3 py-2">
              <div className="text-[11px] text-muted-foreground">
                {isGroup ? entitiesText.metricMembers : entitiesText.metricSharedGroups}
              </div>
              <div className="mt-0.5 text-sm font-semibold text-foreground tabular">
                {isGroup ? (detail?.groupProfile?.memberCount ?? 0) : (detail?.stats?.groupCount ?? 0)}
              </div>
            </div>
            <div className="bg-card px-3 py-2">
              <div className="text-[11px] text-muted-foreground">{entitiesText.metricContent}</div>
              <div className="mt-0.5 text-sm font-semibold text-foreground tabular">
                {detail?.stats?.refCount ?? detail?.refCount ?? directoryItem?.refCount ?? 0}
              </div>
            </div>
          </div>
        )}

        {isAdmin && detail?.note && (
          <div className="rounded-card border border-border-subtle bg-card p-3">
            <div className="mb-1 text-[11px] font-medium text-muted-foreground">{entitiesText.note}</div>
            <p className="whitespace-pre-line text-xs leading-relaxed text-foreground">{detail.note}</p>
          </div>
        )}

        {detail && messagesQuery.isPending && recentMessages.length === 0 && (
          <div className="space-y-2" data-quick-peek-messages-skeleton="">
            <div className="text-[11px] font-medium text-muted-foreground">
              {entitiesText.recentMessages}
            </div>
            <Skeleton className="h-14" />
            <Skeleton className="h-14" />
          </div>
        )}

        {isOrphaned &&
          (resolvedArchiveReason === "channel_removed" || resolvedArchiveReason === "channel_disabled") &&
          !messagesQuery.isPending &&
          recentMessages.length === 0 && (
            <div className="space-y-1">
              <div className="text-[11px] font-medium text-muted-foreground">
                {entitiesText.recentMessages}
              </div>
              <p className="text-xs text-muted-foreground">{entitiesText.archivedMessagesUnavailable}</p>
            </div>
          )}

        {recentMessages.length > 0 && (
          <div className="space-y-2">
            <div className="text-[11px] font-medium text-muted-foreground">
              {entitiesText.recentMessages}
            </div>
            {recentMessages.map((msg) => (
              <button
                key={`${msg.channelID}:${msg.sessionID}:${msg.messageID}`}
                type="button"
                onClick={() => {
                  if (evidencePeek.available && msg.messageURI) {
                    evidencePeek.openEvidence(msg.messageURI);
                  }
                }}
                className="block w-full rounded-card border border-border-subtle bg-card p-2.5 text-left text-xs transition-colors hover:bg-hover"
              >
                <div className="mb-1 flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                  <span className="flex min-w-0 items-center gap-1 font-medium text-foreground/85">
                    <ChannelIcon
                      type={msg.channelType}
                      icon={channels?.find((c) => c.id === msg.channelID)?.icon}
                      size={11}
                      tone="tinted"
                    />
                    <span className="truncate">{msg.sessionName || msg.sessionID}</span>
                  </span>
                  <span className="shrink-0 tabular">
                    <Timestamp value={msg.time} />
                  </span>
                </div>
                <p className="line-clamp-2 leading-relaxed text-muted-foreground">{msg.content}</p>
              </button>
            ))}
          </div>
        )}
      </div>
    </aside>
  );
}
