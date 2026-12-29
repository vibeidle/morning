import { useQuery } from "@tanstack/react-query";
import {
  AlertTriangle,
  ChevronRight,
  Info,
  PauseCircle,
  SlidersHorizontal,
  Terminal,
} from "lucide-react";
import { useEffect, useState } from "react";
import { localizeScanFindingMessage, permissionMeta, sourceDisplayLabel } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, Skeleton } from "@/components/ui/display";
import { Checkbox, Field, Input } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import {
  formatDirectUpdateVersion,
  isWarningScanFinding,
  PERMISSION_ORDER,
  sourceKindOf,
  type PluginDetail,
  type PluginJob,
  type PluginPackage,
} from "@/lib/plugin-helpers";
import { localizePluginText, localizePluginTitle, pluginInUseQuery } from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

const PACKAGE_NAME_RE = /^[a-z][a-z0-9_-]{0,63}$/;

function FactList({ facts }: { facts: string[] }) {
  if (facts.length === 0) return null;
  return (
    <ul className="divide-y divide-border-subtle rounded-card border bg-card">
      {facts.map((fact, idx) => (
        <li key={idx} className="flex items-start gap-2.5 px-3.5 py-2 text-sm text-foreground">
          <span className="mt-2 size-1.5 shrink-0 rounded-full bg-faint" aria-hidden="true" />
          <span className="wrap-anywhere">{fact}</span>
        </li>
      ))}
    </ul>
  );
}

