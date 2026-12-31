import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { AlertCircle, CheckCircle2, Clock, MoreHorizontal, RefreshCw } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { SegmentedControl } from "@/components/settings/api-key-dialogs";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, EmptyState, LoadError, Skeleton, Spinner, Timestamp } from "@/components/ui/display";
import { Input, NativeSelect, Switch } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/menu";
import { client, errorMessage, unwrap } from "@/lib/api";
import { channelKeys, invalidateDirectoryAndEntityCaches } from "@/lib/channels";
import {
  isAgentSessionChannelType,
  isRemoteConnected,
  remoteKeys,
  type RemoteChannelOffer,
  type RemoteDevice,
} from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { operationsControlsText } from "@/locales/operations-controls";

type OfferFilter = "all" | "enabled" | "disabled" | "offline" | "new" | "pending";

function offerDisplayName(offer: RemoteChannelOffer): string {
  return offer.displayName?.trim() || offer.name?.trim() || offer.channelID || "";
}

function channelTypeLabel(type: string, copy: ReturnType<typeof useRemotesCopy>): string {
  switch (type) {
    case "feishu":
      return copy.typeFeishu;
    case "dingtalk":
      return copy.typeDingtalk;
    case "slack":
      return copy.typeSlack;
    case "telegram":
      return copy.typeTelegram;
    case "claude-code":
    case "codex":
    case "pi":
    case "antigravity":
    case "agent-session":
      return copy.typeAgent;
    default:
      return type;
  }
}

function OfferDirectoryStatusLine({
  offer,
  deviceConnected,
  onResync,
  resyncPending,
}: {
  offer: RemoteChannelOffer;
  deviceConnected: boolean;
  onResync: (channelID: string) => void;
  resyncPending: boolean;
}) {
  const copy = useRemotesCopy();
  const state = offer.directoryState;
  const enabled = offer.enablementState === "enabled";
  if (!enabled) return null;

  if (isAgentSessionChannelType(offer.type) && (!state || state.status === "idle") && !state?.lastSyncedAt) {
    return <p className="text-xs text-muted-foreground">{copy.syncNoDirectory}</p>;
  }

  if (state?.status === "syncing") {
    const received = (state.receivedCount ?? 0).toLocaleString();
    const isResync = Boolean(state.lastSyncedAt);
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
          <Spinner className="size-3" />
          {formatMessage(isResync ? copy.syncResyncProgress : copy.syncInitialProgress, { count: received })}
        </span>
        <span>{isResync ? copy.syncResyncHint : copy.syncInitialHint}</span>
      </div>
    );
  }

  if (state?.status === "queued") {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        <span className="inline-flex items-center gap-1 font-medium text-foreground">
          <Clock aria-hidden className="size-3" />
          {copy.syncQueued}
        </span>
        <span>{copy.syncQueuedHint}</span>
      </div>
    );
  }

  if (state?.status === "error") {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <span className="inline-flex items-center gap-1 font-medium text-destructive">
          <AlertCircle aria-hidden className="size-3" />
          {copy.syncError}
        </span>
        {state.error && <span className="text-muted-foreground">{state.error}</span>}
        {state.lastSyncedAt && <span className="text-muted-foreground">{copy.syncErrorFallbackHint}</span>}
        {offer.channelID && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-6 px-2 text-xs"
            disabled={resyncPending}
            onClick={() => onResync(offer.channelID!)}
          >
            {copy.retrySyncAction}
          </Button>
        )}
      </div>
    );
  }

  const hasLiveFlag = typeof offer.liveOnline === "boolean";
  const effectiveOnline = offer.enablementState === "enabled" && hasLiveFlag
    ? Boolean(offer.liveOnline)
    : Boolean(offer.online && deviceConnected);
  if (!deviceConnected && !effectiveOnline) {
    return <p className="text-xs text-muted-foreground">{copy.syncDeviceDisconnected}</p>;
  }

  if (offer.ownerOffline && !effectiveOnline) {
    return (
      <p className="text-xs text-muted-foreground">
        {state?.lastSyncedAt ? copy.syncOwnerOffline : copy.syncWaitingOwner}
      </p>
    );
  }

  if (!effectiveOnline) {
    const initialDirPending = state?.status === "waiting_owner" && !state?.lastSyncedAt;
    return (
      <p className="text-xs text-muted-foreground">
        {initialDirPending
          ? offer.hasOwnerBackup
            ? copy.syncChannelOfflineInitialBackup
            : copy.syncChannelOfflineInitialNoBackup
          : offer.hasOwnerBackup
            ? copy.syncChannelOfflineBackup
            : copy.syncChannelOfflineNoBackup}
      </p>
    );
  }

  if (state?.status === "waiting_owner" && !state?.lastSyncedAt) {
    return <p className="text-xs text-muted-foreground">{copy.syncWaitingOwner}</p>;
  }

  if (state?.status === "synced" || state?.lastSyncedAt) {
    return (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
        <span className="inline-flex items-center gap-1 text-foreground">
          <CheckCircle2 aria-hidden className="size-3 text-success" />
          {copy.syncSynced}
          {state.lastSyncedAt && (
            <>
              <span>·</span>
              <Timestamp value={state.lastSyncedAt} />
            </>
          )}
        </span>
        <span>
          {formatMessage(copy.syncCounts, {
            contacts: (state.contactsCount ?? 0).toLocaleString(),
            groups: (state.groupsCount ?? 0).toLocaleString(),
            members: (state.membersCount ?? 0).toLocaleString(),
          })}
        </span>
        {offer.channelID && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-6 px-1.5 text-xs"
            disabled={resyncPending}
            onClick={() => onResync(offer.channelID!)}
          >
            <RefreshCw aria-hidden className="size-3" />
            {copy.resyncAction}
          </Button>
        )}
      </div>
    );
  }

  return null;
}

