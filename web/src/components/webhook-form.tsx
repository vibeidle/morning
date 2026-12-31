import { useMutation, useQuery } from "@tanstack/react-query";
import {
  AlertCircle,
  Bot as BotIcon,
  Check,
  CheckCircle2,
  Loader2,
  Plus,
  Search,
  Tag,
  X,
} from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { SessionChipList, SessionPickerDialog } from "@/components/channel-session-picker";
import { Button } from "@/components/ui/button";
import { useNotifyDirty } from "@/components/ui/dirty-leave-guard";
import { Field, FormAdvancedSection, FormSection, Input } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import {
  client,
  errorMessage,
  unwrap,
  type Automation,
  type Channel,
  type EventTypeItem,
  type IdentityLabelsResp,
  type Page as ListPage,
  type Schemas,
  type SessionRule,
  type Webhook,
  type WebhookProbeResp,
  type WebhookScopeReq,
} from "@/lib/api";
import { useBots } from "@/lib/bots";
import { channelLabel, channelSourceDeviceName, useChannels, useChannelsTraits } from "@/lib/channels";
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
import { automationsText } from "@/locales/automations";
import { eventDisplayLabel, eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { webhooksText } from "@/locales/webhooks";
import { formatMsDuration } from "./events/event-visual";

export type WebhookBody = Schemas["http.CreateWebhookReq"];

const MAX_ENUM_PAGES = 20;

interface EnumeratedList<T> {
  items: T[];
  incomplete: boolean;
}

async function readAllPagesBounded<T>(
  fetchPage: (after?: string) => Promise<{ page: ListPage<T> }>,
  maxPages = MAX_ENUM_PAGES,
): Promise<EnumeratedList<T>> {
  const tracker = new CursorTracker("after");
  const all: T[] = [];
  let after: string | undefined;
  for (let pageIndex = 0; pageIndex < maxPages; pageIndex++) {
    const res = await fetchPage(after);
    const page = res.page;
    tracker.accept(page, after);
    all.push(...(page.items ?? []));
    if (!page.pagination?.has_more_after || !page.pagination.after_cursor) {
      return { items: all, incomplete: false };
    }
    after = page.pagination.after_cursor;
  }
  return { items: all, incomplete: true };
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

export interface WebhookFormProps {
  webhook?: Webhook;
  onCancel: () => void;
  onSubmit: (body: WebhookBody) => Promise<unknown>;
  onDirtyChange?: (dirty: boolean) => void;
}

/**
 * WebhookForm renders the unified full-page settings form for creating or editing a Webhook.
 * Uses borderless FormSections capped at --doc-width (896px), the shared ChannelSessionRulesPicker,
 * dynamic domain-scoped sections, a collapsed signing secret section, and a sticky bottom bar.
 */
export function WebhookForm({
  webhook,
  onCancel,
  onSubmit,
  onDirtyChange,
}: WebhookFormProps) {
  useLocale();
  const uid = useId();
  const urlRef = useRef<HTMLInputElement>(null);

  const [url, setURL] = useState(webhook?.url ?? "");
  const [name, setName] = useState(webhook?.name ?? "");
  const [events, setEvents] = useState<string[]>(webhook?.events ?? ["message.created"]);
  const [channelSel, setChannelSel] = useState<ChannelSelection>(() => initChannelSelection(webhook));
  const [autoSel, setAutoSel] = useState<AutomationSelection>(() => initAutomationSelection(webhook));
  const [secret, setSecret] = useState("");
  const [advOpen, setAdvOpen] = useState(false);

  const [customInput, setCustomInput] = useState("");
  const [customErr, setCustomErr] = useState<PatternValidationError>(null);
  const [autoQuery, setAutoQuery] = useState("");
  const [urlTouched, setUrlTouched] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [submitErr, setSubmitErr] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [testResult, setTestResult] = useState<
    | { ok: true; statusCode: number; durationMs: number }
    | { ok: false; statusCode?: number; durationMs?: number; errorText?: string }
    | null
  >(null);

  useNotifyDirty(dirty, onDirtyChange);

  const testSeqRef = useRef(0);
  const currentURLRef = useRef(url.trim());
  currentURLRef.current = url.trim();

  useEffect(() => {
    if (!webhook) {
      urlRef.current?.focus();
    }
  }, [webhook]);

  const typesQuery = useQuery({
    queryKey: ["events-types"],
    queryFn: async () =>
      (await unwrap<{ items: EventTypeItem[] }>(client.GET("/api/v1/events/types"))).items ?? [],
    staleTime: 30_000,
  });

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

  const botsQuery = useBots(automationDomainActive);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const automationsQuery = useQuery({
    queryKey: ["webhook-scope-automations-all"],
    enabled: automationDomainActive,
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

  const trimmedURL = url.trim();
  const validURL = /^https?:\/\/[^\s/]+\.?[^\s]*$/i.test(trimmedURL);
  const validSecret = !secret.trim() || /^whsec_.{8,}$/.test(secret.trim());
  const validChannelRules = buildChannelRules(channelSel);
  const autoSelectionCount = autoSel.botIDs.length + autoSel.automationIDs.length;

  const validChannelScope = !channelDomainActive || channelSel.all || validChannelRules.length > 0;
  const validAutoScope = !automationDomainActive || autoSel.all || autoSelectionCount > 0;
  const canSubmit = validURL && events.length > 0 && validChannelScope && validAutoScope && validSecret && !submitting;
  const canTestURL = validURL && validSecret && !testMutation.isPending;

  const markDirty = () => {
    setDirty(true);
    setSubmitErr("");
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
      setDirty(false);
    } catch (err) {
      setSubmitErr(errorMessage(err));
    } finally {
      setSubmitting(false);
    }
  };

  const advSummary = secret.trim()
    ? webhooksText.advancedSummaryCustom
    : webhook
      ? webhooksText.advancedSummaryKeep
      : webhooksText.advancedSummaryAuto;

  const urlHint = testMutation.isPending ? (
    <span role="status" className="inline-flex items-center gap-1.5 text-muted-foreground">
      <Loader2 className="size-3.5 animate-spin" aria-hidden />
      <span>{webhooksText.testing}</span>
    </span>
  ) : testResult ? (
    <span role="status" className="inline-flex items-center gap-1.5 tabular">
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
    </span>
  ) : (
    webhooksText.testIdleHint
  );

  return (
    <form
      data-webhook-form=""
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        void handleSave();
      }}
      className="flex min-h-full flex-col"
    >
      <div className="mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) flex-1 py-6 docked:w-[calc(100%-3rem)] docked:py-7">
        <div className="grid min-w-0 gap-6">
          {submitErr && (
            <div role="alert" className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive">
              {submitErr}
            </div>
          )}

          <FormSection
            divided={false}
            title={webhooksText.basicInfoTitle}
            description={webhooksText.basicInfoDesc}
          >
            <Field label={webhooksText.nameLabel} hint={webhooksText.nameHint} fieldKey="name">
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

            <Field
              label={webhooksText.targetUrl}
              required
              fieldKey="url"
              hint={urlHint}
              error={urlTouched && url.trim() && !validURL ? webhooksText.invalidUrl : undefined}
            >
              {(p) => (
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
                    className="min-w-0 flex-1 font-mono text-[13px]"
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
              )}
            </Field>
          </FormSection>

          <FormSection
            title={webhooksText.subscribedEvents}
            description={webhooksText.subscribedEventsDesc}
          >
            <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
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
                  <div key={domain} data-webhook-domain={domain} className="px-3.5 py-2.5">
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
                      className="flex min-h-7 w-full items-center gap-2.5 rounded-control text-left text-[13px] font-medium text-foreground"
                    >
                      <CheckSquare state={groupCheckedState} />
                      <span>{domainTitle}</span>
                    </button>

                    <div className="@container pl-6">
                      <div className="grid grid-cols-1 gap-x-4 @[496px]:grid-cols-2">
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
                              className="flex min-h-7 min-w-0 items-center gap-2.5 rounded-control text-left text-[13px] disabled:opacity-50"
                            >
                              <CheckSquare state={checked ? "true" : "false"} />
                              <span className="whitespace-nowrap text-foreground">{eventDisplayLabel(id)}</span>
                              <span className="min-w-0 truncate font-mono text-xs text-muted-foreground">
                                {id}
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </div>

                    {ownItems.length > 0 && (
                      <>
                        <div className="pt-2 pb-0.5 pl-6 text-xs font-medium text-muted-foreground">
                          {webhooksText.discoveredChannelEvents}
                        </div>
                        <div className="@container pl-6">
                          <div className="grid grid-cols-1 gap-x-4 @[496px]:grid-cols-2">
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
                                  className="flex min-h-7 min-w-0 items-center gap-2.5 rounded-control text-left text-[13px] disabled:opacity-50"
                                >
                                  <CheckSquare state={checked ? "true" : "false"} />
                                  <span className="min-w-0 truncate font-mono text-xs text-foreground">{id}</span>
                                </button>
                              );
                            })}
                          </div>
                        </div>
                      </>
                    )}
                  </div>
                );
              })}
            </div>

            <div className="flex items-center gap-2">
              <span className="relative min-w-0 flex-1">
                <Input
                  value={customInput}
                  onChange={(e) => {
                    setCustomInput(e.target.value);
                    setCustomErr(null);
                  }}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                      e.preventDefault();
                      addCustomPattern();
                    }
                  }}
                  placeholder={webhooksText.eventInputPlaceholder}
                  aria-label={webhooksText.eventInputAria}
                  autoComplete="off"
                  spellCheck={false}
                  className={cn(
                    "pr-24 font-mono text-[13px]",
                    customErr && "inset-ring-destructive",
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
          </FormSection>

          {channelDomainActive && (
            <div data-scope-section="channel" className="border-t border-border-subtle pt-5">
              <FormSection
                divided={false}
                title={webhooksText.channelScope}
                description={webhooksText.channelScopeDesc}
              >
                <div
                  role="group"
                  aria-label={webhooksText.channelScope}
                  className="inline-flex justify-self-start gap-0.5 rounded-[7px] bg-seg-track p-0.5"
                >
                  <button
                    type="button"
                    aria-pressed={channelSel.all}
                    onClick={() => {
                      markDirty();
                      setChannelSel((prev) => ({ ...prev, all: true }));
                    }}
                    className={cn(
                      "h-7 rounded-[5px] px-3 text-[12.5px] transition-colors",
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
                      "h-7 rounded-[5px] px-3 text-[12.5px] transition-colors",
                      !channelSel.all
                        ? "sidebar-active font-medium text-foreground"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {webhooksText.specificChannelsAndSessions}
                  </button>
                </div>

                {!channelSel.all && (
                  <WebhookChannelRulesCard
                    value={channelSel.rules}
                    initialSessionNames={webhook?.sessionNames}
                    onChange={(nextRules) => {
                      markDirty();
                      setChannelSel((prev) => ({ ...prev, rules: nextRules }));
                    }}
                  />
                )}
              </FormSection>
            </div>
          )}

          {automationDomainActive && (
            <div data-scope-section="automation" className="border-t border-border-subtle pt-5">
              <FormSection
                divided={false}
                title={webhooksText.automationScope}
                description={webhooksText.automationScopeDesc}
              >
                <div
                  role="group"
                  aria-label={webhooksText.automationScope}
                  className="inline-flex justify-self-start gap-0.5 rounded-[7px] bg-seg-track p-0.5"
                >
                  <button
                    type="button"
                    aria-pressed={autoSel.all}
                    onClick={() => {
                      markDirty();
                      setAutoSel((prev) => ({ ...prev, all: true }));
                    }}
                    className={cn(
                      "h-7 rounded-[5px] px-3 text-[12.5px] transition-colors",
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
                      "h-7 rounded-[5px] px-3 text-[12.5px] transition-colors",
                      !autoSel.all
                        ? "sidebar-active font-medium text-foreground"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {webhooksText.specificBotsOrRules}
                  </button>
                </div>

                {!autoSel.all && (
                  <div className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
                    <label className="flex h-9 items-center gap-2 px-3 text-muted-foreground">
                      <Search className="size-3.5 shrink-0" aria-hidden />
                      <input
                        type="search"
                        value={autoQuery}
                        onChange={(e) => setAutoQuery(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") e.preventDefault();
                        }}
                        placeholder={webhooksText.automationSearchPlaceholder}
                        aria-label={webhooksText.automationSearchPlaceholder}
                        autoCapitalize="none"
                        autoCorrect="off"
                        spellCheck={false}
                        autoComplete="off"
                        className="h-full min-w-0 flex-1 border-0 bg-transparent text-[13px] text-foreground outline-none placeholder:text-muted-foreground"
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
                    <div className="max-h-72 divide-y divide-border-subtle overflow-y-auto">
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
                              className="flex min-h-9 w-full items-center gap-2.5 px-3.5 text-left text-[13px] hover:bg-hover"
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
                                  className="flex min-h-9 w-full items-center gap-2.5 pr-3.5 pl-10 text-left text-[13px] hover:bg-hover disabled:opacity-50"
                                >
                                  <CheckSquare state={ruleChecked ? "true" : "false"} />
                                  <span className="min-w-0 flex-1 truncate text-foreground">
                                    {rule.name}
                                  </span>
                                  <span className="shrink-0 text-xs text-muted-foreground">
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
                          className="flex min-h-9 w-full items-center gap-2.5 px-3.5 text-left text-[13px] hover:bg-hover"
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
                              className="flex min-h-9 w-full items-center gap-2.5 px-3.5 text-left text-[13px] hover:bg-hover"
                            >
                              <CheckSquare state={checked ? "true" : "false"} />
                              <span className="min-w-0 flex-1 truncate text-foreground">
                                {rule.name}
                              </span>
                              <span className="shrink-0 text-xs text-muted-foreground">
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
                          className="flex min-h-9 w-full items-center gap-2.5 px-3.5 text-left text-[13px] hover:bg-hover"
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
              </FormSection>
            </div>
          )}

          <FormSection
            title={webhooksText.advancedSection}
            description={webhooksText.advancedDesc}
          >
            <FormAdvancedSection
              title={webhooksText.signingSecret}
              summary={advSummary}
              open={advOpen}
              onOpenChange={setAdvOpen}
            >
              <Field
                label={webhooksText.signingSecret}
                fieldKey={`${uid}-secret`}
                hint={webhook ? webhooksText.secretHintEdit : webhooksText.secretHintCreate}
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
                    className="font-mono text-[13px]"
                  />
                )}
              </Field>
            </FormAdvancedSection>
          </FormSection>
        </div>
      </div>

      <footer className="sticky bottom-0 z-10 mt-auto border-t border-border-subtle bg-background/95 py-3 backdrop-blur-xs">
        <div className="mx-auto flex w-[calc(100%-2rem)] max-w-(--doc-width) flex-wrap items-center justify-between gap-3 docked:w-[calc(100%-3rem)]">
          <span aria-live="polite" className="min-w-0 text-xs text-muted-foreground">
            {dirty ? webhooksText.unsavedChanges : webhooksText.noUnsavedChanges}
          </span>
          <div className="flex shrink-0 items-center gap-2">
            <Button type="button" variant="outline" disabled={submitting} onClick={onCancel}>
              {webhooksText.cancel}
            </Button>
            <Button type="submit" disabled={!canSubmit} loading={submitting}>
              {webhook ? webhooksText.saveBtn : webhooksText.createBtn}
            </Button>
          </div>
        </div>
      </footer>
    </form>
  );
}

function WebhookChannelRuleRow({
  rule,
  channel,
  noSessionsTrait,
  toolsLoading,
  mergedKnownNames,
  labelSuggestions,
  onUpdate,
  onRemove,
  onKnownSessions,
}: {
  rule: SessionRule;
  channel?: Channel;
  noSessionsTrait: boolean;
  toolsLoading: boolean;
  mergedKnownNames: Record<string, string>;
  labelSuggestions: string[];
  onUpdate: (next: SessionRule) => void;
  onRemove: () => void;
  onKnownSessions: (items: Array<{ id: string; name?: string }>) => void;
}) {
  const [tagOpen, setTagOpen] = useState(false);
  const [draft, setDraft] = useState("");
  const ids = rule.sessionIDs ?? [];
  const ruleLabels = rule.labels ?? [];
  const channelName = channel ? channelLabel(channel) : rule.channelID;
  const sourceDevice = channel ? channelSourceDeviceName(channel) : "";
  const existingLabels = useMemo(() => new Set(ruleLabels), [ruleLabels]);
  const unusedSuggestions = useMemo(
    () => labelSuggestions.filter((item) => !existingLabels.has(item)).slice(0, 8),
    [labelSuggestions, existingLabels],
  );

  const scopeSummary = noSessionsTrait
    ? automationsText.channelNoSessionsBadge
    : ids.length > 0 && ruleLabels.length > 0
      ? formatMessage(webhooksText.ruleScopeSessionsAndLabels, { sessions: ids.length, labels: ruleLabels.length })
      : ids.length > 0
        ? formatMessage(webhooksText.ruleScopeSessions, { count: ids.length })
        : ruleLabels.length > 0
          ? formatMessage(webhooksText.ruleScopeLabels, { count: ruleLabels.length })
          : webhooksText.ruleScopeAll;

  const subtitle = sourceDevice
    ? `${scopeSummary} · ${formatMessage(webhooksText.ruleSourceDevice, { device: sourceDevice })}`
    : scopeSummary;

  const addLabel = (raw: string, preserveRaw = false) => {
    const trimmed = raw.trim();
    if (!trimmed) return;
    const normalized = preserveRaw || labelSuggestions.includes(trimmed) ? trimmed : trimmed.replace(/^#/, "");
    if (!normalized || existingLabels.has(normalized)) return;
    onUpdate({ ...rule, labels: [...ruleLabels, normalized] });
    setDraft("");
  };

  return (
    <div role="group" aria-label={channelName} className="grid">
      <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5">
        <div className="flex min-w-0 flex-1 items-center gap-2.5">
          <ChannelIcon type={channel?.type} icon={channel?.icon} size={18} tone="tinted" />
          <div className="grid min-w-0 gap-0.5">
            <span className="truncate text-[13px] font-medium text-foreground" data-interface-language-exempt>
              {channelName}
            </span>
            <span className="truncate text-xs text-muted-foreground">{subtitle}</span>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          {!noSessionsTrait && (
            <>
              <SessionPickerDialog
                channelID={rule.channelID}
                channelName={channelName}
                selectedIDs={ids}
                disabled={toolsLoading}
                onChange={(nextIDs) =>
                  onUpdate({
                    ...rule,
                    ...(nextIDs.length > 0 ? { sessionIDs: nextIDs } : { sessionIDs: undefined }),
                  })
                }
                triggerLabel={automationsText.selectSessions}
                onKnownSessions={onKnownSessions}
              />
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-expanded={tagOpen}
                onClick={() => setTagOpen((prev) => !prev)}
                className="gap-1 whitespace-nowrap"
              >
                <Tag className="size-3.5" aria-hidden />
                {webhooksText.labelsBtn}
              </Button>
            </>
          )}
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={formatMessage(webhooksText.removeRuleAria, { name: channelName })}
            onClick={onRemove}
          >
            <X className="size-3.5" aria-hidden />
          </Button>
        </div>
      </div>

      {noSessionsTrait && (
        <p className="px-3.5 pb-2.5 pl-[42px] text-xs text-muted-foreground">
          {automationsText.channelNoSessionsHint}
        </p>
      )}

      {(ids.length > 0 || ruleLabels.length > 0) && (
        <div className="flex flex-wrap items-center gap-1.5 px-3.5 pb-3 pl-[42px]">
          {ids.length > 0 && (
            <SessionChipList
              channelID={rule.channelID}
              sessionIDs={ids}
              knownNames={mergedKnownNames}
              onRemove={(id) => {
                const next = ids.filter((item) => item !== id);
                onUpdate({ ...rule, ...(next.length > 0 ? { sessionIDs: next } : { sessionIDs: undefined }) });
              }}
            />
          )}
          {ruleLabels.map((label) => (
            <span
              key={label}
              className="inline-flex max-w-full items-center gap-1 rounded-chip border bg-muted/60 px-2 py-0.5 text-xs text-foreground whitespace-nowrap"
            >
              {!label.startsWith("#") && <span aria-hidden className="text-muted-foreground">#</span>}
              <span className="truncate">{label}</span>
              <button
                type="button"
                aria-label={`${automationsText.remove} ${label}`}
                onClick={() => {
                  const next = ruleLabels.filter((item) => item !== label);
                  onUpdate({ ...rule, labels: next.length ? next : undefined });
                }}
                className="rounded p-0.5 text-muted-foreground hover:text-foreground"
              >
                <X className="size-3" aria-hidden />
              </button>
            </span>
          ))}
        </div>
      )}

      {!noSessionsTrait && tagOpen && (
        <div className="grid gap-1.5 px-3.5 pb-3 pl-[42px]" data-rule-labels="">
          <div className="flex items-center gap-1.5">
            <Input
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing) return;
                if (e.key === "Enter") {
                  e.preventDefault();
                  addLabel(draft);
                }
              }}
              placeholder={webhooksText.addLabelPlaceholder}
              aria-label={webhooksText.addLabelAria}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              className="h-7 text-xs"
            />
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!draft.trim()}
              onClick={() => addLabel(draft)}
              className="h-7 shrink-0 px-2 text-xs whitespace-nowrap"
            >
              {automationsText.add}
            </Button>
          </div>
          {unusedSuggestions.length > 0 && (
            <div className="flex flex-wrap items-center gap-1">
              {unusedSuggestions.map((item) => (
                <button
                  key={item}
                  type="button"
                  onClick={() => addLabel(item, true)}
                  className="inline-flex h-6 items-center gap-1 rounded-pill border border-dashed border-border bg-card px-2 text-[11px] text-muted-foreground transition-colors hover:border-primary/40 hover:text-foreground"
                >
                  <Plus className="size-2.5" aria-hidden />
                  <span>{item}</span>
                </button>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function WebhookChannelRulesCard({
  value,
  onChange,
  initialSessionNames,
}: {
  value: SessionRule[];
  onChange: (next: SessionRule[]) => void;
  initialSessionNames?: Record<string, string>;
}) {
  const [addOpen, setAddOpen] = useState(false);
  const channels = useChannels();
  const labelsQuery = useQuery({
    queryKey: ["identity-labels"],
    staleTime: 30_000,
    retry: false,
    queryFn: () => unwrap<IdentityLabelsResp>(client.GET("/api/v1/identities/labels")),
  });
  const labelSuggestions = useMemo(
    () => (labelsQuery.data?.items ?? []).map((item) => item.label),
    [labelsQuery.data?.items],
  );
  const options = channels.data ?? [];
  const addedChannelIDs = useMemo(
    () => new Set(value.map((r) => r.channelID).filter(Boolean)),
    [value],
  );
  const selectedChannels = useMemo(() => {
    const seen = new Set<string>();
    const out: Channel[] = [];
    for (const rule of value) {
      if (!rule.channelID || seen.has(rule.channelID)) continue;
      const found = options.find((c) => c.id === rule.channelID);
      if (found) {
        seen.add(found.id);
        out.push(found);
      }
    }
    return out;
  }, [options, value]);
  const { traitsByID } = useChannelsTraits(selectedChannels);
  const [knownNames, setKnownNames] = useState<Record<string, string>>({});
  const mergedKnownNames = useMemo(
    () => ({ ...(initialSessionNames ?? {}), ...knownNames }),
    [initialSessionNames, knownNames],
  );

  const update = (index: number, nextRule: SessionRule) =>
    onChange(value.map((r, j) => (j === index ? nextRule : r)));

  const rememberSessions = (channelID: string, items: Array<{ id: string; name?: string }>) => {
    setKnownNames((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const item of items) {
        const key = `${channelID}:${item.id}`;
        const label = item.name?.trim();
        if (label && next[key] !== label) {
          next[key] = label;
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  };

  const allAdded = options.length > 0 && options.every((c) => addedChannelIDs.has(c.id));

  return (
    <div className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
      {value.length === 0 && (
        <div className="px-3.5 py-3 text-xs text-muted-foreground">
          {webhooksText.noChannelRulesHint}
        </div>
      )}
      {value.map((rule, i) => {
        const selectedChannel = options.find((c) => c.id === rule.channelID);
        const traits = selectedChannel ? traitsByID.get(selectedChannel.id) : undefined;
        const noSessionsTrait = Boolean(selectedChannel?.online && traits?.toolsResolved && !traits.hasSessions);
        const toolsLoading = Boolean(selectedChannel?.online && !traits?.toolsResolved);
        return (
          <WebhookChannelRuleRow
            key={`${rule.channelID}-${i}`}
            rule={rule}
            channel={selectedChannel}
            noSessionsTrait={noSessionsTrait}
            toolsLoading={toolsLoading}
            mergedKnownNames={mergedKnownNames}
            labelSuggestions={labelSuggestions}
            onUpdate={(nextRule) => update(i, nextRule)}
            onRemove={() => onChange(value.filter((_, j) => j !== i))}
            onKnownSessions={(items) => rememberSessions(rule.channelID, items)}
          />
        );
      })}
      <div className="p-2">
        <Popover open={addOpen} onOpenChange={setAddOpen}>
          <PopoverTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 gap-1.5 text-xs text-muted-foreground hover:text-foreground"
            >
              <Plus className="size-3.5" aria-hidden />
              {webhooksText.addChannelRule}
            </Button>
          </PopoverTrigger>
          <PopoverContent align="start" className="w-[280px] p-1">
            <div role="menu" aria-label={webhooksText.chooseChannelAria} className="grid max-h-64 gap-0.5 overflow-y-auto">
              {options.length === 0 ? (
                <p className="px-2.5 py-4 text-center text-xs text-muted-foreground">
                  {webhooksText.allChannelsAdded}
                </p>
              ) : (
                <>
                  {options.map((c) => {
                    const alreadyAdded = addedChannelIDs.has(c.id);
                    const sourceDevice = channelSourceDeviceName(c);
                    return (
                      <button
                        key={c.id}
                        type="button"
                        role="menuitem"
                        disabled={alreadyAdded}
                        onClick={() => {
                          onChange([...value, { channelID: c.id }]);
                          setAddOpen(false);
                        }}
                        className="flex min-h-8 w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-[13px] text-foreground transition-colors hover:bg-hover disabled:pointer-events-none disabled:opacity-50"
                      >
                        <ChannelIcon type={c.type} icon={c.icon} size={16} tone="tinted" />
                        <span className="min-w-0 flex-1 truncate" data-interface-language-exempt>
                          {sourceDevice ? `${channelLabel(c)} · ${sourceDevice}` : channelLabel(c)}
                        </span>
                        {alreadyAdded ? (
                          <span className="shrink-0 text-[11px] text-muted-foreground">
                            {webhooksText.channelAddedTag}
                          </span>
                        ) : c.online === false ? (
                          <span className="inline-flex shrink-0 items-center gap-1 text-[11px] text-muted-foreground">
                            <span className="size-1.5 rounded-full bg-muted-foreground/60" aria-hidden />
                            {shared.statusOffline}
                          </span>
                        ) : (
                          <span className="size-1.5 shrink-0 rounded-full bg-success" aria-hidden />
                        )}
                      </button>
                    );
                  })}
                  {allAdded && (
                    <p className="border-t border-border-subtle px-2.5 pt-1.5 pb-1 text-center text-[11px] text-muted-foreground">
                      {webhooksText.allChannelsAdded}
                    </p>
                  )}
                </>
              )}
            </div>
          </PopoverContent>
        </Popover>
      </div>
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
