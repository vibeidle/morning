import { Link } from "@tanstack/react-router";
import { ChevronDown, ChevronRight, Search, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { LoadMore } from "@/components/common";
import { avatarSrc } from "@/components/source-avatar";
import { Avatar, LoadError, Skeleton } from "@/components/ui/display";
import { client, unwrap, type Contact, type Group } from "@/lib/api";
import { channelKeys, deriveDirectoryCapabilities, type ChannelTraits } from "@/lib/channels";
import { compact, useCursorList } from "@/lib/query";
import { cn } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

/**
 * DirectoryList renders the Channel's 2nd-level Contacts/Groups directory sidebar with a shared
 * keyword search bar and two collapsible sticky sections (Groups and Contacts).
 */
export function DirectoryList({
  channelID,
  traits,
  selectedContactID,
  selectedGroupID,
  initialSection,
  onNavigate,
}: {
  channelID: string;
  traits: ChannelTraits;
  selectedContactID?: string;
  selectedGroupID?: string;
  initialSection?: "contacts" | "groups";
  onNavigate?: () => void;
}) {
  useLocale();
  const { showContacts, showGroups } = deriveDirectoryCapabilities(traits);
  const [keyword, setKeyword] = useState("");
  const [debounced, setDebounced] = useState("");
  const [groupsOpen, setGroupsOpen] = useState(true);
  const [contactsOpen, setContactsOpen] = useState(true);
  const groupsSectionRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const timer = setTimeout(() => setDebounced(keyword.trim()), 200);
    return () => clearTimeout(timer);
  }, [keyword]);

  useEffect(() => {
    if (initialSection === "groups" || selectedGroupID) {
      setGroupsOpen(true);
      groupsSectionRef.current?.scrollIntoView?.({ block: "nearest" });
    }
  }, [initialSection, selectedGroupID]);

  const groupsList = useCursorList<Group>(
    channelKeys.groupsList(channelID, debounced),
    (after) =>
      unwrap(
        client.GET("/api/v1/channels/{channelID}/groups", {
          params: { path: { channelID }, query: compact({ keyword: debounced || undefined, after, limit: 100 }) },
        }),
      ),
    { enabled: showGroups && Boolean(channelID) },
  );

  const contactsList = useCursorList<Contact>(
    channelKeys.contactsList(channelID, debounced),
    (after) =>
      unwrap(
        client.GET("/api/v1/channels/{channelID}/contacts", {
          params: { path: { channelID }, query: compact({ keyword: debounced || undefined, after, limit: 100 }) },
        }),
      ),
    { enabled: showContacts && Boolean(channelID) },
  );

  const sortedContacts = useMemo(() => {
    return [...contactsList.items].sort((left, right) => {
      const leftNamed = /\p{L}/u.test(left.displayName?.trim() || left.name?.trim() || "");
      const rightNamed = /\p{L}/u.test(right.displayName?.trim() || right.name?.trim() || "");
      return Number(rightNamed) - Number(leftNamed);
    });
  }, [contactsList.items]);

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-sidebar text-sidebar-foreground">
      <div className="flex h-[34px] shrink-0 items-center gap-1 border-b border-border-subtle px-2">
        <div className="relative flex min-w-0 flex-1 items-center">
          <Search className="pointer-events-none absolute left-1.5 size-3.5 text-faint" aria-hidden />
          <input
            type="search"
            aria-label={channelsText.searchDirectory}
            placeholder={channelsText.searchDirectory}
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className="h-6 w-full min-w-0 rounded-control bg-hover pr-5 pl-6 text-xs text-foreground inset-ring-1 inset-ring-border/70 transition-colors outline-none placeholder:text-faint hover:bg-hover/90 focus:bg-background focus:inset-ring-primary/60"
          />
          {keyword && (
            <button
              type="button"
              aria-label={shared.clearSearch}
              onClick={() => {
                setKeyword("");
                setDebounced("");
              }}
              className="absolute right-1 rounded p-0.5 text-faint hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </button>
          )}
        </div>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        {showGroups && (
          <div ref={groupsSectionRef} className="border-b border-border-subtle last:border-b-0">
            <button
              type="button"
              aria-expanded={groupsOpen}
              onClick={() => setGroupsOpen((open) => !open)}
              className="sticky top-0 z-10 flex w-full items-center gap-1.5 bg-sidebar/95 px-2.5 py-1.5 text-left text-[11px] font-medium text-muted-foreground backdrop-blur-xs hover:text-foreground"
            >
              {groupsOpen ? <ChevronDown className="size-3 shrink-0" aria-hidden /> : <ChevronRight className="size-3 shrink-0" aria-hidden />}
              <span className="min-w-0 flex-1 truncate">{channelsText.groupsSection}</span>
              {(groupsList.total != null || !groupsList.isPending) && (
                <span className="shrink-0 text-faint tabular">({groupsList.total ?? groupsList.items.length})</span>
              )}
            </button>
            {groupsOpen && (
              <div className="px-1.5 pb-1.5">
                {groupsList.isPending ? (
                  <div className="grid gap-1.5 p-1">
                    <Skeleton className="h-7" />
                    <Skeleton className="h-7" />
                  </div>
                ) : groupsList.error ? (
                  <LoadError resource="groups" error={groupsList.error} onRetry={groupsList.retry} />
                ) : groupsList.items.length === 0 ? (
                  <p className="px-2 py-2 text-xs text-muted-foreground">
                    {debounced ? channelsText.noMatchingGroups : channelsText.noSyncedGroupsYet}
                  </p>
                ) : (
                  <ul className="space-y-0.5">
                    {groupsList.items.map((g) => {
                      const title = g.displayName || g.name || g.id;
                      const active = selectedGroupID === g.id;
                      return (
                        <li key={g.id}>
                          <Link
                            to="/channels/$channelID"
                            params={{ channelID }}
                            search={{ tab: "directory", group: g.id }}
                            onClick={onNavigate}
                            aria-current={active ? "page" : undefined}
                            className={cn(
                              "flex items-center gap-2 rounded-control px-2 py-1.5 transition-colors",
                              active ? "sidebar-active font-medium text-foreground" : "text-muted-foreground hover:bg-hover hover:text-foreground",
                            )}
                          >
                            <Avatar name={title} id={g.id} src={avatarSrc(g.avatarURL)} size={24} />
                            <div className="min-w-0 flex-1">
                              <span className="block truncate text-xs text-foreground">{title}</span>
                              {g.remark && g.remark !== title && (
                                <span className="block truncate text-[11px] text-muted-foreground">{g.remark}</span>
                              )}
                            </div>
                          </Link>
                        </li>
                      );
                    })}
                  </ul>
                )}
                {groupsList.hasNextPage && (
                  <div className="px-1 pt-1">
                    <LoadMore {...groupsList} count={groupsList.items.length} total={groupsList.total} />
                  </div>
                )}
              </div>
            )}
          </div>
        )}

        {showContacts && (
          <div>
            <button
              type="button"
              aria-expanded={contactsOpen}
              onClick={() => setContactsOpen((open) => !open)}
              className="sticky top-0 z-10 flex w-full items-center gap-1.5 bg-sidebar/95 px-2.5 py-1.5 text-left text-[11px] font-medium text-muted-foreground backdrop-blur-xs hover:text-foreground"
            >
              {contactsOpen ? <ChevronDown className="size-3 shrink-0" aria-hidden /> : <ChevronRight className="size-3 shrink-0" aria-hidden />}
              <span className="min-w-0 flex-1 truncate">{channelsText.contactsSection}</span>
              {(contactsList.total != null || !contactsList.isPending) && (
                <span className="shrink-0 text-faint tabular">({contactsList.total ?? contactsList.items.length})</span>
              )}
            </button>
            {contactsOpen && (
              <div className="px-1.5 pb-1.5">
                {contactsList.isPending ? (
                  <div className="grid gap-1.5 p-1">
                    <Skeleton className="h-7" />
                    <Skeleton className="h-7" />
                  </div>
                ) : contactsList.error ? (
                  <LoadError resource="contacts" error={contactsList.error} onRetry={contactsList.retry} />
                ) : sortedContacts.length === 0 ? (
                  <p className="px-2 py-2 text-xs text-muted-foreground">
                    {debounced ? channelsText.noMatchingContacts : channelsText.noSyncedContactsYet}
                  </p>
                ) : (
                  <ul className="space-y-0.5">
                    {sortedContacts.map((c) => {
                      const sourceName = c.displayName?.trim() || c.name?.trim() || "";
                      const hasName = /\p{L}/u.test(sourceName);
                      const contactName = hasName ? sourceName : c.remark?.trim() || c.id || channelsText.unnamed;
                      const active = selectedContactID === c.id;
                      return (
                        <li key={c.id}>
                          <Link
                            to="/channels/$channelID"
                            params={{ channelID }}
                            search={{ tab: "directory", contact: c.id }}
                            onClick={onNavigate}
                            aria-current={active ? "page" : undefined}
                            className={cn(
                              "flex items-center gap-2 rounded-control px-2 py-1.5 transition-colors",
                              active ? "sidebar-active font-medium text-foreground" : "text-muted-foreground hover:bg-hover hover:text-foreground",
                            )}
                          >
                            <Avatar name={contactName} id={c.id} src={avatarSrc(c.avatarURL)} size={24} />
                            <div className="min-w-0 flex-1">
                              <span className={cn("block truncate text-xs", hasName ? "text-foreground" : "text-muted-foreground")}>
                                {contactName}
                              </span>
                              {c.remark && c.remark !== contactName && (
                                <span className="block truncate text-[11px] text-muted-foreground">{c.remark}</span>
                              )}
                            </div>
                          </Link>
                        </li>
                      );
                    })}
                  </ul>
                )}
                {contactsList.hasNextPage && (
                  <div className="px-1 pt-1">
                    <LoadMore {...contactsList} count={contactsList.items.length} total={contactsList.total} />
                  </div>
                )}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
