import { useContext, useMemo, useState } from "react";
import { QueryClientContext, useQueryClient } from "@tanstack/react-query";
import * as TanStackRouter from "@tanstack/react-router";
import { Loader2, Puzzle } from "lucide-react";
import { toast } from "sonner";
import { InlinePluginFrame, ViewErrorBoundary } from "@/components/plugins/morning-view-iframe";
import { PluginIcon } from "@/components/plugins/plugin-icon";
import { tableKeys } from "@/components/table/window";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { useOptionalAdmin } from "@/lib/auth";
import {
  DEFAULT_HANDSHAKE_TIMEOUT_MS,
  useHostLayout,
  type PluginViewContext,
  type ViewTarget,
} from "@/lib/plugin-session";
import { canAccessPluginViews, isActionMountAccepted, localizePluginTitle, useCachedMePrincipal, useVisiblePluginCatalog } from "@/lib/plugins";
import { useLocale } from "@/locales/runtime";
import { tableText as wt } from "@/locales/workspace";

export type DatabaseActionPlacement = "table.toolbar" | "row.menu" | "record.header";

export interface ResolvedTablePluginAction {
  key: string;
  pluginName: string;
  digest: string;
  ownPageIDs: string[];
  action: Schemas["http.PluginUIActionResp"];
  title: string;
  openTargetKind?: "page" | "panel";
  openTargetSlot?: string;
}

export interface ActivePluginActionDialog {
  item: ResolvedTablePluginAction;
  tableID: string;
  viewID?: string;
  rowID?: string;
  readOnly: boolean;
}

type OptionalRouter = { navigate?: (opts: { to: string; params?: Record<string, string> }) => unknown };

function useOptionalActionRouter(): OptionalRouter | undefined {
  try {
    const hook = (TanStackRouter as Record<string, unknown>).useRouter;
    if (typeof hook === "function") return (hook as (opts?: { warn?: boolean }) => OptionalRouter | undefined)({ warn: false });
  } catch {
    return undefined;
  }
  return undefined;
}

/**
 * useTablePluginActions queries visible enabled plugins for database-scoped `ui.actions[]`.
 * Admins query management list; eligible non-admins query GET /api/v1/views/plugins.
 */
export function useTablePluginActions(placement: DatabaseActionPlacement): ResolvedTablePluginAction[] {
  const isAdmin = useOptionalAdmin();
  const principal = useCachedMePrincipal();
  const canView = canAccessPluginViews(principal, isAdmin);
  const locale = useLocale();
  const pluginCatalog = useVisiblePluginCatalog({ isAdmin, user: principal, enabled: canView });

  return useMemo(() => {
    if (!canView) return [];
    const list: ResolvedTablePluginAction[] = [];
    for (const pkg of pluginCatalog.data ?? []) {
      if (!pkg.enabled || !pkg.ui) continue;
      const digest = pkg.ui.digest ?? "";
      const ownPageIDs = (pkg.ui.pages ?? []).map((p) => p.id);
      const pageIDs = new Set(ownPageIDs);
      const panelByID = new Map((pkg.ui.panels ?? []).map((p) => [p.id, p]));
      for (const action of pkg.ui.actions ?? []) {
        if (action.placement !== placement || !isActionMountAccepted(pkg, action)) continue;
        let openTargetKind: "page" | "panel" | undefined;
        let openTargetSlot: string | undefined;
        if (action.open) {
          if (pageIDs.has(action.open)) {
            openTargetKind = "page";
          } else {
            const panel = panelByID.get(action.open);
            if (!panel || !digest) continue;
            openTargetKind = "panel";
            openTargetSlot = panel.slot;
          }
        } else if (!action.run) {
          continue;
        }
        list.push({
          key: `${pkg.name}:${action.id}`,
          pluginName: pkg.name,
          digest,
          ownPageIDs,
          action,
          title: localizePluginTitle(action.title || action.id, action.titles, locale),
          openTargetKind,
          openTargetSlot,
        });
      }
    }
    return list;
  }, [canView, pluginCatalog.data, placement, locale]);
}

