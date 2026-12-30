import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { ArrowUpRight, ChevronRight, Pencil, Plus, Puzzle, Server, Trash2, Wrench, X } from "lucide-react";
import { useCallback, useMemo, useState, useSyncExternalStore, type ReactNode } from "react";
import { toast } from "sonner";
import { SearchInput, Table, TableSkeleton, Td } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowMenu, shouldIgnoreRowClick } from "@/components/object-list";
import type { PluginIconSpec } from "@/components/plugins/plugin-icon";
import { PluginIconTile } from "@/components/plugins/plugin-ui-meta";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError } from "@/components/ui/display";
import { NativeSelect } from "@/components/ui/form";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/menu";
import { client, unwrap, type MCPServer, type MCPServerDetail, type MCPTool, type Schemas, type Tool } from "@/lib/api";
import { useCachedPrincipal } from "@/lib/auth";
import { channelLabel, channelToolsQuery, STANDARD_CHANNEL_TOOLS, useChannels, useChannelsLive } from "@/lib/channels";
import { effectiveMCPToolMode, isMCPMode, mcpServerDetailQuery, mcpServersQuery, type MCPMode } from "@/lib/mcp";
import { pluginListQuery } from "@/lib/plugins";
import { channelExtensionToolsQuery, toolKeys, toolsListQuery, type ChannelToolSummary } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { toolsChinese, toolsEnglish } from "@/locales/tools";

const useText = () => useLocale() === "zh-Hans" ? toolsChinese : toolsEnglish;

const DIRECT_META_TOOL_IDS = new Set(["search", "call", "execute", "ask_user"]);

const domainKeys: Record<string, keyof typeof toolsEnglish> = {
  doc: "domainDoc",
  table: "domainTable",
  inbox: "domainInbox",
  channel: "domainChannel",
  local_agent: "domainLocalAgent",
  message: "domainMessage",
  identity: "domainIdentity",
  directory: "domainDirectory",
  outbox: "domainOutbox",
  file: "domainFile",
  plugin: "domainPlugin",
  automation: "domainAutomation",
  run: "domainRun",
  analyze: "domainAnalyze",
  model: "domainModel",
  skill: "domainSkill",
  mcp: "domainMcp",
  httptool: "domainHttptool",
  storage: "domainStorage",
  apikey: "domainApikey",
  remote: "domainRemote",
  webhook: "domainWebhook",
  system: "domainSystem",
  chat: "domainChat",
};
const DOMAIN_ORDER = Object.keys(domainKeys);

type ToolSourceFilter = "all" | "builtin" | "channel" | "plugin" | "mcp" | "custom";

type PluginToolEntry = {
  key: string;
  id: string;
  pluginName: string;
  pluginIcon?: PluginIconSpec;
  description: string;
  readOnly: boolean;
  inputSchema: unknown;
};

type BuiltinRow = { kind: "builtin"; key: string; tool: Tool };
type CustomRow = { kind: "custom"; key: string; tool: Tool };
type ChannelRow = { kind: "channel"; key: string; tool: ChannelToolSummary; channelName: string };
type PluginRow = { kind: "plugin"; key: string; fn: PluginToolEntry };
type MCPRow = {
  kind: "mcp";
  key: string;
  server: MCPServer;
  tool: MCPTool;
  canonicalName: string;
  effectiveMode: MCPMode;
  isOverridden: boolean;
};
type UnifiedRow = BuiltinRow | CustomRow | ChannelRow | PluginRow | MCPRow;

function mcpScopeBadgeProps(mode: MCPMode, text: typeof toolsEnglish): { label: string; tone: "success" | "neutral" | "outline" } {
  if (mode === "enabled") return { label: text.mcpScopeOn, tone: "success" };
  if (mode === "disabled") return { label: text.mcpScopeOff, tone: "outline" };
  return { label: text.mcpScopeOnDemand, tone: "neutral" };
}

function isHiddenDirectTool(tool: Tool): boolean {
  return Boolean(tool.builtin && (tool.chatDirect || DIRECT_META_TOOL_IDS.has(tool.id)));
}

