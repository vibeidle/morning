import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { HardDrive, Plus } from "lucide-react";
import { useState, type FormEvent } from "react";
import { toast } from "sonner";
import { Table, TableSkeleton, Td, Th } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowMenu } from "@/components/object-list";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Badge, EmptyState, LoadError } from "@/components/ui/display";
import { Field, Input, NativeSelect, Switch } from "@/components/ui/form";
import { DropdownMenuItem, DropdownMenuSeparator, Tip } from "@/components/ui/menu";
import { adminKeys, adminStoragesQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type JSONObject, type Schemas } from "@/lib/api";
import { formatBytes, formatDateTime } from "@/lib/utils";
import { adminStorageChinese, adminStorageEnglish } from "@/locales/admin-storage";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function useStorageText() {
  return useLocale() === "zh-Hans" ? adminStorageChinese : adminStorageEnglish;
}

type Storage = Schemas["http.StorageResp"];
type StorageSettings = Schemas["http.StorageSettingsResp"];
type StorageTest = Schemas["http.StorageTestResp"];
type StorageType = Storage["type"];
type FieldKind = "text" | "secret" | "number" | "bool";
type ConfigField = { key: string; label: keyof typeof adminStorageEnglish; kind: FieldKind; required?: boolean; hint?: keyof typeof adminStorageEnglish };
type StorageFormError =
  | { code: "invalid-id" }
  | { code: "missing-field"; params: { field: ConfigField["label"] } }
  | { code: "server"; params: { message: string } };

const typeFields: Record<StorageType, ConfigField[]> = {
  local: [{ key: "base_path", label: "basePath", kind: "text", required: true }],
  s3: [
    { key: "bucket_name", label: "bucket", kind: "text", required: true, hint: "bucketHint" },
    { key: "region", label: "region", kind: "text", required: true, hint: "regionHint" },
    { key: "endpoint", label: "endpoint", kind: "text", hint: "endpointHint" },
    { key: "access_key", label: "accessKey", kind: "text", hint: "accessHint" },
    { key: "secret_key", label: "secretKey", kind: "secret", hint: "secretHint" },
    { key: "session", label: "session", kind: "secret", hint: "sessionHint" },
    { key: "use_path_style", label: "pathStyle", kind: "bool" },
    { key: "expiration_seconds", label: "expiration", kind: "number", hint: "expirationHint" },
  ],
  oss: [
    { key: "endpoint", label: "endpoint", kind: "text", required: true, hint: "ossEndpointHint" },
    { key: "bucket_name", label: "bucket", kind: "text", required: true, hint: "bucketHint" },
    { key: "access_key", label: "accessKey", kind: "text", required: true, hint: "accessHint" },
    { key: "secret_key", label: "secretKey", kind: "secret", required: true, hint: "secretHint" },
    { key: "domain", label: "domain", kind: "text" },
    { key: "expiration_seconds", label: "expiration", kind: "number", hint: "expirationHint" },
  ],
  cos: [
    { key: "bucket_name", label: "bucket", kind: "text", required: true, hint: "bucketHint" },
    { key: "app_id", label: "appID", kind: "text", required: true, hint: "appHint" },
    { key: "region", label: "region", kind: "text", required: true, hint: "regionHint" },
    { key: "secret_id", label: "secretID", kind: "text", required: true, hint: "accessHint" },
    { key: "secret_key", label: "cosSecret", kind: "secret", required: true, hint: "secretHint" },
    { key: "domain", label: "domain", kind: "text" },
    { key: "use_https", label: "https", kind: "bool" },
    { key: "use_accelerate", label: "accelerate", kind: "bool" },
    { key: "expiration_seconds", label: "expiration", kind: "number", hint: "expirationHint" },
  ],
  qiniu: [
    { key: "bucket_name", label: "bucket", kind: "text", required: true, hint: "bucketHint" },
    { key: "domain", label: "downloadDomain", kind: "text", required: true },
    { key: "access_key", label: "accessKey", kind: "text", required: true, hint: "accessHint" },
    { key: "secret_key", label: "secretKey", kind: "secret", required: true, hint: "secretHint" },
    { key: "region", label: "region", kind: "text", hint: "regionHint" },
    { key: "expiration_seconds", label: "expiration", kind: "number", hint: "expirationHint" },
  ],
};

