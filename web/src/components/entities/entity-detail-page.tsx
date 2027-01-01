import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  Briefcase,
  ChevronDown,
  ChevronUp,
  GitMerge,
  Globe,
  Hash,
  Mail,
  MessageSquare,
  Phone,
  Pin,
  Plus,
  RefreshCw,
  Sparkles,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { EntityContentTab } from "@/components/entities/entity-content-tab";
import { EntityMessagesTab } from "@/components/entities/entity-messages-tab";
import { EntityOverviewTab } from "@/components/entities/entity-overview-tab";
import { EntityRelationsTab } from "@/components/entities/entity-relations-tab";
import {
  archivedCoverageExclusions,
  buildChannelFallbackNames,
  CopyableChip,
  CoverageNotice,
  formatMessageCount30d,
  TagPill,
} from "@/components/entities/entity-ui";
import { PageHeader } from "@/components/layout/app-layout";
import { SourceAvatar } from "@/components/source-avatar";
import { SummarizeDialog } from "@/components/summarize-dialog";
import { LoadError, Skeleton, Spinner, Timestamp } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type AnnotateIdentitiesResp,
  type Channel,
  type IdentityContentResp,
  type IdentityDetail,
  type IdentityGroupsResp,
  type IdentityMessagesResp,
  type IdentityRelationsResp,
  type IdentitySessionsResp,
  type IdentityStatsResp,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { chatLink } from "@/lib/chat-link";
import {
  archiveReasonLabel,
  channelTypeShort,
  entityKeys,
  invalidateEntityQueries,
  resolveEntityMemberKey,
  type EntityDetailTab,
  type EntityScope,
} from "@/lib/entities";
import { compact } from "@/lib/query";
import { isRemoteConnected, remotesListQuery } from "@/lib/remotes";
import { cn } from "@/lib/utils";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function DetailTabButton({
  id,
  active,
  label,
  count,
  onClick,
}: {
  id: string;
  active: boolean;
  label: string;
  count?: number;
  onClick: () => void;
}) {
  return (
    <button
      id={id}
      type="button"
      role="tab"
      aria-selected={active}
      onClick={onClick}
      className={cn(
        "relative flex shrink-0 items-center gap-1.5 py-2.5 font-medium transition-colors",
        active ? "text-foreground" : "text-muted-foreground hover:text-foreground",
      )}
    >
      <span>{label}</span>
      {typeof count === "number" && (
        <span className="font-mono text-[11px] text-faint tabular">{count}</span>
      )}
      {active && <span className="absolute right-0 bottom-0 left-0 border-b-2 border-foreground" />}
    </button>
  );
}

