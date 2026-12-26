import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, Link, Navigate, useNavigate } from "@tanstack/react-router";
import { ChevronRight, Server } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { GuidedFormLayout, scheduleElementFocus } from "@/components/automations/guided-form";
import { DetailBackBreadcrumb } from "@/components/automations/workbench-ui";
import { MCPBindingEditor } from "@/components/mcp/binding-editor";
import { MCPBindingSummary } from "@/components/mcp/binding-summary";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, LoadError, Skeleton } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type Automation,
  type Bot,
  type MCPBinding,
  type MCPServer,
  type MCPServerDetail,
  type Page as ListPage,
} from "@/lib/api";
import { useSession } from "@/lib/auth";
import { automationKeys } from "@/lib/automations";
import { botKeys, useBot } from "@/lib/bots";
import {
  effectiveMCPToolMode,
  isBindableMCPServer,
  mcpKeys,
  mcpServerDetailQuery,
  mcpServersQuery,
} from "@/lib/mcp";
import { modShortcut } from "@/lib/platform";
import { readAllPages } from "@/lib/query";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const botMCPRoute = getRouteApi("/app/bots/$botID/mcp");

function cloneBindings(bindings: readonly MCPBinding[] | undefined): MCPBinding[] {
  if (!bindings?.length) return [];
  return bindings.map((item) =>
    item.allTools
      ? { serverID: item.serverID, allTools: true }
      : { serverID: item.serverID, allTools: false, tools: [...(item.tools ?? [])] },
  );
}

function normalizeBindingForCompare(bindings: readonly MCPBinding[]): string {
  const normalized = bindings
    .map((item) => ({
      serverID: item.serverID,
      allTools: Boolean(item.allTools),
      tools: item.allTools ? [] : Array.from(new Set(item.tools ?? [])).sort(),
    }))
    .sort((a, b) => a.serverID.localeCompare(b.serverID));
  return JSON.stringify(normalized);
}

function normalizeBindingsForSubmit(bindings: readonly MCPBinding[]): MCPBinding[] {
  return bindings.map((item) =>
    item.allTools
      ? { serverID: item.serverID, allTools: true }
      : { serverID: item.serverID, allTools: false, tools: Array.from(new Set(item.tools ?? [])) },
  );
}

interface GlobalOnServerSummary {
  server: MCPServer;
  enabledToolCount: number;
  hasResources: boolean;
}

/**
 * BotMCPPage is the dedicated full-page route (/bots/$botID/mcp) for managing
 * a Bot's on-demand external MCP tool bindings with live effective access preview.
 */
