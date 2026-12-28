import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Lock } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import { inputErrors, type InputSchema } from "@/components/function-input";
import {
  hostPageLabel,
  SegmentedControl,
  slotLabel,
} from "@/components/plugins/plugin-ui-meta";
import { PluginConfigForm, type ConfigProblem } from "@/components/settings/plugin-config-form";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/display";
import { NativeSelect, Switch, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { trackInfoOf, usesDirectSourceUpdate, type PluginDetail } from "@/lib/plugin-helpers";
import {
  listReplacementCandidates,
  NATIVE_REPLACEMENT_SENTINEL,
  patchReplacementOrder,
  resolveReplacement,
} from "@/lib/plugin-replacements";
import {
  isActionMountAccepted,
  isPagePinned,
  isPanelMountAccepted,
  localizePluginTitle,
  pluginConfigQuery,
  pluginKeys,
  pluginListQuery,
  pluginSettingsQuery,
} from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

type SpotKind =
  | "menu"
  | "replace"
  | "channel.aside"
  | "entity.detail"
  | "message.menu"
  | "row.menu"
  | "default";

function PlacementThumb({ spot }: { spot: SpotKind }) {
  const spotStyle: Record<SpotKind, string> = {
    menu: "left-[4px] top-[32px] w-[10px] h-[5px]",
    replace: "left-[24px] top-[15px] right-[5px] bottom-[5px]",
    "channel.aside": "right-[4px] top-[5px] w-[18px] bottom-[5px]",
    "entity.detail": "left-[24px] right-[5px] bottom-[5px] h-[17px]",
    "message.menu": "left-[40px] top-[17px] w-[22px] h-[22px]",
    "row.menu": "right-[5px] top-[22px] w-[20px] h-[24px]",
    default: "left-[24px] top-[17px] w-[26px] h-[18px]",
  };
  return (
    <span
      aria-hidden="true"
      className="relative h-[54px] w-[84px] shrink-0 overflow-hidden rounded-control border border-border bg-background"
    >
      <span className="absolute inset-y-0 left-0 w-[18px] border-r border-border bg-sidebar" />
      <span className="absolute top-[6px] left-[4px] h-[3px] w-[10px] rounded-[2px] bg-border" />
      <span className="absolute top-[12px] left-[4px] h-[3px] w-[10px] rounded-[2px] bg-border" />
      <span className="absolute top-[7px] left-[24px] h-[4px] w-[22px] rounded-[2px] bg-border" />
      <span className={cn("absolute rounded-[2px] bg-foreground", spotStyle[spot])} />
    </span>
  );
}

function spotForSlot(slot: string): SpotKind {
  if (slot === "channel.aside") return "channel.aside";
  if (slot === "entity.detail" || slot === "record.detail") return "entity.detail";
  if (slot === "message.menu" || slot === "session.menu") return "message.menu";
  if (slot === "row.menu" || slot === "table.toolbar" || slot === "table.view") return "row.menu";
  return "default";
}

const WRITE_ONLY_MASK = "••••••••";

export type SettingsDraftState = {
  mode: "form" | "json";
  draft: Record<string, unknown> | null;
  jsonText: string | null;
  jsonInvalid: boolean;
  fieldProblems: Record<string, ConfigProblem>;
  resetEpoch: number;
};

export const INITIAL_SETTINGS_DRAFT: SettingsDraftState = {
  mode: "form",
  draft: null,
  jsonText: null,
  jsonInvalid: false,
  fieldProblems: {},
  resetEpoch: 0,
};

function redactWriteOnlyForJson(
  value: unknown,
  schema: InputSchema | undefined,
): unknown {
  if (!schema || typeof value !== "object" || value === null || Array.isArray(value)) {
    return value;
  }
  const obj = value as Record<string, unknown>;
  const props = schema.properties ?? {};
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(obj)) {
    const prop = props[k];
    if (prop?.writeOnly) {
      out[k] = typeof v === "string" && v !== "" ? WRITE_ONLY_MASK : v;
    } else if (prop?.type === "object" && prop.properties && typeof v === "object" && v !== null && !Array.isArray(v)) {
      out[k] = redactWriteOnlyForJson(v, prop);
    } else {
      out[k] = v;
    }
  }
  return out;
}

