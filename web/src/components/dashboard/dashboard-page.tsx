import { useEffect, useState, type ComponentProps, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Check, LayoutDashboard, Pencil, Plus, Puzzle, RefreshCw } from "lucide-react";
import { toast } from "sonner";
import { PageHeader } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { pluginKeys } from "@/lib/plugins";
import { libraryName, parentPath, readNode, requestID, type Receipt, type WorkspaceNode } from "@/lib/workspace";
import { workspaceKeys } from "@/lib/workspace-listing";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { shellText } from "@/locales/workspace";
import { parseDashboardSpec, serializeDashboardSpec, type DashboardSpec, type DashboardWidget } from "./types";
import { PluginWidgetCard } from "./plugin-widget-card";
import { DashboardWidgetCard } from "./widget-card";
import { WidgetConfigDialog } from "./widget-config-dialog";

export interface DashboardPageProps {
  node: WorkspaceNode;
  crumbs: NonNullable<ComponentProps<typeof PageHeader>["crumbs"]>;
  pageActions: NonNullable<ComponentProps<typeof PageHeader>["more"]>;
  onTitleRename?: (name: string) => Promise<string | undefined>;
  navigate: (href: string) => void;
  renderPluginWidget?: (widget: DashboardWidget, dashboardID: string) => ReactNode;
}

