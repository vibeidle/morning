import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import {
  AlertCircle,
  AlertTriangle,
  ArrowRight,
  ArrowUpRight,
  CheckCircle2,
  Clock,
  Copy,
  Database,
  KeyRound,
  RefreshCw,
  Trash2,
  Wifi,
} from "lucide-react";
import { useCallback, useId, useRef, useState } from "react";
import { toast } from "sonner";
import { ChannelDeleteDialog } from "@/components/channel/channel-delete-dialog";
import { useChannelWorkspace } from "@/components/channel/channel-workspace";
import { ChannelIcon, type ChannelIconSpec } from "@/components/channel-icon";
import { StatusBadge } from "@/components/common";
import { PageHeader } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, ErrorState, LoadError, Skeleton, Spinner, Timestamp } from "@/components/ui/display";
import { Field, FormAdvancedSection, FormRow, FormSection, Input, Switch, Textarea } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Channel, type Schemas } from "@/lib/api";
import { canReadChannel, useSession } from "@/lib/auth";
import {
  channelAccessQuery,
  channelDirectoryQuery,
  channelKeys,
  channelLabel,
  channelSourceDeviceName,
  invalidateDirectoryAndEntityCaches,
  isChannelDeleteGuarded,
  readChannel,
  updateChannel,
  useChannelDeleteGuard,
  useChannelsLive,
  useChannelSyncMutation,
  useChannelTraits,
} from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { isLocalAgentChannelType, useLocalAgents, useToggleLocalAgent } from "@/lib/local-agents";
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

