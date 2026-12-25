import { useMemo, useRef } from "react";
import { InlinePluginCard } from "@/components/plugins/morning-view-iframe";
import type { Schemas } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { DEFAULT_HANDSHAKE_TIMEOUT_MS, useHostLayout, type PluginViewContext, type PluginViewEntitySource } from "@/lib/plugin-session";
import { canAccessPluginViews, isPanelMountAccepted, localizePluginTitle, matchesChannelType, useVisiblePluginCatalog } from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

export { PanelErrorBoundary } from "@/components/plugins/morning-view-iframe";

interface ResolvedEntityPanel {
  key: string;
  pluginName: string;
  digest: string;
  ownPageIDs: string[];
  panel: Schemas["http.PluginUIPanelResp"];
  title: string;
}

/** Renders inline `entity.detail` plugin panels (all enabled for admins; workspace-visible for eligible non-admins). */
export function EntityDetailPanels({
  identityURI,
  source,
  channelID,
  channelType,
  handshakeTimeoutMs = DEFAULT_HANDSHAKE_TIMEOUT_MS,
}: {
  identityURI?: string;
  source?: PluginViewEntitySource;
  channelID?: string;
  channelType?: string;
  handshakeTimeoutMs?: number;
}) {
  const locale = useLocale();
  const hostLayout = useHostLayout();
  const { user, isAdmin } = useSession();
  const hasTarget = Boolean(identityURI || source);
  const canView = canAccessPluginViews(user, isAdmin);
  const pluginCatalog = useVisiblePluginCatalog({ isAdmin, user, enabled: hasTarget && canView });

  const revisionRef = useRef(0);
  const prevKeyRef = useRef("");
  const currentKey = `${identityURI ?? ""}|${channelID ?? ""}|${channelType ?? ""}|${source?.channelID ?? ""}|${source?.kind ?? ""}|${source?.contactID ?? ""}|${source?.groupID ?? ""}`;
  if (prevKeyRef.current !== currentKey) {
    prevKeyRef.current = currentKey;
    revisionRef.current += 1;
  }
  const contextRevision = revisionRef.current;

  const panels = useMemo<ResolvedEntityPanel[]>(() => {
    if (!canView || !hasTarget || !pluginCatalog.data) return [];
    const out: ResolvedEntityPanel[] = [];
    for (const pkg of pluginCatalog.data) {
      if (!pkg.enabled || !pkg.ui?.digest || !pkg.ui.panels?.length) continue;
      const ownPageIDs = (pkg.ui.pages ?? []).map((p) => p.id);
      for (const panel of pkg.ui.panels) {
        if (panel.slot !== "entity.detail" || !isPanelMountAccepted(pkg, panel) || !matchesChannelType(panel.channelTypes, channelType)) continue;
        out.push({ key: `${pkg.name}/${panel.id}`, pluginName: pkg.name, digest: pkg.ui.digest, ownPageIDs, panel, title: localizePluginTitle(panel.title, panel.titles, locale) });
      }
    }
    return out;
  }, [canView, hasTarget, pluginCatalog.data, channelType, locale]);

  const context = useMemo<PluginViewContext>(
    () => ({
      slot: "entity.detail",
      ...(identityURI ? { identityURI } : {}),
      ...(source ? { source } : {}),
      ...(channelID ? { channelID } : {}),
      ...(channelType ? { channelType } : {}),
      locale, isAdmin, contextRevision, layout: hostLayout,
    }),
    [identityURI, source, channelID, channelType, locale, isAdmin, contextRevision, hostLayout],
  );

  if (!canView || !hasTarget || panels.length === 0) return null;

  return (
    <div className="space-y-3 border-t pt-4" data-entity-detail-panels="">
      {panels.map((item) => (
        <InlinePluginCard
          key={item.key}
          title={item.title}
          icon={item.panel.icon}
          sectionDataAttr={{ "data-entity-detail-panel": item.key }}
          frameProps={{
            target: { kind: "plugin", name: item.pluginName, entryID: item.panel.id, sha: item.digest },
            title: item.title,
            iframeTitle: formatMessage(pt("ViewTitle"), { name: item.title }),
            context,
            ownPageIDs: item.ownPageIDs,
            handshakeTimeoutMs,
            defaultHeight: 160,
            containerDataAttr: { "data-entity-detail-frame-container": item.key },
            iframeClassName: "bg-transparent",
          }}
        />
      ))}
    </div>
  );
}
