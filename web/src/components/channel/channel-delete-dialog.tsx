import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle } from "lucide-react";
import { useId, useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Checkbox } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Channel, type Schemas } from "@/lib/api";
import {
  channelKeys,
  channelLabel,
  channelSourceDeviceName,
  clearChannelDeleteGuard,
  invalidateDirectoryAndEntityCaches,
  markChannelDeleted,
  markChannelDeleting,
} from "@/lib/channels";
import { localAgentKeys } from "@/lib/local-agents";
import { remoteKeys } from "@/lib/remotes";
import { cn, formatBytes } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { shared } from "@/locales/shared";

type DeletePreview = Schemas["http.ChannelDeletePreviewResp"];

function formatAffectedNames(items?: Schemas["http.AffectedItemResp"][]): string {
  if (!items || items.length === 0) return "";
  return items.map((item) => item.name).filter(Boolean).join("、");
}

function submitButtonLabel(deleteEntities: boolean, deleteBackup: boolean, identitiesCount: number): string {
  const countStr = identitiesCount.toLocaleString();
  if (deleteEntities && deleteBackup) {
    return identitiesCount > 0
      ? formatMessage(channelsText.deleteConfirmWithBoth, { count: countStr })
      : channelsText.deleteConfirmWithBothNoCount;
  }
  if (deleteEntities) {
    return identitiesCount > 0
      ? formatMessage(channelsText.deleteConfirmWithEntities, { count: countStr })
      : channelsText.deleteConfirmWithEntitiesNoCount;
  }
  if (deleteBackup) {
    return channelsText.deleteConfirmWithBackup;
  }
  return channelsText.deleteConfirmButton;
}

