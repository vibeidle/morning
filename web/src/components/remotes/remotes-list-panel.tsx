import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { AlertTriangle, HelpCircle, KeyRound, Link2, MoreHorizontal, Plus, RefreshCw, Server, X } from "lucide-react";
import { useCallback, useState } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { ConnectDeviceDialog, RemoteAliasDialog, useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { DisconnectDialog } from "@/components/remotes/disconnect-dialog";
import { ImpactMatrixDialog } from "@/components/remotes/impact-matrix-dialog";
import { RemoveDeviceDialog } from "@/components/remotes/remove-device-dialog";
import { APIKeyFormDialog } from "@/components/settings/api-key-dialogs";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton, Spinner, type Tone } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/menu";
import { adminAPIKeysSummaryQuery, adminKeys, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey } from "@/lib/api";
import { channelKeys } from "@/lib/channels";
import { useEvents } from "@/lib/events";
import { morningQuery } from "@/lib/instance";
import {
  channelClaimsQuery,
  claimTargetRemoteID,
  gatewayCheckState,
  gatewayReachableAddresses,
  isLocalRestoreClaim,
  isRemoteIdentityChanged,
  isRemotePaused,
  previewRemoteReplace,
  readLastRemovedReceipt,
  remoteDisplayName,
  remoteHost,
  remoteKeys,
  remotesListQuery,
  remoteVisualStatus,
  sharedToPeerSummary,
  writeLastRemovedReceipt,
  type IdentityChangeCandidate,
  type LastRemovedReceipt,
  type RemoteDevice,
  type RemoteVisualStatus,
} from "@/lib/remotes";
import { adminSystemChinese, adminSystemEnglish } from "@/locales/admin-system";
import { formatMessage } from "@/locales/format-message";
import { operationsControlsText } from "@/locales/operations-controls";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

function statusToneOf(status: RemoteVisualStatus): Tone {
  switch (status) {
    case "connected":
      return "success";
    case "pending_claims":
    case "connecting":
      return "warning";
    case "needs_attention":
      return "danger";
    default:
      return "neutral";
  }
}

function statusLabelOf(status: RemoteVisualStatus, copy: ReturnType<typeof useRemotesCopy>): string {
  switch (status) {
    case "connected":
      return copy.statusConnected;
    case "pending_claims":
      return copy.statusPending;
    case "needs_attention":
      return copy.statusAttention;
    case "disconnected":
      return copy.statusDisconnected;
    case "connecting":
      return copy.statusConnecting;
    default:
      return copy.statusOffline;
  }
}

function deviceSummaryLine(device: RemoteDevice, copy: ReturnType<typeof useRemotesCopy>, inboundKey?: APIKey): string {
  if (isRemoteIdentityChanged(device)) {
    return copy.identityChangedErrorSummary;
  }
  const status = remoteVisualStatus(device);
  if (status === "needs_attention") {
    return device.lastError || copy.authFailedSummary;
  }
  if (status === "disconnected") {
    const enabledCount = device.enabledCount ?? 0;
    return enabledCount > 0
      ? formatMessage(copy.disconnectedSummary, { count: enabledCount })
      : copy.disconnectedSimpleSummary;
  }

  const parts: string[] = [];
  const offered = device.offeredCount ?? 0;
  const enabled = device.enabledCount ?? 0;
  if (offered > 0) {
    if (enabled >= offered) {
      parts.push(
        formatMessage(
          device.newChannelPolicy === "enable" ? copy.offeredAllAuto : copy.offeredAllManual,
          { offered },
        ),
      );
    } else {
      parts.push(formatMessage(copy.offeredSummary, { enabled, offered }));
    }
  } else {
    parts.push(copy.noOfferedChannels);
  }

  const sharedInfo = sharedToPeerSummary(device, inboundKey);
  if (sharedInfo.allChannels) {
    parts.push(copy.sharedAllToPeer);
  } else if (sharedInfo.count > 0) {
    parts.push(formatMessage(copy.sharedToPeerCount, { count: sharedInfo.count }));
  }
  if (sharedInfo.waitingCount > 0) {
    parts.push(formatMessage(copy.waitingPeerAllowCount, { count: sharedInfo.waitingCount }));
  }
  if ((device.pendingShareRequest?.count ?? 0) > 0) {
    parts.push(formatMessage(copy.peerShareRequestTag, { count: device.pendingShareRequest!.count! }));
  }
  if ((device.pendingClaimsCount ?? 0) > 0) {
    parts.push(formatMessage(copy.pendingClaimsTag, { count: device.pendingClaimsCount! }));
  }
  return parts.join(" · ");
}

