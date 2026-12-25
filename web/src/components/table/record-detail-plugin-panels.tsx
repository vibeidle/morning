import { useContext, useMemo } from "react";
import { QueryClientContext } from "@tanstack/react-query";
import { InlinePluginCard } from "@/components/plugins/morning-view-iframe";
import type { Schemas } from "@/lib/api";
import { useOptionalAdmin } from "@/lib/auth";
import { DEFAULT_HANDSHAKE_TIMEOUT_MS, useHostLayout, type PluginViewContext } from "@/lib/plugin-session";
import { canAccessPluginViews, isPanelMountAccepted, localizePluginTitle, useCachedMePrincipal, useVisiblePluginCatalog } from "@/lib/plugins";
import { useLocale } from "@/locales/runtime";
import { tableText as wt } from "@/locales/workspace";

interface ResolvedRecordPanel {
  key: string;
  pluginName: string;
  digest: string;
  ownPageIDs: string[];
  panel: Schemas["http.PluginUIPanelResp"];
  title: string;
}

function RecordDetailPluginPanelsInner({
  tableID, rowID, readOnly, onOpenRow, handshakeTimeoutMs = DEFAULT_HANDSHAKE_TIMEOUT_MS,
}: {
  tableID: string;
  rowID: string;
  readOnly: boolean;
  onOpenRow?: (rowID: string) => void;
  handshakeTimeoutMs?: number;
}) {
  const isAdmin = useOptionalAdmin();
  const principal = useCachedMePrincipal();
  const canView = canAccessPluginViews(principal, isAdmin);
  const canWrite = isAdmin && !readOnly;
  const locale = useLocale();
  const hostLayout = useHostLayout();
  const pluginCatalog = useVisiblePluginCatalog({ isAdmin, user: principal, enabled: canView });

  const panels = useMemo<ResolvedRecordPanel[]>(() => {
    if (!canView) return [];
    const list: ResolvedRecordPanel[] = [];
    for (const pkg of pluginCatalog.data ?? []) {
      if (!pkg.enabled || !pkg.ui?.digest) continue;
      const ownPageIDs = (pkg.ui.pages ?? []).map((p) => p.id);
      for (const panel of pkg.ui.panels ?? []) {
        if (panel.slot !== "record.detail" || !isPanelMountAccepted(pkg, panel)) continue;
        list.push({ key: `${pkg.name}:${panel.id}`, pluginName: pkg.name, digest: pkg.ui.digest, ownPageIDs, panel, title: localizePluginTitle(panel.title || panel.id, panel.titles, locale) });
      }
    }
    return list;
  }, [canView, pluginCatalog.data, locale]);

  const allowedTableIDs = useMemo(() => [tableID], [tableID]);
  const context = useMemo<PluginViewContext>(
    () => ({ slot: "record.detail", tableID, rowID, locale, isAdmin, canWrite, layout: hostLayout }),
    [tableID, rowID, locale, isAdmin, canWrite, hostLayout],
  );

  if (!canView || panels.length === 0) return null;

  return (
    <section data-record-plugin-panels="true" aria-label={wt("RecordPluginPanels")} className="mt-5 grid gap-3 border-t pt-4">
      <h4 className="px-1.5 text-xs font-semibold uppercase tracking-wide text-muted-foreground">{wt("RecordPluginPanels")}</h4>
      {panels.map((item) => (
        <InlinePluginCard
          key={item.key}
          title={item.title}
          icon={item.panel.icon}
          sectionDataAttr={{ "data-record-detail-panel": item.key }}
          frameProps={{
            target: { kind: "plugin", name: item.pluginName, entryID: item.panel.id, sha: item.digest },
            title: item.title,
            context,
            ownPageIDs: item.ownPageIDs,
            allowedTableIDs,
            allowTableWrite: canWrite,
            onOpenRecord: onOpenRow ? (nextRowID) => onOpenRow(nextRowID) : undefined,
            handshakeTimeoutMs,
            defaultHeight: 160,
            containerDataAttr: { "data-record-detail-frame-container": item.key },
          }}
        />
      ))}
    </section>
  );
}

/** Mounts visible enabled `slot: "record.detail"` plugin panels inline inside RecordOpenPage. */
export function RecordDetailPluginPanels(props: {
  tableID: string;
  rowID: string;
  readOnly: boolean;
  onOpenRow?: (rowID: string) => void;
  handshakeTimeoutMs?: number;
}) {
  return useContext(QueryClientContext) ? <RecordDetailPluginPanelsInner {...props} /> : null;
}
