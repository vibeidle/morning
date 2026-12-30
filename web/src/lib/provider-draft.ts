import type { ModelProvider, Schemas } from "./api";
import { hasExecutableLLMCandidate, isValidModelID } from "./models";

export type ProviderModel = Schemas["http.ProviderModelConfig"];
export type ModelInfo = Schemas["http.ModelInfoResp"];
export type DiscoveredModel = Schemas["http.DiscoveredModelResp"];
export type ModelDiscoveryResponse = Pick<Schemas["http.ModelDiscoveryResp"], "items" | "removed">;
export type ModelViewTab = "all" | "enabled" | "disabled";
export type ModelBulkAction = "select-all" | "clear" | "invert";
export type ConnectView = { kind: "preset"; presetID: string } | { kind: "custom" };

/** Maximum discovered model count that auto-selects all entries on first import. */
export const IMPORT_AUTO_SELECT_LIMIT = 8;

const EMPTY_CATALOG: ReadonlyMap<string, ModelInfo> = new Map();

export type ImportDraftInput = {
  source: ConnectView;
  presetID: string;
  protocol: string;
  name: string;
  baseURL: string;
  apiKey: string;
  discoveredItems: DiscoveredModel[];
};

export type ImportDraft = ImportDraftInput & {
  selectedIDs: Set<string>;
  search: string;
  viewTab: ModelViewTab;
};

export type ImportDraftAction =
  | { type: "reconcile"; next: ImportDraftInput }
  | { type: "toggle"; modelID: string; enabled: boolean }
  | { type: "bulk"; action: ModelBulkAction; targetIDs: readonly string[] }
  | { type: "set-search"; search: string }
  | { type: "set-view-tab"; viewTab: ModelViewTab };

export type DraftConnection = {
  name: string;
  baseURL: string;
  apiKey: string;
  clearKey: boolean;
};

export type DraftModelEntry = {
  model: ProviderModel;
  baselineModel?: ProviderModel;
  enabled: boolean;
  discoveredInfo?: ModelInfo;
  origin: "saved" | "discovered" | "manual";
  removedUpstream?: boolean;
};

export type ManualModelError = {
  kind: "invalid" | "duplicate";
  id: string;
};

export type ModelCapabilityOverride = {
  contextWindow: number | string;
  maxOutputTokens: number | string;
  thinking: boolean | null;
  fast?: boolean | null;
  supportsFast: boolean;
  inputModalities: readonly string[] | null;
};

export type ProviderEditDraft = {
  provider: ModelProvider;
  baseline: {
    connection: DraftConnection;
    disabled: boolean;
    models: ProviderModel[];
  };
  connection: DraftConnection;
  disabled: boolean;
  entries: DraftModelEntry[];
  manualError: ManualModelError | null;
};

export type ProviderEditAction =
  | { type: "update-connection"; patch: Partial<DraftConnection> }
  | { type: "set-disabled"; disabled: boolean }
  | { type: "toggle-model"; modelID: string; enabled: boolean }
  | { type: "bulk-models"; action: ModelBulkAction; targetIDs: readonly string[] }
  | { type: "apply-override"; modelID: string; override: ModelCapabilityOverride }
  | { type: "add-manual-model"; modelID: string; upstreamModelID?: string }
  | { type: "apply-discovery"; response: ModelDiscoveryResponse }
  | { type: "reset" };

export type ConnectionTabErrorCode = "api-address-required" | "moved-key" | null;
export type ConnectionValidationErrorCode = "name-required" | "api-address-required" | "moved-key" | null;

export type ProviderEditSummaryContext = {
  provider: ModelProvider;
  providers: readonly ModelProvider[];
  catalogByID: ReadonlyMap<string, ModelInfo>;
  defaultModelID: string;
};

export type ProviderEditSummary = {
  fromEnv: boolean;
  enabledCount: number;
  totalCount: number;
  baselineIDSet: ReadonlySet<string>;
  enabledModelsOrdered: ProviderModel[];
  connDirty: boolean;
  modelsDirty: boolean;
  isDirty: boolean;
  addedCount: number;
  removedCount: number;
  moved: boolean;
  nameEmpty: boolean;
  connectionTabError: ConnectionTabErrorCode;
  connectionError: ConnectionValidationErrorCode;
  canSave: boolean;
  willClearDefault: boolean;
};

export type ProviderUpdateOverrides = {
  name?: string;
  baseURL?: string;
  apiKey?: string;
  disabled?: boolean;
  models?: ProviderModel[];
};