/** Uninstall confirmation dialog accurately distinguishing managed local .git, dev mount, dirMissing, and standard plugins. */
export function PluginUninstallDialog({
  pkg,
  runningJobsCount = 0,
  managedServicesCount = 0,
  onClose,
  onConfirm,
  onSwitchToDisable,
}: {
  pkg: Pick<PluginPackage, "name" | "origin" | "devDirectory" | "hasGit" | "dirMissing" | "enabled" | "tables" | "templateBindings"> | null;
  runningJobsCount?: number;
  managedServicesCount?: number;
  onClose: () => void;
  onConfirm: (deleteData: boolean) => Promise<void>;
  onSwitchToDisable?: () => void;
}) {
  const [deleteData, setDeleteData] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (pkg) {
      setDeleteData(false);
      setError("");
      setBusy(false);
    }
  }, [pkg]);

  const inUseQuery = useQuery({
    ...pluginInUseQuery(pkg?.name ?? ""),
    enabled: Boolean(pkg?.name),
  });

  if (!pkg) return null;

  const isDev = pkg.origin === "dev";
  const isLocal = pkg.origin === "local";
  const isDirMissing = Boolean(pkg.dirMissing);
  const isLocalGit = isLocal && Boolean(pkg.hasGit) && !isDirMissing;

  const lead = isDirMissing
    ? pt("UninstallDirMissingLead")
    : isDev
      ? formatMessage(pt("UninstallDevLead"), { dir: pkg.devDirectory || "" })
      : isLocal
        ? pt("UninstallLocalLead")
        : "";

  const inUse = inUseQuery.data;
  const facts: string[] = [];
  if (runningJobsCount > 0) {
    facts.push(formatMessage(pt("UninstallFactJobs"), { count: runningJobsCount }));
  }
  if (managedServicesCount > 0) {
    facts.push(formatMessage(pt("UninstallFactServices"), { count: managedServicesCount }));
  }
  if (inUse?.referencingRules) {
    facts.push(formatMessage(pt("UninstallFactRefRules"), { count: inUse.referencingRules }));
  }
  if (inUse?.referencingChats) {
    facts.push(formatMessage(pt("UninstallFactRefChats"), { count: inUse.referencingChats }));
  }
  if (inUse?.activeBots) {
    facts.push(formatMessage(pt("UninstallFactBots"), { count: inUse.activeBots }));
  }
  if (inUse?.activeAutomations) {
    facts.push(formatMessage(pt("UninstallFactAutomations"), { count: inUse.activeAutomations }));
  }
  if (inUse?.pinnedPages) {
    facts.push(formatMessage(pt("UninstallFactPinned"), { count: inUse.pinnedPages }));
  }
  if (inUse?.acceptedMounts) {
    facts.push(formatMessage(pt("UninstallFactMounts"), { count: inUse.acceptedMounts }));
  }

  const tableCount = inUse?.ownTables ?? pkg.templateBindings?.length ?? pkg.tables?.length ?? 0;

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader
          title={formatMessage(pt("UninstallTitle"), { name: pkg.name })}
          description={lead || undefined}
        />

        {isLocalGit && (
          <div role="alert" className="flex items-start gap-2.5 rounded-card bg-warning-soft px-3.5 py-2.5 text-sm text-warning">
            <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
            <span className="font-medium wrap-anywhere">
              {pkg.enabled ? pt("UninstallGitAlertEnabled") : pt("UninstallGitAlertDisabled")}
            </span>
          </div>
        )}

        <FactList facts={facts} />

        <div className="grid gap-2">
          <span className="text-xs font-medium text-foreground">{pt("UninstallDeleteAlso")}</span>
          <label className="flex cursor-pointer items-start gap-2.5 text-sm">
            <Checkbox
              checked={deleteData}
              onCheckedChange={(checked) => setDeleteData(checked === true)}
              className="mt-0.5"
            />
            <span className="min-w-0 flex-1 wrap-anywhere">
              {pt("UninstallDeleteTablesLabel")}{" "}
              <span className="text-xs text-muted-foreground">
                {tableCount > 0
                  ? formatMessage(pt("UninstallDeleteTablesHint"), { name: pkg.name, count: tableCount })
                  : formatMessage(pt("UninstallDeleteDataHint"), { name: pkg.name })}
              </span>
            </span>
          </label>
        </div>

        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}

        <DialogFooter className="sm:items-center">
          {isLocalGit && pkg.enabled && onSwitchToDisable && (
            <Button
              variant="outline"
              disabled={busy}
              className="sm:mr-auto"
              onClick={() => {
                onClose();
                onSwitchToDisable();
              }}
            >
              {pt("SwitchToDisable")}
            </Button>
          )}
          <Button variant="outline" disabled={busy} onClick={onClose}>
            {shared.cancel}
          </Button>
          <Button
            variant="destructive"
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm(deleteData);
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Uninstall")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** First-time approval dialog for newly discovered local or unapproved plugins. */
export function PluginApproveDialog({
  pkg,
  onClose,
  onConfirm,
  onViewDetail,
}: {
  pkg: Pick<PluginPackage, "name" | "title" | "titles" | "description" | "descriptions" | "origin" | "builtin" | "source" | "permissions" | "digest"> | null;
  onClose: () => void;
  onConfirm: () => Promise<void>;
  onViewDetail?: () => void;
}) {
  const locale = useLocale();
  const [agreeExec, setAgreeExec] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (pkg) {
      setAgreeExec(false);
      setBusy(false);
      setError("");
    }
  }, [pkg]);

  if (!pkg) return null;

  const perms = PERMISSION_ORDER.filter((k) => pkg.permissions?.includes(k));
  const extraPerms = (pkg.permissions ?? []).filter((k) => !(PERMISSION_ORDER as readonly string[]).includes(k));
  const allPerms = [...perms, ...extraPerms];
  const hasExec = allPerms.includes("exec");
  const title = localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale);
  const description = localizePluginText(pkg.description, pkg.descriptions, locale);

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader
          title={
            <span className="flex flex-wrap items-center gap-2">
              <span>{formatMessage(pt("ApproveTitle"), { name: title })}</span>
              <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
                {sourceDisplayLabel(pkg)}
              </Badge>
            </span>
          }
          description={description || undefined}
        />

        {allPerms.length > 0 && (
          <section className="grid gap-1.5">
            <h3 className="text-xs font-semibold text-foreground">{pt("ReviewPermissionsTitle")}</h3>
            <div className="divide-y divide-border-subtle rounded-card border bg-card">
              {allPerms.map((key) => {
                const meta = permissionMeta(key);
                return (
                  <div key={key} className="flex items-start gap-2.5 px-3.5 py-2.5">
                    <meta.Icon
                      className={`mt-0.5 size-4 shrink-0 ${meta.elevated ? "text-warning" : "text-muted-foreground"}`}
                      aria-hidden
                    />
                    <div className="min-w-0 flex-1">
                      <div className="text-sm font-medium text-foreground">{meta.label}</div>
                      {meta.desc && <div className="text-xs text-muted-foreground">{meta.desc}</div>}
                    </div>
                  </div>
                );
              })}
            </div>
          </section>
        )}

        {hasExec && (
          <label className="flex cursor-pointer items-start gap-2.5 text-sm font-medium">
            <Checkbox
              checked={agreeExec}
              onCheckedChange={(checked) => setAgreeExec(checked === true)}
              className="mt-0.5"
            />
            <span>{pt("ReviewAgreeExec")}</span>
          </label>
        )}

        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}

        <DialogFooter className="sm:items-center">
          {onViewDetail && (
            <Button variant="ghost" disabled={busy} className="sm:mr-auto" onClick={() => { onClose(); onViewDetail(); }}>
              {pt("ViewDetails")}
            </Button>
          )}
          <Button variant="outline" disabled={busy} onClick={onClose}>
            {shared.cancel}
          </Button>
          <Button
            loading={busy}
            disabled={hasExec && !agreeExec}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("ApproveConfirm")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Impact confirmation when disabling an enabled plugin that has active bots, rules, jobs, or references. */
