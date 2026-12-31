import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { ChevronDown, ChevronRight, RefreshCw, Zap } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { ProviderVendorIcon } from "@/components/model-vendor-icon";
import {
  invalidateModelQueries,
  localizedPresetName,
  ProviderModelSelector,
  useModelsText,
  type SelectorModelRow,
} from "@/components/settings/models-panel";
import { SettingsDedicatedFormPage, SettingsEntityHeader } from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Field, FormSection, Input, NativeSelect } from "@/components/ui/form";
import { client, errorMessage, unwrap, type ModelProvider } from "@/lib/api";
import {
  customProtocolPresets,
  discoverModels,
  hostOfURL,
  modelCatalogQuery,
  modelPresetsQuery,
  modelProvidersQuery,
  uniqueProviderID,
} from "@/lib/models";
import {
  buildCreateProviderModels,
  reduceImportDraft,
  type ConnectView,
  type ImportDraft,
} from "@/lib/provider-draft";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function ModelProviderNewPage() {
  useLocale();
  const t = useModelsText();
  const { preset: rawPreset } = useParams({ strict: false }) as { preset: string };
  const search = useSearch({ strict: false }) as { baseURL?: string };
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const presetsQuery = useQuery(modelPresetsQuery());
  const providersQuery = useQuery(modelProvidersQuery());
  const catalogQuery = useQuery(modelCatalogQuery());

  const presetList = presetsQuery.data ?? [];
  const taken = useMemo(() => (providersQuery.data ?? []).map((p) => p.id), [providersQuery.data]);
  const catalogByID = useMemo(
    () => new Map((catalogQuery.data ?? []).map((c) => [c.id, c])),
    [catalogQuery.data],
  );
  const customProtocols = useMemo(() => customProtocolPresets(presetList), [presetList]);

  const isCustom = rawPreset === "custom";
  const activePreset = !isCustom ? presetList.find((p) => p.id === rawPreset) : undefined;
  const isLocalMagpie = !isCustom && rawPreset === "magpie";
  const isOllama = !isCustom && rawPreset === "ollama";

  const [nameDraft, setNameDraft] = useState<string | null>(null);
  const [regionIndex, setRegionIndex] = useState(0);
  const [urlDraft, setUrlDraft] = useState<string | null>(search.baseURL ?? null);
  const [apiKey, setApiKey] = useState("");
  const [showCustomURL, setShowCustomURL] = useState(Boolean(search.baseURL));
  const [customProtocol, setCustomProtocol] = useState("auto");
  const [importDraft, setImportDraft] = useState<ImportDraft | null>(null);
  const [error, setError] = useState("");
  const probeSeqRef = useRef(0);

  const customPresetObj = isCustom && customProtocol !== "auto" ? presetList.find((p) => p.id === customProtocol) : undefined;
  const selectedPreset = isCustom ? customPresetObj : activePreset;
  const isDirectCreate = !isLocalMagpie && !!selectedPreset && !selectedPreset.canListModels;
  const hasMultiRegion = !isCustom && (activePreset?.baseURLs.length ?? 0) > 1;
  const isStandardVendor =
    !isCustom &&
    !!activePreset &&
    !isLocalMagpie &&
    !isDirectCreate &&
    !isOllama &&
    activePreset.baseURLs.length > 0;
  const addressAlwaysVisible = isCustom || isDirectCreate || isOllama;

  const initialDefaultName = isCustom
    ? ""
    : activePreset
      ? localizedPresetName(activePreset.id, activePreset, t)
      : rawPreset;

  const initialDefaultURL =
    search.baseURL ??
    activePreset?.baseURLs[regionIndex] ??
    activePreset?.baseURLs[0] ??
    (isLocalMagpie ? "http://127.0.0.1:3425/v1" : "");

  const name = nameDraft ?? (isCustom ? (importDraft?.name ?? "") : initialDefaultName);
  const baseURL = urlDraft ?? initialDefaultURL;

  const keyRequired = !!selectedPreset?.keyRequired;

  const dirty =
    (isCustom ? (nameDraft !== null && nameDraft.trim() !== "") : nameDraft !== null && nameDraft !== initialDefaultName) ||
    (isCustom ? baseURL.trim() !== "" : urlDraft !== null && urlDraft !== initialDefaultURL) ||
    apiKey.trim() !== "" ||
    customProtocol !== "auto" ||
    importDraft !== null;

  const leaveGuard = useDirtyLeaveGuard(dirty);

  const resetProbeState = () => {
    probeSeqRef.current += 1;
    setImportDraft(null);
    setError("");
  };

  const probeModels = useMutation({
    mutationFn: async () => {
      const seq = ++probeSeqRef.current;
      const trimmedURL = baseURL.trim();
      const trimmedKey = apiKey.trim();
      if (isLocalMagpie) {
        const discovered = await discoverModels({ localMagpie: true });
        const presetID = discovered.detectedPreset || "magpie";
        const preset = presetList.find((p) => p.id === presetID);
        return {
          seq,
          next: {
            source: { kind: "preset", presetID: "magpie" } as ConnectView,
            presetID,
            protocol: preset?.protocol ?? "openai-completions",
            name: name.trim() || localizedPresetName(presetID, preset, t),
            baseURL: discovered.detectedBaseURL || "http://127.0.0.1:3425/v1",
            apiKey: "",
            discoveredItems: discovered.items ?? [],
          },
        };
      }

      const selectedPresetID = isCustom ? customProtocol : rawPreset;
      const source: ConnectView = isCustom ? { kind: "custom" } : { kind: "preset", presetID: rawPreset };
      const discovered = await discoverModels({
        preset: selectedPresetID,
        baseURL: trimmedURL,
        ...(trimmedKey ? { apiKey: trimmedKey } : {}),
      });
      const resolvedPresetID =
        discovered.detectedPreset || (selectedPresetID === "auto" ? "custom-completions" : selectedPresetID);
      const resolvedPreset = presetList.find((p) => p.id === resolvedPresetID);
      const resolvedBaseURL = discovered.detectedBaseURL || trimmedURL || resolvedPreset?.baseURLs[0] || "";
      return {
        seq,
        next: {
          source,
          presetID: resolvedPresetID,
          protocol: resolvedPreset?.protocol ?? "openai-completions",
          name: name.trim() || localizedPresetName(resolvedPresetID, resolvedPreset, t),
          baseURL: resolvedBaseURL,
          apiKey: trimmedKey,
          discoveredItems: discovered.items ?? [],
        },
      };
    },
    onSuccess: ({ seq, next }) => {
      if (seq !== probeSeqRef.current) return;
      setError("");
      setImportDraft((prev) => reduceImportDraft(prev, { type: "reconcile", next }));
      if (next.baseURL && next.baseURL !== baseURL.trim()) {
        setUrlDraft(next.baseURL);
      }
    },
    onError: (e) => setError(errorMessage(e)),
  });

  const saveProvider = useMutation({
    mutationFn: async () => {
      const trimmedURL = baseURL.trim();
      const trimmedKey = apiKey.trim();

      if (isDirectCreate && selectedPreset) {
        const created = await unwrap<ModelProvider>(
          client.POST("/api/v1/modelproviders", {
            body: {
              id: uniqueProviderID(selectedPreset.id, taken),
              name: name.trim() || localizedPresetName(selectedPreset.id, selectedPreset, t),
              preset: selectedPreset.id,
              baseURL: trimmedURL,
              ...(trimmedKey ? { apiKey: trimmedKey } : {}),
              models: [],
            },
          }),
        );
        return { created, openManualAdd: true };
      }

      if (!importDraft) {
        throw new Error("Discovery required before saving");
      }

      const finalName = name.trim() || importDraft.name || localizedPresetName(importDraft.presetID, presetList.find((p) => p.id === importDraft.presetID), t);
      const finalBaseURL = importDraft.baseURL || trimmedURL;
      const finalKey = isLocalMagpie ? "" : trimmedKey;
      const created = await unwrap<ModelProvider>(
        client.POST("/api/v1/modelproviders", {
          body: {
            id: uniqueProviderID(importDraft.presetID, taken),
            name: finalName,
            preset: importDraft.presetID,
            baseURL: finalBaseURL,
            ...(finalKey ? { apiKey: finalKey } : {}),
            models: buildCreateProviderModels(importDraft),
          },
        }),
      );
      return { created, openManualAdd: false };
    },
    onSuccess: ({ created, openManualAdd }) => {
      setError("");
      toast.success(t.providerAdded);
      invalidateModelQueries(queryClient);
      leaveGuard.allowNextNavigation();
      if (openManualAdd) {
        void navigate({
          to: "/ai/models/$providerID",
          params: { providerID: created.id },
          search: { manualAdd: "1" },
          replace: true,
        });
      } else {
        void navigate({ to: "/ai/models", replace: true });
      }
    },
    onError: (e) => setError(errorMessage(e)),
  });

  const busy = probeModels.isPending || saveProvider.isPending;

  const canProbe = !isDirectCreate && (isLocalMagpie
    ? !busy
    : !busy && Boolean(baseURL.trim()) && (!keyRequired || Boolean(apiKey.trim())));

  const canSubmit = isDirectCreate
    ? !busy && Boolean(baseURL.trim()) && (!keyRequired || Boolean(apiKey.trim()))
    : importDraft !== null
      ? !busy && Boolean((name.trim() || importDraft.name).trim()) && Boolean((importDraft.baseURL || baseURL.trim()).trim())
      : canProbe;

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setError("");
    if (isDirectCreate || importDraft !== null) {
      saveProvider.mutate();
      return;
    }
    if (canProbe) {
      probeModels.mutate();
    }
  };

  const importSelectorRows = useMemo<SelectorModelRow[]>(() => {
    if (!importDraft) return [];
    return importDraft.discoveredItems.map((d) => ({
      model: d.model,
      enabled: importDraft.selectedIDs.has(d.model.modelID),
      discoveredInfo: d.info,
    }));
  }, [importDraft]);

  const headingTitle = isCustom
    ? t.customProvider
    : activePreset
      ? localizedPresetName(activePreset.id, activePreset, t)
      : rawPreset;

  const crumbs = [
    { label: shellText("ShellModels"), link: { to: "/ai/models" as const } },
    { label: t.addProvider, link: { to: "/ai/models/new" as const } },
  ];

  const primaryButtonLabel = isDirectCreate
    ? t.connectProvider
    : importDraft !== null
      ? t.confirmImport
      : isLocalMagpie
        ? t.connectLocalMagpie
        : t.connectProvider;

  const iconPresetID = isCustom
    ? (importDraft?.presetID && !importDraft.presetID.startsWith("custom-") ? importDraft.presetID : undefined)
    : rawPreset;

  return (
    <SettingsDedicatedFormPage
      title={headingTitle}
      crumbs={crumbs}
      onSubmit={handleSubmit}
      leaveGuard={leaveGuard}
      discardTitle={t.discardChangesTitle}
      discardDescription={t.discardChangesDescription}
      discardConfirmLabel={t.discardChanges}
      discardCancelLabel={t.keepEditing}
      footerLeft={
        importDraft ? (
          <span className="font-medium text-foreground tabular">
            {formatMessage(t.selectedModelsCount, {
              selected: importDraft.selectedIDs.size,
              total: importDraft.discoveredItems.length,
            })}
          </span>
        ) : dirty ? (
          <span>{t.unsavedChanges}</span>
        ) : error ? undefined : (
          <span>{formatMessage(t.stepOfTwo, { step: 2 })}</span>
        )
      }
      footerRight={
        <>
          <Button
            type="button"
            variant="outline"
            disabled={busy}
            onClick={() => void navigate({ to: "/ai/models" })}
          >
            {t.cancel}
          </Button>
          <Button type="submit" disabled={!canSubmit}>
            {busy && <Spinner className="size-3.5" />}
            {primaryButtonLabel}
          </Button>
        </>
      }
    >
      {presetsQuery.error ? (
        <LoadError resource="providers" error={presetsQuery.error} onRetry={() => void presetsQuery.refetch()} />
      ) : presetsQuery.isPending ? (
        <div className="grid gap-4">
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-48 w-full" />
        </div>
      ) : (
        <>
          <div className="grid gap-2">
            <SettingsEntityHeader
              icon={
                <ProviderVendorIcon
                  presetID={iconPresetID}
                  baseURL={baseURL}
                  size={20}
                  className="text-foreground"
                />
              }
              title={headingTitle}
              meta={hostOfURL(baseURL) ? <span className="font-mono">{hostOfURL(baseURL)}</span> : undefined}
            />
            {isCustom && <p className="text-xs text-muted-foreground">{t.customProviderDesc}</p>}
          </div>

          {error && (
            <div
              role="alert"
              className="flex flex-wrap items-center gap-2 rounded-card border border-destructive/30 bg-destructive-soft px-3.5 py-2.5 text-xs text-destructive"
            >
              <span className="min-w-0 flex-1">{error}</span>
              {isLocalMagpie && (
                <Link
                  to="/ai/models/new/$preset"
                  params={{ preset: "custom" }}
                  search={{}}
                  className="font-medium underline underline-offset-4 hover:opacity-80"
                >
                  {t.useCustomAddressInstead}
                </Link>
              )}
            </div>
          )}

          <FormSection
            title={t.connectionSectionTitle}
            description={t.connectionSectionNewDesc}
          >
            <Field label={t.name} required={!isCustom} hint={t.providerNameHint}>
              {(p) => (
                <Input
                  {...p}
                  type="text"
                  value={name}
                  placeholder={headingTitle}
                  disabled={busy}
                  onChange={(e) => {
                    setNameDraft(e.target.value);
                  }}
                />
              )}
            </Field>

            {isLocalMagpie ? (
              <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-border-subtle bg-card px-3.5 py-3">
                <div className="flex min-w-0 items-center gap-2.5">
                  <ProviderVendorIcon presetID="magpie" size={18} className="shrink-0 text-muted-foreground" />
                  <span className="font-mono text-sm text-muted-foreground">http://127.0.0.1:3425/v1</span>
                </div>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={busy}
                  onClick={() => probeModels.mutate()}
                >
                  {probeModels.isPending ? <Spinner className="size-3.5" /> : <Zap aria-hidden className="size-3.5" />}
                  {importDraft ? t.refetchModels : t.connectLocalMagpie}
                </Button>
              </div>
            ) : (
              <>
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
                            disabled={busy}
                            onClick={() => {
                              if (idx === regionIndex) return;
                              setRegionIndex(idx);
                              setUrlDraft(null);
                              resetProbeState();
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
                  <Field label={t.apiAddress} required hint={t.apiAddressHint}>
                    {(p) => (
                      <Input
                        {...p}
                        type="text"
                        value={baseURL}
                        onChange={(e) => {
                          setUrlDraft(e.target.value);
                          resetProbeState();
                        }}
                        placeholder={activePreset?.baseURLs[0] || "https://api.example.com/v1"}
                        className="font-mono"
                        autoCapitalize="none"
                        autoCorrect="off"
                        autoComplete="off"
                        spellCheck={false}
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
                      autoCapitalize="none"
                      autoCorrect="off"
                      spellCheck={false}
                      autoComplete="off"
                      value={apiKey}
                      onChange={(e) => {
                        setApiKey(e.target.value);
                        resetProbeState();
                      }}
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
                      <Field label={t.apiAddress} hint={t.customAddressHint}>
                        {(p) => (
                          <Input
                            {...p}
                            type="text"
                            value={baseURL}
                            onChange={(e) => {
                              setUrlDraft(e.target.value);
                              resetProbeState();
                            }}
                            placeholder={activePreset?.baseURLs[regionIndex] || ""}
                            className="font-mono"
                            autoCapitalize="none"
                            autoCorrect="off"
                            autoComplete="off"
                            spellCheck={false}
                            disabled={busy}
                          />
                        )}
                      </Field>
                    )}
                  </div>
                )}

                {isCustom && customProtocols.length > 0 && (
                  <Field label={t.protocol} hint={t.protocolHint}>
                    {(p) => (
                      <NativeSelect
                        {...p}
                        value={customProtocol}
                        onChange={(e) => {
                          setCustomProtocol(e.target.value);
                          resetProbeState();
                        }}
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
              </>
            )}
          </FormSection>

          <FormSection
            title={t.modelsSectionTitle}
            description={t.modelsSectionNewDesc}
            action={
              !isDirectCreate ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={!canProbe}
                  onClick={() => probeModels.mutate()}
                >
                  {probeModels.isPending ? (
                    <Spinner className="size-3.5" />
                  ) : (
                    <RefreshCw aria-hidden className="size-3.5" />
                  )}
                  {importDraft ? t.refetchModels : t.fetchModels}
                </Button>
              ) : undefined
            }
          >
            {isDirectCreate ? (
              <p className="rounded-card border border-border-subtle bg-card px-4 py-4 text-xs text-muted-foreground">
                {t.bedrockNoDiscoveryHint}
              </p>
            ) : probeModels.isPending && !importDraft ? (
              <div className="flex items-center gap-2 rounded-card border border-border-subtle bg-card px-4 py-6 text-sm text-muted-foreground">
                <Spinner className="size-4" />
                <span>{t.fetchingModels}</span>
              </div>
            ) : !importDraft ? (
              <p className="rounded-card border border-border-subtle bg-card px-4 py-5 text-xs text-muted-foreground">
                {t.fetchModelsIdleHint}
              </p>
            ) : (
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
                onToggle={(modelID, enabled) => {
                  setImportDraft((prev) => reduceImportDraft(prev, { type: "toggle", modelID, enabled }));
                }}
                onBulk={(action, targetIDs) => {
                  setImportDraft((prev) => reduceImportDraft(prev, { type: "bulk", action, targetIDs }));
                }}
              />
            )}
          </FormSection>
        </>
      )}
    </SettingsDedicatedFormPage>
  );
}