export function ChannelDeleteDialog({
  channel,
  open,
  onOpenChange,
  onDeleted,
}: {
  channel: Channel;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onDeleted: () => void;
}) {
  const queryClient = useQueryClient();
  const [deleteEntities, setDeleteEntities] = useState(false);
  const [deleteBackup, setDeleteBackup] = useState(false);
  const [submitError, setSubmitError] = useState("");
  const [openSeq, setOpenSeq] = useState(0);
  const sessionKey = `${open}:${channel.id}`;
  const [prevSessionKey, setPrevSessionKey] = useState(sessionKey);
  if (prevSessionKey !== sessionKey) {
    setPrevSessionKey(sessionKey);
    setDeleteEntities(false);
    setDeleteBackup(false);
    setSubmitError("");
    if (open) {
      setOpenSeq((n) => n + 1);
    }
  }
  const entitiesID = useId();
  const backupID = useId();

  const label = channelLabel(channel);
  const detachedReason = channel.remote ? channel.source?.detachedReason : undefined;
  const sourceDevice = channelSourceDeviceName(channel) || channel.morningName || channel.morningID;

  const previewQuery = useQuery({
    queryKey: ["channel-delete-preview", channel.id, openSeq],
    enabled: open && Boolean(channel.id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    queryFn: () =>
      unwrap<DeletePreview>(
        client.GET("/api/v1/channels/{channelID}/delete-preview", {
          params: { path: { channelID: channel.id } },
        }),
      ),
  });

  const preview = previewQuery.data;
  const previewLoading = previewQuery.isPending || previewQuery.isFetching;
  const previewReady = previewQuery.isSuccess && !previewQuery.isFetching && Boolean(preview);
  const showBackupOption = Boolean(previewReady && preview && !preview.remote && preview.hasBackup);
  const effectiveDeleteBackup = showBackupOption && deleteBackup;
  const identitiesCount = previewReady ? (preview?.identitiesCount ?? 0) : 0;
  const backupSizeText = previewReady && preview?.backupBytes && preview.backupBytes > 0 ? formatBytes(preview.backupBytes) : "";

  const resetDialogState = () => {
    setDeleteEntities(false);
    setDeleteBackup(false);
    setSubmitError("");
  };

  const handleOpenChange = (next: boolean) => {
    if (remove.isPending) return;
    if (!next) {
      void queryClient.cancelQueries({ queryKey: ["channel-delete-preview", channel.id] });
    }
    resetDialogState();
    onOpenChange(next);
  };

  const remove = useMutation({
    mutationFn: async () => {
      markChannelDeleting(queryClient, channel.id);
      void queryClient.cancelQueries({ queryKey: channelKeys.detail(channel.id) });
      void queryClient.cancelQueries({ queryKey: channelKeys.directory(channel.id) });
      void queryClient.cancelQueries({ queryKey: channelKeys.tools(channel.id) });
      void queryClient.cancelQueries({ queryKey: ["disabled-remote-channel-lookup", channel.id] });

      const requireDetached = Boolean(detachedReason && !preview?.hasActiveRemoteOffer);
      const query: { deleteEntities?: boolean; deleteBackup?: boolean; requireDetached?: boolean } = {};
      if (deleteEntities) query.deleteEntities = true;
      if (effectiveDeleteBackup) query.deleteBackup = true;
      if (requireDetached) query.requireDetached = true;

      try {
        await unwrap(
          client.DELETE("/api/v1/channels/{channelID}", {
            params: {
              path: { channelID: channel.id },
              ...(Object.keys(query).length > 0 ? { query } : {}),
            },
          }),
        );
      } catch (err) {
        clearChannelDeleteGuard(queryClient, channel.id);
        throw err;
      }
      return { requireDetached };
    },
    onSuccess: () => {
      markChannelDeleted(queryClient, channel.id);
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: localAgentKeys.all() });
      invalidateDirectoryAndEntityCaches(queryClient);
      toast.success(liveCopy(() => formatMessage(channelsText.deleteChannelSuccessToast, { name: label })));
      resetDialogState();
      onOpenChange(false);
      onDeleted();
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 409) {
        void queryClient.invalidateQueries({ queryKey: channelKeys.detail(channel.id) });
        void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
        void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
        invalidateDirectoryAndEntityCaches(queryClient);
        toast.info(
          liveCopy(() =>
            formatMessage(
              detachedReason ? channelsText.removeDetachedRecoveredToast : channelsText.deleteChannelConflictToast,
              { name: label },
            ),
          ),
        );
        resetDialogState();
        onOpenChange(false);
        return;
      }
      setSubmitError(errorMessage(err));
    },
  });

  const hasImpact = Boolean(
    previewReady &&
      preview &&
      ((preview.impact?.automations ?? 0) > 0 ||
        (preview.impact?.webhooks ?? 0) > 0 ||
        (preview.impact?.pendingOutbox ?? 0) > 0),
  );
  const autoNames = formatAffectedNames(preview?.affectedAutomations);
  const webhookNames = formatAffectedNames(preview?.affectedWebhooks);
  const outboxNames = formatAffectedNames(preview?.affectedOutbox);
  const hasLocalAliasOrNote = Boolean(channel.alias?.trim() || channel.comment?.trim());
  const canConfirm = previewReady && !preview?.online && !remove.isPending;

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent data-channel-delete-dialog="">
        <DialogHeader
          title={formatMessage(channelsText.deleteChannelDialogTitle, { name: label })}
          description={channelsText.deleteChannelDialogDesc}
        />

        {previewLoading ? (
          <Skeleton className="h-32" />
        ) : previewQuery.error ? (
          <LoadError resource="channel" error={previewQuery.error} onRetry={() => void previewQuery.refetch()} />
        ) : previewReady && preview ? (
          <div className="grid gap-3">
            {preview.online && (
              <div role="alert" className="flex items-start gap-2 rounded-control border border-warning/40 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                <span>{channelsText.deleteOnlineConflictHint}</span>
              </div>
            )}

            {hasImpact && (
              <ul className="grid gap-2 rounded-control bg-muted px-3 py-2.5 text-xs leading-relaxed">
                {(preview.impact?.automations ?? 0) > 0 && (
                  <li className="flex items-start gap-2">
                    <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                    <span className="min-w-0">
                      <span className="font-medium text-foreground">
                        {formatMessage(channelsText.deleteImpactAutomations, { count: preview.impact?.automations ?? 0 })}
                      </span>
                      {autoNames && <span className="block text-muted-foreground">{autoNames}</span>}
                    </span>
                  </li>
                )}
                {(preview.impact?.webhooks ?? 0) > 0 && (
                  <li className="flex items-start gap-2">
                    <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                    <span className="min-w-0">
                      <span className="font-medium text-foreground">
                        {formatMessage(channelsText.deleteImpactWebhooks, { count: preview.impact?.webhooks ?? 0 })}
                      </span>
                      {webhookNames && <span className="block text-muted-foreground">{webhookNames}</span>}
                    </span>
                  </li>
                )}
                {(preview.impact?.pendingOutbox ?? 0) > 0 && (
                  <li className="flex items-start gap-2">
                    <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                    <span className="min-w-0">
                      <span className="font-medium text-foreground">
                        {formatMessage(channelsText.deleteImpactPendingOutbox, { count: preview.impact?.pendingOutbox ?? 0 })}
                      </span>
                      {outboxNames && <span className="block text-muted-foreground">{outboxNames}</span>}
                    </span>
                  </li>
                )}
              </ul>
            )}

            {preview.localAgentEnabled && (
              <div className="flex items-start gap-2 rounded-control border border-warning/35 bg-warning-soft/45 px-3 py-2 text-xs text-foreground">
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                <span>{formatMessage(channelsText.deleteLocalAgentEnabledWarn, { name: label })}</span>
              </div>
            )}

            {preview.remote && preview.hasActiveRemoteOffer && (
              <div className="flex items-start gap-2 rounded-control border border-warning/35 bg-warning-soft/45 px-3 py-2 text-xs text-foreground">
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
                <span>{formatMessage(channelsText.deleteRemoteActiveOfferWarn, { device: sourceDevice })}</span>
              </div>
            )}

            {hasLocalAliasOrNote && (
              <p className="text-xs text-muted-foreground">{channelsText.removeDetachedHasLocalAliasNote}</p>
            )}

            <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
              <label htmlFor={entitiesID} className="flex cursor-pointer items-start gap-2.5 p-3">
                <Checkbox
                  id={entitiesID}
                  checked={deleteEntities}
                  onCheckedChange={(checked) => setDeleteEntities(Boolean(checked))}
                  className="mt-0.5"
                />
                <span className="grid min-w-0 flex-1 gap-1.5">
                  <span className="flex items-center justify-between gap-2 text-sm font-medium leading-tight text-foreground">
                    <span>{channelsText.deleteOptEntitiesTitle}</span>
                    <span className="text-xs font-normal text-muted-foreground whitespace-nowrap tabular">
                      {formatMessage(channelsText.deleteOptEntitiesCount, { count: identitiesCount.toLocaleString() })}
                    </span>
                  </span>
                  <span className="grid gap-1 text-xs leading-relaxed">
                    <span
                      className={cn(
                        "grid grid-cols-[44px_minmax(0,1fr)] gap-1",
                        !deleteEntities ? "font-medium text-foreground" : "text-muted-foreground",
                      )}
                    >
                      <span>{channelsText.deleteOptUnchecked}</span>
                      <span>
                        {formatMessage(channelsText.deleteOptEntitiesUncheckedDesc, {
                          count: identitiesCount.toLocaleString(),
                        })}
                      </span>
                    </span>
                    <span
                      className={cn(
                        "grid grid-cols-[44px_minmax(0,1fr)] gap-1",
                        deleteEntities ? "font-medium text-destructive" : "text-muted-foreground",
                      )}
                    >
                      <span>{channelsText.deleteOptChecked}</span>
                      <span>
                        {formatMessage(channelsText.deleteOptEntitiesCheckedDesc, {
                          count: identitiesCount.toLocaleString(),
                        })}
                      </span>
                    </span>
                  </span>
                </span>
              </label>

              {showBackupOption && (
                <label htmlFor={backupID} className="flex cursor-pointer items-start gap-2.5 p-3">
                  <Checkbox
                    id={backupID}
                    checked={deleteBackup}
                    onCheckedChange={(checked) => setDeleteBackup(Boolean(checked))}
                    className="mt-0.5"
                  />
                  <span className="grid min-w-0 flex-1 gap-1.5">
                    <span className="flex items-center justify-between gap-2 text-sm font-medium leading-tight text-foreground">
                      <span>{channelsText.deleteOptBackupTitle}</span>
                      {backupSizeText && (
                        <span className="text-xs font-normal text-muted-foreground whitespace-nowrap tabular">
                          {formatMessage(channelsText.deleteOptBackupSize, { size: backupSizeText })}
                        </span>
                      )}
                    </span>
                    <span className="grid gap-1 text-xs leading-relaxed">
                      <span
                        className={cn(
                          "grid grid-cols-[44px_minmax(0,1fr)] gap-1",
                          !deleteBackup ? "font-medium text-foreground" : "text-muted-foreground",
                        )}
                      >
                        <span>{channelsText.deleteOptUnchecked}</span>
                        <span>{channelsText.deleteOptBackupUncheckedDesc}</span>
                      </span>
                      <span
                        className={cn(
                          "grid grid-cols-[44px_minmax(0,1fr)] gap-1",
                          deleteBackup ? "font-medium text-destructive" : "text-muted-foreground",
                        )}
                      >
                        <span>{channelsText.deleteOptChecked}</span>
                        <span>
                          {backupSizeText
                            ? formatMessage(channelsText.deleteOptBackupCheckedWithSizeDesc, { size: backupSizeText })
                            : channelsText.deleteOptBackupCheckedDesc}
                        </span>
                      </span>
                    </span>
                  </span>
                </label>
              )}
            </div>
          </div>
        ) : null}

        {submitError && (
          <p role="alert" className="text-xs text-destructive whitespace-pre-wrap wrap-anywhere">
            {submitError}
          </p>
        )}

        <DialogFooter>
          <Button type="button" variant="outline" disabled={remove.isPending} onClick={() => handleOpenChange(false)}>
            {shared.cancel}
          </Button>
          <Button
            type="button"
            variant="destructive"
            disabled={!canConfirm}
            onClick={() => remove.mutate()}
          >
            {remove.isPending && <Spinner className="size-3.5" />}
            {submitButtonLabel(deleteEntities, effectiveDeleteBackup, identitiesCount)}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
