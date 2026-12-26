import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useParams } from "@tanstack/react-router";
import { useState } from "react";
import { PageHeader } from "@/components/layout/page";
import { MCPServerForm } from "@/components/mcp/server-form";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { LoadError, Skeleton } from "@/components/ui/display";
import { mcpKeys, mcpServerDetailQuery } from "@/lib/mcp";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

export function MCPServerNewPage() {
  useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <PageHeader
        title={mcpText.newServerTitle}
        crumbs={[{ label: mcpText.navTitle, link: { to: "/ai/mcp" } }]}
      />
      <MCPServerForm
        onDirtyChange={setDirty}
        onCancel={() => void navigate({ to: "/ai/mcp" })}
        onSaved={(created) => {
          queryClient.setQueryData(mcpKeys.detail(created.id), created);
          void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
          leaveGuard.allowNextNavigation();
          void navigate({
            to: "/ai/mcp/$serverID",
            params: { serverID: created.id },
            replace: true,
          });
        }}
      />
      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={mcpText.discardFormTitle}
        description={mcpText.discardFormDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </div>
  );
}

export function MCPServerEditPage() {
  useLocale();
  const { serverID } = useParams({ strict: false }) as { serverID: string };
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);
  const detailQuery = useQuery(mcpServerDetailQuery(serverID));
  const detail = detailQuery.data;

  const crumbs = detail
    ? [
        { label: mcpText.navTitle, link: { to: "/ai/mcp" as const } },
        {
          label: detail.name,
          link: { to: "/ai/mcp/$serverID" as const, params: { serverID: detail.id } },
        },
      ]
    : [{ label: mcpText.navTitle, link: { to: "/ai/mcp" as const } }];

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <PageHeader title={mcpText.editServerTitle} crumbs={crumbs} />

      {!detail && detailQuery.error ? (
        <div className="min-h-0 flex-1 overflow-y-auto p-6">
          <div className="mx-auto max-w-(--doc-width)">
            <LoadError
              resource="tools"
              error={detailQuery.error}
              onRetry={() => void detailQuery.refetch()}
            />
          </div>
        </div>
      ) : !detail ? (
        <div className="min-h-0 flex-1 overflow-y-auto p-6">
          <div className="mx-auto grid max-w-(--doc-width) gap-4">
            <Skeleton className="h-24" />
            <Skeleton className="h-64" />
          </div>
        </div>
      ) : (
        <MCPServerForm
          key={`${detail.id}:${detail.configVersion}`}
          server={detail}
          onDirtyChange={setDirty}
          onCancel={() =>
            void navigate({ to: "/ai/mcp/$serverID", params: { serverID: detail.id } })
          }
          onSaved={(updated) => {
            queryClient.setQueryData(mcpKeys.detail(updated.id), updated);
            void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
            leaveGuard.allowNextNavigation();
            void navigate({
              to: "/ai/mcp/$serverID",
              params: { serverID: updated.id },
              replace: true,
            });
          }}
        />
      )}

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={mcpText.discardFormTitle}
        description={mcpText.discardFormDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </div>
  );
}
