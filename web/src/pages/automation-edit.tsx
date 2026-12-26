import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { AlertTriangle } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { AutomationForm } from "@/components/automation-form";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { DetailBackBreadcrumb } from "@/components/automations/workbench-ui";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { LoadError, Skeleton } from "@/components/ui/display";
import { client, errorMessage, unwrap, type Automation, type Schemas } from "@/lib/api";
import { automationDetailQuery, automationKeys } from "@/lib/automations";
import { botKeys } from "@/lib/bots";
import { mcpKeys } from "@/lib/mcp";
import { automationsText } from "@/locales/automations";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";

const automationEditRoute = getRouteApi("/app/automations/$automationID/edit");

export default function AutomationEditPage() {
  useLocale();
  const { automationID } = automationEditRoute.useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const task = useQuery(automationDetailQuery(automationID));
  const [lastLoaded, setLastLoaded] = useState<Automation | undefined>(undefined);
  if (task.data && task.data.id === automationID && task.data !== lastLoaded) {
    setLastLoaded(task.data);
  }
  const t = task.data ?? (lastLoaded?.id === automationID ? lastLoaded : undefined);

  const title = t ? `${t.name} · ${automationsText.guidedEditTitle}` : automationsText.guidedEditTitle;

  const refreshBanner = task.error ? (
    <section
      role="alert"
      data-refresh-error-banner=""
      className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-warning/40 bg-warning-soft px-4 py-3 text-xs text-warning"
    >
      <div className="flex items-start gap-2">
        <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
        <span>
          {formatMessage(automationsText.refreshDetailError, { error: errorMessage(task.error) })}
        </span>
      </div>
      <Button
        type="button"
        size="sm"
        variant="outline"
        loading={task.isFetching}
        onClick={() => void task.refetch()}
      >
        {automationsText.retryRefresh}
      </Button>
    </section>
  ) : undefined;

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="automations"
        mode="create"
        headerTitle={automationsText.guidedEditTitle}
        headerBreadcrumb={
          <DetailBackBreadcrumb
            listLabel={automationsText.rulesAndSchedulesNav}
            title={title}
            onBack={() =>
              void navigate({ to: "/automations/$automationID", params: { automationID } })
            }
          />
        }
      >
        {!t && task.error ? (
          <div data-automation-main-scroll="" className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-4 sm:p-6">
            <div className="mx-auto max-w-(--doc-width)">
              <LoadError resource="automation" error={task.error} onRetry={() => task.refetch()} />
            </div>
          </div>
        ) : !t ? (
          <div data-automation-main-scroll="" className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-4 sm:p-6">
            <div className="mx-auto grid max-w-(--doc-width) gap-4">
              <Skeleton className="h-24" />
              <Skeleton className="h-56" />
            </div>
          </div>
        ) : (
          <AutomationForm
            key={t.id}
            task={t}
            topNotice={refreshBanner}
            onDirtyChange={setDirty}
            onCancel={() =>
              void navigate({ to: "/automations/$automationID", params: { automationID } })
            }
            onSubmit={async (body) => {
              const saved = await unwrap<Automation>(
                client.PUT("/api/v1/automations/{automationID}", {
                  params: { path: { automationID } },
                  body: body as Schemas["http.UpdateAutomationReq"],
                }),
              );
              queryClient.setQueryData(automationKeys.detail(automationID), saved);
              void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
              void queryClient.invalidateQueries({ queryKey: botKeys.all() });
              void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
              toast.success(liveCopy(() => automationsText.saved));
              leaveGuard.allowNextNavigation();
              void navigate({
                to: "/automations/$automationID",
                params: { automationID },
                replace: true,
              });
            }}
          />
        )}
      </AutomationWorkbenchLayout>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={automationsText.discardEditRuleTitle}
        description={automationsText.discardEditRuleDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
