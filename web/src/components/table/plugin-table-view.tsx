import { useEffect, useMemo } from "react";
import { AlertCircle, Table2 } from "lucide-react";
import { ViewErrorBoundary } from "@/components/plugins/morning-view-iframe";
import { SandboxedViewRuntime } from "@/components/plugins/sandboxed-view-runtime";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/display";
import { useOptionalAdmin } from "@/lib/auth";
import { useHostLayout, type PluginViewContext, type ViewTarget } from "@/lib/plugin-session";
import { canAccessPluginViews, isPanelMountAccepted, localizePluginTitle, useCachedMePrincipal, useVisiblePluginCatalog } from "@/lib/plugins";
import type { Table, View } from "@/lib/workspace-rows";
import { useLocale } from "@/locales/runtime";
import { tableText as wt } from "@/locales/workspace";

export interface PluginTableViewProps {
  table: Table;
  view: View;
  readOnly: boolean;
  onOpenRow: (rowID: string) => void;
  onFallbackToTable: () => void;
}

/**
 * PluginTableView mounts a `slot: "table.view"` plugin panel inside the main workspace canvas
 * via SandboxedViewRuntime (backed by PluginViewPool). Eligible non-admins load workspace-visible
 * panels in read-only mode and auto-fallback when a view targets an admin-only plugin.
 */
export function PluginTableView({
  table,
  view,
  readOnly,
  onOpenRow,
  onFallbackToTable,
}: PluginTableViewProps) {
  const isAdmin = useOptionalAdmin();
  const principal = useCachedMePrincipal();
  const canView = canAccessPluginViews(principal, isAdmin);
  const locale = useLocale();
  const hostLayout = useHostLayout();
  const pluginPackage = view.view.pluginPackage ?? "";
  const pluginPanelID = view.view.pluginPanelID ?? "";
  const canWrite = isAdmin && !readOnly;

  const pluginCatalog = useVisiblePluginCatalog({ isAdmin, user: principal, enabled: canView });

  const resolved = useMemo(() => {
    if (!canView || !pluginPackage || !pluginPanelID) return null;
    const pkg = (pluginCatalog.data ?? []).find((item) => item.name === pluginPackage);
    if (!pkg || !pkg.enabled || !pkg.ui?.digest) return null;
    const panel = (pkg.ui.panels ?? []).find(
      (entry) => entry.id === pluginPanelID && entry.slot === "table.view" && isPanelMountAccepted(pkg, entry),
    );
    if (!panel) return null;
    return {
      pluginName: pkg.name,
      digest: pkg.ui.digest,
      ownPageIDs: (pkg.ui.pages ?? []).map((p) => p.id),
      title: localizePluginTitle(panel.title || panel.id, panel.titles, locale),
      panelID: panel.id,
    };
  }, [canView, pluginPackage, pluginPanelID, pluginCatalog.data, locale]);

  useEffect(() => {
    if (!isAdmin && canView && pluginCatalog.isSuccess && !resolved) {
      onFallbackToTable();
    }
  }, [isAdmin, canView, pluginCatalog.isSuccess, resolved, onFallbackToTable]);

  const target = useMemo<ViewTarget | null>(
    () => (resolved ? { kind: "plugin", name: resolved.pluginName, entryID: resolved.panelID, sha: resolved.digest } : null),
    [resolved],
  );
  const allowedTableIDs = useMemo(() => [table.id], [table.id]);
  const context = useMemo<PluginViewContext>(
    () => ({ slot: "table.view", tableID: table.id, viewID: view.view.id, locale, isAdmin, canWrite, layout: hostLayout }),
    [table.id, view.view.id, locale, isAdmin, canWrite, hostLayout],
  );

  if (!canView) return null;

  if (pluginCatalog.isLoading) {
    return (
      <div role="status" className="grid flex-1 place-items-center p-6" data-plugin-table-view="loading">
        <div className="grid w-full max-w-md gap-3">
          <Skeleton className="h-5 w-40" />
          <Skeleton className="h-32 w-full" />
        </div>
      </div>
    );
  }

  if (!resolved || !target) {
    if (!isAdmin) return null;
    return (
      <div
        role="alert"
        data-plugin-table-view="unavailable"
        className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center"
      >
        <div className="grid max-w-md gap-2 rounded-card border bg-card p-6 text-left shadow-xs">
          <div className="flex items-start gap-2.5">
            <AlertCircle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
            <div className="grid gap-1">
              <h3 className="text-sm font-semibold text-foreground">{wt("PluginViewUnavailableTitle")}</h3>
              <p className="text-xs text-muted-foreground">{wt("PluginViewUnavailableHint")}</p>
              {pluginPackage && (
                <p className="font-mono text-[11px] text-faint">
                  {pluginPackage} / {pluginPanelID}
                </p>
              )}
            </div>
          </div>
          <div className="pt-1">
            <Button type="button" size="sm" variant="outline" onClick={onFallbackToTable}>
              <Table2 className="size-3.5" aria-hidden />
              {wt("PluginViewSwitchFallback")}
            </Button>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div
      data-plugin-table-view="ready"
      data-plugin-package={resolved.pluginName}
      data-plugin-panel={resolved.panelID}
      className="flex min-h-0 flex-1 flex-col"
    >
      <ViewErrorBoundary fallbackTitle={resolved.title}>
        <SandboxedViewRuntime
          target={target}
          iframeTitle={resolved.title}
          hostLabel={resolved.title}
          context={context}
          zone="main"
          ownPageIDs={resolved.ownPageIDs}
          poolScopeKey={`table:${table.id}`}
          allowedTableIDs={allowedTableIDs}
          allowTableWrite={canWrite}
          onOpenRecord={(rowID) => onOpenRow(rowID)}
        />
      </ViewErrorBoundary>
    </div>
  );
}
