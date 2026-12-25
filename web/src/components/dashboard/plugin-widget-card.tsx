import { useMemo } from "react";
import { AlertCircle, Plug } from "lucide-react";
import { InlinePluginFrame, ViewErrorBoundary } from "@/components/plugins/morning-view-iframe";
import { Skeleton } from "@/components/ui/display";
import { useSession } from "@/lib/auth";
import { DEFAULT_HANDSHAKE_TIMEOUT_MS, useHostLayout, type PluginViewContext } from "@/lib/plugin-session";
import { canAccessPluginViews, isPanelMountAccepted, localizePluginTitle, useVisiblePluginCatalog } from "@/lib/plugins";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";
import type { DashboardWidget } from "./types";

function AdminOnlyPlaceholder() {
  return (
    <div data-plugin-widget-placeholder="admin-only" className="flex flex-1 flex-col items-center justify-center gap-2 rounded-control border border-dashed border-border bg-muted/20 p-4 text-center">
      <Plug className="size-4 text-muted-foreground" aria-hidden />
      <p className="text-xs text-muted-foreground">{shellText("DashboardPluginAdminOnly")}</p>
    </div>
  );
}

/** Mounts a read-only `slot: "dashboard.widget"` inline panel inside a DashboardPage card. */
export function PluginWidgetCard({
  widget,
  dashboardID,
  handshakeTimeoutMs = DEFAULT_HANDSHAKE_TIMEOUT_MS,
}: {
  widget: DashboardWidget;
  dashboardID: string;
  handshakeTimeoutMs?: number;
}) {
  const { user, isAdmin } = useSession();
  const locale = useLocale();
  const hostLayout = useHostLayout();
  const canView = canAccessPluginViews(user, isAdmin);
  const pluginCatalog = useVisiblePluginCatalog({ isAdmin, user, enabled: canView });
  const allowedTableIDs = useMemo(() => (widget.tableID ? [widget.tableID] : []), [widget.tableID]);
  const context = useMemo<PluginViewContext>(
    () => ({
      slot: "dashboard.widget",
      dashboardID,
      widgetID: widget.id,
      ...(widget.tableID ? { tableID: widget.tableID } : {}),
      ...(widget.pluginConfig ? { widgetConfig: widget.pluginConfig } : {}),
      locale,
      isAdmin,
      canWrite: false,
      layout: hostLayout,
    }),
    [dashboardID, widget.id, widget.tableID, widget.pluginConfig, locale, isAdmin, hostLayout],
  );

  if (!canView) return <AdminOnlyPlaceholder />;
  if (pluginCatalog.isLoading) {
    return (
      <div role="status" className="grid flex-1 gap-2 p-2">
        <Skeleton className="h-4 w-28" />
        <Skeleton className="h-20 w-full" />
      </div>
    );
  }

  const pkg = (pluginCatalog.data ?? []).find((item) => item.name === widget.pluginPackage);
  const panel = pkg && pkg.enabled && pkg.ui?.digest
    ? (pkg.ui.panels ?? []).find(
      (entry) => entry.id === widget.pluginPanelID && entry.slot === "dashboard.widget" && isPanelMountAccepted(pkg, entry),
    )
    : undefined;

  if (!pkg || !pkg.enabled || !pkg.ui?.digest || !panel) {
    if (!isAdmin) return <AdminOnlyPlaceholder />;
    return (
      <div data-plugin-widget-status="unavailable" className="flex flex-1 flex-col items-center justify-center gap-2 rounded-control border border-dashed border-border bg-muted/20 p-4 text-center">
        <AlertCircle className="size-4 text-warning" aria-hidden />
        <p className="text-xs text-muted-foreground">{shellText("DashboardPluginUnavailable")}</p>
        {widget.pluginPackage && <p className="font-mono text-[11px] text-faint">{widget.pluginPackage} / {widget.pluginPanelID}</p>}
      </div>
    );
  }

  const title = (widget.title ?? "").trim() || localizePluginTitle(panel.title || panel.id, panel.titles, locale);
  const ownPageIDs = (pkg.ui.pages ?? []).map((p) => p.id);

  return (
    <ViewErrorBoundary fallbackTitle={title}>
      <InlinePluginFrame
        target={{ kind: "plugin", name: pkg.name, entryID: panel.id, sha: pkg.ui.digest }}
        title={title}
        context={context}
        ownPageIDs={ownPageIDs}
        allowedTableIDs={allowedTableIDs}
        allowTableWrite={false}
        handshakeTimeoutMs={handshakeTimeoutMs}
        defaultHeight={180}
        growMode="minHeight"
        containerClassName="flex-1"
        containerDataAttr={{ "data-plugin-widget-frame": `${pkg.name}/${panel.id}` }}
      />
    </ViewErrorBoundary>
  );
}
