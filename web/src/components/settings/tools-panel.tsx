import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { ArrowUpRight, ChevronRight, MoreHorizontal, Pencil, Plus, Puzzle, Search, Server, Trash2, Wrench, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore, type ReactNode } from "react";
import { toast } from "sonner";
import { shouldIgnoreRowClick } from "@/components/object-list";
import type { PluginIconSpec } from "@/components/plugins/plugin-icon";
import { PluginIconTile } from "@/components/plugins/plugin-ui-meta";
import {
  ChannelFilterChipStrip,
  ChannelFilterSelect,
  type ChannelFilterOption,
} from "@/components/settings/channel-filter-select";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import { Input } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/menu";
import { client, unwrap, type MCPServer, type MCPServerDetail, type MCPTool, type Schemas, type Tool } from "@/lib/api";
import { useCachedPrincipal } from "@/lib/auth";
import { channelLabel, channelToolsQuery, STANDARD_CHANNEL_TOOLS, useChannels, useChannelsLive } from "@/lib/channels";
import { effectiveMCPToolMode, isMCPMode, mcpServerDetailQuery, mcpServersQuery, type MCPMode } from "@/lib/mcp";
import { pluginListQuery } from "@/lib/plugins";
import { channelExtensionToolsQuery, toolKeys, toolsListQuery, type ChannelToolSummary } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { operationsControlsText } from "@/locales/operations-controls";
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

function resolveChannelToolTitle(toolName: string, apiTitle: string | undefined, text: typeof toolsEnglish): string {
  const trimmed = apiTitle?.trim();
  if (trimmed && trimmed !== toolName) return trimmed;
  return text.standardToolTitles[toolName] ?? toolName;
}

function mcpScopeBadgeProps(mode: MCPMode, text: typeof toolsEnglish): { label: string; tone: "success" | "neutral" | "outline" } {
  if (mode === "enabled") return { label: text.mcpScopeOn, tone: "success" };
  if (mode === "disabled") return { label: text.mcpScopeOff, tone: "outline" };
  return { label: text.mcpScopeOnDemand, tone: "neutral" };
}

function isHiddenDirectTool(tool: Tool): boolean {
  return Boolean(tool.builtin && (tool.chatDirect || DIRECT_META_TOOL_IDS.has(tool.id)));
}

function ToolsSearchBox({
  value,
  onChange,
  placeholder,
  delay = 120,
}: {
  value: string;
  onChange: (value: string) => void;
  placeholder: string;
  delay?: number;
}) {
  const [draft, setDraft] = useState(value);
  useEffect(() => setDraft(value), [value]);
  useEffect(() => {
    if (draft === value) return;
    const timer = window.setTimeout(() => onChange(draft), delay);
    return () => window.clearTimeout(timer);
  }, [draft, value, onChange, delay]);

  return (
    <div className="relative min-w-44 max-w-[280px] flex-1">
      <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden />
      <Input
        type="search"
        aria-label={placeholder}
        placeholder={placeholder}
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        autoComplete="off"
        className="pr-8 pl-8 text-[13px]"
      />
      {draft && (
        <button
          type="button"
          aria-label={shared.clearSearch}
          onClick={() => {
            setDraft("");
            onChange("");
          }}
          className="absolute top-1/2 right-2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground"
        >
          <X className="size-3.5" aria-hidden />
        </button>
      )}
    </div>
  );
}

