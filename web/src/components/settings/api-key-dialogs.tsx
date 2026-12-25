import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { EmbeddedGatewayCheck } from "@/components/settings/embedded-gateway-check";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { LoadError } from "@/components/ui/display";
import { Checkbox, Field, Input, Switch } from "@/components/ui/form";
import { adminKeys, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey, type Channel, type Principal } from "@/lib/api";
import { meKey, useSession } from "@/lib/auth";
import { channelLabel, useChannels } from "@/lib/channels";
import { gatewayCheckState, gatewayReachableAddresses, isAgentSessionChannelType } from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { adminAPIKeysChinese, adminAPIKeysEnglish } from "@/locales/admin-apikeys";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export type ChannelScope = "none" | "selected" | "all";
export type APIKeyPreset = "device_link" | "channel_register" | "custom";

export function useAPIKeyCopy() {
  return useLocale() === "zh-Hans" ? adminAPIKeysChinese : adminAPIKeysEnglish;
}

function formatLocalKeyTimestamp(now = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(now.getMonth() + 1)}-${pad(now.getDate())} ${pad(now.getHours())}:${pad(now.getMinutes())}`;
}

/** SegmentedControl renders an accessible radio group styled with Morning's Graphite track tokens. */
export function SegmentedControl<T extends string>({
  ariaLabel,
  value,
  options,
  onChange,
  disabled,
  size = "default",
  className,
}: {
  ariaLabel: string;
  value: T;
  options: readonly { value: T; label: string }[];
  onChange: (value: T) => void;
  disabled?: boolean;
  size?: "default" | "sm";
  className?: string;
}) {
  return (
    <div
      role="radiogroup"
      aria-label={ariaLabel}
      className={cn("inline-flex items-center gap-0.5 rounded-control bg-seg-track p-0.5", className)}
    >
      {options.map((option) => {
        const active = value === option.value;
        return (
          <button
            key={option.value}
            type="button"
            role="radio"
            aria-checked={active}
            disabled={disabled}
            onClick={() => onChange(option.value)}
            className={cn(
              "rounded-[4px] whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50",
              size === "sm" ? "px-2 py-0.5 text-xs" : "px-3 py-1 text-sm",
              active ? "bg-card font-medium text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
            )}
          >
            {option.label}
          </button>
        );
      })}
    </div>
  );
}

/** SecretDialog displays a newly rotated or generated raw API key with copy action. */
export function SecretDialog({
  title,
  description,
  secret,
  onClose,
}: {
  title: string;
  description: string;
  secret?: string;
  onClose: () => void;
}) {
  const copy = useAPIKeyCopy();
  return (
    <Dialog open={!!secret} onOpenChange={(open) => !open && onClose()}>
      <DialogContent>
        <DialogHeader title={title} description={description} />
        <div className="flex items-center gap-2 rounded-control border bg-muted px-3 py-2">
          <code className="min-w-0 flex-1 font-mono text-sm wrap-anywhere">{secret}</code>
          <CopyButton value={secret ?? ""} label={copy.copied} />
        </div>
        <DialogFooter>
          <Button onClick={onClose}>{copy.done}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** ChannelGrantSelector renders the 3-way channel scope control (None / Selected / All) and per-channel permissions. */
export function ChannelGrantSelector({
  scope,
  onScopeChange,
  allReadOnly,
  onAllReadOnlyChange,
  channelPermissions,
  onChannelPermissionsChange,
  channels,
  channelsLoading,
  channelsError,
  onRetryChannels,
  disabled,
}: {
  scope: ChannelScope;
  onScopeChange: (scope: ChannelScope) => void;
  allReadOnly: boolean;
  onAllReadOnlyChange: (readOnly: boolean) => void;
  channelPermissions: APIKey["channelPermissions"];
  onChannelPermissionsChange: (next: APIKey["channelPermissions"]) => void;
  channels: Channel[] | undefined;
  channelsLoading?: boolean;
  channelsError?: unknown;
  onRetryChannels?: () => void;
  disabled?: boolean;
}) {
  const copy = useAPIKeyCopy();

  const permissionOf = (channelID: string): "none" | "read_only" | "read_write" => {
    const found = channelPermissions.find((grant) => grant.channelID === channelID);
    if (!found) return "none";
    return found.readOnly ? "read_only" : "read_write";
  };

  const setChannelLevel = (channelID: string, level: "none" | "read_only" | "read_write") => {
    const rest = channelPermissions.filter((grant) => grant.channelID !== channelID);
    if (level === "none") {
      onChannelPermissionsChange(rest);
      return;
    }
    onChannelPermissionsChange([...rest, { channelID, readOnly: level === "read_only" }]);
  };

  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-sm font-medium text-foreground">{copy.channelScopeLabel}</span>
        <SegmentedControl
          ariaLabel={copy.channelScopeAria}
          value={scope}
          disabled={disabled}
          onChange={onScopeChange}
          options={[
            { value: "none", label: copy.scopeNone },
            { value: "selected", label: copy.scopeSelected },
            { value: "all", label: copy.scopeAll },
          ]}
        />
      </div>

      {scope === "all" && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-border-subtle bg-muted/40 px-3 py-2.5">
          <p className="min-w-0 flex-1 text-xs text-muted-foreground">{copy.allChannelsDesc}</p>
          <SegmentedControl
            ariaLabel={copy.allChannelsPermissionAria}
            size="sm"
            disabled={disabled}
            value={allReadOnly ? "read_only" : "read_write"}
            onChange={(val) => onAllReadOnlyChange(val === "read_only")}
            options={[
              { value: "read_only", label: copy.readOnly },
              { value: "read_write", label: copy.readWrite },
            ]}
          />
        </div>
      )}

      {scope === "selected" && (
        <div className="grid gap-2">
          <div className="max-h-52 divide-y divide-border-subtle overflow-y-auto rounded-card border border-border-subtle">
            {channelsError ? (
              <div className="p-2">
                <LoadError resource="channels" error={channelsError} onRetry={() => onRetryChannels?.()} />
              </div>
            ) : !channelsLoading && (!channels || channels.length === 0) ? (
              <p className="px-3 py-4 text-center text-xs text-muted-foreground">{copy.noChannelsYet}</p>
            ) : (
              channels?.map((channel) => {
                const label = channelLabel(channel);
                const level = permissionOf(channel.id);
                const hint = channel.remote
                  ? formatMessage(copy.fromDevice, { device: channel.morningName || channel.morningID })
                  : isAgentSessionChannelType(channel.type)
                    ? copy.agentSessionHint
                    : undefined;
                return (
                  <div key={channel.id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-sm font-medium text-foreground">{label}</div>
                      {hint && <div className="truncate text-xs text-muted-foreground">{hint}</div>}
                    </div>
                    <SegmentedControl
                      ariaLabel={formatMessage(copy.channelPermissionAria, { name: label })}
                      size="sm"
                      disabled={disabled}
                      value={level}
                      onChange={(next) => setChannelLevel(channel.id, next)}
                      options={[
                        { value: "none", label: copy.noneOption },
                        { value: "read_only", label: copy.readOnly },
                        { value: "read_write", label: copy.readWrite },
                      ]}
                    />
                  </div>
                );
              })
            )}
          </div>
          <p className="text-xs text-muted-foreground">{copy.selectedChannelsHint}</p>
        </div>
      )}

      {scope === "none" && (
        <p className="rounded-card border border-border-subtle bg-muted/40 px-3 py-2.5 text-xs text-muted-foreground">
          {copy.noneChannelsHint}
        </p>
      )}
    </div>
  );
}

function initialScopeOf(apiKey?: APIKey): ChannelScope {
  if (!apiKey) return "all";
  if (apiKey.allChannels) return "all";
  if ((apiKey.channelPermissions?.length ?? 0) > 0) return "selected";
  return "none";
}

/** APIKeyFormDialog is the single unified creation and editing dialog shared by AllowDevice and API Keys. */
export function APIKeyFormDialog({
  entry,
  apiKey,
  defaultPreset = "device_link",
  open,
  onOpenChange,
  onCreated,
}: {
  entry: "allow_device" | "apikeys";
  apiKey?: APIKey;
  defaultPreset?: APIKeyPreset;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated?: (created: APIKey) => void;
}) {
  const copy = useAPIKeyCopy();
  const queryClient = useQueryClient();
  const { user } = useSession();
  const editing = !!apiKey;
  const isAllowDevice = !editing && entry === "allow_device";
  const isCurrentSession = editing && !!apiKey.id && user?.apiKeyID === apiKey.id;

  const channels = useChannels();
  const settings = useQuery(adminSettingsQuery());

  const [preset, setPreset] = useState<APIKeyPreset>(isAllowDevice ? "device_link" : defaultPreset);
  const [name, setName] = useState(apiKey?.name ?? "");
  const [enabled, setEnabled] = useState((apiKey?.status ?? 1) === 1);
  const [scope, setScope] = useState<ChannelScope>(() => initialScopeOf(apiKey));
  const [allReadOnly, setAllReadOnly] = useState(apiKey ? apiKey.allChannelsReadOnly : true);
  const [channelPermissions, setChannelPermissions] = useState<APIKey["channelPermissions"]>(apiKey?.channelPermissions ?? []);
  const [morningAccess, setMorningAccess] = useState(apiKey ? apiKey.morningAccess : true);
  const [channelAccess, setChannelAccess] = useState(apiKey?.channelAccess ?? false);
  const [workspaceRead, setWorkspaceRead] = useState(apiKey?.workspaceRead ?? false);
  const [admin, setAdmin] = useState(apiKey?.admin ?? false);
  const [externalURL, setExternalURL] = useState("");
  const [created, setCreated] = useState<APIKey | undefined>();
  const [confirmDiscard, setConfirmDiscard] = useState(false);

  const initialPreset: APIKeyPreset = isAllowDevice ? "device_link" : defaultPreset;
  const initialName = apiKey?.name ?? "";
  const initialEnabled = (apiKey?.status ?? 1) === 1;
  const initialScope = initialScopeOf(apiKey);
  const initialAllReadOnly = apiKey ? apiKey.allChannelsReadOnly : true;
  const initialPerms = apiKey?.channelPermissions ?? [];
  const initialMorningAccess = apiKey ? apiKey.morningAccess : true;
  const initialChannelAccess = apiKey?.channelAccess ?? false;
  const initialWorkspaceRead = apiKey?.workspaceRead ?? false;
  const initialAdmin = apiKey?.admin ?? false;

  const permsChanged =
    channelPermissions.length !== initialPerms.length
    || channelPermissions.some((grant) => {
      const match = initialPerms.find((p) => p.channelID === grant.channelID);
      return !match || Boolean(match.readOnly) !== Boolean(grant.readOnly);
    });

  const isDirty =
    !created
    && (
      preset !== initialPreset
      || name !== initialName
      || enabled !== initialEnabled
      || scope !== initialScope
      || allReadOnly !== initialAllReadOnly
      || permsChanged
      || morningAccess !== initialMorningAccess
      || channelAccess !== initialChannelAccess
      || workspaceRead !== initialWorkspaceRead
      || admin !== initialAdmin
      || externalURL.trim() !== ""
    );

  const handleOpenChange = (nextOpen: boolean) => {
    if (nextOpen) {
      onOpenChange(true);
      return;
    }
    if (!created && isDirty) {
      setConfirmDiscard(true);
      return;
    }
    setConfirmDiscard(false);
    onOpenChange(false);
  };

  const effectivePreset: APIKeyPreset = editing ? "custom" : isAllowDevice ? "device_link" : preset;

  const selectPreset = (next: APIKeyPreset) => {
    setPreset(next);
    if (next === "device_link") {
      setAdmin(false);
      setScope("all");
      setAllReadOnly(true);
      setMorningAccess(true);
      setChannelAccess(false);
      setWorkspaceRead(false);
    } else if (next === "channel_register") {
      setAdmin(false);
      setScope("none");
      setAllReadOnly(false);
      setChannelPermissions([]);
      setMorningAccess(false);
      setChannelAccess(true);
      setWorkspaceRead(false);
    }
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

  const save = useMutation({
    mutationFn: () => {
      const permissions = buildPermissions();
      const rawName = isAllowDevice ? "" : name.trim();
      const isDeviceLinkCreate = !editing && (isAllowDevice || effectivePreset === "device_link");
      const submittedName = rawName || (isDeviceLinkCreate ? formatMessage(copy.defaultDeviceLinkKeyName, { time: formatLocalKeyTimestamp() }) : "");
      if (editing) {
        return unwrap<APIKey>(
          client.PUT("/api/v1/apikeys/{apiKeyID}", {
            params: { path: { apiKeyID: apiKey.id! } },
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
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
      if (editing) {
        toast.success(copy.updated);
        onOpenChange(false);
      } else {
        setCreated(result);
        onCreated?.(result);
      }
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  if (created) {
    const sharing = settings.data?.lanSharing;
    const gwState = gatewayCheckState(sharing);
    const reachable = gatewayReachableAddresses(sharing);
    const displayAddress = externalURL.trim() || (gwState === "ready" ? reachable[0] ?? "" : "");
    const showPairingCard = isAllowDevice || effectivePreset === "device_link";
    const unavailableReason =
      gwState === "disabled"
        ? copy.addressUnavailableGatewayOff
        : gwState === "local_only"
          ? copy.addressUnavailableLocalOnly
          : gwState === "locked_local"
            ? copy.addressUnavailableLocked
            : copy.addressUnavailableExternal;

    return (
      <Dialog open={open} onOpenChange={(next) => !next && onOpenChange(false)}>
        <DialogContent>
          <DialogHeader
            title={isAllowDevice ? copy.allowDeviceTitle : copy.createdTitle}
            description={showPairingCard ? copy.createdPairHint : copy.createdHint}
          />
          <div className="grid gap-3">
            {showPairingCard && (
              displayAddress ? (
                <div className="grid gap-1">
                  <span className="text-xs font-medium text-muted-foreground">{copy.deviceAddress}</span>
                  <div className="flex items-center gap-2 rounded-control border bg-muted px-3 py-2">
                    <code className="min-w-0 flex-1 font-mono text-sm break-all">{displayAddress}</code>
                    <CopyButton value={displayAddress} label={copy.copyAddress} />
                  </div>
                </div>
              ) : (
                <div role="alert" className="grid gap-1 rounded-card border border-warning/35 bg-warning-soft/50 p-3 text-xs">
                  <span className="font-medium text-foreground">{copy.addressUnavailableTitle}</span>
                  <span className="text-muted-foreground">{unavailableReason}</span>
                </div>
              )
            )}
            <div className="grid gap-1">
              <span className="text-xs font-medium text-muted-foreground">{copy.key}</span>
              <div className="flex items-center gap-2 rounded-control border bg-muted px-3 py-2">
                <code className="min-w-0 flex-1 font-mono text-sm wrap-anywhere">{created.key}</code>
                <CopyButton value={created.key ?? ""} label={copy.copied} />
              </div>
            </div>
            {isAllowDevice && created.name && (
              <p className="text-xs text-muted-foreground">
                {formatMessage(copy.createdAutoNameHint, { name: created.name })}
              </p>
            )}
            <p className="text-xs text-muted-foreground">{copy.createdPasswordHint}</p>
            {showPairingCard && (
              <p className="text-xs text-muted-foreground">{copy.createdWaitingPeerHint}</p>
            )}
          </div>
          <DialogFooter>
            {isAllowDevice && (
              <Button variant="outline" asChild onClick={() => onOpenChange(false)}>
                <Link to="/admin/apikeys">{copy.viewInAPIKeys}</Link>
              </Button>
            )}
            <Button onClick={() => onOpenChange(false)}>{copy.done}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent wide>
        <DialogHeader
          title={editing ? copy.editTitle : isAllowDevice ? copy.allowDeviceTitle : copy.createTitle}
          description={isAllowDevice ? copy.allowDeviceDesc : undefined}
        />
        {confirmDiscard && (
          <div
            role="alert"
            data-discard-draft-confirm=""
            className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/35 bg-warning-soft/60 px-3 py-2 text-xs"
          >
            <span className="font-medium text-foreground">{copy.discardDraftPrompt}</span>
            <div className="flex items-center gap-2">
              <Button type="button" size="sm" variant="outline" onClick={() => setConfirmDiscard(false)}>
                {copy.discardDraftKeepEditing}
              </Button>
              <Button
                type="button"
                size="sm"
                variant="destructive"
                onClick={() => {
                  setConfirmDiscard(false);
                  onOpenChange(false);
                }}
              >
                {copy.discardDraftConfirm}
              </Button>
            </div>
          </div>
        )}
        <form
          onSubmit={(event) => {
            event.preventDefault();
            if (!hasEmptyCreatePermission && !save.isPending) {
              save.mutate();
            }
          }}
          className="grid gap-4"
        >
          {!editing && !isAllowDevice && (
            <div className="grid gap-1.5">
              <span className="text-sm font-medium text-foreground">{copy.presetLabel}</span>
              <div role="radiogroup" aria-label={copy.presetLabel} className="grid gap-2 @sm:grid-cols-3 sm:grid-cols-3">
                {(
                  [
                    ["device_link", copy.presetDeviceLink],
                    ["channel_register", copy.presetChannelRegister],
                    ["custom", copy.presetCustom],
                  ] as const
                ).map(([value, label]) => {
                  const active = preset === value;
                  return (
                    <button
                      key={value}
                      type="button"
                      role="radio"
                      aria-checked={active}
                      onClick={() => selectPreset(value)}
                      className={cn(
                        "rounded-card border px-3 py-2 text-left text-sm transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        active ? "border-primary bg-hover font-medium text-foreground" : "border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                      )}
                    >
                      {label}
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {!isAllowDevice && (
            <Field label={copy.name}>
              {(props) => (
                <Input
                  {...props}
                  value={name}
                  onChange={(event) => setName(event.target.value)}
                  placeholder={copy.namePlaceholder}
                />
              )}
            </Field>
          )}

          {editing && (
            <div className="grid gap-1.5">
              <label className="flex items-center justify-between text-sm">
                <span>{copy.active}</span>
                <Switch checked={enabled} onCheckedChange={setEnabled} aria-label={copy.status} />
              </label>
              {isCurrentSession && !enabled && (
                <p role="alert" className="text-xs text-destructive">
                  {copy.disableCurrentHint}
                </p>
              )}
            </div>
          )}

          {(isAllowDevice || (!editing && effectivePreset === "device_link")) && (
            <EmbeddedGatewayCheck externalURL={externalURL} onExternalURLChange={setExternalURL} />
          )}

          {!editing && effectivePreset === "channel_register" ? (
            <div className="grid gap-1 rounded-card border border-border-subtle bg-muted/40 p-3">
              <p className="text-sm font-medium text-foreground">{copy.channelRegisterOnlyTitle}</p>
              <p className="text-xs text-muted-foreground">{copy.channelRegisterOnlyHint}</p>
            </div>
          ) : (
            <div className="grid gap-4">
              {(!admin || isAllowDevice) && (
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
                />
              )}

              {!admin && (
                <label className="flex items-start gap-2.5 text-sm">
                  <Checkbox
                    checked={morningAccess}
                    onCheckedChange={(checked) => setMorningAccess(Boolean(checked))}
                    className="mt-0.5"
                  />
                  <span className="grid gap-0.5">
                    <span className="font-medium text-foreground">{copy.allowPeerShare}</span>
                    <span className="text-xs text-muted-foreground">{copy.allowPeerShareHint}</span>
                  </span>
                </label>
              )}

              {(editing || effectivePreset === "custom") && (
                <div className="grid gap-3 border-t border-border-subtle pt-3">
                  {!admin && (
                    <>
                      <label className="flex items-center gap-2.5 text-sm">
                        <Checkbox
                          checked={channelAccess}
                          onCheckedChange={(checked) => setChannelAccess(Boolean(checked))}
                        />
                        <span>{copy.allowChannel}</span>
                      </label>
                      <label className="flex items-start gap-2.5 text-sm">
                        <Checkbox
                          checked={workspaceRead}
                          onCheckedChange={(checked) => setWorkspaceRead(Boolean(checked))}
                          className="mt-0.5"
                        />
                        <span className="grid gap-0.5">
                          <span>{copy.allowWorkspaceRead}</span>
                          <span className="text-xs text-muted-foreground">{copy.workspaceReadHint}</span>
                        </span>
                      </label>
                    </>
                  )}
                  <label className="flex items-start gap-2.5 text-sm">
                    <Checkbox
                      checked={admin}
                      onCheckedChange={(checked) => setAdmin(Boolean(checked))}
                      className="mt-0.5"
                    />
                    <span className="grid gap-0.5">
                      <span className="font-medium text-foreground">{copy.adminGrant}</span>
                      <span className="text-xs text-muted-foreground">{copy.adminGrantHint}</span>
                    </span>
                  </label>
                </div>
              )}
            </div>
          )}

          {hasEmptyCreatePermission && (
            <p role="alert" className="text-xs text-destructive">
              {effectivePreset === "custom" ? copy.emptyCustomPermission : copy.emptyDeviceLinkPermission}
            </p>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => handleOpenChange(false)}>
              {copy.cancel}
            </Button>
            <Button type="submit" disabled={save.isPending || hasEmptyCreatePermission}>
              {editing ? copy.save : copy.create}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** ReplaceKeyDialog rotates an existing API key secret and re-authenticates the active session if needed. */
export function ReplaceKeyDialog({ apiKey, onClose }: { apiKey?: APIKey; onClose: () => void }) {
  const copy = useAPIKeyCopy();
  const queryClient = useQueryClient();
  const { user } = useSession();
  const [key, setKey] = useState("");
  const [rotated, setRotated] = useState<string>();
  const replace = useMutation({
    mutationFn: () =>
      unwrap<APIKey>(
        client.PUT("/api/v1/apikeys/{apiKeyID}/key", {
          params: { path: { apiKeyID: apiKey!.id! } },
          body: { key: key.trim() },
        }),
      ),
    onSuccess: async (result) => {
      setRotated(result.key);
      toast.success(copy.replaceSuccess);
      if (user?.apiKeyID === apiKey?.id) {
        try {
          const principal = await unwrap<Principal>(client.POST("/api/v1/login", { body: { key: result.key! } }));
          queryClient.setQueryData(meKey, principal);
        } catch (err) {
          toast.error(errorMessage(err));
          return;
        }
      }
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
      setKey("");
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  if (rotated) {
    return (
      <SecretDialog
        title={copy.replaced}
        description={copy.replacedHint}
        secret={rotated}
        onClose={() => {
          setRotated(undefined);
          onClose();
        }}
      />
    );
  }

  return (
    <Dialog open={!!apiKey} onOpenChange={(open) => !open && onClose()}>
      <DialogContent>
        <DialogHeader title={copy.replaceTitle} description={copy.replaceHint} />
        <form
          onSubmit={(event) => {
            event.preventDefault();
            replace.mutate();
          }}
          className="grid gap-4"
        >
          <Field label={copy.newKey} hint={copy.generateHint}>
            {(props) => (
              <Input
                {...props}
                className="font-mono"
                autoComplete="off"
                value={key}
                onChange={(event) => setKey(event.target.value)}
                autoFocus
              />
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              {copy.cancel}
            </Button>
            <Button type="submit" disabled={replace.isPending}>
              {copy.replace}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
