import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { ErrorState } from "@/components/ui/display";
import { client, unwrap, type APIKey } from "@/lib/api";
import { channelKeys, invalidateDirectoryAndEntityCaches } from "@/lib/channels";
import {
  remoteChannelsQuery,
  remoteDisplayName,
  remoteKeys,
  sharedToPeerSummary,
  type RemoteChannelOffer,
  type RemoteDevice,
} from "@/lib/remotes";
import { formatMessage } from "@/locales/format-message";

/** DisconnectDialog confirms persistently pausing both link directions while preserving credentials and cached directories. */
export function DisconnectDialog({
  remote,
  enabledOffers,
  open,
  onOpenChange,
}: {
  remote: RemoteDevice;
  enabledOffers?: RemoteChannelOffer[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const copy = useRemotesCopy();
  const queryClient = useQueryClient();
  const name = remoteDisplayName(remote);

  const fetchedOffers = useQuery({
    ...remoteChannelsQuery(remote.id),
    enabled: open && enabledOffers === undefined,
    retry: false,
  });

  const inboundKeyQuery = useQuery({
    queryKey: ["admin", "apikey", remote.accessor ?? ""],
    queryFn: () =>
      unwrap<APIKey>(
        client.GET("/api/v1/apikeys/{apiKeyID}", {
          params: { path: { apiKeyID: remote.accessor! } },
        }),
      ),
    enabled: open && Boolean(remote.accessor),
    retry: false,
  });

  const disconnect = useMutation({
    mutationFn: () =>
      unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes/{ref}/disconnect", {
          params: { path: { ref: remote.id } },
          body: { direction: "both" },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remote.id) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      invalidateDirectoryAndEntityCaches(queryClient);
      toast.success(formatMessage(copy.disconnectedToast, { name }));
      onOpenChange(false);
    },
  });

  const offers = enabledOffers ?? fetchedOffers.data?.items ?? [];
  const enabledList = offers.filter((offer) => offer.enablementState === "enabled");
  const willGoOfflineNames = enabledList
    .filter((offer) => !offer.hasOtherLiveRoute)
    .map((offer) => `「${offer.displayName || offer.name || offer.channelID}」`)
    .slice(0, 4);
  const keptViaOtherPathNames = enabledList
    .filter((offer) => Boolean(offer.hasOtherLiveRoute))
    .map((offer) => `「${offer.displayName || offer.name || offer.channelID}」`)
    .slice(0, 4);

  const sharedInfo = sharedToPeerSummary(remote, inboundKeyQuery.data);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader
          title={formatMessage(copy.disconnectTitle, { name })}
          description={copy.disconnectDesc}
        />
        <ul className="grid list-disc gap-1.5 pl-5 text-sm text-muted-foreground">
          {willGoOfflineNames.length > 0 && (
            <li className="text-foreground">
              {formatMessage(copy.disconnectBulletChannels, { channels: willGoOfflineNames.join("") })}
            </li>
          )}
          {keptViaOtherPathNames.length > 0 && (
            <li>
              {formatMessage(copy.disconnectBulletKeptChannels, { channels: keptViaOtherPathNames.join("") })}
            </li>
          )}
          <li>{copy.disconnectBulletDirectory}</li>
          <li>{copy.disconnectBulletHistory}</li>
          <li>{copy.disconnectBulletAutomations}</li>
          {sharedInfo.allChannels ? (
            <li>{copy.sharedAllToPeer}</li>
          ) : sharedInfo.count > 0 ? (
            <li>{formatMessage(copy.disconnectBulletShared, { count: sharedInfo.count })}</li>
          ) : null}
        </ul>
        {disconnect.error && <ErrorState error={disconnect.error} />}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {copy.cancel}
          </Button>
          <Button type="button" disabled={disconnect.isPending} onClick={() => disconnect.mutate()}>
            {copy.disconnectConfirm}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
