import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import {
  AlertCircle,
  ArrowRight,
  CheckCircle2,
  Clock,
  Copy,
  Database,
  KeyRound,
  RefreshCw,
  Trash2,
  Wifi,
} from "lucide-react";
import { useCallback, useState } from "react";
import { toast } from "sonner";
import { ChannelTasksCard, LocalAgentOverviewPanel } from "@/components/channel/channel-overview-cards";
import { channelPlatformActions } from "@/components/channel/channel-platform-actions";
import { useChannelWorkspace } from "@/components/channel/channel-workspace";
import { ChannelIcon, type ChannelIconSpec } from "@/components/channel-icon";
import { Section, StatusBadge, TechInfo } from "@/components/common";
import { PageHeader } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, ErrorState, LoadError, Skeleton, Spinner, Timestamp } from "@/components/ui/display";
import { Field, Input, Switch, Textarea } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Channel, type Schemas } from "@/lib/api";
import { canReadChannel, useSession } from "@/lib/auth";
import {
  channelAccessQuery,
  channelDirectoryQuery,
  channelKeys,
  channelLabel,
  channelSourceDeviceName,
  clearChannelDeleteGuard,
  invalidateDirectoryAndEntityCaches,
  isChannelDeleteGuarded,
  markChannelDeleted,
  markChannelDeleting,
  readChannel,
  updateChannel,
  useChannelDeleteGuard,
  useChannelsLive,
  useChannelSyncMutation,
  useChannelTraits,
} from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import {
  isAgentSessionChannelType,
  remoteChannelsQuery,
  remoteKeys,
  type DirectoryState,
  type RemoteChannelOffer,
} from "@/lib/remotes";
import { cn, formatDateTime } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

/** ChannelNamesSection edits the local name, alias, and comment of a Channel inline on its info page. */
export function ChannelNamesSection({ channel, onSaved }: { channel: Channel; onSaved?: () => void }) {
  const queryClient = useQueryClient();
  const [name, setName] = useState(channel.name ?? "");
  const [alias, setAlias] = useState(channel.alias ?? "");
  const [comment, setComment] = useState(channel.comment ?? "");
  const save = useMutation({
    mutationFn: () => updateChannel(queryClient, channel.id, { ...(channel.remote ? {} : { name }), alias, comment }),
    onSuccess: (value) => {
      queryClient.setQueryData(channelKeys.detail(channel.id), value);
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      toast.success(liveCopy(() => channelsText.accountNamesSaved));
      onSaved?.();
    },
  });
  const sourceDevice = channelSourceDeviceName(channel);
  return (
    <Section
      title={channel.remote ? channelsText.localNamesSection : channelsText.accountNames}
      description={channelsText.nameAndAliasCanBe}
    >
      <form className="grid max-w-readable gap-3" onSubmit={(event) => { event.preventDefault(); save.mutate(); }}>
        <Field
          label={channelsText.name}
          hint={
            channel.remote
              ? (sourceDevice ? formatMessage(channelsText.ownerNameManagedBy, { device: sourceDevice }) : channelsText.ownerNameLabel)
              : channelsText.nameSharedWithPeersHint
          }
        >
          {(props) => <Input {...props} required disabled={channel.remote} value={name} onChange={(e) => setName(e.target.value)} />}
        </Field>
        <Field label={channelsText.alias} hint={channelsText.localOnlyHint}>
          {(props) => <Input {...props} placeholder={channelsText.aliasPlaceholder} value={alias} onChange={(e) => setAlias(e.target.value)} />}
        </Field>
        <Field label={channelsText.note} hint={channelsText.localOnlyHint}>
          {(props) => <Textarea {...props} placeholder={channelsText.notePlaceholder} value={comment} onChange={(e) => setComment(e.target.value)} />}
        </Field>
        {save.error && <ErrorState error={save.error} />}
        <div><Button type="submit" disabled={save.isPending}>{channelsText.saveNames}</Button></div>
      </form>
    </Section>
  );
}

function CopyableIDPill({ id }: { id: string }) {
  const copy = async () => {
    try {
      await copyTextToClipboard(id);
      toast.success(liveCopy(() => channelsText.copied));
    } catch {
      toast.error(liveCopy(() => shared.copyFailed));
    }
  };
  return (
    <span className="inline-flex items-center gap-1 rounded-control bg-muted px-2 py-0.5 font-mono text-xs text-foreground">
      <span>{id}</span>
      <button
        type="button"
        title={channelsText.copy}
        aria-label={`${channelsText.copy} ${id}`}
        onClick={() => void copy()}
        className="rounded p-0.5 text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
      >
        <Copy className="size-3.5" aria-hidden />
      </button>
    </span>
  );
}

