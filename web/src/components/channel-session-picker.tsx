import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { ChevronDown, Plus, Search, Tag, Trash2, X } from "lucide-react";
import { useMemo, useState, useSyncExternalStore } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { StringListInput } from "@/components/pickers";
import { Button } from "@/components/ui/button";
import { Badge, Skeleton } from "@/components/ui/display";
import { Checkbox, Input, NativeSelect, Textarea } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, unwrap, type Channel, type IdentityLabelsResp, type Page, type Session, type SessionRule } from "@/lib/api";
import { channelLabel, channelSourceDeviceName, useChannels, useChannelsTraits, useReadOnlyChannels } from "@/lib/channels";
import { scopeLabels, sessionKey } from "@/lib/scope-labels";
import { cn, formatRelative } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { chatText } from "@/locales/chat";
import { formatMessage } from "@/locales/format-message";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";

function SessionMultiPopover({
  channelID,
  selectedIDs,
  onChange,
  disabled,
  triggerLabel,
  onKnownSessions,
}: {
  channelID: string;
  selectedIDs: string[];
  onChange: (ids: string[]) => void;
  disabled?: boolean;
  triggerLabel: string;
  onKnownSessions?: (items: Session[]) => void;
}) {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const sessions = useInfiniteQuery({
    queryKey: ["picker-sessions", channelID],
    enabled: open && !!channelID,
    initialPageParam: undefined as string | undefined,
    staleTime: 30_000,
    retry: false,
    queryFn: async ({ pageParam }) => {
      const response = await client.GET("/api/v1/channels/{channelID}/sessions", {
        params: { path: { channelID }, query: { after: pageParam, limit: 50 } },
      });
      const fromBackup = response.response.headers.get("X-Morning-Source") === "backup";
      const page = await unwrap<Page<Session>>(Promise.resolve(response));
      scopeLabels(queryClient).onPage((item: Session) => [sessionKey(channelID, item.id), item.name ?? ""])(page.items);
      if (onKnownSessions && page.items.length) onKnownSessions(page.items);
      return { ...page, fromBackup };
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const allItems = useMemo(
    () => sessions.data?.pages.flatMap((page) => page.items) ?? [],
    [sessions.data],
  );
  const fromBackup = sessions.data?.pages.some((page) => page.fromBackup) ?? false;

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return allItems;
    return allItems.filter(
      (item) =>
        item.name?.toLowerCase().includes(q) ||
        item.id.toLowerCase().includes(q) ||
        item.content?.toLowerCase().includes(q),
    );
  }, [allItems, query]);

  const toggle = (sessionID: string) => {
    if (selectedIDs.includes(sessionID)) onChange(selectedIDs.filter((id) => id !== sessionID));
    else onChange([...selectedIDs, sessionID]);
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button type="button" variant="outline" size="sm" disabled={disabled || !channelID} className="justify-between gap-1.5 whitespace-nowrap">
          <span className="truncate">{triggerLabel}</span>
          <ChevronDown className="size-3.5 shrink-0 opacity-60" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-[min(26rem,90vw)] p-0">
        <div className="border-b p-2">
          <div className="relative">
            <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={automationsText.searchSessionsPlaceholder}
              aria-label={automationsText.searchSessionsPlaceholder}
              className="h-7 pl-8 text-xs"
            />
          </div>
        </div>
        <div className="max-h-64 overflow-y-auto p-1">
          {sessions.isPending ? (
            <div className="grid gap-1.5 p-2">
              <Skeleton className="h-8" />
              <Skeleton className="h-8" />
              <Skeleton className="h-8" />
            </div>
          ) : sessions.error ? (
            <p className="p-3 text-xs text-muted-foreground">{automationsText.channelOfflineNoBackup}</p>
          ) : filtered.length === 0 ? (
            <p className="p-3 text-xs text-muted-foreground">{automationsText.noSessionsLoaded}</p>
          ) : (
            <ul className="grid gap-0.5">
              {filtered.map((item) => {
                const checked = selectedIDs.includes(item.id);
                const label = item.name?.trim() || item.id;
                return (
                  <li key={item.id}>
                    <label className="flex cursor-pointer items-start gap-2 rounded-control px-2 py-1.5 text-sm hover:bg-hover">
                      <Checkbox checked={checked} onCheckedChange={() => toggle(item.id)} className="mt-0.5" />
                      <span className="grid min-w-0 flex-1 gap-0.5">
                        <span className="flex items-center justify-between gap-2">
                          <span className="truncate font-medium text-foreground">{label}</span>
                          <span className="shrink-0 text-[11px] text-faint tabular whitespace-nowrap">
                            {formatRelative(item.lastMessageTime)}
                          </span>
                        </span>
                        {(item.content || fromBackup) && (
                          <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
                            {fromBackup && <Badge tone="neutral" className="px-1 py-0 text-[10px]">{automationsText.backupSource}</Badge>}
                            <span className="truncate">{item.content}</span>
                          </span>
                        )}
                      </span>
                    </label>
                  </li>
                );
              })}
            </ul>
          )}
        </div>
        <div className="flex items-center justify-between gap-2 border-t px-2 py-1.5">
          {sessions.hasNextPage ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={sessions.isFetchingNextPage}
              onClick={() => void sessions.fetchNextPage()}
              className="h-7 px-2 text-xs"
            >
              {formatMessage(automationsText.loadMoreSessions, { count: allItems.length })}
            </Button>
          ) : (
            <span className="text-[11px] text-faint tabular">
              {selectedIDs.length > 0 ? formatMessage(automationsText.selectedTargetsCount, { count: selectedIDs.length }) : ""}
            </span>
          )}
          <div className="flex items-center gap-1">
            {selectedIDs.length > 0 && (
              <Button type="button" variant="ghost" size="sm" className="h-7 px-2 text-xs" onClick={() => onChange([])}>
                {automationsText.clearSelection}
              </Button>
            )}
            <Button type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs" onClick={() => setOpen(false)}>
              {automationsText.done}
            </Button>
          </div>
        </div>
      </PopoverContent>
    </Popover>
  );
}

