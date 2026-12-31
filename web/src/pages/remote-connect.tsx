import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { AlertTriangle, CheckCircle2, RefreshCw, Server } from "lucide-react";
import { useState, type FormEvent } from "react";
import { toast } from "sonner";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import {
  SettingsDedicatedFormPage,
  SettingsEntityHeader,
  SettingsListCard,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, ErrorState, LoadError, Skeleton, Spinner, type Tone } from "@/components/ui/display";
import { Checkbox, Field, FormSection, Input } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap } from "@/lib/api";
import {
  channelKeys,
  clearChannelDeleteGuard,
  invalidateDirectoryAndEntityCaches,
  markChannelDeleted,
  markChannelDeleting,
} from "@/lib/channels";
import {
  classifyConnectError,
  clearRemoteGuard,
  extractDuplicateRemote,
  extractIdentityCandidate,
  extractProtocolMismatch,
  markRemoteReplaced,
  markRemoteReplacing,
  previewRemoteReplace,
  remoteDetailQuery,
  remoteDisplayName,
  remoteHost,
  remoteKeys,
  remoteVisualStatus,
  type IdentityChangeCandidate,
  type RemoteDevice,
  type RemoteIdentityCleanableChannel,
  type RemoteVisualStatus,
} from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function statusToneOf(status: RemoteVisualStatus): Tone {
  switch (status) {
    case "connected":
      return "success";
    case "pending_claims":
    case "connecting":
      return "warning";
    case "needs_attention":
      return "danger";
    default:
      return "neutral";
  }
}

function statusLabelOf(status: RemoteVisualStatus, copy: ReturnType<typeof useRemotesCopy>): string {
  switch (status) {
    case "connected":
      return copy.statusConnected;
    case "pending_claims":
      return copy.statusPending;
    case "needs_attention":
      return copy.statusAttention;
    case "disconnected":
      return copy.statusDisconnected;
    case "connecting":
      return copy.statusConnecting;
    default:
      return copy.statusOffline;
  }
}

function buildInitialChecked(candidate?: IdentityChangeCandidate): Record<string, boolean> {
  if (!candidate) return {};
  const next: Record<string, boolean> = {};
  for (const ch of candidate.cleanableChannels) {
    next[ch.channelID] = candidate.probeStatus === "ok" && !candidate.keyRestricted ? Boolean(ch.defaultChecked) : false;
  }
  return next;
}

type CleanupProgress = {
  total: number;
  completed: number;
  currentName: string;
};

type CleanupFailure = {
  channelID: string;
  name: string;
  error: string;
};

type CleanupResult = {
  newDevice: RemoteDevice;
  cleaned: number;
  skipped: number;
  failed: CleanupFailure[];
};

