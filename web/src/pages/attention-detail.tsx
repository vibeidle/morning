import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { Inbox } from "lucide-react";
import { useMemo, type ReactNode } from "react";
import { toast } from "sonner";
import {
  AttentionDetailArticle,
  ExpiredOnceHeaderActions,
  PendingActionHeaderActions,
  useAttentionActionController,
} from "@/components/automations/attention-detail-body";
import {
  AttentionFilterRail,
  orderAttentionForView,
  resolveAttentionBucket,
} from "@/components/automations/attention-rail";
import {
  AutomationWorkbenchLayout,
  useDetailEscapeBack,
} from "@/components/automations/automation-shell";
import {
  OutboxDetailBody,
  OutboxDetailHeaderActions,
  useOutboxDetailController,
} from "@/components/automations/outbox-detail-view";
import { DetailBackBreadcrumb, DetailStepper } from "@/components/automations/workbench-ui";
import { Button } from "@/components/ui/button";
import { EmptyState, Skeleton } from "@/components/ui/display";
import { client, unwrap } from "@/lib/api";
import {
  attentionKeys,
  useAttention,
  useAttentionLiveRefresh,
  useResolvedAttention,
  type AttentionBucket,
  type AttentionItem,
  type PendingAction,
} from "@/lib/attention";
import { useSession } from "@/lib/auth";
import { useBots } from "@/lib/bots";
import { useChannels, useChannelsLive } from "@/lib/channels";
import { outboxKeys } from "@/lib/outbox";
import { compact } from "@/lib/query";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

const attentionDetailRoute = getRouteApi("/app/attention/$itemID");

function AttentionOutboxDetailContent({
  outboxID,
  listLabel,
  currentIndex,
  loadedCount,
  total,
  outOfList,
  onPrev,
  onNext,
  onBack,
  onOpenOutbox,
  onCompletedAction,
  filterRail,
}: {
  outboxID: string;
  listLabel: string;
  currentIndex: number;
  loadedCount: number;
  total: number;
  outOfList: boolean;
  onPrev: () => void;
  onNext: () => void;
  onBack: () => void;
  onOpenOutbox: (id: string) => void;
  onCompletedAction: () => void;
  filterRail: React.ReactNode;
}) {
  const ctrl = useOutboxDetailController(outboxID, {
    onOpenOutbox,
    onCompletedAction,
  });

  useDetailEscapeBack(onBack, !ctrl.hasConflict);

  return (
    <AutomationWorkbenchLayout
      activeView="attention"
      mode="detail"
      headerTitle={ctrl.title}
      headerBreadcrumb={<DetailBackBreadcrumb listLabel={listLabel} title={ctrl.title} onBack={onBack} />}
      headerActions={
        <div className="flex items-center gap-1.5">
          <DetailStepper
            index={currentIndex}
            loadedCount={loadedCount}
            total={total}
            outOfList={outOfList}
            disabled={ctrl.hasConflict}
            onPrev={onPrev}
            onNext={onNext}
            onBackToList={onBack}
          />
          <OutboxDetailHeaderActions ctrl={ctrl} />
        </div>
      }
      filterSections={filterRail}
    >
      <section aria-label={workbenchText.attentionOutboxDetailAria} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <OutboxDetailBody ctrl={ctrl} />
      </section>
    </AutomationWorkbenchLayout>
  );
}

