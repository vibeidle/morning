import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  FileJson,
  FileText,
  Layers,
  MoreHorizontal,
  Pencil,
  Plus,
  Radar,
  RefreshCw,
  Server,
  Trash2,
  Wrench,
} from "lucide-react";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import { SearchInput, Table, TableSkeleton, Td, Th } from "@/components/common";
import { DeleteMCPServerDialog } from "@/components/mcp/delete-dialog";
import { MagpieDialog } from "@/components/mcp/magpie-dialog";
import { MCPModeSegmented } from "@/components/mcp/mode-segmented";
import { mcpModeLabel } from "@/components/mcp/tool-scope-menu";
import { MenuRow } from "@/components/object-list";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Spinner, StatusDot, Timestamp } from "@/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import { client, errorMessage, unwrap, type MCPServer, type MCPServerDetail } from "@/lib/api";
import { formatMCPHostPath, isMCPMode, mcpKeys, mcpServersQuery, type MCPMode } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { operationsControlsText } from "@/locales/operations-controls";
import { useLocale } from "@/locales/runtime";

type ModeFilter = "all" | MCPMode;

function SyncStatusCell({ server, syncing }: { server: MCPServer; syncing: boolean }) {
  useLocale();
  if (syncing) {
    return (
      <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
        <Spinner className="size-3" />
        <span>{mcpText.syncStatusSyncing}</span>
      </span>
    );
  }
  if (server.lastError) {
    return (
      <span title={server.lastError}>
        <StatusDot
          tone="danger"
          label={<span className="font-medium text-destructive">{mcpText.syncStatusFailed}</span>}
        />
      </span>
    );
  }
  if (server.snapshotWarnings && server.snapshotWarnings.length > 0) {
    return <StatusDot tone="warning" label={mcpText.syncStatusWarning} />;
  }
  if (server.lastSyncedAt) {
    return (
      <StatusDot
        tone="success"
        label={<Timestamp value={server.lastSyncedAt} />}
      />
    );
  }
  return <StatusDot tone="neutral" label={mcpText.syncStatusUnsynced} />;
}

/**
 * MCPServersPanel renders the /ai/mcp server list with 3-card empty state, @container 6-to-3 column
 * responsiveness, inline 3-way segmented mode switching with Undo toast, Magpie discovery, and delete dialog.
 */
