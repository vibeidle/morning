import { QueryClientContext, useQueries } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { AlertTriangle, ChevronDown, Info, Plus, Search, Server, Trash2, X } from "lucide-react";
import { useContext, useMemo, useRef, useState } from "react";
import { SegmentedControl } from "@/components/automations/guided-form";
import { Button } from "@/components/ui/button";
import { Badge, Spinner } from "@/components/ui/display";
import { Checkbox, Input } from "@/components/ui/form";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import type { MCPBinding, MCPServer, MCPServerDetail, MCPTool } from "@/lib/api";
import {
  classifyBoundToolStatus,
  effectiveMCPToolMode,
  isBindableMCPServer,
  mcpServerDetailQuery,
  serverAllowsResourceBinding,
  type BoundMCPToolStatus,
  type MCPMode,
} from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

export interface MCPBindingEditorProps {
  value: MCPBinding[];
  onChange: (next: MCPBinding[]) => void;
  servers: MCPServer[];
  serverDetails?: ReadonlyMap<string, MCPServerDetail>;
  inheritedBindings?: MCPBinding[];
  disabled?: boolean;
  errorByServerID?: ReadonlyMap<string, string>;
  onManageServersHref?: string;
}

function modeLabel(mode: MCPMode): string {
  if (mode === "enabled") return mcpText.modeOn;
  if (mode === "disabled") return mcpText.modeOff;
  return mcpText.modeOnDemand;
}

function modeBadgeTone(mode: MCPMode): "success" | "neutral" | "outline" {
  if (mode === "enabled") return "success";
  if (mode === "disabled") return "outline";
  return "neutral";
}

function ManageServersLink({ href, label }: { href: string; label: string }) {
  const router = useRouter({ warn: false });
  if (router) {
    return (
      <Button variant="outline" size="sm" asChild>
        <Link to={href as never}>{label}</Link>
      </Button>
    );
  }
  return (
    <Button variant="outline" size="sm" asChild>
      <a href={href}>{label}</a>
    </Button>
  );
}

interface BoundServerCardProps {
  binding: MCPBinding;
  server?: MCPServer;
  detail?: MCPServerDetail;
  detailLoading: boolean;
  inherited?: MCPBinding;
  disabled?: boolean;
  externalError?: string;
  onUpdate: (next: MCPBinding) => void;
  onRemove: () => void;
}

type AnomalousToolItem = {
  name: string;
  status: Extract<BoundMCPToolStatus, "stale" | "maybe_stale" | "disabled" | "enabled">;
};

