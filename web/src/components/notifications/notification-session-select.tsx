import { useQuery } from "@tanstack/react-query";
import { Check, ChevronDown, Search, X } from "lucide-react";
import { forwardRef, useId, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, unwrap, type Schemas } from "@/lib/api";
import type { NotificationIMTargetDTO, NotificationIMTargetInfo } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

type ChannelResp = Schemas["http.ChannelResp"];
type SessionResp = Schemas["http.SessionResp"];

export type NotificationSessionOption = {
  channelID: string;
  channelName: string;
  channelType?: string;
  online: boolean;
  sessionID: string;
  sessionName: string;
  sessionType: "group" | "direct" | "";
};

function targetKey(t?: { channelID?: string; sessionID?: string } | null): string {
  if (!t?.channelID || !t?.sessionID) return "";
  return `${t.channelID}/${t.sessionID}`;
}

export const NotificationSessionSelect = forwardRef<
  HTMLButtonElement,
  {
    id?: string;
    value?: NotificationIMTargetDTO;
    fallbackInfo?: NotificationIMTargetInfo;
    onChange: (next: NotificationIMTargetDTO | undefined) => void;
    allowClear?: boolean;
    "aria-describedby"?: string;
    "aria-invalid"?: boolean;
    ariaLabel: string;
  }
