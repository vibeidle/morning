import { useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query";
import {
  AlertTriangle,
  ArrowRightToLine,
  ArrowUp,
  Check,
  ChevronDown,
  Eye,
  FileText,
  Film,
  Headphones,
  Image as ImageIcon,
  Loader2,
  Paperclip,
  Pencil,
  RotateCw,
  Shield,
  ShieldAlert,
  Square,
  Trash2,
  X,
  Zap,
} from "lucide-react";
import { Suspense, useEffect, useId, useMemo, useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent, type ReactNode } from "react";
import { toast } from "sonner";
import type { AssistantPromptEditorHandle } from "@/components/assistant-prompt-editor";
import { ComposerAutocompleteMenu } from "@/components/composer-autocomplete";
import { LazyAssistantPromptEditor, usePromptAutocomplete } from "@/components/prompt-input";
import { EffortSlider, type EffortStop } from "@/components/effort-slider";
import { ModelListbox, type ModelListboxHandle } from "@/components/model-listbox";
import { ModelVendorIcon } from "@/components/model-vendor-icon";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger, Tip, TooltipProvider } from "@/components/ui/menu";
import { client, errorMessage, unwrap, type AvailableModel, type ModelProvider, type Page, type Schemas } from "@/lib/api";
import {
  chatConfigQuery,
  chatKeys,
  resolveConfigPermission,
  useChatSession,
} from "@/lib/chat-session";
import type { ComposerAttachment } from "@/lib/file-upload";
import {
  DEFAULT_ASSUMED_REASONING_LEVELS,
  effectiveInputModalities,
  isAttachmentReadableByModel,
  nearestReasoningLevel,
  normalizeModelReasoningLevels,
  type AttachmentModality,
  type AttachmentReadability,
  type ReasoningPreference,
  type WireReasoningLevel,
} from "@/lib/model-capabilities";
import {
  formatReasoningLabel,
  resolveModelSelection,
  type ResolvedModelSelection,
} from "@/lib/model-selection";
import {
  businessSettingsQuery,
  expandAvailableModels,
  formatTokenCount,
  modelKeys,
  modelProvidersQuery,
  modelsQuery,
} from "@/lib/models";
import { ResourcePatchQueue } from "@/lib/resource-patch-queue";
import { modKeyLabel } from "@/lib/platform";
import { cn } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { operationsControlsText } from "@/locales/operations-controls";
import { useLocale } from "@/locales/runtime";
import { shellText as t } from "@/locales/workspace";

type ChatConfig = Schemas["http.ChatConfigResp"];
type ChatSession = Schemas["http.ChatSessionResp"];
type ChatSessionPages = InfiniteData<Page<ChatSession>, string | undefined>;
type ModelInfo = Schemas["http.ModelInfoResp"];
type PermissionMode = ChatConfig["permissionMode"];

function modalityLabel(modality: AttachmentModality): string {
  switch (modality) {
    case "image":
      return assistantText.modalityImage;
    case "file":
      return assistantText.modalityFile;
    case "audio":
      return assistantText.modalityAudio;
    case "video":
      return assistantText.modalityVideo;
  }
}

function ModalityIcon({ modality, className }: { modality: AttachmentModality; className?: string }) {
  switch (modality) {
    case "image":
      return <ImageIcon className={className} aria-hidden />;
    case "file":
      return <FileText className={className} aria-hidden />;
    case "audio":
      return <Headphones className={className} aria-hidden />;
    case "video":
      return <Film className={className} aria-hidden />;
  }
}

function attachmentUnreadTooltip(readability: AttachmentReadability): string {
  if (readability.reason === "unconfigured") {
    return assistantText.attachmentUnreadUnconfigured;
  }
  if (readability.reason === "unsupported_modality" && readability.modality) {
    return formatMessage(assistantText.attachmentUnreadModality, {
      modality: modalityLabel(readability.modality),
    });
  }
  return assistantText.attachmentUnreadFileType;
}

function attachButtonTooltip(info?: ModelInfo, protocol?: string): string {
  if (!info) return t("AssistantAttach");
  const { modalities, assumed } = effectiveInputModalities(info, protocol);
  if (modalities.length > 0) {
    return formatMessage(assistantText.attachTooltipReads, {
      modalities: modalities.map(modalityLabel).join(assistantText.modalityListSeparator),
    });
  }
  if (assumed) {
    return assistantText.attachTooltipUnconfigured;
  }
  return assistantText.attachTooltipTextOnly;
}