export default function BotMCPPage() {
  const locale = useLocale();
  const zh = locale === "zh-Hans";
  const { isAdmin } = useSession();
  const { botID } = botMCPRoute.useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const botQuery = useBot(botID, isAdmin);
  const bot = botQuery.data;

  const serversQuery = useQuery({
    ...mcpServersQuery(),
    enabled: isAdmin && !bot?.ownerPlugin,
  });
  const servers = useMemo(() => serversQuery.data ?? [], [serversQuery.data]);
  const serversByID = useMemo(() => new Map(servers.map((s) => [s.id, s] as const)), [servers]);

  const automationsQuery = useQuery({
    queryKey: automationKeys.flatList(),
    enabled: isAdmin && !bot?.ownerPlugin,
    staleTime: 30_000,
    queryFn: () =>
      readAllPages<Automation>((cursor) =>
        unwrap<ListPage<Automation>>(
          client.GET("/api/v1/automations", { params: { query: { after: cursor, limit: 200 } } }),
        ),
      ),
  });

  const inheritingAutomations = useMemo(
    () =>
      (automationsQuery.data ?? [])
        .filter((rule) => rule.botID === botID)
        .map((rule) => ({ id: rule.id, name: rule.name })),
    [automationsQuery.data, botID],
  );

  const serverSignature = bot
    ? `${bot.id}|${bot.updatedAt}|${normalizeBindingForCompare(bot.mcpBindings ?? [])}`
    : "";
  const [syncedSignature, setSyncedSignature] = useState("");
  const [draft, setDraft] = useState<MCPBinding[]>([]);
  const [baseline, setBaseline] = useState<MCPBinding[]>([]);
  const [validationTriggered, setValidationTriggered] = useState(false);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const submitErrorRef = useRef<HTMLParagraphElement>(null);

  if (bot && serverSignature !== syncedSignature) {
    const cloned = cloneBindings(bot.mcpBindings);
    const sameBot = syncedSignature.startsWith(`${bot.id}|`);
    if (!sameBot || normalizeBindingForCompare(draft) === normalizeBindingForCompare(baseline)) {
      setSyncedSignature(serverSignature);
      setDraft(cloned);
      setBaseline(cloned);
      setValidationTriggered(false);
      setSubmitError(null);
    }
  }

  const detailServerIDs = useMemo(() => {
    const ids = new Set<string>();
    for (const item of draft) {
      if (serversByID.has(item.serverID)) ids.add(item.serverID);
    }
    for (const server of servers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      if (server.mode === "enabled" || server.toolOverrideCount > 0) {
        ids.add(server.id);
      }
    }
    return [...ids];
  }, [draft, servers, serversByID]);

  const detailQueries = useQueries({
    queries: detailServerIDs.map((id) => ({
      ...mcpServerDetailQuery(id),
      enabled: isAdmin && !bot?.ownerPlugin,
    })),
  });

  const serverDetails = useMemo(() => {
    const map = new Map<string, MCPServerDetail>();
    for (let i = 0; i < detailServerIDs.length; i += 1) {
      const detail = detailQueries[i]?.data;
      if (detail) map.set(detailServerIDs[i], detail);
    }
    return map;
  }, [detailServerIDs, detailQueries]);

  const globalOnServers = useMemo<GlobalOnServerSummary[]>(() => {
    const list: GlobalOnServerSummary[] = [];
    for (const server of servers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;
      const detail = serverDetails.get(server.id);
      let enabledCount = 0;
      if (detail) {
        for (const tool of detail.tools) {
          const eff = effectiveMCPToolMode(detail.mode, tool.overrideMode || detail.toolModes?.[tool.name]);
          if (eff === "enabled") enabledCount += 1;
        }
      } else if (server.mode === "enabled") {
        enabledCount = Math.max(0, server.toolCount - server.onDemandToolCount);
      }
      const hasResources = server.mode === "enabled" && server.resourcesSupported;
      if (enabledCount > 0 || hasResources) {
        list.push({ server, enabledToolCount: enabledCount, hasResources });
      }
    }
    return list;
  }, [servers, serverDetails]);

  const bindableServers = useMemo(() => servers.filter((s) => isBindableMCPServer(s)), [servers]);

  const dirty = Boolean(bot) && normalizeBindingForCompare(draft) !== normalizeBindingForCompare(baseline);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const blockingErrors = useMemo(() => {
    const map = new Map<string, string>();
    for (const item of draft) {
      if (serversQuery.isSuccess && !serversByID.has(item.serverID)) {
        map.set(item.serverID, mcpText.bindingServerMissingNotice);
        continue;
      }
      if (!item.allTools && (item.tools?.length ?? 0) === 0) {
        map.set(item.serverID, mcpText.bindingSelectAtLeastOneTool);
      }
    }
    return map;
  }, [draft, serversByID, serversQuery.isSuccess, locale]);

  const displayedErrors = validationTriggered ? blockingErrors : undefined;
  const hasBlockingErrors = blockingErrors.size > 0;

  const saveMutation = useMutation({
    mutationFn: (payload: MCPBinding[]) =>
      unwrap<Bot>(
        client.PATCH("/api/v1/bots/{botID}", {
          params: { path: { botID } },
          body: { mcpBindings: payload },
        }),
      ),
    onSuccess: (updated) => {
      queryClient.setQueryData(botKeys.detail(updated.id), updated);
      queryClient.setQueriesData<Bot[]>({ queryKey: ["bots", "list"] }, (prev) =>
        Array.isArray(prev) ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev,
      );
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      setSubmitError(null);
      leaveGuard.allowNextNavigation();
      toast.success(liveCopy(() => workbenchText.botsSavedToast));
      void navigate({ to: "/bots/$botID", params: { botID }, search: {}, replace: true });
    },
    onError: (err) => {
      setSubmitError(err);
      scheduleElementFocus(submitErrorRef);
    },
  });

  if (bot?.ownerPlugin) {
    return <Navigate to="/bots/$botID" params={{ botID }} search={{}} replace />;
  }

  const backToBot = () => {
    void navigate({ to: "/bots/$botID", params: { botID }, search: {} });
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitError(null);
    setValidationTriggered(true);
    if (hasBlockingErrors || !dirty || saveMutation.isPending) {
      return;
    }
    saveMutation.mutate(normalizeBindingsForSubmit(draft));
  };

  const firstErrorText = hasBlockingErrors ? [...blockingErrors.values()][0] : "";
  const footerSummary = (() => {
    if (hasBlockingErrors) return { text: firstErrorText, isError: true };
    if (!dirty) return { text: zh ? "尚未修改" : "No changes yet", isError: false };
    return {
      text: zh
        ? `已配置 ${draft.length} 个按需服务器绑定`
        : `${draft.length} on-demand ${draft.length === 1 ? "server" : "servers"} configured`,
      isError: false,
    };
  })();

  const breadcrumbListLabel = bot ? `${workbenchText.navBots} / ${bot.name}` : workbenchText.navBots;
  const pageSubtitle = bot
    ? zh
      ? `设置「${bot.name}」可以使用哪些按需 MCP 工具。`
      : `Choose which on-demand MCP tools "${bot.name}" can use.`
    : "";

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="bots"
        mode="create"
        headerTitle={mcpText.externalToolsTitle}
        headerBreadcrumb={
          <DetailBackBreadcrumb
            listLabel={breadcrumbListLabel}
            title={mcpText.externalToolsTitle}
            onBack={backToBot}
          />
        }
      >
        {botQuery.error ? (
          <div className="mx-auto box-content max-w-(--doc-width) px-6 py-7 sm:px-10">
            <LoadError resource="bots" error={botQuery.error} onRetry={() => void botQuery.refetch()} />
          </div>
        ) : !bot ? (
          <div className="mx-auto box-content grid max-w-(--doc-width) gap-4 px-6 py-7 sm:px-10">
            <Skeleton className="h-8 w-1/2" />
            <Skeleton className="h-32" />
            <Skeleton className="h-44" />
          </div>
        ) : (
          <GuidedFormLayout
            ariaLabel={mcpText.externalToolsTitle}
            title={mcpText.externalToolsTitle}
            description={pageSubtitle}
            onSubmit={handleSubmit}
            submitEnabled={dirty && !hasBlockingErrors && !saveMutation.isPending}
            previewAriaLabel={mcpText.summaryTitle}
            previewTitle={mcpText.summaryTitle}
            preview={
              <MCPBindingSummary
                bindings={draft}
                servers={servers}
                serverDetails={serverDetails}
                inheritingAutomations={inheritingAutomations}
                className="max-w-none"
              />
            }
            footer={
              <>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={saveMutation.isPending}
                  onClick={backToBot}
                >
                  {shared.cancel}
                </Button>
                <span
                  className={cn(
                    "min-w-0 flex-1 truncate text-right text-xs",
                    footerSummary.isError ? "text-destructive" : "text-muted-foreground",
                  )}
                >
                  {footerSummary.text}
                </span>
                <Button
                  type="submit"
                  loading={saveMutation.isPending}
                  disabled={!dirty || hasBlockingErrors || saveMutation.isPending}
                >
                  <span>{workbenchText.botsSaveBtn}</span>
                  <kbd
                    aria-hidden="true"
                    className="ml-0.5 rounded bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] opacity-85"
                  >
                    {modShortcut("↵")}
                  </kbd>
                </Button>
              </>
            }
          >
            <div className="grid min-w-0 gap-6">
              {serversQuery.error && (
                <LoadError
                  resource="tools"
                  error={serversQuery.error}
                  onRetry={() => void serversQuery.refetch()}
                />
              )}

              {globalOnServers.length > 0 && (
                <section
                  aria-label={zh ? "所有 Bot 可用" : "Available to all Bots"}
                  data-bot-mcp-global=""
                  className="grid min-w-0 gap-2.5"
                >
                  <div className="grid gap-0.5">
                    <h2 className="text-sm font-semibold text-foreground">
                      {zh ? "所有 Bot 可用" : "Available to all Bots"}
                    </h2>
                    <p className="text-xs text-muted-foreground">
                      {zh
                        ? "在服务器中设为开启的工具不需要绑定，也不能在这里关闭。"
                        : "Tools set to On are already available to all Bots without binding."}
                    </p>
                  </div>

                  <div className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
                    {globalOnServers.map(({ server, enabledToolCount, hasResources }) => (
                      <Link
                        key={server.id}
                        to="/ai/mcp/$serverID"
                        params={{ serverID: server.id }}
                        className="flex items-center justify-between gap-3 px-3.5 py-2.5 text-xs transition-colors hover:bg-hover/65"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <Server className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                          <span className="truncate font-medium text-foreground">{server.name}</span>
                          <span className="rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                            {server.slug}
                          </span>
                        </div>
                        <div className="flex shrink-0 items-center gap-2 text-muted-foreground">
                          <span className="tabular">
                            {formatMessage(mcpText.toolsCount, { count: enabledToolCount })}
                          </span>
                          {hasResources && (
                            <Badge tone="outline">{mcpText.summaryResourceCapableBadge}</Badge>
                          )}
                          <ChevronRight className="size-3.5" aria-hidden />
                        </div>
                      </Link>
                    ))}
                  </div>
                </section>
              )}

              <section
                aria-label={zh ? "只给这个 Bot 的按需工具" : "Only for this Bot"}
                data-bot-mcp-ondemand=""
                className="grid min-w-0 gap-3"
              >
                <div className="grid gap-0.5">
                  <h2 className="text-sm font-semibold text-foreground">
                    {zh ? "只给这个 Bot 的按需工具" : "Only for this Bot"}
                  </h2>
                  <p className="text-xs text-muted-foreground">
                    {zh
                      ? "只列出范围为按需的工具。绑定后，这个 Bot 的对话、自动回复和规则都能使用。"
                      : "Only on-demand tools are listed. Bound tools are available in this Bot's chats and rules."}
                  </p>
                </div>

                {serversQuery.isPending ? (
                  <Skeleton className="h-28" />
                ) : bindableServers.length === 0 && draft.length === 0 ? (
                  <div
                    data-bot-mcp-empty=""
                    className="grid justify-items-start gap-2.5 rounded-card border border-dashed border-border bg-muted/25 p-4 text-xs text-muted-foreground"
                  >
                    <p>{mcpText.bindingNoBindableServers}</p>
                    <Button variant="outline" size="sm" asChild>
                      <Link to="/ai/mcp">{mcpText.manageServers}</Link>
                    </Button>
                  </div>
                ) : (
                  <MCPBindingEditor
                    value={draft}
                    onChange={(next) => {
                      setDraft(next);
                      setSubmitError(null);
                    }}
                    servers={servers}
                    serverDetails={serverDetails}
                    disabled={saveMutation.isPending}
                    errorByServerID={displayedErrors}
                    onManageServersHref="/ai/mcp"
                  />
                )}
              </section>

              {submitError != null && (
                <p
                  ref={submitErrorRef}
                  tabIndex={-1}
                  role="alert"
                  className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive"
                >
                  {errorMessage(submitError)}
                </p>
              )}
            </div>
          </GuidedFormLayout>
        )}
      </AutomationWorkbenchLayout>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={mcpText.discardFormTitle}
        description={mcpText.discardFormDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
