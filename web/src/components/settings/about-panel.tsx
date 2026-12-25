import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, FolderOpen } from "lucide-react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { SettingsGroup, SettingsRow, useSystemText } from "@/components/settings/general-panel";
import { Button } from "@/components/ui/button";
import { Badge, ErrorState, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { adminKeys, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import {
  checkDesktopUpdate,
  desktopUpdateState,
  hasLocalAdministrator,
  openAPIDocs,
  openLogFolder,
  restartDesktopToUpdate,
} from "@/lib/bridge";
import { morningQuery } from "@/lib/instance";
import { formatMessage } from "@/locales/format-message";

const githubURL = "https://github.com/vibeidle/morning";
const releasesURL = "https://github.com/vibeidle/morning/releases";
const issuesURL = "https://github.com/vibeidle/morning/issues";

function DesktopUpdatesRow() {
  const copy = useSystemText();
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: adminKeys.desktopUpdateState(),
    queryFn: async () => (await desktopUpdateState()) ?? null,
    retry: false,
    refetchOnWindowFocus: true,
    refetchInterval: (q) => (q.state.data?.status === "checking" || q.state.data?.status === "installing" ? 1500 : false),
  });
  const check = useMutation({
    mutationFn: async () => {
      const result = await checkDesktopUpdate();
      if (!result) throw new Error(copy.updatesCheckFailed);
      return result;
    },
    onSuccess: (state) => {
      queryClient.setQueryData(adminKeys.desktopUpdateState(), state);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });
  const restart = useMutation({
    mutationFn: async () => {
      await restartDesktopToUpdate();
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const state = query.data;
  const busy = check.isPending || state?.status === "checking" || state?.status === "installing";
  const supported = state?.supported === true;
  const description = state && !state.supported ? copy.updatesUnsupported : copy.updatesDesktopHint;

  let statusBadge: React.ReactNode = null;
  if (busy) {
    statusBadge = (
      <Badge tone="neutral">
        {state?.status === "installing" && state.latestVersion
          ? formatMessage(copy.updatesInstalling, { version: state.latestVersion })
          : copy.updatesChecking}
      </Badge>
    );
  } else if (state?.status === "up_to_date") {
    statusBadge = <Badge tone="success">{copy.updatesUpToDate}</Badge>;
  } else if (state?.status === "ready_to_restart") {
    statusBadge = (
      <Badge tone="success">
        {formatMessage(copy.updatesReadyToRestart, { version: state.latestVersion ?? "" })}
      </Badge>
    );
  }

  return (
    <SettingsRow
      title={copy.updates}
      description={description}
      control={
        <>
          {statusBadge}
          {state?.canRestart && (
            <Button
              size="sm"
              disabled={restart.isPending}
              onClick={() => restart.mutate()}
            >
              {restart.isPending && <Spinner className="size-4" />}
              {copy.restartToUpdate}
            </Button>
          )}
          <Button
            variant="outline"
            size="sm"
            disabled={!supported || busy || Boolean(state?.canRestart)}
            onClick={() => check.mutate()}
          >
            {busy && <Spinner className="size-4" />}
            {copy.checkForUpdates}
          </Button>
        </>
      }
    >
      {state?.status === "error" && (
        <p role="alert" className="text-xs text-destructive">
          {state.error || copy.updatesCheckFailed}
        </p>
      )}
      {query.error && <LoadError resource="settings" error={query.error} onRetry={() => query.refetch()} />}
    </SettingsRow>
  );
}

function ServerUpdatesRow() {
  const copy = useSystemText();
  const check = useMutation({
    mutationFn: () => unwrap<Schemas["http.SystemUpdateCheckResp"]>(client.POST("/api/v1/system/update-check")),
    onError: (err) => toast.error(errorMessage(err)),
  });

  const result = check.data;
  const releaseHref = result?.releaseURL || releasesURL;

  return (
    <SettingsRow
      title={copy.updates}
      description={copy.updatesServerHint}
      control={
        <>
          {check.isPending && <Badge tone="neutral">{copy.updatesChecking}</Badge>}
          {!check.isPending && result && !result.updateAvailable && (
            <Badge tone="success">{copy.updatesUpToDate}</Badge>
          )}
          {!check.isPending && result?.updateAvailable && (
            <>
              <Badge tone="primary">
                {formatMessage(copy.updatesAvailable, { version: result.latestVersion ?? "" })}
              </Badge>
              <Button variant="outline" size="sm" asChild>
                <a href={releaseHref} target="_blank" rel="noreferrer">
                  <ExternalLink aria-hidden />
                  {copy.viewRelease}
                </a>
              </Button>
            </>
          )}
          <Button
            variant="outline"
            size="sm"
            disabled={check.isPending}
            onClick={() => check.mutate()}
          >
            {check.isPending && <Spinner className="size-4" />}
            {copy.checkForUpdates}
          </Button>
        </>
      }
    >
      {check.error && <ErrorState error={check.error} />}
    </SettingsRow>
  );
}

export function AboutSettingsPanel() {
  const copy = useSystemText();
  const appWindow = hasLocalAdministrator();
  const settings = useQuery(adminSettingsQuery());
  const instance = useQuery(morningQuery);

  return (
    <div className="grid gap-4">
      {settings.data?.restartRequired && (
        <div role="status" className="rounded-card border border-warning/30 bg-warning/10 px-4 py-3 text-sm">
          {copy.restartRequired}
        </div>
      )}
      <SettingsGroup>
        <SettingsRow
          title={copy.version}
          description={copy.aboutVersionHint}
          control={settings.error ? (
            <LoadError resource="settings" error={settings.error} onRetry={() => settings.refetch()} />
          ) : settings.data ? (
            <span className="font-mono text-sm text-foreground">{settings.data.version}</span>
          ) : (
            <Skeleton className="h-5 w-20" />
          )}
        />
        <SettingsRow
          title={copy.instanceID}
          description={copy.aboutInstanceHint}
          control={instance.error ? (
            <LoadError resource="instance" error={instance.error} onRetry={() => instance.refetch()} />
          ) : instance.data ? (
            <div className="inline-flex items-center gap-1 rounded-control border bg-muted/60 px-2 py-0.5 text-xs">
              <code className="font-mono text-foreground">{instance.data.id}</code>
              <CopyButton value={instance.data.id} label={copy.copyInstanceID} className="size-6" />
            </div>
          ) : (
            <Skeleton className="h-6 w-36" />
          )}
        />
        {appWindow ? <DesktopUpdatesRow /> : <ServerUpdatesRow />}
      </SettingsGroup>

      <SettingsGroup>
        <SettingsRow
          title={copy.links}
          description={copy.linksHint}
          control={
            <>
              <Button variant="outline" size="sm" asChild>
                <a href={githubURL} target="_blank" rel="noreferrer">
                  <ExternalLink aria-hidden />
                  {copy.githubRepo}
                </a>
              </Button>
              <Button variant="outline" size="sm" asChild>
                <a href={releasesURL} target="_blank" rel="noreferrer">
                  <ExternalLink aria-hidden />
                  {copy.githubReleases}
                </a>
              </Button>
              <Button variant="outline" size="sm" asChild>
                <a href={issuesURL} target="_blank" rel="noreferrer">
                  <ExternalLink aria-hidden />
                  {copy.githubIssues}
                </a>
              </Button>
            </>
          }
        />
        <SettingsRow
          title={copy.apiDocs}
          description={copy.apiDocsHint}
          control={appWindow ? (
            <Button
              variant="outline"
              size="sm"
              onClick={() => { void openAPIDocs()?.catch((error: unknown) => toast.error(errorMessage(error))); }}
            >
              <ExternalLink aria-hidden />
              {copy.openAPIDocs}
            </Button>
          ) : (
            <Button variant="outline" size="sm" asChild>
              <a href="/docs" target="_blank" rel="noreferrer">
                <ExternalLink aria-hidden />
                {copy.openAPIDocs}
              </a>
            </Button>
          )}
        />
        {appWindow && (
          <SettingsRow
            title={copy.openLogFolder}
            description={copy.logFolderHint}
            control={
              <Button
                variant="outline"
                size="sm"
                onClick={() => { void openLogFolder()?.catch((error: unknown) => toast.error(errorMessage(error))); }}
              >
                <FolderOpen aria-hidden />
                {copy.openLogFolder}
              </Button>
            }
          />
        )}
      </SettingsGroup>
    </div>
  );
}
