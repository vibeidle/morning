import { AlertTriangle, BookOpen, Info, Layers, Server } from "lucide-react";
import { useMemo } from "react";
import { Badge } from "@/components/ui/display";
import type { MCPBinding, MCPServer, MCPServerDetail } from "@/lib/api";
import { effectiveMCPToolMode } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

export interface MCPBindingSummaryProps {
  bindings: MCPBinding[];
  inheritedBindings?: MCPBinding[];
  inheritedLabel?: string;
  currentSourceLabel?: string;
  servers: MCPServer[];
  serverDetails?: ReadonlyMap<string, MCPServerDetail>;
  inheritingAutomations?: ReadonlyArray<{ id: string; name: string }>;
  permissionMode?: "read_only" | "standard" | "full_access";
  className?: string;
}

type ServerBreakdownRow = {
  serverID: string;
  name: string;
  slug: string;
  toolCount: number;
  canReadResources: boolean;
  fromGlobalOn: boolean;
  fromInherited: boolean;
  fromCurrent: boolean;
};

export function MCPBindingSummary({
  bindings,
  inheritedBindings,
  inheritedLabel,
  currentSourceLabel,
  servers,
  serverDetails,
  inheritingAutomations,
  permissionMode,
  className,
}: MCPBindingSummaryProps) {
  useLocale();

  const { rows, totalTools, resourceServerCount } = useMemo(() => {
    const currentByServer = new Map<string, MCPBinding>();
    for (const b of bindings) currentByServer.set(b.serverID, b);

    const inheritedByServer = new Map<string, MCPBinding>();
    for (const b of inheritedBindings ?? []) inheritedByServer.set(b.serverID, b);

    const breakdown: ServerBreakdownRow[] = [];
    let toolTotal = 0;
    let resourceServers = 0;

    for (const server of servers) {
      if (server.mode === "disabled" || !server.lastSyncedAt) continue;

      const detail = serverDetails?.get(server.id);
      const current = currentByServer.get(server.id);
      const inherited = inheritedByServer.get(server.id);

      let activeToolCount = 0;
      let fromGlobalOn = false;
      let fromInherited = false;
      let fromCurrent = false;

      if (detail) {
        const globalOnSet = new Set<string>();
        const onDemandSet = new Set<string>();
        for (const tool of detail.tools) {
          const eff = effectiveMCPToolMode(detail.mode, tool.overrideMode || detail.toolModes?.[tool.name]);
          if (eff === "enabled") globalOnSet.add(tool.name);
          else if (eff === "on_demand") onDemandSet.add(tool.name);
        }

        const effectiveSet = new Set<string>(globalOnSet);
        if (globalOnSet.size > 0) fromGlobalOn = true;

        if (inherited && onDemandSet.size > 0) {
          if (inherited.allTools) {
            for (const name of onDemandSet) effectiveSet.add(name);
            fromInherited = true;
          } else {
            for (const name of inherited.tools ?? []) {
              if (onDemandSet.has(name)) {
                effectiveSet.add(name);
                fromInherited = true;
              }
            }
          }
        }

        if (current && onDemandSet.size > 0) {
          if (current.allTools) {
            for (const name of onDemandSet) effectiveSet.add(name);
            fromCurrent = true;
          } else {
            for (const name of current.tools ?? []) {
              if (onDemandSet.has(name)) {
                effectiveSet.add(name);
                fromCurrent = true;
              }
            }
          }
        }

        activeToolCount = effectiveSet.size;
      } else {
        const globalOnEst =
          server.mode === "enabled" ? Math.max(0, server.toolCount - server.onDemandToolCount) : 0;
        if (globalOnEst > 0) {
          activeToolCount += globalOnEst;
          fromGlobalOn = true;
        }
        if (server.onDemandToolCount > 0) {
          if (inherited?.allTools || current?.allTools) {
            activeToolCount += server.onDemandToolCount;
            if (inherited?.allTools) fromInherited = true;
            if (current?.allTools) fromCurrent = true;
          } else {
            const combined = new Set<string>();
            if (inherited?.tools?.length) {
              for (const name of inherited.tools) combined.add(name);
              fromInherited = true;
            }
            if (current?.tools?.length) {
              for (const name of current.tools) combined.add(name);
              fromCurrent = true;
            }
            activeToolCount += Math.min(combined.size, server.onDemandToolCount);
          }
        }
      }

      const canReadResources = Boolean(
        server.resourcesSupported &&
          (server.mode === "enabled" || inherited?.allTools || current?.allTools),
      );
      if (canReadResources) {
        if (server.mode === "enabled") fromGlobalOn = true;
        if (inherited?.allTools) fromInherited = true;
        if (current?.allTools) fromCurrent = true;
      }

      if (activeToolCount === 0 && !canReadResources) continue;

      toolTotal += activeToolCount;
      if (canReadResources) resourceServers += 1;

      breakdown.push({
        serverID: server.id,
        name: server.name,
        slug: server.slug,
        toolCount: activeToolCount,
        canReadResources,
        fromGlobalOn,
        fromInherited,
        fromCurrent,
      });
    }

    return { rows: breakdown, totalTools: toolTotal, resourceServerCount: resourceServers };
  }, [bindings, inheritedBindings, servers, serverDetails]);

  const resolvedInheritedLabel = inheritedLabel || mcpText.summarySourceBot;
  const resolvedCurrentLabel =
    currentSourceLabel || (inheritedBindings ? mcpText.summarySourceRule : mcpText.summarySourceBot);

  return (
    <aside
      data-mcp-binding-summary=""
      className={cn(
        "grid w-full max-w-[296px] min-w-0 content-start gap-4 rounded-card border border-border bg-card p-4 text-xs",
        className,
      )}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="flex items-center gap-1.5 text-sm font-semibold text-foreground">
          <Layers className="size-4 text-muted-foreground" aria-hidden="true" />
          {mcpText.summaryTitle}
        </span>
        <span className="font-mono text-sm font-semibold text-foreground tabular">
          {formatMessage(mcpText.summaryTotalCount, { count: totalTools })}
        </span>
      </div>

      {permissionMode === "read_only" && (
        <div className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-2.5 py-2 text-warning">
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.summaryReadOnlyBlockedNote}</span>
        </div>
      )}

      {permissionMode === "standard" && (
        <div className="flex items-start gap-2 rounded-control border border-border-subtle bg-muted/60 px-2.5 py-2 text-muted-foreground">
          <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.summaryStandardDirectNote}</span>
        </div>
      )}

      {permissionMode === "full_access" && (
        <div className="flex items-start gap-2 rounded-control border border-border-subtle bg-muted/60 px-2.5 py-2 text-muted-foreground">
          <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span>{mcpText.summaryFullAccessDirectNote}</span>
        </div>
      )}

      <div className="grid gap-2 border-t border-border-subtle pt-3">
        <p className="font-medium text-muted-foreground">{mcpText.summaryServersHeading}</p>
        {rows.length === 0 ? (
          <p className="text-muted-foreground">{mcpText.summaryNoActiveAccess}</p>
        ) : (
          <ul className="grid gap-2">
            {rows.map((row) => {
              const sources: string[] = [];
              if (row.fromGlobalOn) sources.push(mcpText.summarySourceOn);
              if (row.fromInherited) sources.push(resolvedInheritedLabel);
              if (row.fromCurrent) sources.push(resolvedCurrentLabel);
              return (
                <li
                  key={row.serverID}
                  className="grid gap-1 rounded-control border border-border-subtle bg-muted/30 px-2.5 py-2"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="flex min-w-0 items-center gap-1.5 font-medium text-foreground">
                      <Server className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
                      <span className="truncate">{row.name}</span>
                    </span>
                    <span className="shrink-0 font-mono text-muted-foreground tabular">
                      {formatMessage(mcpText.toolsCount, { count: row.toolCount })}
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    {sources.length > 0 && (
                      <Badge tone="neutral">{sources.join(" + ")}</Badge>
                    )}
                    {row.canReadResources && (
                      <Badge tone="outline">{mcpText.summaryResourceCapableBadge}</Badge>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </div>

      <div className="grid gap-1 border-t border-border-subtle pt-3">
        <p className="flex items-center gap-1.5 font-medium text-muted-foreground">
          <BookOpen className="size-3.5" aria-hidden="true" />
          {mcpText.summaryResourcesHeading}
        </p>
        <p className="text-foreground">
          {resourceServerCount > 0
            ? formatMessage(mcpText.summaryResourcesAllowed, { count: resourceServerCount })
            : mcpText.summaryResourcesNone}
        </p>
      </div>

      {inheritingAutomations !== undefined && (
        <div className="grid gap-1.5 border-t border-border-subtle pt-3">
          <p className="font-medium text-muted-foreground">
            {mcpText.summaryInheritingRulesHeading}
          </p>
          {inheritingAutomations.length === 0 ? (
            <p className="text-muted-foreground">{mcpText.summaryInheritingRulesEmpty}</p>
          ) : (
            <ul className="grid gap-1">
              {inheritingAutomations.map((auto) => (
                <li key={auto.id} className="truncate text-foreground">
                  {auto.name}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </aside>
  );
}
