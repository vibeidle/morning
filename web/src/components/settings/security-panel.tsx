import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { HardDrive, Plus } from "lucide-react";
import type { MouseEvent } from "react";
import { toast } from "sonner";
import { Table, TableSkeleton, Td, Th } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowMenu } from "@/components/object-list";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError } from "@/components/ui/display";
import { DropdownMenuItem, DropdownMenuSeparator, Tip } from "@/components/ui/menu";
import { adminKeys, adminStoragesQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { formatBytes, formatDateTime } from "@/lib/utils";
import { adminStorageChinese, adminStorageEnglish } from "@/locales/admin-storage";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export function useStorageText() {
  return useLocale() === "zh-Hans" ? adminStorageChinese : adminStorageEnglish;
}

export type Storage = Schemas["http.StorageResp"];
type StorageSettings = Schemas["http.StorageSettingsResp"];
type StorageTest = Schemas["http.StorageTestResp"];
export type StorageType = Storage["type"];
export type FieldKind = "text" | "secret" | "number" | "bool";
export type FieldGroup = "location" | "credentials" | "download";
export type ConfigField = {
  key: string;
  label: keyof typeof adminStorageEnglish;
  kind: FieldKind;
  group: FieldGroup;
  required?: boolean;
  hint?: keyof typeof adminStorageEnglish;
  placeholder?: string;
};

export const storageTypeFields: Record<StorageType, ConfigField[]> = {
  local: [
    {
      key: "base_path",
      label: "basePath",
      kind: "text",
      group: "location",
      required: true,
      hint: "basePathHint",
      placeholder: "/Volumes/archive/morning",
    },
  ],
  s3: [
    { key: "endpoint", label: "endpoint", kind: "text", group: "location", hint: "endpointHint", placeholder: "https://s3.example.com" },
    { key: "bucket_name", label: "bucket", kind: "text", group: "location", required: true, hint: "bucketHint" },
    { key: "region", label: "region", kind: "text", group: "location", required: true, hint: "regionHint", placeholder: "us-east-1" },
    { key: "use_path_style", label: "pathStyle", kind: "bool", group: "location", hint: "pathStyleDesc" },
    { key: "access_key", label: "accessKey", kind: "text", group: "credentials", hint: "accessHint" },
    { key: "secret_key", label: "secretKey", kind: "secret", group: "credentials", hint: "secretHint" },
    { key: "session", label: "session", kind: "secret", group: "credentials", hint: "sessionHint" },
    { key: "expiration_seconds", label: "expiration", kind: "number", group: "download", hint: "expirationHint", placeholder: "604800" },
  ],
  oss: [
    { key: "endpoint", label: "endpoint", kind: "text", group: "location", required: true, hint: "ossEndpointHint" },
    { key: "bucket_name", label: "bucket", kind: "text", group: "location", required: true, hint: "bucketHint" },
    { key: "domain", label: "domain", kind: "text", group: "location" },
    { key: "access_key", label: "accessKey", kind: "text", group: "credentials", required: true, hint: "accessHint" },
    { key: "secret_key", label: "secretKey", kind: "secret", group: "credentials", required: true, hint: "secretHint" },
    { key: "expiration_seconds", label: "expiration", kind: "number", group: "download", hint: "expirationHint", placeholder: "604800" },
  ],
  cos: [
    { key: "bucket_name", label: "bucket", kind: "text", group: "location", required: true, hint: "bucketHint" },
    { key: "app_id", label: "appID", kind: "text", group: "location", required: true, hint: "appHint" },
    { key: "region", label: "region", kind: "text", group: "location", required: true, hint: "regionHint" },
    { key: "domain", label: "domain", kind: "text", group: "location" },
    { key: "use_https", label: "https", kind: "bool", group: "location", hint: "httpsDesc" },
    { key: "use_accelerate", label: "accelerate", kind: "bool", group: "location", hint: "accelerateDesc" },
    { key: "secret_id", label: "secretID", kind: "text", group: "credentials", required: true, hint: "accessHint" },
    { key: "secret_key", label: "cosSecret", kind: "secret", group: "credentials", required: true, hint: "secretHint" },
    { key: "expiration_seconds", label: "expiration", kind: "number", group: "download", hint: "expirationHint", placeholder: "604800" },
  ],
  qiniu: [
    { key: "bucket_name", label: "bucket", kind: "text", group: "location", required: true, hint: "bucketHint" },
    { key: "domain", label: "downloadDomain", kind: "text", group: "location", required: true },
    { key: "region", label: "region", kind: "text", group: "location", hint: "regionHint" },
    { key: "access_key", label: "accessKey", kind: "text", group: "credentials", required: true, hint: "accessHint" },
    { key: "secret_key", label: "secretKey", kind: "secret", group: "credentials", required: true, hint: "secretHint" },
    { key: "expiration_seconds", label: "expiration", kind: "number", group: "download", hint: "expirationHint", placeholder: "604800" },
  ],
};

export const storageTypeLabels: Record<StorageType, keyof typeof adminStorageEnglish> = {
  local: "local",
  s3: "s3",
  oss: "oss",
  cos: "cos",
  qiniu: "qiniu",
};

export type StorageFormValues = Record<string, string | boolean>;

export function initialStorageValues(kind: StorageType, config?: Record<string, unknown>): StorageFormValues {
  const out: StorageFormValues = {};
  for (const f of storageTypeFields[kind]) {
    const v = config?.[f.key];
    out[f.key] =
      f.kind === "bool"
        ? v === true
        : v === undefined || v === null || (f.kind === "number" && v === 0)
          ? ""
          : String(v);
  }
  return out;
}

export function buildStorageConfigBody(kind: StorageType, values: StorageFormValues): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const f of storageTypeFields[kind]) {
    const v = values[f.key];
    if (f.kind === "bool") out[f.key] = v === true;
    else if (f.kind === "number") out[f.key] = v === "" ? 0 : Number(v);
    else out[f.key] = typeof v === "string" ? v.trim() : "";
  }
  return out;
}

