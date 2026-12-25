import { ChevronDown, ChevronRight, Copy, Pause, Play, Radio } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import type { Channel, EventTypeItem } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { channelLabel } from "@/lib/channels";
import { matchPattern } from "@/lib/event-policy";
import { channelOf, droppedCountOf, events, useEvents, type CloudEvent } from "@/lib/events";
import { cn, prettyJSON } from "@/lib/utils";
import { eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { EventTypeFilter } from "./event-type-filter";
import { EventIcon, formatHmsMs } from "./event-visual";

interface LiveFrame {
  key: string;
  id: string;
  type: string;
  channelID: string;
  source: string;
  time: string;
  data: unknown;
}

const MAX_LIVE_FRAMES = 500;

export function LiveDebugView({
  channelID,
  channelsByID,
  knownTypes,
}: {
  channelID?: string;
  channelsByID: ReadonlyMap<string, Channel>;
  knownTypes: readonly EventTypeItem[];
}) {
  useLocale();
  const [frames, setFrames] = useState<LiveFrame[]>([]);
  const [buffered, setBuffered] = useState<LiveFrame[]>([]);
  const [paused, setPaused] = useState(false);
  const [droppedGap, setDroppedGap] = useState(0);
  const [typePatterns, setTypePatterns] = useState<string[]>([]);
  const [openGroups, setOpenGroups] = useState<Record<string, boolean>>({});
  const pausedRef = useRef(paused);
  const seqRef = useRef(0);

  useEffect(() => {
    pausedRef.current = paused;
  }, [paused]);

  const onEvent = useCallback((ev: CloudEvent) => {
    seqRef.current += 1;
    const frame: LiveFrame = {
      key: `${ev.id || "live"}-${seqRef.current}`,
      id: ev.id || "",
      type: ev.type,
      channelID: channelOf(ev),
      source: ev.source,
      time: ev.time || new Date().toISOString(),
      data: ev.data,
    };
    if (pausedRef.current) {
      setBuffered((prev) => [frame, ...prev].slice(0, MAX_LIVE_FRAMES));
    } else {
      setFrames((prev) => [frame, ...prev].slice(0, MAX_LIVE_FRAMES));
    }
  }, []);

  useEvents(onEvent);

  useEffect(
    () =>
      events.onGap((ev) => {
        setDroppedGap((n) => n + droppedCountOf(ev));
      }),
    [],
  );

  const togglePause = () => {
    if (paused) {
      setPaused(false);
      if (buffered.length > 0) {
        setFrames((prev) => [...buffered, ...prev].slice(0, MAX_LIVE_FRAMES));
        setBuffered([]);
      }
    } else {
      setPaused(true);
    }
  };

  const clearAll = () => {
    setFrames([]);
    setBuffered([]);
    setDroppedGap(0);
    setOpenGroups({});
  };

  const groupedRows = useMemo(() => {
    const filtered = frames.filter((f) => {
      if (channelID && f.channelID !== channelID) return false;
      if (typePatterns.length > 0 && !typePatterns.some((p) => matchPattern(p, f.type))) return false;
      return true;
    });

    const groups: Array<{ type: string; items: LiveFrame[] }> = [];
    for (const f of filtered) {
      const last = groups[groups.length - 1];
      if (f.type === "plugin.view_event" && last && last.type === f.type) {
        last.items.push(f);
      } else {
        groups.push({ type: f.type, items: [f] });
      }
    }
    return groups.slice(0, 200);
  }, [channelID, frames, typePatterns]);

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      <div className="flex shrink-0 items-center gap-2 px-6 pt-3.5 pb-2.5">
        <span role="status" className="inline-flex w-16 items-center gap-1.5 text-[12.5px] font-medium text-foreground">
          <span
            className={cn(
              "relative size-[7px] shrink-0 rounded-full",
              paused ? "bg-faint" : "bg-success",
            )}
          />
          {paused ? eventsText.liveStatusPaused : eventsText.liveStatusLive}
        </span>

        <Button type="button" variant="outline" size="sm" onClick={togglePause}>
          {paused ? <Play className="size-3.5" aria-hidden /> : <Pause className="size-3.5" aria-hidden />}
          <span>{paused ? eventsText.liveResume : eventsText.livePause}</span>
          {buffered.length > 0 && (
            <span className="font-mono text-[11px] font-normal text-muted-foreground tabular">
              {buffered.length}
            </span>
          )}
        </Button>

        {droppedGap > 0 && (
          <span className="rounded-pill bg-warning-soft px-2 py-0.5 text-xs text-warning tabular">
            {formatMessage(eventsText.liveGapDropped, { count: droppedGap })}
          </span>
        )}

        <span className="flex-1" />

        <EventTypeFilter
          value={typePatterns}
          onChange={setTypePatterns}
          knownTypes={knownTypes}
          all
          alignRight
        />

        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={frames.length === 0 && buffered.length === 0}
          onClick={clearAll}
        >
          {eventsText.liveClear}
        </Button>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto border-t border-border-subtle">
        {groupedRows.length === 0 ? (
          <div className="flex flex-col items-center gap-3 px-6 py-24 text-[13px] text-muted-foreground">
            <Radio className="size-[22px] text-faint" aria-hidden />
            <span>{paused ? eventsText.livePausedEmpty : eventsText.liveWaiting}</span>
          </div>
        ) : (
          groupedRows.map((group) => {
            const newest = group.items[0];
            const groupKey = group.items[group.items.length - 1].key;
            const expanded = Boolean(openGroups[groupKey]);
            const isFoldedType = newest.type === "plugin.view_event";
            const ch = newest.channelID ? channelsByID.get(newest.channelID) : undefined;
            const dataObj =
              newest.data && typeof newest.data === "object"
                ? (newest.data as Record<string, unknown>)
                : undefined;
            const srcLabel = ch
              ? channelLabel(ch)
              : typeof dataObj?.plugin === "string"
                ? dataObj.plugin
                : typeof dataObj?.name === "string"
                  ? dataObj.name
                  : newest.source;
            const compactLine = (() => {
              try {
                return JSON.stringify(newest.data);
              } catch {
                return "";
              }
            })();
            const expandedBody = expanded
              ? prettyJSON(
                  group.items.length > 1
                    ? group.items.slice(0, 5).map((item) => ({ time: formatHmsMs(item.time), data: item.data }))
                    : newest.data,
                )
              : "";

            return (
              <div key={groupKey}>
                <button
                  type="button"
                  aria-expanded={expanded}
                  onClick={() =>
                    setOpenGroups((prev) => ({ ...prev, [groupKey]: !prev[groupKey] }))
                  }
                  className={cn(
                    "grid h-8 w-full grid-cols-[14px_92px_200px_150px_minmax(0,1fr)] items-center gap-x-3 border-b border-border-subtle px-6 text-left text-xs transition-colors hover:bg-hover",
                    isFoldedType ? "text-muted-foreground" : "text-foreground",
                  )}
                >
                  {expanded ? (
                    <ChevronDown className="size-3.5 text-muted-foreground" aria-hidden />
                  ) : (
                    <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
                  )}
                  <span className="font-mono text-muted-foreground tabular">
                    {formatHmsMs(newest.time)}
                  </span>
                  <span className="flex min-w-0 items-center gap-1.5">
                    <EventIcon type={newest.type} size={14} />
                    <span className={cn("min-w-0 truncate font-mono", !isFoldedType && "font-medium")}>
                      {newest.type}
                    </span>
                    {group.items.length > 1 && (
                      <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
                        × {group.items.length}
                      </span>
                    )}
                  </span>
                  <span className="min-w-0 truncate text-muted-foreground">{srcLabel}</span>
                  <span className="min-w-0 truncate font-mono text-[11.5px] text-muted-foreground">
                    {compactLine}
                  </span>
                </button>

                {expanded && (
                  <div className="border-b border-border-subtle bg-muted/20 py-2 pr-6 pl-[50px]">
                    <div className="mb-1 flex h-7 items-center justify-end">
                      <button
                        type="button"
                        aria-label={eventsText.copyPayload}
                        title={shared.copy}
                        onClick={() => {
                          void copyTextToClipboard(expandedBody)
                            .then(() => toast.success(shared.copied))
                            .catch(() => toast.error(shared.copyFailed));
                        }}
                        className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                      >
                        <Copy className="size-3" aria-hidden />
                      </button>
                    </div>
                    <pre className="max-h-60 overflow-auto rounded-control bg-muted px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap text-foreground wrap-anywhere">
                      {expandedBody}
                    </pre>
                  </div>
                )}
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}