function PluginActionPanelFrame({
  active,
  onOpenRow,
  handshakeTimeoutMs = DEFAULT_HANDSHAKE_TIMEOUT_MS,
}: {
  active: ActivePluginActionDialog;
  onOpenRow?: (rowID: string) => void;
  handshakeTimeoutMs?: number;
}) {
  const isAdmin = useOptionalAdmin();
  const locale = useLocale();
  const hostLayout = useHostLayout();
  const entryID = active.item.action.open ?? "";
  const canWrite = isAdmin && !active.readOnly;

  const target = useMemo<ViewTarget>(
    () => ({ kind: "plugin", name: active.item.pluginName, entryID, sha: active.item.digest }),
    [active.item.pluginName, entryID, active.item.digest],
  );
  const allowedTableIDs = useMemo(() => [active.tableID], [active.tableID]);
  const context = useMemo<PluginViewContext>(() => {
    if (active.rowID && active.item.openTargetSlot === "record.detail") {
      return { slot: "record.detail", tableID: active.tableID, rowID: active.rowID, locale, isAdmin, canWrite, layout: hostLayout };
    }
    return {
      slot: "table.view",
      tableID: active.tableID,
      viewID: active.viewID ?? "",
      ...(active.rowID ? { rowID: active.rowID } : {}),
      locale,
      isAdmin,
      canWrite,
      layout: hostLayout,
    };
  }, [active.item.openTargetSlot, active.tableID, active.viewID, active.rowID, isAdmin, canWrite, locale, hostLayout]);

  return (
    <div className="max-h-[75vh] overflow-y-auto">
      <InlinePluginFrame
        target={target}
        title={active.item.title}
        context={context}
        ownPageIDs={active.item.ownPageIDs}
        allowedTableIDs={allowedTableIDs}
        allowTableWrite={canWrite}
        onOpenRecord={onOpenRow ? (rowID) => onOpenRow(rowID) : undefined}
        handshakeTimeoutMs={handshakeTimeoutMs}
        defaultHeight={360}
        containerDataAttr={{ "data-plugin-action-panel": `${active.item.pluginName}/${entryID}` }}
      />
    </div>
  );
}

export function PluginActionPanelDialog({
  active,
  onClose,
  onOpenRow,
}: {
  active: ActivePluginActionDialog | null;
  onClose: () => void;
  onOpenRow?: (rowID: string) => void;
}) {
  if (!active) return null;
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
      <DialogContent className="max-w-2xl rounded-dialog" closeLabel={wt("Close")}>
        <DialogHeader title={active.item.title} />
        <ViewErrorBoundary fallbackTitle={active.item.title}>
          <PluginActionPanelFrame active={active} onOpenRow={onOpenRow} />
        </ViewErrorBoundary>
      </DialogContent>
    </Dialog>
  );
}

export function useExecuteTablePluginAction(onOpenPanel: (active: ActivePluginActionDialog) => void) {
  const router = useOptionalActionRouter();
  const queryClient = useQueryClient();
  const [busyKey, setBusyKey] = useState<string | null>(null);

  async function trigger(
    item: ResolvedTablePluginAction,
    ctx: { tableID: string; viewID?: string; rowID?: string; readOnly: boolean },
  ) {
    if (item.action.open) {
      if (item.openTargetKind === "page") {
        void router?.navigate?.({ to: "/plugins/$pluginName/$pageID", params: { pluginName: item.pluginName, pageID: item.action.open } });
        return;
      }
      onOpenPanel({ item, tableID: ctx.tableID, viewID: ctx.viewID, rowID: ctx.rowID, readOnly: ctx.readOnly });
      return;
    }
    if (!item.action.run || busyKey === item.key) return;
    setBusyKey(item.key);
    try {
      await unwrap(
        client.POST("/api/v1/views/plugin/{name}/call", {
          params: { path: { name: item.pluginName } },
          body: {
            name: item.action.run,
            args: { tableID: ctx.tableID, ...(ctx.viewID ? { viewID: ctx.viewID } : {}), ...(ctx.rowID ? { rowID: ctx.rowID } : {}) },
          },
        }),
      );
      toast.success(`${item.title}: ${wt("PluginActionRunSucceeded")}`);
      void queryClient.invalidateQueries({ queryKey: tableKeys.all(ctx.tableID) });
    } catch (err) {
      toast.error(`${item.title}: ${errorMessage(err) || wt("PluginActionRunFailed")}`);
    } finally {
      setBusyKey((cur) => (cur === item.key ? null : cur));
    }
  }

  return { trigger, busyKey };
}

