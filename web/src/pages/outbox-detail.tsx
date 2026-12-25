import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { useMemo, useState } from "react";
import { toast } from "sonner";
import {
  AutomationWorkbenchLayout,
  useDetailEscapeBack,
} from "@/components/automations/automation-shell";
import {
  OutboxDetailBody,
  OutboxDetailHeaderActions,
  useOutboxDetailController,
} from "@/components/automations/outbox-detail-view";
import { OutboxFilterRail } from "@/components/automations/outbox-rail";
import { DetailBackBreadcrumb, DetailStepper } from "@/components/automations/workbench-ui";
import { useAttentionLiveRefresh } from "@/lib/attention";
import { useSession } from "@/lib/auth";
import { useBots } from "@/lib/bots";
import { useChannels, useChannelsLive } from "@/lib/channels";
import {
  markOutboxGroupExpanded,
  OUTBOX_TAB_STATUS_QUERY,
  resolveOutboxGroupForStatus,
  resolveOutboxStatusTab,
  useOutboxGroup,
  useOutboxWorkbenchGroups,
  type OutboxGroupID,
  type OutboxStatusTab,
} from "@/lib/outbox";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

const outboxDetailRoute = getRouteApi("/app/outbox/$outboxID");

function OutboxDetailContent({
  outboxID,
  activeTab,
  filters,
  listSearch,
  filterRail,
  isAdmin,
}: {
  outboxID: string;
  activeTab: OutboxStatusTab;
  filters: {
    channelID?: string;
    botID?: string;
    authorKind?: string;
    requested?: "send" | "draft";
    q?: string;
  };
  listSearch: {
    status?: string;
    channelID?: string;
    botID?: string;
    authorKind?: string;
    requested?: "send" | "draft";
    q?: string;
  };
  filterRail: React.ReactNode;
  isAdmin: boolean;
}) {
  const navigate = useNavigate();

  const ctrl = useOutboxDetailController(outboxID, {
    onOpenOutbox: (nextID) => {
      void navigate({
        to: "/outbox/$outboxID",
        params: { outboxID: nextID },
        search: listSearch,
      });
    },
    onCompletedAction: () => {
      const currentIdx = groupItems.findIndex((t) => t.id === outboxID);
      if (currentIdx < 0) return;
      const nextTarget = groupItems[currentIdx + 1] ?? groupItems[currentIdx - 1];
      if (nextTarget?.id) {
        void navigate({
          to: "/outbox/$outboxID",
          params: { outboxID: nextTarget.id },
          search: listSearch,
          replace: true,
        });
      } else {
        toast.success(liveCopy(() => workbenchText.groupCompletedToast));
        void navigate({
          to: "/outbox",
          search: listSearch,
          replace: true,
        });
      }
    },
  });

  const [lockedGroup, setLockedGroup] = useState<OutboxGroupID | null>(null);
  if (activeTab === "all" && lockedGroup === null && ctrl.task?.status) {
    setLockedGroup(resolveOutboxGroupForStatus(ctrl.task.status));
  }

  const stepGroup: OutboxGroupID =
    activeTab !== "all"
      ? activeTab
      : lockedGroup ?? (ctrl.task?.status ? resolveOutboxGroupForStatus(ctrl.task.status) : "draft");

  const groupQuery = useOutboxGroup(stepGroup, filters, {
    expanded: true,
    enabled: isAdmin && Boolean(activeTab !== "all" || ctrl.task),
  });

  const groupItems = groupQuery.items;
  const currentIndex = groupItems.findIndex((t) => t.id === outboxID);
  const outOfList = Boolean(ctrl.task) && !groupQuery.isPending && currentIndex < 0;

  const stepToIndex = (nextIdx: number) => {
    if (ctrl.hasConflict) return;
    const target = groupItems[nextIdx];
    if (!target?.id) return;
    void navigate({
      to: "/outbox/$outboxID",
      params: { outboxID: target.id },
      search: listSearch,
      replace: true,
    });
  };

  const handleBack = () => {
    if (stepGroup === "done" || stepGroup === "canceled") {
      markOutboxGroupExpanded(stepGroup);
    }
    void navigate({
      to: "/outbox",
      search: listSearch,
    });
  };

  useDetailEscapeBack(handleBack, !ctrl.hasConflict);

  return (
    <AutomationWorkbenchLayout
      activeView="outbox"
      mode="detail"
      headerTitle={ctrl.title}
      headerBreadcrumb={
        <DetailBackBreadcrumb listLabel={workbenchText.navOutbox} title={ctrl.title} onBack={handleBack} />
      }
      headerActions={
        <div className="flex items-center gap-1.5">
          <DetailStepper
            index={currentIndex}
            loadedCount={groupItems.length}
            total={groupQuery.total}
            outOfList={outOfList}
            disabled={ctrl.hasConflict}
            onPrev={() => stepToIndex(currentIndex - 1)}
            onNext={() => stepToIndex(currentIndex + 1)}
            onBackToList={handleBack}
          />
          <OutboxDetailHeaderActions ctrl={ctrl} />
        </div>
      }
      filterSections={filterRail}
    >
      <section aria-label={workbenchText.outboxDetailAria} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <OutboxDetailBody ctrl={ctrl} />
      </section>
    </AutomationWorkbenchLayout>
  );
}

