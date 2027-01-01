import { useQuery, useQueryClient } from "@tanstack/react-query";
import { FileText, Folder, Info, LayoutDashboard, Loader2, Puzzle, Sparkles, Table2, Users } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { formatPromptPlainText, type PromptMentionAttrs, type PromptMentionKind } from "@/lib/prompt-mentions";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { ChannelIcon } from "@/components/channel-icon";
import { MatchBadge } from "@/components/entities/entity-ui";
import { SourceAvatar } from "@/components/source-avatar";
import { client, unwrap, type Channel, type DirectoryExcludedChannel, type DirectoryItem, type Schemas, type Skill } from "@/lib/api";
import { useOptionalAdmin } from "@/lib/auth";
import { matchesBotSearch, useBots, type Bot } from "@/lib/bots";
import { channelKeys, channelLabel } from "@/lib/channels";
import { formatDirectoryChannelContext } from "@/lib/entities";
import { canAccessPluginViews, useCachedMePrincipal, useVisiblePluginCatalog, type VisiblePluginEntry } from "@/lib/plugins";
import { skillsListQuery } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { parentPath } from "@/lib/library";
import { libraryKeys } from "@/lib/library-listing";
import { assistantText } from "@/locales/assistant";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";

type LibraryMatch = Schemas["http.LibraryNodeMatchResp"] & { id?: string };
type DirectoryResp = Schemas["http.DirectoryResp"];

export type AutocompleteTrigger = {
  trigger: "@" | "/";
  start: number;
  end: number;
  query: string;
};

export type AutocompleteDismissedSite = {
  trigger: "@" | "/";
  start: number;
};

export type LibraryMentionKind = "directory" | "document" | "table" | "dashboard";

export type AutocompleteItem =
  | {
      kind: "bot";
      key: string;
      bot: Bot;
    }
  | {
      kind: "plugin";
      key: string;
      plugin: VisiblePluginEntry;
    }
  | {
      kind: "directory";
      key: string;
      item: DirectoryItem;
      mentionKind: "contact" | "group";
      avatarURL?: string;
      channelID: string;
      sourceID: string;
    }
  | {
      kind: "library";
      key: string;
      name: string;
      path: string;
      nodeKind?: string;
      mentionKind: LibraryMentionKind;
    }
  | {
      kind: "skill";
      key: string;
      skill: Skill;
    };

export type AutocompleteMenuStatus = "hidden" | "results" | "loading" | "empty" | "error";

type RecentLibraryItem = {
  id: string;
  path: string;
  kind: LibraryMentionKind;
  name: string;
};

const recentStorageKey = "morning-library-recent";

function normalizeLibraryKind(nodeKind: string | undefined, path: string): LibraryMentionKind {
  if (nodeKind === "directory" || nodeKind === "document" || nodeKind === "table" || nodeKind === "dashboard") {
    return nodeKind;
  }
  if (path.endsWith(".data")) return "table";
  return "document";
}

function readRecentLibraryItems(): RecentLibraryItem[] {
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(recentStorageKey) ?? "[]");
    if (!Array.isArray(raw)) return [];
    return raw
      .filter((item): item is RecentLibraryItem => {
        if (!item || typeof item !== "object") return false;
        const value = item as Record<string, unknown>;
        return (
          typeof value.id === "string" &&
          typeof value.path === "string" &&
          typeof value.name === "string" &&
          (value.kind === "directory" || value.kind === "document" || value.kind === "table" || value.kind === "dashboard")
        );
      })
      .slice(0, 8);
  } catch {
    return [];
  }
}

export function formatLibraryReference(item: { name: string; path: string }): string {
  const title = item.name.replace(/[[\]()]/g, "").trim() || item.path.split("/").filter(Boolean).at(-1) || "Library";
  const target = item.path.replace(/^\/+/, "");
  const encoded = encodeURI(target).replace(/\(/g, "%28").replace(/\)/g, "%29");
  return `@[${title}](library://${encoded})`;
}

export function formatDirectoryReference(item: Pick<DirectoryItem, "name" | "sourceID" | "identityURI">): string {
  const title = item.name.replace(/[[\]()]/g, "").trim() || item.sourceID.replace(/[[\]()]/g, "").trim() || "Entity";
  return `@[${title}](${item.identityURI})`;
}

