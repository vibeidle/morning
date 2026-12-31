import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Plus,
  Search,
  SlidersHorizontal,
  Star,
  Trash2,
  XCircle,
  Zap,
} from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState, useSyncExternalStore, type MouseEvent, type ReactNode } from "react";
import { toast } from "sonner";
import { ModelVendorIcon, ProviderVendorIcon } from "@/components/model-vendor-icon";
import { ModelSelect } from "@/components/pickers";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, LoadError, Skeleton, Spinner, StatusDot } from "@/components/ui/display";
import { Checkbox, Field, FormRow, FormSection, Input, Switch } from "@/components/ui/form";
import { Tip } from "@/components/ui/menu";
import { client, errorMessage, unwrap, type ModelProvider, type Schemas } from "@/lib/api";
import {
  businessSettingsQuery,
  expandAvailableModels,
  findCatalogInfo,
  formatTokenCount,
  groupTilePresets,
  hostOfURL,
  inferModelCapabilities,
  matchExpandedModel,
  matchProviderPreset,
  modelCatalogQuery,
  modelKeys,
  modelPresetsQuery,
  modelProvidersQuery,
  modelsQuery,
  type ExpandedAvailableModel,
  type TileGroupKey,
} from "@/lib/models";
import { groupModels, inferModelMaker, searchModels } from "@/lib/model-search";
import {
  buildProviderUpdatePayload,
  createProviderEditDraft,
  hasModelCapabilityOverride,
  reduceProviderEditDraft,
  selectProviderEditSummary,
  type ConnectionValidationErrorCode,
  type ModelBulkAction,
  type ModelCapabilityOverride,
  type ModelViewTab,
  type ProviderEditDraft,
} from "@/lib/provider-draft";
import { cn, formatSpan } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { modelsChinese, modelsEnglish } from "@/locales/models";
import { useLocale } from "@/locales/runtime";

export function useModelsText() {
  return useLocale() === "zh-Hans" ? modelsChinese : modelsEnglish;
}

export type ModelsText = typeof modelsEnglish | typeof modelsChinese;
export type ProviderModel = Schemas["http.ProviderModelConfig"];
export type ModelInfo = Schemas["http.ModelInfoResp"];
export type Preset = Schemas["http.ModelPresetResp"];
type CheckResult = Schemas["http.ModelCheckResp"];

export const INPUT_MODALITY_KEYS = ["text", "image", "file", "audio", "video"] as const;
const AVAILABLE_MODELS_PREVIEW_LIMIT = 8;

const providerWriteQueues = new Map<string, Promise<void>>();
const providerInFlightCounts = new Map<string, number>();
const providerWriteListeners = new Set<() => void>();
let savingProviderSnapshot: ReadonlySet<string> = new Set();

function emitProviderWriteSnapshot() {
  savingProviderSnapshot = new Set(providerInFlightCounts.keys());
  for (const listener of providerWriteListeners) listener();
}

function subscribeProviderWrites(listener: () => void) {
  providerWriteListeners.add(listener);
  return () => {
    providerWriteListeners.delete(listener);
  };
}

function getSavingProviderSnapshot(): ReadonlySet<string> {
  return savingProviderSnapshot;
}

function useSavingProviderIDs(): ReadonlySet<string> {
  return useSyncExternalStore(subscribeProviderWrites, getSavingProviderSnapshot, getSavingProviderSnapshot);
}

function enqueueProviderWrite<T>(providerID: string, task: () => Promise<T>): Promise<T> {
  const prev = providerWriteQueues.get(providerID) ?? Promise.resolve();
  providerInFlightCounts.set(providerID, (providerInFlightCounts.get(providerID) ?? 0) + 1);
  emitProviderWriteSnapshot();

  const run = prev.catch(() => {}).then(task);
  const tail = run.then(
    () => {},
    () => {},
  );
  providerWriteQueues.set(providerID, tail);
  void tail.finally(() => {
    if (providerWriteQueues.get(providerID) === tail) {
      providerWriteQueues.delete(providerID);
    }
    const nextCount = (providerInFlightCounts.get(providerID) ?? 1) - 1;
    if (nextCount <= 0) {
      providerInFlightCounts.delete(providerID);
    } else {
      providerInFlightCounts.set(providerID, nextCount);
    }
    emitProviderWriteSnapshot();
  });
  return run;
}

function sameModalities(
  a: readonly string[] | null | undefined,
  b: readonly string[] | null | undefined,
): boolean {
  if (a == null && b == null) return true;
  if (a == null || b == null || a.length !== b.length) return false;
  const sa = [...a].sort();
  const sb = [...b].sort();
  return sa.every((v, i) => v === sb[i]);
}

function mergeDirtyModelCapabilityOverride(
  baselineModel: ProviderModel,
  editedModel: ProviderModel,
  latestModel: ProviderModel,
  supportsFast: boolean,
): ModelCapabilityOverride {
  const contextChanged = (editedModel.contextWindow || 0) !== (baselineModel.contextWindow || 0);
  const maxOutputChanged = (editedModel.maxOutputTokens || 0) !== (baselineModel.maxOutputTokens || 0);
  const thinkingChanged = (editedModel.thinking ?? null) !== (baselineModel.thinking ?? null);
  const fastChanged = supportsFast && (editedModel.fast ?? null) !== (baselineModel.fast ?? null);
  const modalitiesChanged = !sameModalities(editedModel.inputModalities, baselineModel.inputModalities);
  return {
    contextWindow: contextChanged ? editedModel.contextWindow || 0 : latestModel.contextWindow || 0,
    maxOutputTokens: maxOutputChanged ? editedModel.maxOutputTokens || 0 : latestModel.maxOutputTokens || 0,
    thinking: thinkingChanged ? (editedModel.thinking ?? null) : (latestModel.thinking ?? null),
    fast: fastChanged ? (editedModel.fast ?? null) : (latestModel.fast ?? null),
    supportsFast,
    inputModalities: modalitiesChanged ? (editedModel.inputModalities ?? null) : (latestModel.inputModalities ?? null),
  };
}

export function invalidateModelQueries(queryClient: ReturnType<typeof useQueryClient>) {
  void queryClient.invalidateQueries({ queryKey: modelKeys.providers() });
  void queryClient.invalidateQueries({ queryKey: modelKeys.all() });
  void queryClient.invalidateQueries({ queryKey: modelKeys.businessSettings() });
}

export function localizedPresetName(presetID: string, preset: Preset | undefined, t: ModelsText): string {
  if (presetID === "magpie") return t.presetMagpie;
  if (presetID === "volcengine") return t.presetVolcengine;
  if (presetID === "dashscope") return t.presetDashscope;
  if (presetID === "bedrock") return t.presetBedrock;
  return preset?.name ?? presetID;
}

export function connectionErrorText(code: ConnectionValidationErrorCode, t: ModelsText): string {
  if (code === "name-required") return t.nameRequired;
  if (code === "api-address-required") return t.apiAddressRequired;
  if (code === "moved-key") return t.movedKeyHint;
  return "";
}

