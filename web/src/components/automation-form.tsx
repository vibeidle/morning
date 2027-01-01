import { useQueries, useQuery } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import {
  AlertTriangle,
  Cable,
  Calendar,
  Check,
  ChevronRight,
  Hand,
  Info,
  MessageSquareReply,
  Play,
  Plus,
  Radio,
  Repeat,
  ScanSearch,
  Server,
  Timer,
  Trash2,
  Zap,
} from "lucide-react";
import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  GuidedFormLayout,
  GuidedStep,
  SegmentedControl,
  computeStepStatuses,
} from "@/components/automations/guided-form";
import { HistoryPreviewDrawer, type PreviewHistoryReq } from "@/components/automations/history-preview-drawer";
import {
  MessageFilterBadges,
  createBlankGroup,
  createDefaultFilterEditor,
  deserializeMessageFilters,
  filterEditorHasEmptyGroup,
  filterTargetHint,
  filterTargetLabel,
  isFilterGroupEmpty,
  messageFiltersSignature,
  nextFilterGroupUid,
  serializeMessageFilters,
  type FilterEditorState,
  type FilterGroupDraft,
  type GroupFilterTarget,
  type SingleFilterTarget,
} from "@/components/automations/message-filter-utils";
import { PermissionTierPicker } from "@/components/automations/permission-tier-picker";
import { ChannelSessionRulesPicker } from "@/components/channel-session-picker";
import { EntityPicker } from "@/components/entity-picker";
import { FunctionInput, inputErrors, type InputProblem, type InputSchema } from "@/components/function-input";
import { MCPBindingEditor } from "@/components/mcp/binding-editor";
import { ModelSelect, StringListInput } from "@/components/pickers";
import { REASONING_LEVEL_ORDER } from "@/lib/model-capabilities";
import { formatReasoningLabel } from "@/lib/model-selection";
import { modShortcut } from "@/lib/platform";
import { PromptInput } from "@/components/prompt-input";
import { Button } from "@/components/ui/button";
import { Badge, LoadError } from "@/components/ui/display";
import { TagInput } from "@/components/ui/tag-input";
import {
  Checkbox,
  Field,
  FormAdvancedSection,
  FormRow,
  Input,
  NativeSelect,
  Textarea,
} from "@/components/ui/form";
import {
  ApiError,
  errorMessage,
  jsonObject,
  parseJSONObject,
  type Automation,
  type MCPBinding,
  type MCPServer,
  type MCPServerDetail,
  type Principal,
  type Schemas,
  type SessionRule,
} from "@/lib/api";
import {
  automationFunctionsQuery,
  getPermissionTierSpecs,
  isReactiveTrigger,
  normalizePermissionMode,
  type PermissionMode,
} from "@/lib/automations";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { botInitials, useBots } from "@/lib/bots";
import { useChannels, useChannelsLive } from "@/lib/channels";
import {
  effectiveMCPToolMode,
  mcpServerDetailQuery,
  mcpServersQuery,
} from "@/lib/mcp";
import { pluginListQuery, pluginRuntimeQuery } from "@/lib/plugins";
import { formatSchedule } from "@/lib/schedule";
import { cn, formatDateTime, fromLocalInput, toLocalInput } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

type CreateAutomation = Schemas["http.CreateAutomationReq"];
type UpdateAutomation = Schemas["http.UpdateAutomationReq"];
type Trigger = NonNullable<CreateAutomation["trigger"]>;
type ActionKind = "script" | "agent" | "tool";
type ScriptSource = "inline" | "path";
type ScriptCoalesce = "latest" | "none";
type IntervalUnit = "sec" | "min" | "hour";
type CronPreset = "daily" | "workday" | "weekly" | "custom";
type ReasoningEffort = "" | "off" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max";
type LibraryBindingKind = "file" | "outputDir" | "table";

/** The zero time clears a time field on PUT (the API rejects null). */
const ZERO_TIME = "0001-01-01T00:00:00Z";
const MAX_AGENT_STEPS = 256;
const MIN_INTERVAL_SECONDS = 60;
const MAX_RECENT_MESSAGES = 10000;

const CRON_MONTH_NAMES: Record<string, number> = {
  jan: 1,
  feb: 2,
  mar: 3,
  apr: 4,
  may: 5,
  jun: 6,
  jul: 7,
  aug: 8,
  sep: 9,
  oct: 10,
  nov: 11,
  dec: 12,
};

const CRON_DOW_NAMES: Record<string, number> = {
  sun: 0,
  mon: 1,
  tue: 2,
  wed: 3,
  thu: 4,
  fri: 5,
  sat: 6,
};

function parseCronAtom(raw: string, min: number, max: number, names?: Record<string, number>): number | null {
  const lower = raw.toLowerCase();
  if (names && Object.hasOwn(names, lower)) return names[lower];
  if (!/^\d+$/.test(raw)) return null;
  const val = Number(raw);
  if (!Number.isInteger(val) || val < min || val > max) return null;
  return val;
}

const MAX_DAYS_IN_MONTH = [0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31] as const;
const libraryArguments = ["file", "outputDir", "table"] as const;

function parseCronFieldValues(
  field: string,
  min: number,
  max: number,
  names?: Record<string, number>,
): Set<number> | null {
  if (!field) return null;
  const values = new Set<number>();
  for (const part of field.split(",")) {
    if (!part) return null;
    const stepParts = part.split("/");
    if (stepParts.length > 2) return null;
    let step = 1;
    if (stepParts.length === 2) {
      if (!/^\d+$/.test(stepParts[1]) || Number(stepParts[1]) <= 0) return null;
      step = Number(stepParts[1]);
    }
    const base = stepParts[0];
    let start: number;
    let end: number;
    if (base === "*" || base === "?") {
      start = min;
      end = max;
    } else {
      const rangeParts = base.split("-");
      if (rangeParts.length > 2) return null;
      if (rangeParts.length === 1) {
        const parsed = parseCronAtom(rangeParts[0], min, max, names);
        if (parsed === null) return null;
        start = parsed;
        end = stepParts.length === 2 ? max : parsed;
      } else {
        const sVal = parseCronAtom(rangeParts[0], min, max, names);
        const eVal = parseCronAtom(rangeParts[1], min, max, names);
        if (sVal === null || eVal === null || sVal > eVal) return null;
        start = sVal;
        end = eVal;
      }
    }
    for (let v = start; v <= end; v += step) values.add(v);
  }
  return values.size > 0 ? values : null;
}

function hasCronWildcard(field: string): boolean {
  return field.split(",").some((part) => {
    const [base, stepText] = part.split("/");
    return (base === "*" || base === "?") && (stepText === undefined || Number(stepText) === 1);
  });
}

function isValidFiveFieldCron(spec: string): boolean {
  const trimmed = spec.trim();
  if (!trimmed || trimmed.startsWith("@") || trimmed.includes("=")) return false;
  const fields = trimmed.split(/\s+/);
  if (fields.length !== 5) return false;
  const minutes = parseCronFieldValues(fields[0], 0, 59);
  const hours = parseCronFieldValues(fields[1], 0, 23);
  const doms = parseCronFieldValues(fields[2], 1, 31);
  const months = parseCronFieldValues(fields[3], 1, 12, CRON_MONTH_NAMES);
  const dows = parseCronFieldValues(fields[4], 0, 6, CRON_DOW_NAMES);
  if (!minutes || !hours || !doms || !months || !dows) return false;
  if (!hasCronWildcard(fields[4])) return true;
  for (const month of months) {
    const maxDay = MAX_DAYS_IN_MONTH[month];
    for (const dom of doms) {
      if (dom <= maxDay) return true;
    }
  }
  return false;
}

function isLibraryBindingKind(value: string): value is LibraryBindingKind {
  return value === "file" || value === "outputDir" || value === "table";
}

function declaredFunctionArgumentKinds(fn?: {
  parameters?: Record<string, string>;
}): LibraryBindingKind[] {
  const params = fn?.parameters ?? {};
  const kinds = new Set<LibraryBindingKind>();
  for (const kind of Object.values(params)) {
    if (isLibraryBindingKind(kind)) kinds.add(kind);
  }
  return libraryArguments.filter((kind) => kinds.has(kind));
}

function libraryArgumentLabel(kind: LibraryBindingKind): string {
  return {
    file: automationsText.fileArgument,
    outputDir: automationsText.outputFolderArgument,
    table: automationsText.tableArgument,
  }[kind];
}

export type AutomationTemplateID =
  | "message_reply"
  | "scheduled_briefing"
  | "once_followup"
  | "event_handler"
  | "advanced_script";

export interface AutomationTemplate {
  id: AutomationTemplateID;
  promptKey?:
    | "tplMessageReplyPrompt"
    | "tplScheduledBriefingPrompt"
    | "tplOnceFollowupPrompt"
    | "tplEventHandlerPrompt";
  patch: Partial<FormState>;
}

export const AUTOMATION_TEMPLATES: AutomationTemplate[] = [
  {
    id: "message_reply",
    promptKey: "tplMessageReplyPrompt",
    patch: {
      actionKind: "agent",
      trigger: "message",
      filterEditor: createDefaultFilterEditor(true),
      permissionMode: "standard",
      recentMessages: "0",
      debounceSeconds: "10",
    },
  },
  {
    id: "scheduled_briefing",
    promptKey: "tplScheduledBriefingPrompt",
    patch: {
      actionKind: "agent",
      trigger: "cron",
      cron: "30 18 * * 1-5",
      cronPreset: "workday",
      cronTime: "18:30",
      permissionMode: "standard",
      recentMessages: "0",
    },
  },
  {
    id: "once_followup",
    promptKey: "tplOnceFollowupPrompt",
    patch: {
      actionKind: "agent",
      trigger: "once",
      permissionMode: "standard",
      recentMessages: "0",
    },
  },
  {
    id: "event_handler",
    promptKey: "tplEventHandlerPrompt",
    patch: {
      actionKind: "agent",
      trigger: "event",
      permissionMode: "standard",
      recentMessages: "0",
    },
  },
  {
    id: "advanced_script",
    patch: {
      actionKind: "script",
      trigger: "manual",
      permissionMode: "standard",
      recentMessages: "0",
      scriptSource: "inline",
    },
  },
];

function templatePatchValues(tpl: AutomationTemplate): Partial<FormState> {
  if (tpl.id === "advanced_script") {
    return {
      ...tpl.patch,
      scriptCode: `${automationsText.tplAdvancedScriptComment}\nexport default async function (input: unknown) {\n  morning.log("automation triggered", input);\n  return { ok: true };\n}\n`,
    };
  }
  if (tpl.promptKey) {
    return {
      ...tpl.patch,
      agentPrompt: automationsText[tpl.promptKey],
    };
  }
  return tpl.patch;
}

export function isAutomationTemplateID(value?: string): value is AutomationTemplateID {
  return AUTOMATION_TEMPLATES.some((tpl) => tpl.id === value);
}

/** SessionRulesEditor edits [{channelID, sessionIDs}]; empty sessionIDs selects the whole channel. */
export function SessionRulesEditor({
  value,
  onChange,
  triggerSelf = false,
}: {
  value: SessionRule[];
  onChange: (v: SessionRule[]) => void;
  triggerSelf?: boolean;
}) {
  return <ChannelSessionRulesPicker value={value} onChange={onChange} triggerSelf={triggerSelf} />;
}

type FormState = {
  name: string;
  botID: string;
  actionKind: ActionKind;
  scriptSource: ScriptSource;
  scriptCode: string;
  scriptPath: string;
  scriptInput: string;
  scriptCoalesce: ScriptCoalesce;
  agentPrompt: string;
  agentModel: string;
  agentReasoning: ReasoningEffort;
  agentMaxSteps: string;
  functionName: string;
  functionInput: string;
  trigger: Trigger;
  enabled: boolean;
  at: string;
  intervalValue: string;
  intervalUnit: IntervalUnit;
  cron: string;
  cronPreset: CronPreset;
  cronTime: string;
  events: string[];
  sessionRules: SessionRule[];
  allow: string[];
  deny: string[];
  functionArguments: Partial<Record<LibraryBindingKind, string>>;
  filterEditor: FilterEditorState;
  debounceSeconds: string;
  dedupKey: string;
  permissionMode: PermissionMode;
  recentMessages: string;
  mcpBindings: MCPBinding[];
};

function cloneMCPBindings(bindings: readonly MCPBinding[] | undefined): MCPBinding[] {
  if (!bindings?.length) return [];
  return bindings.map((item) =>
    item.allTools
      ? { serverID: item.serverID, allTools: true }
      : { serverID: item.serverID, allTools: false, tools: [...(item.tools ?? [])] },
  );
}

function normalizeMCPBindings(bindings: readonly MCPBinding[]): MCPBinding[] {
  return bindings.map((item) =>
    item.allTools
      ? { serverID: item.serverID, allTools: true }
      : { serverID: item.serverID, allTools: false, tools: Array.from(new Set(item.tools ?? [])) },
  );
}

function mcpBindingsSignature(bindings: readonly MCPBinding[]): string {
  const normalized = bindings
    .map((item) => ({
      serverID: item.serverID,
      allTools: Boolean(item.allTools),
      tools: item.allTools ? [] : Array.from(new Set(item.tools ?? [])).sort(),
    }))
    .sort((a, b) => a.serverID.localeCompare(b.serverID));
  return JSON.stringify(normalized);
}

function EditInBotLink({ botID, label }: { botID: string; label: string }) {
  const router = useRouter({ warn: false });
  if (router) {
    return (
      <Link
        to="/bots/$botID/mcp"
        params={{ botID }}
        className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
      >
        <span>{label}</span>
        <ChevronRight className="size-3.5" aria-hidden />
      </Link>
    );
  }
  return (
    <a
      href={["/bots", botID, "mcp"].join("/")}
      className="inline-flex items-center gap-0.5 text-xs font-medium text-primary hover:underline"
    >
      <span>{label}</span>
      <ChevronRight className="size-3.5" aria-hidden />
    </a>
  );
}

interface InheritedMCPServerRow {
  server: MCPServer;
  toolCount: number;
  canReadResources: boolean;
  fromGlobalOn: boolean;
  fromBot: boolean;
}

const int = (v: string) => (v.trim() ? Math.max(0, Math.trunc(Number(v))) : 0);

function cronFromPreset(preset: CronPreset, time: string): string {
  const [rawH, rawM] = (time || "09:00").split(":");
  const h = Number.isFinite(Number(rawH)) ? Math.min(23, Math.max(0, Math.trunc(Number(rawH)))) : 9;
  const m = Number.isFinite(Number(rawM)) ? Math.min(59, Math.max(0, Math.trunc(Number(rawM)))) : 0;
  if (preset === "daily") return `${m} ${h} * * *`;
  if (preset === "workday") return `${m} ${h} * * 1-5`;
  if (preset === "weekly") return `${m} ${h} * * 5`;
  return "";
}

