import { useState } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { LoadMore, SearchInput } from "@/components/common";
import { MatchBadge } from "@/components/entities/entity-ui";
import { SourceAvatar } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { client, unwrap, type DirectoryItem, type DirectoryPage } from "@/lib/api";
import { channelLabel, useChannels } from "@/lib/channels";
import { archiveReasonLabel, formatDirectoryChannelContext } from "@/lib/entities";
import { compact, useCursorList } from "@/lib/query";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";

/** EntityPicker searches synced contacts directly from /api/v1/directory and returns a canonical identityURI. */
export function EntityPicker({ onPick, onClose }: { onPick: (identityURI: string) => void; onClose: () => void }) {
  const [keyword, setKeyword] = useState("");
  const channels = useChannels();
  const trimmed = keyword.trim();

  const list = useCursorList<DirectoryItem>(["directory", "trigger-picker", trimmed], (after) =>
    unwrap<DirectoryPage>(
      client.GET("/api/v1/directory", {
        params: {
          query: {
            kind: "contact" as const,
            collapsePersons: false,
            ...compact({
              after,
              limit: 100,
              keyword: trimmed || undefined,
            }),
          },
        },
      }),
    ),
  );

  const excludedChannels = (list.data?.pages[0] as DirectoryPage | undefined)?.coverage?.excludedChannels ?? [];

  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      <DialogContent>
        <DialogHeader title={entitiesText.chooseTriggeringEntities} description={entitiesText.chooseEntitiesIdentifiedFromThe} />
        <SearchInput
          value={keyword}
          onChange={setKeyword}
          placeholder={entitiesText.searchContactsByName}
          delay={150}
        />
        {excludedChannels.length > 0 && (
          <p className="rounded-control border border-border-subtle bg-muted/40 px-2.5 py-1.5 text-xs text-muted-foreground" data-picker-sync-hint="">
            {formatMessage(entitiesText.pickerInitialSyncHint, { count: excludedChannels.length })}
          </p>
        )}
        {list.error ? (
          <LoadError resource="directory" error={list.error} onRetry={list.retry} />
        ) : list.isPending ? (
          <Skeleton className="h-24" />
        ) : !list.items.length ? (
          <EmptyState
            title={trimmed ? entitiesText.noMatchingEntities : entitiesText.noEntitiesToChoose}
            description={trimmed ? undefined : entitiesText.noContactsInDirectory}
          />
        ) : (
          <ul className="grid max-h-80 divide-y overflow-y-auto">
            {list.items.map((item) => {
              const ch = channels.data?.find((c) => c.id === item.channelID);
              const chCtx = formatDirectoryChannelContext(item, channels.data);
              return (
                <li key={item.identityURI} className="flex items-center justify-between gap-3 py-2">
                  <span className="flex min-w-0 items-center gap-2">
                    <SourceAvatar
                      channelID={item.channelID}
                      contactID={item.sourceID}
                      name={item.name || undefined}
                      id={item.identityURI}
                      avatarURL={item.avatarURL}
                      size={24}
                      prefetched
                    />
                    <span className="min-w-0">
                      <span className="flex items-center gap-1.5">
                        <span className="truncate text-sm">{item.name || item.sourceID}</span>
                        <MatchBadge item={item} />
                        {item.orphaned && (
                          <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                            {archiveReasonLabel(item.archiveReason)}
                          </span>
                        )}
                        {!item.orphaned && item.channelOnline === false && (
                          <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                            {entitiesText.channelOffline}
                          </span>
                        )}
                      </span>
                      <span className="flex items-center gap-1 text-xs text-muted-foreground">
                        <ChannelIcon type={ch?.type ?? item.channelType} icon={ch?.icon} size={11} tone="tinted" />
                        <span className="truncate">{chCtx.full || channelLabel(ch, item.channelID)}</span>
                      </span>
                    </span>
                  </span>
                  <Button size="sm" onClick={() => onPick(item.identityURI)}>
                    {entitiesText.add}
                  </Button>
                </li>
              );
            })}
          </ul>
        )}
        {list.hasNextPage && <LoadMore {...list} count={list.items.length} />}
      </DialogContent>
    </Dialog>
  );
}
