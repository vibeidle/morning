import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Copy } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { CopyButton, Table, Td, Th } from "@/components/common";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { Button } from "@/components/ui/button";
import { Badge, ErrorState } from "@/components/ui/display";
import { Checkbox } from "@/components/ui/form";
import { ApiError, client, unwrap } from "@/lib/api";
import { channelKeys, invalidateDirectoryAndEntityCaches } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { remoteKeys, type ChannelOwnershipClaim } from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { shared } from "@/locales/shared";

function formatImpactSummary(
  impact: ChannelOwnershipClaim["impact"],
  copy: ReturnType<typeof useRemotesCopy>,
): string {
  const parts: string[] = [];
  if ((impact?.automations ?? 0) > 0) parts.push(formatMessage(copy.impactAutomations, { count: impact!.automations! }));
  if ((impact?.webhooks ?? 0) > 0) parts.push(formatMessage(copy.impactWebhooks, { count: impact!.webhooks! }));
  if ((impact?.pendingOutbox ?? 0) > 0) parts.push(formatMessage(copy.impactOutbox, { count: impact!.pendingOutbox! }));
  return parts.join("、");
}

type BatchResolveResult = {
  succeededIDs: string[];
  failed: { claim: ChannelOwnershipClaim; action: "take_over" | "keep" | "ignore" | "assign_new_id"; error: unknown }[];
  results: ChannelOwnershipClaim[];
};

function mergeDeduplicatedImpact(claims: ChannelOwnershipClaim[]): ChannelOwnershipClaim["impact"] {
  const autoIDs = new Set<string>();
  const webhookIDs = new Set<string>();
  const outboxIDs = new Set<string>();
  let autoFallback = 0;
  let webhookFallback = 0;
  let outboxFallback = 0;
  for (const item of claims) {
    const imp = item.impact;
    if (!imp) continue;
    if (imp.automationIDs && imp.automationIDs.length > 0) {
      for (const id of imp.automationIDs) autoIDs.add(id);
    } else {
      autoFallback += imp.automations ?? 0;
    }
    if (imp.webhookIDs && imp.webhookIDs.length > 0) {
      for (const id of imp.webhookIDs) webhookIDs.add(id);
    } else {
      webhookFallback += imp.webhooks ?? 0;
    }
    if (imp.pendingOutboxIDs && imp.pendingOutboxIDs.length > 0) {
      for (const id of imp.pendingOutboxIDs) outboxIDs.add(id);
    } else {
      outboxFallback += imp.pendingOutbox ?? 0;
    }
  }
  return {
    automations: autoIDs.size > 0 ? autoIDs.size : autoFallback,
    webhooks: webhookIDs.size > 0 ? webhookIDs.size : webhookFallback,
    pendingOutbox: outboxIDs.size > 0 ? outboxIDs.size : outboxFallback,
  };
}

function useResolveClaimMutation(
  remoteID: string,
  onStale: (staleMap: Record<string, number>) => void,
) {
  const queryClient = useQueryClient();
  const invalidateAll = () => {
    void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remoteID) });
    void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remoteID) });
    void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
    void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
    invalidateDirectoryAndEntityCaches(queryClient);
  };
  return useMutation({
    mutationFn: async (
      items: { claim: ChannelOwnershipClaim; action: "take_over" | "keep" | "ignore" | "assign_new_id" }[],
    ): Promise<BatchResolveResult> => {
      const results: ChannelOwnershipClaim[] = [];
      const succeededIDs: string[] = [];
      const failed: BatchResolveResult["failed"] = [];
      for (const item of items) {
        try {
          const res = await unwrap<ChannelOwnershipClaim>(
            client.POST("/api/v1/channel-claims/{id}/resolve", {
              params: { path: { id: item.claim.id! } },
              body: { action: item.action, revision: item.claim.revision ?? 0 },
            }),
          );
          results.push(res);
          if (item.claim.id) succeededIDs.push(item.claim.id);
        } catch (err) {
          if (items.length === 1) {
            if (err instanceof ApiError && err.status === 409 && item.claim.id) {
              onStale({ [item.claim.id]: item.claim.revision ?? 0 });
            }
            throw err;
          }
          failed.push({ claim: item.claim, action: item.action, error: err });
        }
      }
      if (succeededIDs.length > 0) {
        invalidateAll();
      }
      const staleMap: Record<string, number> = {};
      for (const f of failed) {
        if (f.error instanceof ApiError && f.error.status === 409 && f.claim.id) {
          staleMap[f.claim.id] = f.claim.revision ?? 0;
        }
      }
      if (Object.keys(staleMap).length > 0) {
        onStale(staleMap);
        void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
        void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remoteID) });
      }
      return { succeededIDs, failed, results };
    },
    onSuccess: (res) => {
      if (res.succeededIDs.length > 0) {
        invalidateAll();
      }
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 409) {
        void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
        void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(remoteID) });
      }
    },
  });
}