export default function OutboxDetailPage() {
  useLocale();
  const { isAdmin } = useSession();
  const { outboxID } = outboxDetailRoute.useParams();
  const search = outboxDetailRoute.useSearch();
  const navigate = useNavigate();

  const activeTab = resolveOutboxStatusTab(search.status);
  const botID = search.botID ?? "";
  const authorKind = search.authorKind ?? "";
  const channelID = search.channelID ?? "";
  const requested = search.requested === "send" || search.requested === "draft" ? search.requested : undefined;
  const q = search.q ?? "";

  const channelsQuery = useChannels();
  useChannelsLive();
  const channels = channelsQuery.data ?? [];
  const botsQuery = useBots(isAdmin);
  const bots = botsQuery.data ?? [];

  useAttentionLiveRefresh();

  const filters = useMemo(
    () => ({
      channelID: channelID || undefined,
      botID: botID || undefined,
      authorKind: authorKind || undefined,
      requested,
      q: q || undefined,
    }),
    [channelID, botID, authorKind, requested, q],
  );

  const listSearch = useMemo(
    () => ({
      status: search.status,
      channelID: search.channelID,
      botID: search.botID,
      authorKind: search.authorKind,
      requested: search.requested,
      q: search.q,
    }),
    [search.status, search.channelID, search.botID, search.authorKind, search.requested, search.q],
  );

  const selectTab = (nextTab: OutboxStatusTab) => {
    void navigate({
      to: "/outbox",
      search: {
        ...listSearch,
        status: nextTab === "all" ? undefined : OUTBOX_TAB_STATUS_QUERY[nextTab],
      },
    });
  };

  const selectSender = (next: { botID?: string; authorKind?: string }) => {
    void navigate({
      to: "/outbox",
      search: {
        ...listSearch,
        botID: next.botID,
        authorKind: next.authorKind,
      },
    });
  };

  const selectChannel = (nextChannelID: string) => {
    void navigate({
      to: "/outbox",
      search: {
        ...listSearch,
        channelID: nextChannelID || undefined,
      },
    });
  };

  const workbench = useOutboxWorkbenchGroups(filters, {
    activeTab,
    manualExpanded: { done: false, canceled: false },
    enabled: isAdmin,
  });

  const filterRail = (
    <OutboxFilterRail
      activeTab={activeTab}
      counts={workbench.counts}
      botID={botID}
      authorKind={authorKind}
      channelID={channelID}
      bots={bots}
      channels={channels}
      onSelectTab={selectTab}
      onSelectSender={selectSender}
      onSelectChannel={selectChannel}
    />
  );

  return (
    <OutboxDetailContent
      key={outboxID}
      outboxID={outboxID}
      activeTab={activeTab}
      filters={filters}
      listSearch={listSearch}
      filterRail={filterRail}
      isAdmin={isAdmin}
    />
  );
}
