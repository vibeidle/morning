import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowLeft,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Plus,
  RefreshCw,
  Search,
  SlidersHorizontal,
  Star,
  Trash2,
  XCircle,
  Zap,
} from "lucide-react";
import { useMemo, useState, type ClipboardEvent, type FormEvent, type MouseEvent, type ReactNode } from "react";
import { toast } from "sonner";
import { ModelVendorIcon, ProviderVendorIcon } from "@/components/model-vendor-icon";
import { ModelSelect } from "@/components/pickers";
import { Button } from "@/components/ui/button";
import { ConfirmDialog, Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Badge, LoadError, Skeleton, Spinner, StatusDot } from "@/components/ui/display";
import { Checkbox, Field, Input, NativeSelect, Switch } from "@/components/ui/form";
import { Tip } from "@/components/ui/menu";
import { client, errorMessage, unwrap, type AvailableModel, type ModelProvider, type Schemas } from "@/lib/api";
import {
  businessSettingsQuery,
  customProtocolPresets,
  discoverModels,
  expandAvailableModels,
  findCatalogInfo,
  formatTokenCount,
  groupTilePresets,
  hostOfURL,
  inferModelCapabilities,
  matchExpandedModel,
  modelCatalogQuery,
  modelKeys,
  modelPresetsQuery,
  modelProvidersQuery,
  modelsQuery,
  parseSmartPaste,
  uniqueProviderID,
  type ExpandedAvailableModel,
  type TileGroupKey,
} from "@/lib/models";
import { groupModels, inferModelMaker, searchModels } from "@/lib/model-search";
import {
  applyModelCapabilityOverride,
  buildCreateProviderModels,
  buildDiscoveryRefreshPayload,
  buildProviderUpdatePayload,
  createProviderEditDraft,
  reduceImportDraft,
  reduceProviderEditDraft,
  selectProviderEditSummary,
  type ConnectView,
  type ConnectionValidationErrorCode,
  type ImportDraft,
  type ImportDraftInput,
  type ModelBulkAction,
  type ModelCapabilityOverride,
  type ModelViewTab,
  type ProviderEditDraft,
} from "@/lib/provider-draft";
import { cn, formatSpan } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { modelsChinese, modelsEnglish } from "@/locales/models";
import { useLocale } from "@/locales/runtime";

function useText() {
  return useLocale() === "zh-Hans" ? modelsChinese : modelsEnglish;
}

type ModelsText = typeof modelsEnglish | typeof modelsChinese;
type ProviderModel = Schemas["http.ProviderModelConfig"];
type ModelInfo = Schemas["http.ModelInfoResp"];
type Preset = Schemas["http.ModelPresetResp"];
type CheckResult = Schemas["http.ModelCheckResp"];

const INPUT_MODALITY_KEYS = ["text", "image", "file", "audio", "video"] as const;
const AVAILABLE_MODELS_PREVIEW_LIMIT = 8;

function invalidateModelQueries(queryClient: ReturnType<typeof useQueryClient>) {
  void queryClient.invalidateQueries({ queryKey: modelKeys.providers() });
  void queryClient.invalidateQueries({ queryKey: modelKeys.all() });
  void queryClient.invalidateQueries({ queryKey: modelKeys.businessSettings() });
}

function localizedPresetName(presetID: string, preset: Preset | undefined, t: ModelsText): string {
  if (presetID === "volcengine") return t.presetVolcengine;
  if (presetID === "dashscope") return t.presetDashscope;
  if (presetID === "bedrock") return t.presetBedrock;
  return preset?.name ?? presetID;
}

function connectionErrorText(code: ConnectionValidationErrorCode, t: ModelsText): string {
  if (code === "name-required") return t.nameRequired;
  if (code === "api-address-required") return t.apiAddressRequired;
  if (code === "moved-key") return t.movedKeyHint;
  return "";
}

