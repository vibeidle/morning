import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useParams } from "@tanstack/react-router";
import { Play, Trash2, Wrench } from "lucide-react";
import { useState, type FormEvent } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { PageHeader } from "@/components/layout/page";
import {
  SettingsEntityHeader,
  SettingsFormShell,
  SettingsPageContent,
  SettingsPageShell,
  SettingsStickyFooter,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { DirtyLeaveDialog, useDirtyLeaveGuard, useNotifyDirty } from "@/components/ui/dirty-leave-guard";
import { Badge, Code, EmptyState, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Field, FormAdvancedSection, FormRow, FormSection, Input, NativeSelect, Textarea } from "@/components/ui/form";
import { client, errorMessage, jsonObject, parseJSONObject, unwrap, type JSONObject, type Tool } from "@/lib/api";
import { toolKeys, toolsListQuery, toolTemplatesQuery } from "@/lib/tools-query";
import { prettyJSON } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { LocalizedError } from "@/locales/localized-error";
import { useLocale } from "@/locales/runtime";
import { toolsChinese, toolsEnglish } from "@/locales/tools";

const useText = () => useLocale() === "zh-Hans" ? toolsChinese : toolsEnglish;

const ID_PATTERN = /^[a-z][a-z0-9_]{0,63}$/;
const validationMessages = {
  "invalid-json": "invalidJSON",
  "not-object": "objectJSON",
  "invalid-id": "idRule",
  "template-required": "toolTypeRequired",
} as const;
type ToolFormError = { code: keyof typeof validationMessages } | { code: "server"; params: { message: string } };

function CustomToolForm({
  tool,
  onDirtyChange,
  onSaved,
  onDeleted,
  onCancel,
}: {
  tool?: Tool;
  onDirtyChange: (dirty: boolean) => void;
  onSaved: (toolID: string) => void;
  onDeleted?: () => void;
  onCancel: () => void;
}) {
  const text = useText();
  const queryClient = useQueryClient();
  const templates = useQuery(toolTemplatesQuery());
  const editing = Boolean(tool);

  const initialConfig = prettyJSON(tool?.config ?? {});
  const [id, setID] = useState(tool?.id ?? "");
  const [template, setTemplate] = useState(tool?.template ?? "");
  const [name, setName] = useState(tool?.name ?? "");
  const [description, setDescription] = useState(tool?.description ?? "");
  const [config, setConfig] = useState(initialConfig);
  const [error, setError] = useState<ToolFormError>();
  const [confirmDelete, setConfirmDelete] = useState(false);

  const dirty = editing
    ? name !== (tool?.name ?? "") ||
      description !== (tool?.description ?? "") ||
      config !== initialConfig
    : Boolean(id.trim() || template.trim() || name.trim() || description.trim() || config.trim() !== "{}");

  useNotifyDirty(dirty, onDirtyChange);

  const selected = templates.data?.find((t) => t.id === template);

  const save = useMutation({
    mutationFn: (parsed: JSONObject) => {
      if (tool) {
        return unwrap(
          client.PUT("/api/v1/tools/{id}", {
            params: { path: { id: tool.id } },
            body: { name, description, config: parsed },
          }),
        );
      }
      return unwrap(
        client.POST("/api/v1/tools", {
          body: { id, template, name: name || undefined, description, config: parsed },
        }),
      );
    },
    onSuccess: () => {
      toast.success(editing ? text.updated : text.created);
      void queryClient.invalidateQueries({ queryKey: toolKeys.all() });
      onDirtyChange(false);
      onSaved(tool?.id ?? id);
    },
    onError: (e) => setError({ code: "server", params: { message: errorMessage(e) } }),
  });

  const deleteMutation = useMutation({
    mutationFn: () =>
      unwrap(
        client.DELETE("/api/v1/tools/{id}", {
          params: { path: { id: tool!.id } },
        }),
      ),
    onSuccess: () => {
      toast.success(text.deleted);
      void queryClient.invalidateQueries({ queryKey: toolKeys.all() });
      setConfirmDelete(false);
      onDirtyChange(false);
      onDeleted?.();
    },
    onError: (e) => toast.error(errorMessage(e)),
  });

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setError(undefined);
    let parsed: JSONObject;
    try {
      parsed = jsonObject(parseJSONObject(config, text.configName));
    } catch (err) {
      if (err instanceof LocalizedError && (err.code === "invalid-json" || err.code === "not-object")) {
        return setError({ code: err.code });
      }
      return setError({ code: "server", params: { message: errorMessage(err) } });
    }
    if (!tool && !ID_PATTERN.test(id)) return setError({ code: "invalid-id" });
    if (!tool && !template) return setError({ code: "template-required" });
    save.mutate(parsed);
  };

  const busy = save.isPending || deleteMutation.isPending;
  const idFieldError = error?.code === "invalid-id" ? text[validationMessages[error.code]] : undefined;
  const templateFieldError = error?.code === "template-required" ? text[validationMessages[error.code]] : undefined;
  const configFieldError =
    error?.code === "invalid-json" || error?.code === "not-object"
      ? text[validationMessages[error.code]]
      : undefined;

  return (
    <>
      <SettingsFormShell
        onSubmit={submit}
        ariaLabel={editing ? formatMessage(text.editTitle, { id: tool!.id }) : text.createTitle}
        footer={
          <SettingsStickyFooter
            left={
              editing && tool ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="text-destructive hover:text-destructive"
                  disabled={busy}
                  onClick={() => setConfirmDelete(true)}
                >
                  <Trash2 className="size-3.5" aria-hidden />
                  {text.deleteToolAction}
                </Button>
              ) : undefined
            }
            status={<span>{dirty ? text.unsavedChanges : text.noUnsavedChanges}</span>}
            actions={
              <>
                <Button type="button" variant="outline" disabled={busy} onClick={onCancel}>
                  {text.cancel}
                </Button>
                <Button type="submit" disabled={busy}>
                  {save.isPending && <Spinner className="size-4" />}
                  {editing ? text.save : text.createButton}
                </Button>
              </>
            }
          />
        }
      >
        {editing && tool && (
          <SettingsEntityHeader
            icon={<Wrench />}
            title={name || tool.name || tool.id}
            meta={
              <>
                <span className="inline-flex items-center gap-0.5 rounded-chip bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">
                  <span>{tool.id}</span>
                  <CopyButton value={tool.id} className="size-5" />
                </span>
                <Badge tone="outline">{text.customHttp}</Badge>
                {tool.readOnly ? <Badge tone="outline">{text.readOnly}</Badge> : <Badge tone="neutral">{text.writable}</Badge>}
              </>
            }
          />
        )}

        {error?.code === "server" && (
          <div role="alert" className="rounded-card border border-destructive/30 bg-destructive/10 px-3.5 py-2.5 text-sm text-destructive">
            {error.params.message}
          </div>
        )}

        <FormSection title={text.basicInfo} description={text.basicInfoHint} divided={editing}>
          <FormRow cols={2}>
            <Field label={text.id} required={!editing} hint={editing ? text.idFixed : text.idHint} error={idFieldError} fieldKey="id">
              {(p) => (
                <Input
                  {...p}
                  value={id}
                  onChange={(e) => {
                    setID(e.target.value);
                    if (error?.code === "invalid-id") setError(undefined);
                  }}
                  disabled={editing}
                  className="font-mono"
                  autoCorrect="off"
                  autoCapitalize="none"
                  spellCheck={false}
                />
              )}
            </Field>
            <Field
              label={text.toolType}
              required={!editing}
              hint={editing ? text.toolTypeFixed : undefined}
              error={templateFieldError}
              fieldKey="template"
            >
              {(p) => (
                <NativeSelect
                  {...p}
                  value={template}
                  onChange={(e) => {
                    setTemplate(e.target.value);
                    if (error?.code === "template-required") setError(undefined);
                  }}
                  disabled={editing || templates.isPending}
                >
                  <option value="">{text.chooseToolType}</option>
                  {templates.data?.map((t) => (
                    <option key={t.id} value={t.id}>
                      {formatMessage(text.toolTypeOption, { name: t.name, id: t.id })}
                    </option>
                  ))}
                  {tool && !templates.data?.some((t) => t.id === tool.template) && (
                    <option value={tool.template}>{tool.template}</option>
                  )}
                </NativeSelect>
              )}
            </Field>
          </FormRow>
          <FormRow cols={2}>
            <Field label={text.name} hint={text.nameHint} fieldKey="name">
              {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} />}
            </Field>
            <Field label={text.description} hint={text.descriptionHint} fieldKey="description">
              {(p) => <Input {...p} value={description} onChange={(e) => setDescription(e.target.value)} />}
            </Field>
          </FormRow>
        </FormSection>

        <FormSection title={text.requestConfig} description={text.requestConfigHint}>
          {selected?.description && (
            <p className="text-xs text-muted-foreground">{selected.description}</p>
          )}
          <Field label={text.configuration} hint={text.configurationHint} error={configFieldError} fieldKey="config">
            {(p) => (
              <Textarea
                {...p}
                value={config}
                onChange={(e) => {
                  setConfig(e.target.value);
                  if (error?.code === "invalid-json" || error?.code === "not-object") setError(undefined);
                }}
                className="min-h-64 font-mono text-xs"
                spellCheck={false}
              />
            )}
          </Field>
          {selected?.configSchema && (
            <FormAdvancedSection title={text.format} summary={selected.id}>
              <Code>{prettyJSON(selected.configSchema)}</Code>
            </FormAdvancedSection>
          )}
        </FormSection>
      </SettingsFormShell>

      {editing && tool && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title={formatMessage(text.deleteTitle, { name: tool.name || tool.id })}
          description={text.deleteHint}
          confirmLabel={text.deleteAction}
          destructive
          onConfirm={async () => {
            await deleteMutation.mutateAsync();
          }}
        />
      )}
    </>
  );
}

