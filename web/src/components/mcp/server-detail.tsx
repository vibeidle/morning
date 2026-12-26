import { Link } from "@tanstack/react-router";
import { AlertTriangle, Bot, ChevronRight, FileText, Layers, Workflow, Wrench } from "lucide-react";
import { useMemo, useState } from "react";
import { Section } from "@/components/common";
import { MCPServerDetailShell, useMCPToolOverrides } from "@/components/mcp/server-detail-shell";
import { ToolScopeMenu } from "@/components/mcp/tool-scope-menu";
import { Button } from "@/components/ui/button";
import { Badge, KeyValue, Timestamp } from "@/components/ui/display";
import { type MCPBindingReference, type MCPServerDetail } from "@/lib/api";
import { formatMaskedHeaderDisplay, isMCPMode, type MCPMode } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

const OVERVIEW_TOOL_LIMIT = 10;
const OVERVIEW_RESOURCE_LIMIT = 5;

function referenceScopeLabel(ref: MCPBindingReference, resourcesSupported: boolean): string {
  if (ref.allTools) {
    return resourcesSupported ? mcpText.detailRefAllToolsAndResources : mcpText.detailRefAllTools;
  }
  return formatMessage(mcpText.detailRefSelectedTools, { count: ref.tools?.length ?? 0 });
}

