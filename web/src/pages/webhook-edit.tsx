import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { toast } from "sonner";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { LoadError, Skeleton } from "@/components/ui/display";
import { WebhookForm } from "@/components/webhook-form";
import { client, unwrap, type Webhook } from "@/lib/api";
import { webhookName, webhooksKey } from "@/lib/webhooks";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { webhooksText } from "@/locales/webhooks";

const webhookEditRoute = getRouteApi("/app/settings/webhooks/$webhookID/edit");

export default function WebhookEditPage() {
  useLocale();
  const { webhookID } = webhookEditRoute.useParams();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const webhookQuery = useQuery({
    queryKey: [...webhooksKey, webhookID],
    queryFn: () =>
      unwrap<Webhook>(client.GET("/api/v1/webhooks/{webhookID}", { params: { path: { webhookID } } })),
  });

  const w = webhookQuery.data;
  const displayName = webhookName(w);

  return (
    <>
      <PageHeader
        title={webhooksText.edit}
        crumbs={[
          { label: webhooksText.webhooks, link: { to: "/webhooks" } },
          {
            label: displayName || webhookID,
            link: { to: "/webhooks/$webhookID", params: { webhookID } },
          },
        ]}
      />

      {webhookQuery.error ? (
        <Page width="settings">
          <LoadError
            resource="webhook"
            error={webhookQuery.error}
            onRetry={() => void webhookQuery.refetch()}
          />
        </Page>
      ) : !w ? (
        <div className="mx-auto grid w-[calc(100%-2rem)] max-w-(--doc-width) gap-4 py-6 docked:w-[calc(100%-3rem)]">
          <Skeleton className="h-24" />
          <Skeleton className="h-56" />
        </div>
      ) : (
        <WebhookForm
          key={w.id}
          webhook={w}
          onDirtyChange={setDirty}
          onCancel={() =>
            void navigate({ to: "/webhooks/$webhookID", params: { webhookID } })
          }
          onSubmit={async (body) => {
            const updated = await unwrap<Webhook>(
              client.PUT("/api/v1/webhooks/{webhookID}", {
                params: { path: { webhookID } },
                body,
              }),
            );
            queryClient.setQueryData([...webhooksKey, webhookID], updated);
            void queryClient.invalidateQueries({ queryKey: webhooksKey });
            toast.success(liveCopy(() => webhooksText.savedToast));
            leaveGuard.allowNextNavigation();
            void navigate({
              to: "/webhooks/$webhookID",
              params: { webhookID },
              replace: true,
            });
          }}
        />
      )}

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