function SessionChip({
  channelID,
  sessionID,
  knownNames,
  onRemove,
}: {
  channelID: string;
  sessionID: string;
  knownNames: Record<string, string>;
  onRemove: () => void;
}) {
  const labels = scopeLabels(useQueryClient());
  const cached = useSyncExternalStore(labels.subscribe, () => labels.lookup(sessionKey(channelID, sessionID)));
  const resolved = knownNames[`${channelID}:${sessionID}`] || (typeof cached === "string" ? cached : "");
  const unknown = cached === null;
  const label = resolved || (unknown ? `${automationsText.removedSession} · ${sessionID.slice(-6)}` : sessionID);
  return (
    <span
      className={cn(
        "inline-flex max-w-full items-center gap-1 rounded-chip border px-2 py-0.5 text-xs whitespace-nowrap",
        unknown ? "border-warning/40 bg-warning-soft text-warning" : "bg-muted/60 text-foreground",
      )}
      title={sessionID}
    >
      <span className="truncate">{label}</span>
      <button
        type="button"
        aria-label={`${automationsText.remove} ${label}`}
        onClick={onRemove}
        className="rounded p-0.5 text-muted-foreground hover:text-foreground"
      >
        <X className="size-3" />
      </button>
    </span>
  );
}

function SessionRuleLabelsEditor({
  labels,
  suggestions,
  onChange,
}: {
  labels: string[];
  suggestions: string[];
  onChange: (next: string[]) => void;
}) {
  const [draft, setDraft] = useState("");
  const existing = useMemo(() => new Set(labels), [labels]);
  const unusedSuggestions = useMemo(
    () => suggestions.filter((item) => !existing.has(item)).slice(0, 8),
    [suggestions, existing],
  );
  const addLabel = (raw: string) => {
    const trimmed = raw.trim();
    if (!trimmed || existing.has(trimmed)) return;
    onChange([...labels, trimmed]);
    setDraft("");
  };
  return (
    <div className="grid gap-1.5" data-rule-labels="">
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
          <Tag className="size-3" aria-hidden />
          {automationsText.sessionLabels}
        </span>
        {labels.map((label) => (
          <span
            key={label}
            className="inline-flex max-w-full items-center gap-1 rounded-chip border bg-muted/60 px-2 py-0.5 text-xs text-foreground whitespace-nowrap"
          >
            <span className="truncate">{label}</span>
            <button
              type="button"
              aria-label={`${automationsText.remove} ${label}`}
              onClick={() => onChange(labels.filter((item) => item !== label))}
              className="rounded p-0.5 text-muted-foreground hover:text-foreground"
            >
              <X className="size-3" />
            </button>
          </span>
        ))}
      </div>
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
          placeholder={automationsText.sessionLabelsPlaceholder}
          aria-label={automationsText.sessionLabels}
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
              onClick={() => addLabel(item)}
              className="inline-flex h-6 items-center gap-1 rounded-pill border border-dashed border-border bg-card px-2 text-[11px] text-muted-foreground transition-colors hover:border-primary/40 hover:text-foreground"
            >
              <Plus className="size-2.5" aria-hidden />
              <span>{item}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

export function ChannelSessionRulesPicker({
  value,
  onChange,
  triggerSelf = false,
}: {
  value: SessionRule[];
  onChange: (v: SessionRule[]) => void;
  triggerSelf?: boolean;
}) {
  useLocale();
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
  const update = (i: number, rule: SessionRule) => onChange(value.map((r, j) => (j === i ? rule : r)));

  const rememberSessions = (channelID: string, items: Session[]) => {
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

  return (
    <div className="grid gap-2.5">
      {value.length === 0 && <p className="text-xs text-muted-foreground">{automationsText.noChatsSelected}</p>}
      {value.map((rule, i) => {
        const selectedChannel = options.find((c) => c.id === rule.channelID);
        const traits = selectedChannel ? traitsByID.get(selectedChannel.id) : undefined;
        const noSessionsTrait = Boolean(selectedChannel?.online && traits?.toolsResolved && !traits.hasSessions);
        const toolsLoading = Boolean(selectedChannel?.online && !traits?.toolsResolved);
        const ids = rule.sessionIDs ?? [];
        const ruleLabels = rule.labels ?? [];
        const scopeLabel = ids.length
          ? formatMessage(automationsText.selectedSessionsScope, { count: ids.length })
          : ruleLabels.length
            ? formatMessage(automationsText.selectedLabelsScope, { count: ruleLabels.length })
            : automationsText.allSessionsScope;
        return (
          <div key={i} className="grid gap-2 rounded-control border bg-card/50 p-2.5">
            <div className="flex flex-wrap items-center gap-2">
              <div className="flex min-w-44 flex-1 items-center gap-2">
                {selectedChannel && <ChannelIcon type={selectedChannel.type} icon={selectedChannel.icon} size={15} tone="tinted" />}
                <NativeSelect
                  aria-label={automationsText.channel}
                  value={rule.channelID}
                  onChange={(e) => update(i, { ...rule, channelID: e.target.value, sessionIDs: [] })}
                  className="min-w-0 flex-1"
                >
                  <option value="">{automationsText.chooseAChannel}</option>
                  {options.map((c) => {
                    const sourceDevice = channelSourceDeviceName(c);
                    return (
                      <option key={c.id} value={c.id}>
                        {sourceDevice ? `${channelLabel(c)} · ${sourceDevice}` : channelLabel(c)}
                      </option>
                    );
                  })}
                  {!!rule.channelID && !options.some((c) => c.id === rule.channelID) && (
                    <option value={rule.channelID} disabled>
                      {channelLabel(selectedChannel) || rule.channelID}{automationsText.unavailable}
                    </option>
                  )}
                </NativeSelect>
              </div>
              {noSessionsTrait ? (
                <span className="inline-flex h-8 items-center rounded-control border border-border-subtle bg-muted/40 px-2.5 text-xs whitespace-nowrap text-muted-foreground">
                  {automationsText.channelNoSessionsBadge}
                </span>
              ) : (
                <SessionMultiPopover
                  channelID={rule.channelID}
                  selectedIDs={ids}
                  disabled={toolsLoading}
                  onChange={(nextIDs) => update(i, { ...rule, sessionIDs: nextIDs })}
                  triggerLabel={scopeLabel}
                  onKnownSessions={(items) => rememberSessions(rule.channelID, items)}
                />
              )}
              {triggerSelf && (
                <NativeSelect
                  aria-label={automationsText.ownMessages}
                  value={rule.self || "exclude"}
                  onChange={(e) => update(i, { ...rule, self: e.target.value as SessionRule["self"] })}
                  className="w-auto min-w-32 shrink-0"
                >
                  <option value="exclude">{automationsText.excludeOwnMessages}</option>
                  <option value="include">{automationsText.includeOwnMessages}</option>
                  <option value="only">{automationsText.onlyOwnMessages}</option>
                </NativeSelect>
              )}
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={automationsText.removeAccount}
                onClick={() => onChange(value.filter((_, j) => j !== i))}
              >
                <Trash2 />
              </Button>
            </div>
            {noSessionsTrait && (
              <p className="text-xs text-muted-foreground">{automationsText.channelNoSessionsHint}</p>
            )}
            {ids.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5">
                {ids.map((id) => (
                  <SessionChip
                    key={id}
                    channelID={rule.channelID}
                    sessionID={id}
                    knownNames={knownNames}
                    onRemove={() => update(i, { ...rule, sessionIDs: ids.filter((item) => item !== id) })}
                  />
                ))}
              </div>
            )}
            {!noSessionsTrait && rule.channelID && (
              <SessionRuleLabelsEditor
                labels={ruleLabels}
                suggestions={labelSuggestions}
                onChange={(nextLabels) =>
                  update(i, { ...rule, labels: nextLabels.length ? nextLabels : undefined })
                }
              />
            )}
            {!noSessionsTrait && (
              <details className="text-xs">
                <summary className="w-fit cursor-pointer text-muted-foreground hover:text-foreground">
                  {automationsText.manualSessionIds}
                </summary>
                <div className="mt-1.5">
                  <StringListInput
                    value={ids}
                    onChange={(nextIDs) => update(i, { ...rule, sessionIDs: Array.from(new Set(nextIDs)) })}
                    placeholder={automationsText.sessionIdsEmptyReadsAll}
                  />
                </div>
              </details>
            )}
          </div>
        );
      })}
      <div>
        <Button type="button" variant="outline" size="sm" onClick={() => onChange([...value, { channelID: "", sessionIDs: [] }])}>
          <Plus /> {automationsText.addAccount}
        </Button>
      </div>
    </div>
  );
}

/**
 * ChannelSessionTargetsPicker selects one or more writable {channelID, sessionID} delivery targets
 * using an anchored session popover plus a collapsible raw-ID paste fallback.
 */
export function ChannelSessionTargetsPicker({
  channelID,
  onChannelChange,
  sessionIDs,
  onSessionIDsChange,
}: {
  channelID: string;
  onChannelChange: (channelID: string) => void;
  sessionIDs: string[];
  onSessionIDsChange: (sessionIDs: string[]) => void;
}) {
  const channels = useChannels();
  const list = channels.data ?? [];
  const readOnly = useReadOnlyChannels(list);
  const [knownNames, setKnownNames] = useState<Record<string, string>>({});
  const selectedChannel = list.find((c) => c.id === channelID);
  const isReadOnly = readOnly.has(channelID);

  const rememberSessions = (items: Session[]) => {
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

  return (
    <div className="grid gap-2.5">
      <div className="flex flex-wrap items-center gap-2">
        <div className="flex min-w-44 flex-1 items-center gap-2">
          {selectedChannel && <ChannelIcon type={selectedChannel.type} icon={selectedChannel.icon} size={15} tone="tinted" />}
          <NativeSelect
            aria-label={outboxText.channel}
            value={channelID}
            onChange={(e) => {
              onChannelChange(e.target.value);
              onSessionIDsChange([]);
            }}
            className="min-w-0 flex-1"
          >
            <option value="">{outboxText.chooseAChannel}</option>
            {list.map((c) => (
              <option key={c.id} value={c.id} disabled={readOnly.has(c.id)}>
                {channelLabel(c)}
                {readOnly.has(c.id) ? ` — ${chatText.sourceReadOnly}` : ""}
                {c.online ? "" : outboxText.offline}
              </option>
            ))}
          </NativeSelect>
        </div>
        <SessionMultiPopover
          channelID={channelID}
          selectedIDs={sessionIDs}
          onChange={(ids) => onSessionIDsChange(Array.from(new Set(ids)))}
          disabled={!channelID || isReadOnly}
          triggerLabel={
            sessionIDs.length
              ? formatMessage(automationsText.selectedSessionsScope, { count: sessionIDs.length })
              : automationsText.selectSessions
          }
          onKnownSessions={rememberSessions}
        />
      </div>

      {sessionIDs.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5">
          {sessionIDs.map((id) => (
            <SessionChip
              key={id}
              channelID={channelID}
              sessionID={id}
              knownNames={knownNames}
              onRemove={() => onSessionIDsChange(sessionIDs.filter((item) => item !== id))}
            />
          ))}
        </div>
      )}

      <details className="text-xs">
        <summary className="w-fit cursor-pointer text-muted-foreground hover:text-foreground">
          {automationsText.manualSessionIds}
        </summary>
        <div className="mt-1.5 grid gap-1">
          <p className="text-muted-foreground">{outboxText.fullSessionIdsWithinThe}</p>
          <Textarea
            aria-label={outboxText.sessionIds}
            className="font-mono text-xs"
            rows={3}
            value={sessionIDs.join("\n")}
            onChange={(e) => {
              const parsed = e.target.value
                .split(/\n+/)
                .map((s) => s.trim())
                .filter(Boolean);
              onSessionIDsChange(Array.from(new Set(parsed)));
            }}
          />
        </div>
      </details>
    </div>
  );
}