function BoundServerCard({
  binding,
  server,
  detail,
  detailLoading,
  inherited,
  disabled,
  externalError,
  onUpdate,
  onRemove,
}: BoundServerCardProps) {
  useLocale();
  const [toolQuery, setToolQuery] = useState("");
  const initialSelectedRef = useRef<ReadonlySet<string> | null>(null);

  if (initialSelectedRef.current === null) {
    const seeded = new Set<string>(binding.tools ?? []);
    if (inherited?.tools) {
      for (const name of inherited.tools) seeded.add(name);
    }
    initialSelectedRef.current = seeded;
  }

  const effectiveServer = detail ?? server;
  const isMissing = !effectiveServer;
  const serverMode: MCPMode = effectiveServer ? effectiveMCPToolMode(effectiveServer.mode) : "disabled";
  const isDisabledOnServer = Boolean(effectiveServer && serverMode === "disabled");
  const isSynced = Boolean(effectiveServer?.lastSyncedAt);
  const allowsResources = effectiveServer ? serverAllowsResourceBinding(effectiveServer) : false;

  const { onDemandTools, disabledCount, enabledCount } = useMemo(() => {
    if (!detail || !detail.lastSyncedAt) {
      return { onDemandTools: [] as MCPTool[], disabledCount: 0, enabledCount: 0 };
    }
    const onDemand: MCPTool[] = [];
    let offCount = 0;
    let onCount = 0;
    for (const tool of detail.tools) {
      const eff = effectiveMCPToolMode(detail.mode, tool.overrideMode || detail.toolModes?.[tool.name]);
      if (eff === "on_demand") {
        onDemand.push(tool);
      } else if (eff === "disabled") {
        offCount += 1;
      } else {
        onCount += 1;
      }
    }
    const initialSet = initialSelectedRef.current;
    onDemand.sort((a, b) => {
      const aSel = initialSet?.has(a.name) ? 0 : 1;
      const bSel = initialSet?.has(b.name) ? 0 : 1;
      if (aSel !== bSel) return aSel - bSel;
      return a.name.localeCompare(b.name);
    });
    return { onDemandTools: onDemand, disabledCount: offCount, enabledCount: onCount };
  }, [detail]);

  const anomalousTools = useMemo<AnomalousToolItem[]>(() => {
    if (!detail || !detail.lastSyncedAt || binding.allTools || !binding.tools?.length) {
      return [];
    }
    const items: AnomalousToolItem[] = [];
    for (const name of binding.tools) {
      const status = classifyBoundToolStatus(detail, name);
      if (status === "stale" || status === "maybe_stale" || status === "disabled" || status === "enabled") {
        items.push({ name, status });
      }
    }
    return items;
  }, [detail, binding.allTools, binding.tools]);

  const filteredTools = useMemo(() => {
    const q = toolQuery.trim().toLowerCase();
    if (!q) return onDemandTools;
    return onDemandTools.filter(
      (tool) =>
        tool.name.toLowerCase().includes(q) ||
        (tool.title?.toLowerCase().includes(q) ?? false) ||
        (tool.description?.toLowerCase().includes(q) ?? false),
    );
  }, [onDemandTools, toolQuery]);

  const selectedSet = useMemo(() => new Set(binding.tools ?? []), [binding.tools]);
  const inheritedSet = useMemo(() => new Set(inherited?.tools ?? []), [inherited?.tools]);
  const inheritedAll = Boolean(inherited?.allTools);

  const scopeValue: "all" | "selected" = binding.allTools ? "all" : "selected";
  const onDemandCount = detail?.lastSyncedAt
    ? onDemandTools.length
    : (effectiveServer?.onDemandToolCount ?? 0);
  const hasNoOnDemandAndNoResources =
    !isMissing && !isDisabledOnServer && isSynced && onDemandCount === 0 && !allowsResources;

  const fieldError =
    externalError ||
    (!isMissing && !binding.allTools && (binding.tools?.length ?? 0) === 0
      ? mcpText.bindingSelectAtLeastOneTool
      : undefined);

  const handleScopeChange = (nextScope: "all" | "selected") => {
    if (disabled) return;
    if (nextScope === "all") {
      onUpdate({ serverID: binding.serverID, allTools: true });
    } else {
      onUpdate({ serverID: binding.serverID, allTools: false, tools: binding.tools ?? [] });
    }
  };

  const handleToggleTool = (toolName: string, checked: boolean) => {
    if (disabled) return;
    const next = new Set(binding.tools ?? []);
    if (checked) {
      next.add(toolName);
    } else {
      next.delete(toolName);
    }
    onUpdate({
      serverID: binding.serverID,
      allTools: false,
      tools: [...next],
    });
  };

  const handleRemoveBoundTool = (toolName: string) => {
    if (disabled) return;
    onUpdate({
      serverID: binding.serverID,
      allTools: false,
      tools: (binding.tools ?? []).filter((name) => name !== toolName),
    });
  };

  return (
    <div
      data-mcp-binding-card={binding.serverID}
      className="grid min-w-0 gap-3 rounded-card border border-border bg-card p-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <Server className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
          <span className="truncate text-sm font-medium text-foreground">
            {effectiveServer?.name ?? binding.serverID}
          </span>
          {effectiveServer?.slug && (
            <span className="rounded-chip bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground">
              {effectiveServer.slug}
            </span>
          )}
          {effectiveServer && (
            <Badge tone={modeBadgeTone(serverMode)}>{modeLabel(serverMode)}</Badge>
          )}
          {inheritedAll && (
            <Badge tone="neutral">{mcpText.botBoundBadge}</Badge>
          )}
        </div>
        <Button
          variant="ghost"
          size="sm"
          disabled={disabled}
          onClick={onRemove}
          aria-label={`${mcpText.bindingRemoveServer} ${effectiveServer?.name ?? binding.serverID}`}
        >
          <Trash2 className="size-3.5" aria-hidden="true" />
          {mcpText.bindingRemoveServer}
        </Button>
      </div>

      {isMissing && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-3 py-2 text-xs text-warning"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.bindingServerMissingNotice}</span>
        </div>
      )}

      {isDisabledOnServer && (
        <div className="flex items-start gap-2 rounded-control border border-border bg-muted px-3 py-2 text-xs text-muted-foreground">
          <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.bindingServerDisabledNotice}</span>
        </div>
      )}

      {!isMissing && !isSynced && (
        <div className="flex items-start gap-2 rounded-control border border-border bg-muted px-3 py-2 text-xs text-muted-foreground">
          <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.bindingServerUnsyncedNotice}</span>
        </div>
      )}

      {hasNoOnDemandAndNoResources && (
        <div className="flex items-start gap-2 rounded-control border border-border bg-muted px-3 py-2 text-xs text-muted-foreground">
          <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.bindingNoOnDemandToolsNotice}</span>
        </div>
      )}

      {!isMissing && (
        <div className="grid min-w-0 gap-3">
          <SegmentedControl
            ariaLabel={mcpText.bindingScopeLabel}
            value={scopeValue}
            onChange={handleScopeChange}
            options={[
              {
                value: "all",
                label: allowsResources
                  ? mcpText.bindingScopeAllAndResources
                  : mcpText.bindingScopeAll,
                disabled,
              },
              {
                value: "selected",
                label: mcpText.bindingScopeSelected,
                disabled,
              },
            ]}
          />

          {scopeValue === "all" ? (
            <div className="grid gap-1 text-xs text-muted-foreground">
              <p>
                {onDemandCount > 0
                  ? formatMessage(mcpText.bindingAllSummary, { count: onDemandCount })
                  : allowsResources
                    ? mcpText.bindingAllResourcesOnlySummary
                    : mcpText.bindingNoOnDemandToolsNotice}
              </p>
              {(disabledCount > 0 || enabledCount > 0) && (
                <p className="text-faint">
                  {[
                    disabledCount > 0
                      ? formatMessage(mcpText.bindingAllExcludedOff, { count: disabledCount })
                      : "",
                    enabledCount > 0
                      ? formatMessage(mcpText.bindingAllExcludedOn, { count: enabledCount })
                      : "",
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </p>
              )}
            </div>
          ) : (
            <div className="grid min-w-0 gap-2.5">
              {allowsResources && (
                <p className="text-xs text-muted-foreground">
                  {mcpText.bindingSelectedNoResourcesHint}
                </p>
              )}

              {inheritedAll && (
                <p className="text-xs text-muted-foreground">
                  {mcpText.bindingBotInheritedAllNotice}
                </p>
              )}

              {!isSynced && (binding.tools?.length ?? 0) > 0 && (
                <ul className="grid gap-1.5">
                  {(binding.tools ?? []).map((name) => (
                    <li
                      key={name}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-border-subtle bg-muted/50 px-3 py-2 text-xs"
                    >
                      <span className="font-mono text-foreground">{name}</span>
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={disabled}
                        onClick={() => handleRemoveBoundTool(name)}
                      >
                        {mcpText.bindingRemoveTool}
                      </Button>
                    </li>
                  ))}
                </ul>
              )}

              {anomalousTools.length > 0 && (
                <ul className="grid gap-1.5" data-anomalous-tools="">
                  {anomalousTools.map((item) => {
                    const isWarn = item.status === "stale" || item.status === "maybe_stale";
                    const badgeText =
                      item.status === "stale"
                        ? mcpText.toolStatusStale
                        : item.status === "maybe_stale"
                          ? mcpText.toolStatusMaybeStale
                          : item.status === "disabled"
                            ? mcpText.toolStatusDisabledOnServer
                            : mcpText.toolStatusEnabledGlobally;
                    const descText =
                      item.status === "stale"
                        ? mcpText.toolStatusStaleDesc
                        : item.status === "maybe_stale"
                          ? mcpText.toolStatusMaybeStaleDesc
                          : item.status === "disabled"
                            ? mcpText.toolStatusDisabledOnServerDesc
                            : mcpText.toolStatusEnabledGloballyDesc;
                    return (
                      <li
                        key={item.name}
                        data-tool-status={item.status}
                        className={cn(
                          "flex flex-wrap items-start justify-between gap-2 rounded-control border px-3 py-2 text-xs",
                          isWarn
                            ? "border-warning/30 bg-warning-soft text-warning"
                            : "border-border-subtle bg-muted/60 text-muted-foreground",
                        )}
                      >
                        <div className="grid min-w-0 gap-0.5">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="font-mono font-medium text-foreground">{item.name}</span>
                            <Badge tone={isWarn ? "warning" : "neutral"}>{badgeText}</Badge>
                          </div>
                          <span>{descText}</span>
                        </div>
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={disabled}
                          onClick={() => handleRemoveBoundTool(item.name)}
                          aria-label={`${mcpText.bindingRemoveTool} ${item.name}`}
                        >
                          {mcpText.bindingRemoveTool}
                        </Button>
                      </li>
                    );
                  })}
                </ul>
              )}

              {isSynced && detailLoading && !detail && (
                <div className="flex items-center gap-2 py-2 text-xs text-muted-foreground">
                  <Spinner className="size-3.5" />
                  <span>{mcpText.syncStatusSyncing}</span>
                </div>
              )}

              {isSynced && detail && (
                <div className="grid min-w-0 gap-2">
                  {onDemandTools.length > 0 && (
                    <div className="relative">
                      <Search
                        className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
                        aria-hidden="true"
                      />
                      <Input
                        type="search"
                        value={toolQuery}
                        onChange={(e) => setToolQuery(e.target.value)}
                        placeholder={mcpText.bindingSearchToolsPlaceholder}
                        aria-label={mcpText.bindingSearchToolsPlaceholder}
                        autoCapitalize="none"
                        autoCorrect="off"
                        spellCheck={false}
                        autoComplete="off"
                        disabled={disabled}
                        className="pr-8 pl-8"
                      />
                      {toolQuery && (
                        <button
                          type="button"
                          aria-label={mcpText.bindingSearchToolsPlaceholder}
                          onClick={() => setToolQuery("")}
                          className="absolute top-1/2 right-2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground"
                        >
                          <X className="size-3.5" aria-hidden="true" />
                        </button>
                      )}
                    </div>
                  )}

                  {onDemandTools.length === 0 ? (
                    <p className="text-xs text-muted-foreground">{mcpText.bindingNoSelectableTools}</p>
                  ) : filteredTools.length === 0 ? (
                    <p className="text-xs text-muted-foreground">{mcpText.bindingNoMatchingTools}</p>
                  ) : (
                    <div className="grid max-h-60 gap-1 overflow-y-auto rounded-control border border-border-subtle p-1.5">
                      {filteredTools.map((tool) => {
                        const isInherited = inheritedAll || inheritedSet.has(tool.name);
                        const isChecked = isInherited || selectedSet.has(tool.name);
                        const isLocked = Boolean(disabled) || isInherited;
                        return (
                          <label
                            key={tool.name}
                            className={cn(
                              "flex min-w-0 items-start gap-2.5 rounded-control px-2 py-1.5 text-xs transition-colors",
                              isLocked ? "cursor-default" : "cursor-pointer hover:bg-accent",
                            )}
                          >
                            <Checkbox
                              checked={isChecked}
                              disabled={isLocked}
                              onCheckedChange={(checked) => handleToggleTool(tool.name, checked === true)}
                              className="mt-0.5"
                            />
                            <span className="grid min-w-0 flex-1 gap-0.5">
                              <span className="flex flex-wrap items-center gap-1.5">
                                <span className="font-mono font-medium text-foreground">{tool.name}</span>
                                {tool.title && tool.title !== tool.name && (
                                  <span className="text-muted-foreground">{tool.title}</span>
                                )}
                                {isInherited && (
                                  <Badge tone="neutral">{mcpText.botBoundBadge}</Badge>
                                )}
                                {tool.readOnlyHint && (
                                  <Badge tone="outline">
                                    {mcpText.toolReadOnlyBadge}
                                  </Badge>
                                )}
                              </span>
                              {tool.description && (
                                <span className="line-clamp-2 text-muted-foreground">
                                  {tool.description}
                                </span>
                              )}
                            </span>
                          </label>
                        );
                      })}
                    </div>
                  )}
                </div>
              )}

              {fieldError && (
                <p role="alert" className="text-xs text-destructive">
                  {fieldError}
                </p>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

interface MCPBindingEditorInnerProps extends MCPBindingEditorProps {
  resolvedDetails: ReadonlyMap<string, MCPServerDetail>;
  loadingIDs: ReadonlySet<string>;
}

function MCPBindingEditorInner({
  value,
  onChange,
  servers,
  resolvedDetails,
  loadingIDs,
  inheritedBindings,
  disabled,
  errorByServerID,
  onManageServersHref,
}: MCPBindingEditorInnerProps) {
  useLocale();

  const serverByID = useMemo(() => {
    const map = new Map<string, MCPServer>();
    for (const s of servers) map.set(s.id, s);
    return map;
  }, [servers]);

  const inheritedByServerID = useMemo(() => {
    const map = new Map<string, MCPBinding>();
    for (const b of inheritedBindings ?? []) map.set(b.serverID, b);
    return map;
  }, [inheritedBindings]);

  const boundIDs = useMemo(() => new Set(value.map((b) => b.serverID)), [value]);
  const bindableServers = useMemo(() => servers.filter((s) => isBindableMCPServer(s)), [servers]);
  const addableServers = useMemo(
    () => bindableServers.filter((s) => !boundIDs.has(s.id)),
    [bindableServers, boundIDs],
  );

  const handleAddServer = (serverID: string) => {
    if (disabled || boundIDs.has(serverID)) return;
    onChange([...value, { serverID, allTools: true }]);
  };

  const handleUpdateBinding = (serverID: string, next: MCPBinding) => {
    onChange(value.map((item) => (item.serverID === serverID ? next : item)));
  };

  const handleRemoveBinding = (serverID: string) => {
    onChange(value.filter((item) => item.serverID !== serverID));
  };

  const renderAddMenu = () => (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={disabled || addableServers.length === 0}
        >
          <Plus className="size-3.5" aria-hidden="true" />
          {mcpText.bindingAddServer}
          <ChevronDown className="size-3.5 text-muted-foreground" aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="min-w-64">
        {addableServers.map((server) => {
          const allowsRes = serverAllowsResourceBinding(server);
          return (
            <DropdownMenuItem
              key={server.id}
              onSelect={() => handleAddServer(server.id)}
              className="flex items-center justify-between gap-3"
            >
              <span className="grid min-w-0">
                <span className="truncate font-medium text-foreground">{server.name}</span>
                <span className="truncate font-mono text-xs text-muted-foreground">
                  {server.slug}
                </span>
              </span>
              <span className="shrink-0 text-xs text-muted-foreground tabular">
                {server.onDemandToolCount > 0
                  ? formatMessage(mcpText.toolsCount, { count: server.onDemandToolCount })
                  : allowsRes
                    ? mcpText.summaryResourceCapableBadge
                    : ""}
              </span>
            </DropdownMenuItem>
          );
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  );

  return (
    <div className="grid min-w-0 gap-3" data-mcp-binding-editor="">
      {value.length === 0 ? (
        bindableServers.length === 0 ? (
          <div className="grid justify-items-start gap-2 rounded-card border border-dashed border-border bg-muted/30 p-4 text-xs text-muted-foreground">
            <p>{mcpText.bindingNoBindableServers}</p>
            {onManageServersHref && (
              <ManageServersLink href={onManageServersHref} label={mcpText.manageServers} />
            )}
          </div>
        ) : (
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-dashed border-border bg-muted/20 p-4">
            <div className="grid gap-0.5 text-xs text-muted-foreground">
              <p className="text-foreground">{mcpText.bindingEmptyPlaceholder}</p>
              <p>{mcpText.bindingAddServerHint}</p>
            </div>
            {renderAddMenu()}
          </div>
        )
      ) : (
        <>
          <div className="grid min-w-0 gap-3">
            {value.map((binding) => (
              <BoundServerCard
                key={binding.serverID}
                binding={binding}
                server={serverByID.get(binding.serverID)}
                detail={resolvedDetails.get(binding.serverID)}
                detailLoading={loadingIDs.has(binding.serverID)}
                inherited={inheritedByServerID.get(binding.serverID)}
                disabled={disabled}
                externalError={errorByServerID?.get(binding.serverID)}
                onUpdate={(next) => handleUpdateBinding(binding.serverID, next)}
                onRemove={() => handleRemoveBinding(binding.serverID)}
              />
            ))}
          </div>

          {addableServers.length > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              {renderAddMenu()}
              <p className="text-xs text-muted-foreground">{mcpText.bindingAddServerHint}</p>
            </div>
          )}
        </>
      )}
    </div>
  );
}

function MCPBindingEditorLive(props: MCPBindingEditorProps) {
  const { value, inheritedBindings, serverDetails } = props;
  const missingIDs = useMemo(() => {
    const ids = new Set<string>();
    for (const item of value) {
      if (!serverDetails?.has(item.serverID)) ids.add(item.serverID);
    }
    for (const item of inheritedBindings ?? []) {
      if (!serverDetails?.has(item.serverID)) ids.add(item.serverID);
    }
    return [...ids];
  }, [value, inheritedBindings, serverDetails]);

  const results = useQueries({
    queries: missingIDs.map((id) => mcpServerDetailQuery(id)),
  });

  const { resolvedDetails, loadingIDs } = useMemo(() => {
    const merged = new Map<string, MCPServerDetail>();
    if (serverDetails) {
      for (const [id, detail] of serverDetails.entries()) {
        merged.set(id, detail);
      }
    }
    const loading = new Set<string>();
    for (let i = 0; i < missingIDs.length; i += 1) {
      const id = missingIDs[i];
      const res = results[i];
      if (res?.data) merged.set(id, res.data);
      if (res?.isPending) loading.add(id);
    }
    return { resolvedDetails: merged, loadingIDs: loading };
  }, [serverDetails, missingIDs, results]);

  return (
    <MCPBindingEditorInner
      {...props}
      resolvedDetails={resolvedDetails}
      loadingIDs={loadingIDs}
    />
  );
}

const EMPTY_DETAILS: ReadonlyMap<string, MCPServerDetail> = new Map();
const EMPTY_LOADING: ReadonlySet<string> = new Set();

export function MCPBindingEditor(props: MCPBindingEditorProps) {
  const queryClient = useContext(QueryClientContext);
  if (queryClient) {
    return <MCPBindingEditorLive {...props} />;
  }
  return (
    <MCPBindingEditorInner
      {...props}
      resolvedDetails={props.serverDetails ?? EMPTY_DETAILS}
      loadingIDs={EMPTY_LOADING}
    />
  );
}
