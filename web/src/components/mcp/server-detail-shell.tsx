import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { AlertTriangle, Pencil, RefreshCw, Trash2 } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { Page, PageHeader, type BreadcrumbSegment } from "@/components/layout/page";
import { DeleteMCPServerDialog } from "@/components/mcp/delete-dialog";
import { MCPModeSegmented } from "@/components/mcp/mode-segmented";
import { mcpModeLabel } from "@/components/mcp/tool-scope-menu";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton, Spinner, StatusDot, Timestamp } from "@/components/ui/display";
import { client, errorMessage, unwrap, type MCPServerDetail } from "@/lib/api";
import { isMCPMode, mcpKeys, mcpServerDetailQuery, type MCPMode } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

const toolModeQueues = new Map<string, Promise<void>>();

/**
 * useMCPToolOverrides serializes per-tool mode override updates and delta Undo actions
 * across the MCP overview and tools subpages.
 */
export function useMCPToolOverrides(serverID: string, detail?: MCPServerDetail) {
  const queryClient = useQueryClient();
  const [toolOverridePending, setToolOverridePending] = useState(false);
  const toolModesRef = useRef<Record<string, string>>({});
  const inFlightToolMutationsRef = useRef(0);

  useEffect(() => {
    if (detail && inFlightToolMutationsRef.current === 0) {
      toolModesRef.current = { ...(detail.toolModes ?? {}) };
    }
  }, [detail]);

  const enqueueToolModesUpdate = (
    computeNext: (current: Record<string, string>) => Record<string, string>,
    toastMessage: string,
    buildUndo?: (
      prevMap: Record<string, string>,
    ) => (current: Record<string, string>) => Record<string, string>,
  ) => {
    const targetID = serverID;
    inFlightToolMutationsRef.current += 1;
    const prevChain = toolModeQueues.get(targetID) ?? Promise.resolve();
    const nextChain = prevChain.then(async () => {
      const cachedModes = queryClient.getQueryData<MCPServerDetail>(mcpKeys.detail(targetID))?.toolModes;
      const prevMap = { ...(cachedModes ?? toolModesRef.current) };
      const nextMap = computeNext(prevMap);
      const undoCompute = buildUndo ? buildUndo(prevMap) : undefined;
      toolModesRef.current = nextMap;
      setToolOverridePending(true);
      try {
        const updated = await unwrap<MCPServerDetail>(
          client.PUT("/api/v1/mcp-servers/{id}", {
            params: { path: { id: targetID } },
            body: { toolModes: nextMap },
          }),
        );
        toolModesRef.current = { ...(updated.toolModes ?? {}) };
        queryClient.setQueryData(mcpKeys.detail(targetID), updated);
        void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
        if (undoCompute) {
          toast(toastMessage, {
            action: {
              label: mcpText.undo,
              onClick: () => {
                enqueueToolModesUpdate(undoCompute, toastMessage);
              },
            },
          });
        } else {
          toast.success(toastMessage);
        }
      } catch (err) {
        toolModesRef.current = prevMap;
        toast.error(errorMessage(err));
      } finally {
        inFlightToolMutationsRef.current = Math.max(0, inFlightToolMutationsRef.current - 1);
        setToolOverridePending(false);
      }
    });
    toolModeQueues.set(targetID, nextChain);
  };

  const handleToolOverrideChange = (toolName: string, nextOverride: MCPMode | undefined) => {
    const label = formatMessage(mcpText.toolOverrideSavedToast, { tool: toolName });
    enqueueToolModesUpdate(
      (current) => {
        const next = { ...current };
        if (nextOverride === undefined) {
          delete next[toolName];
        } else {
          next[toolName] = nextOverride;
        }
        return next;
      },
      label,
      (prevMap) => {
        const hadPrev = Object.hasOwn(prevMap, toolName);
        const prevVal = hadPrev ? prevMap[toolName] : undefined;
        return (current) => {
          const next = { ...current };
          if (!hadPrev || prevVal === undefined) {
            delete next[toolName];
          } else {
            next[toolName] = prevVal;
          }
          return next;
        };
      },
    );
  };

  const handleResetAllOverrides = () => {
    enqueueToolModesUpdate(
      () => ({}),
      mcpText.toolsResetAllToast,
      (prevMap) => {
        const snapshot = { ...prevMap };
        return (current) => {
          const next = { ...current };
          for (const [key, val] of Object.entries(snapshot)) {
            if (!Object.hasOwn(next, key)) {
              next[key] = val;
            }
          }
          return next;
        };
      },
    );
  };

  return {
    toolOverridePending,
    handleToolOverrideChange,
    handleResetAllOverrides,
  };
}