/** CheckButton sends one minimal request; it may incur provider charges. */
export function CheckButton({ modelID, providerID, ariaLabel }: { modelID: string; providerID?: string; ariaLabel?: string }) {
  const t = useModelsText();
  const [result, setResult] = useState<CheckResult>();
  const check = useMutation({
    mutationFn: () => unwrap<CheckResult>(client.POST("/api/v1/model-check", { body: { modelID, providerID } })),
    onSuccess: setResult,
    onError: (e) => toast.error(errorMessage(e)),
  });
  return (
    <span className="inline-flex items-center gap-1 whitespace-nowrap">
      <Tip content={t.testConnectionTooltip}>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          disabled={check.isPending}
          onClick={() => check.mutate()}
          aria-label={ariaLabel ?? t.testConnectionTooltip}
          className="text-muted-foreground hover:text-foreground"
        >
          {check.isPending ? <Spinner className="size-3.5" /> : <Zap className="size-3.5" />}
        </Button>
      </Tip>
      {result &&
        (result.success ? (
          <span className="inline-flex items-center gap-1 text-xs text-success tabular" title={`${result.durationMilliseconds} ms`}>
            <CheckCircle2 className="size-3.5 shrink-0" />
            {result.durationMilliseconds < 1000 ? `${result.durationMilliseconds} ms` : formatSpan(result.durationMilliseconds)}
          </span>
        ) : (
          <Tip content={result.error || t.failed}>
            <span
              tabIndex={0}
              role="status"
              aria-label={result.error || t.failed}
              className="inline-flex items-center rounded-sm text-destructive outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <XCircle className="size-3.5 shrink-0" />
            </span>
          </Tip>
        ))}
    </span>
  );
}

/** Inline capability override editor expanded directly inside a model row (zero dialogs). */
function InlineModelCapabilityPanel({
  model,
  effective,
  disabled,
  onChange,
  header,
  footer,
}: {
  model: ProviderModel;
  effective: ReturnType<typeof inferModelCapabilities>;
  disabled?: boolean;
  onChange: (override: ModelCapabilityOverride) => void;
  header?: ReactNode;
  footer?: ReactNode;
}) {
  const t = useModelsText();
  const thinkingID = useId();
  const fastID = useId();

  const modalityNames: Record<(typeof INPUT_MODALITY_KEYS)[number], string> = {
    text: t.text,
    image: t.image,
    file: t.file,
    audio: t.audio,
    video: t.video,
  };

  const currentContext = model.contextWindow ? String(model.contextWindow) : "";
  const currentMaxOutput = model.maxOutputTokens ? String(model.maxOutputTokens) : "";
  const currentThinking = model.thinking ?? null;
  const currentFast = model.fast ?? null;
  const currentModalities = model.inputModalities ?? null;

  const activeThinking = currentThinking ?? effective.inferredThinking;
  const activeFast = currentFast ?? effective.inferredFast;
  const activeModalities = currentModalities ?? effective.inferredModalities;

  const emit = (patch: Partial<ModelCapabilityOverride>) => {
    onChange({
      contextWindow: patch.contextWindow !== undefined ? patch.contextWindow : currentContext,
      maxOutputTokens: patch.maxOutputTokens !== undefined ? patch.maxOutputTokens : currentMaxOutput,
      thinking: patch.thinking !== undefined ? patch.thinking : currentThinking,
      fast: patch.fast !== undefined ? patch.fast : currentFast,
      supportsFast: effective.supportsFast,
      inputModalities: patch.inputModalities !== undefined ? patch.inputModalities : currentModalities,
    });
  };

  const toggleModality = (mod: string, checked: boolean) => {
    const base = currentModalities ? [...currentModalities] : [...effective.inferredModalities];
    const next = checked ? [...new Set([...base, mod])] : base.filter((m) => m !== mod);
    emit({ inputModalities: next });
  };

  return (
    <div
      data-model-capability-panel={model.modelID}
      className="grid gap-4 border-t border-border-subtle bg-muted/25 px-4 py-3.5"
    >
      {header}
      <div className="grid gap-1.5">
        <FormRow cols={2}>
          <Field
            label={
              <span className="inline-flex items-center gap-2">
                <span>{t.contextWindow}</span>
                {Boolean(model.contextWindow) && (
                  <button
                    type="button"
                    disabled={disabled}
                    className="text-xs font-normal text-muted-foreground hover:text-foreground hover:underline"
                    onClick={() => emit({ contextWindow: "" })}
                  >
                    {t.resetAuto}
                  </button>
                )}
              </span>
            }
          >
            {(p) => (
              <Input
                {...p}
                type="number"
                min={0}
                disabled={disabled}
                value={currentContext}
                placeholder={String(effective.inferredContext)}
                onChange={(e) => emit({ contextWindow: e.target.value })}
              />
            )}
          </Field>
          <Field
            label={
              <span className="inline-flex items-center gap-2">
                <span>{t.maxOutput}</span>
                {Boolean(model.maxOutputTokens) && (
                  <button
                    type="button"
                    disabled={disabled}
                    className="text-xs font-normal text-muted-foreground hover:text-foreground hover:underline"
                    onClick={() => emit({ maxOutputTokens: "" })}
                  >
                    {t.resetAuto}
                  </button>
                )}
              </span>
            }
          >
            {(p) => (
              <Input
                {...p}
                type="number"
                min={0}
                disabled={disabled}
                value={currentMaxOutput}
                placeholder={effective.inferredMaxOutput ? String(effective.inferredMaxOutput) : t.autoInferred}
                onChange={(e) => emit({ maxOutputTokens: e.target.value })}
              />
            )}
          </Field>
        </FormRow>
        <p className="text-xs text-muted-foreground">{t.capabilityTokenHint}</p>
      </div>

      <div className="flex items-center justify-between gap-3 border-t border-border-subtle pt-3">
        <div className="grid min-w-0 gap-0.5">
          <label htmlFor={thinkingID} className="text-sm font-medium text-foreground">
            {t.reasoningCapability}
          </label>
          <span className="text-xs text-muted-foreground">{t.reasoningCapabilityHint}</span>
        </div>
        <div className="flex shrink-0 items-center gap-2.5">
          {currentThinking !== null && (
            <button
              type="button"
              disabled={disabled}
              className="text-xs text-muted-foreground hover:text-foreground hover:underline"
              onClick={() => emit({ thinking: null })}
            >
              {t.resetAuto}
            </button>
          )}
          <Switch
            id={thinkingID}
            checked={activeThinking}
            disabled={disabled}
            onCheckedChange={(v) => emit({ thinking: v })}
          />
        </div>
      </div>

      {effective.supportsFast && (
        <div className="flex items-center justify-between gap-3 border-t border-border-subtle pt-3">
          <div className="grid min-w-0 gap-0.5">
            <label htmlFor={fastID} className="text-sm font-medium text-foreground">
              {t.fastCapability}
            </label>
            <span className="text-xs text-muted-foreground">{t.fastCapabilityHint}</span>
          </div>
          <div className="flex shrink-0 items-center gap-2.5">
            {currentFast !== null && (
              <button
                type="button"
                disabled={disabled}
                className="text-xs text-muted-foreground hover:text-foreground hover:underline"
                onClick={() => emit({ fast: null })}
              >
                {t.resetAuto}
              </button>
            )}
            <Switch
              id={fastID}
              checked={activeFast}
              disabled={disabled}
              onCheckedChange={(v) => emit({ fast: v })}
            />
          </div>
        </div>
      )}

      <fieldset className="grid gap-2 border-t border-border-subtle pt-3">
        <div className="flex items-center justify-between gap-2">
          <legend className="text-sm font-medium text-foreground">{t.inputModalities}</legend>
          {currentModalities !== null && (
            <button
              type="button"
              disabled={disabled}
              className="text-xs text-muted-foreground hover:text-foreground hover:underline"
              onClick={() => emit({ inputModalities: null })}
            >
              {t.resetAuto}
            </button>
          )}
        </div>
        <div className="flex flex-wrap gap-4">
          {INPUT_MODALITY_KEYS.map((mod) => (
            <label key={mod} className="flex items-center gap-2 text-sm text-foreground">
              <Checkbox
                checked={activeModalities.includes(mod)}
                disabled={disabled}
                onCheckedChange={(v) => toggleModality(mod, !!v)}
              />
              {modalityNames[mod]}
            </label>
          ))}
        </div>
      </fieldset>
      {footer}
    </div>
  );
}