function ReplacementClaimGroup({
  claims,
  remoteID,
  claimsFetching,
  claimsError,
  onRetryClaims,
}: {
  claims: ChannelOwnershipClaim[];
  remoteID: string;
  claimsFetching?: boolean;
  claimsError?: unknown;
  onRetryClaims?: () => void;
}) {
  const copy = useRemotesCopy();
  const [selectedIDs, setSelectedIDs] = useState<string[]>(() => claims.map((c) => c.id!).filter(Boolean));
  const [unverifiableAck, setUnverifiableAck] = useState(false);
  const [staleRevisions, setStaleRevisions] = useState<Record<string, number>>({});
  const [partialFailure, setPartialFailure] = useState<BatchResolveResult | undefined>();

  const resolve = useResolveClaimMutation(remoteID, (staleMap) => {
    setStaleRevisions((prev) => ({ ...prev, ...staleMap }));
    setUnverifiableAck(false);
  });
  const first = claims[0];
  const currentName = first.currentMorningName || first.currentMorningID || "";
  const incomingName = first.incomingMorningName || first.incomingMorningID || "";

  const activeClaims = claims.filter((c) => c.id && selectedIDs.includes(c.id));
  const hasUnverifiableSelected = activeClaims.some((c) => c.selfIDUnverifiable);
  const hasStaleHistory = Object.keys(staleRevisions).length > 0;
  const anyClaimStillAtStaleRev = claims.some(
    (c) => c.id && staleRevisions[c.id] !== undefined && (c.revision ?? 0) === staleRevisions[c.id],
  );
  const waitingStaleRefresh = hasStaleHistory && (Boolean(claimsFetching) || anyClaimStillAtStaleRev);
  const staleRefreshFailed = hasStaleHistory && !claimsFetching && (Boolean(claimsError) || anyClaimStillAtStaleRev);
  const staleRefreshedReady = hasStaleHistory && !waitingStaleRefresh && !staleRefreshFailed;
  const canTakeOver =
    activeClaims.length > 0
    && (!hasUnverifiableSelected || unverifiableAck)
    && !resolve.isPending
    && !waitingStaleRefresh
    && !staleRefreshFailed;

  const claimsByID = new Map(claims.filter((c) => c.id).map((c) => [c.id!, c]));
  const reconciledFailed = (partialFailure?.failed ?? []).flatMap((entry) => {
    const id = entry.claim.id;
    if (!id) return [];
    const latest = claimsByID.get(id);
    if (!latest) return [];
    const is409 = entry.error instanceof ApiError && entry.error.status === 409;
    const isTrackedStale = staleRevisions[id] !== undefined;
    const revChanged = (latest.revision ?? 0) !== (entry.claim.revision ?? 0);
    return [{ ...entry, latest, needsReview: is409 || isTrackedStale || revChanged }];
  });
  const retryableFailed = reconciledFailed.filter((entry) => !entry.needsReview);
  const needsReviewFailed = reconciledFailed.filter((entry) => entry.needsReview);

  const totalImpact = mergeDeduplicatedImpact(activeClaims);
  const impactSummary = formatImpactSummary(totalImpact, copy);

  const toggleSelection = (id: string, checked: boolean) => {
    setSelectedIDs((prev) => (checked ? [...prev, id] : prev.filter((item) => item !== id)));
  };

  return (
    <section className="grid gap-4 rounded-card border border-warning/35 bg-card p-4">
      <div className="grid gap-1">
        <h3 className="text-sm font-semibold text-foreground">
          {formatMessage(copy.claimReplaceTitle, { current: currentName })}
        </h3>
        <p className="text-xs text-muted-foreground">
          {formatMessage(copy.claimReplaceDesc, {
            incoming: incomingName,
            current: currentName,
            count: claims.length,
          })}
        </p>
      </div>

      {hasStaleHistory && (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-warning/30 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
          <span>
            {claimsFetching
              ? copy.claimStaleRefreshing
              : staleRefreshFailed
                ? copy.claimStaleRefreshFailed
                : copy.claimStaleError}
          </span>
          {staleRefreshFailed && onRetryClaims && (
            <Button type="button" size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={onRetryClaims}>
              {copy.retrySyncAction}
            </Button>
          )}
        </div>
      )}

      <Table>
        <thead>
          <tr>
            <Th>{copy.claimCompareField}</Th>
            <Th>{copy.claimOldDevice}</Th>
            <Th>{copy.claimNewDevice}</Th>
          </tr>
        </thead>
        <tbody>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimFieldName}</Td>
            <Td className="text-xs font-medium">{currentName}</Td>
            <Td className="text-xs font-medium">{incomingName}</Td>
          </tr>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimFieldStatus}</Td>
            <Td className="text-xs">{first.currentOnline ? copy.claimStatusOnline : copy.claimStatusOffline}</Td>
            <Td className="text-xs">{first.incomingOnline ? copy.claimStatusOnline : copy.claimStatusOffline}</Td>
          </tr>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimFieldDeviceID}</Td>
            <Td className="text-xs">
              <span className="inline-flex items-center gap-1">
                <code className="font-mono">{first.currentMorningID}</code>
                {first.currentMorningID && <CopyButton value={first.currentMorningID} label={shared.copyID} className="size-6" />}
              </span>
            </Td>
            <Td className="text-xs">
              <span className="inline-flex items-center gap-1">
                <code className="font-mono">{first.incomingMorningID}</code>
                {first.incomingMorningID && <CopyButton value={first.incomingMorningID} label={shared.copyID} className="size-6" />}
              </span>
            </Td>
          </tr>
        </tbody>
      </Table>

      <div className="grid gap-2">
        <span className="text-xs font-semibold text-foreground">{copy.claimChannelsToTakeOver}</span>
        <div className="divide-y divide-border-subtle rounded-card border border-border-subtle">
          {claims.map((claim) => {
            const id = claim.id!;
            const checked = selectedIDs.includes(id);
            const chName = claim.incomingDisplayName || claim.incomingName || claim.channelID || "";
            return (
              <div key={id} className="flex flex-wrap items-start justify-between gap-2 px-3 py-2.5">
                <label className="flex min-w-0 flex-1 items-start gap-2.5 text-sm">
                  <Checkbox
                    aria-label={chName}
                    checked={checked}
                    onCheckedChange={(val) => toggleSelection(id, Boolean(val))}
                    className="mt-0.5"
                  />
                  <span className="grid min-w-0 gap-0.5">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="font-medium text-foreground">{chName}</span>
                      <code className="font-mono text-xs text-muted-foreground">{claim.channelID}</code>
                    </span>
                    <span className="text-xs text-muted-foreground">
                      {claim.incomingType}
                      {claim.selfIDUnverifiable ? ` · ${copy.claimAccountUnverifiableHint}` : ""}
                    </span>
                  </span>
                </label>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge tone="success">{copy.claimTypeMatch}</Badge>
                  {claim.selfIDUnverifiable ? (
                    <Badge tone="warning">{copy.claimAccountUnverifiable}</Badge>
                  ) : (
                    <Badge tone="success">{copy.claimAccountMatch}</Badge>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      </div>

      {hasUnverifiableSelected && (
        <label className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft/50 px-3 py-2.5 text-xs text-foreground">
          <Checkbox
            checked={unverifiableAck}
            onCheckedChange={(val) => setUnverifiableAck(Boolean(val))}
            className="mt-0.5"
          />
          <span>{copy.claimUnverifiableAck}</span>
        </label>
      )}

      <div className="grid gap-1 rounded-card border border-border-subtle bg-muted/40 px-3 py-2.5 text-xs text-muted-foreground">
        <span className="font-medium text-foreground">{copy.claimAfterTakeOver}</span>
        <span>{copy.claimAfterNote1}</span>
        <span>{copy.claimAfterNote2}</span>
        {impactSummary && <span>{formatMessage(copy.claimAfterImpact, { summary: impactSummary })}</span>}
      </div>

      {partialFailure && reconciledFailed.length > 0 && (
        <div role="alert" data-claim-partial-failure="" className="grid gap-2 rounded-card border border-destructive/35 bg-destructive-soft/45 p-3 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-semibold text-destructive">
              {formatMessage(copy.claimPartialFailureTitle, {
                succeeded: partialFailure.succeededIDs.length,
                failed: reconciledFailed.length,
              })}
            </span>
            {retryableFailed.length > 0 && needsReviewFailed.length === 0 && !waitingStaleRefresh && !staleRefreshFailed && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={resolve.isPending || waitingStaleRefresh || staleRefreshFailed}
                onClick={() => {
                  const retryItems = retryableFailed.map(({ latest, action }) => ({ claim: latest, action }));
                  resolve.mutate(retryItems, {
                    onSuccess: (res) => {
                      if (res.failed.length === 0) {
                        setPartialFailure(undefined);
                        toast.success(copy.claimResolvedToast);
                      } else {
                        setSelectedIDs((prev) => prev.filter((id) => !res.succeededIDs.includes(id)));
                        if (res.failed.some((f) => f.error instanceof ApiError && f.error.status === 409)) {
                          setUnverifiableAck(false);
                        }
                        setPartialFailure(res);
                      }
                    },
                  });
                }}
              >
                {formatMessage(copy.claimRetryRemaining, { count: retryableFailed.length })}
              </Button>
            )}
          </div>
          {needsReviewFailed.length > 0 ? (
            <span className="font-medium text-foreground">
              {staleRefreshedReady
                ? formatMessage(copy.claimPartialNeedsReviewTitle, { count: needsReviewFailed.length })
                : claimsFetching
                  ? copy.claimStaleRefreshing
                  : copy.claimStaleRefreshFailed}
            </span>
          ) : (
            <span className="text-muted-foreground">{copy.claimPartialFailureHint}</span>
          )}
          {retryableFailed.length > 0 && <ErrorState error={retryableFailed[0].error} />}
        </div>
      )}

      {resolve.error && !hasStaleHistory && <ErrorState error={resolve.error} />}

      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={resolve.isPending || waitingStaleRefresh || staleRefreshFailed}
          onClick={() => {
            setStaleRevisions({});
            setPartialFailure(undefined);
            resolve.mutate(
              claims.map((claim) => ({ claim, action: "ignore" })),
              {
                onSuccess: (res) => {
                  if (res.failed.length === 0) {
                    toast.success(copy.claimIgnoredToast);
                  } else {
                    setSelectedIDs((prev) => prev.filter((id) => !res.succeededIDs.includes(id)));
                    setPartialFailure(res);
                  }
                },
              },
            );
          }}
        >
          {copy.claimIgnoreNotSame}
        </Button>
        <Button
          type="button"
          size="sm"
          disabled={!canTakeOver}
          onClick={() => {
            setStaleRevisions({});
            setPartialFailure(undefined);
            resolve.mutate(
              activeClaims.map((claim) => ({ claim, action: "take_over" })),
              {
                onSuccess: (res) => {
                  if (res.failed.length === 0) {
                    toast.success(copy.claimResolvedToast);
                  } else {
                    setSelectedIDs((prev) => prev.filter((id) => !res.succeededIDs.includes(id)));
                    if (res.failed.some((f) => f.error instanceof ApiError && f.error.status === 409)) {
                      setUnverifiableAck(false);
                    }
                    setPartialFailure(res);
                  }
                },
              },
            );
          }}
        >
          {hasUnverifiableSelected
            ? formatMessage(copy.claimForceTakeOver, { count: activeClaims.length })
            : formatMessage(copy.claimConfirmTakeOver, { count: activeClaims.length })}
        </Button>
      </div>
    </section>
  );
}

function BothOnlineClaimCard({
  claim,
  remoteID,
  claimsFetching,
  claimsError,
  onRetryClaims,
}: {
  claim: ChannelOwnershipClaim;
  remoteID: string;
  claimsFetching?: boolean;
  claimsError?: unknown;
  onRetryClaims?: () => void;
}) {
  const copy = useRemotesCopy();
  const [choice, setChoice] = useState<"keep" | "take_over">("keep");
  const [unverifiableAck, setUnverifiableAck] = useState(false);
  const [staleRevision, setStaleRevision] = useState<number | undefined>();
  const resolve = useResolveClaimMutation(remoteID, (staleMap) => {
    if (claim.id && staleMap[claim.id] !== undefined) {
      setStaleRevision(staleMap[claim.id]);
      setUnverifiableAck(false);
    }
  });

  const currentName = claim.currentMorningName || claim.currentMorningID || "";
  const incomingName = claim.incomingMorningName || claim.incomingMorningID || "";
  const currentChName = claim.currentDisplayName || claim.currentName || claim.channelID || "";
  const incomingChName = claim.incomingDisplayName || claim.incomingName || claim.channelID || "";
  const currentPermLabel = claim.currentReadOnly ? copy.badgeReadOnly : copy.badgeReadWrite;
  const incomingPermLabel = claim.incomingReadOnly ? copy.badgeReadOnly : copy.badgeReadWrite;
  const showReadOnlyDowngradeWarning = Boolean(claim.incomingReadOnly && !claim.currentReadOnly);
  const impactSummary = formatImpactSummary(claim.impact, copy);
  const needsAck = choice === "take_over" && Boolean(claim.selfIDUnverifiable);
  const hasStale = staleRevision !== undefined;
  const stillStaleRev = hasStale && (claim.revision ?? 0) === staleRevision;
  const waitingRefresh = hasStale && (Boolean(claimsFetching) || stillStaleRev);
  const refreshFailed = hasStale && !claimsFetching && (Boolean(claimsError) || stillStaleRev);

  return (
    <section className="grid gap-4 rounded-card border border-warning/35 bg-card p-4">
      <div className="grid gap-1">
        <h3 className="text-sm font-semibold text-foreground">
          {formatMessage(copy.claimOnlineTitle, { channelID: claim.channelID || "" })}
        </h3>
        <p className="text-xs text-muted-foreground">
          {formatMessage(copy.claimOnlineDesc, { current: currentName })}
        </p>
      </div>

      {hasStale && (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-warning/30 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
          <span>
            {claimsFetching
              ? copy.claimStaleRefreshing
              : refreshFailed
                ? copy.claimStaleRefreshFailed
                : copy.claimStaleError}
          </span>
          {refreshFailed && onRetryClaims && (
            <Button type="button" size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={onRetryClaims}>
              {copy.retrySyncAction}
            </Button>
          )}
        </div>
      )}

      <div className="grid gap-3 @md:grid-cols-2 sm:grid-cols-2">
        <div className="grid gap-1.5 rounded-card border border-border-subtle bg-muted/30 p-3 text-xs" data-claim-current-col="">
          <div className="flex items-center justify-between gap-2">
            <span className="text-sm font-semibold text-foreground">{currentName}</span>
            <Badge tone="primary">{copy.claimOnlineCurrentBadge}</Badge>
          </div>
          <div className="text-muted-foreground">{copy.claimFieldStatus}: {claim.currentOnline ? copy.claimStatusOnline : copy.claimStatusOffline}</div>
          <div className="text-muted-foreground">{copy.claimOnlineChannelField}: {currentChName} · {claim.currentType}</div>
          <div className="text-muted-foreground">{copy.claimOnlinePermissionField}: {currentPermLabel}</div>
          <div className="text-muted-foreground">{copy.claimOnlineAccountField}: {claim.currentSelfID || copy.claimOnlineAccountUnknown}</div>
        </div>

        <div className="grid gap-1.5 rounded-card border border-border-subtle bg-muted/30 p-3 text-xs" data-claim-incoming-col="">
          <div className="flex items-center justify-between gap-2">
            <span className="text-sm font-semibold text-foreground">{incomingName}</span>
            <Badge tone="warning">{copy.claimOnlineIncomingBadge}</Badge>
          </div>
          <div className="text-muted-foreground">{copy.claimFieldStatus}: {claim.incomingOnline ? copy.claimStatusOnline : copy.claimStatusOffline}</div>
          <div className="text-muted-foreground">{copy.claimOnlineChannelField}: {incomingChName} · {claim.incomingType}</div>
          <div className="text-muted-foreground">{copy.claimOnlinePermissionField}: {incomingPermLabel}</div>
          <div className="text-muted-foreground">{copy.claimOnlineAccountField}: {claim.incomingSelfID || copy.claimOnlineAccountUnknown}</div>
        </div>
      </div>

      {showReadOnlyDowngradeWarning && (
        <div role="alert" className="flex items-start gap-2 rounded-control border border-warning/35 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
          <AlertTriangle aria-hidden className="mt-0.5 size-3.5 shrink-0 text-warning" />
          <span>{copy.claimOnlineReadOnlyWarning}</span>
        </div>
      )}

      <div className="grid gap-2">
        <span className="text-xs font-semibold text-foreground">{copy.claimOnlineWhichSource}</span>
        <div role="radiogroup" aria-label={copy.claimOnlineWhichSource} className="grid gap-2">
          <button
            type="button"
            role="radio"
            aria-checked={choice === "keep"}
            onClick={() => setChoice("keep")}
            className={cn(
              "grid gap-0.5 rounded-card border p-3 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
              choice === "keep" ? "border-primary bg-hover" : "border-border bg-card hover:bg-hover/60",
            )}
          >
            <span className="text-sm font-medium text-foreground">{formatMessage(copy.claimOnlineKeepTitle, { current: currentName })}</span>
            <span className="text-xs text-muted-foreground">{formatMessage(copy.claimOnlineKeepHint, { incoming: incomingName })}</span>
          </button>

          <button
            type="button"
            role="radio"
            aria-checked={choice === "take_over"}
            onClick={() => setChoice("take_over")}
            className={cn(
              "grid gap-0.5 rounded-card border p-3 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
              choice === "take_over" ? "border-primary bg-hover" : "border-border bg-card hover:bg-hover/60",
            )}
          >
            <span className="text-sm font-medium text-foreground">{formatMessage(copy.claimOnlineSwitchTitle, { incoming: incomingName })}</span>
            <span className="text-xs text-muted-foreground">
              {copy.claimOnlineSwitchHint}
              {impactSummary ? ` (${impactSummary})` : ""}
            </span>
          </button>
        </div>
      </div>

      {needsAck && (
        <label className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
          <Checkbox
            checked={unverifiableAck}
            onCheckedChange={(val) => setUnverifiableAck(Boolean(val))}
            className="mt-0.5"
          />
          <span>{copy.claimAccountUnverifiableHint} {copy.claimUnverifiableAck}</span>
        </label>
      )}

      {resolve.error && !hasStale && <ErrorState error={resolve.error} />}

      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={resolve.isPending || waitingRefresh || refreshFailed}
          onClick={() => {
            setStaleRevision(undefined);
            resolve.mutate(
              [{ claim, action: "ignore" }],
              { onSuccess: () => toast.success(copy.claimIgnoredToast) },
            );
          }}
        >
          {copy.claimOnlineIgnoreAction}
        </Button>
        <Button
          type="button"
          size="sm"
          disabled={resolve.isPending || waitingRefresh || refreshFailed || (needsAck && !unverifiableAck)}
          onClick={() => {
            setStaleRevision(undefined);
            resolve.mutate(
              [{ claim, action: choice }],
              { onSuccess: () => toast.success(choice === "keep" ? copy.claimKeptToast : copy.claimResolvedToast) },
            );
          }}
        >
          {choice === "keep"
            ? copy.claimOnlineKeepAction
            : formatMessage(copy.claimOnlineSwitchAction, { incoming: incomingName })}
        </Button>
      </div>
    </section>
  );
}

function IncompatibleClaimCard({
  claim,
  remoteID,
  claimsFetching,
  claimsError,
  onRetryClaims,
}: {
  claim: ChannelOwnershipClaim;
  remoteID: string;
  claimsFetching?: boolean;
  claimsError?: unknown;
  onRetryClaims?: () => void;
}) {
  const copy = useRemotesCopy();
  const [staleRevision, setStaleRevision] = useState<number | undefined>();
  const resolve = useResolveClaimMutation(remoteID, (staleMap) => {
    if (claim.id && staleMap[claim.id] !== undefined) {
      setStaleRevision(staleMap[claim.id]);
    }
  });
  const hasStale = staleRevision !== undefined;
  const stillStaleRev = hasStale && (claim.revision ?? 0) === staleRevision;
  const waitingRefresh = hasStale && (Boolean(claimsFetching) || stillStaleRev);
  const refreshFailed = hasStale && !claimsFetching && (Boolean(claimsError) || stillStaleRev);

  const isTypeMismatch = claim.kind === "type_mismatch";
  const currentName = claim.currentMorningName || claim.currentMorningID || "";
  const incomingName = claim.incomingMorningName || claim.incomingMorningID || "";
  const incomingChannelName = claim.incomingDisplayName || claim.incomingName || claim.channelID || "";
  const isLocalConflict = Boolean(claim.currentMorningID && claim.currentMorningID === claim.incomingMorningID);

  const steps = [
    formatMessage(copy.claimFixStep1, { device: incomingName, name: incomingChannelName }),
    copy.claimFixStep2,
    copy.claimFixStep3,
  ];

  return (
    <section className="grid gap-4 rounded-card border border-destructive/30 bg-card p-4">
      <div className="flex items-start gap-2">
        <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-destructive" />
        <div className="grid gap-1">
          <h3 className="text-sm font-semibold text-foreground">{copy.claimIncompatibleTitle}</h3>
          <p className="text-xs text-muted-foreground">
            {formatMessage(copy.claimIncompatibleDesc, { channelID: claim.channelID || "" })}
          </p>
        </div>
      </div>

      {hasStale && (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-warning/30 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
          <span>
            {claimsFetching
              ? copy.claimStaleRefreshing
              : refreshFailed
                ? copy.claimStaleRefreshFailed
                : copy.claimStaleError}
          </span>
          {refreshFailed && onRetryClaims && (
            <Button type="button" size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={onRetryClaims}>
              {copy.retrySyncAction}
            </Button>
          )}
        </div>
      )}

      <Table>
        <thead>
          <tr>
            <Th>{copy.claimCompareField}</Th>
            <Th>{copy.claimInUseCol}</Th>
            <Th>{copy.claimIncomingCol}</Th>
          </tr>
        </thead>
        <tbody>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimRowChannel}</Td>
            <Td className="text-xs font-mono">{claim.channelID}</Td>
            <Td className="text-xs font-medium">{incomingChannelName}</Td>
          </tr>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimRowType}</Td>
            <Td className="text-xs">{claim.currentType}</Td>
            <Td className="text-xs">{claim.incomingType}</Td>
          </tr>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimRowAccount}</Td>
            <Td className="text-xs font-mono">{claim.currentSelfID || copy.claimOnlineAccountUnknown}</Td>
            <Td className="text-xs font-mono">{claim.incomingSelfID || copy.claimOnlineAccountUnknown}</Td>
          </tr>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimRowSource}</Td>
            <Td className="text-xs">{currentName}</Td>
            <Td className="text-xs">{incomingName}</Td>
          </tr>
          <tr>
            <Td className="text-xs font-medium text-muted-foreground">{copy.claimRowVerdict}</Td>
            <Td className="text-xs"><Badge tone="neutral">{copy.claimVerdictKeep}</Badge></Td>
            <Td className="text-xs">
              <Badge tone="danger">
                {isTypeMismatch ? copy.claimVerdictTypeMismatch : copy.claimVerdictAccountMismatch}
              </Badge>
            </Td>
          </tr>
        </tbody>
      </Table>

      <div className="grid gap-1 rounded-card border border-border-subtle bg-muted/40 px-3 py-2.5 text-xs text-muted-foreground">
        <span className="font-medium text-foreground">{copy.claimHowToFix}</span>
        <ol className="grid list-decimal gap-1 pl-4">
          {steps.map((step) => <li key={step}>{step}</li>)}
        </ol>
      </div>

      {resolve.error && !hasStale && <ErrorState error={resolve.error} />}

      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={async () => {
            try {
              await copyTextToClipboard(steps.join("\n"));
              toast.success(copy.copiedInstructions);
            } catch {
              toast.error(shared.copyFailed);
            }
          }}
        >
          <Copy aria-hidden className="size-3.5" />
          {copy.copyInstructions}
        </Button>
        {isLocalConflict && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={resolve.isPending || waitingRefresh || refreshFailed}
            onClick={() => {
              setStaleRevision(undefined);
              resolve.mutate(
                [{ claim, action: "assign_new_id" }],
                {
                  onSuccess: (res) =>
                    toast.success(
                      formatMessage(copy.claimAssignedNewIDToast, { id: res.results[0]?.assignedChannelID || "" }),
                    ),
                },
              );
            }}
          >
            {copy.claimAssignNewID}
          </Button>
        )}
        <Button
          type="button"
          size="sm"
          disabled={resolve.isPending || waitingRefresh || refreshFailed}
          onClick={() => {
            setStaleRevision(undefined);
            resolve.mutate(
              [{ claim, action: "ignore" }],
              { onSuccess: () => toast.success(copy.claimIgnoredToast) },
            );
          }}
        >
          {copy.claimIgnoreChannel}
        </Button>
      </div>
    </section>
  );
}

