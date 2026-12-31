import { useQuery } from "@tanstack/react-query";
import { ChevronsUpDown, X } from "lucide-react";
import { useId, useMemo, useRef, useState } from "react";
import { ModelListbox, type ModelListboxHandle } from "@/components/model-listbox";
import { ModelVendorIcon } from "@/components/model-vendor-icon";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { type Schemas } from "@/lib/api";
import { resolveModelSelection } from "@/lib/model-selection";
import { expandAvailableModels, formatTokenCount, modelsQuery } from "@/lib/models";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { operationsControlsText } from "@/locales/operations-controls";
import { useLocale } from "@/locales/runtime";

export function useModels() {
  return useQuery(modelsQuery());
}

function modelCapabilityBadges(info: Schemas["http.ModelInfoResp"]): string[] {
  const badges: string[] = [];
  const ctx = formatTokenCount(info.contextWindow);
  if (ctx) badges.push(ctx);
  if (info.thinking) badges.push(operationsControlsText.reasoning);
  if (info.inputModalities?.includes("image")) badges.push(operationsControlsText.vision);
  return badges.slice(0, 2);
}

/**
 * ModelSelect lists configured logical models in a searchable Popover combobox.
 * Multi-provider models are expanded into distinct provider-prefixed entries.
 * Empty means "use the default" whose meaning depends on context (instance default, project default),
 * so the caller labels it.
 */
export function ModelSelect({
  value,
  onChange,
  emptyLabel = operationsControlsText.useDefaultModel,
  triggerIconSize = 14,
  disabled,
  id,
  "aria-describedby": ariaDescribedBy,
  "aria-invalid": ariaInvalid,
  "aria-label": ariaLabel,
}: {
  value: string;
  onChange: (v: string) => void;
  emptyLabel?: string;
  triggerIconSize?: number;
  id?: string;
  "aria-describedby"?: string;
  "aria-invalid"?: boolean;
  "aria-label"?: string;
  disabled?: boolean;
}) {
  useLocale();
  const models = useModels();
  const [open, setOpen] = useState(false);
  const listboxID = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const listboxRef = useRef<ModelListboxHandle>(null);

  const modelList = useMemo(() => models.data ?? [], [models.data]);
  const allExpanded = useMemo(() => expandAvailableModels(modelList), [modelList]);
  const selection = useMemo(
    () => resolveModelSelection(allExpanded, value, "first-enabled"),
    [allExpanded, value],
  );
  const { selectedEntry, legacyMatch } = selection;

  const selectOption = (nextID: string) => {
    if (nextID !== value) {
      onChange(nextID);
    }
    setOpen(false);
  };

  const triggerSubID = selectedEntry ? value || selectedEntry.id : value;
  const triggerTitle = selectedEntry
    ? selectedEntry.prefixedName !== triggerSubID
      ? `${selectedEntry.prefixedName} (${triggerSubID})`
      : triggerSubID
    : legacyMatch
      ? legacyMatch.displayName !== value
        ? `${legacyMatch.displayName} (${value})`
        : value
      : value || emptyLabel;

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          ref={triggerRef}
          id={id}
          type="button"
          role="combobox"
          aria-expanded={open}
          aria-haspopup="listbox"
          aria-controls={open ? listboxID : undefined}
          aria-describedby={ariaDescribedBy}
          aria-invalid={ariaInvalid}
          aria-label={ariaLabel}
          data-value={value}
          disabled={disabled || models.isPending}
          title={triggerTitle}
          className={cn(
            "flex h-8 w-full min-w-0 items-center justify-between gap-2 rounded-control border-0 bg-background px-3 text-left text-sm shadow-none inset-ring-1 inset-ring-input transition-shadow duration-150 outline-none focus-visible:inset-ring-primary focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:inset-ring-destructive aria-invalid:focus:inset-ring-destructive",
          )}
        >
          <span className="flex min-w-0 flex-1 items-center gap-1.5 truncate">
            {!value ? (
              <span className="truncate text-muted-foreground">{emptyLabel}</span>
            ) : selectedEntry ? (
              <>
                <ModelVendorIcon
                  modelID={selectedEntry.rawModelID}
                  modelName={selectedEntry.displayName}
                  size={triggerIconSize}
                  className="shrink-0 text-muted-foreground"
                />
                <span className="truncate text-foreground">
                  {selectedEntry.isMultiProvider ? (
                    <>
                      <span className="text-muted-foreground">{selectedEntry.providerName} /</span>{" "}
                      {selectedEntry.displayName}
                    </>
                  ) : (
                    selectedEntry.displayName
                  )}
                </span>
                {(selectedEntry.isMultiProvider || selectedEntry.displayName !== triggerSubID) && (
                  <span className="truncate font-mono text-xs text-muted-foreground">{triggerSubID}</span>
                )}
              </>
            ) : legacyMatch ? (
              <>
                <ModelVendorIcon
                  modelID={legacyMatch.rawModelID}
                  modelName={legacyMatch.displayName}
                  size={triggerIconSize}
                  className="shrink-0 text-muted-foreground"
                />
                <span className="truncate text-foreground">{legacyMatch.displayName}</span>
                {legacyMatch.displayName !== value && (
                  <span className="truncate font-mono text-xs text-muted-foreground">{value}</span>
                )}
              </>
            ) : (
              <>
                <ModelVendorIcon
                  modelID={value}
                  size={triggerIconSize}
                  className="shrink-0 text-muted-foreground"
                />
                <span className="truncate text-foreground">
                  {value}
                  {operationsControlsText.notCurrentlyConfigured}
                </span>
              </>
            )}
          </span>
          <ChevronsUpDown className="size-3.5 shrink-0 opacity-50" />
        </button>
      </PopoverTrigger>
      <PopoverContent
        className="w-[min(24rem,90vw)] min-w-(--radix-popover-trigger-width) p-0"
        onOpenAutoFocus={(e) => {
          e.preventDefault();
          listboxRef.current?.focusSearch();
        }}
        onEscapeKeyDown={(e) => {
          listboxRef.current?.handlePopoverEscape(e);
        }}
      >
        <ModelListbox
          ref={listboxRef}
          open={open}
          listboxID={listboxID}
          ariaLabel={ariaLabel ?? emptyLabel}
          selection={selection}
          groupHeaderMode="collapse-short-search"
          leadingOption={
            emptyLabel
              ? {
                  kind: "empty",
                  key: "__empty__",
                  searchText: emptyLabel,
                  selected: value === "",
                  content: <span className="truncate text-muted-foreground">{emptyLabel}</span>,
                }
              : undefined
          }
          renderModelMeta={(entry) =>
            modelCapabilityBadges(entry.info).map((badge) => (
              <span
                key={badge}
                className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] leading-none font-normal text-muted-foreground tabular"
              >
                {badge}
              </span>
            ))
          }
          onSelect={selectOption}
          onClose={() => {
            setOpen(false);
            triggerRef.current?.focus();
          }}
        />
      </PopoverContent>
    </Popover>
  );
}

