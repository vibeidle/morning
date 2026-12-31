import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { HardDrive, Trash2 } from "lucide-react";
import { useMemo, useState, type FormEvent } from "react";
import { toast } from "sonner";
import {
  buildStorageConfigBody,
  initialStorageValues,
  storageDeleteBlocker,
  StorageTestBadge,
  storageTypeFields,
  storageTypeLabels,
  useStorageText,
  type ConfigField,
  type Storage,
  type StorageFormValues,
  type StorageType,
} from "@/components/settings/security-panel";
import {
  SettingsDedicatedFormPage,
  SettingsEntityHeader,
  SettingsListCard,
  SettingsSwitchRow,
} from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Badge, LoadError, Skeleton, Spinner } from "@/components/ui/display";
import { Field, FormRow, FormSection, Input, NativeSelect, Switch } from "@/components/ui/form";
import { adminKeys, adminStoragesQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type JSONObject } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function StorageForm({ storage }: { storage?: Storage }) {
  const copy = useStorageText();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const editing = Boolean(storage);
  const fromEnv = storage?.source === "env";

  const initialKind: StorageType = storage?.type ?? "s3";
  const initialConfig = useMemo(
    () => initialStorageValues(initialKind, storage?.config as Record<string, unknown> | undefined),
    [initialKind, storage?.config],
  );

  const [id, setID] = useState(storage?.id ?? "");
  const [name, setName] = useState(storage?.name ?? "");
  const [kind, setKind] = useState<StorageType>(initialKind);
  const [publicDomain, setPublicDomain] = useState(storage?.publicDomain ?? "");
  const [values, setValues] = useState<StorageFormValues>(initialConfig);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [serverError, setServerError] = useState<string | undefined>();
  const [deleteOpen, setDeleteOpen] = useState(false);

  const dirty = useMemo(() => {
    if (fromEnv) return false;
    if (!editing) {
      return (
        id.trim() !== "" ||
        name.trim() !== "" ||
        kind !== initialKind ||
        publicDomain.trim() !== "" ||
        Object.values(values).some((v) => (typeof v === "boolean" ? v : v.trim() !== ""))
      );
    }
    if (name !== (storage?.name ?? "")) return true;
    if (kind !== initialKind) return true;
    if (publicDomain !== (storage?.publicDomain ?? "")) return true;
    return JSON.stringify(values) !== JSON.stringify(initialConfig);
  }, [editing, fromEnv, id, initialConfig, initialKind, kind, name, publicDomain, storage?.name, storage?.publicDomain, values]);

  const leaveGuard = useDirtyLeaveGuard(dirty);

  const refreshCaches = () => {
    void queryClient.invalidateQueries({ queryKey: adminKeys.storages() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.storageSettings() });
  };

  const save = useMutation({
    mutationFn: () => {
      const config = buildStorageConfigBody(kind, values) as JSONObject;
      return editing
        ? unwrap<Storage>(
            client.PUT("/api/v1/storages/{storageID}", {
              params: { path: { storageID: storage!.id } },
              body: { type: kind, name: name.trim(), publicDomain: publicDomain.trim(), config },
            }),
          )
        : unwrap<Storage>(
            client.POST("/api/v1/storages", {
              body: { id: id.trim(), type: kind, name: name.trim(), publicDomain: publicDomain.trim(), config },
            }),
          );
    },
    onSuccess: () => {
      toast.success(editing ? copy.saved : copy.created);
      refreshCaches();
      leaveGuard.allowNextNavigation();
      void navigate({ to: "/admin/storage", replace: true });
    },
    onError: (e) => setServerError(errorMessage(e)),
  });

  const remove = async () => {
    if (!storage) return;
    await unwrap(client.DELETE("/api/v1/storages/{storageID}", { params: { path: { storageID: storage.id } } }));
    toast.success(copy.deleted);
    refreshCaches();
    leaveGuard.allowNextNavigation();
    void navigate({ to: "/admin/storage", replace: true });
  };

  const changeKind = (next: StorageType) => {
    setKind(next);
    setFieldErrors({});
    setServerError(undefined);
    setValues(initialStorageValues(next, next === storage?.type ? (storage?.config as Record<string, unknown>) : undefined));
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (fromEnv || save.isPending) return;
    setServerError(undefined);

    const nextErrors: Record<string, string> = {};
    if (!editing && !/^[a-z][a-z0-9_-]{0,63}$/.test(id.trim())) {
      nextErrors.id = copy.idInvalid;
    }
    for (const f of storageTypeFields[kind]) {
      if (f.required && f.kind !== "bool" && !String(values[f.key] ?? "").trim()) {
        nextErrors[f.key] = formatMessage(copy.missing, { field: copy[f.label] });
      }
    }

    setFieldErrors(nextErrors);
    const firstKey = Object.keys(nextErrors)[0];
    if (firstKey) {
      const target = event.currentTarget.querySelector<HTMLElement>(
        `[data-field="${CSS.escape(firstKey)}"] input, [data-field="${CSS.escape(firstKey)}"] select`,
      );
      target?.focus();
      return;
    }

    save.mutate();
  };

  const fields = storageTypeFields[kind];
  const locationInputs = fields.filter((f) => f.group === "location" && f.kind !== "bool");
  const locationSwitches = fields.filter((f) => f.group === "location" && f.kind === "bool");
  const credentialFields = fields.filter((f) => f.group === "credentials");
  const downloadFields = fields.filter((f) => f.group === "download");
  const blocker = storage ? storageDeleteBlocker(storage) : undefined;

  const renderConfigField = (f: ConfigField) => (
    <Field
      key={f.key}
      fieldKey={f.key}
      label={copy[f.label]}
      required={f.required}
      hint={f.hint ? copy[f.hint] : undefined}
      error={fieldErrors[f.key]}
    >
      {(p) => (
        <Input
          {...p}
          type={f.kind === "secret" ? "password" : f.kind === "number" ? "number" : "text"}
          min={f.kind === "number" ? 0 : undefined}
          autoComplete="off"
          spellCheck={false}
          disabled={fromEnv || save.isPending}
          placeholder={f.placeholder}
          className={f.kind === "secret" || f.key === "endpoint" || f.key === "base_path" ? "font-mono" : undefined}
          value={String(values[f.key] ?? "")}
          onChange={(e) => {
            setValues((s) => ({ ...s, [f.key]: e.target.value }));
            if (fieldErrors[f.key]) {
              setFieldErrors((prev) => {
                const next = { ...prev };
                delete next[f.key];
                return next;
              });
            }
          }}
        />
      )}
    </Field>
  );

  const pageTitle = editing ? storage!.name || storage!.id : copy.createTitle;

  return (
    <>
      <SettingsDedicatedFormPage
        title={pageTitle}
        crumbs={[{ label: copy.title, link: { to: "/admin/storage" } }]}
        onSubmit={handleSubmit}
        leaveGuard={leaveGuard}
        footerLeft={
          <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
            {editing && storage && (
              <>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={Boolean(blocker) || save.isPending}
                  title={
                    blocker
                      ? formatMessage(copy.deleteBlock, {
                          reason: formatMessage(copy[blocker], { count: storage.files }),
                        })
                      : undefined
                  }
                  onClick={() => setDeleteOpen(true)}
                  className="-ml-2 text-destructive hover:bg-destructive-soft hover:text-destructive disabled:text-muted-foreground"
                >
                  <Trash2 aria-hidden className="size-3.5" />
                  {copy.deleteMore}
                </Button>
                <span aria-hidden className="text-border">·</span>
              </>
            )}
            <span>{dirty ? copy.unsavedChanges : copy.noUnsavedChanges}</span>
          </div>
        }
        footerRight={
          <>
            <Button
              type="button"
              variant="outline"
              disabled={save.isPending}
              onClick={() => void navigate({ to: "/admin/storage" })}
            >
              {copy.cancel}
            </Button>
            {!fromEnv && (
              <Button type="submit" disabled={save.isPending}>
                {save.isPending && <Spinner className="size-3.5" />}
                {editing ? copy.save : copy.create}
              </Button>
            )}
          </>
        }
      >
        {editing && storage && (
          <SettingsEntityHeader
            icon={<HardDrive className="size-5" />}
            title={storage.name || storage.id}
            meta={
              <>
                <span className="font-mono">{storage.id}</span>
                <span>{copy[storageTypeLabels[storage.type]] ?? storage.type}</span>
                <Badge tone={storage.active ? "success" : "neutral"}>
                  {storage.active ? copy.default : copy.notDefault}
                </Badge>
                <StorageTestBadge test={storage.test} />
              </>
            }
          />
        )}

        {fromEnv && (
          <div role="status" className="rounded-card border border-border-subtle bg-muted/40 px-3.5 py-2.5 text-xs text-muted-foreground">
            {copy.envReadOnlyNotice}
          </div>
        )}

        {serverError && (
          <div role="alert" className="rounded-card border border-destructive/30 bg-destructive-soft px-3.5 py-2.5 text-xs text-destructive">
            {serverError}
          </div>
        )}

        <FormSection
          title={copy.sectionBasic}
          description={editing ? copy.editHint : copy.createHint}
        >
          <FormRow cols={2}>
            <Field label={copy.id} fieldKey="id" required hint={copy.idHint} error={fieldErrors.id}>
              {(p) => (
                <Input
                  {...p}
                  value={id}
                  disabled={editing || save.isPending}
                  placeholder={copy.idPlaceholder}
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono"
                  onChange={(e) => {
                    setID(e.target.value);
                    if (fieldErrors.id) {
                      setFieldErrors((prev) => {
                        const next = { ...prev };
                        delete next.id;
                        return next;
                      });
                    }
                  }}
                />
              )}
            </Field>
            <Field label={copy.name} fieldKey="name" hint={copy.nameHint}>
              {(p) => (
                <Input
                  {...p}
                  value={name}
                  disabled={fromEnv || save.isPending}
                  placeholder={copy.namePlaceholder}
                  onChange={(e) => setName(e.target.value)}
                />
              )}
            </Field>
          </FormRow>

          <Field
            label={copy.type}
            fieldKey="type"
            required
            hint={editing && storage && storage.files > 0 ? copy.typeLocked : copy.typeHint}
          >
            {(p) => (
              <NativeSelect
                {...p}
                value={kind}
                disabled={fromEnv || save.isPending || (editing && Boolean(storage && storage.files > 0))}
                onChange={(e) => changeKind(e.target.value as StorageType)}
              >
                {(Object.keys(storageTypeLabels) as StorageType[]).map((t) => (
                  <option key={t} value={t}>
                    {copy[storageTypeLabels[t]]}
                  </option>
                ))}
              </NativeSelect>
            )}
          </Field>
        </FormSection>

        <FormSection title={copy.sectionLocation} description={copy.sectionLocationDesc}>
          {locationInputs.map(renderConfigField)}
          {locationSwitches.length > 0 && (
            <SettingsListCard>
              {locationSwitches.map((f) => (
                <SettingsSwitchRow
                  key={f.key}
                  title={copy[f.label]}
                  description={f.hint ? copy[f.hint] : undefined}
                  control={
                    <Switch
                      aria-label={copy[f.label]}
                      checked={values[f.key] === true}
                      disabled={fromEnv || save.isPending}
                      onCheckedChange={(v) => setValues((s) => ({ ...s, [f.key]: v }))}
                    />
                  }
                />
              ))}
            </SettingsListCard>
          )}
        </FormSection>

        {credentialFields.length > 0 && (
          <FormSection title={copy.sectionCredentials} description={copy.sectionCredentialsDesc}>
            {credentialFields.map(renderConfigField)}
          </FormSection>
        )}

        <FormSection title={copy.sectionDownload} description={copy.sectionDownloadDesc}>
          <Field label={copy.publicDomain} fieldKey="publicDomain" hint={copy.publicHint}>
            {(p) => (
              <Input
                {...p}
                value={publicDomain}
                disabled={fromEnv || save.isPending}
                placeholder="https://cdn.example.com"
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                onChange={(e) => setPublicDomain(e.target.value)}
              />
            )}
          </Field>
          {downloadFields.map(renderConfigField)}
        </FormSection>
      </SettingsDedicatedFormPage>

      {editing && storage && (
        <ConfirmDialog
          open={deleteOpen}
          onOpenChange={setDeleteOpen}
          title={formatMessage(copy.deleteTitle, { id: storage.id })}
          description={copy.deleteHint}
          confirmLabel={copy.delete}
          onConfirm={remove}
        />
      )}
    </>
  );
}

