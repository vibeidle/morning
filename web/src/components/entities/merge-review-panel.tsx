import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Ban, Check, GitMerge, RotateCcw } from "lucide-react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { mergeReasonText } from "@/components/entities/entity-ui";
import { SourceAvatar } from "@/components/source-avatar";
import { LoadError, Skeleton } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type Channel,
  type PersonExclusionsResp,
  type PersonMergeSuggestionsResp,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { entityKeys, invalidateEntityQueries } from "@/lib/entities";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

/** MergeReviewPanel lists cross-channel same-person suggestions and persisted non-same-person exclusions. */
export function MergeReviewPanel({
  channels,
  onOpenEntity,
}: {
  channels?: readonly Channel[];
  onOpenEntity: (uri: string) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();

  const suggestionsQuery = useQuery({
    queryKey: entityKeys.suggestions(),
    queryFn: () => unwrap<PersonMergeSuggestionsResp>(client.GET("/api/v1/persons/suggestions")),
    retry: false,
  });

  const exclusionsQuery = useQuery({
    queryKey: entityKeys.exclusions(),
    queryFn: () => unwrap<PersonExclusionsResp>(client.GET("/api/v1/persons/exclusions")),
    retry: false,
  });

  const linkMutation = useMutation({
    mutationFn: (identityURIs: string[]) =>
      unwrap(client.POST("/api/v1/persons/link", { body: { identityURIs } })),
    onSuccess: (_data, identityURIs) => {
      invalidateEntityQueries(queryClient, identityURIs);
      toast.success(entitiesText.accountLinked);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const dismissMutation = useMutation({
    mutationFn: (payload: { uriA: string; uriB: string; reason: string }) =>
      unwrap(client.POST("/api/v1/persons/exclusions", { body: payload })),
    onSuccess: (_data, payload) => {
      invalidateEntityQueries(queryClient, [payload.uriA, payload.uriB]);
      toast.success(entitiesText.mergeDismissed);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const undoDismissMutation = useMutation({
    mutationFn: (payload: { uriA: string; uriB: string }) =>
      unwrap(client.DELETE("/api/v1/persons/exclusions", { params: { query: payload } })),
    onSuccess: (_data, payload) => {
      invalidateEntityQueries(queryClient, [payload.uriA, payload.uriB]);
      toast.success(entitiesText.mergeUndone);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const suggestions = suggestionsQuery.data?.items ?? [];
  const exclusions = exclusionsQuery.data?.items ?? [];
  const channelName = (channelID: string) => {
    const found = channels?.find((c) => c.id === channelID);
    return found ? channelLabel(found) : channelID;
  };

  if (suggestionsQuery.isPending) {
    return (
      <div className="flex-1 overflow-y-auto p-6">
        <div className="mx-auto max-w-(--doc-width) space-y-3">
          <Skeleton className="h-28" />
          <Skeleton className="h-28" />
        </div>
      </div>
    );
  }

  if (suggestionsQuery.error) {
    return (
      <div className="flex-1 overflow-y-auto p-6">
        <div className="mx-auto max-w-(--doc-width)">
          <LoadError
            resource="directory"
            error={suggestionsQuery.error}
            onRetry={() => void suggestionsQuery.refetch()}
          />
        </div>
      </div>
    );
  }

  return (
    <div className="flex-1 overflow-y-auto p-6 pb-20" data-merge-review-panel="">
      <div className="mx-auto max-w-(--doc-width) space-y-6">
        <section className="space-y-3">
          <h2 className="text-sm font-semibold text-foreground">
            {formatMessage(entitiesText.pendingReviewHeading, { count: suggestions.length })}
          </h2>

          {suggestions.length === 0 ? (
            <div className="rounded-card border border-border-subtle bg-card p-8 text-center text-xs text-muted-foreground">
              {entitiesText.noPendingSuggestions}
            </div>
          ) : (
            suggestions.map((suggestion) => {
              const pair = suggestion.accounts.slice(0, 2);
              if (pair.length < 2) return null;
              const [a, b] = pair;
              const reasonLabel = mergeReasonText(suggestion.reason, suggestion.matchedValue);
              const busy = linkMutation.isPending || dismissMutation.isPending;

              return (
                <div
                  key={`${a.identityURI}::${b.identityURI}`}
                  className="space-y-3 rounded-card border border-border bg-card p-4"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 text-xs">
                      <GitMerge className="size-3.5 text-warning" aria-hidden />
                      <span className="font-medium text-foreground">{reasonLabel}</span>
                    </div>
                    <div className="flex items-center gap-1.5">
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() =>
                          dismissMutation.mutate({
                            uriA: a.identityURI,
                            uriB: b.identityURI,
                            reason: reasonLabel,
                          })
                        }
                        className="inline-flex h-7 items-center gap-1 rounded-control border border-border bg-background px-2.5 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground disabled:opacity-50"
                      >
                        <Ban className="size-3.5" aria-hidden />
                        <span>{entitiesText.notSamePerson}</span>
                      </button>
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() =>
                          linkMutation.mutate(suggestion.accounts.map((acc) => acc.identityURI))
                        }
                        className="inline-flex h-7 items-center gap-1 rounded-control bg-primary px-3 text-xs font-medium text-primary-foreground transition-opacity hover:opacity-90 disabled:opacity-50"
                      >
                        <Check className="size-3.5" aria-hidden />
                        <span>{entitiesText.mergeConfirm}</span>
                      </button>
                    </div>
                  </div>

                  <div className="grid gap-3 md:grid-cols-2">
                    {suggestion.accounts.map((acc) => (
                      <button
                        key={acc.identityURI}
                        type="button"
                        onClick={() => onOpenEntity(acc.identityURI)}
                        className="rounded-control border border-border-subtle bg-muted/25 p-3 text-left transition-colors hover:bg-hover"
                      >
                        <div className="flex items-center gap-2.5">
                          <SourceAvatar
                            channelID={acc.channelID}
                            contactID={acc.sourceID}
                            name={acc.name || acc.sourceID}
                            id={acc.identityURI}
                            avatarURL={acc.avatarURL}
                            size={28}
                            prefetched
                          />
                          <div className="min-w-0 flex-1">
                            <div className="truncate text-xs font-semibold text-foreground">
                              {acc.name || acc.sourceID}
                            </div>
                            <div className="flex items-center gap-1 text-[11px] text-muted-foreground">
                              <ChannelIcon
                                type={acc.channelType ?? ""}
                                icon={channels?.find((c) => c.id === acc.channelID)?.icon}
                                size={11}
                                tone="tinted"
                              />
                              <span className="truncate">{channelName(acc.channelID)}</span>
                            </div>
                          </div>
                        </div>
                        <div className="mt-1.5 truncate font-mono text-[11px] text-faint">
                          {acc.sourceID}
                        </div>
                      </button>
                    ))}
                  </div>
                </div>
              );
            })
          )}
        </section>

        {exclusions.length > 0 && (
          <section className="space-y-2.5">
            <h2 className="text-sm font-semibold text-foreground">
              {formatMessage(entitiesText.dismissedHeading, { count: exclusions.length })}
            </h2>
            <div className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border bg-card">
              {exclusions.map((pair) => (
                <div
                  key={`${pair.uriA}::${pair.uriB}`}
                  className="flex flex-wrap items-center justify-between gap-2 px-4 py-3 text-xs"
                >
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex flex-wrap items-center gap-1.5 font-medium text-foreground">
                      <button
                        type="button"
                        onClick={() => onOpenEntity(pair.uriA)}
                        className="truncate hover:underline"
                      >
                        {pair.uriA}
                      </button>
                      <span className="text-faint">≠</span>
                      <button
                        type="button"
                        onClick={() => onOpenEntity(pair.uriB)}
                        className="truncate hover:underline"
                      >
                        {pair.uriB}
                      </button>
                    </div>
                    {pair.reason && (
                      <div className="text-[11px] text-muted-foreground">{pair.reason}</div>
                    )}
                  </div>
                  <button
                    type="button"
                    disabled={undoDismissMutation.isPending}
                    onClick={() =>
                      undoDismissMutation.mutate({ uriA: pair.uriA, uriB: pair.uriB })
                    }
                    className="inline-flex h-7 items-center gap-1 rounded-control border border-border px-2.5 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground disabled:opacity-50"
                  >
                    <RotateCcw className="size-3" aria-hidden />
                    <span>{entitiesText.mergeUndoDismiss}</span>
                  </button>
                </div>
              ))}
            </div>
          </section>
        )}
      </div>
    </div>
  );
}
