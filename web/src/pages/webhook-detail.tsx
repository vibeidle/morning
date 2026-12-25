import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Copy,
  Eye,
  EyeOff,
  Trash2,
  Webhook as WebhookIcon,
} from "lucide-react";
import { Fragment, useMemo, useState } from "react";
import { toast } from "sonner";
import { LoadMore } from "@/components/common";
import {
  EventIcon,
  formatDropSpan,
  formatHms,
  formatMd,
  formatMsDuration,
} from "@/components/events/event-visual";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { WebhookFormDrawer } from "@/components/webhook-form";
import {
  client,
  errorMessage,
  unwrap,
  type Automation,
  type EventTypeItem,
  type Page as ListPage,
  type Webhook,
  type WebhookCall,
  type WebhookDrop,
  type WebhookTestResp,
} from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { useBots } from "@/lib/bots";
import { channelLabel, useChannels } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import {
  hasGlobMeta,
  matchPattern,
  patternDomains,
} from "@/lib/event-policy";
import { compact, readAllPages, useNewestList } from "@/lib/query";
import { scopeLabels } from "@/lib/scope-labels";
import { parseWithFieldSource, type Sourced } from "@/lib/source-json";
import { cn, parseTime, prettyJSON } from "@/lib/utils";
import {
  resolveWebhookSessionLabel,
  useUnresolvedScopeSessionNames,
  webhookName,
  webhooksKey,
} from "@/lib/webhooks";
import { eventDisplayLabel, eventsText, eventTranslatedName } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { webhooksText } from "@/locales/webhooks";

const webhookRoute = getRouteApi("/app/settings/webhooks/$webhookID");

type Delivery = Omit<WebhookCall, "event"> & { event: Sourced<WebhookCall["event"]> };

const NODE_VERIFY_SNIPPET = `import { Webhook } from 'standardwebhooks';

const wh = new Webhook(process.env.MORNING_WEBHOOK_SECRET);
const event = wh.verify(rawBody, request.headers);`;

const GO_VERIFY_SNIPPET = `import standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"

wh, err := standardwebhooks.NewWebhook(os.Getenv("MORNING_WEBHOOK_SECRET"))
if err != nil {
\treturn err
}
err = wh.Verify(payload, r.Header)`;

function formatCallTime(raw?: string): string {
  const dt = parseTime(raw);
  if (!dt) return "";
  const now = new Date();
  const sameDay =
    dt.getFullYear() === now.getFullYear() &&
    dt.getMonth() === now.getMonth() &&
    dt.getDate() === now.getDate();
  return sameDay ? formatHms(raw) : `${formatMd(raw)} ${formatHms(raw)}`;
}

function callHeadersPreview(call: Delivery): string {
  const ts = Math.floor(Date.parse(call.startedAt) / 1000) || 0;
  return `webhook-id: ${call.eventID}\nwebhook-timestamp: ${ts}`;
}

