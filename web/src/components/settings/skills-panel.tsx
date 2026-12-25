import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { BookOpen, Copy, Eye, Pencil, Plus, Puzzle, RotateCcw, Trash2 } from "lucide-react";
import { lazy, Suspense, useCallback, useEffect, useRef, useState, useSyncExternalStore, type FormEvent } from "react";
import { toast } from "sonner";
import { LoadMore, SearchInput, Table, TableSkeleton, Td, Th } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowDescription, RowMenu, duplicateTitles } from "@/components/object-list";
import { PluginDetachSkillDialog } from "@/components/plugins/plugin-dialogs";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, EmptyState, LoadError, Spinner, Timestamp } from "@/components/ui/display";
import { Field, Input, Switch, Textarea } from "@/components/ui/form";
import { DropdownMenuItem, DropdownMenuSeparator, Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/menu";
import { client, errorMessage, unwrap, type Page as ListPage, type Schemas, type Skill } from "@/lib/api";
import { pluginKeys } from "@/lib/plugins";
import { useCursorList } from "@/lib/query";
import { skillKeys } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { skillsChinese, skillsEnglish } from "@/locales/skills";

const Markdown = lazy(() => import("@/components/markdown"));
const useText = () => useLocale() === "zh-Hans" ? skillsChinese : skillsEnglish;

type SkillSourceFilter = "all" | "builtin" | "agent" | "user" | "plugin" | "channel";

/** Skill and tool IDs share the server rule: lowercase start, then [a-z0-9_-], at most 64 bytes. */
export const resourceIDPattern = /^[a-z][a-z0-9_-]{0,63}$/;

function skillSourceVersion(skill: Skill): string {
  return JSON.stringify([skill.id, skill.updatedAt ?? "", skill.overridden, skill.name, skill.description, skill.content]);
}

function pluginNameOfSkill(skill: Skill): string {
  if (skill.source !== "plugin") return "";
  if (skill.originID?.trim()) return skill.originID.trim();
  if (skill.origin?.trim()) return skill.origin.trim();
  const dot = skill.id.indexOf(".");
  return dot > 0 ? skill.id.slice(0, dot) : "";
}

function SkillSourceBadges({
  skill,
  text,
  onOpenPlugin,
}: {
  skill: Skill;
  text: typeof skillsEnglish;
  onOpenPlugin?: (pluginName: string) => void;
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
          className="relative z-10 inline-flex items-center gap-1 rounded-chip border border-border bg-muted/40 px-2 py-0.5 text-xs text-foreground transition-colors hover:bg-hover outline-none focus-visible:ring-2 focus-visible:ring-ring"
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
    return (
      <>
        <Badge tone="outline">{label}</Badge>
        {skill.offline && <Badge tone="neutral">{text.offline}</Badge>}
      </>
    );
  }
  return <Badge tone="neutral">{text.sourceUser}</Badge>;
}

function SkillDialog({
  skill,
  open,
  onOpenChange,
  onRequestCopyPluginSkill,
  onOpenPlugin,
}: {
  skill?: Skill;
  open: boolean;
  onOpenChange: (v: boolean) => void;
  onRequestCopyPluginSkill: (skill: Skill) => void;
  onOpenPlugin: (pluginName: string) => void;
}) {
  const text = useText();
  const queryClient = useQueryClient();
  const editing = !!skill;
  const detail = useQuery({
    queryKey: skillKeys.detail(skill?.id),
    queryFn: () => unwrap<Skill>(client.GET("/api/v1/skills/{id}", { params: { path: { id: skill!.id } } })),
    enabled: open && editing,
  });
  const source = detail.data ?? skill;
  const [id, setID] = useState("");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [content, setContent] = useState("");
  const [loadedFor, setLoadedFor] = useState<string | undefined>();
  const sourceVersion = source ? skillSourceVersion(source) : undefined;
  if (open && source && sourceVersion && loadedFor !== sourceVersion) {
    setLoadedFor(sourceVersion);
    setID(source.id);
    setName(source.name);
    setDescription(source.description);
    setContent(source.content);
  }
  if (!open && loadedFor !== undefined) {
    setLoadedFor(undefined);
    setID("");
    setName("");
    setDescription("");
    setContent("");
  }
  const idError = !editing && id && !resourceIDPattern.test(id) ? text.idRule : undefined;
  const save = useMutation({
    mutationFn: () =>
      editing
        ? unwrap<Skill>(client.PUT("/api/v1/skills/{id}", { params: { path: { id: skill.id } }, body: { name, description, content } }))
        : unwrap<Skill>(client.POST("/api/v1/skills", { body: { id, name, description, content } })),
    onSuccess: () => {
      toast.success(editing ? text.saved : text.created);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
      onOpenChange(false);
    },
    onError: (e) => toast.error(errorMessage(e)),
  });
  const resetMutation = useMutation({
    mutationFn: () => unwrap<Skill>(client.POST("/api/v1/skills/{id}/reset", { params: { path: { id: skill!.id } } })),
    onSuccess: (updated) => {
      toast.success(text.resetDone);
      queryClient.setQueryData(skillKeys.detail(updated.id), updated);
      setLoadedFor(skillSourceVersion(updated));
      setName(updated.name);
      setDescription(updated.description);
      setContent(updated.content);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });
  const busy = save.isPending || resetMutation.isPending;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };
  const isReadOnly = Boolean(editing && source?.readOnly);
  const isBuiltin = editing && source?.source === "builtin";
  const isOverridden = Boolean(isBuiltin && source?.overridden);
  if (isReadOnly && source) {
    const pluginName = pluginNameOfSkill(source);
    return (
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent wide>
          <DialogHeader
            title={
              <span className="inline-flex flex-wrap items-center gap-2">
                <span>{source.name}</span>
                <SkillSourceBadges skill={source} text={text} />
              </span>
            }
            description={text.readOnlyHint}
          />
          {detail.isPending ? (
            <div className="flex justify-center py-10 text-muted-foreground">
              <Spinner />
            </div>
          ) : (
            <div className="grid gap-4">
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone="neutral" className="font-mono font-normal">/{source.id}</Badge>
                {source.description && <p className="text-sm text-muted-foreground">{source.description}</p>}
              </div>
              <Tabs defaultValue="preview">
                <TabsList>
                  <TabsTrigger value="preview">{text.preview}</TabsTrigger>
                  <TabsTrigger value="raw">{text.rawContent}</TabsTrigger>
                </TabsList>
                <TabsContent value="preview">
                  <div className="min-h-72 rounded-md border bg-card p-4 text-sm">
                    {source.content ? (
                      <Suspense fallback={<Spinner />}>
                        <Markdown text={source.content} className="prose-morning" />
                      </Suspense>
                    ) : (
                      <p className="text-muted-foreground">{text.noContent}</p>
                    )}
                  </div>
                </TabsContent>
                <TabsContent value="raw">
                  <pre className="min-h-72 overflow-x-auto whitespace-pre-wrap rounded-md border bg-card p-4 font-mono text-[13px]">
                    {source.content || text.noContent}
                  </pre>
                </TabsContent>
              </Tabs>
              <DialogFooter>
                {source.source === "plugin" && pluginName && (
                  <Button
                    variant="ghost"
                    className="sm:mr-auto"
                    onClick={() => {
                      onOpenChange(false);
                      onOpenPlugin(pluginName);
                    }}
                  >
                    {text.viewPlugin}
                  </Button>
                )}
                <Button variant="outline" onClick={() => onOpenChange(false)}>
                  {text.close}
                </Button>
                {source.source === "plugin" && (
                  <Button
                    onClick={() => {
                      onOpenChange(false);
                      onRequestCopyPluginSkill(source);
                    }}
                  >
                    {text.copyAction}
                  </Button>
                )}
              </DialogFooter>
            </div>
          )}
        </DialogContent>
      </Dialog>
    );
  }
  return (
    <Dialog open={open} onOpenChange={(v) => !busy && onOpenChange(v)}>
      <DialogContent wide>
        <DialogHeader
          title={
            editing ? (
              <span className="inline-flex flex-wrap items-center gap-2">
                <span>{formatMessage(text.editSkill, { id: skill.id })}</span>
                {isBuiltin && <Badge tone="primary">{text.sourceBuiltin}</Badge>}
                {isOverridden && <Badge tone="warning">{text.overridden}</Badge>}
              </span>
            ) : (
              text.createSkill
            )
          }
          description={text.editHint}
        />
        {editing && detail.isPending ? (
          <div className="flex justify-center py-10 text-muted-foreground">
            <Spinner />
          </div>
        ) : (
          <form onSubmit={submit} className="grid gap-4">
            <div className="grid items-start gap-4 sm:grid-cols-2">
              <Field label={text.id} required hint={editing ? text.idFixed : text.idHint} error={idError}>
                {(p) => <Input {...p} value={id} onChange={(e) => setID(e.target.value)} disabled={editing} className="font-mono" required />}
              </Field>
              <Field label={text.name} required>
                {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} required />}
              </Field>
            </div>
            <Field label={text.description} hint={text.descriptionHint}>
              {(p) => <Input {...p} value={description} onChange={(e) => setDescription(e.target.value)} />}
            </Field>
            <Tabs defaultValue="edit">
              <TabsList>
                <TabsTrigger value="edit">{text.body}</TabsTrigger>
                <TabsTrigger value="preview">{text.preview}</TabsTrigger>
              </TabsList>
              <TabsContent value="edit">
                <Textarea aria-label={text.content} value={content} onChange={(e) => setContent(e.target.value)} className="min-h-72 font-mono text-[13px]" placeholder={text.contentPlaceholder} required />
              </TabsContent>
              <TabsContent value="preview">
                <div className="min-h-72 rounded-md border bg-card p-4 text-sm">
                  {content ? (
                    <Suspense fallback={<Spinner />}>
                      <Markdown text={content} className="prose-morning" />
                    </Suspense>
                  ) : (
                    <p className="text-muted-foreground">{text.noContent}</p>
                  )}
                </div>
              </TabsContent>
            </Tabs>
            <DialogFooter>
              {isOverridden && (
                <Button type="button" variant="outline" className="sm:mr-auto" disabled={busy} onClick={() => resetMutation.mutate()}>
                  {resetMutation.isPending ? <Spinner className="size-4" /> : <RotateCcw />}
                  {text.resetToDefault}
                </Button>
              )}
              <Button variant="outline" onClick={() => onOpenChange(false)} disabled={busy}>
                {text.cancel}
              </Button>
              <Button type="submit" disabled={busy || !name.trim() || !content.trim() || (!editing && (!id || !!idError))}>
                {save.isPending && <Spinner className="size-4" />}
                {editing ? text.save : text.create}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}

export function SkillsPanel() {
  const text = useText();
  const router = useRouter({ warn: false });
  const subscribeEdit = useCallback(
    (onStoreChange: () => void) => (router ? router.subscribe("onResolved", onStoreChange) : () => {}),
    [router],
  );
  const getEditSnapshot = useCallback(() => {
    const s = router?.state?.location?.search as { edit?: unknown } | undefined;
    return typeof s?.edit === "string" ? s.edit.trim() : "";
  }, [router]);
  const editSkillID = useSyncExternalStore(subscribeEdit, getEditSnapshot, () => "");
  const queryClient = useQueryClient();
  const [editing, setEditing] = useState<Skill | undefined>();
  const [dialogOpen, setInternalOpen] = useState(false);
  const [detachTarget, setDetachTarget] = useState<Skill | null>(null);
  const [query, setQuery] = useState("");
  const [sourceFilter, setSourceFilter] = useState<SkillSourceFilter>("all");
  const [togglingID, setTogglingID] = useState<string | undefined>();
  const handledEditRef = useRef("");
  const list = useCursorList<Skill>(skillKeys.pagedList(), (after) => unwrap<ListPage<Skill>>(client.GET("/api/v1/skills", { params: { query: { after, limit: 100 } } })));

  useEffect(() => {
    if (!editSkillID) {
      handledEditRef.current = "";
      return;
    }
    if (handledEditRef.current === editSkillID) return;
    const fromList = list.items.find((s) => s.id === editSkillID);
    if (fromList) {
      handledEditRef.current = editSkillID;
      setEditing(fromList);
      setInternalOpen(true);
      void router?.navigate({ to: "/ai/skills", search: {}, replace: true });
      return;
    }
    if (list.isPending) return;
    handledEditRef.current = editSkillID;
    let active = true;
    void unwrap<Skill>(client.GET("/api/v1/skills/{id}", { params: { path: { id: editSkillID } } }))
      .then((fetched) => {
        if (!active) return;
        setEditing(fetched);
        setInternalOpen(true);
        void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
        void router?.navigate({ to: "/ai/skills", search: {}, replace: true });
      })
      .catch(() => undefined);
    return () => {
      active = false;
    };
  }, [editSkillID, list.items, list.isPending, queryClient, router]);

  const openPluginSkills = (pluginName: string) => {
    void router?.navigate({
      to: "/settings/plugins/installed/$name",
      params: { name: pluginName },
      search: { tab: "skills" },
    });
  };

  const setDialogOpen = (next: boolean) => {
    if (!next) setEditing(undefined);
    setInternalOpen(next);
  };

  const sourceCounts = {
    all: list.items.length,
    builtin: list.items.filter((s) => s.source === "builtin").length,
    agent: list.items.filter((s) => s.source === "agent").length,
    user: list.items.filter((s) => s.source === "user").length,
    plugin: list.items.filter((s) => s.source === "plugin").length,
    channel: list.items.filter((s) => s.source === "channel").length,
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
  const items = list.items.filter((skill) => {
    if (sourceFilter !== "all" && skill.source !== sourceFilter) return false;
    if (!normalized) return true;
    return [skill.name, skill.id, skill.description ?? "", skill.origin ?? ""].some((value) => value.toLowerCase().includes(normalized));
  });
  const duplicates = duplicateTitles(items.map((skill) => skill.name));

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
        <SearchInput value={query} onChange={setQuery} className="min-w-44 flex-1 max-w-xs" delay={120} />
        <div role="group" aria-label={text.sourceFilter} className="flex flex-wrap items-center gap-1">
          {sourceFilters.map((item) => (
            <button
              key={item.key}
              type="button"
              aria-pressed={sourceFilter === item.key}
              onClick={() => setSourceFilter(item.key)}
              className={cn(
                "inline-flex h-7 items-center gap-1 rounded-control border px-2.5 text-xs whitespace-nowrap transition-colors",
                sourceFilter === item.key ? "border-foreground/20 bg-hover font-medium text-foreground" : "border-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span>{item.label}</span>
              <span className="tabular text-faint">{item.count}</span>
            </button>
          ))}
        </div>
        {list.isSuccess && list.items.length > 0 && (
          <Button size="sm" className="ml-auto" onClick={() => { setEditing(undefined); setDialogOpen(true); }}>
            <Plus /> {text.createSkill}
          </Button>
        )}
      </div>
      {list.error ? (
        <LoadError resource="skills" error={list.error} onRetry={list.retry} />
      ) : (
        <>
          <Table>
            <thead>
              <tr>
                <Th>{text.name}</Th>
                <Th className="whitespace-nowrap">{text.source}</Th>
                <Th className="whitespace-nowrap">{text.status}</Th>
                <Th className="whitespace-nowrap">{text.updated}</Th>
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
                      <EmptyState icon={<BookOpen />} title={text.empty} description={text.emptyHint} action={<Button size="sm" onClick={() => { setEditing(undefined); setDialogOpen(true); }}>{text.createSkill}</Button>} />
                    ) : (
                      <EmptyState icon={<BookOpen />} title={text.noMatches} />
                    )}
                  </Td>
                </tr>
              ) : (
                items.map((s) => (
                  <MenuRow key={s.id}>
                    <Td className={cn("max-w-xs", s.disabled && "opacity-60")}>
                      <div data-row-title className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
                        <button
                          type="button"
                          className="font-medium after:absolute after:inset-0"
                          aria-label={formatMessage(s.readOnly ? text.viewRow : text.editRow, { name: s.name })}
                          onClick={() => { setEditing(s); setDialogOpen(true); }}
                        >
                          {s.name}
                        </button>
                        <span className="font-mono text-xs text-muted-foreground">/{s.id}</span>
                      </div>
                      <RowDescription description={s.description} suffix={duplicates.has(s.name) ? s.id.slice(-6) : undefined} />
                    </Td>
                    <Td className={cn("whitespace-nowrap", s.disabled && "opacity-60")}>
                      <span className="inline-flex flex-wrap items-center gap-1">
                        <SkillSourceBadges skill={s} text={text} onOpenPlugin={openPluginSkills} />
                      </span>
                    </Td>
                    <Td className="whitespace-nowrap">
                      <Switch
                        className="relative z-10"
                        aria-label={formatMessage(text.toggleSkill, { name: s.name })}
                        checked={!s.disabled}
                        disabled={togglingID === s.id}
                        onCheckedChange={(checked) => void toggleDisabled(s, !checked)}
                      />
                    </Td>
                    <Td className={cn("whitespace-nowrap text-muted-foreground tabular", s.disabled && "opacity-60")}>
                      {s.updatedAt ? <Timestamp value={s.updatedAt} /> : "—"}
                    </Td>
                    <Td className="sticky right-0 bg-card text-right whitespace-nowrap">
                      <RowMenu name={s.name}>
                        {s.readOnly ? (
                          <>
                            <DropdownMenuItem onSelect={() => { setEditing(s); setDialogOpen(true); }}>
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
                            <DropdownMenuItem onSelect={() => { setEditing(s); setDialogOpen(true); }}>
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
          <LoadMore hasNextPage={list.hasNextPage} isFetchingNextPage={list.isFetchingNextPage} fetchNextPage={list.fetchNextPage} count={list.items.length} />
        </>
      )}
      <SkillDialog
        skill={editing}
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        onRequestCopyPluginSkill={(skill) => setDetachTarget(skill)}
        onOpenPlugin={openPluginSkills}
      />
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
              onClick: () => {
                setEditing(res.skill);
                setDialogOpen(true);
              },
            },
          });
        }}
      />
    </div>
  );
}