export function MCPServersPanel() {
  useLocale();
  const queryClient = useQueryClient();
  const listQuery = useQuery(mcpServersQuery());

  const [query, setQuery] = useState("");
  const [modeFilter, setModeFilter] = useState<ModeFilter>("all");
  const [magpieOpen, setMagpieOpen] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<MCPServer | null>(null);
  const [syncingIDs, setSyncingIDs] = useState<Record<string, boolean>>({});
  const [updatingModeIDs, setUpdatingModeIDs] = useState<Record<string, boolean>>({});

  const servers = useMemo(() => listQuery.data ?? [], [listQuery.data]);
  const normalized = query.trim().toLowerCase();

  const searchedServers = useMemo(() => {
    if (!normalized) return servers;
    return servers.filter((s) =>
      [s.name, s.slug, s.url, s.description ?? ""].some((field) =>
        field.toLowerCase().includes(normalized),
      ),
    );
  }, [servers, normalized]);

  const filteredServers = useMemo(() => {
    if (modeFilter === "all") return searchedServers;
    return searchedServers.filter((s) => s.mode === modeFilter);
  }, [searchedServers, modeFilter]);

  const counts = useMemo(() => {
    const out = { all: searchedServers.length, enabled: 0, on_demand: 0, disabled: 0 };
    for (const s of searchedServers) {
      if (s.mode === "enabled") out.enabled += 1;
      else if (s.mode === "on_demand") out.on_demand += 1;
      else if (s.mode === "disabled") out.disabled += 1;
    }
    return out;
  }, [searchedServers]);

  const changeServerMode = async (server: MCPServer, nextMode: MCPMode, isUndo = false) => {
    const prevMode: MCPMode = isMCPMode(server.mode) ? server.mode : "on_demand";
    if (nextMode === prevMode) return;

    setUpdatingModeIDs((prev) => ({ ...prev, [server.id]: true }));
    queryClient.setQueryData<MCPServer[]>(mcpKeys.list(), (old) =>
      old?.map((item) => (item.id === server.id ? { ...item, mode: nextMode } : item)),
    );

    try {
      await unwrap<MCPServerDetail>(
        client.PUT("/api/v1/mcp-servers/{id}", {
          params: { path: { id: server.id } },
          body: { mode: nextMode },
        }),
      );
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      const msg = formatMessage(mcpText.modeChangedToast, {
        name: server.name,
        mode: mcpModeLabel(nextMode),
      });
      if (isUndo) {
        toast.success(msg);
      } else {
        toast(msg, {
          action: {
            label: mcpText.undo,
            onClick: () => {
              void changeServerMode({ ...server, mode: nextMode }, prevMode, true);
            },
          },
        });
      }
    } catch (err) {
      queryClient.setQueryData<MCPServer[]>(mcpKeys.list(), (old) =>
        old?.map((item) => (item.id === server.id ? { ...item, mode: prevMode } : item)),
      );
      toast.error(errorMessage(err));
    } finally {
      setUpdatingModeIDs((prev) => {
        const copy = { ...prev };
        delete copy[server.id];
        return copy;
      });
    }
  };

  const syncServer = async (server: MCPServer) => {
    setSyncingIDs((prev) => ({ ...prev, [server.id]: true }));
    try {
      const updated = await unwrap<MCPServerDetail>(
        client.POST("/api/v1/mcp-servers/{id}/sync", {
          params: { path: { id: server.id } },
        }),
      );
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      if (updated.lastError) {
        toast.error(updated.lastError);
      } else {
        toast.success(formatMessage(mcpText.syncSuccessToast, { name: server.name }));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSyncingIDs((prev) => {
        const copy = { ...prev };
        delete copy[server.id];
        return copy;
      });
    }
  };

  if (listQuery.error) {
    return <LoadError resource="tools" error={listQuery.error} onRetry={() => void listQuery.refetch()} />;
  }

  if (listQuery.isPending) {
    return (
      <Table>
        <tbody>
          <TableSkeleton cols={6} />
        </tbody>
      </Table>
    );
  }

  const filterItems: { key: ModeFilter; label: string; count: number }[] = [
    { key: "all", label: mcpText.filterAllModes, count: counts.all },
    { key: "enabled", label: mcpText.modeOn, count: counts.enabled },
    { key: "on_demand", label: mcpText.modeOnDemand, count: counts.on_demand },
    { key: "disabled", label: mcpText.modeOff, count: counts.disabled },
  ];

  return (
    <>
      {servers.length === 0 ? (
        <div className="@container/mcp-empty grid gap-5 rounded-card border bg-card p-6">
          <div className="grid gap-1">
            <h2 className="text-base font-semibold text-foreground">{mcpText.emptyTitle}</h2>
            <p className="max-w-xl text-sm text-muted-foreground">{mcpText.emptyDescription}</p>
          </div>
          <div className="grid gap-3 @[640px]/mcp-empty:grid-cols-3">
            <Link
              to="/ai/mcp/new"
              className="group grid content-start gap-2 rounded-card border border-border bg-background p-4 text-left transition-colors hover:bg-hover/60 outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <span className="flex size-8 items-center justify-center rounded-control bg-primary-soft text-primary">
                <Plus className="size-4" aria-hidden />
              </span>
              <span className="text-sm font-medium text-foreground">{mcpText.emptyCardAddTitle}</span>
              <span className="text-xs leading-relaxed text-muted-foreground">
                {mcpText.emptyCardAddDesc}
              </span>
            </Link>

            <button
              type="button"
              onClick={() => setMagpieOpen(true)}
              className="group grid content-start gap-2 rounded-card border border-border bg-background p-4 text-left transition-colors hover:bg-hover/60 outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <span className="flex size-8 items-center justify-center rounded-control bg-muted text-foreground">
                <Radar className="size-4" aria-hidden />
              </span>
              <span className="text-sm font-medium text-foreground">{mcpText.emptyCardMagpieTitle}</span>
              <span className="text-xs leading-relaxed text-muted-foreground">
                {mcpText.emptyCardMagpieDesc}
              </span>
            </button>

            <Link
              to="/ai/mcp/import"
              className="group grid content-start gap-2 rounded-card border border-border bg-background p-4 text-left transition-colors hover:bg-hover/60 outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <span className="flex size-8 items-center justify-center rounded-control bg-muted text-foreground">
                <FileJson className="size-4" aria-hidden />
              </span>
              <span className="text-sm font-medium text-foreground">{mcpText.emptyCardImportTitle}</span>
              <span className="text-xs leading-relaxed text-muted-foreground">
                {mcpText.emptyCardImportDesc}
              </span>
            </Link>
          </div>
        </div>
      ) : (
        <div className="@container/mcp-list grid min-w-0 gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              value={query}
              onChange={setQuery}
              placeholder={mcpText.searchServersPlaceholder}
              delay={120}
              className="w-full @[860px]/mcp-list:w-64"
            />

            <div role="group" aria-label={mcpText.defaultAvailability} className="flex flex-wrap items-center gap-1">
              {filterItems.map((item) => (
                <button
                  key={item.key}
                  type="button"
                  aria-pressed={modeFilter === item.key}
                  onClick={() => setModeFilter(item.key)}
                  className={cn(
                    "inline-flex h-7 items-center gap-1 rounded-control border px-2.5 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    modeFilter === item.key
                      ? "border-foreground/20 bg-hover font-medium text-foreground"
                      : "border-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  <span>{item.label}</span>
                  <span className="tabular text-faint">{item.count}</span>
                </button>
              ))}
            </div>

            <div className="ml-auto flex items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="hidden @[860px]/mcp-list:inline-flex"
                onClick={() => setMagpieOpen(true)}
              >
                <Radar className="size-3.5" aria-hidden />
                {mcpText.discoverMagpie}
              </Button>
              <Button
                variant="outline"
                size="sm"
                asChild
                className="hidden @[860px]/mcp-list:inline-flex"
              >
                <Link to="/ai/mcp/import">
                  <FileJson className="size-3.5" aria-hidden />
                  {mcpText.importJSON}
                </Link>
              </Button>

              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    type="button"
                    variant="outline"
                    size="icon-sm"
                    aria-label={mcpText.moreActions}
                    title={mcpText.moreActions}
                    className="@[860px]/mcp-list:hidden"
                  >
                    <MoreHorizontal />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem onSelect={() => setMagpieOpen(true)}>
                    <Radar />
                    {mcpText.discoverMagpie}
                  </DropdownMenuItem>
                  <DropdownMenuItem asChild>
                    <Link to="/ai/mcp/import">
                      <FileJson />
                      {mcpText.importJSON}
                    </Link>
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>

              <Button size="sm" asChild>
                <Link to="/ai/mcp/new">
                  <Plus />
                  {mcpText.addServer}
                </Link>
              </Button>
            </div>
          </div>

          {filteredServers.length === 0 ? (
            <div className="rounded-card border bg-card">
              <EmptyState icon={<Server />} title={mcpText.emptyTitle} />
            </div>
          ) : (
            <Table>
              <thead>
                <tr>
                  <Th>{mcpText.colServer}</Th>
                  <Th>{mcpText.colMode}</Th>
                  <Th className="hidden @[860px]/mcp-list:table-cell">{mcpText.colTools}</Th>
                  <Th className="hidden @[860px]/mcp-list:table-cell">{mcpText.colReferences}</Th>
                  <Th className="hidden @[860px]/mcp-list:table-cell">{mcpText.colSync}</Th>
                  <Th className="w-10 text-right">{mcpText.colActions}</Th>
                </tr>
              </thead>
              <tbody>
                {filteredServers.map((server) => {
                  const syncing = Boolean(syncingIDs[server.id]);
                  const modePending = Boolean(updatingModeIDs[server.id]);
                  const serverMode: MCPMode = isMCPMode(server.mode) ? server.mode : "on_demand";
                  const overrideText =
                    server.toolOverrideCount === 1
                      ? mcpText.toolOverrideSingleBadge
                      : server.toolOverrideCount > 1
                        ? formatMessage(mcpText.toolOverridesBadge, { count: server.toolOverrideCount })
                        : undefined;
                  const hasResources = server.resourceCount + server.resourceTemplateCount > 0;
                  const hostPath = formatMCPHostPath(server.url);
                  const actionsLabel = formatMessage(operationsControlsText.actionsFor, {
                    name: server.name,
                  });

                  return (
                    <MenuRow key={server.id} data-mcp-server-row={server.id}>
                      <Td className="max-w-[360px]">
                        <div className={cn("grid min-w-0 gap-0.5", serverMode === "disabled" && "opacity-60")}>
                          <div data-row-title className="flex min-w-0 items-center gap-2">
                            <Link
                              to="/ai/mcp/$serverID"
                              params={{ serverID: server.id }}
                              className="truncate text-sm font-medium text-foreground hover:underline"
                            >
                              {server.name}
                            </Link>
                            {overrideText && (
                              <Badge tone="outline" className="shrink-0">
                                {overrideText}
                              </Badge>
                            )}
                          </div>
                          <span
                            className="truncate text-xs text-muted-foreground"
                            title={server.url}
                          >
                            <span className="font-mono">{server.slug}</span>
                            {" · "}
                            {hostPath}
                          </span>
                          <div className="mt-0.5 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground @[860px]/mcp-list:hidden">
                            <span className="tabular">
                              {formatMessage(mcpText.toolsCount, { count: server.toolCount })}
                            </span>
                            {hasResources && (
                              <Badge tone="outline">
                                <FileText aria-hidden />
                                {mcpText.resourcesBadge}
                              </Badge>
                            )}
                            {server.referenceCount > 0 && (
                              <span>
                                {formatMessage(mcpText.referencesCount, { count: server.referenceCount })}
                              </span>
                            )}
                            <SyncStatusCell server={server} syncing={syncing} />
                          </div>
                        </div>
                      </Td>

                      <Td className="whitespace-nowrap">
                        <MCPModeSegmented
                          size="sm"
                          value={serverMode}
                          disabled={modePending}
                          ariaLabel={`${server.name} ${mcpText.defaultAvailability}`}
                          onChange={(next) => void changeServerMode(server, next)}
                        />
                      </Td>

                      <Td className="hidden whitespace-nowrap @[860px]/mcp-list:table-cell">
                        <div className="flex items-center gap-2">
                          <span className="tabular text-sm text-foreground">{server.toolCount}</span>
                          {hasResources && (
                            <Badge tone="outline" className="shrink-0">
                              <FileText aria-hidden />
                              {mcpText.resourcesBadge}
                            </Badge>
                          )}
                        </div>
                      </Td>

                      <Td className="hidden whitespace-nowrap text-sm tabular text-muted-foreground @[860px]/mcp-list:table-cell">
                        {server.referenceCount > 0
                          ? formatMessage(mcpText.referencesCount, { count: server.referenceCount })
                          : mcpText.noReferences}
                      </Td>

                      <Td className="hidden whitespace-nowrap @[860px]/mcp-list:table-cell">
                        <SyncStatusCell server={server} syncing={syncing} />
                      </Td>

                      <Td className="w-10 text-right whitespace-nowrap">
                        <DropdownMenuTrigger asChild>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            loading={syncing}
                            aria-label={actionsLabel}
                            title={actionsLabel}
                            className="text-muted-foreground hover:text-foreground"
                          >
                            <MoreHorizontal />
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem asChild>
                            <Link to="/ai/mcp/$serverID" params={{ serverID: server.id }}>
                              <Server />
                              {mcpText.detailTabOverview}
                            </Link>
                          </DropdownMenuItem>
                          <DropdownMenuItem asChild>
                            <Link to="/ai/mcp/$serverID/tools" params={{ serverID: server.id }}>
                              <Wrench />
                              {mcpText.detailTabTools}
                            </Link>
                          </DropdownMenuItem>
                          <DropdownMenuItem asChild>
                            <Link to="/ai/mcp/$serverID/resources" params={{ serverID: server.id }}>
                              <Layers />
                              {mcpText.detailTabResources}
                            </Link>
                          </DropdownMenuItem>
                          <DropdownMenuItem asChild>
                            <Link to="/ai/mcp/$serverID/edit" params={{ serverID: server.id }}>
                              <Pencil />
                              {mcpText.editAction}
                            </Link>
                          </DropdownMenuItem>
                          <DropdownMenuItem disabled={syncing} onSelect={() => void syncServer(server)}>
                            <RefreshCw />
                            {mcpText.syncAction}
                          </DropdownMenuItem>
                          <DropdownMenuSeparator />
                          <DropdownMenuItem destructive onSelect={() => setDeleteTarget(server)}>
                            <Trash2 />
                            {mcpText.deleteAction}
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </Td>
                    </MenuRow>
                  );
                })}
              </tbody>
            </Table>
          )}
        </div>
      )}

      <MagpieDialog open={magpieOpen} onOpenChange={setMagpieOpen} />
      <DeleteMCPServerDialog
        server={deleteTarget}
        open={Boolean(deleteTarget)}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        onDeleted={() => {
          setDeleteTarget(null);
        }}
      />
    </>
  );
}
