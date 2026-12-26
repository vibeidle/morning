import { AlertTriangle, ChevronRight, RotateCcw, Wrench } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { CopyButton, SearchInput, Section } from "@/components/common";
import { MCPServerDetailShell, useMCPToolOverrides } from "@/components/mcp/server-detail-shell";
import { mcpModeLabel, ToolScopeMenu } from "@/components/mcp/tool-scope-menu";
import { Button } from "@/components/ui/button";
import { Badge, Code } from "@/components/ui/display";
import { type MCPServerDetail } from "@/lib/api";
import { isMCPMode, MCP_TOOL_SNAPSHOT_LIMIT, type MCPMode } from "@/lib/mcp";
import { cn, prettyJSON } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

function ToolsSubpageContent({
  detail,
  serverMode,
  initialTool,
}: {
  detail: MCPServerDetail;
  serverMode: MCPMode;
  initialTool?: string;
}) {
  useLocale();
  const [toolSearch, setToolSearch] = useState("");
  const [overriddenOnly, setOverriddenOnly] = useState(false);
  const [expandedTools, setExpandedTools] = useState<Record<string, boolean>>(() =>
    initialTool ? { [initialTool]: true } : {},
  );

  const handledInitialToolRef = useRef<string | undefined>(undefined);

  const {
    toolOverridePending,
    handleToolOverrideChange,
    handleResetAllOverrides,
  } = useMCPToolOverrides(detail.id, detail);

  useEffect(() => {
    if (!initialTool) {
      handledInitialToolRef.current = undefined;
      return;
    }
    const targetKey = `${detail.id}:${initialTool}`;
    if (handledInitialToolRef.current === targetKey) return;
    const rows = document.querySelectorAll<HTMLElement>("[data-mcp-tool-row]");
    for (const row of rows) {
      if (row.dataset.mcpToolRow === initialTool) {
        handledInitialToolRef.current = targetKey;
        setExpandedTools((prev) => (prev[initialTool] ? prev : { ...prev, [initialTool]: true }));
        if (typeof row.scrollIntoView === "function") {
          row.scrollIntoView({ block: "nearest" });
        }
        break;
      }
    }
  }, [detail.id, initialTool, detail.tools]);

  const liveToolNames = useMemo(
    () => new Set((detail.tools ?? []).map((t) => t.name)),
    [detail.tools],
  );

  const orphanedOverrides = useMemo(() => {
    if (!detail.toolModes) return [];
    return Object.entries(detail.toolModes)
      .filter(([name]) => !liveToolNames.has(name))
      .sort(([a], [b]) => a.localeCompare(b));
  }, [detail.toolModes, liveToolNames]);

  const overrideEntriesCount = useMemo(
    () => Object.keys(detail.toolModes ?? {}).length,
    [detail.toolModes],
  );

  useEffect(() => {
    if (overrideEntriesCount === 0 && overriddenOnly) {
      setOverriddenOnly(false);
    }
  }, [overrideEntriesCount, overriddenOnly]);

  const effectiveOverriddenOnly = overriddenOnly && overrideEntriesCount > 0;

  const filteredTools = useMemo(() => {
    const tools = detail.tools ?? [];
    const overrides = detail.toolModes ?? {};
    const q = toolSearch.trim().toLowerCase();
    return tools.filter((tool) => {
      if (effectiveOverriddenOnly && !Object.hasOwn(overrides, tool.name)) return false;
      if (!q) return true;
      const canonical = `mcp.${detail.slug}.${tool.name}`.toLowerCase();
      return (
        tool.name.toLowerCase().includes(q) ||
        canonical.includes(q) ||
        (tool.title ?? "").toLowerCase().includes(q) ||
        (tool.description ?? "").toLowerCase().includes(q)
      );
    });
  }, [detail.tools, detail.toolModes, detail.slug, toolSearch, effectiveOverriddenOnly]);

  const toggleExpanded = (name: string) => {
    setExpandedTools((prev) => ({ ...prev, [name]: !prev[name] }));
  };

  return (
    <Section
      title={
        <span className="inline-flex items-center gap-1.5">
          <span>{mcpText.toolsSectionTitle}</span>
          <span className="font-normal tabular text-muted-foreground">{detail.tools.length}</span>
        </span>
      }
      className="overflow-hidden"
    >
      <div className="-m-4 grid min-w-0">
        <div className="flex flex-wrap items-center gap-2 border-b border-border-subtle px-4 py-2.5">
          <SearchInput
            value={toolSearch}
            onChange={setToolSearch}
            placeholder={mcpText.toolsSearchPlaceholder}
            delay={100}
            className="min-w-44 flex-1 max-w-xs"
          />
          {overrideEntriesCount > 0 ? (
            <>
              <button
                type="button"
                aria-pressed={effectiveOverriddenOnly}
                onClick={() => setOverriddenOnly((prev) => !prev)}
                className={cn(
                  "inline-flex h-7 items-center rounded-control border px-2.5 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  effectiveOverriddenOnly
                    ? "border-foreground/20 bg-hover font-medium text-foreground"
                    : "border-border text-muted-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                {formatMessage(mcpText.toolsOverriddenFilter, { count: overrideEntriesCount })}
              </button>
              <Button
                type="button"
                size="sm"
                variant="ghost"
                disabled={toolOverridePending}
                className="ml-auto"
                onClick={handleResetAllOverrides}
              >
                <RotateCcw className="size-3.5" aria-hidden />
                {mcpText.toolsResetAllOverrides}
              </Button>
            </>
          ) : (
            <span className="text-xs text-muted-foreground">{mcpText.toolsAllInherited}</span>
          )}
        </div>

        {detail.tools.length >= MCP_TOOL_SNAPSHOT_LIMIT && (
          <div
            role="status"
            className="flex items-center gap-2 border-b border-border-subtle bg-warning-soft/70 px-4 py-2 text-xs text-warning"
          >
            <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
            <span>{mcpText.syncTruncatedToolsNotice}</span>
          </div>
        )}

        {filteredTools.length === 0 ? (
          <div className="flex items-center gap-2 px-4 py-8 text-xs text-muted-foreground">
            <Wrench className="size-4 shrink-0" aria-hidden />
            <span>{detail.tools.length === 0 ? mcpText.toolsEmpty : mcpText.toolsNoMatch}</span>
          </div>
        ) : (
          <div className="divide-y divide-border-subtle">
            {filteredTools.map((tool) => {
              const rawOverride = detail.toolModes?.[tool.name] ?? tool.overrideMode;
              const overrideMode: MCPMode | undefined = isMCPMode(rawOverride)
                ? rawOverride
                : undefined;
              const canonicalName = `mcp.${detail.slug}.${tool.name}`;
              const isOpen = Boolean(expandedTools[tool.name]);
              const hasSchema = Boolean(tool.inputSchema && Object.keys(tool.inputSchema).length > 0);

              return (
                <div
                  key={tool.name}
                  data-mcp-tool-row={tool.name}
                  className="grid min-w-0"
                >
                  <div className="flex min-w-0 items-center gap-2 pr-3">
                    <button
                      type="button"
                      aria-expanded={isOpen}
                      data-mcp-tool-toggle={tool.name}
                      onClick={() => toggleExpanded(tool.name)}
                      className="flex min-w-0 flex-1 items-center gap-2 py-2.5 pl-4 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      <ChevronRight
                        className={cn(
                          "size-3.5 shrink-0 text-muted-foreground transition-transform",
                          isOpen && "rotate-90",
                        )}
                        aria-hidden
                      />
                      <span className="grid min-w-0 flex-1 gap-0.5">
                        <span className="flex min-w-0 items-center gap-2">
                          <span className="truncate font-mono text-sm font-medium text-foreground">
                            {tool.name}
                          </span>
                          {tool.title && tool.title !== tool.name && (
                            <span className="truncate text-xs text-muted-foreground">
                              {tool.title}
                            </span>
                          )}
                          {tool.readOnlyHint && (
                            <Badge tone="outline" className="shrink-0">
                              {mcpText.toolReadOnlyBadge}
                            </Badge>
                          )}
                        </span>
                        {!isOpen && tool.description && (
                          <span className="truncate text-xs text-muted-foreground">
                            {tool.description}
                          </span>
                        )}
                      </span>
                    </button>

                    <ToolScopeMenu
                      toolName={tool.name}
                      serverMode={serverMode}
                      overrideMode={overrideMode}
                      disabled={toolOverridePending}
                      onChange={(next) => handleToolOverrideChange(tool.name, next)}
                    />
                  </div>

                  {isOpen && (
                    <div
                      data-mcp-tool-details={tool.name}
                      className="grid min-w-0 gap-2.5 pr-4 pb-3.5 pl-9"
                    >
                      <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-xs">
                        <span className="text-muted-foreground">{mcpText.toolCanonicalNameLabel}</span>
                        <code className="rounded-chip bg-muted px-1.5 py-0.5 font-mono text-xs text-foreground break-all">
                          {canonicalName}
                        </code>
                        <CopyButton
                          value={canonicalName}
                          label={mcpText.toolCopyCanonicalName}
                          className="size-6 shrink-0"
                        />
                      </div>

                      {tool.description && (
                        <p className="max-h-60 overflow-auto rounded-control bg-muted/30 px-3 py-2 text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere text-foreground">
                          {tool.description}
                        </p>
                      )}

                      {hasSchema && (
                        <details className="min-w-0 text-xs">
                          <summary className="w-fit cursor-pointer text-muted-foreground hover:text-foreground">
                            inputSchema
                          </summary>
                          <Code className="mt-1.5 max-h-60">{prettyJSON(tool.inputSchema)}</Code>
                        </details>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}

        {orphanedOverrides.length > 0 && (
          <div
            data-mcp-orphaned-overrides=""
            className="grid gap-2 border-t border-border bg-muted/20 px-4 py-3"
          >
            <div className="grid gap-0.5">
              <h3 className="text-xs font-semibold text-foreground">
                {mcpText.toolsStaleOverridesTitle}
              </h3>
              <p className="text-xs text-muted-foreground">{mcpText.toolsStaleOverridesDesc}</p>
            </div>
            <ul className="grid gap-1.5">
              {orphanedOverrides.map(([toolName, overrideVal]) => (
                <li
                  key={toolName}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-border-subtle bg-background px-3 py-1.5 text-xs"
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="truncate font-mono text-foreground">{toolName}</span>
                    <Badge tone="outline">
                      {isMCPMode(overrideVal) ? mcpModeLabel(overrideVal) : overrideVal}
                    </Badge>
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    disabled={toolOverridePending}
                    onClick={() => handleToolOverrideChange(toolName, undefined)}
                  >
                    {mcpText.toolsRemoveOverride}
                  </Button>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </Section>
  );
}

/**
 * MCPServerToolsPanel renders the dedicated /ai/mcp/$serverID/tools subpage inside MCPServerDetailShell.
 */
export function MCPServerToolsPanel({
  serverID,
  initialTool,
}: {
  serverID: string;
  initialTool?: string;
}) {
  return (
    <MCPServerDetailShell serverID={serverID} activeTab="tools">
      {({ detail, serverMode }) => (
        <ToolsSubpageContent detail={detail} serverMode={serverMode} initialTool={initialTool} />
      )}
    </MCPServerDetailShell>
  );
}