function parseNonNegativeInt(raw: number | string): number {
  const num = Number(raw);
  return Number.isFinite(num) && num > 0 ? Math.floor(num) : 0;
}

function normalizeModelForCompare(m: ProviderModel) {
  return {
    modelID: m.modelID,
    name: m.name ?? "",
    upstreamModelID: m.upstreamModelID ?? "",
    kind: m.kind ?? "",
    contextWindow: m.contextWindow || 0,
    maxOutputTokens: m.maxOutputTokens || 0,
    thinking: m.thinking ?? null,
    fast: m.fast ?? null,
    reasoningLevels: m.reasoningLevels && m.reasoningLevels.length > 0 ? [...m.reasoningLevels] : null,
    toolCalling: m.toolCalling ?? null,
    streaming: m.streaming ?? null,
    schemaMode: m.schemaMode ?? "",
    reasoning: m.reasoning ?? "",
    inputModalities: m.inputModalities ? [...m.inputModalities].sort() : null,
    parameters: m.parameters ?? [],
    customTools: m.customTools ?? [],
  };
}

function orderEnabledModels(draft: ProviderEditDraft): ProviderModel[] {
  const baseOrder = new Map(draft.baseline.models.map((m, i) => [m.modelID, i]));
  return draft.entries
    .filter((entry) => entry.enabled)
    .map((entry) => entry.model)
    .sort((a, b) => {
      const ia = baseOrder.get(a.modelID);
      const ib = baseOrder.get(b.modelID);
      if (ia !== undefined && ib !== undefined) return ia - ib;
      if (ia !== undefined) return -1;
      if (ib !== undefined) return 1;
      return 0;
    });
}

function isProviderEditDraft(source: ProviderEditDraft | ProviderUpdateOverrides): source is ProviderEditDraft {
  return "baseline" in source && "connection" in source && "entries" in source;
}

/** Create an Add-Provider Step 2 import draft with automatic selection when 1 <= count <= 8. */
export function createImportDraft(input: ImportDraftInput): ImportDraft {
  const initialSelected =
    input.discoveredItems.length >= 1 && input.discoveredItems.length <= IMPORT_AUTO_SELECT_LIMIT
      ? new Set(input.discoveredItems.map((d) => d.model.modelID))
      : new Set<string>();
  return {
    ...input,
    selectedIDs: initialSelected,
    search: "",
    viewTab: "all",
  };
}

/** Pure state transition for the Add-Provider Step 2 import draft. */
export function reduceImportDraft(draft: ImportDraft, action: ImportDraftAction): ImportDraft;
export function reduceImportDraft(
  draft: ImportDraft | null,
  action: { type: "reconcile"; next: ImportDraftInput },
): ImportDraft;
export function reduceImportDraft(draft: ImportDraft | null, action: ImportDraftAction): ImportDraft | null;
export function reduceImportDraft(draft: ImportDraft | null, action: ImportDraftAction): ImportDraft | null {
  if (action.type === "reconcile") {
    const { next } = action;
    const sameDiscovery =
      draft !== null &&
      draft.presetID === next.presetID &&
      draft.baseURL === next.baseURL &&
      draft.discoveredItems.length === next.discoveredItems.length &&
      draft.discoveredItems.every((item, i) => item.model.modelID === next.discoveredItems[i].model.modelID);
    if (sameDiscovery) {
      return {
        ...next,
        selectedIDs: new Set(draft.selectedIDs),
        search: draft.search,
        viewTab: draft.viewTab,
      };
    }
    return createImportDraft(next);
  }

  if (!draft) return null;

  switch (action.type) {
    case "toggle": {
      const next = new Set(draft.selectedIDs);
      if (action.enabled) next.add(action.modelID);
      else next.delete(action.modelID);
      return { ...draft, selectedIDs: next };
    }
    case "bulk": {
      const next = new Set(draft.selectedIDs);
      for (const id of action.targetIDs) {
        if (action.action === "select-all") next.add(id);
        else if (action.action === "clear") next.delete(id);
        else if (next.has(id)) next.delete(id);
        else next.add(id);
      }
      return { ...draft, selectedIDs: next };
    }
    case "set-search":
      return { ...draft, search: action.search };
    case "set-view-tab":
      return { ...draft, viewTab: action.viewTab };
  }
}

/** Compile selected models in discovered order for POST /api/v1/modelproviders (0 models allowed). */
export function buildCreateProviderModels(draft: ImportDraft): ProviderModel[] {
  return draft.discoveredItems
    .filter((item) => draft.selectedIDs.has(item.model.modelID))
    .map((item) => structuredClone(item.model));
}