/** EntityDetailPage renders the full-width V3 Neon independent detail page with flat peer breadcrumbs, multi-account switcher, 5-cell metrics, and 4 horizontal tabs. */
export function EntityDetailPage({
  identityURI,
  scope,
  tab,
  isAdmin,
  channels,
  positionInfo,
  onBackToList,
  onPrevEntity,
  onNextEntity,
  onJumpEntity,
  onChangeScope,
  onChangeTab,
}: {
  identityURI: string;
  scope: EntityScope;
  tab: EntityDetailTab;
  isAdmin: boolean;
  channels?: readonly Channel[];
  positionInfo?: { index: number; total: number } | null;
  onBackToList: () => void;
  onPrevEntity?: () => void;
  onNextEntity?: () => void;
  onJumpEntity: (uri: string, nextScope?: EntityScope) => void;
  onChangeScope: (nextScope: EntityScope, targetURI?: string) => void;
  onChangeTab: (nextTab: EntityDetailTab) => void;
}) {
  const locale = useLocale();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [addingLabel, setAddingLabel] = useState(false);
  const [newLabel, setNewLabel] = useState("");
  const [pendingAction, setPendingAction] = useState<"chat" | "analyze" | null>(null);
  const [summarizeTarget, setSummarizeTarget] = useState<{
    channelID: string;
    sessionID: string;
    name: string;
  } | null>(null);
  const mountedRef = useRef(true);
  const activeContextRef = useRef("");
  const actionSeqRef = useRef(0);
  const openingChat = pendingAction === "chat";
  const openingAnalyze = pendingAction === "analyze";

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      actionSeqRef.current += 1;
    };
  }, []);

  useEffect(() => {
    actionSeqRef.current += 1;
    setPendingAction(null);
  }, [identityURI, scope]);

  const detailQuery = useQuery({
    queryKey: entityKeys.detail(identityURI, scope),
    queryFn: () =>
      unwrap<IdentityDetail>(
        client.GET("/api/v1/identities/detail", {
          params: { query: { uri: identityURI, scope } },
        }),
      ),
    retry: false,
  });

  const detail = detailQuery.data;
  const isGroup = detail?.kind === "group";
  const memberKey = resolveEntityMemberKey(detail, identityURI, scope);
  const remotesQuery = useQuery({
    ...remotesListQuery(),
    enabled: isAdmin && Boolean(detail?.orphaned && detail.archiveReason === "channel_removed"),
    retry: false,
  });

  const previewMessagesQuery = useQuery({
    queryKey: entityKeys.messagesPreview(identityURI, scope, 3, memberKey),
    enabled: Boolean(detail) && tab === "overview",
    queryFn: () =>
      unwrap<IdentityMessagesResp>(
        client.GET("/api/v1/identities/messages", {
          params: { query: { uri: identityURI, scope, sessionKind: "all", limit: 3 } },
        }),
      ),
    retry: false,
  });

  const groupsQuery = useInfiniteQuery({
    queryKey: entityKeys.groupsInfinite(identityURI, scope, memberKey),
    enabled: Boolean(detail) && !isGroup && (tab === "overview" || tab === "relations"),
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<IdentityGroupsResp>(
        client.GET("/api/v1/identities/groups", {
          params: {
            query: {
              uri: identityURI,
              ...compact({
                scope,
                after: pageParam,
                limit: 100,
              }),
            },
          },
        }),
      ),
    getNextPageParam: (lastPage, allPages) => {
      const loaded = allPages.reduce((sum, page) => sum + (page.items?.length ?? 0), 0);
      if (loaded >= (lastPage.total ?? 0) || !lastPage.items?.length) return undefined;
      return lastPage.items[lastPage.items.length - 1]?.groupURI || undefined;
    },
    retry: false,
  });

  const relationsQuery = useQuery({
    queryKey: entityKeys.relations(identityURI, scope, memberKey),
    enabled: Boolean(detail) && (tab === "overview" || tab === "relations"),
    queryFn: () =>
      unwrap<IdentityRelationsResp>(
        client.GET("/api/v1/identities/relations", {
          params: { query: { uri: identityURI, scope } },
        }),
      ),
    retry: false,
  });

  const sessionsQuery = useQuery({
    queryKey: entityKeys.sessions(identityURI, scope, 20, memberKey),
    enabled: Boolean(detail),
    queryFn: () =>
      unwrap<IdentitySessionsResp>(
        client.GET("/api/v1/identities/sessions", {
          params: { query: { uri: identityURI, scope, limit: 20 } },
        }),
      ),
    retry: false,
  });

  const contentSummaryQuery = useQuery({
    queryKey: entityKeys.contentSummary(identityURI, scope, memberKey),
    enabled: Boolean(detail),
    queryFn: () =>
      unwrap<IdentityContentResp>(
        client.GET("/api/v1/identities/content", {
          params: { query: { uri: identityURI, scope, kind: "all", limit: 1 } },
        }),
      ),
    retry: false,
  });

  const statsQuery = useQuery({
    queryKey: entityKeys.stats(identityURI, scope, memberKey),
    enabled: Boolean(detail?.stats?.messageCount30dPending),
    queryFn: () =>
      unwrap<IdentityStatsResp>(
        client.GET("/api/v1/identities/stats", {
          params: { query: { uri: identityURI, scope } },
        }),
      ),
    retry: false,
  });

  const annotateMutation = useMutation({
    mutationFn: (body: {
      addLabels?: string[];
      removeLabels?: string[];
      pinned?: boolean;
    }) =>
      unwrap<AnnotateIdentitiesResp>(
        client.POST("/api/v1/identities/annotate", {
          body: { uri: identityURI, scope, ...body },
        }),
      ),
    onSuccess: (resp, vars) => {
      invalidateEntityQueries(queryClient, resp.writtenURIs ?? [identityURI]);
      if (vars.addLabels?.length) toast.success(entitiesText.labelAdded);
      else if (vars.removeLabels?.length) toast.success(entitiesText.labelRemoved);
      else if (vars.pinned === true) toast.success(entitiesText.pinnedToast);
      else if (vars.pinned === false) toast.success(entitiesText.unpinnedToast);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const refreshMutation = useMutation({
    mutationFn: async () => {
      if (!detail) return;
      if (detail.kind === "group") {
        await unwrap(
          client.GET("/api/v1/channels/{channelID}/groups/{groupID}", {
            params: {
              path: { channelID: detail.channelID, groupID: detail.sourceID },
              query: { flush: true },
            },
          }),
        );
      } else {
        await unwrap(
          client.GET("/api/v1/channels/{channelID}/contacts/{contactID}", {
            params: {
              path: { channelID: detail.channelID, contactID: detail.sourceID },
              query: { flush: true },
            },
          }),
        );
      }
    },
    onSuccess: () => {
      invalidateEntityQueries(queryClient, [identityURI]);
      toast.success(entitiesText.sourceRefreshed);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const displayName = detail?.name || detail?.sourceID || entitiesText.unknownName;

  const headerBreadcrumb = (
    <nav
      aria-label={entitiesText.peopleGroups}
      data-entity-breadcrumb=""
      className="flex min-w-0 items-center gap-0.5 text-sm"
    >
      <button
        type="button"
        onClick={onBackToList}
        className="app-no-drag inline-flex h-[26px] shrink-0 items-center rounded-control px-1.5 text-sm text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
      >
        {entitiesText.peopleGroups}
      </button>
      <span className="shrink-0 text-faint" aria-hidden>
        /
      </span>
      <span aria-current="page" className="inline-flex h-[26px] min-w-0 items-center px-1.5">
        <span className="max-w-[420px] truncate font-semibold text-foreground">{displayName}</span>
      </span>
    </nav>
  );

  const headerStatus = positionInfo ? (
    <div className="flex shrink-0 items-center gap-1 text-xs text-muted-foreground">
      <span className="mr-1 font-mono text-[11px] tabular">
        {positionInfo.index + 1} / {positionInfo.total}
      </span>
      <button
        type="button"
        disabled={!onPrevEntity}
        onClick={onPrevEntity}
        aria-label={entitiesText.prevItem}
        title={entitiesText.prevItem}
        className="app-no-drag flex size-7 items-center justify-center rounded-control transition-colors hover:bg-hover hover:text-foreground disabled:opacity-35"
      >
        <ChevronUp className="size-4" aria-hidden />
      </button>
      <button
        type="button"
        disabled={!onNextEntity}
        onClick={onNextEntity}
        aria-label={entitiesText.nextItem}
        title={entitiesText.nextItem}
        className="app-no-drag flex size-7 items-center justify-center rounded-control transition-colors hover:bg-hover hover:text-foreground disabled:opacity-35"
      >
        <ChevronDown className="size-4" aria-hidden />
      </button>
    </div>
  ) : undefined;

  if (detailQuery.isPending) {
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden bg-background">
        <PageHeader title={entitiesText.peopleGroups} breadcrumb={headerBreadcrumb} />
        <div className="mx-auto w-full max-w-[1060px] space-y-4 p-6">
          <Skeleton className="h-24" />
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </div>
      </div>
    );
  }

  if (detailQuery.error || !detail) {
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden bg-background">
        <PageHeader title={entitiesText.peopleGroups} breadcrumb={headerBreadcrumb} />
        <div className="mx-auto w-full max-w-[1060px] p-6">
          <LoadError
            resource="entity"
            error={detailQuery.error ?? new Error("Not found")}
            onRetry={() => void detailQuery.refetch()}
          />
        </div>
      </div>
    );
  }

  const activeAccount =
    detail.accounts?.find((acc) => acc.identityURI === detail.identityURI) ?? detail.accounts?.[0];
  const agg = detail.aggregatedProfile;
  const gp = detail.groupProfile;
  const stats = detail.stats;
  const channelObj = channels?.find((c) => c.id === detail.channelID);
  const channelText = channelObj ? channelLabel(channelObj) : detail.channelName || activeAccount?.channelName || detail.channelID;
  const isMultiAccount = (detail.person?.accounts.length ?? 0) >= 2;
  const labels = detail.labels ?? [];

  const orgLine = [
    scope === "account" ? activeAccount?.company : (agg?.company ?? activeAccount?.company),
    scope === "account" ? activeAccount?.department : (agg?.department ?? activeAccount?.department),
    scope === "account" ? activeAccount?.job : (agg?.job ?? activeAccount?.job),
  ]
    .filter(Boolean)
    .join(" · ");
  const locationLine = [
    scope === "account" ? activeAccount?.country : (agg?.country ?? activeAccount?.country),
    scope === "account" ? activeAccount?.province : (agg?.province ?? activeAccount?.province),
    scope === "account" ? activeAccount?.city : (agg?.city ?? activeAccount?.city),
  ]
    .filter(Boolean)
    .join(" · ");
  const genderRaw =
    scope === "account" ? activeAccount?.gender : (agg?.gender ?? activeAccount?.gender);
  const genderText =
    genderRaw === "male"
      ? entitiesText.genderMale
      : genderRaw === "female"
        ? entitiesText.genderFemale
        : "";
  const heroPhones =
    scope === "account"
      ? (activeAccount?.phones ?? [])
      : (agg?.phones ?? activeAccount?.phones ?? []);
  const heroEmails =
    scope === "account"
      ? (activeAccount?.emails ?? [])
      : (agg?.emails ?? activeAccount?.emails ?? []);
  const heroSignature =
    scope === "account"
      ? activeAccount?.signature
      : (agg?.signature ?? activeAccount?.signature);
  const heroNotePreview = isAdmin && detail.note ? detail.note.split("\n")[0] : "";
  const heroBio = !isGroup ? heroSignature || heroNotePreview : "";

  const pendingMergeCount = isAdmin ? (detail.pendingSuggestions?.length ?? 0) : 0;
  const activeContextKey = `${identityURI}|${scope}|${memberKey}`;
  activeContextRef.current = activeContextKey;

  const classifySessionsResponse = (resp: IdentitySessionsResp) => {
    const first = resp.items?.[0];
    if (first) {
      return { status: "session" as const, session: first };
    }
    const unavailable = resp.coverage?.unavailableChannels?.length ?? 0;
    const incomplete = resp.coverage?.incompleteChannels?.length ?? 0;
    if (unavailable > 0 || incomplete > 0) {
      return { status: "error" as const };
    }
    return { status: "empty" as const };
  };

  const resolveSessions = async () => {
    const queryKey = entityKeys.sessions(identityURI, scope, 20, memberKey);
    const fetchSessions = () =>
      unwrap<IdentitySessionsResp>(
        client.GET("/api/v1/identities/sessions", {
          params: { query: { uri: identityURI, scope, limit: 20 } },
        }),
      );
    const queryState = queryClient.getQueryState<IdentitySessionsResp>(queryKey);
    if (
      sessionsQuery.data != null &&
      !sessionsQuery.isFetching &&
      !sessionsQuery.isError &&
      queryState?.status === "success" &&
      !queryState.isInvalidated
    ) {
      const classified = classifySessionsResponse(sessionsQuery.data);
      if (classified.status !== "error") {
        return classified;
      }
    }
    try {
      const loaded = await queryClient.fetchQuery({
        queryKey,
        queryFn: fetchSessions,
        staleTime: 0,
      });
      return classifySessionsResponse(loaded);
    } catch {
      return { status: "error" as const };
    }
  };

  const handleOpenChat = async () => {
    if (pendingAction === "chat") return;
    const expectedContext = activeContextKey;
    const seq = ++actionSeqRef.current;
    setPendingAction("chat");
    try {
      const result = await resolveSessions();
      if (
        !mountedRef.current ||
        activeContextRef.current !== expectedContext ||
        actionSeqRef.current !== seq
      ) {
        return;
      }
      if (result.status === "session") {
        const target = chatLink({
          channelID: result.session.channelID,
          sessionID: result.session.sessionID,
        });
        void navigate(target);
        return;
      }
      if (result.status === "error") {
        toast.error(entitiesText.openChatLoadFailed);
        return;
      }
      toast.info(entitiesText.noChatSessionYet);
      void navigate({
        to: "/channels/$channelID",
        params: { channelID: detail.channelID },
        search: {},
      });
    } finally {
      if (mountedRef.current && actionSeqRef.current === seq) {
        setPendingAction(null);
      }
    }
  };

  const handleAnalyze = async () => {
    if (pendingAction === "analyze") return;
    const expectedContext = activeContextKey;
    const seq = ++actionSeqRef.current;
    setPendingAction("analyze");
    try {
      const result = await resolveSessions();
      if (
        !mountedRef.current ||
        activeContextRef.current !== expectedContext ||
        actionSeqRef.current !== seq
      ) {
        return;
      }
      if (result.status === "session") {
        setSummarizeTarget({
          channelID: result.session.channelID,
          sessionID: result.session.sessionID,
          name: displayName,
        });
        return;
      }
      if (result.status === "error") {
        toast.error(entitiesText.openChatLoadFailed);
        return;
      }
      const prompt = `@[${displayName}](${detail.identityURI})`;
      void navigate({ to: "/assistant", search: { prompt } });
    } finally {
      if (mountedRef.current && actionSeqRef.current === seq) {
        setPendingAction(null);
      }
    }
  };

  const commitNewLabel = () => {
    const trimmed = newLabel.trim();
    if (trimmed) {
      annotateMutation.mutate({ addLabels: [trimmed] });
      setNewLabel("");
    }
    setAddingLabel(false);
  };

  const sharedGroups = groupsQuery.data?.pages.flatMap((page) => page.items ?? []) ?? [];
  const sharedGroupsTotal =
    groupsQuery.data?.pages[0]?.total ?? stats?.groupCount ?? sharedGroups.length;
  const useAsyncStats = Boolean(stats?.messageCount30dPending);
  const statsPending = useAsyncStats && statsQuery.isPending;
  const messageCount30d = useAsyncStats
    ? (statsQuery.data?.messageCount30d ?? null)
    : stats?.messageCount30d;
  const messageCount30dApprox = useAsyncStats
    ? Boolean(statsQuery.data?.messageCount30dApprox)
    : Boolean(stats?.messageCount30dApprox);
  const messageCount30dCoverage = useAsyncStats
    ? (statsQuery.data?.coverage ?? detail.coverage)
    : detail.coverage;
  const relationCount = stats?.relationCount ?? relationsQuery.data?.total ?? 0;
  const groupOrMemberCount = isGroup ? (gp?.memberCount ?? 0) : sharedGroupsTotal;
  const contentTotal =
    typeof contentSummaryQuery.data?.counts.all === "number"
      ? contentSummaryQuery.data.counts.all
      : typeof stats?.refCount === "number"
        ? stats.refCount
        : detail.refCount;
  const lastActivityAt = stats?.lastActivityAt ?? detail.lastActivityAt;
  const relationTabCount = groupOrMemberCount + relationCount;

  return (
    <div
      data-entity-detail-page=""
      className="flex min-h-0 flex-1 flex-col overflow-hidden bg-background"
    >
      <PageHeader title={displayName} breadcrumb={headerBreadcrumb} status={headerStatus} />

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto max-w-[1060px] px-6 py-5 pb-20">
          <div className="space-y-4">
            <div className="flex flex-wrap items-start justify-between gap-4" data-entity-hero="">
              <div className="flex min-w-0 flex-1 items-start gap-3.5">
                <SourceAvatar
                  channelID={detail.channelID}
                  contactID={isGroup ? undefined : detail.sourceID}
                  groupID={isGroup ? detail.sourceID : undefined}
                  name={displayName}
                  id={detail.identityURI}
                  avatarURL={detail.avatarURL}
                  size={48}
                  prefetched
                />
                <div className="min-w-0 flex-1 space-y-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-[20px] leading-snug font-semibold tracking-tight text-foreground">
                      {displayName}
                    </h2>
                    {isGroup && (
                      <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium text-muted-foreground">
                        {entitiesText.groupIdentity}
                      </span>
                    )}
                    {!isGroup && genderText && (
                      <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                        {genderText}
                      </span>
                    )}
                    {detail.orphaned && (
                      <span className="rounded bg-warning-soft px-1.5 py-0.5 text-[11px] font-medium text-warning">
                        {archiveReasonLabel(detail.archiveReason)}
                      </span>
                    )}
                    {!isGroup && pendingMergeCount > 0 && (
                      <button
                        type="button"
                        onClick={() => onChangeTab("overview")}
                        className="inline-flex items-center gap-1 rounded-pill bg-warning-soft px-2 py-0.5 text-[11px] font-medium text-warning transition-opacity hover:opacity-85"
                      >
                        <GitMerge className="size-3" aria-hidden />
                        <span>
                          {formatMessage(entitiesText.mergeBadgeCount, {
                            count: pendingMergeCount,
                          })}
                        </span>
                      </button>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                    {activeAccount?.remark && activeAccount.remark !== displayName && (
                      <span className="font-medium text-foreground/85">{activeAccount.remark}</span>
                    )}
                    {activeAccount?.nickName && activeAccount.nickName !== displayName && (
                      <span>
                        {entitiesText.nickName}: {activeAccount.nickName}
                      </span>
                    )}
                    {orgLine && (
                      <span className="inline-flex items-center gap-1">
                        <Briefcase className="size-3 opacity-70" aria-hidden />
                        <span>{orgLine}</span>
                      </span>
                    )}
                    {locationLine && !isGroup && (
                      <span className="inline-flex items-center gap-1">
                        <Globe className="size-3 opacity-70" aria-hidden />
                        <span>{locationLine}</span>
                      </span>
                    )}
                    {isGroup && gp?.ownerName && (
                      <span>
                        {entitiesText.groupOwner}:{" "}
                        {gp.ownerURI ? (
                          <button
                            type="button"
                            onClick={() => onJumpEntity(gp.ownerURI!)}
                            className="font-medium text-foreground hover:underline"
                          >
                            {gp.ownerName}
                          </button>
                        ) : (
                          gp.ownerName
                        )}
                      </span>
                    )}
                    {isGroup && typeof gp?.memberCount === "number" && (
                      <span>
                        {formatMessage(entitiesText.membersCountShort, { count: gp.memberCount })}
                      </span>
                    )}
                    {!isMultiAccount && (
                      <span className="inline-flex items-center gap-1">
                        <ChannelIcon
                          type={activeAccount?.channelType ?? channelObj?.type ?? ""}
                          icon={channelObj?.icon}
                          size={12}
                          tone="tinted"
                        />
                        <span>
                          {detail.channelRemote && detail.originMorningName
                            ? `${channelText} · ${detail.originMorningName}`
                            : channelText}
                        </span>
                      </span>
                    )}
                  </div>

                  {!isGroup && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <CopyableChip
                        value={activeAccount?.alias || detail.sourceID}
                        icon={<Hash className="size-3" aria-hidden />}
                      />
                      {heroPhones.slice(0, 2).map((phone) => (
                        <CopyableChip
                          key={phone}
                          value={phone}
                          icon={<Phone className="size-3" aria-hidden />}
                        />
                      ))}
                      {heroEmails.slice(0, 2).map((email) => (
                        <CopyableChip
                          key={email}
                          value={email}
                          icon={<Mail className="size-3" aria-hidden />}
                        />
                      ))}
                    </div>
                  )}

                  {heroBio && (
                    <p className="line-clamp-2 max-w-[780px] text-xs leading-relaxed text-muted-foreground">
                      {heroBio}
                    </p>
                  )}

                  <div className="flex flex-wrap items-center gap-1.5 pt-0.5" data-hero-labels="">
                    {labels.map((label) => (
                      <TagPill
                        key={label}
                        label={label}
                        onRemove={
                          isAdmin
                            ? () => annotateMutation.mutate({ removeLabels: [label] })
                            : undefined
                        }
                      />
                    ))}
                    {isAdmin &&
                      (addingLabel ? (
                        <form
                          onSubmit={(e) => {
                            e.preventDefault();
                            commitNewLabel();
                          }}
                          className="inline-flex items-center gap-1"
                        >
                          <input
                            value={newLabel}
                            onChange={(e) => setNewLabel(e.target.value)}
                            onBlur={commitNewLabel}
                            onKeyDown={(e) => {
                              if (e.key === "Escape") {
                                e.preventDefault();
                                e.stopPropagation();
                                setNewLabel("");
                                setAddingLabel(false);
                              }
                            }}
                            aria-label={entitiesText.addLabel}
                            placeholder={entitiesText.addLabelPlaceholder}
                            autoFocus
                            className="h-5 w-24 rounded-chip border border-input bg-background px-1.5 text-[11px] outline-none focus:border-ring"
                          />
                        </form>
                      ) : (
                        <button
                          type="button"
                          onClick={() => setAddingLabel(true)}
                          className="inline-flex h-5 items-center gap-1 rounded-chip border border-dashed border-border px-1.5 text-[11px] text-muted-foreground transition-colors hover:border-foreground/40 hover:text-foreground"
                        >
                          <Plus className="size-3" aria-hidden />
                          <span>{entitiesText.addLabelShort}</span>
                        </button>
                      ))}
                  </div>
                </div>
              </div>

              <div className="flex shrink-0 items-center gap-1.5">
                <button
                  type="button"
                  disabled={detail.orphaned || openingChat}
                  onClick={() => void handleOpenChat()}
                  className="inline-flex h-8 items-center gap-1.5 rounded-control bg-primary px-3 text-xs font-medium text-primary-foreground transition-opacity hover:opacity-90 disabled:opacity-40"
                >
                  {openingChat ? (
                    <Spinner className="size-3.5" />
                  ) : (
                    <MessageSquare className="size-3.5" aria-hidden />
                  )}
                  <span>{isGroup ? entitiesText.openGroupChat : entitiesText.openChat}</span>
                </button>
                {isAdmin && (
                  <button
                    type="button"
                    disabled={openingAnalyze}
                    onClick={() => void handleAnalyze()}
                    className="inline-flex h-8 items-center gap-1.5 rounded-control border border-border bg-card px-2.5 text-xs font-medium text-foreground transition-colors hover:bg-hover disabled:opacity-50"
                  >
                    {openingAnalyze ? (
                      <Spinner className="size-3.5" />
                    ) : (
                      <Sparkles className="size-3.5 text-muted-foreground" aria-hidden />
                    )}
                    <span>{entitiesText.analyzeSummarize}</span>
                  </button>
                )}
                {isAdmin && (
                  <button
                    type="button"
                    disabled={annotateMutation.isPending}
                    onClick={() => annotateMutation.mutate({ pinned: !detail.pinned })}
                    aria-label={detail.pinned ? entitiesText.unpin : entitiesText.pin}
                    title={detail.pinned ? entitiesText.unpin : entitiesText.pin}
                    className={cn(
                      "flex size-8 items-center justify-center rounded-control border border-border transition-colors",
                      detail.pinned
                        ? "bg-foreground text-background"
                        : "bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                    )}
                  >
                    <Pin className="size-3.5" aria-hidden />
                  </button>
                )}
                {isAdmin && channelObj?.online && (
                  <button
                    type="button"
                    disabled={refreshMutation.isPending}
                    onClick={() => refreshMutation.mutate()}
                    aria-label={entitiesText.refreshSource}
                    title={entitiesText.refreshSource}
                    className="flex size-8 items-center justify-center rounded-control border border-border bg-card text-muted-foreground transition-colors hover:bg-hover hover:text-foreground disabled:opacity-50"
                  >
                    <RefreshCw
                      className={cn("size-3.5", refreshMutation.isPending && "animate-spin")}
                      aria-hidden
                    />
                  </button>
                )}
              </div>
            </div>

            {detail.orphaned && (() => {
              const archivedChannelName =
                detail.channelName || detail.accounts?.[0]?.channelName || detail.channelID;
              const originName = detail.originMorningName?.trim() || "";
              const matchedRemote = originName
                ? remotesQuery.data?.items?.find(
                    (r) => !r.local && (r.name === originName || r.alias === originName),
                  )
                : undefined;
              const originConnected = Boolean(matchedRemote && isRemoteConnected(matchedRemote));
              const confirmedDisconnected = Boolean(matchedRemote && !originConnected);
              return (
                <div
                  role="status"
                  data-archived-reason-callout={detail.archiveReason ?? "source_missing"}
                  className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-border-subtle bg-muted/40 px-3.5 py-2.5 text-xs"
                >
                  <div className="grid gap-0.5">
                    <span className="font-medium text-foreground">
                      {detail.archiveReason === "channel_disabled"
                        ? entitiesText.archivedSourceDisabledTitle
                        : detail.archiveReason === "channel_removed"
                          ? entitiesText.archivedSourceRemovedTitle
                          : entitiesText.archivedSourceMissingTitle}
                    </span>
                    <span className="text-muted-foreground">
                      {detail.archiveReason === "channel_disabled"
                        ? formatMessage(entitiesText.archivedSourceDisabledDesc, {
                            channelID: archivedChannelName,
                          })
                        : detail.archiveReason === "channel_removed"
                          ? originConnected && originName
                            ? formatMessage(entitiesText.archivedSourceRemovedConnectedDesc, {
                                channelID: archivedChannelName,
                                device: originName,
                              })
                            : formatMessage(entitiesText.archivedSourceRemovedDesc, {
                                channelID: archivedChannelName,
                              })
                          : entitiesText.archivedSourceMissingDesc}
                    </span>
                  </div>
                  {isAdmin && detail.archiveReason === "channel_disabled" && (
                    <Link
                      to="/channels/$channelID/info"
                      params={{ channelID: detail.channelID }}
                      className="shrink-0 font-medium text-primary hover:underline whitespace-nowrap"
                    >
                      {entitiesText.goEnableChannel}
                    </Link>
                  )}
                  {isAdmin && detail.archiveReason === "channel_removed" && (
                    originConnected && matchedRemote ? (
                      <Link
                        to="/admin/remotes/$remoteID"
                        params={{ remoteID: matchedRemote.id }}
                        className="shrink-0 font-medium text-primary hover:underline whitespace-nowrap"
                      >
                        {entitiesText.goRemoteDevices}
                      </Link>
                    ) : (
                      <Link
                        to="/admin/remotes"
                        className="shrink-0 font-medium text-primary hover:underline whitespace-nowrap"
                      >
                        {confirmedDisconnected && originName
                          ? formatMessage(entitiesText.reconnectDevice, { device: originName })
                          : entitiesText.goRemoteDevices}
                      </Link>
                    )
                  )}
                </div>
              );
            })()}

            {isMultiAccount && detail.person && (
              <div
                role="group"
                aria-label={entitiesText.accountScopeAria}
                data-account-scope-bar=""
                className="flex items-center gap-1.5 overflow-x-auto pb-0.5"
              >
                <button
                  type="button"
                  onClick={() => onChangeScope("all")}
                  aria-pressed={scope === "all"}
                  className={cn(
                    "inline-flex h-7 shrink-0 items-center rounded-pill px-3 text-xs font-medium transition-colors",
                    scope === "all"
                      ? "bg-foreground text-background"
                      : "border border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  {formatMessage(entitiesText.allAccounts, {
                    count: detail.person.accounts.length,
                  })}
                </button>
                {detail.person.accounts.map((acc) => {
                  const active = scope === "account" && acc.identityURI === detail.identityURI;
                  const ch = channels?.find((c) => c.id === acc.channelID);
                  const shortType = channelTypeShort(acc.channelType, locale === "zh-Hans");
                  return (
                    <button
                      key={acc.identityURI}
                      type="button"
                      onClick={() => onChangeScope("account", acc.identityURI)}
                      aria-pressed={active}
                      className={cn(
                        "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-pill px-3 text-xs transition-colors",
                        active
                          ? "bg-foreground font-medium text-background"
                          : "border border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                      )}
                    >
                      <ChannelIcon type={acc.channelType ?? ""} icon={ch?.icon} size={12} tone="tinted" />
                      <span>{ch ? channelLabel(ch) : shortType || acc.channelID}</span>
                    </button>
                  );
                })}
              </div>
            )}

            <div
              data-overview-metrics=""
              className="grid grid-cols-2 gap-px overflow-hidden rounded-card border border-border bg-border sm:grid-cols-5"
            >
              <button
                type="button"
                onClick={() => onChangeTab("messages")}
                className="bg-card px-3.5 py-2.5 text-left transition-colors hover:bg-hover"
              >
                <div className="text-[11px] text-muted-foreground">
                  {entitiesText.metricMessages30d}
                </div>
                <div className="mt-0.5 truncate text-[15px] font-semibold text-foreground tabular">
                  {statsPending ? (
                    <Skeleton className="h-5 w-10" />
                  ) : (
                    formatMessageCount30d(
                      messageCount30d,
                      messageCount30dCoverage,
                      messageCount30dApprox,
                    )
                  )}
                </div>
              </button>

              <button
                type="button"
                onClick={() => onChangeTab("messages")}
                className="bg-card px-3.5 py-2.5 text-left transition-colors hover:bg-hover"
              >
                <div className="text-[11px] text-muted-foreground">
                  {entitiesText.metricLastActive}
                </div>
                <div className="mt-0.5 truncate text-[15px] font-semibold text-foreground tabular">
                  {lastActivityAt ? <Timestamp value={lastActivityAt} /> : "—"}
                </div>
              </button>

              <button
                type="button"
                onClick={() => onChangeTab("relations")}
                className="bg-card px-3.5 py-2.5 text-left transition-colors hover:bg-hover"
              >
                <div className="text-[11px] text-muted-foreground">
                  {isGroup ? entitiesText.metricMembers : entitiesText.metricSharedGroups}
                </div>
                <div className="mt-0.5 truncate text-[15px] font-semibold text-foreground tabular">
                  {groupOrMemberCount}
                </div>
              </button>

              <button
                type="button"
                onClick={() => onChangeTab("content")}
                className="bg-card px-3.5 py-2.5 text-left transition-colors hover:bg-hover"
              >
                <div className="text-[11px] text-muted-foreground">
                  {entitiesText.metricContent}
                </div>
                <div className="mt-0.5 truncate text-[15px] font-semibold text-foreground tabular">
                  {typeof contentTotal === "number" ? contentTotal : "—"}
                </div>
              </button>

              <button
                type="button"
                onClick={() => onChangeTab("relations")}
                className="bg-card px-3.5 py-2.5 text-left transition-colors hover:bg-hover"
              >
                <div className="text-[11px] text-muted-foreground">
                  {entitiesText.metricRelations}
                </div>
                <div className="mt-0.5 truncate text-[15px] font-semibold text-foreground tabular">
                  {relationCount}
                </div>
              </button>
            </div>

            {tab !== "messages" && tab !== "content" && (
              <CoverageNotice
                coverage={detail.coverage}
                channels={channels}
                context="detail"
                excludeChannelIDs={archivedCoverageExclusions(detail)}
                fallbackNames={buildChannelFallbackNames(detail)}
              />
            )}

            <div
              role="tablist"
              aria-label={entitiesText.detailTabsAria}
              className="flex items-center gap-6 overflow-x-auto border-b border-border text-[13px]"
            >
              <DetailTabButton
                id="tab-overview"
                active={tab === "overview"}
                label={entitiesText.tabOverview}
                onClick={() => onChangeTab("overview")}
              />
              <DetailTabButton
                id="tab-messages"
                active={tab === "messages"}
                label={entitiesText.tabMessages}
                count={typeof messageCount30d === "number" ? messageCount30d : undefined}
                onClick={() => onChangeTab("messages")}
              />
              <DetailTabButton
                id="tab-relations"
                active={tab === "relations"}
                label={isGroup ? entitiesText.tabMembersAndRelations : entitiesText.tabRelations}
                count={relationTabCount}
                onClick={() => onChangeTab("relations")}
              />
              <DetailTabButton
                id="tab-content"
                active={tab === "content"}
                label={entitiesText.tabContent}
                count={typeof contentTotal === "number" ? contentTotal : undefined}
                onClick={() => onChangeTab("content")}
              />
            </div>
          </div>

          {tab === "overview" && (
            <EntityOverviewTab
              key={`${detail.identityURI}:${scope}`}
              detail={detail}
              scope={scope}
              isAdmin={isAdmin}
              channels={channels}
              recentMessages={previewMessagesQuery.data?.items ?? []}
              recentMessagesLoading={previewMessagesQuery.isPending}
              recentMessagesError={previewMessagesQuery.error}
              onRetryRecentMessages={() => void previewMessagesQuery.refetch()}
              sharedGroups={sharedGroups}
              sharedGroupsTotal={sharedGroupsTotal}
              sharedGroupsLoading={groupsQuery.isPending}
              sharedGroupsError={groupsQuery.error}
              onRetrySharedGroups={() => void groupsQuery.refetch()}
              relations={relationsQuery.data?.items ?? []}
              onSelectTab={onChangeTab}
              onJumpEntity={(uri) => onJumpEntity(uri)}
              onSelectAccountScope={(accURI) => onChangeScope("account", accURI)}
            />
          )}

          {tab === "messages" && (
            <EntityMessagesTab
              identityURI={detail.identityURI}
              scope={scope}
              memberKey={memberKey}
              isGroup={isGroup}
              channels={channels}
              detailCoverage={detail.coverage}
              excludeChannelIDs={archivedCoverageExclusions(detail)}
              fallbackChannelNames={buildChannelFallbackNames(detail)}
            />
          )}

          {tab === "relations" && (
            <EntityRelationsTab
              detail={detail}
              isAdmin={isAdmin}
              channels={channels}
              sharedGroups={sharedGroups}
              sharedGroupsTotal={sharedGroupsTotal}
              sharedGroupsLoading={groupsQuery.isPending}
              sharedGroupsError={groupsQuery.error}
              sharedGroupsFetchNextError={groupsQuery.isFetchNextPageError}
              sharedGroupsHasNextPage={Boolean(groupsQuery.hasNextPage)}
              sharedGroupsFetchingNextPage={groupsQuery.isFetchingNextPage}
              onFetchNextSharedGroups={() => void groupsQuery.fetchNextPage()}
              onRetrySharedGroups={() => void groupsQuery.refetch()}
              relations={relationsQuery.data?.items ?? []}
              relationsLoading={relationsQuery.isPending}
              relationsError={relationsQuery.error}
              onRetryRelations={() => void relationsQuery.refetch()}
              onJumpEntity={(uri) => onJumpEntity(uri)}
            />
          )}

          {tab === "content" && (
            <EntityContentTab
              detail={detail}
              scope={scope}
              channels={channels}
              detailCoverage={detail.coverage}
              onSwitchToAllScope={() => onChangeScope("all")}
            />
          )}
        </div>
      </div>

      {summarizeTarget && (
        <SummarizeDialog
          open
          onOpenChange={(next) => {
            if (!next) setSummarizeTarget(null);
          }}
          channelID={summarizeTarget.channelID}
          sessionID={summarizeTarget.sessionID}
          targetName={summarizeTarget.name}
        />
      )}
    </div>
  );
}