/** ChannelNamesSection edits the local name, alias, and comment of a Channel inside a FormSection. */
export function ChannelNamesSection({
  channel,
  onSaved,
  formId,
  onStateChange,
}: {
  channel: Channel;
  onSaved?: () => void;
  formId?: string;
  onStateChange?: (state: { dirty: boolean; pending: boolean }) => void;
}) {
  const queryClient = useQueryClient();
  const [name, setName] = useState(channel.name ?? "");
  const [alias, setAlias] = useState(channel.alias ?? "");
  const [comment, setComment] = useState(channel.comment ?? "");
  const initialRef = useRef({ name: channel.name ?? "", alias: channel.alias ?? "", comment: channel.comment ?? "" });
  const draftRef = useRef({ name: channel.name ?? "", alias: channel.alias ?? "", comment: channel.comment ?? "" });

  const isDirty = (nextName: string, nextAlias: string, nextComment: string) =>
    (!channel.remote && nextName !== initialRef.current.name) ||
    nextAlias !== initialRef.current.alias ||
    nextComment !== initialRef.current.comment;

  const save = useMutation({
    mutationFn: (submitted: { name: string; alias: string; comment: string }) =>
      updateChannel(queryClient, channel.id, {
        ...(channel.remote ? {} : { name: submitted.name }),
        alias: submitted.alias,
        comment: submitted.comment,
      }),
    onMutate: () => {
      const cur = draftRef.current;
      onStateChange?.({ dirty: isDirty(cur.name, cur.alias, cur.comment), pending: true });
    },
    onSuccess: (value, submitted) => {
      const nextInitial = { name: value.name ?? "", alias: value.alias ?? "", comment: value.comment ?? "" };
      initialRef.current = nextInitial;
      const cur = draftRef.current;
      const nextName = cur.name === submitted.name ? nextInitial.name : cur.name;
      const nextAlias = cur.alias === submitted.alias ? nextInitial.alias : cur.alias;
      const nextComment = cur.comment === submitted.comment ? nextInitial.comment : cur.comment;
      draftRef.current = { name: nextName, alias: nextAlias, comment: nextComment };
      setName(nextName);
      setAlias(nextAlias);
      setComment(nextComment);
      onStateChange?.({ dirty: isDirty(nextName, nextAlias, nextComment), pending: false });
      queryClient.setQueryData(channelKeys.detail(channel.id), value);
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      toast.success(liveCopy(() => channelsText.accountNamesSaved));
      onSaved?.();
    },
    onError: () => {
      const cur = draftRef.current;
      onStateChange?.({ dirty: isDirty(cur.name, cur.alias, cur.comment), pending: false });
    },
  });

  const handleNameChange = (next: string) => {
    draftRef.current = { ...draftRef.current, name: next };
    setName(next);
    onStateChange?.({ dirty: isDirty(next, draftRef.current.alias, draftRef.current.comment), pending: save.isPending });
  };
  const handleAliasChange = (next: string) => {
    draftRef.current = { ...draftRef.current, alias: next };
    setAlias(next);
    onStateChange?.({ dirty: isDirty(draftRef.current.name, next, draftRef.current.comment), pending: save.isPending });
  };
  const handleCommentChange = (next: string) => {
    draftRef.current = { ...draftRef.current, comment: next };
    setComment(next);
    onStateChange?.({ dirty: isDirty(draftRef.current.name, draftRef.current.alias, next), pending: save.isPending });
  };

  const sourceDevice = channelSourceDeviceName(channel);

  return (
    <FormSection title={channelsText.basicInfoSection} description={channelsText.nameAndAliasCanBe}>
      <form
        id={formId}
        className="grid gap-4"
        onSubmit={(event) => {
          event.preventDefault();
          save.mutate({ ...draftRef.current });
        }}
      >
        <FormRow cols={2}>
          <Field
            label={channelsText.name}
            hint={
              channel.remote
                ? sourceDevice
                  ? formatMessage(channelsText.ownerNameManagedBy, { device: sourceDevice })
                  : channelsText.ownerNameLabel
                : channelsText.nameSharedWithPeersHint
            }
          >
            {(props) => (
              <Input
                {...props}
                required
                disabled={channel.remote}
                value={name}
                onChange={(e) => handleNameChange(e.target.value)}
              />
            )}
          </Field>
          <Field label={channelsText.alias} hint={channelsText.localOnlyHint}>
            {(props) => (
              <Input
                {...props}
                placeholder={channelsText.aliasPlaceholder}
                value={alias}
                onChange={(e) => handleAliasChange(e.target.value)}
              />
            )}
          </Field>
        </FormRow>
        <Field label={channelsText.note} hint={channelsText.localOnlyHint}>
          {(props) => (
            <Textarea
              {...props}
              placeholder={channelsText.notePlaceholder}
              value={comment}
              onChange={(e) => handleCommentChange(e.target.value)}
            />
          )}
        </Field>
        {save.error && <ErrorState error={save.error} />}
        {!formId && (
          <div>
            <Button type="submit" disabled={save.isPending}>
              {channelsText.saveNames}
            </Button>
          </div>
        )}
      </form>
    </FormSection>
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

function LocalDataAndBackupSection({
  channel,
  isAdmin,
  showBackup,
  hasDirectory,
  hasSync,
  syncPending,
  onSync,
}: {
  channel: Channel;
  isAdmin: boolean;
  showBackup: boolean;
  hasDirectory: boolean;
  hasSync: boolean;
  syncPending: boolean;
  onSync: () => void;
}) {
  const queryClient = useQueryClient();
  const backup = channel.messageBackup;

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: channelKeys.detail(channel.id) });
    void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
  };

  const toggle = useMutation({
    mutationFn: (enabled: boolean) =>
      updateChannel(queryClient, channel.id, { messageBackupEnabled: enabled }),
    onSuccess: (_, enabled) => {
      toast.success(
        liveCopy(() =>
          enabled ? channelsText.messageBackupIsOnIt : channelsText.messageBackupIsOffExistingCopiesAre,
        ),
      );
      refresh();
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  if (!showBackup && !hasDirectory) return null;

  const hasBackupCopies = Boolean(
    channel.messageBackupEnabled || (backup?.messageCount ?? 0) > 0 || (backup?.sessions ?? 0) > 0,
  );

  return (
    <FormSection title={channelsText.dataAndBackupSection} description={channelsText.dataAndBackupDesc}>
      <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
        {showBackup && (
          <div className="flex items-center justify-between gap-3 px-3.5 py-3">
            <div className="grid min-w-0 gap-0.5">
              <span className="text-sm font-medium text-foreground">{channelsText.messageBackup}</span>
              <span className="text-xs text-muted-foreground">{channelsText.backupLocalHint}</span>
            </div>
            <Switch
              aria-label={channelsText.messageBackupSwitch}
              checked={!!channel.messageBackupEnabled}
              disabled={toggle.isPending}
              onCheckedChange={(v) => toggle.mutate(v)}
            />
          </div>
        )}

        {showBackup && (
          <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
            <div className="grid min-w-0 gap-1">
              <span className="text-sm font-medium text-foreground">{channelsText.backupProgressLabel}</span>
              {backup ? (
                <div className="grid gap-0.5 text-xs text-muted-foreground">
                  <div className="flex flex-wrap items-center gap-2">
                    <StatusBadge status={backup.status} />
                    <span className="tabular">
                      {backup.completedSessions ?? 0} / {backup.sessions ?? 0} {channelsText.sessions}
                    </span>
                    <span className="tabular">
                      {backup.messageCount ?? 0} {channelsText.messages}
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2 tabular">
                    <span>
                      {channelsText.downloaded} {backup.downloadedFiles ?? 0} / {backup.fileCount ?? 0}
                      {channelsText.failed} {backup.failedFiles ?? 0}
                    </span>
                    {backup.updatedAt && <span>· {formatDateTime(backup.updatedAt)}</span>}
                  </div>
                  {backup.error && <p className="text-destructive">{backup.error}</p>}
                </div>
              ) : (
                <span className="text-xs text-muted-foreground">{channelsText.backupHasNotStarted}</span>
              )}
            </div>
            {hasBackupCopies && (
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
                  await unwrap(
                    client.DELETE("/api/v1/channels/{channelID}/messagebackup", {
                      params: { path: { channelID: channel.id } },
                    }),
                  );
                  toast.success(liveCopy(() => channelsText.localBackupDeleted));
                  refresh();
                }}
              />
            )}
          </div>
        )}

        {hasDirectory && (
          <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
            <div className="grid min-w-0 gap-0.5">
              <span className="text-sm font-medium text-foreground">{channelsText.directorySection}</span>
              <span className="text-xs text-muted-foreground">{channelsText.directoryCacheHint}</span>
            </div>
            <div className="flex shrink-0 items-center gap-2">
              {isAdmin && hasSync && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={!channel.online || syncPending}
                  onClick={onSync}
                >
                  <RefreshCw className={cn("size-3.5", syncPending && "animate-spin")} aria-hidden />
                  {channelsText.fullSync}
                </Button>
              )}
              <Link
                to="/entities"
                search={{ channelID: channel.id }}
                className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline whitespace-nowrap"
              >
                {channelsText.viewPeopleAndGroups}
                <ArrowRight className="size-3" aria-hidden />
              </Link>
            </div>
          </div>
        )}
      </div>
    </FormSection>
  );
}