function BackupCard({ channel, isAdmin, supported }: { channel: Channel; isAdmin: boolean; supported: boolean }) {
  const queryClient = useQueryClient();
  const backup = channel.messageBackup;
  const localAgent = isLocalAgentChannelType(channel.type);

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: channelKeys.detail(channel.id) });
    void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
  };

  const toggle = useMutation({
    mutationFn: (enabled: boolean) =>
      updateChannel(queryClient, channel.id, { messageBackupEnabled: enabled }),
    onSuccess: (_, enabled) => {
      toast.success(liveCopy(() => enabled ? channelsText.messageBackupIsOnIt : channelsText.messageBackupIsOffExistingCopiesAre));
      refresh();
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  if (localAgent || channel.remote || !isAdmin || !supported) return null;

  return (
    <div className="flex flex-col gap-2 rounded-card border bg-card p-3.5">
      <div className="flex items-center justify-between gap-2">
        <h2 className="text-xs font-medium text-muted-foreground">{channelsText.messageBackup}</h2>
        <div className="flex items-center gap-1.5">
          <Switch
            aria-label={channelsText.messageBackupSwitch}
            checked={!!channel.messageBackupEnabled}
            disabled={toggle.isPending}
            onCheckedChange={(v) => toggle.mutate(v)}
          />
          {(channel.messageBackupEnabled || (backup?.messageCount ?? 0) > 0 || (backup?.sessions ?? 0) > 0) && (
            <ConfirmDialog
              trigger={
                <Button variant="ghost" size="sm" className="h-7 px-2 text-xs text-destructive whitespace-nowrap">
                  <Trash2 className="size-3.5" aria-hidden />
                  {channelsText.clearCopies}
                </Button>
              }
              title={formatMessage(channelsText.deleteBackupTitle, { name: channelLabel(channel) })}
              description={channelsText.turnsOffBackupAndDeletes}
              confirmLabel={channelsText.deleteCopies}
              onConfirm={async () => {
                await unwrap(client.DELETE("/api/v1/channels/{channelID}/messagebackup", { params: { path: { channelID: channel.id } } }));
                toast.success(liveCopy(() => channelsText.localBackupDeleted));
                refresh();
              }}
            />
          )}
        </div>
      </div>
      {backup ? (
        <div className="grid gap-1 text-xs text-muted-foreground">
          <div className="flex flex-wrap items-center gap-2">
            <StatusBadge status={backup.status} />
            <span className="tabular">{backup.completedSessions ?? 0} / {backup.sessions ?? 0} {channelsText.sessions}</span>
            <span className="tabular">{backup.messageCount ?? 0} {channelsText.messages}</span>
          </div>
          <div className="flex flex-wrap items-center gap-2 tabular">
            <span>{channelsText.downloaded} {backup.downloadedFiles ?? 0} / {backup.fileCount ?? 0}{channelsText.failed} {backup.failedFiles ?? 0}</span>
            {backup.updatedAt && <span>· {formatDateTime(backup.updatedAt)}</span>}
          </div>
          {backup.error && <p className="text-destructive">{backup.error}</p>}
        </div>
      ) : (
        <p className="text-sm text-muted-foreground">{channelsText.backupHasNotStarted}</p>
      )}
      <p className="text-[11px] text-muted-foreground">{channelsText.backupSharedHint}</p>
    </div>
  );
}

function LocalChannelAccessSection({ channelID }: { channelID: string }) {
  const accessQuery = useQuery({
    ...channelAccessQuery(channelID),
    retry: false,
  });

  const items = accessQuery.data?.items ?? [];

  return (
    <Section title={channelsText.whoCanUseSection} description={channelsText.whoCanUseDesc}>
      {accessQuery.isPending ? (
        <Skeleton className="h-20" />
      ) : accessQuery.error ? (
        <LoadError resource="channel" error={accessQuery.error} onRetry={() => void accessQuery.refetch()} />
      ) : items.length === 0 ? (
        <p className="rounded-card border border-border-subtle bg-card px-3.5 py-3 text-xs text-muted-foreground">
          {channelsText.whoCanUseEmpty}
        </p>
      ) : (
        <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card" data-channel-access-list="">
          {items.map((entry, idx) => {
            const isRemoteDevice = entry.kind === "remote_device";
            const label = entry.name || entry.keyName || entry.id || "—";
            const sub = isRemoteDevice
              ? entry.keyName
                ? formatMessage(channelsText.viaApiKey, { name: entry.keyName })
                : entry.via === "outbound_share"
                  ? channelsText.viaOutboundShare
                  : entry.via || ""
              : entry.admin
                ? channelsText.adminAccess
                : entry.allChannels
                  ? channelsText.allChannelsAccess
                  : "";
            const permLabel = entry.permission === "read_write" ? channelsText.readWrite : channelsText.readOnly;
            return (
              <div key={`${entry.kind ?? "entry"}:${entry.id ?? idx}`} className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 text-xs">
                <div className="flex min-w-0 flex-1 items-center gap-2.5">
                  {isRemoteDevice ? (
                    <Wifi className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                  ) : (
                    <KeyRound className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                  )}
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium text-foreground">{label}</div>
                    {sub && <div className="truncate text-xs text-muted-foreground">{sub}</div>}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-2.5">
                  <Badge tone="neutral">{permLabel}</Badge>
                  {isRemoteDevice && entry.id ? (
                    <Link
                      to="/admin/remotes/$remoteID"
                      params={{ remoteID: entry.id }}
                      className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline whitespace-nowrap"
                    >
                      {channelsText.manageRemote}
                      <ArrowRight className="size-3" aria-hidden />
                    </Link>
                  ) : (
                    <Link
                      to="/admin/apikeys"
                      className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline whitespace-nowrap"
                    >
                      {channelsText.manageRemote}
                      <ArrowRight className="size-3" aria-hidden />
                    </Link>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </Section>
  );
}

function remoteHistoryMessage(channel: Channel): string {
  const conn = channel.source?.connectionState;
  const owner = channel.source?.ownerMorningName || channel.morningName || channel.morningID;
  const via = channel.source?.viaMorningName || owner;
  if (conn === "disconnected") return channelsText.messagesDisconnectedUnavailable;
  if (conn === "owner_offline") return channelsText.messagesOwnerOfflineUnavailable;
  if (conn === "channel_offline" || !channel.online) {
    if (channel.historyReadable || channel.source?.historyReadable || channel.hasOwnerBackup) {
      return formatMessage(channelsText.messagesOfflineOwnerBackup, { device: owner });
    }
    return channelsText.messagesOfflineUnavailable;
  }
  return formatMessage(channelsText.messagesReadFromRemote, { device: via });
}

function RemoteDirectoryCacheCard({
  channel,
  isAdmin,
  directoryState,
  directoryError,
  onRetryDirectory,
}: {
  channel: Channel;
  isAdmin: boolean;
  directoryState?: DirectoryState;
  directoryError?: unknown;
  onRetryDirectory?: () => void;
}) {
  const queryClient = useQueryClient();
  const state = directoryState ?? channel.directoryState;
  const conn = channel.source?.connectionState;
  const isAgentNoDir = isAgentSessionChannelType(channel.type) && (!state || state.status === "idle") && !state?.lastSyncedAt;

  const resync = useMutation({
    mutationFn: () =>
      unwrap<DirectoryState>(
        client.POST("/api/v1/channels/{channelID}/directory/sync", {
          params: { path: { channelID: channel.id } },
        }),
      ),
    onSuccess: (next) => {
      queryClient.setQueryData(channelKeys.directory(channel.id), next);
      void queryClient.invalidateQueries({ queryKey: channelKeys.detail(channel.id) });
      toast.success(liveCopy(() => channelsText.resyncDirectory));
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const busy = resync.isPending || state?.status === "syncing" || state?.status === "queued";
  const canTriggerSync = isAdmin && !isAgentNoDir && conn !== "disconnected" && conn !== "owner_offline";

  return (
    <section
      data-remote-directory-card=""
      className="flex flex-col gap-3 rounded-card border bg-card p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-xs font-medium text-muted-foreground">{channelsText.directorySection}</h2>
        {canTriggerSync && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={busy}
            onClick={() => resync.mutate()}
          >
            <RefreshCw className={cn("size-3.5", busy && "animate-spin")} aria-hidden />
            {state?.status === "error" ? channelsText.retryDirectorySync : channelsText.resyncDirectory}
          </Button>
        )}
      </div>

      {directoryError && !directoryState ? (
        <LoadError resource="directory" error={directoryError} onRetry={() => onRetryDirectory?.()} />
      ) : isAgentNoDir ? (
        <p className="text-xs text-muted-foreground">{channelsText.directoryNoDirectory}</p>
      ) : (
        <>
          <div className="grid gap-1 text-xs">
            {state?.status === "syncing" ? (
              <>
                <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                  <Spinner className="size-3.5" />
                  {state.lastSyncedAt
                    ? formatMessage(channelsText.directoryResyncing, { count: (state.receivedCount ?? 0).toLocaleString() })
                    : formatMessage(channelsText.directoryInitialSyncing, { count: (state.receivedCount ?? 0).toLocaleString() })}
                </span>
                {!state.lastSyncedAt && (
                  <span className="text-muted-foreground">{channelsText.directoryInitialSyncingHint}</span>
                )}
              </>
            ) : state?.status === "queued" ? (
              <>
                <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                  <Clock className="size-3.5 text-muted-foreground" aria-hidden />
                  {channelsText.directoryQueued}
                </span>
                <span className="text-muted-foreground">{channelsText.directoryQueuedHint}</span>
              </>
            ) : state?.status === "error" ? (
              <>
                <span className="inline-flex items-center gap-1.5 font-medium text-destructive">
                  <AlertCircle className="size-3.5" aria-hidden />
                  {channelsText.directorySyncFailed}
                </span>
                {state.error && <span className="text-muted-foreground">{state.error}</span>}
                {state.lastSyncedAt && (
                  <span className="text-muted-foreground">{channelsText.directorySyncFailedFallback}</span>
                )}
              </>
            ) : conn === "channel_offline" && state?.status === "waiting_owner" && !state?.lastSyncedAt ? (
              <span className="text-muted-foreground">{channelsText.directoryWaitingChannel}</span>
            ) : state?.status === "waiting_owner" || (conn === "owner_offline" && !state?.lastSyncedAt) ? (
              <span className="text-muted-foreground">{channelsText.directoryWaitingOwner}</span>
            ) : state?.status === "synced" || state?.lastSyncedAt ? (
              <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                <CheckCircle2 className="size-3.5 text-success" aria-hidden />
                <span className="font-medium text-foreground">{channelsText.directorySyncedStatus}</span>
                {state?.lastSyncedAt && (
                  <>
                    <span>·</span>
                    <Timestamp value={state.lastSyncedAt} />
                  </>
                )}
              </span>
            ) : (
              <span className="text-muted-foreground">{channelsText.directoryNotSyncedStatus}</span>
            )}
          </div>

          <div className="grid grid-cols-3 gap-2 rounded-control border border-border-subtle bg-muted/30 p-2.5">
            <div>
              <div className="text-sm font-semibold text-foreground tabular">
                {(state?.contactsCount ?? 0).toLocaleString()}
              </div>
              <div className="text-[11px] text-muted-foreground">{channelsText.directoryContactsCount}</div>
            </div>
            <div>
              <div className="text-sm font-semibold text-foreground tabular">
                {(state?.groupsCount ?? 0).toLocaleString()}
              </div>
              <div className="text-[11px] text-muted-foreground">{channelsText.directoryGroupsCount}</div>
            </div>
            <div>
              <div className="text-sm font-semibold text-foreground tabular">
                {(state?.membersCount ?? 0).toLocaleString()}
              </div>
              <div className="text-[11px] text-muted-foreground">{channelsText.directoryMembersCount}</div>
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
            <span>{channelsText.directoryCacheHint}</span>
            <Link
              to="/entities"
              search={{ channelID: channel.id }}
              className="inline-flex items-center gap-0.5 font-medium text-primary hover:underline whitespace-nowrap"
            >
              {channelsText.viewPeopleAndGroups}
              <ArrowRight className="size-3" aria-hidden />
            </Link>
          </div>
        </>
      )}
    </section>
  );
}

type DisabledRemoteSnapshot = {
  channelID: string;
  name: string;
  type: string;
  icon?: ChannelIconSpec;
  peerDeviceID: string;
  peerDeviceName: string;
  totalCacheCount: number;
  purged: boolean;
  purgedCount: number;
};

function DisabledRemoteChannelView({
  snapshot,
  onReEnabled,
  onPurged,
}: {
  snapshot: DisabledRemoteSnapshot;
  onReEnabled: () => void;
  onPurged: (count: number) => void;
}) {
  const queryClient = useQueryClient();

  const reEnable = useMutation({
    mutationFn: () =>
      unwrap(
        client.PATCH("/api/v1/remotes/{ref}/channels", {
          params: { path: { ref: snapshot.peerDeviceID } },
          body: {
            updates: [{ channelID: snapshot.channelID, state: "enabled" }],
          },
        }),
      ),
    onSuccess: () => {
      toast.success(liveCopy(() => formatMessage(channelsText.channelReEnabledToast, { name: snapshot.name })));
      queryClient.removeQueries({ queryKey: ["disabled-remote-channel-lookup", snapshot.channelID] });
      void queryClient.invalidateQueries({ queryKey: channelKeys.detail(snapshot.channelID) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(snapshot.peerDeviceID) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      invalidateDirectoryAndEntityCaches(queryClient);
      onReEnabled();
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const purge = useMutation({
    mutationFn: () =>
      unwrap(
        client.DELETE("/api/v1/channels/{channelID}/directory/cache", {
          params: { path: { channelID: snapshot.channelID } },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(snapshot.peerDeviceID) });
      invalidateDirectoryAndEntityCaches(queryClient);
      onPurged(snapshot.totalCacheCount);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-channel-disabled-view="">
      <PageHeader
        title={channelsText.channelInfo}
        crumbs={[
          { label: snapshot.name, link: { to: "/admin/remotes/$remoteID", params: { remoteID: snapshot.peerDeviceID } } },
        ]}
      />
      <div className="mx-auto grid w-full min-w-0 max-w-readable content-start gap-4 px-4 py-4 docked:px-6 docked:py-5">
        <div className="flex flex-wrap items-center gap-2.5">
          <ChannelIcon type={snapshot.type} icon={snapshot.icon} size={20} tone="tinted" />
          <h2 className="text-base font-semibold text-foreground">{snapshot.name}</h2>
          <CopyableIDPill id={snapshot.channelID} />
          <Badge tone="neutral">{channelsText.notEnabledBadge}</Badge>
        </div>

        {snapshot.purged ? (
          <div
            role="status"
            data-disabled-purged-banner=""
            className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-success/35 bg-success-soft/50 p-4 text-xs"
          >
            <div className="grid gap-1">
              <span className="text-sm font-medium text-foreground">
                {formatMessage(channelsText.purgedCacheDoneTitle, { count: snapshot.purgedCount.toLocaleString() })}
              </span>
              <span className="text-muted-foreground">{channelsText.purgedCacheDoneDesc}</span>
            </div>
            <Button type="button" size="sm" disabled={reEnable.isPending} onClick={() => reEnable.mutate()}>
              {reEnable.isPending && <Spinner className="size-3.5" />}
              {channelsText.reEnable}
            </Button>
          </div>
        ) : (
          <>
            <div
              role="status"
              data-disabled-retained-banner=""
              className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-border bg-muted/40 p-4 text-xs"
            >
              <div className="grid gap-1">
                <span className="text-sm font-medium text-foreground">{channelsText.disabledBannerTitle}</span>
                <span className="text-muted-foreground">
                  {snapshot.totalCacheCount > 0
                    ? formatMessage(channelsText.disabledBannerDesc, { count: snapshot.totalCacheCount.toLocaleString() })
                    : channelsText.disabledBannerNoCache}
                </span>
              </div>
              <Button type="button" size="sm" disabled={reEnable.isPending} onClick={() => reEnable.mutate()}>
                {reEnable.isPending && <Spinner className="size-3.5" />}
                {channelsText.reEnable}
              </Button>
            </div>

            {snapshot.totalCacheCount > 0 && (
              <section className="grid gap-3 rounded-card border border-border-subtle bg-card p-4" data-disabled-purge-card="">
                <h3 className="text-sm font-semibold text-foreground">
                  {formatMessage(channelsText.disabledPurgeTitle, { name: snapshot.name })}
                </h3>
                <div className="rounded-control border border-border-subtle bg-muted/30 p-3">
                  <div className="text-sm font-semibold text-foreground tabular">
                    {formatMessage(channelsText.disabledPurgeStat, { count: snapshot.totalCacheCount.toLocaleString() })}
                  </div>
                  <div className="text-xs text-muted-foreground">{channelsText.disabledPurgeStatSub}</div>
                </div>
                <p className="text-xs text-muted-foreground">{channelsText.disabledPurgeArchiveNote}</p>
                <div className="flex justify-end gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="text-destructive"
                    disabled={purge.isPending}
                    onClick={() => purge.mutate()}
                  >
                    {purge.isPending && <Spinner className="size-3.5" />}
                    {channelsText.purgeCacheAction}
                  </Button>
                </div>
              </section>
            )}
          </>
        )}
      </div>
    </div>
  );
}

/** ChannelInfoPage renders platform-owned Channel metadata, remote directory sync, access, local backup, and disable/purge controls. */
export default function ChannelInfoPage() {
  useLocale();
  const { user, isAdmin } = useSession();
  const params = useParams({ strict: false });
  const channelID = typeof params.channelID === "string" ? params.channelID : "";
  const canRead = canReadChannel(user, channelID);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const workspace = useChannelWorkspace();

  const [disabledSnapshot, setDisabledSnapshot] = useState<DisabledRemoteSnapshot | null>(null);
  const handleChannelDeleted = useCallback(() => {
    if (!workspace && channelID) {
      void navigate({ to: "/channels", replace: true });
    }
  }, [channelID, navigate, workspace]);
  const deleteGuard = useChannelDeleteGuard(channelID, { onDeleted: handleChannelDeleted });
  const channelDeleteGuarded = deleteGuard !== null;

  useChannelsLive();

  const standaloneChannel = useQuery({
    queryKey: channelKeys.detail(channelID),
    enabled: !workspace && Boolean(channelID) && !disabledSnapshot && !channelDeleteGuarded,
    queryFn: ({ client: qc }) => readChannel(qc, channelID),
    refetchInterval: (q) => {
      if (isChannelDeleteGuarded(queryClient, channelID)) return false;
      return q.state.data?.remote || q.state.data?.messageBackup?.status === "syncing" ? 5000 : false;
    },
    retry: false,
  });
  const channelQuery = workspace?.channelQuery ?? standaloneChannel;
  const c = disabledSnapshot || deleteGuard === "deleted" ? undefined : (workspace ? workspace.channel : standaloneChannel.data);
  const standaloneTraits = useChannelTraits(workspace || channelDeleteGuarded ? undefined : c);
  const traits = workspace ? workspace.traits : standaloneTraits.traits;

  const isNotFound = channelQuery.error instanceof ApiError && channelQuery.error.status === 404;

  const disabledLookupQuery = useQuery({
    queryKey: ["disabled-remote-channel-lookup", channelID],
    enabled: !disabledSnapshot && !channelDeleteGuarded && isAdmin && isNotFound && Boolean(channelID),
    retry: false,
    queryFn: async (): Promise<DisabledRemoteSnapshot | null> => {
      const remotes = await unwrap<Schemas["http.RemotesResp"]>(client.GET("/api/v1/remotes"));
      for (const remote of remotes.items ?? []) {
        if (remote.local) continue;
        try {
          const offers = await unwrap<Schemas["http.RemoteChannelsResp"]>(
            client.GET("/api/v1/remotes/{ref}/channels", { params: { path: { ref: remote.id } } }),
          );
          const match = (offers.items ?? []).find(
            (item) => item.channelID === channelID && item.enablementState === "disabled",
          );
          if (match) {
            const ds = match.directoryState;
            const totalCacheCount = (ds?.contactsCount ?? 0) + (ds?.groupsCount ?? 0) + (ds?.membersCount ?? 0);
            return {
              channelID,
              name: match.displayName || match.name || channelID,
              type: match.type || "",
              icon: match.icon,
              peerDeviceID: remote.id,
              peerDeviceName: remote.alias || remote.name || remote.id,
              totalCacheCount,
              purged: false,
              purgedCount: 0,
            };
          }
        } catch {
          continue;
        }
      }
      return null;
    },
  });

  const detachedReason = c?.remote ? c.source?.detachedReason : undefined;
  const viaDeviceID = c?.remote && !detachedReason ? (c.source?.viaMorningID || "") : "";

  const directoryQuery = useQuery({
    ...channelDirectoryQuery(channelID),
    enabled: Boolean(c?.remote && isAdmin && channelID && !channelDeleteGuarded),
    retry: false,
    refetchInterval: (q) => {
      if (isChannelDeleteGuarded(queryClient, channelID)) return false;
      return q.state.data?.status === "syncing" || q.state.data?.status === "queued" ? 2000 : false;
    },
  });

  const peerOffersQuery = useQuery({
    ...remoteChannelsQuery(viaDeviceID),
    enabled: Boolean(c?.remote && isAdmin && viaDeviceID && !channelDeleteGuarded),
    retry: false,
  });

  const sync = useChannelSyncMutation(channelID);

  const disableRemote = useMutation({
    mutationFn: async (purgeCache: boolean) => {
      if (!c || !viaDeviceID) throw new Error("Missing remote peer");
      await unwrap(
        client.PATCH("/api/v1/remotes/{ref}/channels", {
          params: { path: { ref: viaDeviceID } },
          body: {
            updates: [{ channelID: c.id, state: "disabled", purgeCache }],
          },
        }),
      );
      return purgeCache;
    },
    onSuccess: (purgeCache) => {
      if (!c) return;
      const ds = directoryQuery.data ?? c.directoryState;
      const totalCacheCount = (ds?.contactsCount ?? 0) + (ds?.groupsCount ?? 0) + (ds?.membersCount ?? 0);
      setDisabledSnapshot({
        channelID: c.id,
        name: channelLabel(c),
        type: c.type,
        icon: c.icon,
        peerDeviceID: viaDeviceID,
        peerDeviceName: c.source?.viaMorningName?.trim() || channelSourceDeviceName(c),
        totalCacheCount,
        purged: purgeCache,
        purgedCount: purgeCache ? totalCacheCount : 0,
      });
      toast.success(liveCopy(() => formatMessage(channelsText.channelDisabledToast, { name: channelLabel(c) })));
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(viaDeviceID) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      invalidateDirectoryAndEntityCaches(queryClient);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const reassignLocalID = useMutation({
    mutationFn: () =>
      unwrap<Channel>(
        client.POST("/api/v1/channels/{channelID}/reassign-id", {
          params: { path: { channelID } },
        }),
      ),
    onSuccess: (updated) => {
      toast.success(liveCopy(() => formatMessage(channelsText.reassignIDSuccess, { id: updated.id })));
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void navigate({ to: "/channels/$channelID/info", params: { channelID: updated.id }, replace: true });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const removeDetachedChannel = async (target: Channel) => {
    markChannelDeleting(queryClient, target.id);
    void queryClient.cancelQueries({ queryKey: channelKeys.detail(target.id) });
    void queryClient.cancelQueries({ queryKey: channelKeys.directory(target.id) });
    void queryClient.cancelQueries({ queryKey: channelKeys.tools(target.id) });
    void queryClient.cancelQueries({ queryKey: ["disabled-remote-channel-lookup", target.id] });
    try {
      await unwrap(
        client.DELETE("/api/v1/channels/{channelID}", {
          params: {
            path: { channelID: target.id },
            query: { requireDetached: true },
          },
        }),
      );
      markChannelDeleted(queryClient, target.id);
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      invalidateDirectoryAndEntityCaches(queryClient);
      toast.success(liveCopy(() => formatMessage(channelsText.removeDetachedRemovedToast, { name: channelLabel(target) })));
      void navigate({ to: "/channels", replace: true });
    } catch (err) {
      clearChannelDeleteGuard(queryClient, target.id);
      if (err instanceof ApiError && err.status === 409) {
        void queryClient.invalidateQueries({ queryKey: channelKeys.detail(target.id) });
        void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
        void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
        invalidateDirectoryAndEntityCaches(queryClient);
        toast.info(liveCopy(() => formatMessage(channelsText.removeDetachedRecoveredToast, { name: channelLabel(target) })));
        return;
      }
      throw err;
    }
  };

  if (deleteGuard === "deleted") {
    return null;
  }

  const activeDisabled = disabledSnapshot ?? (isNotFound && !c ? disabledLookupQuery.data ?? null : null);
  if (activeDisabled) {
    return (
      <DisabledRemoteChannelView
        snapshot={activeDisabled}
        onReEnabled={() => {
          queryClient.removeQueries({ queryKey: ["disabled-remote-channel-lookup", channelID] });
          setDisabledSnapshot(null);
          void channelQuery.refetch();
        }}
        onPurged={(count) => {
          setDisabledSnapshot({ ...activeDisabled, purged: true, purgedCount: count });
        }}
      />
    );
  }

  if (channelQuery.error) {
    if (isNotFound && isAdmin && disabledLookupQuery.isPending) {
      return (
        <div className="p-4 docked:p-6">
          <PageHeader title={channelsText.channelInfo} />
          <Skeleton className="h-48" />
        </div>
      );
    }
    return (
      <div className="p-4 docked:p-6">
        <PageHeader title={channelsText.channelInfo} />
        <LoadError resource="channel" error={channelQuery.error} onRetry={() => void channelQuery.refetch()} />
      </div>
    );
  }
  if (!c) {
    return (
      <div className="p-4 docked:p-6">
        <PageHeader title={channelsText.channelInfo} />
        <Skeleton className="h-48" />
      </div>
    );
  }

  const localAgent = isLocalAgentChannelType(c.type);
  const showBackup = isAdmin && !c.remote && !localAgent && traits.supportsBackup;
  const showTasks = canRead && !c.remote;
  const hasIssue = Boolean(c.processError || c.toolsError);
  const matchingOffer: RemoteChannelOffer | undefined = (peerOffersQuery.data?.items ?? []).find(
    (item) => item.channelID === c.id,
  );
  const hasMultiPath = (matchingOffer?.otherPeers?.length ?? 0) > 0;

  const secondary = isAdmin && !c.remote && traits.hasSync
    ? [{ label: channelsText.fullSync, icon: RefreshCw, disabled: !c.online || sync.isPending, onClick: () => sync.mutate() }]
    : [];

  if (c.remote) {
    const ownerName = c.source?.ownerMorningName || c.morningName || c.morningID;
    const viaName = c.source?.viaMorningName || ownerName;
    const hops = c.source?.hops ?? 1;
    const isMultiHop = hops > 1 && ownerName !== viaName;
    const isReadWrite = c.effectivePermission === "read_write";
    const routeText = isMultiHop
      ? formatMessage(channelsText.routeMultiHop, { via: viaName, hops })
      : channelsText.routeDirect;

    return (
      <div className="flex min-h-0 flex-1 flex-col" data-channel-remote-info="">
        <PageHeader
          title={channelsText.channelInfo}
          crumbs={[{ label: channelLabel(c, channelsText.channels), link: workspace?.lastViewLink ?? { to: "/channels/$channelID", params: { channelID: c.id } } }]}
          more={channelPlatformActions(c.id, "info")}
        />

        <div className="mx-auto grid w-full min-w-0 max-w-readable content-start gap-5 px-4 py-4 docked:px-6 docked:py-5">
          <section className={cn("grid gap-3 rounded-card border bg-card p-4", hasIssue && "border-warning/60")}>
            <h2 className="text-xs font-medium text-muted-foreground">{channelsText.sourceSection}</h2>
            <dl className="grid gap-2.5 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <dt className="text-muted-foreground">{channelsText.statusLabel}</dt>
                <dd className="flex flex-wrap items-center gap-2">
                  <ChannelIcon type={c.type} icon={c.icon} size={15} tone="tinted" />
                  <StatusBadge status={c.online ? "online" : "offline"} />
                  {c.enablement === "disabled" && (
                    <Badge tone="neutral">{channelsText.disabled}</Badge>
                  )}
                  {c.enablement === "undecided" && (
                    <Badge tone="neutral">{channelsText.notEnabledBadge}</Badge>
                  )}
                  {detachedReason === "source_removed" && (
                    <Badge tone="warning">{channelsText.detachedSourceRemovedBadge}</Badge>
                  )}
                  {detachedReason === "withdrawn" && (
                    <Badge tone="warning">{channelsText.detachedWithdrawnBadge}</Badge>
                  )}
                  {c.ownershipState === "pending_claim" && (
                    <Badge tone="warning">{channelsText.pendingConfirmation}</Badge>
                  )}
                </dd>
              </div>
              {detachedReason && (
                <div
                  data-detached-reason={detachedReason}
                  className="rounded-control border border-warning/35 bg-warning-soft/45 px-3 py-2 text-xs text-foreground"
                >
                  {detachedReason === "source_removed"
                    ? channelsText.detachedSourceRemovedDesc
                    : channelsText.detachedWithdrawnDesc}
                </div>
              )}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <dt className="text-muted-foreground">{channelsText.deviceLabel}</dt>
                <dd className="flex flex-wrap items-center gap-2 text-foreground">
                  <span className="font-medium">
                    {isMultiHop ? formatMessage(channelsText.ownerDevice, { owner: ownerName }) : ownerName}
                  </span>
                  {isMultiHop && (
                    <span className="text-muted-foreground">
                      · {formatMessage(channelsText.viaDevice, { device: viaName })}
                    </span>
                  )}
                  {isAdmin && viaDeviceID && (
                    <Link
                      to="/admin/remotes/$remoteID"
                      params={{ remoteID: viaDeviceID }}
                      className="inline-flex items-center gap-0.5 font-medium text-primary hover:underline whitespace-nowrap"
                    >
                      {channelsText.viewDevice}
                      <ArrowRight className="size-3" aria-hidden />
                    </Link>
                  )}
                </dd>
              </div>
              {c.effectivePermission && (
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <dt className="text-muted-foreground">{channelsText.permissionLabel}</dt>
                  <dd className="flex flex-wrap items-center gap-1.5 text-foreground">
                    <span className="font-medium">{isReadWrite ? channelsText.readWrite : channelsText.readOnly}</span>
                    <span className="text-muted-foreground">
                      · {isReadWrite ? channelsText.permissionReadWriteDesc : channelsText.permissionReadOnlyDesc}
                    </span>
                  </dd>
                </div>
              )}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <dt className="text-muted-foreground">{channelsText.channelIDLabel}</dt>
                <dd><CopyableIDPill id={c.id} /></dd>
              </div>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <dt className="text-muted-foreground">{channelsText.messagesLabel}</dt>
                <dd className="text-right text-muted-foreground" data-remote-history-status="">
                  {remoteHistoryMessage(c)}
                </dd>
              </div>
            </dl>
            {hasIssue && (
              <p className="text-xs text-destructive break-words">{c.processError || c.toolsError}</p>
            )}
          </section>

          <RemoteDirectoryCacheCard
            channel={c}
            isAdmin={isAdmin}
            directoryState={directoryQuery.data ?? c.directoryState}
            directoryError={directoryQuery.isError ? directoryQuery.error : undefined}
            onRetryDirectory={() => void directoryQuery.refetch()}
          />

          {isAdmin && (!c.enablement || c.enablement === "enabled") && <ChannelNamesSection key={c.id} channel={c} />}

          {isAdmin && detachedReason ? (
            <Section
              title={channelsText.removeDetachedSectionTitle}
              description={channelsText.removeDetachedSectionDesc}
            >
              <div className="grid gap-3" data-remove-detached-section="">
                {Boolean(c.alias?.trim() || c.comment?.trim()) && (
                  <p className="rounded-control border border-warning/35 bg-warning-soft/40 px-3 py-2 text-xs text-foreground">
                    {channelsText.removeDetachedHasLocalAliasNote}
                  </p>
                )}
                <div className="flex flex-wrap items-center gap-2">
                  <ConfirmDialog
                    trigger={
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        className="text-destructive"
                      >
                        <Trash2 className="size-3.5" aria-hidden />
                        {channelsText.removeDetachedAction}
                      </Button>
                    }
                    title={formatMessage(channelsText.removeDetachedConfirmTitle, { name: channelLabel(c) })}
                    description={formatMessage(channelsText.removeDetachedConfirmDesc, {
                      contacts: ((directoryQuery.data ?? c.directoryState)?.contactsCount ?? 0).toLocaleString(),
                      groups: ((directoryQuery.data ?? c.directoryState)?.groupsCount ?? 0).toLocaleString(),
                      members: ((directoryQuery.data ?? c.directoryState)?.membersCount ?? 0).toLocaleString(),
                    })}
                    confirmLabel={channelsText.removeDetachedConfirmButton}
                    onConfirm={() => removeDetachedChannel(c)}
                  />
                </div>
              </div>
            </Section>
          ) : isAdmin && viaDeviceID ? (
            <Section title={channelsText.disableSectionTitle} description={channelsText.disableSectionDesc}>
              <div className="grid gap-3">
                {hasMultiPath && (
                  <p className="rounded-control border border-warning/35 bg-warning-soft/40 px-3 py-2 text-xs text-foreground">
                    {channelsText.disableMultiPathHint}
                  </p>
                )}
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={disableRemote.isPending}
                    onClick={() => disableRemote.mutate(false)}
                  >
                    {channelsText.disableChannelAction}
                  </Button>
                  <ConfirmDialog
                    trigger={
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        className="text-destructive"
                        disabled={disableRemote.isPending}
                      >
                        <Trash2 className="size-3.5" aria-hidden />
                        {channelsText.disableAndPurgeAction}
                      </Button>
                    }
                    title={formatMessage(channelsText.disableAndPurgeTitle, { name: channelLabel(c) })}
                    description={channelsText.disableAndPurgeDesc}
                    confirmLabel={channelsText.disableAndPurgeConfirm}
                    onConfirm={async () => {
                      await disableRemote.mutateAsync(true);
                    }}
                  />
                </div>
              </div>
            </Section>
          ) : null}

          <TechInfo
            items={[
              [shared.accountID, c.accountID],
              [channelsText.selfId, c.selfID],
              [channelsText.deviceIDLabel, c.source?.ownerMorningID || c.morningID],
              [channelsText.routeLabel, routeText],
            ]}
          />
        </div>
      </div>
    );
  }

  const cardCount = 1 + Number(showBackup) + Number(showTasks);

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-channel-local-info="">
      <PageHeader
        title={channelsText.channelInfo}
        crumbs={[{ label: channelLabel(c, channelsText.channels), link: workspace?.lastViewLink ?? { to: "/channels/$channelID", params: { channelID: c.id } } }]}
        secondary={secondary}
        more={channelPlatformActions(c.id, "info", { isAdmin })}
      />

      <div className="mx-auto grid w-full min-w-0 max-w-6xl content-start gap-5 px-4 py-4 docked:px-6 docked:py-5">
        <div className={cn("grid gap-3", cardCount === 3 ? "md:grid-cols-3" : cardCount === 2 ? "md:grid-cols-2" : undefined)}>
          <div className={cn("flex flex-col gap-2.5 rounded-card border bg-card p-3.5", hasIssue && "border-warning/60")}>
            <h2 className="text-xs font-medium text-muted-foreground">{channelsText.sourceSection}</h2>
            <div className="flex flex-wrap items-center gap-2">
              <ChannelIcon type={c.type} icon={c.icon} size={16} tone="tinted" />
              <StatusBadge status={c.online ? "online" : "offline"} />
              <span className="font-mono text-xs text-muted-foreground">{c.type}</span>
            </div>
            <div className="text-xs text-muted-foreground">
              {c.morningName
                ? formatMessage(channelsText.thisDeviceWithName, { name: c.morningName })
                : channelsText.localDeviceGroup}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <CopyableIDPill id={c.id} />
              {isAdmin && !localAgent && (
                <ConfirmDialog
                  trigger={
                    <Button type="button" size="sm" variant="ghost" className="h-6 px-2 text-xs text-muted-foreground hover:text-foreground">
                      {channelsText.reassignIDAction}
                    </Button>
                  }
                  title={channelsText.reassignIDTitle}
                  description={formatMessage(channelsText.reassignIDDesc, { oldID: c.id })}
                  confirmLabel={channelsText.reassignIDAction}
                  onConfirm={async () => {
                    await reassignLocalID.mutateAsync();
                  }}
                />
              )}
            </div>
            <p className="text-[11px] text-muted-foreground">{channelsText.restoreIdHint}</p>
            {c.selfID && (
              <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
                <span>{channelsText.selfId}:</span>
                <span className="font-mono text-foreground">{c.selfID}</span>
              </div>
            )}
            {hasIssue && (
              <p className="text-xs text-destructive break-words">{c.processError || c.toolsError}</p>
            )}
          </div>

          <BackupCard channel={c} isAdmin={isAdmin} supported={traits.supportsBackup} />

          {showTasks && <ChannelTasksCard channelID={c.id} online={!!c.online} />}
        </div>

        {isAdmin && <LocalChannelAccessSection channelID={c.id} />}

        {isAdmin && <ChannelNamesSection key={c.id} channel={c} />}

        {localAgent && isAdmin && <LocalAgentOverviewPanel channel={c} />}

        <TechInfo
          items={[
            [shared.channelID, c.id],
            [shared.accountID, c.accountID],
            [channelsText.selfId, c.selfID],
            [shared.instanceID, c.morningID],
          ]}
        />

        {!c.online && !localAgent && (traits.hasBackup || traits.hasDirectory) && (
          <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Database className="size-3.5 shrink-0" aria-hidden />
            {channelsText.whileTheAccountIsOffline}
          </p>
        )}
      </div>
    </div>
  );
}
