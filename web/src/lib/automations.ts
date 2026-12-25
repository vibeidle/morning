import { automationsText } from "@/locales/automations";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { liveCopy } from "@/locales/operations-copy";
import { workbenchText } from "@/locales/workbench";
import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { toast } from "sonner";
import { client, errorMessage, unwrap, type Automation, type Run } from "./api";
import { functionLabel, runKeys } from "./runs";
import { listPackages } from "./workspace";

export const automationKeys = {
  all: () => ["automations"] as const,
  list: () => ["automations", "list"] as const,
  flatList: () => ["automations", "flat"] as const,
  detail: (automationID: string) => ["automation", automationID] as const,
  functions: () => ["automation-functions"] as const,
};

export function automationDetailQuery(automationID: string) {
  return queryOptions({
    queryKey: automationKeys.detail(automationID),
    queryFn: () => unwrap<Automation>(client.GET("/api/v1/automations/{automationID}", { params: { path: { automationID } } })),
  });
}

export function automationFunctionsQuery() {
  return queryOptions({
    queryKey: automationKeys.functions(),
    queryFn: listPackages,
  });
}

/** useRecentStartWindow keeps a short active polling window right after manually starting a Run. */
export function useRecentStartWindow(durationMs = 15_000) {
  const [until, setUntil] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (until <= Date.now()) return;
    const remaining = until - Date.now();
    const timer = window.setTimeout(() => setNow(Date.now()), remaining + 50);
    return () => window.clearTimeout(timer);
  }, [until]);
  return {
    active: until > now,
    markStarted: () => {
      const current = Date.now();
      setNow(current);
      setUntil(current + durationMs);
    },
  };
}

/**
 * useStartRun freezes the automation configuration and admits a Run. Success only means the Run was
 * accepted; progress and results are read from the Run itself.
 */
export function useStartRun() {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  return useMutation({
    mutationFn: (automationID: string) => unwrap<Run>(client.POST("/api/v1/automations/{automationID}/runs", { params: { path: { automationID } } })),
    onSuccess: (run) => {
      toast.success(liveCopy(() => automationsText.runStarted), { action: { label: liveCopy(() => automationsText.view), onClick: () => void navigate({ to: "/runs/$runID", params: { runID: run.id } }) } });
      void queryClient.invalidateQueries({ queryKey: runKeys.all() });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });
}

export function actionKindLabel(kind?: string): string {
  switch (kind) {
    case "script":
      return automationsText.actionKindScript;
    case "agent":
      return automationsText.actionKindAgent;
    case "tool":
      return automationsText.actionKindFunction;
    default:
      return kind ?? "";
  }
}

export type RuleFilter = "all" | "reactive" | "scheduled" | "once" | "inactive";
export type RuleSourceFilter = "all" | "plugin" | "custom";
export type PermissionMode = "read_only" | "standard" | "full_access";
export type PermissionModeFilter = "" | PermissionMode;

export function normalizeRuleSourceFilter(raw?: string): RuleSourceFilter {
  if (raw === "plugin" || raw === "custom") return raw;
  return "all";
}

export function ruleMatchesSource(task: Automation, source: RuleSourceFilter): boolean {
  if (source === "plugin") return Boolean(task.ownerPlugin);
  if (source === "custom") return !task.ownerPlugin;
  return true;
}

export function eventSourceUnavailableText(
  task: Pick<Automation, "eventSourceUnavailableReason" | "eventSourceUnavailablePartial">,
): string {
  const reason = task.eventSourceUnavailableReason;
  if (!reason) return "";
  if (task.eventSourceUnavailablePartial) return workbenchText.rulesEventGapPartial;
  switch (reason) {
    case "not_installed":
      return workbenchText.rulesEventGapNotInstalled;
    case "disabled":
      return workbenchText.rulesEventGapDisabled;
    case "not_emitted":
      return workbenchText.rulesEventGapNotEmitted;
    default:
      return "";
  }
}

export function permissionModeLabel(mode: PermissionMode): string {
  switch (mode) {
    case "read_only":
      return workbenchText.permReadOnly;
    case "full_access":
      return workbenchText.permFullAccess;
    default:
      return workbenchText.permStandard;
  }
}

export type PermissionTierSpec = {
  mode: PermissionMode;
  label: string;
  badge?: string;
  allow: string;
  block: string;
  warning?: string;
};

/** Exact three-tier permission matrix copy (SPEC §3.3 & §5.6.3), localized per render. */
export function getPermissionTierSpecs(): readonly PermissionTierSpec[] {
  return [
    {
      mode: "read_only",
      label: workbenchText.permReadOnly,
      allow: workbenchText.permReadOnlyAllow,
      block: workbenchText.permReadOnlyBlock,
    },
    {
      mode: "standard",
      label: workbenchText.permStandard,
      badge: workbenchText.permBadgeRecommended,
      allow: workbenchText.permStandardAllow,
      block: workbenchText.permStandardBlock,
    },
    {
      mode: "full_access",
      label: workbenchText.permFullAccess,
      badge: workbenchText.permBadgeHighRisk,
      allow: workbenchText.permFullAccessAllow,
      block: "—",
      warning: workbenchText.permFullAccessWarning,
    },
  ];
}

export function normalizePermissionMode(raw?: string): PermissionMode {
  if (raw === "read_only" || raw === "full_access") return raw;
  return "standard";
}

export function normalizePermissionModeFilter(raw?: string): PermissionModeFilter {
  if (raw === "read_only" || raw === "standard" || raw === "full_access") return raw;
  return "";
}

export function isReactiveTrigger(trigger: Automation["trigger"]): boolean {
  return trigger === "message" || trigger === "event";
}

export function isScheduledTrigger(trigger: Automation["trigger"]): boolean {
  return trigger === "cron" || trigger === "interval";
}

/** Strictly classify one-time follow-ups by trigger === "once", never by dedupKey. */
export function isOnceTrigger(trigger: Automation["trigger"]): boolean {
  return trigger === "once";
}

/** A once rule is completed strictly when onceConsumedAt is recorded. */
export function isCompletedOnceRule(task: Automation): boolean {
  return isOnceTrigger(task.trigger) && !task.enabled && !task.scheduleError && Boolean(task.onceConsumedAt);
}

export function isInactiveRule(task: Automation): boolean {
  return Boolean(task.suspended) || Boolean(task.scheduleError) || (task.trigger !== "manual" && !task.enabled);
}

export function matchesRuleFilter(task: Automation, filter: RuleFilter): boolean {
  switch (filter) {
    case "all":
      return true;
    case "reactive":
      return isReactiveTrigger(task.trigger);
    case "scheduled":
      return isScheduledTrigger(task.trigger);
    case "once":
      return isOnceTrigger(task.trigger) && task.enabled;
    case "inactive":
      return isInactiveRule(task);
  }
}

export function normalizeRuleFilter(raw?: string): RuleFilter {
  if (raw === "reactive" || raw === "scheduled" || raw === "once" || raw === "inactive") return raw;
  return "all";
}

export function actionSummaryText(task: Automation, owners: Map<string, string>): string {
  const kind = task.action.kind || "tool";
  if (kind === "script") {
    return task.action.scriptPath?.trim() || automationsText.scriptSourceInline;
  }
  if (kind === "agent") {
    const firstLine = formatPromptPlainText((task.action.prompt ?? "").trim()).split(/\r?\n/)[0] ?? "";
    return firstLine.length > 60 ? `${firstLine.slice(0, 60)}…` : firstLine;
  }
  const qualified = task.action.tool || "";
  return functionLabel(qualified, owners.get(qualified));
}

export function ruleMatchesQuery(task: Automation, query: string, owners: Map<string, string>): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const summary = actionSummaryText(task, owners);
  return (
    task.name.toLowerCase().includes(q) ||
    (task.ownerPlugin ?? "").toLowerCase().includes(q) ||
    (task.events ?? []).some((ev) => ev.toLowerCase().includes(q)) ||
    (task.action.tool ?? "").toLowerCase().includes(q) ||
    (task.action.scriptPath ?? "").toLowerCase().includes(q) ||
    (task.action.prompt ?? "").toLowerCase().includes(q) ||
    (task.dedupKey ?? "").toLowerCase().includes(q) ||
    summary.toLowerCase().includes(q)
  );
}