export default function WebhookDetailPage() {
  useLocale();
  const { webhookID } = webhookRoute.useParams();
  const queryClient = useQueryClient();
  const navigate = useNavigate();

  const [editing, setEditing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [revealSecret, setRevealSecret] = useState(false);
  const [verifyOpen, setVerifyOpen] = useState(false);
  const [verifyLang, setVerifyLang] = useState<"node" | "go">("node");
  const [onlyFailed, setOnlyFailed] = useState(false);
  const [openCallID, setOpenCallID] = useState("");
  const [confirmCallID, setConfirmCallID] = useState("");

  const webhookQuery = useQuery({
    queryKey: [...webhooksKey, webhookID],
    queryFn: () =>
      unwrap<Webhook>(client.GET("/api/v1/webhooks/{webhookID}", { params: { path: { webhookID } } })),
  });

  const callsQuery = useNewestList<Delivery>(
    ["webhook-calls", webhookID, onlyFailed ? "failed" : "all"],
    (before) =>
      unwrap<ListPage<Delivery>>(
        client.GET("/api/v1/webhooks/{webhookID}/calls", {
          parseAs: "text",
          params: {
            path: { webhookID },
            query: compact({
              before,
              limit: 50,
              status: onlyFailed ? ("failed" as const) : undefined,
            }),
          },
        }),
        (source) => parseWithFieldSource(source, ["data", "items", "event"]),
      ),
    { structuralSharing: false },
  );

  const dropsQuery = useQuery({
    queryKey: ["webhook-drops", webhookID],
    queryFn: async () =>
      (
        await unwrap<{ items: WebhookDrop[] }>(
          client.GET("/api/v1/webhooks/{webhookID}/drops", { params: { path: { webhookID } } }),
        )
      ).items ?? [],
  });

  const typesQuery = useQuery({
    queryKey: ["events-types"],
    queryFn: async () =>
      (await unwrap<{ items: EventTypeItem[] }>(client.GET("/api/v1/events/types"))).items ?? [],
    staleTime: 30_000,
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

  const toggleMutation = useMutation({
    mutationFn: (enabled: boolean) =>
      unwrap<Webhook>(
        client.PUT("/api/v1/webhooks/{webhookID}", {
          params: { path: { webhookID } },
          body: { status: enabled ? "enabled" : "disabled" },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: webhooksKey });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const testMutation = useMutation({
    mutationFn: () =>
      unwrap<WebhookTestResp>(
        client.POST("/api/v1/webhooks/{webhookID}/test", { params: { path: { webhookID } } }),
      ),
    onSuccess: (res) => {
      setOnlyFailed(false);
      void queryClient.invalidateQueries({ queryKey: ["webhook-calls", webhookID] });
      void queryClient.invalidateQueries({ queryKey: webhooksKey });
      if (res.status === "succeeded") {
        toast.success(`${res.statusCode || 200} · ${formatMsDuration(res.durationMs)}`);
      } else {
        toast.error(res.error || `HTTP ${res.statusCode}`);
      }
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const ackDropsMutation = useMutation({
    mutationFn: (until: string) =>
      unwrap(
        client.POST("/api/v1/webhooks/{webhookID}/drops/ack", {
          params: { path: { webhookID } },
          body: { until },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: webhooksKey });
      void queryClient.invalidateQueries({ queryKey: ["webhook-calls", webhookID] });
      void queryClient.invalidateQueries({ queryKey: ["webhook-drops", webhookID] });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const redeliverMutation = useMutation({
    mutationFn: (callID: string) =>
      unwrap<WebhookCall>(
        client.POST("/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver", {
          params: { path: { webhookID, callID } },
        }),
      ),
    onSuccess: () => {
      setConfirmCallID("");
      setOnlyFailed(false);
      toast.success(eventsText.redeliverSent);
      void queryClient.invalidateQueries({ queryKey: ["webhook-calls", webhookID] });
      void queryClient.invalidateQueries({ queryKey: webhooksKey });
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const copyValue = (text: string) => {
    void copyTextToClipboard(text)
      .then(() => toast.success(shared.copied))
      .catch(() => toast.error(shared.copyFailed));
  };

  const allKnownTypes = useMemo(() => {
    const set = new Set<string>();
    for (const item of typesQuery.data ?? []) {
      if (item.type && !hasGlobMeta(item.type) && item.webhookEligible !== false) set.add(item.type);
    }
    return [...set];
  }, [typesQuery.data]);

  const w = webhookQuery.data;
  const knownChannelIDs = useMemo(() => new Set(channelsByID.keys()), [channelsByID]);
  const singleWebhookList = useMemo(() => (w ? [w] : []), [w]);
  const fallbackSessionNames = useUnresolvedScopeSessionNames(
    singleWebhookList,
    knownChannelIDs,
    labelsStore.lookup,
  );

  const scopeRows = useMemo(() => {
    if (!w) return [];
    const used = new Set(w.events.flatMap((p) => patternDomains(p)));
    const rows: Array<{ label: string; items: string[] }> = [];
    if (used.has("channel")) {
      const chRules = w.scope?.channels;
      if (!chRules?.length) {
        rows.push({ label: webhooksText.channelScope, items: [webhooksText.allChannels] });
      } else {
        const items: string[] = [];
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
        rows.push({ label: webhooksText.channelScope, items });
      }
    }
    if (used.has("automation")) {
      const auto = w.scope?.automations;
      if (!auto || (!auto.botIDs?.length && !auto.automationIDs?.length)) {
        rows.push({ label: webhooksText.automationScope, items: [webhooksText.allAutomationsSummary] });
      } else {
        const items: string[] = [];
        for (const bid of auto.botIDs ?? []) items.push(botsByID.get(bid)?.name || bid);
        for (const aid of auto.automationIDs ?? []) items.push(automationsByID.get(aid)?.name || aid);
        rows.push({ label: webhooksText.automationScope, items });
      }
    }
    return rows;
  }, [automationsByID, botsByID, channelsByID, fallbackSessionNames, labelsStore, w]);

  const timelineRows = useMemo(() => {
    type Row =
      | { kind: "call"; sortTime: number; call: Delivery }
      | { kind: "drop"; sortTime: number; drop: WebhookDrop };

    const out: Row[] = callsQuery.items.map((call) => ({
      kind: "call",
      sortTime: Date.parse(call.startedAt) || 0,
      call,
    }));

    if (!onlyFailed) {
      for (const drop of dropsQuery.data ?? []) {
        const dropEnd = Date.parse(drop.endedAt) || 0;
        let idx = out.findIndex((r) => r.sortTime < dropEnd);
        if (idx < 0) idx = out.length;
        out.splice(idx, 0, { kind: "drop", sortTime: dropEnd, drop });
      }
    }
    return out;
  }, [callsQuery.items, dropsQuery.data, onlyFailed]);

  if (webhookQuery.error) {
    return (
      <Page width="settings">
        <PageHeader title={webhooksText.webhooks} back={{ link: { to: "/webhooks" } }} />
        <LoadError resource="webhook" error={webhookQuery.error} onRetry={() => void webhookQuery.refetch()} />
      </Page>
    );
  }

  const displayName = webhookName(w);
  const enabled = w?.status === "enabled";
  const unackedDrops = w && w.unackedDrops > 0 ? w.drops ?? [] : [];
  const ackUntil = w?.unackedDropsUntil ?? unackedDrops[0]?.endedAt;
  const verifyCode = verifyLang === "node" ? NODE_VERIFY_SNIPPET : GO_VERIFY_SNIPPET;

  const statsParts: string[] = [];
  if (w && w.delivered24h > 0) {
    statsParts.push(
      formatMessage(webhooksText.deliveredCount, {
        count: w.delivered24hCapped ? "500+" : w.delivered24h,
      }),
    );
  }
  if (w && w.failed24h > 0) {
    statsParts.push(
      formatMessage(webhooksText.failedCount, {
        count: w.failed24hCapped ? "500+" : w.failed24h,
      }),
    );
  }

  return (
    <Page width="settings">
      <PageHeader
        title={displayName}
        back={{ label: webhooksText.webhooks, link: { to: "/webhooks" } }}
        status={
          w ? (
            <div className="flex shrink-0 items-center gap-1.5">
              <Switch
                checked={enabled}
                aria-label={webhooksText.enabledLabel}
                title={webhooksText.enabledLabel}
                disabled={toggleMutation.isPending}
                onCheckedChange={(checked) => toggleMutation.mutate(checked)}
              />
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={webhooksText.delete}
                title={webhooksText.delete}
                onClick={() => setDeleting(true)}
              >
                <Trash2 className="size-[15px]" aria-hidden />
              </Button>
              <Button type="button" variant="outline" size="sm" onClick={() => setEditing(true)}>
                {webhooksText.edit}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={!enabled || testMutation.isPending}
                loading={testMutation.isPending}
                onClick={() => testMutation.mutate()}
              >
                {webhooksText.sendTest}
              </Button>
            </div>
          ) : undefined
        }
      />

      {w && (
        <ConfirmDialog
          open={deleting}
          onOpenChange={setDeleting}
          title={formatMessage(webhooksText.deleteTitle, { name: displayName })}
          confirmLabel={webhooksText.delete}
          cancelLabel={webhooksText.cancel}
          onConfirm={async () => {
            await unwrap(
              client.DELETE("/api/v1/webhooks/{webhookID}", { params: { path: { webhookID } } }),
            );
            toast.success(liveCopy(() => webhooksText.deletedToast));
            void queryClient.invalidateQueries({ queryKey: webhooksKey });
            void navigate({ to: "/webhooks", replace: true });
          }}
        />
      )}

      {!w ? (
        <div className="grid gap-4">
          <Skeleton className="h-36" />
          <Skeleton className="h-48" />
        </div>
      ) : (
        <div className="grid gap-7">
          {unackedDrops.length > 0 && ackUntil && (
            <div
              role="status"
              data-webhook-drop-alert=""
              className="flex min-h-11 items-center gap-2.5 rounded-card bg-warning-soft py-1.5 pr-2 pl-3.5 text-[13px] text-warning shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--warning)_25%,transparent)]"
            >
              <AlertTriangle className="size-4 shrink-0" aria-hidden />
              <span className="min-w-0 flex-1 text-foreground">
                {unackedDrops.map((d) => (
                  <span key={d.id} className="block tabular">
                    {formatMessage(webhooksText.dropAlertLine, {
                      span: formatDropSpan(d.startedAt, d.endedAt),
                      count: d.dropped,
                    })}
                  </span>
                ))}
              </span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={ackDropsMutation.isPending}
                onClick={() => ackDropsMutation.mutate(ackUntil)}
              >
                {webhooksText.markHandled}
              </Button>
            </div>
          )}

          <dl className="grid grid-cols-[88px_minmax(0,1fr)] items-start gap-x-4 gap-y-2 text-[13px]">
            <dt className="leading-7 text-muted-foreground">{webhooksText.targetUrl}</dt>
            <dd className="flex min-h-7 min-w-0 items-center gap-1.5">
              <span className="max-w-[720px] py-1 font-mono text-xs leading-normal text-foreground wrap-anywhere">
                {w.url}
              </span>
              <button
                type="button"
                aria-label={webhooksText.copyUrl}
                title={shared.copy}
                onClick={() => copyValue(w.url)}
                className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
              >
                <Copy className="size-3" aria-hidden />
              </button>
            </dd>

            <dt className="leading-7 text-muted-foreground">{webhooksText.signingSecret}</dt>
            <dd className="flex min-h-7 min-w-0 flex-wrap items-center gap-1.5">
              <span className="min-w-0 truncate font-mono text-xs text-foreground">
                {revealSecret ? w.secret : "whsec_••••••••••••••••"}
              </span>
              <button
                type="button"
                aria-pressed={revealSecret}
                aria-label={revealSecret ? webhooksText.hideSecret : webhooksText.revealSecret}
                title={revealSecret ? webhooksText.hideSecret : webhooksText.revealSecret}
                onClick={() => setRevealSecret((v) => !v)}
                className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
              >
                {revealSecret ? <EyeOff className="size-3.5" aria-hidden /> : <Eye className="size-3.5" aria-hidden />}
              </button>
              <button
                type="button"
                aria-label={webhooksText.copySecret}
                title={shared.copy}
                onClick={() => copyValue(w.secret)}
                className="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
              >
                <Copy className="size-3" aria-hidden />
              </button>
              <button
                type="button"
                aria-expanded={verifyOpen}
                onClick={() => setVerifyOpen((v) => !v)}
                className="ml-1.5 inline-flex items-center gap-0.5 text-[12.5px] font-medium text-foreground hover:underline"
              >
                {webhooksText.verifyExample}
                {verifyOpen ? (
                  <ChevronDown className="size-3" aria-hidden />
                ) : (
                  <ChevronRight className="size-3" aria-hidden />
                )}
              </button>
            </dd>

            {verifyOpen && (
              <>
                <dt />
                <dd className="block min-w-0">
                  <div className="overflow-hidden rounded-card bg-card shadow-[inset_0_0_0_1px_var(--border)]">
                    <div className="flex items-center gap-2 p-1.5 pl-2">
                      <div className="inline-flex gap-0.5 rounded-[7px] bg-seg-track p-0.5">
                        <button
                          type="button"
                          onClick={() => setVerifyLang("node")}
                          className={cn(
                            "h-6 rounded-[5px] px-2.5 text-[12.5px]",
                            verifyLang === "node"
                              ? "sidebar-active font-medium text-foreground"
                              : "text-muted-foreground hover:text-foreground",
                          )}
                        >
                          Node.js
                        </button>
                        <button
                          type="button"
                          onClick={() => setVerifyLang("go")}
                          className={cn(
                            "h-6 rounded-[5px] px-2.5 text-[12.5px]",
                            verifyLang === "go"
                              ? "sidebar-active font-medium text-foreground"
                              : "text-muted-foreground hover:text-foreground",
                          )}
                        >
                          Go
                        </button>
                      </div>
                      <span className="flex-1" />
                      <button
                        type="button"
                        aria-label={webhooksText.copyCode}
                        title={shared.copy}
                        onClick={() => copyValue(verifyCode)}
                        className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                      >
                        <Copy className="size-3" aria-hidden />
                      </button>
                    </div>
                    <pre className="overflow-x-auto bg-sidebar px-3 py-2.5 font-mono text-xs leading-relaxed text-foreground">
                      {verifyCode}
                    </pre>
                  </div>
                </dd>
              </>
            )}

            <dt className="leading-7 text-muted-foreground">{webhooksText.subscribedEvents}</dt>
            <dd className="flex min-h-7 min-w-0 flex-wrap items-center gap-1.5">
              {w.events.map((ev) => {
                const translated = eventTranslatedName(ev);
                const globCount = hasGlobMeta(ev)
                  ? allKnownTypes.filter((t) => matchPattern(ev, t)).length
                  : null;
                return (
                  <span
                    key={ev}
                    title={ev}
                    className={cn(
                      "inline-flex h-[22px] max-w-full items-center gap-1 rounded-chip bg-muted px-2 text-xs text-foreground",
                      !translated && "font-mono",
                    )}
                  >
                    <span className="truncate">{translated || ev}</span>
                    {globCount !== null && (
                      <span className="font-sans text-[11.5px] whitespace-nowrap text-muted-foreground tabular">
                        {formatMessage(eventsText.matchCount, { count: globCount })}
                      </span>
                    )}
                  </span>
                );
              })}
            </dd>

            {scopeRows.map((row) => (
              <Fragment key={row.label}>
                <dt className="leading-7 text-muted-foreground">{row.label}</dt>
                <dd className="flex min-h-7 min-w-0 flex-wrap items-center gap-1.5">
                  {row.items.map((item, idx) => (
                    <span
                      key={`${row.label}:${idx}`}
                      title={item}
                      className="inline-flex h-[22px] max-w-full items-center rounded-chip bg-muted px-2 text-xs text-foreground"
                    >
                      <span className="truncate">{item}</span>
                    </span>
                  ))}
                </dd>
              </Fragment>
            ))}
          </dl>

          <section>
            <div className="mb-2.5 flex min-h-7 items-center gap-2">
              <h2 className="text-sm font-semibold text-foreground">{webhooksText.deliveriesHeading}</h2>
              {statsParts.length > 0 && (
                <span className="text-[12.5px] text-muted-foreground tabular">
                  {webhooksText.stats24hPrefix} {statsParts.join(" · ")}
                </span>
              )}
              <span className="flex-1" />
              {(onlyFailed || callsQuery.items.length > 0 || (dropsQuery.data?.length ?? 0) > 0) && (
                <div className="inline-flex gap-0.5 rounded-[7px] bg-seg-track p-0.5">
                  <button
                    type="button"
                    aria-pressed={!onlyFailed}
                    onClick={() => setOnlyFailed(false)}
                    className={cn(
                      "h-6 rounded-[5px] px-2.5 text-[12.5px]",
                      !onlyFailed
                        ? "sidebar-active font-medium text-foreground"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {webhooksText.filterAll}
                  </button>
                  <button
                    type="button"
                    aria-pressed={onlyFailed}
                    onClick={() => setOnlyFailed(true)}
                    className={cn(
                      "h-6 rounded-[5px] px-2.5 text-[12.5px]",
                      onlyFailed
                        ? "sidebar-active font-medium text-foreground"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {webhooksText.filterFailed}
                  </button>
                </div>
              )}
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  void webhookQuery.refetch();
                  void callsQuery.refetch();
                  void dropsQuery.refetch();
                }}
              >
                {webhooksText.refresh}
              </Button>
            </div>

            {callsQuery.error ? (
              <LoadError resource="deliveries" error={callsQuery.error} onRetry={callsQuery.retry} />
            ) : callsQuery.isPending ? (
              <div className="grid gap-2">
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
              </div>
            ) : callsQuery.items.length === 0 && (onlyFailed || (dropsQuery.data?.length ?? 0) === 0) ? (
              <div className="flex flex-col items-center gap-3 rounded-card bg-card px-6 py-12 text-[13px] text-muted-foreground shadow-[inset_0_0_0_1px_var(--border)]">
                <WebhookIcon className="size-[22px] text-faint" aria-hidden />
                <span>{onlyFailed ? webhooksText.noFailedDeliveries : webhooksText.noDeliveries}</span>
              </div>
            ) : (
              <>
                <div className="rounded-card bg-card shadow-[inset_0_0_0_1px_var(--border)]">
                  <div className="grid h-9 grid-cols-[14px_124px_minmax(0,1fr)_72px_72px_36px_64px] items-center gap-x-3 rounded-t-card border-b border-border bg-muted/40 px-3 text-xs font-medium text-muted-foreground">
                    <span />
                    <span>{webhooksText.colTime}</span>
                    <span>{webhooksText.colEvent}</span>
                    <span>{webhooksText.colStatus}</span>
                    <span className="text-right">{webhooksText.colDuration}</span>
                    <span />
                    <span />
                  </div>

                  {timelineRows.length === 0 && onlyFailed ? (
                    <div className="px-6 py-10 text-center text-[13px] text-muted-foreground">
                      {webhooksText.noFailedDeliveries}
                    </div>
                  ) : (
                    timelineRows.map((row) => {
                      if (row.kind === "drop") {
                        return (
                          <div
                            key={`drop:${row.drop.id}`}
                            data-drop-history-row=""
                            className="flex min-h-[34px] items-center gap-3 border-t border-border-subtle bg-muted/45 px-3 text-xs text-muted-foreground"
                          >
                            <span className="w-[14px]" />
                            <span className="w-[124px] tabular">
                              {formatDropSpan(row.drop.startedAt, row.drop.endedAt)}
                            </span>
                            <span className="tabular">
                              {formatMessage(webhooksText.dropHistoryNote, { count: row.drop.dropped })}
                            </span>
                          </div>
                        );
                      }

                      const call = row.call;
                      const evObj = call.event.value as { type?: unknown } | undefined;
                      const eventType =
                        call.eventType || (typeof evObj?.type === "string" ? evObj.type : "");
                      const translated = eventTranslatedName(eventType);
                      const isExpanded = openCallID === call.id;
                      const isConfirming = confirmCallID === call.id;
                      const isOk = call.status === "succeeded";
                      const badgeClass = isOk
                        ? "text-success"
                        : call.statusCode > 0
                          ? "bg-destructive-soft text-destructive shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--destructive)_25%,transparent)]"
                          : "bg-warning-soft text-warning shadow-[inset_0_0_0_1px_color-mix(in_srgb,var(--warning)_30%,transparent)]";
                      const formattedBody = isExpanded ? prettyJSON(call.event.value) : "";

                      return (
                        <div key={call.id} className="border-t border-border-subtle first-of-type:border-t-0">
                          <div className="relative grid min-h-10 grid-cols-[14px_124px_minmax(0,1fr)_72px_72px_36px_64px] items-center gap-x-3 px-3 text-[13px] transition-colors hover:bg-hover">
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              aria-label={`${eventDisplayLabel(eventType)} ${formatHms(call.startedAt)}`}
                              onClick={() => {
                                setOpenCallID(isExpanded ? "" : call.id);
                                setConfirmCallID("");
                              }}
                              className="absolute inset-0 z-0 h-full w-full cursor-pointer text-left"
                            />
                            <span className="pointer-events-none relative">
                              {isExpanded ? (
                                <ChevronDown className="size-3.5 text-muted-foreground" aria-hidden />
                              ) : (
                                <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
                              )}
                            </span>
                            <span className="pointer-events-none relative text-[12.5px] whitespace-nowrap text-muted-foreground tabular">
                              {formatCallTime(call.startedAt)}
                            </span>
                            <span className="pointer-events-none relative flex min-w-0 items-center gap-2">
                              {eventType && <EventIcon type={eventType} size={16} />}
                              {call.eventID ? (
                                <Link
                                  to="/events"
                                  search={{ eventID: call.eventID }}
                                  title={translated ? eventType : undefined}
                                  onClick={(e) => e.stopPropagation()}
                                  className={cn(
                                    "pointer-events-auto relative z-1 min-w-0 truncate text-[12.5px] font-medium text-foreground hover:underline",
                                    !translated && "font-mono text-xs",
                                  )}
                                >
                                  {translated || eventType}
                                </Link>
                              ) : (
                                <span className={cn("min-w-0 truncate font-medium text-foreground", !translated && "font-mono text-xs")}>
                                  {translated || eventType}
                                </span>
                              )}
                            </span>
                            <span className="pointer-events-none relative">
                              <span
                                className={cn(
                                  "inline-flex h-5 items-center rounded-pill px-2 text-[11.5px] font-medium tabular whitespace-nowrap",
                                  badgeClass,
                                )}
                              >
                                {call.statusCode || webhooksText.timeout}
                              </span>
                            </span>
                            <span className="pointer-events-none relative text-right text-xs text-muted-foreground tabular">
                              {formatMsDuration(call.durationMs)}
                            </span>
                            <span className="pointer-events-none relative font-mono text-[11px] text-muted-foreground tabular">
                              {call.attemptNo > 1 ? `#${call.attemptNo}` : ""}
                            </span>
                            <span
                              className="relative z-1 text-right"
                              onClick={(e) => e.stopPropagation()}
                            >
                              <Popover
                                open={isConfirming}
                                onOpenChange={(open) => setConfirmCallID(open ? call.id : "")}
                              >
                                <PopoverTrigger asChild>
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    disabled={!enabled || redeliverMutation.isPending}
                                  >
                                    {webhooksText.redeliver}
                                  </Button>
                                </PopoverTrigger>
                                <PopoverContent
                                  side="bottom"
                                  align="end"
                                  className="w-auto min-w-[200px] p-3 text-left text-[12.5px]"
                                  onClick={(e) => e.stopPropagation()}
                                >
                                  <div
                                    role="dialog"
                                    aria-label={webhooksText.redeliver}
                                    className="flex flex-col gap-2.5 whitespace-nowrap"
                                  >
                                    <span>{webhooksText.redeliverConfirm}</span>
                                    <div className="flex items-center justify-end gap-1.5">
                                      <Button
                                        type="button"
                                        variant="ghost"
                                        size="sm"
                                        onClick={() => setConfirmCallID("")}
                                      >
                                        {webhooksText.cancel}
                                      </Button>
                                      <Button
                                        type="button"
                                        size="sm"
                                        disabled={redeliverMutation.isPending}
                                        onClick={() => redeliverMutation.mutate(call.id)}
                                      >
                                        {webhooksText.redeliver}
                                      </Button>
                                    </div>
                                  </div>
                                </PopoverContent>
                              </Popover>
                            </span>
                          </div>

                          {isExpanded && (
                            <div className="grid grid-cols-1 gap-3 px-3 pt-1 pb-4 pl-[38px] min-[960px]:grid-cols-2">
                              <div className="min-w-0">
                                <div className="flex h-7 items-center gap-1.5 text-[11.5px] font-medium text-muted-foreground">
                                  <span>{webhooksText.requestHeading}</span>
                                  <span className="flex-1" />
                                  <button
                                    type="button"
                                    aria-label={webhooksText.copyRequest}
                                    title={shared.copy}
                                    onClick={() => copyValue(call.event.source)}
                                    className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                                  >
                                    <Copy className="size-3" aria-hidden />
                                  </button>
                                </div>
                                <pre className="max-h-60 overflow-auto rounded-control bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap text-foreground wrap-anywhere">
                                  {`${callHeadersPreview(call)}\n\n${formattedBody}`}
                                </pre>
                              </div>
                              <div className="min-w-0">
                                <div className="flex h-7 items-center gap-2 text-[11.5px] font-medium text-muted-foreground">
                                  <span>{webhooksText.responseHeading}</span>
                                  {call.responseTruncated && (
                                    <Badge tone="warning">{webhooksText.truncated64Kib}</Badge>
                                  )}
                                </div>
                                <pre
                                  className={cn(
                                    "max-h-60 overflow-auto rounded-control bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere",
                                    call.error && !call.responseBody ? "text-destructive" : "text-foreground",
                                  )}
                                >
                                  {call.responseBody || call.error || "—"}
                                </pre>
                              </div>
                            </div>
                          )}
                        </div>
                      );
                    })
                  )}
                </div>
                <LoadMore
                  hasNextPage={callsQuery.hasNextPage}
                  isFetchingNextPage={callsQuery.isFetchingNextPage}
                  fetchNextPage={callsQuery.fetchNextPage}
                  count={callsQuery.items.length}
                />
              </>
            )}
          </section>
        </div>
      )}

      <WebhookFormDrawer
        open={editing}
        webhook={w}
        onClose={() => setEditing(false)}
        onSubmit={async (body) => {
          await unwrap(
            client.PUT("/api/v1/webhooks/{webhookID}", {
              params: { path: { webhookID } },
              body,
            }),
          );
          toast.success(liveCopy(() => webhooksText.savedToast));
          setEditing(false);
          void queryClient.invalidateQueries({ queryKey: webhooksKey });
        }}
      />
    </Page>
  );
}