/** CheckButton sends one minimal request; it may incur provider charges. */
function CheckButton({ modelID, providerID, ariaLabel }: { modelID: string; providerID?: string; ariaLabel?: string }) {
  const t = useText();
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

/** Section 1: single-slot default model card + 1-click logical test. */
function DefaultModelCard() {
  const t = useText();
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

/** Section 2: expanded Available Models view with multi-provider split and per-provider inline actions. */
function AvailableModelsSection({
  defaultModelID,
  onSelectProvider,
  onConfigureModel,
}: {
  defaultModelID: string;
  onSelectProvider: (providerID: string) => void;
  onConfigureModel: (providerID: string, rawModelID: string, availableInfo: ModelInfo) => void;
}) {
  const t = useText();
  const queryClient = useQueryClient();
  const models = useQuery(modelsQuery());
  const [search, setSearch] = useState("");
  const [showAll, setShowAll] = useState(false);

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
          <div className="relative w-56 max-w-full">
            <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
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
          <ul className="divide-y divide-border-subtle">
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

              return (
                <li key={entry.key} className="flex flex-wrap items-center justify-between gap-3 px-2 py-2.5 transition-colors hover:bg-muted/40">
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
                          className="inline-flex items-center rounded-md bg-muted/60 px-1.5 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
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
                        variant="ghost"
                        size="icon-sm"
                        aria-label={formatMessage(t.configureModelCapabilitiesFor, { id: actionTargetLabel })}
                        onClick={() => onConfigureModel(entry.providerID, entry.rawModelID, info)}
                        className="text-muted-foreground hover:text-foreground"
                      >
                        <SlidersHorizontal className="size-3.5" />
                      </Button>
                    </Tip>
                  </div>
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

/**
 * Single-model capability override form: exposes ONLY capability override fields
 * (contextWindow, maxOutputTokens, thinking, fast on Fast-capable protocols, inputModalities).
 * All untouched hidden fields (schemaMode, reasoning, reasoningLevels, parameters, toolCalling, streaming, customTools) are preserved verbatim.
 */
function ModelOverrideForm({
  model,
  effective,
  pending,
  submitLabel,
  onCancel,
  onSave,
}: {
  model: ProviderModel;
  effective: ReturnType<typeof inferModelCapabilities>;
  pending: boolean;
  submitLabel?: string;
  onCancel: () => void;
  onSave: (override: ModelCapabilityOverride) => void;
}) {
  const t = useText();
  const [contextWindow, setContextWindow] = useState(model.contextWindow ? String(model.contextWindow) : "");
  const [maxOutputTokens, setMaxOutputTokens] = useState(model.maxOutputTokens ? String(model.maxOutputTokens) : "");
  const [thinkingOverride, setThinkingOverride] = useState<boolean | null>(model.thinking ?? null);
  const [fastOverride, setFastOverride] = useState<boolean | null>(model.fast ?? null);
  const [modalitiesOverride, setModalitiesOverride] = useState<string[] | null>(model.inputModalities ? [...model.inputModalities] : null);

  const modalityNames: Record<(typeof INPUT_MODALITY_KEYS)[number], string> = {
    text: t.text,
    image: t.image,
    file: t.file,
    audio: t.audio,
    video: t.video,
  };

  const activeModalities = modalitiesOverride ?? effective.inferredModalities;
  const activeThinking = thinkingOverride ?? effective.inferredThinking;
  const activeFast = fastOverride ?? effective.inferredFast;

  const toggleModality = (mod: string, checked: boolean) => {
    const base = modalitiesOverride ?? [...effective.inferredModalities];
    const next = checked ? [...new Set([...base, mod])] : base.filter((m) => m !== mod);
    setModalitiesOverride(next);
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    onSave({
      contextWindow,
      maxOutputTokens,
      thinking: thinkingOverride,
      fast: fastOverride,
      supportsFast: effective.supportsFast,
      inputModalities: modalitiesOverride,
    });
  };

  return (
    <form className="grid gap-4" onSubmit={submit}>
      <div className="grid items-start gap-3 sm:grid-cols-2">
        <Field label={t.contextWindow}>
          {(p) => (
            <Input
              {...p}
              type="number"
              min={0}
              value={contextWindow}
              placeholder={String(effective.inferredContext)}
              onChange={(e) => setContextWindow(e.target.value)}
            />
          )}
        </Field>
        <Field label={t.maxOutput}>
          {(p) => (
            <Input
              {...p}
              type="number"
              min={0}
              value={maxOutputTokens}
              placeholder={effective.inferredMaxOutput ? String(effective.inferredMaxOutput) : t.autoInferred}
              onChange={(e) => setMaxOutputTokens(e.target.value)}
            />
          )}
        </Field>
      </div>

      <div className="flex items-center justify-between gap-3 border-t pt-3">
        <label htmlFor="override-thinking" className="text-sm font-medium text-foreground">
          {t.reasoningCapability}
        </label>
        <div className="flex items-center gap-2">
          {thinkingOverride !== null && (
            <button
              type="button"
              className="text-xs text-muted-foreground hover:text-foreground hover:underline"
              onClick={() => setThinkingOverride(null)}
            >
              {t.resetAuto}
            </button>
          )}
          <Switch
            id="override-thinking"
            checked={activeThinking}
            onCheckedChange={(v) => setThinkingOverride(v)}
          />
        </div>
      </div>

      {effective.supportsFast && (
        <div className="flex items-center justify-between gap-3 border-t pt-3">
          <label htmlFor="override-fast" className="text-sm font-medium text-foreground">
            {t.fastCapability}
          </label>
          <div className="flex items-center gap-2">
            {fastOverride !== null && (
              <button
                type="button"
                className="text-xs text-muted-foreground hover:text-foreground hover:underline"
                onClick={() => setFastOverride(null)}
              >
                {t.resetAuto}
              </button>
            )}
            <Switch
              id="override-fast"
              checked={activeFast}
              onCheckedChange={(v) => setFastOverride(v)}
            />
          </div>
        </div>
      )}

      <fieldset className="grid gap-2 border-t pt-3">
        <div className="flex items-center justify-between">
          <legend className="text-sm font-medium text-foreground">{t.inputModalities}</legend>
          {modalitiesOverride !== null && (
            <button
              type="button"
              className="text-xs text-muted-foreground hover:text-foreground hover:underline"
              onClick={() => setModalitiesOverride(null)}
            >
              {t.resetAuto}
            </button>
          )}
        </div>
        <div className="flex flex-wrap gap-4">
          {INPUT_MODALITY_KEYS.map((mod) => (
            <label key={mod} className="flex items-center gap-2 text-sm">
              <Checkbox checked={activeModalities.includes(mod)} onCheckedChange={(v) => toggleModality(mod, !!v)} />
              {modalityNames[mod]}
            </label>
          ))}
        </div>
      </fieldset>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onCancel}>
          {t.cancel}
        </Button>
        <Button type="submit" disabled={pending}>
          {pending && <Spinner className="size-4" />}
          {submitLabel ?? t.save}
        </Button>
      </DialogFooter>
    </form>
  );
}

/**
 * Single-model Advanced Overrides dialog: exposes ONLY capability override fields
 * (contextWindow, maxOutputTokens, thinking, fast on Fast-capable protocols, inputModalities) for one specific provider.
 */
function ModelOverrideDialog({
  model,
  catalogItem,
  discoveredInfo,
  availableInfo,
  protocol,
  providerID,
  providerName,
  submitLabel,
  open,
  pending,
  onOpenChange,
  onSave,
}: {
  model: ProviderModel;
  catalogItem?: ModelInfo;
  discoveredInfo?: ModelInfo;
  availableInfo?: ModelInfo;
  protocol: string;
  providerID: string;
  providerName?: string;
  submitLabel?: string;
  open: boolean;
  pending: boolean;
  onOpenChange: (open: boolean) => void;
  onSave: (override: ModelCapabilityOverride) => void;
}) {
  const t = useText();
  const effective = inferModelCapabilities(model, catalogItem, discoveredInfo, protocol, availableInfo);
  const titleID = effective.name !== model.modelID ? `${effective.name} (${model.modelID})` : model.modelID;

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader
          title={formatMessage(t.overrideTitle, { id: titleID })}
          description={providerName ? formatMessage(t.overrideProviderSubtext, { name: providerName }) : undefined}
        />
        <ModelOverrideForm
          key={`${providerID}:${model.modelID}`}
          model={model}
          effective={effective}
          pending={pending}
          submitLabel={submitLabel}
          onCancel={() => onOpenChange(false)}
          onSave={onSave}
        />
      </DialogContent>
    </Dialog>
  );
}

type SelectorModelRow = {
  model: ProviderModel;
  enabled: boolean;
  discoveredInfo?: ModelInfo;
  availableInfo?: ModelInfo;
  removedUpstream?: boolean;
  canTest?: boolean;
};

/**
 * Shared model-selection list + search + All/Enabled/Disabled view filter tabs + filtered Select all/Clear/Invert toolbar
 * used by both Add Provider Step 2 and Edit Provider. Keeps fixed stable vendor order so rows never jump on toggle.
 */
function ProviderModelSelector({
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
  onConfigureModel,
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
  onConfigureModel?: (model: ProviderModel, discoveredInfo?: ModelInfo) => void;
  toolbarActions?: ReactNode;
  belowToolbar?: ReactNode;
  emptyMessage: string;
  toolbarClassName?: string;
  listContainerClassName?: string;
}) {
  const t = useText();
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
    const { model, enabled, discoveredInfo, removedUpstream, canTest, eff } = row;
    const isDefault =
      enabled &&
      !!defaultModelID &&
      (defaultModelID === model.modelID || (!!providerID && defaultModelID === `${providerID}/${model.modelID}`));
    const hasVision = eff.inputModalities.includes("image");
    const ctxLabel = formatTokenCount(eff.contextWindow);
    const hasAlias = !!model.upstreamModelID && model.upstreamModelID !== model.modelID;
    const subtitle = hasAlias ? `${model.modelID} → ${model.upstreamModelID}` : eff.name !== model.modelID ? model.modelID : "";
    const checkboxLabel = mode === "import" ? model.modelID : formatMessage(t.toggleModel, { id: model.modelID });

    return (
      <li key={model.modelID} className="flex items-center justify-between gap-2 px-2 py-2 transition-colors hover:bg-muted/40">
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
            {onConfigureModel && (
              <Tip content={t.configureModelCapabilities}>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  disabled={disabled}
                  aria-label={formatMessage(t.configureModelCapabilitiesFor, { id: model.modelID })}
                  onClick={() => onConfigureModel(model, discoveredInfo)}
                  className="text-muted-foreground hover:text-foreground"
                >
                  <SlidersHorizontal className="size-3.5" />
                </Button>
              </Tip>
            )}
          </div>
        )}
      </li>
    );
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <div data-model-selector-toolbar="" className={cn("grid shrink-0 gap-2.5", toolbarClassName)}>
        {(totalCount > 0 || toolbarActions) && (
          <div className="flex flex-wrap items-center gap-2">
            {totalCount > 0 && (
              <div className="relative min-w-44 flex-1">
                <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  value={search}
                  onChange={(e) => onSearchChange(e.target.value)}
                  onKeyDown={(e) => {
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

      <div className={cn("min-h-0 flex-1 overflow-y-auto", listContainerClassName)}>
        {totalCount === 0 ? (
          <p className="py-8 text-center text-sm text-muted-foreground">{emptyMessage}</p>
        ) : matchedCount === 0 ? (
          <div className="flex flex-col items-center gap-2 py-8 text-center">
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
          <div className="grid gap-2 py-1">
            {groups.map((group) => (
              <div key={group.key}>
                <div className="px-2 pt-2 pb-1 text-xs font-medium text-muted-foreground">{group.label}</div>
                <ul className="divide-y divide-border-subtle">{group.items.map(renderRow)}</ul>
              </div>
            ))}
          </div>
        ) : (
          <ul className="divide-y divide-border-subtle py-1">{filteredRows.map(renderRow)}</ul>
        )}
      </div>
    </div>
  );
}

type AddPanelView = { kind: "pick" } | ConnectView | { kind: "select-models" };

/** Magpie-style three-step Add Provider panel: tile grid (pick) -> connect form -> model import confirmation (select-models). */
function AddProviderPanel({
  presets,
  catalogByID,
  existingPresetIDs,
  taken,
  inDialog,
  showEmptyHeading,
  onConnected,
}: {
  presets: Preset[];
  catalogByID: ReadonlyMap<string, ModelInfo>;
  existingPresetIDs: Set<string>;
  taken: string[];
  inDialog?: boolean;
  showEmptyHeading?: boolean;
  onConnected: (provider: ModelProvider, opts?: { openManualAdd?: boolean }) => void;
}) {
  const t = useText();
  const queryClient = useQueryClient();
  const [view, setView] = useState<AddPanelView>({ kind: "pick" });
  const [search, setSearch] = useState("");
  const [regionIndex, setRegionIndex] = useState(0);
  const [baseURL, setBaseURL] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [showCustomURL, setShowCustomURL] = useState(false);
  const [customProtocol, setCustomProtocol] = useState("auto");
  const [showProtocol, setShowProtocol] = useState(false);
  const [importDraft, setImportDraft] = useState<ImportDraft | null>(null);
  const [error, setError] = useState("");

  const tileGroups = useMemo(() => groupTilePresets(presets), [presets]);
  const customProtocols = useMemo(() => customProtocolPresets(presets), [presets]);
  const groupLabels: Record<TileGroupKey, string> = {
    local: t.presetGroupLocal,
    relays: t.presetGroupRelays,
    vendors: t.presetGroupVendors,
  };

  const activePreset = view.kind === "preset" ? presets.find((p) => p.id === view.presetID) : undefined;
  const customPresetObj = view.kind === "custom" && customProtocol !== "auto" ? presets.find((p) => p.id === customProtocol) : undefined;

  const openPreset = (preset: Preset, opts?: { regionIndex?: number; baseURL?: string; apiKey?: string; expandURL?: boolean }) => {
    const idx = opts?.regionIndex ?? 0;
    const defaultURL = preset.baseURLs[idx] ?? preset.baseURLs[0] ?? "";
    const nextURL = opts?.baseURL ?? defaultURL;
    setError("");
    setImportDraft(null);
    setRegionIndex(idx);
    setBaseURL(nextURL);
    setApiKey(opts?.apiKey ?? "");
    setShowCustomURL(!!opts?.expandURL || (!!opts?.baseURL && opts.baseURL !== defaultURL));
    setView({ kind: "preset", presetID: preset.id });
  };

  const openCustom = (opts?: { baseURL?: string; apiKey?: string }) => {
    setError("");
    setImportDraft(null);
    setBaseURL(opts?.baseURL ?? "");
    setApiKey(opts?.apiKey ?? "");
    setCustomProtocol("auto");
    setShowProtocol(false);
    setView({ kind: "custom" });
  };

  const backToPick = () => {
    setError("");
    setImportDraft(null);
    setView({ kind: "pick" });
  };

  const backToForm = () => {
    setError("");
    if (importDraft) {
      setView(importDraft.source);
    } else {
      setView({ kind: "pick" });
    }
  };

  const enterSelectModels = (next: ImportDraftInput) => {
    setImportDraft((prev) => reduceImportDraft(prev, { type: "reconcile", next }));
    setError("");
    setView({ kind: "select-models" });
  };

  const handleSearchPaste = (event: ClipboardEvent<HTMLInputElement>) => {
    const text = event.clipboardData?.getData("text") ?? "";
    if (!text) return;
    const parsed = parseSmartPaste(text, presets);
    if (!parsed) return;
    event.preventDefault();
    if (parsed.kind === "preset") {
      const target = presets.find((p) => p.id === parsed.presetID);
      if (target) {
        const canonical = target.baseURLs[parsed.regionIndex] ?? "";
        openPreset(target, {
          regionIndex: parsed.regionIndex,
          baseURL: parsed.baseURL,
          apiKey: parsed.apiKey,
          expandURL: !!canonical && parsed.baseURL.replace(/\/+$/, "") !== canonical.replace(/\/+$/, ""),
        });
        return;
      }
    }
    openCustom({ baseURL: parsed.baseURL, apiKey: parsed.apiKey });
  };

  const connectLocalMagpie = useMutation({
    mutationFn: async () => {
      const discovered = await discoverModels({ localMagpie: true });
      const presetID = discovered.detectedPreset || "magpie";
      const preset = presets.find((p) => p.id === presetID);
      return {
        source: { kind: "preset", presetID: "magpie" } as ConnectView,
        presetID,
        protocol: preset?.protocol ?? "openai-completions",
        name: localizedPresetName(presetID, preset, t),
        baseURL: discovered.detectedBaseURL || "http://127.0.0.1:3425/v1",
        apiKey: "",
        discoveredItems: discovered.items ?? [],
      };
    },
    onSuccess: (draft) => {
      enterSelectModels(draft);
    },
    onError: (e) => setError(errorMessage(e)),
  });

  const connectForm = useMutation({
    mutationFn: async () => {
      const trimmedURL = baseURL.trim();
      const trimmedKey = apiKey.trim();
      const selectedPresetID = view.kind === "preset" ? view.presetID : customProtocol;
      const targetPreset = view.kind === "preset" ? activePreset : customPresetObj;
      const source: ConnectView = view.kind === "preset" ? { kind: "preset", presetID: view.presetID } : { kind: "custom" };

      if (targetPreset && !targetPreset.canListModels) {
        const created = await unwrap<ModelProvider>(
          client.POST("/api/v1/modelproviders", {
            body: {
              id: uniqueProviderID(targetPreset.id, taken),
              name: localizedPresetName(targetPreset.id, targetPreset, t),
              preset: targetPreset.id,
              baseURL: trimmedURL,
              ...(trimmedKey ? { apiKey: trimmedKey } : {}),
              models: [],
            },
          }),
        );
        return { kind: "created" as const, created, openManualAdd: true };
      }

      const discovered = await discoverModels({
        preset: selectedPresetID,
        baseURL: trimmedURL,
        ...(trimmedKey ? { apiKey: trimmedKey } : {}),
      });
      const resolvedPresetID = discovered.detectedPreset || (selectedPresetID === "auto" ? "custom-completions" : selectedPresetID);
      const resolvedPreset = presets.find((p) => p.id === resolvedPresetID);
      const resolvedBaseURL = discovered.detectedBaseURL || trimmedURL || resolvedPreset?.baseURLs[0] || "";
      return {
        kind: "discovered" as const,
        draft: {
          source,
          presetID: resolvedPresetID,
          protocol: resolvedPreset?.protocol ?? "openai-completions",
          name: localizedPresetName(resolvedPresetID, resolvedPreset, t),
          baseURL: resolvedBaseURL,
          apiKey: trimmedKey,
          discoveredItems: discovered.items ?? [],
        },
      };
    },
    onSuccess: (res) => {
      if (res.kind === "created") {
        setError("");
        toast.success(t.providerAdded);
        invalidateModelQueries(queryClient);
        onConnected(res.created, { openManualAdd: res.openManualAdd });
      } else {
        enterSelectModels(res.draft);
      }
    },
    onError: (e) => setError(errorMessage(e)),
  });

  const confirmImport = useMutation({
    mutationFn: async (draft: ImportDraft) =>
      unwrap<ModelProvider>(
        client.POST("/api/v1/modelproviders", {
          body: {
            id: uniqueProviderID(draft.presetID, taken),
            name: draft.name,
            preset: draft.presetID,
            baseURL: draft.baseURL,
            ...(draft.apiKey ? { apiKey: draft.apiKey } : {}),
            models: buildCreateProviderModels(draft),
          },
        }),
      ),
    onSuccess: (created) => {
      setError("");
      setImportDraft(null);
      toast.success(t.providerAdded);
      invalidateModelQueries(queryClient);
      onConnected(created, { openManualAdd: false });
    },
    onError: (e) => setError(errorMessage(e)),
  });

  const busy = connectLocalMagpie.isPending || connectForm.isPending || confirmImport.isPending;

  const importSelectorRows = useMemo<SelectorModelRow[]>(() => {
    if (!importDraft) return [];
    return importDraft.discoveredItems.map((d) => ({
      model: d.model,
      enabled: importDraft.selectedIDs.has(d.model.modelID),
      discoveredInfo: d.info,
    }));
  }, [importDraft]);

  const filteredGroups = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return tileGroups;
    return tileGroups
      .map((g) => ({
        ...g,
        items: g.items.filter((p) => {
          const localized = localizedPresetName(p.id, p, t).toLowerCase();
          return (
            localized.includes(q) ||
            p.name.toLowerCase().includes(q) ||
            p.id.toLowerCase().includes(q) ||
            (p.baseURLs ?? []).some((u) => hostOfURL(u).toLowerCase().includes(q))
          );
        }),
      }))
      .filter((g) => g.items.length > 0);
  }, [tileGroups, search, t]);

  if (view.kind === "pick") {
    const trimmedSearch = search.trim();
    const toolbar = (
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="relative min-w-0 flex-1">
          <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            onPaste={handleSearchPaste}
            onKeyDown={(e) => {
              if (e.key !== "Escape" || !search) return;
              e.stopPropagation();
              setSearch("");
            }}
            placeholder={t.searchProvidersOrPaste}
            aria-label={t.searchProvidersOrPaste}
            className="pl-8"
          />
        </div>
        <Button type="button" variant="ghost" size="sm" className="text-muted-foreground hover:text-foreground" onClick={() => openCustom()}>
          <Plus className="size-3.5" />
          {t.customProvider}
        </Button>
      </div>
    );
    const body = filteredGroups.length === 0 ? (
      <div className="flex flex-wrap items-center gap-2 py-4 text-sm text-muted-foreground">
        <span>{t.noMatchingProviders}</span>
        <button
          type="button"
          onClick={() => openCustom({ baseURL: /^https?:\/\//i.test(trimmedSearch) ? trimmedSearch : "" })}
          className="inline-flex items-center gap-1 font-medium text-primary hover:underline"
        >
          {t.addAsCustomProvider}
        </button>
      </div>
    ) : (
      <div className="grid gap-5">
        {filteredGroups.map((group) => (
          <div key={group.key} className="grid gap-2">
            <h3 className="text-xs font-medium text-muted-foreground">{groupLabels[group.key]}</h3>
            <div className="grid grid-cols-2 gap-1.5 sm:grid-cols-3">
              {group.items.map((preset) => {
                const label = localizedPresetName(preset.id, preset, t);
                const host = hostOfURL(preset.baseURLs[0]);
                const added = existingPresetIDs.has(preset.id);
                return (
                  <button
                    key={preset.id}
                    type="button"
                    title={host || label}
                    onClick={() => openPreset(preset)}
                    className="flex items-center gap-2.5 rounded-control bg-muted/40 px-3 py-2.5 text-left transition-colors outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    <ProviderVendorIcon presetID={preset.id} baseURL={preset.baseURLs[0]} size={18} className="shrink-0 text-muted-foreground" />
                    <span className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">{label}</span>
                    {added && (
                      <span className="size-2 shrink-0 rounded-full bg-success" title={t.alreadyAdded} aria-label={t.alreadyAdded} />
                    )}
                  </button>
                );
              })}
            </div>
          </div>
        ))}
      </div>
    );

    if (inDialog) {
      return (
        <div data-section="add-provider" className="grid gap-5">
          <DialogHeader title={t.addProvider} />
          {toolbar}
          {body}
        </div>
      );
    }

    return (
      <section data-section="add-provider" className="grid gap-5">
        <h2 className="text-base font-semibold text-foreground">{showEmptyHeading ? t.addFirstProvider : t.addProvider}</h2>
        {toolbar}
        {body}
      </section>
    );
  }

  if (view.kind === "select-models") {
    if (!importDraft) return null;
    const Wrapper = inDialog ? "div" : "section";
    const iconPresetID = importDraft.presetID || (importDraft.source.kind === "custom" ? "custom" : importDraft.source.presetID);

    return (
      <Wrapper data-section="add-provider" className="flex max-h-[calc(100dvh-6rem)] flex-col gap-4 overflow-hidden">
        {inDialog ? (
          <div className="flex shrink-0 items-center gap-2 border-b pb-3 pr-6">
            <Button type="button" variant="ghost" size="sm" onClick={backToForm} disabled={busy}>
              <ArrowLeft className="size-3.5" />
              {t.back}
            </Button>
            <ProviderVendorIcon presetID={iconPresetID} baseURL={importDraft.baseURL} size={20} className="shrink-0 text-muted-foreground" />
            <DialogHeader title={importDraft.name} description={t.selectModelsToImport} />
          </div>
        ) : (
          <div className="flex shrink-0 items-center gap-2 border-b pb-3">
            <Button type="button" variant="ghost" size="sm" onClick={backToForm} disabled={busy}>
              <ArrowLeft className="size-3.5" />
              {t.back}
            </Button>
            <ProviderVendorIcon presetID={iconPresetID} baseURL={importDraft.baseURL} size={20} className="shrink-0 text-muted-foreground" />
            <div className="min-w-0">
              <h2 className="text-base font-semibold text-foreground">{importDraft.name}</h2>
              <p className="text-xs text-muted-foreground">{t.selectModelsToImport}</p>
            </div>
          </div>
        )}

        {error && (
          <div role="alert" className="shrink-0 text-sm text-destructive">
            {error}
          </div>
        )}

        <ProviderModelSelector
          items={importSelectorRows}
          protocol={importDraft.protocol}
          catalogByID={catalogByID}
          search={importDraft.search}
          onSearchChange={(q) => setImportDraft((prev) => reduceImportDraft(prev, { type: "set-search", search: q }))}
          viewTab={importDraft.viewTab}
          onViewTabChange={(tab) =>
            setImportDraft((prev) => reduceImportDraft(prev, { type: "set-view-tab", viewTab: tab }))
          }
          disabled={busy}
          mode="import"
          emptyMessage={t.noDiscoveredModels}
          listContainerClassName="max-h-80"
          onToggle={(modelID, enabled) => {
            setImportDraft((prev) => reduceImportDraft(prev, { type: "toggle", modelID, enabled }));
          }}
          onBulk={(action, targetIDs) => {
            setImportDraft((prev) => reduceImportDraft(prev, { type: "bulk", action, targetIDs }));
          }}
        />

        <div className="flex shrink-0 justify-end border-t pt-3">
          <Button type="button" disabled={busy} onClick={() => confirmImport.mutate(importDraft)}>
            {confirmImport.isPending && <Spinner className="size-3.5" />}
            {t.confirmImport}
          </Button>
        </div>
      </Wrapper>
    );
  }

  const isLocalMagpie = view.kind === "preset" && view.presetID === "magpie";
  const isCustom = view.kind === "custom";
  const isBedrockLike = view.kind === "preset" && !!activePreset && !activePreset.canListModels;
  const isOllama = view.kind === "preset" && view.presetID === "ollama";
  const isNewAPI = view.kind === "preset" && view.presetID === "new-api";
  const hasMultiRegion = view.kind === "preset" && (activePreset?.baseURLs.length ?? 0) > 1;
  const isStandardVendor = view.kind === "preset" && !!activePreset && !isLocalMagpie && !isBedrockLike && !isOllama && !isNewAPI && activePreset.baseURLs.length > 0;
  const addressAlwaysVisible = isCustom || isBedrockLike || isOllama || isNewAPI;
  const keyRequired = isCustom ? !!customPresetObj?.keyRequired : !!activePreset?.keyRequired;

  const headingTitle = isCustom
    ? t.customProvider
    : activePreset
      ? localizedPresetName(activePreset.id, activePreset, t)
      : view.presetID;

  const submitForm = (event: FormEvent) => {
    event.preventDefault();
    setError("");
    connectForm.mutate();
  };

  const Wrapper = inDialog ? "div" : "section";
  return (
    <Wrapper data-section="add-provider" className="grid gap-5">
      {inDialog ? (
        <div className="flex items-center gap-2 border-b pb-3 pr-6">
          <Button type="button" variant="ghost" size="sm" onClick={backToPick} disabled={busy}>
            <ArrowLeft className="size-3.5" />
            {t.back}
          </Button>
          <ProviderVendorIcon presetID={isCustom ? undefined : view.presetID} baseURL={baseURL} size={20} className="shrink-0 text-muted-foreground" />
          <DialogHeader title={headingTitle} />
        </div>
      ) : (
        <div className="flex items-center gap-2 border-b pb-3">
          <Button type="button" variant="ghost" size="sm" onClick={backToPick} disabled={busy}>
            <ArrowLeft className="size-3.5" />
            {t.back}
          </Button>
          <ProviderVendorIcon presetID={isCustom ? undefined : view.presetID} baseURL={baseURL} size={20} className="shrink-0 text-muted-foreground" />
          <h2 className="text-base font-semibold text-foreground">{headingTitle}</h2>
        </div>
      )}

      {error && (
        <div role="alert" className="flex flex-wrap items-center gap-2 text-sm text-destructive">
          <span>{error}</span>
          {isLocalMagpie && (
            <button
              type="button"
              onClick={() => openCustom()}
              className="font-medium underline underline-offset-4 hover:text-destructive/80"
            >
              {t.useCustomAddressInstead}
            </button>
          )}
        </div>
      )}

      {isLocalMagpie ? (
        <div className="flex flex-wrap items-center justify-between gap-3 py-1">
          <div className="flex min-w-0 items-center gap-2.5">
            <ProviderVendorIcon presetID="magpie" size={20} className="shrink-0 text-muted-foreground" />
            <span className="font-mono text-sm text-muted-foreground">http://127.0.0.1:3425/v1</span>
          </div>
          <Button type="button" size="sm" disabled={busy} onClick={() => connectLocalMagpie.mutate()}>
            {connectLocalMagpie.isPending ? <Spinner className="size-3.5" /> : <Zap className="size-3.5" />}
            {t.connectLocalMagpie}
          </Button>
        </div>
      ) : (
        <form className="grid gap-4" onSubmit={submitForm}>
          {hasMultiRegion && activePreset && (
            <div className="grid gap-1.5">
              <span className="text-sm font-medium text-foreground">{t.region}</span>
              <div className="inline-flex w-fit rounded-control bg-muted p-0.5">
                {activePreset.baseURLs.map((url, idx) => {
                  const regionLabel = idx === 0 ? t.regionChina : idx === 1 ? t.regionInternational : hostOfURL(url);
                  const active = regionIndex === idx;
                  return (
                    <button
                      key={url}
                      type="button"
                      aria-pressed={active}
                      onClick={() => {
                        setRegionIndex(idx);
                        setBaseURL(url);
                      }}
                      className={cn(
                        "rounded-sm px-3 py-1 text-xs font-medium transition-colors",
                        active ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
                      )}
                    >
                      {regionLabel}
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {addressAlwaysVisible && (
            <Field label={t.apiAddress} required>
              {(p) => (
                <Input
                  {...p}
                  type="text"
                  value={baseURL}
                  onChange={(e) => setBaseURL(e.target.value)}
                  placeholder={activePreset?.baseURLs[0] || "https://api.example.com/v1"}
                  className="font-mono"
                  disabled={busy}
                />
              )}
            </Field>
          )}

          <Field label={t.apiKey} required={keyRequired}>
            {(p) => (
              <Input
                {...p}
                type="password"
                autoComplete="off"
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
                placeholder={keyRequired ? "sk-…" : t.optionalKey}
                className="font-mono"
                disabled={busy}
              />
            )}
          </Field>

          {isStandardVendor && (
            <div className="grid gap-2">
              <button
                type="button"
                aria-expanded={showCustomURL}
                onClick={() => setShowCustomURL((v) => !v)}
                className="inline-flex w-fit items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
              >
                {showCustomURL ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}
                {t.customAddressOptional}
              </button>
              {showCustomURL && (
                <Field label={t.apiAddress}>
                  {(p) => (
                    <Input
                      {...p}
                      type="text"
                      value={baseURL}
                      onChange={(e) => setBaseURL(e.target.value)}
                      placeholder={activePreset?.baseURLs[regionIndex] || ""}
                      className="font-mono"
                      disabled={busy}
                    />
                  )}
                </Field>
              )}
            </div>
          )}

          {isCustom && customProtocols.length > 0 && (
            <div className="grid gap-2">
              <button
                type="button"
                aria-expanded={showProtocol}
                onClick={() => setShowProtocol((v) => !v)}
                className="inline-flex w-fit items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
              >
                {showProtocol ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}
                {t.advancedProtocol}
              </button>
              {showProtocol && (
                <Field label={t.protocol}>
                  {(p) => (
                    <NativeSelect
                      {...p}
                      value={customProtocol}
                      onChange={(e) => setCustomProtocol(e.target.value)}
                      disabled={busy}
                    >
                      <option value="auto">{t.autoDetect}</option>
                      {customProtocols.map((cp) => (
                        <option key={cp.id} value={cp.id}>
                          {cp.name}
                        </option>
                      ))}
                    </NativeSelect>
                  )}
                </Field>
              )}
            </div>
          )}

          <div className="flex justify-end">
            <Button type="submit" disabled={busy || !baseURL.trim() || (keyRequired && !apiKey.trim())}>
              {connectForm.isPending && <Spinner className="size-3.5" />}
              {t.connectProvider}
            </Button>
          </div>
        </form>
      )}
    </Wrapper>
  );
}

/**
 * Unified Edit Provider Dialog: delegates all draft state transitions, dirty/moved/default-clear derivation,
 * and discovery/save payload compilation to web/src/lib/provider-draft.ts.
 * Emits ZERO API PUTs until the sticky Save button is clicked, then sends one atomic PUT.
 */
function ProviderEditDialog({
  provider,
  providers,
  preset,
  catalogByID,
  availableModels,
  defaultModelID,
  initialManualAdd,
  onClose,
}: {
  provider: ModelProvider;
  providers: readonly ModelProvider[];
  preset?: Preset;
  catalogByID: ReadonlyMap<string, ModelInfo>;
  availableModels: readonly AvailableModel[];
  defaultModelID: string;
  initialManualAdd?: boolean;
  onClose: () => void;
}) {
  const t = useText();
  const queryClient = useQueryClient();

  const [draft, setDraft] = useState<ProviderEditDraft>(() => createProviderEditDraft(provider));
  const [activeTab, setActiveTab] = useState<"models" | "connection">("models");
  const [search, setSearch] = useState("");
  const [viewTab, setViewTab] = useState<ModelViewTab>("all");
  const [showManualAdd, setShowManualAdd] = useState(!!initialManualAdd);
  const [manualModelID, setManualModelID] = useState("");
  const [manualUpstreamID, setManualUpstreamID] = useState("");
  const [discoveryError, setDiscoveryError] = useState("");
  const [draftOverride, setDraftOverride] = useState<{ modelID: string; discoveredInfo?: ModelInfo } | null>(null);
  const [discardConfirmOpen, setDiscardConfirmOpen] = useState(false);

  const availableInfoByID = useMemo(() => {
    const map = new Map<string, ModelInfo>();
    for (const m of availableModels) {
      const conn = (m.providers ?? []).find((c) => c.providerID === provider.id);
      map.set(m.info.id, conn?.info ?? m.info);
    }
    return map;
  }, [availableModels, provider.id]);

  const summary = useMemo(
    () => selectProviderEditSummary(draft, { provider, providers, catalogByID, defaultModelID }),
    [draft, provider, providers, catalogByID, defaultModelID],
  );
  const { fromEnv, isDirty, addedCount, removedCount, moved, nameEmpty, canSave, willClearDefault } = summary;
  const connectionTabError = connectionErrorText(summary.connectionTabError, t);
  const connectionValidationError = connectionErrorText(summary.connectionError, t);

  const saveProvider = useMutation({
    mutationFn: (body: Schemas["http.UpdateModelProviderReq"]) =>
      unwrap<ModelProvider>(client.PUT("/api/v1/modelproviders/{id}", { params: { path: { id: provider.id } }, body })),
    onSuccess: (updated) => {
      queryClient.setQueryData<ModelProvider[]>(modelKeys.providers(), (prev) =>
        prev ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev,
      );
      invalidateModelQueries(queryClient);
      toast.success(t.providerUpdated);
      onClose();
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const refreshDiscovery = useMutation({
    mutationFn: () => discoverModels(buildDiscoveryRefreshPayload(draft, provider)),
    onSuccess: (res) => {
      setDiscoveryError("");
      setDraft((prev) => reduceProviderEditDraft(prev, { type: "apply-discovery", response: res }));
      toast.success(formatMessage(t.discoveredSummary, { count: res.items.length }));
    },
    onError: (e) => {
      const msg = errorMessage(e);
      setDiscoveryError(msg);
      toast.error(msg);
    },
  });

  const saving = saveProvider.isPending;

  const handleSave = () => {
    if (!canSave || saving) return;
    saveProvider.mutate(buildProviderUpdatePayload(provider, draft));
  };

  const handleReset = () => {
    if (saving) return;
    setDraft((prev) => reduceProviderEditDraft(prev, { type: "reset" }));
    setShowManualAdd(false);
    setManualModelID("");
    setManualUpstreamID("");
  };

  const requestClose = () => {
    if (saving || draftOverride) return;
    if (isDirty) {
      setDiscardConfirmOpen(true);
      return;
    }
    onClose();
  };

  const addManualModel = (event: FormEvent) => {
    event.preventDefault();
    const next = reduceProviderEditDraft(draft, {
      type: "add-manual-model",
      modelID: manualModelID,
      upstreamModelID: manualUpstreamID,
    });
    setDraft(next);
    if (!next.manualError) {
      setManualModelID("");
      setManualUpstreamID("");
      setShowManualAdd(false);
      if (viewTab === "disabled") setViewTab("all");
    }
  };

  const manualErrorText = draft.manualError
    ? draft.manualError.kind === "invalid"
      ? formatMessage(t.invalidModelID, { id: draft.manualError.id || "—" })
      : formatMessage(t.duplicateModelID, { id: draft.manualError.id })
    : "";

  const selectorRows = useMemo<SelectorModelRow[]>(
    () =>
      draft.entries.map((entry) => ({
        model: entry.model,
        enabled: entry.enabled,
        discoveredInfo: entry.discoveredInfo,
        availableInfo: availableInfoByID.get(entry.model.modelID),
        removedUpstream: entry.removedUpstream,
        canTest: summary.baselineIDSet.has(entry.model.modelID) && !moved,
      })),
    [draft.entries, availableInfoByID, summary.baselineIDSet, moved],
  );

  const activeDraftOverrideEntry = draftOverride
    ? draft.entries.find((e) => e.model.modelID === draftOverride.modelID)
    : undefined;

  const diffSuffix = addedCount > 0 || removedCount > 0 ? ` (+${addedCount} / \u2212${removedCount})` : "";

  return (
    <>
      <Dialog
        open
        onOpenChange={(open) => {
          if (!open) requestClose();
        }}
      >
        <DialogContent
          wide
          data-provider-dialog={provider.id}
          className="flex h-[min(44rem,calc(100dvh-2rem))] flex-col gap-0 overflow-hidden p-0"
          onEscapeKeyDown={(event) => {
            if (saving || isDirty) {
              event.preventDefault();
              requestClose();
            }
          }}
          onPointerDownOutside={(event) => {
            if (saving || isDirty) {
              event.preventDefault();
              requestClose();
            }
          }}
        >
          <div className="shrink-0 border-b px-5 pt-5 pb-0">
            <DialogTitle className="sr-only">{draft.connection.name.trim() || provider.name}</DialogTitle>
            <DialogDescription className="sr-only">
              {localizedPresetName(provider.preset, preset, t)}
            </DialogDescription>
            <div className="flex min-w-0 items-center gap-2 pr-8">
              <ProviderVendorIcon
                presetID={provider.preset && !provider.preset.startsWith("custom-") ? provider.preset : provider.id}
                baseURL={provider.baseURL}
                size={20}
                className="shrink-0 text-muted-foreground"
              />
              <input
                type="text"
                aria-label={t.name}
                aria-invalid={nameEmpty}
                value={draft.connection.name}
                disabled={saving}
                onChange={(e) =>
                  setDraft((prev) =>
                    reduceProviderEditDraft(prev, { type: "update-connection", patch: { name: e.target.value } }),
                  )
                }
                className={cn(
                  "min-w-0 flex-1 truncate rounded-control border border-transparent bg-transparent px-1.5 py-0.5 text-base font-semibold text-foreground hover:bg-muted/60 focus:border-border focus:bg-background focus:outline-none focus:ring-2 focus:ring-ring/40 disabled:cursor-not-allowed disabled:opacity-50",
                  nameEmpty && "border-destructive ring-2 ring-destructive/40 focus:border-destructive focus:ring-destructive/40",
                )}
              />
              <Badge tone="outline" className="shrink-0 font-normal">
                {localizedPresetName(provider.preset, preset, t)}
              </Badge>
              {fromEnv && (
                <Badge tone="outline" className="shrink-0 font-normal">
                  {t.environment}
                </Badge>
              )}
            </div>

            <div role="tablist" className="mt-3 flex items-center gap-4">
              {([
                ["models", t.tabModels, false],
                ["connection", t.tabConnection, !!connectionTabError],
              ] as const).map(([key, label, hasError]) => {
                const selected = activeTab === key;
                return (
                  <button
                    key={key}
                    type="button"
                    role="tab"
                    aria-selected={selected}
                    onClick={() => setActiveTab(key)}
                    className={cn(
                      "relative inline-flex items-center gap-1.5 border-b-2 pb-2 text-sm font-medium transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      selected
                        ? "border-primary text-foreground"
                        : "border-transparent text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {label}
                    {hasError && <span className="size-1.5 rounded-full bg-destructive" aria-hidden />}
                  </button>
                );
              })}
            </div>
          </div>

          {activeTab === "models" ? (
            <ProviderModelSelector
              items={selectorRows}
              protocol={provider.protocol}
              providerID={provider.id}
              providerName={draft.connection.name || provider.name}
              catalogByID={catalogByID}
              defaultModelID={defaultModelID}
              search={search}
              onSearchChange={setSearch}
              viewTab={viewTab}
              onViewTabChange={setViewTab}
              disabled={saving}
              mode="edit"
              emptyMessage={t.noModelsAdded}
              toolbarClassName="border-b px-5 py-3"
              listContainerClassName="px-3 py-1"
              onToggle={(modelID, enabled) => {
                setDraft((prev) => reduceProviderEditDraft(prev, { type: "toggle-model", modelID, enabled }));
              }}
              onBulk={(action, targetIDs) => {
                setDraft((prev) => reduceProviderEditDraft(prev, { type: "bulk-models", action, targetIDs }));
              }}
              onConfigureModel={(model, discoveredInfo) =>
                setDraftOverride({ modelID: model.modelID, discoveredInfo })
              }
              toolbarActions={
                <>
                  {preset?.canListModels && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={saving || refreshDiscovery.isPending}
                      onClick={() => refreshDiscovery.mutate()}
                    >
                      {refreshDiscovery.isPending ? <Spinner className="size-3.5" /> : <RefreshCw className="size-3.5" />}
                      {t.refreshModels}
                    </Button>
                  )}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={saving}
                    onClick={() => setShowManualAdd((v) => !v)}
                  >
                    <Plus className="size-3.5" />
                    {t.addManually}
                  </Button>
                </>
              }
              belowToolbar={
                <>
                  {discoveryError && (
                    <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-destructive/10 px-3 py-2 text-xs text-destructive">
                      <span className="min-w-0 flex-1">{t.discoveryFailed}: {discoveryError}</span>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        disabled={saving || refreshDiscovery.isPending}
                        onClick={() => refreshDiscovery.mutate()}
                      >
                        {t.retry}
                      </Button>
                    </div>
                  )}
                  {showManualAdd && (
                    <form className="grid gap-2 sm:grid-cols-[1fr_1fr_auto]" onSubmit={addManualModel}>
                      <Input
                        aria-label={t.modelID}
                        placeholder={t.modelID}
                        value={manualModelID}
                        disabled={saving}
                        onChange={(e) => setManualModelID(e.target.value)}
                        className="font-mono"
                      />
                      <Input
                        aria-label={t.upstreamModelName}
                        placeholder={t.upstreamModelName}
                        value={manualUpstreamID}
                        disabled={saving}
                        onChange={(e) => setManualUpstreamID(e.target.value)}
                        className="font-mono"
                      />
                      <Button type="submit" size="sm" disabled={saving}>
                        {t.addModel}
                      </Button>
                      {manualErrorText && (
                        <p role="alert" className="text-xs text-destructive sm:col-span-3">
                          {manualErrorText}
                        </p>
                      )}
                    </form>
                  )}
                </>
              }
            />
          ) : (
            <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
              <div className="grid gap-4">
                {fromEnv && <p className="text-xs text-muted-foreground">{t.environmentProvider}</p>}

                <div className="grid gap-3">
                  <Field label={t.apiAddress}>
                    {(p) => (
                      <Input
                        {...p}
                        type="text"
                        value={draft.connection.baseURL}
                        disabled={fromEnv || saving}
                        onChange={(e) =>
                          setDraft((prev) =>
                            reduceProviderEditDraft(prev, {
                              type: "update-connection",
                              patch: { baseURL: e.target.value },
                            }),
                          )
                        }
                        className="font-mono"
                      />
                    )}
                  </Field>
                  <div className="grid gap-1.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <label htmlFor={`provider-apikey-${provider.id}`} className="text-sm font-medium text-foreground">
                        {t.apiKey}
                      </label>
                      <span className="font-mono text-xs text-muted-foreground">
                        {provider.apiKey || t.unset}
                      </span>
                    </div>
                    <Input
                      id={`provider-apikey-${provider.id}`}
                      type="password"
                      autoComplete="off"
                      value={draft.connection.apiKey}
                      disabled={fromEnv || draft.connection.clearKey || saving}
                      onChange={(e) =>
                        setDraft((prev) =>
                          reduceProviderEditDraft(prev, {
                            type: "update-connection",
                            patch: { apiKey: e.target.value },
                          }),
                        )
                      }
                      placeholder={provider.apiKey || (preset && !preset.keyRequired ? t.optionalKey : "sk-…")}
                      className="font-mono"
                    />
                    {connectionTabError && <p className="text-xs text-destructive">{connectionTabError}</p>}
                    {provider.apiKey && !fromEnv && (
                      <label className="mt-0.5 flex items-center gap-2 text-xs text-muted-foreground">
                        <Checkbox
                          checked={draft.connection.clearKey}
                          disabled={saving}
                          onCheckedChange={(v) =>
                            setDraft((prev) =>
                              reduceProviderEditDraft(prev, {
                                type: "update-connection",
                                patch: { clearKey: !!v },
                              }),
                            )
                          }
                        />
                        {t.clearSavedKey}
                      </label>
                    )}
                  </div>
                </div>
              </div>
            </div>
          )}

          <div data-edit-provider-footer="" className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-t bg-popover px-5 py-3">
            <div className="min-w-0 flex-1 text-xs" aria-live="polite">
              <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                <span className="font-medium text-foreground tabular">
                  {formatMessage(t.enabledModelsCount, { enabled: summary.enabledCount, total: summary.totalCount })}
                </span>
                {isDirty && (
                  <span className="text-muted-foreground tabular">
                    · {t.unsavedChanges}
                    {diffSuffix}
                  </span>
                )}
              </div>
              {willClearDefault && <p className="mt-0.5 text-warning">{t.defaultModelWillClear}</p>}
              {connectionValidationError && (activeTab === "models" || nameEmpty) && (
                <p className="mt-0.5 text-destructive">{connectionValidationError}</p>
              )}
            </div>

            <div className="flex shrink-0 items-center gap-2">
              {isDirty && (
                <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={handleReset}>
                  {t.resetDraft}
                </Button>
              )}
              <Button type="button" variant="outline" size="sm" disabled={saving} onClick={requestClose}>
                {t.cancel}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={!canSave || saving}
                onClick={handleSave}
              >
                {saving && <Spinner className="size-3.5" />}
                {t.save}
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {activeDraftOverrideEntry && draftOverride && (
        <ModelOverrideDialog
          model={activeDraftOverrideEntry.model}
          catalogItem={findCatalogInfo(
            catalogByID,
            activeDraftOverrideEntry.model.modelID,
            activeDraftOverrideEntry.model.upstreamModelID,
          )}
          discoveredInfo={draftOverride.discoveredInfo ?? activeDraftOverrideEntry.discoveredInfo}
          availableInfo={availableInfoByID.get(activeDraftOverrideEntry.model.modelID)}
          protocol={provider.protocol}
          providerID={provider.id}
          providerName={draft.connection.name || provider.name}
          submitLabel={t.applyToDraft}
          open
          pending={false}
          onOpenChange={(open) => {
            if (!open) setDraftOverride(null);
          }}
          onSave={(override) => {
            setDraft((prev) =>
              reduceProviderEditDraft(prev, {
                type: "apply-override",
                modelID: activeDraftOverrideEntry.model.modelID,
                override,
              }),
            );
            setDraftOverride(null);
          }}
        />
      )}

      <ConfirmDialog
        open={discardConfirmOpen}
        onOpenChange={setDiscardConfirmOpen}
        title={t.discardChangesTitle}
        description={t.discardChangesDescription}
        cancelLabel={t.keepEditing}
        confirmLabel={t.discardChanges}
        onConfirm={() => {
          setDiscardConfirmOpen(false);
          onClose();
        }}
      />
    </>
  );
}

/** Compact single-line provider row inside Section 3; clicking opens the Edit Provider Dialog. */
function ProviderRow({
  provider,
  preset,
  onEdit,
  onDeleted,
}: {
  provider: ModelProvider;
  preset?: Preset;
  onEdit: () => void;
  onDeleted: () => void;
}) {
  const t = useText();
  const queryClient = useQueryClient();
  const [deleteOpen, setDeleteOpen] = useState(false);
  const fromEnv = provider.source === "env";
  const host = hostOfURL(provider.baseURL);

  const toggleEnabled = useMutation({
    mutationFn: (enabled: boolean) =>
      unwrap<ModelProvider>(
        client.PUT("/api/v1/modelproviders/{id}", {
          params: { path: { id: provider.id } },
          body: buildProviderUpdatePayload(provider, { disabled: !enabled }),
        }),
      ),
    onSuccess: () => {
      toast.success(t.providerUpdated);
      invalidateModelQueries(queryClient);
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const removeProvider = async () => {
    await unwrap(client.DELETE("/api/v1/modelproviders/{id}", { params: { path: { id: provider.id } } }));
    toast.success(t.providerRemoved);
    invalidateModelQueries(queryClient);
    onDeleted();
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
        <button
          type="button"
          onClick={onEdit}
          className="flex min-w-0 flex-1 items-center gap-2.5 px-4 py-3 text-left"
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
        </button>

        <div className="flex shrink-0 items-center gap-2.5 pr-3">
          <StatusDot tone={provider.disabled ? "neutral" : "success"} label={provider.disabled ? t.disabled : t.enabled} />
          <Switch
            checked={!provider.disabled}
            aria-label={formatMessage(t.toggleProvider, { name: provider.name })}
            disabled={toggleEnabled.isPending}
            onCheckedChange={(v) => toggleEnabled.mutate(v)}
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
  const t = useText();
  const queryClient = useQueryClient();
  const providers = useQuery(modelProvidersQuery());
  const presets = useQuery(modelPresetsQuery());
  const catalog = useQuery(modelCatalogQuery());
  const availableModels = useQuery(modelsQuery());
  const settings = useQuery(businessSettingsQuery());
  const [adding, setAdding] = useState(false);
  const [editingProviderID, setEditingProviderID] = useState<string | null>(null);
  const [manualAddProviderID, setManualAddProviderID] = useState<string | null>(null);
  const [overrideState, setOverrideState] = useState<{
    providerID: string;
    modelID: string;
    availableInfo?: ModelInfo;
  } | null>(null);

  const items = useMemo(() => providers.data ?? [], [providers.data]);
  const presetList = presets.data ?? [];
  const catalogList = useMemo(() => catalog.data ?? [], [catalog.data]);
  const catalogByID = useMemo(() => new Map(catalogList.map((c) => [c.id, c])), [catalogList]);
  const availableList = useMemo(() => availableModels.data ?? [], [availableModels.data]);
  const defaultModelID = settings.data?.defaultModelID ?? "";
  const existingPresetIDs = useMemo(() => new Set(items.map((p) => p.preset)), [items]);

  const editingProvider = editingProviderID ? items.find((p) => p.id === editingProviderID) : undefined;
  const editingPreset = editingProvider ? presetList.find((item) => item.id === editingProvider.preset) : undefined;
  const overrideProvider = overrideState ? items.find((p) => p.id === overrideState.providerID) : undefined;
  const overrideModel =
    overrideProvider && overrideState
      ? (overrideProvider.models ?? []).find((m) => m.modelID === overrideState.modelID)
      : undefined;

  const openAvailableModelOverride = (providerID: string, rawModelID: string, availableInfo: ModelInfo) => {
    const prov = items.find((p) => p.id === providerID);
    if (!prov || !(prov.models ?? []).some((m) => m.modelID === rawModelID)) return;
    setOverrideState({
      providerID,
      modelID: rawModelID,
      availableInfo,
    });
  };

  const saveModelOverride = useMutation({
    mutationFn: ({
      provider,
      modelID,
      override,
    }: {
      provider: ModelProvider;
      modelID: string;
      override: ModelCapabilityOverride;
    }) => {
      const nextModels = (provider.models ?? []).map((m) =>
        m.modelID === modelID ? applyModelCapabilityOverride(m, override) : m,
      );
      return unwrap<ModelProvider>(
        client.PUT("/api/v1/modelproviders/{id}", {
          params: { path: { id: provider.id } },
          body: buildProviderUpdatePayload(provider, { models: nextModels }),
        }),
      );
    },
    onSuccess: () => {
      setOverrideState(null);
      toast.success(t.modelsUpdated);
      invalidateModelQueries(queryClient);
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const openProvider = (providerID: string) => {
    setManualAddProviderID(null);
    setEditingProviderID(providerID);
  };

  const handleConnected = (created: ModelProvider, opts?: { openManualAdd?: boolean }) => {
    setAdding(false);
    if (opts?.openManualAdd) {
      setEditingProviderID(created.id);
      setManualAddProviderID(created.id);
    } else {
      setManualAddProviderID(null);
    }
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
        <AddProviderPanel
          presets={presetList}
          catalogByID={catalogByID}
          existingPresetIDs={existingPresetIDs}
          taken={[]}
          showEmptyHeading
          onConnected={handleConnected}
        />
      </div>
    );
  }

  return (
    <div className="grid gap-6">
      <DefaultModelCard />

      <AvailableModelsSection
        defaultModelID={defaultModelID}
        onSelectProvider={openProvider}
        onConfigureModel={openAvailableModelOverride}
      />

      <section data-section="providers" className="grid gap-3 pb-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <h2 className="text-sm font-semibold text-foreground">{t.providers}</h2>
            <span className="text-xs text-muted-foreground tabular">({items.length})</span>
          </div>
          <Button type="button" size="sm" variant="outline" disabled={!presets.data} onClick={() => setAdding(true)}>
            <Plus className="size-3.5" />
            {t.addProvider}
          </Button>
        </div>

        <ul className="divide-y divide-border-subtle">
          {items.map((p) => (
            <ProviderRow
              key={p.id}
              provider={p}
              preset={presetList.find((item) => item.id === p.preset)}
              onEdit={() => openProvider(p.id)}
              onDeleted={() => {
                if (editingProviderID === p.id) setEditingProviderID(null);
                if (manualAddProviderID === p.id) setManualAddProviderID(null);
                if (overrideState?.providerID === p.id) setOverrideState(null);
              }}
            />
          ))}
        </ul>
      </section>

      <Dialog open={adding} onOpenChange={setAdding}>
        {adding && (
          <DialogContent wide>
            <AddProviderPanel
              inDialog
              presets={presetList}
              catalogByID={catalogByID}
              existingPresetIDs={existingPresetIDs}
              taken={items.map((p) => p.id)}
              onConnected={handleConnected}
            />
          </DialogContent>
        )}
      </Dialog>

      {editingProvider && (
        <ProviderEditDialog
          key={editingProvider.id}
          provider={editingProvider}
          providers={items}
          preset={editingPreset}
          catalogByID={catalogByID}
          availableModels={availableList}
          defaultModelID={defaultModelID}
          initialManualAdd={manualAddProviderID === editingProvider.id}
          onClose={() => {
            setEditingProviderID(null);
            setManualAddProviderID(null);
          }}
        />
      )}

      {overrideProvider && overrideModel && overrideState && (
        <ModelOverrideDialog
          model={overrideModel}
          catalogItem={findCatalogInfo(catalogByID, overrideModel.modelID, overrideModel.upstreamModelID)}
          availableInfo={overrideState.availableInfo}
          protocol={overrideProvider.protocol}
          providerID={overrideProvider.id}
          providerName={overrideProvider.name}
          open
          pending={saveModelOverride.isPending}
          onOpenChange={(open) => {
            if (!open) setOverrideState(null);
          }}
          onSave={(override) =>
            saveModelOverride.mutate({
              provider: overrideProvider,
              modelID: overrideModel.modelID,
              override,
            })
          }
        />
      )}
    </div>
  );
}