/** StringListInput edits a list of plain strings (event names, commands) as chips. */
export function StringListInput({ value, onChange, placeholder, id, pattern }: { value: string[]; onChange: (v: string[]) => void; placeholder?: string; id?: string; pattern?: RegExp }) {
  const [text, setText] = useState("");
  const [invalid, setInvalid] = useState(false);
  const add = () => {
    const parts = text.split(/[\s,，]+/).map((s) => s.trim()).filter(Boolean);
    if (!parts.length) return;
    if (pattern && parts.some((p) => !pattern.test(p))) {
      setInvalid(true);
      return;
    }
    onChange([...new Set([...value, ...parts])]);
    setText("");
    setInvalid(false);
  };
  return (
    <div className="grid gap-2">
      <div className="flex gap-2">
        <Input
          id={id}
          value={text}
          aria-invalid={invalid || undefined}
          placeholder={placeholder}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          autoComplete="off"
          onChange={(e) => (setText(e.target.value), setInvalid(false))}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              add();
            }
          }}
          onBlur={add}
        />
        <Button variant="outline" onClick={add} disabled={!text.trim()}>
          {operationsControlsText.add}
        </Button>
      </div>
      {invalid && <p className="text-xs text-destructive">{operationsControlsText.invalidFormat}</p>}
      {value.length > 0 && (
        <div className="flex flex-wrap gap-1">
          {value.map((v) => (
            <Badge key={v} tone="outline" className="gap-0.5 pr-0.5 font-mono font-normal">
              {v}
              <button type="button" aria-label={formatMessage(operationsControlsText.remove, { name: v })} onClick={() => onChange(value.filter((x) => x !== v))} className="rounded p-0.5 hover:bg-accent">
                <X className="size-3" />
              </button>
            </Badge>
          ))}
        </div>
      )}
    </div>
  );
}
