import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { LoadError } from "@/components/ui/display";
import { Field, Input } from "@/components/ui/form";
import { adminKeys } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey, type Channel, type Principal } from "@/lib/api";
import { meKey, useSession } from "@/lib/auth";
import { channelLabel } from "@/lib/channels";
import { isAgentSessionChannelType } from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { adminAPIKeysChinese, adminAPIKeysEnglish } from "@/locales/admin-apikeys";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export type ChannelScope = "none" | "selected" | "all";
export type APIKeyPreset = "device_link" | "channel_register" | "custom";

export function useAPIKeyCopy() {
  return useLocale() === "zh-Hans" ? adminAPIKeysChinese : adminAPIKeysEnglish;
}

export function summarizeKeyGrants(
  key: APIKey,
  copy: typeof adminAPIKeysEnglish,
  resolveChannelName: (id: string) => string,
): string {
  if (key.admin) return copy.administrator;
  const parts: string[] = [];
  if (key.allChannels) {
    parts.push(key.allChannelsReadOnly ? copy.allReadOnlySummary : copy.allReadWriteSummary);
  } else {
    const perms = key.channelPermissions ?? [];
    if (perms.length === 1) {
      const single = perms[0];
      const name = resolveChannelName(single.channelID);
      parts.push(`「${name}」${single.readOnly ? copy.readOnly : copy.readWrite}`);
    } else if (perms.length > 1) {
      const readOnlyCount = perms.filter((grant) => grant.readOnly).length;
      const readWriteCount = perms.length - readOnlyCount;
      if (readWriteCount > 0) parts.push(formatMessage(copy.selectedReadWrite, { count: readWriteCount }));
      if (readOnlyCount > 0) parts.push(formatMessage(copy.selectedReadOnly, { count: readOnlyCount }));
    }
  }
  if (key.morningAccess) parts.push(copy.canShareBackSummary);
  if (key.channelAccess) {
    if (parts.length === 0 && !key.workspaceRead) return copy.channelRegisterSummary;
    parts.push(copy.channelGrant);
  }
  if (key.workspaceRead) parts.push(copy.workspaceReadGrant);
  return parts.join("；") || copy.noAccess;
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

/** SecretDialog displays a rotated or stored raw API key with copy action. */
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
          <div className="max-h-64 divide-y divide-border-subtle overflow-y-auto rounded-card border border-border-subtle bg-card">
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
                  <div key={channel.id} className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5">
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
      if (apiKey?.id) {
        void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeyDetail(apiKey.id) });
      }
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
