import { Check, Search } from "lucide-react";
import {
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type Ref,
} from "react";
import { ModelVendorIcon } from "@/components/model-vendor-icon";
import { Input } from "@/components/ui/form";
import {
  buildModelListboxData,
  describeModelOption,
  resolveFlatOptionSelection,
  type FlatModelOption,
  type ModelGroupHeaderMode,
  type ResolvedModelSelection,
} from "@/lib/model-selection";
import { type ExpandedAvailableModel } from "@/lib/models";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { operationsControlsText } from "@/locales/operations-controls";

export type ModelListboxHandle = {
  focusSearch: () => void;
  handlePopoverEscape: (event: Event) => void;
};

export type ModelListboxLeadingOption = {
  kind: "empty" | "default";
  key: string;
  searchText: string;
  selected: boolean;
  content: ReactNode;
};

export type ModelListboxProps = {
  ref?: Ref<ModelListboxHandle>;
  open: boolean;
  listboxID: string;
  ariaLabel: string;
  selection: ResolvedModelSelection;
  groupHeaderMode: ModelGroupHeaderMode;
  leadingOption?: ModelListboxLeadingOption;
  density?: "default" | "compact";
  selectionDisabled?: boolean;
  keepSearchFocus?: boolean;
  emptyState?: (trimmedQuery: string) => ReactNode;
  renderModelMeta?: (entry: ExpandedAvailableModel) => ReactNode;
  onSelect: (nextID: string) => void;
  onClose: () => void;
};

/**
 * ModelListbox renders the shared searchable model option list with keyboard navigation,
 * route-conflict blocking, vendor grouping, and offscreen content-visibility deferral.
 */