export function DashboardPage({
  node,
  crumbs,
  pageActions,
  onTitleRename,
  navigate,
  renderPluginWidget,
}: DashboardPageProps) {
  const { isAdmin } = useSession();
  const queryClient = useQueryClient();

  const [spec, setSpec] = useState<DashboardSpec>(() => parseDashboardSpec(node.content).spec);
  const [etag, setEtag] = useState<string>(node.etag ?? "");
  const [editing, setEditing] = useState(false);
  const [saving, setSaving] = useState(false);
  const [migrating, setMigrating] = useState(false);
  const [saveError, setSaveError] = useState<{ message?: string }>();
  const [conflict, setConflict] = useState(false);
  const [configTarget, setConfigTarget] = useState<{ mode: "add" } | { mode: "edit"; widget: DashboardWidget } | null>(null);

  useEffect(() => {
    setSpec(parseDashboardSpec(node.content).spec);
    setEtag(node.etag ?? "");
    setConflict(false);
    setSaveError(undefined);
  }, [node.id, node.etag, node.content]);

  const parentDirPath = node.path ? parentPath(node.path) : undefined;
  const parentDirQuery = useQuery({
    queryKey: ["dashboard-parent-dir", parentDirPath],
    queryFn: ({ signal }) => readNode({ path: parentDirPath! }, signal),
    enabled: editing && isAdmin && Boolean(parentDirPath),
    retry: false,
  });

  async function persistSpec(next: DashboardSpec) {
    if (!isAdmin || !node.id) return;
    setSaving(true);
    setSaveError(undefined);
    setConflict(false);
    try {
      const content = serializeDashboardSpec(next);
      const receipt = await unwrap<Receipt>(
        client.PUT("/api/v1/workspace/files", {
          body: {
            requestID: requestID(),
            ref: { nodeID: node.id, admissionPath: node.path ?? "/" },
            kind: "dashboard",
            content,
            ifMatch: etag || node.etag || "",
          },
        }),
      );
      if (receipt.status !== "committed") {
        const code = receipt.error?.code ?? receipt.items?.[0]?.error?.code;
        if (code === "etag_conflict") {
          setConflict(true);
          return;
        }
        setSaveError({ message: receipt.error?.message });
        return;
      }
      const nextETag = receipt.items?.[0]?.etag;
      if (nextETag) setEtag(nextETag);
      setSpec(next);
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
    } catch (err) {
      if (err instanceof ApiError) {
        const data = err.data as { code?: string; message?: string } | undefined;
        if (err.status === 409 || data?.code === "etag_conflict") {
          setConflict(true);
          return;
        }
      }
      setSaveError({ message: errorMessage(err) });
    } finally {
      setSaving(false);
    }
  }

  async function reloadLatest() {
    setConflict(false);
    setSaveError(undefined);
    if (!node.id) return;
    try {
      const fresh = await readNode({ nodeID: node.id });
      setSpec(parseDashboardSpec(fresh.content).spec);
      setEtag(fresh.etag ?? "");
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
    } catch (err) {
      setSaveError({ message: errorMessage(err) });
    }
  }

  function handleSaveWidget(saved: DashboardWidget) {
    const exists = spec.widgets.some((w) => w.id === saved.id);
    const nextWidgets = exists
      ? spec.widgets.map((w) => (w.id === saved.id ? saved : w))
      : [...spec.widgets, saved];
    const nextSpec: DashboardSpec = { ...spec, widgets: nextWidgets };
    setConfigTarget(null);
    void persistSpec(nextSpec);
  }

  function handleRemoveWidget(widgetID: string) {
    const nextSpec: DashboardSpec = {
      ...spec,
      widgets: spec.widgets.filter((w) => w.id !== widgetID),
    };
    void persistSpec(nextSpec);
  }

  function handleMoveWidget(index: number, delta: -1 | 1) {
    const target = index + delta;
    if (target < 0 || target >= spec.widgets.length) return;
    const next = [...spec.widgets];
    const [moved] = next.splice(index, 1);
    next.splice(target, 0, moved);
    void persistSpec({ ...spec, widgets: next });
  }

  function handleDescriptionBlur(value: string) {
    const trimmed = value.trim();
    if (trimmed === (spec.description ?? "")) return;
    void persistSpec({ ...spec, description: trimmed || undefined });
  }

  async function handleMigrateToPlugin() {
    if (!isAdmin || !node.id || migrating) return;
    setMigrating(true);
    try {
      const res = await unwrap<Schemas["http.PluginMigrateDashboardResp"]>(
        client.POST("/api/v1/plugins/migrate-dashboard", {
          body: { nodeID: node.id },
        }),
      );
      toast.success(formatMessage(pt("MigrateDashboardSucceeded"), { name: res.name }));
      await queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
      navigate(res.pageURL);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setMigrating(false);
    }
  }

  const title = libraryName(node);

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      <PageHeader
        compact
        title={title}
        crumbs={crumbs}
        status={saving ? <span className="text-sm text-faint">{shellText("Sending")}</span> : undefined}
        more={isAdmin ? pageActions : []}
        onTitleRename={isAdmin ? onTitleRename : undefined}
        view={
          isAdmin ? (
            <div className="flex items-center gap-1.5">
              {node.id && (
                <Button
                  size="sm"
                  variant="outline"
                  disabled={saving || migrating}
                  onClick={() => void handleMigrateToPlugin()}
                >
                  <Puzzle className="size-3.5" aria-hidden />
                  {pt("MigrateDashboardToApp")}
                </Button>
              )}
              {editing && (
                <Button size="sm" variant="outline" disabled={saving} onClick={() => setConfigTarget({ mode: "add" })}>
                  <Plus className="size-3.5" aria-hidden />
                  {shellText("DashboardAddWidget")}
                </Button>
              )}
              <Button
                size="sm"
                variant={editing ? "default" : "outline"}
                disabled={saving}
                onClick={() => setEditing((v) => !v)}
              >
                {editing ? <Check className="size-3.5" aria-hidden /> : <Pencil className="size-3.5" aria-hidden />}
                {editing ? shellText("DashboardDoneEditing") : shellText("DashboardEdit")}
              </Button>
            </div>
          ) : undefined
        }
      />

      <div className="mx-auto flex w-full max-w-[1440px] flex-1 flex-col gap-4 px-5 py-4">
        {conflict && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-sm text-foreground"
          >
            <span className="flex items-center gap-2">
              <AlertTriangle className="size-4 shrink-0 text-warning" aria-hidden />
              {shellText("DashboardConflict")}
            </span>
            <Button size="sm" variant="outline" onClick={() => void reloadLatest()}>
              <RefreshCw className="size-3.5" aria-hidden />
              {shellText("DashboardReloadLatest")}
            </Button>
          </div>
        )}

        {saveError && !conflict && (
          <p role="alert" className="rounded-control border border-destructive/30 bg-destructive-soft px-3 py-2 text-sm text-destructive">
            {saveError.message || shellText("WriteFailed")}
          </p>
        )}

        {editing && isAdmin ? (
          <Input
            aria-label={shellText("Description")}
            placeholder={shellText("DashboardDescriptionPlaceholder")}
            defaultValue={spec.description ?? ""}
            key={`desc-${etag}`}
            onBlur={(e) => handleDescriptionBlur(e.target.value)}
            className="max-w-2xl text-sm"
          />
        ) : (
          spec.description && <p className="text-sm text-muted-foreground">{spec.description}</p>
        )}

        {spec.widgets.length === 0 ? (
          <div className="flex flex-col items-center justify-center rounded-card border border-dashed border-border bg-muted/20 px-6 py-16 text-center">
            <div className="mb-3 grid size-11 place-items-center rounded-dialog bg-muted text-muted-foreground">
              <LayoutDashboard className="size-5" aria-hidden />
            </div>
            <h2 className="text-base font-semibold text-foreground">{shellText("DashboardEmptyTitle")}</h2>
            <p className="mt-1 max-w-md text-sm text-muted-foreground">{shellText("DashboardEmptyHint")}</p>
            {isAdmin && (
              <Button
                className="mt-4"
                variant="outline"
                onClick={() => {
                  setEditing(true);
                  setConfigTarget({ mode: "add" });
                }}
              >
                <Plus className="size-3.5" aria-hidden />
                {shellText("DashboardAddWidget")}
              </Button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-12 gap-4" data-dashboard-grid>
            {spec.widgets.map((widget, index) => (
              <DashboardWidgetCard
                key={widget.id}
                widget={widget}
                dashboardID={node.id ?? node.path ?? "dashboard"}
                isAdmin={isAdmin}
                editing={editing}
                canMoveLeft={index > 0}
                canMoveRight={index < spec.widgets.length - 1}
                onEdit={() => setConfigTarget({ mode: "edit", widget })}
                onRemove={() => handleRemoveWidget(widget.id)}
                onMoveLeft={() => handleMoveWidget(index, -1)}
                onMoveRight={() => handleMoveWidget(index, 1)}
                onNavigate={navigate}
                renderPluginWidget={
                  renderPluginWidget
                    ? (w) => renderPluginWidget(w, node.id ?? "")
                    : (w) => <PluginWidgetCard widget={w} dashboardID={node.id ?? node.path ?? "dashboard"} />
                }
              />
            ))}
          </div>
        )}
      </div>

      {isAdmin && (
        <WidgetConfigDialog
          open={configTarget !== null}
          initial={configTarget?.mode === "edit" ? configTarget.widget : undefined}
          currentDashboardPath={node.path}
          currentParentID={parentDirQuery.data?.id}
          isAdmin={isAdmin}
          onClose={() => setConfigTarget(null)}
          onSave={handleSaveWidget}
        />
      )}
    </div>
  );
}