export function AdminStorageNewPage() {
  useLocale();
  return <StorageForm />;
}

export function AdminStorageEditPage() {
  useLocale();
  const copy = useStorageText();
  const { storageID } = useParams({ strict: false }) as { storageID: string };
  const storages = useQuery(adminStoragesQuery());
  const storage = (storages.data?.items ?? []).find((item) => item.id === storageID);

  if (storages.error) {
    return (
      <SettingsDedicatedFormPage
        title={storageID}
        crumbs={[{ label: copy.title, link: { to: "/admin/storage" } }]}
      >
        <LoadError resource="storage" error={storages.error} onRetry={() => void storages.refetch()} />
      </SettingsDedicatedFormPage>
    );
  }

  if (storages.isPending) {
    return (
      <SettingsDedicatedFormPage
        title={storageID}
        crumbs={[{ label: copy.title, link: { to: "/admin/storage" } }]}
      >
        <div className="grid gap-4">
          <Skeleton className="h-12 w-64" />
          <Skeleton className="h-48 w-full" />
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  if (!storage) {
    return (
      <SettingsDedicatedFormPage
        title={copy.notFound}
        crumbs={[{ label: copy.title, link: { to: "/admin/storage" } }]}
      >
        <div className="grid gap-3 rounded-card border border-border-subtle bg-card p-6 text-sm">
          <p className="text-muted-foreground">{copy.notFound}</p>
          <div>
            <Button variant="outline" size="sm" asChild>
              <Link to="/admin/storage">{copy.backToList}</Link>
            </Button>
          </div>
        </div>
      </SettingsDedicatedFormPage>
    );
  }

  return <StorageForm key={storage.id} storage={storage} />;
}
