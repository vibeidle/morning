import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { KeyRound, Trash2 } from "lucide-react";
import { useState, type FormEvent } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import {
  ChannelGrantSelector,
  summarizeKeyGrants,
  useAPIKeyCopy,
  type APIKeyPreset,
  type ChannelScope,
} from "@/components/settings/api-key-dialogs";
import { EmbeddedGatewayCheck } from "@/components/settings/embedded-gateway-check";
import {
  SettingsDedicatedFormPage,
  SettingsEntityHeader,
  SettingsListCard,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Field, FormSection, Input, Switch } from "@/components/ui/form";
import { adminKeys, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { channelLabel, useChannels } from "@/lib/channels";
import { gatewayCheckState, gatewayReachableAddresses, remoteKeys } from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

type ReturnContext = {
  from?: "network" | "remotes" | "apikeys" | "remote-detail";
  remoteID?: string;
};

function formatLocalKeyTimestamp(now = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(now.getMonth() + 1)}-${pad(now.getDate())} ${pad(now.getHours())}:${pad(now.getMinutes())}`;
}

function initialScopeOf(apiKey?: APIKey): ChannelScope {
  if (!apiKey) return "all";
  if (apiKey.allChannels) return "all";
  if ((apiKey.channelPermissions?.length ?? 0) > 0) return "selected";
  return "none";
}

function navigateBack(navigate: ReturnType<typeof useNavigate>, ctx: ReturnContext) {
  if (ctx.from === "network") {
    void navigate({ to: "/admin/network" });
    return;
  }
  if (ctx.from === "remote-detail" && ctx.remoteID) {
    void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: ctx.remoteID }, search: {} });
    return;
  }
  if (ctx.from === "remotes") {
    void navigate({ to: "/admin/remotes" });
    return;
  }
  void navigate({ to: "/admin/apikeys" });
}

type APIKeyFormValues = {
  preset: APIKeyPreset;
  name: string;
  enabled: boolean;
  scope: ChannelScope;
  allReadOnly: boolean;
  channelPermissions: APIKey["channelPermissions"];
  morningAccess: boolean;
  channelAccess: boolean;
  workspaceRead: boolean;
  admin: boolean;
  externalURL: string;
};

function valuesFromAPIKey(apiKey: APIKey | undefined, defaultPreset: APIKeyPreset): APIKeyFormValues {
  const editing = Boolean(apiKey);
  return {
    preset: editing ? "custom" : defaultPreset,
    name: apiKey?.name ?? "",
    enabled: (apiKey?.status ?? 1) === 1,
    scope: editing ? initialScopeOf(apiKey) : defaultPreset === "channel_register" ? "none" : "all",
    allReadOnly: editing ? Boolean(apiKey?.allChannelsReadOnly) : defaultPreset !== "channel_register",
    channelPermissions: apiKey?.channelPermissions ?? [],
    morningAccess: editing ? Boolean(apiKey?.morningAccess) : defaultPreset === "device_link",
    channelAccess: editing ? Boolean(apiKey?.channelAccess) : defaultPreset === "channel_register",
    workspaceRead: apiKey?.workspaceRead ?? false,
    admin: apiKey?.admin ?? false,
    externalURL: "",
  };
}

function sameChannelPermissions(a: APIKey["channelPermissions"], b: APIKey["channelPermissions"]): boolean {
  if (a.length !== b.length) return false;
  return a.every((grant) => {
    const match = b.find((p) => p.channelID === grant.channelID);
    return Boolean(match) && Boolean(match?.readOnly) === Boolean(grant.readOnly);
  });
}

function sameFormValues(a: APIKeyFormValues, b: APIKeyFormValues): boolean {
  return (
    a.preset === b.preset &&
    a.name === b.name &&
    a.enabled === b.enabled &&
    a.scope === b.scope &&
    a.allReadOnly === b.allReadOnly &&
    sameChannelPermissions(a.channelPermissions, b.channelPermissions) &&
    a.morningAccess === b.morningAccess &&
    a.channelAccess === b.channelAccess &&
    a.workspaceRead === b.workspaceRead &&
    a.admin === b.admin &&
    a.externalURL.trim() === b.externalURL.trim()
  );
}

function APIKeyForm({
  apiKey,
  defaultPreset = "device_link",
  returnCtx,
}: {
  apiKey?: APIKey;
  defaultPreset?: APIKeyPreset;
  returnCtx: ReturnContext;
}) {
  const copy = useAPIKeyCopy();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { user } = useSession();
  const editing = Boolean(apiKey);
  const fromEnv = Boolean(apiKey?.readOnly);
  const isCurrentSession = editing && Boolean(apiKey?.id) && user?.apiKeyID === apiKey?.id;

  const channels = useChannels();
  const settings = useQuery(adminSettingsQuery());

  const baseValues = valuesFromAPIKey(apiKey, defaultPreset);
  const [draftState, setDraftState] = useState<{ base: APIKeyFormValues; values: APIKeyFormValues } | null>(null);
  const [created, setCreated] = useState<APIKey | undefined>();
  const [deleteOpen, setDeleteOpen] = useState(false);

  const values = draftState ? draftState.values : baseValues;
  const {
    preset,
    name,
    enabled,
    scope,
    allReadOnly,
    channelPermissions,
    morningAccess,
    channelAccess,
    workspaceRead,
    admin,
    externalURL,
  } = values;

  const updateValues = (updater: (prev: APIKeyFormValues) => APIKeyFormValues) => {
    setDraftState((prev) => {
      const base = prev?.base ?? baseValues;
      const nextValues = updater(prev?.values ?? baseValues);
      return sameFormValues(nextValues, base) ? null : { base, values: nextValues };
    });
  };

  const setName = (next: string) => updateValues((prev) => ({ ...prev, name: next }));
  const setEnabled = (next: boolean) => updateValues((prev) => ({ ...prev, enabled: next }));
  const setScope = (next: ChannelScope) => updateValues((prev) => ({ ...prev, scope: next }));
  const setAllReadOnly = (next: boolean) => updateValues((prev) => ({ ...prev, allReadOnly: next }));
  const setChannelPermissions = (next: APIKey["channelPermissions"]) =>
    updateValues((prev) => ({ ...prev, channelPermissions: next }));
  const setMorningAccess = (next: boolean) => updateValues((prev) => ({ ...prev, morningAccess: next }));
  const setChannelAccess = (next: boolean) => updateValues((prev) => ({ ...prev, channelAccess: next }));
  const setWorkspaceRead = (next: boolean) => updateValues((prev) => ({ ...prev, workspaceRead: next }));
  const setAdmin = (next: boolean) => updateValues((prev) => ({ ...prev, admin: next }));
  const setExternalURL = (next: string) => updateValues((prev) => ({ ...prev, externalURL: next }));

  const isDirty = !created && !fromEnv && draftState !== null && !sameFormValues(draftState.values, draftState.base);

  const leaveGuard = useDirtyLeaveGuard(isDirty);

  const effectivePreset: APIKeyPreset = editing ? "custom" : preset;

  const selectPreset = (next: APIKeyPreset) => {
    updateValues((prev) => {
      if (next === "device_link") {
        return {
          ...prev,
          preset: next,
          admin: false,
          scope: "all",
          allReadOnly: true,
          morningAccess: true,
          channelAccess: false,
          workspaceRead: false,
        };
      }
      if (next === "channel_register") {
        return {
          ...prev,
          preset: next,
          admin: false,
          scope: "none",
          allReadOnly: false,
          channelPermissions: [],
          morningAccess: false,
          channelAccess: true,
          workspaceRead: false,
        };
      }
      return { ...prev, preset: next };
    });
  };

  const resetForNew = () => {
    setCreated(undefined);
    setDraftState(null);
  };

  const hasChannelGrant = scope === "all" || (scope === "selected" && channelPermissions.length > 0);
  const hasEmptyCreatePermission =
    !editing &&
    (effectivePreset === "device_link"
      ? !hasChannelGrant && !morningAccess
      : effectivePreset === "custom"
        ? !admin && !hasChannelGrant && !morningAccess && !channelAccess && !workspaceRead
        : false);

  const buildPermissions = () => {
    if (!editing && effectivePreset === "channel_register") {
      return {
        admin: false,
        allChannels: false,
        allChannelsReadOnly: false,
        channelPermissions: [],
        channelAccess: true,
        morningAccess: false,
        workspaceRead: false,
      };
    }
    if (admin) {
      return {
        admin: true,
        allChannels: false,
        allChannelsReadOnly: false,
        channelPermissions: [],
        channelAccess: false,
        morningAccess: false,
        workspaceRead: false,
      };
    }
    return {
      admin: false,
      allChannels: scope === "all",
      allChannelsReadOnly: scope === "all" && allReadOnly,
      channelPermissions: scope === "selected" ? channelPermissions : [],
      channelAccess: effectivePreset === "device_link" ? false : channelAccess,
      morningAccess,
      workspaceRead: effectivePreset === "device_link" ? false : workspaceRead,
    };
  };

  const invalidateRelated = () => {
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
    if (apiKey?.id) {
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeyDetail(apiKey.id) });
    }
    if (returnCtx.remoteID) {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(returnCtx.remoteID) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
    }
  };

  const save = useMutation({
    mutationFn: () => {
      const permissions = buildPermissions();
      const rawName = name.trim();
      const isDeviceLinkCreate = !editing && effectivePreset === "device_link";
      const submittedName =
        rawName || (isDeviceLinkCreate ? formatMessage(copy.defaultDeviceLinkKeyName, { time: formatLocalKeyTimestamp() }) : "");
      if (editing) {
        return unwrap<APIKey>(
          client.PUT("/api/v1/apikeys/{apiKeyID}", {
            params: { path: { apiKeyID: apiKey!.id! } },
            body: { ...permissions, name: submittedName, status: enabled ? 1 : 2 },
          }),
        );
      }
      return unwrap<APIKey>(
        client.POST("/api/v1/apikeys", {
          body: { ...permissions, name: submittedName, status: 1 },
        }),
      );
    },
    onSuccess: (result) => {
      invalidateRelated();
      if (editing) {
        toast.success(copy.updated);
        leaveGuard.allowNextNavigation();
        navigateBack(navigate, returnCtx);
      } else {
        setCreated(result);
      }
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const remove = async () => {
    if (!apiKey?.id) return;
    await unwrap(client.DELETE("/api/v1/apikeys/{apiKeyID}", { params: { path: { apiKeyID: apiKey.id } } }));
    toast.success(copy.deleted);
    invalidateRelated();
    leaveGuard.allowNextNavigation();
    void navigate({ to: "/admin/apikeys", replace: true });
  };

  const resolveChannelName = (id: string) => {
    const found = channels.data?.find((item) => item.id === id);
    return found ? channelLabel(found) : id;
  };

  if (created) {
    const sharing = settings.data?.lanSharing;
    const gwState = gatewayCheckState(sharing);
    const reachable = gatewayReachableAddresses(sharing);
    const displayAddress = externalURL.trim() || (gwState === "ready" ? reachable[0] ?? "" : "");
    const showPairingCard = effectivePreset === "device_link";
    const unavailableReason =
      gwState === "disabled"
        ? copy.addressUnavailableGatewayOff
        : gwState === "local_only"
          ? copy.addressUnavailableLocalOnly
          : gwState === "locked_local"
            ? copy.addressUnavailableLocked
            : copy.addressUnavailableExternal;
    const presetLabel =
      effectivePreset === "device_link"
        ? copy.presetDeviceLink
        : effectivePreset === "channel_register"
          ? copy.presetChannelRegister
          : copy.presetCustom;

    return (
      <SettingsDedicatedFormPage
        title={copy.createTitle}
        crumbs={[{ label: copy.title, link: { to: "/admin/apikeys" } }]}
        footerLeft={
          showPairingCard ? <span>{copy.createdWaitingPeerHint}</span> : <span>{copy.createdPasswordHint}</span>
        }
        footerRight={
          <>
            <Button type="button" variant="outline" onClick={resetForNew}>
              {copy.createAnother}
            </Button>
            <Button type="button" onClick={() => navigateBack(navigate, returnCtx)}>
              {copy.done}
            </Button>
          </>
        }
      >
        <SettingsEntityHeader
          icon={<KeyRound className="size-5" />}
          title={created.name || copy.unnamed}
          meta={
            <>
              <Badge tone="success">{copy.receiptBadgeCreated}</Badge>
              <span>{presetLabel}</span>
            </>
          }
        />

        <FormSection
          title={copy.receiptSectionConnect}
          description={showPairingCard ? copy.receiptSectionConnectDesc : copy.createdHint}
        >
          {showPairingCard &&
            (displayAddress ? (
              <div className="grid gap-1.5">
                <span className="text-xs font-medium text-muted-foreground">{copy.deviceAddress}</span>
                <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted px-3 py-2">
                  <code className="min-w-0 flex-1 font-mono text-sm text-foreground break-all">{displayAddress}</code>
                  <CopyButton value={displayAddress} label={copy.copyAddress} />
                </div>
                <p className="text-xs text-muted-foreground">{copy.receiptAddressHint}</p>
              </div>
            ) : (
              <div role="alert" className="grid gap-1 rounded-card border border-warning/35 bg-warning-soft/50 p-3 text-xs">
                <span className="font-medium text-foreground">{copy.addressUnavailableTitle}</span>
                <span className="text-muted-foreground">{unavailableReason}</span>
              </div>
            ))}

          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{copy.key}</span>
            <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted px-3 py-2">
              <code className="min-w-0 flex-1 font-mono text-sm text-foreground wrap-anywhere">{created.key}</code>
              <CopyButton value={created.key ?? ""} label={copy.copied} />
            </div>
            <p className="text-xs text-muted-foreground">{copy.createdPasswordHint}</p>
          </div>
        </FormSection>

        <FormSection
          title={copy.receiptSectionPermissions}
          description={copy.receiptSectionPermissionsDesc}
        >
          <SettingsListCard>
            <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-sm">
              <span className="text-muted-foreground">{copy.receiptChannelsLabel}</span>
              <span className="font-medium text-foreground">
                {summarizeKeyGrants(created, copy, resolveChannelName)}
              </span>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-sm">
              <span className="text-muted-foreground">{copy.receiptPeerShareLabel}</span>
              <span className="font-medium text-foreground">
                {created.morningAccess ? copy.receiptPeerShareAllowed : copy.receiptPeerShareDenied}
              </span>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-sm">
              <span className="text-muted-foreground">{copy.receiptUsageLabel}</span>
              <span className="text-muted-foreground">{copy.noLinkedDeviceYet}</span>
            </div>
          </SettingsListCard>
        </FormSection>
      </SettingsDedicatedFormPage>
    );
  }

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (fromEnv || hasEmptyCreatePermission || save.isPending) return;
    save.mutate();
  };

  const pageTitle = editing ? apiKey!.name || copy.unnamed : copy.createTitle;

  return (
    <>
      <SettingsDedicatedFormPage
        title={pageTitle}
        crumbs={[{ label: copy.title, link: { to: "/admin/apikeys" } }]}
        onSubmit={handleSubmit}
        leaveGuard={leaveGuard}
        discardTitle={copy.discardDraftPrompt}
        discardConfirmLabel={copy.discardDraftConfirm}
        discardCancelLabel={copy.discardDraftKeepEditing}
        footerLeft={
          <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
            {editing && apiKey && !fromEnv && (
              <>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={save.isPending}
                  onClick={() => setDeleteOpen(true)}
                  className="-ml-2 text-destructive hover:bg-destructive-soft hover:text-destructive"
                >
                  <Trash2 aria-hidden className="size-3.5" />
                  {copy.deleteMore}
                </Button>
                <span aria-hidden className="text-border">·</span>
              </>
            )}
            <span>{isDirty ? copy.unsavedChanges : copy.noUnsavedChanges}</span>
          </div>
        }
        footerRight={
          <>
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={() => navigateBack(navigate, returnCtx)}
            >
              {copy.cancel}
            </Button>
            {!fromEnv && (
              <Button type="submit" disabled={save.isPending || hasEmptyCreatePermission}>
                {save.isPending && <Spinner className="size-3.5" />}
                {editing ? copy.save : copy.create}
              </Button>
            )}
          </>
        }
      >
        {editing && apiKey && (
          <SettingsEntityHeader
            icon={<KeyRound className="size-5" />}
            title={apiKey.name || copy.unnamed}
            meta={
              <>
                <Badge tone={enabled ? "success" : "outline"}>{enabled ? copy.active : copy.disabled}</Badge>
                {isCurrentSession && <Badge tone="primary">{copy.currentSession}</Badge>}
              </>
            }
          />
        )}

        {fromEnv && (
          <div role="status" className="rounded-card border border-border-subtle bg-muted/40 px-3.5 py-2.5 text-xs text-muted-foreground">
            {copy.envReadOnlyNotice}
          </div>
        )}

        <FormSection title={copy.sectionBasic} description={copy.subtitle}>
          <Field label={copy.name} fieldKey="name" hint={!editing ? copy.nameHint : undefined}>
            {(props) => (
              <Input
                {...props}
                value={name}
                disabled={fromEnv || save.isPending}
                onChange={(event) => setName(event.target.value)}
                placeholder={copy.namePlaceholder}
              />
            )}
          </Field>

          {!editing && (
            <div className="grid gap-2">
              <span className="text-sm font-medium text-foreground">{copy.presetLabel}</span>
              <div role="radiogroup" aria-label={copy.presetLabel} className="grid gap-2 sm:grid-cols-3">
                {(
                  [
                    ["device_link", copy.presetDeviceLink, copy.presetDeviceLinkDesc],
                    ["channel_register", copy.presetChannelRegister, copy.presetChannelRegisterDesc],
                    ["custom", copy.presetCustom, copy.presetCustomDesc],
                  ] as const
                ).map(([value, label, desc]) => {
                  const active = preset === value;
                  return (
                    <button
                      key={value}
                      type="button"
                      role="radio"
                      aria-checked={active}
                      onClick={() => selectPreset(value)}
                      className={cn(
                        "grid content-start gap-1 rounded-card border px-3.5 py-2.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        active
                          ? "border-primary bg-hover text-foreground"
                          : "border-border-subtle bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                      )}
                    >
                      <span className="text-sm font-medium text-foreground">{label}</span>
                      <span className="text-xs text-muted-foreground">{desc}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {editing && (
            <div className="grid gap-1.5">
              <SettingsListCard>
                <SettingsSwitchRow
                  title={copy.active}
                  description={copy.statusRowDesc}
                  control={
                    <Switch
                      checked={enabled}
                      disabled={fromEnv || save.isPending}
                      onCheckedChange={setEnabled}
                      aria-label={copy.status}
                    />
                  }
                />
              </SettingsListCard>
              {isCurrentSession && !enabled && (
                <p role="alert" className="text-xs text-destructive">
                  {copy.disableCurrentHint}
                </p>
              )}
            </div>
          )}

          {!editing && effectivePreset === "device_link" && (
            <EmbeddedGatewayCheck externalURL={externalURL} onExternalURLChange={setExternalURL} />
          )}
        </FormSection>

        {!editing && effectivePreset === "channel_register" ? (
          <FormSection title={copy.sectionChannelPerms} description={copy.channelRegisterOnlyTitle}>
            <div className="rounded-card border border-border-subtle bg-muted/40 p-3.5 text-xs text-muted-foreground">
              {copy.channelRegisterOnlyHint}
            </div>
          </FormSection>
        ) : (
          <>
            {!admin && (
              <FormSection title={copy.sectionChannelPerms} description={copy.selectedChannelsHint}>
                <ChannelGrantSelector
                  scope={scope}
                  onScopeChange={setScope}
                  allReadOnly={allReadOnly}
                  onAllReadOnlyChange={setAllReadOnly}
                  channelPermissions={channelPermissions}
                  onChannelPermissionsChange={setChannelPermissions}
                  channels={channels.data}
                  channelsLoading={channels.isPending}
                  channelsError={channels.error}
                  onRetryChannels={() => void channels.refetch()}
                  disabled={fromEnv || save.isPending}
                />
              </FormSection>
            )}

            <FormSection title={copy.sectionOtherPerms} description={copy.sectionOtherPermsDesc}>
              <SettingsListCard>
                {!admin && (
                  <SettingsSwitchRow
                    title={copy.allowPeerShare}
                    description={copy.allowPeerShareHint}
                    control={
                      <Switch
                        aria-label={copy.allowPeerShare}
                        checked={morningAccess}
                        disabled={fromEnv || save.isPending}
                        onCheckedChange={(checked) => setMorningAccess(Boolean(checked))}
                      />
                    }
                  />
                )}
                {(editing || effectivePreset === "custom") && !admin && (
                  <>
                    <SettingsSwitchRow
                      title={copy.allowChannel}
                      control={
                        <Switch
                          aria-label={copy.allowChannel}
                          checked={channelAccess}
                          disabled={fromEnv || save.isPending}
                          onCheckedChange={(checked) => setChannelAccess(Boolean(checked))}
                        />
                      }
                    />
                    <SettingsSwitchRow
                      title={copy.allowWorkspaceRead}
                      description={copy.workspaceReadHint}
                      control={
                        <Switch
                          aria-label={copy.allowWorkspaceRead}
                          checked={workspaceRead}
                          disabled={fromEnv || save.isPending}
                          onCheckedChange={(checked) => setWorkspaceRead(Boolean(checked))}
                        />
                      }
                    />
                  </>
                )}
                {(editing || effectivePreset === "custom") && (
                  <SettingsSwitchRow
                    title={copy.adminGrant}
                    description={copy.adminGrantHint}
                    control={
                      <Switch
                        aria-label={copy.adminGrant}
                        checked={admin}
                        disabled={fromEnv || save.isPending}
                        onCheckedChange={(checked) => setAdmin(Boolean(checked))}
                      />
                    }
                  />
                )}
              </SettingsListCard>
            </FormSection>
          </>
        )}

        {hasEmptyCreatePermission && (
          <p role="alert" className="text-xs text-destructive">
            {effectivePreset === "custom" ? copy.emptyCustomPermission : copy.emptyDeviceLinkPermission}
          </p>
        )}
      </SettingsDedicatedFormPage>

      {editing && apiKey && (
        <ConfirmDialog
          open={deleteOpen}
          onOpenChange={setDeleteOpen}
          title={formatMessage(copy.deleteTitle, { name: apiKey.name || apiKey.id || "" })}
          description={isCurrentSession ? copy.deleteCurrentHint : copy.deleteHint}
          confirmLabel={copy.delete}
          onConfirm={remove}
        />
      )}
    </>
  );
}

export function AdminAPIKeyNewPage() {
  useLocale();
  const search = useSearch({ strict: false }) as {
    preset?: APIKeyPreset;
    from?: ReturnContext["from"];
    remoteID?: string;
  };
  return (
    <APIKeyForm
      defaultPreset={search.preset ?? "device_link"}
      returnCtx={{ from: search.from, remoteID: search.remoteID }}
    />
  );
}

export function AdminAPIKeyEditPage() {
  useLocale();
  const copy = useAPIKeyCopy();
  const { apiKeyID } = useParams({ strict: false }) as { apiKeyID: string };
  const search = useSearch({ strict: false }) as {
    from?: ReturnContext["from"];
    remoteID?: string;
  };

  const detailQuery = useQuery({
    queryKey: adminKeys.apiKeyDetail(apiKeyID),
    queryFn: () =>
      unwrap<APIKey>(
        client.GET("/api/v1/apikeys/{apiKeyID}", {
          params: { path: { apiKeyID } },
        }),
      ),
    retry: false,
    staleTime: 0,
    refetchOnMount: "always",
    refetchOnWindowFocus: false,
  });

  if (detailQuery.error) {
    return (
      <SettingsDedicatedFormPage
        title={apiKeyID}
        crumbs={[{ label: copy.title, link: { to: "/admin/apikeys" } }]}
      >
        <LoadError resource="keys" error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />
      </SettingsDedicatedFormPage>
    );
  }

  if (detailQuery.isPending || (detailQuery.isFetching && !detailQuery.isFetchedAfterMount)) {
    return (
      <SettingsDedicatedFormPage
        title={apiKeyID}
        crumbs={[{ label: copy.title, link: { to: "/admin/apikeys" } }]}
      >
        <div className="grid gap-4">
          <Skeleton className="h-12 w-64" />
          <Skeleton className="h-48 w-full" />
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  if (!detailQuery.data) {
    return (
      <SettingsDedicatedFormPage
        title={copy.notFound}
        crumbs={[{ label: copy.title, link: { to: "/admin/apikeys" } }]}
      >
        <div className="grid gap-3 rounded-card border border-border-subtle bg-card p-6 text-sm">
          <p className="text-muted-foreground">{copy.notFound}</p>
          <div>
            <Button variant="outline" size="sm" asChild>
              <Link to="/admin/apikeys">{copy.backToList}</Link>
            </Button>
          </div>
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  return (
    <APIKeyForm
      key={detailQuery.data.id}
      apiKey={detailQuery.data}
      returnCtx={{ from: search.from, remoteID: search.remoteID }}
    />
  );
}