export type SelectorModelRow = {
  model: ProviderModel;
  enabled: boolean;
  discoveredInfo?: ModelInfo;
  availableInfo?: ModelInfo;
  removedUpstream?: boolean;
  canTest?: boolean;
};

/**
 * Shared model-selection list + search + All/Enabled/Disabled view filter tabs + filtered Select all/Clear/Invert toolbar
 * + inline expandable capability override panel used by Add Provider Step 2 and Edit Provider full pages.
 */
export function ProviderModelSelector({
  items,
  protocol,
  providerID,
  providerName,
  catalogByID,
  defaultModelID,
  search,
  onSearchChange,
  viewTab,
  onViewTabChange,
  disabled,
  mode,
  onToggle,
  onBulk,
  expandedModelID,
  autoScrollModelID,
  onToggleExpandModel,
  onApplyOverride,
  toolbarActions,
  belowToolbar,
  emptyMessage,
  toolbarClassName,
  listContainerClassName,
}: {
  items: readonly SelectorModelRow[];
  protocol: string;
  providerID?: string;
  providerName?: string;
  catalogByID: ReadonlyMap<string, ModelInfo>;
  defaultModelID?: string;
  search: string;
  onSearchChange: (q: string) => void;
  viewTab: ModelViewTab;
  onViewTabChange: (tab: ModelViewTab) => void;
  disabled?: boolean;
  mode: "import" | "edit";
  onToggle: (modelID: string, nextEnabled: boolean) => void;
  onBulk: (action: ModelBulkAction, targetIDs: string[]) => void;
  expandedModelID?: string | null;
  autoScrollModelID?: string;
  onToggleExpandModel?: (modelID: string) => void;
  onApplyOverride?: (modelID: string, override: ModelCapabilityOverride) => void;
  toolbarActions?: ReactNode;
  belowToolbar?: ReactNode;
  emptyMessage: string;
  toolbarClassName?: string;
  listContainerClassName?: string;
}) {
  const t = useModelsText();
  const rowRefs = useRef<Map<string, HTMLLIElement>>(new Map());
  const autoScrolledRef = useRef<string | undefined>(undefined);
  const totalCount = items.length;
  const enabledCount = useMemo(() => items.reduce((acc, item) => acc + (item.enabled ? 1 : 0), 0), [items]);
  const disabledCount = totalCount - enabledCount;

  const prepared = useMemo(
    () =>
      items.map((item) => {
        const cat = findCatalogInfo(catalogByID, item.model.modelID, item.model.upstreamModelID);
        const eff = inferModelCapabilities(item.model, cat, item.discoveredInfo, protocol, item.availableInfo);
        const maker = inferModelMaker(item.model.modelID, eff.name);
        return { ...item, eff, maker };
      }),
    [items, catalogByID, protocol],
  );

  const tabFiltered = useMemo(() => {
    if (viewTab === "enabled") return prepared.filter((r) => r.enabled);
    if (viewTab === "disabled") return prepared.filter((r) => !r.enabled);
    return prepared;
  }, [prepared, viewTab]);

  const filteredRows = useMemo(() => {
    return searchModels(
      tabFiltered,
      (row, index) => ({
        id: row.model.modelID,
        name: row.eff.name,
        upstreamModelID: row.model.upstreamModelID,
        providerIDs: providerID ? [providerID] : undefined,
        providerNames: providerName ? [providerName] : undefined,
        maker: row.maker,
        contextWindow: row.eff.contextWindow,
        thinking: row.eff.thinking,
        vision: row.eff.inputModalities.includes("image"),
        index,
      }),
      search,
    );
  }, [tabFiltered, providerID, providerName, search]);

  const groups = useMemo(
    () =>
      groupModels(
        filteredRows,
        (row, index) => ({
          id: row.model.modelID,
          name: row.eff.name,
          maker: row.maker,
          index,
        }),
        { otherLabel: t.otherVendor },
      ),
    [filteredRows, t.otherVendor],
  );

  const hasFilter = search.trim().length > 0 || viewTab !== "all";
  const matchedCount = filteredRows.length;
  const selectedInFilter = useMemo(() => filteredRows.reduce((acc, r) => acc + (r.enabled ? 1 : 0), 0), [filteredRows]);
  const showGroupHeaders = groups.length > 1;

  useEffect(() => {
    if (!autoScrollModelID || autoScrolledRef.current === autoScrollModelID) return;
    const el = rowRefs.current.get(autoScrollModelID);
    if (!el) return;
    autoScrolledRef.current = autoScrollModelID;
    el.scrollIntoView?.({ block: "center", behavior: "smooth" });
  }, [autoScrollModelID, filteredRows]);

  const triggerBulk = (action: ModelBulkAction) => {
    if (disabled || matchedCount === 0) return;
    const targetIDs = filteredRows.map((r) => r.model.modelID);
    onBulk(action, targetIDs);
  };

  const summaryText =
    mode === "import"
      ? hasFilter
        ? formatMessage(t.filteredSelectedModelsCount, {
            matched: matchedCount,
            selectedInFilter,
            totalSelected: enabledCount,
          })
        : formatMessage(t.selectedModelsCount, { selected: enabledCount, total: totalCount })
      : hasFilter
        ? formatMessage(t.filteredEnabledModelsCount, {
            matched: matchedCount,
            enabledInFilter: selectedInFilter,
          })
        : formatMessage(t.enabledModelsCount, { enabled: enabledCount, total: totalCount });

  const renderRow = (row: (typeof filteredRows)[number]) => {
    const { model, enabled, removedUpstream, canTest, eff } = row;
    const isDefault =
      enabled &&
      !!defaultModelID &&
      (defaultModelID === model.modelID || (!!providerID && defaultModelID === `${providerID}/${model.modelID}`));
    const hasVision = eff.inputModalities.includes("image");
    const ctxLabel = formatTokenCount(eff.contextWindow);
    const hasAlias = !!model.upstreamModelID && model.upstreamModelID !== model.modelID;
    const subtitle = hasAlias ? `${model.modelID} → ${model.upstreamModelID}` : eff.name !== model.modelID ? model.modelID : "";
    const checkboxLabel = mode === "import" ? model.modelID : formatMessage(t.toggleModel, { id: model.modelID });
    const adjusted = hasModelCapabilityOverride(model);
    const isExpanded = mode === "edit" && enabled && expandedModelID === model.modelID && Boolean(onApplyOverride);

    return (
      <li
        key={model.modelID}
        ref={(el) => {
          if (el) rowRefs.current.set(model.modelID, el);
          else rowRefs.current.delete(model.modelID);
        }}
        data-model-row={model.modelID}
        data-expanded={isExpanded ? "true" : undefined}
        className={cn("grid", isExpanded && "bg-muted/15 ring-1 ring-inset ring-primary/20")}
      >
        <div className="flex min-h-[52px] items-center justify-between gap-2 px-3.5 py-2.5 transition-colors hover:bg-muted/30">
          <label className="flex min-w-0 flex-1 cursor-pointer items-center gap-2.5">
            <Checkbox
              checked={enabled}
              disabled={disabled}
              aria-label={checkboxLabel}
              onCheckedChange={(v) => onToggle(model.modelID, !!v)}
            />
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="inline-flex min-w-0 max-w-full items-center gap-1.5">
                  <ModelVendorIcon modelID={model.modelID} modelName={eff.name} size={15} className="shrink-0 text-muted-foreground" />
                  <span className={cn("truncate text-sm font-medium", enabled ? "text-foreground" : "text-muted-foreground")}>
                    {eff.name}
                  </span>
                </span>
                {isDefault && (
                  <Badge tone="primary" className="font-normal">
                    {t.defaultBadge}
                  </Badge>
                )}
                {adjusted && (
                  <Badge tone="primary" className="font-normal">
                    {t.capabilityAdjusted}
                  </Badge>
                )}
                {removedUpstream && (
                  <Badge tone="warning" className="font-normal">
                    {t.removedUpstream}
                  </Badge>
                )}
                {ctxLabel && (
                  <Badge tone="outline" className="font-normal tabular">
                    {ctxLabel}
                  </Badge>
                )}
                {eff.thinking && (
                  <Badge tone="outline" className="font-normal">
                    {t.reasoning}
                  </Badge>
                )}
                {hasVision && (
                  <Badge tone="outline" className="font-normal">
                    {t.vision}
                  </Badge>
                )}
                {!eff.toolCalling && protocol !== "systemone" && (
                  <Badge tone="warning" className="font-normal">
                    {t.noToolCalling}
                  </Badge>
                )}
              </div>
              {subtitle && (
                <div className="mt-0.5 truncate font-mono text-xs text-muted-foreground">{subtitle}</div>
              )}
            </div>
          </label>

          {mode === "edit" && enabled && (
            <div className="flex shrink-0 items-center gap-1">
              {canTest && providerID && (
                <CheckButton
                  modelID={model.modelID}
                  providerID={providerID}
                  ariaLabel={formatMessage(t.testModel, { id: model.modelID })}
                />
              )}
              {onToggleExpandModel && onApplyOverride && (
                <Button
                  type="button"
                  variant={isExpanded ? "secondary" : "ghost"}
                  size="sm"
                  disabled={disabled}
                  aria-expanded={isExpanded}
                  aria-label={formatMessage(t.configureModelCapabilitiesFor, { id: model.modelID })}
                  onClick={() => onToggleExpandModel(model.modelID)}
                  className="gap-1 text-xs text-muted-foreground hover:text-foreground"
                >
                  <SlidersHorizontal aria-hidden className="size-3.5" />
                  <span>{t.capabilitiesButton}</span>
                  {isExpanded ? <ChevronDown aria-hidden className="size-3.5" /> : <ChevronRight aria-hidden className="size-3.5" />}
                </Button>
              )}
            </div>
          )}
        </div>

        {isExpanded && onApplyOverride && (
          <InlineModelCapabilityPanel
            model={model}
            effective={eff}
            disabled={disabled}
            onChange={(override) => onApplyOverride(model.modelID, override)}
          />
        )}
      </li>
    );
  };

  return (
    <div className="grid min-w-0 gap-3">
      <div data-model-selector-toolbar="" className={cn("grid gap-2.5", toolbarClassName)}>
        {(totalCount > 0 || toolbarActions) && (
          <div className="flex flex-wrap items-center gap-2">
            {totalCount > 0 && (
              <div role="search" className="relative min-w-44 flex-1">
                <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  type="search"
                  value={search}
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  autoComplete="off"
                  onChange={(e) => onSearchChange(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      return;
                    }
                    if (e.key !== "Escape" || !search) return;
                    e.stopPropagation();
                    onSearchChange("");
                  }}
                  placeholder={t.searchModels}
                  aria-label={t.searchModels}
                  className="pl-8"
                  disabled={disabled}
                />
              </div>
            )}
            {totalCount > 0 && (
              <div className="inline-flex shrink-0 rounded-control bg-muted p-0.5">
                {([
                  ["all", t.filterAll, totalCount],
                  ["enabled", t.filterEnabled, enabledCount],
                  ["disabled", t.filterDisabled, disabledCount],
                ] as const).map(([key, label, count]) => {
                  const active = viewTab === key;
                  return (
                    <button
                      key={key}
                      type="button"
                      aria-pressed={active}
                      disabled={disabled}
                      onClick={() => onViewTabChange(key)}
                      className={cn(
                        "inline-flex items-center gap-1 rounded-sm px-2 py-1 text-xs font-medium whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        active ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
                      )}
                    >
                      <span>{label}</span>
                      <span className="text-[11px] opacity-75 tabular">{count}</span>
                    </button>
                  );
                })}
              </div>
            )}
            {toolbarActions && <div className="flex shrink-0 items-center gap-1.5">{toolbarActions}</div>}
          </div>
        )}

        {belowToolbar}

        {totalCount > 0 && (
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs text-muted-foreground tabular">{summaryText}</span>
            <div className="flex items-center gap-1">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={disabled || matchedCount === 0}
                onClick={() => triggerBulk("select-all")}
              >
                {t.selectAll}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={disabled || matchedCount === 0}
                onClick={() => triggerBulk("clear")}
              >
                {t.clearSelection}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={disabled || matchedCount === 0}
                onClick={() => triggerBulk("invert")}
              >
                {t.invertSelection}
              </Button>
            </div>
          </div>
        )}
      </div>

      <div className={cn("overflow-hidden rounded-card border border-border-subtle bg-card", listContainerClassName)}>
        {totalCount === 0 ? (
          <p className="px-4 py-8 text-center text-sm text-muted-foreground">{emptyMessage}</p>
        ) : matchedCount === 0 ? (
          <div className="flex flex-col items-center gap-2 px-4 py-8 text-center">
            <p className="text-sm text-muted-foreground">{t.noMatchingModels}</p>
            {hasFilter && (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => {
                  onSearchChange("");
                  onViewTabChange("all");
                }}
              >
                {t.clearFilters}
              </Button>
            )}
          </div>
        ) : showGroupHeaders ? (
          <div className="divide-y divide-border-subtle">
            {groups.map((group) => (
              <div key={group.key}>
                <div className="bg-muted/30 px-3.5 py-1.5 text-xs font-medium text-muted-foreground">{group.label}</div>
                <ul className="divide-y divide-border-subtle">{group.items.map(renderRow)}</ul>
              </div>
            ))}
          </div>
        ) : (
          <ul className="divide-y divide-border-subtle">{filteredRows.map(renderRow)}</ul>
        )}
      </div>
    </div>
  );
}

