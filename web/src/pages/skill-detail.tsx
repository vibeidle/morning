import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { ArrowUpRight, BookOpen, Copy, Pencil, Puzzle, RotateCcw, Trash2 } from "lucide-react";
import { lazy, Suspense, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { PageHeader } from "@/components/layout/page";
import { PluginDetachSkillDialog } from "@/components/plugins/plugin-dialogs";
import {
  SettingsEntityHeader,
  SettingsFormShell,
  SettingsListCard,
  SettingsListRow,
  SettingsPageContent,
  SettingsPageShell,
  SettingsStickyFooter,
} from "@/components/settings/settings-page-layout";
import {
  channelIDOfSkill,
  pluginNameOfSkill,
  resourceIDPattern,
  SkillSourceBadges,
} from "@/components/settings/skills-panel";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { DirtyLeaveDialog, useDirtyLeaveGuard, useNotifyDirty } from "@/components/ui/dirty-leave-guard";
import { Badge, EmptyState, LoadError, Skeleton, Spinner, Timestamp } from "@/components/ui/display";
import { Field, FormRow, FormSection, Input, Switch, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas, type Skill } from "@/lib/api";
import { pluginKeys } from "@/lib/plugins";
import { skillKeys } from "@/lib/tools-query";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";
import { skillsChinese, skillsEnglish } from "@/locales/skills";

const Markdown = lazy(() => import("@/components/markdown"));
const useText = () => useLocale() === "zh-Hans" ? skillsChinese : skillsEnglish;

function stripMarkdownFrontmatter(content: string): string {
  return content.replace(/^---\r?\n[\s\S]*?\r?\n---(?:\r?\n|$)/, "");
}

function SegmentedBodyToggle<T extends string>({
  ariaLabel,
  value,
  options,
  onChange,
}: {
  ariaLabel: string;
  value: T;
  options: Array<{ value: T; label: string }>;
  onChange: (next: T) => void;
}) {
  return (
    <div
      role="group"
      aria-label={ariaLabel}
      className="inline-flex items-center rounded-control bg-muted p-0.5"
    >
      {options.map((opt) => {
        const active = value === opt.value;
        return (
          <button
            key={opt.value}
            type="button"
            aria-pressed={active}
            onClick={() => onChange(opt.value)}
            className={cn(
              "inline-flex h-7 items-center rounded-[5px] px-2.5 text-xs font-medium whitespace-nowrap transition-colors",
              active
                ? "bg-card text-foreground shadow-xs"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}

function SkillFormView({
  skill,
  onDirtyChange,
  onSaved,
  onDeleted,
  onCancel,
}: {
  skill?: Skill;
  onDirtyChange: (dirty: boolean) => void;
  onSaved: (saved: Skill) => void;
  onDeleted?: () => void;
  onCancel: () => void;
}) {
  const text = useText();
  const queryClient = useQueryClient();
  const editing = Boolean(skill);

  const [baseline, setBaseline] = useState(() => ({
    name: skill?.name ?? "",
    description: skill?.description ?? "",
    content: skill?.content ?? "",
    disabled: Boolean(skill?.disabled),
  }));
  const [id, setID] = useState(skill?.id ?? "");
  const [name, setName] = useState(baseline.name);
  const [description, setDescription] = useState(baseline.description);
  const [content, setContent] = useState(baseline.content);
  const [disabled, setDisabled] = useState(baseline.disabled);
  const [bodyMode, setBodyMode] = useState<"edit" | "preview">("edit");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [confirmReset, setConfirmReset] = useState(false);

  const dirty = editing
    ? name !== baseline.name ||
      description !== baseline.description ||
      content !== baseline.content ||
      disabled !== baseline.disabled
    : Boolean(id.trim() || name.trim() || description.trim() || content.trim());

  if (editing && skill) {
    const serverName = skill.name ?? "";
    const serverDescription = skill.description ?? "";
    const serverContent = skill.content ?? "";
    const serverDisabled = Boolean(skill.disabled);
    if (!dirty) {
      if (
        serverName !== baseline.name ||
        serverDescription !== baseline.description ||
        serverContent !== baseline.content ||
        serverDisabled !== baseline.disabled
      ) {
        setBaseline({
          name: serverName,
          description: serverDescription,
          content: serverContent,
          disabled: serverDisabled,
        });
        setName(serverName);
        setDescription(serverDescription);
        setContent(serverContent);
        setDisabled(serverDisabled);
      }
    } else if (disabled === baseline.disabled && serverDisabled !== baseline.disabled) {
      setBaseline((prev) => ({ ...prev, disabled: serverDisabled }));
      setDisabled(serverDisabled);
    }
  }

  useNotifyDirty(dirty, onDirtyChange);

  const idError = !editing && id && !resourceIDPattern.test(id) ? text.idRule : undefined;
  const isBuiltin = Boolean(editing && skill?.source === "builtin");
  const isOverridden = Boolean(isBuiltin && skill?.overridden);

  const save = useMutation({
    mutationFn: () =>
      editing
        ? unwrap<Skill>(
            client.PUT("/api/v1/skills/{id}", {
              params: { path: { id: skill!.id } },
              body: { name, description, content, disabled },
            }),
          )
        : unwrap<Skill>(
            client.POST("/api/v1/skills", {
              body: { id, name, description, content },
            }),
          ),
    onSuccess: (saved) => {
      toast.success(editing ? text.saved : text.created);
      queryClient.setQueryData(skillKeys.detail(saved.id), saved);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
      onDirtyChange(false);
      onSaved(saved);
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const resetMutation = useMutation({
    mutationFn: () =>
      unwrap<Skill>(
        client.POST("/api/v1/skills/{id}/reset", {
          params: { path: { id: skill!.id } },
        }),
      ),
    onSuccess: (updated) => {
      toast.success(text.resetDone);
      queryClient.setQueryData(skillKeys.detail(updated.id), updated);
      const nextBaseline = {
        name: updated.name ?? "",
        description: updated.description ?? "",
        content: updated.content ?? "",
        disabled: Boolean(updated.disabled),
      };
      setBaseline(nextBaseline);
      setName(nextBaseline.name);
      setDescription(nextBaseline.description);
      setContent(nextBaseline.content);
      setDisabled(nextBaseline.disabled);
      setConfirmReset(false);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const deleteMutation = useMutation({
    mutationFn: () =>
      unwrap(
        client.DELETE("/api/v1/skills/{id}", {
          params: { path: { id: skill!.id } },
        }),
      ),
    onSuccess: () => {
      toast.success(text.deleted);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
      setConfirmDelete(false);
      onDirtyChange(false);
      onDeleted?.();
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const busy = save.isPending || resetMutation.isPending || deleteMutation.isPending;
  const canSubmit = !busy && Boolean(name.trim()) && Boolean(content.trim()) && (editing || (Boolean(id.trim()) && !idError));

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!canSubmit) return;
    save.mutate();
  };

  return (
    <>
      <SettingsFormShell
        onSubmit={submit}
        ariaLabel={editing ? formatMessage(text.editSkill, { id: skill!.id }) : text.createSkill}
        footer={
          <SettingsStickyFooter
            left={
              editing ? (
                isBuiltin ? (
                  isOverridden ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={busy}
                      onClick={() => setConfirmReset(true)}
                    >
                      <RotateCcw className="size-3.5" aria-hidden />
                      {text.resetToDefault}
                    </Button>
                  ) : undefined
                ) : (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="text-destructive hover:text-destructive"
                    disabled={busy}
                    onClick={() => setConfirmDelete(true)}
                  >
                    <Trash2 className="size-3.5" aria-hidden />
                    {text.deleteAction}
                  </Button>
                )
              ) : undefined
            }
            status={<span>{dirty ? text.unsavedChanges : text.noUnsavedChanges}</span>}
            actions={
              <>
                <Button type="button" variant="outline" disabled={busy} onClick={onCancel}>
                  {text.cancel}
                </Button>
                <Button type="submit" disabled={!canSubmit}>
                  {save.isPending && <Spinner className="size-4" />}
                  {editing ? text.save : text.create}
                </Button>
              </>
            }
          />
        }
      >
        {editing && skill && (
          <SettingsEntityHeader
            icon={<BookOpen />}
            title={name || skill.name}
            meta={
              <>
                <span className="inline-flex items-center gap-0.5 rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                  <span>/{skill.id}</span>
                  <CopyButton value={skill.id} className="size-5" />
                </span>
                <SkillSourceBadges skill={skill} text={text} />
                {skill.updatedAt && (
                  <span className="inline-flex items-center gap-1">
                    <span>{text.updatedAt}</span>
                    <Timestamp value={skill.updatedAt} />
                  </span>
                )}
              </>
            }
          />
        )}

        <FormSection title={text.basicInfo} description={text.editHint} divided={editing}>
          <FormRow cols={2}>
            {editing ? (
              <>
                <Field label={text.name} required hint={text.nameHint}>
                  {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} required />}
                </Field>
                <Field label={text.id} hint={text.idFixed}>
                  {(p) => <Input {...p} value={id} disabled className="font-mono" />}
                </Field>
              </>
            ) : (
              <>
                <Field label={text.id} required hint={text.idHint} error={idError}>
                  {(p) => (
                    <Input
                      {...p}
                      value={id}
                      onChange={(e) => setID(e.target.value)}
                      className="font-mono"
                      autoCorrect="off"
                      autoCapitalize="none"
                      spellCheck={false}
                      required
                    />
                  )}
                </Field>
                <Field label={text.name} required hint={text.nameHint}>
                  {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} required />}
                </Field>
              </>
            )}
          </FormRow>
          <Field label={text.description} hint={text.descriptionHint}>
            {(p) => <Input {...p} value={description} onChange={(e) => setDescription(e.target.value)} />}
          </Field>
          {editing && (
            <SettingsListCard>
              <SettingsListRow
                title={text.enableSkill}
                description={text.enableSkillHint}
                trailing={
                  <Switch
                    aria-label={formatMessage(text.toggleSkill, { name: name || skill!.name })}
                    checked={!disabled}
                    disabled={busy}
                    onCheckedChange={(checked) => setDisabled(!checked)}
                  />
                }
              />
            </SettingsListCard>
          )}
        </FormSection>

        <FormSection
          title={text.body}
          description={text.bodySectionHint}
          action={
            <SegmentedBodyToggle
              ariaLabel={text.bodyViewMode}
              value={bodyMode}
              options={[
                { value: "edit", label: text.editTab },
                { value: "preview", label: text.preview },
              ]}
              onChange={setBodyMode}
            />
          }
        >
          {bodyMode === "edit" ? (
            <div className="grid min-w-0 gap-1.5">
              <Textarea
                aria-label={text.content}
                value={content}
                onChange={(e) => setContent(e.target.value)}
                className="min-h-80 font-mono text-[13px]"
                placeholder={text.contentPlaceholder}
                required
              />
              <p className="text-xs text-muted-foreground tabular">
                {formatMessage(text.charCount, { count: content.length })}
              </p>
            </div>
          ) : (
            <div
              data-skill-markdown-preview=""
              className="min-h-60 min-w-0 max-w-full overflow-x-auto text-sm [&_pre]:max-w-full [&_pre]:overflow-x-auto [&_table]:max-w-full"
            >
              {stripMarkdownFrontmatter(content).trim() ? (
                <Suspense fallback={<Spinner />}>
                  <Markdown text={stripMarkdownFrontmatter(content)} className="prose-morning min-w-0 max-w-full" />
                </Suspense>
              ) : (
                <p className="text-muted-foreground">{text.noContent}</p>
              )}
            </div>
          )}
        </FormSection>
      </SettingsFormShell>

      {editing && skill && (
        <>
          <ConfirmDialog
            open={confirmDelete}
            onOpenChange={setConfirmDelete}
            title={formatMessage(text.deleteSkill, { name: skill.name })}
            description={text.deleteHint}
            confirmLabel={text.delete}
            destructive
            onConfirm={async () => {
              await deleteMutation.mutateAsync();
            }}
          />
          <ConfirmDialog
            open={confirmReset}
            onOpenChange={setConfirmReset}
            title={formatMessage(text.resetSkill, { name: skill.name })}
            description={text.resetHint}
            confirmLabel={text.reset}
            destructive={false}
            onConfirm={async () => {
              await resetMutation.mutateAsync();
            }}
          />
        </>
      )}
    </>
  );
}

function SkillDetailPreviewView({
  skill,
  onEdit,
}: {
  skill: Skill;
  onEdit?: () => void;
}) {
  const text = useText();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [detachOpen, setDetachOpen] = useState(false);
  const [bodyMode, setBodyMode] = useState<"preview" | "raw">("preview");

  const pluginName = pluginNameOfSkill(skill);
  const channelID = channelIDOfSkill(skill);

  const toggleMutation = useMutation({
    mutationFn: (nextDisabled: boolean) =>
      unwrap<Skill>(
        client.PUT("/api/v1/skills/{id}", {
          params: { path: { id: skill.id } },
          body: { disabled: nextDisabled },
        }),
      ),
    onSuccess: (updated) => {
      toast.success(updated.disabled ? text.disabledToast : text.enabledToast);
      queryClient.setQueryData(skillKeys.detail(updated.id), updated);
      void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
      void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const headerStatus = !skill.readOnly && onEdit ? (
    <Button size="sm" variant="outline" onClick={onEdit}>
      <Pencil className="size-3.5" aria-hidden />
      {text.editAction}
    </Button>
  ) : skill.source === "plugin" && pluginName ? (
    <Button size="sm" variant="outline" asChild>
      <Link
        to="/settings/plugins/installed/$name"
        params={{ name: pluginName }}
        search={{ tab: "skills" }}
      >
        <Puzzle className="size-3.5" aria-hidden />
        {text.viewPlugin}
      </Link>
    </Button>
  ) : skill.source === "channel" && channelID ? (
    <Button size="sm" variant="outline" asChild>
      <Link to="/channels/$channelID" params={{ channelID }}>
        <ArrowUpRight className="size-3.5" aria-hidden />
        {text.viewChannel}
      </Link>
    </Button>
  ) : undefined;

  const previewText = stripMarkdownFrontmatter(skill.content);

  return (
    <SettingsPageShell>
      <PageHeader
        title={skill.name || skill.id}
        crumbs={[{ label: text.title, link: { to: "/ai/skills" } }]}
        status={headerStatus}
      />
      <SettingsPageContent>
        <SettingsEntityHeader
          icon={<BookOpen />}
          title={skill.name || skill.id}
          meta={
            <>
              <span className="inline-flex items-center gap-0.5 rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                <span>/{skill.id}</span>
                <CopyButton value={skill.id} className="size-5" />
              </span>
              <SkillSourceBadges
                skill={skill}
                text={text}
                onOpenPlugin={(name) =>
                  void navigate({
                    to: "/settings/plugins/installed/$name",
                    params: { name },
                    search: { tab: "skills" },
                  })
                }
                onOpenChannel={(id) =>
                  void navigate({
                    to: "/channels/$channelID",
                    params: { channelID: id },
                  })
                }
              />
              {skill.readOnly && <Badge tone="neutral">{text.readOnlyBadge}</Badge>}
              {skill.updatedAt && (
                <span className="inline-flex items-center gap-1">
                  <span>{text.updatedAt}</span>
                  <Timestamp value={skill.updatedAt} />
                </span>
              )}
            </>
          }
          description={skill.description || undefined}
        />

        <FormSection title={text.usageSection} description={text.usageHint}>
          <SettingsListCard>
            <SettingsListRow
              title={text.enableSkill}
              description={text.enableSkillHint}
              trailing={
                <Switch
                  aria-label={formatMessage(text.toggleSkill, { name: skill.name })}
                  checked={!skill.disabled}
                  disabled={toggleMutation.isPending}
                  onCheckedChange={(checked) => toggleMutation.mutate(!checked)}
                />
              }
            />
            {skill.source === "plugin" && (
              <SettingsListRow
                title={text.modifyContent}
                description={text.copyPluginHint}
                trailing={
                  <Button type="button" variant="outline" size="sm" onClick={() => setDetachOpen(true)}>
                    <Copy className="size-3.5" aria-hidden />
                    {text.copyToMySkills}
                  </Button>
                }
              />
            )}
          </SettingsListCard>
        </FormSection>

        <FormSection
          title={text.body}
          description={text.bodySectionHint}
          action={
            <div className="flex items-center gap-1.5">
              {skill.content && <CopyButton value={skill.content} />}
              <SegmentedBodyToggle
                ariaLabel={text.bodyViewMode}
                value={bodyMode}
                options={[
                  { value: "preview", label: text.preview },
                  { value: "raw", label: text.rawContent },
                ]}
                onChange={setBodyMode}
              />
            </div>
          }
        >
          {bodyMode === "preview" ? (
            <div
              data-skill-markdown-preview=""
              className="min-h-40 min-w-0 max-w-full overflow-x-auto text-sm [&_pre]:max-w-full [&_pre]:overflow-x-auto [&_table]:max-w-full"
            >
              {previewText.trim() ? (
                <Suspense fallback={<Spinner />}>
                  <Markdown text={previewText} className="prose-morning min-w-0 max-w-full" />
                </Suspense>
              ) : (
                <p className="text-muted-foreground">{text.noContent}</p>
              )}
            </div>
          ) : (
            <pre className="min-h-60 min-w-0 max-w-full overflow-x-auto whitespace-pre-wrap rounded-card border border-border-subtle bg-card px-4 py-4 font-mono text-[13px] leading-relaxed">
              {skill.content || text.noContent}
            </pre>
          )}
        </FormSection>
      </SettingsPageContent>

      <PluginDetachSkillDialog
        skill={
          detachOpen
            ? { name: skill.name, pluginReferenceCount: skill.pluginReferenceCount ?? 0 }
            : null
        }
        onClose={() => setDetachOpen(false)}
        onConfirm={async () => {
          const res = await unwrap<Schemas["http.SkillDetachResp"]>(
            client.POST("/api/v1/skills/{id}/detach", {
              params: { path: { id: skill.id } },
            }),
          );
          void queryClient.invalidateQueries({ queryKey: skillKeys.all() });
          void queryClient.invalidateQueries({ queryKey: skillKeys.detailPrefix() });
          void queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
          toast.success(pt("DetachDoneToast"));
          setDetachOpen(false);
          void navigate({
            to: "/ai/skills/$skillID",
            params: { skillID: res.skill.id },
            search: { edit: "1" },
          });
        }}
      />
    </SettingsPageShell>
  );
}

export function SkillNewPage() {
  const text = useText();
  const navigate = useNavigate();
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  return (
    <SettingsPageShell>
      <PageHeader
        title={text.createSkill}
        crumbs={[{ label: text.title, link: { to: "/ai/skills" } }]}
      />
      <SkillFormView
        onDirtyChange={setDirty}
        onCancel={() => void navigate({ to: "/ai/skills" })}
        onSaved={(created) => {
          leaveGuard.allowNextNavigation();
          void navigate({
            to: "/ai/skills/$skillID",
            params: { skillID: created.id },
            replace: true,
          });
        }}
      />
      <DirtyLeaveDialog
        open={leaveGuard.open}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </SettingsPageShell>
  );
}

function SkillEditSession({
  skill,
  onExitToPreview,
}: {
  skill: Skill;
  onExitToPreview: (targetID: string) => void;
}) {
  const text = useText();
  const navigate = useNavigate();
  const [dirty, setDirty] = useState(false);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const exitCleanly = (targetID: string) => {
    setConfirmCancel(false);
    setDirty(false);
    leaveGuard.allowNextNavigation();
    onExitToPreview(targetID);
  };

  return (
    <SettingsPageShell>
      <PageHeader
        title={skill.name || skill.id}
        crumbs={[{ label: text.title, link: { to: "/ai/skills" } }]}
      />
      <SkillFormView
        key={skill.id}
        skill={skill}
        onDirtyChange={setDirty}
        onCancel={() => {
          if (dirty) setConfirmCancel(true);
          else exitCleanly(skill.id);
        }}
        onSaved={(saved) => exitCleanly(saved.id)}
        onDeleted={() => {
          leaveGuard.allowNextNavigation();
          void navigate({ to: "/ai/skills", replace: true });
        }}
      />
      <DirtyLeaveDialog
        open={leaveGuard.open || confirmCancel}
        onConfirmLeave={() => {
          if (confirmCancel) exitCleanly(skill.id);
          else leaveGuard.confirmLeave();
        }}
        onStay={() => {
          if (confirmCancel) setConfirmCancel(false);
          else leaveGuard.stay();
        }}
      />
    </SettingsPageShell>
  );
}

export function SkillDetailPage() {
  const text = useText();
  const navigate = useNavigate();
  const { skillID } = useParams({ strict: false }) as { skillID: string };
  const search = useSearch({ strict: false }) as { edit?: unknown };
  const wantsEdit = search.edit === "1" || search.edit === 1 || search.edit === true;
  const routeModeKey = `${skillID}:${wantsEdit ? "1" : "0"}`;
  const [modeOverride, setModeOverride] = useState<{ key: string; mode: "preview" | "edit" } | null>(null);
  const mode: "preview" | "edit" =
    modeOverride?.key === routeModeKey ? modeOverride.mode : (wantsEdit ? "edit" : "preview");
  const setMode = (next: "preview" | "edit") => {
    setModeOverride({ key: routeModeKey, mode: next });
  };

  const detail = useQuery({
    queryKey: skillKeys.detail(skillID),
    enabled: Boolean(skillID),
    queryFn: () =>
      unwrap<Skill>(
        client.GET("/api/v1/skills/{id}", {
          params: { path: { id: skillID } },
        }),
      ),
  });

  if (detail.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={skillID || text.title}
          crumbs={[{ label: text.title, link: { to: "/ai/skills" } }]}
        />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  if (detail.error) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={skillID || text.title}
          crumbs={[{ label: text.title, link: { to: "/ai/skills" } }]}
        />
        <SettingsPageContent>
          <LoadError resource="skills" error={detail.error} onRetry={() => void detail.refetch()} />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  const skill = detail.data;
  if (!skill) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={text.notFound}
          crumbs={[{ label: text.title, link: { to: "/ai/skills" } }]}
        />
        <SettingsPageContent>
          <EmptyState
            icon={<BookOpen />}
            title={text.notFound}
            description={text.notFoundHint}
            action={
              <Button variant="outline" size="sm" onClick={() => void navigate({ to: "/ai/skills" })}>
                {text.backToSkills}
              </Button>
            }
          />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  if (skill.readOnly || mode === "preview") {
    return (
      <SkillDetailPreviewView
        skill={skill}
        onEdit={skill.readOnly ? undefined : () => setMode("edit")}
      />
    );
  }

  const exitEditMode = (targetID: string) => {
    setMode("preview");
    if (wantsEdit) {
      void navigate({
        to: "/ai/skills/$skillID",
        params: { skillID: targetID },
        search: {},
        replace: true,
      });
    }
  };

  return <SkillEditSession key={skill.id} skill={skill} onExitToPreview={exitEditMode} />;
}
