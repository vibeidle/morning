import { Cable, Check, ChevronDown, Search, X } from "lucide-react";
import { useId, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { ChannelIcon, type ChannelIconSpec } from "@/components/channel-icon";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { cn } from "@/lib/utils";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

/** ChannelFilterOption describes one selectable channel row inside ChannelFilterSelect. */
export type ChannelFilterOption = {
  id: string;
  label: string;
  type?: string;
  icon?: ChannelIconSpec | string | null;
  online?: boolean;
};

type ListEntry =
  | { kind: "all"; id: ""; label: string }
  | { kind: "channel"; id: string; option: ChannelFilterOption };

/**
 * ChannelFilterSelect renders a rich searchable Popover combobox for filtering
 * Tools or Skills by channel, displaying each channel's icon, display name,
 * and online/offline status.
 */
export function ChannelFilterSelect({
  value,
  onChange,
  options,
  ariaLabel,
  allLabel,
  allowAll = true,
  searchPlaceholder,
  emptyLabel,
  offlineLabel,
  className,
}: {
  value: string;
  onChange: (channelID: string) => void;
  options: ChannelFilterOption[];
  ariaLabel: string;
  allLabel: string;
  allowAll?: boolean;
  searchPlaceholder?: string;
  emptyLabel?: string;
  offlineLabel?: string;
  className?: string;
}) {
  useLocale();
  const listboxID = useId();
  const searchRef = useRef<HTMLInputElement>(null);
  const listboxRef = useRef<HTMLDivElement>(null);
  const activeIndexRef = useRef(0);
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);

  const selected = useMemo(
    () => (value ? options.find((opt) => opt.id === value) : undefined),
    [options, value],
  );

  const resolvedSearchPlaceholder = searchPlaceholder ?? shared.search;
  const resolvedEmptyLabel = emptyLabel ?? shared.noMatchingChannels;
  const resolvedOfflineLabel = offlineLabel ?? shared.statusOffline;

  const entries = useMemo<ListEntry[]>(() => {
    const q = search.trim().toLowerCase();
    const out: ListEntry[] = [];
    if (allowAll && (!q || allLabel.toLowerCase().includes(q))) {
      out.push({ kind: "all", id: "", label: allLabel });
    }
    for (const opt of options) {
      if (!q || opt.label.toLowerCase().includes(q) || opt.id.toLowerCase().includes(q)) {
        out.push({ kind: "channel", id: opt.id, option: opt });
      }
    }
    return out;
  }, [allowAll, allLabel, options, search]);

  const clampedIndex = entries.length > 0 ? Math.min(activeIndex, entries.length - 1) : -1;

  const updateActiveIndex = (nextIndex: number) => {
    activeIndexRef.current = nextIndex;
    setActiveIndex(nextIndex);
  };

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      setSearch("");
      const selectedIdx = options.findIndex((opt) => opt.id === value);
      if (selectedIdx >= 0) {
        updateActiveIndex(allowAll ? selectedIdx + 1 : selectedIdx);
      } else {
        updateActiveIndex(0);
      }
      window.setTimeout(() => searchRef.current?.focus(), 10);
    }
  };

  const commitSelection = (nextID: string) => {
    onChange(nextID);
    setOpen(false);
  };

  const moveActive = (nextIndex: number, focusOption: boolean) => {
    updateActiveIndex(nextIndex);
    if (focusOption) {
      listboxRef.current?.querySelector<HTMLButtonElement>(`[data-option-index="${nextIndex}"]`)?.focus();
    }
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (entries.length === 0) return;
    const isSearchFocused = event.target === searchRef.current;
    const currentIndex = Math.min(Math.max(activeIndexRef.current, 0), entries.length - 1);
    if (event.key === "ArrowDown") {
      event.preventDefault();
      moveActive((currentIndex + 1) % entries.length, !isSearchFocused);
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      moveActive((currentIndex - 1 + entries.length) % entries.length, !isSearchFocused);
    } else if (event.key === "Home" && !isSearchFocused) {
      event.preventDefault();
      moveActive(0, true);
    } else if (event.key === "End" && !isSearchFocused) {
      event.preventDefault();
      moveActive(entries.length - 1, true);
    } else if (event.key === "Enter" && !event.nativeEvent.isComposing) {
      event.preventDefault();
      const target = entries[currentIndex];
      if (target) commitSelection(target.id);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <button
          type="button"
          role="combobox"
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-controls={open ? listboxID : undefined}
          aria-label={ariaLabel}
          className={cn(
            "inline-flex h-8 w-[236px] max-w-full shrink-0 items-center gap-2 rounded-control border border-input bg-background px-2.5 text-left text-[13px] text-foreground transition-colors outline-none hover:bg-hover/40 focus-visible:ring-2 focus-visible:ring-ring",
            className,
          )}
        >
          {selected ? (
            <ChannelIcon type={selected.type} icon={selected.icon} size={15} tone="tinted" />
          ) : (
            <Cable className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
          )}
          <span
            className="min-w-0 flex-1 truncate"
            data-interface-language-exempt={selected ? "" : undefined}
          >
            {selected ? selected.label : allLabel}
          </span>
          <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        sideOffset={4}
        className="w-[280px] max-w-[calc(100vw-2rem)] p-1.5"
        onKeyDown={handleKeyDown}
      >
        {options.length > 0 && (
          <div className="relative mb-1">
            <Search
              className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
              aria-hidden
            />
            <input
              ref={searchRef}
              type="text"
              aria-label={resolvedSearchPlaceholder}
              placeholder={resolvedSearchPlaceholder}
              value={search}
              onChange={(e) => {
                setSearch(e.target.value);
                updateActiveIndex(0);
              }}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              className="h-7 w-full rounded-control border-0 bg-muted/50 pr-2.5 pl-8 text-xs text-foreground outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring"
            />
          </div>
        )}
        <div
          ref={listboxRef}
          id={listboxID}
          role="listbox"
          aria-label={ariaLabel}
          className="max-h-64 overflow-y-auto py-0.5"
        >
          {entries.length === 0 ? (
            <div className="px-2.5 py-4 text-center text-xs text-muted-foreground">
              {resolvedEmptyLabel}
            </div>
          ) : (
            entries.map((entry, idx) => {
              const isSelected = entry.id === value;
              const isActive = idx === clampedIndex;
              if (entry.kind === "all") {
                return (
                  <button
                    key="__all__"
                    type="button"
                    role="option"
                    aria-selected={isSelected}
                    data-option-index={idx}
                    onMouseEnter={() => updateActiveIndex(idx)}
                    onFocus={() => updateActiveIndex(idx)}
                    onClick={() => commitSelection("")}
                    className={cn(
                      "flex min-h-[32px] w-full items-center gap-2 rounded-control px-2 py-1 text-left text-[13px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      isActive ? "bg-hover text-foreground" : "text-foreground hover:bg-hover",
                    )}
                  >
                    <Cable className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span className="min-w-0 flex-1 truncate">{entry.label}</span>
                    {isSelected && <Check className="size-3.5 shrink-0 text-foreground" aria-hidden />}
                  </button>
                );
              }
              const opt = entry.option;
              return (
                <button
                  key={opt.id}
                  type="button"
                  role="option"
                  aria-selected={isSelected}
                  data-option-index={idx}
                  onMouseEnter={() => updateActiveIndex(idx)}
                  onFocus={() => updateActiveIndex(idx)}
                  onClick={() => commitSelection(opt.id)}
                  className={cn(
                    "flex min-h-[32px] w-full items-center gap-2 rounded-control px-2 py-1 text-left text-[13px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    isActive ? "bg-hover text-foreground" : "text-foreground hover:bg-hover",
                  )}
                >
                  <ChannelIcon type={opt.type} icon={opt.icon} size={15} tone="tinted" />
                  <span className="min-w-0 flex-1 truncate" data-interface-language-exempt>
                    {opt.label}
                  </span>
                  {opt.online === false ? (
                    <span className="inline-flex shrink-0 items-center gap-1 text-[11px] text-muted-foreground">
                      <span className="size-1.5 rounded-full bg-muted-foreground/60" aria-hidden />
                      {resolvedOfflineLabel}
                    </span>
                  ) : opt.online === true ? (
                    <span className="size-1.5 shrink-0 rounded-full bg-success" aria-hidden />
                  ) : null}
                  {isSelected && <Check className="size-3.5 shrink-0 text-foreground" aria-hidden />}
                </button>
              );
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}

/**
 * ChannelFilterChipStrip renders the lightweight inline active channel chip,
 * summary count, and optional trailing link directly below source filter pills.
 */
export function ChannelFilterChipStrip({
  channelName,
  channelType,
  channelIcon,
  summary,
  clearLabel,
  onClear,
  action,
  className,
}: {
  channelName: string;
  channelType?: string;
  channelIcon?: ChannelIconSpec | string | null;
  summary: ReactNode;
  clearLabel: string;
  onClear?: () => void;
  action?: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("flex flex-wrap items-center gap-2.5 text-xs text-muted-foreground", className)}>
      <span className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-control bg-muted pr-1 pl-2.5 text-[13px] font-medium text-foreground">
        <ChannelIcon type={channelType} icon={channelIcon} size={15} tone="tinted" />
        <span className="min-w-0 truncate" data-interface-language-exempt>
          {channelName}
        </span>
        {onClear && (
          <button
            type="button"
            aria-label={clearLabel}
            title={clearLabel}
            onClick={onClear}
            className="inline-flex size-[22px] shrink-0 items-center justify-center rounded-control text-muted-foreground transition-colors outline-none hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
          >
            <X className="size-3.5" aria-hidden />
          </button>
        )}
      </span>
      <span className="tabular">{summary}</span>
      {action}
    </div>
  );
}
