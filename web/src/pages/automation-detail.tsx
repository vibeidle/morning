import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import {
  AlertTriangle,
  Ban,
  Calendar,
  Check,
  ChevronRight,
  Copy,
  FlaskConical,
  Hand,
  PauseCircle,
  Pencil,
  Play,
  Puzzle,
  Radio,
  Repeat,
  Server,
  Timer,
  Trash2,
  UserPlus,
  Zap,
} from "lucide-react";
import { Fragment, useId, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import {
  AutomationWorkbenchLayout,
  useDetailEscapeBack,
} from "@/components/automations/automation-shell";
import { AutomationTrialDrawer } from "@/components/automations/automation-trial-drawer";
import { AutomationsFilterRail } from "@/components/automations/automations-rail";
import { MessageFilterBadges } from "@/components/automations/message-filter-utils";
import { PermissionTierPicker } from "@/components/automations/permission-tier-picker";
import {
  DetailBackBreadcrumb,
  DetailStepper,
  useSaveShortcut,
} from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { ChannelIcon } from "@/components/channel-icon";
import { CopyButton, StatusBadge } from "@/components/common";
import {
  PluginDetachBotDialog,
  PluginDetachRuleDialog,
  PluginForkDialog,
} from "@/components/plugins/plugin-dialogs";
import { PluginSourceDialog } from "@/components/plugins/plugin-source-dialog";
import { modShortcut } from "@/lib/platform";
import { PromptInput } from "@/components/prompt-input";
import { SourceScope } from "@/components/source-scope";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, Code, LoadError, Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import {
  client,
  errorMessage,
  unwrap,
  type Automation,
  type MCPBinding,
  type MCPServer,
  type MCPServerDetail,
  type Page as ListPage,
  type Principal,
  type Schemas,
} from "@/lib/api";
import {
  actionKindLabel,
  actionSummaryText,
  automationDetailQuery,
  automationFunctionsQuery,
  automationKeys,
  countRulesByFilters,
  eventSourceUnavailableText,
  isReactiveTrigger,
  matchesRuleFilter,
  normalizePermissionMode,
  normalizePermissionModeFilter,
  normalizeRuleFilter,
  normalizeRuleSourceFilter,
  orderFilteredAutomations,
  ruleMatchesBot,
  ruleMatchesPermission,
  ruleMatchesQuery,
  ruleMatchesSource,
  useRecentStartWindow,
  useStartRun,
  type PermissionMode,
  type PermissionModeFilter,
  type RuleFilter,
  type RuleSourceFilter,
} from "@/lib/automations";
import { botKeys, useBots } from "@/lib/bots";
import { useChannels } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { useEvents } from "@/lib/events";
import { refreshLive } from "@/lib/live-cache";
import { effectiveMCPToolMode, mcpServerDetailQuery, mcpServersQuery } from "@/lib/mcp";
import { tokenizeCodeLines, type CodeTokenKind } from "@/lib/plugin-helpers";
import { pluginDetailQuery, pluginFilesQuery, pluginKeys } from "@/lib/plugins";
import { compact, useCursorList } from "@/lib/query";
import { formatSchedule } from "@/lib/schedule";
import { useTransientFlag } from "@/lib/use-transient-flag";
import { formatDateTime, formatRelative, prettyJSON } from "@/lib/utils";
import { cn } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { eventsText } from "@/locales/events";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { liveCopy } from "@/locales/operations-copy";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const automationDetailRoute = getRouteApi("/app/automations/$automationID");

const SCRIPT_PREVIEW_MAX_LINES = 12;

const CODE_TOKEN_CLASS: Record<CodeTokenKind, string> = {
  plain: "",
  comment: "text-muted-foreground",
  string: "text-[var(--document-code-string)]",
  keyword: "text-[var(--document-code-keyword)]",
  number: "text-[var(--document-code-type)]",
};

function NumberedScriptPreview({
  pathLabel,
  code,
  expanded,
  onToggleExpand,
  onViewFullFile,
}: {
  pathLabel: string;
  code: string;
  expanded: boolean;
  onToggleExpand: () => void;
  onViewFullFile?: () => void;
}) {
  const [copied, markCopied] = useTransientFlag(1600);
  const allLines = useMemo(
    () => tokenizeCodeLines(code.replace(/\n$/, ""), pathLabel || "script.ts"),
    [code, pathLabel],
  );
  const needsCollapse = allLines.length > SCRIPT_PREVIEW_MAX_LINES;
  const visibleLines = needsCollapse && !expanded ? allLines.slice(0, SCRIPT_PREVIEW_MAX_LINES) : allLines;

  const handleCopy = async () => {
    try {
      await copyTextToClipboard(code);
      markCopied();
    } catch {
      toast.error(pt("CopyFailed"));
    }
  };

  return (
    <div className="overflow-hidden rounded-card border border-border bg-card">
      <div className="flex min-h-10 items-center gap-1 border-b border-border-subtle pr-2 pl-4">
        <span className="min-w-0 flex-1 truncate font-mono text-xs text-foreground">{pathLabel}</span>
        {onViewFullFile && (
          <Button type="button" variant="ghost" size="sm" className="h-7 px-2 text-xs" onClick={onViewFullFile}>
            {workbenchText.rulesScriptViewFullFile}
          </Button>
        )}
        <Button
          type="button"
          variant="ghost"
          size="sm"
          title={pt("CopyCode")}
          className="h-7 px-2 text-xs"
          onClick={() => void handleCopy()}
        >
          {copied ? <Check className="size-3" aria-hidden /> : <Copy className="size-3" aria-hidden />}
          {copied ? pt("Copied") : pt("Copy")}
        </Button>
      </div>
      <div
        role="region"
        aria-label={pathLabel}
        className="overflow-x-auto py-2.5 font-mono text-xs leading-[1.7]"
      >
        {visibleLines.map((line) => (
          <div key={line.lineNumber} className="flex w-max min-w-full">
            <span
              aria-hidden="true"
              className="sticky left-0 w-12 shrink-0 bg-card pr-3.5 text-right text-faint select-none"
            >
              {line.lineNumber}
            </span>
            <span className="pr-5 whitespace-pre">
              {line.tokens.length === 0
                ? " "
                : line.tokens.map((seg, idx) => (
                    <span key={idx} className={CODE_TOKEN_CLASS[seg.kind]}>
                      {seg.text}
                    </span>
                  ))}
            </span>
          </div>
        ))}
      </div>
      {needsCollapse && (
        <div className="border-t border-border-subtle px-4 py-2 pl-12">
          <button
            type="button"
            aria-expanded={expanded}
            onClick={onToggleExpand}
            className="text-xs text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            {expanded
              ? workbenchText.rulesScriptCollapse
              : formatMessage(workbenchText.rulesScriptExpand, { lines: allLines.length })}
          </button>
        </div>
      )}
    </div>
  );
}

