import { type ReasoningPreference } from "./model-capabilities";
import {
  groupModels,
  inferModelMaker,
  normalizeModelSearchText,
  searchModels,
  type ModelGroup,
  type ModelSearchItem,
} from "./model-search";
import { matchExpandedModel, type ExpandedAvailableModel, type ExpandedModelMatch } from "./models";

/**
 * Bare-ID routing policy when a saved unqualified model ID matches multiple providers:
 * - `"first-enabled"` picks the first enabled provider (used by generic `ModelSelect`).
 * - `"auto-routable-chat"` mirrors Chat backend routing: enabled, weight > 0, llm, and toolCalling,
 *   falling back to enabled providers, then all matching entries.
 */
export type BareModelRoutingStrategy = "first-enabled" | "auto-routable-chat";

/**
 * Controls when vendor group headers appear in the model listbox:
 * - `"collapse-short-search"` hides group headers when a search query matches <= 5 entries (`ModelSelect`).
 * - `"always-multi-group"` keeps headers whenever 2+ vendor groups match (`ComposerModelReasoningPicker`).
 */
export type ModelGroupHeaderMode = "collapse-short-search" | "always-multi-group";

export type ResolvedModelSelection = {
  value: string;
  matched: ExpandedModelMatch | undefined;
  selectedEntry: ExpandedAvailableModel | undefined;
  legacyMatch: ExpandedAvailableModel | undefined;
  candidates: ExpandedAvailableModel[];
  effectiveEntry: ExpandedAvailableModel | undefined;
  known: boolean;
  visibleEntries: ExpandedAvailableModel[];
};

export type LeadingModelOptionSpec = {
  kind: "empty" | "default";
  key: string;
  id: "";
  searchText: string;
};

export type FlatModelOption =
  | { kind: "empty"; key: string; id: "" }
  | { kind: "default"; key: string; id: "" }
  | { kind: "legacy"; key: string; id: string; entry: ExpandedAvailableModel }
  | { kind: "unknown"; key: string; id: string }
  | { kind: "model"; key: string; id: string; entry: ExpandedAvailableModel };

export type ModelOptionPresentation = {
  isSelected: boolean;
  isNonRoutable: boolean;
  conflictRouteID: string | undefined;
  displaySubID: string;
  showSubID: boolean;
};

export type ModelListboxData = {
  trimmedQuery: string;
  searched: ExpandedAvailableModel[];
  groups: ModelGroup<ExpandedAvailableModel>[];
  showGroupHeaders: boolean;
  orderedModels: ExpandedAvailableModel[];
  flatOptions: FlatModelOption[];
  flatIndexByModelKey: Map<string, number>;
  leadingOptionIndex: number;
  legacyOptionIndex: number;
  unknownOptionIndex: number;
  selectedOptionIndex: number;
};

export type ReasoningLevelLabels = {
  default: string;
  off: string;
  minimal: string;
  low: string;
  medium: string;
  high: string;
  xhigh: string;
  max: string;
};

/**
 * isAutoRoutableChatConnection checks whether a provider connection participates in
 * unqualified Chat auto-routing (enabled, positive weight, LLM kind, tool calling supported).
 */
export function isAutoRoutableChatConnection(entry: ExpandedAvailableModel): boolean {
  return (
    !entry.providerDisabled &&
    entry.providerWeight > 0 &&
    (!entry.info.kind || entry.info.kind === "llm") &&
    Boolean(entry.info.toolCalling)
  );
}

/**
 * selectBareRoutingCandidates orders and filters multi-provider entries matching a bare model ID
 * according to the caller's explicit bare-ID routing strategy.
 */
export function selectBareRoutingCandidates(
  entries: readonly ExpandedAvailableModel[],
  strategy: BareModelRoutingStrategy,
): ExpandedAvailableModel[] {
  if (strategy === "auto-routable-chat") {
    const routable = entries.filter(isAutoRoutableChatConnection);
    if (routable.length > 0) return routable;
  }
  const enabled = entries.filter((entry) => !entry.providerDisabled);
  return enabled.length > 0 ? enabled : [...entries];
}