/**
 * Step 1 Provider Preset Picker: pure search (with aliases, no paste magic) + Custom Provider CTA
 * + Local group first + Cloud Vendors group second (no Relays group, no New API card).
 * Compact ~40px (h-10) tiles showing only Logo + Name + subtle green dot when already added.
 */
export function ProviderPresetPicker({
  presets,
  existingPresetIDs,
  heading,
  onSelectPreset,
  onSelectCustom,
}: {
  presets: Preset[];
  existingPresetIDs: ReadonlySet<string>;
  heading?: string;
  onSelectPreset: (presetID: string) => void;
  onSelectCustom: () => void;
}) {
  const t = useModelsText();
  const [search, setSearch] = useState("");
  const tileGroups = useMemo(() => groupTilePresets(presets), [presets]);

  const groupMeta: Record<TileGroupKey, { title: string; description: string }> = {
    local: { title: t.presetGroupLocal, description: t.presetGroupLocalDesc },
    vendors: { title: t.presetGroupVendors, description: t.presetGroupVendorsDesc },
  };

  const filteredGroups = useMemo(() => {
    if (!search.trim()) return tileGroups;
    return tileGroups
      .map((g) => ({
        ...g,
        items: g.items.filter((p) => matchProviderPreset(p, search, localizedPresetName(p.id, p, t))),
      }))
      .filter((g) => g.items.length > 0);
  }, [tileGroups, search, t]);

  return (
    <div data-section="add-provider" className="grid gap-6">
      {heading && <h2 className="text-base font-semibold text-foreground">{heading}</h2>}

      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div role="search" className="relative min-w-48 flex-1">
          <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            type="search"
            value={search}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            onChange={(e) => setSearch(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                return;
              }
              if (e.key !== "Escape" || !search) return;
              e.stopPropagation();
              setSearch("");
            }}
            placeholder={t.searchProviders}
            aria-label={t.searchProviders}
            className="pl-8"
          />
        </div>
        <Button type="button" variant="outline" onClick={onSelectCustom}>
          <Plus aria-hidden className="size-3.5" />
          {t.customProvider}
        </Button>
      </div>

      {filteredGroups.length === 0 ? (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-border-subtle bg-card px-4 py-5 text-sm">
          <span className="text-muted-foreground">{t.noMatchingProviders}</span>
          <Button type="button" size="sm" variant="outline" onClick={onSelectCustom}>
            <Plus aria-hidden className="size-3.5" />
            {t.addAsCustomProvider}
          </Button>
        </div>
      ) : (
        <div className="grid gap-6">
          {filteredGroups.map((group) => (
            <FormSection
              key={group.key}
              title={groupMeta[group.key].title}
              description={groupMeta[group.key].description}
              divided={group.key !== filteredGroups[0]?.key}
            >
              <div
                data-preset-group={group.key}
                className="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-4"
              >
                {group.items.map((preset) => {
                  const label = localizedPresetName(preset.id, preset, t);
                  const added = existingPresetIDs.has(preset.id);
                  return (
                    <button
                      key={preset.id}
                      type="button"
                      data-preset-tile={preset.id}
                      aria-label={added ? `${label}，${t.alreadyAdded}` : label}
                      onClick={() => onSelectPreset(preset.id)}
                      className="flex h-10 items-center gap-2.5 rounded-control border border-border-subtle bg-card px-3 text-left transition-colors outline-none hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      <ProviderVendorIcon
                        presetID={preset.id}
                        baseURL={preset.baseURLs[0]}
                        size={18}
                        className="shrink-0 text-muted-foreground"
                      />
                      <span className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">{label}</span>
                      {added && (
                        <span
                          className="size-2 shrink-0 rounded-full bg-success"
                          title={t.alreadyAdded}
                          aria-hidden
                        />
                      )}
                    </button>
                  );
                })}
              </div>
            </FormSection>
          ))}
        </div>
      )}
    </div>
  );
}