export function TableToolbarPluginActions({
  tableID,
  viewID,
  readOnly,
  onOpenRow,
}: {
  tableID: string;
  viewID: string;
  readOnly: boolean;
  onOpenRow?: (rowID: string) => void;
}) {
  const actions = useTablePluginActions("table.toolbar");
  const [dialog, setDialog] = useState<ActivePluginActionDialog | null>(null);
  const { trigger, busyKey } = useExecuteTablePluginAction(setDialog);

  if (actions.length === 0) return null;

  if (actions.length === 1) {
    const item = actions[0];
    const busy = busyKey === item.key;
    return (
      <>
        <div className="flex shrink-0 items-center" data-plugin-actions="table.toolbar">
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={item.title}
            title={item.title}
            className="size-6 text-muted-foreground hover:text-foreground"
            disabled={busy}
            onClick={() => void trigger(item, { tableID, viewID, readOnly })}
          >
            {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <PluginIcon icon={item.action.icon} className="size-3.5" />}
          </Button>
        </div>
        <PluginActionPanelDialog active={dialog} onClose={() => setDialog(null)} onOpenRow={onOpenRow} />
      </>
    );
  }

  return (
    <>
      <div className="flex shrink-0 items-center" data-plugin-actions="table.toolbar">
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={wt("PluginActionsSection")}
              title={wt("PluginActionsSection")}
              className="size-6 text-muted-foreground hover:text-foreground"
              disabled={busyKey !== null}
            >
              {busyKey !== null ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Puzzle className="size-3.5" aria-hidden />}
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuLabel>{wt("PluginActionsSection")}</DropdownMenuLabel>
            {actions.map((item) => (
              <DropdownMenuItem key={item.key} disabled={busyKey === item.key} onSelect={() => void trigger(item, { tableID, viewID, readOnly })}>
                <PluginIcon icon={item.action.icon} className="size-3.5 shrink-0" />
                <span>{item.title}</span>
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <PluginActionPanelDialog active={dialog} onClose={() => setDialog(null)} onOpenRow={onOpenRow} />
    </>
  );
}

export function RowMenuPluginActionItems({
  tableID,
  viewID,
  rowID,
  readOnly,
  onOpenPanel,
}: {
  tableID: string;
  viewID: string;
  rowID: string;
  readOnly: boolean;
  onOpenPanel: (active: ActivePluginActionDialog) => void;
}) {
  const actions = useTablePluginActions("row.menu");
  const { trigger, busyKey } = useExecuteTablePluginAction(onOpenPanel);

  if (actions.length === 0) return null;

  return (
    <>
      <DropdownMenuSeparator />
      <DropdownMenuLabel>{wt("PluginActionsSection")}</DropdownMenuLabel>
      {actions.map((item) => (
        <DropdownMenuItem key={item.key} disabled={busyKey === item.key} onSelect={() => void trigger(item, { tableID, viewID, rowID, readOnly })}>
          <PluginIcon icon={item.action.icon} className="size-3.5 shrink-0" />
          <span>{item.title}</span>
        </DropdownMenuItem>
      ))}
    </>
  );
}

function RecordHeaderPluginActionsInner({
  tableID,
  viewID,
  rowID,
  readOnly,
  onOpenRow,
}: {
  tableID: string;
  viewID: string;
  rowID: string;
  readOnly: boolean;
  onOpenRow?: (rowID: string) => void;
}) {
  const actions = useTablePluginActions("record.header");
  const [dialog, setDialog] = useState<ActivePluginActionDialog | null>(null);
  const { trigger, busyKey } = useExecuteTablePluginAction(setDialog);

  if (actions.length === 0) return null;

  return (
    <>
      <div className="flex items-center gap-0.5" data-plugin-actions="record.header">
        {actions.map((item) => {
          const busy = busyKey === item.key;
          return (
            <Button
              key={item.key}
              type="button"
              variant="ghost"
              size="sm"
              className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
              disabled={busy}
              onClick={() => void trigger(item, { tableID, viewID, rowID, readOnly })}
            >
              {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <PluginIcon icon={item.action.icon} className="size-3.5 shrink-0" />}
              <span>{item.title}</span>
            </Button>
          );
        })}
      </div>
      <PluginActionPanelDialog active={dialog} onClose={() => setDialog(null)} onOpenRow={onOpenRow} />
    </>
  );
}

export function RecordHeaderPluginActions(props: {
  tableID: string;
  viewID: string;
  rowID: string;
  readOnly: boolean;
  onOpenRow?: (rowID: string) => void;
}) {
  const queryClient = useContext(QueryClientContext);
  if (!queryClient) return null;
  return <RecordHeaderPluginActionsInner {...props} />;
}
