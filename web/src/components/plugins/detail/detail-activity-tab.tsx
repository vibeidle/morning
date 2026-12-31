import { useQuery } from "@tanstack/react-query";
import { AlertCircle, AlertTriangle, Code2, RotateCw, Square } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import {
  FilterPill,
  hookPointLabel,
  SegmentedControl,
} from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import {
  formatBytes,
  type PluginDetail,
  type PluginJob,
  type PluginService,
} from "@/lib/plugin-helpers";
import {
  pluginJobsQuery,
  pluginLogsQuery,
  pluginRuntimeQuery,
  pluginServicesQuery,
} from "@/lib/plugins";
import { cn, formatRelative } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

type ActivitySubview = "logs" | "hooks" | "services" | "jobs" | "events" | "http" | "kv";
type LogLevelFilter = "all" | "error" | "warn" | "info";

function shortTime(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  const z = (n: number) => String(n).padStart(2, "0");
  return `${z(d.getHours())}:${z(d.getMinutes())}:${z(d.getSeconds())}`;
}

function sanitizeLogSource(source: string): string {
  return source.replace(/^ui\.server:?/i, "view:").trim() || "plugin";
}

export function DetailActivityTab({
  detail,
  initialView,
  onOpenSource,
  onReload,
  onUndo,
  onRequestKillJob,
  onStopService,
  onRestartService,
  busyServiceName,
  reloading,
}: {
  detail: PluginDetail;
  initialView?: string;
  onOpenSource: (file: string) => void;
  onReload: () => void;
  onUndo: () => void;
  onRequestKillJob: (job: PluginJob) => void;
  onStopService?: (service: PluginService) => void | Promise<void>;
  onRestartService?: (service: PluginService) => void | Promise<void>;
  busyServiceName?: string | null;
  reloading?: boolean;
}) {
  const [subview, setSubview] = useState<ActivitySubview>(
    (initialView as ActivitySubview) || "logs",
  );
  const [logLevel, setLogLevel] = useState<LogLevelFilter>("all");
  const [logQueryText, setLogQueryText] = useState("");

  useEffect(() => {
    if (
      initialView === "logs" ||
      initialView === "hooks" ||
      initialView === "services" ||
      initialView === "jobs" ||
      initialView === "events" ||
      initialView === "http" ||
      initialView === "kv"
    ) {
      setSubview(initialView);
    }
  }, [initialView]);

  const logsQuery = useQuery(pluginLogsQuery(detail.name));
  const servicesQuery = useQuery(pluginServicesQuery());
  const jobsQuery = useQuery(pluginJobsQuery());
  const runtimeQuery = useQuery(pluginRuntimeQuery(detail.name));

  const hooks = detail.hooks ?? [];
  const pluginServices = useMemo(
    () => (servicesQuery.data ?? []).filter((s) => s.package === detail.name),
    [servicesQuery.data, detail.name],
  );
  const pluginJobs = useMemo(
    () => (jobsQuery.data ?? []).filter((j) => j.package === detail.name),
    [jobsQuery.data, detail.name],
  );
  const events = runtimeQuery.data?.events ?? [];
  const httpRecords = runtimeQuery.data?.http ?? [];
  const kvEntries = runtimeQuery.data?.kv ?? [];

  const availableViews = useMemo(() => {
    const list: { value: ActivitySubview; dot?: "danger" | "warning" | "success" }[] = [
      { value: "logs" },
    ];
    if (hooks.length > 0) {
      list.push({
        value: "hooks",
        dot: hooks.some((h) => h.failures > 0 || Boolean(h.lastError)) ? "danger" : undefined,
      });
    }
    if (pluginServices.length > 0 || detail.permissions?.includes("exec")) {
      const hasFailed = pluginServices.some((s) => s.phase === "failed");
      const hasWarn = pluginServices.some((s) => s.digestMismatch || s.phase === "restarting");
      const hasActive = pluginServices.some((s) => s.phase === "running" || s.phase === "starting");
      list.push({
        value: "services",
        dot: hasFailed ? "danger" : hasWarn ? "warning" : hasActive ? "success" : undefined,
      });
    }
    if (pluginJobs.length > 0 || detail.permissions?.includes("exec")) {
      list.push({
        value: "jobs",
        dot: pluginJobs.some((j) => j.status === "running") ? "success" : undefined,
      });
    }
    if (events.length > 0 || detail.permissions?.includes("events.write")) {
      list.push({ value: "events" });
    }
    if (httpRecords.length > 0 || detail.permissions?.includes("net")) {
      list.push({ value: "http" });
    }
    if (kvEntries.length > 0) {
      list.push({ value: "kv" });
    }
    return list;
  }, [hooks, pluginServices, pluginJobs, events.length, httpRecords.length, kvEntries.length, detail.permissions]);

  const subviewLabel = (v: ActivitySubview): string => {
    switch (v) {
      case "logs": return pt("ActivityTabLogs");
      case "hooks": return pt("ActivityTabHooks");
      case "services": return pt("ActivityTabServices");
      case "jobs": return pt("ActivityTabJobs");
      case "events": return pt("ActivityTabEvents");
      case "http": return pt("ActivityTabHttp");
      case "kv": return pt("ActivityTabKv");
    }
  };

  const activeView: ActivitySubview = availableViews.some((v) => v.value === subview)
    ? subview
    : "logs";

  const rawLogs = logsQuery.data ?? [];
  const filteredLogs = useMemo(() => {
    const text = logQueryText.trim().toLowerCase();
    return rawLogs.filter((entry) => {
      if (logLevel !== "all" && entry.level !== logLevel) return false;
      if (!text) return true;
      return `${entry.message} ${entry.source}`.toLowerCase().includes(text);
    });
  }, [rawLogs, logLevel, logQueryText]);

  const levelCounts = useMemo(
    () => ({
      all: rawLogs.length,
      error: rawLogs.filter((l) => l.level === "error").length,
      warn: rawLogs.filter((l) => l.level === "warn").length,
      info: rawLogs.filter((l) => l.level === "info").length,
    }),
    [rawLogs],
  );

  return (
    <div className="grid gap-7">
      {detail.viewError && (
        <section role="alert" className="grid gap-2.5">
          <h2 className="flex items-center gap-2 text-sm font-semibold text-destructive">
            <AlertCircle className="size-4 shrink-0" aria-hidden />
            {pt("ActivityViewErrorTitle")}
          </h2>
          <div className="overflow-hidden rounded-card border border-destructive bg-card">
            <div className="bg-destructive-soft px-4 py-2.5 font-mono text-xs font-semibold text-destructive wrap-anywhere">
              {detail.viewError}
            </div>
            <div className="flex flex-wrap items-center gap-2 px-4 py-3">
              <span className="flex-1 text-xs text-muted-foreground">
                {pt("ActivityViewErrorFallbackNote")}
              </span>
              {detail.canUndo && (
                <Button size="sm" variant="ghost" onClick={onUndo}>
                  {pt("UndoLastEdit")}
                </Button>
              )}
              <Button size="sm" variant="outline" disabled={reloading} onClick={onReload}>
                {pt("Reload")}
              </Button>
            </div>
          </div>
        </section>
      )}

      <section className="grid gap-3">
        <div className="flex flex-wrap items-center gap-2">
          {availableViews.length > 1 && (
            <SegmentedControl<ActivitySubview>
              ariaLabel={pt("TabActivity")}
              value={activeView}
              onChange={setSubview}
              options={availableViews.map((v) => ({ ...v, label: subviewLabel(v.value) }))}
            />
          )}

          <span className="flex-1" />

          {activeView === "logs" && (
            <>
              <div className="flex flex-wrap items-center gap-0.5" role="group" aria-label={pt("ActivityTabLogs")}>
                {(
                  [
                    ["all", pt("All"), levelCounts.all],
                    ["error", "error", levelCounts.error],
                    ["warn", "warn", levelCounts.warn],
                    ["info", "info", levelCounts.info],
                  ] as const
                ).map(([key, label, count]) => (
                  <FilterPill
                    key={key}
                    active={logLevel === key}
                    count={count}
                    onClick={() => setLogLevel(key)}
                  >
                    {label}
                  </FilterPill>
                ))}
              </div>
              <Input
                type="search"
                aria-label={pt("ActivityLogSearchPlaceholder")}
                placeholder={pt("ActivityLogSearchPlaceholder")}
                value={logQueryText}
                onChange={(e) => setLogQueryText(e.target.value)}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                autoComplete="off"
                className="h-7 w-[200px] text-xs"
              />
            </>
          )}
        </div>

        {activeView === "logs" && (
          logsQuery.isPending ? (
            <Skeleton className="h-40 rounded-card" />
          ) : logsQuery.isError ? (
            <LoadError resource="plugins" error={logsQuery.error} onRetry={() => void logsQuery.refetch()} />
          ) : (
            <div
              role="log"
              className="overflow-hidden rounded-card border border-border bg-card py-2 font-mono text-xs leading-[1.7]"
            >
              {filteredLogs.length === 0 ? (
                <div className="px-4 py-6 text-center font-sans text-sm text-muted-foreground">
                  {rawLogs.length > 0 ? pt("ActivityLogNoMatch") : pt("ActivityLogEmpty")}
                </div>
              ) : (
                filteredLogs.map((entry) => (
                  <div
                    key={entry.seq}
                    className={cn(
                      "grid grid-cols-[72px_52px_140px_minmax(0,1fr)] gap-3 px-4 py-0.5",
                      entry.level === "error" && "bg-destructive-soft",
                    )}
                  >
                    <span className="text-muted-foreground">{shortTime(entry.timestamp)}</span>
                    <span
                      className={cn(
                        entry.level === "error"
                          ? "font-semibold text-destructive"
                          : entry.level === "warn"
                            ? "font-semibold text-warning"
                            : "text-muted-foreground",
                      )}
                    >
                      {entry.level}
                    </span>
                    <span title={sanitizeLogSource(entry.source)} className="truncate text-muted-foreground">
                      {sanitizeLogSource(entry.source)}
                    </span>
                    <span className="text-foreground wrap-anywhere">{entry.message}</span>
                  </div>
                ))
              )}
            </div>
          )
        )}

        {activeView === "hooks" && (
          <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
            {hooks.map((h) => {
              const relatedLogs = rawLogs.filter((l) => l.source === "hook" && l.frame === h.point).slice(-3);
              return (
                <section key={`${h.point}:${h.script}`} className="grid gap-3 px-5 py-4">
                  <div className="flex flex-wrap items-center gap-x-8 gap-y-3">
                    <div className="min-w-[220px] flex-1">
                      <div className="flex items-center gap-2">
                        <h3 className="text-sm font-semibold text-foreground">{hookPointLabel(h.point)}</h3>
                        {Boolean(h.lastError) && (
                          <span className="size-1.5 rounded-full bg-destructive" title={pt("HookErrorsDot")} />
                        )}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-2.5">
                        <button
                          type="button"
                          title={pt("ViewSource")}
                          onClick={() => onOpenSource(h.script)}
                          className="inline-flex max-w-full items-center gap-1.5 rounded-[5px] bg-muted px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-active"
                        >
                          <Code2 className="size-3 shrink-0 text-faint" aria-hidden />
                          <span className="truncate">{h.script}</span>
                        </button>
                        <span className="font-mono text-xs text-muted-foreground">{h.point}</span>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-6">
                      <div className="grid min-w-[56px] gap-0.5">
                        <span className="text-xs text-muted-foreground">{pt("HookCalls")}</span>
                        <span className="text-sm font-medium tabular text-foreground">{h.calls}</span>
                      </div>
                      <div className="grid min-w-[56px] gap-0.5">
                        <span className="text-xs text-muted-foreground">{pt("HookAvgMs")}</span>
                        <span className="text-sm font-medium tabular text-foreground">{Math.round(h.avgMs)} ms</span>
                      </div>
                      <div className="grid min-w-[56px] gap-0.5">
                        <span className="text-xs text-muted-foreground">{pt("HookMaxMs")}</span>
                        <span className="text-sm font-medium tabular text-foreground">{Math.round(h.maxMs)} ms</span>
                      </div>
                      <div className="grid min-w-[56px] gap-0.5">
                        <span className="text-xs text-muted-foreground">{pt("HookFailures")}</span>
                        <span
                          className={cn(
                            "text-sm font-medium tabular",
                            h.failures > 0 ? "text-destructive" : "text-foreground",
                          )}
                        >
                          {h.failures}
                        </span>
                      </div>
                    </div>
                  </div>

                  {h.lastError && (
                    <div className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive wrap-anywhere">
                      {h.lastError}
                    </div>
                  )}

                  {relatedLogs.length > 0 && (
                    <div className="grid gap-0.5 font-mono text-xs leading-relaxed">
                      {relatedLogs.map((l) => (
                        <div key={l.seq} className="grid grid-cols-[72px_52px_minmax(0,1fr)] gap-3">
                          <span className="text-muted-foreground">{shortTime(l.timestamp)}</span>
                          <span className={l.level === "error" ? "font-semibold text-destructive" : "text-muted-foreground"}>
                            {l.level}
                          </span>
                          <span className="text-foreground wrap-anywhere">{l.message}</span>
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              );
            })}
          </div>
        )}

        {activeView === "services" && (
          servicesQuery.isPending ? (
            <Skeleton className="h-32 rounded-card" />
          ) : servicesQuery.isError ? (
            <LoadError resource="plugins" error={servicesQuery.error} onRetry={() => void servicesQuery.refetch()} />
          ) : pluginServices.length === 0 ? (
            <div className="rounded-card border border-border bg-card px-4 py-6 text-center text-sm text-muted-foreground">
              {pt("ServicesEmpty")}
            </div>
          ) : (
            <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
              {pluginServices.map((svc) => {
                const phaseLabel =
                  svc.phase === "running"
                    ? pt("ServicePhaseRunning")
                    : svc.phase === "starting"
                      ? pt("ServicePhaseStarting")
                      : svc.phase === "restarting"
                        ? pt("ServicePhaseRestarting")
                        : svc.phase === "failed"
                          ? pt("ServicePhaseFailed")
                          : pt("ServicePhaseStopped");
                const dotClass =
                  svc.phase === "running"
                    ? "bg-success"
                    : svc.phase === "starting" || svc.phase === "restarting"
                      ? "bg-warning animate-pulse"
                      : svc.phase === "failed"
                        ? "bg-destructive"
                        : "bg-faint";
                const desiredLabel =
                  svc.desiredState === "running"
                    ? pt("ServiceDesiredRunning")
                    : pt("ServiceDesiredStopped");
                const canStop =
                  svc.phase === "running" ||
                  svc.phase === "starting" ||
                  svc.phase === "restarting" ||
                  svc.desiredState === "running";
                const isBusy = busyServiceName === svc.name;
                return (
                  <section key={svc.name} className="grid gap-3 px-5 py-4">
                    <div className="flex flex-wrap items-start gap-x-6 gap-y-3">
                      <div className="min-w-[220px] flex-1">
                        <div className="flex flex-wrap items-center gap-2.5">
                          <h3 className="font-mono text-sm font-semibold text-foreground">{svc.name}</h3>
                          <span className="inline-flex items-center gap-1.5 text-xs font-medium text-foreground">
                            <span className={cn("size-1.5 rounded-full", dotClass)} />
                            {phaseLabel}
                          </span>
                          <span className="text-xs text-muted-foreground">{desiredLabel}</span>
                        </div>
                        <div className="mt-1 font-mono text-xs text-muted-foreground wrap-anywhere">
                          {svc.argv.join(" ")}
                        </div>
                        {svc.cwd && (
                          <div className="mt-0.5 font-mono text-xs text-muted-foreground wrap-anywhere">
                            cwd: {svc.cwd}
                          </div>
                        )}
                      </div>

                      <div className="flex flex-wrap items-center gap-5">
                        <div className="grid min-w-[56px] gap-0.5">
                          <span className="text-xs text-muted-foreground">{pt("ServicesColRestarts")}</span>
                          <span
                            className={cn(
                              "text-sm font-medium tabular",
                              svc.restartCount > 0 ? "text-warning" : "text-foreground",
                            )}
                          >
                            {svc.restartCount}
                          </span>
                        </div>
                        <div className="grid min-w-[84px] gap-0.5">
                          <span className="text-xs text-muted-foreground">{pt("ServicesColStarted")}</span>
                          <span className="text-xs tabular text-muted-foreground">
                            {svc.startedAt ? formatRelative(svc.startedAt) || shortTime(svc.startedAt) : "—"}
                          </span>
                        </div>
                        <div className="flex items-center gap-2">
                          {canStop && onStopService && (
                            <Button
                              size="sm"
                              variant="outline"
                              disabled={isBusy}
                              onClick={() => void onStopService(svc)}
                            >
                              <Square className="size-3" />
                              {pt("StopService")}
                            </Button>
                          )}
                          {onRestartService && (
                            <Button
                              size="sm"
                              variant="outline"
                              disabled={isBusy || !detail.enabled}
                              onClick={() => void onRestartService(svc)}
                            >
                              <RotateCw className="size-3" />
                              {pt("RestartService")}
                            </Button>
                          )}
                        </div>
                      </div>
                    </div>

                    {svc.digestMismatch && (
                      <div
                        role="alert"
                        className="flex items-center gap-2 rounded-control bg-warning-soft px-3 py-2 text-xs text-warning"
                      >
                        <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
                        <span className="wrap-anywhere">{pt("ServiceDigestMismatch")}</span>
                      </div>
                    )}

                    {svc.failure && (
                      <div
                        role="alert"
                        className="rounded-control bg-destructive-soft px-3 py-2 font-mono text-xs text-destructive wrap-anywhere"
                      >
                        {svc.failure}
                      </div>
                    )}
                  </section>
                );
              })}
            </div>
          )
        )}

        {activeView === "jobs" && (
          <div className="relative overflow-x-auto rounded-card border border-border bg-card">
            <table className="w-full min-w-[600px] table-fixed border-separate border-spacing-0 text-sm">
              <thead>
                <tr>
                  <th scope="col" className="h-8 w-[38%] border-b border-border px-4 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("JobsColJob")}
                  </th>
                  <th scope="col" className="h-8 w-[22%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("JobsColStatus")}
                  </th>
                  <th scope="col" className="h-8 w-[24%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("JobsColStarted")}
                  </th>
                  <th scope="col" className="h-8 w-[16%] border-b border-border px-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground">
                    {pt("JobsColAction")}
                  </th>
                </tr>
              </thead>
              <tbody>
                {pluginJobs.map((job) => {
                  const statusLabel =
                    job.status === "running"
                      ? pt("JobRunning")
                      : job.status === "exited"
                        ? pt("JobExited")
                        : job.status === "killed"
                          ? pt("JobKilled")
                          : pt("JobFailed");
                  const dotClass =
                    job.status === "running"
                      ? "bg-success animate-pulse"
                      : job.status === "failed_to_start"
                        ? "bg-destructive"
                        : job.status === "killed"
                          ? "bg-warning"
                          : "bg-faint";
                  return (
                    <tr key={job.jobID}>
                      <td className="border-b border-border-subtle px-4 py-2.5">
                        <span className="font-medium text-foreground">{job.argv.join(" ")}</span>{" "}
                        <span className="font-mono text-xs text-muted-foreground">{job.jobID.slice(0, 8)}</span>
                      </td>
                      <td className="border-b border-border-subtle px-2.5 py-2.5">
                        <span className="inline-flex items-center gap-2 text-sm text-foreground">
                          <span className={cn("size-1.5 rounded-full", dotClass)} />
                          {statusLabel}
                        </span>
                      </td>
                      <td className="border-b border-border-subtle px-2.5 py-2.5 text-xs tabular text-muted-foreground">
                        {formatRelative(job.startedAt) || shortTime(job.startedAt)}
                      </td>
                      <td className="border-b border-border-subtle px-2.5 py-2.5">
                        {job.status === "running" && (
                          <Button size="sm" variant="outline" onClick={() => onRequestKillJob(job)}>
                            <Square className="size-3" />
                            {pt("KillJob")}
                          </Button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        {activeView === "events" && (
          <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
            {events.length === 0 ? (
              <div className="px-4 py-6 text-center text-sm text-muted-foreground">{pt("ActivityEventsEmpty")}</div>
            ) : (
              events.map((ev) => (
                <div key={ev.sequence} className="flex flex-wrap items-center gap-3 px-4 py-2.5 text-sm">
                  <span className="size-1.5 shrink-0 rounded-full bg-success" aria-hidden />
                  <div className="min-w-[240px] flex-1 wrap-anywhere">
                    <div className="font-mono text-xs text-foreground">{ev.type}</div>
                    <div className="truncate font-mono text-xs text-muted-foreground">
                      {typeof ev.data === "string" ? ev.data : JSON.stringify(ev.data)}
                    </div>
                  </div>
                  <span className="text-xs tabular text-muted-foreground">depth {ev.depth}</span>
                  <span className="w-[104px] shrink-0 text-right text-xs tabular text-muted-foreground">
                    {formatRelative(ev.time) || shortTime(ev.time)}
                  </span>
                </div>
              ))
            )}
          </div>
        )}

        {activeView === "http" && (
          <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
            {httpRecords.length === 0 ? (
              <div className="px-4 py-6 text-center text-sm text-muted-foreground">{pt("ActivityHttpEmpty")}</div>
            ) : (
              httpRecords.map((rec) => (
                <div key={rec.seq} className="flex flex-wrap items-center gap-3 px-4 py-2.5 text-sm">
                  <span
                    className={cn(
                      "size-1.5 shrink-0 rounded-full",
                      rec.ok && rec.status >= 200 && rec.status < 400 ? "bg-success" : "bg-destructive",
                    )}
                    aria-hidden
                  />
                  <div className="min-w-[240px] flex-1 wrap-anywhere">
                    <div className="font-mono text-xs text-foreground">
                      {rec.method} {rec.url}
                    </div>
                    <div className="text-xs text-muted-foreground">
                      {rec.errorMessage || formatBytes(rec.responseBytes)}
                    </div>
                  </div>
                  <span className="text-xs tabular text-muted-foreground">
                    {rec.status ? rec.status : pt("ActivityHttpNoResponse")} · {rec.durationMs} ms
                  </span>
                  <span className="w-[104px] shrink-0 text-right text-xs tabular text-muted-foreground">
                    {formatRelative(rec.timestamp) || shortTime(rec.timestamp)}
                  </span>
                </div>
              ))
            )}
          </div>
        )}

        {activeView === "kv" && (
          <div className="divide-y divide-border-subtle rounded-card border border-border bg-card">
            {kvEntries.length === 0 ? (
              <div className="px-4 py-6 text-center text-sm text-muted-foreground">{pt("ActivityKvEmpty")}</div>
            ) : (
              kvEntries.map((entry) => (
                <div key={entry.key} className="flex flex-wrap items-center gap-3 px-4 py-2.5 text-sm">
                  <span className="size-1.5 shrink-0 rounded-full bg-faint" aria-hidden />
                  <div className="min-w-[240px] flex-1 wrap-anywhere">
                    <div className="font-mono text-xs text-foreground">{entry.key}</div>
                    <div className="truncate text-xs text-muted-foreground">
                      {pt("ActivityKvShared")}
                      {entry.valuePreview ? ` · ${entry.valuePreview}` : ""}
                    </div>
                  </div>
                  <span className="text-xs tabular text-muted-foreground">
                    {formatMessage(pt("ActivityKvRev"), { rev: entry.revision })} · {formatBytes(entry.valueBytes)}
                  </span>
                  <span className="w-[104px] shrink-0 text-right text-xs tabular text-muted-foreground">
                    {formatRelative(entry.updatedAt) || shortTime(entry.updatedAt)}
                  </span>
                </div>
              ))
            )}
          </div>
        )}
      </section>
    </div>
  );
}
