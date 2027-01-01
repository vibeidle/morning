import { X } from "lucide-react";
import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { cn } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";

export interface TagInputProps {
  id?: string;
  value: string[];
  onChange: (next: string[]) => void;
  placeholder?: string;
  ariaLabel?: string;
  "aria-describedby"?: string;
  "aria-invalid"?: boolean;
  mono?: boolean;
  preserveTrailingSpace?: boolean;
  maxItems: number;
  maxRunes: number;
  onError?: (message?: string) => void;
  registerValidator?: (validate: (() => boolean) | null) => void;
  disabled?: boolean;
  className?: string;
}

function renderTrailingSpaces(text: string, preserveTrailingSpace: boolean) {
  if (!preserveTrailingSpace) return text;
  const match = /(\s+)$/.exec(text);
  if (!match) return text;
  const stem = text.slice(0, text.length - match[1].length);
  const markers = "␣".repeat(match[1].length);
  return (
    <>
      {stem}
      <span aria-hidden="true" className="text-muted-foreground">
        {markers}
      </span>
    </>
  );
}

/**
 * TagInput renders a multi-value chip input aligned to Morning's 32px control geometry (`PROTOTYPE-SPEC.md` §3.3).
 * Supports Enter / comma (EN & ZH) / blur commit, Backspace removal when empty, IME composition guard,
 * optional trailing-space preservation with visible `␣` markers, and macOS WKWebView auto-text suppression.
 */
export function TagInput({
  id,
  value,
  onChange,
  placeholder,
  ariaLabel,
  "aria-describedby": ariaDescribedBy,
  "aria-invalid": ariaInvalid,
  mono = false,
  preserveTrailingSpace = false,
  maxItems,
  maxRunes,
  onError,
  registerValidator,
  disabled = false,
  className,
}: TagInputProps) {
  const [draft, setDraft] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);
  const draftRef = useRef(draft);
  draftRef.current = draft;

  const validateDraft = (raw: string): string | undefined => {
    const normalized = preserveTrailingSpace ? raw.replace(/^\s+/, "") : raw.trim();
    if (!normalized.trim()) return undefined;
    if (value.some((item) => item.toLowerCase() === normalized.toLowerCase())) return undefined;
    if (value.length >= maxItems) {
      return formatMessage(automationsText.filterErrMaxItems, { max: maxItems });
    }
    if ([...normalized].length > maxRunes) {
      return formatMessage(automationsText.filterErrMaxRunes, { max: maxRunes });
    }
    return undefined;
  };

  useEffect(() => {
    if (!registerValidator) return;
    const fn = () => {
      const err = validateDraft(draftRef.current);
      if (err) {
        onError?.(err);
        return false;
      }
      return true;
    };
    registerValidator(fn);
    return () => registerValidator(null);
  });

  const commit = (raw: string) => {
    const normalized = preserveTrailingSpace ? raw.replace(/^\s+/, "") : raw.trim();
    if (!normalized.trim()) {
      setDraft("");
      onError?.(undefined);
      return;
    }
    if (value.some((item) => item.toLowerCase() === normalized.toLowerCase())) {
      setDraft("");
      onError?.(undefined);
      return;
    }
    if (value.length >= maxItems) {
      onError?.(formatMessage(automationsText.filterErrMaxItems, { max: maxItems }));
      return;
    }
    if ([...normalized].length > maxRunes) {
      onError?.(formatMessage(automationsText.filterErrMaxRunes, { max: maxRunes }));
      return;
    }
    setDraft("");
    onError?.(undefined);
    onChange([...value, normalized]);
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === "Enter") {
      event.preventDefault();
      commit(draft);
    } else if (event.key === "Backspace" && !draft && value.length > 0) {
      onError?.(undefined);
      onChange(value.slice(0, -1));
    }
  };

  return (
    <div
      data-tag-input=""
      onClick={(e) => {
        if (disabled) return;
        if ((e.target as HTMLElement).closest("button")) return;
        inputRef.current?.focus();
      }}
      className={cn(
        "flex min-h-8 w-full min-w-0 flex-wrap items-center gap-1 rounded-control bg-background px-1 py-1 inset-ring-1 transition-shadow duration-150",
        ariaInvalid
          ? "inset-ring-destructive focus-within:inset-ring-destructive focus-within:ring-2 focus-within:ring-destructive/20"
          : "inset-ring-input focus-within:inset-ring-primary focus-within:ring-2 focus-within:ring-ring",
        disabled && "cursor-not-allowed opacity-50",
        className,
      )}
    >
      {value.map((item) => {
        const hasTrail = preserveTrailingSpace && /\s$/.test(item);
        const title = hasTrail
          ? formatMessage(automationsText.filterTrailingSpaceTitle, { text: item.trim() })
          : item;
        return (
          <span
            key={item}
            title={title}
            data-tag-chip=""
            className={cn(
              "inline-flex h-6 max-w-full items-center gap-1 rounded-chip border bg-muted/60 pr-1 pl-2 text-xs text-foreground",
              mono && "font-mono",
            )}
          >
            <span className="truncate">{renderTrailingSpaces(item, preserveTrailingSpace)}</span>
            <button
              type="button"
              disabled={disabled}
              aria-label={formatMessage(automationsText.filterRemoveTagAria, { text: item.trim() || item })}
              onClick={() => {
                onError?.(undefined);
                onChange(value.filter((x) => x !== item));
              }}
              className="rounded p-0.5 text-muted-foreground hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none"
            >
              <X className="size-3" aria-hidden />
            </button>
          </span>
        );
      })}
      <input
        ref={inputRef}
        type="text"
        id={id}
        disabled={disabled}
        aria-label={id ? undefined : ariaLabel}
        aria-describedby={ariaDescribedBy}
        aria-invalid={ariaInvalid}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        autoComplete="off"
        placeholder={value.length === 0 ? placeholder : ""}
        value={draft}
        onChange={(e) => {
          const next = e.target.value;
          if (/[,，]$/.test(next)) {
            commit(next.slice(0, -1));
          } else {
            setDraft(next);
            onError?.(undefined);
          }
        }}
        onKeyDown={handleKeyDown}
        onBlur={() => {
          if (draft) commit(draft);
        }}
        className={cn(
          "h-6 min-w-16 flex-1 border-0 bg-transparent px-2 text-sm text-foreground outline-none placeholder:text-muted-foreground",
          mono && "font-mono",
        )}
      />
    </div>
  );
}
