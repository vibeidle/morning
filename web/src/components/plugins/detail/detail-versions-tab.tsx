import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { sourceDisplayLabel } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import { NativeSelect } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import {
  formatRevisionLabel,
  sourceKindOf,
  usesDirectSourceUpdate,
  type PluginDetail,
} from "@/lib/plugin-helpers";
import { localizePluginTitle, pluginKeys, pluginVersionsQuery } from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

export type VersionSwitchRequest = {
  pluginName: string;
  pluginTitle?: string;
  fromVersion?: string;
  target: string;
  targetVersion?: string;
  targetChannel?: string;
  publishedAt?: string;
  changelog?: string;
  isUpgrade: boolean;
  defaultLock: boolean;
  canUnlockToChannel?: string;
  preserveSource?: boolean;
  sourceSpec?: string;
  currentPermissions?: readonly string[];
  approvalRequired?: boolean;
};

export function DetailVersionsTab({
  detail,
  onRequestSwitch,
  onRequestArchiveUpdate,
}: {
  detail: PluginDetail;
  onRequestSwitch: (req: VersionSwitchRequest) => void;
  onRequestArchiveUpdate?: () => void;
}) {
  const locale = useLocale();
  const queryClient = useQueryClient();
  const [checking, setChecking] = useState(false);

  const isDirectSourceByMeta = usesDirectSourceUpdate(detail);
  const versionsQuery = useQuery({
    ...pluginVersionsQuery(detail.name),
    enabled: !isDirectSourceByMeta,
  });

  const isDirectSourceFallback =
    usesDirectSourceUpdate(detail, versionsQuery.data) ||
    (versionsQuery.isError &&
      versionsQuery.error instanceof ApiError &&
      versionsQuery.error.status === 400 &&
      Boolean(detail.source?.spec));

  const handleCheck = async () => {
    if (checking) return;
    setChecking(true);
    try {
      const res = await unwrap<Schemas["http.PluginUpdatesResp"]>(
        client.POST("/api/v1/plugins/check-updates"),
      );
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: pluginKeys.all() }),
        queryClient.invalidateQueries({ queryKey: pluginKeys.detail(detail.name) }),
        !isDirectSourceFallback ? versionsQuery.refetch() : Promise.resolve(),
      ]);
      const item = res.items?.[detail.name];
      if (item?.state === "available") {
        toast.success(
          formatMessage(pt("VersionsCheckSingleAvailable"), {
            version: formatRevisionLabel(item.revision),
          }),
        );
      } else if (item?.state === "error") {
        toast.error(item.message || pt("VersionsCheckSingleError"));
      } else {
        toast.success(pt("VersionsCheckSingleUpToDate"));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setChecking(false);
    }
  };

  if (isDirectSourceFallback) {
    const isLocalSource = sourceKindOf(detail) === "local";
    const update = detail.update;
    const hasUpdate = update?.state === "available";
    const displayUpdateVersion = formatRevisionLabel(update?.revision);
    return (
      <div className="grid max-w-[880px] gap-6">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="flex min-w-[200px] flex-1 flex-wrap items-baseline gap-x-3 gap-y-1">
            <span className="text-xl font-semibold tabular text-foreground">{detail.version || "—"}</span>
            <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
              {isLocalSource ? sourceDisplayLabel(detail) : pt("TrackArchive")}
            </Badge>
            {update?.state === "current" && (
              <span className="text-sm text-muted-foreground">{pt("StatusUpToDate")}</span>
            )}
            {update?.state === "error" && (
              <span className="text-sm text-destructive">{update.message || pt("VersionsCheckSingleError")}</span>
            )}
            {hasUpdate && (
              <span className="text-sm text-warning">
                {formatMessage(
                  pt(update.approvalRequired ? "StatusUpdatePendingApproval" : "StatusUpdateAvailable"),
                  { version: displayUpdateVersion },
                )}
              </span>
            )}
          </div>

          {hasUpdate && onRequestArchiveUpdate && (
            <Button size="sm" onClick={onRequestArchiveUpdate}>
              {update?.approvalRequired
                ? pt("ReviewAndUpdate")
                : formatMessage(pt("UpdateTo"), { version: displayUpdateVersion })}
            </Button>
          )}
          <Button size="sm" variant="outline" disabled={checking} onClick={() => void handleCheck()}>
            {checking ? pt("CheckingUpdates") : pt("CheckUpdates")}
          </Button>
        </div>

        <div className="grid gap-3 rounded-card border border-border bg-card p-5 text-sm">
          <p className="text-muted-foreground">
            {pt(isLocalSource ? "VersionsLocalNote" : "VersionsArchiveNote")}
          </p>
          {detail.source?.spec && (
            <div className="grid grid-cols-[88px_minmax(0,1fr)] gap-2">
              <span className="text-muted-foreground">
                {pt(isLocalSource ? "VersionsLocalSourceLabel" : "VersionsArchiveSourceLabel")}
              </span>
              <span className="font-mono text-xs text-foreground wrap-anywhere">{detail.source.spec}</span>
            </div>
          )}
          {detail.source?.integrity && (
            <div className="grid grid-cols-[88px_minmax(0,1fr)] gap-2">
              <span className="text-muted-foreground">{pt("VersionsArchiveIntegrityLabel")}</span>
              <span className="font-mono text-xs text-foreground wrap-anywhere">{detail.source.integrity}</span>
            </div>
          )}
        </div>
      </div>
    );
  }

  if (versionsQuery.isPending) {
    return (
      <div className="grid max-w-[880px] gap-4">
        <Skeleton className="h-10 w-1/2" />
        <Skeleton className="h-44 rounded-card" />
      </div>
    );
  }

  if (versionsQuery.isError) {
    return (
      <div className="max-w-[880px]">
        <LoadError resource="plugins" error={versionsQuery.error} onRetry={() => void versionsQuery.refetch()} />
      </div>
    );
  }

  const data = versionsQuery.data;
  const versions = data?.versions ?? [];
  const isGitHubSource = data?.sourceKind === "github" || sourceKindOf(detail) === "github";
  const currentVersion = data?.currentVersion || detail.version || "";
  const currentIdx = isGitHubSource
    ? versions.findIndex((v) => Boolean(v.current))
    : versions.findIndex((v) => v.current || v.version === currentVersion);
  const currentEntry = currentIdx >= 0 ? versions[currentIdx] : undefined;
  const pinTargetVersion = isGitHubSource
    ? (currentEntry?.version || data?.currentRevision || currentVersion)
    : currentVersion;
  const displayPluginTitle = localizePluginTitle(detail.title || detail.name, detail.titles, locale);

  const channels = (() => {
    const keys = Object.keys(data?.channels ?? {});
    if (data?.tracking && !keys.includes(data.tracking)) {
      keys.unshift(data.tracking);
    }
    return keys;
  })();
  const canFollow = channels.length > 0 || Boolean(data?.tracking);
  const followValue = data?.pinned ? "pinned" : (data?.tracking || "latest");

  const nextTrackedVersion =
    !data?.pinned && data?.tracking
      ? versions.find((v, idx) => !v.current && (idx < currentIdx || currentIdx < 0) && v.channels?.includes(data.tracking!))
      : undefined;

  const handleTrackChange = (nextValue: string) => {
    if (nextValue === "pinned") {
      if (!pinTargetVersion) return;
      onRequestSwitch({
        pluginName: detail.name,
        pluginTitle: displayPluginTitle,
        fromVersion: currentVersion,
        target: pinTargetVersion,
        targetVersion: pinTargetVersion,
        isUpgrade: true,
        defaultLock: true,
      });
      return;
    }

    const channelTargetVer = data?.channels?.[nextValue] || currentVersion;
    const targetEntry = versions.find((v) => v.version === channelTargetVer);
    onRequestSwitch({
      pluginName: detail.name,
      pluginTitle: displayPluginTitle,
      fromVersion: currentVersion,
      target: nextValue,
      targetVersion: channelTargetVer,
      targetChannel: nextValue,
      publishedAt: targetEntry?.publishedAt,
      changelog: targetEntry?.changelog,
      isUpgrade: true,
      defaultLock: false,
      canUnlockToChannel: nextValue,
    });
  };

  return (
    <div className="grid max-w-[880px] gap-6">
      <div className="flex flex-wrap items-center gap-2.5">
        <div className="flex min-w-[200px] flex-1 flex-wrap items-baseline gap-x-3 gap-y-1">
          <span className="text-xl font-semibold tabular text-foreground">{currentVersion}</span>
          {!nextTrackedVersion && !data?.pinned && !data?.probeError && (
            <span className="text-sm text-muted-foreground">{pt("StatusUpToDate")}</span>
          )}
        </div>

        {canFollow && (
          <NativeSelect
            aria-label={pt("TrackSelectLabel")}
            value={followValue}
            onChange={(e) => handleTrackChange(e.target.value)}
            className="h-8 w-auto min-w-[140px] text-xs"
          >
            {channels.map((ch) => (
              <option key={ch} value={ch}>
                {formatMessage(pt("TrackFollow"), { channel: ch })}
              </option>
            ))}
            {pinTargetVersion && (
              <option value="pinned">
                {formatMessage(pt("TrackPinVersion"), { version: pinTargetVersion })}
              </option>
            )}
          </NativeSelect>
        )}

        {nextTrackedVersion ? (
          <Button
            size="sm"
            onClick={() =>
              onRequestSwitch({
                pluginName: detail.name,
                pluginTitle: displayPluginTitle,
                fromVersion: currentVersion,
                target: data?.tracking || nextTrackedVersion.version,
                targetVersion: nextTrackedVersion.version,
                targetChannel: data?.tracking,
                publishedAt: nextTrackedVersion.publishedAt,
                changelog: nextTrackedVersion.changelog,
                isUpgrade: true,
                defaultLock: false,
                canUnlockToChannel: data?.tracking,
              })
            }
          >
            {formatMessage(pt("UpdateTo"), { version: nextTrackedVersion.version })}
          </Button>
        ) : (
          <Button size="sm" variant="outline" disabled={checking} onClick={() => void handleCheck()}>
            {checking ? pt("CheckingUpdates") : pt("CheckUpdates")}
          </Button>
        )}
      </div>

      {data?.probeError && (
        <div
          role="alert"
          className="flex items-start gap-2.5 rounded-card bg-warning-soft px-3.5 py-2.5 text-sm text-warning"
        >
          <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
          <div className="min-w-0 flex-1">
            <div className="font-medium">{pt("VersionsProbeFailedTitle")}</div>
            <div className="text-xs wrap-anywhere">{data.probeError}</div>
          </div>
        </div>
      )}

      {versions.length === 0 ? (
        !data?.probeError && (
          <div className="rounded-card border border-border bg-card px-5 py-4 text-sm text-muted-foreground">
            {pt("VersionsEmpty")}
          </div>
        )
      ) : (
        <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
          {versions.map((v, idx) => {
            const isCurrent = isGitHubSource
              ? Boolean(v.current)
              : Boolean(v.current || v.version === currentVersion);
            const isNewer = currentIdx >= 0 ? idx < currentIdx : false;
            const notes = (v.changelog ?? "")
              .split("\n")
              .map((l) => l.replace(/^[-*]\s*/, "").trim())
              .filter(Boolean);
            const firstChannel = v.channels?.[0];

            return (
              <div key={v.version} className="flex flex-wrap items-start gap-5 px-5 py-3.5">
                <div className="grid w-[120px] shrink-0 justify-items-start gap-0.5">
                  <span className="font-mono text-sm font-semibold text-foreground">{v.version}</span>
                  {v.publishedAt && (
                    <span className="text-xs tabular text-muted-foreground">{v.publishedAt.slice(0, 10)}</span>
                  )}
                </div>

                <div className="grid min-w-[200px] flex-1 gap-1.5">
                  {(isCurrent || Boolean(v.channels?.length) || Boolean(v.engines?.morning)) && (
                    <div className="flex flex-wrap gap-1.5">
                      {isCurrent && (
                        <Badge tone="success" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {pt("VersionsCurrentChip")}
                        </Badge>
                      )}
                      {v.channels?.map((ch) => (
                        <Badge key={ch} tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          {ch}
                        </Badge>
                      ))}
                      {v.engines?.morning && (
                        <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                          morning {v.engines.morning}
                        </Badge>
                      )}
                    </div>
                  )}
                  {notes.map((line, i) => (
                    <p key={i} className="text-sm text-foreground">{line}</p>
                  ))}
                </div>

                {!isCurrent && (
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() =>
                      onRequestSwitch({
                        pluginName: detail.name,
                        pluginTitle: displayPluginTitle,
                        fromVersion: currentVersion,
                        target: v.version,
                        targetVersion: v.version,
                        targetChannel: firstChannel,
                        publishedAt: v.publishedAt,
                        changelog: v.changelog,
                        isUpgrade: isNewer,
                        defaultLock: !isNewer || !firstChannel || firstChannel !== data?.tracking,
                        canUnlockToChannel: firstChannel,
                      })
                    }
                  >
                    {isNewer ? pt("Update") : pt("Rollback")}
                  </Button>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