export default function AttentionDetailPage() {
  useLocale();
  const { isAdmin } = useSession();
  const { itemID } = attentionDetailRoute.useParams();
  const search = attentionDetailRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const bucket = resolveAttentionBucket(search.bucket);
  const botID = search.botID ?? "";
  const q = search.q ?? "";
  const isResolved = bucket === "resolved";

  useChannels();
  useChannelsLive();
  const botsQuery = useBots(isAdmin);
  const bots = useMemo(() => botsQuery.data ?? [], [botsQuery.data]);

  const pendingQuery = useAttention(isResolved ? "all" : bucket, isAdmin && !isResolved, botID, q);
  const resolvedQuery = useResolvedAttention(isAdmin && isResolved, botID, q);
  const countsQuery = useAttention("all", isAdmin && isResolved, botID, q);

  const counts = (isResolved ? countsQuery.data?.counts : pendingQuery.data?.counts) ?? {
    all: 0,
    outbox: 0,
    action: 0,
    question: 0,
    attention: 0,
  };
  const truncated = Boolean(isResolved ? countsQuery.data?.truncated : pendingQuery.data?.truncated);

  const rawItems: AttentionItem[] = useMemo(() => {
    if (isResolved) {
      return (resolvedQuery.data?.pages ?? []).flatMap((p) => p.items ?? []);
    }
    return pendingQuery.data?.items ?? [];
  }, [isResolved, pendingQuery.data?.items, resolvedQuery.data?.pages]);

  const items = useMemo(() => orderAttentionForView(rawItems, bucket), [rawItems, bucket]);
  const listPending = isResolved ? resolvedQuery.isPending : pendingQuery.isPending;

  useAttentionLiveRefresh();

  const listSearch = useMemo(
    () =>
      compact({
        bucket: bucket === "all" ? undefined : bucket,
        botID: botID || undefined,
        q: q || undefined,
      }),
    [bucket, botID, q],
  );

  const backToList = () => {
    void navigate({ to: "/attention", search: listSearch });
  };

  const currentIndex = items.findIndex((it) => it.id === itemID);
  const activeItem = currentIndex >= 0 ? items[currentIndex] : undefined;
  const outOfList = !listPending && currentIndex < 0;

  const directActionID = outOfList && itemID.startsWith("act_") ? itemID : "";
  const directActionQuery = useQuery({
    queryKey: attentionKeys.directAction(directActionID),
    enabled: isAdmin && Boolean(directActionID),
    retry: false,
    queryFn: async () => {
      const res = await unwrap<PendingAction>(
        client.GET("/api/v1/pending-actions/{actionID}", {
          params: { path: { actionID: directActionID } },
        }),
      );
      if (res && typeof res === "object" && "id" in res && res.id === directActionID && typeof res.state === "string") {
        return res;
      }
      return null;
    },
  });

  const directActionItem: AttentionItem | undefined = useMemo(() => {
    if (directActionQuery.isError) return undefined;
    const pa = directActionQuery.data;
    if (!pa) return undefined;
    const kind =
      pa.state === "pending"
        ? "pending_action"
        : pa.state === "uncertain"
          ? "action_uncertain"
          : "action_resolved";
    const itemBucket: AttentionBucket =
      pa.state === "pending"
        ? "action"
        : pa.state === "uncertain"
          ? "attention"
          : "resolved";
    return {
      id: pa.id,
      bucket: itemBucket,
      kind,
      title: pa.toolTitle || pa.toolID,
      summary: pa.toolID,
      status: pa.state,
      botID: pa.botID,
      automationID: pa.automationID,
      runID: pa.runID,
      createdAt: pa.createdAt,
      updatedAt: pa.updatedAt,
      pendingAction: pa,
    };
  }, [directActionQuery.data, directActionQuery.isError]);

  const resolvedItem = activeItem ?? directActionItem;

  useDetailEscapeBack(backToList, !resolvedItem?.outbox?.id);

  const stepToIndex = (nextIdx: number) => {
    const target = items[nextIdx];
    if (!target?.id) return;
    void navigate({
      to: "/attention/$itemID",
      params: { itemID: target.id },
      search: listSearch,
      replace: true,
    });
  };

  const refreshAttentionCaches = () => {
    void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
    void queryClient.invalidateQueries({ queryKey: attentionKeys.directActionAll() });
    void queryClient.invalidateQueries({ queryKey: outboxKeys.all() });
    if (directActionID) void directActionQuery.refetch();
  };

  const advanceToNext = () => {
    if (isResolved || currentIndex < 0) return;
    const currentItem = items[currentIndex];
    const sameGroup =
      bucket === "all" && currentItem
        ? items.filter((it) => it.bucket === currentItem.bucket)
        : items;
    const groupIdx = sameGroup.findIndex((it) => it.id === itemID);
    const nextTarget = groupIdx >= 0 ? sameGroup[groupIdx + 1] ?? sameGroup[groupIdx - 1] : undefined;
    if (nextTarget?.id) {
      void navigate({
        to: "/attention/$itemID",
        params: { itemID: nextTarget.id },
        search: listSearch,
        replace: true,
      });
    } else {
      toast.success(liveCopy(() => workbenchText.groupCompletedToast));
      void navigate({
        to: "/attention",
        search: listSearch,
        replace: true,
      });
    }
  };

  const advanceAfterOutboxComplete = () => {
    refreshAttentionCaches();
    advanceToNext();
  };

  const openOutboxDetail = (nextOutboxID: string) => {
    void navigate({
      to: "/outbox/$outboxID",
      params: { outboxID: nextOutboxID },
    });
  };

  const filterRail = (
    <AttentionFilterRail
      bucket={bucket}
      botID={botID}
      bots={bots}
      counts={counts}
      truncated={truncated}
      onSelectBucket={(nextBucket) =>
        void navigate({
          to: "/attention",
          search: compact({
            bucket: nextBucket === "all" ? undefined : nextBucket,
            botID: botID || undefined,
            q: q || undefined,
          }),
        })
      }
      onSelectBot={(nextBotID) =>
        void navigate({
          to: "/attention",
          search: compact({
            bucket: bucket === "all" ? undefined : bucket,
            botID: nextBotID || undefined,
            q: q || undefined,
          }),
        })
      }
    />
  );

  const groupTotal = isResolved
    ? items.length
    : bucket === "all"
      ? (counts.all ?? 0)
      : bucket === "outbox"
        ? (counts.outbox ?? 0)
        : bucket === "action"
          ? (counts.action ?? 0)
          : bucket === "question"
            ? (counts.question ?? 0)
            : (counts.attention ?? 0);

  if (resolvedItem?.outbox?.id) {
    return (
      <AttentionOutboxDetailContent
        key={resolvedItem.outbox.id}
        outboxID={resolvedItem.outbox.id}
        listLabel={workbenchText.navAttention}
        currentIndex={currentIndex}
        loadedCount={items.length}
        total={Math.max(groupTotal, items.length)}
        outOfList={outOfList}
        onPrev={() => stepToIndex(currentIndex - 1)}
        onNext={() => stepToIndex(currentIndex + 1)}
        onBack={backToList}
        onOpenOutbox={openOutboxDetail}
        onCompletedAction={advanceAfterOutboxComplete}
        filterRail={filterRail}
      />
    );
  }

  if (resolvedItem) {
    return (
      <AttentionItemDetailContent
        key={resolvedItem.id}
        item={resolvedItem}
        currentIndex={currentIndex}
        loadedCount={items.length}
        total={Math.max(groupTotal, items.length)}
        outOfList={outOfList}
        onPrev={() => stepToIndex(currentIndex - 1)}
        onNext={() => stepToIndex(currentIndex + 1)}
        onBack={backToList}
        onChanged={refreshAttentionCaches}
        onCompleted={advanceToNext}
        filterRail={filterRail}
      />
    );
  }

  const title = workbenchText.attentionDetailTitle;

  return (
    <AutomationWorkbenchLayout
      activeView="attention"
      mode="detail"
      headerTitle={title}
      headerBreadcrumb={<DetailBackBreadcrumb listLabel={workbenchText.navAttention} title={title} onBack={backToList} />}
      headerActions={
        <div className="flex items-center gap-1.5">
          <DetailStepper
            index={currentIndex}
            loadedCount={items.length}
            total={Math.max(groupTotal, items.length)}
            outOfList={outOfList}
            onPrev={() => stepToIndex(currentIndex - 1)}
            onNext={() => stepToIndex(currentIndex + 1)}
            onBackToList={backToList}
          />
        </div>
      }
      filterSections={filterRail}
    >
      <section aria-label={workbenchText.attentionDetailTitle} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        {listPending || (directActionID && directActionQuery.isPending) ? (
          <div className="mx-auto box-content max-w-(--doc-width) px-6 py-7 sm:px-10">
            <Skeleton className="h-48" />
          </div>
        ) : (
          <div className="flex min-h-[320px] items-center justify-center p-6">
            <EmptyState
              icon={<Inbox />}
              title={workbenchText.attentionGoneTitle}
              description={workbenchText.attentionGoneDesc}
              action={
                <Button type="button" size="sm" onClick={backToList}>
                  {workbenchText.backToList}
                </Button>
              }
            />
          </div>
        )}
      </section>
    </AutomationWorkbenchLayout>
  );
}

