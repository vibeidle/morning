import { useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { toast } from "sonner";
import { AutomationForm, isAutomationTemplateID } from "@/components/automation-form";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import { DetailBackBreadcrumb } from "@/components/automations/workbench-ui";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { client, unwrap, type Automation, type Schemas } from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { botKeys } from "@/lib/bots";
import { mcpKeys } from "@/lib/mcp";
import { automationsText } from "@/locales/automations";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";

const automationNewRoute = getRouteApi("/app/automations/new");

export default function AutomationNewPage() {
  useLocale();
  const routeSearch = automationNewRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const initialTemplate = isAutomationTemplateID(routeSearch.template) ? routeSearch.template : undefined;

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="automations"
        mode="create"
        headerTitle={automationsText.guidedNewTitle}
        headerBreadcrumb={
          <DetailBackBreadcrumb
            listLabel={automationsText.rulesAndSchedulesNav}
            title={automationsText.guidedNewTitle}
            onBack={() => void navigate({ to: "/automations" })}
          />
        }
      >
        <AutomationForm
          showTemplates
          initialTemplate={initialTemplate}
          defaultActionKind="agent"
          defaultTrigger="message"
          defaultBotID={routeSearch.botID && routeSearch.botID !== "__standalone__" ? routeSearch.botID : ""}
          submitLabel={automationsText.createRuleSubmit}
          onDirtyChange={setDirty}
          onCancel={() => void navigate({ to: "/automations" })}
          onSubmit={async (body) => {
            const created = await unwrap<Automation>(
              client.POST("/api/v1/automations", { body: body as Schemas["http.CreateAutomationReq"] }),
            );
            void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
            void queryClient.invalidateQueries({ queryKey: botKeys.all() });
            void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
            toast.success(liveCopy(() => automationsText.automationCreated));
            leaveGuard.allowNextNavigation();
            void navigate({
              to: "/automations/$automationID",
              params: { automationID: created.id },
              replace: true,
            });
          }}
        />
      </AutomationWorkbenchLayout>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={automationsText.discardNewRuleTitle}
        description={automationsText.discardNewRuleDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