function AttachmentStrip({
  items,
  disabled = false,
  onRemove,
  onRetry,
  modelInfo,
  modelProtocol,
  onChangeModel,
}: {
  items: readonly ComposerAttachment[];
  disabled?: boolean;
  onRemove: (localID: string) => void;
  onRetry: (localID: string) => void;
  modelInfo?: ModelInfo;
  modelProtocol?: string;
  onChangeModel?: () => void;
}) {
  if (!items.length) return null;
  const evaluated = items.map((item) => ({
    item,
    readability:
      modelInfo && item.status !== "error"
        ? isAttachmentReadableByModel(item, modelInfo, modelProtocol)
        : null,
  }));
  const unreadableCount = evaluated.filter((entry) => entry.readability && !entry.readability.readable).length;

  return (
    <div>
      {unreadableCount > 0 && (
        <div
          data-attachment-unread-banner=""
          role="status"
          className="flex items-center justify-between gap-2 px-3 pt-2 text-[11px] text-warning"
        >
          <span className="flex min-w-0 items-center gap-1.5">
            <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
            <span className="truncate">
              {unreadableCount === 1
                ? assistantText.attachmentUnreadSummaryOne
                : formatMessage(assistantText.attachmentUnreadSummaryMany, { count: unreadableCount })}
            </span>
          </span>
          {onChangeModel && (
            <button
              type="button"
              onClick={onChangeModel}
              className="shrink-0 font-medium underline underline-offset-2 transition-colors hover:text-foreground"
            >
              {assistantText.changeModel}
            </button>
          )}
        </div>
      )}
      <div className="flex flex-wrap items-center gap-2 px-3 pt-2.5">
        {evaluated.map(({ item, readability }) => {
          const isImage = Boolean(item.previewURL) || Boolean(item.mimeType?.startsWith("image/"));
          const removeLabel = formatMessage(t("AssistantRemoveAttachment"), { name: item.name || "file" });
          const unreadable = Boolean(readability && !readability.readable);
          const warningText = unreadable && readability ? attachmentUnreadTooltip(readability) : undefined;
          if (isImage && item.previewURL) {
            return (
              <div
                key={item.localID}
                data-attachment-chip=""
                data-unreadable={unreadable ? "true" : undefined}
                className={cn(
                  "group relative size-12 overflow-hidden rounded-control border bg-muted",
                  item.status === "error" && "border-destructive",
                  unreadable && item.status !== "error" && "border-warning",
                )}
              >
                <img src={item.previewURL} alt={item.name} className="size-full object-cover" />
                {item.status === "uploading" && (
                  <div className="absolute inset-0 flex items-center justify-center bg-background/70 text-[10px] font-medium tabular">
                    {item.progress > 0 ? `${item.progress}%` : <Loader2 className="size-3.5 animate-spin" aria-hidden />}
                  </div>
                )}
                {item.status === "error" && (item.retryable !== false ? (
                  <button
                    type="button"
                    disabled={disabled}
                    aria-label={assistantText.retryUpload}
                    title={item.error || assistantText.uploadFailed}
                    onClick={() => onRetry(item.localID)}
                    className="absolute inset-0 flex items-center justify-center bg-destructive/80 text-destructive-foreground disabled:pointer-events-none disabled:opacity-50"
                  >
                    <RotateCw className="size-3.5" aria-hidden />
                  </button>
                ) : (
                  <span
                    role="img"
                    aria-label={item.error || assistantText.uploadFailed}
                    title={item.error || assistantText.uploadFailed}
                    className="absolute inset-0 flex items-center justify-center bg-destructive/80 text-destructive-foreground"
                  >
                    <AlertTriangle className="size-3.5" aria-hidden />
                  </span>
                ))}
                {warningText && (
                  <Tip content={warningText}>
                    <span
                      data-attachment-warning=""
                      tabIndex={0}
                      role="img"
                      aria-label={warningText}
                      className="absolute bottom-0.5 left-0.5 flex size-4 items-center justify-center rounded-full bg-warning text-background shadow-xs"
                    >
                      <AlertTriangle className="size-2.5" aria-hidden />
                    </span>
                  </Tip>
                )}
                <button
                  type="button"
                  disabled={disabled}
                  aria-label={removeLabel}
                  onClick={() => onRemove(item.localID)}
                  className="absolute top-0.5 right-0.5 flex size-4 items-center justify-center rounded-full bg-foreground/80 text-background opacity-90 hover:opacity-100 disabled:pointer-events-none disabled:opacity-40"
                >
                  <X className="size-2.5" aria-hidden />
                </button>
              </div>
            );
          }
          return (
            <div
              key={item.localID}
              data-attachment-chip=""
              data-unreadable={unreadable ? "true" : undefined}
              className={cn(
                "inline-flex h-7 max-w-56 items-center gap-1.5 rounded-control border bg-muted/60 px-2 text-xs text-foreground",
                item.status === "error" && "border-destructive/60 bg-destructive-soft/50 text-destructive",
                unreadable && item.status !== "error" && "border-warning/60 bg-warning-soft/50",
              )}
            >
              {item.status === "uploading" ? (
                <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" aria-hidden />
              ) : (
                <FileText className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
              )}
              {warningText && (
                <Tip content={warningText}>
                  <span
                    data-attachment-warning=""
                    tabIndex={0}
                    role="img"
                    aria-label={warningText}
                    className="inline-flex shrink-0 items-center text-warning"
                  >
                    <AlertTriangle className="size-3" aria-hidden />
                  </span>
                </Tip>
              )}
              <span className="min-w-0 truncate" title={item.name}>
                {item.name}
              </span>
              {item.status === "uploading" && item.progress > 0 && (
                <span className="shrink-0 text-[11px] text-muted-foreground tabular">{item.progress}%</span>
              )}
              {item.status === "error" && (item.retryable !== false ? (
                <button
                  type="button"
                  disabled={disabled}
                  aria-label={assistantText.retryUpload}
                  title={item.error || assistantText.uploadFailed}
                  onClick={() => onRetry(item.localID)}
                  className="shrink-0 rounded p-0.5 hover:bg-hover disabled:pointer-events-none disabled:opacity-40"
                >
                  <RotateCw className="size-3" aria-hidden />
                </button>
              ) : (
                <span
                  role="img"
                  aria-label={item.error || assistantText.uploadFailed}
                  title={item.error || assistantText.uploadFailed}
                  className="inline-flex shrink-0 items-center text-destructive"
                >
                  <AlertTriangle className="size-3" aria-hidden />
                </span>
              ))}
              <button
                type="button"
                disabled={disabled}
                aria-label={removeLabel}
                onClick={() => onRemove(item.localID)}
                className="shrink-0 rounded p-0.5 text-muted-foreground hover:bg-hover hover:text-foreground disabled:pointer-events-none disabled:opacity-40"
              >
                <X className="size-3" aria-hidden />
              </button>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function composerModelTextBadges(info: ModelInfo): string[] {
  const badges: string[] = [];
  const ctx = formatTokenCount(info.contextWindow);
  if (ctx) badges.push(ctx);
  if (info.thinking) badges.push(operationsControlsText.reasoning);
  return badges;
}

function reasoningLabel(level: ReasoningPreference): string {
  return formatReasoningLabel(level, {
    default: assistantText.reasoningAuto,
    off: assistantText.reasoningOff,
    minimal: assistantText.reasoningMinimal,
    low: assistantText.reasoningLow,
    medium: assistantText.reasoningMedium,
    high: assistantText.reasoningHigh,
    xhigh: assistantText.reasoningXHigh,
    max: assistantText.reasoningMax,
  });
}

const PERMISSION_TIERS: readonly PermissionMode[] = ["read_only", "standard", "full_access"];

function permissionTierMeta(mode: PermissionMode) {
  switch (mode) {
    case "read_only":
      return {
        icon: Eye,
        label: assistantText.permissionReadOnly,
        description: assistantText.permissionReadOnlyDescription,
        warning: false,
      };
    case "full_access":
      return {
        icon: ShieldAlert,
        label: assistantText.permissionFullAccess,
        description: assistantText.permissionFullAccessDescription,
        warning: true,
      };
    default:
      return {
        icon: Shield,
        label: assistantText.permissionStandard,
        description: assistantText.permissionStandardDescription,
        warning: false,
      };
  }
}

function ComposerPermissionPicker({
  permissionMode,
  status,
  saving,
  disabled,
  onSelect,
  onRetry,
}: {
  permissionMode?: PermissionMode;
  status: "loading" | "error" | "loaded";
  saving: boolean;
  disabled?: boolean;
  onSelect: (mode: PermissionMode) => void;
  onRetry: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [tipOpen, setTipOpen] = useState(false);

  if (status !== "loaded" || !permissionMode) {
    const isError = status === "error";
    const statusLabel = isError ? assistantText.permissionLoadFailed : assistantText.loading;
    const label = formatMessage(assistantText.permissionTooltip, { label: statusLabel });
    return (
      <Tip content={label} open={tipOpen} onOpenChange={setTipOpen}>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          disabled={disabled || !isError}
          aria-label={label}
          data-composer-permission=""
          data-status={status}
          data-value=""
          onClick={isError ? onRetry : undefined}
          className={cn(
            "h-7 w-7",
            isError ? "text-destructive hover:text-destructive" : "text-muted-foreground",
          )}
        >
          {isError ? (
            <RotateCw className="size-3.5" aria-hidden />
          ) : (
            <Loader2 className="size-3.5 animate-spin" aria-hidden />
          )}
        </Button>
      </Tip>
    );
  }

  const current = permissionTierMeta(permissionMode);
  const CurrentIcon = current.icon;
  const currentTooltip = formatMessage(assistantText.permissionTooltip, { label: current.label });

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) setTipOpen(false);
      }}
    >
      <Tip
        content={currentTooltip}
        open={open ? false : tipOpen}
        onOpenChange={(next) => setTipOpen(open ? false : next)}
      >
        <PopoverTrigger asChild>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={disabled}
            aria-label={currentTooltip}
            aria-expanded={open}
            aria-haspopup="menu"
            data-composer-permission=""
            data-status={status}
            data-value={permissionMode}
            className={cn(
              "h-7 w-7",
              current.warning
                ? "text-warning hover:text-warning"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            <CurrentIcon className="size-3.5" aria-hidden />
          </Button>
        </PopoverTrigger>
      </Tip>
      <PopoverContent side="top" align="start" className="w-72 p-1">
        <p className="px-2 py-1 text-[11px] font-medium text-faint">{assistantText.permissionMode}</p>
        <div role="menu" aria-label={assistantText.permissionMode} className="space-y-0.5">
          {PERMISSION_TIERS.map((tier) => {
            const meta = permissionTierMeta(tier);
            const TierIcon = meta.icon;
            const selected = permissionMode === tier;
            return (
              <button
                key={tier}
                type="button"
                role="menuitemradio"
                disabled={saving}
                aria-checked={selected}
                onClick={() => {
                  setOpen(false);
                  if (tier !== permissionMode) onSelect(tier);
                }}
                className={cn(
                  "flex w-full items-start gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors outline-none hover:bg-accent",
                  selected && "bg-accent/70",
                )}
              >
                <TierIcon
                  className={cn(
                    "mt-0.5 size-3.5 shrink-0",
                    meta.warning ? "text-warning" : "text-muted-foreground",
                  )}
                  aria-hidden
                />
                <span className="min-w-0 flex-1">
                  <span className="flex items-center justify-between gap-2">
                    <span className={cn("font-medium", meta.warning ? "text-warning" : "text-foreground")}>
                      {meta.label}
                    </span>
                    {selected && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
                  </span>
                  <span className="mt-0.5 block text-[11px] leading-snug text-muted-foreground">
                    {meta.description}
                  </span>
                </span>
              </button>
            );
          })}
        </div>
      </PopoverContent>
    </Popover>
  );
}

function ComposerModelReasoningPicker({
  open,
  onOpenChange,
  explicitModelID,
  defaultModelID,
  reasoning,
  fastMode,
  explicitSelection,
  defaultSelection,
  providerProtocols,
  modelMetaLoaded,
  savingModel,
  disabled,
  onSelectModel,
  onSelectReasoning,
  onSelectFastMode,
}: {
  open: boolean;
  onOpenChange: (next: boolean) => void;
  explicitModelID: string;
  defaultModelID: string;
  reasoning: ReasoningPreference;
  fastMode: boolean;
  explicitSelection: ResolvedModelSelection;
  defaultSelection: ResolvedModelSelection;
  providerProtocols: ReadonlyMap<string, string>;
  modelMetaLoaded: boolean;
  savingModel: boolean;
  disabled?: boolean;
  onSelectModel: (modelID: string) => void;
  onSelectReasoning: (level: ReasoningPreference) => void;
  onSelectFastMode: (fast: boolean) => void;
}) {
  const [tipOpen, setTipOpen] = useState(false);
  const listboxID = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const listboxRef = useRef<ModelListboxHandle>(null);

  const explicitEntry = explicitSelection.selectedEntry;
  const legacyExplicitMatch = explicitSelection.legacyMatch;
  const defaultEntry = defaultSelection.selectedEntry;
  const legacyDefaultMatch = defaultSelection.legacyMatch;

  const effectiveModelID = explicitModelID || defaultModelID;
  const effectiveSelection = explicitModelID ? explicitSelection : defaultSelection;
  const effectiveEntry = effectiveSelection.selectedEntry;
  const effectiveLegacy = effectiveSelection.legacyMatch;
  const effectiveModelInfo = effectiveSelection.effectiveEntry?.info;
  const effectiveProtocol = effectiveSelection.effectiveEntry
    ? providerProtocols.get(effectiveSelection.effectiveEntry.providerID)
    : undefined;

  const effectiveThinking = effectiveSelection.effectiveEntry
    ? Boolean(effectiveSelection.effectiveEntry.info.thinking)
    : undefined;

  const supportsFastMode = Boolean(effectiveSelection.effectiveEntry?.info.fast);

  const supportedReasoningLevels = useMemo<readonly WireReasoningLevel[]>(() => {
    if (effectiveThinking === false) return [];
    if (effectiveModelInfo) return normalizeModelReasoningLevels(effectiveModelInfo);
    return DEFAULT_ASSUMED_REASONING_LEVELS;
  }, [effectiveThinking, effectiveModelInfo]);

  const reasoningOptions = useMemo<readonly ReasoningPreference[]>(
    () => ["", ...supportedReasoningLevels],
    [supportedReasoningLevels],
  );
  const isReasoningAssumed = Boolean(
    effectiveThinking && effectiveModelInfo?.assumed?.includes("reasoningLevels"),
  );
  const isUnlistedReasoning = Boolean(
    reasoning &&
      effectiveThinking &&
      supportedReasoningLevels.length > 0 &&
      !supportedReasoningLevels.includes(reasoning as WireReasoningLevel),
  );
  const fittedReasoning: ReasoningPreference = isUnlistedReasoning
    ? nearestReasoningLevel(reasoning, supportedReasoningLevels)
    : reasoning;
  const displayedReasoning: ReasoningPreference = fittedReasoning;

  const activeInputCaps = useMemo(
    () => (effectiveModelInfo ? effectiveInputModalities(effectiveModelInfo, effectiveProtocol) : null),
    [effectiveModelInfo, effectiveProtocol],
  );

  const isFollowingDefault = !explicitModelID;
  const defaultModelDisplay = defaultEntry?.prefixedName || legacyDefaultMatch?.displayName || defaultModelID;
  const unconfigured = modelMetaLoaded && !effectiveModelID;
  const triggerLabel = explicitModelID
    ? explicitEntry?.prefixedName || legacyExplicitMatch?.displayName || explicitModelID
    : defaultModelDisplay || (unconfigured ? assistantText.noModelConfigured : assistantText.loading);
  const followDefaultLabel = defaultModelDisplay
    ? formatMessage(assistantText.followDefaultModel, { model: defaultModelDisplay })
    : assistantText.defaultModel;
  const reasoningUnsupported = effectiveThinking === false;
  const showReasoningSuffix = Boolean(effectiveThinking && displayedReasoning);
  const showFastBadge = supportsFastMode && fastMode;

  const effectiveIconModelID = effectiveEntry?.rawModelID ?? effectiveLegacy?.rawModelID ?? effectiveModelID;
  const effectiveIconModelName = effectiveEntry?.displayName ?? effectiveLegacy?.displayName;
  const defaultIconModelID = defaultEntry?.rawModelID ?? legacyDefaultMatch?.rawModelID ?? defaultModelID;
  const defaultIconModelName = defaultEntry?.displayName ?? legacyDefaultMatch?.displayName;

  const defaultSearchText = [
    followDefaultLabel,
    assistantText.defaultModel,
    defaultModelID,
    defaultEntry?.rawModelID ?? legacyDefaultMatch?.rawModelID ?? "",
    defaultEntry?.displayName ?? legacyDefaultMatch?.displayName ?? "",
    defaultEntry?.prefixedName ?? "",
    defaultEntry?.providerName ?? "",
    defaultEntry?.providerID ?? "",
  ].join(" ");
  const hasDefaultOption =
    explicitSelection.visibleEntries.length > 0 || Boolean(defaultModelID) || Boolean(explicitModelID);

  const handleOpenChange = (next: boolean) => {
    onOpenChange(next);
    if (next) setTipOpen(false);
  };

  const selectModelOption = (nextID: string) => {
    if (savingModel) return;
    if (nextID !== explicitModelID) {
      onSelectModel(nextID);
    }
  };

  let tooltipContent: ReactNode;
  if (!effectiveEntry && !effectiveLegacy) {
    const id = explicitModelID || defaultModelID;
    tooltipContent = (
      <div className="space-y-0.5">
        {id ? (
          <div className="font-mono text-[11px]">{id}</div>
        ) : (
          <div>{unconfigured ? assistantText.noModelConfigured : assistantText.loading}</div>
        )}
        {isFollowingDefault && defaultModelDisplay && (
          <div className="text-[11px] opacity-75">{assistantText.usingInstanceDefault}</div>
        )}
      </div>
    );
  } else if (effectiveEntry) {
    const ctx = formatTokenCount(effectiveEntry.info.contextWindow);
    const caps: string[] = [];
    if (ctx) caps.push(ctx);
    if (effectiveEntry.info.thinking) caps.push(operationsControlsText.reasoning);
    if (activeInputCaps && activeInputCaps.modalities.length > 0) {
      caps.push(activeInputCaps.modalities.map(modalityLabel).join(assistantText.modalityListSeparator));
    }
    if (showFastBadge) caps.push(assistantText.fastMode);
    const tooltipID = effectiveModelID || effectiveEntry.id;
    tooltipContent = (
      <div className="space-y-0.5">
        <div className="font-medium">{effectiveEntry.prefixedName}</div>
        <div className="font-mono text-[11px] opacity-85">{tooltipID}</div>
        {caps.length > 0 && <div className="text-[11px] opacity-85">{caps.join(" · ")}</div>}
        {effectiveEntry.providerName && (
          <div className="text-[11px] opacity-75">{effectiveEntry.providerName}</div>
        )}
        {effectiveEntry.info.thinking && (
          <div className="text-[11px] opacity-85">
            {assistantText.reasoningEffort}: {reasoningLabel(displayedReasoning)}
          </div>
        )}
        {isFollowingDefault && (
          <div className="text-[11px] opacity-75">{assistantText.usingInstanceDefault}</div>
        )}
      </div>
    );
  } else if (effectiveLegacy) {
    const ctx = formatTokenCount(effectiveLegacy.info.contextWindow);
    const caps: string[] = [];
    if (ctx) caps.push(ctx);
    if (effectiveThinking) caps.push(operationsControlsText.reasoning);
    if (activeInputCaps && activeInputCaps.modalities.length > 0) {
      caps.push(activeInputCaps.modalities.map(modalityLabel).join(assistantText.modalityListSeparator));
    }
    if (showFastBadge) caps.push(assistantText.fastMode);
    const providers =
      effectiveSelection.matched?.kind === "legacy-bare"
        ? effectiveSelection.candidates.map((e) => e.providerName).filter(Boolean)
        : effectiveLegacy.providerName
          ? [effectiveLegacy.providerName]
          : [];
    tooltipContent = (
      <div className="space-y-0.5">
        <div className="font-medium">{effectiveLegacy.displayName}</div>
        <div className="font-mono text-[11px] opacity-85">{effectiveModelID}</div>
        {caps.length > 0 && <div className="text-[11px] opacity-85">{caps.join(" · ")}</div>}
        {providers.length > 0 && <div className="text-[11px] opacity-75">{providers.join(", ")}</div>}
        {effectiveThinking && (
          <div className="text-[11px] opacity-85">
            {assistantText.reasoningEffort}: {reasoningLabel(displayedReasoning)}
          </div>
        )}
        {isFollowingDefault && (
          <div className="text-[11px] opacity-75">{assistantText.usingInstanceDefault}</div>
        )}
      </div>
    );
  }

  const triggerAriaParts = [triggerLabel];
  if (showReasoningSuffix) triggerAriaParts.push(reasoningLabel(displayedReasoning));
  if (showFastBadge) triggerAriaParts.push(assistantText.fastMode);

  const effortStops: readonly EffortStop[] = reasoningOptions.map((level) => ({
    value: level,
    label: reasoningLabel(level),
  }));
  const effortLabelSizers: readonly string[] = [
    "—",
    assistantText.reasoningAuto,
    assistantText.reasoningOff,
    assistantText.reasoningMinimal,
    assistantText.reasoningLow,
    assistantText.reasoningMedium,
    assistantText.reasoningHigh,
    assistantText.reasoningXHigh,
    assistantText.reasoningMax,
  ];

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <Tip content={tooltipContent} open={open ? false : tipOpen} onOpenChange={(next) => setTipOpen(open ? false : next)}>
        <PopoverTrigger asChild>
          <Button
            ref={triggerRef}
            type="button"
            variant="ghost"
            size="sm"
            role="combobox"
            disabled={disabled}
            aria-expanded={open}
            aria-haspopup="listbox"
            aria-controls={open ? listboxID : undefined}
            aria-label={`${assistantText.model}: ${triggerAriaParts.join(" · ")}`}
            data-composer-model=""
            data-value={explicitModelID}
            data-reasoning={reasoning}
            data-fitted-reasoning={displayedReasoning}
            data-fast={showFastBadge ? "true" : "false"}
            className="inline-flex h-7 shrink min-w-0 max-w-full items-center gap-1.5 px-2 text-xs text-muted-foreground hover:text-foreground"
          >
            <ModelVendorIcon
              modelID={effectiveIconModelID}
              modelName={effectiveIconModelName}
              size={14}
              className="shrink-0 text-muted-foreground"
            />
            <span className="min-w-0 max-w-[150px] truncate text-foreground sm:max-w-[220px]">{triggerLabel}</span>
            {showReasoningSuffix && (
              <span data-composer-reasoning-suffix="" className="shrink-0 text-muted-foreground">
                · {reasoningLabel(displayedReasoning)}
              </span>
            )}
            {showFastBadge && (
              <Zap data-composer-fast-indicator="" className="size-3 shrink-0 text-foreground" aria-hidden />
            )}
            <ChevronDown className="size-3.5 shrink-0 opacity-60" aria-hidden />
          </Button>
        </PopoverTrigger>
      </Tip>
      <PopoverContent
        side="top"
        align="end"
        className="w-[min(24rem,90vw)] p-0"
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
          ariaLabel={assistantText.model}
          selection={explicitSelection}
          groupHeaderMode="always-multi-group"
          density="compact"
          selectionDisabled={savingModel}
          keepSearchFocus
          leadingOption={
            hasDefaultOption
              ? {
                  kind: "default",
                  key: "__default__",
                  searchText: defaultSearchText,
                  selected: isFollowingDefault,
                  content: (
                    <span className="flex min-w-0 items-center gap-2">
                      <ModelVendorIcon
                        modelID={defaultIconModelID}
                        modelName={defaultIconModelName}
                        size={14}
                        className="shrink-0 text-muted-foreground"
                      />
                      <span className="truncate text-muted-foreground">{followDefaultLabel}</span>
                    </span>
                  ),
                }
              : undefined
          }
          emptyState={(trimmedQuery) =>
            !trimmedQuery && unconfigured ? assistantText.noModelConfigured : operationsControlsText.noMatches
          }
          renderModelMeta={(entry) => {
            const badges = composerModelTextBadges(entry.info);
            const { modalities } = effectiveInputModalities(entry.info, providerProtocols.get(entry.providerID));
            return (
              <>
                {badges.map((badge) => (
                  <span
                    key={badge}
                    className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] leading-none font-normal text-muted-foreground tabular"
                  >
                    {badge}
                  </span>
                ))}
                {modalities.map((mod) => (
                  <span
                    key={mod}
                    data-modality-icon={mod}
                    title={modalityLabel(mod)}
                    className="inline-flex shrink-0 items-center text-muted-foreground"
                  >
                    <ModalityIcon modality={mod} className="size-3" />
                  </span>
                ))}
                {entry.info.fast && (
                  <span
                    data-fast-icon=""
                    title={assistantText.fastMode}
                    className="inline-flex shrink-0 items-center text-muted-foreground"
                  >
                    <Zap className="size-3" aria-hidden />
                  </span>
                )}
              </>
            );
          }}
          onSelect={selectModelOption}
          onClose={() => {
            onOpenChange(false);
            triggerRef.current?.focus();
          }}
        />
        {effectiveModelInfo && activeInputCaps && (
          <div
            data-active-model-capabilities=""
            className="flex items-center justify-between gap-2 border-t px-3 py-1.5 text-[11px] text-muted-foreground"
          >
            <span className="flex min-w-0 flex-wrap items-center gap-1.5">
              <span className="shrink-0">{assistantText.activeModelCapabilities}:</span>
              {activeInputCaps.modalities.length > 0 ? (
                activeInputCaps.modalities.map((mod) => (
                  <span
                    key={mod}
                    data-active-modality={mod}
                    className="inline-flex items-center gap-1 text-foreground"
                  >
                    <ModalityIcon modality={mod} className="size-3 shrink-0 text-muted-foreground" />
                    <span>{modalityLabel(mod)}</span>
                  </span>
                ))
              ) : (
                <span>{assistantText.modelTextOnly}</span>
              )}
            </span>
            {(supportsFastMode || formatTokenCount(effectiveModelInfo.contextWindow)) && (
              <span className="flex shrink-0 items-center gap-1.5">
                {supportsFastMode && (
                  <span
                    data-active-fast-capability=""
                    title={assistantText.fastMode}
                    aria-label={assistantText.fastMode}
                    className="inline-flex shrink-0 items-center text-muted-foreground"
                  >
                    <Zap className="size-3" aria-hidden />
                  </span>
                )}
                {formatTokenCount(effectiveModelInfo.contextWindow) && (
                  <span className="tabular">{formatTokenCount(effectiveModelInfo.contextWindow)}</span>
                )}
              </span>
            )}
          </div>
        )}
        <div data-composer-effort-footer="" className="border-t px-3 py-2">
          <div className="flex min-h-7 items-center gap-2.5">
            <EffortSlider
              stops={reasoningUnsupported ? [] : effortStops}
              value={reasoningUnsupported ? undefined : displayedReasoning}
              onValueChange={(next) => {
                const nextPref = next as ReasoningPreference;
                if (nextPref !== reasoning) onSelectReasoning(nextPref);
              }}
              ariaLabel={assistantText.reasoningEffort}
              emptyReason={reasoningUnsupported ? assistantText.reasoningUnsupported : undefined}
              labelSizers={effortLabelSizers}
              disabled={disabled || reasoningUnsupported}
              allowRecommit={isUnlistedReasoning}
            />
            <div
              data-composer-fast-slot=""
              className="grid shrink-0 [&>*]:col-start-1 [&>*]:row-start-1"
            >
              <span
                aria-hidden="true"
                className="pointer-events-none invisible inline-flex h-6 items-center gap-1 rounded-md border border-transparent px-2 text-xs font-medium whitespace-nowrap select-none"
              >
                <Zap className="size-3 shrink-0" aria-hidden />
                <span>{assistantText.fastChip}</span>
              </span>
              {supportsFastMode && (
                <Tip content={assistantText.fastModeTooltip}>
                  <button
                    type="button"
                    data-composer-fast-toggle=""
                    data-state={fastMode ? "on" : "off"}
                    aria-pressed={fastMode}
                    disabled={disabled}
                    onClick={() => onSelectFastMode(!fastMode)}
                    className={cn(
                      "inline-flex h-6 shrink-0 items-center justify-center gap-1 rounded-md border px-2 text-xs font-medium whitespace-nowrap transition-[color,background-color,border-color,box-shadow] outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50",
                      fastMode
                        ? "border-transparent bg-foreground/12 text-foreground hover:bg-foreground/16 dark:bg-foreground/16 dark:hover:bg-foreground/22"
                        : "border-input bg-transparent text-muted-foreground hover:bg-foreground/6 hover:text-foreground dark:hover:bg-accent/80",
                    )}
                  >
                    <Zap className="size-3 shrink-0" aria-hidden />
                    <span>{assistantText.fastChip}</span>
                  </button>
                </Tip>
              )}
            </div>
          </div>
          {isReasoningAssumed && (
            <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
              <Tip content={assistantText.reasoningAssumedTooltip}>
                <span
                  data-reasoning-assumed=""
                  tabIndex={0}
                  className="inline-flex shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] leading-none text-muted-foreground"
                >
                  {assistantText.reasoningAssumedBadge}
                </span>
              </Tip>
            </div>
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}

function useAssistantComposerConfig(enabled: boolean, sessionID?: string) {
  const queryClient = useQueryClient();
  const [savingModelCounts, setSavingModelCounts] = useState<Record<string, number>>({});
  const [patchQueueState, setPatchQueueState] = useState(() => ({
    queryClient,
    queue: new ResourcePatchQueue(queryClient),
  }));
  if (patchQueueState.queryClient !== queryClient) {
    setPatchQueueState({ queryClient, queue: new ResourcePatchQueue(queryClient) });
  }
  const patchQueue = patchQueueState.queue;

  const configQuery = useQuery({ ...chatConfigQuery(), enabled });
  const sessionQuery = useChatSession(enabled ? sessionID : undefined);
  const modelsRes = useQuery({ ...modelsQuery(), enabled });
  const providersRes = useQuery({ ...modelProvidersQuery(), enabled, retry: false });
  const settingsRes = useQuery({ ...businessSettingsQuery(), enabled });

  const config = enabled ? (configQuery.data ?? queryClient.getQueryData<ChatConfig>(chatKeys.config())) : undefined;
  const session = enabled && sessionID
    ? (sessionQuery.data ?? queryClient.getQueryData<ChatSession>(chatKeys.workspace(sessionID)))
    : undefined;
  const permissionMode: PermissionMode | undefined = resolveConfigPermission(config);
  const configStatus: "loading" | "error" | "loaded" = permissionMode ? "loaded" : configQuery.isError ? "error" : "loading";
  const modelMetaLoaded = enabled
    ? !configQuery.isPending && !modelsRes.isPending && !settingsRes.isPending && (!sessionID || !sessionQuery.isPending)
    : true;
  const models = useMemo(
    () => (enabled ? (modelsRes.data ?? queryClient.getQueryData<AvailableModel[]>(["models"]) ?? []) : []),
    [enabled, modelsRes.data, queryClient],
  );
  const providers = enabled
    ? (providersRes.data ?? queryClient.getQueryData<ModelProvider[]>(modelKeys.providers()))
    : undefined;
  const providerProtocols = useMemo(() => {
    const map = new Map<string, string>();
    for (const p of providers ?? []) {
      map.set(p.id, p.protocol);
    }
    return map;
  }, [providers]);

  const businessDefaultModelID = enabled ? (settingsRes.data?.defaultModelID ?? "") : "";
  const defaultModelID = enabled
    ? sessionID
      ? (config?.modelID || businessDefaultModelID)
      : businessDefaultModelID
    : "";
  const useSessionOverrides = Boolean(sessionID && session);
  const sessionHasModel = Boolean(session?.modelID);
  const explicitModelID = sessionID
    ? (session?.modelID ?? "")
    : (config?.modelID ?? "");
  const reasoning: ReasoningPreference = useSessionOverrides
    ? sessionHasModel
      ? ((session?.reasoning ?? "") as ReasoningPreference)
      : ((session?.reasoning || config?.reasoning || "") as ReasoningPreference)
    : ((config?.reasoning ?? "") as ReasoningPreference);
  const fastMode = useSessionOverrides
    ? sessionHasModel
      ? Boolean(session?.fastMode)
      : Boolean(session?.fastMode || config?.fastMode)
    : Boolean(config?.fastMode);

  const activeTargetKey = sessionID ? `session:${sessionID}` : "config";
  const savingModel = (savingModelCounts[activeTargetKey] ?? 0) > 0;

  function adjustSavingModel(targetKey: string, delta: 1 | -1) {
    setSavingModelCounts((prev) => {
      const nextCount = Math.max(0, (prev[targetKey] ?? 0) + delta);
      if (nextCount === 0) {
        if (!(targetKey in prev)) return prev;
        const next = { ...prev };
        delete next[targetKey];
        return next;
      }
      return { ...prev, [targetKey]: nextCount };
    });
  }

  function syncSessionListCache(targetSessionID: string, updated: ChatSession) {
    queryClient.setQueriesData<ChatSessionPages>(
      { queryKey: chatKeys.sessionsPrefix() },
      (current) => {
        if (!current?.pages.length) return current;
        let changed = false;
        const pages = current.pages.map((page) => ({
          ...page,
          items: page.items.map((item) => {
            if (item.id !== targetSessionID) return item;
            changed = true;
            return { ...item, ...updated };
          }),
        }));
        return changed ? { ...current, pages } : current;
      },
    );
  }

  function updateChatConfig(
    patch: Partial<Pick<ChatConfig, "modelID" | "reasoning" | "fastMode">>,
  ) {
    const tracksModel = "modelID" in patch;
    void patchQueue.enqueue<ChatConfig>({
      resourceKey: "config",
      queryKey: chatKeys.config(),
      patch,
      defaultBase: {
        modelID: "",
        reasoning: "",
        fastMode: false,
        recentMessages: 20,
        maxSteps: 32,
        timeoutSeconds: 1800,
      } as ChatConfig,
      isConfirmed: (existing): existing is ChatConfig => Boolean(existing?.permissionMode),
      onStart: tracksModel ? () => adjustSavingModel("config", 1) : undefined,
      onSettle: tracksModel ? () => adjustSavingModel("config", -1) : undefined,
      send: async (nextPatch) => {
        const updated = await unwrap<ChatConfig>(client.PUT("/api/v1/chat/config", { body: nextPatch }));
        return { ...updated, permissionMode: updated.permissionMode ?? "standard" };
      },
      onError: (e) => {
        toast.error(errorMessage(e));
      },
    });
  }

  function updateSessionOptions(
    targetSessionID: string,
    patch: Partial<Pick<ChatSession, "modelID" | "reasoning" | "fastMode">>,
  ) {
    const targetKey = `session:${targetSessionID}`;
    const tracksModel = "modelID" in patch;
    void patchQueue.enqueue<ChatSession>({
      resourceKey: targetKey,
      queryKey: chatKeys.workspace(targetSessionID),
      patch,
      defaultBase: { id: targetSessionID, content: "" },
      onStart: tracksModel ? () => adjustSavingModel(targetKey, 1) : undefined,
      onSettle: tracksModel ? () => adjustSavingModel(targetKey, -1) : undefined,
      send: (nextPatch) =>
        unwrap<ChatSession>(
          client.PUT("/api/v1/chat/sessions/{sessionID}", {
            params: { path: { sessionID: targetSessionID } },
            body: nextPatch,
          }),
        ),
      onSuccess: (updated) => syncSessionListCache(targetSessionID, updated),
      onError: (e) => {
        toast.error(errorMessage(e));
      },
    });
  }

  function updateModelOptions(patch: Partial<Pick<ChatSession, "modelID" | "reasoning" | "fastMode">>) {
    if (sessionID) {
      updateSessionOptions(sessionID, patch);
    } else {
      updateChatConfig(patch);
    }
  }

  return {
    models,
    providerProtocols,
    defaultModelID,
    explicitModelID,
    reasoning,
    fastMode,
    permissionMode,
    configStatus,
    modelMetaLoaded,
    savingModel,
    updateModelOptions,
    retryConfig: () => void configQuery.refetch(),
  };
}

export type ComposerQueueEditState = {
  id: string;
  draft: string;
};

export type ComposerQueueItem = {
  id: string;
  content: string;
  attachmentCount?: number;
  state?: "queued" | "sending" | "failed";
  error?: string;
};

function ComposerQueueTray({
  items,
  isRunning,
  stopping,
  actionDisabled = false,
  canSteer = true,
  editingItem,
  onStartEdit,
  onEditDraftChange,
  onCancelEdit,
  onEdit,
  onRemove,
  onSteer,
  onEditingChange,
}: {
  items: readonly ComposerQueueItem[];
  isRunning: boolean;
  stopping: boolean;
  actionDisabled?: boolean;
  canSteer?: boolean;
  editingItem?: ComposerQueueEditState | null;
  onStartEdit?: (id: string, initialDraft: string) => void;
  onEditDraftChange?: (draft: string) => void;
  onCancelEdit?: () => void;
  onEdit?: (id: string, content: string) => void;
  onRemove?: (id: string) => void;
  onSteer?: (id: string) => void;
  onEditingChange?: (editingID: string | null) => void;
}) {
  const controlled = editingItem !== undefined;
  const [localEditingID, setLocalEditingID] = useState<string | null>(null);
  const [localEditText, setLocalEditText] = useState("");
  const editInputRef = useRef<HTMLInputElement>(null);
  const focusOnEditRef = useRef(false);
  const onEditingChangeRef = useRef(onEditingChange);
  onEditingChangeRef.current = onEditingChange;

  const rawEditingID = controlled ? (editingItem?.id ?? null) : localEditingID;
  const activeEditingID = rawEditingID && items.some((item) => item.id === rawEditingID) ? rawEditingID : null;
  const currentDraft = controlled ? (editingItem?.draft ?? "") : localEditText;

  useEffect(() => {
    if (activeEditingID && focusOnEditRef.current) {
      focusOnEditRef.current = false;
      editInputRef.current?.focus();
    }
  }, [activeEditingID]);

  useEffect(() => {
    if (controlled) return;
    onEditingChangeRef.current?.(activeEditingID);
  }, [controlled, activeEditingID]);

  useEffect(() => {
    if (controlled) return;
    return () => {
      onEditingChangeRef.current?.(null);
    };
  }, [controlled]);

  if (items.length === 0) return null;

  function beginEdit(item: ComposerQueueItem) {
    focusOnEditRef.current = true;
    if (controlled) {
      onStartEdit?.(item.id, item.content);
    } else {
      setLocalEditingID(item.id);
      setLocalEditText(item.content);
    }
  }

  function updateDraft(next: string) {
    if (controlled) {
      onEditDraftChange?.(next);
    } else {
      setLocalEditText(next);
    }
  }

  function cancelEdit() {
    if (controlled) {
      onCancelEdit?.();
    } else {
      setLocalEditingID(null);
    }
  }

  function commitEdit(id: string) {
    const trimmed = currentDraft.trim();
    if (trimmed) onEdit?.(id, trimmed);
    if (!controlled) {
      setLocalEditingID(null);
    }
  }

  return (
    <div
      data-composer-queue-tray=""
      className="mx-3 -mb-2.5 flex flex-col gap-0.5 rounded-t-[10px] border border-b-0 border-border bg-muted px-2 pt-1.5 pb-4 pl-3"
    >
      <div className="h-5 text-xs text-faint tabular">
        {formatMessage(assistantText.queuedCount, { count: items.length })}
      </div>
      {items.map((item) => {
        const isEditing = activeEditingID === item.id;
        const isSending = item.state === "sending";
        const isFailed = item.state === "failed";
        const steerDisabled = actionDisabled || stopping || isSending || (isRunning && !canSteer);
        if (isEditing) {
          return (
            <div key={item.id} data-queue-item={item.id} className="flex items-center gap-2 py-1">
              <Input
                ref={editInputRef}
                type="text"
                aria-label={assistantText.editQueuedMessage}
                value={currentDraft}
                onChange={(e) => updateDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                    e.preventDefault();
                    commitEdit(item.id);
                  } else if (e.key === "Escape") {
                    e.preventDefault();
                    cancelEdit();
                  }
                }}
                className="h-[30px] flex-1 bg-card text-[13px]"
              />
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={cancelEdit}
                className="h-7 px-2.5 text-xs text-muted-foreground"
              >
                {assistantText.cancel}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={!currentDraft.trim()}
                onClick={() => commitEdit(item.id)}
                className="h-7 px-3 text-xs"
              >
                {assistantText.save}
              </Button>
            </div>
          );
        }
        return (
          <div
            key={item.id}
            data-queue-item={item.id}
            data-queue-state={item.state ?? "queued"}
            className="flex min-h-8 items-center gap-1.5 py-0.5"
          >
            <div className="min-w-0 flex-1">
              <span className="line-clamp-2 block text-[13px] leading-normal text-foreground">
                {item.content || (item.attachmentCount ? `[${item.attachmentCount}]` : "")}
              </span>
              {isFailed && item.error && (
                <span
                  role="alert"
                  title={item.error}
                  className="mt-0.5 flex items-center gap-1 truncate text-[11px] text-destructive"
                >
                  <AlertTriangle className="size-3 shrink-0" aria-hidden />
                  <span className="truncate">{item.error}</span>
                </span>
              )}
            </div>
            {Boolean(item.attachmentCount) && item.content && (
              <span className="inline-flex shrink-0 items-center gap-0.5 text-[11px] text-faint tabular">
                <Paperclip className="size-3" aria-hidden />
                {item.attachmentCount}
              </span>
            )}
            {onEdit && (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                disabled={isSending}
                aria-label={assistantText.edit}
                title={assistantText.edit}
                onClick={() => beginEdit(item)}
                className="size-[26px] shrink-0 text-muted-foreground hover:bg-active hover:text-foreground"
              >
                <Pencil className="size-3" aria-hidden />
              </Button>
            )}
            {onRemove && (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                disabled={isSending}
                aria-label={assistantText.delete}
                title={assistantText.delete}
                onClick={() => onRemove(item.id)}
                className="size-[26px] shrink-0 text-muted-foreground hover:bg-active hover:text-foreground"
              >
                <Trash2 className="size-3" aria-hidden />
              </Button>
            )}
            {onSteer && (
              <button
                type="button"
                disabled={steerDisabled}
                title={isRunning ? formatMessage(assistantText.steerNowTip, { mod: modKeyLabel() }) : isFailed ? assistantText.retry : assistantText.send}
                onClick={() => onSteer(item.id)}
                className="inline-flex h-[26px] shrink-0 items-center gap-1.5 rounded-[7px] border border-border bg-card px-2 text-xs text-foreground transition-colors hover:bg-background disabled:opacity-50"
              >
                {isSending ? (
                  <Loader2 className="size-3 animate-spin" aria-hidden />
                ) : isFailed && !isRunning ? (
                  <RotateCw className="size-3" aria-hidden />
                ) : (
                  <ArrowRightToLine className="size-3" aria-hidden />
                )}
                <span>{isRunning ? assistantText.steer : isFailed ? assistantText.retry : assistantText.send}</span>
              </button>
            )}
          </div>
        );
      })}
    </div>
  );
}

export type ComposerBoxProps = {
  value: string;
  onChange: (value: string) => void;
  onSubmit: () => void;
  onQueue?: () => void;
  onSteer?: () => void;
  onStop?: () => void;
  disabled?: boolean;
  isRunning?: boolean;
  stopping?: boolean;
  canStop?: boolean;
  canSubmit?: boolean;
  canQueue?: boolean;
  canSteer?: boolean;
  queueActionDisabled?: boolean;
  placeholder: string;
  ariaLabel: string;
  attachments?: readonly ComposerAttachment[];
  attachmentsDisabled?: boolean;
  attaching?: boolean;
  onAttachClick?: () => void;
  onRemoveAttachment?: (localID: string) => void;
  onRetryAttachment?: (localID: string) => void;
  onPaste?: (event: ClipboardEvent<HTMLElement>) => void;
  onDrop?: (event: DragEvent<HTMLElement>) => void;
  assistantMode?: boolean;
  sessionID?: string;
  permissionMode?: PermissionMode;
  onPermissionModeChange?: (mode: PermissionMode) => void;
  queue?: readonly ComposerQueueItem[];
  editingQueueItem?: ComposerQueueEditState | null;
  onStartEditQueueItem?: (id: string, initialDraft: string) => void;
  onChangeEditQueueDraft?: (draft: string) => void;
  onCancelEditQueueItem?: () => void;
  onEditQueueItem?: (id: string, content: string) => void;
  onRemoveQueueItem?: (id: string) => void;
  onSteerQueueItem?: (id: string) => void;
  onQueueEditingChange?: (editingID: string | null) => void;
  suggestion?: string;
  quote?: ReactNode;
  attachmentStrip?: ReactNode;
  onEscape?: () => void;
  submitLabel?: string;
  notice?: ReactNode;
  className?: string;
};

/**
 * ComposerBox is the reusable single-border auto-sizing message composer. The outer container owns
 * the sole 1px border and focus ring while the inner textarea remains transparent, borderless,
 * ringless, and IME-safe.
 */
export function ComposerBox({
  value,
  onChange,
  onSubmit,
  onQueue,
  onSteer,
  onStop,
  disabled = false,
  isRunning = false,
  stopping = false,
  canStop = false,
  canSubmit = false,
  canQueue = true,
  canSteer = true,
  queueActionDisabled = false,
  placeholder,
  ariaLabel,
  attachments = [],
  attachmentsDisabled = false,
  attaching = false,
  onAttachClick,
  onRemoveAttachment,
  onRetryAttachment,
  onPaste,
  onDrop,
  assistantMode = false,
  sessionID,
  permissionMode,
  onPermissionModeChange,
  queue = [],
  editingQueueItem,
  onStartEditQueueItem,
  onChangeEditQueueDraft,
  onCancelEditQueueItem,
  onEditQueueItem,
  onRemoveQueueItem,
  onSteerQueueItem,
  onQueueEditingChange,
  suggestion,
  quote,
  attachmentStrip,
  onEscape,
  submitLabel,
  notice,
  className,
}: ComposerBoxProps) {
  useLocale();
  const inputID = useId();
  const suggestionHintID = useId();
  const editorRef = useRef<AssistantPromptEditorHandle>(null);
  const isComposingRef = useRef(false);
  const [isComposing, setIsComposing] = useState(false);
  const lastCompositionEndAt = useRef<number | null>(null);
  const [dropActive, setDropActive] = useState(false);
  const [modelPickerOpen, setModelPickerOpen] = useState(false);
  const [localPermissionMode, setLocalPermissionMode] = useState<PermissionMode | undefined>(undefined);

  const assistantConfig = useAssistantComposerConfig(assistantMode, sessionID);
  const resolvedPermissionMode = permissionMode ?? localPermissionMode ?? assistantConfig.permissionMode;
  const resolvedPermissionStatus: "loading" | "error" | "loaded" = resolvedPermissionMode
    ? "loaded"
    : assistantConfig.configStatus;

  const handleSelectPermission = (nextMode: PermissionMode) => {
    if (onPermissionModeChange) {
      onPermissionModeChange(nextMode);
    } else {
      setLocalPermissionMode(nextMode);
    }
  };

  const allExpandedModels = useMemo(
    () => (assistantMode ? expandAvailableModels(assistantConfig.models) : []),
    [assistantMode, assistantConfig.models],
  );
  const explicitModelSelection = useMemo(
    () => resolveModelSelection(allExpandedModels, assistantConfig.explicitModelID, "auto-routable-chat"),
    [allExpandedModels, assistantConfig.explicitModelID],
  );
  const defaultModelSelection = useMemo(
    () => resolveModelSelection(allExpandedModels, assistantConfig.defaultModelID, "auto-routable-chat"),
    [allExpandedModels, assistantConfig.defaultModelID],
  );
  const activeModelResolved = useMemo(() => {
    if (!assistantMode) return { info: undefined as ModelInfo | undefined, protocol: undefined as string | undefined };
    const effectiveSelection = assistantConfig.explicitModelID
      ? explicitModelSelection
      : defaultModelSelection;
    const entry = effectiveSelection.effectiveEntry;
    if (!entry) return { info: undefined, protocol: undefined };
    return {
      info: entry.info,
      protocol: assistantConfig.providerProtocols.get(entry.providerID),
    };
  }, [
    assistantMode,
    assistantConfig.explicitModelID,
    explicitModelSelection,
    defaultModelSelection,
    assistantConfig.providerProtocols,
  ]);

  const {
    autocompleteListID,
    activeOptionID,
    autocomplete,
    metadataLookup,
    handleProseTriggerChange,
    handleSelectAutocomplete,
    handleAutocompleteKeyDown,
    setBlurHidden,
  } = usePromptAutocomplete({
    enabled: assistantMode && !disabled,
    editorRef,
  });

  const showGhostSuggestion = Boolean(
    assistantMode &&
      suggestion &&
      !disabled &&
      !isRunning &&
      !value &&
      !isComposing &&
      !autocomplete.visible &&
      !autocomplete.pending,
  );

  function acceptSuggestion() {
    if (!suggestion || disabled) return;
    if (editorRef.current) {
      editorRef.current.setText(suggestion);
      editorRef.current.focus();
    } else {
      onChange(suggestion);
    }
  }

  function handleSharedKeyDown(event: {
    key: string;
    shiftKey: boolean;
    ctrlKey: boolean;
    metaKey: boolean;
    altKey: boolean;
    keyCode: number;
    isComposing: boolean;
    timeStamp: number;
    preventDefault: () => void;
    stopPropagation: () => void;
  }): boolean {
    const recentlyCommittedIME =
      lastCompositionEndAt.current !== null &&
      Math.abs(event.timeStamp - lastCompositionEndAt.current) < 50;
    const inIME =
      isComposingRef.current ||
      event.isComposing ||
      event.keyCode === 229 ||
      recentlyCommittedIME;

    if (inIME) {
      if (event.key === "Enter" && !event.shiftKey && recentlyCommittedIME) {
        event.preventDefault();
        return true;
      }
      return false;
    }

    if (handleAutocompleteKeyDown(event)) {
      return true;
    }

    const plainModifier = !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey;
    if (showGhostSuggestion && plainModifier && (event.key === "Tab" || event.key === "ArrowRight")) {
      event.preventDefault();
      acceptSuggestion();
      return true;
    }

    if (event.key === "Escape" && onEscape) {
      onEscape();
      return true;
    }
    if (event.key !== "Enter" || event.shiftKey) return false;
    event.preventDefault();
    if (isRunning) {
      if (!canSubmit) return true;
      if (event.metaKey || event.ctrlKey) {
        if (!stopping && canSteer) onSteer?.();
      } else if (canQueue) {
        (onQueue ?? onSteer)?.();
      }
    } else if (canSubmit) {
      onSubmit();
    }
    return true;
  }

  function handleKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    handleSharedKeyDown({
      key: event.key,
      shiftKey: event.shiftKey,
      ctrlKey: event.ctrlKey,
      metaKey: event.metaKey,
      altKey: event.altKey,
      keyCode: event.keyCode,
      isComposing: event.nativeEvent.isComposing,
      timeStamp: event.nativeEvent.timeStamp,
      preventDefault: () => event.preventDefault(),
      stopPropagation: () => event.stopPropagation(),
    });
  }

  function handleEditorKeyDown(event: globalThis.KeyboardEvent): boolean {
    return handleSharedKeyDown({
      key: event.key,
      shiftKey: event.shiftKey,
      ctrlKey: event.ctrlKey,
      metaKey: event.metaKey,
      altKey: event.altKey,
      keyCode: event.keyCode,
      isComposing: event.isComposing,
      timeStamp: event.timeStamp,
      preventDefault: () => event.preventDefault(),
      stopPropagation: () => event.stopPropagation(),
    });
  }

  const attachTooltipText = assistantMode
    ? attachButtonTooltip(activeModelResolved.info, activeModelResolved.protocol)
    : t("AssistantAttach");

  const attachButton = onAttachClick ? (
    <Button
      type="button"
      variant="ghost"
      size="icon-sm"
      aria-label={t("AssistantAttach")}
      title={assistantMode ? undefined : t("AssistantAttach")}
      disabled={disabled}
      loading={attaching}
      onClick={onAttachClick}
      className="h-7 w-7 text-muted-foreground hover:text-foreground"
    >
      <Paperclip className="size-3.5" aria-hidden />
    </Button>
  ) : null;

  const showRunningDraftActions = Boolean(assistantMode && isRunning && canSubmit && (onQueue || onSteer));

  const footerContent = (
    <div data-composer-footer="" className="flex min-w-0 items-center justify-between gap-2 px-2 pt-1 pb-2">
      <div className="flex shrink-0 items-center gap-1">
        {attachButton && (assistantMode ? <Tip content={attachTooltipText}>{attachButton}</Tip> : attachButton)}
        {assistantMode && (
          <ComposerPermissionPicker
            permissionMode={resolvedPermissionMode}
            status={resolvedPermissionStatus}
            saving={false}
            disabled={disabled}
            onSelect={handleSelectPermission}
            onRetry={assistantConfig.retryConfig}
          />
        )}
      </div>
      <div className="flex min-w-0 flex-1 items-center justify-end gap-1.5">
        {assistantMode && (
          <ComposerModelReasoningPicker
            open={modelPickerOpen}
            onOpenChange={setModelPickerOpen}
            explicitModelID={assistantConfig.explicitModelID}
            defaultModelID={assistantConfig.defaultModelID}
            reasoning={assistantConfig.reasoning}
            fastMode={assistantConfig.fastMode}
            explicitSelection={explicitModelSelection}
            defaultSelection={defaultModelSelection}
            providerProtocols={assistantConfig.providerProtocols}
            modelMetaLoaded={assistantConfig.modelMetaLoaded}
            savingModel={assistantConfig.savingModel}
            disabled={disabled}
            onSelectModel={(modelID) => assistantConfig.updateModelOptions({ modelID })}
            onSelectReasoning={(reasoning) => assistantConfig.updateModelOptions({ reasoning })}
            onSelectFastMode={(fastMode) => assistantConfig.updateModelOptions({ fastMode })}
          />
        )}
        {showRunningDraftActions ? (
          <>
            {onSteer && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                title={formatMessage(assistantText.steerNowTip, { mod: modKeyLabel() })}
                disabled={disabled || stopping || !canSteer}
                onClick={() => onSteer()}
                className="h-7 shrink-0 gap-1 rounded-lg px-2.5 text-xs"
              >
                <ArrowRightToLine className="size-3" aria-hidden />
                <span>{assistantText.steer}</span>
              </Button>
            )}
            <Button
              type="button"
              size="sm"
              title={assistantText.queueTip}
              disabled={disabled || !canQueue}
              onClick={() => (onQueue ?? onSteer)?.()}
              className="h-7 shrink-0 rounded-lg px-2.5 text-xs"
            >
              {assistantText.queue}
            </Button>
          </>
        ) : isRunning ? (
          stopping ? (
            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled
              data-composer-stopping=""
              className="h-7 shrink-0 gap-1.5 rounded-lg px-2.5 text-xs text-muted-foreground"
            >
              <Loader2 className="size-3 animate-spin" aria-hidden />
              <span>{assistantText.stopping}</span>
            </Button>
          ) : (
            <Button
              type="button"
              size="icon-sm"
              aria-label={assistantText.stopReply}
              title={assistantText.stopReply}
              disabled={!canStop}
              onClick={(event) => {
                if (event.detail > 1) return;
                onStop?.();
              }}
              className="h-7 w-7 shrink-0 rounded-lg"
            >
              <Square className="size-3 fill-current" aria-hidden />
            </Button>
          )
        ) : (
          <Button
            type="submit"
            size="icon-sm"
            aria-label={submitLabel ?? assistantText.send}
            title={submitLabel ?? assistantText.send}
            disabled={disabled || !canSubmit}
            className="h-7 w-7 shrink-0 rounded-lg"
          >
            <ArrowUp className="size-4" aria-hidden />
          </Button>
        )}
      </div>
    </div>
  );

  const attachmentStripNode =
    onRemoveAttachment && onRetryAttachment ? (
      <AttachmentStrip
        items={attachments}
        disabled={disabled || attachmentsDisabled}
        onRemove={onRemoveAttachment}
        onRetry={onRetryAttachment}
        modelInfo={assistantMode ? activeModelResolved.info : undefined}
        modelProtocol={assistantMode ? activeModelResolved.protocol : undefined}
        onChangeModel={assistantMode && !disabled ? () => setModelPickerOpen(true) : undefined}
      />
    ) : null;

  const shellInner = (
    <>
      {autocomplete.status !== "hidden" && autocomplete.mode && (
        <ComposerAutocompleteMenu
          listboxID={autocompleteListID}
          mode={autocomplete.mode}
          status={autocomplete.status}
          botItems={autocomplete.botItems}
          pluginItems={autocomplete.pluginItems}
          directoryItems={autocomplete.directoryItems}
          excludedChannels={autocomplete.excludedChannels}
          libraryItems={autocomplete.libraryItems}
          skillItems={autocomplete.skillItems}
          flatItems={autocomplete.flatItems}
          activeIndex={autocomplete.activeIndex}
          onHoverIndex={autocomplete.setActiveIndex}
          onSelect={handleSelectAutocomplete}
        />
      )}
      {quote}
      {attachmentStrip}
      {attachmentStripNode}
      <label htmlFor={inputID} className="sr-only">
        {ariaLabel}
      </label>
      {assistantMode ? (
        <div className="relative">
          <Suspense
            fallback={
              <div
                aria-hidden="true"
                className="block min-h-[3.25rem] w-full px-3 pt-2.5 pb-1.5 text-sm leading-6 text-muted-foreground"
              />
            }
          >
            <LazyAssistantPromptEditor
              id={inputID}
              ref={editorRef}
              value={value}
              onChange={onChange}
              onTriggerChange={handleProseTriggerChange}
              onKeyDown={handleEditorKeyDown}
              onCompositionStart={() => {
                isComposingRef.current = true;
                setIsComposing(true);
              }}
              onCompositionEnd={(event) => {
                isComposingRef.current = false;
                setIsComposing(false);
                lastCompositionEndAt.current = event.timeStamp;
              }}
              onFocus={() => setBlurHidden(false)}
              onBlur={() => setBlurHidden(true)}
              onPaste={onPaste}
              onDragOver={(event) => {
                if (event.dataTransfer.types.includes("Files")) {
                  event.preventDefault();
                  setDropActive(true);
                }
              }}
              onDragLeave={() => setDropActive(false)}
              onDrop={(event) => {
                setDropActive(false);
                onDrop?.(event);
              }}
              disabled={disabled}
              placeholder={showGhostSuggestion ? "" : placeholder}
              ariaLabel={ariaLabel}
              ariaControls={autocomplete.visible ? autocompleteListID : undefined}
              ariaActiveDescendant={activeOptionID}
              ariaDescribedBy={showGhostSuggestion ? suggestionHintID : undefined}
              metadataLookup={metadataLookup}
            />
          </Suspense>
          {showGhostSuggestion && suggestion && (
            <>
              <span id={suggestionHintID} className="sr-only">
                {formatMessage(assistantText.suggestionScreenReaderHint, { text: suggestion })}
              </span>
              <div
                aria-hidden="true"
                data-composer-ghost-suggestion=""
                className="pointer-events-none absolute inset-x-3 top-2.5 text-sm leading-6 text-faint motion-safe:animate-in motion-safe:fade-in-0 motion-safe:duration-300"
              >
                <span>{suggestion}</span>
                <button
                  type="button"
                  tabIndex={-1}
                  data-composer-ghost-tab=""
                  title={assistantText.acceptSuggestion}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={acceptSuggestion}
                  className="pointer-events-auto ml-2 inline-flex align-[1px] border-0 bg-transparent p-0"
                >
                  <kbd className="rounded-[4px] border border-border border-b-[1.5px] bg-card px-1.5 font-sans text-[11px] leading-4 text-muted-foreground">
                    Tab
                  </kbd>
                </button>
              </div>
            </>
          )}
        </div>
      ) : (
        <textarea
          id={inputID}
          data-composer-input=""
          rows={2}
          disabled={disabled}
          aria-label={ariaLabel}
          placeholder={placeholder}
          value={value}
          onChange={(event) => onChange(event.target.value)}
          onFocus={() => setBlurHidden(false)}
          onBlur={() => setBlurHidden(true)}
          onCompositionStart={() => {
            isComposingRef.current = true;
            setIsComposing(true);
          }}
          onCompositionEnd={(event) => {
            isComposingRef.current = false;
            setIsComposing(false);
            lastCompositionEndAt.current = event.nativeEvent.timeStamp;
          }}
          onKeyDown={handleKeyDown}
          onPaste={(event) => onPaste?.(event)}
          onDragOver={(event) => {
            if (event.dataTransfer.types.includes("Files")) {
              event.preventDefault();
              setDropActive(true);
            }
          }}
          onDragLeave={() => setDropActive(false)}
          onDrop={(event) => {
            setDropActive(false);
            onDrop?.(event);
          }}
          className="block h-auto w-full resize-none border-0 bg-transparent px-3 pt-2.5 pb-1.5 text-sm leading-6 text-foreground [box-shadow:none] outline-none field-sizing-content [min-block-size:1.5lh] [max-block-size:10lh] placeholder:text-muted-foreground focus:border-0 focus:outline-none focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-50"
        />
      )}
      {footerContent}
    </>
  );

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        if (isRunning) {
          if (canSubmit && canQueue) (onQueue ?? onSteer)?.();
        } else if (canSubmit) {
          onSubmit();
        }
      }}
      className={cn("w-full", className)}
    >
      {notice}
      {assistantMode && queue.length > 0 && (
        <ComposerQueueTray
          items={queue}
          isRunning={isRunning}
          stopping={stopping}
          actionDisabled={queueActionDisabled}
          canSteer={canSteer}
          editingItem={editingQueueItem}
          onStartEdit={onStartEditQueueItem}
          onEditDraftChange={onChangeEditQueueDraft}
          onCancelEdit={onCancelEditQueueItem}
          onEdit={onEditQueueItem}
          onRemove={onRemoveQueueItem}
          onSteer={onSteerQueueItem}
          onEditingChange={onQueueEditingChange}
        />
      )}
      <div
        data-composer-shell=""
        className={cn(
          "relative z-[1] rounded-[var(--radius-composer)] border border-border bg-card shadow-xs transition-[border-color,box-shadow] focus-within:border-primary/60 focus-within:ring-[3px] focus-within:ring-ring/25",
          dropActive && "border-primary bg-primary-soft/20",
        )}
      >
        {assistantMode ? <TooltipProvider delayDuration={300}>{shellInner}</TooltipProvider> : shellInner}
      </div>
    </form>
  );
}