export type MCPServerDetailTab = "overview" | "tools" | "resources";

export interface MCPServerDetailShellProps {
  serverID: string;
  activeTab: MCPServerDetailTab;
  children: (ctx: {
    detail: MCPServerDetail;
    serverMode: MCPMode;
    syncing: boolean;
    handleSync: () => Promise<void>;
  }) => ReactNode;
}

function HeaderSyncBadge({ detail, syncing }: { detail: MCPServerDetail; syncing: boolean }) {
  useLocale();
  if (syncing) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
        <Spinner className="size-3" />
        <span>{mcpText.syncStatusSyncing}</span>
      </span>
    );
  }
  if (detail.lastError) {
    return (
      <StatusDot
        tone="danger"
        label={<span className="font-medium text-destructive">{mcpText.syncStatusFailed}</span>}
      />
    );
  }
  if (detail.snapshotWarnings && detail.snapshotWarnings.length > 0) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
        <StatusDot tone="warning" label={mcpText.syncStatusWarning} />
        {detail.lastSyncedAt && <Timestamp value={detail.lastSyncedAt} />}
      </span>
    );
  }
  if (detail.lastSyncedAt) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
        <StatusDot tone="success" label={mcpText.syncStatusSynced} />
        <Timestamp value={detail.lastSyncedAt} />
      </span>
    );
  }
  return <StatusDot tone="neutral" label={mcpText.syncStatusUnsynced} />;
}

/**
 * MCPServerDetailShell provides the shared PageHeader breadcrumbs, prototype-aligned server header card
 * with inline 3-way availability segmented control, status banners, 3-tab subpage navigation, and delete dialog.
 */
