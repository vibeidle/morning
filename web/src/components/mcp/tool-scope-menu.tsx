import { ChevronDown } from "lucide-react";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { isMCPMode, type MCPMode } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

/** mcpModeLabel returns the localized display name for an MCP availability mode. */
export function mcpModeLabel(mode: MCPMode): string {
  if (mode === "enabled") return mcpText.modeOn;
  if (mode === "disabled") return mcpText.modeOff;
  return mcpText.modeOnDemand;
}

export interface ToolScopeMenuProps {
  toolName: string;
  serverMode: MCPMode;
  overrideMode?: MCPMode;
  disabled?: boolean;
  onChange: (nextOverride: MCPMode | undefined) => void;
}

/**
 * ToolScopeMenu renders the per-tool availability selector (Inherit / On / On demand / Off)
 * with muted inherited styling, bordered override styling, and paused line-through display
 * when the parent server is turned off.
 */
export function ToolScopeMenu({
  toolName,
  serverMode,
  overrideMode,
  disabled = false,
  onChange,
}: ToolScopeMenuProps) {
  useLocale();
  const isOverridden = overrideMode !== undefined;
  const isPausedByServer = serverMode === "disabled" && isOverridden;
  const serverModeText = mcpModeLabel(serverMode);
  const triggerLabel = isOverridden
    ? mcpModeLabel(overrideMode)
    : formatMessage(mcpText.toolScopeInherit, { mode: serverModeText });
  const radioValue = overrideMode ?? "inherit";

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          disabled={disabled}
          aria-label={`${toolName} · ${mcpText.toolAvailability}: ${triggerLabel}`}
          title={isPausedByServer ? mcpText.toolsServerOffOverridesKept : triggerLabel}
          data-tool-scope-trigger={toolName}
          data-overridden={isOverridden ? "true" : "false"}
          data-paused={isPausedByServer ? "true" : "false"}
          className={cn(
            "inline-flex h-7 min-w-[104px] max-w-[164px] shrink-0 items-center justify-between gap-1.5 rounded-control px-2.5 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50",
            isOverridden
              ? isPausedByServer
                ? "border border-dashed border-border bg-muted/40 text-muted-foreground hover:bg-hover"
                : "border border-border bg-background font-medium text-foreground hover:bg-hover"
              : "border border-transparent text-muted-foreground hover:border-border-subtle hover:bg-hover hover:text-foreground",
          )}
        >
          <span className={cn("truncate", isPausedByServer && "line-through")}>
            {triggerLabel}
          </span>
          <ChevronDown className="size-3 shrink-0 opacity-70" aria-hidden />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-[252px] p-1">
        <DropdownMenuRadioGroup
          value={radioValue}
          onValueChange={(next) => {
            if (next === "inherit") {
              if (overrideMode !== undefined) onChange(undefined);
              return;
            }
            if (isMCPMode(next) && next !== overrideMode) {
              onChange(next);
            }
          }}
        >
          <DropdownMenuRadioItem value="inherit" className="items-start py-1.5">
            <span className="grid gap-0.5">
              <span className="text-xs font-medium text-foreground">
                {formatMessage(mcpText.toolScopeInheritOption, { mode: serverModeText })}
              </span>
              <span className="text-[11px] leading-snug text-muted-foreground">
                {mcpText.toolScopeInheritDesc}
              </span>
            </span>
          </DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="enabled" className="items-start py-1.5">
            <span className="grid gap-0.5">
              <span className="text-xs font-medium text-foreground">{mcpText.modeOn}</span>
              <span className="text-[11px] leading-snug text-muted-foreground">
                {mcpText.toolScopeOnDesc}
              </span>
            </span>
          </DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="on_demand" className="items-start py-1.5">
            <span className="grid gap-0.5">
              <span className="text-xs font-medium text-foreground">{mcpText.modeOnDemand}</span>
              <span className="text-[11px] leading-snug text-muted-foreground">
                {mcpText.toolScopeOnDemandDesc}
              </span>
            </span>
          </DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="disabled" className="items-start py-1.5">
            <span className="grid gap-0.5">
              <span className="text-xs font-medium text-foreground">{mcpText.modeOff}</span>
              <span className="text-[11px] leading-snug text-muted-foreground">
                {mcpText.toolScopeOffDesc}
              </span>
            </span>
          </DropdownMenuRadioItem>
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