const typeLabels: Record<StorageType, keyof typeof adminStorageEnglish> = { local: "local", s3: "s3", oss: "oss", cos: "cos", qiniu: "qiniu" };
type FormValues = Record<string, string | boolean>;

function initialValues(kind: StorageType, config?: Record<string, unknown>): FormValues {
  const out: FormValues = {};
  for (const f of typeFields[kind]) {
    const v = config?.[f.key];
    out[f.key] = f.kind === "bool" ? v === true : v === undefined || v === null || (f.kind === "number" && v === 0) ? "" : String(v);
  }
  return out;
}

function configBody(kind: StorageType, values: FormValues): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const f of typeFields[kind]) {
    const v = values[f.key];
    if (f.kind === "bool") out[f.key] = v === true;
    else if (f.kind === "number") out[f.key] = v === "" ? 0 : Number(v);
    else out[f.key] = typeof v === "string" ? v.trim() : "";
  }
  return out;
}

function StorageDialog({ storage, open, onOpenChange }: { storage?: Storage; open: boolean; onOpenChange: (v: boolean) => void }) {
  const copy = useStorageText();
  const queryClient = useQueryClient();
  const editing = !!storage;
  const [id, setID] = useState(storage?.id ?? "");
  const [name, setName] = useState(storage?.name ?? "");
  const [kind, setKind] = useState<StorageType>(storage?.type ?? "s3");
  const [publicDomain, setPublicDomain] = useState(storage?.publicDomain ?? "");
  const [values, setValues] = useState<FormValues>(() => initialValues(storage?.type ?? "s3", storage?.config as Record<string, unknown> | undefined));
  const [error, setError] = useState<StorageFormError>();
  const save = useMutation({
    mutationFn: () => {
      const config = configBody(kind, values) as JSONObject;
      return editing
        ? unwrap<Storage>(client.PUT("/api/v1/storages/{storageID}", { params: { path: { storageID: storage.id } }, body: { type: kind, name: name.trim(), publicDomain: publicDomain.trim(), config } }))
        : unwrap<Storage>(client.POST("/api/v1/storages", { body: { id: id.trim(), type: kind, name: name.trim(), publicDomain: publicDomain.trim(), config } }));
    },
    onSuccess: () => {
      toast.success(editing ? copy.saved : copy.created);
      void queryClient.invalidateQueries({ queryKey: adminKeys.storages() });
      onOpenChange(false);
    },
    onError: (e) => setError({ code: "server", params: { message: errorMessage(e) } }),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setError(undefined);
    if (!editing && !/^[a-z][a-z0-9_-]{0,63}$/.test(id.trim())) return setError({ code: "invalid-id" });
    const missing = typeFields[kind].find((f) => f.required && f.kind !== "bool" && !String(values[f.key] ?? "").trim());
    if (missing) return setError({ code: "missing-field", params: { field: missing.label } });
    save.mutate();
  };
  const changeKind = (next: StorageType) => {
    setKind(next);
    setValues(initialValues(next, next === storage?.type ? (storage?.config as Record<string, unknown>) : undefined));
  };
  const message = error?.code === "invalid-id" ? copy.idInvalid
    : error?.code === "missing-field" ? formatMessage(copy.missing, { field: copy[error.params.field] })
    : error?.params.message;
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent wide>
        <DialogHeader
          title={editing ? formatMessage(copy.editTitle, { id: storage.id }) : copy.createTitle}
          description={editing ? copy.editHint : copy.createHint}
        />
        <form onSubmit={submit} className="grid gap-4" noValidate>
          {message && (
            <div role="alert" className="rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-destructive">
              {message}
            </div>
          )}
          <div className="grid items-start gap-4 sm:grid-cols-2">
            <Field label={copy.id} required hint={copy.idHint}>
              {(p) => <Input {...p} value={id} disabled={editing} autoComplete="off" spellCheck={false} className="font-mono" onChange={(e) => { setID(e.target.value); setError(undefined); }} autoFocus={!editing} />}
            </Field>
            <Field label={copy.name} hint={copy.nameHint}>
              {(p) => <Input {...p} value={name} onChange={(e) => setName(e.target.value)} />}
            </Field>
            <Field label={copy.type} required hint={editing && storage.files > 0 ? copy.typeLocked : undefined}>
              {(p) => (
                <NativeSelect {...p} value={kind} disabled={editing && storage.files > 0} onChange={(e) => changeKind(e.target.value as StorageType)}>
                  {(Object.keys(typeLabels) as StorageType[]).map((t) => (
                    <option key={t} value={t}>
                      {copy[typeLabels[t]]}
                    </option>
                  ))}
                </NativeSelect>
              )}
            </Field>
            <Field label={copy.publicDomain} hint={copy.publicHint}>
              {(p) => <Input {...p} value={publicDomain} placeholder="https://cdn.example.com" onChange={(e) => setPublicDomain(e.target.value)} />}
            </Field>
          </div>
          <div className="grid items-start gap-4 sm:grid-cols-2">
            {typeFields[kind].map((f) =>
              f.kind === "bool" ? (
                <label key={f.key} className="flex items-center gap-2 text-sm">
                  <Switch checked={values[f.key] === true} onCheckedChange={(v) => setValues((s) => ({ ...s, [f.key]: v }))} />
                  {copy[f.label]}
                </label>
              ) : (
                <Field key={f.key} label={copy[f.label]} required={f.required} hint={f.hint ? copy[f.hint] : undefined}>
                  {(p) => (
                    <Input
                      {...p}
                      type={f.kind === "secret" ? "password" : f.kind === "number" ? "number" : "text"}
                      min={f.kind === "number" ? 0 : undefined}
                      autoComplete="off"
                      spellCheck={false}
                      value={String(values[f.key] ?? "")}
                      onChange={(e) => setValues((s) => ({ ...s, [f.key]: e.target.value }))}
                    />
                  )}
                </Field>
              ),
            )}
          </div>
          {kind !== "local" && <p className="text-xs text-muted-foreground">{copy.credentialsHint}</p>}
          <DialogFooter>
            <Button variant="outline" onClick={() => onOpenChange(false)}>
              {copy.cancel}
            </Button>
            <Button type="submit" loading={save.isPending}>
              {editing ? copy.save : copy.create}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function TestBadge({ test }: { test?: StorageTest }) {
  const copy = useStorageText();
  if (!test) return <Badge tone="neutral">{copy.untitled}</Badge>;
  const at = formatDateTime(test.testedAt);
  return test.ok ? (
    <Tip content={formatMessage(copy.testedAt, { at })}>
      <Badge tone="success">{copy.passed}</Badge>
    </Tip>
  ) : (
    <Tip content={`${test.error ?? copy.failed} (${at})`}>
      <Badge tone="danger">{copy.failed}</Badge>
    </Tip>
  );
}

function deleteBlocker(s: Storage): keyof typeof adminStorageEnglish | undefined {
  if (s.source === "env") return "envBlock";
  if (s.active) return "defaultBlock";
  if (s.files > 0) return "filesBlock";
  return undefined;
}

function StorageRow({ storage, onEdit }: { storage: Storage; onEdit: () => void }) {
  const copy = useStorageText();
  const queryClient = useQueryClient();
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: adminKeys.storages() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.storageSettings() });
  };
  const test = useMutation({
    mutationFn: () => unwrap<StorageTest>(client.POST("/api/v1/storages/{storageID}/test", { params: { path: { storageID: storage.id } } })),
    onSuccess: (r) => (r.ok ? toast.success(copy.testPassed) : toast.error(formatMessage(copy.testFailed, { reason: r.error ?? "" }))),
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: refresh,
  });
  const activate = useMutation({
    mutationFn: () => unwrap<StorageSettings>(client.PUT("/api/v1/storage-settings", { body: { activeStorageID: storage.id } })),
    onSuccess: () => toast.success(copy.activated),
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: refresh,
  });
  const remove = useMutation({
    mutationFn: () => unwrap(client.DELETE("/api/v1/storages/{storageID}", { params: { path: { storageID: storage.id } } })),
    onSuccess: () => toast.success(copy.deleted),
    onError: (e) => toast.error(errorMessage(e)),
    onSettled: refresh,
  });
  const blocker = deleteBlocker(storage);
  return (
    <MenuRow menu={!test.isPending && !activate.isPending}>
      <Td>
        <div className="font-medium">{storage.name || storage.id}</div>
        <div className="font-mono text-xs text-muted-foreground">{storage.id}</div>
      </Td>
      <Td className="whitespace-nowrap">{copy[typeLabels[storage.type]] ?? storage.type}</Td>
      <Td className="whitespace-nowrap">
        <div className="flex flex-wrap gap-1">
          {storage.source === "env" ? (
            <Tip content={copy.envHint}>
              <Badge tone="primary">{copy.environment}</Badge>
            </Tip>
          ) : (
            <Badge tone="neutral">{copy.manual}</Badge>
          )}
          <Badge tone={storage.active ? "success" : "neutral"}>{storage.active ? copy.default : copy.notDefault}</Badge>
        </div>
      </Td>
      <Td className="whitespace-nowrap">
        <TestBadge test={storage.test} />
      </Td>
      <Td className="break-words tabular-nums whitespace-nowrap">
        {formatMessage(copy.fileCount, { count: storage.files, size: formatBytes(storage.bytes) })}
      </Td>
      <Td className="text-right whitespace-nowrap">
        <RowMenu name={storage.name || storage.id} loading={test.isPending || activate.isPending}>
          <DropdownMenuItem onSelect={() => test.mutate()}>{copy.testWrite}</DropdownMenuItem>
          <DropdownMenuItem disabled={storage.active} onSelect={() => activate.mutate()}>
            {copy.setDefault}
          </DropdownMenuItem>
          <DropdownMenuItem disabled={storage.source === "env"} onSelect={onEdit}>
            {storage.source === "env" ? copy.editEnv : copy.edit}
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          {blocker ? (
            <DropdownMenuItem disabled destructive>
              {formatMessage(copy.deleteBlock, { reason: copy[blocker] })}
            </DropdownMenuItem>
          ) : (
            <ConfirmRowAction
              title={formatMessage(copy.deleteTitle, { id: storage.id })}
              description={copy.deleteHint}
              confirmLabel={copy.delete}
              onConfirm={() => remove.mutateAsync()}
            >{copy.deleteMore}</ConfirmRowAction>
          )}
        </RowMenu>
      </Td>
    </MenuRow>
  );
}

