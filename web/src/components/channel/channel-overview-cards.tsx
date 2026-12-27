import { useQuery } from "@tanstack/react-query";
import { Copy } from "lucide-react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { StatusBadge } from "@/components/common";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { client, unwrap, type Channel, type Schemas } from "@/lib/api";
import { channelKeys } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { useLocalAgents, useToggleLocalAgent } from "@/lib/local-agents";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { shared } from "@/locales/shared";

async function copyText(value: string) {
  try {
    await copyTextToClipboard(value);
    toast.success(liveCopy(() => channelsText.copied));
  } catch {
    toast.error(liveCopy(() => shared.copyFailed));
  }
}

/** ChannelTasksCard polls and displays live background tasks reported by a Channel. */
export function ChannelTasksCard({ channelID, online }: { channelID: string; online: boolean }) {
  const tasks = useQuery({
    queryKey: channelKeys.tasks(channelID),
    enabled: online,
    queryFn: () => unwrap<Schemas["http.ChannelTasksResp"]>(client.GET("/api/v1/channels/{channelID}/tasks", { params: { path: { channelID } } })),
    refetchInterval: online ? 2000 : false,
    refetchIntervalInBackground: false,
  });

  const items = online ? (tasks.data?.items ?? []) : [];

  return (
    <div className="flex flex-col gap-2 rounded-card border bg-card p-3.5">
      <div className="flex items-center justify-between gap-2">
        <h2 className="text-xs font-medium text-muted-foreground">{channelsText.currentTasks}</h2>
        {items.length > 0 && <Badge>{items.length}</Badge>}
      </div>
      {!online ? (
        <p className="text-sm text-muted-foreground">{channelsText.idleNoBackgroundTasks}</p>
      ) : tasks.isPending ? (
        <Skeleton className="h-10" />
      ) : tasks.error ? (
        <LoadError resource="channelTasks" error={tasks.error} onRetry={() => tasks.refetch()} />
      ) : !items.length ? (
        <p className="text-sm text-muted-foreground">{channelsText.noTasks}</p>
      ) : (
        <ul aria-label={channelsText.currentTasks} className="space-y-2.5 text-sm">
          {items.map((task) => {
            const pct = task.progress && task.progress.total && task.progress.total > 0
              ? Math.min(100, Math.round((task.progress.current / task.progress.total) * 100))
              : undefined;
            return (
              <li key={task.id} className="space-y-1">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="truncate font-medium text-foreground">{task.title}</span>
                  <StatusBadge status={task.state === "cancelled" ? "canceled" : task.state} />
                  <Badge>{task.type}</Badge>
                </div>
                {task.progress && (
                  <div className="space-y-1">
                    <div className="h-1.5 w-full overflow-hidden rounded-pill bg-muted">
                      {pct !== undefined ? (
                        <div className="h-full rounded-pill bg-primary transition-all" style={{ width: `${pct}%` }} />
                      ) : (
                        <div className="h-full w-1/3 animate-pulse rounded-pill bg-primary/60" />
                      )}
                    </div>
                    <p className="text-xs text-muted-foreground tabular">
                      {task.progress.current}{task.progress.total == null ? "" : ` / ${task.progress.total}`}{task.progress.unit ? ` ${task.progress.unit}` : ""}
                    </p>
                  </div>
                )}
                {task.message && <p className="break-words text-xs text-muted-foreground">{task.message}</p>}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

/** LocalAgentOverviewPanel displays local collection source path, toggle, and recovery actions for built-in coding agent Channels. */
export function LocalAgentOverviewPanel({ channel }: { channel: Channel }) {
  const agents = useLocalAgents();
  const toggle = useToggleLocalAgent();
  const item = agents.data?.items.find((entry) => entry.channelType === channel.type);

  if (!item) return null;
  const busy = toggle.isPending && toggle.variables?.agent === item.agent;

  return (
    <div className="rounded-card border bg-card p-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <ChannelIcon type={item.channelType} icon={channel.icon} size={18} tone="tinted" />
          <div className="min-w-0">
            <h2 className="text-sm font-medium text-foreground">{channelsText.localCollection}</h2>
            {item.sourcePath && (
              <div className="mt-0.5 flex items-center gap-1.5">
                <span className="truncate font-mono text-xs text-muted-foreground" title={item.sourcePath}>{item.sourcePath}</span>
                <button
                  type="button"
                  aria-label={channelsText.copyPath}
                  onClick={() => copyText(item.sourcePath!)}
                  className="shrink-0 rounded p-0.5 text-muted-foreground hover:bg-hover hover:text-foreground"
                >
                  <Copy className="size-3" aria-hidden />
                </button>
              </div>
            )}
          </div>
        </div>
        <Switch
          aria-label={formatMessage(channelsText.localAgentSwitch, { name: item.title })}
          checked={item.enabled}
          disabled={!item.supported || busy}
          onCheckedChange={(enabled) => toggle.mutate({ agent: item.agent, enabled })}
        />
      </div>
      {!item.enabled && (
        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-control bg-muted/60 px-3 py-2 text-xs text-muted-foreground">
          <span>{channelsText.localCollectionDisabledHint}</span>
          <Button type="button" size="sm" variant="outline" disabled={!item.supported || busy} onClick={() => toggle.mutate({ agent: item.agent, enabled: true })}>
            {channelsText.reEnable}
          </Button>
        </div>
      )}
      {item.processError && (
        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-control bg-destructive-soft/50 px-3 py-2 text-xs text-destructive">
          <span className="break-words">{item.processError}</span>
          {item.enabled && item.processState === "failed" && (
            <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => toggle.mutate({ agent: item.agent, enabled: true })}>
              {channelsText.retryStart}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
