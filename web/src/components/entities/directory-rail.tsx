import {
  Archive,
  BookMarked,
  GitMerge,
  Layers,
  Pin,
  UserCheck,
  UserRound,
  Users,
  X,
} from "lucide-react";
import { useMemo, useState, type ReactNode } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { TagPill } from "@/components/entities/entity-ui";
import { SourceAvatar } from "@/components/source-avatar";
import { Button } from "@/components/ui/button";
import type { Channel, DirectorySummary, Schemas } from "@/lib/api";
import type { DirectoryView } from "@/lib/entities";
import { cn } from "@/lib/utils";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { shellText } from "@/locales/library";
import { useLocale } from "@/locales/runtime";

type SummaryChannel = Schemas["http.DirectorySummaryChannelResp"];

function RailNavItem({
  icon,
  label,
  count,
  active,
  onClick,
}: {
  icon: ReactNode;
  label: string;
  count?: number;
  active: boolean;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-current={active ? "page" : undefined}
      className={cn(
        "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors",
        active
          ? "sidebar-active font-medium text-foreground"
          : "text-sidebar-foreground hover:bg-hover hover:text-foreground",
      )}
    >
      <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">{icon}</span>
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {typeof count === "number" && (
        <span className="font-mono text-[11px] text-muted-foreground tabular">{count}</span>
      )}
    </button>
  );
}