/** RemotesPanel lists direct remote devices, local connectivity summary, pending claim banners, and empty/dark states. */
export function RemotesPanel() {
  const copy = useRemotesCopy();
  const sysCopy = useLocale() === "zh-Hans" ? adminSystemChinese : adminSystemEnglish;
  const queryClient = useQueryClient();
  const navigate = useNavigate();

  const [connectOpen, setConnectOpen] = useState(false);
  const [connectInitialURL, setConnectInitialURL] = useState<string | undefined>();
  const [allowOpen, setAllowOpen] = useState(false);
  const [impactOpen, setImpactOpen] = useState(false);
  const [updateKeyTarget, setUpdateKeyTarget] = useState<RemoteDevice | undefined>();
  const [replacePreviewTarget, setReplacePreviewTarget] = useState<{ remote: RemoteDevice; candidate: IdentityChangeCandidate } | undefined>();
  const [aliasTarget, setAliasTarget] = useState<RemoteDevice | undefined>();
  const [disconnectTarget, setDisconnectTarget] = useState<RemoteDevice | undefined>();
  const [removeTarget, setRemoveTarget] = useState<RemoteDevice | undefined>();
  const [removedReceipt, setRemovedReceipt] = useState<LastRemovedReceipt | undefined>(() => readLastRemovedReceipt());

  const morning = useQuery(morningQuery);
  const settings = useQuery(adminSettingsQuery());
  const keysQuery = useQuery(adminAPIKeysSummaryQuery());
  const rows = useQuery({
    ...remotesListQuery(),
    refetchInterval: (q) =>
      q.state.data?.items.some((row) => row.url && row.enabled && !row.outboundConnected && !row.outboundPaused)
        ? 5000
        : false,
    refetchIntervalInBackground: false,
  });
  const claimsQuery = useQuery(channelClaimsQuery("pending"));

  const refreshLiveRemotes = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
  }, [queryClient]);

  useEvents(
    (event) => {
      if (event.type === "remote.updated" || event.type === "channel.status" || event.type === "channel.updated") {
        refreshLiveRemotes();
      }
    },
    refreshLiveRemotes,
  );

  const replacePreview = useMutation({
    mutationFn: async (device: RemoteDevice) => {
      const candidate = await previewRemoteReplace(device.id);
      return { remote: device, candidate };
    },
    onSuccess: (result) => {
      setReplacePreviewTarget(result);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const reconnect = useMutation({
    mutationFn: (device: RemoteDevice) =>
      unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes/{ref}/connect", {
          params: { path: { ref: device.id } },
          body: { direction: "both" },
        }),
      ),
    onSuccess: (updated) => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      toast.success(formatMessage(copy.reconnectedToast, { name: remoteDisplayName(updated) }));
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const directDevices = (rows.data?.items ?? []).filter((item) => !item.local);
  const isEmpty = rows.isSuccess && directDevices.length === 0;
  const pendingClaims = claimsQuery.data?.items ?? [];
  const localMorningID = morning.data?.id;

  const claimDeviceIDs = new Set(
    pendingClaims.map((c) => c.incomingPeerDeviceID || c.incomingMorningID || c.currentMorningID).filter(Boolean),
  );
  const firstClaim = pendingClaims[0];
  const firstClaimIsLocal = firstClaim ? isLocalRestoreClaim(firstClaim, localMorningID) : false;
  const claimTargetDeviceID = firstClaim ? claimTargetRemoteID(firstClaim, localMorningID) : "";

  const sharing = settings.data?.lanSharing;
  const reachable = gatewayReachableAddresses(sharing);
  const gwState = gatewayCheckState(sharing);
  const allKeys = keysQuery.data ?? [];
  const keyByID = new Map(allKeys.map((k) => [k.id, k]));
  const deviceKeys = allKeys.filter(
    (k) => k.status === 1 && !k.readOnly && (k.morningAccess || (k.linkedDevices?.length ?? 0) > 0),
  );
  const unusedDeviceKeys = deviceKeys.filter((k) => (k.linkedDevices?.length ?? 0) === 0).length;

  return (
    <div className="grid gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
          {morning.data && (
            <>
              <span>{copy.deviceNameVisible}</span>
              <span className="font-medium text-foreground">{morning.data.name}</span>
              <Link to="/admin/system" className="text-xs font-medium text-primary underline-offset-2 hover:underline">
                {copy.editDeviceName}
              </Link>
            </>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="ghost" onClick={() => setImpactOpen(true)}>
            <HelpCircle aria-hidden className="size-3.5" />
            {copy.impactGuide}
          </Button>
          <Button
            size="sm"
            variant="outline"
            disabled={rows.isFetching || claimsQuery.isFetching || keysQuery.isFetching}
            onClick={() => {
              void rows.refetch();
              void claimsQuery.refetch();
              void keysQuery.refetch();
              void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
            }}
          >
            <RefreshCw aria-hidden className="size-3.5" />
            {shellText("Refresh")}
          </Button>
          {!isEmpty && (
            <>
              <Button size="sm" variant="outline" onClick={() => setAllowOpen(true)}>
                <KeyRound aria-hidden className="size-3.5" />
                {copy.allowDevice}
              </Button>
              <Button
                size="sm"
                onClick={() => {
                  setConnectInitialURL(undefined);
                  setConnectOpen(true);
                }}
              >
                <Plus aria-hidden className="size-3.5" />
                {copy.connectDevice}
              </Button>
            </>
          )}
        </div>
      </div>

      {pendingClaims.length > 0 && firstClaim && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-warning/35 bg-warning-soft/50 px-4 py-3">
          <div className="flex min-w-0 flex-1 items-start gap-2.5">
            <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
            <div className="grid gap-0.5 text-xs">
              <span className="text-sm font-semibold text-foreground">
                {formatMessage(copy.pendingClaimsBannerTitle, { devices: Math.max(1, claimDeviceIDs.size) })}
              </span>
              <span className="text-muted-foreground">
                {formatMessage(copy.pendingClaimsBannerBody, {
                  incoming: firstClaim.incomingMorningName || firstClaim.incomingMorningID || "",
                  current: firstClaim.currentMorningName || firstClaim.currentMorningID || "",
                  count: pendingClaims.length,
                })}
              </span>
            </div>
          </div>
          {firstClaimIsLocal ? (
            <Button size="sm" variant="outline" asChild>
              <Link to="/channels">
                {copy.pendingClaimsBannerAction}
              </Link>
            </Button>
          ) : claimTargetDeviceID ? (
            <Button size="sm" variant="outline" asChild>
              <Link to="/admin/remotes/$remoteID" params={{ remoteID: claimTargetDeviceID }}>
                {copy.pendingClaimsBannerAction}
              </Link>
            </Button>
          ) : null}
        </div>
      )}

      {removedReceipt && (
        <div role="status" className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-border bg-muted/50 px-4 py-3">
          <div className="grid gap-0.5 text-xs">
            <span className="text-sm font-medium text-foreground">
              {removedReceipt.archivedCount > 0
                ? formatMessage(copy.afterRemoveBannerWithArchive, {
                    name: removedReceipt.deviceName,
                    count: removedReceipt.archivedCount,
                  })
                : formatMessage(copy.afterRemoveBannerNoArchive, { name: removedReceipt.deviceName })}
            </span>
            {removedReceipt.archivedCount > 0 && (
              <span className="text-muted-foreground">{copy.afterRemoveBannerHint}</span>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {removedReceipt.archivedCount > 0 && (
              <Button size="sm" variant="outline" asChild>
                <Link to="/entities" search={{ view: "archived", archiveReason: "channel_removed" }}>
                  {copy.viewArchived}
                </Link>
              </Button>
            )}
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                setConnectInitialURL(removedReceipt.url);
                setConnectOpen(true);
              }}
            >
              {copy.reconnect}
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={copy.close}
              onClick={() => {
                writeLastRemovedReceipt(undefined);
                setRemovedReceipt(undefined);
              }}
            >
              <X aria-hidden className="size-3.5" />
            </Button>
          </div>
        </div>
      )}

      {rows.isError ? (
        <LoadError resource="remotes" error={rows.error} onRetry={() => void rows.refetch()} />
      ) : rows.isPending ? (
        <div className="grid gap-3">
          <Skeleton className="h-20 w-full" />
          <Skeleton className="h-28 w-full" />
        </div>
      ) : isEmpty ? (
        <section className="grid gap-5 rounded-card border bg-card px-6 py-10 text-center">
          <div className="mx-auto grid max-w-md gap-1.5">
            <div className="mx-auto mb-1 flex size-10 items-center justify-center rounded-full bg-muted text-muted-foreground">
              <Server aria-hidden className="size-5" />
            </div>
            <h2 className="text-base font-semibold text-foreground">{copy.emptyTitle}</h2>
            <p className="text-sm text-muted-foreground">{copy.emptyDesc}</p>
          </div>

          <div className="mx-auto grid w-full max-w-xl gap-3 sm:grid-cols-2">
            <button
              type="button"
              onClick={() => {
                setConnectInitialURL(undefined);
                setConnectOpen(true);
              }}
              className="grid gap-1 rounded-card border border-border bg-background p-4 text-left transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <span className="flex items-center gap-2 text-sm font-semibold text-foreground">
                <Link2 aria-hidden className="size-4" />
                {copy.connectDevice}
              </span>
              <span className="text-xs text-muted-foreground">{copy.emptyConnectDesc}</span>
            </button>

            <button
              type="button"
              onClick={() => setAllowOpen(true)}
              className="grid gap-1 rounded-card border border-border bg-background p-4 text-left transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <span className="flex items-center gap-2 text-sm font-semibold text-foreground">
                <KeyRound aria-hidden className="size-4" />
                {copy.allowDevice}
              </span>
              <span className="text-xs text-muted-foreground">{copy.emptyAllowDesc}</span>
            </button>
          </div>

          <p className="mx-auto max-w-md text-xs text-muted-foreground">{copy.emptyFootnote}</p>
        </section>
      ) : (
        <>
          {sharing && (
            <section className="flex flex-wrap items-center justify-between gap-4 rounded-card border bg-card px-4 py-3">
              <div className="flex flex-wrap items-center gap-6">
                <div className="grid gap-1">
                  <div className="flex items-center gap-2">
                    <h2 className="text-xs font-semibold text-muted-foreground">{copy.localAddressTitle}</h2>
                    <Badge tone={gwState === "ready" ? "success" : gwState === "missing_external_url" ? "warning" : "neutral"}>
                      {gwState === "ready"
                        ? sysCopy.gatewayReadyBadge
                        : gwState === "missing_external_url"
                          ? copy.addressMissingBadge
                          : gwState === "locked_local"
                            ? sysCopy.sharingLocked
                            : gwState === "disabled"
                              ? sysCopy.httpGatewayTurnedOff
                              : sysCopy.listenScopeLocal}
                    </Badge>
                  </div>
                  {gwState === "ready" && reachable[0] ? (
                    <div className="inline-flex items-center gap-1">
                      <code className="font-mono text-xs text-foreground break-all">{reachable[0]}</code>
                      <CopyButton value={reachable[0]} label={copy.copyAddress} className="size-6" />
                    </div>
                  ) : (
                    <span className="text-xs text-muted-foreground">
                      {gwState === "missing_external_url" ? copy.addressMissingHint : sysCopy.noLANAddress}
                    </span>
                  )}
                </div>

                <div className="grid gap-1">
                  <h2 className="text-xs font-semibold text-muted-foreground">{copy.localKeysTitle}</h2>
                  <p className="text-xs text-foreground">
                    {unusedDeviceKeys > 0
                      ? formatMessage(copy.localKeysUnused, { total: deviceKeys.length, unused: unusedDeviceKeys })
                      : formatMessage(copy.localKeysTotal, { total: deviceKeys.length })}
                  </p>
                </div>
              </div>

              <div className="flex items-center gap-2">
                <Button variant="outline" size="sm" asChild>
                  <Link to="/admin/network">{copy.gatewayLink}</Link>
                </Button>
                <Button variant="outline" size="sm" asChild>
                  <Link to="/admin/apikeys">{copy.apiKeysLink}</Link>
                </Button>
              </div>
            </section>
          )}

          <div className="divide-y divide-border-subtle rounded-card border bg-card">
            {directDevices.map((device) => {
              const name = remoteDisplayName(device);
              const host = remoteHost(device.url);
              const identityChanged = isRemoteIdentityChanged(device);
              const status = remoteVisualStatus(device);
              const paused = isRemotePaused(device);
              const previewLoading = replacePreview.isPending && replacePreview.variables?.id === device.id;

              return (
                <div key={device.id} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3.5 transition-colors hover:bg-hover/40">
                  <Link
                    to="/admin/remotes/$remoteID"
                    params={{ remoteID: device.id }}
                    className="grid min-w-0 flex-1 gap-1 outline-none focus-visible:underline"
                  >
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-semibold text-foreground">{name}</span>
                      {host && <span className="font-mono text-xs text-muted-foreground">{host}</span>}
                      {(device.unseenCount ?? 0) > 0 && (
                        <Badge tone="primary">{formatMessage(copy.unseenChannelsTag, { count: device.unseenCount! })}</Badge>
                      )}
                    </div>
                    <p className={identityChanged ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>
                      {deviceSummaryLine(device, copy, device.accessor ? keyByID.get(device.accessor) : undefined)}
                    </p>
                  </Link>

                  <div className="flex shrink-0 flex-wrap items-center gap-2">
                    <Badge tone={statusToneOf(status)}>{statusLabelOf(status, copy)}</Badge>
                    {identityChanged ? (
                      <Button
                        type="button"
                        size="sm"
                        disabled={previewLoading}
                        onClick={() => replacePreview.mutate(device)}
                      >
                        {previewLoading && <Spinner className="size-3.5" />}
                        {copy.confirmAndReplaceDevice}
                      </Button>
                    ) : status === "needs_attention" && device.url ? (
                      <Button type="button" size="sm" variant="outline" onClick={() => setUpdateKeyTarget(device)}>
                        {copy.updateKey}
                      </Button>
                    ) : null}
                    {paused && (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={reconnect.isPending}
                        onClick={() => reconnect.mutate(device)}
                      >
                        {copy.reconnect}
                      </Button>
                    )}
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={formatMessage(operationsControlsText.actionsFor, { name })}
                        >
                          <MoreHorizontal aria-hidden className="size-4" />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem asChild>
                          <Link to="/admin/remotes/$remoteID" params={{ remoteID: device.id }}>
                            {copy.openDetail}
                          </Link>
                        </DropdownMenuItem>
                        <DropdownMenuItem onSelect={() => setAliasTarget(device)}>{copy.setAlias}</DropdownMenuItem>
                        {device.url && (
                          <DropdownMenuItem onSelect={() => setUpdateKeyTarget(device)}>{copy.updateKey}</DropdownMenuItem>
                        )}
                        {paused ? (
                          <DropdownMenuItem onSelect={() => reconnect.mutate(device)}>{copy.reconnect}</DropdownMenuItem>
                        ) : (
                          <DropdownMenuItem onSelect={() => setDisconnectTarget(device)}>{copy.disconnect}</DropdownMenuItem>
                        )}
                        <DropdownMenuSeparator />
                        <DropdownMenuItem className="text-destructive" onSelect={() => setRemoveTarget(device)}>
                          {copy.removeDevice}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>
                </div>
              );
            })}
          </div>
        </>
      )}

      {connectOpen && (
        <ConnectDeviceDialog
          initialURL={connectInitialURL}
          open
          onOpenChange={setConnectOpen}
          onReplaced={(newDevice) => {
            if (newDevice.id) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: newDevice.id }, replace: true });
            }
          }}
        />
      )}
      {updateKeyTarget && (
        <ConnectDeviceDialog
          remote={updateKeyTarget}
          open
          onOpenChange={(open) => !open && setUpdateKeyTarget(undefined)}
          onReplaced={(newDevice) => {
            if (newDevice.id) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: newDevice.id }, replace: true });
            }
          }}
        />
      )}
      {replacePreviewTarget && (
        <ConnectDeviceDialog
          remote={replacePreviewTarget.remote}
          initialCandidate={replacePreviewTarget.candidate}
          open
          onOpenChange={(open) => !open && setReplacePreviewTarget(undefined)}
          onReplaced={(newDevice) => {
            if (newDevice.id) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: newDevice.id }, replace: true });
            }
          }}
        />
      )}
      {allowOpen && <APIKeyFormDialog entry="allow_device" open onOpenChange={setAllowOpen} />}
      {aliasTarget && (
        <RemoteAliasDialog
          remote={aliasTarget}
          open
          onOpenChange={(open) => !open && setAliasTarget(undefined)}
        />
      )}
      {disconnectTarget && (
        <DisconnectDialog
          remote={disconnectTarget}
          open
          onOpenChange={(open) => !open && setDisconnectTarget(undefined)}
        />
      )}
      {removeTarget && (
        <RemoveDeviceDialog
          remote={removeTarget}
          open
          onOpenChange={(open) => !open && setRemoveTarget(undefined)}
          onRemoved={(receipt) => setRemovedReceipt(receipt)}
        />
      )}
      {impactOpen && <ImpactMatrixDialog open onOpenChange={setImpactOpen} />}
    </div>
  );
}