/**
 * resolveModelSelection resolves a configured model ID against expanded model entries,
 * keeping disabled provider rows visible only when currently selected.
 */
export function resolveModelSelection(
  allExpanded: readonly ExpandedAvailableModel[],
  value: string,
  strategy: BareModelRoutingStrategy,
): ResolvedModelSelection {
  const matched = matchExpandedModel(allExpanded, value);
  const selectedEntry = matched?.kind === "entry" ? matched.entry : undefined;

  let candidates: ExpandedAvailableModel[] = [];
  let legacyMatch: ExpandedAvailableModel | undefined;
  let effectiveEntry: ExpandedAvailableModel | undefined;

  if (matched?.kind === "entry") {
    candidates = [matched.entry];
    effectiveEntry = matched.entry;
  } else if (matched?.kind === "legacy-bare") {
    candidates = selectBareRoutingCandidates(matched.entries, strategy);
    legacyMatch = candidates[0] ?? matched.representative;
    effectiveEntry = legacyMatch;
  }

  const visibleEntries = allExpanded.filter(
    (entry) => !entry.providerDisabled || (selectedEntry !== undefined && selectedEntry.key === entry.key),
  );

  return {
    value,
    matched,
    selectedEntry,
    legacyMatch,
    candidates,
    effectiveEntry,
    known: Boolean(selectedEntry || legacyMatch),
    visibleEntries,
  };
}

/**
 * toExpandedModelSearchItem projects an expanded model entry into a searchable item,
 * always indexing `prefixedName` for multi-provider rows so route-conflicting entries
 * (which fall back to `rawModelID`) remain searchable by `"Provider / Model"`.
 */
export function toExpandedModelSearchItem(entry: ExpandedAvailableModel, index: number): ModelSearchItem {
  const providerNames: string[] = [];
  if (entry.providerName) providerNames.push(entry.providerName);
  if (entry.isMultiProvider && entry.prefixedName) providerNames.push(entry.prefixedName);
  return {
    id: entry.routable ? entry.id : entry.rawModelID,
    name: entry.displayName,
    upstreamModelID: entry.rawModelID,
    providerIDs: entry.providerID ? [entry.providerID] : [],
    providerNames,
    maker: inferModelMaker(entry.rawModelID, entry.displayName),
    contextWindow: entry.info.contextWindow,
    thinking: entry.info.thinking,
    vision: entry.info.inputModalities?.includes("image") ?? false,
    index,
  };
}

/**
 * buildModelListboxData runs unified search, vendor grouping, group-header visibility,
 * and flat keyboard-navigation option construction for model picker listboxes.
 */