type RuleDraft = {
  name?: string;
  prompt?: string;
  permissionMode?: PermissionMode;
};

function triggerMeta(trigger: Automation["trigger"]) {
  switch (trigger) {
    case "message":
      return { Icon: Zap, label: shared.triggerMessage };
    case "cron":
      return { Icon: Repeat, label: shared.triggerCron };
    case "interval":
      return { Icon: Timer, label: shared.triggerInterval };
    case "once":
      return { Icon: Calendar, label: shared.triggerOnce };
    case "event":
      return { Icon: Radio, label: shared.triggerEvent };
    case "manual":
      return { Icon: Hand, label: shared.triggerManual };
  }
}

export default function AutomationDetailPage() {
  const locale = useLocale();
  const zh = locale === "zh-Hans";
  const { automationID } = automationDetailRoute.useParams();
  const routeSearch = automationDetailRoute.useSearch();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const nameInputId = useId();
  const promptInputId = useId();

  const [deleting, setDeleting] = useState(false);
  const [trialTask, setTrialTask] = useState<Automation>();
  const [draftForID, setDraftForID] = useState(automationID);
  const [draft, setDraft] = useState<RuleDraft>({});
  const [scriptExpanded, setScriptExpanded] = useState(false);
  const [sourceDialogFile, setSourceDialogFile] = useState<string | null>(null);
  const [detachRuleOpen, setDetachRuleOpen] = useState(false);
  const [detachBotOpen, setDetachBotOpen] = useState(false);
  const [forkOpen, setForkOpen] = useState(false);
  const recentStart = useRecentStartWindow();
  const channels = useChannels();
  const start = useStartRun();

  if (draftForID !== automationID) {
    setDraftForID(automationID);
    setDraft({});
    setScriptExpanded(false);
    setSourceDialogFile(null);
    setDetachRuleOpen(false);
    setDetachBotOpen(false);
    setForkOpen(false);
  }

  const filter: RuleFilter = normalizeRuleFilter(routeSearch.filter);
  const sourceFilter: RuleSourceFilter = normalizeRuleSourceFilter(routeSearch.source);
  const permFilter: PermissionModeFilter = normalizePermissionModeFilter(routeSearch.perm);
  const botFilter = routeSearch.botID ?? "";
  const keyword = routeSearch.q ?? "";

  const listSearch = useMemo(
    () =>
      compact({
        filter: filter === "all" ? undefined : filter,
        source: sourceFilter === "all" ? undefined : sourceFilter,
        perm: permFilter || undefined,
        botID: botFilter || undefined,
        q: keyword.trim() || undefined,
      }),
    [filter, sourceFilter, permFilter, botFilter, keyword],
  );

  const { data: me } = useQuery<Principal | null>({
    queryKey: ["me"],
    queryFn: async () => null,
    enabled: false,
  });
  const isAdmin = Boolean(me?.admin);
  const botsQuery = useBots(isAdmin);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);
  const botsByID = useMemo(() => new Map(bots.map((b) => [b.id, b] as const)), [bots]);

  const automations = useCursorList<Automation>(automationKeys.list(), (after) =>
    unwrap<ListPage<Automation>>(
      client.GET("/api/v1/automations", { params: { query: compact({ after, limit: 100 }) } }),
    ),
  );
  const packages = useQuery({
    ...automationFunctionsQuery(),
    enabled: automations.items.some(
      (item) => (!item.action.kind || item.action.kind === "tool") && !!item.action.tool,
    ),
  });
  const owners = useMemo(
    () => new Map<string, string>(packages.data?.flatMap((pkg) => (pkg.tools ?? []).map((fn) => [fn.name, pkg.name] as const))),
    [packages.data],
  );

  const botScopedItems = useMemo(
    () => automations.items.filter((item) => ruleMatchesBot(item, botFilter)),
    [automations.items, botFilter],
  );
  const counts = useMemo(() => countRulesByFilters(botScopedItems), [botScopedItems]);
  const filteredRules = useMemo(
    () =>
      orderFilteredAutomations(
        botScopedItems.filter(
          (item) =>
            matchesRuleFilter(item, filter) &&
            ruleMatchesSource(item, sourceFilter) &&
            ruleMatchesPermission(item, permFilter) &&
            ruleMatchesQuery(item, keyword, owners),
        ),
        filter,
      ),
    [botScopedItems, filter, sourceFilter, permFilter, keyword, owners],
  );

  const currentIndex = filteredRules.findIndex((item) => item.id === automationID);

  const justStarted = recentStart.active;
  const task = useQuery({
    ...automationDetailQuery(automationID),
    refetchInterval: justStarted ? 4000 : false,
  });

  const t = task.data;
  const outOfList = Boolean(t) && !automations.isPending && currentIndex < 0;

  const actionKind = t?.action.kind || "tool";
  const ownerPluginName = t?.ownerPlugin ?? "";
  const pluginDetailQueryRes = useQuery({
    ...pluginDetailQuery(ownerPluginName),
    enabled: Boolean(ownerPluginName && isAdmin),
  });
  const pluginDetail = pluginDetailQueryRes.data;
  const pluginScriptPath =
    ownerPluginName && actionKind === "script" && t?.action.scriptPath ? t.action.scriptPath : "";
  const pluginScriptFileQuery = useQuery({
    ...pluginFilesQuery(ownerPluginName, pluginScriptPath),
    enabled: Boolean(ownerPluginName && pluginScriptPath),
  });
  const baseName = t?.name ?? "";
  const basePrompt = t?.action.prompt ?? "";
  const basePerm = normalizePermissionMode(t?.permissionMode);

  const effectiveName = draft.name !== undefined ? draft.name : baseName;
  const effectivePrompt = draft.prompt !== undefined ? draft.prompt : basePrompt;
  const effectivePerm = draft.permissionMode !== undefined ? draft.permissionMode : basePerm;

  const nameChanged = Boolean(t) && draft.name !== undefined && draft.name.trim() !== baseName;
  const promptChanged = Boolean(t) && actionKind === "agent" && draft.prompt !== undefined && draft.prompt !== basePrompt;
  const permChanged = Boolean(t) && draft.permissionMode !== undefined && draft.permissionMode !== basePerm;
  const dirty = nameChanged || promptChanged || permChanged;

  const leaveGuard = useDirtyLeaveGuard(dirty);

  const backToList = () => {
    void navigate({ to: "/automations", search: listSearch });
  };

  useDetailEscapeBack(backToList, !dirty);

  const stepToIndex = (nextIdx: number) => {
    if (dirty) return;
    const target = filteredRules[nextIdx];
    if (!target?.id) return;
    void navigate({
      to: "/automations/$automationID",
      params: { automationID: target.id },
      search: listSearch,
      replace: true,
    });
  };

  const currentAutomationIDRef = useRef(automationID);
  currentAutomationIDRef.current = automationID;

  const toggleEnabled = useMutation({
    mutationFn: ({ targetID, enabled }: { targetID: string; enabled: boolean }) =>
      unwrap<Automation>(
        client.PUT("/api/v1/automations/{automationID}", {
          params: { path: { automationID: targetID } },
          body: { enabled },
        }),
      ),
    onSuccess: (updated, variables) => {
      const resolvedID = updated.id || variables.targetID;
      queryClient.setQueryData(automationKeys.detail(resolvedID), updated);
      void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
      toast.success(liveCopy(() => (updated.enabled ? workbenchText.botsRailEnabled : workbenchText.botsRailDisabled)));
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const saveMutation = useMutation({
    mutationFn: async ({
      targetID,
      body,
    }: {
      targetID: string;
      body: Schemas["http.UpdateAutomationReq"];
    }) =>
      unwrap<Automation>(
        client.PUT("/api/v1/automations/{automationID}", {
          params: { path: { automationID: targetID } },
          body,
        }),
      ),
    onSuccess: (updated, variables) => {
      const resolvedID = updated.id || variables.targetID;
      queryClient.setQueryData(automationKeys.detail(resolvedID), updated);
      void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
      if (currentAutomationIDRef.current === resolvedID) {
        setDraft({});
      }
      toast.success(liveCopy(() => automationsText.saved));
    },
    onError: (err) => {
      toast.error(errorMessage(err));
    },
  });

  const savePendingForCurrent = saveMutation.isPending && saveMutation.variables?.targetID === automationID;
  const togglePendingForCurrent = toggleEnabled.isPending && toggleEnabled.variables?.targetID === automationID;

  const submitSave = () => {
    if (!t || !dirty || savePendingForCurrent || !effectiveName.trim()) return;
    const body: Schemas["http.UpdateAutomationReq"] = {};
    if (nameChanged) body.name = effectiveName.trim();
    if (permChanged) body.permissionMode = effectivePerm;
    if (promptChanged) {
      body.action = {
        ...t.action,
        prompt: effectivePrompt,
      };
    }
    saveMutation.mutate({ targetID: t.id || automationID, body });
  };

  useSaveShortcut(dirty, submitSave);

  const optInAccount = useMutation({
    mutationFn: async ({
      targetID,
      currentSenders,
      list,
      identityURI,
    }: {
      targetID: string;
      currentSenders: Automation["senders"];
      list: "allow" | "deny";
      identityURI: string;
    }) => {
      const nextAllow = [...(currentSenders.allow ?? [])];
      const nextDeny = [...(currentSenders.deny ?? [])];
      if (list === "deny") {
        if (!nextDeny.includes(identityURI)) nextDeny.push(identityURI);
      } else {
        if (!nextAllow.includes(identityURI)) nextAllow.push(identityURI);
      }
      return unwrap<Automation>(
        client.PUT("/api/v1/automations/{automationID}", {
          params: { path: { automationID: targetID } },
          body: { senders: { allow: nextAllow, deny: nextDeny } },
        }),
      );
    },
    onSuccess: (updated, variables) => {
      const resolvedID = updated.id || variables.targetID;
      queryClient.setQueryData(automationKeys.detail(resolvedID), updated);
      void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
      toast.success(
        liveCopy(() => (variables.list === "deny" ? automationsText.addedToBlockList : automationsText.addedToTrigger)),
      );
    },
    onError: (err) => {
      toast.error(errorMessage(err));
    },
  });

  const refreshDetail = () => {
    refreshLive(queryClient, { queryKey: automationKeys.detail(automationID), exact: true });
  };

  useEvents((event) => {
    if (event.type !== "run.finished") return;
    const data = event.data as { automationID?: string } | undefined;
    if (!data?.automationID || data.automationID === automationID) refreshDetail();
  }, refreshDetail);

  const boundBot = t?.botID ? botsByID.get(t.botID) : undefined;
  const isPluginManaged = Boolean(t?.ownerPlugin);
  const isSuspended = Boolean(t?.suspended);
  const isReactive = t ? isReactiveTrigger(t.trigger) : false;
  const title = t?.name || automationsText.automation;
  const sourceGap = t ? eventSourceUnavailableText(t) : "";
  const showMCPSummary = Boolean(t) && !isPluginManaged && actionKind !== "tool";

  const mcpServersRes = useQuery({
    ...mcpServersQuery(),
    enabled: showMCPSummary,
  });
  const mcpServers = useMemo(() => mcpServersRes.data ?? [], [mcpServersRes.data]);
  const mcpServersByID = useMemo(() => new Map(mcpServers.map((s) => [s.id, s] as const)), [mcpServers]);

  const mcpDetailIDs = useMemo(() => {
    if (!showMCPSummary) return [];
    const ids = new Set<string>();
    for (const item of t?.mcpBindings ?? []) {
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
  }, [showMCPSummary, t?.mcpBindings, boundBot?.mcpBindings, mcpServers, mcpServersByID]);

  const mcpDetailQueries = useQueries({
    queries: mcpDetailIDs.map((id) => ({
      ...mcpServerDetailQuery(id),
      enabled: showMCPSummary,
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

  const effectiveMCPSummary = useMemo(() => {
    if (!showMCPSummary) {
      return {
        rows: [] as Array<{
          server: MCPServer;
          toolCount: number;
          toolNames: string[];
          canReadResources: boolean;
          fromGlobalOn: boolean;
          fromBot: boolean;
          fromRule: boolean;
        }>,
        totalTools: 0,
      };
    }
    const botByServer = new Map<string, MCPBinding>();
    for (const b of boundBot?.mcpBindings ?? []) botByServer.set(b.serverID, b);
    const ruleByServer = new Map<string, MCPBinding>();
    for (const b of t?.mcpBindings ?? []) ruleByServer.set(b.serverID, b);

    const rows: Array<{
      server: MCPServer;
      toolCount: number;
      toolNames: string[];
      canReadResources: boolean;
      fromGlobalOn: boolean;
      fromBot: boolean;
      fromRule: boolean;
    }> = [];
    let totalTools = 0;

    for (const server of mcpServers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      const detail = mcpServerDetails.get(server.id);
      const botB = botByServer.get(server.id);
      const ruleB = ruleByServer.get(server.id);

      let toolCount = 0;
      let toolNames: string[] = [];
      let fromGlobalOn = false;
      let fromBot = false;
      let fromRule = false;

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
        if (botB && onDemand.size > 0) {
          if (botB.allTools) {
            for (const name of onDemand) effective.add(name);
            fromBot = true;
          } else {
            for (const name of botB.tools ?? []) {
              if (onDemand.has(name)) {
                effective.add(name);
                fromBot = true;
              }
            }
          }
        }
        if (ruleB && onDemand.size > 0) {
          if (ruleB.allTools) {
            for (const name of onDemand) effective.add(name);
            fromRule = true;
          } else {
            for (const name of ruleB.tools ?? []) {
              if (onDemand.has(name)) {
                effective.add(name);
                fromRule = true;
              }
            }
          }
        }
        toolNames = [...effective];
        toolCount = toolNames.length;
      } else {
        const globalOnEst =
          server.mode === "enabled" ? Math.max(0, server.toolCount - server.onDemandToolCount) : 0;
        if (globalOnEst > 0) {
          toolCount += globalOnEst;
          fromGlobalOn = true;
        }
        if (server.onDemandToolCount > 0) {
          if (botB?.allTools || ruleB?.allTools) {
            toolCount += server.onDemandToolCount;
            if (botB?.allTools) fromBot = true;
            if (ruleB?.allTools) fromRule = true;
          } else {
            const combined = new Set<string>();
            if (botB?.tools?.length) {
              for (const name of botB.tools) combined.add(name);
              fromBot = true;
            }
            if (ruleB?.tools?.length) {
              for (const name of ruleB.tools) combined.add(name);
              fromRule = true;
            }
            toolCount += Math.min(combined.size, server.onDemandToolCount);
            toolNames = [...combined];
          }
        }
      }

      const canReadResources = Boolean(
        server.resourcesSupported && (server.mode === "enabled" || botB?.allTools || ruleB?.allTools),
      );
      if (canReadResources) {
        if (server.mode === "enabled") fromGlobalOn = true;
        if (botB?.allTools) fromBot = true;
        if (ruleB?.allTools) fromRule = true;
      }

      if (toolCount === 0 && !canReadResources) continue;
      totalTools += toolCount;
      rows.push({
        server,
        toolCount,
        toolNames,
        canReadResources,
        fromGlobalOn,
        fromBot,
        fromRule,
      });
    }

    return { rows, totalTools };
  }, [showMCPSummary, mcpServers, mcpServerDetails, boundBot?.mcpBindings, t?.mcpBindings]);

  const matchedPluginGroup = useMemo(() => {
    if (!t?.botID || !pluginDetail) return undefined;
    return pluginDetail.automationGroups.find((g) => g.bot.id === t.botID);
  }, [t?.botID, pluginDetail]);

  const pluginImpactLoading =
    isPluginManaged && (pluginDetailQueryRes.isPending || pluginDetailQueryRes.isRefetching);
  const pluginImpactError =
    isPluginManaged &&
    !pluginImpactLoading &&
    (pluginDetailQueryRes.isError || !pluginDetail || (Boolean(t?.botID) && !matchedPluginGroup));
  const pluginImpactReady =
    !isPluginManaged ||
    (!pluginDetailQueryRes.isPending &&
      !pluginDetailQueryRes.isFetching &&
      !pluginDetailQueryRes.isError &&
      Boolean(pluginDetail) &&
      (!t?.botID || Boolean(matchedPluginGroup)));

  const copyBlockReason = !isPluginManaged
    ? ""
    : pluginImpactLoading
      ? pt("AutoImpactLoading")
      : pluginImpactError
        ? pt("AutoImpactLoadError")
        : pluginDetail?.loadError
          ? pt("AutoNoCopyLoadError")
          : pluginDetail?.approvalRequired
            ? pt("AutoNoCopyPending")
            : pluginDetail && !pluginDetail.enabled
              ? pt("AutoNoCopyDisabled")
              : isSuspended
                ? pt("AutoNoCopySuspended")
                : "";

  const hasToolInput =
    Boolean(t?.action.input) &&
    typeof t?.action.input === "object" &&
    Object.keys(t.action.input as Record<string, unknown>).length > 0;

  const hasMessageFilters =
    t?.trigger === "message" &&
    Boolean(
      t.messageFilters?.some(
        (f) =>
          f.mentionSelf ||
          f.directOnly ||
          (f.contains?.length ?? 0) > 0 ||
          (f.prefixes?.length ?? 0) > 0 ||
          (f.ignorePrefixes?.length ?? 0) > 0,
      ),
    );
  const hasDebounce = t?.trigger === "message" && (t.debounceSeconds ?? 0) > 0;
  const showConditionRow =
    Boolean(t) &&
    isReactive &&
    ((t?.sessionRules?.length ?? 0) > 0 || hasDebounce);
  const subscribedEvents = t?.trigger === "event" ? (t.events ?? []) : [];
  const showNextRunRow =
    Boolean(t) &&
    (t?.trigger === "cron" || t?.trigger === "interval" || t?.trigger === "once") &&
    Boolean(t?.enabled && t?.nextRunAt);

  const tMeta = t ? triggerMeta(t.trigger) : null;
  const scheduleSummary = t ? formatSchedule(t) : "";

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="automations"
        mode="detail"
        headerTitle={title}
        headerBreadcrumb={
          <DetailBackBreadcrumb
            listLabel={automationsText.rulesAndSchedulesNav}
            title={title}
            onBack={backToList}
          />
        }
        headerActions={
          <div className="flex items-center gap-1.5">
            <DetailStepper
              index={currentIndex}
              loadedCount={filteredRules.length}
              total={filteredRules.length}
              outOfList={outOfList}
              disabled={dirty}
              onPrev={() => stepToIndex(currentIndex - 1)}
              onNext={() => stepToIndex(currentIndex + 1)}
              onBackToList={backToList}
            />
            {t && (
              dirty ? (
                <>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    disabled={savePendingForCurrent}
                    onClick={() => setDraft({})}
                  >
                    {workbenchText.rulesDiscardChanges}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    loading={savePendingForCurrent}
                    disabled={savePendingForCurrent || !effectiveName.trim()}
                    onClick={submitSave}
                    className="gap-1.5"
                  >
                    <span>{workbenchText.botsSaveBtn}</span>
                    <kbd
                      aria-hidden
                      className="rounded-chip bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] leading-none opacity-85"
                    >
                      {modShortcut("S")}
                    </kbd>
                  </Button>
                </>
              ) : (
                <>
                  {isPluginManaged && pluginImpactError && (
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      onClick={() => void pluginDetailQueryRes.refetch()}
                    >
                      {pt("AutoImpactRetry")}
                    </Button>
                  )}
                  {isPluginManaged && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={Boolean(copyBlockReason) || !pluginImpactReady}
                      title={copyBlockReason || undefined}
                      onClick={() => {
                        if (!pluginImpactReady) return;
                        if (t.botID) {
                          if (!matchedPluginGroup) return;
                          setDetachBotOpen(true);
                        } else {
                          setDetachRuleOpen(true);
                        }
                      }}
                    >
                      {t.botID ? workbenchText.rulesCopyGroup : workbenchText.rulesCopySingle}
                    </Button>
                  )}
                  {t.trigger !== "manual" && (
                    <div className="inline-flex h-7 items-center gap-1.5 px-1.5 text-[12.5px] text-sidebar-foreground">
                      <Switch
                        checked={t.enabled}
                        disabled={togglePendingForCurrent || isSuspended}
                        aria-label={formatMessage(
                          t.enabled ? workbenchText.botsDisableAria : workbenchText.botsEnableAria,
                          { name: t.name },
                        )}
                        onCheckedChange={(checked) =>
                          toggleEnabled.mutate({ targetID: t.id || automationID, enabled: checked })
                        }
                      />
                      <span className="hidden whitespace-nowrap sm:inline">
                        {isSuspended
                          ? workbenchText.rulesStatusSuspended
                          : t.enabled
                            ? workbenchText.botsRailEnabled
                            : workbenchText.botsRailDisabled}
                      </span>
                    </div>
                  )}
                  {isReactive ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={isSuspended}
                      onClick={() => setTrialTask(t)}
                    >
                      <FlaskConical className="size-3.5" aria-hidden />
                      <span>{workbenchText.rulesTrialLabel}</span>
                    </Button>
                  ) : (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      loading={start.isPending}
                      disabled={start.isPending || isSuspended}
                      onClick={() => {
                        recentStart.markStarted();
                        start.mutate(automationID);
                      }}
                    >
                      <Play className="size-3.5" aria-hidden />
                      <span>{automationsText.runNow}</span>
                    </Button>
                  )}
                </>
              )
            )}
          </div>
        }
        headerMore={
          t && !isPluginManaged
            ? [
                {
                  label: automationsText.edit,
                  icon: Pencil,
                  link: { to: "/automations/$automationID/edit", params: { automationID } },
                },
                { label: workbenchText.actionDeleteRule, icon: Trash2, destructive: true, onClick: () => setDeleting(true) },
              ]
            : []
        }
        filterSections={
          <AutomationsFilterRail
            filter={filter}
            sourceFilter={sourceFilter}
            permissionFilter={permFilter}
            botFilter={botFilter}
            bots={bots}
            counts={counts}
            onSelectFilter={(next) =>
              void navigate({
                to: "/automations",
                search: compact({ ...listSearch, filter: next === "all" ? undefined : next }),
              })
            }
            onSelectSource={(next) =>
              void navigate({
                to: "/automations",
                search: compact({ ...listSearch, source: next === "all" ? undefined : next }),
              })
            }
            onSelectPermission={(next) =>
              void navigate({
                to: "/automations",
                search: compact({ ...listSearch, perm: next || undefined }),
              })
            }
            onSelectBot={(next) =>
              void navigate({
                to: "/automations",
                search: compact({ ...listSearch, botID: next || undefined }),
              })
            }
          />
        }
      >
        <section
          aria-label={title}
          data-automation-main-scroll=""
          className="min-h-0 flex-1 overflow-y-auto overscroll-contain"
        >
          {task.error ? (
            <div className="mx-auto box-content max-w-(--doc-width) px-6 py-7 sm:px-10">
              <LoadError resource="automation" error={task.error} onRetry={() => task.refetch()} />
            </div>
          ) : !t ? (
            <div className="mx-auto box-content grid max-w-(--doc-width) gap-4 px-6 py-7 sm:px-10">
              <Skeleton className="h-8 w-2/3" />
              <Skeleton className="h-28" />
              <Skeleton className="h-44" />
            </div>
          ) : (
            <article
              data-automation-detail-article=""
              className="mx-auto box-content flex max-w-(--doc-width) flex-col gap-[22px] px-6 pt-7 pb-12 sm:px-10"
            >
              <ConfirmDialog
                open={deleting}
                onOpenChange={setDeleting}
                title={formatMessage(automationsText.deleteAutomation, { name: t.name })}
                description={automationsText.onlyAutomationSettingsAreDeleted}
                confirmLabel={automationsText.delete}
                onConfirm={async () => {
                  await unwrap(client.DELETE("/api/v1/automations/{automationID}", { params: { path: { automationID } } }));
                  void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
                  void queryClient.invalidateQueries({ queryKey: botKeys.all() });
                  toast.success(liveCopy(() => automationsText.automationDeleted));
                  leaveGuard.allowNextNavigation();
                  void navigate({ to: "/automations", search: listSearch, replace: true });
                }}
              />

              <div className="flex flex-col gap-2">
                <label htmlFor={nameInputId} className="sr-only">
                  {workbenchText.rulesNameInputAria}
                </label>
                <input
                  id={nameInputId}
                  type="text"
                  disabled={savePendingForCurrent || isPluginManaged}
                  value={effectiveName}
                  onChange={(e) => {
                    if (savePendingForCurrent || isPluginManaged) return;
                    setDraft((prev) => ({ ...prev, name: e.target.value }));
                  }}
                  className="w-full rounded-sm border-0 bg-transparent p-0 text-[20px] font-semibold leading-[1.45] tracking-[-0.01em] text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-70"
                />

                <dl className="m-0 grid grid-cols-[72px_minmax(0,1fr)] text-[12.5px]">
                  <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                    {workbenchText.rulesOwnerLabel}
                  </dt>
                  <dd className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-[26px]">
                    {t.ownerPlugin ? (
                      <>
                        <button
                          type="button"
                          onClick={() =>
                            void navigate({
                              to: "/settings/plugins/installed/$name",
                              params: { name: t.ownerPlugin! },
                              search: { tab: "automation" },
                            })
                          }
                          className="inline-flex items-center gap-1.5 rounded-chip border border-border bg-muted/40 px-2 py-0.5 text-xs font-medium text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        >
                          <Puzzle className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                          <span>{t.ownerPlugin}</span>
                        </button>
                        <Badge tone="neutral" className="px-1.5 py-0 text-[10.5px] font-normal whitespace-nowrap">
                          {actionKindLabel(actionKind)}
                        </Badge>
                        {isSuspended && (
                          <Badge tone="warning" className="gap-1 px-1.5 py-0 text-[10.5px] whitespace-nowrap">
                            <PauseCircle className="size-3 shrink-0" aria-hidden />
                            {workbenchText.rulesStatusSuspended}
                          </Badge>
                        )}
                      </>
                    ) : boundBot ? (
                      <Link
                        to="/bots/$botID"
                        params={{ botID: boundBot.id }}
                        className="inline-flex items-center gap-1.5 font-medium text-foreground hover:text-primary hover:underline"
                      >
                        <BotAvatar id={boundBot.id} avatar={boundBot.avatar} name={boundBot.name} disabled={!boundBot.enabled} size="sm" />
                        <span>{boundBot.name}</span>
                      </Link>
                    ) : t.botID ? (
                      <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                        <BotAvatar id={t.botID} name={t.botID} size="sm" />
                        <span>{t.botID}</span>
                      </span>
                    ) : (
                      <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                        <span
                          aria-hidden="true"
                          className="inline-flex size-5 shrink-0 items-center justify-center rounded-[5px] bg-muted text-[10.5px] font-semibold text-sidebar-foreground"
                        >
                          {workbenchText.rulesStandaloneInitial}
                        </span>
                        <span>{workbenchText.rulesStandalone}</span>
                      </span>
                    )}
                  </dd>

                  <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                    {workbenchText.rulesTriggerLabel}
                  </dt>
                  <dd className="m-0 flex min-w-0 flex-col leading-[26px]">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                      {tMeta && (
                        <>
                          <tMeta.Icon className="size-3.5 shrink-0 text-sidebar-foreground" aria-hidden />
                          <span className="font-medium text-foreground">{tMeta.label}</span>
                        </>
                      )}
                      {scheduleSummary && scheduleSummary !== tMeta?.label && (
                        <span className="text-sidebar-foreground">{scheduleSummary}</span>
                      )}
                      {t.trigger === "cron" && t.cron && (
                        <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11.5px] leading-none text-sidebar-foreground">
                          {t.cron}
                        </code>
                      )}
                    </div>
                    {t.scheduleError && (
                      <div className="mt-1 flex flex-wrap items-center gap-2 text-xs text-warning">
                        <span>{t.scheduleError}</span>
                        <Link
                          to="/automations/$automationID/edit"
                          params={{ automationID }}
                          className="inline-flex items-center gap-0.5 font-medium text-primary hover:underline"
                        >
                          <span>{workbenchText.rulesChangeTimeLink}</span>
                          <ChevronRight className="size-3.5" aria-hidden />
                        </Link>
                      </div>
                    )}
                  </dd>

                  {showConditionRow && (
                    <>
                      <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                        {workbenchText.rulesConditionLabel}
                      </dt>
                      <dd className="m-0 flex min-w-0 flex-wrap items-center gap-1.5 leading-[26px] text-sidebar-foreground">
                        {t.sessionRules.map((rule, index) => (
                          <Fragment key={`${rule.channelID}:${index}`}>
                            {index > 0 && <span aria-hidden>,</span>}
                            <SourceScope {...rule} />
                          </Fragment>
                        ))}
                        {hasDebounce && (
                          <span>
                            {t.sessionRules.length > 0 ? "· " : ""}
                            {formatMessage(workbenchText.rulesDebounceNote, { seconds: t.debounceSeconds ?? 0 })}
                          </span>
                        )}
                      </dd>
                    </>
                  )}

                  {hasMessageFilters && (
                    <>
                      <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                        {workbenchText.rulesFilterLabel}
                      </dt>
                      <dd
                        data-automation-filters-summary=""
                        className="m-0 grid min-w-0 gap-1.5 pt-0.5 pb-1.5"
                      >
                        <MessageFilterBadges filters={t.messageFilters} />
                      </dd>
                    </>
                  )}

                  {subscribedEvents.length > 0 && (
                    <>
                      <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                        {workbenchText.rulesEventsLabel}
                      </dt>
                      <dd data-automation-events="" className="m-0 flex min-w-0 flex-col gap-1 py-0.5">
                        {subscribedEvents.map((ev, index) => (
                          <div key={`${ev}:${index}`} className="flex items-center gap-1.5">
                            <code className="min-w-0 truncate rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-foreground">
                              {ev}
                            </code>
                            <CopyButton
                              value={ev}
                              label={`${shared.copy} ${formatMessage(automationsText.event, { index: index + 1 })}`}
                              className="size-6 shrink-0"
                            />
                          </div>
                        ))}
                        {sourceGap && (
                          <span data-event-source-gap="" className="text-xs text-warning">
                            {sourceGap}
                          </span>
                        )}
                      </dd>
                    </>
                  )}

                  {showNextRunRow && (
                    <>
                      <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                        {automationsText.nextRun}
                      </dt>
                      <dd className="m-0 flex min-w-0 items-center leading-[26px] text-sidebar-foreground tabular">
                        {formatDateTime(t.nextRunAt)}
                      </dd>
                    </>
                  )}

                  <dt className="m-0 text-xs leading-[26px] text-muted-foreground">
                    {automationsText.recentRuns}
                  </dt>
                  <dd className="m-0 flex min-w-0 flex-wrap items-center gap-2 leading-[26px]">
                    {t.lastRun ? (
                      <>
                        <StatusBadge status={t.lastRun.status} className="whitespace-nowrap" />
                        <span className="text-sidebar-foreground tabular">
                          {formatRelative(t.lastRun.startedAt)}
                        </span>
                      </>
                    ) : (
                      <span className="text-muted-foreground">{automationsText.noRunsYet}</span>
                    )}
                    <Link
                      to="/runs"
                      search={{ automationID: t.id }}
                      className="inline-flex items-center gap-0.5 text-xs text-primary hover:underline"
                    >
                      <span>{workbenchText.rulesRunHistoryLink}</span>
                      <ChevronRight className="size-3.5" aria-hidden />
                    </Link>
                    <Link
                      to="/events"
                      search={{ automationID: t.id }}
                      className="inline-flex items-center gap-0.5 text-xs text-primary hover:underline"
                    >
                      <span>{eventsText.title}</span>
                      <ChevronRight className="size-3.5" aria-hidden />
                    </Link>
                  </dd>
                </dl>
              </div>

              {t.personAccountAdvisories && t.personAccountAdvisories.length > 0 && (
                <section
                  role="region"
                  aria-label={automationsText.personAdvisoryTitle}
                  data-person-advisories=""
                  className="rounded-lg border border-warning/40 bg-warning-soft/40 px-4 py-3"
                >
                  <div className="flex items-start gap-2.5">
                    <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                    <div className="min-w-0 flex-1 space-y-2.5">
                      <h2 className="text-xs font-semibold text-foreground">{automationsText.personAdvisoryTitle}</h2>
                      {t.personAccountAdvisories.map((advisory) => {
                        const isDeny = advisory.list === "deny";
                        return (
                          <div key={`${advisory.personID}:${advisory.list}`} className="space-y-2">
                            <p className="text-xs text-muted-foreground">
                              {formatMessage(
                                isDeny ? automationsText.personAdvisoryDenyDesc : automationsText.personAdvisoryDesc,
                                { name: advisory.displayName },
                              )}
                            </p>
                            <ul className="space-y-1.5">
                              {advisory.missingAccounts.map((acc) => {
                                const ch = channels.data?.find((c) => c.id === acc.channelID);
                                return (
                                  <li
                                    key={acc.identityURI}
                                    className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-border-subtle bg-background px-3 py-1.5 text-xs"
                                  >
                                    <div className="flex min-w-0 items-center gap-2">
                                      <ChannelIcon type={acc.channelType ?? ch?.type} icon={ch?.icon} size={14} tone="tinted" />
                                      <span className="truncate font-medium text-foreground">{acc.name}</span>
                                    </div>
                                    <Button
                                      type="button"
                                      size="sm"
                                      variant="outline"
                                      className="h-7 gap-1 px-2.5 text-xs whitespace-nowrap"
                                      disabled={optInAccount.isPending}
                                      onClick={() =>
                                        optInAccount.mutate({
                                          targetID: t.id || automationID,
                                          currentSenders: t.senders,
                                          list: isDeny ? "deny" : "allow",
                                          identityURI: acc.identityURI,
                                        })
                                      }
                                    >
                                      {isDeny ? (
                                        <Ban className="size-3.5" aria-hidden />
                                      ) : (
                                        <UserPlus className="size-3.5" aria-hidden />
                                      )}
                                      {isDeny ? automationsText.alsoBlock : automationsText.addToTrigger}
                                    </Button>
                                  </li>
                                );
                              })}
                            </ul>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                </section>
              )}

              {actionKind === "agent" ? (
                <section className="flex flex-col gap-2">
                  <label htmlFor={promptInputId} className="text-xs font-semibold text-foreground">
                    {workbenchText.rulesInstructionsHeading}
                  </label>
                  <PromptInput
                    id={promptInputId}
                    minRows={3}
                    disabled={savePendingForCurrent || isPluginManaged}
                    ariaLabel={workbenchText.rulesInstructionsHeading}
                    placeholder={workbenchText.rulesInstructionsPlaceholder}
                    value={effectivePrompt}
                    onChange={(nextValue) => {
                      if (savePendingForCurrent || isPluginManaged) return;
                      setDraft((prev) => ({ ...prev, prompt: nextValue }));
                    }}
                    className="rounded-lg border-border"
                    editorClassName="min-h-[88px] text-[13px] leading-[1.65]"
                  />
                </section>
              ) : actionKind === "script" ? (
                <section className="flex flex-col gap-2">
                  <div className="flex items-center justify-between gap-2">
                    <h2 className="text-xs font-semibold text-foreground">{automationsText.actionKindScript}</h2>
                    {isPluginManaged && ownerPluginName ? (
                      <Link
                        to="/settings/plugins/installed/$name"
                        params={{ name: ownerPluginName }}
                        search={{}}
                        className="inline-flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                      >
                        <span>{workbenchText.rulesScriptForkPlugin}</span>
                        <ChevronRight className="size-3.5" aria-hidden />
                      </Link>
                    ) : (
                      <Link
                        to="/automations/$automationID/edit"
                        params={{ automationID }}
                        className="inline-flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                      >
                        <span>{workbenchText.rulesEditLink}</span>
                        <ChevronRight className="size-3.5" aria-hidden />
                      </Link>
                    )}
                  </div>
                  {isPluginManaged && pluginScriptPath ? (
                    pluginScriptFileQuery.isPending ? (
                      <Skeleton className="h-36" />
                    ) : pluginScriptFileQuery.isError ? (
                      <LoadError
                        resource="plugins"
                        error={pluginScriptFileQuery.error}
                        onRetry={() => void pluginScriptFileQuery.refetch()}
                      />
                    ) : pluginScriptFileQuery.data?.previewable !== false &&
                      typeof pluginScriptFileQuery.data?.content === "string" ? (
                      <NumberedScriptPreview
                        pathLabel={pluginScriptPath}
                        code={pluginScriptFileQuery.data.content}
                        expanded={scriptExpanded}
                        onToggleExpand={() => setScriptExpanded((prev) => !prev)}
                        onViewFullFile={() => setSourceDialogFile(pluginScriptPath)}
                      />
                    ) : (
                      <div className="rounded-card border border-border bg-card px-4 py-3 text-xs text-muted-foreground">
                        {pluginScriptFileQuery.data?.reason === "binary"
                          ? pt("SourceBinary")
                          : pt("SourceTooLarge")}
                      </div>
                    )
                  ) : t.action.code ? (
                    <NumberedScriptPreview
                      pathLabel={t.action.scriptPath || automationsText.scriptSourceInline}
                      code={t.action.code}
                      expanded={scriptExpanded}
                      onToggleExpand={() => setScriptExpanded((prev) => !prev)}
                    />
                  ) : (
                    <p className="rounded-lg border border-border-subtle bg-sidebar/60 px-3 py-2.5 text-[12.5px] text-sidebar-foreground">
                      {t.action.scriptPath || automationsText.scriptSourceInline}
                    </p>
                  )}
                </section>
              ) : (
                <section className="flex flex-col gap-2">
                  <div className="flex items-center justify-between gap-2">
                    <h2 className="text-xs font-semibold text-foreground">{automationsText.actionKindFunction}</h2>
                    {!isPluginManaged && (
                      <Link
                        to="/automations/$automationID/edit"
                        params={{ automationID }}
                        className="inline-flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                      >
                        <span>{workbenchText.rulesEditLink}</span>
                        <ChevronRight className="size-3.5" aria-hidden />
                      </Link>
                    )}
                  </div>
                  <div className="rounded-lg border border-border-subtle bg-sidebar/60 px-3 py-2.5 text-[13px] text-foreground">
                    {actionSummaryText(t, owners)}
                  </div>
                </section>
              )}

              {hasToolInput && (
                <section className="flex flex-col gap-2">
                  <h2 className="text-xs font-semibold text-foreground">{workbenchText.rulesInputHeading}</h2>
                  <Code className="rounded-lg border border-border-subtle bg-sidebar/60 text-xs">
                    {prettyJSON(t.action.input)}
                  </Code>
                </section>
              )}

              <section aria-label={automationsText.sectionGuardrailsTitle} className="flex flex-col gap-2.5">
                <div className="flex flex-wrap items-baseline gap-2">
                  <h2 className="text-xs font-semibold text-foreground">{automationsText.sectionGuardrailsTitle}</h2>
                  <span className="text-xs text-muted-foreground">{workbenchText.rulesPermSubtitle}</span>
                </div>
                <PermissionTierPicker
                  value={effectivePerm}
                  disabled={savePendingForCurrent || isPluginManaged}
                  onChange={(mode) => {
                    if (isPluginManaged) return;
                    setDraft((prev) => ({ ...prev, permissionMode: mode }));
                  }}
                />
              </section>

              {showMCPSummary && (
                <section
                  aria-label={mcpText.externalToolsTitle}
                  data-automation-mcp-summary=""
                  className="flex flex-col gap-2.5"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <h2 className="text-xs font-semibold text-foreground">{mcpText.externalToolsTitle}</h2>
                      <span className="font-mono text-xs text-muted-foreground tabular">
                        {formatMessage(mcpText.summaryTotalCount, { count: effectiveMCPSummary.totalTools })}
                      </span>
                    </div>
                    <div className="flex items-center gap-3">
                      {boundBot && !boundBot.ownerPlugin && (
                        <Link
                          to="/bots/$botID/mcp"
                          params={{ botID: boundBot.id }}
                          className="inline-flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                        >
                          <span>{zh ? "在 Bot 中修改" : "Edit in Bot"}</span>
                          <ChevronRight className="size-3.5" aria-hidden />
                        </Link>
                      )}
                      <Link
                        to="/automations/$automationID/edit"
                        params={{ automationID }}
                        className="inline-flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                      >
                        <span>{zh ? "修改绑定" : "Edit bindings"}</span>
                        <ChevronRight className="size-3.5" aria-hidden />
                      </Link>
                    </div>
                  </div>

                  {effectivePerm === "read_only" && (
                    <div
                      data-automation-mcp-readonly=""
                      className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-3 py-2 text-xs text-warning"
                    >
                      <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                      <span>{mcpText.summaryReadOnlyBlockedNote}</span>
                    </div>
                  )}

                  {effectiveMCPSummary.rows.length === 0 ? (
                    <div className="rounded-lg border border-border-subtle bg-sidebar/60 px-3 py-3 text-xs text-muted-foreground">
                      {mcpText.summaryNoActiveAccess}
                    </div>
                  ) : (
                    <div
                      className={cn(
                        "divide-y divide-border-subtle overflow-hidden rounded-lg border border-border-subtle bg-background transition-opacity",
                        effectivePerm === "read_only" && "opacity-60",
                      )}
                    >
                      {effectiveMCPSummary.rows.map((row) => {
                        const sources: string[] = [];
                        if (row.fromGlobalOn) sources.push(mcpText.summarySourceOn);
                        if (row.fromBot) sources.push(boundBot?.name || mcpText.summarySourceBot);
                        if (row.fromRule) sources.push(mcpText.summarySourceRule);
                        const previewTools = row.toolNames.slice(0, 6);
                        const extraCount = Math.max(0, row.toolNames.length - previewTools.length);
                        return (
                          <div
                            key={row.server.id}
                            data-automation-mcp-server={row.server.id}
                            className="grid gap-1.5 px-3.5 py-2.5 text-xs"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex min-w-0 items-center gap-2">
                                <Server className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                                <Link
                                  to="/ai/mcp/$serverID"
                                  params={{ serverID: row.server.id }}
                                  className="truncate font-medium text-foreground hover:text-primary hover:underline"
                                >
                                  {row.server.name}
                                </Link>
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
                                {sources.length > 0 && (
                                  <Badge tone="neutral">{sources.join(" + ")}</Badge>
                                )}
                              </div>
                            </div>

                            {previewTools.length > 0 && (
                              <div className="flex flex-wrap items-center gap-1">
                                {previewTools.map((toolName) => (
                                  <code
                                    key={toolName}
                                    className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-foreground"
                                  >
                                    {toolName}
                                  </code>
                                ))}
                                {extraCount > 0 && (
                                  <span className="text-[11px] text-muted-foreground">+{extraCount}</span>
                                )}
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}

                  {effectivePerm !== "read_only" && (
                    <p className="text-xs text-muted-foreground">
                      {effectivePerm === "full_access"
                        ? mcpText.summaryFullAccessDirectNote
                        : mcpText.summaryStandardDirectNote}
                    </p>
                  )}
                </section>
              )}
            </article>
          )}
        </section>
      </AutomationWorkbenchLayout>

      <AutomationTrialDrawer
        task={trialTask}
        open={Boolean(trialTask)}
        onOpenChange={(open) => !open && setTrialTask(undefined)}
      />

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={automationsText.discardEditRuleTitle}
        description={automationsText.discardEditRuleDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />

      {ownerPluginName && (
        <>
          <PluginSourceDialog
            open={sourceDialogFile !== null}
            onOpenChange={(open) => {
              if (!open) setSourceDialogFile(null);
            }}
            pluginName={ownerPluginName}
            pluginTitle={pluginDetail?.title}
            initialFile={sourceDialogFile ?? undefined}
          />

          <PluginDetachRuleDialog
            rule={detachRuleOpen && t ? { name: t.name, actionKind } : null}
            onClose={() => setDetachRuleOpen(false)}
            onForkWholePlugin={() => setForkOpen(true)}
            onConfirm={async () => {
              if (!t) return;
              const res = await unwrap<Schemas["http.AutomationDetachResp"]>(
                client.POST("/api/v1/automations/{automationID}/detach", {
                  params: { path: { automationID: t.id } },
                }),
              );
              void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
              void queryClient.invalidateQueries({ queryKey: pluginKeys.detail(ownerPluginName) });
              toast.success(pt("DetachDoneToast"), {
                action: {
                  label: pt("DetachEditAction"),
                  onClick: () =>
                    void navigate({
                      to: "/automations/$automationID/edit",
                      params: { automationID: res.automation.id },
                    }),
                },
              });
            }}
          />

          <PluginDetachBotDialog
            group={detachBotOpen && t?.botID && matchedPluginGroup ? matchedPluginGroup : null}
            onClose={() => setDetachBotOpen(false)}
            onForkWholePlugin={() => setForkOpen(true)}
            onConfirm={async () => {
              if (!t?.botID) return;
              const res = await unwrap<Schemas["http.BotDetachResp"]>(
                client.POST("/api/v1/bots/{botID}/detach", {
                  params: { path: { botID: t.botID } },
                }),
              );
              void queryClient.invalidateQueries({ queryKey: botKeys.all() });
              void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
              void queryClient.invalidateQueries({ queryKey: pluginKeys.detail(ownerPluginName) });
              toast.success(pt("DetachDoneToast"), {
                action: {
                  label: pt("DetachEditAction"),
                  onClick: () =>
                    void navigate({
                      to: "/bots/$botID",
                      params: { botID: res.bot.id },
                      search: {},
                    }),
                },
              });
            }}
          />

          <PluginForkDialog
            pluginName={forkOpen ? ownerPluginName : null}
            onClose={() => setForkOpen(false)}
            onFork={async (newName) => {
              await unwrap(
                client.POST("/api/v1/plugins/{name}/fork", {
                  params: { path: { name: ownerPluginName } },
                  body: { newName },
                }),
              );
              void queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
              toast.success(formatMessage(pt("ForkSucceeded"), { name: newName }));
              void navigate({ to: "/settings/plugins/installed/$name", params: { name: newName }, search: {} });
            }}
          />
        </>
      )}
    </>
  );
}
