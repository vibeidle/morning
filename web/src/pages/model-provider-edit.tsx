import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { Plus, RefreshCw, Trash2 } from "lucide-react";
import { useMemo, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { ProviderVendorIcon } from "@/components/model-vendor-icon";
import {
  connectionErrorText,
  invalidateModelQueries,
  localizedPresetName,
  ProviderModelSelector,
  useModelsText,
  type ModelInfo,
  type Preset,
  type SelectorModelRow,
} from "@/components/settings/models-panel";
import {
  SettingsDedicatedFormPage,
  SettingsEntityHeader,
  SettingsListCard,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, LoadError, Skeleton, Spinner, StatusDot } from "@/components/ui/display";
import { Field, FormRow, FormSection, Input, Switch } from "@/components/ui/form";
import { client, errorMessage, unwrap, type AvailableModel, type ModelProvider, type Schemas } from "@/lib/api";
import {
  businessSettingsQuery,
  discoverModels,
  modelCatalogQuery,
  modelKeys,
  modelPresetsQuery,
  modelProvidersQuery,
  modelsQuery,
} from "@/lib/models";
import {
  buildDiscoveryRefreshPayload,
  buildProviderUpdatePayload,
  createProviderEditDraft,
  reduceProviderEditDraft,
  selectProviderEditSummary,
  type ModelViewTab,
  type ProviderEditDraft,
} from "@/lib/provider-draft";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

function ProviderEditForm({
  provider,
  providers,
  preset,
  catalogByID,
  availableModels,
  defaultModelID,
  initialManualAdd,
  initialExpandModel,
}: {
  provider: ModelProvider;
  providers: readonly ModelProvider[];
  preset?: Preset;
  catalogByID: ReadonlyMap<string, ModelInfo>;
  availableModels: readonly AvailableModel[];
  defaultModelID: string;
  initialManualAdd?: boolean;
  initialExpandModel?: string;
}) {
  const t = useModelsText();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [draft, setDraft] = useState<ProviderEditDraft>(() => createProviderEditDraft(provider));
  const [search, setSearch] = useState("");
  const [viewTab, setViewTab] = useState<ModelViewTab>("all");
  const [showManualAdd, setShowManualAdd] = useState(Boolean(initialManualAdd));
  const [manualModelID, setManualModelID] = useState("");
  const [manualUpstreamID, setManualUpstreamID] = useState("");
  const [discoveryError, setDiscoveryError] = useState("");
  const [expandedModelID, setExpandedModelID] = useState<string | null>(initialExpandModel ?? null);
  const [deleteOpen, setDeleteOpen] = useState(false);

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
  const leaveGuard = useDirtyLeaveGuard(isDirty);

  const saveProvider = useMutation({
    mutationFn: (body: Schemas["http.UpdateModelProviderReq"]) =>
      unwrap<ModelProvider>(client.PUT("/api/v1/modelproviders/{id}", { params: { path: { id: provider.id } }, body })),
    onSuccess: (updated) => {
      queryClient.setQueryData<ModelProvider[]>(modelKeys.providers(), (prev) =>
        prev ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev,
      );
      invalidateModelQueries(queryClient);
      toast.success(t.providerUpdated);
      leaveGuard.allowNextNavigation();
      void navigate({ to: "/ai/models" });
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

  const removeProvider = async () => {
    await unwrap(client.DELETE("/api/v1/modelproviders/{id}", { params: { path: { id: provider.id } } }));
    toast.success(t.providerRemoved);
    invalidateModelQueries(queryClient);
    leaveGuard.allowNextNavigation();
    void navigate({ to: "/ai/models", replace: true });
  };

  const saving = saveProvider.isPending;

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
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

  const addManualModel = () => {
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

  const diffSuffix = addedCount > 0 || removedCount > 0 ? ` (+${addedCount} / \u2212${removedCount})` : "";
  const displayName = draft.connection.name.trim() || provider.name;

  return (
    <>
      <SettingsDedicatedFormPage
        title={displayName}
        crumbs={[{ label: shellText("ShellModels"), link: { to: "/ai/models" } }]}
        onSubmit={handleSubmit}
        leaveGuard={leaveGuard}
        discardTitle={t.discardChangesTitle}
        discardDescription={t.discardChangesDescription}
        discardConfirmLabel={t.discardChanges}
        discardCancelLabel={t.keepEditing}
        footerLeft={
          <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1" aria-live="polite">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={saving}
              onClick={() => setDeleteOpen(true)}
              className="-ml-2 text-destructive hover:bg-destructive-soft hover:text-destructive"
            >
              <Trash2 aria-hidden className="size-3.5" />
              {t.deleteProviderAction}
            </Button>
            <span aria-hidden className="text-border">·</span>
            <span className="font-medium text-foreground tabular">
              {formatMessage(t.enabledModelsCount, { enabled: summary.enabledCount, total: summary.totalCount })}
            </span>
            {isDirty ? (
              <span className="tabular">
                · {t.unsavedChanges}
                {diffSuffix}
              </span>
            ) : (
              <span>· {t.noUnsavedChanges}</span>
            )}
            {willClearDefault && (
              <span className="w-full text-warning">{t.defaultModelWillClear}</span>
            )}
          </div>
        }
        footerRight={
          <>
            {isDirty && (
              <Button type="button" variant="ghost" disabled={saving} onClick={handleReset}>
                {t.resetDraft}
              </Button>
            )}
            <Button
              type="button"
              variant="outline"
              disabled={saving}
              onClick={() => void navigate({ to: "/ai/models" })}
            >
              {t.cancel}
            </Button>
            <Button type="submit" disabled={!canSave || saving}>
              {saving && <Spinner className="size-3.5" />}
              {t.save}
            </Button>
          </>
        }
      >
        <SettingsEntityHeader
          icon={
            <ProviderVendorIcon
              presetID={provider.preset && !provider.preset.startsWith("custom-") ? provider.preset : provider.id}
              baseURL={provider.baseURL}
              size={20}
              className="text-foreground"
            />
          }
          title={displayName}
          meta={
            <>
              <StatusDot tone={draft.disabled ? "neutral" : "success"} label={draft.disabled ? t.disabled : t.enabled} />
              <span>{localizedPresetName(provider.preset, preset, t)}</span>
              <span className="font-mono">{provider.protocol}</span>
              <span className="tabular">{formatMessage(t.modelCount, { count: summary.enabledCount })}</span>
              {fromEnv && <Badge tone="outline" className="font-normal">{t.environment}</Badge>}
            </>
          }
        />

        <FormSection
          title={t.connectionSectionTitle}
          description={t.connectionSectionEditDesc}
        >
          {fromEnv && <p className="text-xs text-muted-foreground">{t.environmentProvider}</p>}

          <Field
            label={t.name}
            required
            fieldKey="name"
            hint={t.providerNameHint}
            error={nameEmpty ? t.nameRequired : undefined}
          >
            {(p) => (
              <Input
                {...p}
                type="text"
                value={draft.connection.name}
                disabled={saving}
                onChange={(e) =>
                  setDraft((prev) =>
                    reduceProviderEditDraft(prev, { type: "update-connection", patch: { name: e.target.value } }),
                  )
                }
              />
            )}
          </Field>

          <Field
            label={t.apiAddress}
            required={!fromEnv}
            fieldKey="baseURL"
            hint={t.apiAddressMovedHint}
            error={summary.connectionTabError === "api-address-required" ? connectionTabError : undefined}
          >
            {(p) => (
              <Input
                {...p}
                type="text"
                value={draft.connection.baseURL}
                disabled={fromEnv || saving}
                autoCapitalize="none"
                autoCorrect="off"
                autoComplete="off"
                spellCheck={false}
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

          <Field
            label={t.apiKey}
            fieldKey="apiKey"
            hint={provider.apiKey ? t.apiKeyEditHint : undefined}
            error={summary.connectionTabError === "moved-key" ? connectionTabError : undefined}
          >
            {(p) => (
              <Input
                {...p}
                type="password"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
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
            )}
          </Field>

          <SettingsListCard>
            <SettingsSwitchRow
              title={t.enableProvider}
              description={t.enableProviderHint}
              control={
                <Switch
                  aria-label={t.enableProvider}
                  checked={!draft.disabled}
                  disabled={saving}
                  onCheckedChange={(checked) =>
                    setDraft((prev) => reduceProviderEditDraft(prev, { type: "set-disabled", disabled: !checked }))
                  }
                />
              }
            />
            {provider.apiKey && !fromEnv && (
              <SettingsSwitchRow
                title={t.clearSavedKey}
                description={t.clearSavedKeyHint}
                control={
                  <Switch
                    aria-label={t.clearSavedKey}
                    checked={draft.connection.clearKey}
                    disabled={saving}
                    onCheckedChange={(checked) =>
                      setDraft((prev) =>
                        reduceProviderEditDraft(prev, {
                          type: "update-connection",
                          patch: { clearKey: checked },
                        }),
                      )
                    }
                  />
                }
              />
            )}
          </SettingsListCard>
        </FormSection>

        <FormSection
          title={t.modelsSectionTitle}
          description={t.modelsSectionEditDesc}
          action={
            <div className="flex flex-wrap items-center gap-1.5">
              {preset?.canListModels && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={saving || refreshDiscovery.isPending}
                  onClick={() => refreshDiscovery.mutate()}
                >
                  {refreshDiscovery.isPending ? <Spinner className="size-3.5" /> : <RefreshCw aria-hidden className="size-3.5" />}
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
                <Plus aria-hidden className="size-3.5" />
                {t.addManually}
              </Button>
            </div>
          }
        >
          <ProviderModelSelector
            items={selectorRows}
            protocol={provider.protocol}
            providerID={provider.id}
            providerName={displayName}
            catalogByID={catalogByID}
            defaultModelID={defaultModelID}
            search={search}
            onSearchChange={setSearch}
            viewTab={viewTab}
            onViewTabChange={setViewTab}
            disabled={saving}
            mode="edit"
            emptyMessage={t.noModelsAdded}
            expandedModelID={expandedModelID}
            autoScrollModelID={initialExpandModel}
            onToggleExpandModel={(modelID) =>
              setExpandedModelID((prev) => (prev === modelID ? null : modelID))
            }
            onApplyOverride={(modelID, override) => {
              setDraft((prev) =>
                reduceProviderEditDraft(prev, {
                  type: "apply-override",
                  modelID,
                  override,
                }),
              );
            }}
            onToggle={(modelID, enabled) => {
              setDraft((prev) => reduceProviderEditDraft(prev, { type: "toggle-model", modelID, enabled }));
              if (!enabled && expandedModelID === modelID) {
                setExpandedModelID(null);
              }
            }}
            onBulk={(action, targetIDs) => {
              setDraft((prev) => reduceProviderEditDraft(prev, { type: "bulk-models", action, targetIDs }));
            }}
            belowToolbar={
              <>
                {discoveryError && (
                  <div
                    role="alert"
                    className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive"
                  >
                    <span className="min-w-0 flex-1">
                      {t.discoveryFailed}: {discoveryError}
                    </span>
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
                  <div className="grid gap-3 rounded-card border border-border-subtle bg-card p-3.5">
                    <FormRow cols={2}>
                      <Field label={t.modelID} error={manualErrorText || undefined}>
                        {(p) => (
                          <Input
                            {...p}
                            placeholder="openai/gpt-4o-mini"
                            value={manualModelID}
                            disabled={saving}
                            autoCapitalize="none"
                            autoCorrect="off"
                            spellCheck={false}
                            autoComplete="off"
                            onChange={(e) => setManualModelID(e.target.value)}
                            onKeyDown={(e) => {
                              if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                                e.preventDefault();
                                addManualModel();
                              }
                            }}
                            className="font-mono"
                          />
                        )}
                      </Field>
                      <Field label={t.upstreamModelName}>
                        {(p) => (
                          <Input
                            {...p}
                            placeholder={t.upstreamModelName}
                            value={manualUpstreamID}
                            disabled={saving}
                            autoCapitalize="none"
                            autoCorrect="off"
                            spellCheck={false}
                            autoComplete="off"
                            onChange={(e) => setManualUpstreamID(e.target.value)}
                            onKeyDown={(e) => {
                              if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                                e.preventDefault();
                                addManualModel();
                              }
                            }}
                            className="font-mono"
                          />
                        )}
                      </Field>
                    </FormRow>
                    <div className="flex items-center justify-end gap-1.5">
                      <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={() => setShowManualAdd(false)}>
                        {t.collapseManualAdd}
                      </Button>
                      <Button type="button" size="sm" disabled={saving} onClick={addManualModel}>
                        {t.addModel}
                      </Button>
                    </div>
                  </div>
                )}
              </>
            }
          />
        </FormSection>
      </SettingsDedicatedFormPage>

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

export default function ModelProviderEditPage() {
  useLocale();
  const t = useModelsText();
  const { providerID } = useParams({ strict: false }) as { providerID: string };
  const search = useSearch({ strict: false }) as { manualAdd?: string; expandModel?: string };

  const providersQuery = useQuery(modelProvidersQuery());
  const presetsQuery = useQuery(modelPresetsQuery());
  const catalogQuery = useQuery(modelCatalogQuery());
  const availableModelsQuery = useQuery(modelsQuery());
  const settingsQuery = useQuery(businessSettingsQuery());

  const providers = useMemo(() => providersQuery.data ?? [], [providersQuery.data]);
  const provider = providers.find((p) => p.id === providerID);
  const preset = provider ? (presetsQuery.data ?? []).find((p) => p.id === provider.preset) : undefined;
  const catalogByID = useMemo(
    () => new Map((catalogQuery.data ?? []).map((c) => [c.id, c])),
    [catalogQuery.data],
  );

  if (providersQuery.error) {
    return (
      <SettingsDedicatedFormPage
        title={providerID}
        crumbs={[{ label: shellText("ShellModels"), link: { to: "/ai/models" } }]}
      >
        <LoadError resource="providers" error={providersQuery.error} onRetry={() => void providersQuery.refetch()} />
      </SettingsDedicatedFormPage>
    );
  }

  if (providersQuery.isPending) {
    return (
      <SettingsDedicatedFormPage
        title={providerID}
        crumbs={[{ label: shellText("ShellModels"), link: { to: "/ai/models" } }]}
      >
        <div className="grid gap-4">
          <Skeleton className="h-12 w-64" />
          <Skeleton className="h-44 w-full" />
          <Skeleton className="h-64 w-full" />
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  if (!provider) {
    return (
      <SettingsDedicatedFormPage
        title={t.providerNotFound}
        crumbs={[{ label: shellText("ShellModels"), link: { to: "/ai/models" } }]}
      >
        <div className="grid gap-3 rounded-card border border-border-subtle bg-card p-6 text-sm">
          <p className="text-muted-foreground">{t.providerNotFound}</p>
          <div>
            <Button variant="outline" size="sm" asChild>
              <Link to="/ai/models">{t.backToModels}</Link>
            </Button>
          </div>
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  return (
    <ProviderEditForm
      key={`${provider.id}:${provider.updatedAt}`}
      provider={provider}
      providers={providers}
      preset={preset}
      catalogByID={catalogByID}
      availableModels={availableModelsQuery.data ?? []}
      defaultModelID={settingsQuery.data?.defaultModelID ?? ""}
      initialManualAdd={search.manualAdd === "1"}
      initialExpandModel={search.expandModel}
    />
  );
}
