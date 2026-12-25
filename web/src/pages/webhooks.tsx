import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Plus, Webhook as WebhookIcon } from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { WebhookFormDrawer } from "@/components/webhook-form";
import {
  client,
  errorMessage,
  unwrap,
  type Automation,
  type Page as ListPage,
  type Webhook,
} from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { useBots } from "@/lib/bots";
import { channelLabel, useChannels } from "@/lib/channels";
import { patternDomains } from "@/lib/event-policy";
import { compact, readAllPages } from "@/lib/query";
import { scopeLabels } from "@/lib/scope-labels";
import { cn } from "@/lib/utils";
import {
  resolveWebhookSessionLabel,
  useUnresolvedScopeSessionNames,
  webhookName,
  webhooksKey,
} from "@/lib/webhooks";
import { eventDisplayLabel } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { webhooksText } from "@/locales/webhooks";

export default function WebhooksPage() {
  useLocale();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [creating, setCreating] = useState(false);

  const listQuery = useQuery({
    queryKey: webhooksKey,
    queryFn: async () => (await unwrap<{ items: Webhook[] }>(client.GET("/api/v1/webhooks"))).items ?? [],
  });

  const channelsQuery = useChannels();
  const channelsByID = useMemo(
    () => new Map((channelsQuery.data ?? []).map((c) => [c.id, c] as const)),
    [channelsQuery.data],
  );

  const botsQuery = useBots(true);
  const botsByID = useMemo(
    () => new Map((botsQuery.data ?? []).map((b) => [b.id, b] as const)),
    [botsQuery.data],
  );

  const automationsQuery = useQuery({
    queryKey: [...automationKeys.list(), "all"],
    queryFn: () =>
      readAllPages<Automation>((after) =>
        unwrap<ListPage<Automation>>(
          client.GET("/api/v1/automations", { params: { query: compact({ after, limit: 100 }) } }),
        ),
      ),
    staleTime: 30_000,
  });
  const automationsByID = useMemo(
    () => new Map((automationsQuery.data ?? []).map((a) => [a.id, a] as const)),
    [automationsQuery.data],
  );

  const labelsStore = scopeLabels(queryClient);
  const items = useMemo(() => listQuery.data ?? [], [listQuery.data]);
  const knownChannelIDs = useMemo(
    () => new Set(channelsByID.keys()),
    [channelsByID],
  );
  const fallbackSessionNames = useUnresolvedScopeSessionNames(
    items,
    knownChannelIDs,
    labelsStore.lookup,
  );

  const toggleMutation = useMutation({
    mutationFn: ({ webhook, enabled }: { webhook: Webhook; enabled: boolean }) =>
      unwrap<Webhook>(
        client.PUT("/api/v1/webhooks/{webhookID}", {
          params: { path: { webhookID: webhook.id } },
          body: { status: enabled ? "enabled" : "disabled" },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: webhooksKey });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const summarizeScope = (w: Webhook): { summary: string; all: string } => {
    const used = new Set(w.events.flatMap((p) => patternDomains(p)));
    const items: string[] = [];
    if (used.has("channel")) {
      const chRules = w.scope?.channels;
      if (!chRules?.length) {
        items.push(webhooksText.allChannels);
      } else {
        for (const r of chRules) {
          const ch = channelsByID.get(r.channelID);
          const chName = ch ? channelLabel(ch) : r.channelID;
          const labelSuffix = r.labels?.length ? ` · ${r.labels.map((l) => `#${l}`).join(" ")}` : "";
          if (!r.sessionIDs?.length) {
            items.push(`${chName}${labelSuffix}`);
          } else {
            for (const sid of r.sessionIDs) {
              const sessLabel = resolveWebhookSessionLabel(
                w,
                r.channelID,
                sid,
                labelsStore.lookup,
                fallbackSessionNames,
              );
              items.push(`${sessLabel}${labelSuffix}`);
            }
          }
        }
      }
    }
    if (used.has("automation")) {
      const auto = w.scope?.automations;
      if (!auto || (!auto.botIDs?.length && !auto.automationIDs?.length)) {
        items.push(webhooksText.allAutomationsSummary);
      } else {
        for (const bid of auto.botIDs ?? []) {
          items.push(botsByID.get(bid)?.name || bid);
        }
        for (const aid of auto.automationIDs ?? []) {
          items.push(automationsByID.get(aid)?.name || aid);
        }
      }
    }
    if (items.length === 0) return { summary: "", all: "" };
    if (items.length === 1) return { summary: items[0], all: items[0] };
    return {
      summary: formatMessage(webhooksText.scopeMoreSummary, {
        first: items[0],
        count: items.length,
      }),
      all: items.join("\n"),
    };
  };

  return (
    <Page width="settings">
      <PageHeader
        title={webhooksText.webhooks}
        primary={{
          label: webhooksText.newWebhook,
          icon: Plus,
          onClick: () => setCreating(true),
        }}
      />

      {listQuery.error ? (
        <LoadError resource="webhooks" error={listQuery.error} onRetry={() => void listQuery.refetch()} />
      ) : listQuery.isPending ? (
        <div className="grid gap-2">
          <Skeleton className="h-14" />
          <Skeleton className="h-14" />
          <Skeleton className="h-14" />
        </div>
      ) : items.length === 0 ? (
        <div className="flex flex-col items-center gap-3 px-6 py-24 text-[13px] text-muted-foreground">
          <WebhookIcon className="size-[22px] text-faint" aria-hidden />
          <span>{webhooksText.noWebhooksYet}</span>
          <Button type="button" variant="outline" size="sm" onClick={() => setCreating(true)}>
            {webhooksText.newWebhook}
          </Button>
        </div>
      ) : (
        <div className="overflow-hidden rounded-card bg-card shadow-[0_0_0_1px_var(--border)]">
          <table className="w-full table-fixed border-separate border-spacing-0 text-[13px]">
            <thead>
              <tr>
                <th
                  scope="col"
                  className="h-9 w-[38%] border-b border-border bg-muted/40 px-3 text-left text-xs font-medium whitespace-nowrap text-muted-foreground"
                >
                  {webhooksText.colWebhook}
                </th>
                <th
                  scope="col"
                  className="h-9 w-[22%] border-b border-border bg-muted/40 px-3 text-left text-xs font-medium whitespace-nowrap text-muted-foreground"
                >
                  {webhooksText.colEvents}
                </th>
                <th
                  scope="col"
                  className="h-9 w-[28%] border-b border-border bg-muted/40 px-3 text-left text-xs font-medium whitespace-nowrap text-muted-foreground"
                >
                  {webhooksText.colRecent24h}
                </th>
                <th
                  scope="col"
                  className="h-9 w-[12%] border-b border-border bg-muted/40 px-3 text-right text-xs font-medium whitespace-nowrap text-muted-foreground"
                >
                  {webhooksText.colEnabled}
                </th>
              </tr>
            </thead>
            <tbody>
              {items.map((w) => {
                const name = webhookName(w);
                const enabled = w.status === "enabled";
                const firstEvent = w.events[0] ? eventDisplayLabel(w.events[0]) : "";
                const eventsSummary =
                  w.events.length > 1
                    ? formatMessage(webhooksText.eventsMoreSummary, {
                        first: firstEvent,
                        count: w.events.length,
                      })
                    : firstEvent;
                const scope = summarizeScope(w);
                const deliveredDisplay = w.delivered24hCapped ? "500+" : String(w.delivered24h);
                const failedDisplay = w.failed24hCapped ? "500+" : String(w.failed24h);
                const hasActivity = w.delivered24h > 0 || w.failed24h > 0;
                const unhealthy =
                  w.failed24h > 0 && (w.delivered24h === 0 || w.failed24h >= w.delivered24h);
                const openDetail = () =>
                  void navigate({ to: "/webhooks/$webhookID", params: { webhookID: w.id } });

                return (
                  <tr
                    key={w.id}
                    onClick={openDetail}
                    className="cursor-pointer transition-colors hover:bg-hover [&:not(:last-child)>td]:border-b [&:not(:last-child)>td]:border-border-subtle"
                  >
                    <td className="h-14 px-3 align-middle">
                      <button
                        type="button"
                        onClick={openDetail}
                        className="block w-full max-w-full text-left"
                      >
                        <span
                          className={cn(
                            "block truncate font-medium",
                            enabled ? "text-foreground" : "text-muted-foreground",
                          )}
                        >
                          {name}
                        </span>
                        <span
                          title={w.url}
                          className="mt-0.5 block truncate font-mono text-[11.5px] text-muted-foreground"
                        >
                          {w.url}
                        </span>
                      </button>
                    </td>

                    <td className="h-14 px-3 align-middle">
                      <span className="block truncate text-foreground" title={w.events.join("\n")}>
                        {eventsSummary}
                      </span>
                      {scope.summary && (
                        <span className="block truncate text-xs text-muted-foreground" title={scope.all}>
                          {scope.summary}
                        </span>
                      )}
                    </td>

                    <td className="h-14 px-3 align-middle">
                      <span className="flex min-w-0 items-center gap-2">
                        {enabled && hasActivity && (
                          <span
                            className={cn(
                              "size-[7px] shrink-0 rounded-full",
                              unhealthy ? "bg-destructive" : "bg-success",
                            )}
                          />
                        )}
                        <span className="text-foreground tabular whitespace-nowrap">
                          {w.delivered24h > 0
                            ? formatMessage(webhooksText.deliveredCount, { count: deliveredDisplay })
                            : "—"}
                        </span>
                        {w.failed24h > 0 && (
                          <span className="inline-flex h-5 shrink-0 items-center rounded-pill bg-destructive-soft px-2 text-[11.5px] font-medium text-destructive shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--destructive)_25%,transparent)] tabular whitespace-nowrap">
                            {formatMessage(webhooksText.failedCount, { count: failedDisplay })}
                          </span>
                        )}
                        {w.unackedDrops > 0 && (
                          <span className="inline-flex h-5 shrink-0 items-center rounded-pill bg-warning-soft px-2 text-[11.5px] font-medium text-warning shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--warning)_30%,transparent)] tabular whitespace-nowrap">
                            {formatMessage(webhooksText.droppedCount, { count: w.unackedDrops })}
                          </span>
                        )}
                      </span>
                    </td>

                    <td
                      className="h-14 px-3 text-right align-middle"
                      onClick={(e) => e.stopPropagation()}
                    >
                      <Switch
                        checked={enabled}
                        aria-label={formatMessage(webhooksText.enableAria, { name })}
                        disabled={toggleMutation.isPending}
                        onCheckedChange={(checked) =>
                          toggleMutation.mutate({ webhook: w, enabled: checked })
                        }
                      />
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      <WebhookFormDrawer
        open={creating}
        onClose={() => setCreating(false)}
        onSubmit={async (body) => {
          const created = await unwrap<Webhook>(client.POST("/api/v1/webhooks", { body }));
          toast.success(liveCopy(() => webhooksText.createdToast));
          setCreating(false);
          void queryClient.invalidateQueries({ queryKey: webhooksKey });
          void navigate({ to: "/webhooks/$webhookID", params: { webhookID: created.id } });
        }}
      />
    </Page>
  );
}