export function PluginDisableDialog({
  pkg,
  runningJobsCount = 0,
  activeServicesCount = 0,
  failedServicesCount = 0,
  onClose,
  onConfirm,
}: {
  pkg: Pick<PluginPackage, "name" | "inUse"> | null;
  runningJobsCount?: number;
  activeServicesCount?: number;
  failedServicesCount?: number;
  onClose: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (pkg) {
      setBusy(false);
      setError("");
    }
  }, [pkg]);

  if (!pkg) return null;

  const inUse = pkg.inUse;
  const facts: string[] = [];
  if (runningJobsCount > 0) {
    facts.push(formatMessage(pt("DisableFactJobs"), { count: runningJobsCount }));
  }
  if (activeServicesCount > 0) {
    facts.push(formatMessage(pt("DisableFactServices"), { count: activeServicesCount }));
  }
  if (failedServicesCount > 0) {
    facts.push(formatMessage(pt("DisableFactFailedServices"), { count: failedServicesCount }));
  }
  const ownParts: string[] = [];
  if (inUse?.activeBots) ownParts.push(formatMessage(pt("ContentsBots"), { count: inUse.activeBots }));
  if (inUse?.activeAutomations) ownParts.push(formatMessage(pt("ContentsRules"), { count: inUse.activeAutomations }));
  if (ownParts.length > 0) {
    facts.push(formatMessage(pt("DisableFactBotsRules"), { summary: ownParts.join(" / ") }));
  }
  if (inUse?.referencingRules) {
    facts.push(formatMessage(pt("DisableFactRefRules"), { count: inUse.referencingRules }));
  }
  if (inUse?.referencingChats) {
    facts.push(formatMessage(pt("DisableFactRefChats"), { count: inUse.referencingChats }));
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader title={formatMessage(pt("DisableTitle"), { name: pkg.name })} />
        <FactList facts={facts} />
        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Disable")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Impact confirmation before disabling a plugin Bot group referenced by user rules or chats. */
export function PluginDisableBotDialog({
  group,
  onClose,
  onConfirm,
}: {
  group: {
    bot: { name: string };
    referencingUserRuleCount: number;
    referencingChatCount: number;
  } | null;
  onClose: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (group) {
      setBusy(false);
      setError("");
    }
  }, [group]);

  if (!group) return null;

  const facts: string[] = [];
  if (group.referencingUserRuleCount > 0) {
    facts.push(formatMessage(pt("DisableBotRefRules"), { count: group.referencingUserRuleCount }));
  }
  if (group.referencingChatCount > 0) {
    facts.push(formatMessage(pt("DisableBotRefChats"), { count: group.referencingChatCount }));
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader title={formatMessage(pt("DisableBotTitle"), { name: group.bot.name })} />
        <FactList facts={facts} />
        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Disable")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Fork plugin to local copy dialog. */
export function PluginForkDialog({
  pluginName,
  onClose,
  onFork,
}: {
  pluginName: string | null;
  onClose: () => void;
  onFork: (newName: string) => Promise<void>;
}) {
  const [newName, setNewName] = useState("");
  const [nameInvalid, setNameInvalid] = useState(false);
  const [serverError, setServerError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (pluginName) {
      const cleaned = pluginName.toLowerCase().replace(/[^a-z0-9_-]/g, "-").replace(/^[^a-z]+/, "");
      const base = (cleaned || "plugin").slice(0, 59).replace(/[-_]+$/, "") || "plugin";
      setNewName(`${base}-fork`);
      setNameInvalid(false);
      setServerError("");
      setBusy(false);
    }
  }, [pluginName]);

  if (!pluginName) return null;

  const handleSubmit = async () => {
    const trimmed = newName.trim();
    if (!PACKAGE_NAME_RE.test(trimmed)) {
      setNameInvalid(true);
      setServerError("");
      return;
    }
    setBusy(true);
    setNameInvalid(false);
    setServerError("");
    try {
      await onFork(trimmed);
      onClose();
    } catch (err) {
      setServerError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const fieldError = nameInvalid ? pt("ForkNameInvalid") : serverError;

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader
          title={formatMessage(pt("ForkTitle"), { name: pluginName })}
          description={pt("ForkLead")}
        />
        <Field label={pt("ForkNewName")} error={fieldError || undefined}>
          {(props) => (
            <Input
              {...props}
              value={newName}
              disabled={busy}
              spellCheck={false}
              autoCapitalize="none"
              autoCorrect="off"
              className="font-mono text-sm"
              onChange={(e) => {
                setNewName(e.target.value);
                if (nameInvalid) setNameInvalid(false);
                if (serverError) setServerError("");
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.nativeEvent.isComposing) {
                  e.preventDefault();
                  void handleSubmit();
                }
              }}
            />
          )}
        </Field>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button loading={busy} onClick={() => void handleSubmit()}>{pt("ForkConfirm")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Version switch (update / rollback) preview & confirmation dialog backed by POST /switch-version dryRun. */
type PluginSwitchDialogRequest = {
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

export function PluginSwitchVersionDialog({
  request,
  onClose,
  onSwitched,
}: {
  request: PluginSwitchDialogRequest | null;
  onClose: () => void;
  onSwitched: (res: Schemas["http.PluginSwitchVersionResp"]) => void;
}) {
  if (!request) return null;
  const dialogKey = `${request.pluginName}:${request.target}:${request.sourceSpec ?? ""}:${String(request.defaultLock)}:${String(Boolean(request.approvalRequired))}`;
  return (
    <PluginSwitchVersionDialogBody
      key={dialogKey}
      request={request}
      onClose={onClose}
      onSwitched={onSwitched}
    />
  );
}

function PluginSwitchVersionDialogBody({
  request,
  onClose,
  onSwitched,
}: {
  request: PluginSwitchDialogRequest;
  onClose: () => void;
  onSwitched: (res: Schemas["http.PluginSwitchVersionResp"]) => void;
}) {
  const [lock, setLock] = useState(request.defaultLock);
  const [agree, setAgree] = useState(false);
  const [busy, setBusy] = useState(false);
  const [submitError, setSubmitError] = useState("");

  const pinTarget = request.targetVersion || request.target || "";
  const channelTarget = request.canUnlockToChannel || request.targetChannel;
  const usePreserveSource = Boolean(request.preserveSource && !lock && request.sourceSpec);
  const effectiveTarget = lock
    ? pinTarget
    : usePreserveSource
      ? request.sourceSpec ?? ""
      : channelTarget || request.target;

  const previewQuery = useQuery({
    queryKey: [
      "plugin-switch-preview",
      request.pluginName,
      usePreserveSource ? "preserve" : "switch",
      effectiveTarget,
    ],
    enabled: Boolean(request.pluginName && effectiveTarget),
    retry: false,
    staleTime: 0,
    queryFn: async (): Promise<Schemas["http.PluginSwitchVersionResp"]> => {
      if (usePreserveSource && request.sourceSpec) {
        const validated = await unwrap<Schemas["http.PluginPreviewResp"]>(
          client.POST("/api/v1/plugins/validate", {
            body: { source: request.sourceSpec, pluginName: request.pluginName },
          }),
        );
        const oldPerms = new Set(request.currentPermissions ?? []);
        const addedPermissions = (validated.permissions ?? []).filter((p) => !oldPerms.has(p));
        const hasExecPerm = Boolean(validated.permissions?.includes("exec") || validated.execWarning);
        return {
          name: request.pluginName,
          dryRun: true,
          switched: false,
          fromVersion: request.fromVersion,
          toVersion: validated.version || request.targetVersion || "",
          target: request.sourceSpec,
          sourceSpec: validated.source?.spec || request.sourceSpec,
          revision: validated.source?.revision || request.targetVersion || "",
          digest: validated.digest || "",
          approvalRequired: Boolean(request.approvalRequired || addedPermissions.length > 0 || hasExecPerm),
          addedPermissions,
          preview: validated,
        };
      }
      return unwrap<Schemas["http.PluginSwitchVersionResp"]>(
        client.POST("/api/v1/plugins/{name}/switch-version", {
          params: { path: { name: request.pluginName } },
          body: { target: effectiveTarget, dryRun: true },
        }),
      );
    },
  });

  const preview = previewQuery.data;
  const displayName = request.pluginTitle && request.pluginTitle.length <= 20 ? request.pluginTitle : request.pluginName;
  const toVersion = preview?.toVersion || request.targetVersion || request.target;
  const fromVersion = preview?.fromVersion || request.fromVersion || "";
  const isTrackingOnlySwitch = Boolean(!usePreserveSource && fromVersion && toVersion && fromVersion === toVersion);
  const isPinningTracking = Boolean(isTrackingOnlySwitch && (lock || !request.targetChannel));
  const verb = isTrackingOnlySwitch
    ? (isPinningTracking ? pt("SwitchVersionPinAction") : pt("SwitchVersionFollowAction"))
    : (request.isUpgrade ? pt("Update") : pt("Rollback"));
  const title = isTrackingOnlySwitch
    ? formatMessage(isPinningTracking ? pt("SwitchVersionPinTitle") : pt("SwitchVersionFollowTitle"), { name: displayName })
    : request.isUpgrade
      ? formatMessage(pt("SwitchVersionUpdateTitle"), { name: displayName })
      : formatMessage(pt("SwitchVersionRollbackTitle"), { name: displayName });

  const removedBots = preview?.removedBots ?? [];
  const removedAutos = preview?.removedAutomations ?? [];
  const unknownKeys = preview?.unknownConfigKeys ?? [];
  const addedPerms = preview?.addedPermissions ?? [];
  const findings = [...(preview?.preview?.findings ?? [])].sort(
    (a, b) => Number(isWarningScanFinding(b)) - Number(isWarningScanFinding(a)),
  );
  const hasExec = Boolean(preview?.preview?.permissions?.includes("exec") || preview?.preview?.execWarning);
  const isSourceArchiveFallback = preview?.preview?.source?.resolvedFrom === "source_archive_fallback";
  const needsApproval = Boolean(
    request.approvalRequired || preview?.approvalRequired || addedPerms.length > 0 || (hasExec && request.isUpgrade && !isTrackingOnlySwitch),
  );
  const shouldSendApprovedDigest = Boolean(preview?.digest && (needsApproval || isSourceArchiveFallback));

  const impactRows: { icon: "pause" | "sliders"; warn: boolean; text: string; sub: string }[] = [];
  if (removedBots.length > 0) {
    impactRows.push({
      icon: "pause",
      warn: true,
      text: formatMessage(pt("SwitchVersionSuspendedBots"), { count: removedBots.length }),
      sub: removedBots.join("、"),
    });
  }
  if (removedAutos.length > 0) {
    impactRows.push({
      icon: "pause",
      warn: true,
      text: formatMessage(pt("SwitchVersionSuspendedRules"), { count: removedAutos.length }),
      sub: removedAutos.join("、"),
    });
  }
  if (unknownKeys.length > 0) {
    impactRows.push({
      icon: "sliders",
      warn: false,
      text: formatMessage(pt("SwitchVersionUnknownConfig"), { count: unknownKeys.length }),
      sub: unknownKeys.join("、"),
    });
  }

  const notes = (request.changelog ?? "")
    .split("\n")
    .map((line) => line.replace(/^[-*]\s*/, "").trim())
    .filter(Boolean);

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[580px]">
        <DialogHeader title={title} />

        <div className="flex flex-wrap items-center gap-2.5">
          {fromVersion && !isTrackingOnlySwitch && (
            <>
              <span className="font-mono text-lg text-foreground">{fromVersion}</span>
              <ChevronRight className="size-4 text-muted-foreground" aria-hidden />
            </>
          )}
          <span className="font-mono text-lg font-semibold text-foreground">{toVersion}</span>
          {isPinningTracking ? (
            <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
              {pt("TrackPinned")}
            </Badge>
          ) : request.targetChannel ? (
            <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
              {request.targetChannel}
            </Badge>
          ) : null}
          {request.publishedAt && (
            <span className="text-xs tabular text-muted-foreground">{request.publishedAt.slice(0, 10)}</span>
          )}
        </div>

        {notes.length > 0 && (
          <ul className="grid gap-1 pl-5 text-sm text-foreground list-disc">
            {notes.map((line, i) => (
              <li key={i}>{line}</li>
            ))}
          </ul>
        )}

        {previewQuery.isPending ? (
          <div className="grid gap-2">
            <Skeleton className="h-12" />
            <Skeleton className="h-12" />
          </div>
        ) : previewQuery.isError ? (
          <p role="alert" className="rounded-card bg-destructive-soft px-3.5 py-2.5 text-sm text-destructive wrap-anywhere">
            {errorMessage(previewQuery.error)}
          </p>
        ) : (
          <div className="grid gap-3.5">
            {isSourceArchiveFallback && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-card bg-warning-soft px-3 py-2 text-xs text-warning"
              >
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                <span className="wrap-anywhere">{pt("ReviewSourceArchiveFallbackWarning")}</span>
              </div>
            )}

            {impactRows.length > 0 && (
              <section className="grid gap-1.5">
                <h3 className="text-xs font-semibold text-foreground">{pt("SwitchVersionImpactGroup")}</h3>
                <div className="divide-y divide-border-subtle rounded-card border bg-card">
                  {impactRows.map((row, idx) => (
                    <div key={idx} className="flex items-start gap-2.5 px-3.5 py-2.5">
                      {row.icon === "pause" ? (
                        <PauseCircle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                      ) : (
                        <SlidersHorizontal className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                      )}
                      <div className="min-w-0 flex-1">
                        <div className="text-sm font-medium text-foreground">{row.text}</div>
                        {row.sub && <div className="text-xs text-muted-foreground wrap-anywhere">{row.sub}</div>}
                      </div>
                    </div>
                  ))}
                </div>
              </section>
            )}

            {addedPerms.length > 0 && (
              <section className="grid gap-1.5">
                <h3 className="text-xs font-semibold text-foreground">{pt("SwitchVersionAddedPermsGroup")}</h3>
                <div className="divide-y divide-border-subtle rounded-card border bg-card">
                  {addedPerms.map((perm) => {
                    const meta = permissionMeta(perm);
                    return (
                      <div key={perm} className="flex items-start gap-2.5 px-3.5 py-2.5">
                        <meta.Icon className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                        <div className="min-w-0 flex-1">
                          <div className="text-sm font-medium text-foreground">{meta.label}</div>
                          {meta.desc && <div className="text-xs text-muted-foreground">{meta.desc}</div>}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </section>
            )}

            {(hasExec || findings.length > 0) && needsApproval && (
              <section className="grid gap-1.5">
                <h3 className="text-xs font-semibold text-foreground">{pt("SwitchVersionExecGroup")}</h3>
                <div className="divide-y divide-border-subtle rounded-card border bg-card">
                  {hasExec && (
                    <div className="flex items-start gap-2.5 px-3.5 py-2.5">
                      <Terminal className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                      <div className="text-sm font-medium text-foreground">{pt("PermExec")}</div>
                    </div>
                  )}
                  {findings.map((f, idx) => {
                    const isWarn = isWarningScanFinding(f);
                    return (
                      <div key={idx} className="flex items-start gap-2.5 px-3.5 py-2.5">
                        {isWarn ? (
                          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                        ) : (
                          <Info className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                        )}
                        <div className="min-w-0 flex-1">
                          <div className={isWarn ? "text-sm font-medium text-foreground" : "text-sm text-foreground"}>
                            {localizeScanFindingMessage(f.message)}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground">
                            {f.file}{f.line ? `:${f.line}` : ""}
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              </section>
            )}

            {preview?.digest && (
              <details className="group text-xs">
                <summary className="flex cursor-pointer list-none items-center gap-1.5 font-medium text-foreground select-none [&::-webkit-details-marker]:hidden">
                  <ChevronRight className="size-3.5 text-muted-foreground transition-transform group-open:rotate-90" />
                  {pt("IntroTechInfo")}
                </summary>
                <div className="mt-1.5 pl-5 font-mono text-xs text-muted-foreground wrap-anywhere">
                  {preview.digest}
                </div>
              </details>
            )}

            {request.canUnlockToChannel && (
              <label className="flex cursor-pointer items-center gap-2.5 text-sm">
                <Checkbox checked={lock} onCheckedChange={(checked) => setLock(checked === true)} />
                <span>{formatMessage(pt("SwitchVersionLockCheckbox"), { version: toVersion })}</span>
              </label>
            )}

            {needsApproval && (
              <label className="flex cursor-pointer items-start gap-2.5 text-sm font-medium">
                <Checkbox
                  checked={agree}
                  onCheckedChange={(checked) => setAgree(checked === true)}
                  className="mt-0.5"
                />
                <span>{hasExec ? pt("SwitchVersionAgreeExec") : pt("SwitchVersionAgreePerm")}</span>
              </label>
            )}
          </div>
        )}

        {submitError && <p role="alert" className="text-sm text-destructive wrap-anywhere">{submitError}</p>}

        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            disabled={previewQuery.isPending || previewQuery.isError || (needsApproval && !agree)}
            onClick={async () => {
              setBusy(true);
              setSubmitError("");
              try {
                if (usePreserveSource && request.sourceSpec) {
                  await unwrap(
                    client.POST("/api/v1/plugins/update", {
                      body: {
                        names: [request.pluginName],
                        ...(shouldSendApprovedDigest && preview?.digest
                          ? { approvedDigests: { [request.pluginName]: preview.digest } }
                          : {}),
                      },
                    }),
                  );
                  onSwitched({
                    name: request.pluginName,
                    dryRun: false,
                    switched: true,
                    fromVersion: preview?.fromVersion || request.fromVersion,
                    toVersion: preview?.toVersion || request.targetVersion || "",
                    target: request.sourceSpec,
                    sourceSpec: preview?.sourceSpec || request.sourceSpec,
                    revision: preview?.revision || request.targetVersion || "",
                    digest: preview?.digest || "",
                    approvalRequired: false,
                  });
                  onClose();
                  return;
                }
                const res = await unwrap<Schemas["http.PluginSwitchVersionResp"]>(
                  client.POST("/api/v1/plugins/{name}/switch-version", {
                    params: { path: { name: request.pluginName } },
                    body: {
                      target: effectiveTarget,
                      dryRun: false,
                      ...(shouldSendApprovedDigest && preview?.digest ? { approvedDigest: preview.digest } : {}),
                    },
                  }),
                );
                onSwitched(res);
                onClose();
              } catch (err) {
                setSubmitError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {verb}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Direct source (archive / local directory) update review & confirmation dialog backed by POST /validate + POST /plugins/update (approvedDigests). */
export function PluginArchiveUpdateDialog({
  pkg,
  onClose,
  onUpdated,
}: {
  pkg: Pick<PluginPackage, "name" | "title" | "titles" | "version" | "origin" | "builtin" | "permissions" | "source" | "update"> | null;
  onClose: () => void;
  onUpdated: (name: string, nextVersion: string) => void;
}) {
  const locale = useLocale();
  const [agreedDigest, setAgreedDigest] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [submitError, setSubmitError] = useState("");

  useEffect(() => {
    setAgreedDigest(null);
    setBusy(false);
    setSubmitError("");
  }, [pkg]);

  const sourceSpec = pkg?.source?.spec ?? "";
  const previewQuery = useQuery({
    queryKey: ["plugin-archive-update-preview", pkg?.name ?? "", sourceSpec],
    enabled: Boolean(pkg?.name && sourceSpec),
    retry: false,
    staleTime: 0,
    queryFn: async () =>
      unwrap<Schemas["http.PluginPreviewResp"]>(
        client.POST("/api/v1/plugins/validate", {
          body: { source: sourceSpec, ...(pkg?.name ? { pluginName: pkg.name } : {}) },
        }),
      ),
  });

  if (!pkg) return null;

  const preview = previewQuery.data;
  const localizedTitle = localizePluginTitle(pkg.title || pkg.name, pkg.titles, locale);
  const displayName = localizedTitle && localizedTitle.length <= 20 ? localizedTitle : pkg.name;
  const isLocalSource = sourceKindOf(pkg) === "local";
  const toVersion = formatDirectUpdateVersion(pkg.version, preview?.version, preview?.digest, pkg.update?.revision);
  const oldPerms = new Set(pkg.permissions ?? []);
  const addedPerms = (preview?.permissions ?? []).filter((p) => !oldPerms.has(p));
  const findings = [...(preview?.findings ?? [])].sort(
    (a, b) => Number(isWarningScanFinding(b)) - Number(isWarningScanFinding(a)),
  );
  const hasExec = Boolean(preview?.permissions?.includes("exec") || preview?.execWarning);
  const isSourceArchiveFallback = preview?.source?.resolvedFrom === "source_archive_fallback";
  const needsApproval = Boolean(pkg.update?.approvalRequired || addedPerms.length > 0 || hasExec);
  const currentDigest = preview?.digest ?? "";
  const agree = Boolean(currentDigest) && agreedDigest === currentDigest;

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[560px]">
        <DialogHeader title={formatMessage(pt("SwitchVersionUpdateTitle"), { name: displayName })} />

        <div className="flex flex-wrap items-center gap-2.5">
          {pkg.version && <span className="font-mono text-lg text-foreground">{pkg.version}</span>}
          {pkg.version && toVersion && <ChevronRight className="size-4 text-muted-foreground" aria-hidden />}
          {toVersion && <span className="font-mono text-lg font-semibold text-foreground">{toVersion}</span>}
          <Badge tone="neutral" className="rounded-[4px] border-0 px-1.5 py-0 text-xs font-normal">
            {isLocalSource ? sourceDisplayLabel(pkg) : pt("TrackArchive")}
          </Badge>
        </div>

        {previewQuery.isPending ? (
          <div className="grid gap-2">
            <Skeleton className="h-12" />
            <Skeleton className="h-12" />
          </div>
        ) : previewQuery.isError ? (
          <p role="alert" className="rounded-card bg-destructive-soft px-3.5 py-2.5 text-sm text-destructive wrap-anywhere">
            {errorMessage(previewQuery.error)}
          </p>
        ) : (
          <div className="grid gap-3.5">
            {isSourceArchiveFallback && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-card bg-warning-soft px-3 py-2 text-xs text-warning"
              >
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                <span className="wrap-anywhere">{pt("ReviewSourceArchiveFallbackWarning")}</span>
              </div>
            )}

            {addedPerms.length > 0 && (
              <section className="grid gap-1.5">
                <h3 className="text-xs font-semibold text-foreground">{pt("SwitchVersionAddedPermsGroup")}</h3>
                <div className="divide-y divide-border-subtle rounded-card border bg-card">
                  {addedPerms.map((perm) => {
                    const meta = permissionMeta(perm);
                    return (
                      <div key={perm} className="flex items-start gap-2.5 px-3.5 py-2.5">
                        <meta.Icon className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                        <div className="min-w-0 flex-1">
                          <div className="text-sm font-medium text-foreground">{meta.label}</div>
                          {meta.desc && <div className="text-xs text-muted-foreground">{meta.desc}</div>}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </section>
            )}

            {(hasExec || findings.length > 0) && needsApproval && (
              <section className="grid gap-1.5">
                <h3 className="text-xs font-semibold text-foreground">{pt("SwitchVersionExecGroup")}</h3>
                <div className="divide-y divide-border-subtle rounded-card border bg-card">
                  {hasExec && (
                    <div className="flex items-start gap-2.5 px-3.5 py-2.5">
                      <Terminal className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                      <div className="text-sm font-medium text-foreground">{pt("PermExec")}</div>
                    </div>
                  )}
                  {findings.map((f, idx) => {
                    const isWarn = isWarningScanFinding(f);
                    return (
                      <div key={idx} className="flex items-start gap-2.5 px-3.5 py-2.5">
                        {isWarn ? (
                          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                        ) : (
                          <Info className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                        )}
                        <div className="min-w-0 flex-1">
                          <div className={isWarn ? "text-sm font-medium text-foreground" : "text-sm text-foreground"}>
                            {localizeScanFindingMessage(f.message)}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground">
                            {f.file}{f.line ? `:${f.line}` : ""}
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              </section>
            )}

            {preview?.digest && (
              <details className="group text-xs">
                <summary className="flex cursor-pointer list-none items-center gap-1.5 font-medium text-foreground select-none [&::-webkit-details-marker]:hidden">
                  <ChevronRight className="size-3.5 text-muted-foreground transition-transform group-open:rotate-90" />
                  {pt("IntroTechInfo")}
                </summary>
                <div className="mt-1.5 pl-5 font-mono text-xs text-muted-foreground wrap-anywhere">
                  {preview.digest}
                </div>
              </details>
            )}

            {needsApproval && (
              <label className="flex cursor-pointer items-start gap-2.5 text-sm font-medium">
                <Checkbox
                  checked={agree}
                  onCheckedChange={(checked) => setAgreedDigest(checked === true && currentDigest ? currentDigest : null)}
                  className="mt-0.5"
                />
                <span>{hasExec ? pt("SwitchVersionAgreeExec") : pt("SwitchVersionAgreePerm")}</span>
              </label>
            )}
          </div>
        )}

        {submitError && <p role="alert" className="text-sm text-destructive wrap-anywhere">{submitError}</p>}

        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            disabled={previewQuery.isPending || previewQuery.isFetching || previewQuery.isError || (needsApproval && !agree)}
            onClick={async () => {
              const approvedDigest = needsApproval
                ? agreedDigest
                : isSourceArchiveFallback && currentDigest
                  ? currentDigest
                  : null;
              if (needsApproval && (!approvedDigest || approvedDigest !== currentDigest)) return;
              setBusy(true);
              setSubmitError("");
              try {
                const approvedDigests = approvedDigest ? { [pkg.name]: approvedDigest } : undefined;
                await unwrap(
                  client.POST("/api/v1/plugins/update", {
                    body: {
                      names: [pkg.name],
                      ...(approvedDigests ? { approvedDigests } : {}),
                    },
                  }),
                );
                onUpdated(pkg.name, toVersion || pkg.version || "");
                onClose();
              } catch (err) {
                setSubmitError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Update")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Confirmation dialog for detaching (copying) a plugin Skill into a user Skill and disabling the plugin original. */
export function PluginDetachSkillDialog({
  skill,
  onClose,
  onConfirm,
}: {
  skill: Pick<PluginDetail["skills"][number], "name" | "pluginReferenceCount"> | null;
  onClose: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (skill) {
      setBusy(false);
      setError("");
    }
  }, [skill]);

  if (!skill) return null;

  const facts =
    skill.pluginReferenceCount > 0
      ? [formatMessage(pt("DetachSkillRefFact"), { count: skill.pluginReferenceCount })]
      : [];

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader
          title={formatMessage(pt("DetachSkillTitle"), { name: skill.name })}
          description={pt("DetachSkillLead")}
        />
        <FactList facts={facts} />
        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Copy")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Confirmation dialog for detaching (copying) a plugin Bot + its bound rules, or guiding to whole-plugin Fork if script rules exist. */
export function PluginDetachBotDialog({
  group,
  onClose,
  onConfirm,
  onForkWholePlugin,
}: {
  group: {
    bot: { name: string; enabled: boolean };
    hasScriptRules: boolean;
    totalRuleCount: number;
    referencingUserRuleCount: number;
    referencingChatCount: number;
    rules: ReadonlyArray<{ actionKind?: string; inCurrentManifest?: boolean; suspended?: boolean }>;
  } | null;
  onClose: () => void;
  onConfirm: () => Promise<void>;
  onForkWholePlugin: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (group) {
      setBusy(false);
      setError("");
    }
  }, [group]);

  if (!group) return null;

  const currentRules = group.rules.filter((r) => r.inCurrentManifest !== false && !r.suspended);
  const hasRuleDetails = group.rules.length > 0;
  const hasScriptRules = hasRuleDetails
    ? currentRules.some((r) => r.actionKind === "script")
    : group.hasScriptRules;

  if (hasScriptRules) {
    return (
      <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
        <DialogContent className="max-w-[480px]">
          <DialogHeader
            title={formatMessage(pt("DetachNeedForkBotTitle"), { name: group.bot.name })}
            description={pt("DetachNeedForkBotLead")}
          />
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>{shared.cancel}</Button>
            <Button
              onClick={() => {
                onClose();
                onForkWholePlugin();
              }}
            >
              {pt("DetachForkWholePlugin")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  const hasAgentRules = currentRules.some((r) => r.actionKind === "agent");
  const currentRuleCount = hasRuleDetails ? currentRules.length : group.totalRuleCount;
  const facts: string[] = [];
  if (hasAgentRules) facts.push(pt("DetachAgentPermFact"));
  if (group.bot.enabled && group.referencingUserRuleCount > 0) {
    facts.push(formatMessage(pt("DetachBotRefRulesFact"), { count: group.referencingUserRuleCount }));
  }
  if (group.bot.enabled && group.referencingChatCount > 0) {
    facts.push(formatMessage(pt("DetachBotRefChatsFact"), { count: group.referencingChatCount }));
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader
          title={formatMessage(pt("DetachBotTitle"), { name: group.bot.name })}
          description={
            currentRuleCount > 0
              ? formatMessage(pt("DetachBotLead"), { count: currentRuleCount })
              : pt("DetachBotLeadNoRules")
          }
        />
        <FactList facts={facts} />
        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Copy")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Confirmation dialog for detaching (copying) a standalone plugin rule, or guiding to whole-plugin Fork for script rules. */
export function PluginDetachRuleDialog({
  rule,
  onClose,
  onConfirm,
  onForkWholePlugin,
}: {
  rule: { name: string; actionKind?: string } | null;
  onClose: () => void;
  onConfirm: () => Promise<void>;
  onForkWholePlugin: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (rule) {
      setBusy(false);
      setError("");
    }
  }, [rule]);

  if (!rule) return null;

  if (rule.actionKind === "script") {
    return (
      <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
        <DialogContent className="max-w-[480px]">
          <DialogHeader
            title={formatMessage(pt("DetachNeedForkRuleTitle"), { name: rule.name })}
            description={pt("DetachNeedForkRuleLead")}
          />
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>{shared.cancel}</Button>
            <Button
              onClick={() => {
                onClose();
                onForkWholePlugin();
              }}
            >
              {pt("DetachForkWholePlugin")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  const facts = rule.actionKind === "agent" ? [pt("DetachAgentPermFact")] : [];

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[480px]">
        <DialogHeader
          title={formatMessage(pt("DetachRuleTitle"), { name: rule.name })}
          description={pt("DetachRuleLead")}
        />
        <FactList facts={facts} />
        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("Copy")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Confirmation dialog before killing a running plugin background job. */
export function PluginKillJobDialog({
  job,
  onClose,
  onConfirm,
}: {
  job: PluginJob | null;
  onClose: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (job) {
      setBusy(false);
      setError("");
    }
  }, [job]);

  if (!job) return null;

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent className="max-w-[440px]">
        <DialogHeader title={formatMessage(pt("KillJobTitle"), { id: job.jobID.slice(0, 8) })} />
        {error && <p role="alert" className="text-sm text-destructive wrap-anywhere">{error}</p>}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>{shared.cancel}</Button>
          <Button
            variant="destructive"
            loading={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await onConfirm();
                onClose();
              } catch (err) {
                setError(errorMessage(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            {pt("KillJobConfirm")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
