import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { Filter, RefreshCw, Search, Users, X } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { LoadMore, TagList, TechInfo } from "@/components/common";
import { EntityDetailPanels } from "@/components/plugins/entity-detail-panels";
import { avatarSrc, directoryRecordKey, directoryRecordQuery } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import { Avatar, EmptyState, KeyValue, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { client, errorMessage, unwrap, type Channel, type Contact, type Group, type GroupMember, type Page } from "@/lib/api";
import { channelKeys } from "@/lib/channels";
import { entityKeys, type GroupMemberFilter } from "@/lib/entities";
import { contactHandleOf, memberTitleOf } from "@/lib/message-payload";
import { compact, useCursorList } from "@/lib/query";
import { cn } from "@/lib/utils";
import { formatIdentityURI } from "@/lib/workspace";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { entitiesText } from "@/locales/entities";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

type MemberListState = ReturnType<typeof useCursorList<GroupMember>>;

/** GroupMemberList renders server-searchable (including pinyin/initials), filterable, cursor-paginated group members with optional sender filter. */
export function GroupMemberList({
  channelID,
  groupID,
  enabled = true,
  dense = false,
  members: externalMembers,
  onFilterSender,
}: {
  channelID: string;
  groupID: string;
  enabled?: boolean;
  dense?: boolean;
  members?: MemberListState;
  onFilterSender?: (contactID: string, displayName: string) => void;
}) {
  useLocale();
  const router = useRouter({ warn: false });
  const [keyword, setKeyword] = useState("");
  const [debouncedKeyword, setDebouncedKeyword] = useState("");
  const [memberFilter, setMemberFilter] = useState<GroupMemberFilter>("all");

  useEffect(() => {
    const trimmed = keyword.trim();
    if (!trimmed) {
      setDebouncedKeyword("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedKeyword(trimmed), 160);
    return () => window.clearTimeout(timer);
  }, [keyword]);

  const useServerQuery = Boolean(debouncedKeyword || memberFilter !== "all" || !externalMembers);

  const ownMembers = useCursorList<GroupMember>(
    debouncedKeyword || memberFilter !== "all"
      ? entityKeys.groupMembers(channelID, groupID, debouncedKeyword, memberFilter)
      : channelKeys.members(channelID, groupID),
    (after) =>
      unwrap<Page<GroupMember>>(
        client.GET("/api/v1/channels/{channelID}/groups/{groupID}/members", {
          params: {
            path: { channelID, groupID },
            query: compact({
              after,
              limit: 200,
              keyword: debouncedKeyword || undefined,
              filter: memberFilter === "all" ? undefined : memberFilter,
            }),
          },
        }),
      ),
    { enabled: useServerQuery && enabled && Boolean(groupID) },
  );
  const members = useServerQuery ? ownMembers : externalMembers!;

  return (
    <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-2">
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Users className="size-3.5 shrink-0" aria-hidden />
          <span className="truncate">{chatText.groupMembers}</span>
          {members.total != null && <span className="shrink-0 text-faint tabular">({members.total})</span>}
        </div>
        <div className="flex items-center gap-0.5 rounded-control bg-seg-track p-0.5 text-[11px]">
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
                "rounded-[5px] px-1.5 py-0.5 transition-colors",
                memberFilter === key
                  ? "bg-card font-medium text-foreground shadow-xs"
                  : "text-muted-foreground hover:text-foreground",
              )}
            >
              {label}
            </button>
          ))}
        </div>
      </div>

      <div className="relative flex min-w-0 items-center">
        <Search className="pointer-events-none absolute left-2 size-3.5 text-faint" aria-hidden />
        <input
          type="search"
          aria-label={chatText.filterMembers}
          placeholder={entitiesText.searchMembersPlaceholder}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          autoComplete="off"
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          className="h-7 w-full min-w-0 rounded-control border border-input bg-card pr-7 pl-7 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
        />
        {keyword && (
          <button
            type="button"
            aria-label={shared.clearSearch}
            onClick={() => {
              setKeyword("");
              setDebouncedKeyword("");
            }}
            className="absolute right-1.5 rounded p-0.5 text-faint hover:text-foreground"
          >
            <X className="size-3" aria-hidden />
          </button>
        )}
      </div>

      {members.isPending ? (
        <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-2 py-1">
          <Skeleton className="h-8" />
          <Skeleton className="h-8" />
          <Skeleton className="h-8" />
        </div>
      ) : members.error ? (
        <LoadError resource="members" error={members.error} onRetry={members.retry} />
      ) : members.items.length === 0 ? (
        <EmptyState icon={<Users />} title={channelsText.noMemberDetailsYet} />
      ) : (
        <ul className="min-w-0 divide-y divide-border-subtle">
          {members.items.map((m) => {
            const label = m.displayName || m.nickName || m.name || m.contactID;
            const memberURI = m.identityURI || formatIdentityURI(channelID, "contact", m.contactID);
            const customTitle = memberTitleOf(m.payload);
            return (
              <li key={m.contactID} className="group flex min-w-0 items-center gap-2 py-2">
                <Avatar name={label} id={m.contactID} src={avatarSrc(m.avatarURL)} size={24} />
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-1.5">
                    {router ? (
                      <Link
                        to="/entities"
                        search={{ uri: memberURI, scope: "all", tab: "overview" }}
                        className="truncate text-xs font-medium text-foreground hover:underline"
                      >
                        {label}
                      </Link>
                    ) : (
                      <p className="truncate text-xs font-medium text-foreground">{label}</p>
                    )}
                    {m.role === "owner" && (
                      <span className="shrink-0 rounded bg-warning-soft px-1 text-[10px] text-warning">
                        {entitiesText.owner}
                      </span>
                    )}
                    {m.role === "admin" && (
                      <span className="shrink-0 rounded bg-muted px-1 text-[10px] text-muted-foreground">
                        {entitiesText.admin}
                      </span>
                    )}
                    {customTitle && (
                      <span className="max-w-24 shrink-0 truncate rounded bg-primary-soft px-1 text-[10px] text-foreground">
                        {customTitle}
                      </span>
                    )}
                  </div>
                  {m.remark && <p className="truncate text-[11px] text-muted-foreground">{m.remark}</p>}
                </div>
                {onFilterSender && (
                  <div className="flex shrink-0 items-center gap-0.5">
                    {dense ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        className="size-6 text-muted-foreground hover:text-foreground"
                        aria-label={chatText.onlyTheirMessages}
                        title={chatText.onlyTheirMessages}
                        onClick={() => onFilterSender(m.contactID, label)}
                      >
                        <Filter className="size-3" aria-hidden />
                      </Button>
                    ) : (
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-6 px-1.5 text-[11px] whitespace-nowrap"
                        onClick={() => onFilterSender(m.contactID, label)}
                      >
                        <Filter className="size-3" aria-hidden />
                        {chatText.onlyTheirMessages}
                      </Button>
                    )}
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
      <LoadMore {...members} count={members.items.length} total={members.total} />
    </div>
  );
}

/** ContactProfile displays cached contact details and optional source refresh. */
export function ContactProfile({
  channel,
  contactID,
  canRefresh,
  isAdmin,
  fallbackName,
  dense = false,
  extraTechItems = [],
  headerActions,
}: {
  channel: Channel;
  contactID: string;
  canRefresh: boolean;
  isAdmin: boolean;
  fallbackName?: string;
  dense?: boolean;
  extraTechItems?: [string, string | undefined][];
  headerActions?: ReactNode;
}) {
  useLocale();
  const queryClient = useQueryClient();

  const query = useQuery({
    ...directoryRecordQuery("contact", channel.id, contactID),
    enabled: Boolean(channel.id && contactID),
  });
  const contact = query.data as Contact | null | undefined;
  const identityURI = channel.id && contactID ? formatIdentityURI(channel.id, "contact", contactID) : undefined;
  void isAdmin;

  const flush = useMutation({
    mutationFn: () =>
      unwrap<Contact>(
        client.GET("/api/v1/channels/{channelID}/contacts/{contactID}", {
          params: { path: { channelID: channel.id, contactID }, query: { flush: true } },
        }),
      ),
    onSuccess: (updated) => {
      queryClient.setQueryData(directoryRecordKey("contact", channel.id, contactID), updated);
      void queryClient.invalidateQueries({ queryKey: channelKeys.contacts(channel.id) });
      toast.success(liveCopy(() => chatText.refreshedContactDetails));
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  if (query.isPending) {
    return (
      <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-3">
        <div className="flex min-w-0 items-center gap-3">
          <Skeleton className="size-10 rounded-full" />
          <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 flex-1 gap-1.5">
            <Skeleton className="h-4 w-32" />
            <Skeleton className="h-3 w-24" />
          </div>
        </div>
        <Skeleton className="h-24" />
      </div>
    );
  }

  if (query.error) {
    return <LoadError resource="contact" error={query.error} onRetry={() => void query.refetch()} />;
  }

  const title = contact?.displayName || contact?.name || fallbackName || contactID;
  const handle = contactHandleOf(contact?.payload);

  return (
    <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
      <div className="flex min-w-0 items-start gap-3">
        <Avatar name={title} id={contactID} src={avatarSrc(contact?.avatarURL)} size={dense ? 36 : 44} />
        <div className="min-w-0 flex-1">
          <h3 className="truncate text-sm font-semibold text-foreground">{title}</h3>
          {handle && <p className="truncate text-xs text-muted-foreground">{handle}</p>}
          {contact?.name && contact.name !== title && (
            <p className="truncate text-xs text-muted-foreground">{contact.name}</p>
          )}
        </div>
      </div>

      {(headerActions || canRefresh) && (
        <div className="flex flex-wrap items-center gap-1.5">
          {headerActions}
          {canRefresh && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-7 px-2.5 text-xs"
              disabled={flush.isPending}
              onClick={() => flush.mutate()}
            >
              {flush.isPending ? <Spinner className="size-3.5" /> : <RefreshCw className="size-3.5" aria-hidden />}
              {channelsText.refreshFromSource}
            </Button>
          )}
        </div>
      )}

      {!contact ? (
        <p className="rounded-md border bg-muted/30 px-3 py-2.5 text-xs text-muted-foreground">
          {chatText.contactNotSyncedYet}
        </p>
      ) : (
        <KeyValue
          stacked={dense}
          items={[
            [channelsText.name, contact.name],
            [channelsText.note, contact.remark],
            [channelsText.phones, contact.phones?.join("、")],
            [channelsText.emails, contact.emails?.join("、")],
            [channelsText.company, [contact.company, contact.department, contact.job].filter(Boolean).join(" / ")],
            [channelsText.region, [contact.country, contact.province, contact.city].filter(Boolean).join(" ")],
            [channelsText.signature, contact.signature],
            [channelsText.labels, contact.labels?.length ? <TagList items={contact.labels} /> : undefined],
            [channelsText.groups, contact.groups?.map((g) => g.groupName || g.groupID).join("、")],
          ]}
        />
      )}

      <EntityDetailPanels
        identityURI={identityURI}
        source={{ channelID: channel.id, kind: "contact", contactID }}
        channelID={channel.id}
        channelType={channel.type}
      />

      <TechInfo stacked={dense} items={[...extraTechItems, [chatText.contactId, contact?.id ?? contactID]]} />
    </div>
  );
}

/** GroupProfile displays cached group details, announcement, member list, and source refresh. */
export function GroupProfile({
  channel,
  groupID,
  canRefresh,
  isAdmin,
  fallbackName,
  dense = false,
  extraTechItems = [],
  headerActions,
  onFilterSender,
}: {
  channel: Channel;
  groupID: string;
  canRefresh: boolean;
  isAdmin: boolean;
  fallbackName?: string;
  dense?: boolean;
  extraTechItems?: [string, string | undefined][];
  headerActions?: ReactNode;
  onFilterSender?: (contactID: string, displayName: string) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();

  const query = useQuery({
    ...directoryRecordQuery("group", channel.id, groupID),
    enabled: Boolean(channel.id && groupID),
  });
  const group = query.data as Group | null | undefined;
  const identityURI = channel.id && groupID ? formatIdentityURI(channel.id, "group", groupID) : undefined;
  void isAdmin;

  const members = useCursorList<GroupMember>(
    channelKeys.members(channel.id, groupID),
    (after) =>
      unwrap<Page<GroupMember>>(
        client.GET("/api/v1/channels/{channelID}/groups/{groupID}/members", {
          params: { path: { channelID: channel.id, groupID }, query: compact({ after, limit: 200 }) },
        }),
      ),
    { enabled: Boolean(channel.id && groupID) },
  );

  const flush = useMutation({
    mutationFn: () =>
      unwrap<Group>(
        client.GET("/api/v1/channels/{channelID}/groups/{groupID}", {
          params: { path: { channelID: channel.id, groupID }, query: { flush: true } },
        }),
      ),
    onSuccess: (updated) => {
      queryClient.setQueryData(directoryRecordKey("group", channel.id, groupID), updated);
      void queryClient.invalidateQueries({ queryKey: channelKeys.members(channel.id, groupID) });
      void queryClient.invalidateQueries({ queryKey: channelKeys.groups(channel.id) });
      toast.success(liveCopy(() => channelsText.refreshedGroupDetailsAndMembersFromThe));
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  if (query.isPending) {
    return (
      <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-3">
        <div className="flex min-w-0 items-center gap-3">
          <Skeleton className="size-10 rounded-full" />
          <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 flex-1 gap-1.5">
            <Skeleton className="h-4 w-32" />
            <Skeleton className="h-3 w-20" />
          </div>
        </div>
        <Skeleton className="h-24" />
      </div>
    );
  }

  if (query.error) {
    return <LoadError resource="groups" error={query.error} onRetry={() => void query.refetch()} />;
  }

  const title = group?.displayName || group?.name || fallbackName || groupID;

  return (
    <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
      <div className="flex min-w-0 items-start gap-3">
        <Avatar name={title} id={groupID} src={avatarSrc(group?.avatarURL)} size={dense ? 36 : 44} />
        <div className="min-w-0 flex-1">
          <div className="flex items-baseline gap-1.5">
            <h3 className="truncate text-sm font-semibold text-foreground">{title}</h3>
            {members.total != null && (
              <span className="shrink-0 text-xs text-faint tabular">{members.total}</span>
            )}
          </div>
          {group?.remark && group.remark !== title && (
            <p className="truncate text-xs text-muted-foreground">{group.remark}</p>
          )}
        </div>
      </div>

      {(headerActions || canRefresh) && (
        <div className="flex flex-wrap items-center gap-1.5">
          {headerActions}
          {canRefresh && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-7 px-2.5 text-xs"
              disabled={flush.isPending}
              onClick={() => flush.mutate()}
            >
              {flush.isPending ? <Spinner className="size-3.5" /> : <RefreshCw className="size-3.5" aria-hidden />}
              {channelsText.refreshFromSource}
            </Button>
          )}
        </div>
      )}

      {!group && (
        <p className="rounded-md border bg-muted/30 px-3 py-2.5 text-xs text-muted-foreground">
          {chatText.groupNotSyncedYet}
        </p>
      )}

      {group?.announcement && (
        <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-1 rounded-md border bg-muted/25 px-3 py-2.5">
          <span className="text-[11px] font-medium text-muted-foreground">{chatText.groupAnnouncement}</span>
          <p className="text-xs whitespace-pre-wrap wrap-anywhere text-foreground">{group.announcement}</p>
        </div>
      )}

      <GroupMemberList
        channelID={channel.id}
        groupID={groupID}
        dense={dense}
        members={members}
        onFilterSender={onFilterSender}
      />

      <EntityDetailPanels
        identityURI={identityURI}
        source={{ channelID: channel.id, kind: "group", groupID }}
        channelID={channel.id}
        channelType={channel.type}
      />

      <TechInfo stacked={dense} items={[...extraTechItems, [chatText.groupId, group?.id ?? groupID]]} />
    </div>
  );
}
