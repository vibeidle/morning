import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { CheckCircle2, KeyRound, Link2, MoreHorizontal, PlugZap, Trash2 } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { PageHeader } from "@/components/layout/page";
import { ConnectDeviceDialog, RemoteAliasDialog, useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { DisconnectDialog } from "@/components/remotes/disconnect-dialog";
import { OfferedChannelsTab } from "@/components/remotes/offered-channels-tab";
import { OwnershipClaimsPanel } from "@/components/remotes/ownership-claims-panel";
import { RemoveDeviceDialog } from "@/components/remotes/remove-device-dialog";
import { SharedChannelsTab } from "@/components/remotes/shared-channels-tab";
import { APIKeyFormDialog } from "@/components/settings/api-key-dialogs";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton, Spinner, type Tone } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/menu";
import { adminKeys } from "@/lib/admin-queries";
import { client, errorMessage, isPlainObject, unwrap, type APIKey } from "@/lib/api";
import { channelKeys, useChannels } from "@/lib/channels";
import { useEvents } from "@/lib/events";
import {
  channelClaimsQuery,
  isRemoteConnected,
  isRemoteGuarded,
  isRemoteIdentityChanged,
  isRemotePaused,
  markRemoteReplaced,
  previewRemoteReplace,
  remoteChannelsQuery,
  remoteDetailQuery,
  remoteDisplayName,
  remoteHost,
  remoteKeys,
  remoteVisualStatus,
  sharedToPeerSummary,
  useRemoteGuard,
  type IdentityChangeCandidate,
  type RemoteDevice,
  type RemoteVisualStatus,
} from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";

export type RemoteDetailTab = "offered" | "shared";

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