function parseCronPreset(cron: string): { preset: CronPreset; time: string } {
  const parts = cron.trim().split(/\s+/);
  if (parts.length !== 5) return { preset: "custom", time: "09:00" };
  const [mStr, hStr, dom, mon, dow] = parts;
  if (!/^\d{1,2}$/.test(mStr) || !/^\d{1,2}$/.test(hStr)) return { preset: "custom", time: "09:00" };
  const m = Number(mStr);
  const h = Number(hStr);
  if (m < 0 || m > 59 || h < 0 || h > 23) return { preset: "custom", time: "09:00" };
  const time = `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
  if (dom === "*" && mon === "*" && dow === "*") return { preset: "daily", time };
  if (dom === "*" && mon === "*" && dow === "1-5") return { preset: "workday", time };
  if (dom === "*" && mon === "*" && dow === "5") return { preset: "weekly", time };
  return { preset: "custom", time };
}

function parseIntervalState(everySeconds?: number): {
  intervalValue: string;
  intervalUnit: IntervalUnit;
} {
  if (!everySeconds || everySeconds <= 0) {
    return { intervalValue: "30", intervalUnit: "min" };
  }
  if (everySeconds >= 3600 && everySeconds % 3600 === 0) {
    return { intervalValue: String(everySeconds / 3600), intervalUnit: "hour" };
  }
  if (everySeconds >= 60 && everySeconds % 60 === 0) {
    return { intervalValue: String(everySeconds / 60), intervalUnit: "min" };
  }
  return {
    intervalValue: String(everySeconds),
    intervalUnit: "sec",
  };
}

function computeIntervalSeconds(s: Pick<FormState, "intervalValue" | "intervalUnit">): number {
  const raw = s.intervalValue.trim();
  if (!raw) return 0;
  const parsed = Number(raw);
  if (!Number.isFinite(parsed) || !Number.isInteger(parsed) || parsed <= 0) return 0;
  if (s.intervalUnit === "hour") return parsed * 3600;
  if (s.intervalUnit === "min") return parsed * 60;
  return parsed;
}

function normalizeSessionRules(rules: SessionRule[]): SessionRule[] {
  return rules
    .filter((r) => r.channelID)
    .map((r) => ({
      ...r,
      ...(r.labels?.length ? { labels: r.labels } : { labels: undefined }),
    }));
}

function initial(
  task?: Automation,
  defaultActionKind: ActionKind = "tool",
  defaultBotID = "",
  initialTemplate?: AutomationTemplateID,
  defaultTrigger?: Trigger,
): FormState {
  const actionKind: ActionKind =
    task?.action.kind === "script" || task?.action.kind === "agent" || task?.action.kind === "tool"
      ? task.action.kind
      : defaultActionKind;
  const trigger = (task?.trigger ?? defaultTrigger ?? "manual") as Trigger;
  const cronInit = task?.cron ? parseCronPreset(task.cron) : { preset: "daily" as CronPreset, time: "09:00" };
  const intervalInit = parseIntervalState(task?.everySeconds);

  const base: FormState = {
    name: task?.name ?? "",
    botID: task?.botID ?? defaultBotID,
    actionKind,
    scriptSource: task?.action.scriptPath ? "path" : "inline",
    scriptCode: task?.action.code ?? "",
    scriptPath: task?.action.scriptPath ?? "",
    scriptInput: task?.action.kind === "script" && task.action.input ? JSON.stringify(task.action.input, null, 2) : "{}",
    scriptCoalesce: task?.action.coalesce === "none" ? "none" : "latest",
    agentPrompt: task?.action.prompt ?? "",
    agentModel: task?.action.model ?? "",
    agentReasoning: (task?.action.reasoning ?? "") as ReasoningEffort,
    agentMaxSteps: task?.action.maxSteps ? String(task.action.maxSteps) : "",
    functionName: task?.action.tool ?? "",
    functionInput: JSON.stringify(task?.action.kind === "tool" ? task.action.input ?? {} : {}, null, 2),
    trigger,
    enabled: task?.enabled ?? true,
    at: toLocalInput(task?.at),
    ...intervalInit,
    cron: task?.cron ?? (trigger === "cron" ? "0 9 * * *" : ""),
    cronPreset: cronInit.preset,
    cronTime: cronInit.time,
    events: task?.events ?? [],
    sessionRules: task?.sessionRules ?? [],
    allow: task?.senders?.allow ?? [],
    deny: task?.senders?.deny ?? [],
    functionArguments: {},
    filterEditor: task
      ? deserializeMessageFilters(task.messageFilters, false)
      : createDefaultFilterEditor(trigger === "message"),
    debounceSeconds: task?.debounceSeconds ? String(task.debounceSeconds) : "",
    dedupKey: task?.dedupKey ?? "",
    permissionMode: normalizePermissionMode(task?.permissionMode),
    recentMessages: String(task?.recentMessages ?? 0),
    mcpBindings: task?.ownerPlugin ? [] : cloneMCPBindings(task?.mcpBindings),
  };

  if (!task && initialTemplate) {
    const tpl = AUTOMATION_TEMPLATES.find((item) => item.id === initialTemplate);
    if (tpl) {
      return {
        ...base,
        ...templatePatchValues(tpl),
        botID: defaultBotID,
      };
    }
  }
  return base;
}

function buildAction(
  s: FormState,
  task?: Automation,
  preserveAction = false,
  selectedFn?: { parameters?: Record<string, string> },
): NonNullable<CreateAutomation["action"]> {
  if (s.actionKind === "script") {
    const parsedInput = parseJSONObject(s.scriptInput, () => automationsText.scriptInputJson);
    const hasInput = Object.keys(parsedInput).length > 0;
    return {
      kind: "script",
      ...(s.scriptSource === "path" ? { scriptPath: s.scriptPath.trim() } : { code: s.scriptCode }),
      ...(hasInput ? { input: jsonObject(parsedInput) } : {}),
      coalesce: s.scriptCoalesce,
    };
  }
  if (s.actionKind === "agent") {
    const maxSteps = int(s.agentMaxSteps);
    return {
      kind: "agent",
      prompt: s.agentPrompt.trim(),
      ...(s.agentModel.trim() ? { model: s.agentModel.trim() } : {}),
      ...(s.agentReasoning ? { reasoning: s.agentReasoning } : {}),
      ...(maxSteps > 0 ? { maxSteps } : {}),
    };
  }
  const savedAction = task?.action.kind === "tool" ? task.action : undefined;
  const sameSavedFunction = Boolean(savedAction && s.functionName === savedAction.tool);
  const declaredKinds = new Set(declaredFunctionArgumentKinds(selectedFn));
  const enteredArgs = Object.fromEntries(
    libraryArguments
      .filter((kind) => declaredKinds.has(kind) && (s.functionArguments[kind] ?? "").trim().length > 0)
      .map((kind) => [kind, { path: (s.functionArguments[kind] ?? "").trim() }]),
  );
  if (
    savedAction &&
    (preserveAction ||
      (sameSavedFunction &&
        s.functionInput === initial(task).functionInput &&
        Object.keys(enteredArgs).length === 0))
  ) {
    return savedAction;
  }
  const mergedArguments = sameSavedFunction
    ? { ...(savedAction?.arguments ?? {}), ...enteredArgs }
    : enteredArgs;
  const hasArguments = Object.keys(mergedArguments).length > 0;
  return {
    kind: "tool",
    tool: s.functionName.trim(),
    input: jsonObject(parseJSONObject(s.functionInput, () => automationsText.functionInput)),
    ...(hasArguments ? { arguments: mergedArguments } : {}),
  };
}

function actionChanged(
  s: FormState,
  ini: FormState,
  task: Automation,
  preserveAction: boolean,
  selectedFn?: { parameters?: Record<string, string> },
): boolean {
  if (s.actionKind !== ini.actionKind) return true;
  if (s.actionKind === "agent") {
    return (
      s.agentPrompt.trim() !== ini.agentPrompt.trim() ||
      s.agentModel.trim() !== ini.agentModel.trim() ||
      s.agentReasoning !== ini.agentReasoning ||
      int(s.agentMaxSteps) !== int(ini.agentMaxSteps)
    );
  }
  if (s.actionKind === "script") {
    return (
      s.scriptSource !== ini.scriptSource ||
      s.scriptCode !== ini.scriptCode ||
      s.scriptPath.trim() !== ini.scriptPath.trim() ||
      s.scriptInput !== ini.scriptInput ||
      s.scriptCoalesce !== ini.scriptCoalesce
    );
  }
  if (preserveAction) return false;
  const declaredKinds = new Set(declaredFunctionArgumentKinds(selectedFn));
  const hasNewArgs = libraryArguments.some(
    (kind) => declaredKinds.has(kind) && (s.functionArguments[kind] ?? "").trim().length > 0,
  );
  return s.functionName !== (task.action.tool ?? "") || s.functionInput !== ini.functionInput || hasNewArgs;
}

/**
 * buildBody creates a full CreateAutomationReq on create, and a strict diff-only
 * UpdateAutomationReq (PATCH pointer semantics) on edit anchored to the initial edit snapshot.
 */
function buildBody(
  s: FormState,
  task?: Automation,
  preserveAction = false,
  selectedFn?: { parameters?: Record<string, string> },
): CreateAutomation | UpdateAutomation {
  const editing = !!task;

  if (!editing) {
    const body: CreateAutomation = {
      name: s.name.trim(),
      botID: s.botID.trim(),
      senders: { allow: s.allow, deny: s.deny },
      action: buildAction(s, undefined, false, selectedFn),
      trigger: s.trigger,
      enabled: s.enabled,
      permissionMode: s.permissionMode,
      recentMessages: int(s.recentMessages),
      sessionRules: normalizeSessionRules(s.sessionRules),
    };
    if (s.trigger === "once" && s.at) body.at = fromLocalInput(s.at);
    if (s.trigger === "interval") body.everySeconds = computeIntervalSeconds(s);
    if (s.trigger === "cron") body.cron = s.cron.trim();
    if (s.trigger === "event") body.events = s.events;
    if (s.trigger === "message") {
      body.messageFilters = serializeMessageFilters(s.filterEditor);
      if (int(s.debounceSeconds) > 0) body.debounceSeconds = int(s.debounceSeconds);
    }
    const dedupKey = s.dedupKey.trim();
    if (dedupKey) body.dedupKey = dedupKey;
    if (s.actionKind !== "tool" && s.mcpBindings.length > 0) {
      body.mcpBindings = normalizeMCPBindings(s.mcpBindings);
    }
    return body;
  }

  const ini = initial(task);
  const body: UpdateAutomation = {};
  const triggerChanged = s.trigger !== ini.trigger;

  if (s.name.trim() !== ini.name.trim()) body.name = s.name.trim();
  if (s.botID.trim() !== ini.botID.trim()) body.botID = s.botID.trim();
  if (s.permissionMode !== ini.permissionMode) body.permissionMode = s.permissionMode;
  if (s.enabled !== ini.enabled) body.enabled = s.enabled;
  if (int(s.recentMessages) !== int(ini.recentMessages)) body.recentMessages = int(s.recentMessages);
  if (
    !task.ownerPlugin &&
    s.actionKind !== "tool" &&
    mcpBindingsSignature(s.mcpBindings) !== mcpBindingsSignature(ini.mcpBindings)
  ) {
    body.mcpBindings = normalizeMCPBindings(s.mcpBindings);
  }
  if (JSON.stringify(s.allow) !== JSON.stringify(ini.allow) || JSON.stringify(s.deny) !== JSON.stringify(ini.deny)) {
    body.senders = { allow: s.allow, deny: s.deny };
  }
  const normalizedRules = normalizeSessionRules(s.sessionRules);
  const initialRules = normalizeSessionRules(ini.sessionRules);
  if (JSON.stringify(normalizedRules) !== JSON.stringify(initialRules)) {
    body.sessionRules = normalizedRules;
  }
  if (actionChanged(s, ini, task, preserveAction, selectedFn)) {
    body.action = buildAction(s, task, preserveAction, selectedFn);
  }
  const dedupKey = s.dedupKey.trim();
  if (dedupKey !== ini.dedupKey.trim()) {
    body.dedupKey = dedupKey;
  }

  if (triggerChanged) {
    body.trigger = s.trigger;
    if (s.trigger === "once") {
      body.at = s.at ? fromLocalInput(s.at) : ZERO_TIME;
    } else if (task.at) {
      body.at = ZERO_TIME;
    }
    if (s.trigger === "interval") {
      body.everySeconds = computeIntervalSeconds(s);
    } else if ((task.everySeconds ?? 0) > 0) {
      body.everySeconds = 0;
    }
    if (s.trigger === "cron") {
      body.cron = s.cron.trim();
    } else if (task.cron) {
      body.cron = "";
    }
    if (s.trigger === "event") {
      body.events = s.events;
    } else if ((task.events?.length ?? 0) > 0) {
      body.events = [];
    }
    if (s.trigger === "message") {
      body.messageFilters = serializeMessageFilters(s.filterEditor);
      if (int(s.debounceSeconds) > 0 || (task.debounceSeconds ?? 0) > 0) {
        body.debounceSeconds = int(s.debounceSeconds);
      }
    } else {
      if ((task.messageFilters?.length ?? 0) > 0) {
        body.messageFilters = [];
      }
      if ((task.debounceSeconds ?? 0) > 0) {
        body.debounceSeconds = 0;
      }
    }
  } else {
    if (s.trigger === "once" && s.at !== ini.at) {
      body.at = s.at ? fromLocalInput(s.at) : ZERO_TIME;
    }
    if (s.trigger === "interval") {
      const nextSeconds = computeIntervalSeconds(s);
      const prevSeconds = computeIntervalSeconds(ini);
      if (nextSeconds !== prevSeconds) body.everySeconds = nextSeconds;
    }
    if (s.trigger === "cron" && s.cron.trim() !== ini.cron.trim()) {
      body.cron = s.cron.trim();
    }
    if (s.trigger === "event" && JSON.stringify(s.events) !== JSON.stringify(ini.events)) {
      body.events = s.events;
    }
    if (s.trigger === "message") {
      const nextFilters = serializeMessageFilters(s.filterEditor);
      const prevFilters = serializeMessageFilters(ini.filterEditor);
      if (messageFiltersSignature(nextFilters) !== messageFiltersSignature(prevFilters)) {
        body.messageFilters = nextFilters;
      }
      if (int(s.debounceSeconds) !== int(ini.debounceSeconds)) {
        body.debounceSeconds = int(s.debounceSeconds);
      }
    }
  }

  return body;
}

type FieldErrorKey =
  | "name"
  | "scriptPath"
  | "scriptCode"
  | "scriptInput"
  | "agentPrompt"
  | "agentMaxSteps"
  | "functionName"
  | "functionInput"
  | "at"
  | "everySeconds"
  | "cron"
  | "events"
  | "sessionRules"
  | "messageFilters"
  | "debounceSeconds"
  | "recentMessages"
  | "dedupKey";

function validate(
  s: FormState,
  editing: boolean,
  baseline: FormState,
): Partial<Record<FieldErrorKey, () => string>> {
  const e: Partial<Record<FieldErrorKey, () => string>> = {};
  if (!s.name.trim()) e.name = () => automationsText.nameIsRequired;
  if (s.actionKind === "script") {
    if (s.scriptSource === "path") {
      if (!s.scriptPath.trim().startsWith("/")) e.scriptPath = () => automationsText.enterScriptPath;
    } else if (!s.scriptCode.trim()) {
      e.scriptCode = () => automationsText.enterScriptCode;
    }
    try {
      parseJSONObject(s.scriptInput, () => automationsText.scriptInputJson);
    } catch (error) {
      e.scriptInput = () => errorMessage(error);
    }
  } else if (s.actionKind === "agent") {
    if (!s.agentPrompt.trim()) e.agentPrompt = () => automationsText.enterAgentPrompt;
    const maxSteps = s.agentMaxSteps.trim();
    if (
      maxSteps &&
      (!Number.isFinite(Number(maxSteps)) ||
        !Number.isInteger(Number(maxSteps)) ||
        Number(maxSteps) < 0 ||
        Number(maxSteps) > MAX_AGENT_STEPS)
    ) {
      e.agentMaxSteps = () => automationsText.maxStepsMustBeBetween0And256;
    }
  } else if (!editing) {
    if (!s.functionName.trim()) e.functionName = () => automationsText.chooseAnInstalledFunction;
    try {
      parseJSONObject(s.functionInput, () => automationsText.functionInput);
    } catch (error) {
      e.functionInput = () => errorMessage(error);
    }
  }
  if (s.trigger === "once") {
    if (!s.at) {
      e.at = () => automationsText.chooseARunTime;
    } else if ((!editing || s.at !== baseline.at) && new Date(s.at).getTime() <= Date.now()) {
      e.at = () => automationsText.onceFutureError;
    }
  }
  if (s.trigger === "interval") {
    const secs = computeIntervalSeconds(s);
    const baselineSecs = baseline.trigger === "interval" ? computeIntervalSeconds(baseline) : 0;
    const unchangedLegacyInterval = editing && baseline.trigger === "interval" && secs > 0 && secs === baselineSecs;
    if (!unchangedLegacyInterval && secs < MIN_INTERVAL_SECONDS) {
      e.everySeconds = () => automationsText.intervalInvalidError;
    }
  }
  if (s.trigger === "cron" && !isValidFiveFieldCron(s.cron)) {
    e.cron = () => automationsText.enterAFiveFieldSchedule;
  }
  if (s.trigger === "event" && s.events.length === 0) {
    e.events = () => automationsText.enterAtLeastOneEventName;
  }
  if (s.trigger === "message") {
    if (s.sessionRules.filter((r) => r.channelID).length === 0) {
      e.sessionRules = () => automationsText.chooseAtLeastOneChannel;
    }
    if (filterEditorHasEmptyGroup(s.filterEditor)) {
      e.messageFilters = () => automationsText.filterEmptyGroupFooterError;
    }
    const debounce = s.debounceSeconds.trim();
    if (debounce && (!Number.isFinite(Number(debounce)) || Number(debounce) < 0 || !Number.isInteger(Number(debounce)))) {
      e.debounceSeconds = () => automationsText.debounceMustBeANonnegativeInteger;
    }
  }
  const recent = s.recentMessages.trim();
  if (
    recent &&
    (!Number.isFinite(Number(recent)) ||
      !Number.isInteger(Number(recent)) ||
      Number(recent) < 0 ||
      Number(recent) > MAX_RECENT_MESSAGES)
  ) {
    e.recentMessages = () => automationsText.errRecentMessagesInvalid;
  }
  return e;
}

function isDedupKeyConflictError(err: unknown, submittedDedupKey: string): boolean {
  return err instanceof ApiError && err.status === 409 && submittedDedupKey.length > 0;
}

interface ScenarioStarter {
  key: "reply" | "digest" | "once";
  label: () => string;
  desc: () => string;
  icon: typeof MessageSquareReply;
  apply: (prev: FormState) => FormState;
}

const SCENARIO_STARTERS: readonly ScenarioStarter[] = [
  {
    key: "reply",
    label: () => automationsText.scenarioReplyLabel,
    desc: () => automationsText.scenarioReplyDesc,
    icon: MessageSquareReply,
    apply: (prev) => ({
      ...prev,
      name: automationsText.scenarioReplyName,
      trigger: "message",
      filterEditor: createDefaultFilterEditor(true),
      debounceSeconds: "10",
      at: "",
      cron: "",
      events: [],
      actionKind: "agent",
      agentPrompt: automationsText.scenarioReplyPrompt,
      permissionMode: "standard",
    }),
  },
  {
    key: "digest",
    label: () => automationsText.scenarioDigestLabel,
    desc: () => automationsText.scenarioDigestDesc,
    icon: Repeat,
    apply: (prev) => ({
      ...prev,
      name: automationsText.scenarioDigestName,
      trigger: "cron",
      cronPreset: "workday",
      cronTime: "18:30",
      cron: "30 18 * * 1-5",
      at: "",
      events: [],
      sessionRules: [],
      filterEditor: createDefaultFilterEditor(false),
      debounceSeconds: "",
      actionKind: "agent",
      agentPrompt: automationsText.scenarioDigestPrompt,
      permissionMode: "standard",
    }),
  },
  {
    key: "once",
    label: () => automationsText.scenarioOnceLabel,
    desc: () => automationsText.scenarioOnceDesc,
    icon: Calendar,
    apply: (prev) => {
      const tomorrow10 = new Date(Date.now() + 24 * 60 * 60 * 1000);
      tomorrow10.setHours(10, 0, 0, 0);
      return {
        ...prev,
        name: automationsText.scenarioOnceName,
        trigger: "once",
        at: toLocalInput(tomorrow10.toISOString()),
        cron: "",
        events: [],
        sessionRules: [],
        filterEditor: createDefaultFilterEditor(false),
        debounceSeconds: "",
        actionKind: "agent",
        agentPrompt: automationsText.scenarioOncePrompt,
        permissionMode: "standard",
      };
    },
  },
];

const TRIGGER_CARDS: ReadonlyArray<{
  id: Trigger;
  label: () => string;
  desc: () => string;
  icon: typeof Zap;
  tileClass: string;
}> = [
  {
    id: "message",
    label: () => automationsText.triggerCardMessageLabel,
    desc: () => automationsText.triggerCardMessageDesc,
    icon: Zap,
    tileClass: "bg-warning-soft text-warning",
  },
  {
    id: "cron",
    label: () => automationsText.triggerCardCronLabel,
    desc: () => automationsText.triggerCardCronDesc,
    icon: Repeat,
    tileClass: "bg-option-6-bg text-option-6-fg",
  },
  {
    id: "interval",
    label: () => automationsText.triggerCardIntervalLabel,
    desc: () => automationsText.triggerCardIntervalDesc,
    icon: Timer,
    tileClass: "bg-option-6-bg text-option-6-fg",
  },
  {
    id: "once",
    label: () => automationsText.triggerCardOnceLabel,
    desc: () => automationsText.triggerCardOnceDesc,
    icon: Calendar,
    tileClass: "bg-option-7-bg text-option-7-fg",
  },
  {
    id: "event",
    label: () => automationsText.triggerCardEventLabel,
    desc: () => automationsText.triggerCardEventDesc,
    icon: Radio,
    tileClass: "bg-success-soft text-success",
  },
  {
    id: "manual",
    label: () => automationsText.triggerCardManualLabel,
    desc: () => automationsText.triggerCardManualDesc,
    icon: Hand,
    tileClass: "bg-muted text-sidebar-foreground",
  },
];

const CRON_PRESETS: ReadonlyArray<{ id: CronPreset; label: () => string }> = [
  { id: "daily", label: () => automationsText.cronPresetDaily },
  { id: "workday", label: () => automationsText.cronPresetWorkday },
  { id: "weekly", label: () => automationsText.cronPresetWeekly },
  { id: "custom", label: () => automationsText.cronPresetCustom },
];

function reasoningLabel(level: ReasoningEffort): string {
  return formatReasoningLabel(level, {
    default: automationsText.agentReasoningDefault,
    off: automationsText.agentReasoningOff,
    minimal: automationsText.agentReasoningMinimal,
    low: automationsText.agentReasoningLow,
    medium: automationsText.agentReasoningMedium,
    high: automationsText.agentReasoningHigh,
    xhigh: automationsText.agentReasoningXHigh,
    max: automationsText.agentReasoningMax,
  });
}

/**
 * AutomationForm is the unified 4-step guided create/edit form for Automations (SPEC §5.6.3).
 */
export function AutomationForm({
  task,
  defaultActionKind = "tool",
  defaultTrigger,
  defaultBotID = "",
  showTemplates = false,
  initialTemplate,
  topNotice,
  onTriggerChange,
  onDirtyChange,
  onSubmit,
  submitLabel,
  onCancel,
}: {
  task?: Automation;
  defaultActionKind?: ActionKind;
  defaultTrigger?: Trigger;
  defaultBotID?: string;
  showTemplates?: boolean;
  initialTemplate?: AutomationTemplateID;
  topNotice?: ReactNode;
  onTriggerChange?: (trigger: Trigger, pickingTemplate: boolean) => void;
  onDirtyChange?: (dirty: boolean) => void;
  onSubmit: (body: CreateAutomation | UpdateAutomation) => Promise<unknown>;
  submitLabel?: string;
  onCancel?: () => void;
}) {
  const locale = useLocale();
  const zh = locale === "zh-Hans";
  useChannelsLive();
  const channelsQuery = useChannels();
  const argumentsHint = useId();
  const [baselineTask] = useState<Automation | undefined>(() => task);
  const editing = !!baselineTask;
  const savedAction = baselineTask?.action.kind === "tool" ? baselineTask.action : undefined;

  const [baseline] = useState<FormState>(() =>
    initial(baselineTask, defaultActionKind, defaultBotID, initialTemplate, defaultTrigger),
  );
  const [s, setS] = useState<FormState>(baseline);
  const [activeScenario, setActiveScenario] = useState<ScenarioStarter["key"] | null>(null);
  const scenarioSnapshotRef = useRef<string>(JSON.stringify(baseline));
  const [pendingScenario, setPendingScenario] = useState<ScenarioStarter | null>(null);
  const [inputProblems, setInputProblems] = useState<Record<string, InputProblem>>({});
  const [invalidJSON, setInvalidJSON] = useState<Record<string, InputProblem>>({});
  const [picking, setPicking] = useState<"allow" | "deny">();
  const [errors, setErrors] = useState<Partial<Record<FieldErrorKey, () => string>>>({});
  const [tagErrors, setTagErrors] = useState<Record<string, string | undefined>>({});
  const tagErrorsRef = useRef<Record<string, string | undefined>>({});
  const tagValidatorsRef = useRef<Map<string, () => boolean>>(new Map());
  const [showFilterErrors, setShowFilterErrors] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);
  const previewBtnRef = useRef<HTMLButtonElement>(null);
  const formRootRef = useRef<HTMLDivElement>(null);
  const [mcpValidationTriggered, setMcpValidationTriggered] = useState(false);
  const [saveError, setSaveError] = useState<() => string>();
  const saveErrorRef = useRef<HTMLParagraphElement>(null);
  const focusFrameRef = useRef<number | undefined>(undefined);
  useEffect(() => () => {
    if (focusFrameRef.current !== undefined) cancelAnimationFrame(focusFrameRef.current);
  }, []);
  useEffect(() => {
    if (!saveError) return;
    if (focusFrameRef.current !== undefined) {
      cancelAnimationFrame(focusFrameRef.current);
      focusFrameRef.current = undefined;
    }
    saveErrorRef.current?.focus();
  }, [saveError]);
  const [pending, setPending] = useState(false);

  useEffect(() => {
    onTriggerChange?.(s.trigger, false);
  }, [s.trigger, onTriggerChange]);

  const semanticSnapshot = (state: FormState) =>
    JSON.stringify({
      ...state,
      filterEditor: {
        filters: serializeMessageFilters(state.filterEditor),
        hasEmptyGroup: state.trigger === "message" && filterEditorHasEmptyGroup(state.filterEditor),
      },
    });
  const dirty = semanticSnapshot(s) !== semanticSnapshot(baseline);
  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const { data: me } = useQuery<Principal | null>({
    queryKey: ["me"],
    queryFn: async () => null,
    enabled: false,
  });
  const bots = useBots(Boolean(me?.admin));
  const botList = bots.data ?? [];
  const boundBot = botList.find((b) => b.id === s.botID);
  const isPluginManaged = Boolean(baselineTask?.ownerPlugin);
  const showMCPSection = s.actionKind !== "tool" && !isPluginManaged;

  const mcpServersQueryRes = useQuery({
    ...mcpServersQuery(),
    enabled: showMCPSection,
  });
  const mcpServers = useMemo(() => mcpServersQueryRes.data ?? [], [mcpServersQueryRes.data]);
  const mcpServersByID = useMemo(() => new Map(mcpServers.map((srv) => [srv.id, srv] as const)), [mcpServers]);

  const mcpDetailIDs = useMemo(() => {
    if (!showMCPSection) return [];
    const ids = new Set<string>();
    for (const item of s.mcpBindings) {
      if (mcpServersByID.has(item.serverID)) ids.add(item.serverID);
    }
    for (const item of boundBot?.mcpBindings ?? []) {
      if (mcpServersByID.has(item.serverID)) ids.add(item.serverID);
    }
    for (const srv of mcpServers) {
      if (srv.mode === "disabled" || !srv.lastSyncedAt) continue;
      if (srv.mode === "enabled" || srv.toolOverrideCount > 0) ids.add(srv.id);
    }
    return [...ids];
  }, [showMCPSection, s.mcpBindings, boundBot?.mcpBindings, mcpServers, mcpServersByID]);

  const mcpDetailQueries = useQueries({
    queries: mcpDetailIDs.map((id) => ({
      ...mcpServerDetailQuery(id),
      enabled: showMCPSection,
    })),
  });

  const mcpServerDetails = useMemo(() => {
    const map = new Map<string, MCPServerDetail>();
    for (let i = 0; i < mcpDetailIDs.length; i += 1) {
      const detail = mcpDetailQueries[i]?.data;
      if (detail) map.set(mcpDetailIDs[i], detail);
    }
    return map;
  }, [mcpDetailIDs, mcpDetailQueries]);

  const inheritedMCPRows = useMemo<InheritedMCPServerRow[]>(() => {
    if (!showMCPSection) return [];
    const botBindingByServer = new Map<string, MCPBinding>();
    for (const b of boundBot?.mcpBindings ?? []) {
      botBindingByServer.set(b.serverID, b);
    }
    const rows: InheritedMCPServerRow[] = [];
    for (const server of mcpServers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      const detail = mcpServerDetails.get(server.id);
      const botBinding = botBindingByServer.get(server.id);
      let toolCount = 0;
      let fromGlobalOn = false;
      let fromBot = false;

      if (detail) {
        const globalOn = new Set<string>();
        const onDemand = new Set<string>();
        for (const tool of detail.tools) {
          const eff = effectiveMCPToolMode(detail.mode, tool.overrideMode || detail.toolModes?.[tool.name]);
          if (eff === "enabled") globalOn.add(tool.name);
          else if (eff === "on_demand") onDemand.add(tool.name);
        }
        const effective = new Set<string>(globalOn);
        if (globalOn.size > 0) fromGlobalOn = true;
        if (botBinding && onDemand.size > 0) {
          if (botBinding.allTools) {
            for (const name of onDemand) effective.add(name);
            fromBot = true;
          } else {
            for (const name of botBinding.tools ?? []) {
              if (onDemand.has(name)) {
                effective.add(name);
                fromBot = true;
              }
            }
          }
        }
        toolCount = effective.size;
      } else {
        const globalOnEst =
          server.mode === "enabled" ? Math.max(0, server.toolCount - server.onDemandToolCount) : 0;
        if (globalOnEst > 0) {
          toolCount += globalOnEst;
          fromGlobalOn = true;
        }
        if (botBinding && server.onDemandToolCount > 0) {
          if (botBinding.allTools) {
            toolCount += server.onDemandToolCount;
            fromBot = true;
          } else if (botBinding.tools?.length) {
            toolCount += Math.min(botBinding.tools.length, server.onDemandToolCount);
            fromBot = true;
          }
        }
      }

      const canReadResources = Boolean(
        server.resourcesSupported && (server.mode === "enabled" || botBinding?.allTools),
      );
      if (canReadResources) {
        if (server.mode === "enabled") fromGlobalOn = true;
        if (botBinding?.allTools) fromBot = true;
      }

      if (toolCount > 0 || canReadResources) {
        rows.push({ server, toolCount, canReadResources, fromGlobalOn, fromBot });
      }
    }
    return rows;
  }, [showMCPSection, mcpServers, mcpServerDetails, boundBot?.mcpBindings]);

  const effectiveMCPTotalTools = useMemo(() => {
    if (!showMCPSection) return 0;
    const botByServer = new Map<string, MCPBinding>();
    for (const b of boundBot?.mcpBindings ?? []) botByServer.set(b.serverID, b);
    const ruleByServer = new Map<string, MCPBinding>();
    for (const b of s.mcpBindings) ruleByServer.set(b.serverID, b);

    let total = 0;
    for (const server of mcpServers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      const detail = mcpServerDetails.get(server.id);
      const botB = botByServer.get(server.id);
      const ruleB = ruleByServer.get(server.id);
      if (detail) {
        const globalOn = new Set<string>();
        const onDemand = new Set<string>();
        for (const tool of detail.tools) {
          const eff = effectiveMCPToolMode(detail.mode, tool.overrideMode || detail.toolModes?.[tool.name]);
          if (eff === "enabled") globalOn.add(tool.name);
          else if (eff === "on_demand") onDemand.add(tool.name);
        }
        const eff = new Set<string>(globalOn);
        for (const binding of [botB, ruleB]) {
          if (!binding || onDemand.size === 0) continue;
          if (binding.allTools) {
            for (const name of onDemand) eff.add(name);
          } else {
            for (const name of binding.tools ?? []) {
              if (onDemand.has(name)) eff.add(name);
            }
          }
        }
        total += eff.size;
      } else {
        const globalOnEst =
          server.mode === "enabled" ? Math.max(0, server.toolCount - server.onDemandToolCount) : 0;
        total += globalOnEst;
        if (server.onDemandToolCount > 0) {
          if (botB?.allTools || ruleB?.allTools) {
            total += server.onDemandToolCount;
          } else {
            const picked = new Set<string>([...(botB?.tools ?? []), ...(ruleB?.tools ?? [])]);
            total += Math.min(picked.size, server.onDemandToolCount);
          }
        }
      }
    }
    return total;
  }, [showMCPSection, mcpServers, mcpServerDetails, boundBot?.mcpBindings, s.mcpBindings]);

  const mcpErrorsByServerID = useMemo(() => {
    const map = new Map<string, string>();
    if (!showMCPSection) return map;
    for (const item of s.mcpBindings) {
      if (mcpServersQueryRes.isSuccess && !mcpServersByID.has(item.serverID)) {
        map.set(item.serverID, mcpText.bindingServerMissingNotice);
        continue;
      }
      if (!item.allTools && (item.tools?.length ?? 0) === 0) {
        map.set(item.serverID, mcpText.bindingSelectAtLeastOneTool);
      }
    }
    return map;
  }, [showMCPSection, s.mcpBindings, mcpServersQueryRes.isSuccess, mcpServersByID, locale]);

  const set = <K extends keyof FormState>(key: K, value: FormState[K]) => {
    setS((prev) => ({ ...prev, [key]: value }));
    if (key in errors) {
      setErrors((prev) => ({ ...prev, [key]: undefined }));
    }
  };

  const setTrigger = (nextTrigger: Trigger) => {
    setS((prev) => {
      if (prev.trigger === nextTrigger) return prev;
      const keepSessionRules = nextTrigger === "message" || nextTrigger === "event";
      const nextFilterEditor =
        nextTrigger === "message"
          ? editing && baseline.trigger === "message"
            ? baseline.filterEditor
            : createDefaultFilterEditor(true)
          : createDefaultFilterEditor(false);
      return {
        ...prev,
        trigger: nextTrigger,
        sessionRules: keepSessionRules ? prev.sessionRules : [],
        filterEditor: nextFilterEditor,
        debounceSeconds: nextTrigger === "message" ? prev.debounceSeconds : "",
        cron: nextTrigger === "cron" ? prev.cron || "0 9 * * *" : "",
        cronPreset: nextTrigger === "cron" ? prev.cronPreset || "daily" : "daily",
        cronTime: nextTrigger === "cron" ? prev.cronTime || "09:00" : "09:00",
        intervalValue: nextTrigger === "interval" ? prev.intervalValue || "30" : "30",
        intervalUnit: nextTrigger === "interval" ? prev.intervalUnit : "min",
        at: nextTrigger === "once" ? prev.at : "",
        events: nextTrigger === "event" ? prev.events : [],
      };
    });
    if (nextTrigger !== "message") {
      setPreviewOpen(false);
      setShowFilterErrors(false);
      tagErrorsRef.current = {};
      setTagErrors({});
    }
    setErrors((prev) => ({
      ...prev,
      at: undefined,
      everySeconds: undefined,
      cron: undefined,
      events: undefined,
      sessionRules: undefined,
      messageFilters: undefined,
      debounceSeconds: undefined,
    }));
  };

  const setFilterEditor = (updater: (prev: FilterEditorState) => FilterEditorState) => {
    setS((prev) => ({ ...prev, filterEditor: updater(prev.filterEditor) }));
    setErrors((prev) => (prev.messageFilters ? { ...prev, messageFilters: undefined } : prev));
  };

  const updateSingleFilter = (patch: Partial<{ target: SingleFilterTarget; contains: string[]; prefixes: string[]; ignorePrefixes: string[] }>) => {
    setFilterEditor((prev) => {
      if (prev.mode !== "single") return prev;
      if (
        patch.target !== undefined &&
        patch.target === prev.single.target &&
        patch.contains === undefined &&
        patch.prefixes === undefined &&
        patch.ignorePrefixes === undefined
      ) {
        return prev;
      }
      return {
        mode: "single",
        single: {
          ...prev.single,
          ...patch,
        },
      };
    });
  };

  const updateGroupFilter = (uid: string, patch: Partial<{ target: GroupFilterTarget; contains: string[]; prefixes: string[]; ignorePrefixes: string[] }>) => {
    setFilterEditor((prev) => {
      if (prev.mode !== "multi") return prev;
      let changed = false;
      const groups = prev.groups.map((g) => {
        if (g.uid !== uid) return g;
        if (
          patch.target !== undefined &&
          patch.target === g.target &&
          patch.contains === undefined &&
          patch.prefixes === undefined &&
          patch.ignorePrefixes === undefined
        ) {
          return g;
        }
        changed = true;
        return { ...g, ...patch };
      });
      return changed ? { mode: "multi", groups } : prev;
    });
  };

  const addOrFilterGroup = () => {
    setFilterEditor((prev) => {
      if (prev.mode === "multi") {
        if (prev.groups.length >= 20) return prev;
        return { mode: "multi", groups: [...prev.groups, createBlankGroup()] };
      }
      const b = prev.single;
      const baseGroups: FilterGroupDraft[] =
        b.target === "either"
          ? (["at", "direct"] as const).map((t) => ({
              uid: nextFilterGroupUid(),
              target: t,
              contains: [...b.contains],
              prefixes: [...b.prefixes],
              ignorePrefixes: [...b.ignorePrefixes],
            }))
          : [
              {
                uid: nextFilterGroupUid(),
                target: b.target,
                contains: [...b.contains],
                prefixes: [...b.prefixes],
                ignorePrefixes: [...b.ignorePrefixes],
              },
            ];
      return { mode: "multi", groups: [...baseGroups, createBlankGroup()] };
    });
  };

  const removeOrFilterGroup = (uid: string) => {
    const pruneKeys = [`${uid}:contains`, `${uid}:prefixes`, `${uid}:ignorePrefixes`];
    const nextRef = { ...tagErrorsRef.current };
    for (const k of pruneKeys) {
      delete nextRef[k];
      tagValidatorsRef.current.delete(k);
    }
    if (s.filterEditor.mode === "multi") {
      const rest = s.filterEditor.groups.filter((g) => g.uid !== uid);
      if (rest.length === 1) {
        const only = rest[0];
        const remap: Record<string, string | undefined> = {};
        for (const field of ["contains", "prefixes", "ignorePrefixes"] as const) {
          const prevErr = nextRef[`${only.uid}:${field}`];
          if (prevErr) remap[`single:${field}`] = prevErr;
        }
        tagErrorsRef.current = remap;
        setTagErrors(remap);
      } else {
        tagErrorsRef.current = nextRef;
        setTagErrors(nextRef);
      }
    } else {
      tagErrorsRef.current = nextRef;
      setTagErrors(nextRef);
    }
    setFilterEditor((prev) => {
      if (prev.mode !== "multi") return prev;
      const rest = prev.groups.filter((g) => g.uid !== uid);
      if (rest.length === 1) {
        const only = rest[0];
        return {
          mode: "single",
          single: {
            target: only.target,
            contains: [...only.contains],
            prefixes: [...only.prefixes],
            ignorePrefixes: [...only.ignorePrefixes],
          },
        };
      }
      return { mode: "multi", groups: rest };
    });
  };

  const setTagFieldError = useCallback((key: string, msg?: string) => {
    if (tagErrorsRef.current[key] === msg) return;
    const next = { ...tagErrorsRef.current, [key]: msg };
    if (!msg) delete next[key];
    tagErrorsRef.current = next;
    setTagErrors(next);
  }, []);

  const registerTagValidator = useCallback((key: string, fn: (() => boolean) | null) => {
    if (fn) {
      tagValidatorsRef.current.set(key, fn);
    } else {
      tagValidatorsRef.current.delete(key);
    }
  }, []);

  const visibleTagKeys = useCallback((state: FormState): string[] => {
    if (state.trigger !== "message") return [];
    if (state.filterEditor.mode === "single") {
      return ["single:contains", "single:prefixes", "single:ignorePrefixes"];
    }
    return state.filterEditor.groups.flatMap((g) => [
      `${g.uid}:contains`,
      `${g.uid}:prefixes`,
      `${g.uid}:ignorePrefixes`,
    ]);
  }, []);

  const collectVisibleTagErrorFieldKeys = useCallback(
    (state: FormState): string[] => {
      const keys = visibleTagKeys(state);
      const invalid: string[] = [];
      for (const key of keys) {
        const validator = tagValidatorsRef.current.get(key);
        const valid = validator ? validator() : true;
        if (!valid || Boolean(tagErrorsRef.current[key])) {
          invalid.push(`filter:${key}`);
        }
      }
      return invalid;
    },
    [visibleTagKeys],
  );

  const activeVisibleTagErrorMessages = useMemo(() => {
    const msgs: string[] = [];
    for (const key of visibleTagKeys(s)) {
      const msg = tagErrors[key];
      if (msg) msgs.push(msg);
    }
    return msgs;
  }, [s, tagErrors, visibleTagKeys]);

  const focusFirstInvalidInRoot = useCallback((keys: string[]) => {
    const form = formRootRef.current?.querySelector<HTMLFormElement>("form") ?? null;
    if (form) focusFields(form, keys);
  }, []);

  const previewDraftSignature = useMemo(
    () =>
      JSON.stringify({
        botID: s.botID.trim(),
        sessionRules: normalizeSessionRules(s.sessionRules),
        allow: s.allow,
        deny: s.deny,
        messageFilters: serializeMessageFilters(s.filterEditor),
      }),
    [s.botID, s.sessionRules, s.allow, s.deny, s.filterEditor],
  );

  const buildPreviewRequest = useCallback(
    (lookbackHours: number): PreviewHistoryReq | null => {
      const hasSessions = s.sessionRules.some((r) => Boolean(r.channelID));
      const hasEmpty = filterEditorHasEmptyGroup(s.filterEditor);
      const tagErrFieldKeys = collectVisibleTagErrorFieldKeys(s);
      if (!hasSessions || hasEmpty || tagErrFieldKeys.length > 0) {
        if (hasEmpty) setShowFilterErrors(true);
        const errs: Partial<Record<FieldErrorKey, () => string>> = {};
        if (!hasSessions) errs.sessionRules = () => automationsText.chooseAtLeastOneChannel;
        if (hasEmpty) errs.messageFilters = () => automationsText.filterEmptyGroupFooterError;
        setErrors((prev) => ({ ...prev, ...errs }));
        focusFirstInvalidInRoot([...Object.keys(errs), ...tagErrFieldKeys]);
        return null;
      }
      return {
        ...(baselineTask?.id ? { automationID: baselineTask.id } : {}),
        ...(s.botID.trim() ? { botID: s.botID.trim() } : {}),
        trigger: "message",
        sessionRules: normalizeSessionRules(s.sessionRules),
        senders: { allow: s.allow, deny: s.deny },
        messageFilters: serializeMessageFilters(s.filterEditor),
        lookbackHours,
      };
    },
    [
      baselineTask?.id,
      s,
      collectVisibleTagErrorFieldKeys,
      focusFirstInvalidInRoot,
    ],
  );

  const handleOpenPreview = () => {
    if (!buildPreviewRequest(168)) return;
    setPreviewOpen(true);
  };

  const applyScenario = (scen: ScenarioStarter) => {
    const next = scen.apply(s);
    setS(next);
    setActiveScenario(scen.key);
    scenarioSnapshotRef.current = JSON.stringify(next);
    setPendingScenario(null);
    setErrors({});
  };

  const handleScenarioClick = (scen: ScenarioStarter) => {
    if (JSON.stringify(s) === scenarioSnapshotRef.current) {
      applyScenario(scen);
      return;
    }
    setPendingScenario(scen);
  };

  const packages = useQuery({
    ...automationFunctionsQuery(),
    enabled: s.actionKind === "tool" || s.trigger === "event",
  });
  const managedPlugins = useQuery({
    ...pluginListQuery(true),
    enabled: Boolean(me?.admin && s.trigger === "event"),
  });
  const eventSourcePlugins = useMemo(
    () =>
      (managedPlugins.data ?? packages.data ?? []).filter(
        (pkg) => pkg.enabled && (pkg.permissions ?? []).includes("events.write"),
      ),
    [managedPlugins.data, packages.data],
  );
  const pluginRuntimeQueries = useQueries({
    queries: eventSourcePlugins.map((pkg) => ({
      ...pluginRuntimeQuery(pkg.name),
      enabled: s.trigger === "event",
    })),
  });
  const discoveredPluginEvents = useMemo(() => {
    const seen = new Set<string>();
    const out: Array<{ name: string; pluginName: string; pluginTitle: string }> = [];
    eventSourcePlugins.forEach((pkg, idx) => {
      const runtime = pluginRuntimeQueries[idx]?.data;
      const prefix = `plugin.${pkg.name}.`;
      for (const ev of runtime?.events ?? []) {
        if (!ev.type || !ev.type.startsWith(prefix) || seen.has(ev.type)) continue;
        seen.add(ev.type);
        out.push({
          name: ev.type,
          pluginName: pkg.name,
          pluginTitle: pkg.title || pkg.name,
        });
      }
    });
    return out;
  }, [eventSourcePlugins, pluginRuntimeQueries]);

  const unavailablePluginEvents = useMemo(() => {
    const knownPlugins = managedPlugins.data ?? packages.data;
    if (!knownPlugins) return [];
    const byName = new Map(knownPlugins.map((pkg) => [pkg.name, pkg] as const));
    const out: Array<{ name: string; reason: string }> = [];
    for (const ev of s.events) {
      const match = /^plugin\.([^.]+)\./.exec(ev);
      if (!match) continue;
      const pkg = byName.get(match[1]);
      if (!pkg) {
        out.push({ name: ev, reason: workbenchText.rulesEventGapNotInstalled });
      } else if (!pkg.enabled) {
        out.push({ name: ev, reason: workbenchText.rulesEventGapDisabled });
      } else if (!(pkg.permissions ?? []).includes("events.write")) {
        out.push({ name: ev, reason: workbenchText.rulesEventGapNotEmitted });
      }
    }
    return out;
  }, [s.events, managedPlugins.data, packages.data]);

  const toggleEventSelection = (eventName: string) => {
    const next = s.events.includes(eventName)
      ? s.events.filter((e) => e !== eventName)
      : [...s.events, eventName];
    set("events", next);
  };

  const functions = (packages.data ?? [])
    .filter((pkg) => pkg.enabled !== false)
    .flatMap((pkg) => (pkg.tools ?? []).map((fn) => ({ ...fn, package: pkg.name })));

  const selected = functions.find((fn) => fn.name === s.functionName);
  const unavailable =
    s.actionKind === "tool" && savedAction && !functions.some((fn) => fn.name === savedAction.tool);

  const isEditingSavedFunction = Boolean(savedAction && s.functionName === savedAction.tool);
  const declaredArgumentKinds = useMemo(() => declaredFunctionArgumentKinds(selected), [selected]);
  const displayedArgumentKinds = useMemo(() => {
    const kinds = new Set<LibraryBindingKind>(declaredArgumentKinds);
    if (isEditingSavedFunction && savedAction?.arguments) {
      for (const kind of libraryArguments) {
        if (savedAction.arguments[kind]) kinds.add(kind);
      }
    }
    return libraryArguments.filter((kind) => kinds.has(kind));
  }, [declaredArgumentKinds, isEditingSavedFunction, savedAction]);

  function updateInvalidInput(path: string, error?: InputProblem) {
    setInvalidJSON((previous) => {
      const next = { ...previous };
      for (const key of Object.keys(next)) if (key === path || key.startsWith(path + "/")) delete next[key];
      if (error) next[path] = error;
      return next;
    });
  }

  function focusFields(form: HTMLFormElement | null, keys: string[], schemaProblems: Record<string, InputProblem> = {}) {
    if (!form || !keys.length) return;
    if (focusFrameRef.current !== undefined) cancelAnimationFrame(focusFrameRef.current);
    focusFrameRef.current = requestAnimationFrame(() => {
      focusFrameRef.current = undefined;
      const wrapper = form.querySelector<HTMLElement>(keys.map((key) => `[data-field="${key}"]`).join(","));
      wrapper?.closest<HTMLDetailsElement>("details")?.setAttribute("open", "");
      const field =
        Array.from(wrapper?.querySelectorAll<HTMLElement>("[data-input-path]") ?? []).find((element) =>
          Object.hasOwn(schemaProblems, element.dataset.inputPath!),
        ) ?? wrapper;
      const control =
        field?.querySelector<HTMLElement>('[aria-invalid="true"]') ??
        field?.querySelector<HTMLElement>("input, textarea, select") ??
        field?.querySelector<HTMLElement>("button");
      const target =
        control && !control.matches(":disabled") ? control : field?.querySelector<HTMLElement>('[role="alert"]');
      if (target && target !== control) target.tabIndex = -1;
      target?.focus();
      target?.scrollIntoView?.({ block: "center", behavior: "smooth" });
    });
  }

  const hasEditChanges = useMemo(() => {
    if (!editing || !baselineTask) return true;
    try {
      return Object.keys(buildBody(s, baselineTask, unavailable, selected)).length > 0;
    } catch {
      return true;
    }
  }, [editing, baselineTask, s, unavailable, selected]);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    if (focusFrameRef.current !== undefined) {
      cancelAnimationFrame(focusFrameRef.current);
      focusFrameRef.current = undefined;
    }
    setSaveError(undefined);
    const found = validate(s, editing, baseline);
    let schemaProblems: Record<string, InputProblem> = {};
    if (s.actionKind === "tool") {
      schemaProblems = { ...invalidJSON };
      const unchanged =
        savedAction &&
        s.functionName === savedAction.tool &&
        s.functionInput === initial(baselineTask).functionInput &&
        !Object.keys(invalidJSON).length;
      if (!unavailable && !unchanged) {
        if (!selected) found.functionName = () => automationsText.chooseAnAvailableFunction;
        try {
          Object.assign(
            schemaProblems,
            inputErrors(
              (selected?.inputSchema ?? {}) as InputSchema,
              parseJSONObject(s.functionInput, () => automationsText.functionInput),
            ),
          );
        } catch (error) {
          found.functionInput = () => errorMessage(error);
        }
      } else {
        schemaProblems = {};
      }
      if (Object.keys(schemaProblems).length) found.functionInput = () => automationsText.checkTheFunctionInput;
    }
    setInputProblems(schemaProblems);
    setErrors(found);
    if (found.messageFilters) {
      setShowFilterErrors(true);
    }
    if (showMCPSection && mcpErrorsByServerID.size > 0) {
      setMcpValidationTriggered(true);
    }
    const tagErrFieldKeys = collectVisibleTagErrorFieldKeys(s);
    if (Object.keys(found).length || tagErrFieldKeys.length > 0) {
      focusFields(form, [...Object.keys(found), ...tagErrFieldKeys], schemaProblems);
      return;
    }
    if (showMCPSection && mcpErrorsByServerID.size > 0) {
      return;
    }
    const body = buildBody(s, baselineTask, unavailable, selected);
    if (editing && Object.keys(body).length === 0) {
      return;
    }
    const submittedDedupKey = typeof body.dedupKey === "string" ? body.dedupKey.trim() : "";
    setPending(true);
    try {
      await onSubmit(body);
    } catch (error) {
      if (isDedupKeyConflictError(error, submittedDedupKey)) {
        setErrors((prev) => ({ ...prev, dedupKey: () => automationsText.errDedupKeyConflict }));
        focusFields(form, ["dedupKey"]);
      } else {
        setSaveError(() => () => errorMessage(error));
      }
    } finally {
      setPending(false);
    }
  }

  const tierSpecs = getPermissionTierSpecs();
  const activeTierSpec = tierSpecs.find((spec) => spec.mode === s.permissionMode) ?? tierSpecs[1];
  const ownerDisplay = boundBot ? boundBot.name : s.botID || automationsText.previewStandalone;

  const maxStepsVal = int(s.agentMaxSteps);
  const advancedSummary = [
    ...(s.actionKind === "agent"
      ? [
          ...(s.agentModel.trim() ? [formatMessage(automationsText.summaryModel, { model: s.agentModel.trim() })] : []),
          maxStepsVal > 0
            ? formatMessage(automationsText.summaryMaxSteps, { count: maxStepsVal })
            : automationsText.summaryDefaultSteps,
          ...(s.agentReasoning
            ? [formatMessage(automationsText.summaryReasoning, { level: reasoningLabel(s.agentReasoning) })]
            : []),
        ]
      : []),
    formatMessage(automationsText.summaryPreload, { count: int(s.recentMessages) }),
    ...(s.dedupKey.trim() ? [automationsText.summaryDedupSet] : []),
    ...(s.allow.length + s.deny.length > 0
      ? [formatMessage(automationsText.summaryEntityFilter, { count: s.allow.length + s.deny.length })]
      : []),
  ].join(" · ");

  const triggerCard = TRIGGER_CARDS.find((c) => c.id === s.trigger) ?? TRIGGER_CARDS[0];
  const intervalSecs = computeIntervalSeconds(s);
  const baselineIntervalSecs = baseline.trigger === "interval" ? computeIntervalSeconds(baseline) : 0;
  const intervalSummary = (() => {
    const val = Math.max(1, int(s.intervalValue) || 1);
    if (s.intervalUnit === "sec") return formatMessage(automationsText.previewEverySec, { count: val });
    return s.intervalUnit === "hour"
      ? formatMessage(automationsText.previewEveryHour, { count: val })
      : formatMessage(automationsText.previewEveryMin, { count: val });
  })();

  const triggerSummary = (() => {
    switch (s.trigger) {
      case "message": {
        const scopeCount = s.sessionRules.filter((r) => r.channelID).length;
        const scopePart = scopeCount
          ? formatMessage(automationsText.previewSessionsCount, { count: scopeCount })
          : automationsText.previewNoSessions;
        const filterPart =
          s.filterEditor.mode === "multi"
            ? formatMessage(automationsText.filterSummaryMultiGroups, {
                count: s.filterEditor.groups.length,
              })
            : filterTargetLabel(s.filterEditor.single.target);
        const deb = int(s.debounceSeconds);
        return [
          scopePart,
          filterPart,
          ...(deb > 0 ? [formatMessage(automationsText.summaryDebounce, { seconds: deb })] : []),
        ].join(" · ");
      }
      case "cron":
        return s.cron.trim()
          ? formatSchedule({ trigger: "cron", cron: s.cron.trim(), messageFilters: [] })
          : automationsText.triggerCardCronLabel;
      case "interval":
        return intervalSummary;
      case "once":
        return s.at ? formatDateTime(fromLocalInput(s.at)) : automationsText.triggerCardOnceLabel;
      case "event":
        return s.events.length ? s.events.join(", ") : automationsText.triggerCardEventLabel;
      case "manual":
        return automationsText.triggerCardManualLabel;
    }
  })();

  const actionSummary = (() => {
    if (s.actionKind === "agent") return automationsText.actionKindAgent;
    if (s.actionKind === "script") {
      return s.scriptSource === "path" && s.scriptPath.trim()
        ? `${automationsText.actionKindScript} · ${s.scriptPath.trim()}`
        : `${automationsText.actionKindScript} · ${automationsText.scriptSourceInline}`;
    }
    return s.functionName ? `${automationsText.actionKindFunction} · ${s.functionName}` : automationsText.actionKindFunction;
  })();

  const permTail =
    s.permissionMode === "read_only"
      ? automationsText.previewTailReadOnly
      : s.permissionMode === "full_access"
        ? automationsText.previewTailFullAccess
        : automationsText.previewTailStandard;

  const summarySentence = (() => {
    switch (s.trigger) {
      case "message": {
        if (s.filterEditor.mode === "multi") {
          return formatMessage(automationsText.previewSentenceMessageMulti, {
            actor: ownerDisplay,
            action: actionSummary,
            permTail,
          });
        }
        const sf = s.filterEditor.single;
        const hasText = sf.contains.length > 0 || sf.prefixes.length > 0 || sf.ignorePrefixes.length > 0;
        const targetText = filterTargetLabel(sf.target);
        return formatMessage(
          hasText ? automationsText.previewSentenceMessageWithText : automationsText.previewSentenceMessage,
          {
            filter: targetText,
            actor: ownerDisplay,
            action: actionSummary,
            permTail,
          },
        );
      }
      case "cron":
        return formatMessage(automationsText.previewSentenceCron, {
          cron: triggerSummary,
          actor: ownerDisplay,
          action: actionSummary,
          permTail,
        });
      case "interval":
        return formatMessage(automationsText.previewSentenceInterval, {
          interval: intervalSummary,
          actor: ownerDisplay,
          action: actionSummary,
          permTail,
        });
      case "once":
        return formatMessage(automationsText.previewSentenceOnce, {
          time: triggerSummary,
          actor: ownerDisplay,
          action: actionSummary,
          permTail,
        });
      case "event":
        return formatMessage(automationsText.previewSentenceEvent, {
          events: triggerSummary,
          actor: ownerDisplay,
          action: actionSummary,
          permTail,
        });
      case "manual":
        return formatMessage(automationsText.previewSentenceManual, {
          actor: ownerDisplay,
          action: actionSummary,
          permTail,
        });
    }
  })();

  const hasEmptyFilterGroup = s.trigger === "message" && filterEditorHasEmptyGroup(s.filterEditor);
  const hasVisibleTagError = activeVisibleTagErrorMessages.length > 0;
  const step1Done = Boolean(s.name.trim());
  const step2Done = (() => {
    if (s.trigger === "message") {
      return s.sessionRules.filter((r) => r.channelID).length > 0 && !hasEmptyFilterGroup && !hasVisibleTagError;
    }
    if (s.trigger === "cron") return isValidFiveFieldCron(s.cron);
    if (s.trigger === "interval") {
      return (
        intervalSecs >= MIN_INTERVAL_SECONDS ||
        (editing && baseline.trigger === "interval" && intervalSecs > 0 && intervalSecs === baselineIntervalSecs)
      );
    }
    if (s.trigger === "once") return Boolean(s.at);
    if (s.trigger === "event") return s.events.length > 0;
    return true;
  })();
  const step3Done = (() => {
    if (s.actionKind === "agent") return Boolean(s.agentPrompt.trim());
    if (s.actionKind === "script") {
      return s.scriptSource === "path" ? s.scriptPath.trim().startsWith("/") : Boolean(s.scriptCode.trim());
    }
    return Boolean(s.functionName.trim()) || Boolean(unavailable);
  })();
  const [st1, st2, st3, st4] = computeStepStatuses([step1Done, step2Done, step3Done, true]);

  const footerSummary = (() => {
    if (hasVisibleTagError) {
      return { text: activeVisibleTagErrorMessages[0], isError: true };
    }
    if (showFilterErrors && hasEmptyFilterGroup) {
      return { text: automationsText.filterEmptyGroupFooterError, isError: true };
    }
    if (editing && !hasEditChanges) return { text: automationsText.noChangesYet, isError: false };
    if (!step1Done) return { text: automationsText.nameIsRequired, isError: true };
    if (!step2Done) {
      if (s.trigger === "message") {
        return {
          text: hasEmptyFilterGroup
            ? automationsText.filterEmptyGroupFooterError
            : automationsText.chooseAtLeastOneChannel,
          isError: true,
        };
      }
      if (s.trigger === "cron") return { text: automationsText.enterAFiveFieldSchedule, isError: true };
      if (s.trigger === "interval") return { text: automationsText.intervalInvalidError, isError: true };
      if (s.trigger === "once") return { text: automationsText.chooseARunTime, isError: true };
      if (s.trigger === "event") return { text: automationsText.enterAtLeastOneEventName, isError: true };
    }
    if (!step3Done) {
      if (s.actionKind === "agent") return { text: automationsText.enterAgentPrompt, isError: true };
      if (s.actionKind === "script") {
        return {
          text: s.scriptSource === "path" ? automationsText.enterScriptPath : automationsText.enterScriptCode,
          isError: true,
        };
      }
      return { text: automationsText.chooseAnInstalledFunction, isError: true };
    }
    return {
      text: formatMessage(automationsText.footerSummaryTriggerPerm, {
        trigger: triggerCard.label(),
        perm: activeTierSpec.label,
      }),
      isError: false,
    };
  })();

  const resolvedSubmitLabel = submitLabel ?? automationsText.save;
  const submitDisabled = pending || (editing && !hasEditChanges);
  const previewTip = editing
    ? automationsText.previewTipEdit
    : isReactiveTrigger(s.trigger)
      ? automationsText.previewTipCreateTrial
      : automationsText.previewTipCreateRunNow;

  return (
    <div ref={formRootRef} className="relative flex min-h-0 flex-1 flex-col overflow-hidden">
      <GuidedFormLayout
        ariaLabel={editing ? automationsText.guidedFormAriaEdit : automationsText.guidedFormAriaCreate}
        title={editing ? automationsText.guidedEditTitle : automationsText.guidedNewTitle}
        description={editing ? automationsText.guidedEditDesc : automationsText.guidedNewDesc}
        onSubmit={(e) => void submit(e)}
        submitEnabled={!submitDisabled}
        previewAriaLabel={automationsText.previewAria}
        previewTitle={automationsText.previewTitle}
        preview={
          <>
            <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3 overflow-hidden rounded-card border border-border-subtle bg-card p-3.5">
              <div className="flex min-w-0 items-center gap-2">
                {boundBot ? (
                  <BotAvatar id={boundBot.id} avatar={boundBot.avatar} name={boundBot.name} disabled={!boundBot.enabled} size="sm" />
                ) : (
                  <span
                    aria-hidden="true"
                    className="flex size-6 shrink-0 items-center justify-center rounded-control border border-border bg-muted text-[11px] font-semibold text-foreground"
                  >
                    {botInitials(ownerDisplay)}
                  </span>
                )}
                <span
                  title={s.name.trim() || automationsText.previewUnnamed}
                  className="min-w-0 truncate text-sm font-semibold text-foreground"
                >
                  {s.name.trim() || automationsText.previewUnnamed}
                </span>
              </div>

              <p className="min-w-0 wrap-anywhere text-xs leading-relaxed text-foreground/85">{summarySentence}</p>

              <dl className="grid min-w-0 gap-1.5 border-t border-border-subtle pt-2.5 text-xs">
                <div className="grid grid-cols-[44px_minmax(0,1fr)] gap-2">
                  <dt className="text-muted-foreground">{automationsText.previewFactOwner}</dt>
                  <dd title={ownerDisplay} className="min-w-0 truncate text-foreground">
                    {ownerDisplay}
                  </dd>
                </div>
                <div className="grid grid-cols-[44px_minmax(0,1fr)] gap-2">
                  <dt className="text-muted-foreground">{automationsText.previewFactTrigger}</dt>
                  <dd className="min-w-0 wrap-anywhere text-foreground">{triggerSummary}</dd>
                </div>
                {s.trigger === "message" && (
                  <div className="grid grid-cols-[44px_minmax(0,1fr)] gap-2">
                    <dt className="leading-5 text-muted-foreground">{automationsText.previewFactFilter}</dt>
                    <dd className="grid min-w-0 gap-1.5">
                      <MessageFilterBadges editorState={s.filterEditor} orInline showEmptyFallback />
                    </dd>
                  </div>
                )}
                <div className="grid grid-cols-[44px_minmax(0,1fr)] gap-2">
                  <dt className="text-muted-foreground">{automationsText.previewFactAction}</dt>
                  <dd className="min-w-0 truncate text-foreground">{actionSummary}</dd>
                </div>
                <div className="grid grid-cols-[44px_minmax(0,1fr)] gap-2">
                  <dt className="text-muted-foreground">{automationsText.previewFactPerm}</dt>
                  <dd
                    className={cn(
                      "min-w-0 font-medium",
                      s.permissionMode === "full_access" ? "text-warning" : "text-foreground",
                    )}
                  >
                    {activeTierSpec.label}
                  </dd>
                </div>
                {showMCPSection && (
                  <div className="grid grid-cols-[44px_minmax(0,1fr)] gap-2">
                    <dt className="text-muted-foreground">MCP</dt>
                    <dd className="min-w-0 text-foreground tabular">
                      {s.permissionMode === "read_only"
                        ? zh
                          ? "只读下停用工具"
                          : "Tools blocked in read-only"
                        : formatMessage(mcpText.summaryTotalCount, { count: effectiveMCPTotalTools })}
                    </dd>
                  </div>
                )}
              </dl>
            </div>

            <div className="flex min-w-0 items-start gap-2 rounded-card bg-sidebar p-3 text-xs leading-relaxed text-sidebar-foreground">
              <Play className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
              <span className="min-w-0 wrap-anywhere">{previewTip}</span>
            </div>
          </>
        }
        footer={
          <>
            {onCancel && (
              <Button type="button" variant="ghost" size="sm" onClick={onCancel} disabled={pending}>
                {automationsText.cancel}
              </Button>
            )}
            {!editing && (
              <label className="ml-1 inline-flex cursor-pointer items-center gap-2 whitespace-nowrap text-xs text-foreground">
                <Checkbox
                  checked={s.enabled}
                  onCheckedChange={(checked) => set("enabled", checked === true)}
                />
                <span>{automationsText.enableAfterCreate}</span>
              </label>
            )}
            <span
              className={cn(
                "min-w-0 flex-1 truncate text-right text-xs",
                footerSummary.isError ? "text-destructive" : "text-muted-foreground",
              )}
            >
              {footerSummary.text}
            </span>
            <Button type="submit" loading={pending} disabled={submitDisabled}>
              <span>{resolvedSubmitLabel}</span>
              <kbd aria-hidden="true" className="ml-0.5 rounded bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] opacity-85">
                {modShortcut("↵")}
              </kbd>
            </Button>
          </>
        }
      >
        {topNotice && <div className="mb-4">{topNotice}</div>}

        <GuidedStep
          step={1}
          title={automationsText.sectionIdentityTitle}
          description={automationsText.sectionIdentityDesc}
          status={st1}
        >
          {showTemplates && !editing && (
            <div className="grid gap-2">
              <span className="text-xs font-medium text-foreground">{automationsText.scenarioStarterLabel}</span>
              <div className="@container min-w-0">
                <div className="grid gap-2 @[480px]:grid-cols-3">
                  {SCENARIO_STARTERS.map((scen) => {
                    const Icon = scen.icon;
                    const active = activeScenario === scen.key;
                    return (
                      <button
                        key={scen.key}
                        type="button"
                        aria-pressed={active}
                        onClick={() => handleScenarioClick(scen)}
                        className={cn(
                          "flex flex-col items-start gap-1 rounded-card border bg-card px-3 py-2.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                          active
                            ? "border-primary ring-1 ring-primary"
                            : "border-border hover:border-ring",
                        )}
                      >
                        <span className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                          <Icon className="size-3.5 shrink-0 text-sidebar-foreground" aria-hidden />
                          <span>{scen.label()}</span>
                        </span>
                        <span className="text-[11.5px] leading-snug text-muted-foreground">{scen.desc()}</span>
                      </button>
                    );
                  })}
                </div>
              </div>
              {pendingScenario ? (
                <div
                  role="alertdialog"
                  aria-label={automationsText.scenarioStarterLabel}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3 py-2 text-xs text-warning"
                >
                  <span>
                    {formatMessage(automationsText.scenarioReplaceConfirmText, {
                      name: pendingScenario.label(),
                    })}
                  </span>
                  <div className="flex items-center gap-1.5">
                    <Button type="button" size="sm" variant="outline" onClick={() => setPendingScenario(null)}>
                      {automationsText.scenarioKeepDraftBtn}
                    </Button>
                    <Button type="button" size="sm" onClick={() => applyScenario(pendingScenario)}>
                      {automationsText.scenarioReplaceBtn}
                    </Button>
                  </div>
                </div>
              ) : (
                <p className="text-xs text-muted-foreground">{automationsText.scenarioStarterHint}</p>
              )}
            </div>
          )}

          <FormRow cols={2}>
            <Field label={automationsText.name} fieldKey="name" required error={errors.name?.()}>
              {(p) => (
                <Input
                  {...p}
                  placeholder={automationsText.namePlaceholder}
                  value={s.name}
                  onChange={(e) => set("name", e.target.value)}
                />
              )}
            </Field>
            <Field
              label={automationsText.owningBotLabel}
              fieldKey="botID"
              hint={s.botID ? automationsText.owningBotHint : automationsText.owningBotStandaloneHint}
            >
              {(p) => (
                <NativeSelect {...p} value={s.botID} onChange={(e) => set("botID", e.target.value)}>
                  <option value="">{automationsText.standaloneRuleOption}</option>
                  {botList.map((bot) => (
                    <option key={bot.id} value={bot.id}>
                      {bot.name} ({bot.slug})
                      {bot.enabled ? "" : automationsText.botDisabledSuffix}
                    </option>
                  ))}
                  {s.botID && !botList.some((bot) => bot.id === s.botID) && (
                    <option value={s.botID}>{s.botID}</option>
                  )}
                </NativeSelect>
              )}
            </Field>
          </FormRow>
        </GuidedStep>

        <GuidedStep
          step={2}
          title={automationsText.sectionTriggerTitle}
          description={automationsText.sectionTriggerDesc}
          status={st2}
        >
          <Field label={automationsText.triggerType} fieldKey="trigger">
            {() => (
              <div className="@container min-w-0">
                <div
                  role="radiogroup"
                  aria-label={automationsText.triggerType}
                  className="grid gap-2 @[440px]:grid-cols-2 @[560px]:grid-cols-3"
                >
                  {TRIGGER_CARDS.map((card) => {
                    const Icon = card.icon;
                    const selectedCard = s.trigger === card.id;
                    return (
                      <button
                        key={card.id}
                        type="button"
                        role="radio"
                        aria-checked={selectedCard}
                        onClick={() => setTrigger(card.id)}
                        className={cn(
                          "flex h-[52px] items-center gap-2.5 rounded-card border bg-card px-2.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                          selectedCard
                            ? "border-primary ring-1 ring-primary"
                            : "border-border hover:border-ring",
                        )}
                      >
                        <span
                          className={cn(
                            "flex size-7 shrink-0 items-center justify-center rounded-control",
                            card.tileClass,
                          )}
                        >
                          <Icon className="size-3.5" aria-hidden />
                        </span>
                        <span className="flex min-w-0 flex-col">
                          <span className="truncate text-xs font-semibold text-foreground">{card.label()}</span>
                          <span className="truncate text-[11px] text-muted-foreground">{card.desc()}</span>
                        </span>
                      </button>
                    );
                  })}
                </div>
              </div>
            )}
          </Field>

          <div className="ml-0.5 grid min-w-0 gap-4 border-l-2 border-border-subtle pl-3.5">
            {s.trigger === "message" && (
              <>
                <div role="group" aria-label={automationsText.watchedSessionsLabel} className="grid min-w-0">
                  <Field
                    label={automationsText.watchedSessionsLabel}
                    fieldKey="sessionRules"
                    required
                    error={errors.sessionRules?.()}
                  >
                    {() => (
                      <SessionRulesEditor
                        triggerSelf
                        value={s.sessionRules}
                        onChange={(v) => set("sessionRules", v)}
                      />
                    )}
                  </Field>
                </div>
                {s.sessionRules.some((rule) =>
                  Boolean(rule.channelID && channelsQuery.data?.find((c) => c.id === rule.channelID)?.remote),
                ) && (
                  <div
                    role="status"
                    data-remote-channel-event-hint=""
                    className="flex items-start gap-2 rounded-card border border-border-subtle bg-muted/40 px-3 py-2 text-xs text-muted-foreground"
                  >
                    <Info className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span>{automationsText.remoteChannelEventHint}</span>
                  </div>
                )}

                {s.filterEditor.mode === "single" && (
                  <Field
                    label={automationsText.filterTargetLabel}
                    fieldKey="filterMode"
                    hint={filterTargetHint(s.filterEditor.single.target)}
                  >
                    {() => (
                      <SegmentedControl<SingleFilterTarget>
                        ariaLabel={automationsText.filterTargetLabel}
                        value={s.filterEditor.mode === "single" ? s.filterEditor.single.target : "all"}
                        onChange={(v) => updateSingleFilter({ target: v })}
                        options={[
                          { value: "all", label: automationsText.filterTargetAll },
                          { value: "at", label: automationsText.filterTargetAt },
                          { value: "direct", label: automationsText.filterTargetDirect },
                          { value: "either", label: automationsText.filterTargetEither },
                          ...(s.filterEditor.mode === "single" && s.filterEditor.single.target === "at_and_direct"
                            ? [{ value: "at_and_direct" as const, label: automationsText.filterTargetAtAndDirect }]
                            : []),
                        ]}
                      />
                    )}
                  </Field>
                )}

                <div
                  role="group"
                  aria-label={
                    s.filterEditor.mode === "multi"
                      ? automationsText.filterSectionMultiTitle
                      : automationsText.filterSectionSingleTitle
                  }
                  data-content-filters=""
                  className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-4 border-t border-border-subtle pt-4"
                >
                  <div className="grid gap-1">
                    <h3 className="text-sm font-semibold text-foreground">
                      {s.filterEditor.mode === "multi"
                        ? automationsText.filterSectionMultiTitle
                        : automationsText.filterSectionSingleTitle}
                    </h3>
                    <p className="text-xs text-muted-foreground">
                      {s.filterEditor.mode === "multi"
                        ? automationsText.filterSectionMultiDesc
                        : automationsText.filterSectionSingleDesc}
                    </p>
                  </div>

                  {s.filterEditor.mode === "single" ? (
                    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-4">
                      <Field
                        label={automationsText.filterContainsLabel}
                        fieldKey="filter:single:contains"
                        hint={automationsText.filterContainsHint}
                        error={tagErrors["single:contains"]}
                      >
                        {(p) => (
                          <TagInput
                            {...p}
                            value={s.filterEditor.mode === "single" ? s.filterEditor.single.contains : []}
                            onChange={(next) => updateSingleFilter({ contains: next })}
                            placeholder={automationsText.filterContainsPlaceholder}
                            ariaLabel={automationsText.filterContainsLabel}
                            maxItems={20}
                            maxRunes={128}
                            onError={(msg) => setTagFieldError("single:contains", msg)}
                            registerValidator={(fn) => registerTagValidator("single:contains", fn)}
                          />
                        )}
                      </Field>
                      <FormRow cols={2}>
                        <Field
                          label={automationsText.filterPrefixesLabel}
                          fieldKey="filter:single:prefixes"
                          hint={automationsText.filterPrefixesHint}
                          error={tagErrors["single:prefixes"]}
                        >
                          {(p) => (
                            <TagInput
                              {...p}
                              mono
                              preserveTrailingSpace
                              value={s.filterEditor.mode === "single" ? s.filterEditor.single.prefixes : []}
                              onChange={(next) => updateSingleFilter({ prefixes: next })}
                              placeholder={automationsText.filterPrefixesPlaceholder}
                              ariaLabel={automationsText.filterPrefixesLabel}
                              maxItems={10}
                              maxRunes={64}
                              onError={(msg) => setTagFieldError("single:prefixes", msg)}
                              registerValidator={(fn) => registerTagValidator("single:prefixes", fn)}
                            />
                          )}
                        </Field>
                        <Field
                          label={automationsText.filterIgnorePrefixesLabel}
                          fieldKey="filter:single:ignorePrefixes"
                          hint={automationsText.filterIgnorePrefixesHint}
                          error={tagErrors["single:ignorePrefixes"]}
                        >
                          {(p) => (
                            <TagInput
                              {...p}
                              mono
                              preserveTrailingSpace
                              value={s.filterEditor.mode === "single" ? s.filterEditor.single.ignorePrefixes : []}
                              onChange={(next) => updateSingleFilter({ ignorePrefixes: next })}
                              placeholder={automationsText.filterIgnorePrefixesPlaceholder}
                              ariaLabel={automationsText.filterIgnorePrefixesLabel}
                              maxItems={10}
                              maxRunes={64}
                              onError={(msg) => setTagFieldError("single:ignorePrefixes", msg)}
                              registerValidator={(fn) => registerTagValidator("single:ignorePrefixes", fn)}
                            />
                          )}
                        </Field>
                      </FormRow>
                    </div>
                  ) : (
                    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2.5">
                      {s.filterEditor.groups.map((group, idx) => {
                        const groupEmpty = isFilterGroupEmpty(group);
                        const groupInvalid = showFilterErrors && groupEmpty;
                        return (
                          <div key={group.uid} className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2.5">
                            {idx > 0 && (
                              <div
                                aria-hidden="true"
                                className="flex items-center gap-3 text-xs text-muted-foreground before:h-px before:flex-1 before:bg-border-subtle after:h-px after:flex-1 after:bg-border-subtle"
                              >
                                {automationsText.filterOrDivider}
                              </div>
                            )}
                            <section
                              data-filter-group=""
                              data-field={groupEmpty ? "messageFilters" : undefined}
                              aria-label={formatMessage(automationsText.filterGroupTitle, { index: idx + 1 })}
                              className={cn(
                                "grid min-w-0 grid-cols-[minmax(0,1fr)] gap-4 rounded-card border bg-card/50 p-3.5",
                                groupInvalid && "border-destructive",
                              )}
                            >
                              <div className="flex min-h-7 items-center gap-2">
                                <h4 className="text-xs font-semibold text-foreground">
                                  {formatMessage(automationsText.filterGroupTitle, { index: idx + 1 })}
                                </h4>
                                <span className="min-w-0 truncate text-xs text-muted-foreground">
                                  {automationsText.filterGroupAndNote}
                                </span>
                                <span className="flex-1" />
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={formatMessage(automationsText.filterRemoveGroupAria, {
                                    index: idx + 1,
                                  })}
                                  title={formatMessage(automationsText.filterRemoveGroupAria, {
                                    index: idx + 1,
                                  })}
                                  onClick={() => removeOrFilterGroup(group.uid)}
                                  className="text-muted-foreground hover:text-foreground"
                                >
                                  <Trash2 className="size-3.5" aria-hidden />
                                </Button>
                              </div>

                              <Field
                                label={automationsText.filterTargetLabel}
                                hint={filterTargetHint(group.target)}
                              >
                                {() => (
                                  <SegmentedControl<GroupFilterTarget>
                                    ariaLabel={automationsText.filterTargetLabel}
                                    value={group.target}
                                    onChange={(v) => updateGroupFilter(group.uid, { target: v })}
                                    options={[
                                      { value: "all", label: automationsText.filterTargetAll },
                                      { value: "at", label: automationsText.filterTargetAt },
                                      { value: "direct", label: automationsText.filterTargetDirect },
                                      ...(group.target === "at_and_direct"
                                        ? [{ value: "at_and_direct" as const, label: automationsText.filterTargetAtAndDirect }]
                                        : []),
                                    ]}
                                  />
                                )}
                              </Field>

                              <Field
                                label={automationsText.filterContainsLabel}
                                fieldKey={`filter:${group.uid}:contains`}
                                hint={automationsText.filterContainsHint}
                                error={tagErrors[`${group.uid}:contains`]}
                              >
                                {(p) => (
                                  <TagInput
                                    {...p}
                                    value={group.contains}
                                    onChange={(next) => updateGroupFilter(group.uid, { contains: next })}
                                    placeholder={automationsText.filterContainsPlaceholder}
                                    ariaLabel={automationsText.filterContainsLabel}
                                    maxItems={20}
                                    maxRunes={128}
                                    onError={(msg) => setTagFieldError(`${group.uid}:contains`, msg)}
                                    registerValidator={(fn) => registerTagValidator(`${group.uid}:contains`, fn)}
                                  />
                                )}
                              </Field>

                              <FormRow cols={2}>
                                <Field
                                  label={automationsText.filterPrefixesLabel}
                                  fieldKey={`filter:${group.uid}:prefixes`}
                                  hint={automationsText.filterPrefixesHint}
                                  error={tagErrors[`${group.uid}:prefixes`]}
                                >
                                  {(p) => (
                                    <TagInput
                                      {...p}
                                      mono
                                      preserveTrailingSpace
                                      value={group.prefixes}
                                      onChange={(next) => updateGroupFilter(group.uid, { prefixes: next })}
                                      placeholder={automationsText.filterPrefixesPlaceholder}
                                      ariaLabel={automationsText.filterPrefixesLabel}
                                      maxItems={10}
                                      maxRunes={64}
                                      onError={(msg) => setTagFieldError(`${group.uid}:prefixes`, msg)}
                                      registerValidator={(fn) => registerTagValidator(`${group.uid}:prefixes`, fn)}
                                    />
                                  )}
                                </Field>
                                <Field
                                  label={automationsText.filterIgnorePrefixesLabel}
                                  fieldKey={`filter:${group.uid}:ignorePrefixes`}
                                  hint={automationsText.filterIgnorePrefixesHint}
                                  error={tagErrors[`${group.uid}:ignorePrefixes`]}
                                >
                                  {(p) => (
                                    <TagInput
                                      {...p}
                                      mono
                                      preserveTrailingSpace
                                      value={group.ignorePrefixes}
                                      onChange={(next) => updateGroupFilter(group.uid, { ignorePrefixes: next })}
                                      placeholder={automationsText.filterIgnorePrefixesPlaceholder}
                                      ariaLabel={automationsText.filterIgnorePrefixesLabel}
                                      maxItems={10}
                                      maxRunes={64}
                                      onError={(msg) => setTagFieldError(`${group.uid}:ignorePrefixes`, msg)}
                                      registerValidator={(fn) => registerTagValidator(`${group.uid}:ignorePrefixes`, fn)}
                                    />
                                  )}
                                </Field>
                              </FormRow>

                              {groupInvalid && (
                                <p role="alert" className="text-xs text-destructive">
                                  {automationsText.filterEmptyGroupError}
                                </p>
                              )}
                            </section>
                          </div>
                        );
                      })}
                    </div>
                  )}

                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={s.filterEditor.mode === "multi" && s.filterEditor.groups.length >= 20}
                      onClick={addOrFilterGroup}
                    >
                      <Plus className="size-3.5" aria-hidden />
                      {automationsText.filterAddOrGroup}
                    </Button>
                    <span className="text-xs text-muted-foreground">{automationsText.filterOrHint}</span>
                  </div>
                </div>

                <div className="border-t border-border-subtle pt-4">
                  <Field
                    label={automationsText.debounceSeconds}
                    fieldKey="debounceSeconds"
                    error={errors.debounceSeconds?.()}
                    hint={automationsText.debounceSecondsHint}
                  >
                    {(p) => (
                      <Input
                        {...p}
                        type="number"
                        min={0}
                        inputMode="numeric"
                        className="max-w-[240px]"
                        value={s.debounceSeconds}
                        onChange={(e) => set("debounceSeconds", e.target.value)}
                      />
                    )}
                  </Field>
                </div>

                {!isPluginManaged && (
                  <div
                    data-preview-history=""
                    className="grid justify-items-start gap-1.5 border-t border-border-subtle pt-4"
                  >
                    <Button
                      ref={previewBtnRef}
                      type="button"
                      variant="outline"
                      onClick={handleOpenPreview}
                    >
                      <ScanSearch className="size-3.5" aria-hidden />
                      {automationsText.previewHistoryBtn}
                    </Button>
                    <p className="text-xs text-muted-foreground">{automationsText.previewHistoryBtnHint}</p>
                  </div>
                )}
              </>
            )}

            {s.trigger === "cron" && (
              <div className="grid min-w-0 gap-3">
                <div className="flex flex-wrap gap-1.5">
                  {CRON_PRESETS.map((preset) => {
                    const active = s.cronPreset === preset.id;
                    return (
                      <button
                        key={preset.id}
                        type="button"
                        aria-pressed={active}
                        onClick={() => {
                          setS((prev) => ({
                            ...prev,
                            cronPreset: preset.id,
                            cron: preset.id === "custom" ? prev.cron : cronFromPreset(preset.id, prev.cronTime),
                          }));
                          setErrors((prev) => ({ ...prev, cron: undefined }));
                        }}
                        className={cn(
                          "inline-flex h-7 items-center gap-1 rounded-card border px-2.5 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                          active
                            ? "border-primary bg-sidebar font-medium text-foreground"
                            : "border-border bg-background text-sidebar-foreground hover:border-ring hover:text-foreground",
                        )}
                      >
                        <span>{preset.label()}</span>
                        {active && <Check className="size-3" aria-hidden />}
                      </button>
                    );
                  })}
                </div>

                <FormRow cols={2}>
                  <Field label={automationsText.cronTimeLabel} fieldKey="cronTime">
                    {(p) => (
                      <Input
                        {...p}
                        type="time"
                        disabled={s.cronPreset === "custom"}
                        value={s.cronTime}
                        onChange={(e) => {
                          const nextTime = e.target.value;
                          setS((prev) => ({
                            ...prev,
                            cronTime: nextTime,
                            cron:
                              prev.cronPreset === "custom"
                                ? prev.cron
                                : cronFromPreset(prev.cronPreset, nextTime),
                          }));
                        }}
                      />
                    )}
                  </Field>
                  <Field
                    label={automationsText.scheduleExpression}
                    fieldKey="cron"
                    required
                    error={errors.cron?.()}
                    hint={
                      s.cron.trim().split(/\s+/).length === 5
                        ? `${formatMessage(automationsText.schedulePreview, {
                            preview: formatSchedule({ trigger: "cron", cron: s.cron.trim(), messageFilters: [] }),
                          })} · ${automationsText.enterMinuteHourDayOf}`
                        : automationsText.enterMinuteHourDayOf
                    }
                  >
                    {(p) => (
                      <Input
                        {...p}
                        className="font-mono"
                        value={s.cron}
                        onChange={(e) => {
                          setS((prev) => ({ ...prev, cron: e.target.value, cronPreset: "custom" }));
                          setErrors((prev) => ({ ...prev, cron: undefined }));
                        }}
                        placeholder="0 9 * * *"
                      />
                    )}
                  </Field>
                </FormRow>
              </div>
            )}

            {s.trigger === "interval" && (
              <Field
                label={automationsText.intervalLabel}
                fieldKey="everySeconds"
                required
                error={errors.everySeconds?.()}
                hint={automationsText.intervalMinHint}
              >
                {(p) => (
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      {...p}
                      type="number"
                      min={1}
                      inputMode="numeric"
                      value={s.intervalValue}
                      onChange={(e) => {
                        setS((prev) => ({
                          ...prev,
                          intervalValue: e.target.value,
                        }));
                        setErrors((prev) => ({ ...prev, everySeconds: undefined }));
                      }}
                      className="w-24 text-right tabular-nums"
                    />
                    <SegmentedControl<IntervalUnit>
                      ariaLabel={automationsText.intervalLabel}
                      value={s.intervalUnit}
                      onChange={(unit) => {
                        setS((prev) => ({
                          ...prev,
                          intervalUnit: unit,
                        }));
                        setErrors((prev) => ({ ...prev, everySeconds: undefined }));
                      }}
                      options={[
                        ...(s.intervalUnit === "sec" || baseline.intervalUnit === "sec"
                          ? [{ value: "sec" as const, label: automationsText.intervalUnitSec }]
                          : []),
                        { value: "min" as const, label: automationsText.intervalUnitMin },
                        { value: "hour" as const, label: automationsText.intervalUnitHour },
                      ]}
                    />
                  </div>
                )}
              </Field>
            )}

            {s.trigger === "once" && (
              <Field
                label={automationsText.runTime}
                fieldKey="at"
                required
                error={errors.at?.()}
                hint={automationsText.onceTriggerHint}
              >
                {(p) => (
                  <Input
                    {...p}
                    type="datetime-local"
                    value={s.at}
                    onChange={(e) => set("at", e.target.value)}
                    className="max-w-[240px] tabular-nums"
                  />
                )}
              </Field>
            )}

            {s.trigger === "event" && (
              <>
                <div className="grid min-w-0 gap-3.5" data-field="events">
                  {discoveredPluginEvents.length > 0 && (
                    <div className="grid gap-1.5">
                      <span className="text-xs font-medium text-muted-foreground">
                        {automationsText.pluginEventsGroup}
                      </span>
                      <div className="grid gap-1.5">
                        {discoveredPluginEvents.map((ev) => {
                          const checked = s.events.includes(ev.name);
                          return (
                            <button
                              key={ev.name}
                              type="button"
                              role="checkbox"
                              aria-checked={checked}
                              onClick={() => toggleEventSelection(ev.name)}
                              className={cn(
                                "flex w-full items-center gap-2.5 rounded-card border bg-card px-3 py-2 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                                checked ? "border-primary bg-primary/5" : "border-border hover:border-ring",
                              )}
                            >
                              <Radio className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                              <span className="min-w-0 flex-1">
                                <span className="block truncate text-xs font-medium text-foreground">
                                  {ev.pluginTitle}
                                </span>
                                <span className="block truncate font-mono text-[11.5px] text-muted-foreground">
                                  {ev.name}
                                </span>
                              </span>
                              {checked && <Check className="size-4 shrink-0 text-primary" aria-hidden />}
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  )}

                  {unavailablePluginEvents.length > 0 && (
                    <div className="grid gap-1.5">
                      <span className="text-xs font-medium text-warning">
                        {automationsText.unavailableEventsGroup}
                      </span>
                      <div className="grid gap-1.5">
                        {unavailablePluginEvents.map((ev) => (
                          <button
                            key={ev.name}
                            type="button"
                            role="checkbox"
                            aria-checked={true}
                            onClick={() => toggleEventSelection(ev.name)}
                            className="flex w-full items-center gap-2.5 rounded-card border border-warning/50 bg-warning-soft/40 px-3 py-2 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          >
                            <AlertTriangle className="size-4 shrink-0 text-warning" aria-hidden />
                            <span className="min-w-0 flex-1">
                              <span className="block truncate text-xs font-medium text-warning">
                                {ev.reason}
                              </span>
                              <span className="block truncate font-mono text-[11.5px] text-muted-foreground">
                                {ev.name}
                              </span>
                            </span>
                            <Check className="size-4 shrink-0 text-warning" aria-hidden />
                          </button>
                        ))}
                      </div>
                    </div>
                  )}

                  <div className="grid gap-1.5">
                    <span className="text-xs font-medium text-muted-foreground">
                      {automationsText.channelEventsGroup}
                    </span>
                    <div className="grid gap-1.5 sm:grid-cols-2">
                      {(
                        [
                          { name: "channel.offline", title: automationsText.eventChannelOffline },
                          { name: "channel.updated", title: automationsText.eventChannelUpdated },
                        ] as const
                      ).map((ev) => {
                        const checked = s.events.includes(ev.name);
                        return (
                          <button
                            key={ev.name}
                            type="button"
                            role="checkbox"
                            aria-checked={checked}
                            onClick={() => toggleEventSelection(ev.name)}
                            className={cn(
                              "flex w-full items-center gap-2.5 rounded-card border bg-card px-3 py-2 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                              checked ? "border-primary bg-primary/5" : "border-border hover:border-ring",
                            )}
                          >
                            <Cable className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="min-w-0 flex-1">
                              <span className="block truncate text-xs font-medium text-foreground">
                                {ev.title}
                              </span>
                              <span className="block truncate font-mono text-[11.5px] text-muted-foreground">
                                {ev.name}
                              </span>
                            </span>
                            {checked && <Check className="size-4 shrink-0 text-primary" aria-hidden />}
                          </button>
                        );
                      })}
                    </div>
                  </div>

                  <Field
                    label={automationsText.eventName}
                    required
                    error={errors.events?.()}
                    hint={automationsText.useExactNamesNotWildcards}
                  >
                    {(p) => (
                      <StringListInput
                        id={p.id}
                        value={s.events}
                        onChange={(v) => set("events", v)}
                        placeholder="slack.channel.archived"
                      />
                    )}
                  </Field>
                </div>
                <div role="group" aria-label={automationsText.eventScopeLabel} className="grid min-w-0">
                  <Field label={automationsText.eventScopeLabel} fieldKey="sessionRules">
                    {() => <SessionRulesEditor value={s.sessionRules} onChange={(v) => set("sessionRules", v)} />}
                  </Field>
                </div>
                {s.sessionRules.some((rule) =>
                  Boolean(rule.channelID && channelsQuery.data?.find((c) => c.id === rule.channelID)?.remote),
                ) && (
                  <div
                    role="status"
                    data-remote-channel-event-hint=""
                    className="flex items-start gap-2 rounded-card border border-border-subtle bg-muted/40 px-3 py-2 text-xs text-muted-foreground"
                  >
                    <Info className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span>{automationsText.remoteChannelEventHint}</span>
                  </div>
                )}
              </>
            )}

            {s.trigger === "manual" && (
              <div className="flex items-start gap-2 rounded-card bg-sidebar px-3 py-2.5 text-xs leading-relaxed text-sidebar-foreground">
                <Info className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                <span>{automationsText.manualTriggerHint}</span>
              </div>
            )}
          </div>
        </GuidedStep>

        <GuidedStep
          step={3}
          title={automationsText.sectionExecutionTitle}
          description={automationsText.sectionExecutionDesc}
          status={st3}
        >
          <Field label={automationsText.actionKind} fieldKey="actionKind">
            {() => (
              <SegmentedControl<ActionKind>
                ariaLabel={automationsText.actionKind}
                value={s.actionKind}
                onChange={(nextKind) => {
                  set("actionKind", nextKind);
                  setErrors({});
                  setInputProblems({});
                  setInvalidJSON({});
                }}
                options={[
                  { value: "agent", label: automationsText.actionKindAgent },
                  { value: "script", label: automationsText.actionKindScript },
                  { value: "tool", label: automationsText.actionKindFunction },
                ]}
              />
            )}
          </Field>

          {s.actionKind === "agent" && (
            <div className="grid min-w-0 gap-3">
              <Field
                label={automationsText.agentPrompt}
                fieldKey="agentPrompt"
                required
                error={errors.agentPrompt?.()}
                hint={s.botID ? automationsText.agentPromptWithBotHint : automationsText.agentPromptStandaloneHint}
              >
                {(p) => (
                  <PromptInput
                    {...p}
                    minRows={6}
                    ariaLabel={automationsText.agentPrompt}
                    value={s.agentPrompt}
                    onChange={(v) => set("agentPrompt", v)}
                  />
                )}
              </Field>
            </div>
          )}

          {s.actionKind === "script" && (
            <div className="grid min-w-0 gap-4">
              <FormRow cols={2}>
                <Field label={automationsText.scriptSource} fieldKey="scriptSource">
                  {() => (
                    <SegmentedControl<ScriptSource>
                      ariaLabel={automationsText.scriptSource}
                      value={s.scriptSource}
                      onChange={(v) => set("scriptSource", v)}
                      options={[
                        { value: "inline", label: automationsText.scriptSourceInline },
                        { value: "path", label: automationsText.scriptSourcePath },
                      ]}
                    />
                  )}
                </Field>
                <Field label={automationsText.coalesce} fieldKey="scriptCoalesce">
                  {() => (
                    <SegmentedControl<ScriptCoalesce>
                      ariaLabel={automationsText.coalesce}
                      value={s.scriptCoalesce}
                      onChange={(v) => set("scriptCoalesce", v)}
                      options={[
                        { value: "latest", label: automationsText.coalesceLatest },
                        { value: "none", label: automationsText.coalesceNone },
                      ]}
                    />
                  )}
                </Field>
              </FormRow>

              {s.scriptSource === "path" ? (
                <Field
                  label={automationsText.scriptPath}
                  fieldKey="scriptPath"
                  required
                  error={errors.scriptPath?.()}
                  hint={automationsText.scriptPathHint}
                >
                  {(p) => (
                    <Input
                      {...p}
                      className="font-mono"
                      placeholder="/scripts/follow-up"
                      value={s.scriptPath}
                      onChange={(e) => set("scriptPath", e.target.value)}
                    />
                  )}
                </Field>
              ) : (
                <Field
                  label={automationsText.scriptCode}
                  fieldKey="scriptCode"
                  required
                  error={errors.scriptCode?.()}
                  hint={automationsText.scriptCodeHint}
                >
                  {(p) => (
                    <Textarea
                      {...p}
                      rows={10}
                      spellCheck={false}
                      className="font-mono text-xs"
                      value={s.scriptCode}
                      onChange={(e) => set("scriptCode", e.target.value)}
                    />
                  )}
                </Field>
              )}

              <Field label={automationsText.scriptInputJson} fieldKey="scriptInput" error={errors.scriptInput?.()}>
                {(p) => (
                  <Textarea
                    {...p}
                    rows={3}
                    className="font-mono text-xs"
                    value={s.scriptInput}
                    onChange={(e) => set("scriptInput", e.target.value)}
                  />
                )}
              </Field>
            </div>
          )}

          {s.actionKind === "tool" && (
            <div className="grid min-w-0 gap-4">
              <Field
                label={automationsText.installedFunctions}
                fieldKey="functionName"
                required
                error={errors.functionName?.()}
              >
                {(p) => (
                  <NativeSelect
                    {...p}
                    value={unavailable ? savedAction.tool : s.functionName}
                    disabled={packages.isPending || unavailable}
                    onChange={(e) => {
                      const nextName = e.target.value;
                      setS((prev) => ({ ...prev, functionName: nextName, functionArguments: {} }));
                      setErrors((prev) => ({ ...prev, functionName: undefined }));
                      setInputProblems({});
                      setInvalidJSON({});
                    }}
                  >
                    <option value="">{automationsText.chooseAFunction}</option>
                    {functions.map((fn) => (
                      <option key={fn.name} value={fn.name}>
                        {fn.package} · {fn.name}
                        {fn.agentVisible === false ? automationsText.toolBackgroundSuffix : ""} — {fn.description}
                      </option>
                    ))}
                    {unavailable && (
                      <option value={savedAction.tool}>
                        {savedAction.tool}
                        {packages.isSuccess && automationsText.unavailableOption}
                      </option>
                    )}
                  </NativeSelect>
                )}
              </Field>
              {packages.isPending && (
                <p className="text-xs text-muted-foreground">{automationsText.loadingFunctions}</p>
              )}
              {packages.error && (
                <LoadError resource="functions" error={packages.error} onRetry={() => packages.refetch()} />
              )}
              {packages.isSuccess && !functions.length && (
                <p className="text-xs text-muted-foreground">{automationsText.noFunctionsAreAvailableInstall}</p>
              )}
              {(unavailable || selected || errors.functionInput) && (
                <div data-field="functionInput">
                  {unavailable ? (
                    <>
                      {packages.isSuccess && (
                        <p className="text-xs text-muted-foreground">
                          {automationsText.functionUnavailableItsSavedReference}
                        </p>
                      )}
                      <pre className="overflow-auto whitespace-pre-wrap text-xs">
                        {JSON.stringify(savedAction.input ?? {}, null, 2)}
                      </pre>
                    </>
                  ) : (
                    selected && (
                      <FunctionInput
                        key={s.functionName}
                        schema={selected.inputSchema as InputSchema}
                        text={s.functionInput}
                        onChange={(value) => set("functionInput", value)}
                        errors={inputProblems}
                        invalid={updateInvalidInput}
                      />
                    )
                  )}
                  {errors.functionInput && (
                    <p role="alert" className="text-xs text-destructive">
                      {errors.functionInput()}
                    </p>
                  )}
                </div>
              )}

              {!unavailable && selected && displayedArgumentKinds.length > 0 && (
                <fieldset
                  aria-describedby={argumentsHint}
                  className="grid min-w-0 gap-3 border-t border-border-subtle pt-4"
                >
                  <legend className="text-sm font-semibold">{shared.automationArguments}</legend>
                  <p id={argumentsHint} className="text-xs text-muted-foreground">
                    {shared.automationArgumentsHint}
                  </p>
                  <FormRow cols={2}>
                    {displayedArgumentKinds.map((kind) => {
                      const target = isEditingSavedFunction ? savedAction?.arguments?.[kind] : undefined;
                      const currentPath = isEditingSavedFunction ? baselineTask?.argumentPaths?.[kind] : undefined;
                      return (
                        <Field
                          key={kind}
                          label={libraryArgumentLabel(kind)}
                          hint={target?.ref && !currentPath && automationsText.theOriginalTargetIsUnavailable}
                        >
                          {(p) =>
                            target ? (
                              <Input
                                {...p}
                                readOnly
                                value={currentPath || target.ref?.admissionPath || target.ref?.nodeID || target.path || ""}
                              />
                            ) : (
                              <Input
                                {...p}
                                value={s.functionArguments[kind] ?? ""}
                                onChange={(event) =>
                                  setS((prev) => ({
                                    ...prev,
                                    functionArguments: { ...prev.functionArguments, [kind]: event.target.value },
                                  }))
                                }
                              />
                            )
                          }
                        </Field>
                      );
                    })}
                  </FormRow>
                </fieldset>
              )}
            </div>
          )}
        </GuidedStep>

        <GuidedStep
          step={4}
          title={automationsText.sectionGuardrailsTitle}
          description={automationsText.sectionGuardrailsDesc}
          status={st4}
          isLast
        >
          <Field label={automationsText.permissionModeLabel} fieldKey="permissionMode">
            {() => (
              <PermissionTierPicker
                value={s.permissionMode}
                onChange={(mode) => set("permissionMode", mode)}
              />
            )}
          </Field>

          {showMCPSection && (
            <div
              data-automation-mcp-section=""
              className="grid min-w-0 gap-4 border-t border-border-subtle pt-4"
            >
              <div className="grid gap-0.5">
                <h3 className="text-sm font-semibold text-foreground">{mcpText.externalToolsTitle}</h3>
                <p className="text-xs text-muted-foreground">
                  {zh
                    ? "这条规则运行时可以调用的外部 MCP 工具。"
                    : "External MCP tools available when this rule runs."}
                </p>
              </div>

              {s.permissionMode === "read_only" ? (
                <div
                  data-mcp-perm-notice="read_only"
                  className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-3 py-2 text-xs text-warning"
                >
                  <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                  <span>
                    {mcpText.summaryReadOnlyBlockedNote}{" "}
                    {zh
                      ? "绑定会保留且仍可编辑，改为标准或完全访问后生效。"
                      : "Bindings are kept and still editable; they resume under Standard or Full access."}
                  </span>
                </div>
              ) : s.permissionMode === "full_access" ? (
                <div
                  data-mcp-perm-notice="full_access"
                  className="flex items-start gap-2 rounded-control border border-border-subtle bg-muted/60 px-3 py-2 text-xs text-muted-foreground"
                >
                  <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                  <span>
                    {mcpText.summaryFullAccessDirectNote}{" "}
                    {zh ? "MCP 资源可正常读取。" : "MCP resources can be read."}
                  </span>
                </div>
              ) : (
                <div
                  data-mcp-perm-notice="standard"
                  className="flex items-start gap-2 rounded-control border border-border-subtle bg-muted/60 px-3 py-2 text-xs text-muted-foreground"
                >
                  <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                  <span>
                    {mcpText.summaryStandardDirectNote}{" "}
                    {zh ? "MCP 资源可正常读取。" : "MCP resources can be read."}
                  </span>
                </div>
              )}

              <div
                data-mcp-inherited-list=""
                className={cn(
                  "grid min-w-0 gap-2 transition-opacity",
                  s.permissionMode === "read_only" && "opacity-60",
                )}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-foreground">
                    {zh ? "继承的服务器" : "Inherited MCP servers"}{" "}
                    <span className="font-normal text-muted-foreground tabular">
                      {inheritedMCPRows.length}
                    </span>
                  </span>
                  {boundBot && !boundBot.ownerPlugin && (
                    <EditInBotLink
                      botID={boundBot.id}
                      label={zh ? "在 Bot 中修改" : "Edit in Bot"}
                    />
                  )}
                </div>

                {inheritedMCPRows.length === 0 ? (
                  <p className="rounded-control border border-border-subtle bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
                    {zh
                      ? "当前没有全局开启或来自归属 Bot 的 MCP 工具。"
                      : "No globally enabled or Bot-bound MCP tools inherited."}
                  </p>
                ) : (
                  <ul className="divide-y divide-border-subtle overflow-hidden rounded-control border border-border-subtle bg-card">
                    {inheritedMCPRows.map((row) => {
                      const sourceParts: string[] = [];
                      if (row.fromGlobalOn) sourceParts.push(mcpText.summarySourceOn);
                      if (row.fromBot && boundBot) sourceParts.push(boundBot.name);
                      return (
                        <li
                          key={row.server.id}
                          data-mcp-inherited-server={row.server.id}
                          className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs"
                        >
                          <div className="flex min-w-0 items-center gap-2">
                            <Server className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="truncate font-medium text-foreground">{row.server.name}</span>
                            <span className="rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                              {row.server.slug}
                            </span>
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="text-muted-foreground tabular">
                              {formatMessage(mcpText.toolsCount, { count: row.toolCount })}
                            </span>
                            {row.canReadResources && (
                              <Badge tone="outline">{mcpText.summaryResourceCapableBadge}</Badge>
                            )}
                            {sourceParts.length > 0 && (
                              <Badge tone="neutral">{sourceParts.join(" + ")}</Badge>
                            )}
                          </div>
                        </li>
                      );
                    })}
                  </ul>
                )}
              </div>

              <div className="grid min-w-0 gap-2" data-mcp-rule-bindings="">
                <span className="text-xs font-medium text-foreground">
                  {zh ? "只给这条规则添加" : "Additional rule bindings"}
                </span>
                <MCPBindingEditor
                  value={s.mcpBindings}
                  onChange={(next) => set("mcpBindings", next)}
                  servers={mcpServers}
                  serverDetails={mcpServerDetails}
                  inheritedBindings={boundBot?.mcpBindings}
                  disabled={pending}
                  errorByServerID={mcpValidationTriggered ? mcpErrorsByServerID : undefined}
                  onManageServersHref="/ai/mcp"
                />
              </div>

              {(s.trigger === "message" || s.trigger === "event") && (
                <p
                  data-mcp-reactive-hint=""
                  className="text-xs text-muted-foreground"
                >
                  {zh
                    ? "消息或事件会自动触发这条规则，建议只添加需要的写入工具，以减少误操作。"
                    : "Messages or events trigger this rule automatically. Bind only the write tools this rule needs."}
                </p>
              )}
            </div>
          )}
        </GuidedStep>

        <div className="mt-4">
          <FormAdvancedSection title={shared.advancedSettings} summary={advancedSummary}>
            {s.actionKind === "agent" && (
              <>
                <Field label={automationsText.agentModel} fieldKey="agentModel">
                  {(p) => (
                    <ModelSelect
                      {...p}
                      emptyLabel={automationsText.agentDefaultModel}
                      value={s.agentModel}
                      onChange={(v) => set("agentModel", v)}
                    />
                  )}
                </Field>

                <FormRow cols={2}>
                  <Field
                    label={automationsText.agentMaxSteps}
                    fieldKey="agentMaxSteps"
                    error={errors.agentMaxSteps?.()}
                    hint={automationsText.agentMaxStepsHint}
                  >
                    {(p) => (
                      <Input
                        {...p}
                        type="number"
                        min={0}
                        max={MAX_AGENT_STEPS}
                        inputMode="numeric"
                        value={s.agentMaxSteps}
                        onChange={(e) => set("agentMaxSteps", e.target.value)}
                      />
                    )}
                  </Field>
                  <Field label={automationsText.agentReasoningLabel} fieldKey="agentReasoning">
                    {(p) => (
                      <NativeSelect
                        {...p}
                        value={s.agentReasoning}
                        onChange={(e) => set("agentReasoning", e.target.value as ReasoningEffort)}
                      >
                        <option value="">{reasoningLabel("")}</option>
                        {REASONING_LEVEL_ORDER.map((level) => (
                          <option key={level} value={level}>
                            {reasoningLabel(level)}
                          </option>
                        ))}
                      </NativeSelect>
                    )}
                  </Field>
                </FormRow>
              </>
            )}

            <FormRow cols={2}>
              <Field
                label={automationsText.recentMessagesLabel}
                fieldKey="recentMessages"
                error={errors.recentMessages?.()}
                hint={automationsText.recentMessagesHint}
              >
                {(p) => (
                  <Input
                    {...p}
                    type="number"
                    min={0}
                    max={MAX_RECENT_MESSAGES}
                    inputMode="numeric"
                    value={s.recentMessages}
                    onChange={(e) => set("recentMessages", e.target.value)}
                  />
                )}
              </Field>
              <Field
                label={automationsText.dedupKey}
                fieldKey="dedupKey"
                error={errors.dedupKey?.()}
                hint={automationsText.dedupKeyHint}
              >
                {(p) => (
                  <Input
                    {...p}
                    className="font-mono"
                    value={s.dedupKey}
                    onChange={(e) => set("dedupKey", e.target.value)}
                    placeholder="followup:ch_1:sess_1"
                  />
                )}
              </Field>
            </FormRow>

            <FormRow cols={2}>
              {(["allow", "deny"] as const).map((key) => (
                <Field
                  key={key}
                  label={key === "allow" ? automationsText.allowedEntities : automationsText.blockedEntities}
                  hint={
                    key === "allow"
                      ? automationsText.leaveEmptyToAllowResolvable
                      : automationsText.blockingTakesPrecedenceOverAllowing
                  }
                >
                  {(p) => (
                    <div className="flex flex-wrap gap-2">
                      {s[key].map((id) => (
                        <Button
                          key={id}
                          type="button"
                          size="sm"
                          variant="outline"
                          onClick={() => set(key, s[key].filter((value) => value !== id))}
                        >
                          {id}
                          <Trash2 className="size-3.5" aria-hidden />
                        </Button>
                      ))}
                      <Button {...p} type="button" size="sm" variant="outline" onClick={() => setPicking(key)}>
                        {automationsText.chooseEntities}
                      </Button>
                    </div>
                  )}
                </Field>
              ))}
            </FormRow>
          </FormAdvancedSection>
        </div>

        {saveError && (
          <p
            ref={saveErrorRef}
            tabIndex={-1}
            role="alert"
            className="mt-4 rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive whitespace-pre-wrap wrap-anywhere"
          >
            {saveError()}
          </p>
        )}
      </GuidedFormLayout>

      {s.trigger === "message" && !isPluginManaged && (
        <HistoryPreviewDrawer
          open={previewOpen}
          ruleName={s.name.trim() || automationsText.previewUnnamed}
          botName={boundBot?.name}
          isEdit={editing}
          draftSignature={previewDraftSignature}
          buildRequest={buildPreviewRequest}
          onClose={() => setPreviewOpen(false)}
          returnFocusRef={previewBtnRef}
        />
      )}

      {picking && (
        <EntityPicker
          onClose={() => setPicking(undefined)}
          onPick={(id) => {
            set(picking, Array.from(new Set([...s[picking], id])));
            setPicking(undefined);
          }}
        />
      )}
    </div>
  );
}