export function autocompleteMentionAttrs(item: AutocompleteItem): PromptMentionAttrs | null {
  if (item.kind === "bot") {
    const label = item.bot.name.replace(/[[\]()]/g, "").trim() || "Bot";
    const uri = `morning://bots/${encodeURIComponent(item.bot.id)}`;
    return {
      token: `@[${label}](${uri})`,
      label,
      uri,
      kind: "bot",
      avatarURL: item.bot.avatar ?? "",
      channelID: "",
      sourceID: item.bot.id,
    };
  }
  if (item.kind === "plugin") {
    const label = item.plugin.name.replace(/[[\]()]/g, "").trim() || "Plugin";
    const uri = `morning://plugins/${encodeURIComponent(item.plugin.name)}`;
    return {
      token: `@[${label}](${uri})`,
      label,
      uri,
      kind: "plugin",
      avatarURL: "",
      channelID: "",
      sourceID: item.plugin.name,
    };
  }
  if (item.kind === "directory") {
    const label =
      item.item.name.replace(/[[\]()]/g, "").trim() ||
      item.item.sourceID.replace(/[[\]()]/g, "").trim() ||
      "Entity";
    return {
      token: formatDirectoryReference(item.item),
      label,
      uri: item.item.identityURI,
      kind: item.mentionKind as PromptMentionKind,
      avatarURL: item.avatarURL ?? "",
      channelID: item.channelID,
      sourceID: item.sourceID,
    };
  }
  if (item.kind === "library") {
    const token = formatLibraryReference(item);
    const label =
      item.name.replace(/[[\]()]/g, "").trim() ||
      item.path.split("/").filter(Boolean).at(-1) ||
      "Library";
    const uriStart = token.indexOf("](");
    const uri = uriStart >= 0 ? token.slice(uriStart + 2, -1) : `library://${item.path.replace(/^\/+/, "")}`;
    return {
      token,
      label,
      uri,
      kind: item.mentionKind,
      avatarURL: "",
      channelID: "",
      sourceID: "",
    };
  }
  return null;
}

function matchesDirectoryQuery(item: DirectoryItem, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return [
    item.name,
    item.sourceID,
    item.remark,
    item.notePreview,
    item.summary,
    item.channelType,
    item.channelID,
  ].some((field) => Boolean(field && field.toLowerCase().includes(needle)));
}

function matchesLibraryQuery(item: { name: string; path: string }, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return item.name.toLowerCase().includes(needle) || item.path.toLowerCase().includes(needle);
}

function matchesPluginQuery(plugin: VisiblePluginEntry, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  const pageTitles = plugin.ui?.pages?.map((p) => p.title) ?? [];
  return [plugin.name, plugin.description ?? "", plugin.origin ?? "", ...pageTitles].some((field) =>
    field.toLowerCase().includes(needle),
  );
}