export function ModelListbox({
  ref,
  open,
  listboxID,
  ariaLabel,
  selection,
  groupHeaderMode,
  leadingOption,
  density = "default",
  selectionDisabled = false,
  keepSearchFocus = false,
  emptyState,
  renderModelMeta,
  onSelect,
  onClose,
}: ModelListboxProps) {
  const [query, setQuery] = useState("");
  const [prevOpen, setPrevOpen] = useState(open);
  const searchRef = useRef<HTMLInputElement>(null);
  const optionRefs = useRef<Map<number, HTMLButtonElement>>(new Map());

  const leadingKind = leadingOption?.kind;
  const leadingKey = leadingOption?.key;
  const leadingSearchText = leadingOption?.searchText;

  const leadingSpec = useMemo(
    () =>
      leadingKind && leadingKey !== undefined && leadingSearchText !== undefined
        ? {
            kind: leadingKind,
            key: leadingKey,
            id: "" as const,
            searchText: leadingSearchText,
          }
        : undefined,
    [leadingKind, leadingKey, leadingSearchText],
  );

  const data = useMemo(
    () =>
      buildModelListboxData({
        selection,
        query,
        groupHeaderMode,
        leadingOption: leadingSpec,
      }),
    [selection, query, groupHeaderMode, leadingSpec],
  );

  const [activeIndex, setActiveIndex] = useState(() =>
    data.selectedOptionIndex >= 0 ? data.selectedOptionIndex : 0,
  );

  if (open !== prevOpen) {
    setPrevOpen(open);
    setQuery("");
    if (open) {
      const freshData = buildModelListboxData({
        selection,
        query: "",
        groupHeaderMode,
        leadingOption: leadingSpec,
      });
      setActiveIndex(freshData.selectedOptionIndex >= 0 ? freshData.selectedOptionIndex : 0);
    }
  }

  const clampedActiveIndex =
    data.flatOptions.length > 0 ? Math.min(activeIndex, data.flatOptions.length - 1) : -1;

  useEffect(() => {
    if (!open || clampedActiveIndex < 0) return;
    optionRefs.current.get(clampedActiveIndex)?.scrollIntoView?.({ block: "nearest" });
  }, [open, clampedActiveIndex]);

  useImperativeHandle(
    ref,
    () => ({
      focusSearch: () => searchRef.current?.focus(),
      handlePopoverEscape: (event) => {
        if (query) {
          event.preventDefault();
          event.stopPropagation();
          setQuery("");
          setActiveIndex(0);
        }
      },
    }),
    [query],
  );

  const compact = density === "compact";
  const rowTextClass = compact ? "text-xs" : "text-sm";
  const subTextClass = compact ? "text-[11px]" : "text-xs";
  const groupHeaderClass = compact
    ? "px-2 pt-2 pb-1 text-[11px] font-medium text-muted-foreground"
    : "px-2 pt-2 pb-1 text-xs font-medium text-muted-foreground";
  const listMaxHeightClass = compact ? "max-h-60" : "max-h-72";

  const activateOption = (option: FlatModelOption) => {
    if (selectionDisabled) return;
    const nextID = resolveFlatOptionSelection(option, selection);
    if (nextID === null) return;
    onSelect(nextID);
  };

  const handleOptionMouseDown = keepSearchFocus
    ? (event: MouseEvent<HTMLButtonElement>) => {
        event.preventDefault();
        searchRef.current?.focus();
      }
    : undefined;

  const handleSearchKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    const count = data.flatOptions.length;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (count > 0) setActiveIndex((prev) => (prev + 1) % count);
      return;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (count > 0) setActiveIndex((prev) => (prev - 1 + count) % count);
      return;
    }
    if (event.key === "Home") {
      event.preventDefault();
      if (count > 0) setActiveIndex(0);
      return;
    }
    if (event.key === "End") {
      event.preventDefault();
      if (count > 0) setActiveIndex(count - 1);
      return;
    }
    if (event.key === "Enter") {
      event.preventDefault();
      const target = data.flatOptions[clampedActiveIndex];
      if (!target) return;
      activateOption(target);
      return;
    }
    if (event.key === "Escape") {
      if (event.defaultPrevented) return;
      event.preventDefault();
      event.stopPropagation();
      if (query) {
        setQuery("");
        setActiveIndex(0);
      } else {
        onClose();
      }
    }
  };

  const renderModelRow = (entry: ExpandedAvailableModel) => {
    const flatIdx = data.flatIndexByModelKey.get(entry.key) ?? -1;
    const presentation = describeModelOption(entry, selection);
    const isActive = flatIdx === clampedActiveIndex;
    const conflictText = presentation.conflictRouteID
      ? formatMessage(operationsControlsText.modelRouteConflict, { id: presentation.conflictRouteID })
      : undefined;
    const deferOffscreen = flatIdx >= 12;
    const flatOpt = flatIdx >= 0 ? data.flatOptions[flatIdx] : undefined;

    const titleNode = (
      <span className="truncate font-medium text-foreground">
        {entry.isMultiProvider ? (
          <>
            <span className="text-muted-foreground">{entry.providerName} /</span>{" "}
            {entry.displayName}
          </>
        ) : (
          entry.displayName
        )}
      </span>
    );

    const subIDNode = presentation.showSubID ? (
      <span className={cn("mt-0.5 block truncate font-mono text-muted-foreground", subTextClass)}>
        {conflictText ? `${presentation.displaySubID} · ${conflictText}` : presentation.displaySubID}
      </span>
    ) : null;

    return (
      <button
        key={entry.key}
        ref={(el) => {
          if (flatIdx < 0) return;
          if (el) optionRefs.current.set(flatIdx, el);
          else optionRefs.current.delete(flatIdx);
        }}
        id={`${listboxID}-opt-${flatIdx}`}
        type="button"
        role="option"
        disabled={selectionDisabled || undefined}
        aria-selected={presentation.isSelected}
        aria-disabled={presentation.isNonRoutable || undefined}
        title={conflictText}
        data-highlighted={isActive ? "" : undefined}
        onMouseDown={handleOptionMouseDown}
        onMouseEnter={() => flatIdx >= 0 && setActiveIndex(flatIdx)}
        onClick={() => {
          if (flatOpt) activateOption(flatOpt);
        }}
        className={cn(
          "flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left transition-colors outline-none",
          rowTextClass,
          presentation.isNonRoutable
            ? "cursor-not-allowed opacity-60"
            : isActive
              ? "bg-accent text-accent-foreground"
              : "hover:bg-accent/60",
          deferOffscreen && "[content-visibility:auto] [contain-intrinsic-size:auto_none_auto_44px]",
        )}
      >
        {compact ? (
          <span className="flex min-w-0 flex-1 items-start gap-2">
            <ModelVendorIcon
              modelID={entry.rawModelID}
              modelName={entry.displayName}
              size={14}
              className="mt-0.5 shrink-0 text-muted-foreground"
            />
            <span className="min-w-0 flex-1">
              <span className="flex items-center gap-1.5">
                {titleNode}
                {renderModelMeta?.(entry)}
              </span>
              {subIDNode}
            </span>
          </span>
        ) : (
          <span className="min-w-0 flex-1">
            <span className="flex items-center gap-1.5">
              <ModelVendorIcon
                modelID={entry.rawModelID}
                modelName={entry.displayName}
                size={14}
                className="shrink-0 text-muted-foreground"
              />
              {titleNode}
              {renderModelMeta?.(entry)}
            </span>
            {subIDNode}
          </span>
        )}
        {presentation.isSelected && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
      </button>
    );
  };

  const leadingOpt = data.leadingOptionIndex >= 0 ? data.flatOptions[data.leadingOptionIndex] : undefined;
  const legacyOpt = data.legacyOptionIndex >= 0 ? data.flatOptions[data.legacyOptionIndex] : undefined;
  const unknownOpt = data.unknownOptionIndex >= 0 ? data.flatOptions[data.unknownOptionIndex] : undefined;

  return (
    <>
      <div className="border-b p-2">
        <div className="relative">
          <Search
            aria-hidden
            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            ref={searchRef}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setActiveIndex(0);
            }}
            onKeyDown={handleSearchKeyDown}
            placeholder={operationsControlsText.searchIdsOrNames}
            aria-label={operationsControlsText.searchIdsOrNames}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            aria-activedescendant={
              clampedActiveIndex >= 0 ? `${listboxID}-opt-${clampedActiveIndex}` : undefined
            }
            className="pl-8"
          />
        </div>
      </div>
      <div id={listboxID} role="listbox" aria-label={ariaLabel} className={cn("overflow-y-auto p-1", listMaxHeightClass)}>
        {data.flatOptions.length === 0 ? (
          <div className={cn("px-3 py-6 text-center text-muted-foreground", rowTextClass)}>
            {emptyState ? emptyState(data.trimmedQuery) : operationsControlsText.noMatches}
          </div>
        ) : (
          <>
            {leadingOpt && leadingOption && (
              <button
                ref={(el) => {
                  if (el) optionRefs.current.set(data.leadingOptionIndex, el);
                  else optionRefs.current.delete(data.leadingOptionIndex);
                }}
                id={`${listboxID}-opt-${data.leadingOptionIndex}`}
                type="button"
                role="option"
                disabled={selectionDisabled || undefined}
                aria-selected={leadingOption.selected}
                data-highlighted={clampedActiveIndex === data.leadingOptionIndex ? "" : undefined}
                onMouseDown={handleOptionMouseDown}
                onMouseEnter={() => setActiveIndex(data.leadingOptionIndex)}
                onClick={() => activateOption(leadingOpt)}
                className={cn(
                  "flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left transition-colors outline-none",
                  rowTextClass,
                  clampedActiveIndex === data.leadingOptionIndex
                    ? "bg-accent text-accent-foreground"
                    : "hover:bg-accent/60",
                )}
              >
                {leadingOption.content}
                {leadingOption.selected && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
              </button>
            )}
            {legacyOpt && selection.legacyMatch && (
              <button
                ref={(el) => {
                  if (el) optionRefs.current.set(data.legacyOptionIndex, el);
                  else optionRefs.current.delete(data.legacyOptionIndex);
                }}
                id={`${listboxID}-opt-${data.legacyOptionIndex}`}
                type="button"
                role="option"
                disabled={selectionDisabled || undefined}
                aria-selected={true}
                data-highlighted={clampedActiveIndex === data.legacyOptionIndex ? "" : undefined}
                onMouseDown={handleOptionMouseDown}
                onMouseEnter={() => setActiveIndex(data.legacyOptionIndex)}
                onClick={() => activateOption(legacyOpt)}
                className={cn(
                  "flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left transition-colors outline-none",
                  rowTextClass,
                  clampedActiveIndex === data.legacyOptionIndex
                    ? "bg-accent text-accent-foreground"
                    : "hover:bg-accent/60",
                )}
              >
                {compact ? (
                  <span className="flex min-w-0 flex-1 items-start gap-2">
                    <ModelVendorIcon
                      modelID={selection.legacyMatch.rawModelID}
                      modelName={selection.legacyMatch.displayName}
                      size={14}
                      className="mt-0.5 shrink-0 text-muted-foreground"
                    />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate font-medium text-foreground">
                        {selection.legacyMatch.displayName}
                      </span>
                      <span className={cn("mt-0.5 block truncate font-mono text-muted-foreground", subTextClass)}>
                        {selection.value}
                      </span>
                    </span>
                  </span>
                ) : (
                  <span className="min-w-0 flex-1">
                    <span className="flex items-center gap-1.5">
                      <ModelVendorIcon
                        modelID={selection.legacyMatch.rawModelID}
                        modelName={selection.legacyMatch.displayName}
                        size={14}
                        className="shrink-0 text-muted-foreground"
                      />
                      <span className="truncate font-medium text-foreground">
                        {selection.legacyMatch.displayName}
                      </span>
                    </span>
                    <span className={cn("mt-0.5 block truncate font-mono text-muted-foreground", subTextClass)}>
                      {selection.value}
                    </span>
                  </span>
                )}
                <Check className="size-3.5 shrink-0 text-primary" aria-hidden />
              </button>
            )}
            {unknownOpt && (
              <button
                ref={(el) => {
                  if (el) optionRefs.current.set(data.unknownOptionIndex, el);
                  else optionRefs.current.delete(data.unknownOptionIndex);
                }}
                id={`${listboxID}-opt-${data.unknownOptionIndex}`}
                type="button"
                role="option"
                disabled={selectionDisabled || undefined}
                aria-selected={true}
                data-highlighted={clampedActiveIndex === data.unknownOptionIndex ? "" : undefined}
                onMouseDown={handleOptionMouseDown}
                onMouseEnter={() => setActiveIndex(data.unknownOptionIndex)}
                onClick={() => activateOption(unknownOpt)}
                className={cn(
                  "flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left transition-colors outline-none",
                  rowTextClass,
                  clampedActiveIndex === data.unknownOptionIndex
                    ? "bg-accent text-accent-foreground"
                    : "hover:bg-accent/60",
                )}
              >
                {compact ? (
                  <span className="flex min-w-0 items-center gap-2">
                    <ModelVendorIcon
                      modelID={selection.value}
                      size={14}
                      className="shrink-0 text-muted-foreground"
                    />
                    <span className="truncate font-mono text-[11px] text-foreground">
                      {selection.value}
                      {operationsControlsText.notCurrentlyConfigured}
                    </span>
                  </span>
                ) : (
                  <span className="flex min-w-0 items-center gap-1.5 truncate font-mono text-xs text-foreground">
                    <ModelVendorIcon
                      modelID={selection.value}
                      size={14}
                      className="shrink-0 text-muted-foreground"
                    />
                    <span className="truncate">
                      {selection.value}
                      {operationsControlsText.notCurrentlyConfigured}
                    </span>
                  </span>
                )}
                <Check className="size-3.5 shrink-0 text-primary" aria-hidden />
              </button>
            )}
            {data.showGroupHeaders
              ? data.groups.map((group) => {
                  const groupLabel = group.key === "other" ? operationsControlsText.otherGroup : group.label;
                  return (
                    <div key={group.key} role="group" aria-label={groupLabel}>
                      <div className={groupHeaderClass}>{groupLabel}</div>
                      {group.items.map(renderModelRow)}
                    </div>
                  );
                })
              : data.orderedModels.map(renderModelRow)}
          </>
        )}
      </div>
    </>
  );
}