>(function NotificationSessionSelect(
  {
    id,
    value,
    fallbackInfo,
    onChange,
    allowClear = false,
    "aria-describedby": ariaDescribedBy,
    "aria-invalid": ariaInvalid,
    ariaLabel,
  },
  ref,
) {
  useLocale();
  const listboxID = useId();
  const searchRef = useRef<HTMLInputElement>(null);
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);

  const channelsQuery = useQuery({
    queryKey: ["notifications", "im-channels"],
    queryFn: async () => {
      const data = await unwrap<{ items?: ChannelResp[] }>(client.GET("/api/v1/channels", { params: { query: { limit: 100 } } }));
      return (data.items ?? []).filter((ch) => !ch.disabled);
    },
    staleTime: 30_000,
  });

  const sessionsQuery = useQuery({
    queryKey: ["notifications", "im-sessions", (channelsQuery.data ?? []).map((c) => c.id).join(",")],
    enabled: (channelsQuery.data?.length ?? 0) > 0,
    staleTime: 30_000,
    queryFn: async (): Promise<NotificationSessionOption[]> => {
      const chList = channelsQuery.data ?? [];
      const results = await Promise.all(
        chList.map(async (ch) => {
          const chName = ch.displayName || ch.alias || ch.name || ch.id || "";
          try {
            const page = await unwrap<{ items?: SessionResp[] }>(
              client.GET("/api/v1/channels/{channelID}/sessions", {
                params: { path: { channelID: ch.id ?? "" }, query: { limit: 50 } },
              }),
            );
            return (page.items ?? []).map<NotificationSessionOption>((s) => ({
              channelID: ch.id ?? "",
              channelName: chName,
              channelType: ch.type,
              online: Boolean(ch.online),
              sessionID: s.id ?? "",
              sessionName: s.name || s.id || "",
              sessionType: s.groupID ? "group" : s.contactID ? "direct" : "",
            }));
          } catch {
            return [];
          }
        }),
      );
      return results.flat();
    },
  });

  const options = useMemo(() => sessionsQuery.data ?? [], [sessionsQuery.data]);
  const selectedKey = targetKey(value);

  const selectedOption = useMemo<NotificationSessionOption | undefined>(() => {
    if (!selectedKey) return undefined;
    const found = options.find((opt) => targetKey(opt) === selectedKey);
    if (found) return found;
    if (fallbackInfo && targetKey(fallbackInfo) === selectedKey) {
      return {
        channelID: fallbackInfo.channelID ?? "",
        channelName: fallbackInfo.channelName ?? fallbackInfo.channelID ?? "",
        channelType: fallbackInfo.channelType,
        online: Boolean(fallbackInfo.online),
        sessionID: fallbackInfo.sessionID ?? "",
        sessionName: fallbackInfo.sessionName ?? fallbackInfo.sessionID ?? "",
        sessionType: fallbackInfo.sessionType === "group" ? "group" : fallbackInfo.sessionType === "direct" ? "direct" : "",
      };
    }
    if (value?.channelID && value?.sessionID) {
      const ch = (channelsQuery.data ?? []).find((c) => c.id === value.channelID);
      return {
        channelID: value.channelID,
        channelName: ch?.displayName || ch?.alias || ch?.name || value.channelID,
        channelType: ch?.type,
        online: Boolean(ch?.online),
        sessionID: value.sessionID,
        sessionName: value.sessionID,
        sessionType: "",
      };
    }
    return undefined;
  }, [channelsQuery.data, fallbackInfo, options, selectedKey, value]);

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return options;
    return options.filter(
      (opt) =>
        opt.sessionName.toLowerCase().includes(q) ||
        opt.sessionID.toLowerCase().includes(q) ||
        opt.channelName.toLowerCase().includes(q),
    );
  }, [options, search]);

  const clampedIdx = filtered.length > 0 ? Math.min(activeIndex, filtered.length - 1) : -1;

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      setSearch("");
      setActiveIndex(0);
      window.setTimeout(() => searchRef.current?.focus(), 10);
    }
  };

  const commit = (opt: NotificationSessionOption) => {
    onChange({ channelID: opt.channelID, sessionID: opt.sessionID });
    setOpen(false);
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (filtered.length === 0) return;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      setActiveIndex((idx) => (idx + 1) % filtered.length);
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      setActiveIndex((idx) => (idx - 1 + filtered.length) % filtered.length);
    } else if (event.key === "Enter" && !event.nativeEvent.isComposing) {
      event.preventDefault();
      const target = filtered[clampedIdx];
      if (target) commit(target);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <button
          ref={ref}
          id={id}
          type="button"
          role="combobox"
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-controls={open ? listboxID : undefined}
          aria-describedby={ariaDescribedBy}
          aria-invalid={ariaInvalid}
          aria-label={ariaLabel}
          className={cn(
            "flex h-8 w-full min-w-0 items-center gap-2 rounded-control border-0 bg-background px-2.5 text-left text-[13px] text-foreground inset-ring-1 inset-ring-input transition-shadow outline-none hover:bg-hover/40 focus-visible:ring-2 focus-visible:ring-ring",
            ariaInvalid && "inset-ring-destructive focus-visible:inset-ring-destructive",
          )}
        >
          {selectedOption ? (
            <>
              <ChannelIcon type={selectedOption.channelType} size={15} tone="tinted" />
              <span className="min-w-0 flex-1 truncate">
                <span className="font-medium text-foreground">{selectedOption.sessionName}</span>
                <span className="text-muted-foreground"> · {selectedOption.channelName}</span>
              </span>
            </>
          ) : (
            <span className="min-w-0 flex-1 truncate text-muted-foreground">
              {nt("imSelectPlaceholder")}
            </span>
          )}
          {allowClear && selectedOption && (
            <span
              role="button"
              tabIndex={-1}
              aria-label={nt("imClearSelection")}
              onClick={(e) => {
                e.stopPropagation();
                onChange(undefined);
              }}
              className="inline-flex size-4 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-hover hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </span>
          )}
          <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        sideOffset={4}
        className="w-[320px] max-w-[calc(100vw-2rem)] p-1.5"
        onKeyDown={handleKeyDown}
      >
        <div className="relative mb-1.5">
          <Search
            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
            aria-hidden
          />
          <input
            ref={searchRef}
            type="search"
            aria-label={nt("imSearchPlaceholder")}
            placeholder={nt("imSearchPlaceholder")}
            value={search}
            onChange={(e) => {
              setSearch(e.target.value);
              setActiveIndex(0);
            }}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className="h-7 w-full rounded-control border-0 bg-muted/50 pr-2.5 pl-8 text-xs text-foreground outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring"
          />
        </div>
        <div
          id={listboxID}
          role="listbox"
          aria-label={ariaLabel}
          className="max-h-64 overflow-y-auto overscroll-contain py-0.5"
        >
          {sessionsQuery.isLoading ? (
            <div className="px-2.5 py-4 text-center text-xs text-muted-foreground">
              {nt("imLoadingChats")}
            </div>
          ) : filtered.length === 0 ? (
            <div className="px-2.5 py-4 text-center text-xs text-muted-foreground">
              {nt("imNoMatchingChats")}
            </div>
          ) : (
            filtered.map((opt, idx) => {
              const key = targetKey(opt);
              const isSelected = key === selectedKey;
              const isActive = idx === clampedIdx;
              const typeLabel =
                opt.sessionType === "group"
                  ? nt("imChatTypeGroup")
                  : opt.sessionType === "direct"
                    ? nt("imChatTypeDirect")
                    : "";
              const meta = [typeLabel, opt.channelName].filter(Boolean).join(" · ");
              return (
                <button
                  key={key}
                  type="button"
                  role="option"
                  aria-selected={isSelected}
                  onMouseEnter={() => setActiveIndex(idx)}
                  onClick={() => commit(opt)}
                  className={cn(
                    "flex min-h-[44px] w-full items-center gap-2.5 rounded-control px-2 py-1.5 text-left transition-colors outline-none",
                    isActive ? "bg-hover text-foreground" : "text-foreground hover:bg-hover",
                  )}
                >
                  <ChannelIcon type={opt.channelType} size={16} tone="tinted" />
                  <div className="grid min-w-0 flex-1 gap-0.5">
                    <span className="truncate text-[13px] font-medium text-foreground">
                      {opt.sessionName}
                    </span>
                    <span className="truncate text-xs text-muted-foreground">{meta}</span>
                  </div>
                  {!opt.online && (
                    <span className="shrink-0 text-[11px] text-muted-foreground">
                      {nt("imChannelOffline")}
                    </span>
                  )}
                  {isSelected && <Check className="size-3.5 shrink-0 text-foreground" aria-hidden />}
                </button>
              );
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
});