function CustomToolRow({
  row,
  text,
  showContext,
  onInspect,
  onEdit,
  onDelete,
}: {
  row: CustomRow;
  text: typeof toolsEnglish;
  showContext: boolean;
  onInspect: (row: UnifiedRow) => void;
  onEdit: (tool: Tool) => void;
  onDelete: (tool: Tool) => Promise<void>;
}) {
  const [menuOpen, setMenuOpen] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const t = row.tool;
  const displayTitle = t.name || t.id;
  const showMonoSub = displayTitle !== t.id;
  const actionsLabel = formatMessage(operationsControlsText.actionsFor, { name: displayTitle });

  return (
    <>
      <DropdownMenu open={menuOpen} onOpenChange={setMenuOpen}>
        <div
          data-tool-row={row.key}
          tabIndex={0}
          onClick={(e) => {
            if (shouldIgnoreRowClick(e)) return;
            onInspect(row);
          }}
          onContextMenu={(e) => {
            e.preventDefault();
            setMenuOpen(true);
          }}
          onKeyDown={(e) => {
            if (e.shiftKey && e.key === "F10") {
              e.preventDefault();
              setMenuOpen(true);
            } else if (e.key === "Enter" && e.target === e.currentTarget) {
              onInspect(row);
            }
          }}
          className="group flex min-h-[56px] cursor-pointer items-center justify-between gap-4 px-3.5 py-2 transition-colors hover:bg-hover/60 focus-within:bg-hover/60"
        >
          <div data-row-title className="grid min-w-0 flex-1 gap-0.5 text-left">
            <button
              type="button"
              onClick={() => onInspect(row)}
              title={displayTitle}
              className={cn(
                "block max-w-full truncate text-left text-[13px] font-medium text-foreground hover:underline",
                !showMonoSub && "font-mono",
              )}
            >
              {displayTitle}
            </button>
            {showMonoSub && (
              <span title={t.id} className="block truncate font-mono text-xs text-muted-foreground">
                {t.id}
              </span>
            )}
          </div>
          <div className="flex shrink-0 items-center gap-2.5">
            {showContext && <span className="text-xs text-muted-foreground">{text.customHttp}</span>}
            {t.readOnly ? (
              <Badge tone="neutral">{text.readOnly}</Badge>
            ) : (
              <Badge tone="outline">{text.writable}</Badge>
            )}
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label={actionsLabel}
                title={actionsLabel}
                className="relative [@media(hover:hover)_and_(min-width:900px)]:opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 data-[state=open]:opacity-100"
              >
                <MoreHorizontal />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem aria-label={formatMessage(text.edit, { id: t.id })} onSelect={() => onEdit(t)}>
                <Pencil /> {formatMessage(text.edit, { id: t.id })}
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                destructive
                aria-label={formatMessage(text.delete, { id: t.id })}
                onSelect={() => setConfirmDelete(true)}
              >
                <Trash2 /> {formatMessage(text.delete, { id: t.id })}
              </DropdownMenuItem>
            </DropdownMenuContent>
          </div>
        </div>
      </DropdownMenu>
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={formatMessage(text.deleteTitle, { name: displayTitle })}
        description={text.deleteHint}
        confirmLabel={text.deleteAction}
        destructive
        onConfirm={() => onDelete(t)}
      />
    </>
  );
}

