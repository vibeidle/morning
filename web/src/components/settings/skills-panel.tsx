import { useQueryClient } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { ArrowUpRight, BookOpen, Copy, Eye, Pencil, Plus, Puzzle, RotateCcw, Search, Trash2, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { LoadMore, Table, TableSkeleton, Td, Th } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowMenu, shouldIgnoreRowClick } from "@/components/object-list";
import { PluginDetachSkillDialog } from "@/components/plugins/plugin-dialogs";
import {
  ChannelFilterChipStrip,
  ChannelFilterSelect,
  type ChannelFilterOption,
} from "@/components/settings/channel-filter-select";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Timestamp } from "@/components/ui/display";
import { Input, Switch } from "@/components/ui/form";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Page as ListPage, type Schemas, type Skill } from "@/lib/api";
import { channelLabel, useChannels } from "@/lib/channels";
import { pluginKeys } from "@/lib/plugins";
import { useCursorList } from "@/lib/query";
import { skillKeys } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { skillsChinese, skillsEnglish } from "@/locales/skills";

const useText = () => useLocale() === "zh-Hans" ? skillsChinese : skillsEnglish;

type SkillSourceFilter = "all" | "builtin" | "agent" | "user" | "plugin" | "channel";

/** Skill and tool IDs share the server rule: lowercase start, then [a-z0-9_-], at most 64 bytes. */
export const resourceIDPattern = /^[a-z][a-z0-9_-]{0,63}$/;

export function pluginNameOfSkill(skill: Skill): string {
  if (skill.source !== "plugin") return "";
  if (skill.originID?.trim()) return skill.originID.trim();
  if (skill.origin?.trim()) return skill.origin.trim();
  const dot = skill.id.indexOf(".");
  return dot > 0 ? skill.id.slice(0, dot) : "";
}

export function channelIDOfSkill(skill: Skill): string {
  if (skill.source !== "channel") return "";
  return skill.originID?.trim() ?? "";
}

export function SkillSourceBadges({
  skill,
  text,
  onOpenPlugin,
  onOpenChannel,
}: {
  skill: Skill;
  text: typeof skillsEnglish;
  onOpenPlugin?: (pluginName: string) => void;
  onOpenChannel?: (channelID: string) => void;
}) {
  if (skill.source === "builtin") {
    return (
      <>
        <Badge tone="primary">{text.sourceBuiltin}</Badge>
        {skill.overridden && <Badge tone="warning">{text.overridden}</Badge>}
      </>
    );
  }
  if (skill.source === "agent") {
    return <Badge tone="outline">{text.sourceAgent}</Badge>;
  }
  if (skill.source === "plugin") {
    const label = skill.origin ? formatMessage(text.sourcePluginOrigin, { origin: skill.origin }) : text.sourcePluginFallback;
    const pluginName = pluginNameOfSkill(skill);
    if (onOpenPlugin && pluginName) {
      return (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            onOpenPlugin(pluginName);
          }}
          title={text.viewPlugin}
          className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 text-xs text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <Puzzle className="size-3 shrink-0 text-muted-foreground" aria-hidden />
          <span>{label}</span>
        </button>
      );
    }
    return <Badge tone="outline">{label}</Badge>;
  }
  if (skill.source === "channel") {
    const label = skill.origin ? formatMessage(text.sourceChannelOrigin, { origin: skill.origin }) : text.sourceChannelFallback;
    const chID = channelIDOfSkill(skill);
    return (
      <>
        {onOpenChannel && chID ? (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              onOpenChannel(chID);
            }}
            title={text.viewChannel}
            className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 text-xs text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <span>{label}</span>
          </button>
        ) : (
          <Badge tone="outline">{label}</Badge>
        )}
        {skill.offline && <Badge tone="neutral">{text.offline}</Badge>}
      </>
    );
  }
  return <Badge tone="neutral">{text.sourceUser}</Badge>;
}

