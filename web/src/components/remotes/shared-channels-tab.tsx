import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { AlertTriangle, Copy, KeyRound, Lock } from "lucide-react";
import { useEffect, useState } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import {
  APIKeyFormDialog,
  ChannelGrantSelector,
  SegmentedControl,
  type ChannelScope,
} from "@/components/settings/api-key-dialogs";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { adminKeys } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey, type Channel } from "@/lib/api";
import { channelKeys, channelLabel, useChannels } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { morningQuery } from "@/lib/instance";
import { isAgentSessionChannelType, remoteDisplayName, remoteKeys, type RemoteDevice } from "@/lib/remotes";
import { formatMessage } from "@/locales/format-message";
import { shared } from "@/locales/shared";

function keyScopeOf(apiKey?: APIKey): ChannelScope {
  if (!apiKey) return "none";
  if (apiKey.allChannels) return "all";
  if ((apiKey.channelPermissions?.length ?? 0) > 0) return "selected";
  return "none";
}

function OutboundShareSection({
  remote,
  localName,
  channels,
  channelsLoading,
  channelsError,
  onRetryChannels,
}: {
  remote: RemoteDevice;
  localName: string;
  channels: Channel[] | undefined;
  channelsLoading: boolean;
  channelsError: unknown;
  onRetryChannels: () => void;
}) {
  const copy = useRemotesCopy();
  const queryClient = useQueryClient();
  const [reassignTarget, setReassignTarget] = useState<Channel | undefined>();
  const deviceName = remoteDisplayName(remote);
  const localChannels = (channels ?? []).filter((channel) => !channel.remote);
  const grants = remote.sharedChannelPermissions ?? [];
  const statuses = remote.sharedChannelStatuses ?? {};

  const updateOutbound = useMutation({
    mutationFn: (channelPermissions: RemoteDevice["sharedChannelPermissions"]) =>
      unwrap<RemoteDevice>(
        client.PUT("/api/v1/remotes/{ref}/shares", {
          params: { path: { ref: remote.id } },
          body: { direction: "outbound", channelPermissions },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const reassignID = useMutation({
    mutationFn: (channelID: string) =>
      unwrap<Channel>(
        client.POST("/api/v1/channels/{channelID}/reassign-id", {
          params: { path: { channelID } },
        }),
      ),
    onSuccess: (updated) => {
      toast.success(formatMessage(copy.reassignIDSuccess, { id: updated.id }));
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const levelOf = (channelID: string): "none" | "read_only" | "read_write" => {
    const found = grants.find((grant) => grant.channelID === channelID);
    if (!found) return "none";
    return found.readOnly ? "read_only" : "read_write";
  };

  const setLevel = (channelID: string, next: "none" | "read_only" | "read_write") => {
    const rest = grants.filter((grant) => grant.channelID !== channelID);
    const updated = next === "none" ? rest : [...rest, { channelID, readOnly: next === "read_only" }];
    updateOutbound.mutate(updated);
  };

  const notAllowedText = formatMessage(copy.outboundNotAcceptedDesc, { local: localName });

  return (
    <div className="grid gap-4">
      {remote.peerAcceptsShares === false && (
        <div className="flex flex-wrap items-start justify-between gap-3 rounded-card border border-warning/35 bg-warning-soft/50 p-3.5">
          <div className="flex min-w-0 flex-1 items-start gap-2">
            <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
            <div className="grid gap-0.5">
              <p className="text-sm font-medium text-foreground">
                {formatMessage(copy.outboundNotAcceptedTitle, { device: deviceName })}
              </p>
              <p className="text-xs text-muted-foreground">{notAllowedText}</p>
            </div>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={async () => {
              try {
                await copyTextToClipboard(notAllowedText);
                toast.success(copy.copiedInstructions);
              } catch {
                toast.error(shared.copyFailed);
              }
            }}
          >
            <Copy aria-hidden className="size-3.5" />
            {copy.copyInstructions}
          </Button>
        </div>
      )}

      <div className="grid gap-0.5 text-xs text-muted-foreground">
        <p className="text-foreground">{copy.outboundShareIntro}</p>
        <p>{copy.outboundSharePermNote}</p>
      </div>

      {channelsError ? (
        <LoadError resource="channels" error={channelsError} onRetry={onRetryChannels} />
      ) : channelsLoading ? (
        <Skeleton className="h-32 w-full" />
      ) : localChannels.length === 0 ? (
        <p className="rounded-card border bg-card px-4 py-6 text-center text-sm text-muted-foreground">
          {copy.noLocalChannelsToShare}
        </p>
      ) : (
        <div className="divide-y divide-border-subtle rounded-card border bg-card">
          {localChannels.map((channel) => {
            const label = channelLabel(channel);
            const level = levelOf(channel.id);
            const isShared = level !== "none";
            const ack = statuses[channel.id];

            return (
              <div key={channel.id} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
                <div className="flex min-w-0 flex-1 items-start gap-2.5">
                  <ChannelIcon type={channel.type} icon={channel.icon} size={18} tone="tinted" className="mt-0.5 shrink-0" />
                  <div className="grid min-w-0 gap-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-sm font-medium text-foreground">{label}</span>
                      <code className="font-mono text-xs text-muted-foreground">{channel.id}</code>
                      {isShared && remote.peerAcceptsShares === false && (
                        <Badge tone="warning">{copy.ackWaitingAllow}</Badge>
                      )}
                      {isShared && remote.peerAcceptsShares !== false && ack === "pending" && (
                        <Badge tone="warning">{formatMessage(copy.ackPending, { device: deviceName })}</Badge>
                      )}
                      {isShared && remote.peerAcceptsShares !== false && ack === "refused" && (
                        <Badge tone="danger">{formatMessage(copy.ackRefused, { device: deviceName })}</Badge>
                      )}
                      {isShared && remote.peerAcceptsShares !== false && ack === "accepted" && (
                        <Badge tone="success">{copy.ackAccepted}</Badge>
                      )}
                    </div>
                    {isAgentSessionChannelType(channel.type) && (
                      <span className="text-xs text-muted-foreground">{copy.outboundAgentSessionWarning}</span>
                    )}
                    {isShared && ack === "refused" && (
                      <div className="flex flex-wrap items-center gap-2 pt-0.5 text-xs text-destructive">
                        <span>{copy.ackRefusedHint}</span>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-6 px-2 text-xs"
                          onClick={() => setReassignTarget(channel)}
                        >
                          {copy.reassignIDAction}
                        </Button>
                      </div>
                    )}
                  </div>
                </div>

                <SegmentedControl
                  ariaLabel={formatMessage(copy.sharePermissionAria, { name: label })}
                  size="sm"
                  value={level}
                  disabled={updateOutbound.isPending}
                  onChange={(next) => setLevel(channel.id, next)}
                  options={[
                    { value: "none", label: copy.shareLevelNone },
                    { value: "read_only", label: copy.shareLevelReadOnly },
                    { value: "read_write", label: copy.shareLevelReadWrite },
                  ]}
                />
              </div>
            );
          })}
        </div>
      )}

      <p className="text-xs text-muted-foreground">
        {formatMessage(copy.outboundShareFooter, { device: deviceName })}
      </p>

      <ConfirmDialog
        open={Boolean(reassignTarget)}
        onOpenChange={(open) => !open && setReassignTarget(undefined)}
        title={formatMessage(copy.reassignIDTitle, { name: reassignTarget ? channelLabel(reassignTarget) : "" })}
        description={copy.reassignIDDesc}
        confirmLabel={copy.reassignIDConfirm}
        destructive={false}
        onConfirm={async () => {
          if (reassignTarget) {
            await reassignID.mutateAsync(reassignTarget.id);
          }
        }}
      />
    </div>
  );
}

function PeerAckStatusesSection({
  remote,
  channels,
  excludeChannelIDs,
  onReassign,
}: {
  remote: RemoteDevice;
  channels: Channel[] | undefined;
  excludeChannelIDs?: Set<string>;
  onReassign: (ch: Channel) => void;
}) {
  const copy = useRemotesCopy();
  const deviceName = remoteDisplayName(remote);
  const entries = Object.entries(remote.sharedChannelStatuses ?? {}).filter(
    ([chID]) => !excludeChannelIDs?.has(chID),
  );
  if (entries.length === 0) return null;

  return (
    <div className="grid gap-2">
      <h4 className="text-xs font-semibold text-muted-foreground">{copy.inboundAckStatusTitle}</h4>
      <div className="divide-y divide-border-subtle rounded-card border bg-card">
        {entries.map(([chID, ack]) => {
          const ch = (channels ?? []).find((item) => item.id === chID);
          const label = ch ? channelLabel(ch) : chID;
          return (
            <div key={chID} className="grid gap-1 px-4 py-2.5 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-2">
                  <span className="truncate text-sm font-medium text-foreground">{label}</span>
                  <code className="font-mono text-muted-foreground">{chID}</code>
                  {ack === "pending" && <Badge tone="warning">{formatMessage(copy.ackPending, { device: deviceName })}</Badge>}
                  {ack === "refused" && <Badge tone="danger">{formatMessage(copy.ackRefused, { device: deviceName })}</Badge>}
                  {ack === "accepted" && <Badge tone="success">{copy.ackAccepted}</Badge>}
                </div>
                {ack === "refused" && ch && !ch.remote && (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-6 px-2 text-xs"
                    onClick={() => onReassign(ch)}
                  >
                    {copy.reassignIDAction}
                  </Button>
                )}
              </div>
              {ack === "refused" && <span className="text-destructive">{copy.ackRefusedHint}</span>}
            </div>
          );
        })}
      </div>
    </div>
  );
}

function InboundKeyShareSection({
  remote,
  channels,
  channelsLoading,
  channelsError,
  onRetryChannels,
}: {
  remote: RemoteDevice;
  channels: Channel[] | undefined;
  channelsLoading: boolean;
  channelsError: unknown;
  onRetryChannels: () => void;
}) {
  const copy = useRemotesCopy();
  const queryClient = useQueryClient();
  const [creatingDedicated, setCreatingDedicated] = useState(false);
  const [editingSharedKey, setEditingSharedKey] = useState(false);
  const [draftScope, setDraftScope] = useState<ChannelScope | undefined>(undefined);
  const [reassignTarget, setReassignTarget] = useState<Channel | undefined>();

  const keyQuery = useQuery({
    queryKey: ["admin", "apikey", remote.accessor ?? ""],
    queryFn: () =>
      unwrap<APIKey>(
        client.GET("/api/v1/apikeys/{apiKeyID}", {
          params: { path: { apiKeyID: remote.accessor! } },
        }),
      ),
    enabled: Boolean(remote.accessor),
  });

  useEffect(() => {
    setDraftScope(undefined);
  }, [remote.accessor]);

  const updateInbound = useMutation({
    mutationFn: (body: {
      channelPermissions?: APIKey["channelPermissions"];
      allChannels?: boolean;
      allChannelsReadOnly?: boolean;
      morningAccess?: boolean;
    }) =>
      unwrap<RemoteDevice>(
        client.PUT("/api/v1/remotes/{ref}/shares", {
          params: { path: { ref: remote.id } },
          body: { direction: "inbound", ...body },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["admin", "apikey", remote.accessor ?? ""] });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const reassignID = useMutation({
    mutationFn: (channelID: string) =>
      unwrap<Channel>(
        client.POST("/api/v1/channels/{channelID}/reassign-id", {
          params: { path: { channelID } },
        }),
      ),
    onSuccess: (updated) => {
      toast.success(formatMessage(copy.reassignIDSuccess, { id: updated.id }));
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const mode = remote.keyMode || (remote.accessor ? "dedicated" : "none");
  const deviceName = remoteDisplayName(remote);
  const keyName = keyQuery.data?.name?.trim() || "";

  if (mode === "none" || !remote.accessor) {
    return (
      <div className="grid gap-3 rounded-card border bg-card px-4 py-6 text-center">
        <p className="text-sm text-muted-foreground">{copy.inboundKeyNoneHint}</p>
        <div className="flex justify-center">
          <Button type="button" size="sm" variant="outline" onClick={() => setCreatingDedicated(true)}>
            <KeyRound aria-hidden className="size-3.5" />
            {copy.inboundKeyNoneAction}
          </Button>
        </div>
        {creatingDedicated && (
          <APIKeyFormDialog entry="allow_device" open onOpenChange={setCreatingDedicated} />
        )}
      </div>
    );
  }

  if (keyQuery.isPending) {
    return <Skeleton className="h-36 w-full" />;
  }

  if (keyQuery.isError) {
    return <LoadError resource="keys" error={keyQuery.error} onRetry={() => void keyQuery.refetch()} />;
  }

  const outboundSharedIDs =
    remote.url && remote.peerAcceptsShares !== false
      ? new Set((remote.sharedChannelPermissions ?? []).map((p) => p.channelID).filter(Boolean))
      : undefined;

  if (mode === "shared" || mode === "admin" || mode === "readonly") {
    const sharedDevices = (remote.keySharedDevices ?? []).map((dev) => dev.name || dev.id).join("、");
    return (
      <div className="grid gap-3">
        <div className="grid gap-3 rounded-card border border-warning/35 bg-warning-soft/40 p-4">
          <div className="flex items-start gap-2.5">
            {mode === "readonly" ? (
              <Lock aria-hidden className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
            ) : (
              <KeyRound aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
            )}
            <div className="grid gap-1">
              <h3 className="text-sm font-semibold text-foreground">
                {mode === "shared"
                  ? formatMessage(copy.inboundKeySharedTitle, { name: keyName })
                  : mode === "admin"
                    ? formatMessage(copy.inboundKeyAdminTitle, { name: keyName })
                    : copy.inboundKeyReadOnlyTitle}
              </h3>
              <p className="text-xs text-muted-foreground">
                {mode === "shared"
                  ? formatMessage(copy.inboundKeySharedDesc, { devices: sharedDevices })
                  : mode === "admin"
                    ? copy.inboundKeyAdminDesc
                    : copy.inboundKeyReadOnlyDesc}
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {mode === "shared" && keyQuery.data && (
              <Button type="button" variant="outline" size="sm" onClick={() => setEditingSharedKey(true)}>
                {copy.inboundKeyEditAnyway}
              </Button>
            )}
            <Button type="button" size="sm" variant="outline" onClick={() => setCreatingDedicated(true)}>
              {copy.inboundKeySwitchDedicated}
            </Button>
          </div>
        </div>

        <p className="text-xs text-muted-foreground">{copy.inboundKeySwitchGuide}</p>

        <PeerAckStatusesSection
          remote={remote}
          channels={channels}
          excludeChannelIDs={outboundSharedIDs}
          onReassign={setReassignTarget}
        />

        {creatingDedicated && (
          <APIKeyFormDialog entry="allow_device" open onOpenChange={setCreatingDedicated} />
        )}
        {editingSharedKey && keyQuery.data && (
          <APIKeyFormDialog
            entry="apikeys"
            apiKey={keyQuery.data}
            open
            onOpenChange={(open) => {
              setEditingSharedKey(open);
              if (!open) {
                void queryClient.invalidateQueries({ queryKey: ["admin", "apikey", remote.accessor ?? ""] });
              }
            }}
          />
        )}
        <ConfirmDialog
          open={Boolean(reassignTarget)}
          onOpenChange={(open) => !open && setReassignTarget(undefined)}
          title={formatMessage(copy.reassignIDTitle, { name: reassignTarget ? channelLabel(reassignTarget) : "" })}
          description={copy.reassignIDDesc}
          confirmLabel={copy.reassignIDConfirm}
          destructive={false}
          onConfirm={async () => {
            if (reassignTarget) {
              await reassignID.mutateAsync(reassignTarget.id);
            }
          }}
        />
      </div>
    );
  }

  const apiKey = keyQuery.data;
  const serverScope = keyScopeOf(apiKey);
  const scope = draftScope ?? serverScope;
  const allReadOnly = Boolean(apiKey?.allChannelsReadOnly);
  const perms = apiKey?.channelPermissions ?? [];
  const morningAccess = Boolean(apiKey?.morningAccess);

  const commitScope = (nextScope: ChannelScope) => {
    if (nextScope === "none") {
      setDraftScope(undefined);
      updateInbound.mutate({ allChannels: false, allChannelsReadOnly: false, channelPermissions: [] });
    } else if (nextScope === "all") {
      setDraftScope(undefined);
      updateInbound.mutate({ allChannels: true, allChannelsReadOnly: allReadOnly, channelPermissions: [] });
    } else {
      setDraftScope("selected");
    }
  };

  return (
    <div className="grid gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-border-subtle bg-muted/40 px-4 py-3">
        <div className="grid gap-0.5">
          <span className="text-sm font-medium text-foreground">
            {formatMessage(copy.inboundKeyDedicatedTitle, { name: keyName })}
          </span>
          <span className="text-xs text-muted-foreground">{copy.inboundKeyDedicatedDesc}</span>
        </div>
        <Button variant="outline" size="sm" asChild>
          <Link to="/admin/apikeys">{copy.inboundKeyViewLink}</Link>
        </Button>
      </div>

      <div className="flex items-center justify-between gap-3 rounded-card border bg-card px-4 py-3">
        <div className="grid gap-0.5">
          <span className="text-sm font-semibold text-foreground">{copy.inboundAllowShareTitle}</span>
          <span className="text-xs text-muted-foreground">
            {formatMessage(copy.inboundAllowShareHint, { device: deviceName })}
          </span>
        </div>
        <Switch
          aria-label={copy.inboundAllowShareTitle}
          checked={morningAccess}
          disabled={updateInbound.isPending}
          onCheckedChange={(checked) => updateInbound.mutate({ morningAccess: checked })}
        />
      </div>

      <div className="grid gap-3 rounded-card border bg-card p-4">
        <div className="grid gap-0.5">
          <h3 className="text-sm font-semibold text-foreground">{copy.inboundChannelsTitle}</h3>
          <p className="text-xs text-muted-foreground">{copy.inboundChannelsHint}</p>
        </div>
        {draftScope === "selected" && serverScope !== "selected" && (
          <p className="text-xs text-muted-foreground">{copy.inboundKeySelectedHint}</p>
        )}
        <ChannelGrantSelector
          scope={scope}
          onScopeChange={commitScope}
          allReadOnly={allReadOnly}
          onAllReadOnlyChange={(next) => {
            setDraftScope(undefined);
            updateInbound.mutate({ allChannels: true, allChannelsReadOnly: next, channelPermissions: [] });
          }}
          channelPermissions={perms}
          onChannelPermissionsChange={(next) => {
            setDraftScope(next.length > 0 ? undefined : "selected");
            updateInbound.mutate({ allChannels: false, allChannelsReadOnly: false, channelPermissions: next });
          }}
          channels={channels}
          channelsLoading={channelsLoading}
          channelsError={channelsError}
          onRetryChannels={onRetryChannels}
          disabled={updateInbound.isPending}
        />
      </div>

      <PeerAckStatusesSection
        remote={remote}
        channels={channels}
        excludeChannelIDs={outboundSharedIDs}
        onReassign={setReassignTarget}
      />

      <ConfirmDialog
        open={Boolean(reassignTarget)}
        onOpenChange={(open) => !open && setReassignTarget(undefined)}
        title={formatMessage(copy.reassignIDTitle, { name: reassignTarget ? channelLabel(reassignTarget) : "" })}
        description={copy.reassignIDDesc}
        confirmLabel={copy.reassignIDConfirm}
        destructive={false}
        onConfirm={async () => {
          if (reassignTarget) {
            await reassignID.mutateAsync(reassignTarget.id);
          }
        }}
      />
    </div>
  );
}

/** SharedChannelsTab renders outbound channel sharing and/or in-place inbound API key permission management. */
export function SharedChannelsTab({ remote }: { remote: RemoteDevice }) {
  const channels = useChannels();
  const morning = useQuery(morningQuery);
  const localName = morning.data?.name || "morning";
  const hasInboundKey = Boolean(remote.accessor && remote.keyMode !== "none");
  const hasOutbound = Boolean(remote.url);

  if (!hasOutbound) {
    return (
      <InboundKeyShareSection
        remote={remote}
        channels={channels.data}
        channelsLoading={channels.isPending}
        channelsError={channels.error}
        onRetryChannels={() => void channels.refetch()}
      />
    );
  }

  return (
    <div className="grid gap-6">
      {hasOutbound && (
        <OutboundShareSection
          remote={remote}
          localName={localName}
          channels={channels.data}
          channelsLoading={channels.isPending}
          channelsError={channels.error}
          onRetryChannels={() => void channels.refetch()}
        />
      )}
      {hasInboundKey && (
        <InboundKeyShareSection
          remote={remote}
          channels={channels.data}
          channelsLoading={channels.isPending}
          channelsError={channels.error}
          onRetryChannels={() => void channels.refetch()}
        />
      )}
    </div>
  );
}
