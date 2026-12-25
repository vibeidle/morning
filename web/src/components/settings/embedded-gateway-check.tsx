import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle2, Lock } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Badge, ErrorState, LoadError, Skeleton } from "@/components/ui/display";
import { Field, Input } from "@/components/ui/form";
import { adminKeys, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { gatewayCheckState, gatewayReachableAddresses } from "@/lib/remotes";
import { adminSystemChinese, adminSystemEnglish } from "@/locales/admin-system";
import { useLocale } from "@/locales/runtime";

/** EmbeddedGatewayCheck inspects local gateway reachability inside key creation flows and provides one-click LAN enablement. */
export function EmbeddedGatewayCheck({
  externalURL,
  onExternalURLChange,
}: {
  externalURL: string;
  onExternalURLChange: (value: string) => void;
}) {
  const copy = useLocale() === "zh-Hans" ? adminSystemChinese : adminSystemEnglish;
  const queryClient = useQueryClient();
  const settings = useQuery(adminSettingsQuery());
  const sharing = settings.data?.lanSharing;
  const state = gatewayCheckState(sharing);
  const addresses = gatewayReachableAddresses(sharing);

  const enableLAN = useMutation({
    mutationFn: (body: Schemas["http.UpdateLANSharingReq"]) =>
      unwrap<Schemas["http.LANSharingResp"]>(client.PUT("/api/v1/lan-sharing", { body })),
    onSuccess: (data) => {
      queryClient.setQueryData(adminKeys.lanSharing(), data);
      void queryClient.invalidateQueries({ queryKey: adminKeys.settings() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.lanSharing() });
      toast.success(copy.listenScopeLANSaved);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  if (settings.isPending) {
    return <Skeleton className="h-14 w-full" />;
  }
  if (settings.isError) {
    return <LoadError resource="settings" error={settings.error} onRetry={() => void settings.refetch()} />;
  }
  if (!sharing) return null;

  if (state === "disabled") {
    return (
      <div className="grid gap-2.5 rounded-card border border-warning/30 bg-warning-soft/50 p-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
            <div className="min-w-0">
              <p className="text-sm font-medium text-foreground">{copy.gatewayOffTitle}</p>
              <p className="text-xs text-muted-foreground">{copy.gatewayOffHint}</p>
            </div>
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={enableLAN.isPending}
            onClick={() => enableLAN.mutate({ httpEnabled: true, enabled: true })}
          >
            {copy.enableGatewayAndLAN}
          </Button>
        </div>
        {enableLAN.error && <ErrorState error={enableLAN.error} />}
      </div>
    );
  }

  if (state === "local_only") {
    return (
      <div className="grid gap-2.5 rounded-card border border-warning/30 bg-warning-soft/50 p-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
            <div className="min-w-0">
              <p className="text-sm font-medium text-foreground">{copy.gatewayLocalOnlyTitle}</p>
              <p className="text-xs text-muted-foreground">{copy.gatewayLocalOnlyHint}</p>
            </div>
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={enableLAN.isPending}
            onClick={() => enableLAN.mutate({ enabled: true })}
          >
            {copy.enableLANOnly}
          </Button>
        </div>
        {enableLAN.error && <ErrorState error={enableLAN.error} />}
      </div>
    );
  }

  if (state === "locked_local") {
    return (
      <div className="flex items-start gap-2 rounded-card border border-border bg-muted/60 p-3">
        <Lock aria-hidden className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
        <div className="min-w-0">
          <p className="text-sm font-medium text-foreground">{copy.gatewayLockedTitle}</p>
          <p className="text-xs text-muted-foreground">{copy.gatewayLockedHint}</p>
        </div>
      </div>
    );
  }

  if (state === "missing_external_url") {
    return (
      <div className="grid gap-2 rounded-card border border-warning/30 bg-warning-soft/40 p-3">
        <p className="text-sm font-medium text-foreground">{copy.gatewayExternalURLTitle}</p>
        <Field label={copy.gatewayExternalURLLabel} hint={copy.gatewayExternalURLHint}>
          {(props) => (
            <Input
              {...props}
              type="url"
              placeholder={copy.gatewayExternalURLPlaceholder}
              value={externalURL}
              onChange={(event) => onExternalURLChange(event.target.value)}
            />
          )}
        </Field>
      </div>
    );
  }

  return (
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-border-subtle bg-muted/40 px-3 py-2">
      <Badge tone="success" className="gap-1">
        <CheckCircle2 aria-hidden className="size-3" />
        {copy.gatewayReadyBadge}
      </Badge>
      <code className="font-mono text-xs text-foreground break-all">{addresses[0]}</code>
    </div>
  );
}