function LocalAgentInfoSection({ channel }: { channel: Channel }) {
  const agents = useLocalAgents();
  const toggle = useToggleLocalAgent();
  const item = agents.data?.items.find((entry) => entry.channelType === channel.type);

  if (!item) return null;
  const busy = toggle.isPending && toggle.variables?.agent === item.agent;

  const copyPath = async (value: string) => {
    try {
      await copyTextToClipboard(value);
      toast.success(liveCopy(() => channelsText.copied));
    } catch {
      toast.error(liveCopy(() => shared.copyFailed));
    }
  };

  return (
    <FormSection title={channelsText.localAgentSection} description={channelsText.localAgentSectionDesc}>
      <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
        <div className="grid gap-2.5 px-3.5 py-3">
          <div className="flex items-center justify-between gap-3">
            <div className="grid min-w-0 gap-0.5">
              <span className="text-sm font-medium text-foreground">{channelsText.localCollection}</span>
              <span className="text-xs text-muted-foreground">{channelsText.whenOnMorningReadsThe}</span>
            </div>
            <Switch
              aria-label={formatMessage(channelsText.localAgentSwitch, { name: item.title })}
              checked={item.enabled}
              disabled={!item.supported || busy}
              onCheckedChange={(enabled) => toggle.mutate({ agent: item.agent, enabled })}
            />
          </div>
          {!item.enabled && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-muted/60 px-3 py-2 text-xs text-muted-foreground">
              <span>{channelsText.localCollectionDisabledHint}</span>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={!item.supported || busy}
                onClick={() => toggle.mutate({ agent: item.agent, enabled: true })}
              >
                {channelsText.reEnable}
              </Button>
            </div>
          )}
          {item.processError && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-destructive-soft/50 px-3 py-2 text-xs text-destructive">
              <span className="break-words">{item.processError}</span>
              {item.enabled && item.processState === "failed" && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={busy}
                  onClick={() => toggle.mutate({ agent: item.agent, enabled: true })}
                >
                  {channelsText.retryStart}
                </Button>
              )}
            </div>
          )}
        </div>

        {item.sourcePath && (
          <div className="flex items-center justify-between gap-3 px-3.5 py-3">
            <div className="grid min-w-0 gap-0.5">
              <span className="text-sm font-medium text-foreground">{channelsText.localAgentSourceDir}</span>
              <span className="truncate font-mono text-xs text-muted-foreground" title={item.sourcePath}>
                {item.sourcePath}
              </span>
            </div>
            <Button
              type="button"
              size="icon-sm"
              variant="ghost"
              aria-label={channelsText.copyPath}
              title={channelsText.copyPath}
              onClick={() => void copyPath(item.sourcePath!)}
            >
              <Copy className="size-3.5 text-muted-foreground" aria-hidden />
            </Button>
          </div>
        )}
      </div>
    </FormSection>
  );
}

