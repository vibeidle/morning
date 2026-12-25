import { Link } from "@tanstack/react-router";
import { Badge, EmptyState, LoadError, Skeleton } from "@/components/ui/display";
import type { Schemas } from "@/lib/api";
import { STANDARD_CHANNEL_TOOLS } from "@/lib/channels";
import { cn } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { useLocale } from "@/locales/runtime";

type ChannelTool = Schemas["http.ChannelToolSpecResp"];

/** ChannelToolsList renders extension and standard protocol tools grouped as direct links for the tools sidebar and narrow canvas fallback. */
export function ChannelToolsList({
  channelID,
  online,
  tools,
  toolsError,
  isPending,
  error,
  onRetry,
  selectedTool,
  onNavigate,
  variant = "sidebar",
}: {
  channelID: string;
  online: boolean;
  tools?: ChannelTool[];
  toolsError?: string;
  isPending: boolean;
  error?: unknown;
  onRetry: () => void;
  selectedTool?: string;
  onNavigate?: () => void;
  variant?: "sidebar" | "canvas";
}) {
  useLocale();
  const items = tools ?? [];
  const extensionTools = items.filter((item) => !STANDARD_CHANNEL_TOOLS.has(item.name ?? ""));
  const standardTools = items.filter((item) => STANDARD_CHANNEL_TOOLS.has(item.name ?? ""));

  if (isPending) {
    return (
      <div className="grid gap-2 p-3">
        <Skeleton className="h-8" />
        <Skeleton className="h-8" />
        <Skeleton className="h-8" />
      </div>
    );
  }
  if (error) {
    return (
      <div className="p-3">
        <LoadError resource="tools" error={error} onRetry={onRetry} />
      </div>
    );
  }
  if (!items.length) {
    if (!online) {
      return (
        <div className="p-3">
          <EmptyState title={channelsText.channelOffline} description={channelsText.toolsShowWhileTheAccountIsOnline} />
        </div>
      );
    }
    return (
      <div className="p-3">
        <EmptyState
          title={toolsError ? channelsText.invalidToolDeclaration : channelsText.thisAccountHasNoAvailableTools}
          description={toolsError}
        />
      </div>
    );
  }

  const renderGroup = (title: string, group: ChannelTool[]) => (
    <div className="grid gap-1">
      <div className={cn("text-[11px] font-medium text-faint", variant === "sidebar" ? "px-2 pt-2 pb-0.5" : "px-1 pt-1")}>
        {title}
      </div>
      <ul className={cn(variant === "canvas" ? "divide-y rounded-card border bg-card" : "grid gap-0.5 px-1")}>
        {group.map((item) => {
          const name = item.name ?? "";
          const active = selectedTool === name;
          return (
            <li key={name}>
              <Link
                to="/channels/$channelID/tools"
                params={{ channelID }}
                search={{ tool: name }}
                onClick={onNavigate}
                aria-current={active ? "page" : undefined}
                className={cn(
                  "flex items-center justify-between gap-2 transition-colors",
                  variant === "sidebar"
                    ? cn("rounded-control px-2 py-1.5 text-xs", active ? "bg-selected font-medium text-foreground" : "text-muted-foreground hover:bg-hover hover:text-foreground")
                    : cn("px-4 py-3 text-sm hover:bg-hover/60", active && "bg-selected/60"),
                )}
              >
                <div className="min-w-0 flex-1">
                  <span className="block truncate font-mono">{name}</span>
                  {variant === "canvas" && item.description && (
                    <p data-locale-data className="mt-0.5 line-clamp-2 text-xs text-muted-foreground">{item.description}</p>
                  )}
                </div>
                <Badge className="shrink-0">{item.readOnly ? channelsText.readOnly : channelsText.writable}</Badge>
              </Link>
            </li>
          );
        })}
      </ul>
    </div>
  );

  return (
    <nav aria-label={channelsText.tools} className={cn("min-h-0 flex-1 overflow-y-auto", variant === "sidebar" ? "py-1.5" : "grid gap-4")}>
      {!online && variant === "sidebar" && (
        <div className="px-2 pb-1">
          <Badge tone="neutral">{channelsText.channelOffline}</Badge>
        </div>
      )}
      {extensionTools.length > 0 && renderGroup(channelsText.extensionTools, extensionTools)}
      {standardTools.length > 0 && renderGroup(channelsText.standardTools, standardTools)}
    </nav>
  );
}