function mergeWriteOnlyFromJson(
  parsed: unknown,
  current: unknown,
  schema: InputSchema | undefined,
): unknown {
  if (!schema || typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    return parsed;
  }
  const nextObj = parsed as Record<string, unknown>;
  const prevObj = (typeof current === "object" && current !== null && !Array.isArray(current)
    ? current
    : {}) as Record<string, unknown>;
  const props = schema.properties ?? {};
  const out: Record<string, unknown> = { ...nextObj };
  for (const [k, v] of Object.entries(nextObj)) {
    const prop = props[k];
    if (prop?.writeOnly) {
      if (v === WRITE_ONLY_MASK && k in prevObj) {
        out[k] = prevObj[k];
      }
    } else if (prop?.type === "object" && prop.properties && typeof v === "object" && v !== null && !Array.isArray(v)) {
      out[k] = mergeWriteOnlyFromJson(v, prevObj[k], prop);
    }
  }
  return out;
}

export function DetailSettingsTab({
  detail,
  scrollTarget,
  draftState,
  onDraftStateChange,
  onDirtyChange,
}: {
  detail: PluginDetail;
  scrollTarget?: string;
  draftState?: SettingsDraftState;
  onDraftStateChange?: (updater: (prev: SettingsDraftState) => SettingsDraftState) => void;
  onDirtyChange: (dirtyCount: number) => void;
}) {
  const locale = useLocale();
  const queryClient = useQueryClient();
  const placesRef = useRef<HTMLElement>(null);

  const configQuery = useQuery({
    ...pluginConfigQuery(detail.name),
    enabled: Boolean(detail.configurable),
  });
  const settingsQuery = useQuery(pluginSettingsQuery());
  const listQuery = useQuery(pluginListQuery(true));

  const [localState, setLocalState] = useState<SettingsDraftState>(INITIAL_SETTINGS_DRAFT);
  const state = draftState ?? localState;
  const updateState = onDraftStateChange ?? setLocalState;
  const { mode, draft, jsonText, jsonInvalid, fieldProblems, resetEpoch } = state;

  const [savingConfig, setSavingConfig] = useState(false);
  const [busyPlace, setBusyPlace] = useState("");
  const [busyPref, setBusyPref] = useState(false);

  const serverConfig = configQuery.data;
  const schema = useMemo(
    () => (serverConfig?.schema ?? {}) as InputSchema,
    [serverConfig?.schema],
  );
  const initialConfig = useMemo(
    () => serverConfig?.config ?? {},
    [serverConfig?.config],
  );
  const defaults = useMemo(
    () => serverConfig?.defaults ?? {},
    [serverConfig?.defaults],
  );
  const effectiveDraft = draft ?? initialConfig;

  const hasConfigFields =
    Boolean(detail.configurable) &&
    (Object.keys(schema.properties ?? {}).length > 0 || Object.keys(initialConfig).length > 0);

  const dirtyKeys = useMemo(() => {
    if (!draft) return [];
    const keys = new Set([...Object.keys(initialConfig), ...Object.keys(draft)]);
    const changed: string[] = [];
    for (const k of keys) {
      if (JSON.stringify(draft[k]) !== JSON.stringify(initialConfig[k])) {
        changed.push(k);
      }
    }
    return changed;
  }, [draft, initialConfig]);

  useEffect(() => {
    onDirtyChange(dirtyKeys.length + (jsonInvalid ? 1 : 0));
  }, [dirtyKeys.length, jsonInvalid, onDirtyChange]);

  useEffect(() => {
    if (scrollTarget === "places") {
      placesRef.current?.scrollIntoView?.({ block: "start" });
    }
  }, [scrollTarget]);

  const schemaErrors = useMemo(() => {
    if (!hasConfigFields) return {};
    return inputErrors(schema, effectiveDraft);
  }, [hasConfigFields, schema, effectiveDraft]);

  const combinedErrors = useMemo<Record<string, ConfigProblem>>(
    () => ({ ...schemaErrors, ...fieldProblems }),
    [schemaErrors, fieldProblems],
  );
  const errorCount = Object.keys(combinedErrors).length;
  const isClean = dirtyKeys.length === 0 && !jsonInvalid;

  const invalidatePlugin = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detail.name) }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.all() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.config(detail.name) }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.settings() }),
      queryClient.invalidateQueries({ queryKey: pluginKeys.viewCatalogFull() }),
    ]);
  };

  const handleSaveConfig = async () => {
    if (savingConfig || jsonInvalid || errorCount > 0) return;
    setSavingConfig(true);
    try {
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/config", {
          params: { path: { name: detail.name } },
          body: { config: effectiveDraft },
        }),
      );
      updateState((prev) => ({
        ...INITIAL_SETTINGS_DRAFT,
        mode: prev.mode,
        resetEpoch: prev.resetEpoch + 1,
      }));
      await invalidatePlugin();
      toast.success(pt("ConfigSaved"));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSavingConfig(false);
    }
  };

  const handleDiscardConfig = () => {
    updateState((prev) => ({
      ...INITIAL_SETTINGS_DRAFT,
      mode: prev.mode,
      resetEpoch: prev.resetEpoch + 1,
    }));
  };

  const handleJsonEdit = (text: string) => {
    try {
      const parsed = JSON.parse(text) as unknown;
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        updateState((prev) => ({ ...prev, jsonText: text, jsonInvalid: true }));
        return;
      }
      updateState((prev) => {
        const base = prev.draft ?? initialConfig;
        const merged = mergeWriteOnlyFromJson(parsed, base, schema) as Record<string, unknown>;
        return {
          ...prev,
          jsonText: text,
          jsonInvalid: false,
          draft: merged,
        };
      });
    } catch {
      updateState((prev) => ({ ...prev, jsonText: text, jsonInvalid: true }));
    }
  };

  const handleTogglePin = async (pageID: string, pageTitle: string) => {
    if (busyPlace) return;
    setBusyPlace(`page:${pageID}`);
    try {
      const pinned = isPagePinned(detail, pageID);
      const current = detail.pinnedPages ?? [];
      const next = pinned ? current.filter((id) => id !== pageID) : [...current, pageID];
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/pin", {
          params: { path: { name: detail.name } },
          body: { pinnedPages: next },
        }),
      );
      await invalidatePlugin();
      toast.success(
        formatMessage(pt(pinned ? "SettingsUnpinnedToast" : "SettingsPinnedToast"), {
          name: pageTitle,
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlace("");
    }
  };

  const handleToggleReplace = async (target: string, pageTitle: string, isCurrentlyWinning: boolean) => {
    if (busyPlace) return;
    setBusyPlace(`replace:${target}`);
    try {
      const candidates = listReplacementCandidates(
        listQuery.data,
        target,
        locale,
        true,
        settingsQuery.data?.replacementOrder,
      );
      const others = candidates.map((c) => c.pluginName).filter((n) => n !== detail.name);
      if (isCurrentlyWinning) {
        if (others.length > 0) {
          await patchReplacementOrder(queryClient, target, [...others, detail.name]);
          toast.success(formatMessage(pt("SettingsReplacementClearedToast"), { target: hostPageLabel(target) }));
        } else {
          await patchReplacementOrder(queryClient, target, [NATIVE_REPLACEMENT_SENTINEL]);
          toast.success(formatMessage(pt("SettingsReplacementNativeToast"), { target: hostPageLabel(target) }));
        }
      } else {
        await patchReplacementOrder(queryClient, target, [detail.name, ...others]);
        toast.success(
          formatMessage(pt("SettingsReplacedToast"), {
            target: hostPageLabel(target),
            name: pageTitle,
          }),
        );
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlace("");
    }
  };

  const handleTogglePanelMount = async (panel: Schemas["http.PluginUIPanelResp"]) => {
    if (busyPlace) return;
    setBusyPlace(`panel:${panel.id}`);
    try {
      const mounted = isPanelMountAccepted(detail, panel);
      const existingPanels = detail.acceptedMounts?.panels ?? [];
      const existingActions = detail.acceptedMounts?.actions ?? [];
      const nextPanels = mounted
        ? existingPanels.filter((m) => !(m.panelID === panel.id && m.slot === panel.slot))
        : [
            ...existingPanels.filter((m) => !(m.panelID === panel.id && m.slot === panel.slot)),
            {
              panelID: panel.id,
              slot: panel.slot,
              ...(panel.channelTypes?.length ? { channelTypes: panel.channelTypes } : {}),
            },
          ];
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/mounts", {
          params: { path: { name: detail.name } },
          body: { panels: nextPanels, actions: existingActions },
        }),
      );
      await invalidatePlugin();
      const title = localizePluginTitle(panel.title, panel.titles, locale);
      toast.success(formatMessage(pt(mounted ? "SettingsUnmountedToast" : "SettingsMountedToast"), { name: title }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlace("");
    }
  };

  const handleToggleActionMount = async (action: Schemas["http.PluginUIActionResp"]) => {
    if (busyPlace) return;
    setBusyPlace(`action:${action.id}`);
    try {
      const mounted = isActionMountAccepted(detail, action);
      const existingPanels = detail.acceptedMounts?.panels ?? [];
      const existingActions = detail.acceptedMounts?.actions ?? [];
      const nextActions = mounted
        ? existingActions.filter((m) => !(m.actionID === action.id && m.placement === action.placement))
        : [
            ...existingActions.filter((m) => !(m.actionID === action.id && m.placement === action.placement)),
            {
              actionID: action.id,
              placement: action.placement,
              ...(action.channelTypes?.length ? { channelTypes: action.channelTypes } : {}),
            },
          ];
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/mounts", {
          params: { path: { name: detail.name } },
          body: { panels: existingPanels, actions: nextActions },
        }),
      );
      await invalidatePlugin();
      const title = localizePluginTitle(action.title, action.titles, locale);
      toast.success(formatMessage(pt(mounted ? "SettingsUnmountedToast" : "SettingsMountedToast"), { name: title }));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPlace("");
    }
  };

  const updatePreferences = async (body: Schemas["http.PluginPreferencesReq"]) => {
    if (busyPref) return;
    setBusyPref(true);
    try {
      await unwrap(
        client.PUT("/api/v1/plugins/{name}/preferences", {
          params: { path: { name: detail.name } },
          body,
        }),
      );
      await invalidatePlugin();
      toast.success(pt("GlobalSettingsSaved"));
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusyPref(false);
    }
  };

  const pages = detail.ui?.pages ?? [];
  const panels = detail.ui?.panels ?? [];
  const actions = detail.ui?.actions ?? [];
  const hasPlaces = pages.length > 0 || panels.length > 0 || actions.length > 0;

  const canNarrowVisibility =
    detail.visibility === "workspace" || detail.visibilityOverride === "admin";
  const isAdminOnly = !canNarrowVisibility || detail.visibilityOverride === "admin";
  const track = trackInfoOf(detail);
  const isUpdatable = track.mode !== "none" || usesDirectSourceUpdate(detail);
  const hasExec = Boolean(detail.permissions?.includes("exec"));
  const globalAutoMode = settingsQuery.data?.defaultAutoUpdate === "auto" ? pt("SettingsAutoUpdateAuto") : pt("SettingsAutoUpdateManual");
  const effectiveAutoPolicy =
    hasExec && detail.autoUpdatePolicy === "auto"
      ? "manual"
      : detail.autoUpdatePolicy || "";

  return (
    <div className="grid max-w-[800px] gap-7">
      {detail.configurable && (configQuery.isPending || hasConfigFields) && (
        <section className="grid gap-2.5">
          <div className="flex items-center gap-2">
            <h2 className="flex-1 text-sm font-semibold text-foreground">{pt("SettingsConfigCard")}</h2>
            {hasConfigFields && (
              <SegmentedControl<"form" | "json">
                ariaLabel={pt("SettingsConfigCard")}
                value={mode}
                onChange={(next) => {
                  if (next === "form" && jsonInvalid) return;
                  if (next === "json") {
                    const redacted = redactWriteOnlyForJson(effectiveDraft, schema);
                    updateState((prev) => ({
                      ...prev,
                      mode: next,
                      jsonText: JSON.stringify(redacted, null, 2),
                    }));
                  } else {
                    updateState((prev) => ({
                      ...prev,
                      mode: next,
                      jsonText: null,
                    }));
                  }
                }}
                options={[
                  { value: "form", label: pt("ConfigModeForm") },
                  { value: "json", label: pt("ConfigModeJson") },
                ]}
              />
            )}
          </div>

          <div className="overflow-hidden rounded-card border border-border bg-card">
            {configQuery.isPending ? (
              <div className="grid gap-3 p-5">
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
              </div>
            ) : mode === "form" ? (
              <div className="px-5 py-2">
                <PluginConfigForm
                  schema={schema}
                  value={effectiveDraft}
                  defaults={defaults}
                  initialConfig={initialConfig}
                  errors={combinedErrors}
                  disabled={savingConfig}
                  resetEpoch={resetEpoch}
                  onChange={(next) => updateState((prev) => ({ ...prev, draft: next }))}
                  onInvalid={(path, problem) => {
                    updateState((prev) => {
                      const nextProblems = { ...prev.fieldProblems };
                      if (problem) nextProblems[path] = problem;
                      else delete nextProblems[path];
                      return { ...prev, fieldProblems: nextProblems };
                    });
                  }}
                />
              </div>
            ) : (
              <div className="grid gap-1.5 p-4">
                <Textarea
                  rows={12}
                  spellCheck={false}
                  aria-label={`${pt("SettingsConfigCard")} JSON`}
                  aria-invalid={jsonInvalid || undefined}
                  value={jsonText ?? JSON.stringify(redactWriteOnlyForJson(effectiveDraft, schema), null, 2)}
                  onChange={(e) => handleJsonEdit(e.target.value)}
                  className="font-mono text-xs"
                />
                {jsonInvalid && (
                  <p role="alert" className="text-xs text-destructive">{pt("ConfigInvalidJson")}</p>
                )}
              </div>
            )}

            <div className="flex flex-wrap items-center gap-2 border-t border-border-subtle px-4 py-3">
              <span className="flex-1 text-xs text-muted-foreground">
                {errorCount > 0
                  ? formatMessage(pt("SettingsErrorsCount"), { count: errorCount })
                  : dirtyKeys.length > 0
                    ? formatMessage(pt("SettingsUnsavedCount"), { count: dirtyKeys.length })
                    : ""}
              </span>
              <Button variant="ghost" disabled={isClean || savingConfig} onClick={handleDiscardConfig}>
                {pt("ConfigReset")}
              </Button>
              <Button
                loading={savingConfig}
                disabled={isClean || jsonInvalid || errorCount > 0}
                onClick={() => void handleSaveConfig()}
              >
                {pt("ConfigSave")}
              </Button>
            </div>
          </div>
        </section>
      )}

      {hasPlaces && (
        <section ref={placesRef} className="grid gap-2.5">
          <h2 className="text-sm font-semibold text-foreground">{pt("SettingsPlacesCard")}</h2>
          <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
            {pages.map((page) => {
              const title = localizePluginTitle(page.title, page.titles, locale);
              if (page.replaces) {
                const winner = resolveReplacement(
                  listQuery.data,
                  page.replaces,
                  locale,
                  true,
                  settingsQuery.data?.replacementOrder,
                );
                const winning = winner?.pluginName === detail.name;
                return (
                  <div key={`page:${page.id}`} className="flex items-center gap-4 px-4 py-3">
                    <PlacementThumb spot="replace" />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-sm font-medium text-foreground">{title}</div>
                      <div className="text-xs text-muted-foreground">
                        {formatMessage(pt("SettingsPlaceReplace"), { target: hostPageLabel(page.replaces) })}
                      </div>
                    </div>
                    <Switch
                      checked={winning}
                      disabled={busyPlace === `replace:${page.replaces}`}
                      aria-label={title}
                      onCheckedChange={() => void handleToggleReplace(page.replaces!, title, winning)}
                    />
                  </div>
                );
              }
              const pinned = isPagePinned(detail, page.id);
              return (
                <div key={`page:${page.id}`} className="flex items-center gap-4 px-4 py-3">
                  <PlacementThumb spot="menu" />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium text-foreground">{title}</div>
                    <div className="text-xs text-muted-foreground">{pt("SettingsPlacePrimaryMenu")}</div>
                  </div>
                  <Switch
                    checked={pinned}
                    disabled={busyPlace === `page:${page.id}`}
                    aria-label={formatMessage(pt("ShowInPrimaryMenuLabel"), { name: title })}
                    onCheckedChange={() => void handleTogglePin(page.id, title)}
                  />
                </div>
              );
            })}

            {panels.map((panel) => {
              const title = localizePluginTitle(panel.title, panel.titles, locale);
              const mounted = isPanelMountAccepted(detail, panel);
              const scope = panel.channelTypes?.length ? panel.channelTypes.join("、") : pt("AllChannelsScope");
              return (
                <div key={`panel:${panel.id}`} className="flex items-center gap-4 px-4 py-3">
                  <PlacementThumb spot={spotForSlot(panel.slot)} />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium text-foreground">{title}</div>
                    <div className="text-xs text-muted-foreground">
                      {slotLabel(panel.slot)} · {scope}
                    </div>
                  </div>
                  {mounted ? (
                    <Switch
                      checked
                      disabled={busyPlace === `panel:${panel.id}`}
                      aria-label={title}
                      onCheckedChange={() => void handleTogglePanelMount(panel)}
                    />
                  ) : (
                    <Button
                      size="sm"
                      disabled={busyPlace === `panel:${panel.id}`}
                      onClick={() => void handleTogglePanelMount(panel)}
                    >
                      {pt("SettingsMountButton")}
                    </Button>
                  )}
                </div>
              );
            })}

            {actions.map((action) => {
              const title = localizePluginTitle(action.title, action.titles, locale);
              const mounted = isActionMountAccepted(detail, action);
              const scope = action.channelTypes?.length ? action.channelTypes.join("、") : pt("AllChannelsScope");
              return (
                <div key={`action:${action.id}`} className="flex items-center gap-4 px-4 py-3">
                  <PlacementThumb spot={spotForSlot(action.placement)} />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium text-foreground">{title}</div>
                    <div className="text-xs text-muted-foreground">
                      {slotLabel(action.placement)} · {scope}
                    </div>
                  </div>
                  {mounted ? (
                    <Switch
                      checked
                      disabled={busyPlace === `action:${action.id}`}
                      aria-label={title}
                      onCheckedChange={() => void handleToggleActionMount(action)}
                    />
                  ) : (
                    <Button
                      size="sm"
                      disabled={busyPlace === `action:${action.id}`}
                      onClick={() => void handleToggleActionMount(action)}
                    >
                      {pt("SettingsMountButton")}
                    </Button>
                  )}
                </div>
              );
            })}
          </div>
        </section>
      )}

      <section className="grid gap-2.5">
        <h2 className="text-sm font-semibold text-foreground">{pt("SettingsAccessUpdatesCard")}</h2>
        <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
          <div className="flex min-h-[52px] flex-wrap items-center gap-3 px-4 py-2.5">
            <span className="flex-1 text-sm text-foreground">{pt("SettingsVisibility")}</span>
            {canNarrowVisibility ? (
              <SegmentedControl<"admin" | "workspace">
                ariaLabel={pt("SettingsVisibility")}
                value={isAdminOnly ? "admin" : "workspace"}
                onChange={(next) =>
                  void updatePreferences({ visibilityOverride: next === "admin" ? "admin" : "" })
                }
                options={[
                  { value: "admin", label: pt("SettingsVisibilityAdmin") },
                  { value: "workspace", label: pt("SettingsVisibilityWorkspace") },
                ]}
              />
            ) : (
              <span
                title={pt("SettingsVisibilityLockedHint")}
                className="inline-flex items-center gap-1.5 text-sm text-muted-foreground"
              >
                <Lock className="size-3.5" aria-hidden />
                {pt("SettingsVisibilityAdmin")}
              </span>
            )}
          </div>

          {isUpdatable && (
            <div className="flex min-h-[52px] flex-wrap items-center gap-3 px-4 py-2.5">
              <span className="flex-1 text-sm text-foreground">{pt("SettingsAutoUpdate")}</span>
              <NativeSelect
                aria-label={pt("SettingsAutoUpdate")}
                disabled={busyPref}
                value={effectiveAutoPolicy}
                onChange={(e) =>
                  void updatePreferences({
                    autoUpdatePolicy: e.target.value as "" | "manual" | "auto",
                  })
                }
                className="h-8 w-auto min-w-[160px] text-sm"
              >
                <option value="">
                  {hasExec
                    ? pt("SettingsAutoUpdateGlobalSimple")
                    : formatMessage(pt("SettingsAutoUpdateGlobal"), { mode: globalAutoMode })}
                </option>
                <option value="manual">{pt("SettingsAutoUpdateManual")}</option>
                <option value="auto" disabled={hasExec}>
                  {pt("SettingsAutoUpdateAuto")}
                </option>
              </NativeSelect>
            </div>
          )}
        </div>
      </section>
    </div>
  );
}