export function buildModelListboxData(options: {
  selection: ResolvedModelSelection;
  query: string;
  groupHeaderMode: ModelGroupHeaderMode;
  leadingOption?: LeadingModelOptionSpec;
}): ModelListboxData {
  const { selection, query, groupHeaderMode, leadingOption } = options;
  const trimmedQuery = normalizeModelSearchText(query);
  const searchSelectedID = selection.selectedEntry?.routable ? selection.selectedEntry.id : "";
  const searched = searchModels(selection.visibleEntries, toExpandedModelSearchItem, query, searchSelectedID);
  const groups = groupModels(searched, toExpandedModelSearchItem);
  const showGroupHeaders =
    groupHeaderMode === "always-multi-group"
      ? groups.length > 1
      : groups.length > 1 && (!trimmedQuery || searched.length > 5);
  const orderedModels = showGroupHeaders ? groups.flatMap((g) => g.items) : searched;

  const flatOptions: FlatModelOption[] = [];
  let leadingOptionIndex = -1;
  let legacyOptionIndex = -1;
  let unknownOptionIndex = -1;

  if (
    leadingOption &&
    (!trimmedQuery || normalizeModelSearchText(leadingOption.searchText).includes(trimmedQuery))
  ) {
    leadingOptionIndex = flatOptions.length;
    flatOptions.push({ kind: leadingOption.kind, key: leadingOption.key, id: "" });
  }

  if (
    selection.value &&
    selection.legacyMatch &&
    (!trimmedQuery ||
      normalizeModelSearchText(`${selection.legacyMatch.displayName} ${selection.value}`).includes(trimmedQuery))
  ) {
    legacyOptionIndex = flatOptions.length;
    flatOptions.push({
      kind: "legacy",
      key: `__legacy__:${selection.value}`,
      id: selection.value,
      entry: selection.legacyMatch,
    });
  } else if (
    selection.value &&
    !selection.known &&
    (!trimmedQuery || normalizeModelSearchText(selection.value).includes(trimmedQuery))
  ) {
    unknownOptionIndex = flatOptions.length;
    flatOptions.push({
      kind: "unknown",
      key: `__unknown__:${selection.value}`,
      id: selection.value,
    });
  }

  const flatIndexByModelKey = new Map<string, number>();
  for (const entry of orderedModels) {
    flatIndexByModelKey.set(entry.key, flatOptions.length);
    flatOptions.push({ kind: "model", key: entry.key, id: entry.id, entry });
  }

  const selectedOptionIndex = flatOptions.findIndex((o) => {
    if (o.kind === "model") {
      return Boolean(selection.selectedEntry && o.entry.key === selection.selectedEntry.key);
    }
    return o.id === selection.value;
  });

  return {
    trimmedQuery,
    searched,
    groups,
    showGroupHeaders,
    orderedModels,
    flatOptions,
    flatIndexByModelKey,
    leadingOptionIndex,
    legacyOptionIndex,
    unknownOptionIndex,
    selectedOptionIndex,
  };
}

/**
 * describeModelOption derives selection state, route-conflict metadata, and sub-ID visibility for a model row.
 */
export function describeModelOption(
  entry: ExpandedAvailableModel,
  selection: ResolvedModelSelection,
): ModelOptionPresentation {
  const isSelected = Boolean(selection.selectedEntry && selection.selectedEntry.key === entry.key);
  const isNonRoutable = !entry.routable;
  const conflictRouteID = isNonRoutable ? `${entry.providerID}/${entry.rawModelID}` : undefined;
  const displaySubID = isNonRoutable ? entry.rawModelID : entry.id;
  const showSubID = isNonRoutable || entry.isMultiProvider || entry.displayName !== displaySubID;
  return {
    isSelected,
    isNonRoutable,
    conflictRouteID,
    displaySubID,
    showSubID,
  };
}

/**
 * resolveFlatOptionSelection resolves the target model ID when activating an option.
 * Returns `null` when the target is a non-routable colliding row, and returns the existing `selection.value`
 * when re-selecting an already-matched entry (e.g. shrunk `b/m`) to suppress redundant writes.
 */
export function resolveFlatOptionSelection(
  option: FlatModelOption,
  selection: ResolvedModelSelection,
): string | null {
  if (option.kind === "model") {
    if (!option.entry.routable) return null;
    const alreadySelected = Boolean(selection.selectedEntry && selection.selectedEntry.key === option.entry.key);
    return alreadySelected ? selection.value : option.entry.id;
  }
  return option.id;
}

/**
 * formatReasoningLabel maps a wire reasoning preference to a caller-supplied localized vocabulary.
 */
export function formatReasoningLabel(level: ReasoningPreference, labels: ReasoningLevelLabels): string {
  switch (level) {
    case "off":
      return labels.off;
    case "minimal":
      return labels.minimal;
    case "low":
      return labels.low;
    case "medium":
      return labels.medium;
    case "high":
      return labels.high;
    case "xhigh":
      return labels.xhigh;
    case "max":
      return labels.max;
    default:
      return labels.default;
  }
}