function AttentionItemDetailContent({
  item,
  currentIndex,
  loadedCount,
  total,
  outOfList,
  onPrev,
  onNext,
  onBack,
  onChanged,
  onCompleted,
  filterRail,
}: {
  item: AttentionItem;
  currentIndex: number;
  loadedCount: number;
  total: number;
  outOfList: boolean;
  onPrev: () => void;
  onNext: () => void;
  onBack: () => void;
  onChanged: () => void;
  onCompleted: () => void;
  filterRail: ReactNode;
}) {
  useLocale();
  const actionCtrl = useAttentionActionController(item, {
    onChanged,
    onCompleted,
  });

  return (
    <AutomationWorkbenchLayout
      activeView="attention"
      mode="detail"
      headerTitle={item.title}
      headerBreadcrumb={<DetailBackBreadcrumb listLabel={workbenchText.navAttention} title={item.title} onBack={onBack} />}
      headerActions={
        <div className="flex items-center gap-1.5">
          <DetailStepper
            index={currentIndex}
            loadedCount={loadedCount}
            total={total}
            outOfList={outOfList}
            onPrev={onPrev}
            onNext={onNext}
            onBackToList={onBack}
          />
          {actionCtrl && <PendingActionHeaderActions ctrl={actionCtrl} />}
          {!actionCtrl && item.kind === "automation_expired_once" && item.automationAlert && (
            <ExpiredOnceHeaderActions
              item={item}
              onChanged={onChanged}
              onCompleted={onCompleted}
            />
          )}
        </div>
      }
      filterSections={filterRail}
    >
      <section aria-label={workbenchText.attentionDetailTitle} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <AttentionDetailArticle
          item={item}
          actionCtrl={actionCtrl}
          onChanged={onChanged}
          onCompleted={onCompleted}
        />
      </section>
    </AutomationWorkbenchLayout>
  );
}