/** OwnershipClaimsPanel groups and renders pending channel ownership conflicts inline for a remote device. */
export function OwnershipClaimsPanel({
  claims,
  remoteID,
  claimsFetching,
  claimsError,
  onRetryClaims,
}: {
  claims: ChannelOwnershipClaim[];
  remoteID: string;
  claimsFetching?: boolean;
  claimsError?: unknown;
  onRetryClaims?: () => void;
}) {
  if (claims.length === 0) return null;

  const replacementGroups = new Map<string, ChannelOwnershipClaim[]>();
  const bothOnline: ChannelOwnershipClaim[] = [];
  const incompatible: ChannelOwnershipClaim[] = [];

  for (const claim of claims) {
    if (claim.kind === "replacement" || claim.kind === "moved_to_local") {
      const groupKey = `${claim.currentMorningID ?? ""}->${claim.incomingMorningID ?? ""}`;
      const bucket = replacementGroups.get(groupKey) ?? [];
      bucket.push(claim);
      replacementGroups.set(groupKey, bucket);
    } else if (claim.kind === "both_online") {
      bothOnline.push(claim);
    } else {
      incompatible.push(claim);
    }
  }

  return (
    <div className="grid gap-4">
      {[...replacementGroups.entries()].map(([groupKey, groupClaims]) => (
        <ReplacementClaimGroup
          key={groupKey}
          claims={groupClaims}
          remoteID={remoteID}
          claimsFetching={claimsFetching}
          claimsError={claimsError}
          onRetryClaims={onRetryClaims}
        />
      ))}
      {bothOnline.map((claim) => (
        <BothOnlineClaimCard
          key={claim.id}
          claim={claim}
          remoteID={remoteID}
          claimsFetching={claimsFetching}
          claimsError={claimsError}
          onRetryClaims={onRetryClaims}
        />
      ))}
      {incompatible.map((claim) => (
        <IncompatibleClaimCard
          key={claim.id}
          claim={claim}
          remoteID={remoteID}
          claimsFetching={claimsFetching}
          claimsError={claimsError}
          onRetryClaims={onRetryClaims}
        />
      ))}
    </div>
  );
}
