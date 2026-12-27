import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowUpRight, Plus, Search, Trash2, Users, X } from "lucide-react";
import { useEffect, useState } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { MatchBadge, presetRelationLabel } from "@/components/entities/entity-ui";
import { SourceAvatar } from "@/components/source-avatar";
import { optionClasses } from "@/components/table/editor-ui";
import { LoadError, Skeleton } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type Channel,
  type CreateIdentityRelationReq,
  type DirectoryPage,
  type EntityRelationItem,
  type GroupMember,
  type IdentityDetail,
  type IdentityGroupItem,
  type Page,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import {
  entityKeys,
  invalidateEntityQueries,
  RELATION_PRESETS,
  type GroupMemberFilter,
  type RelationCategory,
} from "@/lib/entities";
import { compact, useCursorList } from "@/lib/query";
import { cn } from "@/lib/utils";
import { formatIdentityURI } from "@/lib/workspace";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

/** EntityRelationsTab renders shared groups (for contacts) or searchable paginated group members (for groups), plus bidirectional entity relations (never counting self-accounts). */
export function EntityRelationsTab({
  detail,
  isAdmin,
  channels,
  sharedGroups,
  sharedGroupsTotal,
  sharedGroupsLoading,
  sharedGroupsError,
  sharedGroupsFetchNextError,
  sharedGroupsHasNextPage,
  sharedGroupsFetchingNextPage,
  onFetchNextSharedGroups,
  onRetrySharedGroups,
  relations,
  relationsLoading,
  relationsError,
  onRetryRelations,
  onJumpEntity,
}: {
  detail: IdentityDetail;
  isAdmin: boolean;
  channels?: readonly Channel[];
  sharedGroups: readonly IdentityGroupItem[];
  sharedGroupsTotal: number;
  sharedGroupsLoading: boolean;
  sharedGroupsError?: unknown;
  sharedGroupsFetchNextError?: boolean;
  sharedGroupsHasNextPage: boolean;
  sharedGroupsFetchingNextPage: boolean;
  onFetchNextSharedGroups: () => void;
  onRetrySharedGroups: () => void;
  relations: readonly EntityRelationItem[];
  relationsLoading: boolean;
  relationsError?: unknown;
  onRetryRelations: () => void;
  onJumpEntity: (uri: string) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const isGroup = detail.kind === "group";

  const [memberKeyword, setMemberKeyword] = useState("");
  const [debouncedMemberKeyword, setDebouncedMemberKeyword] = useState("");
  const [memberFilter, setMemberFilter] = useState<GroupMemberFilter>("all");

  useEffect(() => {
    const trimmed = memberKeyword.trim();
    if (!trimmed) {
      setDebouncedMemberKeyword("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedMemberKeyword(trimmed), 160);
    return () => window.clearTimeout(timer);
  }, [memberKeyword]);

  const membersList = useCursorList<GroupMember>(
    entityKeys.groupMembers(
      detail.channelID,
      detail.sourceID,
      debouncedMemberKeyword,
      memberFilter,
    ),
    (after) =>
      unwrap<Page<GroupMember>>(
        client.GET("/api/v1/channels/{channelID}/groups/{groupID}/members", {
          params: {
            path: { channelID: detail.channelID, groupID: detail.sourceID },
            query: compact({
              after,
              limit: 100,
              keyword: debouncedMemberKeyword || undefined,
              filter: memberFilter === "all" ? undefined : memberFilter,
            }),
          },
        }),
      ),
    { enabled: isGroup && Boolean(detail.channelID && detail.sourceID) },
  );

  const [showAddRelation, setShowAddRelation] = useState(false);
  const [relSearch, setRelSearch] = useState("");
  const [debouncedRelSearch, setDebouncedRelSearch] = useState("");
  const [relTargetURI, setRelTargetURI] = useState<string | null>(null);
  const [relCategory, setRelCategory] = useState<RelationCategory>(
    isGroup ? "mirror_group" : "partner",
  );
  const [relCustomForward, setRelCustomForward] = useState("");
  const [relCustomReverse, setRelCustomReverse] = useState("");
  const [relNote, setRelNote] = useState("");

  useEffect(() => {
    const trimmed = relSearch.trim();
    if (!trimmed) {
      setDebouncedRelSearch("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedRelSearch(trimmed), 160);
    return () => window.clearTimeout(timer);
  }, [relSearch]);

  const candidatesQuery = useQuery({
    queryKey: ["directory", "relation-picker", debouncedRelSearch],
    enabled: isAdmin && showAddRelation,
    queryFn: () =>
      unwrap<DirectoryPage>(
        client.GET("/api/v1/directory", {
          params: {
            query: compact({
              collapsePersons: true,
              keyword: debouncedRelSearch || undefined,
              limit: 12,
            }),
          },
        }),
      ),
    retry: false,
  });

  const createRelationMutation = useMutation({
    mutationFn: (body: CreateIdentityRelationReq) =>
      unwrap(client.POST("/api/v1/identities/relations", { body })),
    onSuccess: (_data, body) => {
      invalidateEntityQueries(queryClient, [detail.identityURI, body.targetURI]);
      setShowAddRelation(false);
      setRelTargetURI(null);
      setRelSearch("");
      setRelCustomForward("");
      setRelCustomReverse("");
      setRelNote("");
      toast.success(entitiesText.relationAdded);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const deleteRelationMutation = useMutation({
    mutationFn: async (relationIDs: string[]) => {
      for (const relationID of relationIDs) {
        await unwrap(
          client.DELETE("/api/v1/identities/relations/{relationID}", {
            params: { path: { relationID } },
          }),
        );
      }
    },
    onSuccess: () => {
      invalidateEntityQueries(queryClient, [detail.identityURI]);
      toast.success(entitiesText.relationRemoved);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const selfURISet = new Set([
    detail.identityURI,
    ...(detail.person?.accounts.map((a) => a.identityURI) ?? []),
  ]);
  const relationCandidates = (candidatesQuery.data?.items ?? []).filter(
    (item) => !selfURISet.has(item.identityURI),
  );

  const visiblePresets = RELATION_PRESETS.filter((preset) =>
    isGroup ? preset.scope === "group" : preset.scope === "contact",
  );

  const channelName = (channelID: string) => {
    const ch = channels?.find((c) => c.id === channelID);
    return ch ? channelLabel(ch) : channelID;
  };

  const totalMembers = membersList.total ?? detail.groupProfile?.memberCount ?? membersList.items.length;

  return (
    <div role="tabpanel" aria-labelledby="tab-relations" className="mt-5 space-y-5">
      {isGroup ? (
        <section
          data-group-members-section=""
          className="rounded-card border border-border bg-card p-4"
        >
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-xs font-semibold text-foreground tabular">
              {formatMessage(entitiesText.groupMembersCount, {
                shown: membersList.items.length,
                total: totalMembers,
              })}
            </h3>
            <div className="flex flex-wrap items-center gap-2">
              <div className="flex items-center gap-1 rounded-control bg-seg-track p-0.5 text-[11px]">
                {(
                  [
                    ["all", entitiesText.memberFilterAll],
                    ["friend", entitiesText.memberFilterFriend],
                    ["stranger", entitiesText.memberFilterStranger],
                  ] as const
                ).map(([key, label]) => (
                  <button
                    key={key}
                    type="button"
                    onClick={() => setMemberFilter(key)}
                    className={cn(
                      "rounded-[5px] px-2 py-0.5 transition-colors",
                      memberFilter === key
                        ? "bg-card font-medium text-foreground shadow-xs"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {label}
                  </button>
                ))}
              </div>

              <div className="relative w-56">
                <Search
                  className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
                  aria-hidden
                />
                <input
                  value={memberKeyword}
                  onChange={(e) => setMemberKeyword(e.target.value)}
                  aria-label={entitiesText.searchMembersPlaceholder}
                  placeholder={entitiesText.searchMembersPlaceholder}
                  className="h-7 w-full rounded-control border border-input bg-background pr-7 pl-8 text-xs outline-none focus:border-ring"
                />
                {memberKeyword && (
                  <button
                    type="button"
                    onClick={() => {
                      setMemberKeyword("");
                      setDebouncedMemberKeyword("");
                    }}
                    aria-label={entitiesText.clearSearch}
                    className="absolute top-1/2 right-1.5 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground"
                  >
                    <X className="size-3" aria-hidden />
                  </button>
                )}
              </div>
            </div>
          </div>

          {membersList.isPending ? (
            <div className="grid gap-1.5 sm:grid-cols-2 lg:grid-cols-3">
              <Skeleton className="h-12" />
              <Skeleton className="h-12" />
              <Skeleton className="h-12" />
            </div>
          ) : membersList.error ? (
            <LoadError resource="members" error={membersList.error} onRetry={membersList.retry} />
          ) : membersList.items.length === 0 ? (
            <div className="py-8 text-center text-xs text-muted-foreground">
              {entitiesText.noMatchingMembers}
            </div>
          ) : (
            <>
              <div className="grid gap-1.5 sm:grid-cols-2 lg:grid-cols-3">
                {membersList.items.map((member) => {
                  const displayName =
                    member.displayName || member.nickName || member.name || member.contactID;
                  const targetURI =
                    member.identityURI ||
                    formatIdentityURI(detail.channelID, "contact", member.contactID);
                  return (
                    <button
                      key={member.contactID}
                      type="button"
                      onClick={() => onJumpEntity(targetURI)}
                      className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted/15 px-2.5 py-2 text-left text-xs transition-colors hover:border-border hover:bg-hover"
                    >
                      <SourceAvatar
                        channelID={detail.channelID}
                        contactID={member.contactID}
                        name={displayName}
                        id={targetURI}
                        avatarURL={member.avatarURL}
                        size={28}
                        prefetched
                      />
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-1">
                          <span className="truncate font-medium text-foreground">
                            {displayName}
                          </span>
                          {member.role === "owner" && (
                            <span className="shrink-0 rounded bg-warning-soft px-1 text-[10px] text-warning">
                              {entitiesText.owner}
                            </span>
                          )}
                          {member.role === "admin" && (
                            <span className="shrink-0 rounded bg-muted px-1 text-[10px] text-muted-foreground">
                              {entitiesText.admin}
                            </span>
                          )}
                        </div>
                        <div className="truncate text-[11px] text-muted-foreground">
                          {member.nickName && member.nickName !== displayName
                            ? member.nickName
                            : member.isFriend
                              ? entitiesText.friend
                              : entitiesText.groupStranger}
                        </div>
                      </div>
                    </button>
                  );
                })}
              </div>

              {membersList.hasNextPage && (
                <div className="mt-3 text-center">
                  <button
                    type="button"
                    disabled={membersList.isFetchingNextPage}
                    onClick={() => void membersList.fetchNextPage()}
                    className="inline-flex h-7 items-center rounded-control border border-border px-3 text-xs font-medium text-foreground transition-colors hover:bg-hover disabled:opacity-50"
                  >
                    {entitiesText.loadMoreMembers}
                  </button>
                </div>
              )}
            </>
          )}
        </section>
      ) : (
        <section
          data-shared-groups-section=""
          className="rounded-card border border-border bg-card p-4"
        >
          <div className="mb-3 flex items-center justify-between">
            <h3 className="text-xs font-semibold text-foreground tabular">
              {formatMessage(entitiesText.sharedGroupsCount, {
                count: sharedGroupsTotal,
              })}
            </h3>
          </div>
          {sharedGroupsLoading && sharedGroups.length === 0 ? (
            <div className="grid gap-2 md:grid-cols-2">
              <Skeleton className="h-14" />
              <Skeleton className="h-14" />
            </div>
          ) : sharedGroupsError && sharedGroups.length === 0 ? (
            <LoadError
              resource="groups"
              error={sharedGroupsError}
              onRetry={onRetrySharedGroups}
            />
          ) : sharedGroups.length === 0 ? (
            <div className="py-5 text-center text-xs text-muted-foreground">
              {entitiesText.noSharedGroups}
            </div>
          ) : (
            <>
              <div className="grid gap-2 md:grid-cols-2">
                {sharedGroups.map((group) => (
                  <button
                    key={group.groupURI}
                    type="button"
                    onClick={() => onJumpEntity(group.groupURI)}
                    className="flex items-start gap-2.5 rounded-control border border-border-subtle bg-muted/15 p-3 text-left transition-colors hover:border-border hover:bg-hover"
                  >
                    <span className="mt-0.5 flex size-7 shrink-0 items-center justify-center rounded-control bg-muted text-muted-foreground">
                      <Users className="size-3.5" aria-hidden />
                    </span>
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        <span className="truncate text-xs font-medium text-foreground">
                          {group.groupName || group.groupID}
                        </span>
                        {group.role && group.role !== "member" && (
                          <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                            {group.role === "owner" ? entitiesText.owner : entitiesText.admin}
                          </span>
                        )}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-x-2 text-[11px] text-muted-foreground tabular">
                        <span className="inline-flex items-center gap-1">
                          <ChannelIcon
                            type={group.channelType}
                            icon={channels?.find((c) => c.id === group.channelID)?.icon}
                            size={11}
                            tone="tinted"
                          />
                          <span>{channelName(group.channelID)}</span>
                        </span>
                        {typeof group.memberCount === "number" && (
                          <span>
                            {formatMessage(entitiesText.membersCountShort, {
                              count: group.memberCount,
                            })}
                          </span>
                        )}
                        {group.memberNickName && <span>{group.memberNickName}</span>}
                      </div>
                    </div>
                    <ArrowUpRight className="mt-1 size-3.5 shrink-0 text-faint" aria-hidden />
                  </button>
                ))}
              </div>
              {sharedGroupsError ? (
                <div className="mt-3">
                  <LoadError
                    resource="groups"
                    error={sharedGroupsError}
                    disabled={sharedGroupsFetchingNextPage}
                    onRetry={
                      sharedGroupsFetchNextError ? onFetchNextSharedGroups : onRetrySharedGroups
                    }
                  />
                </div>
              ) : (
                sharedGroupsHasNextPage && (
                  <div className="mt-3 text-center">
                    <button
                      type="button"
                      disabled={sharedGroupsFetchingNextPage}
                      onClick={onFetchNextSharedGroups}
                      className="inline-flex h-7 items-center rounded-control border border-border px-3 text-xs font-medium text-foreground transition-colors hover:bg-hover disabled:opacity-50"
                    >
                      {entitiesText.loadMoreGroups}
                    </button>
                  </div>
                )
              )}
            </>
          )}
        </section>
      )}

      <section
        data-entity-relations-section=""
        className="rounded-card border border-border bg-card p-4"
      >
        <div className="mb-3 flex items-center justify-between gap-2">
          <h3 className="text-xs font-semibold text-foreground tabular">
            {formatMessage(entitiesText.relatedPeopleGroups, { count: relations.length })}
          </h3>
          {isAdmin && (
            <button
              type="button"
              onClick={() => setShowAddRelation((v) => !v)}
              className="inline-flex h-7 items-center gap-1 rounded-control border border-border bg-background px-2.5 text-xs font-medium text-foreground transition-colors hover:bg-hover"
            >
              <Plus className="size-3.5" aria-hidden />
              <span>{entitiesText.addRelation}</span>
            </button>
          )}
        </div>

        {isAdmin && showAddRelation && (
          <div className="mb-4 space-y-3 rounded-control border border-border bg-muted/25 p-3.5 text-xs">
            <div className="grid gap-3 md:grid-cols-2">
              <div className="space-y-1.5">
                <label
                  htmlFor="rel-target-search"
                  className="text-[11px] font-medium text-muted-foreground"
                >
                  {entitiesText.relationTargetLabel}
                </label>
                <input
                  id="rel-target-search"
                  value={relSearch}
                  onChange={(e) => {
                    setRelSearch(e.target.value);
                    setRelTargetURI(null);
                  }}
                  placeholder={entitiesText.relationTargetPlaceholder}
                  className="h-8 w-full rounded-control border border-input bg-background px-2.5 text-xs outline-none focus:border-ring"
                />
                <div className="max-h-36 space-y-0.5 overflow-y-auto rounded-control border border-border-subtle bg-card p-1">
                  {relationCandidates.map((cand) => {
                    const selected = relTargetURI === cand.identityURI;
                    return (
                      <button
                        key={cand.identityURI}
                        type="button"
                        onClick={() => setRelTargetURI(cand.identityURI)}
                        className={cn(
                          "flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-xs transition-colors",
                          selected ? "bg-foreground text-background" : "hover:bg-hover",
                        )}
                      >
                        <SourceAvatar
                          channelID={cand.channelID}
                          contactID={cand.kind === "contact" ? cand.sourceID : undefined}
                          groupID={cand.kind === "group" ? cand.sourceID : undefined}
                          name={cand.name || cand.sourceID}
                          id={cand.identityURI}
                          avatarURL={cand.avatarURL}
                          size={20}
                          prefetched
                        />
                        <span className="min-w-0 flex-1 truncate">
                          {cand.name || cand.sourceID}
                        </span>
                        <MatchBadge item={cand} />
                      </button>
                    );
                  })}
                </div>
              </div>

              <div className="space-y-2.5">
                <div className="space-y-1.5">
                  <label
                    htmlFor="rel-custom-forward"
                    className="text-[11px] font-medium text-muted-foreground"
                  >
                    {entitiesText.relationTypeLabel}
                  </label>
                  <div className="flex flex-wrap gap-1.5">
                    {visiblePresets.map((preset) => {
                      const active = relCategory === preset.category && !relCustomForward.trim();
                      return (
                        <button
                          key={preset.category}
                          type="button"
                          onClick={() => {
                            setRelCategory(preset.category);
                            setRelCustomForward("");
                            setRelCustomReverse("");
                          }}
                          className={cn(
                            "rounded-pill border px-2.5 py-1 text-[11px] transition-colors",
                            active
                              ? "border-foreground bg-foreground text-background"
                              : "border-border bg-card text-muted-foreground hover:text-foreground",
                          )}
                        >
                          {presetRelationLabel(preset.category, "outgoing")}
                        </button>
                      );
                    })}
                  </div>
                  <div className="grid gap-1.5 sm:grid-cols-2">
                    <input
                      id="rel-custom-forward"
                      value={relCustomForward}
                      onChange={(e) => setRelCustomForward(e.target.value)}
                      placeholder={entitiesText.relationCustomPlaceholder}
                      className="h-8 w-full rounded-control border border-input bg-background px-2.5 text-xs outline-none focus:border-ring"
                    />
                    {relCustomForward.trim() && (
                      <input
                        value={relCustomReverse}
                        onChange={(e) => setRelCustomReverse(e.target.value)}
                        aria-label={entitiesText.relationReversePlaceholder}
                        placeholder={entitiesText.relationReversePlaceholder}
                        className="h-8 w-full rounded-control border border-input bg-background px-2.5 text-xs outline-none focus:border-ring"
                      />
                    )}
                  </div>
                </div>

                <div className="space-y-1">
                  <label
                    htmlFor="rel-note"
                    className="text-[11px] font-medium text-muted-foreground"
                  >
                    {entitiesText.relationNoteLabel}
                  </label>
                  <input
                    id="rel-note"
                    value={relNote}
                    onChange={(e) => setRelNote(e.target.value)}
                    placeholder={entitiesText.relationNotePlaceholder}
                    className="h-8 w-full rounded-control border border-input bg-background px-2.5 text-xs outline-none focus:border-ring"
                  />
                </div>
              </div>
            </div>

            <div className="flex items-center justify-end gap-2">
              <button
                type="button"
                onClick={() => setShowAddRelation(false)}
                className="h-7 rounded-control border border-border px-2.5 text-xs text-muted-foreground hover:bg-hover hover:text-foreground"
              >
                {entitiesText.cancel}
              </button>
              <button
                type="button"
                disabled={!relTargetURI || createRelationMutation.isPending}
                onClick={() => {
                  if (!relTargetURI) return;
                  const customFwd = relCustomForward.trim();
                  const customRev = relCustomReverse.trim() || customFwd;
                  createRelationMutation.mutate({
                    sourceURI: detail.identityURI,
                    targetURI: relTargetURI,
                    category: customFwd ? "custom" : relCategory,
                    forwardLabel: customFwd || undefined,
                    reverseLabel: customFwd ? customRev : undefined,
                    note: relNote.trim() || undefined,
                  });
                }}
                className="h-7 rounded-control bg-primary px-3 text-xs font-medium text-primary-foreground transition-opacity hover:opacity-90 disabled:opacity-40"
              >
                {entitiesText.add}
              </button>
            </div>
          </div>
        )}

        {relationsLoading ? (
          <Skeleton className="h-16" />
        ) : relationsError ? (
          <LoadError
            resource="entity"
            error={relationsError}
            onRetry={onRetryRelations}
          />
        ) : relations.length === 0 ? (
          <div className="py-5 text-center text-xs text-muted-foreground">
            {entitiesText.noRelationsYet}
          </div>
        ) : (
          <div className="grid gap-2 md:grid-cols-2">
            {relations.map((rel) => {
              const label = presetRelationLabel(rel.category, rel.direction, rel.label);
              const peerName = rel.peer.name || rel.peer.sourceID;
              return (
                <div
                  key={rel.relationIDs.join(",")}
                  onClick={() => onJumpEntity(rel.peer.identityURI)}
                  className="group flex cursor-pointer items-start gap-3 rounded-control border border-border-subtle bg-muted/15 p-3 transition-colors hover:border-border hover:bg-hover"
                >
                  <SourceAvatar
                    channelID={rel.peer.channelID}
                    contactID={rel.peer.kind === "contact" ? rel.peer.sourceID : undefined}
                    groupID={rel.peer.kind === "group" ? rel.peer.sourceID : undefined}
                    name={peerName}
                    id={rel.peer.identityURI}
                    avatarURL={rel.peer.avatarURL}
                    size={28}
                    prefetched
                  />
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      {label && (
                        <span
                          className={cn(
                            "shrink-0 rounded-chip px-1.5 py-0.5 text-[10px] font-medium",
                            optionClasses[7],
                          )}
                        >
                          {label}
                        </span>
                      )}
                      <span className="truncate text-xs font-semibold text-foreground">
                        {peerName}
                      </span>
                    </div>
                    {isAdmin && rel.note && (
                      <p className="mt-1 text-[11px] leading-snug text-muted-foreground">
                        {rel.note}
                      </p>
                    )}
                    <div className="mt-1 text-[10px] text-faint">
                      {channelName(rel.peer.channelID)}
                    </div>
                  </div>
                  {isAdmin && (
                    <button
                      type="button"
                      disabled={deleteRelationMutation.isPending}
                      onClick={(e) => {
                        e.stopPropagation();
                        deleteRelationMutation.mutate(rel.relationIDs);
                      }}
                      aria-label={formatMessage(entitiesText.removeRelationAria, { name: peerName })}
                      title={formatMessage(entitiesText.removeRelationAria, { name: peerName })}
                      className="rounded p-1 text-muted-foreground opacity-0 transition-opacity group-hover:opacity-100 hover:bg-background hover:text-destructive focus-visible:opacity-100"
                    >
                      <Trash2 className="size-3.5" aria-hidden />
                    </button>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>
    </div>
  );
}