function ToolRowsList({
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
  return (
    <div className="divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card">
      {rows.map((row) => {
        if (row.kind === "custom") {
          return (
            <CustomToolRow
              key={row.key}
              row={row}
              text={text}
              showContext={showContext}
              onInspect={onInspect}
              onEdit={onEdit}
              onDelete={onDelete}
            />
          );
        }

        if (row.kind === "channel") {
          const t = row.tool;
          const toolName = t.name ?? "";
          const displayTitle = resolveChannelToolTitle(toolName, t.title, text);
          const showMonoSub = displayTitle !== toolName;
          return (
            <div
              key={row.key}
              data-tool-row={row.key}
              tabIndex={0}
              onClick={(e) => {
                if (shouldIgnoreRowClick(e)) return;
                onInspect(row);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter" && e.target === e.currentTarget) onInspect(row);
              }}
              className="flex min-h-[56px] cursor-pointer items-center justify-between gap-4 px-3.5 py-2 transition-colors hover:bg-hover/60 focus-within:bg-hover/60"
            >
              <div data-row-title className="grid min-w-0 flex-1 gap-0.5 text-left">
                <button
                  type="button"
                  onClick={() => onInspect(row)}
                  title={displayTitle}
                  className={cn(
                    "block max-w-full truncate text-left text-[13px] font-medium text-foreground hover:underline",
                    !showMonoSub && "font-mono",
                  )}
                >
                  {displayTitle}
                </button>
                {showMonoSub && (
                  <span title={toolName} className="block truncate font-mono text-xs text-muted-foreground">
                    {toolName}
                  </span>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-2.5">
                {showContext && (
                  <>
                    <span className="max-w-52 truncate text-xs text-muted-foreground" data-interface-language-exempt>
                      {row.channelName}
                    </span>
                    {!t.online && <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
                  </>
                )}
                {t.readOnly ? (
                  <Badge tone="neutral">{text.readOnly}</Badge>
                ) : (
                  <Badge tone="outline">{text.writable}</Badge>
                )}
                {t.stream && <Badge tone="outline">{text.streamable}</Badge>}
              </div>
            </div>
          );
        }

        if (row.kind === "plugin") {
          const fn = row.fn;
          const canonical = fn.id.startsWith(`${fn.pluginName}.`) ? fn.id : `${fn.pluginName}.${fn.id}`;
          const showMonoSub = canonical !== fn.id;
          return (
            <div
              key={row.key}
              data-tool-row={row.key}
              tabIndex={0}
              onClick={(e) => {
                if (shouldIgnoreRowClick(e)) return;
                onInspect(row);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter" && e.target === e.currentTarget) onInspect(row);
              }}
              className="flex min-h-[56px] cursor-pointer items-center justify-between gap-4 px-3.5 py-2 transition-colors hover:bg-hover/60 focus-within:bg-hover/60"
            >
              <div data-row-title className="grid min-w-0 flex-1 gap-0.5 text-left">
                <button
                  type="button"
                  onClick={() => onInspect(row)}
                  title={fn.id}
                  className="block max-w-full truncate text-left text-[13px] font-medium text-foreground hover:underline"
                >
                  {fn.id}
                </button>
                {showMonoSub && (
                  <span title={canonical} className="block truncate font-mono text-xs text-muted-foreground">
                    {canonical}
                  </span>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-2.5">
                {showContext && (
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      onOpenPluginTools(fn.pluginName);
                    }}
                    title={text.viewPlugin}
                    className="inline-flex items-center gap-1 rounded-control px-1.5 py-0.5 text-xs text-muted-foreground transition-colors outline-none hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
                    data-interface-language-exempt
                  >
                    <Puzzle className="size-3 shrink-0" aria-hidden />
                    <span>{formatMessage(text.sourcePluginLabel, { origin: fn.pluginName })}</span>
                  </button>
                )}
                {fn.readOnly ? (
                  <Badge tone="neutral">{text.readOnly}</Badge>
                ) : (
                  <Badge tone="outline">{text.writable}</Badge>
                )}
              </div>
            </div>
          );
        }

        if (row.kind === "mcp") {
          const scope = mcpScopeBadgeProps(row.effectiveMode, text);
          const displayTitle = row.tool.title?.trim() || row.tool.name;
          const showMonoSub = displayTitle !== row.canonicalName;
          return (
            <div
              key={row.key}
              data-tool-row={row.key}
              tabIndex={0}
              onClick={(e) => {
                if (shouldIgnoreRowClick(e)) return;
                onInspect(row);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter" && e.target === e.currentTarget) onInspect(row);
              }}
              className="flex min-h-[56px] cursor-pointer items-center justify-between gap-4 px-3.5 py-2 transition-colors hover:bg-hover/60 focus-within:bg-hover/60"
            >
              <div data-row-title className="grid min-w-0 flex-1 gap-0.5 text-left">
                <button
                  type="button"
                  onClick={() => onInspect(row)}
                  title={displayTitle}
                  className="block max-w-full truncate text-left text-[13px] font-medium text-foreground hover:underline"
                >
                  {displayTitle}
                </button>
                {showMonoSub && (
                  <span title={row.canonicalName} className="block truncate font-mono text-xs text-muted-foreground">
                    {row.canonicalName}
                  </span>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-2.5">
                {showContext && (
                  <Link
                    to="/ai/mcp/$serverID"
                    params={{ serverID: row.server.id }}
                    onClick={(e) => e.stopPropagation()}
                    className="text-xs text-muted-foreground hover:text-foreground hover:underline"
                  >
                    {formatMessage(text.sourceMcpLabel, { origin: row.server.name })}
                  </Link>
                )}
                <Badge tone={scope.tone}>{scope.label}</Badge>
                {row.isOverridden && <Badge tone="outline">{text.mcpScopeOverride}</Badge>}
                {row.tool.readOnlyHint && <Badge tone="neutral">{text.readOnly}</Badge>}
              </div>
            </div>
          );
        }

        const t = row.tool;
        const displayTitle = (shared.toolTitles[t.id] ?? t.name) || t.id;
        const showMonoSub = displayTitle !== t.id;
        return (
          <div
            key={row.key}
            data-tool-row={row.key}
            tabIndex={0}
            onClick={(e) => {
              if (shouldIgnoreRowClick(e)) return;
              onInspect(row);
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter" && e.target === e.currentTarget) onInspect(row);
            }}
            className="flex min-h-[56px] cursor-pointer items-center justify-between gap-4 px-3.5 py-2 transition-colors hover:bg-hover/60 focus-within:bg-hover/60"
          >
            <div data-row-title className="grid min-w-0 flex-1 gap-0.5 text-left">
              <button
                type="button"
                onClick={() => onInspect(row)}
                title={displayTitle}
                className={cn(
                  "block max-w-full truncate text-left text-[13px] font-medium text-foreground hover:underline",
                  !showMonoSub && "font-mono",
                )}
              >
                {displayTitle}
              </button>
              {showMonoSub && (
                <span title={t.id} className="block truncate font-mono text-xs text-muted-foreground">
                  {t.id}
                </span>
              )}
            </div>
            <div className="flex shrink-0 items-center gap-2.5">
              {showContext && <span className="text-xs text-muted-foreground">{domainLabel(t.domain)}</span>}
              {t.managementOnly && <Badge tone="warning" title={text.managementHint}>{text.managementOnly}</Badge>}
              {t.readOnly ? (
                <Badge tone="neutral">{text.readOnly}</Badge>
              ) : (
                <Badge tone="outline">{text.writable}</Badge>
              )}
            </div>
          </div>
        );
      })}
    </div>
  );
}

function ToolSectionGroup({
  title,
  count,
  collapsible = false,
  open = true,
  onToggle,
  leading,
  badge,
  action,
  mono,
  exemptTitle,
  children,
}: {
  title: string;
  count?: number;
  collapsible?: boolean;
  open?: boolean;
  onToggle?: () => void;
  leading?: ReactNode;
  badge?: ReactNode;
  action?: ReactNode;
  mono?: boolean;
  exemptTitle?: boolean;
  children: ReactNode;
}) {
  return (
    <section className="grid gap-2">
      <div className="flex items-center justify-between gap-2 px-0.5">
        <h2 className="min-w-0 flex-1 text-xs font-medium text-muted-foreground">
          {collapsible && onToggle ? (
            <button
              type="button"
              aria-expanded={open}
              onClick={onToggle}
              className="inline-flex max-w-full items-center gap-1.5 rounded-control text-left text-xs font-medium text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
            >
              <ChevronRight aria-hidden className={cn("size-3.5 shrink-0 transition-transform", open && "rotate-90")} />
              {leading}
              <span
                className={cn("truncate", mono && "font-mono")}
                data-interface-language-exempt={exemptTitle ? "" : undefined}
              >
                {title}
              </span>
              {badge}
              {count !== undefined && <span className="tabular font-normal text-faint">{count}</span>}
            </button>
          ) : (
            <span className="inline-flex max-w-full items-center gap-1.5">
              {leading}
              <span
                className={cn("truncate", mono && "font-mono")}
                data-interface-language-exempt={exemptTitle ? "" : undefined}
              >
                {title}
              </span>
              {badge}
            </span>
          )}
        </h2>
        {action}
      </div>
      {(!collapsible || open) && children}
    </section>
  );
}

/** ToolsPanel renders the unified searchable, filterable Tools catalog with prototype-aligned grouped list cards. */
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

  const channelOptions = useMemo<ChannelFilterOption[]>(() => {
    const map = new Map<string, ChannelFilterOption>();
    for (const c of channels) {
      map.set(c.id, {
        id: c.id,
        label: channelLabel(c) || c.id,
        type: c.type,
        icon: c.icon,
        online: Boolean(c.online),
      });
    }
    for (const t of channelToolsList.data ?? []) {
      const id = t.channelID?.trim();
      if (id && !map.has(id)) {
        map.set(id, { id, label: id, online: t.online });
      }
    }
    if (channelFilter && !map.has(channelFilter)) {
      map.set(channelFilter, { id: channelFilter, label: channelFilter });
    }
    return [...map.values()];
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

  const domainLabel = (domain?: string) => (domain && domainKeys[domain] ? (text[domainKeys[domain]] as string) : text.builtin);

  const normalized = query.trim().toLowerCase();
  const isSearching = normalized.length > 0;

  const matchedBuiltin = useMemo(() => {
    if (channelFilter) return [];
    if (!normalized) return builtinRows;
    return builtinRows.filter((row) => {
      const title = shared.toolTitles[row.tool.id] ?? row.tool.name;
      const domain = row.tool.domain && domainKeys[row.tool.domain] ? (text[domainKeys[row.tool.domain]] as string) : (row.tool.domain ?? "");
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
    return channelRows.filter((row) => {
      const title = resolveChannelToolTitle(row.tool.name ?? "", row.tool.title, text);
      return [title, row.tool.name ?? "", row.tool.description ?? "", row.channelName, row.tool.channelID ?? ""].some((v) =>
        v.toLowerCase().includes(normalized),
      );
    });
  }, [channelRows, normalized, text]);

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
      if (rows?.length) groups.push({ key: domain, label: text[domainKeys[domain]] as string, rows });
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
    { key: "channel", label: text.channel, count: matchedChannel.length },
    { key: "custom", label: text.customHttp, count: matchedCustom.length },
    { key: "plugin", label: text.plugin, count: matchedPlugin.length },
    { key: "mcp", label: text.mcp, count: matchedMCP.length },
    { key: "builtin", label: text.builtin, count: matchedBuiltin.length },
  ];

  const selectedStandardCount = useMemo(
    () => selectedChannelAllRows.filter((r) => STANDARD_CHANNEL_TOOLS.has(r.tool.name ?? "")).length,
    [selectedChannelAllRows],
  );
  const selectedExtensionCount = selectedChannelAllRows.length - selectedStandardCount;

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
          <div className="rounded-card border border-border-subtle bg-card">
            <EmptyState
              icon={<Wrench />}
              title={channelsText.channelOffline}
              description={channelsText.toolsShowWhileTheAccountIsOnline}
            />
          </div>
        );
      }
      return (
        <div className="rounded-card border border-border-subtle bg-card">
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
        <div className="rounded-card border border-border-subtle bg-card">
          <EmptyState icon={<Wrench />} title={text.empty} />
        </div>
      );
    }

    return (
      <div className="grid gap-5">
        {!activeChannelOnline && (
          <div role="status" className="flex flex-wrap items-center gap-2 rounded-control bg-muted px-3 py-2 text-xs text-muted-foreground">
            <Badge tone="neutral">{channelsText.channelOffline}</Badge>
            <span>{channelsText.offlineSnapshotHint}</span>
          </div>
        )}
        {standardRows.length > 0 && (
          <ToolSectionGroup title={text.standardTools}>
            <ToolRowsList
              rows={standardRows}
              text={text}
              showContext={false}
              domainLabel={domainLabel}
              onInspect={openToolDetail}
              onEdit={openEdit}
              onDelete={remove}
              onOpenPluginTools={openPluginTools}
            />
          </ToolSectionGroup>
        )}
        {extensionRows.length > 0 && (
          <ToolSectionGroup title={text.channelExtensionTools}>
            <ToolRowsList
              rows={extensionRows}
              text={text}
              showContext={false}
              domainLabel={domainLabel}
              onInspect={openToolDetail}
              onEdit={openEdit}
              onDelete={remove}
              onOpenPluginTools={openPluginTools}
            />
          </ToolSectionGroup>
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
        { key: "all:channel", title: text.channelExtensionTools, rows: matchedChannel, defaultOpen: true },
        { key: "all:custom", title: text.customHttpTools, rows: matchedCustom, defaultOpen: true },
        { key: "all:plugin", title: text.pluginTools, rows: matchedPlugin, defaultOpen: true },
        { key: "all:mcp", title: text.mcpTools, rows: matchedMCP, defaultOpen: true },
        { key: "all:builtin", title: text.builtinTools, rows: matchedBuiltin, defaultOpen: false },
      ].filter((g) => g.rows.length > 0);

      if (sourceGroups.length === 0) {
        return (
          <div className="rounded-card border border-border-subtle bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }

      return (
        <div className="grid gap-5">
          {sourceGroups.map((group) => (
            <ToolSectionGroup
              key={group.key}
              title={group.title}
              count={group.rows.length}
              collapsible
              open={isGroupOpen(group.key, group.defaultOpen)}
              onToggle={() => toggleGroup(group.key, group.defaultOpen)}
            >
              <ToolRowsList
                rows={group.rows}
                text={text}
                showContext
                domainLabel={domainLabel}
                onInspect={openToolDetail}
                onEdit={openEdit}
                onDelete={remove}
                onOpenPluginTools={openPluginTools}
              />
            </ToolSectionGroup>
          ))}
        </div>
      );
    }

    if (filter === "builtin") {
      if (builtinDomainGroups.length === 0) {
        return (
          <div className="rounded-card border border-border-subtle bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      return (
        <div className="grid gap-5">
          {builtinDomainGroups.map((group) => (
            <ToolSectionGroup key={group.key} title={group.label}>
              <ToolRowsList
                rows={group.rows}
                text={text}
                showContext={false}
                domainLabel={domainLabel}
                onInspect={openToolDetail}
                onEdit={openEdit}
                onDelete={remove}
                onOpenPluginTools={openPluginTools}
              />
            </ToolSectionGroup>
          ))}
        </div>
      );
    }

    if (filter === "channel") {
      if (channelGroups.length === 0) {
        return (
          <div className="rounded-card border border-border-subtle bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      const defaultOpen = totalChannelGroupCount <= 3;
      return (
        <div className="grid gap-5">
          {channelGroups.map((group) => {
            const key = `channel:${group.channelID}`;
            return (
              <ToolSectionGroup
                key={key}
                title={group.channelName}
                count={group.rows.length}
                collapsible
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                exemptTitle
                badge={group.online ? undefined : <Badge tone="neutral">{text.offlineSnapshot}</Badge>}
              >
                <ToolRowsList
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={openToolDetail}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolSectionGroup>
            );
          })}
        </div>
      );
    }

    if (filter === "plugin") {
      if (pluginGroups.length === 0) {
        return (
          <div className="rounded-card border border-border-subtle bg-card">
            <EmptyState icon={<Wrench />} title={text.empty} />
          </div>
        );
      }
      const defaultOpen = totalPluginGroupCount <= 3;
      return (
        <div className="grid gap-5">
          {pluginGroups.map((group) => {
            const key = `plugin:${group.pluginName}`;
            return (
              <ToolSectionGroup
                key={key}
                title={group.pluginName}
                count={group.rows.length}
                collapsible
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                leading={<PluginIconTile name={group.pluginName} icon={group.icon} size="sm" className="size-4 rounded-[4px] [&>svg]:size-2.5" />}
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
                <ToolRowsList
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={openToolDetail}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolSectionGroup>
            );
          })}
        </div>
      );
    }

    if (filter === "mcp") {
      if (mcpGroups.length === 0) {
        return (
          <div className="rounded-card border border-border-subtle bg-card">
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
        <div className="grid gap-5">
          {mcpGroups.map((group) => {
            const key = `mcp:${group.server.id}`;
            const serverScope = mcpScopeBadgeProps(
              isMCPMode(group.server.mode) ? group.server.mode : "on_demand",
              text,
            );
            return (
              <ToolSectionGroup
                key={key}
                title={group.server.name}
                count={group.rows.length}
                collapsible
                open={isGroupOpen(key, defaultOpen)}
                onToggle={() => toggleGroup(key, defaultOpen)}
                leading={<Server className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />}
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
                <ToolRowsList
                  rows={group.rows}
                  text={text}
                  showContext={false}
                  domainLabel={domainLabel}
                  onInspect={openToolDetail}
                  onEdit={openEdit}
                  onDelete={remove}
                  onOpenPluginTools={openPluginTools}
                />
              </ToolSectionGroup>
            );
          })}
        </div>
      );
    }

    if (matchedCustom.length === 0) {
      return (
        <div className="rounded-card border border-border-subtle bg-card">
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
      <ToolSectionGroup title={text.customHttpTools}>
        <ToolRowsList
          rows={matchedCustom}
          text={text}
          showContext={false}
          domainLabel={domainLabel}
          onInspect={openToolDetail}
          onEdit={openEdit}
          onDelete={remove}
          onOpenPluginTools={openPluginTools}
        />
      </ToolSectionGroup>
    );
  };

  return (
    <div className="grid gap-5">
      <div className="grid gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <ToolsSearchBox value={query} onChange={setQuery} placeholder={text.searchPlaceholder} />
          <ChannelFilterSelect
            value={channelFilter}
            onChange={setChannelFilter}
            options={channelOptions}
            ariaLabel={text.channelFilter}
            allLabel={text.allChannels}
            allowAll={!isScopedNonAdmin}
            offlineLabel={shared.statusOffline}
          />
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
                  filter === item.key
                    ? "border-foreground/20 bg-hover font-medium text-foreground"
                    : "border-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                <span>{item.label}</span>
                <span className="tabular text-faint">{item.count}</span>
              </button>
            ))}
          </div>
        )}

        {channelFilter && (
          <ChannelFilterChipStrip
            channelName={activeChannelName}
            channelType={activeChannel?.type}
            channelIcon={activeChannel?.icon}
            summary={formatMessage(text.channelFilterCount, {
              total: selectedChannelAllRows.length,
              standard: selectedStandardCount,
              extension: selectedExtensionCount,
            })}
            clearLabel={text.clearChannelFilter}
            onClear={!isScopedNonAdmin ? () => setChannelFilter("") : undefined}
            action={
              <Link
                to="/channels/$channelID"
                params={{ channelID: channelFilter }}
                className="inline-flex items-center gap-0.5 text-xs text-muted-foreground transition-colors hover:text-foreground hover:underline"
              >
                <span>{text.viewChannel}</span>
                <ArrowUpRight className="size-3" aria-hidden />
              </Link>
            }
          />
        )}
      </div>

      {activeError ? (
        <LoadError resource="tools" error={activeError} onRetry={retryActive} />
      ) : activePending ? (
        <div className="grid gap-2">
          <Skeleton className="h-14" />
          <Skeleton className="h-14" />
          <Skeleton className="h-14" />
        </div>
      ) : (
        renderBody()
      )}
    </div>
  );
}