export function MCPServerDetailShell({
  serverID,
  activeTab,
  children,
}: MCPServerDetailShellProps) {
  useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const detailQuery = useQuery(mcpServerDetailQuery(serverID));

  const [syncing, setSyncing] = useState(false);
  const [modePending, setModePending] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);

  const liveModeRef = useRef<MCPMode>("on_demand");
  const liveNameRef = useRef<string>("");

  const detail = detailQuery.data;
  useEffect(() => {
    if (detail) {
      liveModeRef.current = isMCPMode(detail.mode) ? detail.mode : "on_demand";
      liveNameRef.current = detail.name;
    }
  }, [detail]);

  const handleSync = async () => {
    if (!detail) return;
    setSyncing(true);
    try {
      const updated = await unwrap<MCPServerDetail>(
        client.POST("/api/v1/mcp-servers/{id}/sync", {
          params: { path: { id: detail.id } },
        }),
      );
      queryClient.setQueryData(mcpKeys.detail(detail.id), updated);
      void queryClient.invalidateQueries({ queryKey: mcpKeys.list() });
      if (updated.lastError) {
        toast.error(updated.lastError);
      } else {
        toast.success(formatMessage(mcpText.syncSuccessToast, { name: detail.name }));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSyncing(false);
    }
  };

  const handleServerModeChange = async (nextMode: MCPMode, isUndo = false) => {
    const prevMode = liveModeRef.current;
    if (nextMode === prevMode) return;

    setModePending(true);
    try {
      const updated = await unwrap<MCPServerDetail>(
        client.PUT("/api/v1/mcp-servers/{id}", {
          params: { path: { id: serverID } },
          body: { mode: nextMode },
        }),
      );
      liveModeRef.current = isMCPMode(updated.mode) ? updated.mode : nextMode;
      liveNameRef.current = updated.name;
      queryClient.setQueryData(mcpKeys.detail(serverID), updated);
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      const msg = formatMessage(mcpText.modeChangedToast, {
        name: updated.name || liveNameRef.current,
        mode: mcpModeLabel(nextMode),
      });
      if (isUndo) {
        toast.success(msg);
      } else {
        toast(msg, {
          action: {
            label: mcpText.undo,
            onClick: () => {
              void handleServerModeChange(prevMode, true);
            },
          },
        });
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setModePending(false);
    }
  };

  const baseCrumbs: BreadcrumbSegment[] = [{ label: mcpText.navTitle, link: { to: "/ai/mcp" } }];

  if (detailQuery.error) {
    return (
      <Page width="settings">
        <PageHeader title={mcpText.navTitle} crumbs={baseCrumbs} />
        <LoadError resource="tools" error={detailQuery.error} onRetry={() => void detailQuery.refetch()} />
      </Page>
    );
  }

  if (!detail) {
    return (
      <Page width="settings">
        <PageHeader title={mcpText.navTitle} crumbs={baseCrumbs} />
        <div className="grid gap-4">
          <Skeleton className="h-28" />
          <Skeleton className="h-64" />
        </div>
      </Page>
    );
  }

  const serverMode: MCPMode = isMCPMode(detail.mode) ? detail.mode : "on_demand";
  const overrideCount = Object.keys(detail.toolModes ?? {}).length;
  const resourceTotal = (detail.resources?.length ?? 0) + (detail.resourceTemplates?.length ?? 0);

  const pageTitle =
    activeTab === "tools"
      ? mcpText.detailTabTools
      : activeTab === "resources"
        ? mcpText.detailTabResources
        : detail.name;

  const pageCrumbs: BreadcrumbSegment[] =
    activeTab === "overview"
      ? baseCrumbs
      : [
          ...baseCrumbs,
          {
            label: detail.name,
            link: { to: "/ai/mcp/$serverID", params: { serverID: detail.id } },
          },
        ];

  const modeNote =
    serverMode === "enabled"
      ? mcpText.headerModeOnNote
      : serverMode === "disabled"
        ? overrideCount > 0
          ? formatMessage(mcpText.headerModeOffNoteWithOverrides, { count: overrideCount })
          : mcpText.headerModeOffNote
        : mcpText.headerModeOnDemandNote;

  const tabClass = (active: boolean) =>
    cn(
      "inline-flex items-center gap-1.5 border-b-2 px-3 py-2 text-sm whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
      active
        ? "border-primary font-medium text-foreground"
        : "border-transparent text-muted-foreground hover:text-foreground",
    );

  return (
    <Page width="settings">
      <PageHeader title={pageTitle} crumbs={pageCrumbs} />

      <section
        data-mcp-server-header=""
        className="min-w-0 rounded-card border border-border bg-card"
      >
        <div className="flex flex-wrap items-start justify-between gap-4 px-4 py-3.5">
          <div className="grid min-w-0 flex-1 gap-1">
            <div className="flex flex-wrap items-center gap-2">
              <p className="text-lg font-semibold leading-snug text-foreground">{detail.name}</p>
              <HeaderSyncBadge detail={detail} syncing={syncing} />
            </div>
            <div className="flex min-w-0 items-center gap-1 text-xs text-muted-foreground">
              <span className="shrink-0 font-mono text-foreground/80">{detail.slug}</span>
              <span aria-hidden>·</span>
              <span className="min-w-0 truncate font-mono" title={detail.url}>
                {detail.url}
              </span>
              <CopyButton value={detail.url} label={mcpText.copyURL} className="size-6 shrink-0" />
            </div>
          </div>

          <div className="flex shrink-0 flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              loading={syncing}
              onClick={() => void handleSync()}
            >
              <RefreshCw className="size-3.5" aria-hidden />
              {mcpText.detailSync}
            </Button>
            <Button variant="outline" size="sm" asChild>
              <Link to="/ai/mcp/$serverID/edit" params={{ serverID: detail.id }}>
                <Pencil className="size-3.5" aria-hidden />
                {mcpText.editAction}
              </Link>
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setDeleteOpen(true)}
            >
              <Trash2 className="size-3.5" aria-hidden />
              {mcpText.deleteAction}
            </Button>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-3 border-t border-border-subtle px-4 py-2.5">
          <span className="text-sm font-medium text-foreground">{mcpText.defaultAvailability}</span>
          <MCPModeSegmented
            value={serverMode}
            disabled={modePending}
            ariaLabel={mcpText.defaultAvailability}
            onChange={(next) => void handleServerModeChange(next)}
          />
          <span className="min-w-[200px] flex-1 text-xs text-muted-foreground">{modeNote}</span>
        </div>
      </section>

      {detail.lastError && (
        <div
          role="alert"
          className="flex flex-wrap items-start justify-between gap-3 rounded-card border border-destructive/30 bg-destructive-soft px-4 py-3 text-xs text-destructive"
        >
          <div className="grid min-w-0 gap-1">
            <span className="font-semibold">{mcpText.detailSyncErrorTitle}</span>
            <p className="wrap-anywhere">{detail.lastError}</p>
            <p className="text-destructive/90">{mcpText.detailSyncErrorHint}</p>
          </div>
          <Button type="button" size="sm" variant="outline" loading={syncing} onClick={() => void handleSync()}>
            <RefreshCw className="size-3.5" aria-hidden />
            {mcpText.detailSync}
          </Button>
        </div>
      )}

      {detail.snapshotWarnings && detail.snapshotWarnings.length > 0 && (
        <div
          role="status"
          className="grid gap-1 rounded-card border border-warning/30 bg-warning-soft px-4 py-3 text-xs text-warning"
        >
          <div className="flex items-center gap-1.5 font-semibold">
            <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
            <span>{mcpText.detailWarningsTitle}</span>
          </div>
          <ul className="grid list-disc gap-0.5 pl-4">
            {detail.snapshotWarnings.map((warning, idx) => (
              <li key={idx} className="wrap-anywhere">{warning}</li>
            ))}
          </ul>
        </div>
      )}

      {serverMode === "disabled" && (
        <div
          role="status"
          data-server-disabled-banner=""
          className="flex items-start gap-2 rounded-card border border-border bg-muted/50 px-4 py-3 text-xs text-muted-foreground"
        >
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
          <div className="grid gap-0.5">
            <span className="font-medium text-foreground">{mcpText.toolsServerOffNotice}</span>
            <span>{mcpText.toolsServerOffOverridesKept}</span>
          </div>
        </div>
      )}

      <nav
        aria-label={detail.name}
        data-mcp-detail-tabs=""
        className="flex items-center gap-1 border-b border-border-subtle"
      >
        <Link
          to="/ai/mcp/$serverID"
          params={{ serverID: detail.id }}
          aria-current={activeTab === "overview" ? "page" : undefined}
          className={tabClass(activeTab === "overview")}
        >
          <span>{mcpText.detailTabOverview}</span>
        </Link>
        <Link
          to="/ai/mcp/$serverID/tools"
          params={{ serverID: detail.id }}
          aria-current={activeTab === "tools" ? "page" : undefined}
          className={tabClass(activeTab === "tools")}
        >
          <span>{mcpText.detailTabTools}</span>
          <span className="rounded-full bg-muted px-1.5 py-0.5 text-xs text-muted-foreground tabular">
            {detail.tools.length}
          </span>
        </Link>
        <Link
          to="/ai/mcp/$serverID/resources"
          params={{ serverID: detail.id }}
          aria-current={activeTab === "resources" ? "page" : undefined}
          className={tabClass(activeTab === "resources")}
        >
          <span>{mcpText.detailTabResources}</span>
          <span className="rounded-full bg-muted px-1.5 py-0.5 text-xs text-muted-foreground tabular">
            {resourceTotal}
          </span>
        </Link>
      </nav>

      {children({ detail, serverMode, syncing, handleSync })}

      <DeleteMCPServerDialog
        server={detail}
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        onDeleted={() => {
          void navigate({ to: "/ai/mcp", replace: true });
        }}
      />
    </Page>
  );
}