/** OfferedChannelsTab implements the 30-pick-2 channel selector, filters, bulk enable, undo bar, and full SyncStates display. */
export function OfferedChannelsTab({
  remote,
  offers,
  loading,
  error,
  onRetry,
}: {
  remote: RemoteDevice;
  offers: RemoteChannelOffer[];
  loading: boolean;
  error: unknown;
  onRetry: () => void;
}) {
  const copy = useRemotesCopy();
  const queryClient = useQueryClient();
  const [search, setSearch] = useState("");
  const [filter, setFilter] = useState<OfferFilter>("all");
  const [typeFilter, setTypeFilter] = useState("");
  const [undoItem, setUndoItem] = useState<{ channelID: string; name: string; multiPath: boolean } | undefined>();
  const [confirmAction, setConfirmAction] = useState<
    { kind: "disable_multipath" | "disable_purge" | "purge"; channelID: string; name: string; peers?: string[] } | undefined
  >();

  const invalidateAfterChange = () => {
    void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remote.id) });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
    void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
    invalidateDirectoryAndEntityCaches(queryClient);
  };

  const patchChannels = useMutation({
    mutationFn: (body: {
      updates?: { channelID: string; state: "undecided" | "enabled" | "disabled"; purgeCache?: boolean }[];
      markAllSeen?: boolean;
      newChannelPolicy?: "ask" | "enable";
    }) =>
      unwrap(
        client.PATCH("/api/v1/remotes/{ref}/channels", {
          params: { path: { ref: remote.id } },
          body,
        }),
      ),
    onSuccess: invalidateAfterChange,
    onError: (err) => toast.error(errorMessage(err)),
  });

  const triggerSync = useMutation({
    mutationFn: (channelID: string) =>
      unwrap(
        client.POST("/api/v1/channels/{channelID}/directory/sync", {
          params: { path: { channelID } },
        }),
      ),
    onSuccess: () => {
      toast.success(copy.resyncTriggeredToast);
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remote.id) });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const purgeDisabledCache = useMutation({
    mutationFn: (channelID: string) =>
      unwrap(
        client.DELETE("/api/v1/channels/{channelID}/directory/cache", {
          params: { path: { channelID } },
        }),
      ),
    onSuccess: () => {
      toast.success(copy.cachePurgedToast);
      invalidateAfterChange();
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const deviceConnected = isRemoteConnected(remote);

  const isOfferEffectivelyOffline = (offer: RemoteChannelOffer): boolean => {
    if (offer.enablementState === "enabled" && typeof offer.liveOnline === "boolean") {
      return !offer.liveOnline;
    }
    return !deviceConnected || !offer.online || Boolean(offer.ownerOffline);
  };

  const isOfferNew = (offer: RemoteChannelOffer) =>
    !offer.seen && (!offer.enablementState || offer.enablementState === "undecided");

  const counts = useMemo(() => {
    let enabled = 0;
    let disabled = 0;
    let offline = 0;
    let unseen = 0;
    let pending = 0;
    for (const offer of offers) {
      if (offer.enablementState === "enabled") enabled += 1;
      else disabled += 1;
      if (isOfferEffectivelyOffline(offer)) offline += 1;
      if (isOfferNew(offer)) unseen += 1;
      if (offer.pendingClaim) pending += 1;
    }
    return { total: offers.length, enabled, disabled, offline, unseen, pending };
  }, [offers, deviceConnected]);

  const availableTypes = useMemo(() => {
    const set = new Set<string>();
    for (const offer of offers) {
      if (offer.type) set.add(offer.type);
    }
    return [...set].sort();
  }, [offers]);

  const filtered = useMemo(() => {
    const needle = search.trim().toLowerCase();
    return offers.filter((offer) => {
      if (filter === "enabled" && offer.enablementState !== "enabled") return false;
      if (filter === "disabled" && offer.enablementState === "enabled") return false;
      if (filter === "offline" && !isOfferEffectivelyOffline(offer)) return false;
      if (filter === "new" && !isOfferNew(offer)) return false;
      if (filter === "pending" && !offer.pendingClaim) return false;
      if (typeFilter && offer.type !== typeFilter) return false;
      if (!needle) return true;
      const haystack = [
        offer.displayName,
        offer.name,
        offer.channelID,
        offer.originMorningName,
        offer.type,
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return haystack.includes(needle);
    });
  }, [offers, filter, typeFilter, search, deviceConnected]);

  const enableableFiltered = filtered.filter((offer) => offer.enablementState !== "enabled" && !offer.pendingClaim && offer.channelID);
  const policyValue: "ask" | "enable" = remote.newChannelPolicy === "enable" ? "enable" : "ask";

  if (error) {
    return <LoadError resource="channels" error={error} onRetry={onRetry} />;
  }
  if (loading) {
    return <Skeleton className="h-44 w-full" />;
  }

  return (
    <div className="grid gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-border-subtle bg-card px-4 py-3">
        <span className="text-sm font-medium text-foreground">{copy.newChannelPolicyLabel}</span>
        <SegmentedControl
          ariaLabel={copy.newChannelPolicyLabel}
          size="sm"
          value={policyValue}
          disabled={patchChannels.isPending}
          onChange={(next) => {
            if (next !== policyValue) {
              patchChannels.mutate({ newChannelPolicy: next });
            }
          }}
          options={[
            { value: "ask", label: copy.policyAskShort },
            { value: "enable", label: copy.policyEnableShort },
          ]}
        />
      </div>

      {undoItem && (
        <div role="status" className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-border bg-muted/60 px-3.5 py-2 text-xs">
          <span className="text-foreground">
            {formatMessage(undoItem.multiPath ? copy.undoDisabledMultiPath : copy.undoDisabledBanner, { name: undoItem.name })}
          </span>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 text-xs"
            disabled={patchChannels.isPending}
            onClick={() => {
              const target = undoItem;
              patchChannels.mutate(
                { updates: [{ channelID: target.channelID, state: "enabled" }] },
                { onSuccess: () => setUndoItem(undefined) },
              );
            }}
          >
            {copy.undoAction}
          </Button>
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <Input
          type="search"
          aria-label={copy.searchChannelsPlaceholder}
          placeholder={copy.searchChannelsPlaceholder}
          value={search}
          onChange={(event) => setSearch(event.target.value)}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          autoComplete="off"
          className="w-56 flex-1 sm:max-w-xs"
        />

        <div role="radiogroup" aria-label={copy.tabOffered} className="inline-flex flex-wrap items-center gap-1 rounded-control bg-seg-track p-0.5">
          {(
            [
              ["all", formatMessage(copy.filterAll, { count: counts.total })],
              ["enabled", formatMessage(copy.filterEnabled, { count: counts.enabled })],
              ["disabled", formatMessage(copy.filterDisabled, { count: counts.disabled })],
              ...(counts.offline > 0 ? [["offline", formatMessage(copy.filterOffline, { count: counts.offline })] as const] : []),
              ...(counts.unseen > 0 ? [["new", formatMessage(copy.filterNew, { count: counts.unseen })] as const] : []),
              ...(counts.pending > 0 ? [["pending", formatMessage(copy.filterPending, { count: counts.pending })] as const] : []),
            ] as const
          ).map(([value, label]) => {
            const active = filter === value;
            return (
              <button
                key={value}
                type="button"
                role="radio"
                aria-checked={active}
                onClick={() => setFilter(value)}
                className={cn(
                  "rounded-[4px] px-2.5 py-1 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  active ? "bg-card font-medium text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
                )}
              >
                {label}
              </button>
            );
          })}
        </div>

        {availableTypes.length > 1 && (
          <NativeSelect
            aria-label={copy.typeAll}
            value={typeFilter}
            onChange={(event) => setTypeFilter(event.target.value)}
            className="w-32"
          >
            <option value="">{copy.typeAll}</option>
            {availableTypes.map((type) => (
              <option key={type} value={type}>{channelTypeLabel(type, copy)}</option>
            ))}
          </NativeSelect>
        )}

        <div className="ml-auto flex flex-wrap items-center gap-2">
          {counts.unseen > 0 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={patchChannels.isPending}
              onClick={() => patchChannels.mutate({ markAllSeen: true })}
            >
              {copy.markAllSeen}
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={patchChannels.isPending || enableableFiltered.length === 0}
            onClick={() =>
              patchChannels.mutate({
                updates: enableableFiltered.map((offer) => ({ channelID: offer.channelID!, state: "enabled" })),
                markAllSeen: true,
              })
            }
          >
            {formatMessage(copy.enableAllFiltered, { count: enableableFiltered.length })}
          </Button>
        </div>
      </div>

      {filtered.length === 0 ? (
        <EmptyState
          title={copy.noMatchingChannels}
          action={
            (search || filter !== "all" || typeFilter) ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => {
                  setSearch("");
                  setFilter("all");
                  setTypeFilter("");
                }}
              >
                {copy.clearFilters}
              </Button>
            ) : undefined
          }
        />
      ) : (
        <div className="divide-y divide-border-subtle rounded-card border bg-card">
          {filtered.map((offer) => {
            const channelID = offer.channelID ?? "";
            const name = offerDisplayName(offer);
            const isEnabled = offer.enablementState === "enabled";
            const isDisabled = offer.enablementState === "disabled";
            const multiPeers = (offer.otherPeers ?? [])
              .map((peer) => peer.name || peer.id)
              .filter((peer): peer is string => Boolean(peer));
            const showOrigin = offer.originMorningID && offer.originMorningID !== remote.id;

            return (
              <div key={channelID} className="flex items-start justify-between gap-3 px-4 py-3">
                <div className="flex min-w-0 flex-1 items-start gap-3">
                  <ChannelIcon type={offer.type || ""} icon={offer.icon} size={20} tone="tinted" className="mt-0.5 shrink-0" />
                  <div className="grid min-w-0 flex-1 gap-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="truncate text-sm font-medium text-foreground">{name}</span>
                      {isOfferNew(offer) && <Badge tone="primary">{copy.badgeNew}</Badge>}
                      <Badge tone="neutral">
                        {offer.permission === "read_write" ? copy.badgeReadWrite : copy.badgeReadOnly}
                      </Badge>
                      {isOfferEffectivelyOffline(offer) && (
                        <Badge tone="neutral">{copy.badgeOffline}</Badge>
                      )}
                      {offer.pendingClaim && (
                        <Badge tone="warning">{copy.badgePendingClaim}</Badge>
                      )}
                      {multiPeers.length > 0 && (
                        <Badge tone="outline">
                          {formatMessage(copy.badgeMultiPath, { peers: multiPeers.join("、") })}
                        </Badge>
                      )}
                    </div>
                    <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
                      <code className="font-mono">{channelID}</code>
                      {showOrigin && (
                        <span>{formatMessage(copy.fromOrigin, { origin: offer.originMorningName || offer.originMorningID || "" })}</span>
                      )}
                    </div>
                    <OfferDirectoryStatusLine
                      offer={offer}
                      deviceConnected={deviceConnected}
                      resyncPending={triggerSync.isPending}
                      onResync={(id) => triggerSync.mutate(id)}
                    />
                  </div>
                </div>

                <div className="flex shrink-0 items-center gap-2">
                  <Switch
                    aria-label={formatMessage(copy.enableSwitchAria, { name })}
                    checked={isEnabled}
                    disabled={patchChannels.isPending || Boolean(offer.pendingClaim)}
                    onCheckedChange={(checked) => {
                      if (!channelID) return;
                      if (!checked && multiPeers.length > 0) {
                        setConfirmAction({ kind: "disable_multipath", channelID, name, peers: multiPeers });
                        return;
                      }
                      patchChannels.mutate(
                        { updates: [{ channelID, state: checked ? "enabled" : "disabled" }] },
                        {
                          onSuccess: () => {
                            if (!checked) {
                              setUndoItem({ channelID, name, multiPath: false });
                            } else {
                              setUndoItem(undefined);
                            }
                          },
                        },
                      );
                    }}
                  />

                  {(isEnabled || isDisabled) && (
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
                        {isEnabled && (
                          <>
                            <DropdownMenuItem asChild>
                              <Link to="/channels/$channelID/info" params={{ channelID }}>
                                {copy.channelInfoLink}
                              </Link>
                            </DropdownMenuItem>
                            <DropdownMenuItem onSelect={() => triggerSync.mutate(channelID)}>
                              {copy.resyncAction}
                            </DropdownMenuItem>
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              destructive
                              onSelect={() => setConfirmAction({ kind: "disable_purge", channelID, name, peers: multiPeers })}
                            >
                              {copy.disableAndPurge}
                            </DropdownMenuItem>
                          </>
                        )}
                        {isDisabled && (
                          <DropdownMenuItem
                            destructive
                            onSelect={() => setConfirmAction({ kind: "purge", channelID, name })}
                          >
                            {copy.purgeCache}
                          </DropdownMenuItem>
                        )}
                      </DropdownMenuContent>
                    </DropdownMenu>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}

      <ConfirmDialog
        open={Boolean(confirmAction)}
        onOpenChange={(open) => !open && setConfirmAction(undefined)}
        title={
          confirmAction?.kind === "disable_multipath"
            ? formatMessage(copy.disableMultiPathTitle, { name: confirmAction.name })
            : confirmAction?.kind === "disable_purge"
              ? formatMessage(copy.disableAndPurgeTitle, { name: confirmAction.name })
              : formatMessage(copy.purgeCacheTitle, { name: confirmAction?.name ?? "" })
        }
        description={
          confirmAction?.kind === "disable_multipath"
            ? formatMessage(copy.disableMultiPathDesc, { peers: (confirmAction.peers ?? []).join("、") })
            : confirmAction?.kind === "disable_purge"
              ? (confirmAction.peers?.length ?? 0) > 0
                ? formatMessage(copy.disableAndPurgeMultiPathDesc, { peers: confirmAction.peers!.join("、") })
                : copy.disableAndPurgeDesc
              : copy.purgeCacheDesc
        }
        confirmLabel={
          confirmAction?.kind === "disable_multipath"
            ? copy.disableMultiPathConfirm
            : confirmAction?.kind === "disable_purge"
              ? copy.disableAndPurgeConfirm
              : copy.purgeCacheConfirm
        }
        destructive={confirmAction?.kind !== "disable_multipath"}
        onConfirm={async () => {
          if (!confirmAction) return;
          if (confirmAction.kind === "disable_multipath") {
            await patchChannels.mutateAsync({
              updates: [{ channelID: confirmAction.channelID, state: "disabled" }],
            });
            setUndoItem({ channelID: confirmAction.channelID, name: confirmAction.name, multiPath: true });
          } else if (confirmAction.kind === "disable_purge") {
            await patchChannels.mutateAsync({
              updates: [{ channelID: confirmAction.channelID, state: "disabled", purgeCache: true }],
            });
            setUndoItem(undefined);
          } else {
            await purgeDisabledCache.mutateAsync(confirmAction.channelID);
          }
        }}
      />
    </div>
  );
}