function LocalAccessAndTasksSection({
  channelID,
  online,
  isAdmin,
  showTasks,
}: {
  channelID: string;
  online: boolean;
  isAdmin: boolean;
  showTasks: boolean;
}) {
  const accessQuery = useQuery({
    ...channelAccessQuery(channelID),
    enabled: isAdmin && Boolean(channelID),
    retry: false,
  });

  const tasksQuery = useQuery({
    queryKey: channelKeys.tasks(channelID),
    enabled: showTasks && online && Boolean(channelID),
    queryFn: () =>
      unwrap<Schemas["http.ChannelTasksResp"]>(
        client.GET("/api/v1/channels/{channelID}/tasks", { params: { path: { channelID } } }),
      ),
    refetchInterval: online ? 2000 : false,
    refetchIntervalInBackground: false,
  });

  if (!isAdmin && !showTasks) return null;

  const accessItems = accessQuery.data?.items ?? [];
  const taskItems = online ? (tasksQuery.data?.items ?? []) : [];

  return (
    <FormSection title={channelsText.accessAndTasksSection} description={channelsText.accessAndTasksLocalDesc}>
      <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
        {isAdmin && (
          accessQuery.isPending ? (
            <div className="p-3.5">
              <Skeleton className="h-12" />
            </div>
          ) : accessQuery.error ? (
            <div className="p-3.5">
              <LoadError resource="channel" error={accessQuery.error} onRetry={() => void accessQuery.refetch()} />
            </div>
          ) : accessItems.length === 0 ? (
            <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3 text-xs">
              <div className="grid min-w-0 gap-0.5">
                <span className="text-sm font-medium text-foreground">{channelsText.whoCanUseSection}</span>
                <span className="text-muted-foreground">{channelsText.whoCanUseEmpty}</span>
              </div>
              <Link
                to="/admin/apikeys"
                className="inline-flex items-center gap-0.5 font-medium text-primary hover:underline whitespace-nowrap"
              >
                {channelsText.manageApiKeys}
                <ArrowRight className="size-3" aria-hidden />
              </Link>
            </div>
          ) : (
            <div className="divide-y divide-border-subtle" data-channel-access-list="">
              {accessItems.map((entry, idx) => {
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
                  <div
                    key={`${entry.kind ?? "entry"}:${entry.id ?? idx}`}
                    className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 text-xs"
                  >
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
          )
        )}

        {showTasks && (
          <div className="grid gap-2 px-3.5 py-3">
            <div className="flex items-center justify-between gap-2">
              <span className="text-sm font-medium text-foreground">{channelsText.currentTasks}</span>
              {taskItems.length > 0 && <Badge>{taskItems.length}</Badge>}
            </div>
            {!online ? (
              <p className="text-xs text-muted-foreground">{channelsText.idleNoBackgroundTasks}</p>
            ) : tasksQuery.isPending ? (
              <Skeleton className="h-8" />
            ) : tasksQuery.error ? (
              <LoadError resource="channelTasks" error={tasksQuery.error} onRetry={() => void tasksQuery.refetch()} />
            ) : !taskItems.length ? (
              <p className="text-xs text-muted-foreground">{channelsText.noTasks}</p>
            ) : (
              <ul aria-label={channelsText.currentTasks} className="space-y-2.5 text-sm">
                {taskItems.map((task) => {
                  const pct =
                    task.progress && task.progress.total && task.progress.total > 0
                      ? Math.min(100, Math.round((task.progress.current / task.progress.total) * 100))
                      : undefined;
                  return (
                    <li key={task.id} className="space-y-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate font-medium text-foreground">{task.title}</span>
                        <StatusBadge status={task.state === "cancelled" ? "canceled" : task.state} />
                        <Badge>{task.type}</Badge>
                      </div>
                      {task.progress && (
                        <div className="space-y-1">
                          <div className="h-1.5 w-full overflow-hidden rounded-pill bg-muted">
                            {pct !== undefined ? (
                              <div className="h-full rounded-pill bg-primary transition-all" style={{ width: `${pct}%` }} />
                            ) : (
                              <div className="h-full w-1/3 animate-pulse rounded-pill bg-primary/60" />
                            )}
                          </div>
                          <p className="text-xs text-muted-foreground tabular">
                            {task.progress.current}
                            {task.progress.total == null ? "" : ` / ${task.progress.total}`}
                            {task.progress.unit ? ` ${task.progress.unit}` : ""}
                          </p>
                        </div>
                      )}
                      {task.message && <p className="break-words text-xs text-muted-foreground">{task.message}</p>}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        )}
      </div>
    </FormSection>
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

function RemoteSourceAndDirectorySection({
  channel,
  isAdmin,
  viaDeviceID,
  directoryState,
  directoryError,
  onRetryDirectory,
}: {
  channel: Channel;
  isAdmin: boolean;
  viaDeviceID: string;
  directoryState?: DirectoryState;
  directoryError?: unknown;
  onRetryDirectory?: () => void;
}) {
  const queryClient = useQueryClient();
  const state = directoryState ?? channel.directoryState;
  const conn = channel.source?.connectionState;
  const ownerName = channel.source?.ownerMorningName || channel.morningName || channel.morningID;
  const viaName = channel.source?.viaMorningName || ownerName;
  const hops = channel.source?.hops ?? 1;
  const isMultiHop = hops > 1 && ownerName !== viaName;
  const isAgentNoDir =
    isAgentSessionChannelType(channel.type) && (!state || state.status === "idle") && !state?.lastSyncedAt;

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
    <FormSection title={channelsText.sourceAndDirectorySection} description={channelsText.sourceAndDirectoryDesc}>
      <div
        data-remote-directory-card=""
        className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card"
      >
        <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
          <div className="flex min-w-0 flex-1 items-start gap-2.5">
            <Wifi className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
            <div className="grid min-w-0 gap-0.5">
              <div className="flex flex-wrap items-center gap-1.5 text-sm font-medium text-foreground">
                <span>{isMultiHop ? formatMessage(channelsText.ownerDevice, { owner: ownerName }) : ownerName}</span>
                {isMultiHop && (
                  <span className="text-xs font-normal text-muted-foreground">
                    · {formatMessage(channelsText.viaDevice, { device: viaName })}
                  </span>
                )}
              </div>
              <span className="text-xs text-muted-foreground" data-remote-history-status="">
                {remoteHistoryMessage(channel)}
              </span>
            </div>
          </div>
          {isAdmin && viaDeviceID && (
            <Link
              to="/admin/remotes/$remoteID"
              params={{ remoteID: viaDeviceID }}
              className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline whitespace-nowrap"
            >
              {channelsText.viewDevice}
              <ArrowRight className="size-3" aria-hidden />
            </Link>
          )}
        </div>

        <div className="grid gap-3 px-3.5 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-sm font-medium text-foreground">{channelsText.directorySection}</span>
            <div className="flex items-center gap-2">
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
              {!isAgentNoDir && (
                <Link
                  to="/entities"
                  search={{ channelID: channel.id }}
                  className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline whitespace-nowrap"
                >
                  {channelsText.viewPeopleAndGroups}
                  <ArrowRight className="size-3" aria-hidden />
                </Link>
              )}
            </div>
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
                        ? formatMessage(channelsText.directoryResyncing, {
                            count: (state.receivedCount ?? 0).toLocaleString(),
                          })
                        : formatMessage(channelsText.directoryInitialSyncing, {
                            count: (state.receivedCount ?? 0).toLocaleString(),
                          })}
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
            </>
          )}
        </div>
      </div>
    </FormSection>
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
        title={snapshot.name}
        crumbs={[{ label: channelsText.channels, link: { to: "/channels" } }]}
      />
      <div className="mx-auto grid w-[calc(100%-2rem)] min-w-0 max-w-(--doc-width) grid-cols-[minmax(0,1fr)] content-start gap-5 py-5 docked:w-[calc(100%-3rem)] docked:py-7">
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

/** ChannelInfoPage renders Channel configuration inside Settings → Channels using the unified settings page skeleton. */
export default function ChannelInfoPage() {
  useLocale();
  const { user, isAdmin } = useSession();
  const params = useParams({ strict: false });
  const channelID = typeof params.channelID === "string" ? params.channelID : "";
  const canRead = canReadChannel(user, channelID);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const workspace = useChannelWorkspace();
  const formId = useId();

  const [disabledSnapshot, setDisabledSnapshot] = useState<DisabledRemoteSnapshot | null>(null);
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false);
  const [techOpen, setTechOpen] = useState(false);
  const [namesState, setNamesState] = useState({ dirty: false, pending: false });
  const [resetSignal, setResetSignal] = useState(0);

  const handleChannelDeleted = useCallback(() => {
    if (!workspace && channelID) {
      void navigate({ to: "/channels", replace: true });
    }
  }, [channelID, navigate, workspace]);
  const deleteGuard = useChannelDeleteGuard(channelID, { onDeleted: handleChannelDeleted });
  const channelDeleteGuarded = deleteGuard !== null;

  useChannelsLive();

  const leaveGuard = useDirtyLeaveGuard(namesState.dirty && !channelDeleteGuarded && !disabledSnapshot);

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
  const c =
    disabledSnapshot || deleteGuard === "deleted"
      ? undefined
      : workspace
        ? workspace.channel
        : standaloneChannel.data;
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
  const viaDeviceID = c?.remote && !detachedReason ? c.source?.viaMorningID || "" : "";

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
      setNamesState({ dirty: false, pending: false });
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

  const handleNamesStateChange = useCallback((next: { dirty: boolean; pending: boolean }) => {
    setNamesState(next);
  }, []);

  const leaveDialog = (
    <DirtyLeaveDialog
      open={leaveGuard.open}
      title={channelsText.discardChangesTitle}
      description={channelsText.discardChangesDesc}
      confirmLabel={channelsText.discardChanges}
      cancelLabel={channelsText.continueEditing}
      onConfirmLeave={leaveGuard.confirmLeave}
      onStay={leaveGuard.stay}
    />
  );

  if (deleteGuard === "deleted") {
    return leaveDialog;
  }

  const activeDisabled = disabledSnapshot ?? (isNotFound && !c ? disabledLookupQuery.data ?? null : null);
  if (activeDisabled) {
    return (
      <>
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
        {leaveDialog}
      </>
    );
  }

  if (channelQuery.error) {
    if (isNotFound && isAdmin && disabledLookupQuery.isPending) {
      return (
        <>
          <div className="flex min-h-0 flex-1 flex-col">
            <PageHeader title={channelsText.channelInfo} crumbs={[{ label: channelsText.channels, link: { to: "/channels" } }]} />
            <div className="mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) py-5 docked:w-[calc(100%-3rem)] docked:py-7">
              <Skeleton className="h-48" />
            </div>
          </div>
          {leaveDialog}
        </>
      );
    }
    return (
      <>
        <div className="flex min-h-0 flex-1 flex-col">
          <PageHeader title={channelsText.channelInfo} crumbs={[{ label: channelsText.channels, link: { to: "/channels" } }]} />
          <div className="mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) py-5 docked:w-[calc(100%-3rem)] docked:py-7">
            <LoadError resource="channel" error={channelQuery.error} onRetry={() => void channelQuery.refetch()} />
          </div>
        </div>
        {leaveDialog}
      </>
    );
  }
  if (!c) {
    return (
      <>
        <div className="flex min-h-0 flex-1 flex-col">
          <PageHeader title={channelsText.channelInfo} crumbs={[{ label: channelsText.channels, link: { to: "/channels" } }]} />
          <div className="mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) py-5 docked:w-[calc(100%-3rem)] docked:py-7">
            <Skeleton className="h-48" />
          </div>
        </div>
        {leaveDialog}
      </>
    );
  }

  const label = channelLabel(c, channelsText.channels);
  const localAgent = isLocalAgentChannelType(c.type);
  const showNamesForm = isAdmin && (!c.remote || !c.enablement || c.enablement === "enabled");
  const showBackup = isAdmin && !c.remote && !localAgent && traits.supportsBackup;
  const showTasks = canRead && !c.remote;
  const hasIssue = Boolean(c.processError || c.toolsError);
  const matchingOffer: RemoteChannelOffer | undefined = (peerOffersQuery.data?.items ?? []).find(
    (item) => item.channelID === c.id,
  );
  const hasMultiPath = (matchingOffer?.otherPeers?.length ?? 0) > 0;

  const ownerName = c.source?.ownerMorningName || c.morningName || c.morningID;
  const viaName = c.source?.viaMorningName || ownerName;
  const hops = c.source?.hops ?? 1;
  const isMultiHop = c.remote && hops > 1 && ownerName !== viaName;
  const isReadWrite = c.effectivePermission === "read_write";
  const routeText = isMultiHop
    ? formatMessage(channelsText.routeMultiHop, { via: viaName, hops })
    : channelsText.routeDirect;

  const canDeleteOffline = isAdmin && !c.online;
  const canDisableRemote = Boolean(c.remote && isAdmin && viaDeviceID && !detachedReason);
  const showDangerSection = canDeleteOffline || canDisableRemote;

  const techItems: Array<[string, string | undefined]> = c.remote
    ? [
        [shared.channelID, c.id],
        [shared.accountID, c.accountID],
        [channelsText.selfId, c.selfID],
        [channelsText.deviceIDLabel, c.source?.ownerMorningID || c.morningID],
        [channelsText.routeLabel, routeText],
      ]
    : [
        [shared.channelID, c.id],
        [shared.accountID, c.accountID],
        [channelsText.selfId, c.selfID],
        [shared.instanceID, c.morningID],
      ];
  const visibleTechItems = techItems.filter(([, value]) => Boolean(value));
  const techSummary = visibleTechItems.map(([k]) => k).join(" · ");

  return (
    <div
      className="flex min-h-0 flex-1 flex-col"
      data-channel-remote-info={c.remote ? "" : undefined}
      data-channel-local-info={!c.remote ? "" : undefined}
    >
      <PageHeader
        title={label}
        crumbs={[{ label: channelsText.channels, link: { to: "/channels" } }]}
        status={
          <Button size="sm" variant="outline" asChild>
            <Link {...(workspace?.lastViewLink ?? { to: "/channels/$channelID", params: { channelID: c.id } })}>
              <ArrowUpRight className="size-3.5" aria-hidden />
              {channelsText.enterChannel}
            </Link>
          </Button>
        }
      />

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto grid w-[calc(100%-2rem)] min-w-0 max-w-(--doc-width) grid-cols-[minmax(0,1fr)] content-start gap-6 py-5 docked:w-[calc(100%-3rem)] docked:py-7">
          <div className="grid gap-3">
            <div className="flex items-start gap-3.5">
              <span
                aria-hidden
                className="flex size-10 shrink-0 items-center justify-center rounded-lg bg-muted"
              >
                <ChannelIcon type={c.type} icon={c.icon} size={22} tone="tinted" />
              </span>
              <div className="grid min-w-0 flex-1 gap-1.5">
                <h2 className="text-lg font-semibold leading-snug text-foreground wrap-anywhere">{label}</h2>
                <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                  <StatusBadge status={c.online ? "online" : "offline"} />
                  {c.disabled && <Badge tone="neutral">{channelsText.disabled}</Badge>}
                  {c.remote && c.enablement === "disabled" && <Badge tone="neutral">{channelsText.disabled}</Badge>}
                  {c.remote && c.enablement === "undecided" && <Badge tone="neutral">{channelsText.notEnabledBadge}</Badge>}
                  {detachedReason === "source_removed" && (
                    <Badge tone="warning">{channelsText.detachedSourceRemovedBadge}</Badge>
                  )}
                  {detachedReason === "withdrawn" && (
                    <Badge tone="warning">{channelsText.detachedWithdrawnBadge}</Badge>
                  )}
                  {c.ownershipState === "pending_claim" && (
                    <Badge tone="warning">{channelsText.pendingConfirmation}</Badge>
                  )}
                  <span className={localAgent ? undefined : "font-mono"}>
                    {localAgent ? channelsText.localAgentBadge : c.type}
                  </span>
                  <CopyableIDPill id={c.id} />
                  {c.remote ? (
                    <span>{formatMessage(channelsText.fromOriginDevice, { origin: ownerName })}</span>
                  ) : c.morningName ? (
                    <span>{formatMessage(channelsText.thisDeviceWithName, { name: c.morningName })}</span>
                  ) : (
                    <span>{channelsText.localDeviceGroup}</span>
                  )}
                </div>
              </div>
            </div>

            {detachedReason && (
              <div
                data-detached-reason={detachedReason}
                className="flex items-start gap-2 rounded-control border border-warning/35 bg-warning-soft/45 px-3 py-2 text-xs text-foreground"
              >
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                <span>
                  {detachedReason === "source_removed"
                    ? channelsText.detachedSourceRemovedDesc
                    : channelsText.detachedWithdrawnDesc}
                </span>
              </div>
            )}

            {hasIssue && (
              <p className="rounded-control border border-warning/40 bg-warning-soft/35 px-3 py-2 text-xs text-destructive break-words">
                {c.processError || c.toolsError}
              </p>
            )}
          </div>

          {showNamesForm && (
            <ChannelNamesSection
              key={`${c.id}:${resetSignal}`}
              channel={c}
              formId={formId}
              onStateChange={handleNamesStateChange}
            />
          )}

          {c.remote ? (
            <RemoteSourceAndDirectorySection
              channel={c}
              isAdmin={isAdmin}
              viaDeviceID={viaDeviceID}
              directoryState={directoryQuery.data ?? c.directoryState}
              directoryError={directoryQuery.isError ? directoryQuery.error : undefined}
              onRetryDirectory={() => void directoryQuery.refetch()}
            />
          ) : localAgent ? (
            isAdmin && <LocalAgentInfoSection channel={c} />
          ) : (
            <LocalDataAndBackupSection
              channel={c}
              isAdmin={isAdmin}
              showBackup={showBackup}
              hasDirectory={traits.hasDirectory}
              hasSync={traits.hasSync}
              syncPending={sync.isPending}
              onSync={() => sync.mutate()}
            />
          )}

          {c.remote ? (
            c.effectivePermission && (
              <FormSection title={channelsText.accessAndTasksSection} description={channelsText.accessAndTasksRemoteDesc}>
                <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
                  <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
                    <div className="grid min-w-0 gap-0.5">
                      <span className="text-sm font-medium text-foreground">{channelsText.localPermissionLabel}</span>
                      <span className="text-xs text-muted-foreground">
                        {isReadWrite ? channelsText.permissionReadWriteDesc : channelsText.permissionReadOnlyDesc}
                      </span>
                    </div>
                    <Badge tone="neutral">{isReadWrite ? channelsText.readWrite : channelsText.readOnly}</Badge>
                  </div>
                </div>
              </FormSection>
            )
          ) : (
            <LocalAccessAndTasksSection
              channelID={c.id}
              online={!!c.online}
              isAdmin={isAdmin}
              showTasks={showTasks}
            />
          )}

          <FormSection title={channelsText.techInfoSection} description={channelsText.techInfoDesc}>
            <FormAdvancedSection
              title={channelsText.techInfoSummaryTitle}
              summary={techSummary}
              open={techOpen}
              onOpenChange={setTechOpen}
            >
              {techOpen && (
                <>
                  <dl className="grid gap-2.5 text-xs">
                    {visibleTechItems.map(([key, value]) => (
                      <div key={key} className="flex flex-wrap items-center justify-between gap-2">
                        <dt className="text-muted-foreground">{key}</dt>
                        <dd className="min-w-0 text-right font-mono text-foreground break-all">{value}</dd>
                      </div>
                    ))}
                  </dl>
                  {!c.remote && isAdmin && !localAgent && (
                    <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border-subtle pt-3">
                      <span className="text-xs text-muted-foreground">{channelsText.restoreIdHint}</span>
                      <ConfirmDialog
                        trigger={
                          <Button type="button" size="sm" variant="outline">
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
                    </div>
                  )}
                </>
              )}
            </FormAdvancedSection>
          </FormSection>

          {showDangerSection && (
            <FormSection
              title={canDeleteOffline ? channelsText.dangerZoneSection : channelsText.disableSectionTitle}
              description={canDeleteOffline ? channelsText.dangerZoneDesc : channelsText.disableSectionDesc}
            >
              <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
                {canDisableRemote && (
                  <div className="grid gap-2.5 px-3.5 py-3">
                    {hasMultiPath && (
                      <p className="rounded-control border border-warning/35 bg-warning-soft/40 px-3 py-2 text-xs text-foreground">
                        {channelsText.disableMultiPathHint}
                      </p>
                    )}
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div className="grid min-w-0 flex-1 gap-0.5">
                        {canDeleteOffline && (
                          <span className="text-sm font-medium text-foreground">{channelsText.disableSectionTitle}</span>
                        )}
                        <span className="text-xs text-muted-foreground">{channelsText.disableSectionDesc}</span>
                      </div>
                      <div className="flex shrink-0 flex-wrap items-center gap-2">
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
                          title={formatMessage(channelsText.disableAndPurgeTitle, { name: label })}
                          description={channelsText.disableAndPurgeDesc}
                          confirmLabel={channelsText.disableAndPurgeConfirm}
                          onConfirm={async () => {
                            await disableRemote.mutateAsync(true);
                          }}
                        />
                      </div>
                    </div>
                  </div>
                )}

                {canDeleteOffline && (
                  <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3" data-remove-detached-section="">
                    <div className="grid min-w-0 flex-1 gap-0.5">
                      <span className="text-sm font-medium text-foreground">{channelsText.deleteChannelTitle}</span>
                      <span className="text-xs text-muted-foreground">{channelsText.deleteChannelRowDesc}</span>
                    </div>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="text-destructive"
                      onClick={() => setDeleteDialogOpen(true)}
                    >
                      <Trash2 className="size-3.5" aria-hidden />
                      {channelsText.deleteChannelAction}
                    </Button>
                  </div>
                )}
              </div>
            </FormSection>
          )}

          {!c.online && !localAgent && !c.remote && (traits.hasBackup || traits.hasDirectory) && (
            <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <Database className="size-3.5 shrink-0" aria-hidden />
              {channelsText.whileTheAccountIsOffline}
            </p>
          )}
        </div>
      </div>

      {showNamesForm && (
        <div className="sticky bottom-0 z-10 shrink-0 border-t border-border-subtle bg-background/95 py-3 backdrop-blur-xs">
          <div className="mx-auto flex w-[calc(100%-2rem)] max-w-(--doc-width) flex-wrap items-center justify-between gap-3 docked:w-[calc(100%-3rem)]">
            <div aria-live="polite" className="min-w-0 text-xs text-muted-foreground">
              {namesState.dirty
                ? channelsText.unsavedChangesHint
                : c.remote
                  ? channelsText.saveRemoteNamesFooterHint
                  : channelsText.saveNamesFooterHint}
            </div>
            <div className="flex shrink-0 items-center gap-2">
              {namesState.dirty ? (
                <Button
                  type="button"
                  variant="outline"
                  disabled={namesState.pending}
                  onClick={() => {
                    setResetSignal((n) => n + 1);
                    setNamesState({ dirty: false, pending: false });
                  }}
                >
                  {shared.cancel}
                </Button>
              ) : (
                <Button variant="outline" asChild>
                  <Link to="/channels">{shared.cancel}</Link>
                </Button>
              )}
              <Button type="submit" form={formId} disabled={!namesState.dirty || namesState.pending}>
                {namesState.pending && <Spinner className="size-3.5" />}
                {channelsText.saveButton}
              </Button>
            </div>
          </div>
        </div>
      )}

      {canDeleteOffline && (
        <ChannelDeleteDialog
          channel={c}
          open={deleteDialogOpen}
          onOpenChange={setDeleteDialogOpen}
          onDeleted={() => {
            void navigate({ to: "/channels", replace: true });
          }}
        />
      )}

      {leaveDialog}
    </div>
  );
}