export function useComposerAutocomplete({
  enabled,
  trigger,
}: {
  enabled: boolean;
  trigger: AutocompleteTrigger | null;
}) {
  const isAdmin = useOptionalAdmin();
  const cachedUser = useCachedMePrincipal();
  const canViewPlugins = canAccessPluginViews(cachedUser, isAdmin);
  const isAtActive = enabled && trigger?.trigger === "@";
  const isSlashActive = enabled && trigger?.trigger === "/";
  const rawQuery = trigger?.query ?? "";
  const trimmedAtQuery = isAtActive ? rawQuery.trim() : "";

  const [debouncedAtQuery, setDebouncedAtQuery] = useState("");
  useEffect(() => {
    if (!isAtActive || !trimmedAtQuery) {
      setDebouncedAtQuery("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedAtQuery(trimmedAtQuery), 120);
    return () => window.clearTimeout(timer);
  }, [isAtActive, trimmedAtQuery]);

  const effectiveAtQuery = trimmedAtQuery ? debouncedAtQuery : "";
  const isAtStale = isAtActive && trimmedAtQuery !== effectiveAtQuery;

  const botsQuery = useBots(isAtActive && isAdmin);
  const pluginsQuery = useVisiblePluginCatalog({
    isAdmin,
    user: cachedUser,
    enabled: isAtActive && canViewPlugins,
  });

  const directoryQuery = useQuery({
    queryKey: ["composer-directory", effectiveAtQuery],
    queryFn: ({ signal }) =>
      unwrap<DirectoryResp>(
        client.GET("/api/v1/directory", {
          params: { query: { keyword: effectiveAtQuery || undefined, limit: 8 } },
          signal,
        }),
      ),
    enabled: isAtActive && (trimmedAtQuery === "" || effectiveAtQuery === trimmedAtQuery),
    retry: false,
    gcTime: 30_000,
  });

  const libraryQuery = useQuery({
    queryKey: libraryKeys.quickOpen(effectiveAtQuery),
    queryFn: ({ signal }) =>
      unwrap<LibraryMatch[]>(
        client.GET("/api/v1/library/nodes", {
          params: { query: { nameContains: effectiveAtQuery, limit: 8 } },
          signal,
        }),
      ),
    enabled: isAtActive && Boolean(effectiveAtQuery) && effectiveAtQuery === trimmedAtQuery,
    retry: false,
    gcTime: 0,
  });

  const skillsQuery = useQuery({
    ...skillsListQuery(),
    enabled: isSlashActive,
    retry: false,
  });

  const triggerStart = trigger?.start ?? -1;
  const recentLibrary = useMemo(
    () => (isAtActive && triggerStart >= 0 ? readRecentLibraryItems() : []),
    [isAtActive, triggerStart],
  );

  const botItems = useMemo<AutocompleteItem[]>(() => {
    if (!isAtActive || !isAdmin) return [];
    return (botsQuery.data ?? [])
      .filter((bot) => matchesBotSearch(bot, trimmedAtQuery))
      .map((bot) => ({
        kind: "bot",
        key: `bot:${bot.id}`,
        bot,
      }));
  }, [isAtActive, isAdmin, botsQuery.data, trimmedAtQuery]);

  const pluginItems = useMemo<AutocompleteItem[]>(() => {
    if (!isAtActive || !canViewPlugins) return [];
    return (pluginsQuery.data ?? [])
      .filter((plugin) => matchesPluginQuery(plugin, trimmedAtQuery))
      .slice(0, 8)
      .map((plugin) => ({
        kind: "plugin",
        key: `plugin:${plugin.name}`,
        plugin,
      }));
  }, [isAtActive, canViewPlugins, pluginsQuery.data, trimmedAtQuery]);

  const directoryItems = useMemo<AutocompleteItem[]>(() => {
    if (!isAtActive) return [];
    const items = directoryQuery.data?.items ?? [];
    const filtered = isAtStale ? items.filter((item) => matchesDirectoryQuery(item, trimmedAtQuery)) : items;
    const ordered = [
      ...filtered.filter((item) => !item.orphaned),
      ...filtered.filter((item) => item.orphaned),
    ];
    return ordered.map((item) => ({
      kind: "directory",
      key: `dir:${item.identityURI}`,
      item,
      mentionKind: item.kind === "group" ? "group" : "contact",
      avatarURL: item.avatarURL,
      channelID: item.channelID,
      sourceID: item.sourceID,
    }));
  }, [isAtActive, isAtStale, trimmedAtQuery, directoryQuery.data]);

  const excludedChannels = useMemo<DirectoryExcludedChannel[]>(() => {
    if (!isAtActive) return [];
    return directoryQuery.data?.coverage?.excludedChannels ?? [];
  }, [isAtActive, directoryQuery.data]);

  const pluginCandidateNames = useMemo(() => {
    const names = new Set<string>();
    for (const item of pluginItems) {
      if (item.kind === "plugin") names.add(item.plugin.name);
    }
    return names;
  }, [pluginItems]);

  const libraryItems = useMemo<AutocompleteItem[]>(() => {
    if (!isAtActive) return [];
    const dedupePluginPoolDir = (items: AutocompleteItem[]): AutocompleteItem[] => {
      if (pluginCandidateNames.size === 0) return items;
      return items.filter((item) => {
        if (item.kind !== "library" || item.mentionKind !== "directory") return true;
        const normalized = item.path.replace(/\/+$/, "");
        const match = /^\/Plugins\/([^/]+)$/.exec(normalized);
        if (!match) return true;
        return !pluginCandidateNames.has(match[1]!);
      });
    };
    if (!trimmedAtQuery) {
      return dedupePluginPoolDir(
        recentLibrary.map((item) => ({
          kind: "library",
          key: `lib:${item.id}`,
          name: item.name,
          path: item.path,
          nodeKind: item.kind,
          mentionKind: item.kind,
        })),
      );
    }
    if (isAtStale) {
      if (effectiveAtQuery) {
        return dedupePluginPoolDir(
          (libraryQuery.data ?? [])
            .filter((item) => matchesLibraryQuery(item, trimmedAtQuery))
            .map((item) => ({
              kind: "library",
              key: `lib:${item.id ?? item.path}`,
              name: item.name,
              path: item.path,
              nodeKind: item.kind,
              mentionKind: normalizeLibraryKind(item.kind, item.path),
            })),
        );
      }
      return dedupePluginPoolDir(
        recentLibrary
          .filter((item) => matchesLibraryQuery(item, trimmedAtQuery))
          .map((item) => ({
            kind: "library",
            key: `lib:${item.id}`,
            name: item.name,
            path: item.path,
            nodeKind: item.kind,
            mentionKind: item.kind,
          })),
      );
    }
    return dedupePluginPoolDir(
      (libraryQuery.data ?? []).map((item) => ({
        kind: "library",
        key: `lib:${item.id ?? item.path}`,
        name: item.name,
        path: item.path,
        nodeKind: item.kind,
        mentionKind: normalizeLibraryKind(item.kind, item.path),
      })),
    );
  }, [isAtActive, isAtStale, trimmedAtQuery, effectiveAtQuery, recentLibrary, libraryQuery.data, pluginCandidateNames]);

  const skillItems = useMemo<AutocompleteItem[]>(() => {
    if (!isSlashActive) return [];
    const needle = rawQuery.trim().toLowerCase();
    return (skillsQuery.data ?? [])
      .filter((skill) => !skill.disabled)
      .filter((skill) => {
        if (!needle) return true;
        return (
          skill.id.toLowerCase().includes(needle) ||
          skill.name.toLowerCase().includes(needle) ||
          skill.description.toLowerCase().includes(needle)
        );
      })
      .map((skill) => ({
        kind: "skill",
        key: `skill:${skill.id}`,
        skill,
      }));
  }, [isSlashActive, rawQuery, skillsQuery.data]);

  const flatItems = useMemo<AutocompleteItem[]>(() => {
    if (isAtActive) return [...botItems, ...pluginItems, ...directoryItems, ...libraryItems];
    if (isSlashActive) return skillItems;
    return [];
  }, [isAtActive, isSlashActive, botItems, pluginItems, directoryItems, libraryItems, skillItems]);

  const resetKey = trigger ? `${trigger.trigger}:${trigger.start}:${trigger.query}` : "";
  const [highlight, setHighlight] = useState<{ key: string; index: number }>({ key: "", index: 0 });
  const rawIndex = highlight.key === resetKey ? highlight.index : 0;
  const activeIndex = flatItems.length > 0 ? Math.min(Math.max(rawIndex, 0), flatItems.length - 1) : -1;

  const setActiveIndex = (updater: number | ((prev: number) => number)) => {
    setHighlight((current) => {
      const base = current.key === resetKey ? current.index : 0;
      const next = typeof updater === "function" ? updater(base) : updater;
      return { key: resetKey, index: next };
    });
  };

  const visible = enabled && trigger !== null && flatItems.length > 0;
  const pending =
    isAtStale ||
    (isAtActive &&
      ((isAdmin && botsQuery.isPending) ||
        (trimmedAtQuery === "" && directoryQuery.isPending) ||
        (Boolean(trimmedAtQuery) && (directoryQuery.isFetching || libraryQuery.isFetching)))) ||
    (isSlashActive && skillsQuery.isPending);
  const hasError =
    (isAtActive &&
      ((isAdmin && botsQuery.isError) ||
        directoryQuery.isError ||
        (Boolean(trimmedAtQuery) && libraryQuery.isError))) ||
    (isSlashActive && skillsQuery.isError);

  let status: AutocompleteMenuStatus = "hidden";
  if (enabled && trigger !== null) {
    if (flatItems.length > 0) status = "results";
    else if (pending) status = "loading";
    else if (hasError) status = "error";
    else status = "empty";
  }

  return {
    visible,
    pending,
    status,
    mode: trigger?.trigger ?? null,
    botItems,
    pluginItems,
    directoryItems,
    excludedChannels,
    libraryItems,
    skillItems,
    flatItems,
    activeIndex,
    setActiveIndex,
  };
}

function directorySubtitle(item: DirectoryItem, channels?: readonly Channel[]): string {
  const ctx = formatDirectoryChannelContext(item, channels);
  const note = item.remark || item.notePreview || item.summary || "";
  return [ctx.full, note].filter(Boolean).join(" · ");
}

function InitialSyncExcludedFooter({
  excludedChannels,
  channels,
}: {
  excludedChannels: readonly DirectoryExcludedChannel[];
  channels?: readonly Channel[];
}) {
  if (excludedChannels.length === 0) return null;
  const text =
    excludedChannels.length === 1
      ? formatMessage(assistantText.autocompleteInitialSyncOne, {
          channel: (() => {
            const id = excludedChannels[0]!.channelID;
            const ch = channels?.find((c) => c.id === id);
            return ch ? channelLabel(ch) : id;
          })(),
        })
      : formatMessage(assistantText.autocompleteInitialSyncMany, {
          count: excludedChannels.length,
        });
  return (
    <div
      role="status"
      data-autocomplete-unsynced-channels=""
      className="mt-1 flex items-center justify-between gap-2 border-t border-border-subtle px-2 py-1.5 text-[11px] text-muted-foreground"
    >
      <span className="flex min-w-0 items-center gap-1.5">
        <Info className="size-3 shrink-0 text-muted-foreground" aria-hidden />
        <span className="truncate">{text}</span>
      </span>
      <a
        href="/channels"
        className="shrink-0 font-medium text-primary hover:underline whitespace-nowrap"
      >
        {assistantText.autocompleteViewSync}
      </a>
    </div>
  );
}

export function ComposerAutocompleteMenu({
  listboxID,
  mode,
  status = "results",
  placement = "top",
  anchorStyle,
  botItems = [],
  pluginItems = [],
  directoryItems,
  excludedChannels = [],
  channels: propChannels,
  libraryItems,
  skillItems,
  flatItems,
  activeIndex,
  onHoverIndex,
  onSelect,
}: {
  listboxID: string;
  mode: "@" | "/";
  status?: AutocompleteMenuStatus;
  placement?: "top" | "bottom";
  anchorStyle?: CSSProperties;
  botItems?: readonly AutocompleteItem[];
  pluginItems?: readonly AutocompleteItem[];
  directoryItems: readonly AutocompleteItem[];
  excludedChannels?: readonly DirectoryExcludedChannel[];
  channels?: readonly Channel[];
  libraryItems: readonly AutocompleteItem[];
  skillItems: readonly AutocompleteItem[];
  flatItems: readonly AutocompleteItem[];
  activeIndex: number;
  onHoverIndex: (index: number) => void;
  onSelect: (item: AutocompleteItem) => void;
}) {
  const queryClient = useQueryClient();
  const resolvedChannels =
    propChannels ??
    queryClient.getQueryData<Channel[]>(channelKeys.all()) ??
    queryClient.getQueryData<Channel[]>(channelKeys.sidebar());
  const listRef = useRef<HTMLDivElement>(null);
  const optionRefs = useRef<Map<number, HTMLButtonElement>>(new Map());
  const placementClass = anchorStyle ? undefined : placement === "bottom" ? "top-full mt-1.5" : "bottom-full mb-1.5";

  useEffect(() => {
    if (activeIndex < 0) return;
    const list = listRef.current;
    const option = optionRefs.current.get(activeIndex);
    if (!list || !option) return;
    const listRect = list.getBoundingClientRect();
    const optionRect = option.getBoundingClientRect();
    if (listRect.height === 0 && optionRect.height === 0) return;
    if (optionRect.top < listRect.top) {
      list.scrollTop -= listRect.top - optionRect.top;
    } else if (optionRect.bottom > listRect.bottom) {
      list.scrollTop += optionRect.bottom - listRect.bottom;
    }
  }, [activeIndex, flatItems.length]);

  if (status === "hidden") return null;

  if (flatItems.length === 0) {
    if (status !== "loading" && status !== "empty" && status !== "error") return null;
    return (
      <div
        role="status"
        aria-live="polite"
        data-composer-autocomplete-status={status}
        data-placement={placement}
        style={anchorStyle}
        onMouseDown={(e) => e.preventDefault()}
        className={cn(
          "absolute left-0 right-0 z-30 flex flex-col gap-1 rounded-lg border border-border/80 bg-popover px-3 py-2 text-xs text-muted-foreground shadow-md dark:border-white/15 sm:right-auto sm:w-[360px]",
          placementClass,
        )}
      >
        <div className="flex items-center gap-2">
          {status === "loading" && <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />}
          <span>
            {status === "loading"
              ? assistantText.loading
              : status === "error"
                ? assistantText.autocompleteFailed
                : assistantText.autocompleteEmpty}
          </span>
        </div>
        {mode === "@" && excludedChannels.length > 0 && (
          <InitialSyncExcludedFooter excludedChannels={excludedChannels} channels={resolvedChannels} />
        )}
      </div>
    );
  }

  const indexByKey = new Map<string, number>();
  flatItems.forEach((item, idx) => indexByKey.set(item.key, idx));

  const renderItem = (item: AutocompleteItem) => {
    const idx = indexByKey.get(item.key) ?? -1;
    const isHighlighted = idx === activeIndex;

    if (item.kind === "bot") {
      return (
        <button
          key={item.key}
          ref={(el) => {
            if (idx < 0) return;
            if (el) optionRefs.current.set(idx, el);
            else optionRefs.current.delete(idx);
          }}
          id={`${listboxID}-opt-${idx}`}
          type="button"
          role="option"
          aria-selected={isHighlighted}
          data-highlighted={isHighlighted ? "" : undefined}
          data-bot-option={item.bot.id}
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => idx >= 0 && onHoverIndex(idx)}
          onClick={() => onSelect(item)}
          className={cn(
            "flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-xs transition-colors outline-none",
            isHighlighted ? "bg-accent text-accent-foreground" : "hover:bg-accent/60",
          )}
        >
          <BotAvatar id={item.bot.id} avatar={item.bot.avatar} name={item.bot.name} disabled={!item.bot.enabled} size="md" />
          <span className="min-w-0 flex-1">
            <span className="block truncate font-medium text-foreground">{item.bot.name}</span>
            {item.bot.description && (
              <span className="block truncate text-[11px] text-muted-foreground">
                {formatPromptPlainText(item.bot.description)}
              </span>
            )}
          </span>
        </button>
      );
    }

    if (item.kind === "plugin") {
      return (
        <button
          key={item.key}
          ref={(el) => {
            if (idx < 0) return;
            if (el) optionRefs.current.set(idx, el);
            else optionRefs.current.delete(idx);
          }}
          id={`${listboxID}-opt-${idx}`}
          type="button"
          role="option"
          aria-selected={isHighlighted}
          data-highlighted={isHighlighted ? "" : undefined}
          data-plugin-option={item.plugin.name}
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => idx >= 0 && onHoverIndex(idx)}
          onClick={() => onSelect(item)}
          className={cn(
            "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors outline-none",
            isHighlighted ? "bg-accent text-accent-foreground" : "hover:bg-accent/60",
          )}
        >
          <Puzzle className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
          <span className="min-w-0 flex-1">
            <span className="flex items-center gap-1.5">
              <span className="truncate font-medium text-foreground">{item.plugin.name}</span>
              {item.plugin.origin && (
                <span className="shrink-0 rounded bg-muted px-1 py-0.5 font-mono text-[10px] text-muted-foreground">
                  {item.plugin.origin}
                </span>
              )}
            </span>
            {item.plugin.description && (
              <span className="block truncate text-[11px] text-muted-foreground">{item.plugin.description}</span>
            )}
          </span>
        </button>
      );
    }

    if (item.kind === "directory") {
      const subtitle = directorySubtitle(item.item, resolvedChannels);
      const displayName = item.item.name || item.item.sourceID;
      const isArchived = Boolean(item.item.orphaned);
      const isOffline = !isArchived && item.item.channelOnline === false;
      const matchedCh = resolvedChannels?.find((c) => c.id === item.channelID);
      const chType = matchedCh?.type ?? item.item.channelType;
      return (
        <button
          key={item.key}
          ref={(el) => {
            if (idx < 0) return;
            if (el) optionRefs.current.set(idx, el);
            else optionRefs.current.delete(idx);
          }}
          id={`${listboxID}-opt-${idx}`}
          type="button"
          role="option"
          aria-selected={isHighlighted}
          data-highlighted={isHighlighted ? "" : undefined}
          data-directory-kind={item.mentionKind}
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => idx >= 0 && onHoverIndex(idx)}
          onClick={() => onSelect(item)}
          className={cn(
            "flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-xs transition-colors outline-none",
            isHighlighted ? "bg-accent text-accent-foreground" : "hover:bg-accent/60",
          )}
        >
          <SourceAvatar
            channelID={item.channelID}
            contactID={item.mentionKind === "contact" ? item.sourceID : undefined}
            groupID={item.mentionKind === "group" ? item.sourceID : undefined}
            name={displayName}
            id={item.item.identityURI}
            avatarURL={item.avatarURL}
            size={30}
            prefetched
          />
          <span className="min-w-0 flex-1">
            <span className="flex items-center gap-1.5">
              <span className="truncate font-medium text-foreground">{displayName}</span>
              {item.mentionKind === "group" && (
                <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                  {entitiesText.groupIdentity}
                </span>
              )}
              <MatchBadge item={item.item} />
            </span>
            {subtitle && (
              <span className="mt-0.5 flex items-center gap-1 truncate text-[11px] text-muted-foreground">
                <ChannelIcon type={chType} icon={matchedCh?.icon} size={11} tone="tinted" className="shrink-0" />
                <span className="truncate">{subtitle}</span>
              </span>
            )}
          </span>
          {isArchived ? (
            <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground whitespace-nowrap">
              {assistantText.autocompleteArchived}
            </span>
          ) : isOffline ? (
            <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground whitespace-nowrap">
              {assistantText.autocompleteOffline}
            </span>
          ) : item.mentionKind === "group" ? (
            <span
              data-group-badge=""
              aria-hidden="true"
              className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-muted text-muted-foreground"
            >
              <Users className="size-3" />
            </span>
          ) : null}
        </button>
      );
    }

    if (item.kind === "library") {
      const Icon =
        item.mentionKind === "directory"
          ? Folder
          : item.mentionKind === "table"
            ? Table2
            : item.mentionKind === "dashboard"
              ? LayoutDashboard
              : FileText;
      const parent = parentPath(item.path).slice(1).split("/").join(" / ");
      return (
        <button
          key={item.key}
          ref={(el) => {
            if (idx < 0) return;
            if (el) optionRefs.current.set(idx, el);
            else optionRefs.current.delete(idx);
          }}
          id={`${listboxID}-opt-${idx}`}
          type="button"
          role="option"
          aria-selected={isHighlighted}
          data-highlighted={isHighlighted ? "" : undefined}
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => idx >= 0 && onHoverIndex(idx)}
          onClick={() => onSelect(item)}
          className={cn(
            "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors outline-none",
            isHighlighted ? "bg-accent text-accent-foreground" : "hover:bg-accent/60",
          )}
        >
          <Icon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
          <span className="min-w-0 truncate font-medium text-foreground">{item.name}</span>
          {parent && <span className="ml-auto max-w-[45%] truncate text-[11px] text-faint">{parent}</span>}
        </button>
      );
    }

    return (
      <button
        key={item.key}
        ref={(el) => {
          if (idx < 0) return;
          if (el) optionRefs.current.set(idx, el);
          else optionRefs.current.delete(idx);
        }}
        id={`${listboxID}-opt-${idx}`}
        type="button"
        role="option"
        aria-selected={isHighlighted}
        data-highlighted={isHighlighted ? "" : undefined}
        onMouseDown={(e) => e.preventDefault()}
        onMouseEnter={() => idx >= 0 && onHoverIndex(idx)}
        onClick={() => onSelect(item)}
        className={cn(
          "flex w-full items-start gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors outline-none",
          isHighlighted ? "bg-accent text-accent-foreground" : "hover:bg-accent/60",
        )}
      >
        <Sparkles className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1">
          <span className="flex items-center gap-1.5">
            <span className="truncate font-medium text-foreground">{item.skill.name}</span>
            <span className="shrink-0 font-mono text-[11px] text-muted-foreground">/{item.skill.id}</span>
          </span>
          {item.skill.description && (
            <span className="mt-0.5 block truncate text-[11px] text-muted-foreground">{item.skill.description}</span>
          )}
        </span>
      </button>
    );
  };

  return (
    <div
      ref={listRef}
      id={listboxID}
      role="listbox"
      aria-label={mode === "/" ? assistantText.autocompleteSkills : assistantText.autocompleteMentions}
      data-composer-autocomplete={mode}
      data-placement={placement}
      style={anchorStyle}
      onMouseDown={(e) => e.preventDefault()}
      className={cn(
        "absolute left-0 right-0 z-30 max-h-64 overflow-y-auto rounded-lg border border-border/80 bg-popover p-1 text-popover-foreground shadow-md dark:border-white/15 sm:right-auto sm:w-[360px]",
        placementClass,
      )}
    >
      {mode === "@" ? (
        <>
          {botItems.length > 0 && (
            <div role="group" aria-label={assistantText.autocompleteBots}>
              <p className="px-2 py-1 text-[11px] font-medium text-faint">{assistantText.autocompleteBots}</p>
              {botItems.map(renderItem)}
            </div>
          )}
          {pluginItems.length > 0 && (
            <div role="group" aria-label={assistantText.autocompletePlugins}>
              <p className={cn("px-2 py-1 text-[11px] font-medium text-faint", botItems.length > 0 && "mt-1 border-t pt-1.5")}>
                {assistantText.autocompletePlugins}
              </p>
              {pluginItems.map(renderItem)}
            </div>
          )}
          {directoryItems.length > 0 && (() => {
            const activeDirectory = directoryItems.filter((entry) => entry.kind === "directory" && !entry.item.orphaned);
            const archivedDirectory = directoryItems.filter((entry) => entry.kind === "directory" && entry.item.orphaned);
            return (
              <>
                {activeDirectory.length > 0 && (
                  <div role="group" aria-label={assistantText.autocompletePeopleAndGroups}>
                    <p
                      className={cn(
                        "px-2 py-1 text-[11px] font-medium text-faint",
                        (botItems.length > 0 || pluginItems.length > 0) && "mt-1 border-t pt-1.5",
                      )}
                    >
                      {assistantText.autocompletePeopleAndGroups}
                    </p>
                    {activeDirectory.map(renderItem)}
                  </div>
                )}
                {archivedDirectory.length > 0 && (
                  <div role="group" aria-label={assistantText.autocompleteArchived}>
                    <p
                      className={cn(
                        "px-2 py-1 text-[11px] font-medium text-faint",
                        (botItems.length > 0 || pluginItems.length > 0 || activeDirectory.length > 0) && "mt-1 border-t pt-1.5",
                      )}
                    >
                      {assistantText.autocompleteArchived}
                    </p>
                    {archivedDirectory.map(renderItem)}
                  </div>
                )}
              </>
            );
          })()}
          {libraryItems.length > 0 && (
            <div role="group" aria-label={assistantText.autocompleteLibrary}>
              <p
                className={cn(
                  "px-2 py-1 text-[11px] font-medium text-faint",
                  (botItems.length > 0 || pluginItems.length > 0 || directoryItems.length > 0) && "mt-1 border-t pt-1.5",
                )}
              >
                {assistantText.autocompleteLibrary}
              </p>
              {libraryItems.map(renderItem)}
            </div>
          )}
          {excludedChannels.length > 0 && (
            <InitialSyncExcludedFooter excludedChannels={excludedChannels} channels={resolvedChannels} />
          )}
        </>
      ) : (
        <div role="group" aria-label={assistantText.autocompleteSkills}>
          <p className="px-2 py-1 text-[11px] font-medium text-faint">{assistantText.autocompleteSkills}</p>
          {skillItems.map(renderItem)}
        </div>
      )}
    </div>
  );
}