export function StorageTestBadge({ test }: { test?: StorageTest }) {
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

export function storageDeleteBlocker(s: Storage): keyof typeof adminStorageEnglish | undefined {
  if (s.source === "env") return "envBlock";
  if (s.active) return "defaultBlock";
  if (s.files > 0) return "filesBlock";
  return undefined;
}

function StorageRow({ storage }: { storage: Storage }) {
  const copy = useStorageText();
  const navigate = useNavigate();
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
  const blocker = storageDeleteBlocker(storage);
  const canEdit = storage.source !== "env";
  const handleRowClick = (event: MouseEvent<HTMLTableRowElement>) => {
    if (!canEdit) return;
    const target = event.target as HTMLElement | null;
    if (!target || !event.currentTarget.contains(target)) return;
    if (target.closest("button, a, input, select, textarea, [role='switch'], [role='menuitem'], [role='checkbox']")) return;
    if (window.getSelection()?.toString()) return;
    void navigate({ to: "/admin/storage/$storageID", params: { storageID: storage.id } });
  };

  return (
    <MenuRow menu={!test.isPending && !activate.isPending} onClick={handleRowClick} className={canEdit ? "cursor-pointer" : undefined}>
      <Td>
        {canEdit ? (
          <div data-row-title>
            <Link
              to="/admin/storage/$storageID"
              params={{ storageID: storage.id }}
              className="block rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
            >
              <div className="font-medium text-foreground">{storage.name || storage.id}</div>
              <div className="font-mono text-xs text-muted-foreground">{storage.id}</div>
            </Link>
          </div>
        ) : (
          <div>
            <div className="font-medium text-foreground">{storage.name || storage.id}</div>
            <div className="font-mono text-xs text-muted-foreground">{storage.id}</div>
          </div>
        )}
      </Td>
      <Td className="whitespace-nowrap">{copy[storageTypeLabels[storage.type]] ?? storage.type}</Td>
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
        <StorageTestBadge test={storage.test} />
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
          <DropdownMenuItem
            disabled={!canEdit}
            onSelect={() => {
              if (canEdit) {
                void navigate({ to: "/admin/storage/$storageID", params: { storageID: storage.id } });
              }
            }}
          >
            {storage.source === "env" ? copy.editEnv : copy.edit}
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          {blocker ? (
            <DropdownMenuItem disabled destructive>
              {formatMessage(copy.deleteBlock, {
                reason: formatMessage(copy[blocker], { count: storage.files }),
              })}
            </DropdownMenuItem>
          ) : (
            <ConfirmRowAction
              title={formatMessage(copy.deleteTitle, { id: storage.id })}
              description={copy.deleteHint}
              confirmLabel={copy.delete}
              onConfirm={() => remove.mutateAsync()}
            >
              {copy.deleteMore}
            </ConfirmRowAction>
          )}
        </RowMenu>
      </Td>
    </MenuRow>
  );
}

export function StoragePanel() {
  const copy = useStorageText();
  const storages = useQuery(adminStoragesQuery());
  const items = storages.data?.items ?? [];

  return (
    <div className="grid gap-3">
      {storages.isSuccess && items.length > 0 && (
        <div className="flex justify-end">
          <Button size="sm" asChild>
            <Link to="/admin/storage/new">
              <Plus aria-hidden /> {copy.add}
            </Link>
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
                  <EmptyState
                    icon={<HardDrive />}
                    title={copy.empty}
                    description={copy.emptyHint}
                    action={
                      <Button size="sm" asChild>
                        <Link to="/admin/storage/new">{copy.add}</Link>
                      </Button>
                    }
                  />
                </Td>
              </tr>
            ) : (
              items.map((s) => <StorageRow key={s.id} storage={s} />)
            )}
          </tbody>
        </Table>
      )}
    </div>
  );
}