export function SkillsPanel() {
  const text = useText();
  const router = useRouter({ warn: false });
  const subscribeSearch = useCallback(
    (onStoreChange: () => void) => (router ? router.subscribe("onResolved", onStoreChange) : () => {}),
    [router],
  );
  const getEditSnapshot = useCallback(() => {
    const s = router?.state?.location?.search as { edit?: unknown } | undefined;
    return typeof s?.edit === "string" ? s.edit.trim() : "";
  }, [router]);
  const getChannelSnapshot = useCallback(() => {
    const s = router?.state?.location?.search as { channel?: unknown } | undefined;
    return typeof s?.channel === "string" ? s.channel.trim() : "";
  }, [router]);
  const editSkillID = useSyncExternalStore(subscribeSearch, getEditSnapshot, () => "");
  const routeChannelID = useSyncExternalStore(subscribeSearch, getChannelSnapshot, () => "");

  const queryClient = useQueryClient();
  const [detachTarget, setDetachTarget] = useState<Skill | null>(null);
  const [query, setQuery] = useState("");
  const [sourceFilter, setSourceFilter] = useState<SkillSourceFilter>("all");
  const [localChannelFilter, setLocalChannelFilter] = useState("");
  const [togglingID, setTogglingID] = useState<string | undefined>();
  const handledEditRef = useRef("");

  const channelFilter = router ? routeChannelID : localChannelFilter;

  const list = useCursorList<Skill>(skillKeys.pagedList(), (after) =>
    unwrap<ListPage<Skill>>(client.GET("/api/v1/skills", { params: { query: { after, limit: 100 } } })),
  );
  const channelsQuery = useChannels();

  useEffect(() => {
    if (!editSkillID) {
      handledEditRef.current = "";
      return;
    }
    if (handledEditRef.current === editSkillID) return;
    handledEditRef.current = editSkillID;
    void router?.navigate({
      to: "/ai/skills/$skillID",
      params: { skillID: editSkillID },
      search: { edit: "1" },
      replace: true,
    });
  }, [editSkillID, router]);

  const setChannelFilter = useCallback(
    (nextChannel: string) => {
      const trimmed = nextChannel.trim();
      setLocalChannelFilter(trimmed);
      if (trimmed && sourceFilter !== "all" && sourceFilter !== "channel") {
        setSourceFilter("all");
      }
      if (router) {
        void router.navigate({
          to: "/ai/skills",
          search: trimmed ? { channel: trimmed } : {},
          replace: true,
        });
      }
    },
    [router, sourceFilter],
  );

  const openNewSkill = useCallback(() => {
    void router?.navigate({ to: "/ai/skills/new" });
  }, [router]);

  const openSkillDetail = useCallback(
    (skillID: string, edit = false) => {
      void router?.navigate({
        to: "/ai/skills/$skillID",
        params: { skillID },
        search: edit ? { edit: "1" } : {},
      });
    },
    [router],
  );

  const openPluginSkills = useCallback(
    (pluginName: string) => {
      void router?.navigate({
        to: "/settings/plugins/installed/$name",
        params: { name: pluginName },
        search: { tab: "skills" },
      });
    },
    [router],
  );

  const openChannel = useCallback(
    (channelID: string) => {
      void router?.navigate({
        to: "/channels/$channelID",
        params: { channelID },
      });
    },
    [router],
  );

  const channelOptions = useMemo<ChannelFilterOption[]>(() => {
    const map = new Map<string, ChannelFilterOption>();
    for (const c of channelsQuery.data ?? []) {
      if (!c?.id || typeof c.type !== "string") continue;
      map.set(c.id, {
        id: c.id,
        label: channelLabel(c) || c.id,
        type: c.type,
        icon: c.icon,
        online: c.online,
      });
    }
    for (const skill of list.items) {
      if (skill.source === "channel" && skill.originID?.trim() && !map.has(skill.originID.trim())) {
        map.set(skill.originID.trim(), {
          id: skill.originID.trim(),
          label: skill.origin?.trim() || skill.originID.trim(),
          online: skill.offline ? false : undefined,
        });
      }
    }
    if (channelFilter && !map.has(channelFilter)) {
      map.set(channelFilter, { id: channelFilter, label: channelFilter });
    }
    return [...map.values()];
  }, [channelsQuery.data, list.items, channelFilter]);

  const activeChannelOption = useMemo(
    () => channelOptions.find((opt) => opt.id === channelFilter),
    [channelOptions, channelFilter],
  );
  const activeChannelName = activeChannelOption?.label ?? channelFilter;

  const channelScopedItems = useMemo(() => {
    if (!channelFilter) return list.items;
    return list.items.filter((s) => s.source === "channel" && s.originID === channelFilter);
  }, [list.items, channelFilter]);

  const sourceCounts = {
    all: channelScopedItems.length,
    builtin: channelScopedItems.filter((s) => s.source === "builtin").length,
    agent: channelScopedItems.filter((s) => s.source === "agent").length,
    user: channelScopedItems.filter((s) => s.source === "user").length,
    plugin: channelScopedItems.filter((s) => s.source === "plugin").length,
    channel: channelScopedItems.filter((s) => s.source === "channel").length,
  };
  const sourceFilters: { key: SkillSourceFilter; label: string; count: number }[] = [
    { key: "all", label: text.sourceAll, count: sourceCounts.all },
    { key: "builtin", label: text.sourceBuiltin, count: sourceCounts.builtin },
    { key: "agent", label: text.sourceAgent, count: sourceCounts.agent },
    { key: "user", label: text.sourceUser, count: sourceCounts.user },
    { key: "plugin", label: text.sourcePlugin, count: sourceCounts.plugin },
    { key: "channel", label: text.sourceChannel, count: sourceCounts.channel },
  ];

  const normalized = query.trim().toLowerCase();
  const items = channelScopedItems.filter((skill) => {
    if (sourceFilter !== "all" && skill.source !== sourceFilter) return false;
    if (!normalized) return true;
    return [skill.name, skill.id, skill.description ?? "", skill.origin ?? ""].some((value) =>
      value.toLowerCase().includes(normalized),
    );
  });

  const remove = async (skill: Skill) => {
    try {
      await unwrap(client.DELETE("/api/v1/skills/{id}", { params: { path: { id: skill.id } } }));
      toast.success(text.deleted);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
    } catch (e) {
      toast.error(errorMessage(e));
    }
  };

  const reset = async (skill: Skill) => {
    try {
      await unwrap<Skill>(client.POST("/api/v1/skills/{id}/reset", { params: { path: { id: skill.id } } }));
      toast.success(text.resetDone);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
    } catch (e) {
      toast.error(errorMessage(e));
    }
  };

  const toggleDisabled = async (skill: Skill, nextDisabled: boolean) => {
    setTogglingID(skill.id);
    try {
      await unwrap<Skill>(client.PUT("/api/v1/skills/{id}", { params: { path: { id: skill.id } }, body: { disabled: nextDisabled } }));
      toast.success(nextDisabled ? text.disabledToast : text.enabledToast);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
    } catch (e) {
      toast.error(errorMessage(e));
    } finally {
      setTogglingID(undefined);
    }
  };

  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-44 flex-1 max-w-xs">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden />
          <Input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={text.searchPlaceholder}
            aria-label={text.searchPlaceholder}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            className="pr-7 pl-8"
          />
          {query && (
            <button
              type="button"
              onClick={() => setQuery("")}
              aria-label={shared.clearSearch}
              className="absolute top-1/2 right-2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
            >
              <X className="size-3.5" aria-hidden />
            </button>
          )}
        </div>
        <ChannelFilterSelect
          value={channelFilter}
          onChange={setChannelFilter}
          options={channelOptions}
          ariaLabel={text.channelFilter}
          allLabel={text.allChannels}
          offlineLabel={text.offline}
        />
        {list.isSuccess && list.items.length > 0 && (
          <Button size="sm" className="ml-auto" onClick={openNewSkill}>
            <Plus /> {text.createSkill}
          </Button>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <div role="group" aria-label={text.sourceFilter} className="flex flex-wrap items-center gap-1">
          {sourceFilters.map((item) => (
            <button
              key={item.key}
              type="button"
              aria-pressed={sourceFilter === item.key}
              onClick={() => {
                setSourceFilter(item.key);
                if (channelFilter && item.key !== "all" && item.key !== "channel") {
                  setChannelFilter("");
                }
              }}
              className={cn(
                "inline-flex h-7 items-center gap-1 rounded-control border px-2.5 text-xs whitespace-nowrap transition-colors",
                sourceFilter === item.key
                  ? "border-foreground/20 bg-hover font-medium text-foreground"
                  : "border-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span>{item.label}</span>
              <span className="tabular text-faint">{item.count}</span>
            </button>
          ))}
        </div>
      </div>

      {channelFilter && (
        <ChannelFilterChipStrip
          channelName={activeChannelName}
          channelType={activeChannelOption?.type}
          channelIcon={activeChannelOption?.icon}
          summary={formatMessage(text.channelFilterCount, { count: channelScopedItems.length })}
          clearLabel={text.clearChannelFilter}
          onClear={() => setChannelFilter("")}
          action={
            router ? (
              <Link
                to="/channels/$channelID"
                params={{ channelID: channelFilter }}
                className="inline-flex items-center gap-0.5 text-xs text-muted-foreground transition-colors hover:text-foreground hover:underline"
              >
                <span>{text.viewChannel}</span>
                <ArrowUpRight className="size-3" aria-hidden />
              </Link>
            ) : undefined
          }
        />
      )}

      {list.error ? (
        <LoadError resource="skills" error={list.error} onRetry={list.retry} />
      ) : (
        <>
          <Table>
            <thead>
              <tr>
                <Th className="w-full">{text.name}</Th>
                <Th className="whitespace-nowrap">{text.source}</Th>
                <Th className="whitespace-nowrap">{text.status}</Th>
                <Th className="hidden whitespace-nowrap min-[1000px]:table-cell">{text.updated}</Th>
                <Th className="w-16" />
              </tr>
            </thead>
            <tbody>
              {list.isPending ? (
                <TableSkeleton cols={5} />
              ) : items.length === 0 ? (
                <tr>
                  <Td colSpan={5}>
                    {list.items.length === 0 ? (
                      <EmptyState
                        icon={<BookOpen />}
                        title={text.empty}
                        description={text.emptyHint}
                        action={<Button size="sm" onClick={openNewSkill}>{text.createSkill}</Button>}
                      />
                    ) : (
                      <EmptyState
                        icon={<BookOpen />}
                        title={text.noMatches}
                        action={
                          channelFilter ? (
                            <Button type="button" variant="outline" size="sm" onClick={() => setChannelFilter("")}>
                              {text.clearChannelFilter}
                            </Button>
                          ) : undefined
                        }
                      />
                    )}
                  </Td>
                </tr>
              ) : (
                items.map((s) => (
                  <MenuRow
                    key={s.id}
                    className="cursor-pointer"
                    onClick={(event) => {
                      if (shouldIgnoreRowClick(event)) return;
                      openSkillDetail(s.id);
                    }}
                  >
                    <Td className={cn("max-w-0 py-2.5", s.disabled && "opacity-60")}>
                      <div data-row-title className="grid min-w-0 gap-0.5 text-left">
                        <button
                          type="button"
                          className="block max-w-full truncate text-left font-medium text-foreground hover:underline"
                          aria-label={formatMessage(text.viewRow, { name: s.name })}
                          title={s.name}
                          onClick={() => openSkillDetail(s.id)}
                        >
                          {s.name}
                        </button>
                        <span className="block truncate font-mono text-xs text-muted-foreground" title={`/${s.id}`}>
                          /{s.id}
                        </span>
                      </div>
                    </Td>
                    <Td className={cn("whitespace-nowrap", s.disabled && "opacity-60")}>
                      <span className="inline-flex flex-wrap items-center gap-1">
                        <SkillSourceBadges skill={s} text={text} onOpenPlugin={openPluginSkills} onOpenChannel={openChannel} />
                      </span>
                    </Td>
                    <Td className="whitespace-nowrap">
                      <Switch
                        aria-label={formatMessage(text.toggleSkill, { name: s.name })}
                        checked={!s.disabled}
                        disabled={togglingID === s.id}
                        onCheckedChange={(checked) => void toggleDisabled(s, !checked)}
                      />
                    </Td>
                    <Td className={cn("hidden whitespace-nowrap text-muted-foreground tabular min-[1000px]:table-cell", s.disabled && "opacity-60")}>
                      {s.updatedAt ? <Timestamp value={s.updatedAt} /> : "—"}
                    </Td>
                    <Td className="sticky right-0 bg-card text-right whitespace-nowrap">
                      <RowMenu name={s.name}>
                        {s.readOnly ? (
                          <>
                            <DropdownMenuItem onSelect={() => openSkillDetail(s.id)}>
                              <Eye />{text.viewAction}
                            </DropdownMenuItem>
                            {s.source === "plugin" && (
                              <>
                                <DropdownMenuItem onSelect={() => setDetachTarget(s)}>
                                  <Copy />{text.copyAction}
                                </DropdownMenuItem>
                                {pluginNameOfSkill(s) && (
                                  <DropdownMenuItem onSelect={() => openPluginSkills(pluginNameOfSkill(s))}>
                                    <Puzzle />{text.viewPlugin}
                                  </DropdownMenuItem>
                                )}
                              </>
                            )}
                          </>
                        ) : (
                          <>
                            <DropdownMenuItem onSelect={() => openSkillDetail(s.id, true)}>
                              <Pencil />{text.editAction}
                            </DropdownMenuItem>
                            {s.source === "builtin" ? (
                              s.overridden && (
                                <>
                                  <DropdownMenuSeparator />
                                  <ConfirmRowAction
                                    title={formatMessage(text.resetSkill, { name: s.name })}
                                    description={text.resetHint}
                                    confirmLabel={text.reset}
                                    destructive={false}
                                    onConfirm={() => reset(s)}
                                  ><RotateCcw />{text.resetAction}</ConfirmRowAction>
                                </>
                              )
                            ) : (
                              <>
                                <DropdownMenuSeparator />
                                <ConfirmRowAction
                                  title={formatMessage(text.deleteSkill, { name: s.name })}
                                  description={text.deleteHint}
                                  confirmLabel={text.delete}
                                  onConfirm={() => remove(s)}
                                ><Trash2 />{text.deleteAction}</ConfirmRowAction>
                              </>
                            )}
                          </>
                        )}
                      </RowMenu>
                    </Td>
                  </MenuRow>
                ))
              )}
            </tbody>
          </Table>
          <LoadMore hasNextPage={list.hasNextPage} isFetchingNextPage={list.isFetchingNextPage} fetchNextPage={list.fetchNextPage} count={items.length} />
        </>
      )}
      <PluginDetachSkillDialog
        skill={
          detachTarget
            ? { name: detachTarget.name, pluginReferenceCount: detachTarget.pluginReferenceCount ?? 0 }
            : null
        }
        onClose={() => setDetachTarget(null)}
        onConfirm={async () => {
          if (!detachTarget) return;
          const res = await unwrap<Schemas["http.SkillDetachResp"]>(
            client.POST("/api/v1/skills/{id}/detach", {
              params: { path: { id: detachTarget.id } },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
          void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
          void queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
          toast.success(pt("DetachDoneToast"), {
            action: {
              label: pt("DetachEditAction"),
              onClick: () => openSkillDetail(res.skill.id, true),
            },
          });
        }}
      />
    </div>
  );
}
