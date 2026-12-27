import { useMutation, useQueries, useQuery } from "@tanstack/react-query";
import {
  AlertCircle,
  Bot as BotIcon,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Loader2,
  Search,
  Tag,
  X,
} from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { Button } from "@/components/ui/button";
import { Field, Input } from "@/components/ui/form";
import {
  client,
  errorMessage,
  unwrap,
  type Automation,
  type EventTypeItem,
  type Page as ListPage,
  type Schemas,
  type Session,
  type SessionRule,
  type Webhook,
  type WebhookProbeResp,
  type WebhookScopeReq,
} from "@/lib/api";
import { useBots } from "@/lib/bots";
import { channelLabel, useChannels } from "@/lib/channels";
import {
  CANONICAL_DOMAINS,
  domainOf,
  hasGlobMeta,
  matchPattern,
  patternDomains,
  validateEventPattern,
  type EventDomain,
  type PatternValidationError,
} from "@/lib/event-policy";
import { compact, CursorTracker } from "@/lib/query";
import { cn } from "@/lib/utils";
import { webhookHost } from "@/lib/webhooks";
import { eventDisplayLabel, eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { webhooksText } from "@/locales/webhooks";
import { formatMsDuration } from "./events/event-visual";

export type WebhookBody = Schemas["http.CreateWebhookReq"];

const MAX_ENUM_PAGES = 20;

interface EnumeratedList<T> {
  items: T[];
  incomplete: boolean;
  fromBackup?: boolean;
}

async function readAllPagesBounded<T>(
  fetchPage: (after?: string) => Promise<{ page: ListPage<T>; fromBackup?: boolean }>,
  maxPages = MAX_ENUM_PAGES,
): Promise<EnumeratedList<T>> {
  const tracker = new CursorTracker("after");
  const all: T[] = [];
  let after: string | undefined;
  let fromBackup = false;
  for (let pageIndex = 0; pageIndex < maxPages; pageIndex++) {
    const res = await fetchPage(after);
    if (res.fromBackup) fromBackup = true;
    const page = res.page;
    tracker.accept(page, after);
    all.push(...(page.items ?? []));
    if (!page.pagination?.has_more_after || !page.pagination.after_cursor) {
      return { items: all, incomplete: fromBackup, fromBackup };
    }
    after = page.pagination.after_cursor;
  }
  return { items: all, incomplete: true, fromBackup };
}

interface ChannelSelection {
  all: boolean;
  /**
   * Preserves every SessionRule entry verbatim (including multiple rules per channelID
   * carrying distinct sessionIDs + labels pairings) so unrelated edits never flatten rules.
   */
  rules: SessionRule[];
}

interface AutomationSelection {
  all: boolean;
  botIDs: string[];
  automationIDs: string[];
}

function cloneRule(r: SessionRule): SessionRule {
  return {
    channelID: r.channelID,
    ...(r.sessionIDs?.length ? { sessionIDs: [...r.sessionIDs] } : {}),
    ...(r.labels?.length ? { labels: [...r.labels] } : {}),
  };
}

function isPlainRule(r: SessionRule): boolean {
  return !r.labels || r.labels.length === 0;
}

export function initChannelSelection(webhook?: Webhook): ChannelSelection {
  const rules = webhook?.scope?.channels;
  if (!rules || rules.length === 0) {
    return { all: true, rules: [] };
  }
  return {
    all: false,
    rules: rules.filter((r) => Boolean(r.channelID)).map(cloneRule),
  };
}

export function initAutomationSelection(webhook?: Webhook): AutomationSelection {
  const auto = webhook?.scope?.automations;
  if (!auto || (!auto.botIDs?.length && !auto.automationIDs?.length)) {
    return { all: true, botIDs: [], automationIDs: [] };
  }
  return {
    all: false,
    botIDs: [...(auto.botIDs ?? [])],
    automationIDs: [...(auto.automationIDs ?? [])],
  };
}

export function buildChannelRules(sel: ChannelSelection): SessionRule[] {
  return sel.rules.filter((r) => Boolean(r.channelID)).map(cloneRule);
}

function triggerShortTag(trigger: Automation["trigger"]): string {
  switch (trigger) {
    case "message":
      return webhooksText.triggerKindMessage;
    case "event":
      return webhooksText.triggerKindEvent;
    case "manual":
      return webhooksText.triggerKindManual;
    default:
      return webhooksText.triggerKindSchedule;
  }
}

export interface WebhookFormDrawerProps {
  open: boolean;
  webhook?: Webhook;
  onClose: () => void;
  onSubmit: (body: WebhookBody) => Promise<unknown>;
}

/**
 * WebhookFormDrawer renders the 600px right sheet for creating or editing a Webhook (SPEC §6.3, docs/ui/form-spec.md).
 */
export function WebhookFormDrawer({
  open,
  webhook,
  onClose,
  onSubmit,
}: WebhookFormDrawerProps) {
  useLocale();
  const uid = useId();
  const urlRef = useRef<HTMLInputElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);

  const [url, setURL] = useState(webhook?.url ?? "");
  const [name, setName] = useState(webhook?.name ?? "");
  const [events, setEvents] = useState<string[]>(webhook?.events ?? ["message.created"]);
  const [channelSel, setChannelSel] = useState<ChannelSelection>(() => initChannelSelection(webhook));
  const [autoSel, setAutoSel] = useState<AutomationSelection>(() => initAutomationSelection(webhook));
  const [secret, setSecret] = useState("");
  const [advOpen, setAdvOpen] = useState(false);

  const [customInput, setCustomInput] = useState("");
  const [customErr, setCustomErr] = useState<PatternValidationError>(null);
  const [channelQuery, setChannelQuery] = useState("");
  const [autoQuery, setAutoQuery] = useState("");
  const [labelDrafts, setLabelDrafts] = useState<Record<number, string>>({});
  const [urlTouched, setUrlTouched] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [confirmDiscard, setConfirmDiscard] = useState(false);
  const [submitErr, setSubmitErr] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [testResult, setTestResult] = useState<
    | { ok: true; statusCode: number; durationMs: number }
    | { ok: false; statusCode?: number; durationMs?: number; errorText?: string }
    | null
  >(null);

  const testSeqRef = useRef(0);
  const currentURLRef = useRef(url.trim());
  currentURLRef.current = url.trim();

  useEffect(() => {
    if (!open) return;
    setURL(webhook?.url ?? "");
    setName(webhook?.name ?? "");
    setEvents(webhook?.events ?? ["message.created"]);
    setChannelSel(initChannelSelection(webhook));
    setAutoSel(initAutomationSelection(webhook));
    setSecret("");
    setAdvOpen(false);
    setCustomInput("");
    setCustomErr(null);
    setChannelQuery("");
    setAutoQuery("");
    setLabelDrafts({});
    setUrlTouched(false);
    setDirty(false);
    setConfirmDiscard(false);
    setSubmitErr("");
    setTestResult(null);
    testSeqRef.current += 1;
    if (!webhook) {
      setTimeout(() => urlRef.current?.focus(), 30);
    }
  }, [open, webhook]);

  const typesQuery = useQuery({
    queryKey: ["events-types"],
    enabled: open,
    queryFn: async () =>
      (await unwrap<{ items: EventTypeItem[] }>(client.GET("/api/v1/events/types"))).items ?? [],
    staleTime: 30_000,
  });

  const channelsQuery = useChannels();
  const channels = useMemo(() => channelsQuery.data ?? [], [channelsQuery.data]);
  const channelsByID = useMemo(
    () => new Map(channels.map((ch) => [ch.id, ch] as const)),
    [channels],
  );

  const activeDomains = useMemo(() => {
    const set = new Set<EventDomain>();
    for (const pattern of events) {
      for (const domain of patternDomains(pattern)) {
        set.add(domain);
      }
    }
    return set;
  }, [events]);

  const channelDomainActive = activeDomains.has("channel");
  const automationDomainActive = activeDomains.has("automation");

  const sessionQueries = useQueries({
    queries: channels.map((ch) => ({
      queryKey: ["webhook-scope-sessions-all", ch.id],
      enabled: open && channelDomainActive && !channelSel.all,
      staleTime: 30_000,
      retry: false,
      queryFn: () =>
        readAllPagesBounded<Session>(async (after) => {
          const rawRes = await client.GET("/api/v1/channels/{channelID}/sessions", {
            params: { path: { channelID: ch.id }, query: compact({ after, limit: 100 }) },
          });
          const fromBackup =
            rawRes.response?.headers?.get("X-Morning-Source")?.toLowerCase() === "backup";
          const page = await unwrap<ListPage<Session>>(Promise.resolve(rawRes));
          return { page, fromBackup };
        }),
    })),
  });

  const sessionsByChannelID = useMemo(() => {
    const map = new Map<string, Session[]>();
    channels.forEach((ch, idx) => {
      map.set(ch.id, sessionQueries[idx]?.data?.items ?? []);
    });
    return map;
  }, [channels, sessionQueries]);

  const sessionQueryByChannelID = useMemo(() => {
    const map = new Map<string, (typeof sessionQueries)[number]>();
    channels.forEach((ch, idx) => {
      map.set(ch.id, sessionQueries[idx]);
    });
    return map;
  }, [channels, sessionQueries]);

  const botsQuery = useBots(open && automationDomainActive);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const automationsQuery = useQuery({
    queryKey: ["webhook-scope-automations-all"],
    enabled: open && automationDomainActive,
    staleTime: 30_000,
    retry: false,
    queryFn: () =>
      readAllPagesBounded<Automation>(async (after) => {
        const page = await unwrap<ListPage<Automation>>(
          client.GET("/api/v1/automations", { params: { query: compact({ after, limit: 100 }) } }),
        );
        return { page };
      }),
  });
  const automations = useMemo(() => automationsQuery.data?.items ?? [], [automationsQuery.data]);
  const automationsIncomplete = Boolean(automationsQuery.data?.incomplete);

  const builtinByDomain = useMemo<Record<EventDomain, string[]>>(() => {
    const grouped: Record<EventDomain, string[]> = { channel: [], automation: [], system: [] };
    for (const item of typesQuery.data ?? []) {
      if (!item.type || !item.builtin || item.webhookEligible === false) continue;
      const domain = item.domain ?? domainOf(item.type);
      grouped[domain].push(item.type);
    }
    return grouped;
  }, [typesQuery.data]);

  const builtinAll = useMemo(
    () => CANONICAL_DOMAINS.flatMap((d) => builtinByDomain[d]),
    [builtinByDomain],
  );
  const builtinSet = useMemo(() => new Set(builtinAll), [builtinAll]);

  const discoveredChannelEvents = useMemo(() => {
    const set = new Set<string>();
    for (const item of typesQuery.data ?? []) {
      if (!item.type || hasGlobMeta(item.type) || item.webhookEligible === false) continue;
      if ((item.domain ?? domainOf(item.type)) === "channel" && !builtinSet.has(item.type)) {
        set.add(item.type);
      }
    }
    return [...set].sort();
  }, [builtinSet, typesQuery.data]);

  const allKnownEvents = useMemo(
    () => [...builtinAll, ...discoveredChannelEvents],
    [builtinAll, discoveredChannelEvents],
  );
  const listedSet = useMemo(() => new Set(allKnownEvents), [allKnownEvents]);

  const globs = useMemo(() => events.filter(hasGlobMeta), [events]);
  const isCovered = (eventName: string) => globs.some((p) => matchPattern(p, eventName));
  const countMatches = (pattern: string) =>
    allKnownEvents.filter((name) => matchPattern(pattern, name)).length;

  const testMutation = useMutation({
    mutationFn: async (vars: { testedURL: string; testedSecret: string; seq: number }) => {
      const body: Schemas["http.WebhookProbeReq"] = {
        url: vars.testedURL,
        ...(vars.testedSecret ? { secret: vars.testedSecret } : {}),
        ...(webhook?.id ? { webhookID: webhook.id } : {}),
      };
      const res = await unwrap<WebhookProbeResp>(
        client.POST("/api/v1/webhooks/test", { body }),
      );
      return { res, ...vars };
    },
    onSuccess: ({ res, testedURL, seq }) => {
      if (testSeqRef.current !== seq || currentURLRef.current !== testedURL) return;
      if (res.ok) {
        setTestResult({
          ok: true,
          statusCode: res.statusCode || 200,
          durationMs: res.latencyMs,
        });
      } else {
        setTestResult({
          ok: false,
          statusCode: res.statusCode || undefined,
          durationMs: res.latencyMs,
          errorText: res.error || undefined,
        });
      }
    },
    onError: (err, vars) => {
      if (testSeqRef.current !== vars.seq || currentURLRef.current !== vars.testedURL) return;
      setTestResult({ ok: false, errorText: errorMessage(err) });
    },
  });

  if (!open) return null;

  const trimmedURL = url.trim();
  const validURL = /^https?:\/\/[^\s/]+\.?[^\s]*$/i.test(trimmedURL);
  const validSecret = !secret.trim() || /^whsec_.{8,}$/.test(secret.trim());
  const channelSelectionCount = channelSel.rules.length;
  const autoSelectionCount = autoSel.botIDs.length + autoSel.automationIDs.length;

  const validChannelScope = !channelDomainActive || channelSel.all || channelSelectionCount > 0;
  const validAutoScope = !automationDomainActive || autoSel.all || autoSelectionCount > 0;
  const canSubmit = validURL && events.length > 0 && validChannelScope && validAutoScope && validSecret && !submitting;

  const canTestURL = validURL && validSecret && !testMutation.isPending;

  const markDirty = () => {
    setDirty(true);
    setConfirmDiscard(false);
    setSubmitErr("");
  };

  const requestClose = () => {
    if (dirty) setConfirmDiscard(true);
    else onClose();
  };

  const toggleEvent = (eventName: string) => {
    markDirty();
    setEvents((prev) =>
      prev.includes(eventName) ? prev.filter((x) => x !== eventName) : [...prev, eventName],
    );
  };

  const addCustomPattern = () => {
    const val = customInput.trim();
    if (!val) return;
    const errKind = validateEventPattern(val, "webhook");
    if (errKind !== null) {
      setCustomErr(errKind);
      return;
    }
    markDirty();
    setEvents((prev) => (prev.includes(val) ? prev : [...prev, val]));
    setCustomInput("");
    setCustomErr(null);
  };

  const typedPattern = customInput.trim();
  const typedErr = typedPattern ? validateEventPattern(typedPattern, "webhook") : null;
  const typedMatchHint =
    typedPattern && hasGlobMeta(typedPattern) && typedErr === null
      ? formatMessage(eventsText.matchCount, { count: countMatches(typedPattern) })
      : "";

  const customTags = events.filter((e) => !listedSet.has(e));

  const labeledRuleEntries = channelSel.rules
    .map((rule, index) => ({ rule, index }))
    .filter(({ rule }) => Boolean(rule.labels?.length));

  const plainChannelState = (chID: string): { whole: boolean; sessionIDs: string[] } => {
    const plain = channelSel.rules.filter((r) => r.channelID === chID && isPlainRule(r));
    if (plain.some((r) => !r.sessionIDs?.length)) {
      return { whole: true, sessionIDs: [] };
    }
    const ids = [...new Set(plain.flatMap((r) => r.sessionIDs ?? []))];
    return { whole: false, sessionIDs: ids };
  };

  const setPlainChannelRule = (chID: string, nextRule: SessionRule | null) => {
    setChannelSel((prev) => {
      const kept = prev.rules.filter((r) => !(r.channelID === chID && isPlainRule(r)));
      return {
        ...prev,
        rules: nextRule ? [...kept, nextRule] : kept,
      };
    });
  };

  const updateLabeledRule = (index: number, updater: (r: SessionRule) => SessionRule | null) => {
    markDirty();
    setChannelSel((prev) => {
      const target = prev.rules[index];
      if (!target) return prev;
      const updated = updater(target);
      const next = [...prev.rules];
      if (updated) next[index] = updated;
      else next.splice(index, 1);
      return { ...prev, rules: next };
    });
  };

  const unknownPlainChannelIDs = [
    ...new Set(
      channelSel.rules
        .filter((r) => isPlainRule(r) && !channelsByID.has(r.channelID))
        .map((r) => r.channelID),
    ),
  ];

  const knownBotIDSet = new Set(bots.map((b) => b.id));
  const unknownBotIDs = autoSel.botIDs.filter((id) => !knownBotIDSet.has(id));
  const knownAutoIDSet = new Set(automations.map((a) => a.id));
  const unknownAutoIDs = autoSel.automationIDs.filter((id) => !knownAutoIDSet.has(id));

  const handleSave = async () => {
    if (!canSubmit) return;
    const scope: WebhookScopeReq = {};
    if (channelDomainActive && !channelSel.all) {
      const rules = buildChannelRules(channelSel);
      if (rules.length > 0) scope.channels = rules;
    }
    if (automationDomainActive && !autoSel.all) {
      if (autoSel.botIDs.length > 0 || autoSel.automationIDs.length > 0) {
        scope.automations = {
          ...(autoSel.botIDs.length > 0 ? { botIDs: autoSel.botIDs } : {}),
          ...(autoSel.automationIDs.length > 0 ? { automationIDs: autoSel.automationIDs } : {}),
        };
      }
    }

    const body: WebhookBody = {
      name: name.trim(),
      url: trimmedURL,
      events,
      scope,
      status: webhook?.status ?? "enabled",
    };
    if (secret.trim()) body.secret = secret.trim();

    setSubmitting(true);
    setSubmitErr("");
    try {
      await onSubmit(body);
    } catch (err) {
      setSubmitErr(errorMessage(err));
    } finally {
      setSubmitting(false);
    }
  };

  const title = webhook ? webhooksText.editWebhook : webhooksText.newWebhook;
  const advSummary = secret.trim()
    ? webhooksText.advancedSummaryCustom
    : webhook
      ? webhooksText.advancedSummaryKeep
      : webhooksText.advancedSummaryAuto;

  return (
    <div
      className="fixed inset-0 z-40"
      onKeyDown={(e) => {
        if (e.key === "Escape") {
          e.stopPropagation();
          requestClose();
        }
      }}
    >
      <div aria-hidden className="fixed inset-0 bg-scrim" onClick={requestClose} />
      <aside
        role="dialog"
        aria-modal="true"
        aria-label={title}
        data-webhook-form-drawer=""
        className="fixed inset-y-0 right-0 z-50 flex w-[600px] max-w-full flex-col bg-background shadow-peek"
      >
        <header className="flex h-11 shrink-0 items-center gap-2 border-b border-border-subtle pr-3 pl-5">
          <h2 className="min-w-0 flex-1 truncate text-sm font-semibold text-foreground">{title}</h2>
          <button
            type="button"
            aria-label={eventsText.closeDrawer}
            title={eventsText.closeDrawer}
            onClick={requestClose}
            className="inline-flex size-7 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
          >
            <X className="size-4" aria-hidden />
          </button>
        </header>

        <div ref={bodyRef} className="min-h-0 flex-1 overflow-y-auto p-5">
          <div className="grid gap-6">
            {submitErr && (
              <div role="alert" className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive">
                {submitErr}
              </div>
            )}

            <Field
              label={webhooksText.targetUrl}
              fieldKey="url"
              error={urlTouched && url.trim() && !validURL ? webhooksText.invalidUrl : undefined}
            >
              {(p) => (
                <div className="grid gap-1.5">
                  <div className="flex items-center gap-2">
                    <Input
                      {...p}
                      ref={urlRef}
                      type="url"
                      value={url}
                      onChange={(e) => {
                        markDirty();
                        setURL(e.target.value);
                        testSeqRef.current += 1;
                        setTestResult(null);
                      }}
                      onBlur={() => setUrlTouched(true)}
                      placeholder={webhooksText.targetUrlPlaceholder}
                      autoComplete="off"
                      spellCheck={false}
                      className="min-w-0 flex-1 font-mono text-[12.5px]"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      disabled={!canTestURL}
                      onClick={() => {
                        const seq = ++testSeqRef.current;
                        setTestResult(null);
                        testMutation.mutate({
                          testedURL: trimmedURL,
                          testedSecret: secret.trim(),
                          seq,
                        });
                      }}
                    >
                      {webhooksText.testBtn}
                    </Button>
                  </div>
                  {testMutation.isPending && (
                    <p role="status" className="flex items-center gap-1.5 text-xs text-muted-foreground">
                      <Loader2 className="size-3.5 animate-spin" aria-hidden />
                      <span>{webhooksText.testing}</span>
                    </p>
                  )}
                  {testResult && (
                    <p role="status" className="flex items-center gap-1.5 text-xs tabular">
                      {testResult.ok ? (
                        <CheckCircle2 className="size-3.5 text-success" aria-hidden />
                      ) : (
                        <AlertCircle className="size-3.5 text-destructive" aria-hidden />
                      )}
                      <span className={testResult.ok ? "text-foreground" : "text-destructive"}>
                        {testResult.ok
                          ? `${testResult.statusCode} · ${formatMsDuration(testResult.durationMs)}`
                          : testResult.statusCode
                            ? `${testResult.statusCode} · ${formatMsDuration(testResult.durationMs)}`
                            : testResult.errorText || webhooksText.testTimeout}
                      </span>
                    </p>
                  )}
                </div>
              )}
            </Field>

            <Field label={webhooksText.nameLabel} fieldKey="name">
              {(p) => (
                <Input
                  {...p}
                  value={name}
                  onChange={(e) => {
                    markDirty();
                    setName(e.target.value);
                  }}
                  placeholder={validURL ? webhookHost(trimmedURL) : webhooksText.namePlaceholder}
                  autoComplete="off"
                />
              )}
            </Field>

            <div role="group" aria-label={webhooksText.subscribedEvents} className="grid gap-2">
              <span className="text-[13px] leading-tight font-medium text-foreground">
                {webhooksText.subscribedEvents}
              </span>

              <div className="flex items-center gap-2">
                <span className="relative min-w-0 flex-1">
                  <Input
                    value={customInput}
                    onChange={(e) => {
                      setCustomInput(e.target.value);
                      setCustomErr(null);
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        addCustomPattern();
                      }
                    }}
                    placeholder={webhooksText.eventInputPlaceholder}
                    aria-label={webhooksText.eventInputAria}
                    autoComplete="off"
                    spellCheck={false}
                    className={cn(
                      "pr-24 font-mono text-[12.5px]",
                      customErr && "border-destructive",
                    )}
                  />
                  {typedMatchHint && (
                    <span className="pointer-events-none absolute top-0 right-3 leading-8 text-xs text-muted-foreground tabular">
                      {typedMatchHint}
                    </span>
                  )}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  disabled={!customInput.trim()}
                  onClick={addCustomPattern}
                >
                  {webhooksText.addEventBtn}
                </Button>
              </div>

              {customErr && (
                <p role="alert" className="text-xs text-destructive">
                  {customErr === "excluded"
                    ? webhooksText.notSubscribable
                    : webhooksText.invalidEventPattern}
                </p>
              )}

              {customTags.length > 0 && (
                <div className="flex flex-wrap gap-1.5">
                  {customTags.map((tag) => {
                    const matchHint = hasGlobMeta(tag)
                      ? formatMessage(eventsText.matchCount, { count: countMatches(tag) })
                      : "";
                    return (
                      <span
                        key={tag}
                        className="inline-flex h-6 max-w-full items-center gap-1.5 rounded-control bg-muted pr-1 pl-2 font-mono text-xs text-foreground"
                      >
                        <span className="truncate">{tag}</span>
                        {matchHint && (
                          <span className="font-sans text-[11.5px] whitespace-nowrap text-muted-foreground tabular">
                            {matchHint}
                          </span>
                        )}
                        <button
                          type="button"
                          aria-label={formatMessage(eventsText.removeItem, { name: tag })}
                          onClick={() => toggleEvent(tag)}
                          className="inline-flex size-4 shrink-0 items-center justify-center rounded-chip text-muted-foreground hover:bg-active hover:text-foreground"
                        >
                          <X className="size-3" aria-hidden />
                        </button>
                      </span>
                    );
                  })}
                </div>
              )}

              <div className="divide-y divide-border-subtle rounded-card shadow-[inset_0_0_0_1px_var(--border)]">
                {CANONICAL_DOMAINS.map((domain) => {
                  const builtinItems = builtinByDomain[domain];
                  const ownItems = domain === "channel" ? discoveredChannelEvents : [];
                  const allDomainItems = [...builtinItems, ...ownItems];
                  const selectedCount = allDomainItems.filter(
                    (id) => events.includes(id) || isCovered(id),
                  ).length;
                  const directSelected = allDomainItems.filter((id) => events.includes(id));
                  const groupCheckedState: "true" | "false" | "mixed" =
                    selectedCount === allDomainItems.length && allDomainItems.length > 0
                      ? "true"
                      : selectedCount > 0
                        ? "mixed"
                        : "false";
                  const domainTitle =
                    domain === "channel"
                      ? webhooksText.domainChannel
                      : domain === "automation"
                        ? webhooksText.domainAutomation
                        : webhooksText.domainSystem;

                  return (
                    <div key={domain} data-webhook-domain={domain} className="px-3 pt-1.5 pb-2.5">
                      <button
                        type="button"
                        role="checkbox"
                        aria-checked={groupCheckedState}
                        onClick={() => {
                          markDirty();
                          if (directSelected.length > 0) {
                            setEvents((prev) => prev.filter((x) => !allDomainItems.includes(x)));
                          } else {
                            const toAdd = builtinItems.filter((id) => !isCovered(id) && !events.includes(id));
                            setEvents((prev) => [...prev, ...toAdd]);
                          }
                        }}
                        className="flex min-h-7 w-full items-center gap-2 rounded-control text-left text-[13px] font-medium text-foreground"
                      >
                        <CheckSquare state={groupCheckedState} />
                        <span>{domainTitle}</span>
                      </button>

                      <div className="grid grid-cols-1 gap-x-4 pl-6 sm:grid-cols-2">
                        {builtinItems.map((id) => {
                          const covered = isCovered(id);
                          const checked = covered || events.includes(id);
                          return (
                            <button
                              key={id}
                              type="button"
                              role="checkbox"
                              aria-checked={checked}
                              disabled={covered}
                              onClick={() => toggleEvent(id)}
                              className="flex min-h-7 min-w-0 items-center gap-2 rounded-control text-left text-[13px] disabled:opacity-50"
                            >
                              <CheckSquare state={checked ? "true" : "false"} />
                              <span className="whitespace-nowrap text-foreground">{eventDisplayLabel(id)}</span>
                              <span className="min-w-0 truncate font-mono text-[11px] text-muted-foreground">
                                {id}
                              </span>
                            </button>
                          );
                        })}
                      </div>

                      {ownItems.length > 0 && (
                        <>
                          <div className="pt-2 pb-0.5 pl-6 text-[11.5px] font-medium text-muted-foreground">
                            {webhooksText.discoveredChannelEvents}
                          </div>
                          <div className="grid grid-cols-1 gap-x-4 pl-6 sm:grid-cols-2">
                            {ownItems.map((id) => {
                              const covered = isCovered(id);
                              const checked = covered || events.includes(id);
                              return (
                                <button
                                  key={id}
                                  type="button"
                                  role="checkbox"
                                  aria-checked={checked}
                                  disabled={covered}
                                  onClick={() => toggleEvent(id)}
                                  className="flex min-h-7 min-w-0 items-center gap-2 rounded-control text-left text-[13px] disabled:opacity-50"
                                >
                                  <CheckSquare state={checked ? "true" : "false"} />
                                  <span className="min-w-0 truncate font-mono text-xs text-foreground">{id}</span>
                                </button>
                              );
                            })}
                          </div>
                        </>
                      )}

                      {domain === "channel" && channelDomainActive && (
                        <div
                          role="group"
                          aria-label={webhooksText.channelScope}
                          data-scope-section="channel"
                          className="mt-2.5 ml-6 grid gap-2 border-t border-border-subtle pt-3"
                        >
                          <span className="text-[12.5px] font-medium text-foreground">
                            {webhooksText.channelScope}
                          </span>
                          <div className="flex gap-0.5 rounded-[7px] bg-seg-track p-0.5">
                            <button
                              type="button"
                              aria-pressed={channelSel.all}
                              onClick={() => {
                                markDirty();
                                setChannelSel((prev) => ({ ...prev, all: true }));
                              }}
                              className={cn(
                                "h-7 flex-1 rounded-[5px] text-[12.5px] transition-colors",
                                channelSel.all
                                  ? "sidebar-active font-medium text-foreground"
                                  : "text-muted-foreground hover:text-foreground",
                              )}
                            >
                              {webhooksText.allChannels}
                            </button>
                            <button
                              type="button"
                              aria-pressed={!channelSel.all}
                              onClick={() => {
                                markDirty();
                                setChannelSel((prev) => ({ ...prev, all: false }));
                              }}
                              className={cn(
                                "h-7 flex-1 rounded-[5px] text-[12.5px] transition-colors",
                                !channelSel.all
                                  ? "sidebar-active font-medium text-foreground"
                                  : "text-muted-foreground hover:text-foreground",
                              )}
                            >
                              {webhooksText.specificChannelsAndSessions}
                            </button>
                          </div>

                          {!channelSel.all && (
                            <>
                              {labeledRuleEntries.length > 0 && (
                                <div
                                  data-labeled-channel-rules=""
                                  className="grid gap-1.5 rounded-card bg-muted/40 p-2.5 shadow-[inset_0_0_0_1px_var(--border)]"
                                >
                                  <span className="flex items-center gap-1.5 text-[11.5px] font-medium text-muted-foreground">
                                    <Tag className="size-3" aria-hidden />
                                    {webhooksText.labelRulesHeading}
                                  </span>
                                  {labeledRuleEntries.map(({ rule, index }) => {
                                    const ch = channelsByID.get(rule.channelID);
                                    const chName = ch ? channelLabel(ch) : rule.channelID;
                                    const sessMap = new Map(
                                      (sessionsByChannelID.get(rule.channelID) ?? []).map((s) => [
                                        s.id,
                                        s.name?.trim() || s.id,
                                      ]),
                                    );
                                    const sessLabel = rule.sessionIDs?.length
                                      ? rule.sessionIDs.map((sid) => sessMap.get(sid) ?? sid).join(", ")
                                      : webhooksText.labelAllSessions;
                                    const draft = labelDrafts[index] ?? "";

                                    return (
                                      <div
                                        key={`${rule.channelID}:labeled:${index}`}
                                        className="flex flex-wrap items-center gap-1.5 rounded-control bg-background px-2.5 py-1.5 text-xs shadow-[inset_0_0_0_1px_var(--border)]"
                                      >
                                        <ChannelIcon type={ch?.type} icon={ch?.icon} size={13} tone="tinted" />
                                        <span className="font-medium text-foreground">{chName}</span>
                                        <span className="text-muted-foreground">/</span>
                                        <span className="truncate text-muted-foreground">{sessLabel}</span>
                                        {(rule.labels ?? []).map((lbl) => (
                                          <span
                                            key={lbl}
                                            className="inline-flex h-5 items-center gap-1 rounded-pill bg-muted pr-1 pl-2 text-[11px] font-medium text-foreground"
                                          >
                                            #{lbl}
                                            <button
                                              type="button"
                                              aria-label={formatMessage(eventsText.removeItem, { name: lbl })}
                                              onClick={() =>
                                                updateLabeledRule(index, (r) => {
                                                  const nextLabels = (r.labels ?? []).filter((x) => x !== lbl);
                                                  return {
                                                    channelID: r.channelID,
                                                    ...(r.sessionIDs?.length ? { sessionIDs: [...r.sessionIDs] } : {}),
                                                    ...(nextLabels.length > 0 ? { labels: nextLabels } : {}),
                                                  };
                                                })
                                              }
                                              className="inline-flex size-3.5 items-center justify-center rounded-full text-muted-foreground hover:bg-active hover:text-foreground"
                                            >
                                              <X className="size-2.5" aria-hidden />
                                            </button>
                                          </span>
                                        ))}
                                        <input
                                          type="text"
                                          value={draft}
                                          onChange={(e) =>
                                            setLabelDrafts((prev) => ({ ...prev, [index]: e.target.value }))
                                          }
                                          onKeyDown={(e) => {
                                            if (e.key === "Enter") {
                                              e.preventDefault();
                                              const nextLabel = draft.trim().replace(/^#/, "");
                                              if (!nextLabel) return;
                                              updateLabeledRule(index, (r) => ({
                                                ...r,
                                                labels: [...new Set([...(r.labels ?? []), nextLabel])],
                                              }));
                                              setLabelDrafts((prev) => ({ ...prev, [index]: "" }));
                                            }
                                          }}
                                          placeholder={webhooksText.addLabelPlaceholder}
                                          aria-label={webhooksText.addLabelPlaceholder}
                                          className="h-5 w-20 min-w-0 rounded-chip border border-border-subtle bg-transparent px-1.5 text-[11px] text-foreground outline-none focus:border-ring"
                                        />
                                        <span className="flex-1" />
                                        <button
                                          type="button"
                                          aria-label={webhooksText.removeRuleAria}
                                          onClick={() => updateLabeledRule(index, () => null)}
                                          className="inline-flex size-5 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                                        >
                                          <X className="size-3" aria-hidden />
                                        </button>
                                      </div>
                                    );
                                  })}
                                </div>
                              )}

                              <div className="divide-y divide-border-subtle overflow-hidden rounded-card shadow-[inset_0_0_0_1px_var(--border)]">
                                <label className="flex h-9 items-center gap-2 px-3 text-muted-foreground">
                                  <Search className="size-3.5 shrink-0" aria-hidden />
                                  <input
                                    type="search"
                                    value={channelQuery}
                                    onChange={(e) => setChannelQuery(e.target.value)}
                                    placeholder={webhooksText.channelSearchPlaceholder}
                                    aria-label={webhooksText.channelSearchPlaceholder}
                                    className="h-full min-w-0 flex-1 border-0 bg-transparent text-[12.5px] text-foreground outline-none placeholder:text-muted-foreground"
                                  />
                                </label>
                                <div className="max-h-[236px] divide-y divide-border-subtle overflow-y-auto">
                                  {channels.map((ch) => {
                                    const chName = channelLabel(ch);
                                    const qLower = channelQuery.trim().toLowerCase();
                                    const sessQuery = sessionQueryByChannelID.get(ch.id);
                                    const sessions = sessionsByChannelID.get(ch.id) ?? [];
                                    const plain = plainChannelState(ch.id);
                                    const selectedSessionIDs = plain.sessionIDs;
                                    const knownSessionIDSet = new Set(sessions.map((s) => s.id));
                                    const extraSessionRows = selectedSessionIDs
                                      .filter((sid) => !knownSessionIDSet.has(sid))
                                      .map((sid) => ({ id: sid, name: sid }));
                                    const allSessions = [
                                      ...sessions.map((s) => ({ id: s.id, name: s.name?.trim() || s.id })),
                                      ...extraSessionRows,
                                    ];
                                    const selfMatches = !qLower || chName.toLowerCase().includes(qLower);
                                    const shownSessions = allSessions.filter(
                                      (s) =>
                                        selfMatches ||
                                        s.name.toLowerCase().includes(qLower) ||
                                        s.id.toLowerCase().includes(qLower),
                                    );
                                    if (!selfMatches && shownSessions.length === 0) return null;

                                    const wholeSelected = plain.whole;
                                    const chState: "true" | "false" | "mixed" = wholeSelected
                                      ? "true"
                                      : selectedSessionIDs.length > 0
                                        ? "mixed"
                                        : "false";
                                    const sessionsIncomplete = Boolean(sessQuery?.data?.incomplete);
                                    const sessionsFromBackup = Boolean(sessQuery?.data?.fromBackup);
                                    const sessionsUnavailable = Boolean(
                                      sessQuery?.isError || sessQuery?.isPending || sessionsIncomplete,
                                    );

                                    return (
                                      <div key={ch.id} className="divide-y divide-border-subtle">
                                        <button
                                          type="button"
                                          role="checkbox"
                                          aria-checked={chState}
                                          title={chName}
                                          onClick={() => {
                                            markDirty();
                                            setPlainChannelRule(ch.id, wholeSelected ? null : { channelID: ch.id });
                                          }}
                                          className="flex min-h-[34px] w-full items-center gap-2 px-3 text-left text-[13px] hover:bg-hover"
                                        >
                                          <CheckSquare state={chState} />
                                          <ChannelIcon type={ch.type} icon={ch.icon} size={15} tone="tinted" />
                                          <span className="min-w-0 truncate text-foreground">{chName}</span>
                                        </button>
                                        {sessQuery?.isError && (
                                          <div className="flex items-center gap-2 pr-3 pl-9 py-1.5 text-xs text-destructive">
                                            <span className="flex-1 truncate">{webhooksText.scopeLoadFailed}</span>
                                            <button
                                              type="button"
                                              onClick={() => void sessQuery.refetch()}
                                              className="font-medium underline hover:opacity-80"
                                            >
                                              {webhooksText.scopeRetry}
                                            </button>
                                          </div>
                                        )}
                                        {sessionsIncomplete && !sessQuery?.isError && (
                                          <div
                                            data-scope-incomplete={ch.id}
                                            className="flex items-center gap-2 bg-warning-soft/60 pr-3 pl-9 py-1.5 text-xs text-warning"
                                          >
                                            <span className="flex-1 truncate">
                                              {sessionsFromBackup
                                                ? webhooksText.scopeBackupIncomplete
                                                : formatMessage(webhooksText.scopeTruncatedIncomplete, {
                                                    count: sessions.length,
                                                  })}
                                            </span>
                                          </div>
                                        )}
                                        {shownSessions.map((sess) => {
                                          const sessChecked =
                                            wholeSelected || selectedSessionIDs.includes(sess.id);
                                          return (
                                            <button
                                              key={`${ch.id}:${sess.id}`}
                                              type="button"
                                              role="checkbox"
                                              aria-checked={sessChecked}
                                              disabled={wholeSelected && sessionsUnavailable}
                                              title={sess.name}
                                              onClick={() => {
                                                markDirty();
                                                if (wholeSelected) {
                                                  if (sessionsUnavailable) return;
                                                  const remaining = allSessions
                                                    .map((s) => s.id)
                                                    .filter((id) => id !== sess.id);
                                                  setPlainChannelRule(
                                                    ch.id,
                                                    remaining.length > 0
                                                      ? { channelID: ch.id, sessionIDs: remaining }
                                                      : null,
                                                  );
                                                  return;
                                                }
                                                const nextList = selectedSessionIDs.includes(sess.id)
                                                  ? selectedSessionIDs.filter((id) => id !== sess.id)
                                                  : [...selectedSessionIDs, sess.id];
                                                setPlainChannelRule(
                                                  ch.id,
                                                  nextList.length > 0
                                                    ? { channelID: ch.id, sessionIDs: nextList }
                                                    : null,
                                                );
                                              }}
                                              className="flex min-h-[34px] w-full items-center gap-2 pr-3 pl-9 text-left text-[13px] hover:bg-hover disabled:opacity-50"
                                            >
                                              <CheckSquare state={sessChecked ? "true" : "false"} />
                                              <span className="min-w-0 truncate text-foreground">{sess.name}</span>
                                            </button>
                                          );
                                        })}
                                      </div>
                                    );
                                  })}

                                  {unknownPlainChannelIDs.map((chID) => {
                                    const plain = plainChannelState(chID);
                                    const chState: "true" | "false" | "mixed" = plain.whole
                                      ? "true"
                                      : plain.sessionIDs.length > 0
                                        ? "mixed"
                                        : "false";
                                    return (
                                      <div key={`unknown:${chID}`} className="divide-y divide-border-subtle">
                                        <button
                                          type="button"
                                          role="checkbox"
                                          aria-checked={chState}
                                          onClick={() => {
                                            markDirty();
                                            setPlainChannelRule(chID, null);
                                          }}
                                          className="flex min-h-[34px] w-full items-center gap-2 px-3 text-left text-[13px] hover:bg-hover"
                                        >
                                          <CheckSquare state={chState} />
                                          <span className="min-w-0 truncate font-mono text-xs text-foreground">
                                            {chID}
                                          </span>
                                        </button>
                                        {plain.sessionIDs.map((sid) => (
                                          <button
                                            key={`${chID}:${sid}`}
                                            type="button"
                                            role="checkbox"
                                            aria-checked="true"
                                            onClick={() => {
                                              markDirty();
                                              const nextList = plain.sessionIDs.filter((id) => id !== sid);
                                              setPlainChannelRule(
                                                chID,
                                                nextList.length > 0
                                                  ? { channelID: chID, sessionIDs: nextList }
                                                  : null,
                                              );
                                            }}
                                            className="flex min-h-[34px] w-full items-center gap-2 pr-3 pl-9 text-left text-[13px] hover:bg-hover"
                                          >
                                            <CheckSquare state="true" />
                                            <span className="min-w-0 truncate font-mono text-xs text-foreground">
                                              {sid}
                                            </span>
                                          </button>
                                        ))}
                                      </div>
                                    );
                                  })}
                                </div>
                              </div>
                            </>
                          )}
                        </div>
                      )}

                      {domain === "automation" && automationDomainActive && (
                        <div
                          role="group"
                          aria-label={webhooksText.automationScope}
                          data-scope-section="automation"
                          className="mt-2.5 ml-6 grid gap-2 border-t border-border-subtle pt-3"
                        >
                          <span className="text-[12.5px] font-medium text-foreground">
                            {webhooksText.automationScope}
                          </span>
                          <div className="flex gap-0.5 rounded-[7px] bg-seg-track p-0.5">
                            <button
                              type="button"
                              aria-pressed={autoSel.all}
                              onClick={() => {
                                markDirty();
                                setAutoSel((prev) => ({ ...prev, all: true }));
                              }}
                              className={cn(
                                "h-7 flex-1 rounded-[5px] text-[12.5px] transition-colors",
                                autoSel.all
                                  ? "sidebar-active font-medium text-foreground"
                                  : "text-muted-foreground hover:text-foreground",
                              )}
                            >
                              {webhooksText.allAutomations}
                            </button>
                            <button
                              type="button"
                              aria-pressed={!autoSel.all}
                              onClick={() => {
                                markDirty();
                                setAutoSel((prev) => ({ ...prev, all: false }));
                              }}
                              className={cn(
                                "h-7 flex-1 rounded-[5px] text-[12.5px] transition-colors",
                                !autoSel.all
                                  ? "sidebar-active font-medium text-foreground"
                                  : "text-muted-foreground hover:text-foreground",
                              )}
                            >
                              {webhooksText.specificBotsOrRules}
                            </button>
                          </div>

                          {!autoSel.all && (
                            <div className="divide-y divide-border-subtle overflow-hidden rounded-card shadow-[inset_0_0_0_1px_var(--border)]">
                              <label className="flex h-9 items-center gap-2 px-3 text-muted-foreground">
                                <Search className="size-3.5 shrink-0" aria-hidden />
                                <input
                                  type="search"
                                  value={autoQuery}
                                  onChange={(e) => setAutoQuery(e.target.value)}
                                  placeholder={webhooksText.automationSearchPlaceholder}
                                  aria-label={webhooksText.automationSearchPlaceholder}
                                  className="h-full min-w-0 flex-1 border-0 bg-transparent text-[12.5px] text-foreground outline-none placeholder:text-muted-foreground"
                                />
                              </label>
                              {automationsQuery.isError && (
                                <div className="flex items-center gap-2 px-3 py-1.5 text-xs text-destructive">
                                  <span className="flex-1 truncate">{webhooksText.scopeLoadFailed}</span>
                                  <button
                                    type="button"
                                    onClick={() => void automationsQuery.refetch()}
                                    className="font-medium underline hover:opacity-80"
                                  >
                                    {webhooksText.scopeRetry}
                                  </button>
                                </div>
                              )}
                              {automationsIncomplete && !automationsQuery.isError && (
                                <div
                                  data-scope-incomplete="automations"
                                  className="flex items-center gap-2 bg-warning-soft/60 px-3 py-1.5 text-xs text-warning"
                                >
                                  <span className="flex-1 truncate">
                                    {formatMessage(webhooksText.scopeTruncatedIncomplete, {
                                      count: automations.length,
                                    })}
                                  </span>
                                </div>
                              )}
                              <div className="max-h-[236px] divide-y divide-border-subtle overflow-y-auto">
                                {bots.map((bot) => {
                                  const qLower = autoQuery.trim().toLowerCase();
                                  const botRules = automations.filter((r) => r.botID === bot.id);
                                  const botRuleIDs = botRules.map((r) => r.id);
                                  const selfMatch = !qLower || bot.name.toLowerCase().includes(qLower);
                                  const shownRules = botRules.filter(
                                    (r) => selfMatch || r.name.toLowerCase().includes(qLower),
                                  );
                                  if (!selfMatch && shownRules.length === 0) return null;

                                  const wholeBot = autoSel.botIDs.includes(bot.id);
                                  const botState: "true" | "false" | "mixed" = wholeBot
                                    ? "true"
                                    : botRuleIDs.some((id) => autoSel.automationIDs.includes(id))
                                      ? "mixed"
                                      : "false";
                                  const rulesUnavailable = Boolean(
                                    automationsQuery.isError ||
                                      automationsQuery.isPending ||
                                      automationsIncomplete,
                                  );

                                  return (
                                    <div key={bot.id} className="divide-y divide-border-subtle">
                                      <button
                                        type="button"
                                        role="checkbox"
                                        aria-checked={botState}
                                        title={bot.name}
                                        onClick={() => {
                                          markDirty();
                                          setAutoSel((prev) => ({
                                            ...prev,
                                            botIDs: wholeBot
                                              ? prev.botIDs.filter((id) => id !== bot.id)
                                              : [...prev.botIDs, bot.id],
                                            automationIDs: prev.automationIDs.filter(
                                              (id) => !botRuleIDs.includes(id),
                                            ),
                                          }));
                                        }}
                                        className="flex min-h-[34px] w-full items-center gap-2 px-3 text-left text-[13px] hover:bg-hover"
                                      >
                                        <CheckSquare state={botState} />
                                        <BotIcon className="size-[15px] shrink-0 text-event-bot" aria-hidden />
                                        <span className="min-w-0 truncate text-foreground">{bot.name}</span>
                                      </button>
                                      {shownRules.map((rule) => {
                                        const ruleChecked =
                                          wholeBot || autoSel.automationIDs.includes(rule.id);
                                        return (
                                          <button
                                            key={rule.id}
                                            type="button"
                                            role="checkbox"
                                            aria-checked={ruleChecked}
                                            disabled={wholeBot && rulesUnavailable}
                                            title={rule.name}
                                            onClick={() => {
                                              markDirty();
                                              setAutoSel((prev) => {
                                                if (prev.botIDs.includes(bot.id)) {
                                                  if (rulesUnavailable) return prev;
                                                  return {
                                                    ...prev,
                                                    botIDs: prev.botIDs.filter((id) => id !== bot.id),
                                                    automationIDs: [
                                                      ...new Set([
                                                        ...prev.automationIDs.filter((id) => id !== rule.id),
                                                        ...botRuleIDs.filter((id) => id !== rule.id),
                                                      ]),
                                                    ],
                                                  };
                                                }
                                                const nextIDs = prev.automationIDs.includes(rule.id)
                                                  ? prev.automationIDs.filter((id) => id !== rule.id)
                                                  : [...prev.automationIDs, rule.id];
                                                return { ...prev, automationIDs: nextIDs };
                                              });
                                            }}
                                            className="flex min-h-[34px] w-full items-center gap-2 pr-3 pl-9 text-left text-[13px] hover:bg-hover disabled:opacity-50"
                                          >
                                            <CheckSquare state={ruleChecked ? "true" : "false"} />
                                            <span className="min-w-0 flex-1 truncate text-foreground">
                                              {rule.name}
                                            </span>
                                            <span className="shrink-0 text-[11.5px] text-muted-foreground">
                                              {triggerShortTag(rule.trigger)}
                                            </span>
                                          </button>
                                        );
                                      })}
                                    </div>
                                  );
                                })}

                                {unknownBotIDs.map((botID) => (
                                  <button
                                    key={`unknown-bot:${botID}`}
                                    type="button"
                                    role="checkbox"
                                    aria-checked="true"
                                    onClick={() => {
                                      markDirty();
                                      setAutoSel((prev) => ({
                                        ...prev,
                                        botIDs: prev.botIDs.filter((id) => id !== botID),
                                      }));
                                    }}
                                    className="flex min-h-[34px] w-full items-center gap-2 px-3 text-left text-[13px] hover:bg-hover"
                                  >
                                    <CheckSquare state="true" />
                                    <BotIcon className="size-[15px] shrink-0 text-event-bot" aria-hidden />
                                    <span className="min-w-0 flex-1 truncate font-mono text-xs text-foreground">
                                      {botID}
                                    </span>
                                  </button>
                                ))}

                                {automations
                                  .filter((r) => !r.botID)
                                  .filter((r) => {
                                    const qLower = autoQuery.trim().toLowerCase();
                                    return !qLower || r.name.toLowerCase().includes(qLower);
                                  })
                                  .map((rule) => {
                                    const checked = autoSel.automationIDs.includes(rule.id);
                                    return (
                                      <button
                                        key={rule.id}
                                        type="button"
                                        role="checkbox"
                                        aria-checked={checked}
                                        title={rule.name}
                                        onClick={() => {
                                          markDirty();
                                          setAutoSel((prev) => ({
                                            ...prev,
                                            automationIDs: checked
                                              ? prev.automationIDs.filter((id) => id !== rule.id)
                                              : [...prev.automationIDs, rule.id],
                                          }));
                                        }}
                                        className="flex min-h-[34px] w-full items-center gap-2 px-3 text-left text-[13px] hover:bg-hover"
                                      >
                                        <CheckSquare state={checked ? "true" : "false"} />
                                        <span className="min-w-0 flex-1 truncate text-foreground">
                                          {rule.name}
                                        </span>
                                        <span className="shrink-0 text-[11.5px] text-muted-foreground">
                                          {triggerShortTag(rule.trigger)}
                                        </span>
                                      </button>
                                    );
                                  })}

                                {unknownAutoIDs.map((autoID) => (
                                  <button
                                    key={`unknown-auto:${autoID}`}
                                    type="button"
                                    role="checkbox"
                                    aria-checked="true"
                                    onClick={() => {
                                      markDirty();
                                      setAutoSel((prev) => ({
                                        ...prev,
                                        automationIDs: prev.automationIDs.filter((id) => id !== autoID),
                                      }));
                                    }}
                                    className="flex min-h-[34px] w-full items-center gap-2 px-3 text-left text-[13px] hover:bg-hover"
                                  >
                                    <CheckSquare state="true" />
                                    <span className="min-w-0 flex-1 truncate font-mono text-xs text-foreground">
                                      {autoID}
                                    </span>
                                  </button>
                                ))}
                              </div>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            </div>

            <div className="rounded-card shadow-[inset_0_0_0_1px_var(--border)]">
              <button
                type="button"
                aria-expanded={advOpen}
                onClick={() => {
                  const next = !advOpen;
                  setAdvOpen(next);
                  if (next) {
                    setTimeout(() => {
                      if (bodyRef.current) bodyRef.current.scrollTop = bodyRef.current.scrollHeight;
                    }, 30);
                  }
                }}
                className="flex h-10 w-full items-center gap-2 px-3 text-[12.5px] font-medium text-foreground"
              >
                {advOpen ? (
                  <ChevronDown className="size-3.5 text-muted-foreground" aria-hidden />
                ) : (
                  <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
                )}
                <span>{webhooksText.advancedSection}</span>
                <span className="flex-1" />
                {!advOpen && (
                  <span className="text-xs font-normal text-muted-foreground">{advSummary}</span>
                )}
              </button>
              {advOpen && (
                <div className="px-3 pt-1 pb-3.5">
                  <Field
                    label={webhooksText.signingSecret}
                    fieldKey={`${uid}-secret`}
                    error={!validSecret ? webhooksText.secretInvalid : undefined}
                  >
                    {(p) => (
                      <Input
                        {...p}
                        value={secret}
                        onChange={(e) => {
                          markDirty();
                          setSecret(e.target.value.trim());
                          testSeqRef.current += 1;
                          setTestResult(null);
                        }}
                        placeholder={webhook ? "whsec_••••••••••••" : webhooksText.secretAutoPlaceholder}
                        autoComplete="off"
                        spellCheck={false}
                        className="font-mono text-[12.5px]"
                      />
                    )}
                  </Field>
                </div>
              )}
            </div>
          </div>
        </div>

        <footer className="flex shrink-0 items-center justify-end gap-2 border-t border-border-subtle px-5 py-3">
          {confirmDiscard ? (
            <>
              <span className="flex-1 text-[13px] font-medium text-foreground">
                {webhooksText.discardConfirm}
              </span>
              <Button type="button" variant="ghost" onClick={() => setConfirmDiscard(false)}>
                {webhooksText.continueEditing}
              </Button>
              <Button type="button" variant="destructive" onClick={onClose}>
                {webhooksText.discardBtn}
              </Button>
            </>
          ) : (
            <>
              <Button type="button" variant="ghost" disabled={submitting} onClick={requestClose}>
                {webhooksText.cancel}
              </Button>
              <Button
                type="button"
                disabled={!canSubmit}
                loading={submitting}
                onClick={() => void handleSave()}
              >
                {webhook ? webhooksText.saveBtn : webhooksText.createBtn}
              </Button>
            </>
          )}
        </footer>
      </aside>
    </div>
  );
}

function CheckSquare({ state }: { state: "true" | "false" | "mixed" }) {
  return (
    <span
      className={cn(
        "inline-flex size-4 shrink-0 items-center justify-center rounded-chip",
        state === "false"
          ? "bg-background text-transparent shadow-[inset_0_0_0_1px_var(--input)]"
          : "bg-primary text-primary-foreground",
      )}
    >
      {state === "mixed" ? (
        <span className="h-[2px] w-2 rounded-[1px] bg-current" />
      ) : (
        <Check className="size-3" aria-hidden />
      )}
    </span>
  );
}