/** DirectoryRail renders the collapsible secondary index rail for People & Groups with device-grouped channels and quiet merge count. */
export function DirectoryRail({
  summary,
  channelList,
  isAdmin,
  view,
  channelFilter,
  morningFilter,
  selectedLabels,
  isDrawer = false,
  onCloseDrawer,
  onSelectView,
  onSelectChannel,
  onSelectMorning,
  onToggleLabel,
  onClearLabels,
  onOpenEntity,
}: {
  summary?: DirectorySummary;
  channelList?: readonly Channel[];
  isAdmin: boolean;
  view: DirectoryView;
  channelFilter: string;
  morningFilter: string;
  selectedLabels: string[];
  isDrawer?: boolean;
  onCloseDrawer?: () => void;
  onSelectView: (next: DirectoryView) => void;
  onSelectChannel: (channelID: string) => void;
  onSelectMorning: (morningID: string) => void;
  onToggleLabel: (label: string) => void;
  onClearLabels: () => void;
  onOpenEntity: (uri: string) => void;
}) {
  useLocale();
  const [expandLabels, setExpandLabels] = useState(false);

  const pinned = summary?.pinned ?? [];
  const counts = summary?.counts;
  const channels = useMemo(() => summary?.channels ?? [], [summary?.channels]);
  const labels = summary?.labels ?? [];
  const visibleLabels = expandLabels ? labels : labels.slice(0, 10);
  const pendingMerge = counts?.pendingMerge ?? 0;

  const { localChannels, remoteDeviceGroups } = useMemo(() => {
    const local: SummaryChannel[] = [];
    const groups = new Map<string, { morningID: string; morningName: string; channels: SummaryChannel[] }>();
    for (const ch of channels) {
      if (!ch.remote) {
        local.push(ch);
      } else {
        const morningID = ch.originMorningID || ch.channelID;
        const morningName = ch.originMorningName || ch.originMorningID || ch.channelID;
        const existing = groups.get(morningID);
        if (existing) {
          existing.channels.push(ch);
        } else {
          groups.set(morningID, { morningID, morningName, channels: [ch] });
        }
      }
    }
    return {
      localChannels: local,
      remoteDeviceGroups: Array.from(groups.values()),
    };
  }, [channels]);

  const hasRemoteChannels = remoteDeviceGroups.length > 0;
  const hasChannelGroups = localChannels.length > 0 || remoteDeviceGroups.length > 0;

  const renderChannelButton = (ch: SummaryChannel) => {
    const active = channelFilter === ch.channelID;
    const label = ch.displayName || ch.name || ch.channelID;
    return (
      <button
        key={ch.channelID}
        type="button"
        onClick={() => {
          onSelectChannel(active ? "" : ch.channelID);
          if (view === "merge") onSelectView("all");
        }}
        title={label}
        aria-pressed={active}
        className={cn(
          "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors",
          active
            ? "sidebar-active font-medium text-foreground"
            : "text-sidebar-foreground hover:bg-hover hover:text-foreground",
        )}
      >
        <span className="inline-flex size-4 shrink-0 items-center justify-center">
          <ChannelIcon
            type={ch.channelType}
            icon={channelList?.find((c) => c.id === ch.channelID)?.icon}
            size={13}
            tone="tinted"
          />
        </span>
        <span className="min-w-0 flex-1 truncate">{label}</span>
        <span
          className={cn(
            "size-1.5 shrink-0 rounded-full",
            ch.online ? "bg-success" : "bg-muted-foreground/40",
          )}
        />
        <span className="min-w-6 shrink-0 text-right font-mono text-[11px] text-muted-foreground tabular">
          {ch.count}
        </span>
      </button>
    );
  };

  return (
    <aside
      aria-label={entitiesText.peopleGroups}
      role={isDrawer ? "dialog" : undefined}
      aria-modal={isDrawer ? "true" : undefined}
      data-directory-rail={isDrawer ? undefined : ""}
      data-directory-rail-drawer={isDrawer ? "" : undefined}
      className={cn(
        "flex h-full w-subnav shrink-0 flex-col overflow-hidden border-r border-border-subtle bg-sidebar text-sidebar-foreground",
        isDrawer
          ? "absolute inset-y-0 left-0 z-40 max-w-[85vw] shadow-peek subnav:hidden"
          : "hidden subnav:flex",
      )}
    >
      {isDrawer && (
        <div className="flex h-10 shrink-0 items-center justify-between border-b border-border-subtle px-3">
          <span className="text-xs font-semibold text-foreground">{entitiesText.peopleGroups}</span>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={shellText("Close")}
            onClick={onCloseDrawer}
          >
            <X className="size-3.5" />
          </Button>
        </div>
      )}
      <nav className="flex-1 space-y-5 overflow-y-auto overscroll-contain px-2 pt-3 pb-6">
        {pinned.length > 0 && (
          <section className="space-y-0.5" data-rail-pinned="">
            <div className="flex items-center gap-1.5 px-2 pb-1 text-[11px] font-medium text-muted-foreground">
              <Pin className="size-3" aria-hidden />
              <span>{entitiesText.pinned}</span>
            </div>
            {pinned.map((item) => (
              <button
                key={item.identityURI}
                type="button"
                onClick={() => onOpenEntity(item.identityURI)}
                className="flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs text-sidebar-foreground transition-colors hover:bg-hover hover:text-foreground"
              >
                <span className="inline-flex size-4 shrink-0 items-center justify-center">
                  <SourceAvatar
                    channelID={item.channelID}
                    contactID={item.kind === "contact" ? item.sourceID : undefined}
                    groupID={item.kind === "group" ? item.sourceID : undefined}
                    name={item.name || item.sourceID}
                    id={item.identityURI}
                    avatarURL={item.avatarURL}
                    size={16}
                    prefetched
                  />
                </span>
                <span className="min-w-0 flex-1 truncate">{item.name || entitiesText.unknownName}</span>
                {(item.accountCount ?? 0) >= 2 && (
                  <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
                    {item.accountCount}
                  </span>
                )}
              </button>
            ))}
          </section>
        )}

        <section className="space-y-0.5" data-rail-views="">
          <RailNavItem
            icon={<Layers className="size-3.5" aria-hidden />}
            label={entitiesText.all}
            count={counts?.all}
            active={view === "all" && !channelFilter && !morningFilter}
            onClick={() => {
              onSelectChannel("");
              onSelectMorning("");
              onSelectView("all");
            }}
          />
          <RailNavItem
            icon={<BookMarked className="size-3.5" aria-hidden />}
            label={entitiesText.recorded}
            count={counts?.recorded}
            active={view === "recorded"}
            onClick={() => onSelectView("recorded")}
          />
          <RailNavItem
            icon={<UserCheck className="size-3.5" aria-hidden />}
            label={entitiesText.friends}
            count={counts?.friends}
            active={view === "friends"}
            onClick={() => onSelectView("friends")}
          />
          <RailNavItem
            icon={<UserRound className="size-3.5" aria-hidden />}
            label={entitiesText.contacts}
            count={counts?.contact}
            active={view === "contact"}
            onClick={() => onSelectView("contact")}
          />
          <RailNavItem
            icon={<Users className="size-3.5" aria-hidden />}
            label={entitiesText.groups}
            count={counts?.group}
            active={view === "group"}
            onClick={() => onSelectView("group")}
          />
          {isAdmin && (
            <RailNavItem
              icon={<GitMerge className="size-3.5" aria-hidden />}
              label={entitiesText.mergeSuggestions}
              count={pendingMerge}
              active={view === "merge"}
              onClick={() => onSelectView("merge")}
            />
          )}
          <RailNavItem
            icon={<Archive className="size-3.5" aria-hidden />}
            label={entitiesText.archived}
            count={counts?.archived}
            active={view === "archived"}
            onClick={() => onSelectView("archived")}
          />
        </section>

        {hasChannelGroups && (
          <section className="space-y-3" data-rail-channels="">
            {localChannels.length > 0 && (
              <div className="space-y-0.5">
                <div className="flex items-center justify-between px-2 pb-1 text-[11px] font-medium text-muted-foreground">
                  <span>{hasRemoteChannels ? entitiesText.localDeviceGroup : entitiesText.channels}</span>
                  {(channelFilter || morningFilter) && (
                    <button
                      type="button"
                      onClick={() => {
                        onSelectChannel("");
                        onSelectMorning("");
                      }}
                      className="text-[10px] text-muted-foreground hover:text-foreground"
                    >
                      {entitiesText.all}
                    </button>
                  )}
                </div>
                {localChannels.map(renderChannelButton)}
              </div>
            )}

            {remoteDeviceGroups.map((group) => {
              const deviceActive = morningFilter === group.morningID && !channelFilter;
              const activeGroupChannels = group.channels.filter((ch) => !ch.archiveReason);
              const allOffline = activeGroupChannels.length > 0 && activeGroupChannels.every((ch) => !ch.online);
              const anyOwnerOnline = activeGroupChannels.some((ch) => ch.connectionState === "channel_offline" || ch.connectionState === "connected");
              const deviceOfflineBadge = allOffline
                ? anyOwnerOnline
                  ? entitiesText.deviceChannelsOffline
                  : entitiesText.deviceDisconnected
                : "";
              return (
                <div key={group.morningID} className="space-y-0.5" data-rail-device-group={group.morningID}>
                  <button
                    type="button"
                    aria-pressed={deviceActive}
                    onClick={() => {
                      onSelectMorning(deviceActive ? "" : group.morningID);
                      if (view === "merge") onSelectView("all");
                    }}
                    className={cn(
                      "flex w-full items-center justify-between gap-1.5 rounded-control px-2 py-1 text-left text-[11px] font-medium transition-colors",
                      deviceActive
                        ? "sidebar-active text-foreground"
                        : "text-muted-foreground hover:bg-hover hover:text-foreground",
                    )}
                  >
                    <span className="min-w-0 truncate">{group.morningName}</span>
                    {deviceOfflineBadge && (
                      <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] font-normal text-muted-foreground">
                        {deviceOfflineBadge}
                      </span>
                    )}
                  </button>
                  {group.channels.map(renderChannelButton)}
                </div>
              );
            })}
          </section>
        )}

        {(labels.length > 0 || selectedLabels.length > 0) && (
          <section className="space-y-0.5" data-rail-labels="">
            <div className="flex items-center justify-between px-2 pb-1 text-[11px] font-medium text-muted-foreground">
              <span>{entitiesText.labels}</span>
              {selectedLabels.length > 0 && (
                <button
                  type="button"
                  onClick={onClearLabels}
                  className="text-[10px] text-muted-foreground hover:text-foreground"
                >
                  {entitiesText.clearAll}
                </button>
              )}
            </div>
            {visibleLabels.map((item) => {
              const active = selectedLabels.includes(item.label);
              return (
                <button
                  key={item.label}
                  type="button"
                  aria-pressed={active}
                  onClick={() => onToggleLabel(item.label)}
                  className={cn(
                    "flex h-7 w-full items-center justify-between gap-2 rounded-control px-2 text-left text-xs transition-colors",
                    active
                      ? "sidebar-active font-medium text-foreground ring-1 ring-border"
                      : "text-sidebar-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  <span className="min-w-0 truncate">
                    <TagPill label={item.label} />
                  </span>
                  <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">{item.count}</span>
                </button>
              );
            })}
            {selectedLabels
              .filter((label) => !labels.some((entry) => entry.label === label))
              .map((label) => (
                <button
                  key={label}
                  type="button"
                  aria-pressed={true}
                  onClick={() => onToggleLabel(label)}
                  className="sidebar-active flex h-7 w-full items-center justify-between gap-2 rounded-control px-2 text-left text-xs font-medium text-foreground ring-1 ring-border"
                >
                  <span className="min-w-0 truncate">
                    <TagPill label={label} />
                  </span>
                  <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">0</span>
                </button>
              ))}
            {labels.length > 10 && (
              <button
                type="button"
                onClick={() => setExpandLabels((v) => !v)}
                className="mt-1 px-2 py-1 text-[11px] text-muted-foreground transition-colors hover:text-foreground"
              >
                {expandLabels
                  ? entitiesText.collapseLabels
                  : formatMessage(entitiesText.showAllLabels, { count: labels.length })}
              </button>
            )}
          </section>
        )}
      </nav>
    </aside>
  );
}