/** RemoteDetailPanel renders the dedicated detail view for a direct remote device, including claims, share requests, offered channels, and sharing controls. */
export function RemoteDetailPanel({
  remoteID,
  initialTab = "offered",
}: {
  remoteID: string;
  initialTab?: RemoteDetailTab;
}) {
  const copy = useRemotesCopy();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [tab, setTab] = useState<RemoteDetailTab>(initialTab);
  const [disconnectOpen, setDisconnectOpen] = useState(false);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [updateKeyOpen, setUpdateKeyOpen] = useState(false);
  const [replacePreviewCandidate, setReplacePreviewCandidate] = useState<IdentityChangeCandidate | undefined>();
  const [aliasOpen, setAliasOpen] = useState(false);
  const [justAllowedShares, setJustAllowedShares] = useState(false);
  const [editingShareKey, setEditingShareKey] = useState(false);
  const [creatingDedicatedKey, setCreatingDedicatedKey] = useState(false);
  const [removed, setRemoved] = useState(false);
  const removedRef = useRef(false);
  const [removing, setRemoving] = useState(false);
  const removingRef = useRef(false);
  const [replaced, setReplaced] = useState(false);
  const replacedRef = useRef(false);
  const [replacing, setReplacing] = useState(false);
  const replacingRef = useRef(false);
  const remoteGuard = useRemoteGuard(remoteID);

  useEffect(() => {
    removedRef.current = false;
    setRemoved(false);
    removingRef.current = false;
    setRemoving(false);
    replacedRef.current = false;
    setReplaced(false);
    replacingRef.current = false;
    setReplacing(false);
    setReplacePreviewCandidate(undefined);
  }, [remoteID]);

  useEffect(() => {
    if (!removed && !replaced && remoteGuard !== "replaced") return;
    if (replacingRef.current) return;
    queryClient.removeQueries({ queryKey: remoteKeys.detail(remoteID), type: "inactive" });
    queryClient.removeQueries({ queryKey: remoteKeys.channels(remoteID), type: "inactive" });
    queryClient.removeQueries({ queryKey: remoteKeys.removalPreview(remoteID), type: "inactive" });
  }, [queryClient, remoteID, removed, replaced, remoteGuard]);

  const inactive = removed || removing || replaced || replacing || remoteGuard !== null;
  const detail = useQuery({
    ...remoteDetailQuery(remoteID),
    enabled: !inactive,
    refetchInterval: (q) => {
      if (removedRef.current || removingRef.current || replacedRef.current || replacingRef.current || isRemoteGuarded(queryClient, remoteID)) {
        return false;
      }
      const data = q.state.data;
      return data?.url && data.enabled && !data.outboundConnected && !data.outboundPaused ? 5000 : false;
    },
  });
  const offersQuery = useQuery({
    ...remoteChannelsQuery(remoteID),
    enabled: !inactive,
  });
  const claimsQuery = useQuery(channelClaimsQuery("pending"));
  const channelsQuery = useChannels();
  const accessorID = detail.data?.accessor ?? "";
  const inboundKeyQuery = useQuery({
    queryKey: ["admin", "apikey", accessorID],
    queryFn: () =>
      unwrap<APIKey>(
        client.GET("/api/v1/apikeys/{apiKeyID}", {
          params: { path: { apiKeyID: accessorID } },
        }),
      ),
    enabled: !inactive && Boolean(accessorID),
    retry: false,
  });

  const refreshLive = useCallback(() => {
    if (removedRef.current || removingRef.current || replacedRef.current || replacingRef.current || isRemoteGuarded(queryClient, remoteID)) {
      return;
    }
    void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remoteID) });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remoteID) });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
    if (accessorID) {
      void queryClient.invalidateQueries({ queryKey: ["admin", "apikey", accessorID] });
    }
  }, [accessorID, queryClient, remoteID]);

  useEvents(
    (event) => {
      if (
        event.type === "remote.updated"
        && isPlainObject(event.data)
        && event.data.reason === "identity_replaced"
        && event.data.previousRemoteID === remoteID
      ) {
        const nextRemoteID = typeof event.data.remoteID === "string" ? event.data.remoteID : "";
        replacedRef.current = true;
        void queryClient.cancelQueries({ queryKey: remoteKeys.detail(remoteID) });
        void queryClient.cancelQueries({ queryKey: remoteKeys.channels(remoteID) });
        void queryClient.cancelQueries({ queryKey: remoteKeys.removalPreview(remoteID) });
        if (!replacingRef.current) {
          markRemoteReplaced(queryClient, remoteID);
          setReplaced(true);
          void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
          void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
          void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
          void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
          if (nextRemoteID && nextRemoteID !== remoteID) {
            void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: nextRemoteID }, replace: true });
          } else {
            void navigate({ to: "/admin/remotes", replace: true });
          }
        }
        return;
      }
      const isRemovedEvent =
        event.type === "remote.updated"
        && isPlainObject(event.data)
        && event.data.reason === "removed"
        && (event.data.remoteID === remoteID || event.source === `/remotes/${remoteID}`);
      if (isRemovedEvent) {
        removedRef.current = true;
        void queryClient.cancelQueries({ queryKey: remoteKeys.detail(remoteID) });
        void queryClient.cancelQueries({ queryKey: remoteKeys.channels(remoteID) });
        void queryClient.cancelQueries({ queryKey: remoteKeys.removalPreview(remoteID) });
        if (!removeOpen && !removingRef.current) {
          setRemoved(true);
          void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
          void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
          void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
          void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
          void navigate({ to: "/admin/remotes", replace: true });
        }
        return;
      }
      if (removedRef.current || removingRef.current || replacedRef.current || replacingRef.current || isRemoteGuarded(queryClient, remoteID)) {
        return;
      }
      if (
        event.type === "remote.updated"
        || event.type === "channel.directory.updated"
        || event.type === "channel.status"
        || event.type === "channel.updated"
      ) {
        refreshLive();
      }
    },
    refreshLive,
  );

  const replacePreview = useMutation({
    mutationFn: () => previewRemoteReplace(remoteID),
    onSuccess: (candidate) => {
      setReplacePreviewCandidate(candidate);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const reconnect = useMutation({
    mutationFn: () =>
      unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes/{ref}/connect", {
          params: { path: { ref: remoteID } },
          body: { direction: "both" },
        }),
      ),
    onSuccess: (updated) => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remoteID) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remoteID) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      toast.success(formatMessage(copy.reconnectedToast, { name: remoteDisplayName(updated) }));
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const allowShares = useMutation({
    mutationFn: (allow: boolean) =>
      unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes/{ref}/allow-shares", {
          params: { path: { ref: remoteID } },
          body: { allow },
        }),
      ),
    onSuccess: (_data, allow) => {
      if (allow) setJustAllowedShares(true);
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remoteID) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remoteID) });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  if (removed || replaced) {
    return null;
  }

  if (detail.isPending) {
    return (
      <>
        <PageHeader title={copy.title} back={{ link: { to: "/admin/remotes" } }} />
        <div className="grid gap-4">
          <Skeleton className="h-24 w-full" />
          <Skeleton className="h-48 w-full" />
        </div>
      </>
    );
  }

  if (detail.error || !detail.data) {
    return (
      <>
        <PageHeader title={copy.title} back={{ link: { to: "/admin/remotes" } }} />
        <LoadError resource="remotes" error={detail.error} onRetry={() => void detail.refetch()} />
      </>
    );
  }

  const remote = detail.data;
  const displayName = remoteDisplayName(remote);
  const identityChanged = isRemoteIdentityChanged(remote);
  const status = remoteVisualStatus(remote);
  const connected = isRemoteConnected(remote);
  const paused = isRemotePaused(remote);
  const offers = offersQuery.data?.items ?? [];
  const relatedClaims = (claimsQuery.data?.items ?? []).filter(
    (claim) =>
      claim.incomingPeerDeviceID === remote.id
      || claim.incomingMorningID === remote.id
      || claim.currentMorningID === remote.id,
  );
  const pendingShare = remote.pendingShareRequest;
  const sharedSummary = sharedToPeerSummary(remote, inboundKeyQuery.data);
  const sharedCount = sharedSummary.allChannels
    ? (channelsQuery.data?.length ?? sharedSummary.count)
    : sharedSummary.count;
  const keyMode = remote.keyMode || (remote.accessor ? "dedicated" : "none");
  const canAllowShareInPlace = keyMode === "dedicated";
  const sharedKeyDeviceNames = (remote.keySharedDevices ?? []).map((dev) => dev.name || dev.id).join("、");

  const metaParts: string[] = [];
  if (remote.url) metaParts.push(remoteHost(remote.url));
  else metaParts.push(copy.detailInboundHint);
  if (remote.alias && remote.name && remote.alias !== remote.name) {
    metaParts.push(formatMessage(copy.detailPeerName, { name: remote.name }));
  }
  const inboundKeyName = inboundKeyQuery.data?.name?.trim() || "";
  if (inboundKeyName) {
    metaParts.push(formatMessage(copy.detailCredentialHint, { name: inboundKeyName }));
  }

  return (
    <>
      <PageHeader title={displayName} back={{ link: { to: "/admin/remotes" } }} />

      <div className="grid gap-5">
        <section className="flex flex-wrap items-start justify-between gap-4 rounded-card border bg-card px-4 py-3.5">
          <div className="grid min-w-0 gap-1">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="text-base font-semibold text-foreground">{displayName}</h2>
              <Badge tone={statusToneOf(status)}>{statusLabelOf(status, copy)}</Badge>
            </div>
            <p className="text-xs text-muted-foreground break-all">{metaParts.join(" · ")}</p>
            {identityChanged ? (
              <div className="flex flex-wrap items-center gap-2">
                <p role="alert" className="text-xs text-destructive">{copy.identityChangedErrorSummary}</p>
              </div>
            ) : remote.lastError && !connected ? (
              <div className="flex flex-wrap items-center gap-2">
                <p role="alert" className="text-xs text-destructive">{remote.lastError}</p>
                {remote.url && status !== "needs_attention" && (
                  <Button type="button" size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={() => setUpdateKeyOpen(true)}>
                    <KeyRound aria-hidden className="size-3" />
                    {copy.updateKey}
                  </Button>
                )}
              </div>
            ) : null}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {identityChanged ? (
              <Button
                type="button"
                size="sm"
                disabled={replacePreview.isPending}
                onClick={() => replacePreview.mutate()}
              >
                {replacePreview.isPending && <Spinner className="size-3.5" />}
                {copy.confirmAndReplaceDevice}
              </Button>
            ) : remote.url && status === "needs_attention" ? (
              <Button type="button" size="sm" onClick={() => setUpdateKeyOpen(true)}>
                <KeyRound aria-hidden className="size-3.5" />
                {copy.updateKey}
              </Button>
            ) : null}
            {paused ? (
              <Button type="button" size="sm" variant="outline" disabled={reconnect.isPending} onClick={() => reconnect.mutate()}>
                <PlugZap aria-hidden className="size-3.5" />
                {copy.reconnect}
              </Button>
            ) : (
              <Button type="button" size="sm" variant="outline" onClick={() => setDisconnectOpen(true)}>
                <Link2 aria-hidden className="size-3.5" />
                {copy.disconnect}
              </Button>
            )}
            <Button type="button" size="sm" variant="outline" onClick={() => setRemoveOpen(true)}>
              <Trash2 aria-hidden className="size-3.5" />
              {copy.removeDevice}
            </Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button type="button" variant="ghost" size="icon-sm" aria-label={displayName}>
                  <MoreHorizontal aria-hidden className="size-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => setAliasOpen(true)}>{copy.setAlias}</DropdownMenuItem>
                {remote.url && (
                  <DropdownMenuItem onSelect={() => setUpdateKeyOpen(true)}>{copy.updateKey}</DropdownMenuItem>
                )}
                <DropdownMenuSeparator />
                <DropdownMenuItem className="text-destructive" onSelect={() => setRemoveOpen(true)}>
                  {copy.removeDevice}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </section>

        {pendingShare && (pendingShare.count ?? 0) > 0 && (
          <section className="grid gap-3 rounded-card border border-warning/35 bg-warning-soft/45 p-4">
            <div className="grid gap-1">
              <h3 className="text-sm font-semibold text-foreground">
                {formatMessage(copy.shareRequestTitle, { device: displayName, count: pendingShare.count ?? 0 })}
              </h3>
              <p className="text-xs text-muted-foreground">
                {canAllowShareInPlace
                  ? copy.shareRequestDesc
                  : keyMode === "shared"
                    ? formatMessage(copy.shareRequestSharedKeyDesc, { devices: sharedKeyDeviceNames })
                    : copy.shareRequestSpecialKeyDesc}
              </p>
            </div>
            {(pendingShare.channels?.length ?? 0) > 0 && (
              <div className="grid gap-1.5 rounded-control border border-border-subtle bg-card/80 px-3 py-2 text-xs">
                {pendingShare.channels!.map((ch) => (
                  <div key={ch.channelID} className="flex flex-wrap items-center justify-between gap-2">
                    <span className="flex items-center gap-2">
                      <span className="font-medium text-foreground">{ch.displayName || ch.name}</span>
                      <code className="font-mono text-muted-foreground">{ch.channelID}</code>
                    </span>
                    <Badge tone="neutral">
                      {ch.permission === "read_write" ? copy.badgeReadWrite : copy.badgeReadOnly}
                    </Badge>
                  </div>
                ))}
              </div>
            )}
            <div className="flex flex-wrap items-center justify-end gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={allowShares.isPending}
                onClick={() => allowShares.mutate(false)}
              >
                {copy.shareRequestIgnore}
              </Button>
              {canAllowShareInPlace ? (
                <Button
                  type="button"
                  size="sm"
                  disabled={allowShares.isPending}
                  onClick={() => allowShares.mutate(true)}
                >
                  {copy.shareRequestAllow}
                </Button>
              ) : (
                <>
                  {keyMode === "shared" && inboundKeyQuery.data && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => setEditingShareKey(true)}
                    >
                      {copy.shareRequestEditKey}
                    </Button>
                  )}
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => setCreatingDedicatedKey(true)}
                  >
                    {copy.shareRequestSwitchDedicated}
                  </Button>
                </>
              )}
            </div>
          </section>
        )}

        {justAllowedShares && (!pendingShare || (pendingShare.count ?? 0) === 0) && (
          <div role="status" className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-success/35 bg-success-soft/50 px-4 py-3">
            <div className="flex items-start gap-2 text-xs">
              <CheckCircle2 aria-hidden className="mt-0.5 size-4 shrink-0 text-success" />
              <div className="grid gap-0.5">
                <span className="font-medium text-foreground">
                  {formatMessage(copy.shareRequestAllowedTitle, { device: displayName })}
                </span>
                <span className="text-muted-foreground">{copy.shareRequestAllowedDesc}</span>
              </div>
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => {
                setJustAllowedShares(false);
                setTab("offered");
              }}
            >
              {copy.shareRequestGoEnable}
            </Button>
          </div>
        )}

        <OwnershipClaimsPanel
          claims={relatedClaims}
          remoteID={remote.id}
          claimsFetching={claimsQuery.isFetching}
          claimsError={claimsQuery.error}
          onRetryClaims={() => void claimsQuery.refetch()}
        />

        <div className="grid gap-4">
          <div role="tablist" aria-label={displayName} className="flex items-center gap-1 border-b border-border-subtle">
            {(
              [
                ["offered", copy.tabOffered, offers.length || remote.offeredCount || 0],
                ["shared", copy.tabShared, sharedCount],
              ] as const
            ).map(([key, label, count]) => {
              const active = tab === key;
              return (
                <button
                  key={key}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => setTab(key)}
                  className={cn(
                    "inline-flex items-center gap-1.5 border-b-2 px-3 py-2 text-sm whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    active
                      ? "border-primary font-medium text-foreground"
                      : "border-transparent text-muted-foreground hover:text-foreground",
                  )}
                >
                  <span>{label}</span>
                  <span className="rounded-full bg-muted px-1.5 py-0.5 text-xs text-muted-foreground tabular">{count}</span>
                </button>
              );
            })}
          </div>

          {tab === "offered" ? (
            <OfferedChannelsTab
              remote={remote}
              offers={offers}
              loading={offersQuery.isPending}
              error={offersQuery.error}
              onRetry={() => void offersQuery.refetch()}
            />
          ) : (
            <SharedChannelsTab remote={remote} />
          )}
        </div>
      </div>

      {disconnectOpen && (
        <DisconnectDialog
          remote={remote}
          enabledOffers={offers}
          open
          onOpenChange={setDisconnectOpen}
        />
      )}
      {removeOpen && (
        <RemoveDeviceDialog
          remote={remote}
          open
          onOpenChange={setRemoveOpen}
          onRemovingChange={(next) => {
            removingRef.current = next;
            setRemoving(next);
          }}
          onRemoved={() => {
            removedRef.current = true;
            setRemoved(true);
            void navigate({ to: "/admin/remotes", replace: true });
          }}
        />
      )}
      {updateKeyOpen && (
        <ConnectDeviceDialog
          remote={remote}
          open
          onOpenChange={setUpdateKeyOpen}
          onReplacingChange={(next) => {
            replacingRef.current = next;
            setReplacing(next);
          }}
          onReplaced={(updated) => {
            replacedRef.current = true;
            setReplaced(true);
            if (updated.id && updated.id !== remoteID) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: updated.id }, replace: true });
            } else {
              void navigate({ to: "/admin/remotes", replace: true });
            }
          }}
          onConnected={(updated) => {
            if (updated.id && updated.id !== remoteID) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: updated.id }, replace: true });
            }
          }}
        />
      )}
      {replacePreviewCandidate && (
        <ConnectDeviceDialog
          remote={remote}
          initialCandidate={replacePreviewCandidate}
          open
          onOpenChange={(open) => {
            if (!open) setReplacePreviewCandidate(undefined);
          }}
          onReplacingChange={(next) => {
            replacingRef.current = next;
            setReplacing(next);
          }}
          onReplaced={(updated) => {
            replacedRef.current = true;
            setReplaced(true);
            if (updated.id && updated.id !== remoteID) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: updated.id }, replace: true });
            } else {
              void navigate({ to: "/admin/remotes", replace: true });
            }
          }}
          onConnected={(updated) => {
            if (updated.id && updated.id !== remoteID) {
              void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: updated.id }, replace: true });
            }
          }}
        />
      )}
      {aliasOpen && (
        <RemoteAliasDialog
          remote={remote}
          open
          onOpenChange={setAliasOpen}
        />
      )}
      {editingShareKey && inboundKeyQuery.data && (
        <APIKeyFormDialog
          entry="apikeys"
          apiKey={inboundKeyQuery.data}
          open
          onOpenChange={(open) => {
            setEditingShareKey(open);
            if (!open) {
              void queryClient.invalidateQueries({ queryKey: ["admin", "apikey", accessorID] });
              void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
              void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remoteID) });
              void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
            }
          }}
        />
      )}
      {creatingDedicatedKey && (
        <APIKeyFormDialog entry="allow_device" open onOpenChange={setCreatingDedicatedKey} />
      )}
    </>
  );
}