function RemoteConnectForm({
  remote,
  initialURL,
  initialCandidate,
}: {
  remote?: RemoteDevice;
  initialURL?: string;
  initialCandidate?: IdentityChangeCandidate;
}) {
  const copy = useRemotesCopy();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const isUpdatingKey = Boolean(remote);

  const baselineURL = remote?.url ?? initialCandidate?.url ?? initialURL ?? "";
  const [url, setURL] = useState(baselineURL);
  const [key, setKey] = useState("");
  const [inlineKey, setInlineKey] = useState("");
  const [policy, setPolicy] = useState<"ask" | "enable">("ask");
  const [candidate, setCandidate] = useState<IdentityChangeCandidate | undefined>(initialCandidate);
  const [replaceMode, setReplaceMode] = useState<"replace" | "keep_separate">(
    initialCandidate?.previousStillConnected ? "keep_separate" : "replace",
  );
  const [checkedChannels, setCheckedChannels] = useState<Record<string, boolean>>(() =>
    buildInitialChecked(initialCandidate),
  );
  const [pairedDevice, setPairedDevice] = useState<RemoteDevice | undefined>();
  const [policyError, setPolicyError] = useState<unknown>(undefined);
  const [cleanupProgress, setCleanupProgress] = useState<CleanupProgress | null>(null);
  const [cleanupResult, setCleanupResult] = useState<CleanupResult | null>(null);

  const baselineReplaceMode: "replace" | "keep_separate" = candidate?.previousStillConnected ? "keep_separate" : "replace";
  const baselineChecked = buildInitialChecked(candidate);
  const candidateDirty =
    Boolean(candidate && !candidate.identityUnchanged) &&
    (replaceMode !== baselineReplaceMode ||
      (candidate?.cleanableChannels ?? []).some(
        (ch) => Boolean(checkedChannels[ch.channelID]) !== Boolean(baselineChecked[ch.channelID]),
      ));

  const isDirty =
    !pairedDevice &&
    !cleanupResult &&
    !cleanupProgress &&
    (url !== baselineURL ||
      key.trim() !== "" ||
      inlineKey.trim() !== "" ||
      (!isUpdatingKey && policy !== "ask") ||
      candidateDirty);

  const leaveGuard = useDirtyLeaveGuard(isDirty);

  const cancelTarget = () => {
    if (remote) {
      void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: remote.id }, search: {} });
    } else {
      void navigate({ to: "/admin/remotes" });
    }
  };

  const applyCandidate = (next: IdentityChangeCandidate) => {
    setCandidate(next);
    setReplaceMode(next.previousStillConnected ? "keep_separate" : "replace");
    setCheckedChannels(buildInitialChecked(next));
    if (next.url && !url.trim()) {
      setURL(next.url);
    }
  };

  const finishConnected = (device: RemoteDevice) => {
    leaveGuard.allowNextNavigation();
    if (device.id) {
      void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: device.id }, search: {}, replace: true });
    } else {
      void navigate({ to: "/admin/remotes", replace: true });
    }
  };

  const finishReplacedDevice = (newDevice: RemoteDevice, oldID?: string) => {
    setCleanupResult(null);
    setCleanupProgress(null);
    if (oldID) {
      markRemoteReplaced(queryClient, oldID);
    }
    leaveGuard.allowNextNavigation();
    if (newDevice.id) {
      void navigate({ to: "/admin/remotes/$remoteID", params: { remoteID: newDevice.id }, search: {}, replace: true });
    } else {
      void navigate({ to: "/admin/remotes", replace: true });
    }
    if (oldID && oldID !== newDevice.id) {
      queryClient.removeQueries({ queryKey: remoteKeys.detail(oldID), type: "inactive" });
      queryClient.removeQueries({ queryKey: remoteKeys.channels(oldID), type: "inactive" });
      queryClient.removeQueries({ queryKey: remoteKeys.removalPreview(oldID), type: "inactive" });
    }
  };

  const retryPolicy = useMutation({
    mutationFn: async (device: RemoteDevice) => {
      await unwrap(
        client.PATCH("/api/v1/remotes/{ref}/channels", {
          params: { path: { ref: device.id } },
          body: { newChannelPolicy: "enable" },
        }),
      );
      return device;
    },
    onSuccess: (device) => {
      setPolicyError(undefined);
      setPairedDevice(undefined);
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(device.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(device.id) });
      finishConnected(device);
    },
    onError: (err) => {
      setPolicyError(err);
    },
  });

  const connect = useMutation({
    mutationFn: async () => {
      const added = await unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes", {
          body: {
            url: url.trim(),
            key: key.trim(),
            ...(isUpdatingKey ? { updateKey: true, ...(remote?.id ? { remoteID: remote.id } : {}) } : {}),
          },
        }),
      );
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(added.id) });
      if (!isUpdatingKey && policy === "enable") {
        try {
          await unwrap(
            client.PATCH("/api/v1/remotes/{ref}/channels", {
              params: { path: { ref: added.id } },
              body: { newChannelPolicy: "enable" },
            }),
          );
        } catch (patchErr) {
          setPairedDevice(added);
          setPolicyError(patchErr);
          return { device: added, policyFailed: true as const };
        }
      }
      return { device: added, policyFailed: false as const };
    },
    onSuccess: ({ device, policyFailed }) => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(device.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(device.id) });
      if (!policyFailed) {
        finishConnected(device);
      }
    },
    onError: (err) => {
      const found = extractIdentityCandidate(err);
      if (found) {
        applyCandidate(found);
        return;
      }
      if (isUpdatingKey && err instanceof ApiError && (err.status === 404 || err.status === 409)) {
        void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
        if (remote?.id) {
          void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
        }
      }
    },
  });

  const reprobe = useMutation({
    mutationFn: async (overrideKey?: string) => {
      if (!candidate) throw new Error("Missing candidate");
      const effectiveURL = url.trim() || candidate.url;
      const effectiveKey = overrideKey !== undefined ? overrideKey.trim() : inlineKey.trim() || key.trim();
      return previewRemoteReplace(candidate.previousMorningID, {
        ...(effectiveURL ? { url: effectiveURL } : {}),
        ...(effectiveKey ? { key: effectiveKey } : {}),
      });
    },
    onSuccess: (next, overrideKey) => {
      if (overrideKey?.trim()) {
        setKey(overrideKey.trim());
      } else if (inlineKey.trim()) {
        setKey(inlineKey.trim());
      }
      resolveIdentity.reset();
      applyCandidate(next);
    },
  });

  const reconnectUnchanged = useMutation({
    mutationFn: async () => {
      if (!candidate) throw new Error("Missing candidate");
      return unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes/{ref}/connect", {
          params: { path: { ref: candidate.previousMorningID } },
          body: { direction: "both" },
        }),
      );
    },
    onSuccess: (updated) => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(updated.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(updated.id) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      toast.success(formatMessage(copy.reconnectedToast, { name: remoteDisplayName(updated) }));
      finishConnected(updated);
    },
  });

  const updateUnchangedKey = useMutation({
    mutationFn: async () => {
      if (!candidate) throw new Error("Missing candidate");
      const effectiveURL = url.trim() || candidate.url;
      const nextKey = inlineKey.trim();
      return unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes", {
          body: {
            url: effectiveURL,
            key: nextKey,
            updateKey: true,
            remoteID: candidate.previousMorningID,
          },
        }),
      );
    },
    onSuccess: (updated) => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(updated.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(updated.id) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      toast.success(formatMessage(copy.reconnectedToast, { name: remoteDisplayName(updated) }));
      finishConnected(updated);
    },
    onError: (err) => {
      const found = extractIdentityCandidate(err);
      if (found) {
        setKey(inlineKey.trim());
        applyCandidate(found);
      }
    },
  });

  const resolveIdentity = useMutation({
    onMutate: () => {
      if (replaceMode === "replace" && candidate?.previousMorningID) {
        const oldID = candidate.previousMorningID;
        markRemoteReplacing(queryClient, oldID);
        void queryClient.cancelQueries({ queryKey: remoteKeys.detail(oldID) });
        void queryClient.cancelQueries({ queryKey: remoteKeys.channels(oldID) });
        void queryClient.cancelQueries({ queryKey: remoteKeys.removalPreview(oldID) });
      }
    },
    mutationFn: async () => {
      if (!candidate) throw new Error("Missing candidate");
      const effectiveURL = url.trim() || candidate.url;
      const effectiveKey = key.trim() || inlineKey.trim();
      const body: {
        url?: string;
        key?: string;
        mode: "replace" | "keep_separate";
        expectedMorningID: string;
      } = {
        mode: replaceMode,
        expectedMorningID: candidate.newMorningID,
        ...(effectiveURL ? { url: effectiveURL } : {}),
        ...(effectiveKey ? { key: effectiveKey } : {}),
      };
      const newDevice = await unwrap<RemoteDevice>(
        client.POST("/api/v1/remotes/{ref}/replace", {
          params: { path: { ref: candidate.previousMorningID } },
          body,
        }),
      );

      if (replaceMode !== "replace") {
        return { newDevice, cleaned: 0, skipped: 0, failed: [] as CleanupFailure[], ranCleanup: false };
      }

      const oldID = candidate.previousMorningID;
      void queryClient.cancelQueries({ queryKey: remoteKeys.detail(oldID) });
      void queryClient.cancelQueries({ queryKey: remoteKeys.channels(oldID) });
      void queryClient.cancelQueries({ queryKey: remoteKeys.removalPreview(oldID) });

      const selectedChannels: RemoteIdentityCleanableChannel[] = candidate.cleanableChannels.filter((ch) =>
        Boolean(checkedChannels[ch.channelID]),
      );
      if (selectedChannels.length === 0) {
        return { newDevice, cleaned: 0, skipped: 0, failed: [] as CleanupFailure[], ranCleanup: false };
      }

      let cleaned = 0;
      let skipped = 0;
      const failed: CleanupFailure[] = [];

      for (let i = 0; i < selectedChannels.length; i++) {
        const ch = selectedChannels[i]!;
        const chName = ch.displayName || ch.name || ch.channelID;
        setCleanupProgress({
          total: selectedChannels.length,
          completed: i,
          currentName: chName,
        });
        markChannelDeleting(queryClient, ch.channelID);
        void queryClient.cancelQueries({ queryKey: channelKeys.detail(ch.channelID) });
        void queryClient.cancelQueries({ queryKey: channelKeys.directory(ch.channelID) });
        void queryClient.cancelQueries({ queryKey: channelKeys.tools(ch.channelID) });
        try {
          await unwrap(
            client.DELETE("/api/v1/channels/{channelID}", {
              params: {
                path: { channelID: ch.channelID },
                query: { requireDetached: true },
              },
            }),
          );
          markChannelDeleted(queryClient, ch.channelID);
          cleaned += 1;
        } catch (err) {
          clearChannelDeleteGuard(queryClient, ch.channelID);
          if (err instanceof ApiError && err.status === 409) {
            skipped += 1;
          } else {
            failed.push({
              channelID: ch.channelID,
              name: chName,
              error: errorMessage(err),
            });
          }
        }
      }

      setCleanupProgress({
        total: selectedChannels.length,
        completed: selectedChannels.length,
        currentName: "",
      });

      return { newDevice, cleaned, skipped, failed, ranCleanup: true };
    },
    onSuccess: ({ newDevice, cleaned, skipped, failed, ranCleanup }) => {
      setCleanupProgress(null);
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(newDevice.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(newDevice.id) });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.claims() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
      invalidateDirectoryAndEntityCaches(queryClient);

      if (replaceMode === "keep_separate") {
        if (candidate?.previousMorningID && candidate.previousMorningID !== newDevice.id) {
          void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(candidate.previousMorningID) });
          void queryClient.invalidateQueries({ queryKey: remoteKeys.channels(candidate.previousMorningID) });
        }
        finishConnected(newDevice);
        return;
      }

      if (failed.length > 0) {
        setCleanupResult({ newDevice, cleaned, skipped, failed });
        return;
      }

      if (ranCleanup) {
        if (cleaned > 0 && skipped > 0) {
          toast.success(formatMessage(copy.cleanupDoneWithSkippedToast, { cleaned, skipped }));
        } else if (cleaned > 0) {
          toast.success(formatMessage(copy.cleanupDoneToast, { cleaned }));
        } else if (skipped > 0) {
          toast.success(formatMessage(copy.cleanupSkippedOnlyToast, { skipped }));
        }
      }

      finishReplacedDevice(newDevice, candidate?.previousMorningID);
    },
    onError: () => {
      setCleanupProgress(null);
      if (replaceMode === "replace" && candidate?.previousMorningID) {
        clearRemoteGuard(queryClient, candidate.previousMorningID);
      }
    },
  });

  const remoteName = remote ? remoteDisplayName(remote) : undefined;
  const crumbs = remote
    ? [
        { label: copy.title, link: { to: "/admin/remotes" as const } },
        {
          label: remoteName!,
          link: { to: "/admin/remotes/$remoteID" as const, params: { remoteID: remote.id }, search: {} },
        },
      ]
    : [{ label: copy.title, link: { to: "/admin/remotes" as const } }];

  const identityHeader = remote ? (
    <SettingsEntityHeader
      icon={<Server className="size-5" />}
      title={remoteName!}
      meta={
        <>
          <Badge tone={statusToneOf(remoteVisualStatus(remote))}>{statusLabelOf(remoteVisualStatus(remote), copy)}</Badge>
          {remote.url && <span className="font-mono">{remoteHost(remote.url)}</span>}
        </>
      }
    />
  ) : null;

  if (pairedDevice) {
    return (
      <SettingsDedicatedFormPage
        title={copy.connectTitle}
        crumbs={[{ label: copy.title, link: { to: "/admin/remotes" } }]}
        footerRight={
          <>
            <Button
              type="button"
              variant="outline"
              onClick={() => finishConnected(pairedDevice)}
            >
              {copy.partialPolicyOpenDevice}
            </Button>
            <Button
              type="button"
              disabled={retryPolicy.isPending}
              onClick={() => retryPolicy.mutate(pairedDevice)}
            >
              {retryPolicy.isPending && <RefreshCw aria-hidden className="size-3.5 animate-spin" />}
              {copy.partialPolicyRetry}
            </Button>
          </>
        }
      >
        <FormSection
          title={copy.partialPolicyFailedTitle}
          description={copy.partialPolicyFailedHint}
        >
          {policyError ? <ErrorState error={policyError} /> : null}
        </FormSection>
      </SettingsDedicatedFormPage>
    );
  }

  if (cleanupResult) {
    return (
      <SettingsDedicatedFormPage
        title={copy.cleanupPartialTitle}
        crumbs={crumbs}
        footerRight={
          <>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                if (candidate?.previousMorningID) {
                  markRemoteReplaced(queryClient, candidate.previousMorningID);
                }
                setCleanupResult(null);
                leaveGuard.allowNextNavigation();
                void navigate({ to: "/channels", replace: true });
              }}
            >
              {copy.cleanupGoToChannels}
            </Button>
            <Button
              type="button"
              onClick={() => finishReplacedDevice(cleanupResult.newDevice, candidate?.previousMorningID)}
            >
              {copy.cleanupOpenNewDevice}
            </Button>
          </>
        }
      >
        {identityHeader}
        <FormSection
          title={copy.cleanupPartialTitle}
          description={formatMessage(copy.cleanupPartialDesc, {
            cleaned: cleanupResult.cleaned,
            skipped: cleanupResult.skipped,
            failed: cleanupResult.failed.length,
          })}
        >
          <div className="grid gap-2 rounded-card border border-warning/35 bg-warning-soft/40 p-3.5 text-xs">
            <ul className="grid gap-1.5">
              {cleanupResult.failed.map((item) => (
                <li key={item.channelID} className="grid gap-0.5">
                  <span className="flex items-center gap-1.5 font-medium text-foreground">
                    <span>{item.name}</span>
                    <code className="font-mono text-muted-foreground">{item.channelID}</code>
                  </span>
                  <span className="text-destructive">{item.error}</span>
                </li>
              ))}
            </ul>
          </div>
        </FormSection>
      </SettingsDedicatedFormPage>
    );
  }

  if (candidate) {
    const previousName = candidate.previousMorningName || candidate.previousMorningID;
    const effectiveURL = candidate.url || url.trim();

    if (candidate.identityUnchanged) {
      return (
        <SettingsDedicatedFormPage
          title={copy.identityUnchangedTitle}
          crumbs={crumbs}
          leaveGuard={leaveGuard}
          discardTitle={copy.discardTitle}
          discardDescription={copy.discardDesc}
          footerRight={
            <>
              <Button type="button" variant="outline" onClick={cancelTarget}>
                {copy.cancel}
              </Button>
              {!candidate.keyValid ? (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    disabled={reconnectUnchanged.isPending || updateUnchangedKey.isPending}
                    onClick={() => reconnectUnchanged.mutate()}
                  >
                    {copy.reconnect}
                  </Button>
                  <Button
                    type="button"
                    disabled={!inlineKey.trim() || updateUnchangedKey.isPending || reconnectUnchanged.isPending}
                    onClick={() => updateUnchangedKey.mutate()}
                  >
                    {updateUnchangedKey.isPending && <Spinner className="size-3.5" />}
                    {copy.identityUnchangedUpdateKeyAction}
                  </Button>
                </>
              ) : (
                <Button
                  type="button"
                  disabled={reconnectUnchanged.isPending}
                  onClick={() => reconnectUnchanged.mutate()}
                >
                  {reconnectUnchanged.isPending && <Spinner className="size-3.5" />}
                  {copy.reconnect}
                </Button>
              )}
            </>
          }
        >
          {identityHeader}
          <FormSection
            title={copy.identityUnchangedTitle}
            description={formatMessage(copy.identityUnchangedDesc, {
              url: effectiveURL,
              previous: previousName,
            })}
          >
            {!candidate.keyValid && (
              <div className="grid gap-3 rounded-card border border-warning/35 bg-warning-soft/50 p-3.5 text-xs">
                <div className="flex items-start gap-2">
                  <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
                  <span className="text-foreground">{copy.identityUnchangedKeyInvalidHint}</span>
                </div>
                <Field label={copy.newKeyLabel}>
                  {(props) => (
                    <Input
                      {...props}
                      type="password"
                      autoComplete="off"
                      value={inlineKey}
                      onChange={(event) => setInlineKey(event.target.value)}
                    />
                  )}
                </Field>
              </div>
            )}
            {reconnectUnchanged.error && <ErrorState error={reconnectUnchanged.error} />}
            {updateUnchangedKey.error && <ErrorState error={updateUnchangedKey.error} />}
          </FormSection>
        </SettingsDedicatedFormPage>
      );
    }

    const matched = candidate.matchedChannels ?? [];
    const cleanable = candidate.cleanableChannels ?? [];
    const matchedCount = matched.filter((item) => item.accountMatch === "matched").length;
    const unverifiableCount = matched.filter((item) => item.accountMatch === "unverifiable").length;
    const replaceHintText =
      matchedCount > 0 && unverifiableCount > 0
        ? formatMessage(copy.identityReplaceHintWithUnverifiable, {
            matched: matchedCount,
            unverifiable: unverifiableCount,
          })
        : matchedCount > 0
          ? formatMessage(copy.identityReplaceHint, { count: matchedCount })
          : unverifiableCount > 0
            ? formatMessage(copy.identityReplaceUnverifiableOnlyHint, { unverifiable: unverifiableCount })
            : candidate.keyRestricted
              ? copy.identityReplaceRestrictedEmptyHint
              : copy.identityReplaceEmptyHint;

    const matchBadge = (status?: string) => {
      if (status === "matched") return <Badge tone="success">{copy.identityMatchMatched}</Badge>;
      if (status === "unverifiable") return <Badge tone="warning">{copy.identityMatchUnverifiable}</Badge>;
      if (status === "type_mismatch") return <Badge tone="danger">{copy.identityMatchTypeMismatch}</Badge>;
      if (status === "account_mismatch") return <Badge tone="danger">{copy.identityMatchMismatch}</Badge>;
      return null;
    };

    const selectedCleanableCount = cleanable.filter((ch) => Boolean(checkedChannels[ch.channelID])).length;
    const isAuthFailed = candidate.probeStatus === "auth_failed" || !candidate.keyValid;
    const isUnreachable = !isAuthFailed && candidate.probeStatus === "unreachable";
    const isReplaceConflict = resolveIdentity.error instanceof ApiError && resolveIdentity.error.status === 409;
    const isBusy = resolveIdentity.isPending || reprobe.isPending || Boolean(cleanupProgress);
    const replaceDisabledByLiveInbound = Boolean(candidate.previousStillConnected);

    return (
      <SettingsDedicatedFormPage
        title={copy.identityChangedTitle}
        crumbs={crumbs}
        leaveGuard={leaveGuard}
        discardTitle={copy.discardTitle}
        discardDescription={copy.discardDesc}
        footerLeft={
          replaceMode === "replace" && cleanable.length > 0 ? (
            <span>
              {formatMessage(copy.cleanableSectionTitle, {
                selected: selectedCleanableCount,
                total: cleanable.length,
              })}
            </span>
          ) : (
            <span>{copy.sectionHowToHandleDesc}</span>
          )
        }
        footerRight={
          <>
            <Button type="button" variant="outline" disabled={isBusy} onClick={cancelTarget}>
              {copy.cancel}
            </Button>
            <Button
              type="button"
              disabled={isBusy || (replaceMode === "replace" && replaceDisabledByLiveInbound)}
              onClick={() => resolveIdentity.mutate()}
            >
              {resolveIdentity.isPending && <Spinner className="size-3.5" />}
              {replaceMode === "replace" ? copy.identityReplaceAction : copy.identitySeparateAction}
            </Button>
          </>
        }
      >
        {identityHeader}

        <FormSection
          title={copy.sectionDeviceIdentity}
          description={formatMessage(copy.identityChangedDesc, {
            url: effectiveURL,
            previous: previousName,
          })}
        >
          <SettingsListCard>
            <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-sm">
              <span className="font-medium text-foreground">{copy.identityPrevIDLabel}</span>
              <code className="font-mono text-xs text-muted-foreground">{candidate.previousMorningID}</code>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-sm">
              <span className="font-medium text-foreground">{copy.identityNewIDLabel}</span>
              <code className="font-mono text-xs text-muted-foreground">{candidate.newMorningID}</code>
            </div>
          </SettingsListCard>

          {isAuthFailed ? (
            <div
              role="alert"
              data-probe-status="auth_failed"
              className="grid gap-3 rounded-card border border-warning/40 bg-warning-soft/50 p-3.5 text-xs"
            >
              <div className="flex items-start gap-2">
                <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
                <div className="grid gap-0.5">
                  <span className="font-medium text-foreground">{copy.probeAuthFailedTitle}</span>
                  <span className="text-muted-foreground">{copy.probeAuthFailedDesc}</span>
                </div>
              </div>
              <div className="grid gap-2">
                <Field label={copy.newKeyLabel}>
                  {(props) => (
                    <Input
                      {...props}
                      type="password"
                      autoComplete="off"
                      value={inlineKey}
                      onChange={(event) => setInlineKey(event.target.value)}
                    />
                  )}
                </Field>
                <div>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={!inlineKey.trim() || reprobe.isPending}
                    onClick={() => reprobe.mutate(inlineKey)}
                  >
                    {reprobe.isPending && <RefreshCw aria-hidden className="size-3.5 animate-spin" />}
                    {copy.probeReprobeAction}
                  </Button>
                </div>
              </div>
              {reprobe.error && <ErrorState error={reprobe.error} />}
            </div>
          ) : isUnreachable ? (
            <div
              role="alert"
              data-probe-status="unreachable"
              className="flex flex-wrap items-start justify-between gap-2.5 rounded-card border border-warning/40 bg-warning-soft/50 p-3.5 text-xs"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
                <div className="grid gap-0.5">
                  <span className="font-medium text-foreground">{copy.probeUnreachableTitle}</span>
                  <span className="text-muted-foreground">{copy.probeUnreachableDesc}</span>
                </div>
              </div>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={reprobe.isPending}
                onClick={() => reprobe.mutate(undefined)}
              >
                {reprobe.isPending && <RefreshCw aria-hidden className="size-3.5 animate-spin" />}
                {copy.probeRetryAction}
              </Button>
              {reprobe.error && (
                <div className="w-full">
                  <ErrorState error={reprobe.error} />
                </div>
              )}
            </div>
          ) : candidate.keyRestricted ? (
            <div
              role="status"
              data-probe-status="ok"
              data-key-restricted="true"
              className="flex items-start gap-2 rounded-card border border-warning/40 bg-warning-soft/45 p-3.5 text-xs"
            >
              <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
              <div className="grid gap-0.5">
                <span className="font-medium text-foreground">{copy.probeKeyRestrictedTitle}</span>
                <span className="text-muted-foreground">{copy.probeKeyRestrictedDesc}</span>
              </div>
            </div>
          ) : (
            <div
              data-probe-status="ok"
              data-key-restricted="false"
              className="flex items-center gap-2 rounded-card border border-success/30 bg-success-soft/40 px-3.5 py-2.5 text-xs text-foreground"
            >
              <CheckCircle2 aria-hidden className="size-3.5 shrink-0 text-success" />
              <span>{copy.probeKeyValidNotice}</span>
            </div>
          )}

          {replaceDisabledByLiveInbound && (
            <div
              role="alert"
              data-previous-still-connected=""
              className="flex items-start gap-2 rounded-card border border-warning/40 bg-warning-soft/50 p-3.5 text-xs"
            >
              <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
              <div className="grid gap-0.5">
                <span className="font-medium text-foreground">
                  {formatMessage(copy.previousStillConnectedTitle, { previous: previousName })}
                </span>
                <span className="text-muted-foreground">{copy.previousStillConnectedDesc}</span>
              </div>
            </div>
          )}

          {!replaceDisabledByLiveInbound && candidate.previousHasInbound && replaceMode === "replace" && (
            <div
              data-previous-has-inbound=""
              className="rounded-card border border-border-subtle bg-muted/40 px-3.5 py-2.5 text-xs text-muted-foreground"
            >
              {copy.previousHasInboundNote}
            </div>
          )}
        </FormSection>

        <FormSection
          title={copy.identityHowToHandle}
          description={copy.sectionHowToHandleDesc}
        >
          <div role="radiogroup" aria-label={copy.identityHowToHandle} className="grid gap-2.5">
            <button
              type="button"
              role="radio"
              aria-checked={replaceMode === "replace"}
              disabled={replaceDisabledByLiveInbound || isBusy}
              onClick={() => {
                if (!replaceDisabledByLiveInbound) setReplaceMode("replace");
              }}
              className={cn(
                "grid gap-2 rounded-card border p-3.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                replaceDisabledByLiveInbound
                  ? "cursor-not-allowed border-border bg-muted/40 opacity-60"
                  : replaceMode === "replace"
                    ? "border-primary bg-hover"
                    : "border-border-subtle bg-card hover:bg-hover/60",
              )}
            >
              <div className="grid gap-0.5">
                <span className="text-sm font-medium text-foreground">{copy.identityReplaceTitle}</span>
                <span className="text-xs text-muted-foreground">{replaceHintText}</span>
              </div>
              {matched.length > 0 && (
                <div className="grid gap-1.5 border-t border-border-subtle pt-2">
                  {matched.map((ch) => (
                    <div key={ch.channelID} className="flex flex-wrap items-center justify-between gap-2 text-xs">
                      <span className="flex min-w-0 items-center gap-1.5">
                        <span className="truncate font-medium text-foreground">{ch.displayName || ch.name}</span>
                        <code className="font-mono text-muted-foreground">{ch.channelID}</code>
                      </span>
                      {matchBadge(ch.accountMatch)}
                    </div>
                  ))}
                </div>
              )}
            </button>

            <button
              type="button"
              role="radio"
              aria-checked={replaceMode === "keep_separate"}
              disabled={isBusy}
              onClick={() => setReplaceMode("keep_separate")}
              className={cn(
                "grid gap-0.5 rounded-card border p-3.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                replaceMode === "keep_separate"
                  ? "border-primary bg-hover"
                  : "border-border-subtle bg-card hover:bg-hover/60",
              )}
            >
              <span className="text-sm font-medium text-foreground">{copy.identitySeparateTitle}</span>
              <span className="text-xs text-muted-foreground">
                {formatMessage(copy.identitySeparateHint, { previous: previousName })}
              </span>
            </button>
          </div>
        </FormSection>

        {replaceMode === "replace" && cleanable.length > 0 && (
          <FormSection
            title={formatMessage(copy.cleanableSectionTitle, {
              selected: selectedCleanableCount,
              total: cleanable.length,
            })}
            description={copy.cleanableSectionHint}
          >
            <div data-cleanable-channels="" className="grid gap-2">
              {cleanable.map((ch) => {
                const checked = Boolean(checkedChannels[ch.channelID]);
                const chName = ch.displayName || ch.name || ch.channelID;
                const impactParts: string[] = [];
                if (ch.automationsCount > 0) {
                  impactParts.push(formatMessage(copy.impactAutomations, { count: ch.automationsCount }));
                }
                if (ch.webhooksCount > 0) {
                  impactParts.push(formatMessage(copy.impactWebhooks, { count: ch.webhooksCount }));
                }
                if (ch.pendingOutboxCount > 0) {
                  impactParts.push(formatMessage(copy.impactOutbox, { count: ch.pendingOutboxCount }));
                }
                return (
                  <label
                    key={ch.channelID}
                    data-cleanable-channel={ch.channelID}
                    className="flex items-start gap-2.5 rounded-card border border-border-subtle bg-card p-3 text-xs"
                  >
                    <Checkbox
                      aria-label={chName}
                      checked={checked}
                      disabled={isBusy}
                      onCheckedChange={(next) =>
                        setCheckedChannels((prev) => ({ ...prev, [ch.channelID]: Boolean(next) }))
                      }
                      className="mt-0.5 shrink-0"
                    />
                    <div className="grid min-w-0 flex-1 gap-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate font-medium text-foreground">{chName}</span>
                        <code className="font-mono text-muted-foreground">{ch.channelID}</code>
                        {ch.type && <span className="font-mono text-muted-foreground">{ch.type}</span>}
                        {ch.enablement === "disabled" && <Badge tone="neutral">{copy.cleanableDisabledBadge}</Badge>}
                        {ch.enablement === "undecided" && <Badge tone="neutral">{copy.cleanableUndecidedBadge}</Badge>}
                        {ch.cleanableReason === "account_mismatch" && (
                          <Badge tone="danger">{copy.identityMatchMismatch}</Badge>
                        )}
                        {ch.cleanableReason === "type_mismatch" && (
                          <Badge tone="danger">{copy.identityMatchTypeMismatch}</Badge>
                        )}
                        {ch.likelyReplacedBy && (
                          <Badge tone="primary">
                            {formatMessage(copy.cleanableLikelyReplacedBy, {
                              name:
                                ch.likelyReplacedBy.displayName ||
                                ch.likelyReplacedBy.name ||
                                ch.likelyReplacedBy.channelID,
                              id: ch.likelyReplacedBy.channelID,
                            })}
                          </Badge>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-muted-foreground tabular">
                        <span>
                          {formatMessage(copy.cleanableCacheCounts, {
                            contacts: ch.contactsCount.toLocaleString(),
                            groups: ch.groupsCount.toLocaleString(),
                            members: ch.membersCount.toLocaleString(),
                          })}
                        </span>
                        <span>
                          · {formatMessage(copy.cleanableArchivedCount, { count: ch.archivedCount.toLocaleString() })}
                        </span>
                      </div>
                      {impactParts.length > 0 && (
                        <p className="text-warning">
                          {formatMessage(copy.cleanableImpactWarning, { summary: impactParts.join("、") })}
                        </p>
                      )}
                      {ch.hasLocalAliasOrComment && (
                        <p className="text-warning">{copy.cleanableAliasCommentWarning}</p>
                      )}
                    </div>
                  </label>
                );
              })}
            </div>
          </FormSection>
        )}

        {cleanupProgress && (
          <div
            role="status"
            className="flex items-center gap-2 rounded-card border border-border-subtle bg-muted/40 px-3.5 py-2.5 text-xs"
          >
            <Spinner className="size-3.5 shrink-0" />
            <div className="grid gap-0.5">
              <span className="font-medium text-foreground">
                {formatMessage(copy.cleanupProgressTitle, {
                  completed: cleanupProgress.completed,
                  total: cleanupProgress.total,
                })}
              </span>
              {cleanupProgress.currentName && (
                <span className="text-muted-foreground">
                  {formatMessage(copy.cleanupProgressCurrent, { name: cleanupProgress.currentName })}
                </span>
              )}
            </div>
          </div>
        )}

        {isReplaceConflict ? (
          <div
            role="alert"
            className="flex flex-wrap items-start justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft/50 p-3.5 text-xs"
          >
            <div className="grid min-w-0 flex-1 gap-0.5">
              <span className="font-medium text-foreground">{copy.replaceConflictError}</span>
              <span className="text-muted-foreground">{errorMessage(resolveIdentity.error)}</span>
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={reprobe.isPending}
              onClick={() => reprobe.mutate(undefined)}
            >
              {reprobe.isPending && <RefreshCw aria-hidden className="size-3.5 animate-spin" />}
              {copy.probeRefreshAction}
            </Button>
          </div>
        ) : (
          resolveIdentity.error && <ErrorState error={resolveIdentity.error} />
        )}
      </SettingsDedicatedFormPage>
    );
  }

  const errKind = connect.isError ? classifyConnectError(connect.error) : undefined;
  const dupInfo = connect.isError ? extractDuplicateRemote(connect.error) : undefined;
  const protoInfo = connect.isError ? extractProtocolMismatch(connect.error) : undefined;
  const addressError = errKind === "unreachable" ? copy.errorUnreachable : undefined;
  const keyError = errKind === "auth_refused" ? copy.errorAuthRefused : undefined;

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!url.trim() || !key.trim() || connect.isPending) return;
    connect.mutate();
  };

  return (
    <SettingsDedicatedFormPage
      title={remote ? formatMessage(copy.updateKeyTitle, { name: remoteName! }) : copy.connectTitle}
      crumbs={crumbs}
      onSubmit={handleSubmit}
      leaveGuard={leaveGuard}
      discardTitle={copy.discardTitle}
      discardDescription={copy.discardDesc}
      footerLeft={<span>{isDirty ? copy.unsavedChanges : copy.noUnsavedChanges}</span>}
      footerRight={
        <>
          <Button type="button" variant="outline" disabled={connect.isPending} onClick={cancelTarget}>
            {copy.cancel}
          </Button>
          <Button type="submit" disabled={connect.isPending || !url.trim() || !key.trim()}>
            {connect.isPending && <RefreshCw aria-hidden className="size-3.5 animate-spin" />}
            {connect.isPending ? copy.connecting : copy.connectAction}
          </Button>
        </>
      }
    >
      {identityHeader}

      <FormSection title={copy.sectionBasic} description={copy.sectionBasicDesc}>
        <Field label={copy.addressLabel} fieldKey="url" required hint={copy.addressHint} error={addressError}>
          {(props) => (
            <Input
              {...props}
              type="url"
              required
              readOnly={isUpdatingKey}
              placeholder="https://hub.example.com"
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              value={url}
              onChange={(event) => setURL(event.target.value)}
            />
          )}
        </Field>

        <Field label={copy.keyLabel} fieldKey="key" required hint={copy.keyHint} error={keyError}>
          {(props) => (
            <Input
              {...props}
              type="password"
              autoComplete="off"
              required
              className="font-mono"
              value={key}
              onChange={(event) => setKey(event.target.value)}
            />
          )}
        </Field>
      </FormSection>

      {!isUpdatingKey && (
        <FormSection title={copy.offeredPolicyLabel} description={copy.sectionOfferedDesc}>
          <div role="radiogroup" aria-label={copy.offeredPolicyLabel} className="grid gap-2.5">
            {(
              [
                ["ask", copy.policyAskTitle, copy.policyAskHint],
                ["enable", copy.policyEnableTitle, copy.policyEnableHint],
              ] as const
            ).map(([value, title, hint]) => {
              const active = policy === value;
              return (
                <button
                  key={value}
                  type="button"
                  role="radio"
                  aria-checked={active}
                  onClick={() => setPolicy(value)}
                  className={cn(
                    "grid gap-0.5 rounded-card border p-3.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    active ? "border-primary bg-hover" : "border-border-subtle bg-card hover:bg-hover/60",
                  )}
                >
                  <span className="text-sm font-medium text-foreground">{title}</span>
                  <span className="text-xs text-muted-foreground">{hint}</span>
                </button>
              );
            })}
          </div>
        </FormSection>
      )}

      {errKind === "peer_paused" && (
        <div role="alert" className="flex items-start gap-2 rounded-card border border-warning/30 bg-warning-soft/50 p-3.5 text-xs">
          <AlertTriangle aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
          <div className="grid gap-0.5">
            <span className="font-medium text-foreground">{copy.errorPeerPausedTitle}</span>
            <span className="text-muted-foreground">{copy.errorPeerPausedHint}</span>
          </div>
        </div>
      )}

      {errKind === "duplicate" && (
        <div role="alert" className="flex flex-wrap items-start justify-between gap-2 rounded-card border border-warning/35 bg-warning-soft/50 p-3.5 text-xs">
          <div className="grid gap-0.5">
            <span className="font-medium text-foreground">{copy.errorDuplicateTitle}</span>
            <span className="text-muted-foreground">{copy.errorDuplicateHint}</span>
          </div>
          {dupInfo?.remoteID && (
            <Button type="button" size="sm" variant="outline" asChild>
              <Link to="/admin/remotes/$remoteID" params={{ remoteID: dupInfo.remoteID }} search={{}}>
                {copy.errorDuplicateOpen}
              </Link>
            </Button>
          )}
        </div>
      )}

      {errKind === "protocol_mismatch" && (
        <div role="alert" className="grid gap-1 rounded-card border border-destructive/30 bg-destructive-soft/50 p-3.5 text-xs">
          <span className="font-medium text-destructive">{copy.errorProtocolTitle}</span>
          <span className="text-foreground">
            {protoInfo
              ? formatMessage(copy.errorProtocolHint, {
                  local: protoInfo.localVersion,
                  remote: protoInfo.remoteVersion,
                })
              : errorMessage(connect.error)}
          </span>
        </div>
      )}

      {errKind === "self_link" && (
        <div role="alert" className="grid gap-1 rounded-card border border-destructive/30 bg-destructive-soft/50 p-3.5 text-xs">
          <span className="font-medium text-destructive">{copy.errorSelfLinkTitle}</span>
          <span className="text-muted-foreground">{copy.errorSelfLinkHint}</span>
        </div>
      )}

      {errKind === "conflict" && (
        <div role="alert" className="grid gap-1 rounded-card border border-destructive/30 bg-destructive-soft/50 p-3.5 text-xs">
          <span className="font-medium text-destructive">{copy.errorConflictTitle}</span>
          <span className="text-foreground wrap-anywhere">{errorMessage(connect.error)}</span>
          <span className="text-muted-foreground">{copy.errorConflictHint}</span>
        </div>
      )}

      {(errKind === "invalid_input" || errKind === "unknown") && <ErrorState error={connect.error} />}
    </SettingsDedicatedFormPage>
  );
}