/** Section 1: single-slot default model card + 1-click logical test. */
function DefaultModelCard() {
  const t = useModelsText();
  const queryClient = useQueryClient();
  const settings = useQuery(businessSettingsQuery());
  const defaultModelID = settings.data?.defaultModelID ?? "";
  const save = useMutation({
    mutationFn: (nextID: string) => unwrap(client.PUT("/api/v1/settings", { body: { defaultModelID: nextID } })),
    onSuccess: () => {
      toast.success(t.savedDefault);
      void queryClient.invalidateQueries({ queryKey: modelKeys.businessSettings() });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  return (
    <section data-section="default-model" className="border-b pb-5">
      {settings.error ? (
        <LoadError resource="settings" error={settings.error} onRetry={() => settings.refetch()} />
      ) : (
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="min-w-0">
            <h2 className="text-sm font-semibold text-foreground">{t.defaultModel}</h2>
            <p className="mt-0.5 text-xs text-muted-foreground">{t.defaultModelHint}</p>
          </div>
          <div className="flex flex-wrap items-center gap-2 sm:shrink-0">
            <div className="w-72 max-w-full">
              <ModelSelect value={defaultModelID} emptyLabel={t.unspecified} triggerIconSize={15} onChange={(v) => save.mutate(v)} />
            </div>
            {save.isPending && <Spinner className="size-4" />}
            {defaultModelID && <CheckButton key={defaultModelID} modelID={defaultModelID} ariaLabel={formatMessage(t.testModel, { id: defaultModelID })} />}
          </div>
        </div>
      )}
    </section>
  );
}

type ProviderUpdateExecutor = (
  providerID: string,
  fallbackProvider: ModelProvider,
  buildBody: (latest: ModelProvider) => Schemas["http.UpdateModelProviderReq"],
  onSaved?: (updated: ModelProvider) => void,
) => Promise<boolean>;

/** Inline capability override editor mounted directly beneath an Available Models row. */
function AvailableModelInlineEditor({
  provider,
  entry,
  catalogByID,
  providerBusy,
  onSaveOverride,
  onClose,
}: {
  provider: ModelProvider;
  entry: ExpandedAvailableModel;
  catalogByID: ReadonlyMap<string, ModelInfo>;
  providerBusy: boolean;
  onSaveOverride: (baselineModel: ProviderModel, editedModel: ProviderModel, supportsFast: boolean) => Promise<boolean>;
  onClose: () => void;
}) {
  const t = useModelsText();
  const [draft, setDraft] = useState<ProviderEditDraft>(() => createProviderEditDraft(provider));
  const syncedProviderRef = useRef(provider);

  const targetEntry = useMemo(
    () => draft.entries.find((item) => item.model.modelID === entry.rawModelID),
    [draft.entries, entry.rawModelID],
  );
  const targetModel = targetEntry?.model;
  const baselineModel = targetEntry?.baselineModel ?? targetModel;
  const summary = useMemo(() => selectProviderEditSummary(draft, { provider: draft.provider }), [draft]);
  const isDirty = summary.modelsDirty;
  const fromEnv = provider.source === "env";
  const readOnly = fromEnv;

  useEffect(() => {
    if (syncedProviderRef.current === provider || isDirty) return;
    syncedProviderRef.current = provider;
    setDraft(createProviderEditDraft(provider));
  }, [provider, isDirty]);

  const effective = useMemo(() => {
    if (!targetModel) return undefined;
    const cat = findCatalogInfo(catalogByID, targetModel.modelID, targetModel.upstreamModelID);
    return inferModelCapabilities(targetModel, cat, undefined, provider.protocol, entry.info);
  }, [targetModel, catalogByID, provider.protocol, entry.info]);

  if (!targetModel || !effective) return null;

  const hasOverride = hasModelCapabilityOverride(targetModel);

  const handleApplyOverride = (override: ModelCapabilityOverride) => {
    if (readOnly) return;
    setDraft((prev) =>
      reduceProviderEditDraft(prev, {
        type: "apply-override",
        modelID: entry.rawModelID,
        override,
      }),
    );
  };

  const handleResetAll = () => {
    if (readOnly) return;
    handleApplyOverride({
      contextWindow: "",
      maxOutputTokens: "",
      thinking: null,
      fast: null,
      supportsFast: effective.supportsFast,
      inputModalities: null,
    });
  };

  const handleResetDraft = () => {
    if (readOnly) return;
    syncedProviderRef.current = provider;
    setDraft(createProviderEditDraft(provider));
  };

  const handleSave = () => {
    if (readOnly || !isDirty || providerBusy || !baselineModel) return;
    void onSaveOverride(baselineModel, targetModel, effective.supportsFast);
  };

  return (
    <InlineModelCapabilityPanel
      model={targetModel}
      effective={effective}
      disabled={readOnly || providerBusy}
      onChange={handleApplyOverride}
      header={fromEnv ? <p className="text-xs text-muted-foreground">{t.environmentProvider}</p> : undefined}
      footer={
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle pt-3">
          <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground">
            {!readOnly && isDirty && <span>{t.unsavedChanges}</span>}
            {!readOnly && hasOverride && (
              <Button type="button" variant="ghost" size="sm" disabled={providerBusy} onClick={handleResetAll} className="h-7 px-2 text-xs">
                {t.resetAllCapabilities}
              </Button>
            )}
            {!readOnly && isDirty && (
              <Button type="button" variant="ghost" size="sm" disabled={providerBusy} onClick={handleResetDraft} className="h-7 px-2 text-xs">
                {t.resetDraft}
              </Button>
            )}
            <Link
              to="/ai/models/$providerID"
              params={{ providerID: provider.id }}
              search={{}}
              className="text-xs text-muted-foreground transition-colors hover:text-foreground hover:underline"
            >
              {t.openProviderSettings}
            </Link>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Button type="button" variant="outline" size="sm" disabled={providerBusy} onClick={onClose}>
              {t.cancel}
            </Button>
            <Button type="button" size="sm" disabled={readOnly || !isDirty || providerBusy} onClick={handleSave}>
              {providerBusy && <Spinner className="size-3.5" />}
              {t.save}
            </Button>
          </div>
        </div>
      }
    />
  );
}

/** Section 2: expanded Available Models view with multi-provider split and inline capability editing. */
function AvailableModelsSection({
  providers,
  catalogByID,
  defaultModelID,
  savingProviderIDs,
  onSaveProvider,
  onSelectProvider,
}: {
  providers: readonly ModelProvider[];
  catalogByID: ReadonlyMap<string, ModelInfo>;
  defaultModelID: string;
  savingProviderIDs: ReadonlySet<string>;
  onSaveProvider: ProviderUpdateExecutor;
  onSelectProvider: (providerID: string) => void;
}) {
  const t = useModelsText();
  const queryClient = useQueryClient();
  const models = useQuery(modelsQuery());
  const [search, setSearch] = useState("");
  const [showAll, setShowAll] = useState(false);
  const [expandedKey, setExpandedKey] = useState<string | null>(null);

  const providersByID = useMemo(() => new Map(providers.map((p) => [p.id, p])), [providers]);

  const setDefault = useMutation({
    mutationFn: (modelID: string) => unwrap(client.PUT("/api/v1/settings", { body: { defaultModelID: modelID } })),
    onSuccess: () => {
      toast.success(t.savedDefault);
      void queryClient.invalidateQueries({ queryKey: modelKeys.businessSettings() });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const allExpanded = useMemo(() => expandAvailableModels(models.data ?? []), [models.data]);
  const matchedDefault = useMemo(() => matchExpandedModel(allExpanded, defaultModelID), [allExpanded, defaultModelID]);

  const activeEntries = useMemo<ExpandedAvailableModel[]>(() => {
    return allExpanded.filter(
      (entry) =>
        entry.providerID !== "" &&
        (!entry.providerDisabled || (entry.source.providers ?? []).some((c) => !c.disabled)),
    );
  }, [allExpanded]);

  const hasSearch = search.trim().length > 0;
  const searchSelectedID = matchedDefault?.kind === "entry" && matchedDefault.entry.routable ? matchedDefault.entry.id : "";
  const filtered = useMemo(() => {
    return searchModels(
      activeEntries,
      (entry, index) => ({
        id: entry.routable ? entry.id : entry.rawModelID,
        name: entry.displayName,
        upstreamModelID: entry.rawModelID,
        providerIDs: entry.providerID ? [entry.providerID] : [],
        providerNames: entry.providerName ? [entry.providerName] : [],
        maker: inferModelMaker(entry.rawModelID, entry.displayName),
        contextWindow: entry.info.contextWindow,
        thinking: entry.info.thinking,
        vision: entry.info.inputModalities?.includes("image") ?? false,
        index,
      }),
      search,
      searchSelectedID,
    );
  }, [activeEntries, search, searchSelectedID]);

  const truncated = !hasSearch && !showAll && filtered.length > AVAILABLE_MODELS_PREVIEW_LIMIT;
  const visible = truncated ? filtered.slice(0, AVAILABLE_MODELS_PREVIEW_LIMIT) : filtered;

  return (
    <section data-section="available-models" className="grid gap-3 border-b pb-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <h2 className="text-sm font-semibold text-foreground">{t.availableModels}</h2>
          {activeEntries.length > 0 && (
            <span className="text-xs text-muted-foreground tabular">({activeEntries.length})</span>
          )}
        </div>
        {activeEntries.length > 0 && (
          <div role="search" className="relative w-56 max-w-full">
            <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              type="search"
              value={search}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              onChange={(e) => setSearch(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  return;
                }
                if (e.key !== "Escape" || !search) return;
                e.stopPropagation();
                setSearch("");
              }}
              placeholder={t.searchModels}
              aria-label={t.searchModels}
              className="pl-8"
            />
          </div>
        )}
      </div>

      {models.error ? (
        <LoadError resource="models" error={models.error} onRetry={() => models.refetch()} />
      ) : models.isPending ? (
        <div className="grid gap-2">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-10 w-full" />
        </div>
      ) : activeEntries.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t.noAvailableModels}</p>
      ) : visible.length === 0 ? (
        <p className="py-4 text-center text-sm text-muted-foreground">{t.noMatchingModels}</p>
      ) : (
        <>
          <ul className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
            {visible.map((entry) => {
              const info = entry.info;
              const isNonLLM = info.kind === "decision";
              const isInactiveRoute = entry.providerDisabled || entry.providerWeight <= 0;
              const isCollision = !entry.routable;
              const canSetDefault = entry.routable && !isNonLLM && !isInactiveRoute;
              const isDefault = canSetDefault && matchedDefault?.kind === "entry" && matchedDefault.entry.key === entry.key;
              const ctxLabel = formatTokenCount(info.contextWindow);
              const hasVision = info.inputModalities?.includes("image") ?? false;
              const displaySubID = isCollision ? entry.rawModelID : entry.id;
              const showID = isCollision || entry.isMultiProvider || entry.displayName !== displaySubID;
              const actionTargetLabel = entry.routable ? entry.id : `${entry.providerName} / ${entry.rawModelID}`;
              const starTooltip = !canSetDefault
                ? isCollision
                  ? formatMessage(t.cannotSetDefaultCollision, { id: `${entry.providerID}/${entry.rawModelID}` })
                  : isNonLLM
                    ? t.cannotSetDefaultNonLLM
                    : t.cannotSetDefaultInactive
                : isDefault
                  ? t.currentDefaultModel
                  : t.setDefaultModel;
              const starAriaLabel = !canSetDefault
                ? starTooltip
                : isDefault
                  ? t.currentDefaultModel
                  : formatMessage(t.setDefaultModelFor, { id: entry.id });
              const starButton = (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  disabled={!canSetDefault || (!isDefault && setDefault.isPending)}
                  aria-pressed={isDefault}
                  aria-label={starAriaLabel}
                  onClick={() => {
                    if (canSetDefault && !isDefault) setDefault.mutate(entry.id);
                  }}
                  className={isDefault ? "text-foreground" : "text-muted-foreground hover:text-foreground"}
                >
                  <Star className={cn("size-3.5", isDefault && "fill-current")} />
                </Button>
              );

              const provider = entry.providerID ? providersByID.get(entry.providerID) : undefined;
              const targetModel = provider?.models?.find((m) => m.modelID === entry.rawModelID);
              const canInlineEdit = Boolean(provider && targetModel);
              const isExpanded = canInlineEdit && expandedKey === entry.key;
              const adjusted = Boolean(targetModel && hasModelCapabilityOverride(targetModel));

              return (
                <li
                  key={entry.key}
                  data-available-model-row={`${entry.providerID}:${entry.rawModelID}`}
                  data-expanded={isExpanded ? "true" : undefined}
                  className={cn("grid", isExpanded && "bg-muted/15 ring-1 ring-inset ring-primary/20")}
                >
                  <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5 transition-colors hover:bg-muted/30">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="inline-flex min-w-0 max-w-full items-center gap-1.5">
                          <ModelVendorIcon modelID={entry.rawModelID} modelName={entry.displayName} size={15} className="shrink-0 text-muted-foreground" />
                          <span className={cn("truncate text-sm font-medium", entry.providerDisabled ? "text-muted-foreground" : "text-foreground")}>
                            {entry.isMultiProvider ? (
                              <>
                                <button
                                  type="button"
                                  onClick={() => onSelectProvider(entry.providerID)}
                                  className="text-muted-foreground transition-colors hover:text-foreground hover:underline"
                                >
                                  {entry.providerName}
                                </button>
                                <span className="text-muted-foreground"> /</span>{" "}
                                {entry.displayName}
                              </>
                            ) : (
                              entry.displayName
                            )}
                          </span>
                        </span>
                        {entry.providerDisabled && (
                          <Badge tone="outline" className="font-normal text-muted-foreground">
                            {t.disabled}
                          </Badge>
                        )}
                        {adjusted && (
                          <Badge tone="primary" className="font-normal">
                            {t.capabilityAdjusted}
                          </Badge>
                        )}
                        {ctxLabel && (
                          <Badge tone="outline" className="font-normal tabular">
                            {ctxLabel}
                          </Badge>
                        )}
                        {info.thinking && (
                          <Badge tone="outline" className="font-normal">
                            {t.reasoning}
                          </Badge>
                        )}
                        {hasVision && (
                          <Badge tone="outline" className="font-normal">
                            {t.vision}
                          </Badge>
                        )}
                        {info.toolCalling === false && !isNonLLM && (
                          <Badge tone="warning" className="font-normal">
                            {t.noToolCalling}
                          </Badge>
                        )}
                        {!entry.isMultiProvider && entry.providerID && (
                          <button
                            type="button"
                            onClick={() => onSelectProvider(entry.providerID)}
                            className="inline-flex items-center rounded-md bg-muted/60 px-1.5 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                          >
                            {entry.providerName}
                          </button>
                        )}
                      </div>
                      {showID && (
                        <div className="mt-0.5 truncate font-mono text-xs text-muted-foreground">{displaySubID}</div>
                      )}
                    </div>

                    <div className="flex shrink-0 items-center gap-1">
                      <Tip content={starTooltip}>
                        {!canSetDefault ? (
                          <span
                            tabIndex={0}
                            className="inline-flex rounded-control outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          >
                            {starButton}
                          </span>
                        ) : (
                          starButton
                        )}
                      </Tip>
                      <CheckButton
                        modelID={entry.rawModelID}
                        providerID={entry.providerID}
                        ariaLabel={formatMessage(t.testModel, { id: actionTargetLabel })}
                      />
                      <Tip content={t.configureModelCapabilities}>
                        <Button
                          type="button"
                          variant={isExpanded ? "secondary" : "ghost"}
                          size="icon-sm"
                          disabled={!canInlineEdit}
                          aria-expanded={isExpanded}
                          aria-label={formatMessage(t.configureModelCapabilitiesFor, { id: actionTargetLabel })}
                          onClick={() => setExpandedKey((prev) => (prev === entry.key ? null : entry.key))}
                          className={isExpanded ? "text-foreground" : "text-muted-foreground hover:text-foreground"}
                        >
                          <SlidersHorizontal className="size-3.5" />
                        </Button>
                      </Tip>
                    </div>
                  </div>
                  {isExpanded && provider && (
                    <AvailableModelInlineEditor
                      key={entry.key}
                      provider={provider}
                      entry={entry}
                      catalogByID={catalogByID}
                      providerBusy={savingProviderIDs.has(provider.id)}
                      onSaveOverride={(baselineModel, editedModel, supportsFast) => {
                        const savedKey = entry.key;
                        return onSaveProvider(
                          provider.id,
                          provider,
                          (latest) => {
                            const latestModel =
                              latest.models?.find((m) => m.modelID === entry.rawModelID) ?? baselineModel;
                            const override = mergeDirtyModelCapabilityOverride(
                              baselineModel,
                              editedModel,
                              latestModel,
                              supportsFast,
                            );
                            const mergedDraft = reduceProviderEditDraft(createProviderEditDraft(latest), {
                              type: "apply-override",
                              modelID: entry.rawModelID,
                              override,
                            });
                            return buildProviderUpdatePayload(latest, mergedDraft);
                          },
                          () => setExpandedKey((prev) => (prev === savedKey ? null : prev)),
                        );
                      }}
                      onClose={() => setExpandedKey(null)}
                    />
                  )}
                </li>
              );
            })}
          </ul>

          {!hasSearch && filtered.length > AVAILABLE_MODELS_PREVIEW_LIMIT && (
            <div className="flex justify-center">
              <Button type="button" variant="ghost" size="sm" onClick={() => setShowAll((v) => !v)}>
                {showAll ? t.showFewerModels : formatMessage(t.showAllModels, { count: filtered.length })}
              </Button>
            </div>
          )}
        </>
      )}
    </section>
  );
}

/** Compact single-line provider row inside Section 3; clicking navigates to the full-page editor. */
function ProviderRow({
  provider,
  preset,
  providerBusy,
  onSaveProvider,
  onEdit,
}: {
  provider: ModelProvider;
  preset?: Preset;
  providerBusy: boolean;
  onSaveProvider: ProviderUpdateExecutor;
  onEdit: () => void;
}) {
  const t = useModelsText();
  const queryClient = useQueryClient();
  const [deleteOpen, setDeleteOpen] = useState(false);
  const fromEnv = provider.source === "env";
  const host = hostOfURL(provider.baseURL);

  const toggleEnabled = (enabled: boolean) => {
    void onSaveProvider(provider.id, provider, (latest) => buildProviderUpdatePayload(latest, { disabled: !enabled }));
  };

  const removeProvider = async () => {
    await unwrap(client.DELETE("/api/v1/modelproviders/{id}", { params: { path: { id: provider.id } } }));
    toast.success(t.providerRemoved);
    invalidateModelQueries(queryClient);
  };

  const handleRowClick = (event: MouseEvent<HTMLLIElement>) => {
    const target = event.target as HTMLElement | null;
    if (!target || !event.currentTarget.contains(target)) return;
    if (target.closest("button, a, [role='switch'], [role='menuitem']")) return;
    onEdit();
  };

  return (
    <>
      <li
        data-provider-id={provider.id}
        onClick={handleRowClick}
        className="flex cursor-pointer items-center gap-2 transition-colors hover:bg-muted/30"
      >
        <Link
          to="/ai/models/$providerID"
          params={{ providerID: provider.id }}
          className="flex min-w-0 flex-1 items-center gap-2.5 px-4 py-3 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <ProviderVendorIcon
            presetID={provider.preset && !provider.preset.startsWith("custom-") ? provider.preset : provider.id}
            baseURL={provider.baseURL}
            size={16}
            className="shrink-0 text-muted-foreground"
          />
          <span className="truncate text-sm font-medium text-foreground">{provider.name}</span>
          <Badge tone="outline" className="shrink-0 font-normal">
            {localizedPresetName(provider.preset, preset, t)}
          </Badge>
          {fromEnv && (
            <Badge tone="outline" className="shrink-0 font-normal">
              {t.environment}
            </Badge>
          )}
          <span className="ml-auto flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground tabular">
            {host && <span className="hidden max-w-48 truncate font-mono sm:inline">{host}</span>}
            {host && <span className="hidden sm:inline" aria-hidden="true">·</span>}
            <span>{formatMessage(t.modelCount, { count: (provider.models ?? []).length })}</span>
          </span>
        </Link>

        <div className="flex shrink-0 items-center gap-2.5 pr-3">
          <StatusDot tone={provider.disabled ? "neutral" : "success"} label={provider.disabled ? t.disabled : t.enabled} />
          <Switch
            checked={!provider.disabled}
            aria-label={formatMessage(t.toggleProvider, { name: provider.name })}
            disabled={providerBusy}
            onCheckedChange={toggleEnabled}
          />
          <Button type="button" variant="ghost" size="icon-sm" aria-label={t.delete} onClick={() => setDeleteOpen(true)}>
            <Trash2 className="size-4 text-muted-foreground" />
          </Button>
          <ChevronRight aria-hidden className="size-4 shrink-0 text-muted-foreground" />
        </div>
      </li>

      <ConfirmDialog
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        title={formatMessage(t.deleteTitle, { name: provider.name })}
        description={fromEnv ? t.deleteEnvHint : t.deleteHint}
        confirmLabel={t.delete}
        onConfirm={removeProvider}
      />
    </>
  );
}

export function ModelsPanel() {
  const t = useModelsText();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const providers = useQuery(modelProvidersQuery());
  const presets = useQuery(modelPresetsQuery());
  const settings = useQuery(businessSettingsQuery());
  const catalog = useQuery(modelCatalogQuery());
  const savingProviderIDs = useSavingProviderIDs();

  const items = useMemo(() => providers.data ?? [], [providers.data]);
  const presetList = presets.data ?? [];
  const defaultModelID = settings.data?.defaultModelID ?? "";
  const existingPresetIDs = useMemo(() => new Set(items.map((p) => p.preset)), [items]);
  const catalogByID = useMemo(() => new Map((catalog.data ?? []).map((c) => [c.id, c])), [catalog.data]);

  const runProviderUpdate: ProviderUpdateExecutor = (providerID, fallbackProvider, buildBody, onSaved) =>
    enqueueProviderWrite(providerID, async () => {
      try {
        const cached = queryClient.getQueryData<ModelProvider[]>(modelKeys.providers());
        const latest = cached?.find((item) => item.id === providerID) ?? fallbackProvider;
        const updated = await unwrap<ModelProvider>(
          client.PUT("/api/v1/modelproviders/{id}", {
            params: { path: { id: providerID } },
            body: buildBody(latest),
          }),
        );
        queryClient.setQueryData<ModelProvider[]>(modelKeys.providers(), (prev) =>
          prev ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev,
        );
        invalidateModelQueries(queryClient);
        toast.success(t.providerUpdated);
        onSaved?.(updated);
        return true;
      } catch (e) {
        toast.error(errorMessage(e));
        return false;
      }
    });

  const openProvider = (providerID: string) => {
    void navigate({ to: "/ai/models/$providerID", params: { providerID }, search: {} });
  };

  if (providers.error) {
    return (
      <div className="grid gap-6">
        <LoadError resource="providers" error={providers.error} onRetry={() => providers.refetch()} />
      </div>
    );
  }

  if (providers.isPending) {
    return (
      <div className="grid gap-6">
        <div className="grid gap-3 border-b pb-5">
          <Skeleton className="h-5 w-32" />
          <Skeleton className="h-10 w-full" />
        </div>
        <div className="grid gap-3">
          <Skeleton className="h-5 w-40" />
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
        </div>
      </div>
    );
  }

  if (items.length === 0) {
    return (
      <div className="grid gap-6">
        <ProviderPresetPicker
          presets={presetList}
          existingPresetIDs={existingPresetIDs}
          heading={t.addFirstProvider}
          onSelectPreset={(presetID) =>
            void navigate({ to: "/ai/models/new/$preset", params: { preset: presetID }, search: {} })
          }
          onSelectCustom={() =>
            void navigate({ to: "/ai/models/new/$preset", params: { preset: "custom" }, search: {} })
          }
        />
      </div>
    );
  }

  return (
    <div className="grid gap-6">
      <DefaultModelCard />

      <AvailableModelsSection
        providers={items}
        catalogByID={catalogByID}
        defaultModelID={defaultModelID}
        savingProviderIDs={savingProviderIDs}
        onSaveProvider={runProviderUpdate}
        onSelectProvider={openProvider}
      />

      <section data-section="providers" className="grid gap-3 pb-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <h2 className="text-sm font-semibold text-foreground">{t.providers}</h2>
            <span className="text-xs text-muted-foreground tabular">({items.length})</span>
          </div>
          <Button size="sm" variant="outline" asChild>
            <Link to="/ai/models/new">
              <Plus aria-hidden className="size-3.5" />
              {t.addProvider}
            </Link>
          </Button>
        </div>

        <ul className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
          {items.map((p) => (
            <ProviderRow
              key={p.id}
              provider={p}
              preset={presetList.find((item) => item.id === p.preset)}
              providerBusy={savingProviderIDs.has(p.id)}
              onSaveProvider={runProviderUpdate}
              onEdit={() => openProvider(p.id)}
            />
          ))}
        </ul>
      </section>
    </div>
  );
}