export function ToolNewPage() {
  const text = useText();
  const navigate = useNavigate();
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  return (
    <SettingsPageShell>
      <PageHeader
        title={text.create}
        crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]}
      />
      <CustomToolForm
        onDirtyChange={setDirty}
        onCancel={() => void navigate({ to: "/ai/tools" })}
        onSaved={(toolID) => {
          leaveGuard.allowNextNavigation();
          void navigate({
            to: "/ai/tools/custom/$toolID",
            params: { toolID },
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

export function ToolEditPage() {
  const text = useText();
  const navigate = useNavigate();
  const { toolID } = useParams({ strict: false }) as { toolID: string };
  const [dirty, setDirty] = useState(false);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const listQuery = useQuery(toolsListQuery());
  const tool = listQuery.data?.find((item) => !item.builtin && item.id === toolID);

  if (listQuery.isPending) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={toolID || text.title}
          crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]}
        />
        <SettingsPageContent>
          <Skeleton className="h-16" />
          <Skeleton className="h-64" />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  if (listQuery.error) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={toolID || text.title}
          crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]}
        />
        <SettingsPageContent>
          <LoadError resource="tools" error={listQuery.error} onRetry={() => void listQuery.refetch()} />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  if (!tool) {
    return (
      <SettingsPageShell>
        <PageHeader
          title={text.notFound}
          crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]}
        />
        <SettingsPageContent>
          <EmptyState
            icon={<Wrench />}
            title={text.notFound}
            description={text.notFoundHint}
            action={
              <Button variant="outline" size="sm" onClick={() => void navigate({ to: "/ai/tools" })}>
                {text.backToTools}
              </Button>
            }
          />
        </SettingsPageContent>
      </SettingsPageShell>
    );
  }

  return (
    <SettingsPageShell>
      <PageHeader
        title={tool.id}
        crumbs={[{ label: text.title, link: { to: "/ai/tools" } }]}
        secondary={[
          {
            label: text.debugRun,
            icon: Play,
            link: { to: "/ai/tools/custom/$toolID", params: { toolID: tool.id } },
          },
        ]}
      />
      <CustomToolForm
        key={tool.id}
        tool={tool}
        onDirtyChange={setDirty}
        onCancel={() =>
          void navigate({
            to: "/ai/tools/custom/$toolID",
            params: { toolID: tool.id },
          })
        }
        onSaved={(savedID) => {
          leaveGuard.allowNextNavigation();
          void navigate({
            to: "/ai/tools/custom/$toolID",
            params: { toolID: savedID },
            replace: true,
          });
        }}
        onDeleted={() => {
          leaveGuard.allowNextNavigation();
          void navigate({ to: "/ai/tools", replace: true });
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