export function StoragePanel() {
  const copy = useStorageText();
  const [activeDialog, setActiveDialog] = useState<{ storage?: Storage } | null>(null);
  const storages = useQuery(adminStoragesQuery());
  const items = storages.data?.items ?? [];

  return (
    <div className="grid gap-3">
      {storages.isSuccess && items.length > 0 && (
        <div className="flex justify-end">
          <Button size="sm" onClick={() => setActiveDialog({})}>
            <Plus /> {copy.add}
          </Button>
        </div>
      )}
      {storages.error ? (
        <LoadError resource="storage" error={storages.error} onRetry={() => storages.refetch()} />
      ) : (
        <Table>
          <thead>
            <tr>
              <Th>{copy.name}</Th>
              <Th>{copy.type}</Th>
              <Th>{copy.sourceStatus}</Th>
              <Th>{copy.test}</Th>
              <Th>{copy.files}</Th>
              <Th className="w-12">
                <span className="sr-only">{copy.actions}</span>
              </Th>
            </tr>
          </thead>
          <tbody>
            {storages.isPending ? (
              <TableSkeleton cols={6} rows={2} />
            ) : items.length === 0 ? (
              <tr>
                <Td colSpan={6}>
                  <EmptyState icon={<HardDrive />} title={copy.empty} description={copy.emptyHint} action={<Button size="sm" onClick={() => setActiveDialog({})}>{copy.add}</Button>} />
                </Td>
              </tr>
            ) : (
              items.map((s) => <StorageRow key={s.id} storage={s} onEdit={() => setActiveDialog({ storage: s })} />)
            )}
          </tbody>
        </Table>
      )}
      {activeDialog && <StorageDialog key={activeDialog.storage?.id ?? "new"} storage={activeDialog.storage} open onOpenChange={(v) => !v && setActiveDialog(null)} />}
    </div>
  );
}