/**
 * Apply the exposed capability overrides onto a ProviderModel while preserving all hidden fields
 * (schemaMode, reasoning, reasoningLevels, parameters, toolCalling, streaming, customTools, etc.) verbatim.
 */
export function applyModelCapabilityOverride(
  model: ProviderModel,
  override: ModelCapabilityOverride,
): ProviderModel {
  return {
    ...structuredClone(model),
    contextWindow: parseNonNegativeInt(override.contextWindow),
    maxOutputTokens: parseNonNegativeInt(override.maxOutputTokens),
    thinking: override.thinking,
    ...(override.supportsFast ? { fast: override.fast ?? null } : {}),
    inputModalities: override.inputModalities ? [...override.inputModalities] : null,
  };
}

/** Returns true if the model has any explicit user capability override set. */
export function hasModelCapabilityOverride(model: ProviderModel): boolean {
  return (
    Boolean(model.contextWindow) ||
    Boolean(model.maxOutputTokens) ||
    model.thinking != null ||
    model.fast != null ||
    model.inputModalities != null
  );
}

/** Create a unified Edit-Provider local draft snapshot from a persisted ModelProvider. */
export function createProviderEditDraft(provider: ModelProvider): ProviderEditDraft {
  const baselineConnection: DraftConnection = {
    name: provider.name ?? "",
    baseURL: provider.baseURL ?? "",
    apiKey: "",
    clearKey: false,
  };
  const baselineDisabled = Boolean(provider.disabled);
  const baselineModels = structuredClone(provider.models ?? []);
  return {
    provider: structuredClone(provider),
    baseline: {
      connection: baselineConnection,
      disabled: baselineDisabled,
      models: baselineModels,
    },
    connection: { ...baselineConnection },
    disabled: baselineDisabled,
    entries: baselineModels.map((model) => ({
      model: structuredClone(model),
      baselineModel: structuredClone(model),
      enabled: true,
      origin: "saved",
    })),
    manualError: null,
  };
}

