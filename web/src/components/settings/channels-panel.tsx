import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  AlertTriangle,
  ArrowRight,
  ArrowUpRight,
  Cable,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  KeyRound,
  Plus,
  Terminal,
  Trash2,
  Wifi,
} from "lucide-react";
import { useMemo, useRef, useState, type MouseEvent } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { StatusBadge } from "@/components/common";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, Code, EmptyState, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Checkbox, Switch } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { adminAPIKeysSummaryQuery } from "@/lib/admin-queries";
import { ApiError, client, errorMessage, unwrap, type Channel, type Schemas } from "@/lib/api";
import { useSession } from "@/lib/auth";
import {
  channelKeys,
  channelLabel,
  channelSourceDeviceName,
  clearChannelDeleteGuard,
  invalidateDirectoryAndEntityCaches,
  markChannelDeleted,
  markChannelDeleting,
  useChannels,
  useChannelsLive,
  useRestoredChannelNotice,
} from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { morningQuery } from "@/lib/instance";
import { isLocalAgentChannelType, useLocalAgents, useToggleLocalAgent, type LocalAgent } from "@/lib/local-agents";
import {
  channelClaimsQuery,
  isLocalRestoreClaim,
  isRemoteConnected,
  remoteDisplayName,
  remoteKeys,
  remotesListQuery,
  type ChannelOwnershipClaim,
  type RemoteDevice,
} from "@/lib/remotes";
import { formatRelative } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

function localAgentStatusText(item: LocalAgent): string {
  if (!item.supported) return channelsText.unsupportedOnOS;
  if (!item.enabled) return channelsText.notEnabled;
  const labels: Record<string, string> = {
    stopped: channelsText.stopped,
    starting: channelsText.starting,
    online: channelsText.online,
    restarting: channelsText.restarting,
    failed: channelsText.failedToStart,
  };
  return labels[item.processState] ?? channelsText.offline;
}

function isInteractiveRowTarget(target: EventTarget | null): boolean {
  return target instanceof Element && Boolean(target.closest('a, button, input, [role="switch"], [role="button"]'));
}