export function ruleMatchesBot(task: Automation, botFilter: string): boolean {
  if (!botFilter) return true;
  if (botFilter === "__standalone__") return !task.botID;
  return task.botID === botFilter;
}

export function ruleMatchesPermission(task: Automation, permFilter: PermissionModeFilter): boolean {
  if (!permFilter) return true;
  return normalizePermissionMode(task.permissionMode) === permFilter;
}

/**
 * orderFilteredAutomations produces the canonical display / keyboard / detail-stepper order:
 * under "inactive", paused/errored rules appear before consumed one-time rules.
 */
export function orderFilteredAutomations(items: Automation[], filter: RuleFilter): Automation[] {
  if (filter !== "inactive") return items;
  const otherInactive: Automation[] = [];
  const completedOnce: Automation[] = [];
  for (const item of items) {
    if (isCompletedOnceRule(item)) {
      completedOnce.push(item);
    } else {
      otherInactive.push(item);
    }
  }
  return [...otherInactive, ...completedOnce];
}

export function countRulesByFilters(items: Automation[]) {
  let reactive = 0;
  let scheduled = 0;
  let once = 0;
  let inactive = 0;
  let hasScheduleError = false;
  let readOnly = 0;
  let standard = 0;
  let fullAccess = 0;
  let sourcePlugin = 0;
  let sourceCustom = 0;

  for (const task of items) {
    if (isReactiveTrigger(task.trigger)) reactive++;
    if (isScheduledTrigger(task.trigger)) scheduled++;
    if (isOnceTrigger(task.trigger) && task.enabled && !task.suspended) once++;
    if (isInactiveRule(task)) {
      inactive++;
      if (task.scheduleError) hasScheduleError = true;
    }
    const mode = normalizePermissionMode(task.permissionMode);
    if (mode === "read_only") readOnly++;
    else if (mode === "full_access") fullAccess++;
    else standard++;
    if (task.ownerPlugin) sourcePlugin++;
    else sourceCustom++;
  }

  return {
    all: items.length,
    reactive,
    scheduled,
    once,
    inactive,
    hasScheduleError,
    readOnly,
    standard,
    fullAccess,
    sourcePlugin,
    sourceCustom,
  };
}