/** Pure state transition for the unified Edit-Provider draft. */
export function reduceProviderEditDraft(draft: ProviderEditDraft, action: ProviderEditAction): ProviderEditDraft {
  switch (action.type) {
    case "update-connection": {
      const nextConnection: DraftConnection = {
        ...draft.connection,
        ...action.patch,
      };
      if (action.patch.clearKey === true) {
        nextConnection.apiKey = "";
      }
      return { ...draft, connection: nextConnection };
    }

    case "set-disabled":
      return { ...draft, disabled: action.disabled };

    case "toggle-model":
      return {
        ...draft,
        entries: draft.entries.map((entry) =>
          entry.model.modelID === action.modelID ? { ...entry, enabled: action.enabled } : entry,
        ),
      };

    case "bulk-models": {
      const targets = new Set(action.targetIDs);
      return {
        ...draft,
        entries: draft.entries.map((entry) => {
          if (!targets.has(entry.model.modelID)) return entry;
          const nextEnabled =
            action.action === "select-all" ? true : action.action === "clear" ? false : !entry.enabled;
          return { ...entry, enabled: nextEnabled };
        }),
      };
    }

    case "apply-override":
      return {
        ...draft,
        entries: draft.entries.map((entry) =>
          entry.model.modelID === action.modelID
            ? { ...entry, model: applyModelCapabilityOverride(entry.model, action.override) }
            : entry,
        ),
      };

    case "add-manual-model": {
      const id = action.modelID.trim();
      const upstream = (action.upstreamModelID ?? "").trim();
      if (!isValidModelID(id)) {
        return { ...draft, manualError: { kind: "invalid", id } };
      }
      if (draft.entries.some((entry) => entry.model.modelID === id)) {
        return { ...draft, manualError: { kind: "duplicate", id } };
      }
      const nextModel: ProviderModel = {
        modelID: id,
        ...(upstream && upstream !== id ? { upstreamModelID: upstream } : {}),
        ...(draft.provider.protocol === "systemone" ? { kind: "decision" as const } : {}),
      };
      return {
        ...draft,
        entries: [{ model: nextModel, enabled: true, origin: "manual" }, ...draft.entries],
        manualError: null,
      };
    }

    case "apply-discovery": {
      const items = action.response.items ?? [];
      const byUpstream = new Map(items.map((d) => [d.upstreamModelID, d]));
      const byModelID = new Map(items.map((d) => [d.model.modelID, d]));
      const removedIDs = new Set((action.response.removed ?? []).map((m) => m.modelID));

      const updated = draft.entries.map((entry) => {
        const upstreamKey = entry.model.upstreamModelID || entry.model.modelID;
        const match = byUpstream.get(upstreamKey) ?? byModelID.get(entry.model.modelID);
        let nextModel = entry.model;
        if ((entry.origin === "saved" || entry.origin === "manual") && match) {
          const backfillFast = entry.model.fast == null && match.model.fast != null;
          const backfillReasoningLevels =
            entry.model.reasoningLevels == null &&
            match.model.reasoningLevels != null &&
            match.model.reasoningLevels.length > 0;
          if (backfillFast || backfillReasoningLevels) {
            nextModel = {
              ...entry.model,
              ...(backfillFast ? { fast: match.model.fast } : {}),
              ...(backfillReasoningLevels ? { reasoningLevels: [...match.model.reasoningLevels!] } : {}),
            };
          }
        }
        return {
          ...entry,
          model: nextModel,
          ...(entry.origin === "discovered" && match ? { baselineModel: structuredClone(match.model) } : {}),
          discoveredInfo: match?.info ?? entry.discoveredInfo,
          removedUpstream: removedIDs.has(entry.model.modelID),
        };
      });

      const existingIDs = new Set(updated.map((entry) => entry.model.modelID));
      const existingUpstreams = new Set(updated.map((entry) => entry.model.upstreamModelID || entry.model.modelID));
      for (const item of items) {
        if (existingIDs.has(item.model.modelID) || existingUpstreams.has(item.upstreamModelID)) continue;
        existingIDs.add(item.model.modelID);
        updated.push({
          model: structuredClone(item.model),
          baselineModel: structuredClone(item.model),
          enabled: false,
          discoveredInfo: item.info,
          origin: "discovered",
          removedUpstream: false,
        });
      }

      return { ...draft, entries: updated };
    }

    case "reset": {
      const prevByID = new Map(draft.entries.map((entry) => [entry.model.modelID, entry]));
      const restoredSaved: DraftModelEntry[] = draft.baseline.models.map((model) => {
        const prevEntry = prevByID.get(model.modelID);
        return {
          model: structuredClone(model),
          baselineModel: structuredClone(model),
          enabled: true,
          discoveredInfo: prevEntry?.discoveredInfo,
          origin: "saved",
          removedUpstream: prevEntry?.removedUpstream,
        };
      });
      const savedIDs = new Set(restoredSaved.map((entry) => entry.model.modelID));
      const keptDiscovered: DraftModelEntry[] = draft.entries
        .filter((entry) => entry.origin === "discovered" && !savedIDs.has(entry.model.modelID))
        .map((entry) => ({
          ...entry,
          model: structuredClone(entry.baselineModel ?? entry.model),
          enabled: false,
        }));
      return {
        ...draft,
        connection: { ...draft.baseline.connection },
        disabled: draft.baseline.disabled,
        entries: [...restoredSaved, ...keptDiscovered],
        manualError: null,
      };
    }
  }
}