export function RemoteNewPage() {
  useLocale();
  const search = useSearch({ strict: false }) as { url?: string };
  return <RemoteConnectForm initialURL={search.url} />;
}

export function RemoteConnectPage() {
  useLocale();
  const copy = useRemotesCopy();
  const { remoteID } = useParams({ strict: false }) as { remoteID: string };
  const search = useSearch({ strict: false }) as { mode?: "update-key" | "replace" };
  const isReplaceMode = search.mode === "replace";

  const detailQuery = useQuery(remoteDetailQuery(remoteID));
  const replacePreviewQuery = useQuery({
    queryKey: ["remotes", "replace-preview", remoteID],
    queryFn: () => previewRemoteReplace(remoteID),
    enabled: isReplaceMode && Boolean(detailQuery.data),
    retry: false,
    staleTime: 0,
    gcTime: 0,
  });

  if (detailQuery.error) {
    return (
      <SettingsDedicatedFormPage
        title={remoteID}
        crumbs={[{ label: copy.title, link: { to: "/admin/remotes" } }]}
      >
        <LoadError resource="remotes" error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />
      </SettingsDedicatedFormPage>
    );
  }

  if (detailQuery.isPending || (isReplaceMode && (replacePreviewQuery.isPending || replacePreviewQuery.isFetching))) {
    return (
      <SettingsDedicatedFormPage
        title={detailQuery.data ? remoteDisplayName(detailQuery.data) : remoteID}
        crumbs={[{ label: copy.title, link: { to: "/admin/remotes" } }]}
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
        title={copy.deviceNotFound}
        crumbs={[{ label: copy.title, link: { to: "/admin/remotes" } }]}
      >
        <div className="grid gap-3 rounded-card border border-border-subtle bg-card p-6 text-sm">
          <p className="text-muted-foreground">{copy.deviceNotFound}</p>
          <div>
            <Button variant="outline" size="sm" asChild>
              <Link to="/admin/remotes">{copy.backToRemotes}</Link>
            </Button>
          </div>
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  if (isReplaceMode && replacePreviewQuery.error) {
    return (
      <SettingsDedicatedFormPage
        title={remoteDisplayName(detailQuery.data)}
        crumbs={[
          { label: copy.title, link: { to: "/admin/remotes" } },
          {
            label: remoteDisplayName(detailQuery.data),
            link: { to: "/admin/remotes/$remoteID", params: { remoteID }, search: {} },
          },
        ]}
      >
        <LoadError resource="remotes" error={replacePreviewQuery.error} onRetry={() => void replacePreviewQuery.refetch()} />
      </SettingsDedicatedFormPage>
    );
  }

  return (
    <RemoteConnectForm
      key={`${detailQuery.data.id}:${isReplaceMode ? `replace:${replacePreviewQuery.dataUpdatedAt}` : "update"}`}
      remote={detailQuery.data}
      initialCandidate={isReplaceMode ? replacePreviewQuery.data : undefined}
    />
  );
}