function LocalAgentsControl() {
  const navigate = useNavigate();
  const state = useLocalAgents();
  const toggle = useToggleLocalAgent();
  const items = state.data?.items ?? [];
  const pendingAgent = toggle.isPending ? toggle.variables?.agent : undefined;

  return (
    <section className="grid gap-2" data-channels-group="local-agents">
      <div className="grid gap-0.5 px-0.5">
        <h2 className="text-xs font-medium text-muted-foreground">{channelsText.localAgentSessions}</h2>
        <p className="text-xs text-muted-foreground">{channelsText.whenOnMorningReadsThe}</p>
      </div>
      {state.error ? (
        <LoadError resource="collector" error={state.error} onRetry={() => state.refetch()} />
      ) : state.isPending ? (
        <Skeleton className="h-36" />
      ) : (
        <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
          {items.map((item) => {
            const busy = pendingAgent === item.agent;
            const statusText = localAgentStatusText(item);
            const channelID = item.channelID || "";
            const hasChannel = Boolean(channelID);
            const onRowClick = (event: MouseEvent<HTMLDivElement>) => {
              if (!hasChannel || isInteractiveRowTarget(event.target)) return;
              void navigate({ to: "/channels/$channelID/info", params: { channelID } });
            };
            return (
              <div
                key={item.agent}
                onClick={hasChannel ? onRowClick : undefined}
                className={
                  hasChannel
                    ? "grid gap-2 px-3.5 py-2.5 transition-colors hover:bg-hover/40 cursor-pointer"
                    : "grid gap-2 px-3.5 py-2.5"
                }
              >
                <div className="flex items-center justify-between gap-3">
                  <div className="flex min-w-0 flex-1 items-start gap-2.5">
                    <ChannelIcon type={item.channelType} size={18} tone="tinted" className="mt-0.5 shrink-0" />
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2">
                        {hasChannel ? (
                          <>
                            <Link
                              to="/channels/$channelID/info"
                              params={{ channelID }}
                              className="truncate text-sm font-medium text-foreground hover:underline"
                            >
                              {item.title}
                            </Link>
                            <CopyableChannelID id={channelID} />
                          </>
                        ) : (
                          <span className="truncate text-sm font-medium text-foreground">{item.title}</span>
                        )}
                      </div>
                      <div className="truncate text-xs text-muted-foreground" title={item.sourcePath || undefined}>
                        {item.available && item.sourcePath ? (
                          <span className="font-mono">{item.sourcePath}</span>
                        ) : (
                          <span>{channelsText.notDetected}</span>
                        )}
                      </div>
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2.5">
                    {item.enabled && item.online ? (
                      <StatusBadge status="online" />
                    ) : (
                      <span
                        className={
                          item.enabled && item.processState === "failed"
                            ? "text-xs text-destructive whitespace-nowrap"
                            : "text-xs text-muted-foreground whitespace-nowrap"
                        }
                      >
                        {statusText}
                      </span>
                    )}
                    <Switch
                      aria-label={formatMessage(channelsText.localAgentSwitch, { name: item.title })}
                      checked={item.enabled}
                      disabled={!item.supported || busy}
                      onCheckedChange={(enabled) => toggle.mutate({ agent: item.agent, enabled })}
                    />
                    {hasChannel ? (
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        asChild
                        aria-label={formatMessage(channelsText.openChannelAction, { name: item.title })}
                        title={channelsText.openChannel}
                      >
                        <Link to="/channels/$channelID" params={{ channelID }}>
                          <ArrowUpRight className="size-4 text-muted-foreground" aria-hidden />
                        </Link>
                      </Button>
                    ) : (
                      <span className="size-7 shrink-0" aria-hidden />
                    )}
                  </div>
                </div>
                {item.processError && (
                  <div className="flex flex-wrap items-center gap-2 pl-7 text-xs text-destructive">
                    <span className="break-words">{item.processError}</span>
                    {item.enabled && item.processState === "failed" && (
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={busy}
                        onClick={() => toggle.mutate({ agent: item.agent, enabled: true })}
                      >
                        {channelsText.retryStart}
                      </Button>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}

function ExternalChannelOnboarding({
  expanded,
  onExpandedChange,
}: {
  expanded: boolean;
  onExpandedChange: (next: boolean) => void;
}) {
  const [generatedKey, setGeneratedKey] = useState<string>();

  const generate = useMutation({
    mutationFn: async () => {
      const now = new Date();
      const stamp = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, "0")}-${String(now.getDate()).padStart(2, "0")} ${String(now.getHours()).padStart(2, "0")}:${String(now.getMinutes()).padStart(2, "0")}`;
      const created = await unwrap<Schemas["http.APIKeyResp"]>(
        client.POST("/api/v1/apikeys", {
          body: {
            name: `Channel connector (${stamp})`,
            admin: false,
            channelAccess: true,
            allChannels: false,
            allChannelsReadOnly: false,
            channelPermissions: [],
            morningAccess: false,
            workspaceRead: false,
            status: 1,
          },
        }),
      );
      return created.key ?? "";
    },
    onSuccess: (key) => {
      setGeneratedKey(key);
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const copyValue = async (value: string) => {
    try {
      await copyTextToClipboard(value);
      toast.success(liveCopy(() => channelsText.copied));
    } catch {
      toast.error(liveCopy(() => shared.copyFailed));
    }
  };

  const origin = typeof window !== "undefined" ? window.location.origin : "http://127.0.0.1:5031";
  const envSnippet = `MORNING_URL=${origin}\nMORNING_API_KEY=${generatedKey || "<registration-key>"}`;

  return (
    <div className="rounded-card border border-border-subtle bg-card">
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => onExpandedChange(!expanded)}
        className="flex w-full items-center justify-between gap-2 px-3.5 py-2.5 text-left transition-colors hover:bg-hover/60"
      >
        <div className="flex min-w-0 items-center gap-2">
          <KeyRound className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          <span className="text-sm font-medium text-foreground">{channelsText.connectExternalChannel}</span>
        </div>
        {expanded ? <ChevronDown className="size-4 shrink-0 text-muted-foreground" aria-hidden /> : <ChevronRight className="size-4 shrink-0 text-muted-foreground" aria-hidden />}
      </button>
      {expanded && (
        <div className="grid gap-3 border-t border-border-subtle px-3.5 py-3 text-xs">
          <p className="text-muted-foreground">{channelsText.connectExternalChannelDesc}</p>
          <p className="rounded-control bg-muted/50 px-2.5 py-2 font-mono text-[11px] text-muted-foreground">
            {channelsText.localSocketHint}
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" size="sm" variant="outline" disabled={generate.isPending} onClick={() => generate.mutate()}>
              {generate.isPending && <Spinner className="size-3.5" />}
              {channelsText.generateRegistrationKey}
            </Button>
            <Button asChild size="sm" variant="ghost">
              <Link to="/admin/apikeys">{channelsText.manageApiKeys}</Link>
            </Button>
          </div>
          {generatedKey && (
            <div className="grid gap-2 rounded-control border border-success/30 bg-success-soft/40 p-2.5">
              <p className="text-[11px] text-muted-foreground">{channelsText.registrationKeyOnce}</p>
              <div className="flex items-center gap-2">
                <code className="min-w-0 flex-1 truncate rounded bg-background px-2 py-1 font-mono text-xs text-foreground">
                  {generatedKey}
                </code>
                <Button type="button" size="sm" variant="outline" className="shrink-0 whitespace-nowrap" onClick={() => copyValue(generatedKey)}>
                  <Copy className="size-3.5" aria-hidden />
                  {channelsText.copyKey}
                </Button>
              </div>
              <div className="grid gap-1">
                <span className="text-[11px] font-medium text-muted-foreground">{channelsText.adapterEnvExample}</span>
                <Code>{envSnippet}</Code>
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

type AssignedIDReceipt = {
  incomingName: string;
  existingName: string;
  oldID: string;
  newID: string;
};

function RestoreIDConflictSection({
  claims,
  channels,
}: {
  claims: ChannelOwnershipClaim[];
  channels: Channel[];
}) {
  const queryClient = useQueryClient();
  const [assignedReceipt, setAssignedReceipt] = useState<AssignedIDReceipt | null>(null);
  const [unverifiableAckByID, setUnverifiableAckByID] = useState<Record<string, boolean>>({});

  const resolveClaim = useMutation({
    mutationFn: async ({ claim, action }: { claim: ChannelOwnershipClaim; action: "assign_new_id" | "take_over" }) => {
      if (!claim.id) throw new Error("Missing claim ID");
      const resolved = await unwrap<ChannelOwnershipClaim>(
        client.POST("/api/v1/channel-claims/{id}/resolve", {
          params: { path: { id: claim.id } },
          body: { action, revision: claim.revision },
        }),
      );
      return { claim, action, resolved };
    },
    onSuccess: ({ claim, action, resolved }) => {
      const existing = channels.find((c) => c.id === claim.channelID);
      const existingName = existing ? channelLabel(existing) : claim.currentDisplayName || claim.currentName || claim.channelID || "";
      const incomingName = claim.incomingDisplayName || claim.incomingName || claim.channelID || "";
      if (action === "assign_new_id") {
        const newID = resolved.assignedChannelID || "";
        if (newID) {
          setAssignedReceipt({
            incomingName,
            existingName,
            oldID: claim.channelID ?? "",
            newID,
          });
        }
        toast.success(liveCopy(() => formatMessage(channelsText.reassignIDSuccess, { id: newID || claim.channelID || "" })));
      } else {
        toast.success(liveCopy(() => formatMessage(channelsText.restoreIdRestoredBanner, { name: incomingName, channelID: claim.channelID || "" })));
      }
      void queryClient.invalidateQueries({ queryKey: remoteKeys.claims("pending") });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      invalidateDirectoryAndEntityCaches(queryClient);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  if (claims.length === 0 && !assignedReceipt) return null;

  const assignedChannelOnline = assignedReceipt
    ? Boolean(channels.find((c) => c.id === assignedReceipt.newID)?.online)
    : false;

  return (
    <div className="grid gap-3">
      {assignedReceipt && (
        <div
          role="status"
          data-restore-id-assigned=""
          className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-success/35 bg-success-soft/50 px-3.5 py-2.5 text-xs"
        >
          <div className="flex min-w-0 items-start gap-2">
            <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" aria-hidden />
            <div className="grid gap-0.5">
              <span className="font-medium text-foreground">
                {formatMessage(
                  assignedChannelOnline ? channelsText.restoreIdAssignedOnlineNote : channelsText.restoreIdAssignedPendingNote,
                  {
                    newID: assignedReceipt.newID,
                    oldID: assignedReceipt.oldID,
                    existing: assignedReceipt.existingName,
                  },
                )}
              </span>
            </div>
          </div>
          <Button size="sm" variant="outline" asChild>
            <Link to="/channels/$channelID/info" params={{ channelID: assignedReceipt.newID }}>
              {channelsText.channelInfo}
            </Link>
          </Button>
        </div>
      )}

      {claims.map((claim) => {
        const claimKey = claim.id ?? claim.channelID ?? "";
        const existing = channels.find((c) => c.id === claim.channelID);
        const existingName = existing ? channelLabel(existing) : claim.currentDisplayName || claim.currentName || claim.channelID || "";
        const incomingName = claim.incomingDisplayName || claim.incomingName || claim.channelID || "";
        const isTypeMismatch = claim.kind === "type_mismatch";
        const isAccountMismatch = claim.kind === "account_mismatch";
        const isUnverifiable = Boolean(claim.selfIDUnverifiable);
        const canTakeOver = claim.kind === "moved_to_local" || claim.kind === "replacement" || claim.kind === "both_online";
        const reasonText = isTypeMismatch
          ? channelsText.restoreIdDifferentType
          : isAccountMismatch
            ? channelsText.restoreIdDifferentAccount
            : isUnverifiable
              ? formatMessage(channelsText.restoreIdUnverifiable, { channelID: claim.channelID ?? "" })
              : formatMessage(channelsText.restoreIdSameAccount, { channelID: claim.channelID ?? "" });
        const acked = Boolean(unverifiableAckByID[claimKey]);

        return (
          <section
            key={claimKey}
            data-restore-id-claim={claimKey}
            className="grid gap-3 rounded-card border border-warning/40 bg-warning-soft/30 p-4"
          >
            <div className="flex items-start gap-2.5">
              <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
              <div className="grid gap-0.5">
                <h2 className="text-sm font-semibold text-foreground">
                  {formatMessage(channelsText.restoreIdClaimTitle, {
                    name: incomingName,
                    channelID: claim.channelID ?? "",
                  })}
                </h2>
                <p className="text-xs text-muted-foreground">{channelsText.restoreIdClaimDesc}</p>
              </div>
            </div>

            <div className="overflow-x-auto rounded-control border border-border-subtle bg-card">
              <table className="w-full border-collapse text-left text-xs">
                <thead className="border-b border-border-subtle bg-muted/40 text-muted-foreground">
                  <tr>
                    <th className="px-3 py-1.5 font-medium whitespace-nowrap" />
                    <th className="px-3 py-1.5 font-medium whitespace-nowrap">{channelsText.restoreIdColInUse}</th>
                    <th className="px-3 py-1.5 font-medium whitespace-nowrap">{channelsText.restoreIdColIncoming}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border-subtle">
                  <tr>
                    <th className="px-3 py-1.5 font-medium text-muted-foreground whitespace-nowrap">{channelsText.restoreIdRowChannel}</th>
                    <td className="px-3 py-1.5 text-foreground">{existingName}</td>
                    <td className="px-3 py-1.5 text-foreground">{incomingName}</td>
                  </tr>
                  <tr>
                    <th className="px-3 py-1.5 font-medium text-muted-foreground whitespace-nowrap">{channelsText.restoreIdRowType}</th>
                    <td className="px-3 py-1.5 font-mono text-muted-foreground">{claim.currentType || existing?.type || "—"}</td>
                    <td className="px-3 py-1.5 font-mono text-muted-foreground">{claim.incomingType || "—"}</td>
                  </tr>
                  <tr>
                    <th className="px-3 py-1.5 font-medium text-muted-foreground whitespace-nowrap">{channelsText.restoreIdRowSelfID}</th>
                    <td className="px-3 py-1.5 font-mono text-muted-foreground">{claim.currentSelfID || existing?.selfID || "—"}</td>
                    <td className="px-3 py-1.5 font-mono text-muted-foreground">{claim.incomingSelfID || "—"}</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <p className="text-xs text-muted-foreground">{reasonText}</p>

            {canTakeOver && isUnverifiable && (
              <label className="flex items-start gap-2 rounded-control border border-warning/35 bg-warning-soft/50 px-3 py-2 text-xs text-foreground">
                <Checkbox
                  checked={acked}
                  onCheckedChange={(checked) =>
                    setUnverifiableAckByID((prev) => ({ ...prev, [claimKey]: Boolean(checked) }))
                  }
                  className="mt-0.5"
                />
                <span>{channelsText.restoreIdUnverifiableAck}</span>
              </label>
            )}

            <div className="flex flex-wrap items-center justify-end gap-2">
              {claim.channelID && (
                <Button size="sm" variant="outline" asChild>
                  <Link to="/channels/$channelID/info" params={{ channelID: claim.channelID }}>
                    {formatMessage(channelsText.restoreIdViewExisting, { name: existingName })}
                  </Link>
                </Button>
              )}
              {canTakeOver && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={resolveClaim.isPending || (isUnverifiable && !acked)}
                  onClick={() => resolveClaim.mutate({ claim, action: "take_over" })}
                >
                  {formatMessage(channelsText.restoreIdConfirmTakeOver, { channelID: claim.channelID ?? "" })}
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                disabled={resolveClaim.isPending}
                onClick={() => resolveClaim.mutate({ claim, action: "assign_new_id" })}
              >
                {resolveClaim.isPending && <Spinner className="size-3.5" />}
                {channelsText.restoreIdUseNewID}
              </Button>
            </div>
          </section>
        );
      })}
    </div>
  );
}

function remoteDirectorySummary(channel: Channel): string | undefined {
  const conn = channel.source?.connectionState;
  const ds = channel.directoryState;
  if (conn === "disconnected") return channelsText.dirDisconnected;
  if (ds?.status === "syncing") return channelsText.dirSyncing;
  if (ds?.status === "queued") return channelsText.dirQueued;
  if (ds?.status === "waiting_owner" || conn === "owner_offline") return channelsText.dirWaitingOwner;
  if (ds?.status === "error") return channelsText.dirSyncError;
  if (ds?.lastSyncedAt) {
    const rel = formatRelative(ds.lastSyncedAt);
    return rel ? formatMessage(channelsText.dirSyncedAgo, { time: rel }) : channelsText.dirSynced;
  }
  if (ds?.status === "synced") return channelsText.dirSynced;
  return undefined;
}

function CopyableChannelID({ id }: { id: string }) {
  const copy = async () => {
    try {
      await copyTextToClipboard(id);
      toast.success(liveCopy(() => channelsText.copied));
    } catch {
      toast.error(liveCopy(() => shared.copyFailed));
    }
  };
  return (
    <span className="inline-flex items-center gap-1 rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
      <span>{id}</span>
      <button
        type="button"
        title={channelsText.copy}
        aria-label={`${channelsText.copy} ${id}`}
        onClick={(e) => {
          e.stopPropagation();
          void copy();
        }}
        className="rounded p-0.5 text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
      >
        <Copy className="size-3" aria-hidden />
      </button>
    </span>
  );
}

function ChannelOverviewRow({
  channel,
  subtitleParts,
}: {
  channel: Channel;
  subtitleParts: string[];
}) {
  const navigate = useNavigate();
  const label = channelLabel(channel);
  const statusNode = channel.disabled || (channel.remote && channel.enablement === "disabled") ? (
    <Badge tone="neutral" className="whitespace-nowrap">{channelsText.disabled}</Badge>
  ) : channel.remote && channel.enablement === "undecided" ? (
    <Badge tone="neutral" className="whitespace-nowrap">{channelsText.notEnabledBadge}</Badge>
  ) : channel.ownershipState === "pending_claim" ? (
    <Badge tone="warning" className="whitespace-nowrap">{channelsText.pendingConfirmation}</Badge>
  ) : channel.processState === "failed" ? (
    <span className="text-xs text-destructive whitespace-nowrap" title={channel.processError}>
      {channelsText.failedToStart}
    </span>
  ) : (
    <StatusBadge status={channel.online ? "online" : "offline"} />
  );

  return (
    <div
      onClick={(event) => {
        if (isInteractiveRowTarget(event.target)) return;
        void navigate({ to: "/channels/$channelID/info", params: { channelID: channel.id } });
      }}
      className="flex cursor-pointer items-center justify-between gap-3 px-3.5 py-2.5 transition-colors hover:bg-hover/40"
    >
      <div className="flex min-w-0 flex-1 items-start gap-2.5">
        <ChannelIcon type={channel.type} icon={channel.icon} size={18} tone="tinted" className="mt-0.5 shrink-0" />
        <div className="min-w-0 flex-1 space-y-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <Link
              to="/channels/$channelID/info"
              params={{ channelID: channel.id }}
              className="truncate text-sm font-medium text-foreground hover:underline"
            >
              {label}
            </Link>
            <CopyableChannelID id={channel.id} />
          </div>
          {subtitleParts.length > 0 && (
            <p className="truncate text-xs text-muted-foreground">
              {subtitleParts.join(" · ")}
            </p>
          )}
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-2">
        {statusNode}
        <Button
          size="icon-sm"
          variant="ghost"
          asChild
          aria-label={formatMessage(channelsText.openChannelAction, { name: label })}
          title={channelsText.openChannel}
        >
          <Link to="/channels/$channelID" params={{ channelID: channel.id }}>
            <ArrowUpRight className="size-4 text-muted-foreground" aria-hidden />
          </Link>
        </Button>
      </div>
    </div>
  );
}

export function ChannelsPanel({
  restoredNotice,
}: {
  restoredNotice?: { name: string; channelID: string };
} = {}) {
  useLocale();
  const { isAdmin } = useSession();
  const queryClient = useQueryClient();
  const [help, setHelp] = useState(false);
  const [externalExpanded, setExternalExpanded] = useState(false);
  const [bulkCleanupTarget, setBulkCleanupTarget] = useState<{ deviceName: string; channels: Channel[] } | null>(null);
  const localAgentsRef = useRef<HTMLDivElement>(null);
  const externalRef = useRef<HTMLDivElement>(null);

  const channels = useChannels(true, { includeDetached: isAdmin });
  useChannelsLive();
  const liveRestoredNotice = useRestoredChannelNotice();
  const effectiveRestoredNotice = restoredNotice ?? liveRestoredNotice;

  const bulkCleanup = useMutation({
    mutationFn: async (target: { deviceName: string; channels: Channel[] }) => {
      const eligible = target.channels.filter((ch) => ch.source?.detachedReason === "source_removed");
      let cleaned = 0;
      let skipped = 0;
      let failed = 0;
      for (const ch of eligible) {
        markChannelDeleting(queryClient, ch.id);
        void queryClient.cancelQueries({ queryKey: channelKeys.detail(ch.id) });
        void queryClient.cancelQueries({ queryKey: channelKeys.directory(ch.id) });
        void queryClient.cancelQueries({ queryKey: channelKeys.tools(ch.id) });
        try {
          await unwrap(
            client.DELETE("/api/v1/channels/{channelID}", {
              params: {
                path: { channelID: ch.id },
                query: { requireDetached: true },
              },
            }),
          );
          markChannelDeleted(queryClient, ch.id);
          cleaned += 1;
        } catch (err) {
          clearChannelDeleteGuard(queryClient, ch.id);
          if (err instanceof ApiError && err.status === 409) {
            skipped += 1;
          } else {
            failed += 1;
          }
        }
      }
      return { cleaned, skipped, failed };
    },
    onSuccess: ({ cleaned, skipped, failed }) => {
      setBulkCleanupTarget(null);
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      invalidateDirectoryAndEntityCaches(queryClient);
      if (failed > 0) {
        toast.error(liveCopy(() => formatMessage(channelsText.bulkCleanupPartialErrorToast, { cleaned, skipped, failed })));
      } else if (cleaned > 0 && skipped > 0) {
        toast.success(liveCopy(() => formatMessage(channelsText.bulkCleanupDoneWithSkippedToast, { cleaned, skipped })));
      } else if (cleaned > 0) {
        toast.success(liveCopy(() => formatMessage(channelsText.bulkCleanupDoneToast, { cleaned })));
      } else if (skipped > 0) {
        toast.info(liveCopy(() => formatMessage(channelsText.bulkCleanupSkippedOnlyToast, { skipped })));
      }
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const morning = useQuery({
    ...morningQuery,
    enabled: isAdmin,
    retry: false,
  });
  const remotesQuery = useQuery({
    ...remotesListQuery(),
    enabled: isAdmin,
    retry: false,
  });
  const keysSummaryQuery = useQuery({
    ...adminAPIKeysSummaryQuery(),
    enabled: isAdmin,
    retry: false,
  });
  const claimsQuery = useQuery({
    ...channelClaimsQuery("pending"),
    enabled: isAdmin,
    retry: false,
  });

  const items = useMemo(() => channels.data ?? [], [channels.data]);
  const remotes = useMemo(() => remotesQuery.data?.items ?? [], [remotesQuery.data]);
  const remoteByID = useMemo(() => new Map(remotes.map((r) => [r.id, r])), [remotes]);
  const localMorningID = morning.data?.id;

  const localRestoreClaims = useMemo(
    () => (claimsQuery.data?.items ?? []).filter((claim) => isLocalRestoreClaim(claim, localMorningID)),
    [claimsQuery.data, localMorningID],
  );

  const sharedTargetsByChannel = useMemo(() => {
    const map = new Map<string, string[]>();
    const keys = keysSummaryQuery.data ?? [];
    const keyByID = new Map(keys.map((k) => [k.id, k]));
    const addTarget = (channelID: string, targetName: string) => {
      const list = map.get(channelID) ?? [];
      if (!list.includes(targetName)) list.push(targetName);
      map.set(channelID, list);
    };
    for (const remote of remotes) {
      if (remote.local) continue;
      const name = remoteDisplayName(remote);
      if (remote.peerAcceptsShares !== false) {
        for (const perm of remote.sharedChannelPermissions ?? []) {
          if (perm.channelID) addTarget(perm.channelID, name);
        }
      }
      if (remote.accessor) {
        const key = keyByID.get(remote.accessor);
        if (key && key.status === 1) {
          if (key.admin || key.allChannels) {
            for (const ch of items) {
              if (!ch.remote) addTarget(ch.id, name);
            }
          } else {
            for (const perm of key.channelPermissions ?? []) {
              if (perm.channelID) addTarget(perm.channelID, name);
            }
          }
        }
      }
    }
    return map;
  }, [items, keysSummaryQuery.data, remotes]);

  const { localChannels, remoteGroups, groupNameCounts } = useMemo(() => {
    const local: Channel[] = [];
    type GroupEntry = {
      key: string;
      deviceID: string;
      linkableDeviceID: string;
      deviceName: string;
      remote?: RemoteDevice;
      detachedKind?: "source_removed" | "withdrawn";
      channels: Channel[];
    };
    const groups = new Map<string, GroupEntry>();
    for (const channel of items) {
      if (!channel.remote) {
        local.push(channel);
        continue;
      }
      const detachedReason = channel.source?.detachedReason;
      if (detachedReason === "source_removed" || detachedReason === "withdrawn") {
        const ownerID = channel.source?.ownerMorningID || channel.morningID || detachedReason;
        const key = `${detachedReason}:${ownerID}`;
        const deviceName = channelSourceDeviceName(channel) || ownerID;
        const existing = groups.get(key);
        if (existing) {
          existing.channels.push(channel);
        } else {
          groups.set(key, {
            key,
            deviceID: ownerID,
            linkableDeviceID: "",
            deviceName,
            detachedKind: detachedReason,
            channels: [channel],
          });
        }
        continue;
      }
      const viaID = channel.source?.viaMorningID || "";
      const deviceID = viaID || channel.source?.ownerMorningID || channel.morningID || "remote";
      const remote = viaID ? remoteByID.get(viaID) : undefined;
      const deviceName = remote ? remoteDisplayName(remote) : (channelSourceDeviceName(channel) || deviceID);
      const key = `active:${deviceID}`;
      const existing = groups.get(key);
      if (existing) {
        existing.channels.push(channel);
      } else {
        groups.set(key, {
          key,
          deviceID,
          linkableDeviceID: viaID,
          deviceName,
          remote,
          channels: [channel],
        });
      }
    }
    local.sort((a, b) => channelLabel(a).localeCompare(channelLabel(b)));
    const sortedGroups = Array.from(groups.values())
      .map((group) => ({
        ...group,
        channels: [...group.channels].sort((a, b) => channelLabel(a).localeCompare(channelLabel(b))),
      }))
      .sort((a, b) => {
        const aDetached = a.detachedKind ? 1 : 0;
        const bDetached = b.detachedKind ? 1 : 0;
        if (aDetached !== bDetached) return aDetached - bDetached;
        return a.deviceName.localeCompare(b.deviceName);
      });
    const counts = new Map<string, number>();
    for (const group of sortedGroups) {
      counts.set(group.deviceName, (counts.get(group.deviceName) ?? 0) + 1);
    }
    return { localChannels: local, remoteGroups: sortedGroups, groupNameCounts: counts };
  }, [items, remoteByID]);

  return (
    <div className="grid gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-xs text-muted-foreground">{channelsText.overviewSubtitle}</p>
        {isAdmin && (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button type="button" size="sm" variant="outline">
                <Plus className="size-3.5" aria-hidden />
                {channelsText.addChannel}
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-64">
              <DropdownMenuItem
                onSelect={() => {
                  localAgentsRef.current?.scrollIntoView?.({ behavior: "smooth", block: "start" });
                }}
              >
                <Terminal className="size-4 shrink-0" aria-hidden />
                <div className="grid gap-0.5">
                  <span className="font-medium text-foreground">{channelsText.addLocalAgentTitle}</span>
                  <span className="text-[11px] text-muted-foreground">{channelsText.addLocalAgentDesc}</span>
                </div>
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => {
                  setExternalExpanded(true);
                  requestAnimationFrame(() => externalRef.current?.scrollIntoView?.({ behavior: "smooth", block: "start" }));
                }}
              >
                <Cable className="size-4 shrink-0" aria-hidden />
                <div className="grid gap-0.5">
                  <span className="font-medium text-foreground">{channelsText.addExternalTitle}</span>
                  <span className="text-[11px] text-muted-foreground">{channelsText.addExternalDesc}</span>
                </div>
              </DropdownMenuItem>
              <DropdownMenuItem asChild>
                <Link to="/admin/remotes">
                  <Wifi className="size-4 shrink-0" aria-hidden />
                  <div className="grid gap-0.5">
                    <span className="font-medium text-foreground">{channelsText.addRemoteTitle}</span>
                    <span className="text-[11px] text-muted-foreground">{channelsText.addRemoteDesc}</span>
                  </div>
                </Link>
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        )}
      </div>

      {effectiveRestoredNotice && (
        <div
          role="status"
          data-restore-id-success=""
          className="flex items-start gap-2 rounded-card border border-success/35 bg-success-soft/50 px-3.5 py-2.5 text-xs"
        >
          <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" aria-hidden />
          <div className="grid gap-0.5">
            <span className="font-medium text-foreground">
              {formatMessage(channelsText.restoreIdRestoredBanner, {
                name: effectiveRestoredNotice.name,
                channelID: effectiveRestoredNotice.channelID,
              })}
            </span>
            <span className="text-muted-foreground">{channelsText.restoreIdRestoredNote}</span>
          </div>
        </div>
      )}

      {isAdmin && <RestoreIDConflictSection claims={localRestoreClaims} channels={items} />}

      {channels.error ? (
        <LoadError resource="channels" error={channels.error} onRetry={() => channels.refetch()} />
      ) : channels.isPending ? (
        <Skeleton className="h-36" />
      ) : !items.length ? (
        <EmptyState
          icon={<Cable />}
          title={channelsText.noChannelsYet}
          description={channelsText.anAdministratorMustGrantChannel}
          action={isAdmin ? (
            <Button size="sm" asChild><Link to="/admin/apikeys">{channelsText.manageApiKeys}</Link></Button>
          ) : (
            <Button size="sm" onClick={() => setHelp(true)}>{channelsText.registrationHelp}</Button>
          )}
        />
      ) : (
        <div className="grid gap-4">
          {localChannels.length > 0 && (
            <section className="grid gap-2" data-channels-group="local">
              <div className="flex items-center justify-between gap-2 px-0.5">
                <h2 className="text-xs font-medium text-muted-foreground">{channelsText.localDeviceGroup}</h2>
              </div>
              <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
                {localChannels.map((channel) => {
                  const isAgent = isLocalAgentChannelType(channel.type);
                  const sharedTo = sharedTargetsByChannel.get(channel.id) ?? [];
                  const subtitleParts = isAgent
                    ? [channelsText.addLocalAgentTitle]
                    : [
                        sharedTo.length > 0
                          ? formatMessage(channelsText.sharedToDevices, { devices: sharedTo.join(", ") })
                          : channelsText.notShared,
                        channel.messageBackupEnabled ? channelsText.messageBackupOn : channelsText.messageBackupOff,
                      ];
                  return (
                    <ChannelOverviewRow
                      key={channel.id}
                      channel={channel}
                      subtitleParts={subtitleParts}
                    />
                  );
                })}
              </div>
            </section>
          )}

          {remoteGroups.map((group) => {
            const isSourceRemoved = group.detachedKind === "source_removed";
            const isWithdrawn = group.detachedKind === "withdrawn";
            const connected = !group.detachedKind && (group.remote ? isRemoteConnected(group.remote) : group.channels.some((c) => c.source?.connectionState !== "disconnected"));
            const unenabledCount = !group.detachedKind && group.remote
              ? Math.max(0, (group.remote.offeredCount ?? 0) - (group.remote.enabledCount ?? 0))
              : 0;
            const duplicateName = (groupNameCounts.get(group.deviceName) ?? 0) > 1;
            const bulkCleanableChannels = isSourceRemoved
              ? group.channels.filter((ch) => ch.source?.detachedReason === "source_removed")
              : [];

            return (
              <section
                key={group.key}
                className="grid gap-2"
                data-channels-group={group.deviceID}
                data-channels-detached={group.detachedKind || undefined}
              >
                <div className="flex flex-wrap items-center justify-between gap-2 px-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-xs font-medium text-foreground">{group.deviceName}</h2>
                    {duplicateName && group.detachedKind && (
                      <code className="font-mono text-[11px] text-muted-foreground">{group.deviceID}</code>
                    )}
                    {isSourceRemoved ? (
                      <Badge tone="warning" className="px-1.5 py-0 text-[10px]">
                        {channelsText.detachedSourceRemovedBadge}
                      </Badge>
                    ) : isWithdrawn ? (
                      <Badge tone="warning" className="px-1.5 py-0 text-[10px]">
                        {channelsText.detachedWithdrawnBadge}
                      </Badge>
                    ) : (
                      <Badge tone={connected ? "success" : "neutral"} className="px-1.5 py-0 text-[10px]">
                        {connected ? channelsText.online : channelsText.offline}
                      </Badge>
                    )}
                    {unenabledCount > 0 && (
                      <span className="text-xs text-muted-foreground">
                        {formatMessage(channelsText.moreNotEnabled, { count: unenabledCount })}
                      </span>
                    )}
                  </div>
                  {isAdmin && isSourceRemoved && bulkCleanableChannels.length > 0 ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-7 px-2.5 text-xs text-destructive"
                      disabled={bulkCleanup.isPending}
                      onClick={() =>
                        setBulkCleanupTarget({
                          deviceName: group.deviceName,
                          channels: bulkCleanableChannels,
                        })
                      }
                    >
                      <Trash2 className="size-3.5" aria-hidden />
                      {formatMessage(channelsText.bulkCleanupOfflineAction, { count: bulkCleanableChannels.length })}
                    </Button>
                  ) : isAdmin && !group.detachedKind && group.linkableDeviceID ? (
                    <Link
                      to="/admin/remotes/$remoteID"
                      params={{ remoteID: group.linkableDeviceID }}
                      className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline whitespace-nowrap"
                    >
                      {channelsText.manageRemote}
                      <ArrowRight className="size-3" aria-hidden />
                    </Link>
                  ) : null}
                </div>
                <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
                  {group.channels.map((channel) => {
                    const parts: string[] = [];
                    if (channel.source?.detachedReason === "withdrawn") {
                      parts.push(channelsText.detachedWithdrawnRowHint);
                    } else if (channel.source?.detachedReason === "source_removed") {
                      parts.push(channelsText.detachedSourceRemovedBadge);
                    } else {
                      const originName = channel.source?.ownerMorningName?.trim();
                      if (originName && originName !== group.deviceName && (channel.source?.hops ?? 1) > 1) {
                        parts.push(formatMessage(channelsText.fromOriginDevice, { origin: originName }));
                      }
                      if (channel.effectivePermission === "read_only") {
                        parts.push(channelsText.readOnly);
                      } else if (channel.effectivePermission === "read_write") {
                        parts.push(channelsText.readWrite);
                      }
                      const dirText = remoteDirectorySummary(channel);
                      if (dirText) parts.push(dirText);
                    }
                    return (
                      <ChannelOverviewRow
                        key={channel.id}
                        channel={channel}
                        subtitleParts={parts}
                      />
                    );
                  })}
                </div>
              </section>
            );
          })}
        </div>
      )}

      {isAdmin && (
        <div ref={localAgentsRef}>
          <LocalAgentsControl />
        </div>
      )}
      {isAdmin && (
        <div ref={externalRef}>
          <ExternalChannelOnboarding expanded={externalExpanded} onExpandedChange={setExternalExpanded} />
        </div>
      )}
      <Dialog open={help} onOpenChange={setHelp}>
        <DialogContent>
          <DialogHeader title={channelsText.registrationHelp} description={channelsText.askAnAdministratorForAn} />
        </DialogContent>
      </Dialog>
      {bulkCleanupTarget && (
        <Dialog
          open
          onOpenChange={(nextOpen) => {
            if (!bulkCleanup.isPending && !nextOpen) setBulkCleanupTarget(null);
          }}
        >
          <DialogContent wide>
            <DialogHeader
              title={formatMessage(channelsText.bulkCleanupTitle, {
                device: bulkCleanupTarget.deviceName,
                count: bulkCleanupTarget.channels.length,
              })}
              description={channelsText.bulkCleanupDesc}
            />
            <div className="grid max-h-64 gap-1.5 overflow-y-auto rounded-card border border-border-subtle bg-muted/25 p-3 text-xs">
              {bulkCleanupTarget.channels.map((ch) => {
                const ds = ch.directoryState;
                const hasAliasOrNote = Boolean(ch.alias?.trim() || ch.comment?.trim());
                return (
                  <div
                    key={ch.id}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-border-subtle bg-card px-2.5 py-2"
                  >
                    <div className="grid min-w-0 gap-0.5">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate font-medium text-foreground">{channelLabel(ch)}</span>
                        <code className="font-mono text-muted-foreground">{ch.id}</code>
                        {ch.enablement === "disabled" && (
                          <Badge tone="neutral" className="px-1.5 py-0 text-[10px]">{channelsText.disabled}</Badge>
                        )}
                        {ch.enablement === "undecided" && (
                          <Badge tone="neutral" className="px-1.5 py-0 text-[10px]">{channelsText.notEnabledBadge}</Badge>
                        )}
                      </div>
                      {hasAliasOrNote && (
                        <span className="text-warning">{channelsText.bulkCleanupAliasWarning}</span>
                      )}
                    </div>
                    <span className="shrink-0 text-muted-foreground tabular">
                      {formatMessage(channelsText.bulkCleanupCacheSummary, {
                        contacts: (ds?.contactsCount ?? 0).toLocaleString(),
                        groups: (ds?.groupsCount ?? 0).toLocaleString(),
                      })}
                    </span>
                  </div>
                );
              })}
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={bulkCleanup.isPending}
                onClick={() => setBulkCleanupTarget(null)}
              >
                {shared.cancel}
              </Button>
              <Button
                type="button"
                variant="destructive"
                disabled={bulkCleanup.isPending}
                onClick={() => bulkCleanup.mutate(bulkCleanupTarget)}
              >
                {bulkCleanup.isPending && <Spinner className="size-3.5" />}
                {formatMessage(channelsText.bulkCleanupConfirm, { count: bulkCleanupTarget.channels.length })}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </div>
  );
}