function ToolRowsTable({
  rows,
  text,
  showContext,
  domainLabel,
  onInspect,
  onEdit,
  onDelete,
  onOpenPluginTools,
}: {
  rows: UnifiedRow[];
  text: typeof toolsEnglish;
  showContext: boolean;
  domainLabel: (domain?: string) => string;
  onInspect: (row: UnifiedRow) => void;
  onEdit: (tool: Tool) => void;
  onDelete: (tool: Tool) => Promise<void>;
  onOpenPluginTools: (pluginName: string, toolName?: string) => void;
}) {
  const hasActions = rows.some((r) => r.kind === "custom");

  const handleRowClick = (event: React.MouseEvent<HTMLTableRowElement>, row: UnifiedRow) => {
    if (shouldIgnoreRowClick(event)) return;
    onInspect(row);
  };

  return (
    <div className="overflow-x-auto">
      <table className="w-full border-collapse text-sm">
        <tbody>
          {rows.map((row) => {
            if (row.kind === "channel") {
              const t = row.tool;
              const toolName = t.name ?? "";
              const displayTitle = t.title || toolName;
              return (
                <MenuRow key={row.key} menu={false} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                  <Td className="py-2">
                    <div data-row-title>
                      <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                        <span className={cn("font-medium", displayTitle === toolName && "font-mono")}>{displayTitle}</span>
                        {displayTitle !== toolName && <span className="font-mono text-xs text-muted-foreground">{toolName}</span>}
                      </button>
                    </div>
                    {t.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{t.description}</p>}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {showContext && (
                        <>
                          <span className="text-xs text-muted-foreground" data-interface-language-exempt>{row.channelName}</span>
                          {!t.online && <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
                        </>
                      )}
                      {t.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
                      {t.stream && <Badge tone="outline">{text.streamable}</Badge>}
                    </span>
                  </Td>
                  {hasActions && <Td className="w-10 py-2 text-right whitespace-nowrap" />}
                </MenuRow>
              );
            }

            if (row.kind === "plugin") {
              const fn = row.fn;
              return (
                <MenuRow key={row.key} menu={false} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                  <Td className="py-2">
                    <div data-row-title>
                      <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                        <span className="font-medium">{fn.id}</span>
                      </button>
                    </div>
                    {fn.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{fn.description}</p>}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {showContext && (
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation();
                            onOpenPluginTools(fn.pluginName);
                          }}
                          title={text.viewPlugin}
                          className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 font-mono text-xs text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
                          data-interface-language-exempt
                        >
                          <Puzzle className="size-3 text-muted-foreground" aria-hidden />
                          <span>{fn.pluginName}</span>
                        </button>
                      )}
                      {fn.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
                    </span>
                  </Td>
                  {hasActions && <Td className="w-10 py-2 text-right whitespace-nowrap" />}
                </MenuRow>
              );
            }

            if (row.kind === "mcp") {
              const scope = mcpScopeBadgeProps(row.effectiveMode, text);
              return (
                <MenuRow key={row.key} menu={false} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                  <Td className="py-2">
                    <div data-row-title>
                      <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                        <span className="font-mono font-medium">{row.canonicalName}</span>
                        {row.tool.title && row.tool.title !== row.tool.name && (
                          <span className="text-xs text-muted-foreground">{row.tool.title}</span>
                        )}
                      </button>
                    </div>
                    {row.tool.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{row.tool.description}</p>}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {showContext && (
                        <Link
                          to="/ai/mcp/$serverID"
                          params={{ serverID: row.server.id }}
                          onClick={(e) => e.stopPropagation()}
                          className="text-xs text-muted-foreground hover:text-foreground hover:underline"
                        >
                          {row.server.name}
                        </Link>
                      )}
                      <Badge tone={scope.tone}>{scope.label}</Badge>
                      {row.isOverridden && <Badge tone="outline">{text.mcpScopeOverride}</Badge>}
                      {row.tool.readOnlyHint && (
                        <Badge tone="outline">
                          {text.readOnly}
                        </Badge>
                      )}
                    </span>
                  </Td>
                  {hasActions && <Td className="w-10 py-2 text-right whitespace-nowrap" />}
                </MenuRow>
              );
            }

            const t = row.tool;
            const displayTitle = (t.builtin ? (shared.toolTitles[t.id] ?? t.name) : t.name) || t.id;
            return (
              <MenuRow key={row.key} menu={row.kind === "custom"} className="cursor-pointer" onClick={(e) => handleRowClick(e, row)}>
                <Td className="py-2">
                  <div data-row-title>
                    <button type="button" onClick={() => onInspect(row)} className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-left hover:underline">
                      <span className={cn("font-medium", displayTitle === t.id && "font-mono")}>{displayTitle}</span>
                      {displayTitle !== t.id && <span className="font-mono text-xs text-muted-foreground">{t.id}</span>}
                    </button>
                  </div>
                  {t.description && <p className="mt-0.5 line-clamp-1 max-w-2xl text-xs text-muted-foreground">{t.description}</p>}
                </Td>
                <Td className="py-2 text-right whitespace-nowrap">
                  <span className="inline-flex flex-wrap items-center justify-end gap-1.5">
                    {showContext && t.builtin && (
                      <span className="text-xs text-muted-foreground">{domainLabel(t.domain)}</span>
                    )}
                    {t.managementOnly && <Badge tone="warning" title={text.managementHint}>{text.managementOnly}</Badge>}
                    {t.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
                  </span>
                </Td>
                {hasActions && (
                  <Td className="w-10 py-2 text-right whitespace-nowrap">
                    {!t.builtin && (
                      <RowMenu name={t.name || t.id}>
                        <DropdownMenuItem aria-label={formatMessage(text.edit, { id: t.id })} onSelect={() => onEdit(t)}>
                          <Pencil /> {formatMessage(text.edit, { id: t.id })}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <ConfirmRowAction
                          title={formatMessage(text.deleteTitle, { name: t.name || t.id })}
                          description={text.deleteHint}
                          confirmLabel={text.deleteAction}
                          onConfirm={() => onDelete(t)}
                        >
                          <Trash2 /> {formatMessage(text.delete, { id: t.id })}
                        </ConfirmRowAction>
                      </RowMenu>
                    )}
                  </Td>
                )}
              </MenuRow>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function ToolGroupCard({
  title,
  count,
  open,
  onToggle,
  leading,
  badge,
  action,
  mono,
  exemptTitle,
  children,
}: {
  title: string;
  count: number;
  open: boolean;
  onToggle: () => void;
  leading?: ReactNode;
  badge?: ReactNode;
  action?: ReactNode;
  mono?: boolean;
  exemptTitle?: boolean;
  children: ReactNode;
}) {
  return (
    <section className="overflow-hidden rounded-card border bg-card">
      <div className="flex items-center gap-2 pr-3.5">
        <h2 className="min-w-0 flex-1">
          <button
            type="button"
            aria-expanded={open}
            onClick={onToggle}
            className="flex w-full items-center gap-2 px-3.5 py-2.5 text-left transition-colors hover:bg-hover/50"
          >
            <ChevronRight aria-hidden className={cn("size-4 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")} />
            {leading}
            <span
              className={cn("truncate text-sm font-medium text-foreground", mono && "font-mono")}
              data-interface-language-exempt={exemptTitle ? "" : undefined}
            >
              {title}
            </span>
            {badge}
          </button>
        </h2>
        {action}
        <span className="tabular text-xs text-muted-foreground">{count}</span>
      </div>
      {open && (
        <div className="border-t border-border-subtle">
          {children}
        </div>
      )}
    </section>
  );
}

export function ToolsPanel() {
  const text = useText();
  const principal = useCachedPrincipal();
  const isScopedNonAdmin = Boolean(principal && principal.kind === "apikey" && !principal.admin);
  const router = useRouter({ warn: false });
  const queryClient = useQueryClient();

  const subscribeSearch = useCallback(
    (onStoreChange: () => void) => (router ? router.subscribe("onResolved", onStoreChange) : () => {}),
    [router],
  );
  const getChannelSnapshot = useCallback(() => {
    const s = router?.state?.location?.search as { channel?: unknown } | undefined;
    return typeof s?.channel === "string" ? s.channel.trim() : "";
  }, [router]);
  const routeChannelID = useSyncExternalStore(subscribeSearch, getChannelSnapshot, () => "");

  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<ToolSourceFilter>("all");
  const [localChannelFilter, setLocalChannelFilter] = useState("");
  const [expandedOverrides, setExpandedOverrides] = useState<Record<string, boolean>>({});
  const [searchCollapsed, setSearchCollapsed] = useState<{ query: string; map: Record<string, boolean> }>({ query: "", map: {} });

  const channelFilter = router ? routeChannelID : localChannelFilter;

  useChannelsLive();

  const list = useQuery({ ...toolsListQuery(), enabled: !isScopedNonAdmin });
  const channelsQuery = useChannels();
  const channelToolsList = useQuery({ ...channelExtensionToolsQuery(""), enabled: !isScopedNonAdmin });
  const selectedChannelToolsQuery = useQuery({
    ...channelToolsQuery(channelFilter),
    enabled: Boolean(channelFilter),
  });
  const pluginsList = useQuery({ ...pluginListQuery(true), enabled: !isScopedNonAdmin });
  const mcpServersList = useQuery({ ...mcpServersQuery(), enabled: !isScopedNonAdmin, retry: false });
  const mcpServers = useMemo(() => (isScopedNonAdmin ? [] : (mcpServersList.data ?? [])), [isScopedNonAdmin, mcpServersList.data]);
  const mcpDetailQueries = useQueries({
    queries: mcpServers.map((server) => ({
      ...mcpServerDetailQuery(server.id),
      enabled: !isScopedNonAdmin,
      retry: false,
    })),
  });

  const setChannelFilter = useCallback(
    (nextChannel: string) => {
      const trimmed = nextChannel.trim();
      setLocalChannelFilter(trimmed);
      if (trimmed && filter !== "all" && filter !== "channel") {
        setFilter("all");
      }
      if (router) {
        void router.navigate({
          to: "/ai/tools",
          search: trimmed ? { channel: trimmed } : {},
          replace: true,
        });
      }
    },
    [router, filter],
  );

  const openNewTool = useCallback(() => {
    void router?.navigate({ to: "/ai/tools/new" });
  }, [router]);

  const openPluginTools = useCallback(
    (pluginName: string, toolName?: string) => {
      void router?.navigate({
        to: "/settings/plugins/installed/$name",
        params: { name: pluginName },
        search: { tab: "tools", ...(toolName ? { tool: toolName } : {}) },
      });
    },
    [router],
  );

  const openToolDetail = useCallback(
    (row: UnifiedRow) => {
      if (!router) return;
      if (row.kind === "channel") {
        const chID = row.tool.channelID ?? channelFilter;
        const toolName = row.tool.name ?? "";
        if (!chID || !toolName) return;
        void router.navigate({
          to: "/ai/tools/channel/$channelID/$toolName",
          params: { channelID: chID, toolName },
        });
        return;
      }
      if (row.kind === "builtin") {
        void router.navigate({
          to: "/ai/tools/builtin/$toolID",
          params: { toolID: row.tool.id },
        });
        return;
      }
      if (row.kind === "custom") {
        void router.navigate({
          to: "/ai/tools/custom/$toolID",
          params: { toolID: row.tool.id },
        });
        return;
      }
      if (row.kind === "plugin") {
        void router.navigate({
          to: "/ai/tools/plugin/$pluginName/$toolName",
          params: { pluginName: row.fn.pluginName, toolName: row.fn.id },
        });
        return;
      }
      void router.navigate({
        to: "/ai/tools/mcp/$serverID/$toolName",
        params: { serverID: row.server.id, toolName: row.tool.name },
      });
    },
    [router, channelFilter],
  );

  const openEdit = useCallback(
    (tool: Tool) => {
      void router?.navigate({
        to: "/ai/tools/custom/$toolID/edit",
        params: { toolID: tool.id },
      });
    },
    [router],
  );

  const remove = async (tool: Tool) => {
    await unwrap(client.DELETE("/api/v1/tools/{id}", { params: { path: { id: tool.id } } }));
    toast.success(text.deleted);
    void queryClient.invalidateQueries({ queryKey: toolKeys.all() });
  };

  const channels = useMemo(
    () => (channelsQuery.data ?? []).filter((c) => Boolean(c?.id && typeof c.type === "string")),
    [channelsQuery.data],
  );
  const channelByID = useMemo(() => {
    const map = new Map<string, (typeof channels)[number]>();
    for (const c of channels) map.set(c.id, c);
    return map;
  }, [channels]);
  const channelNameByID = useMemo(() => {
    const map = new Map<string, string>();
    for (const c of channels) {
      map.set(c.id, channelLabel(c) || c.id);
    }
    return map;
  }, [channels]);

  const channelOptions = useMemo(() => {
    const map = new Map<string, string>();
    for (const c of channels) {
      map.set(c.id, channelLabel(c) || c.id);
    }
    for (const t of channelToolsList.data ?? []) {
      const id = t.channelID?.trim();
      if (id && !map.has(id)) map.set(id, id);
    }
    if (channelFilter && !map.has(channelFilter)) {
      map.set(channelFilter, channelFilter);
    }
    return [...map.entries()].map(([id, label]) => ({ id, label }));
  }, [channels, channelToolsList.data, channelFilter]);

  const activeChannel = channelFilter ? channelByID.get(channelFilter) : undefined;
  const activeChannelName = channelFilter
    ? (channelNameByID.get(channelFilter) ?? channelFilter)
    : "";
  const activeChannelOnline = Boolean(
    activeChannel
      ? activeChannel.online && selectedChannelToolsQuery.data?.online !== false
      : selectedChannelToolsQuery.data?.online !== false,
  );

  const selectedChannelAllRows = useMemo<ChannelRow[]>(() => {
    if (!channelFilter) return [];
    const specs = selectedChannelToolsQuery.data?.items ?? [];
    return specs.map((spec) => {
      const toolName = spec.name ?? "";
      return {
        kind: "channel",
        key: `channel:${channelFilter}:${toolName}`,
        tool: {
          channelID: channelFilter,
          name: toolName,
          title: spec.title,
          description: spec.description,
          readOnly: spec.readOnly,
          stream: spec.stream,
          online: activeChannelOnline,
        },
        channelName: activeChannelName,
      };
    });
  }, [channelFilter, selectedChannelToolsQuery.data?.items, activeChannelOnline, activeChannelName]);

  const visibleCatalogTools = useMemo(
    () => (list.data ?? []).filter((tool) => !isHiddenDirectTool(tool)),
    [list.data],
  );
  const builtinRows = useMemo<BuiltinRow[]>(
    () => visibleCatalogTools.filter((t) => t.builtin).map((tool) => ({ kind: "builtin", key: `builtin:${tool.id}`, tool })),
    [visibleCatalogTools],
  );
  const customRows = useMemo<CustomRow[]>(
    () => visibleCatalogTools.filter((t) => !t.builtin).map((tool) => ({ kind: "custom", key: `custom:${tool.id}`, tool })),
    [visibleCatalogTools],
  );
  const channelRows = useMemo<ChannelRow[]>(
    () =>
      channelFilter
        ? selectedChannelAllRows
        : (channelToolsList.data ?? []).map((tool) => {
            const chID = tool.channelID ?? "";
            const toolName = tool.name ?? "";
            const liveChannel = channelByID.get(chID);
            const liveTool = liveChannel ? { ...tool, online: Boolean(liveChannel.online) } : tool;
            return {
              kind: "channel",
              key: `channel:${chID}:${toolName}`,
              tool: liveTool,
              channelName: channelNameByID.get(chID) ?? chID,
            };
          }),
    [channelFilter, selectedChannelAllRows, channelToolsList.data, channelByID, channelNameByID],
  );
  const pluginRows = useMemo<PluginRow[]>(() => {
    const out: PluginRow[] = [];
    const pkgs: Schemas["http.PluginResp"][] = pluginsList.data ?? [];
    for (const pkg of pkgs) {
      if (!pkg.enabled) continue;
      for (const fn of pkg.tools ?? []) {
        if (fn.agentVisible === false) continue;
        out.push({
          kind: "plugin",
          key: `plugin:${pkg.name}:${fn.name}`,
          fn: {
            key: `plugin:${pkg.name}:${fn.name}`,
            id: fn.name,
            pluginName: pkg.name,
            pluginIcon: pkg.icon as PluginIconSpec | undefined,
            description: fn.description,
            readOnly: Boolean(fn.readOnly),
            inputSchema: fn.inputSchema,
          },
        });
      }
    }
    return out;
  }, [pluginsList.data]);

  const mcpRows = useMemo<MCPRow[]>(() => {
    const out: MCPRow[] = [];
    for (let i = 0; i < mcpServers.length; i += 1) {
      const server = mcpServers[i];
      const detail = mcpDetailQueries[i]?.data as MCPServerDetail | undefined;
      if (!detail?.tools?.length) continue;
      for (const tool of detail.tools) {
        const rawOverride = detail.toolModes?.[tool.name] ?? tool.overrideMode;
        const overrideMode = isMCPMode(rawOverride) ? rawOverride : undefined;
        const effectiveMode = effectiveMCPToolMode(detail.mode, overrideMode);
        out.push({
          kind: "mcp",
          key: `mcp:${server.id}:${tool.name}`,
          server,
          tool,
          canonicalName: `mcp.${server.slug}.${tool.name}`,
          effectiveMode,
          isOverridden: overrideMode !== undefined,
        });
      }
    }
    return out;
  }, [mcpServers, mcpDetailQueries]);

  const domainLabel = (domain?: string) => (domain && domainKeys[domain] ? text[domainKeys[domain]] : text.builtin);

  const normalized = query.trim().toLowerCase();
  const isSearching = normalized.length > 0;

  const matchedBuiltin = useMemo(() => {
    if (channelFilter) return [];
    if (!normalized) return builtinRows;
    return builtinRows.filter((row) => {
      const title = shared.toolTitles[row.tool.id] ?? row.tool.name;
      const domain = row.tool.domain && domainKeys[row.tool.domain] ? text[domainKeys[row.tool.domain]] : (row.tool.domain ?? "");
      return [title, row.tool.id, row.tool.description ?? "", domain, row.tool.domain ?? ""].some((v) => v.toLowerCase().includes(normalized));
    });
  }, [channelFilter, builtinRows, normalized, text]);

  const matchedCustom = useMemo(() => {
    if (channelFilter) return [];
    if (!normalized) return customRows;
    return customRows.filter((row) =>
      [row.tool.name, row.tool.id, row.tool.description ?? "", row.tool.template ?? "", text.customHttp].some((v) => v.toLowerCase().includes(normalized)),
    );
  }, [channelFilter, customRows, normalized, text]);

  const matchedChannel = useMemo(() => {
    if (!normalized) return channelRows;
    return channelRows.filter((row) =>
      [row.tool.title ?? "", row.tool.name ?? "", row.tool.description ?? "", row.channelName, row.tool.channelID ?? ""].some((v) => v.toLowerCase().includes(normalized)),
    );
  }, [channelRows, normalized]);

  const matchedPlugin = useMemo(() => {
    if (channelFilter) return [];
    if (!normalized) return pluginRows;
    return pluginRows.filter((row) =>
      [row.fn.id, row.fn.pluginName, row.fn.description].some((v) => v.toLowerCase().includes(normalized)),
    );
  }, [channelFilter, pluginRows, normalized]);

  const matchedMCP = useMemo(() => {
    if (channelFilter) return [];
    if (!normalized) return mcpRows;
    return mcpRows.filter((row) =>
      [row.canonicalName, row.tool.name, row.tool.title ?? "", row.tool.description ?? "", row.server.name, row.server.slug].some((v) =>
        v.toLowerCase().includes(normalized),
      ),
    );
  }, [channelFilter, mcpRows, normalized]);

  const totalChannelGroupCount = useMemo(() => new Set(channelRows.map((r) => r.tool.channelID ?? "")).size, [channelRows]);
  const totalPluginGroupCount = useMemo(() => new Set(pluginRows.map((r) => r.fn.pluginName)).size, [pluginRows]);
  const totalMCPGroupCount = useMemo(() => new Set(mcpRows.map((r) => r.server.id)).size, [mcpRows]);

  const builtinDomainGroups = useMemo(() => {
    const buckets = new Map<string, BuiltinRow[]>();
    for (const row of matchedBuiltin) {
      const key = row.tool.domain && domainKeys[row.tool.domain] ? row.tool.domain : "__other__";
      const arr = buckets.get(key);
      if (arr) arr.push(row);
      else buckets.set(key, [row]);
    }
    const groups: { key: string; label: string; rows: BuiltinRow[] }[] = [];
    for (const domain of DOMAIN_ORDER) {
      const rows = buckets.get(domain);
      if (rows?.length) groups.push({ key: domain, label: text[domainKeys[domain]], rows });
    }
    const other = buckets.get("__other__");
    if (other?.length) groups.push({ key: "__other__", label: text.builtin, rows: other });
    return groups;
  }, [matchedBuiltin, text]);

  const channelGroups = useMemo(() => {
    const map = new Map<string, { channelID: string; channelName: string; online: boolean; rows: ChannelRow[] }>();
    for (const row of matchedChannel) {
      const chID = row.tool.channelID ?? "";
      const existing = map.get(chID);
      if (existing) {
        existing.rows.push(row);
        if (row.tool.online) existing.online = true;
      } else {
        map.set(chID, {
          channelID: chID,
          channelName: row.channelName || text.channel,
          online: Boolean(row.tool.online),
          rows: [row],
        });
      }
    }
    return [...map.values()];
  }, [matchedChannel, text.channel]);

  const pluginGroups = useMemo(() => {
    const map = new Map<string, { pluginName: string; icon?: PluginIconSpec; rows: PluginRow[] }>();
    for (const row of matchedPlugin) {
      const existing = map.get(row.fn.pluginName);
      if (existing) existing.rows.push(row);
      else map.set(row.fn.pluginName, { pluginName: row.fn.pluginName, icon: row.fn.pluginIcon, rows: [row] });
    }
    return [...map.values()];
  }, [matchedPlugin]);

  const mcpGroups = useMemo(() => {
    const map = new Map<string, { server: MCPServer; rows: MCPRow[] }>();
    for (const row of matchedMCP) {
      const existing = map.get(row.server.id);
      if (existing) existing.rows.push(row);
      else map.set(row.server.id, { server: row.server, rows: [row] });
    }
    return [...map.values()];
  }, [matchedMCP]);

  const isGroupOpen = (groupKey: string, defaultOpen: boolean) => {
    if (isSearching) {
      return !(searchCollapsed.query === normalized && searchCollapsed.map[groupKey]);
    }
    return expandedOverrides[groupKey] ?? defaultOpen;
  };

  const toggleGroup = (groupKey: string, defaultOpen: boolean) => {
    if (isSearching) {
      setSearchCollapsed((prev) => {
        const base = prev.query === normalized ? prev.map : {};
        return { query: normalized, map: { ...base, [groupKey]: !base[groupKey] } };
      });
      return;
    }
    setExpandedOverrides((prev) => ({ ...prev, [groupKey]: !(prev[groupKey] ?? defaultOpen) }));
  };

  const filters: { key: ToolSourceFilter; label: string; count: number }[] = [
    { key: "all", label: text.all, count: matchedBuiltin.length + matchedChannel.length + matchedPlugin.length + matchedMCP.length + matchedCustom.length },
    { key: "builtin", label: text.builtin, count: matchedBuiltin.length },
    { key: "channel", label: text.channel, count: matchedChannel.length },
    { key: "plugin", label: text.plugin, count: matchedPlugin.length },
    { key: "mcp", label: text.mcp, count: matchedMCP.length },
    { key: "custom", label: text.customHttp, count: matchedCustom.length },
  ];

  const activeError = channelFilter
    ? selectedChannelToolsQuery.error
    : filter === "channel"
      ? channelToolsList.error
      : filter === "plugin"
        ? pluginsList.error
        : filter === "mcp"
          ? mcpServersList.error
          : list.error;
  const activePending = channelFilter
    ? selectedChannelToolsQuery.isPending
    : filter === "channel"
      ? channelToolsList.isPending
      : filter === "plugin"
        ? pluginsList.isPending
        : filter === "mcp"
          ? (mcpServersList.isPending || mcpDetailQueries.some((q) => q.isPending))
          : list.isPending;
  const retryActive = () => {
    if (channelFilter) void selectedChannelToolsQuery.refetch();
    else if (filter === "channel") void channelToolsList.refetch();
    else if (filter === "plugin") void pluginsList.refetch();
    else if (filter === "mcp") void mcpServersList.refetch();
    else void list.refetch();
  };

  const renderChannelScopedBody = () => {
    const standardRows = matchedChannel.filter((r) => STANDARD_CHANNEL_TOOLS.has(r.tool.name ?? ""));
    const extensionRows = matchedChannel.filter((r) => !STANDARD_CHANNEL_TOOLS.has(r.tool.name ?? ""));
    const totalCount = selectedChannelAllRows.length;

    if (totalCount === 0) {
      if (!activeChannelOnline) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState
              icon={<Wrench />}
              title={channelsText.channelOffline}
              description={channelsText.toolsShowWhileTheAccountIsOnline}
            />
          </div>
        );
      }
      return (
        <div className="rounded-card border bg-card">
          <EmptyState
            icon={<Wrench />}
            title={selectedChannelToolsQuery.data?.toolsError ? channelsText.invalidToolDeclaration : channelsText.thisAccountHasNoAvailableTools}
            description={selectedChannelToolsQuery.data?.toolsError}
          />
        </div>
      );
    }

    if (matchedChannel.length === 0) {
      return (
        <div className="rounded-card border bg-card">
          <EmptyState icon={<Wrench />} title={text.empty} />
        </div>
      );
    }

    return (
      <div className="grid gap-3">
        {!activeChannelOnline && (
          <div role="status" className="flex flex-wrap items-center gap-2 rounded-card border border-border-subtle bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
            <Badge tone="neutral">{channelsText.channelOffline}</Badge>
            <span>{channelsText.offlineSnapshotHint}</span>
          </div>
        )}
        {standardRows.length > 0 && (
          <section className="overflow-hidden rounded-card border bg-card">
            <div className="flex items-center justify-between gap-2 border-b border-border-subtle bg-muted/30 px-3.5 py-2">
              <h2 className="text-xs font-semibold text-foreground">{text.standardTools}</h2>
              <span className="tabular text-xs text-muted-foreground">{standardRows.length}</span>
            </div>
            <ToolRowsTable
              rows={standardRows}
              text={text}
              showContext={false}
              domainLabel={domainLabel}
              onInspect={openToolDetail}
              onEdit={openEdit}
              onDelete={remove}
              onOpenPluginTools={openPluginTools}
            />
          </section>
        )}
        {extensionRows.length > 0 && (
          <section className="overflow-hidden rounded-card border bg-card">
            <div className="flex items-center justify-between gap-2 border-b border-border-subtle bg-muted/30 px-3.5 py-2">
              <h2 className="text-xs font-semibold text-foreground">{text.channelExtensionTools}</h2>
              <span className="tabular text-xs text-muted-foreground">{extensionRows.length}</span>
            </div>
            <ToolRowsTable
              rows={extensionRows}
              text={text}
              showContext={false}
              domainLabel={domainLabel}
              onInspect={openToolDetail}
              onEdit={openEdit}
              onDelete={remove}
              onOpenPluginTools={openPluginTools}
            />
          </section>
        )}
      </div>
    );
  };

  const renderBody = () => {
    if (channelFilter) {
      return renderChannelScopedBody();
    }

    if (filter === "all") {
      const sourceGroups: { key: string; title: string; rows: UnifiedRow[]; defaultOpen: boolean }[] = [
        { key: "all:custom", title: text.customHttp, rows: matchedCustom, defaultOpen: true },
        { key: "all:mcp", title: text.mcp, rows: matchedMCP, defaultOpen: true },
        { key: "all:channel", title: text.channel, rows: matchedChannel, defaultOpen: true },
        { key: "all:plugin", title: text.plugin, rows: matchedPlugin, defaultOpen: true },
        { key: "all:builtin", title: text.builtin, rows: matchedBuiltin, defaultOpen: false },
      ].filter((g) => g.rows.length > 0);

      if (sourceGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }

      return (
        <div className="grid gap-3">
          {sourceGroups.map((group) => (
            <ToolGroupCard
              key={group.key}
              title={group.title}
              count={group.rows.length}
              open={isGroupOpen(group.key, group.defaultOpen)}
              onToggle={() => toggleGroup(group.key, group.defaultOpen)}
            >
              <ToolRowsTable
                rows={group.rows}
                text={text}
                showContext
                domainLabel={domainLabel}
                onInspect={openToolDetail}
                onEdit={openEdit}
                onDelete={remove}
                onOpenPluginTools={openPluginTools}
              />
            </ToolGroupCard>
          ))}
        </div>
      );
    }

    if (filter === "builtin") {
      if (builtinDomainGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      return (
        <div className="grid gap-3">
          {builtinDomainGroups.map((group) => (
            <section key={group.key} className="overflow-hidden rounded-card border bg-card">
              <div className="flex items-center justify-between gap-2 border-b border-border-subtle bg-muted/30 px-3.5 py-2">
                <h2 className="text-xs font-semibold text-foreground">{group.label}</h2>
                <span className="tabular text-xs text-muted-foreground">{group.rows.length}</span>
              </div>
              <ToolRowsTable
                rows={group.rows}
                text={text}
                showContext={false}
                domainLabel={domainLabel}
                onInspect={openToolDetail}
                onEdit={openEdit}
                onDelete={remove}
                onOpenPluginTools={openPluginTools}
              />
            </section>
          ))}
        </div>
      );
    }

    if (filter === "channel") {
      if (channelGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      const defaultOpen = totalChannelGroupCount <= 3;
      return (
        <div className="grid gap-3">
          {channelGroups.map((group) => {
            const key = `channel:${group.channelID}`;
            return (
              <ToolGroupCard
                key={key}
                title={group.channelName}
                count={group.rows.length}
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                exemptTitle
                badge={group.online ? undefined : <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
              >
                <ToolRowsTable
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={openToolDetail}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolGroupCard>
            );
          })}
        </div>
      );
    }

    if (filter === "plugin") {
      if (pluginGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      const defaultOpen = totalPluginGroupCount <= 3;
      return (
        <div className="grid gap-3">
          {pluginGroups.map((group) => {
            const key = `plugin:${group.pluginName}`;
            return (
              <ToolGroupCard
                key={key}
                title={group.pluginName}
                count={group.rows.length}
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                leading={<PluginIconTile name={group.pluginName} icon={group.icon} size="sm" className="size-5 rounded-[5px] [&>svg]:size-3" />}
                action={
                  <button
                    type="button"
                    onClick={() => openPluginTools(group.pluginName)}
                    className="shrink-0 text-xs text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    {text.viewPlugin}
                  </button>
                }
                mono
                exemptTitle
              >
                <ToolRowsTable
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={openToolDetail}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolGroupCard>
            );
          })}
        </div>
      );
    }

    if (filter === "mcp") {
      if (mcpGroups.length === 0) {
        return (
          <div className="rounded-card border bg-card">
            <EmptyState
              icon={<Server />}
              title={text.empty}
              action={
                <Button variant="outline" size="sm" asChild>
                  <Link to="/ai/mcp">{text.manageServer}</Link>
                </Button>
              }
            />
          </div>
        );
      }
      const defaultOpen = totalMCPGroupCount <= 5;
      return (
        <div className="grid gap-3">
          {mcpGroups.map((group) => {
            const key = `mcp:${group.server.id}`;
            const serverScope = mcpScopeBadgeProps(
              isMCPMode(group.server.mode) ? group.server.mode : "on_demand",
              text,
            );
            return (
              <ToolGroupCard
                key={key}
                title={group.server.name}
                count={group.rows.length}
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                leading={<Server className="size-4 shrink-0 text-muted-foreground" aria-hidden />}
                badge={<Badge tone={serverScope.tone}>{serverScope.label}</Badge>}
                action={
                  <Link
                    to="/ai/mcp/$serverID"
                    params={{ serverID: group.server.id }}
                    className="shrink-0 text-xs text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    {text.manageServer}
                  </Link>
                }
                exemptTitle
              >
                <ToolRowsTable
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={openToolDetail}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolGroupCard>
            );
          })}
        </div>
      );
    }

    if (matchedCustom.length === 0) {
      return (
        <div className="rounded-card border bg-card">
          <EmptyState
            icon={<Wrench />}
            title={text.empty}
            action={
              !isSearching ? (
                <Button size="sm" onClick={openNewTool}>
                  <Plus /> {text.create}
                </Button>
              ) : undefined
            }
          />
        </div>
      );
    }

    return (
      <div className="overflow-hidden rounded-card border bg-card">
        <ToolRowsTable
          rows={matchedCustom}
          text={text}
          showContext={false}
          domainLabel={domainLabel}
          onInspect={openToolDetail}
          onEdit={openEdit}
          onDelete={remove}
          onOpenPluginTools={openPluginTools}
        />
      </div>
    );
  };

  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput value={query} onChange={setQuery} placeholder={text.searchPlaceholder} className="min-w-44 flex-1 max-w-xs" delay={120} />
        <NativeSelect
          aria-label={text.channelFilter}
          value={channelFilter}
          onChange={(e) => setChannelFilter(e.target.value)}
          className="w-auto min-w-36 max-w-64"
        >
          {!isScopedNonAdmin && <option value="">{text.allChannels}</option>}
          {channelOptions.map((opt) => (
            <option key={opt.id} value={opt.id}>
              {opt.label}
            </option>
          ))}
        </NativeSelect>
        {!isScopedNonAdmin && (
          <Button size="sm" className="ml-auto" onClick={openNewTool}>
            <Plus /> {text.create}
          </Button>
        )}
      </div>

      {!isScopedNonAdmin && (
        <div role="group" aria-label={text.sourceFilter} className="flex flex-wrap items-center gap-1">
          {filters.map((item) => (
            <button
              key={item.key}
              type="button"
              aria-pressed={filter === item.key}
              onClick={() => {
                setFilter(item.key);
                if (channelFilter && item.key !== "all" && item.key !== "channel") {
                  setChannelFilter("");
                }
              }}
              className={cn(
                "inline-flex h-7 items-center gap-1 rounded-control border px-2.5 text-xs whitespace-nowrap transition-colors",
                filter === item.key ? "border-foreground/20 bg-hover font-medium text-foreground" : "border-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span>{item.label}</span>
              <span className="tabular text-faint">{item.count}</span>
            </button>
          ))}
        </div>
      )}

      {channelFilter && (
        <div className="flex flex-wrap items-center gap-2 rounded-card border border-border-subtle bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          <Badge tone="outline" data-interface-language-exempt>{activeChannelName}</Badge>
          <span>{formatMessage(text.channelFilterSummary, { channel: activeChannelName })}</span>
          <div className="ml-auto flex items-center gap-1.5">
            <Button variant="ghost" size="sm" className="h-6 gap-1 px-2 text-xs" asChild>
              <Link to="/channels/$channelID" params={{ channelID: channelFilter }}>
                <ArrowUpRight className="size-3.5" aria-hidden />
                {text.viewChannel}
              </Link>
            </Button>
            {!isScopedNonAdmin && (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-6 gap-1 px-2 text-xs"
                aria-label={text.clearChannelFilter}
                onClick={() => setChannelFilter("")}
              >
                <X className="size-3.5" aria-hidden />
                {text.clearChannelFilter}
              </Button>
            )}
          </div>
        </div>
      )}

      {activeError ? (
        <LoadError resource="tools" error={activeError} onRetry={retryActive} />
      ) : activePending ? (
        <Table><tbody><TableSkeleton cols={3} /></tbody></Table>
      ) : (
        renderBody()
      )}
    </div>
  );
}