function OverviewContent({
  detail,
  serverMode,
}: {
  detail: MCPServerDetail;
  serverMode: MCPMode;
}) {
  useLocale();
  const [instructionsExpanded, setInstructionsExpanded] = useState(false);
  const { toolOverridePending, handleToolOverrideChange } = useMCPToolOverrides(detail.id, detail);

  const liveToolNames = useMemo(
    () => new Set((detail.tools ?? []).map((t) => t.name)),
    [detail.tools],
  );

  const orphanedCount = useMemo(() => {
    if (!detail.toolModes) return 0;
    return Object.keys(detail.toolModes).filter((name) => !liveToolNames.has(name)).length;
  }, [detail.toolModes, liveToolNames]);

  const summaryTools = useMemo(() => {
    const tools = detail.tools ?? [];
    const overrides = detail.toolModes ?? {};
    const overridden = tools.filter((t) => Object.hasOwn(overrides, t.name) || isMCPMode(t.overrideMode));
    const inherited = tools.filter((t) => !Object.hasOwn(overrides, t.name) && !isMCPMode(t.overrideMode));
    return [...overridden, ...inherited].slice(0, OVERVIEW_TOOL_LIMIT);
  }, [detail.tools, detail.toolModes]);

  const summaryResources = useMemo(() => {
    const items: Array<{ kind: "static" | "template"; name: string; uri: string }> = [
      ...(detail.resources ?? []).map((r) => ({
        kind: "static" as const,
        name: r.title || r.name,
        uri: r.uri,
      })),
      ...(detail.resourceTemplates ?? []).map((t) => ({
        kind: "template" as const,
        name: t.title || t.name,
        uri: t.uriTemplate,
      })),
    ];
    return {
      total: items.length,
      preview: items.slice(0, OVERVIEW_RESOURCE_LIMIT),
    };
  }, [detail.resources, detail.resourceTemplates]);

  const headerEntries = Object.entries(detail.headers ?? {});
  const serverImpl = detail.serverName
    ? detail.serverVersion
      ? `${detail.serverName} ${detail.serverVersion}`
      : detail.serverName
    : undefined;
  const totalReferences = detail.bots.length + detail.automations.length;
  const instructionsBody = [detail.description, detail.instructions].filter(Boolean).join("\n\n");
  const canExpandInstructions = instructionsBody.length > 180 || instructionsBody.split("\n").length > 3;

  return (
    <div className="@container/mcp-detail grid min-w-0">
      <div className="grid min-w-0 gap-5 @[880px]/mcp-detail:grid-cols-[minmax(0,1fr)_296px] @[880px]/mcp-detail:items-start">
        <div className="grid min-w-0 gap-5">
          {instructionsBody && (
            <Section title={mcpText.detailInstructionsTitle}>
              <div className="grid min-w-0 gap-2">
                <div
                  data-mcp-instructions-body=""
                  className={cn(
                    "whitespace-pre-wrap wrap-anywhere text-sm leading-relaxed text-foreground",
                    canExpandInstructions && !instructionsExpanded && "line-clamp-4",
                  )}
                >
                  {instructionsBody}
                </div>
                {canExpandInstructions && (
                  <div>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      className="-ml-2 h-6 px-2 text-xs"
                      onClick={() => setInstructionsExpanded((prev) => !prev)}
                    >
                      {instructionsExpanded ? mcpText.resourceCollapse : mcpText.expandAll}
                    </Button>
                  </div>
                )}
              </div>
            </Section>
          )}

          <Section
            title={
              <span className="inline-flex items-center gap-1.5">
                <span>{mcpText.toolsSectionTitle}</span>
                <span className="font-normal tabular text-muted-foreground">
                  {detail.tools.length}
                </span>
              </span>
            }
            actions={
              <Link
                to="/ai/mcp/$serverID/tools"
                params={{ serverID: detail.id }}
                className="text-xs font-medium text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {mcpText.viewAllLink}
              </Link>
            }
            className="overflow-hidden"
          >
            <div className="-m-4 grid grid-cols-[minmax(0,1fr)] min-w-0">
              {summaryTools.length === 0 ? (
                <div className="flex items-center gap-2 px-4 py-6 text-xs text-muted-foreground">
                  <Wrench className="size-4 shrink-0" aria-hidden />
                  <span>{mcpText.toolsEmpty}</span>
                </div>
              ) : (
                <div className="divide-y divide-border-subtle">
                  {summaryTools.map((tool) => {
                    const rawOverride = detail.toolModes?.[tool.name] ?? tool.overrideMode;
                    const overrideMode: MCPMode | undefined = isMCPMode(rawOverride)
                      ? rawOverride
                      : undefined;

                    return (
                      <div
                        key={tool.name}
                        data-mcp-tool-summary-row={tool.name}
                        className="flex min-w-0 items-center justify-between gap-3 px-4 py-2.5"
                      >
                        <div className="flex min-w-0 flex-1 items-center gap-2">
                          <Link
                            to="/ai/mcp/$serverID/tools"
                            params={{ serverID: detail.id }}
                            search={{ tool: tool.name }}
                            className="min-w-0 truncate font-mono text-sm font-medium text-foreground hover:underline"
                          >
                            {tool.name}
                          </Link>
                          {tool.title && tool.title !== tool.name && (
                            <span className="min-w-0 truncate text-xs text-muted-foreground">
                              {tool.title}
                            </span>
                          )}
                          {tool.readOnlyHint && (
                            <Badge tone="outline" className="shrink-0">
                              {mcpText.toolReadOnlyBadge}
                            </Badge>
                          )}
                        </div>

                        <ToolScopeMenu
                          toolName={tool.name}
                          serverMode={serverMode}
                          overrideMode={overrideMode}
                          disabled={toolOverridePending}
                          onChange={(next) => handleToolOverrideChange(tool.name, next)}
                        />
                      </div>
                    );
                  })}
                </div>
              )}

              {orphanedCount > 0 && (
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle bg-muted/20 px-4 py-2 text-xs text-muted-foreground">
                  <span className="inline-flex items-center gap-1.5">
                    <AlertTriangle className="size-3.5 shrink-0 text-warning" aria-hidden />
                    <span>
                      {formatMessage(mcpText.overviewOrphanedOverridesNotice, {
                        count: orphanedCount,
                      })}
                    </span>
                  </span>
                  <Link
                    to="/ai/mcp/$serverID/tools"
                    params={{ serverID: detail.id }}
                    className="font-medium text-primary hover:underline"
                  >
                    {mcpText.viewAllLink}
                  </Link>
                </div>
              )}

              {detail.tools.length > OVERVIEW_TOOL_LIMIT && (
                <div className="border-t border-border-subtle px-4 py-2.5">
                  <Button variant="ghost" size="sm" asChild className="-ml-2">
                    <Link to="/ai/mcp/$serverID/tools" params={{ serverID: detail.id }}>
                      {formatMessage(mcpText.viewAllToolsButton, { count: detail.tools.length })}
                    </Link>
                  </Button>
                </div>
              )}
            </div>
          </Section>

          <Section
            title={
              <span className="inline-flex items-center gap-1.5">
                <span>{mcpText.resourcesSectionTitle}</span>
                <span className="font-normal tabular text-muted-foreground">
                  {summaryResources.total}
                </span>
              </span>
            }
            actions={
              <Link
                to="/ai/mcp/$serverID/resources"
                params={{ serverID: detail.id }}
                className="text-xs font-medium text-primary hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {mcpText.manageAndPreviewLink}
              </Link>
            }
            className="overflow-hidden"
          >
            <div className="-m-4 grid grid-cols-[minmax(0,1fr)] min-w-0">
              {summaryResources.preview.length === 0 ? (
                <p className="px-4 py-5 text-xs text-muted-foreground">
                  {detail.resourcesSupported
                    ? mcpText.resourcesEmptyList
                    : mcpText.resourcesNotSupported}
                </p>
              ) : (
                <div className="divide-y divide-border-subtle">
                  {summaryResources.preview.map((item) => (
                    <Link
                      key={`${item.kind}:${item.uri}`}
                      to="/ai/mcp/$serverID/resources"
                      params={{ serverID: detail.id }}
                      className="flex min-w-0 items-center gap-2.5 px-4 py-2.5 text-sm transition-colors hover:bg-hover/60 outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      {item.kind === "static" ? (
                        <FileText className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                      ) : (
                        <Layers className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                      )}
                      <span className="min-w-0 max-w-[45%] truncate font-medium text-foreground" title={item.name}>
                        {item.name}
                      </span>
                      <span className="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground" title={item.uri}>
                        {item.uri}
                      </span>
                      <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    </Link>
                  ))}
                </div>
              )}
            </div>
          </Section>
        </div>

        <aside className="grid min-w-0 gap-4">
          <Section
            title={
              <span className="inline-flex items-center gap-1.5">
                <span>{mcpText.detailReferencesTitle}</span>
                {totalReferences > 0 && (
                  <span className="font-normal tabular text-muted-foreground">
                    {totalReferences}
                  </span>
                )}
              </span>
            }
          >
            {totalReferences === 0 ? (
              <p className="text-xs text-muted-foreground">{mcpText.detailReferencesEmpty}</p>
            ) : (
              <div className="grid gap-3 text-xs">
                {detail.bots.length > 0 && (
                  <div className="grid gap-1.5">
                    <span className="font-medium text-muted-foreground">{mcpText.detailRefBots}</span>
                    <ul className="grid gap-1.5">
                      {detail.bots.map((ref) => (
                        <li key={ref.id} className="flex min-w-0 items-center justify-between gap-2">
                          <Link
                            to="/bots/$botID/mcp"
                            params={{ botID: ref.id }}
                            className="inline-flex min-w-0 items-center gap-1.5 font-medium text-foreground hover:underline"
                          >
                            <Bot className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="truncate">{ref.name}</span>
                          </Link>
                          <Badge tone="neutral" className="shrink-0">
                            {referenceScopeLabel(ref, detail.resourcesSupported)}
                          </Badge>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}

                {detail.automations.length > 0 && (
                  <div className="grid gap-1.5">
                    <span className="font-medium text-muted-foreground">
                      {mcpText.detailRefAutomations}
                    </span>
                    <ul className="grid gap-1.5">
                      {detail.automations.map((ref) => (
                        <li key={ref.id} className="flex min-w-0 items-center justify-between gap-2">
                          <Link
                            to="/automations/$automationID"
                            params={{ automationID: ref.id }}
                            className="inline-flex min-w-0 items-center gap-1.5 font-medium text-foreground hover:underline"
                          >
                            <Workflow className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="truncate">{ref.name}</span>
                          </Link>
                          <Badge tone="neutral" className="shrink-0">
                            {referenceScopeLabel(ref, detail.resourcesSupported)}
                          </Badge>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
              </div>
            )}
          </Section>

          <Section title={mcpText.detailConnectionTitle} className="min-w-0 overflow-hidden">
            <KeyValue
              stacked
              items={[
                [mcpText.detailImplementation, serverImpl],
                [
                  mcpText.detailProtocol,
                  detail.protocolVersion ? (
                    <span className="font-mono">{`Streamable HTTP · ${detail.protocolVersion}`}</span>
                  ) : (
                    "Streamable HTTP"
                  ),
                ],
                [
                  mcpText.detailTimeout,
                  formatMessage(mcpText.detailTimeoutValue, { seconds: detail.timeoutSeconds }),
                ],
                [
                  mcpText.detailLastSynced,
                  detail.lastSyncedAt ? <Timestamp value={detail.lastSyncedAt} /> : mcpText.syncStatusUnsynced,
                ],
                [
                  mcpText.fieldHeadersLabel,
                  headerEntries.length > 0 ? (
                    <ul className="grid min-w-0 gap-2 overflow-hidden">
                      {headerEntries.map(([hName, mask]) => (
                        <li key={hName} className="grid min-w-0 gap-0.5 overflow-hidden">
                          <div className="flex min-w-0 items-center justify-between gap-2">
                            <span
                              className="min-w-0 truncate font-mono text-xs text-foreground"
                              title={hName}
                            >
                              {hName}
                            </span>
                            <Badge tone="neutral" className="shrink-0">
                              {mcpText.headerSavedBadge}
                            </Badge>
                          </div>
                          <span
                            data-masked-header-display=""
                            className="min-w-0 truncate font-mono text-[11px] text-muted-foreground"
                            title={mcpText.headerSavedValueTitle}
                          >
                            {formatMaskedHeaderDisplay(mask)}
                          </span>
                        </li>
                      ))}
                    </ul>
                  ) : undefined,
                ],
              ]}
            />
          </Section>
        </aside>
      </div>
    </div>
  );
}

/**
 * MCPServerDetailPanel renders the concise /ai/mcp/$serverID overview page inside MCPServerDetailShell.
 */
export function MCPServerDetailPanel({ serverID }: { serverID: string }) {
  return (
    <MCPServerDetailShell serverID={serverID} activeTab="overview">
      {({ detail, serverMode }) => <OverviewContent detail={detail} serverMode={serverMode} />}
    </MCPServerDetailShell>
  );
}
