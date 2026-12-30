import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { toast } from "sonner";
import { PageHeader } from "@/components/layout/app-layout";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { WebhookForm } from "@/components/webhook-form";
import { client, unwrap, type Webhook } from "@/lib/api";
import { webhooksKey } from "@/lib/webhooks";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { webhooksText } from "@/locales/webhooks";

export default function WebhookNewPage() {
  useLocale();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  return (
    <>
      <PageHeader
        title={webhooksText.newWebhook}
        crumbs={[{ label: webhooksText.webhooks, link: { to: "/webhooks" } }]}
      />

      <WebhookForm
        onDirtyChange={setDirty}
        onCancel={() => void navigate({ to: "/webhooks" })}
        onSubmit={async (body) => {
          const created = await unwrap<Webhook>(client.POST("/api/v1/webhooks", { body }));
          toast.success(liveCopy(() => webhooksText.createdToast));
          void queryClient.invalidateQueries({ queryKey: webhooksKey });
          leaveGuard.allowNextNavigation();
          void navigate({
            to: "/webhooks/$webhookID",
            params: { webhookID: created.id },
            replace: true,
          });
        }}
      />

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={webhooksText.discardConfirm}
        description={webhooksText.discardChangesDesc}
        confirmLabel={webhooksText.discardBtn}
        cancelLabel={webhooksText.continueEditing}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