/** Derive ordered enabled models, dirty flags, diff counts, connection/moved validation, and default-clear warning in one pass. */
export function selectProviderEditSummary(
  draft: ProviderEditDraft,
  context?: Partial<ProviderEditSummaryContext>,
): ProviderEditSummary {
  const liveProvider = context?.provider ?? draft.provider;
  const fromEnv = liveProvider.source === "env";
  const baselineIDSet = new Set(draft.baseline.models.map((m) => m.modelID));
  const enabledModelsOrdered = orderEnabledModels(draft);

  const connDirty =
    draft.connection.name.trim() !== draft.baseline.connection.name.trim() ||
    draft.disabled !== draft.baseline.disabled ||
    (!fromEnv &&
      (draft.connection.baseURL.trim() !== draft.baseline.connection.baseURL.trim() ||
        draft.connection.apiKey.trim() !== "" ||
        draft.connection.clearKey));

  const baseNormalized = draft.baseline.models
    .map(normalizeModelForCompare)
    .sort((a, b) => a.modelID.localeCompare(b.modelID));
  const draftNormalized = enabledModelsOrdered
    .map(normalizeModelForCompare)
    .sort((a, b) => a.modelID.localeCompare(b.modelID));
  const modelsDirty = JSON.stringify(draftNormalized) !== JSON.stringify(baseNormalized);
  const isDirty = connDirty || modelsDirty;

  const nowIDs = new Set(enabledModelsOrdered.map((m) => m.modelID));
  const addedCount = enabledModelsOrdered.filter((m) => !baselineIDSet.has(m.modelID)).length;
  const removedCount = draft.baseline.models.filter((m) => !nowIDs.has(m.modelID)).length;

  const moved =
    !!liveProvider.apiKey &&
    !fromEnv &&
    !draft.connection.clearKey &&
    !draft.connection.apiKey.trim() &&
    draft.connection.baseURL.trim() !== draft.baseline.connection.baseURL;

  const nameEmpty = !draft.connection.name.trim();
  const connectionTabError: ConnectionTabErrorCode =
    !fromEnv && !draft.connection.baseURL.trim() ? "api-address-required" : moved ? "moved-key" : null;
  const connectionError: ConnectionValidationErrorCode = nameEmpty ? "name-required" : connectionTabError;

  const defaultModelID = context?.defaultModelID ?? "";
  let willClearDefault = false;
  if (defaultModelID) {
    const providers = context?.providers ?? [liveProvider];
    const catalogByID = context?.catalogByID ?? EMPTY_CATALOG;
    const effectiveDisabled = draft.disabled !== draft.baseline.disabled ? draft.disabled : Boolean(liveProvider.disabled);
    const replaceProviderModels = (models: ProviderModel[], disabled: boolean) => {
      const updated = { ...liveProvider, disabled, models };
      const exists = providers.some((p) => p.id === liveProvider.id);
      return exists ? providers.map((p) => (p.id === liveProvider.id ? updated : p)) : [...providers, updated];
    };
    const beforeProviders = replaceProviderModels(draft.baseline.models, Boolean(liveProvider.disabled));
    const afterProviders = replaceProviderModels(enabledModelsOrdered, effectiveDisabled);
    willClearDefault =
      hasExecutableLLMCandidate(beforeProviders, defaultModelID, catalogByID) &&
      !hasExecutableLLMCandidate(afterProviders, defaultModelID, catalogByID);
  }

  return {
    fromEnv,
    enabledCount: enabledModelsOrdered.length,
    totalCount: draft.entries.length,
    baselineIDSet,
    enabledModelsOrdered,
    connDirty,
    modelsDirty,
    isDirty,
    addedCount,
    removedCount,
    moved,
    nameEmpty,
    connectionTabError,
    connectionError,
    canSave: isDirty && connectionError === null,
    willClearDefault,
  };
}

/** Compile the POST /api/v1/model-discovery request body for refreshing a saved provider draft. */
export function buildDiscoveryRefreshPayload(
  draft: ProviderEditDraft,
  provider: ModelProvider = draft.provider,
): Schemas["http.ModelDiscoveryReq"] {
  const fromEnv = provider.source === "env";
  const trimmedURL = draft.connection.baseURL.trim();
  const trimmedKey = draft.connection.apiKey.trim();
  const urlChanged = !fromEnv && trimmedURL !== draft.baseline.connection.baseURL;
  const keyOverride = fromEnv
    ? undefined
    : draft.connection.clearKey
      ? ""
      : trimmedKey
        ? trimmedKey
        : undefined;
  return {
    providerID: provider.id,
    models: orderEnabledModels(draft),
    ...(urlChanged && trimmedURL ? { baseURL: trimmedURL } : {}),
    ...(keyOverride !== undefined ? { apiKey: keyOverride } : {}),
  };
}

/**
 * Compile a PUT /api/v1/modelproviders/{id} payload from either a ProviderEditDraft or partial overrides,
 * preserving untouched hidden provider fields and strictly omitting preset/baseURL/apiKey for env providers.
 */
export function buildProviderUpdatePayload(
  provider: ModelProvider,
  source: ProviderEditDraft | ProviderUpdateOverrides,
): Schemas["http.UpdateModelProviderReq"] {
  const overrides: ProviderUpdateOverrides = isProviderEditDraft(source)
    ? {
        name: source.connection.name.trim(),
        baseURL: source.connection.baseURL.trim(),
        apiKey: source.connection.clearKey
          ? ""
          : source.connection.apiKey.trim()
            ? source.connection.apiKey.trim()
            : undefined,
        disabled: source.disabled,
        models: orderEnabledModels(source),
      }
    : source;

  const fromEnv = provider.source === "env";
  const body: Schemas["http.UpdateModelProviderReq"] = {
    name: overrides.name ?? provider.name,
    disabled: overrides.disabled ?? provider.disabled,
    weight: provider.weight,
    compat: provider.compat,
    headers: provider.headers,
    models: overrides.models ?? provider.models,
  };
  if (!fromEnv) {
    body.preset = provider.preset;
    body.baseURL = overrides.baseURL ?? provider.baseURL;
    if (overrides.apiKey !== undefined) {
      body.apiKey = overrides.apiKey;
    }
  }
  return body;
}
