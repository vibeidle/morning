import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, ChevronDown, ChevronRight, ShieldCheck } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, ErrorState, LoadError, Skeleton } from "@/components/ui/display";
import { Checkbox } from "@/components/ui/form";
import { adminKeys } from "@/lib/admin-queries";
import { ApiError, client, unwrap } from "@/lib/api";
import { channelKeys, invalidateDirectoryAndEntityCaches } from "@/lib/channels";
import {
  remoteDisplayName,
  remoteKeys,
  remoteRemovalPreviewQuery,
  writeLastRemovedReceipt,
  type LastRemovedReceipt,
  type RemoteDevice,
} from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";

/** RemoveDeviceDialog renders the one-step removal preview, standard vs deep cleanup choice, multi-path protection, API key toggle, and 409 refresh. */
export function RemoveDeviceDialog({
  remote,
  open,
  onOpenChange,
  onRemoved,
  onRemovingChange,
}: {
  remote: RemoteDevice;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onRemoved?: (receipt: LastRemovedReceipt) => void;
  onRemovingChange?: (removing: boolean) => void;
}) {
  const copy = useRemotesCopy();
  const queryClient = useQueryClient();
  const name = remoteDisplayName(remote);

  const previewQuery = useQuery({
    ...remoteRemovalPreviewQuery(remote.id),
    enabled: open,
  });
  const preview = previewQuery.data;

  const [mode, setMode] = useState<"standard" | "deep">("standard");
  const [deepAck, setDeepAck] = useState(false);
  const [disableKeyOverride, setDisableKeyOverride] = useState<boolean | undefined>(undefined);
  const [staleRevision, setStaleRevision] = useState(false);
  const [impactExpanded, setImpactExpanded] = useState(false);
  const lastRevisionRef = useRef<string | undefined>(undefined);

  const defaultDisableKey = Boolean(preview?.apiKey && !preview.apiKey.readOnly && preview.apiKey.dedicated && !preview.apiKey.admin);
  const disableAPIKey = disableKeyOverride ?? defaultDisableKey;

  useEffect(() => {
    if (!open) {
      setMode("standard");
      setDeepAck(false);
      setDisableKeyOverride(undefined);
      setStaleRevision(false);
      setImpactExpanded(false);
      lastRevisionRef.current = undefined;
    }
  }, [open]);

  useEffect(() => {
    const rev = preview?.revision;
    if (rev && lastRevisionRef.current && lastRevisionRef.current !== rev) {
      setDeepAck(false);
      setDisableKeyOverride(undefined);
    }
    if (rev) {
      lastRevisionRef.current = rev;
    }
  }, [preview?.revision]);

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        client.DELETE("/api/v1/remotes/{ref}", {
          params: {
            path: { ref: remote.id },
            query: {
              mode,
              disableAPIKey: Boolean(preview?.apiKey && !preview.apiKey.readOnly && disableAPIKey),
              revision: preview?.revision,
            },
          },
        }),
      ),
    onMutate: () => {
      onRemovingChange?.(true);
      void queryClient.cancelQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.cancelQueries({ queryKey: remoteKeys.channels(remote.id) });
      void queryClient.cancelQueries({ queryKey: remoteKeys.removalPreview(remote.id) });
    },
    onSuccess: () => {
      const archivedCount = mode === "standard" ? Number(preview?.archivedEntitiesCount ?? 0) : 0;
      const receipt: LastRemovedReceipt = {
        deviceID: remote.id,
        deviceName: name,
        url: remote.url,
        archivedCount,
        mode,
        removedAt: Date.now(),
      };
      writeLastRemovedReceipt(receipt);
      void queryClient.cancelQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.cancelQueries({ queryKey: remoteKeys.channels(remote.id) });
      void queryClient.cancelQueries({ queryKey: remoteKeys.removalPreview(remote.id) });
      toast.success(
        archivedCount > 0
          ? formatMessage(copy.afterRemoveToastArchive, { name, count: archivedCount })
          : formatMessage(copy.afterRemoveToastDone, { name }),
      );
      onOpenChange(false);
      onRemoved?.(receipt);
      queryClient.removeQueries({ queryKey: remoteKeys.detail(remote.id), type: "inactive" });
      queryClient.removeQueries({ queryKey: remoteKeys.channels(remote.id), type: "inactive" });
      queryClient.removeQueries({ queryKey: remoteKeys.removalPreview(remote.id), type: "inactive" });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
      invalidateDirectoryAndEntityCaches(queryClient);
    },
    onError: (err) => {
      onRemovingChange?.(false);
      if (err instanceof ApiError && err.status === 409) {
        setStaleRevision(true);
        setDeepAck(false);
        void previewQuery.refetch();
      }
    },
  });

  const exclusiveChannels = preview?.exclusiveChannels ?? [];
  const exclusiveCount = exclusiveChannels.length;
  const multiPathChannels = preview?.multiPathChannels ?? [];
  const cacheCount = Number(preview?.directoryCacheCount ?? 0);
  const archivedCount = Number(preview?.archivedEntitiesCount ?? 0);
  const affectedAutomations = preview?.affectedAutomations ?? [];
  const affectedWebhooks = preview?.affectedWebhooks ?? [];
  const affectedOutbox = preview?.affectedOutbox ?? [];
  const hasAffectedDetails =
    affectedAutomations.length > 0 || affectedWebhooks.length > 0 || affectedOutbox.length > 0;
  const impactParts: string[] = [];
  if ((preview?.impact?.automations ?? 0) > 0) {
    impactParts.push(formatMessage(copy.impactAutomations, { count: preview!.impact!.automations! }));
  }
  if ((preview?.impact?.webhooks ?? 0) > 0) {
    impactParts.push(formatMessage(copy.impactWebhooks, { count: preview!.impact!.webhooks! }));
  }
  if ((preview?.impact?.pendingOutbox ?? 0) > 0) {
    impactParts.push(formatMessage(copy.impactOutbox, { count: preview!.impact!.pendingOutbox! }));
  }

  const canConfirm =
    Boolean(preview)
    && !previewQuery.isError
    && !previewQuery.error
    && !previewQuery.isFetching
    && !remove.isPending
    && (mode === "standard" || deepAck);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent wide>
        <DialogHeader
          title={formatMessage(copy.removeTitle, { name })}
          description={
            preview
              ? exclusiveCount > 0
                ? formatMessage(copy.removeDescChannels, { count: exclusiveCount })
                : copy.removeDescNoChannels
              : undefined
          }
        />

        {previewQuery.isPending ? (
          <div className="grid gap-3">
            <Skeleton className="h-20 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        ) : previewQuery.error ? (
          <LoadError resource="remotes" error={previewQuery.error} onRetry={() => void previewQuery.refetch()} />
        ) : preview ? (
          <div className="grid gap-4">
            {staleRevision && (
              <div role="alert" className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft/60 p-3 text-xs text-foreground">
                <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
                <span>{copy.removeStaleError}</span>
              </div>
            )}

            <div className="grid gap-2">
              <span className="text-sm font-medium text-foreground">{copy.removeScopeLabel}</span>
              <div role="radiogroup" aria-label={copy.removeScopeLabel} className="grid gap-2.5">
                <button
                  type="button"
                  role="radio"
                  aria-checked={mode === "standard"}
                  onClick={() => {
                    setMode("standard");
                    setDeepAck(false);
                  }}
                  className={cn(
                    "grid gap-2 rounded-card border p-3 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    mode === "standard" ? "border-primary bg-hover" : "border-border bg-card hover:bg-hover/60",
                  )}
                >
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-sm font-medium text-foreground">{copy.removeStandardTitle}</span>
                    <Badge tone="primary">{copy.removeRecommended}</Badge>
                  </div>
                  <span className="text-xs text-muted-foreground">{copy.removeStandardDesc}</span>
                  <div className="flex flex-wrap gap-2 text-xs">
                    <Badge tone="neutral">{formatMessage(copy.removeCacheStat, { count: cacheCount.toLocaleString() })}</Badge>
                    <Badge tone="neutral">{formatMessage(copy.removeArchiveStat, { count: archivedCount.toLocaleString() })}</Badge>
                  </div>
                </button>

                <div
                  className={cn(
                    "grid gap-2 rounded-card border p-3 transition-colors",
                    mode === "deep" ? "border-destructive bg-destructive-soft/40" : "border-border bg-card hover:bg-hover/60",
                  )}
                >
                  <button
                    type="button"
                    role="radio"
                    aria-checked={mode === "deep"}
                    onClick={() => setMode("deep")}
                    className="grid gap-0.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    <span className="text-sm font-medium text-foreground">{copy.removeDeepTitle}</span>
                    <span className="text-xs text-muted-foreground">
                      {formatMessage(copy.removeDeepDesc, { count: archivedCount.toLocaleString() })}
                    </span>
                  </button>
                  {mode === "deep" && (
                    <label className="flex items-start gap-2 border-t border-destructive/20 pt-2 text-xs text-foreground">
                      <Checkbox
                        checked={deepAck}
                        onCheckedChange={(checked) => setDeepAck(Boolean(checked))}
                        className="mt-0.5"
                      />
                      <span>{copy.removeDeepAck}</span>
                    </label>
                  )}
                </div>
              </div>

              <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
                <ShieldCheck aria-hidden className="size-3.5 shrink-0 text-success" />
                <span>{copy.removeKeepL3Notice}</span>
              </div>
            </div>

            {exclusiveChannels.length > 0 && (
              <div className="grid gap-1.5 rounded-card border border-border-subtle bg-muted/30 p-3 text-xs" data-remove-exclusive-channels="">
                <span className="font-medium text-foreground">
                  {formatMessage(copy.removeExclusiveChannelsTitle, { count: exclusiveChannels.length })}
                </span>
                <ul className="grid max-h-32 gap-1 overflow-y-auto">
                  {exclusiveChannels.map((ch) => (
                    <li key={ch.channelID} className="flex flex-wrap items-center justify-between gap-2">
                      <span className="truncate font-medium text-foreground">{ch.name || ch.channelID}</span>
                      <code className="font-mono text-muted-foreground">{ch.channelID}</code>
                    </li>
                  ))}
                </ul>
              </div>
            )}

            {multiPathChannels.length > 0 && (
              <div className="grid gap-1 rounded-card border border-border-subtle bg-muted/50 p-3 text-xs text-foreground">
                {multiPathChannels.map((ch) => {
                  const peerNames = (ch.otherPeers ?? []).map((peer) => peer.name || peer.id).join("、");
                  return (
                    <p key={ch.channelID}>
                      {formatMessage(copy.removeMultiPathItem, { name: ch.name || ch.channelID || "", peers: peerNames })}
                      {ch.otherPathsOffline && (
                        <span className="text-warning">{copy.removeMultiPathOfflineNote}</span>
                      )}
                    </p>
                  );
                })}
              </div>
            )}

            <div className="grid gap-1.5 rounded-card border border-border-subtle bg-card px-3 py-2.5 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <p className="font-medium text-foreground">
                  {impactParts.length > 0
                    ? formatMessage(copy.removeImpactSummary, { summary: impactParts.join("、") })
                    : copy.removeImpactNone}
                </p>
                {hasAffectedDetails && (
                  <button
                    type="button"
                    aria-expanded={impactExpanded}
                    onClick={() => setImpactExpanded((prev) => !prev)}
                    className="inline-flex items-center gap-1 font-medium text-primary hover:underline"
                  >
                    {impactExpanded ? <ChevronDown className="size-3.5" aria-hidden /> : <ChevronRight className="size-3.5" aria-hidden />}
                    {impactExpanded ? copy.removeCollapseDetails : copy.removeExpandDetails}
                  </button>
                )}
              </div>
              {impactExpanded && hasAffectedDetails && (
                <div className="grid gap-2 border-t border-border-subtle pt-2" data-remove-affected-details="">
                  {affectedAutomations.length > 0 && (
                    <div className="grid gap-1">
                      <span className="font-medium text-muted-foreground">{copy.removeAffectedAutomations}</span>
                      <ul className="grid gap-0.5 pl-3">
                        {affectedAutomations.map((item) => (
                          <li key={item.id} className="flex items-center justify-between gap-2">
                            <span className="truncate text-foreground">{item.name}</span>
                            <code className="shrink-0 font-mono text-[11px] text-muted-foreground">{item.id}</code>
                          </li>
                        ))}
                      </ul>
                      {(preview.impact?.automations ?? 0) > affectedAutomations.length && (
                        <span className="text-[11px] text-muted-foreground">
                          {formatMessage(copy.removeTruncatedHint, {
                            shown: affectedAutomations.length,
                            total: preview.impact?.automations ?? affectedAutomations.length,
                          })}
                        </span>
                      )}
                    </div>
                  )}
                  {affectedWebhooks.length > 0 && (
                    <div className="grid gap-1">
                      <span className="font-medium text-muted-foreground">{copy.removeAffectedWebhooks}</span>
                      <ul className="grid gap-0.5 pl-3">
                        {affectedWebhooks.map((item) => (
                          <li key={item.id} className="flex items-center justify-between gap-2">
                            <span className="truncate text-foreground">{item.name}</span>
                            <code className="shrink-0 font-mono text-[11px] text-muted-foreground">{item.id}</code>
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                  {affectedOutbox.length > 0 && (
                    <div className="grid gap-1">
                      <span className="font-medium text-muted-foreground">{copy.removeAffectedOutbox}</span>
                      <ul className="grid gap-0.5 pl-3">
                        {affectedOutbox.map((item, idx) => (
                          <li key={`${item.id}-${idx}`} className="flex items-center justify-between gap-2">
                            <span className="truncate text-foreground">{item.name}</span>
                            {item.summary && <span className="shrink-0 text-muted-foreground">{item.summary}</span>}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                </div>
              )}
              <p className="text-muted-foreground">{copy.removeImpactNote}</p>
            </div>

            {preview.apiKey && (
              preview.apiKey.readOnly ? (
                <p className="rounded-card border border-border-subtle bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                  {formatMessage(copy.removeKeyReadOnlyHint, { name: preview.apiKey.name || preview.apiKey.id || "" })}
                </p>
              ) : (
                <label className="flex items-start gap-2.5 rounded-card border border-border-subtle bg-card px-3 py-2.5 text-sm">
                  <Checkbox
                    checked={disableAPIKey}
                    onCheckedChange={(checked) => setDisableKeyOverride(Boolean(checked))}
                    className="mt-0.5"
                  />
                  <span className="grid gap-0.5">
                    <span className="font-medium text-foreground">
                      {formatMessage(copy.removeDisableKeyLabel, { name: preview.apiKey.name || preview.apiKey.id || "" })}
                    </span>
                    <span className="text-xs text-muted-foreground">
                      {preview.apiKey.admin
                        ? copy.removeDisableKeyAdminHint
                        : preview.apiKey.dedicated
                          ? copy.removeDisableKeyDedicatedHint
                          : formatMessage(copy.removeDisableKeySharedHint, {
                              devices: (preview.apiKey.otherDevices ?? []).map((dev) => dev.name || dev.id).join("、"),
                            })}
                    </span>
                  </span>
                </label>
              )
            )}

            {remove.error && !staleRevision && <ErrorState error={remove.error} />}
          </div>
        ) : null}

        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {copy.cancel}
          </Button>
          <Button
            type="button"
            variant="destructive"
            disabled={!canConfirm}
            onClick={() => {
              setStaleRevision(false);
              remove.mutate();
            }}
          >
            {mode === "deep" ? copy.removeConfirmDeep : copy.removeConfirmStandard}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
