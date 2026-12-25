import { Check, ChevronDown, Plus, Search, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import type { EventTypeItem } from "@/lib/api";
import {
  domainOf,
  hasGlobMeta,
  matchPattern,
} from "@/lib/event-policy";
import { cn } from "@/lib/utils";
import { eventDisplayLabel, eventsText, eventTranslatedName } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export interface EventTypeFilterProps {
  value: string[];
  onChange: (next: string[]) => void;
  knownTypes?: readonly EventTypeItem[];
  /** When true (Live Debug view), includes all event domains including non-durable & plugin.view_event. */
  all?: boolean;
  alignRight?: boolean;
}

export function EventTypeFilter({
  value,
  onChange,
  knownTypes = [],
  all = false,
  alignRight = false,
}: EventTypeFilterProps) {
  useLocale();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const rootRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
        setQuery("");
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    return () => document.removeEventListener("mousedown", onPointerDown);
  }, [open]);

  type GroupKey = "channel" | "automation" | "system" | "message" | "people" | "local";

  const groupHeading = (key: GroupKey): string => {
    switch (key) {
      case "channel":
        return eventsText.groupChannel;
      case "automation":
        return eventsText.groupAutomation;
      case "system":
        return eventsText.groupSystem;
      case "message":
        return eventsText.groupMessage;
      case "people":
        return eventsText.groupPeople;
      case "local":
        return eventsText.groupLocalChannel;
    }
  };

  const baseGroups = useMemo<Array<{ key: GroupKey; items: string[] }>>(() => {
    if (all) {
      const channel: string[] = [];
      const automation: string[] = [];
      const system: string[] = [];
      for (const item of knownTypes) {
        if (!item.type || !item.builtin) continue;
        const d = item.domain ?? domainOf(item.type);
        if (d === "automation") automation.push(item.type);
        else if (d === "system") system.push(item.type);
        else channel.push(item.type);
      }
      return [
        { key: "channel" as GroupKey, items: channel },
        { key: "automation" as GroupKey, items: automation },
        { key: "system" as GroupKey, items: system },
      ].filter((g) => g.items.length > 0);
    }
    const message: string[] = [];
    const channel: string[] = [];
    for (const item of knownTypes) {
      if (!item.type || !item.builtin || !item.durable) continue;
      if (item.type.startsWith("message.") || item.type.startsWith("subsession.")) {
        message.push(item.type);
      } else {
        channel.push(item.type);
      }
    }
    return [
      { key: "message" as GroupKey, items: message },
      { key: "channel" as GroupKey, items: channel },
    ].filter((g) => g.items.length > 0);
  }, [all, knownTypes]);

  const baseSet = useMemo(() => new Set(baseGroups.flatMap((g) => g.items)), [baseGroups]);

  const discovered = useMemo(() => {
    const set = new Set<string>();
    for (const item of knownTypes) {
      if (!item.type || hasGlobMeta(item.type)) continue;
      if (!all && !item.durable) continue;
      if (!baseSet.has(item.type)) set.add(item.type);
    }
    return [...set].sort();
  }, [knownTypes, all, baseSet]);

  const allKnownNames = useMemo(
    () => [...baseGroups.flatMap((g) => g.items), ...discovered],
    [baseGroups, discovered],
  );

  const globs = useMemo(() => value.filter(hasGlobMeta), [value]);
  const raw = query.trim();
  const lower = raw.toLowerCase();
  const isGlobQuery = hasGlobMeta(raw);

  const visibleGroups = useMemo(() => {
    const filterList = (items: string[]) =>
      items
        .filter((t) => {
          if (!lower) return true;
          if (isGlobQuery) return matchPattern(raw, t);
          return `${t} ${eventDisplayLabel(t)}`.toLowerCase().includes(lower);
        })
        .map((t) => {
          const covered = globs.some((p) => matchPattern(p, t));
          const checked = covered || value.includes(t);
          return {
            raw: t,
            label: eventTranslatedName(t),
            covered,
            checked,
          };
        });

    const out = baseGroups.map((g) => ({ key: g.key, items: filterList(g.items) }));
    if (discovered.length > 0) {
      out.push({ key: "local", items: filterList(discovered) });
    }
    return out.filter((g) => g.items.length > 0);
  }, [baseGroups, discovered, globs, isGlobQuery, lower, raw, value]);

  const prefixSuggestions = useMemo(
    () => [...new Set(discovered.map((t) => t.split(".")[0]).filter(Boolean))].sort(),
    [discovered],
  );

  const offer = useMemo(() => {
    if (!raw) return null;
    const namespacePrefix =
      !isGlobQuery && !raw.includes(".")
        ? [...new Set(allKnownNames.map((t) => t.split(".")[0]).filter(Boolean))].find((p) =>
            p.toLowerCase().startsWith(lower),
          )
        : "";
    const candidate = namespacePrefix
      ? `${namespacePrefix}.*`
      : !allKnownNames.includes(raw) && (isGlobQuery || /^[\w-]+(\.[\w-]+)+$/.test(raw))
        ? raw
        : "";
    if (!candidate || value.includes(candidate)) return null;
    const matchCount = hasGlobMeta(candidate)
      ? allKnownNames.filter((t) => matchPattern(candidate, t)).length
      : null;
    return {
      pattern: candidate,
      matchCount,
    };
  }, [allKnownNames, isGlobQuery, lower, raw, value]);

  const toggleItem = (item: string) => {
    if (value.includes(item)) onChange(value.filter((x) => x !== item));
    else onChange([...value, item]);
  };

  const addOffer = () => {
    if (!offer || value.includes(offer.pattern)) return;
    onChange([...value, offer.pattern]);
    setQuery("");
  };

  const headLabel = value.length > 0 ? eventDisplayLabel(value[0]) : eventsText.allEvents;
  const headIsRaw = value.length > 0 && !eventTranslatedName(value[0]);

  return (
    <div
      ref={rootRef}
      className="relative shrink-0"
      onKeyDown={(e) => {
        if (e.key === "Escape" && open) {
          e.stopPropagation();
          setOpen(false);
          setQuery("");
        }
      }}
    >
      <button
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={eventsText.typeFilterAria}
        onClick={() => {
          const next = !open;
          setOpen(next);
          setQuery("");
          if (next) setTimeout(() => inputRef.current?.focus(), 20);
        }}
        className={cn(
          "inline-flex h-8 max-w-[230px] items-center gap-1.5 rounded-control px-2.5 text-[12.5px] whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
          value.length > 0 ? "bg-muted font-medium text-foreground" : "text-foreground hover:bg-hover",
        )}
      >
        <span className={cn("min-w-0 truncate", headIsRaw && "font-mono text-xs")}>{headLabel}</span>
        {value.length > 1 && (
          <span className="shrink-0 font-mono text-[11px] font-normal text-muted-foreground tabular">
            +{value.length - 1}
          </span>
        )}
        <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      </button>

      {open && (
        <div
          role="dialog"
          aria-label={eventsText.typeFilterAria}
          className={cn(
            "absolute top-[calc(100%+6px)] z-35 w-[328px] overflow-hidden rounded-[10px] bg-popover text-popover-foreground shadow-popover",
            alignRight ? "right-0" : "left-0",
          )}
        >
          <label className="flex h-[38px] w-full items-center gap-1.5 border-b border-border-subtle px-3 text-muted-foreground">
            <Search className="size-3.5 shrink-0" aria-hidden />
            <input
              ref={inputRef}
              type="text"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  if (offer) {
                    addOffer();
                  } else if (raw && allKnownNames.includes(raw)) {
                    if (!value.includes(raw)) onChange([...value, raw]);
                    setQuery("");
                  }
                }
              }}
              placeholder={eventsText.typeSearchPlaceholder}
              aria-label={eventsText.typeSearchAria}
              autoComplete="off"
              spellCheck={false}
              className="h-full min-w-0 flex-1 border-0 bg-transparent text-[12.5px] text-foreground outline-none placeholder:text-muted-foreground"
            />
            {value.length > 0 && (
              <button
                type="button"
                onClick={() => onChange([])}
                className="shrink-0 text-xs font-normal text-foreground hover:underline"
              >
                {eventsText.clear}
              </button>
            )}
          </label>

          {value.length > 0 && (
            <div className="flex flex-wrap gap-1.5 border-b border-border-subtle px-3 py-2">
              {value.map((item) => {
                const name = eventDisplayLabel(item);
                return (
                  <span
                    key={item}
                    className="inline-flex h-6 max-w-full items-center gap-1.5 rounded-control bg-muted pr-1 pl-2 font-mono text-xs text-foreground"
                  >
                    <span className="truncate">{name}</span>
                    <button
                      type="button"
                      aria-label={formatMessage(eventsText.removeItem, { name })}
                      onClick={() => toggleItem(item)}
                      className="inline-flex size-4 shrink-0 items-center justify-center rounded-chip text-muted-foreground hover:bg-active hover:text-foreground"
                    >
                      <X className="size-3" aria-hidden />
                    </button>
                  </span>
                );
              })}
            </div>
          )}

          <div className="max-h-[min(440px,60vh)] overflow-y-auto p-1.5">
            {offer && (
              <button
                type="button"
                onClick={addOffer}
                className="flex min-h-7 w-full items-center gap-2 rounded-control px-2 text-left text-[13px] hover:bg-hover"
              >
                <Plus className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                <span className="min-w-0 truncate font-mono text-xs text-foreground">{offer.pattern}</span>
                <span className="flex-1" />
                {offer.matchCount !== null && (
                  <span className="shrink-0 text-xs text-muted-foreground tabular">
                    {formatMessage(eventsText.matchCount, { count: offer.matchCount })}
                  </span>
                )}
              </button>
            )}

            {!lower && prefixSuggestions.length > 0 && (
              <div className="flex flex-wrap gap-1.5 px-2 pt-1.5 pb-1">
                {prefixSuggestions.map((prefix) => {
                  const pattern = `${prefix}.*`;
                  const active = value.includes(pattern);
                  return (
                    <button
                      key={pattern}
                      type="button"
                      aria-pressed={active}
                      onClick={() => toggleItem(pattern)}
                      className={cn(
                        "h-[22px] rounded-pill px-2 font-mono text-[11.5px] transition-colors",
                        active
                          ? "bg-primary text-primary-foreground"
                          : "bg-muted text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {pattern}
                    </button>
                  );
                })}
              </div>
            )}

            {visibleGroups.map((group) => (
              <div key={group.key}>
                <div className="px-2 pt-2 pb-0.5 text-[11px] font-medium text-muted-foreground">
                  {groupHeading(group.key)}
                </div>
                {group.items.map((item) => (
                  <button
                    key={item.raw}
                    type="button"
                    role="checkbox"
                    aria-checked={item.checked}
                    disabled={item.covered}
                    onClick={() => toggleItem(item.raw)}
                    className="flex min-h-7 w-full items-center gap-2 rounded-control px-2 text-left text-[13px] transition-colors hover:bg-hover disabled:opacity-50"
                  >
                    <span
                      className={cn(
                        "inline-flex size-4 shrink-0 items-center justify-center rounded-chip",
                        item.checked
                          ? "bg-primary text-primary-foreground"
                          : "bg-background text-transparent shadow-[inset_0_0_0_1px_var(--input)]",
                      )}
                    >
                      <Check className="size-3" aria-hidden />
                    </span>
                    {item.label ? (
                      <>
                        <span className="whitespace-nowrap text-foreground">{item.label}</span>
                        <span className="min-w-0 truncate font-mono text-[11.5px] text-muted-foreground">
                          {item.raw}
                        </span>
                      </>
                    ) : (
                      <span className="min-w-0 truncate font-mono text-xs text-foreground">{item.raw}</span>
                    )}
                  </button>
                ))}
              </div>
            ))}

            {visibleGroups.length === 0 && !offer && (
              <div className="px-2 py-5 text-center text-xs text-muted-foreground">
                {eventsText.noMatchingTypes}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
