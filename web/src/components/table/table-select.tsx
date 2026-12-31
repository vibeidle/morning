import { useId, useMemo, useRef, useState, type ReactNode } from "react";
import { Check, ChevronDown, Search } from "lucide-react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { cn } from "@/lib/utils";
import { wt } from "@/locales/workspace";

export type TableSelectOption = {
  value: string;
  label: string;
  icon?: ReactNode;
  description?: string;
  group?: string;
  disabled?: boolean;
};

export type TableSelectProps = {
  id?: string;
  "aria-label"?: string;
  "aria-labelledby"?: string;
  value: string;
  options: readonly TableSelectOption[];
  placeholder?: string;
  disabled?: boolean;
  searchable?: boolean;
  searchPlaceholder?: string;
  size?: "sm" | "default";
  align?: "start" | "end";
  className?: string;
  contentClassName?: string;
  onChange: (value: string) => void;
};

export function TableSelect({
  id,
  "aria-label": ariaLabel,
  "aria-labelledby": ariaLabelledBy,
  value,
  options,
  placeholder,
  disabled = false,
  searchable = false,
  searchPlaceholder,
  size = "default",
  align = "start",
  className,
  contentClassName,
  onChange,
}: TableSelectProps) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);
  const listboxID = useId();
  const searchRef = useRef<HTMLInputElement>(null);

  const selected = useMemo(
    () => options.find((opt) => opt.value === value),
    [options, value],
  );

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return options;
    return options.filter(
      (opt) =>
        opt.label.toLowerCase().includes(q) ||
        opt.value.toLowerCase().includes(q) ||
        (opt.description?.toLowerCase().includes(q) ?? false) ||
        (opt.group?.toLowerCase().includes(q) ?? false),
    );
  }, [options, query]);

  const selectable = useMemo(
    () => filtered.filter((opt) => !opt.disabled),
    [filtered],
  );

  const groups = useMemo(() => {
    const list: Array<{ group: string; items: TableSelectOption[] }> = [];
    const byName = new Map<string, TableSelectOption[]>();
    for (const opt of filtered) {
      const key = opt.group ?? "";
      let bucket = byName.get(key);
      if (!bucket) {
        bucket = [];
        byName.set(key, bucket);
        list.push({ group: key, items: bucket });
      }
      bucket.push(opt);
    }
    return list;
  }, [filtered]);

  const pick = (nextValue: string) => {
    setOpen(false);
    setQuery("");
    onChange(nextValue);
  };

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        if (disabled) return;
        setOpen(next);
        if (next) {
          setQuery("");
          const idx = Math.max(0, options.findIndex((opt) => opt.value === value && !opt.disabled));
          setActiveIndex(idx);
        }
      }}
    >
      <PopoverTrigger asChild>
        <button
          id={id}
          type="button"
          role="combobox"
          aria-label={ariaLabel}
          aria-labelledby={ariaLabelledBy}
          aria-expanded={open}
          aria-controls={listboxID}
          aria-haspopup="listbox"
          disabled={disabled}
          className={cn(
            "inline-flex w-full min-w-0 items-center justify-between gap-1.5 rounded-control border border-input bg-background text-left text-foreground transition-colors outline-none hover:bg-hover/60 focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50",
            size === "sm" ? "h-7 px-2 text-xs" : "h-8 px-2.5 text-sm",
            className,
          )}
        >
          <span className="flex min-w-0 flex-1 items-center gap-1.5 truncate">
            {selected?.icon && <span className="shrink-0 text-muted-foreground">{selected.icon}</span>}
            <span className={cn("truncate", !selected && "text-muted-foreground")}>
              {selected?.label ?? placeholder ?? wt("ChooseValue")}
            </span>
          </span>
          <ChevronDown aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align={align}
        sideOffset={4}
        className={cn("w-60 max-w-[calc(100vw-2rem)] p-1", contentClassName)}
        onOpenAutoFocus={(event) => {
          if (searchable) {
            event.preventDefault();
            searchRef.current?.focus({ preventScroll: true });
          }
        }}
        onKeyDown={(event) => {
          if (event.nativeEvent.isComposing) return;
          if (event.key === "ArrowDown") {
            event.preventDefault();
            setActiveIndex((idx) => (selectable.length ? (idx + 1) % selectable.length : 0));
          } else if (event.key === "ArrowUp") {
            event.preventDefault();
            setActiveIndex((idx) => (selectable.length ? (idx - 1 + selectable.length) % selectable.length : 0));
          } else if (event.key === "Enter" && selectable.length > 0) {
            const picked = selectable[activeIndex % selectable.length];
            if (picked) {
              event.preventDefault();
              pick(picked.value);
            }
          }
        }}
      >
        {searchable && (
          <div className="mb-1 flex h-7 items-center gap-1.5 rounded-control border border-input bg-background px-2 text-muted-foreground focus-within:ring-2 focus-within:ring-ring">
            <Search aria-hidden className="size-3.5 shrink-0" />
            <input
              ref={searchRef}
              type="text"
              aria-label={searchPlaceholder ?? wt("Search")}
              placeholder={searchPlaceholder ?? wt("Search")}
              value={query}
              onChange={(event) => {
                setQuery(event.target.value);
                setActiveIndex(0);
              }}
              className="h-full min-w-0 flex-1 bg-transparent text-xs text-foreground outline-none placeholder:text-faint"
            />
          </div>
        )}
        <div
          id={listboxID}
          role="listbox"
          aria-label={ariaLabel}
          className="max-h-60 overflow-y-auto overscroll-contain"
        >
          {filtered.length === 0 ? (
            <p className="px-2 py-2.5 text-center text-xs text-muted-foreground">{wt("NoMatches")}</p>
          ) : (
            groups.map(({ group, items }) => (
              <div key={group || "__default"} className={group ? "pt-1 first:pt-0" : undefined}>
                {group && (
                  <div className="px-2 py-1 text-[11px] font-medium text-muted-foreground">
                    {group}
                  </div>
                )}
                {items.map((opt) => {
                  const isSelected = opt.value === value;
                  return (
                    <button
                      key={opt.value}
                      type="button"
                      role="option"
                      aria-selected={isSelected}
                      disabled={opt.disabled}
                      onClick={() => pick(opt.value)}
                      className={cn(
                        "flex min-h-7 w-full items-center gap-2 rounded-control px-2 py-1 text-left text-xs transition-colors outline-none hover:bg-hover focus-visible:bg-hover disabled:opacity-45",
                        isSelected ? "bg-selected font-medium text-foreground" : "text-foreground",
                      )}
                    >
                      {opt.icon && <span className="shrink-0 text-muted-foreground">{opt.icon}</span>}
                      <span className="min-w-0 flex-1">
                        <span className="block truncate">{opt.label}</span>
                        {opt.description && (
                          <span className="block truncate text-[11px] text-muted-foreground">
                            {opt.description}
                          </span>
                        )}
                      </span>
                      {isSelected && <Check aria-hidden className="size-3.5 shrink-0 text-primary" />}
                    </button>
                  );
                })}
              </div>
            ))
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}
