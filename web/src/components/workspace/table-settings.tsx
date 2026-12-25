import { useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Database,
  Layers,
  Plus,
  Search,
  SlidersHorizontal,
  SquarePen,
  Trash2,
  X,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Checkbox, Input, NativeSelect } from "@/components/ui/form";
import { ConfirmDialog, Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { client, errorMessage } from "@/lib/api";
import { formatRelative } from "@/lib/utils";
import {
  kinds,
  normalizeSchemaName,
  primaryEligible,
  type Kind,
  type Settings,
} from "@/lib/workspace-fields";
import { sameCell, type FieldInfo, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import type { Receipt } from "@/lib/workspace";
import { formatMessage } from "@/locales/format-message";
import { tableFieldTerm, wt } from "@/locales/workspace";
import { FieldIcon } from "@/components/table/field-icon";
import { FieldConfigForm } from "./field-config-form";
import { TablePickerCombobox } from "./table-picker-combobox";
import { ProblemView } from "./write";
import type { Tools } from "./definition";

export type TableSettingsTab = "general" | "fields" | "advanced";

function autoIndexPriorityKey(priority: number): "AutoIndexPriorityMatch" | "AutoIndexPriorityMessage" | "AutoIndexPriorityView" {
  if (priority >= 3) return "AutoIndexPriorityMatch";
  if (priority === 2) return "AutoIndexPriorityMessage";
  return "AutoIndexPriorityView";
}

type DirtyFlags = {
  name: boolean;
  primary: boolean;
  indexes: boolean;
  fullText: boolean;
};

const CLEAN_DIRTY_FLAGS: DirtyFlags = {
  name: false,
  primary: false,
  indexes: false,
  fullText: false,
};

function sanitizeIndexesDraft(indexes: Table["indexes"], fields: readonly FieldInfo[]): Table["indexes"] {
  const liveIDs = new Set(fields.map((field) => field.id));
  return indexes.map((entry) => ({
    ...entry,
    fields: entry.fields.filter((id) => liveIDs.has(id)),
  }));
}

function sanitizeFullTextDraft(
  fullText: string[],
  fields: readonly FieldInfo[],
  serverFullText: readonly string[],
): string[] {
  const fieldMap = new Map(fields.map((field) => [field.id, field]));
  const serverSet = new Set(serverFullText);
  return fullText.filter((id) => {
    const field = fieldMap.get(id);
    return !!field && (field.fullTextEligible || serverSet.has(id));
  });
}

function parseInitialTab(raw?: string): TableSettingsTab {
  if (raw === "fields" || raw === "advanced") return raw;
  return "general";
}

export function TableSettings({
  table,
  view,
  tools,
  rowsKey = table.definitionETag,
  initialTab,
}: {
  table: Table;
  view?: View;
  tools: Tools;
  rowsKey?: string | number;
  initialTab?: string;
}) {
  const [tab, setTab] = useState<TableSettingsTab>(() => parseInitialTab(initialTab));

  const [name, setName] = useState(table.name);
  const [primary, setPrimary] = useState<string | null>(table.primary);
  const [indexes, setIndexes] = useState(table.indexes);
  const [fullText, setFullText] = useState(table.fullText);

  const [deleteConfirmOpen, setDeleteConfirmOpen] = useState(false);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string>();

  const [fieldQuery, setFieldQuery] = useState("");
  const [editingFieldID, setEditingFieldID] = useState<string>();
  const [addingField, setAddingField] = useState(false);
  const [newFieldName, setNewFieldName] = useState("");
  const [newFieldKind, setNewFieldKind] = useState<Kind>("text");
  const [newFieldRelationTarget, setNewFieldRelationTarget] = useState<string>();

  const [dirty, setDirty] = useState<DirtyFlags>(CLEAN_DIRTY_FLAGS);

  const syncedDefinitionETagRef = useRef(table.definitionETag);
  useEffect(() => {
    if (syncedDefinitionETagRef.current === table.definitionETag) return;
    syncedDefinitionETagRef.current = table.definitionETag;
    const liveIDs = new Set(table.fields.map((field) => field.id));
    if (!dirty.name) setName(table.name);
    if (!dirty.primary) {
      setPrimary(table.primary);
    } else if (primary && !liveIDs.has(primary)) {
      setPrimary(table.primary);
      setDirty((prev) => ({ ...prev, primary: false }));
    }
    if (!dirty.indexes) {
      setIndexes(table.indexes);
    } else {
      setIndexes((prev) => sanitizeIndexesDraft(prev, table.fields));
    }
    if (!dirty.fullText) {
      setFullText(table.fullText);
    } else {
      setFullText((prev) => sanitizeFullTextDraft(prev, table.fields, table.fullText));
    }
    if (editingFieldID && !liveIDs.has(editingFieldID)) {
      setEditingFieldID(undefined);
    }
  }, [dirty.fullText, dirty.indexes, dirty.name, dirty.primary, editingFieldID, primary, table]);

  const liveFieldIDs = useMemo(() => new Set(table.fields.map((field) => field.id)), [table.fields]);
  const effectiveName = dirty.name ? name : table.name;
  const effectivePrimary = dirty.primary && (!primary || liveFieldIDs.has(primary)) ? primary : table.primary;
  const effectiveIndexes = useMemo(
    () => (dirty.indexes ? sanitizeIndexesDraft(indexes, table.fields) : table.indexes),
    [dirty.indexes, indexes, table.fields, table.indexes],
  );
  const effectiveFullText = useMemo(
    () => (dirty.fullText ? sanitizeFullTextDraft(fullText, table.fields, table.fullText) : table.fullText),
    [dirty.fullText, fullText, table.fields, table.fullText],
  );

  const fieldByID = useMemo(() => new Map(table.fields.map((field) => [field.id, field])), [table.fields]);

  const filteredFields = useMemo(() => {
    const q = fieldQuery.trim().toLowerCase();
    if (!q) return table.fields;
    return table.fields.filter(
      (field) =>
        field.name.toLowerCase().includes(q) ||
        field.kind.toLowerCase().includes(q) ||
        field.description.toLowerCase().includes(q),
    );
  }, [fieldQuery, table.fields]);

  function updateIndexes(nextList: Table["indexes"]) {
    setIndexes(nextList);
    setDirty((prev) => ({ ...prev, indexes: !sameCell(nextList, table.indexes) }));
  }

  const changes: Settings = {};
  if (dirty.name && effectiveName !== table.name) changes.name = effectiveName;
  if (dirty.primary && effectivePrimary !== table.primary) changes.primary = effectivePrimary;
  if (dirty.indexes && !sameCell(effectiveIndexes, table.indexes)) changes.indexes = effectiveIndexes;
  if (dirty.fullText && !sameCell(effectiveFullText, table.fullText)) changes.fullText = effectiveFullText;
  const hasPendingSettingsChanges = Object.keys(changes).length > 0;

  async function handleDeleteTable() {
    setDeleteBusy(true);
    setDeleteError(undefined);
    try {
      const requestID = crypto.randomUUID();
      await unwrapWorkspace<Receipt>(
        client.DELETE("/api/v1/workspace/tables/{id}", {
          ...rawResponse,
          params: {
            path: { id: table.id },
            query: {
              expectedPath: table.path,
              ifDefinitionETag: table.definitionETag,
              ifTableMatch: table.tableETag,
            },
            header: { "Idempotency-Key": requestID },
          },
        }),
      );
      setDeleteConfirmOpen(false);
      tools.close();
    } catch (err) {
      setDeleteError(errorMessage(err));
    } finally {
      setDeleteBusy(false);
    }
  }

  const defaultFieldOrder = table.fields.map((field) => field.id);
  const canSyncOrderToView = !!view && !sameCell(view.view.fieldOrder, defaultFieldOrder);

  const selectedPrimaryField = table.fields.find((field) => field.id === effectivePrimary);

  const tabItems: Array<{ id: TableSettingsTab; labelKey: "SettingsTabGeneral" | "SettingsTabFields" | "SettingsTabAdvanced"; icon: typeof SlidersHorizontal }> = [
    { id: "general", labelKey: "SettingsTabGeneral", icon: SlidersHorizontal },
    { id: "fields", labelKey: "SettingsTabFields", icon: Layers },
    { id: "advanced", labelKey: "SettingsTabAdvanced", icon: Database },
  ];

  return (
    <>
      <Dialog
        open
        onOpenChange={(open) => {
          if (!open) tools.close();
        }}
      >
        <DialogContent
          closeLabel={wt("Close")}
          className="w-[calc(100%-2rem)] max-w-[680px] gap-0 overflow-hidden p-0"
        >
          <div className="border-b px-5 pt-5 pb-3">
            <DialogHeader title={wt("TableSettings")} />
            <div
              role="tablist"
              aria-label={wt("TableSettings")}
              className="mt-3 flex flex-wrap items-center gap-1"
            >
              {tabItems.map((item) => {
                const Icon = item.icon;
                const active = tab === item.id;
                return (
                  <button
                    key={item.id}
                    type="button"
                    role="tab"
                    id={`table-settings-tab-${item.id}`}
                    aria-selected={active}
                    aria-controls={`table-settings-panel-${item.id}`}
                    onClick={() => setTab(item.id)}
                    className={`inline-flex items-center gap-1.5 rounded-control px-3 py-1.5 text-sm font-medium transition-colors ${
                      active
                        ? "bg-muted text-foreground shadow-xs"
                        : "text-muted-foreground hover:bg-muted/50 hover:text-foreground"
                    }`}
                  >
                    <Icon className="size-3.5 shrink-0" />
                    <span>{wt(item.labelKey)}</span>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="max-h-[66vh] min-h-[340px] overflow-y-auto px-5 py-4">
            <ProblemView problem={tools.write.state.problem} />

            {tab === "general" && (
              <div
                role="tabpanel"
                id="table-settings-panel-general"
                aria-labelledby="table-settings-tab-general"
                className="grid gap-5"
              >
                <label className="grid gap-1.5 text-sm font-medium">
                  {wt("Name")}
                  <Input
                    aria-label={wt("Name")}
                    value={effectiveName}
                    disabled={tools.busy}
                    onChange={(event) => {
                      const nextName = event.target.value;
                      setName(nextName);
                      setDirty((prev) => ({ ...prev, name: nextName !== table.name }));
                    }}
                  />
                </label>

                <label className="grid gap-1.5 text-sm font-medium">
                  <span className="flex items-center gap-1.5">
                    {wt("Primary")}
                    {selectedPrimaryField && (
                      <span className="inline-flex items-center gap-1 rounded-full bg-muted px-2 py-0.5 text-xs font-normal text-muted-foreground">
                        <FieldIcon kind={selectedPrimaryField.kind} primary className="size-3" />
                        {tableFieldTerm(selectedPrimaryField.kind)}
                      </span>
                    )}
                  </span>
                  <NativeSelect
                    aria-label={wt("Primary")}
                    value={effectivePrimary ?? ""}
                    disabled={tools.busy}
                    onChange={(event) => {
                      const nextPrimary = event.target.value || null;
                      setPrimary(nextPrimary);
                      setDirty((prev) => ({ ...prev, primary: nextPrimary !== table.primary }));
                    }}
                  >
                    <option value="">{wt("NoPrimary")}</option>
                    {table.fields
                      .filter((field) => primaryEligible(field.kind, field.config))
                      .map((field) => (
                        <option key={field.id} value={field.id}>
                          {field.name}
                        </option>
                      ))}
                  </NativeSelect>
                </label>

                <div className="mt-2 rounded-lg border border-destructive/30 bg-destructive/5 p-3.5">
                  <div className="flex items-center gap-1.5 text-sm font-semibold text-destructive">
                    <AlertTriangle className="size-4 shrink-0" />
                    <span>{wt("DangerZone")}</span>
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">{wt("DangerZoneDeleteTableHint")}</p>
                  {deleteError && (
                    <p role="alert" className="mt-2 text-xs text-destructive">
                      {deleteError}
                    </p>
                  )}
                  <div className="mt-3">
                    <Button
                      type="button"
                      size="sm"
                      variant="destructive"
                      disabled={tools.busy || deleteBusy}
                      onClick={() => setDeleteConfirmOpen(true)}
                    >
                      <Trash2 className="size-3.5" />
                      {wt("DeleteTable")}
                    </Button>
                  </div>
                </div>
              </div>
            )}

            {tab === "fields" && (
              <div
                role="tabpanel"
                id="table-settings-panel-fields"
                aria-labelledby="table-settings-tab-fields"
                className="grid gap-3"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <div className="relative flex-1 min-w-[180px]">
                    <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                    <Input
                      aria-label={wt("SearchFields")}
                      placeholder={wt("SearchFields")}
                      value={fieldQuery}
                      className="pl-8"
                      onChange={(event) => setFieldQuery(event.target.value)}
                    />
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    disabled={tools.busy}
                    onClick={() => {
                      setAddingField((prev) => !prev);
                      setEditingFieldID(undefined);
                    }}
                  >
                    <Plus className="size-3.5" />
                    {wt("NewField")}
                  </Button>
                </div>

                {addingField && (
                  <div className="grid gap-2.5 rounded-lg border bg-muted/25 p-3">
                    <div className="grid gap-2 sm:grid-cols-2">
                      <Input
                        aria-label={wt("PropertyName")}
                        placeholder={wt("PropertyName")}
                        value={newFieldName}
                        autoFocus
                        onChange={(event) => setNewFieldName(event.target.value)}
                      />
                      <NativeSelect
                        aria-label={wt("FieldType")}
                        value={newFieldKind}
                        onChange={(event) => {
                          setNewFieldKind(event.target.value as Kind);
                          setNewFieldRelationTarget(undefined);
                        }}
                      >
                        {kinds.map((k) => (
                          <option key={k} value={k}>
                            {tableFieldTerm(k)}
                          </option>
                        ))}
                      </NativeSelect>
                    </div>
                    {newFieldKind === "relation" && (
                      <TablePickerCombobox
                        value={newFieldRelationTarget}
                        currentTablePath={table.path}
                        onChange={(id) => setNewFieldRelationTarget(id)}
                      />
                    )}
                    <div className="flex justify-end gap-2">
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        onClick={() => {
                          setAddingField(false);
                          setNewFieldName("");
                        }}
                      >
                        {wt("Cancel")}
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        disabled={
                          tools.busy ||
                          !normalizeSchemaName(newFieldName) ||
                          (newFieldKind === "relation" && !newFieldRelationTarget)
                        }
                        onClick={() => {
                          const clean = normalizeSchemaName(newFieldName);
                          if (!clean) return;
                          tools.add(
                            undefined,
                            undefined,
                            {
                              name: clean,
                              kind: newFieldKind,
                              ...(newFieldKind === "relation" && newFieldRelationTarget
                                ? { config: { table: newFieldRelationTarget } }
                                : {}),
                            },
                            { keepPanel: true },
                          );
                          setAddingField(false);
                          setNewFieldName("");
                          setNewFieldRelationTarget(undefined);
                        }}
                      >
                        {wt("AddField")}
                      </Button>
                    </div>
                  </div>
                )}

                <div className="grid divide-y rounded-lg border">
                  {filteredFields.map((field: FieldInfo) => {
                    const expanded = editingFieldID === field.id;
                    return (
                      <div key={field.id} className="grid">
                        <div className="flex items-center gap-2 px-3 py-2">
                          <FieldIcon kind={field.kind} primary={field.id === table.primary} className="size-3.5 shrink-0 text-muted-foreground" />
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center gap-1.5">
                              <span className="truncate text-sm font-medium">{field.name}</span>
                              <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                                {tableFieldTerm(field.kind)}
                              </span>
                              {field.id === table.primary && (
                                <span className="rounded bg-primary/10 px-1.5 py-0.5 text-[11px] font-medium text-primary">
                                  {wt("PrimaryBadge")}
                                </span>
                              )}
                            </div>
                            {field.description && (
                              <p className="truncate text-xs text-muted-foreground">{field.description}</p>
                            )}
                          </div>
                          <Button
                            type="button"
                            size="sm"
                            variant={expanded ? "secondary" : "ghost"}
                            aria-label={`${wt("EditProperty")} ${field.name}`}
                            aria-expanded={expanded}
                            onClick={() => setEditingFieldID(expanded ? undefined : field.id)}
                          >
                            <SquarePen className="size-3.5" />
                            {wt("EditProperty")}
                          </Button>
                          <Button
                            type="button"
                            size="icon-sm"
                            variant="ghost"
                            aria-label={`${wt("DeleteFieldConfirm")} ${field.name}`}
                            disabled={tools.busy}
                            onClick={() => tools.open("DeleteField", field.id)}
                          >
                            <Trash2 className="size-3.5 text-destructive" />
                          </Button>
                        </div>
                        {expanded && (
                          <div className="border-t bg-muted/15 px-3 py-3">
                            <FieldConfigForm
                              table={table}
                              field={field}
                              tools={tools}
                              rowsKey={rowsKey}
                              inline
                              onCancel={() => setEditingFieldID(undefined)}
                              onSaved={() => setEditingFieldID(undefined)}
                            />
                          </div>
                        )}
                      </div>
                    );
                  })}
                  {filteredFields.length === 0 && (
                    <p className="px-3 py-4 text-center text-xs text-muted-foreground">{wt("NoMatches")}</p>
                  )}
                </div>

                {view && (
                  <div className="flex items-center justify-end pt-1">
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={tools.busy || !canSyncOrderToView}
                      onClick={() => tools.patchView({ fieldOrder: defaultFieldOrder }, view, { keepPanel: true })}
                    >
                      {wt("SyncFieldOrderToView")}
                    </Button>
                  </div>
                )}
              </div>
            )}

            {tab === "advanced" && (
              <div
                role="tabpanel"
                id="table-settings-panel-advanced"
                aria-labelledby="table-settings-tab-advanced"
                className="grid gap-5"
              >
                <fieldset className="grid gap-2 rounded-lg border p-3.5">
                  <legend className="px-1 text-sm font-medium">{wt("FullText")}</legend>
                  <div className="grid gap-1.5">
                    {table.fields
                      .filter((field) => field.fullTextEligible)
                      .map((field) => {
                        const checked = effectiveFullText.includes(field.id);
                        return (
                          <label
                            key={field.id}
                            className="flex items-center justify-between gap-2 rounded-control px-2 py-1.5 text-sm hover:bg-muted/50"
                          >
                            <span className="flex items-center gap-2 truncate">
                              <FieldIcon kind={field.kind} className="size-3.5 shrink-0 text-muted-foreground" />
                              <span className="truncate">{field.name}</span>
                            </span>
                            <Checkbox
                              aria-label={`${wt("FullText")} ${field.name}`}
                              checked={checked}
                              disabled={tools.busy}
                              onCheckedChange={(next) => {
                                const nextList =
                                  next === true
                                    ? effectiveFullText.includes(field.id)
                                      ? effectiveFullText
                                      : [...effectiveFullText, field.id]
                                    : effectiveFullText.filter((id) => id !== field.id);
                                setFullText(nextList);
                                setDirty((prev) => ({ ...prev, fullText: !sameCell(nextList, table.fullText) }));
                              }}
                            />
                          </label>
                        );
                      })}
                  </div>
                </fieldset>

                <fieldset className="grid gap-2.5 rounded-lg border p-3.5">
                  <legend className="px-1 text-sm font-medium">{wt("Indexes")}</legend>
                  {effectiveIndexes.map((entry, index) => {
                    const edit = (patch: Partial<typeof entry>) =>
                      updateIndexes(effectiveIndexes.map((item, at) => (at === index ? { ...item, ...patch } : item)));
                    return (
                      <div key={index} className="grid gap-2 rounded-control border bg-muted/20 p-2.5">
                        <div className="flex items-center gap-2">
                          <Input
                            aria-label={wt("Name")}
                            placeholder={wt("Name")}
                            value={entry.name}
                            onChange={(event) => edit({ name: event.target.value })}
                          />
                          <Button
                            type="button"
                            size="sm"
                            variant="ghost"
                            onClick={() => updateIndexes(effectiveIndexes.filter((_, at) => at !== index))}
                          >
                            {wt("Remove")}
                          </Button>
                        </div>
                        <div className="flex flex-wrap gap-1.5">
                          {entry.fields.map((fid) => (
                            <span
                              key={fid}
                              className="inline-flex items-center gap-1 rounded border bg-background px-2 py-0.5 text-xs"
                            >
                              {fieldByID.get(fid)?.name ?? fid}
                              <button
                                type="button"
                                aria-label={`${wt("Remove")} ${fieldByID.get(fid)?.name ?? fid}`}
                                onClick={() => edit({ fields: entry.fields.filter((item) => item !== fid) })}
                              >
                                <X className="size-3" />
                              </button>
                            </span>
                          ))}
                        </div>
                        <NativeSelect
                          aria-label={wt("Fields")}
                          value=""
                          onChange={(event) => {
                            if (!event.target.value) return;
                            edit({ fields: [...entry.fields, event.target.value] });
                          }}
                        >
                          <option value="" disabled>
                            {wt("Add")}
                          </option>
                          {table.fields
                            .filter((field) => (field.orderedIndex || field.membershipIndex) && !entry.fields.includes(field.id))
                            .map((field) => (
                              <option key={field.id} value={field.id}>
                                {field.name}
                              </option>
                            ))}
                        </NativeSelect>
                      </div>
                    );
                  })}
                  <div>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => updateIndexes([...effectiveIndexes, { name: "", fields: [] }])}
                    >
                      <Plus className="size-3.5" />
                      {wt("Add")}
                    </Button>
                  </div>
                </fieldset>

                <section
                  aria-label={wt("AutoIndexes")}
                  className="grid gap-2 rounded-lg border bg-muted/15 p-3.5"
                >
                  <div className="flex items-center gap-1.5 text-sm font-medium">
                    <Database className="size-4 text-muted-foreground" />
                    <span>{wt("AutoIndexes")}</span>
                  </div>
                  <p className="text-xs text-muted-foreground">{wt("AutoIndexesHint")}</p>
                  {table.autoIndexes && table.autoIndexes.length > 0 ? (
                    <div className="grid divide-y rounded-control border bg-background">
                      {table.autoIndexes.map((idx) => {
                        const fld = fieldByID.get(idx.fieldID);
                        return (
                          <div key={idx.name} className="flex items-center justify-between gap-2 px-3 py-2 text-xs">
                            <div className="min-w-0">
                              <div className="font-medium text-foreground">{fld?.name ?? idx.fieldID}</div>
                              <div className="truncate font-mono text-[11px] text-muted-foreground">{idx.name}</div>
                            </div>
                            <div className="flex shrink-0 items-center gap-2">
                              <span className="rounded-full bg-muted px-2 py-0.5 text-[11px] font-medium">
                                {wt(autoIndexPriorityKey(idx.priority))}
                              </span>
                              <span className="text-muted-foreground">
                                {formatRelative(idx.lastUsedAt) || idx.lastUsedAt}
                              </span>
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  ) : (
                    <p className="text-xs text-muted-foreground">{wt("NoAutoIndexes")}</p>
                  )}
                </section>
              </div>
            )}
          </div>

          <DialogFooter className="border-t px-5 py-3">
            <Button type="button" variant="outline" onClick={tools.close}>
              {wt("Cancel")}
            </Button>
            {tab !== "fields" && (
              <Button
                type="button"
                disabled={tools.busy || !hasPendingSettingsChanges}
                onClick={() =>
                  tools.settings(changes, {
                    onCommitted: () => {
                      setDirty(CLEAN_DIRTY_FLAGS);
                    },
                  })
                }
              >
                {wt("Save")}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {deleteConfirmOpen && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) setDeleteConfirmOpen(false);
          }}
          title={formatMessage(wt("DeleteItemTitle"), { name: table.name })}
          description={wt("DangerZoneDeleteTableHint")}
          confirmLabel={wt("DeleteTable")}
          onConfirm={handleDeleteTable}
        />
      )}
    </>
  );
}
