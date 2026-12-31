import { useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { QueryClientContext } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import {
  AlertTriangle,
  ArrowLeft,
  Calendar,
  Columns3,
  Copy,
  Database,
  Folder,
  GanttChart,
  GitCommitHorizontal,
  Layers,
  LayoutGrid,
  Plus,
  Puzzle,
  Search,
  SlidersHorizontal,
  SquarePen,
  Table2,
  Trash2,
  X,
} from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { Field, Input, Switch, Textarea } from "@/components/ui/form";
import { client, errorMessage } from "@/lib/api";
import { cn, formatRelative } from "@/lib/utils";
import {
  basename,
  moveTarget,
  moveWorkspaceNode,
  observedNode,
  parentPath,
  readNode,
  readOnly,
  requestID,
  type Receipt,
  type WorkspaceNode,
} from "@/lib/workspace";
import { enqueueWorkspaceNodeMetaUpdate, readAllWorkspaceDirectories, workspaceKeys } from "@/lib/workspace-listing";
import {
  normalizeSchemaName,
  primaryEligible,
  tableSettingsRequest,
  type Settings,
} from "@/lib/workspace-fields";
import { readTable, readView, sameCell, type FieldInfo, type Table, type View } from "@/lib/workspace-rows";
import { tableKeys } from "@/components/table/window";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { formatMessage } from "@/locales/format-message";
import { shellText, tableFieldTerm, wt } from "@/locales/workspace";
import { FieldIcon } from "@/components/table/field-icon";
import { TableSelect } from "@/components/table/table-select";
import { FieldConfigForm } from "./field-config-form";
import { NodeTagPill, NodeTagPopover } from "./node-tag-popover";
import { TableSettingsSaveQueue } from "./table-settings-queue";
import { NewFieldPopover } from "./view-controls";
import { ProblemView } from "./write";
import type { Tools } from "./definition";

export type TableSettingsTab = "general" | "fields" | "views" | "advanced";

type SchemaCallPage = {
  table?: {
    id?: string;
    path?: string;
    name?: string;
    description?: string;
    rowCount?: number;
  };
  text?: string;
  rawOutputBytes?: number;
};

function extractSchemaCallPage(raw: unknown): SchemaCallPage | undefined {
  let root: unknown = raw;
  if (typeof root === "string") {
    const trimmed = root.trim();
    if (!trimmed) return undefined;
    try {
      root = JSON.parse(trimmed) as unknown;
    } catch {
      return { text: trimmed, rawOutputBytes: new TextEncoder().encode(trimmed).length };
    }
  }
  if (!root || typeof root !== "object") return undefined;
  const record = root as Record<string, unknown>;
  const nested = record.data && typeof record.data === "object"
    ? (record.data as Record<string, unknown>)
    : record;
  if (typeof nested.text === "string") {
    const page = nested as SchemaCallPage;
    return {
      ...page,
      rawOutputBytes: new TextEncoder().encode(JSON.stringify(nested)).length,
    };
  }
  const output = nested.output;
  if (typeof output === "string" && output.trim()) {
    const rawOutputBytes = new TextEncoder().encode(output).length;
    try {
      const parsed = JSON.parse(output) as unknown;
      if (parsed && typeof parsed === "object") {
        return { ...(parsed as SchemaCallPage), rawOutputBytes };
      }
    } catch {
      return { text: output, rawOutputBytes };
    }
  }
  if (output && typeof output === "object") {
    return {
      ...(output as SchemaCallPage),
      rawOutputBytes: new TextEncoder().encode(JSON.stringify(output)).length,
    };
  }
  return undefined;
}

function buildFallbackSchemaText(
  table: Table,
  effectiveName: string,
  effectiveDescription: string,
  effectivePrimary: string | null,
): string {
  const primaryName = table.fields.find((field) => field.id === effectivePrimary)?.name;
  const header = `${table.path} (${table.id})${primaryName ? ` primary=${primaryName}` : ""}`;
  const desc = effectiveDescription.trim();
  const lines = [
    `# ${effectiveName}`,
    header,
    ...(desc ? [desc] : []),
    ...table.fields.map((field) => {
      const mode =
        field.kind === "text" && field.config.display && field.config.display !== "auto"
          ? `:${field.config.display}`
          : "";
      const star = field.id === effectivePrimary ? "*" : "";
      const fieldDesc = field.description.trim() ? ` — ${field.description.trim()}` : "";
      return `- ${field.name}${star} (${field.kind}${mode})${fieldDesc}`;
    }),
  ];
  return lines.join("\n");
}

function renderLiveSchemaPreview(
  schemaPage: SchemaCallPage | undefined,
  table: Table,
  effectiveName: string,
  effectiveDescription: string,
  effectivePrimary: string | null,
): string {
  const baseText = schemaPage?.text?.trim();
  if (baseText) {
    return baseText;
  }
  return buildFallbackSchemaText(table, effectiveName, effectiveDescription, effectivePrimary);
}

function autoIndexPriorityKey(priority: number): "AutoIndexPriorityMatch" | "AutoIndexPriorityMessage" | "AutoIndexPriorityView" {
  if (priority >= 3) return "AutoIndexPriorityMatch";
  if (priority === 2) return "AutoIndexPriorityMessage";
  return "AutoIndexPriorityView";
}

function viewLayoutIcon(layout: string | undefined) {
  if (layout === "board") return Columns3;
  if (layout === "calendar") return Calendar;
  if (layout === "gantt") return GanttChart;
  if (layout === "timeline") return GitCommitHorizontal;
  if (layout === "plugin") return Puzzle;
  return Table2;
}

type DirtyFlags = {
  name: boolean;
  description: boolean;
  primary: boolean;
  indexes: boolean;
  fullText: boolean;
};

const CLEAN_DIRTY_FLAGS: DirtyFlags = {
  name: false,
  description: false,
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

function parseInitialSelection(raw?: string): {
  tab: TableSettingsTab;
  fieldID?: string;
  openDeleteConfirm: boolean;
} {
  if (!raw) return { tab: "general", openDeleteConfirm: false };
  if (raw.startsWith("fields:")) {
    const fieldID = raw.slice("fields:".length).trim();
    return { tab: "fields", fieldID: fieldID || undefined, openDeleteConfirm: false };
  }
  if (raw === "danger") {
    return { tab: "general", openDeleteConfirm: true };
  }
  if (raw === "fields" || raw === "views" || raw === "advanced") {
    return { tab: raw, openDeleteConfirm: false };
  }
  return { tab: "general", openDeleteConfirm: false };
}

export function TableSettings({
  table,
  view,
  tools,
  rowsKey = table.definitionETag,
  initialTab,
  totalCount,
}: {
  table: Table;
  view?: View;
  tools: Tools;
  rowsKey?: string | number;
  initialTab?: string;
  totalCount?: number;
}) {
  const router = useRouter({ warn: false });
  const queryClient = useContext(QueryClientContext);
  const initial = useMemo(() => parseInitialSelection(initialTab), [initialTab]);
  const [tab, setTab] = useState<TableSettingsTab>(initial.tab);

  const serverDescription = table.description ?? "";
  const [name, setName] = useState(table.name);
  const [description, setDescription] = useState(serverDescription);
  const [primary, setPrimary] = useState<string | null>(table.primary);
  const [indexes, setIndexes] = useState(table.indexes);
  const [fullText, setFullText] = useState(table.fullText);
  const [dirty, setDirty] = useState<DirtyFlags>(CLEAN_DIRTY_FLAGS);

  const nameRef = useRef(name);
  nameRef.current = name;
  const descriptionRef = useRef(description);
  descriptionRef.current = description;
  const primaryRef = useRef(primary);
  primaryRef.current = primary;
  const indexesRef = useRef(indexes);
  indexesRef.current = indexes;
  const fullTextRef = useRef(fullText);
  fullTextRef.current = fullText;
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;

  const [pendingQueueCount, setPendingQueueCount] = useState(0);
  const [inlineConflict, setInlineConflict] = useState<string>();
  const [inlineError, setInlineError] = useState<string>();
  const [undoAction, setUndoAction] = useState<(() => void) | undefined>();
  const undoTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  const [deleteConfirmOpen, setDeleteConfirmOpen] = useState(initial.openDeleteConfirm);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string>();

  const [nodeTags, setNodeTags] = useState<string[]>([]);
  const [nodeSnapshot, setNodeSnapshot] = useState<WorkspaceNode>();
  const [moveOpen, setMoveOpen] = useState(false);
  const [moveDirectories, setMoveDirectories] = useState<WorkspaceNode[]>([]);
  const [moveTargetPath, setMoveTargetPath] = useState("");
  const [moveLoading, setMoveLoading] = useState(false);
  const [moveBusy, setMoveBusy] = useState(false);
  const [moveError, setMoveError] = useState<string>();

  const [schemaPage, setSchemaPage] = useState<SchemaCallPage>();
  const [schemaRefreshTick, setSchemaRefreshTick] = useState(0);

  const [fieldQuery, setFieldQuery] = useState("");
  const [onlyMissingDesc, setOnlyMissingDesc] = useState(false);
  const [selectedFieldID, setSelectedFieldID] = useState<string | undefined>(
    () => initial.fieldID ?? table.fields[0]?.id,
  );
  const [inspectorOpen, setInspectorOpen] = useState<boolean>(
    () => Boolean(initial.fieldID ?? table.fields[0]?.id),
  );
  const [mobileFieldDetailOpen, setMobileFieldDetailOpen] = useState(Boolean(initial.fieldID));
  const [fieldInlineConfirmOpen, setFieldInlineConfirmOpen] = useState(false);
  const [escapeSignal, setEscapeSignal] = useState(0);

  const [renamingViewID, setRenamingViewID] = useState<string>();
  const [renamingViewName, setRenamingViewName] = useState("");
  const [deletingViewID, setDeletingViewID] = useState<string>();
  const [viewActionBusy, setViewActionBusy] = useState(false);

  const tableRef = useRef(table);
  tableRef.current = table;
  const toolsRef = useRef(tools);
  toolsRef.current = tools;

  const showUndoControl = useCallback((action: () => void) => {
    if (undoTimerRef.current) clearTimeout(undoTimerRef.current);
    setUndoAction(() => action);
    undoTimerRef.current = setTimeout(() => setUndoAction(undefined), 7000);
  }, []);

  useEffect(
    () => () => {
      if (undoTimerRef.current) clearTimeout(undoTimerRef.current);
    },
    [],
  );

  const saveQueue = useMemo(
    () =>
      new TableSettingsSaveQueue({
        getDefinitionETag: () => tableRef.current.definitionETag,
        readLatestTable: () => readTable(tableRef.current.id),
        onAfterCommit: async (receipt) => {
          const applied = receipt.items?.find((item) => item.status === "applied");
          return await toolsRef.current.refresh(applied);
        },
        onStateChange: (count) => setPendingQueueCount(count),
      }),
    [table.id],
  );

  useEffect(() => {
    saveQueue.syncETag(table.definitionETag, table);
  }, [saveQueue, table]);

  useEffect(() => {
    const controller = new AbortController();
    void client
      .POST("/api/v1/call", {
        ...rawResponse,
        body: { name: "table.schema", args: { table: table.id } },
        signal: controller.signal,
      })
      .then((res) => {
        if (controller.signal.aborted) return;
        const parsed = extractSchemaCallPage(res.data);
        if (parsed) setSchemaPage(parsed);
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, [table.id, table.definitionETag, schemaRefreshTick]);

  useEffect(() => {
    const controller = new AbortController();
    void readNode({ nodeID: table.id }, controller.signal)
      .then((node) => {
        if (controller.signal.aborted) return;
        setNodeSnapshot(node);
        setNodeTags(Array.isArray(node.tags) ? node.tags : []);
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, [table.id, table.path]);

  useEffect(() => {
    if (!moveOpen) return;
    const controller = new AbortController();
    setMoveLoading(true);
    setMoveError(undefined);
    const sourceNode: WorkspaceNode = nodeSnapshot ?? {
      id: table.id,
      path: table.path,
      kind: "table",
    };
    void Promise.all([
      readAllWorkspaceDirectories(controller.signal).catch(() => [] as WorkspaceNode[]),
      readNode({ path: "/" }, controller.signal).catch(() => undefined),
    ])
      .then(([dirs, root]) => {
        if (controller.signal.aborted) return;
        const byPath = new Map<string, WorkspaceNode>();
        if (root?.path) byPath.set(root.path, root);
        for (const dir of dirs) {
          if (dir.path) byPath.set(dir.path, dir);
        }
        const candidates = [...byPath.values()]
          .filter((dir) => moveTarget(sourceNode, dir))
          .sort((a, b) => (a.path ?? "").localeCompare(b.path ?? ""));
        setMoveDirectories(candidates);
        setMoveTargetPath((current) =>
          current && candidates.some((dir) => dir.path === current)
            ? current
            : (candidates[0]?.path ?? ""),
        );
      })
      .finally(() => {
        if (!controller.signal.aborted) setMoveLoading(false);
      });
    return () => controller.abort();
  }, [moveOpen, nodeSnapshot, table.id, table.path]);

  const syncedDefinitionETagRef = useRef(table.definitionETag);
  useEffect(() => {
    if (!dirtyRef.current.description) setDescription(serverDescription);
  }, [serverDescription]);

  useEffect(() => {
    if (syncedDefinitionETagRef.current === table.definitionETag) return;
    syncedDefinitionETagRef.current = table.definitionETag;
    const liveIDs = new Set(table.fields.map((field) => field.id));
    if (!dirtyRef.current.name) setName(table.name);
    if (!dirtyRef.current.description) setDescription(table.description ?? "");
    if (!dirtyRef.current.primary) {
      setPrimary(table.primary);
    } else if (primaryRef.current && !liveIDs.has(primaryRef.current)) {
      setPrimary(table.primary);
      setDirty((prev) => ({ ...prev, primary: false }));
    }
    if (!dirtyRef.current.indexes) {
      setIndexes(table.indexes);
    } else {
      setIndexes((prev) => sanitizeIndexesDraft(prev, table.fields));
    }
    if (!dirtyRef.current.fullText) {
      setFullText(table.fullText);
    } else {
      setFullText((prev) => sanitizeFullTextDraft(prev, table.fields, table.fullText));
    }
    if (selectedFieldID && !liveIDs.has(selectedFieldID)) {
      const fallback = table.fields[0]?.id;
      setSelectedFieldID(fallback);
      setInspectorOpen(Boolean(fallback));
      setMobileFieldDetailOpen(false);
    }
  }, [selectedFieldID, table]);

  const liveFieldIDs = useMemo(() => new Set(table.fields.map((field) => field.id)), [table.fields]);
  const effectiveName = dirty.name ? name : table.name;
  const effectiveDescription = dirty.description ? description : serverDescription;
  const effectivePrimary = dirty.primary && (!primary || liveFieldIDs.has(primary)) ? primary : table.primary;
  const effectiveIndexes = useMemo(
    () => (dirty.indexes ? sanitizeIndexesDraft(indexes, table.fields) : table.indexes),
    [dirty.indexes, indexes, table.fields, table.indexes],
  );
  const effectiveFullText = useMemo(
    () => (dirty.fullText ? sanitizeFullTextDraft(fullText, table.fields, table.fullText) : table.fullText),
    [dirty.fullText, fullText, table.fields, table.fullText],
  );

  const [viewLayoutsByID, setViewLayoutsByID] = useState<Record<string, string>>({});

  useEffect(() => {
    const known: Record<string, string> = {
      [table.defaultView.view.id]: table.defaultView.view.layout,
    };
    if (view) known[view.view.id] = view.view.layout;
    const missing: Table["views"] = [];
    for (const summary of table.views) {
      if (known[summary.id]) continue;
      const cached = queryClient?.getQueryData<View>(tableKeys.view(table.id, summary.id, summary.viewETag));
      if (cached?.view?.layout) {
        known[summary.id] = cached.view.layout;
      } else {
        missing.push(summary);
      }
    }
    setViewLayoutsByID((prev) => ({ ...prev, ...known }));
    if (missing.length === 0) return;
    const controller = new AbortController();
    void Promise.all(
      missing.map(async (summary) => {
        try {
          const loaded = await readView(table, summary.id, controller.signal, false);
          return [summary.id, loaded.view.layout] as const;
        } catch {
          return undefined;
        }
      }),
    ).then((entries) => {
      if (controller.signal.aborted) return;
      const resolved: Record<string, string> = {};
      for (const entry of entries) {
        if (entry) resolved[entry[0]] = entry[1];
      }
      if (Object.keys(resolved).length > 0) {
        setViewLayoutsByID((prev) => ({ ...prev, ...resolved }));
      }
    });
    return () => controller.abort();
  }, [queryClient, table, view]);

  const fieldByID = useMemo(() => new Map(table.fields.map((field) => [field.id, field])), [table.fields]);
  const selectedField = selectedFieldID ? fieldByID.get(selectedFieldID) : undefined;
  const missingDescFields = useMemo(
    () => table.fields.filter((field) => !field.description.trim()),
    [table.fields],
  );

  const filteredFields = useMemo(() => {
    const q = fieldQuery.trim().toLowerCase();
    return table.fields.filter((field) => {
      if (onlyMissingDesc && field.description.trim()) return false;
      if (!q) return true;
      return (
        field.name.toLowerCase().includes(q) ||
        field.kind.toLowerCase().includes(q) ||
        field.description.toLowerCase().includes(q)
      );
    });
  }, [fieldQuery, onlyMissingDesc, table.fields]);

  const renderedSchemaText = useMemo(
    () =>
      renderLiveSchemaPreview(
        schemaPage,
        table,
        effectiveName,
        effectiveDescription,
        effectivePrimary,
      ),
    [effectiveDescription, effectiveName, effectivePrimary, schemaPage, table],
  );

  const previewBytes = useMemo(() => {
    if (schemaPage?.rawOutputBytes && schemaPage.rawOutputBytes > 0) {
      const prevDescBytes = new TextEncoder().encode((schemaPage.table?.description ?? serverDescription).trim()).length;
      const liveDescBytes = new TextEncoder().encode(effectiveDescription.trim()).length;
      return Math.max(1, schemaPage.rawOutputBytes - prevDescBytes + liveDescBytes);
    }
    return new TextEncoder().encode(renderedSchemaText).length;
  }, [effectiveDescription, renderedSchemaText, schemaPage, serverDescription]);
  const previewKB = (previewBytes / 1024).toFixed(1);
  const previewTokens = Math.max(1, Math.ceil(previewBytes / 4));

  const resolvedRowCount =
    typeof schemaPage?.table?.rowCount === "number"
      ? schemaPage.table.rowCount
      : totalCount;

  function updateIndexes(nextList: Table["indexes"]) {
    setIndexes(nextList);
    setDirty((prev) => ({ ...prev, indexes: !sameCell(nextList, table.indexes) }));
  }

  const explicitChanges: Settings = {};
  if (dirty.primary && effectivePrimary !== table.primary) explicitChanges.primary = effectivePrimary;
  if (dirty.indexes && !sameCell(effectiveIndexes, table.indexes)) explicitChanges.indexes = effectiveIndexes;
  if (dirty.fullText && !sameCell(effectiveFullText, table.fullText)) explicitChanges.fullText = effectiveFullText;
  const hasExplicitChanges = Object.keys(explicitChanges).length > 0;
  const hasGeneralDirty = dirty.primary && effectivePrimary !== table.primary;
  const hasAdvancedDirty =
    (dirty.indexes && !sameCell(effectiveIndexes, table.indexes)) ||
    (dirty.fullText && !sameCell(effectiveFullText, table.fullText));

  function commitTableNameInstant() {
    const clean = normalizeSchemaName(effectiveName);
    if (!clean || clean === table.name) {
      setName(table.name);
      setDirty((prev) => ({ ...prev, name: false }));
      return;
    }
    const previousName = table.name;
    setInlineConflict(undefined);
    setInlineError(undefined);
    saveQueue.enqueue<string>({
      key: "table:name",
      baseline: previousName,
      readServerValue: (latest) => latest.name,
      execute: (etag, reqID) =>
        unwrapWorkspace<Receipt>(tableSettingsRequest(table.id, etag, { name: clean }, reqID)),
      onCommitted: () => {
        if (normalizeSchemaName(nameRef.current) === clean) {
          setDirty((prev) => ({ ...prev, name: false }));
        }
        setSchemaRefreshTick((n) => n + 1);
        showUndoControl(() => {
          saveQueue.enqueueUndo<string>({
            key: "table:name:undo",
            expectedCurrentValue: clean,
            readServerValue: (latest) => latest.name,
            execute: (etag, reqID) =>
              unwrapWorkspace<Receipt>(tableSettingsRequest(table.id, etag, { name: previousName }, reqID)),
            onCommitted: () => setSchemaRefreshTick((n) => n + 1),
            onConflict: (_latest, message) => setInlineConflict(message || ""),
            onError: (message) => setInlineError(message),
          });
        });
      },
      onConflict: (_latest, message) => setInlineConflict(message || ""),
      onError: (message) => setInlineError(message),
    });
  }

  function commitTableDescriptionInstant() {
    const trimmed = effectiveDescription.trim();
    const prevDesc = serverDescription;
    if (trimmed === prevDesc.trim()) {
      setDescription(prevDesc);
      setDirty((prev) => ({ ...prev, description: false }));
      return;
    }
    setInlineConflict(undefined);
    setInlineError(undefined);
    saveQueue.enqueue<string>({
      key: "table:description",
      baseline: prevDesc,
      readServerValue: (latest) => latest.description ?? "",
      execute: (etag, reqID) =>
        unwrapWorkspace<Receipt>(tableSettingsRequest(table.id, etag, { description: trimmed }, reqID)),
      onCommitted: () => {
        if (descriptionRef.current.trim() === trimmed) {
          setDescription(trimmed);
          setDirty((prev) => ({ ...prev, description: false }));
        }
        setSchemaRefreshTick((n) => n + 1);
        if (queryClient) {
          void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
          void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
          void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
        }
        showUndoControl(() => {
          saveQueue.enqueueUndo<string>({
            key: "table:description:undo",
            expectedCurrentValue: trimmed,
            readServerValue: (latest) => latest.description ?? "",
            execute: (etag, reqID) =>
              unwrapWorkspace<Receipt>(tableSettingsRequest(table.id, etag, { description: prevDesc }, reqID)),
            onCommitted: () => setSchemaRefreshTick((n) => n + 1),
            onConflict: (_latest, message) => setInlineConflict(message || ""),
            onError: (message) => setInlineError(message),
          });
        });
      },
      onConflict: (_latest, message) => setInlineConflict(message || ""),
      onError: (message) => setInlineError(message),
    });
  }

  function applyExplicitChanges() {
    if (!hasExplicitChanges || tools.busy) return;
    const patch = { ...explicitChanges };
    const baseline = {
      primary: table.primary,
      indexes: table.indexes,
      fullText: table.fullText,
    };
    setInlineConflict(undefined);
    setInlineError(undefined);
    saveQueue.enqueue({
      key: "table:explicit-settings",
      baseline,
      readServerValue: (latest) => ({
        primary: patch.primary !== undefined ? latest.primary : baseline.primary,
        indexes: patch.indexes !== undefined ? latest.indexes : baseline.indexes,
        fullText: patch.fullText !== undefined ? latest.fullText : baseline.fullText,
      }),
      execute: (etag, reqID) =>
        unwrapWorkspace<Receipt>(tableSettingsRequest(table.id, etag, patch, reqID)),
      onCommitted: () => {
        setDirty((prev) => ({
          ...prev,
          primary: patch.primary !== undefined && sameCell(primaryRef.current, patch.primary) ? false : prev.primary,
          indexes: patch.indexes !== undefined && sameCell(indexesRef.current, patch.indexes) ? false : prev.indexes,
          fullText: patch.fullText !== undefined && sameCell(fullTextRef.current, patch.fullText) ? false : prev.fullText,
        }));
        setSchemaRefreshTick((n) => n + 1);
      },
      onConflict: (_latest, message) => setInlineConflict(message || ""),
      onError: (message) => setInlineError(message),
    });
  }

  function discardExplicitChanges() {
    setPrimary(table.primary);
    setIndexes(table.indexes);
    setFullText(table.fullText);
    setDirty((prev) => ({ ...prev, primary: false, indexes: false, fullText: false }));
    setInlineConflict(undefined);
    setInlineError(undefined);
  }

  async function handleInlineMoveTable() {
    const targetDir = moveDirectories.find((dir) => dir.path === moveTargetPath);
    if (!targetDir || !targetDir.id || !targetDir.path) return;
    setMoveBusy(true);
    setMoveError(undefined);
    try {
      const currentNode = await observedNode(
        nodeSnapshot ?? { id: table.id, path: table.path, kind: "table" },
      );
      if (!currentNode.etag || !currentNode.path) throw new Error(wt("ReadMismatch"));
      await moveWorkspaceNode(currentNode, targetDir, basename(currentNode.path), requestID())();
      setMoveOpen(false);
      if (queryClient) {
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.quickOpenPrefix() });
      }
      await tools.refresh();
      setSchemaRefreshTick((n) => n + 1);
    } catch (err) {
      setMoveError(errorMessage(err));
    } finally {
      setMoveBusy(false);
    }
  }

  async function handleDeleteTable() {
    setDeleteBusy(true);
    setDeleteError(undefined);
    try {
      const idempotencyKey = requestID();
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
            header: { "Idempotency-Key": idempotencyKey },
          },
        }),
      );
      setDeleteConfirmOpen(false);
      tools.close();
      if (queryClient) {
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
        void queryClient.invalidateQueries({ queryKey: workspaceKeys.quickOpenPrefix() });
      }
      if (router) {
        const folder = parentPath(table.path);
        const targetHref = folder && folder !== "/"
          ? `/workspace?path=${encodeURIComponent(folder)}`
          : "/workspace";
        void router.navigate({ href: targetHref });
      }
    } catch (err) {
      setDeleteError(errorMessage(err));
    } finally {
      setDeleteBusy(false);
    }
  }

  async function handleRenameView(targetViewSummary: Table["views"][number]) {
    const clean = normalizeSchemaName(renamingViewName);
    setRenamingViewID(undefined);
    if (!clean || clean === targetViewSummary.name) return;
    setViewActionBusy(true);
    setInlineError(undefined);
    try {
      await unwrapWorkspace<Receipt>(
        client.PATCH("/api/v1/workspace/tables/{id}/views/{vid}", {
          ...rawResponse,
          params: { path: { id: table.id, vid: targetViewSummary.id } },
          body: { name: clean, ifViewETag: targetViewSummary.viewETag, requestID: requestID() },
        }),
      );
      await tools.refresh();
    } catch (err) {
      setInlineError(errorMessage(err));
    } finally {
      setViewActionBusy(false);
    }
  }

  async function handleInlineDeleteView(targetViewSummary: Table["views"][number]) {
    if (table.views.length < 2) return;
    setViewActionBusy(true);
    setInlineError(undefined);
    try {
      await unwrapWorkspace<Receipt>(
        client.DELETE("/api/v1/workspace/tables/{id}/views/{vid}", {
          ...rawResponse,
          params: {
            path: { id: table.id, vid: targetViewSummary.id },
            query: { ifViewETag: targetViewSummary.viewETag },
            header: { "Idempotency-Key": requestID() },
          },
        }),
      );
      setDeletingViewID(undefined);
      await tools.refresh();
    } catch (err) {
      setInlineError(errorMessage(err));
    } finally {
      setViewActionBusy(false);
    }
  }

  function jumpToMissingDescriptions() {
    setTab("fields");
    setFieldQuery("");
    setOnlyMissingDesc(true);
    const firstMissing = missingDescFields[0];
    if (firstMissing) {
      setSelectedFieldID(firstMissing.id);
      setInspectorOpen(true);
      setMobileFieldDetailOpen(true);
    }
  }

  const defaultFieldOrder = table.fields.map((field) => field.id);
  const canSyncOrderToView = !!view && !sameCell(view.view.fieldOrder, defaultFieldOrder);
  const selectedPrimaryField = table.fields.find((field) => field.id === effectivePrimary);
  const hasAnyInlineConfirm = deleteConfirmOpen || !!deletingViewID || fieldInlineConfirmOpen || moveOpen;
  const folderLocation = parentPath(table.path) || "/";
  const showFieldInspector = inspectorOpen && !!selectedField;

  const navItems: Array<{
    id: TableSettingsTab;
    labelKey:
      | "SettingsTabGeneral"
      | "SettingsTabFields"
      | "SettingsTabViews"
      | "SettingsTabSearchIndex";
    icon: typeof SlidersHorizontal;
    badge?: string;
    dirtyDot?: boolean;
  }> = [
    { id: "general", labelKey: "SettingsTabGeneral", icon: SlidersHorizontal, dirtyDot: hasGeneralDirty },
    { id: "fields", labelKey: "SettingsTabFields", icon: Layers, badge: String(table.fields.length) },
    { id: "views", labelKey: "SettingsTabViews", icon: LayoutGrid, badge: String(table.views.length) },
    { id: "advanced", labelKey: "SettingsTabSearchIndex", icon: Database, dirtyDot: hasAdvancedDirty },
  ];

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) tools.close();
      }}
    >
      <DialogContent
        closeLabel={wt("Close")}
        onEscapeKeyDown={(event) => {
          if (hasAnyInlineConfirm) {
            event.preventDefault();
            setDeleteConfirmOpen(false);
            setDeletingViewID(undefined);
            setMoveOpen(false);
            setEscapeSignal((n) => n + 1);
          }
        }}
        className="@container/settings flex h-[min(760px,calc(100vh-80px))] w-[min(1160px,calc(100vw-48px))] max-w-[1160px] flex-col gap-0 overflow-hidden p-0 max-sm:h-[calc(100vh-32px)] max-sm:w-[calc(100vw-24px)]"
      >
        <div className="flex h-12 shrink-0 items-center justify-between gap-3 border-b border-border-subtle px-5 pr-12">
          <div className="flex min-w-0 items-center gap-2">
            <DialogHeader title={wt("TableSettings")} />
            <span className="truncate text-xs text-muted-foreground">{table.name}</span>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            {pendingQueueCount > 0 && (
              <span role="status" className="text-xs text-muted-foreground">
                {wt("Sending")}
              </span>
            )}
            {undoAction && pendingQueueCount === 0 && (
              <div
                role="status"
                data-settings-inline-undo=""
                className="inline-flex items-center gap-1.5 rounded-control border border-border-subtle bg-muted/60 px-2 py-1 text-xs"
              >
                <span className="text-muted-foreground">{wt("SettingsSavedUndo")}</span>
                <button
                  type="button"
                  onClick={() => {
                    const fn = undoAction;
                    setUndoAction(undefined);
                    if (undoTimerRef.current) clearTimeout(undoTimerRef.current);
                    fn();
                  }}
                  className="font-medium text-primary hover:underline"
                >
                  {wt("SettingsUndo")}
                </button>
              </div>
            )}
          </div>
        </div>

        <div className="flex min-h-0 flex-1 flex-col overflow-hidden @min-[640px]/settings:flex-row">
          <aside className="flex shrink-0 flex-col border-b border-border-subtle bg-sidebar @min-[640px]/settings:w-[212px] @min-[640px]/settings:border-r @min-[640px]/settings:border-b-0">
            <div className="hidden border-b border-border-subtle px-3.5 py-3 @min-[640px]/settings:block">
              <div className="flex items-center gap-2">
                <Table2 className="size-4 shrink-0 text-muted-foreground" />
                <span className="min-w-0 truncate text-xs font-semibold text-foreground" title={table.name}>
                  {table.name}
                </span>
              </div>
              {resolvedRowCount !== undefined && (
                <p className="mt-1 pl-6 text-[11px] tabular-nums text-muted-foreground">
                  {resolvedRowCount === 1
                    ? wt("RecordCountOne")
                    : formatMessage(wt("RecordCount"), { count: resolvedRowCount })}
                </p>
              )}
            </div>

            <nav
              role="tablist"
              aria-label={wt("TableSettings")}
              className="flex shrink-0 gap-1 overflow-x-auto px-2 py-2 @min-[640px]/settings:min-h-0 @min-[640px]/settings:flex-1 @min-[640px]/settings:flex-col @min-[640px]/settings:overflow-y-auto @min-[640px]/settings:py-2.5"
            >
              {navItems.map((item) => {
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
                    className={cn(
                      "inline-flex shrink-0 items-center gap-2 rounded-control px-2.5 py-1.5 text-left text-xs font-medium transition-colors @min-[640px]/settings:w-full",
                      active
                        ? "sidebar-active text-foreground"
                        : "text-muted-foreground hover:bg-hover hover:text-foreground",
                    )}
                  >
                    <Icon className="size-3.5 shrink-0" />
                    <span className="min-w-0 flex-1 truncate">{wt(item.labelKey)}</span>
                    {item.dirtyDot && (
                      <span
                        aria-label={wt("SettingsUnappliedChanges")}
                        className="size-1.5 shrink-0 rounded-full bg-primary"
                      />
                    )}
                    {item.badge && (
                      <span className="shrink-0 font-mono text-[11px] tabular-nums text-faint">
                        {item.badge}
                      </span>
                    )}
                  </button>
                );
              })}
            </nav>

            <div className="shrink-0 border-t border-border-subtle px-2 py-2">
              <button
                type="button"
                data-settings-delete-table=""
                disabled={tools.busy || deleteBusy}
                onClick={() => {
                  setDeleteError(undefined);
                  setDeleteConfirmOpen(true);
                }}
                className={cn(
                  "inline-flex w-full items-center gap-2 rounded-control px-2.5 py-1.5 text-left text-xs font-medium transition-colors disabled:opacity-50",
                  deleteConfirmOpen
                    ? "bg-destructive/15 text-destructive"
                    : "text-destructive hover:bg-destructive/10",
                )}
              >
                <Trash2 className="size-3.5 shrink-0" />
                <span className="truncate">{wt("DeleteTable")}</span>
              </button>
            </div>
          </aside>

          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background">
            {deleteConfirmOpen && (
              <div
                role="region"
                aria-label={wt("DeleteTable")}
                data-delete-table-confirm=""
                className="shrink-0 border-b border-destructive/30 bg-destructive/5 px-5 py-3.5"
              >
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0 flex-1 space-y-1 text-xs">
                    <div className="flex items-center gap-1.5 font-semibold text-destructive">
                      <AlertTriangle className="size-4 shrink-0" />
                      <span className="break-words">
                        {formatMessage(wt("DeleteItemTitle"), { name: table.name })}
                      </span>
                    </div>
                    <p className="text-muted-foreground">{wt("SettingsDeleteConfirmInline")}</p>
                    <p className="text-muted-foreground">{wt("DangerZoneDeleteTableHint")}</p>
                    {deleteError && (
                      <p role="alert" className="text-destructive">
                        {deleteError}
                      </p>
                    )}
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={deleteBusy}
                      onClick={() => setDeleteConfirmOpen(false)}
                    >
                      {wt("Cancel")}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="destructive"
                      disabled={tools.busy || deleteBusy}
                      onClick={() => void handleDeleteTable()}
                    >
                      <Trash2 className="size-3.5" />
                      {wt("DeleteTable")}
                    </Button>
                  </div>
                </div>
              </div>
            )}

            {(inlineConflict !== undefined || inlineError || tools.write.state.problem) && (
              <div className="shrink-0 space-y-2 border-b border-border-subtle px-5 py-2.5">
                {inlineConflict !== undefined && (
                  <div role="alert" className="rounded-control border border-warning/40 bg-warning-soft px-3 py-2 text-xs">
                    <p className="font-medium text-foreground">{wt("SettingsConflictInline")}</p>
                    {inlineConflict && <p className="mt-0.5 text-muted-foreground">{inlineConflict}</p>}
                  </div>
                )}
                {inlineError && (
                  <p role="alert" className="text-xs text-destructive">
                    {inlineError}
                  </p>
                )}
                <ProblemView problem={tools.write.state.problem} />
              </div>
            )}

            <div className={cn("@container/settings-main min-h-0 flex-1", tab === "fields" ? "overflow-hidden" : "overflow-y-auto")}>
              {tab === "general" && (
                <div
                  role="tabpanel"
                  id="table-settings-panel-general"
                  aria-labelledby="table-settings-tab-general"
                  className="p-5"
                >
                  <div className="grid min-w-0 items-start gap-6 @min-[760px]/settings-main:grid-cols-[minmax(0,1fr)_minmax(0,420px)]">
                    <div className="grid min-w-0 gap-5 overflow-hidden">
                      <Field label={wt("Name")}>
                        {({ id }) => (
                          <Input
                            id={id}
                            aria-label={wt("Name")}
                            value={effectiveName}
                            disabled={tools.busy}
                            onChange={(event) => {
                              const nextName = event.target.value;
                              setName(nextName);
                              setDirty((prev) => ({ ...prev, name: nextName !== table.name }));
                            }}
                            onBlur={commitTableNameInstant}
                            onKeyDown={(event) => {
                              if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                                event.preventDefault();
                                commitTableNameInstant();
                              }
                            }}
                          />
                        )}
                      </Field>

                      <div className="grid min-w-0 gap-1.5">
                        <div className="flex items-center justify-between gap-2">
                          <label htmlFor="table-settings-description" className="text-sm font-medium text-foreground">
                            {wt("TableDescriptionLabel")}
                          </label>
                          <span className="font-mono text-[11px] tabular-nums text-faint">
                            {effectiveDescription.length}
                          </span>
                        </div>
                        <Textarea
                          id="table-settings-description"
                          rows={4}
                          aria-label={wt("TableDescriptionLabel")}
                          placeholder={wt("TableDescriptionPlaceholder")}
                          value={effectiveDescription}
                          disabled={tools.busy}
                          onChange={(event) => {
                            const nextDesc = event.target.value;
                            setDescription(nextDesc);
                            setDirty((prev) => ({ ...prev, description: nextDesc !== serverDescription }));
                          }}
                          onBlur={commitTableDescriptionInstant}
                          onKeyDown={(event) => {
                            if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && !event.nativeEvent.isComposing) {
                              event.preventDefault();
                              commitTableDescriptionInstant();
                            }
                          }}
                        />
                        <p className="text-[11px] leading-4 text-muted-foreground">
                          {wt("TableDescriptionGuide")}
                        </p>
                      </div>

                      <div className="grid min-w-0 gap-1.5">
                        <span className="text-sm font-medium text-foreground">{wt("TableTagsLabel")}</span>
                        <div className="flex min-w-0 flex-wrap items-center gap-1.5 rounded-control border border-border-subtle bg-background px-2.5 py-2">
                          {nodeTags.map((tag) => (
                            <NodeTagPill
                              key={tag}
                              tag={tag}
                              onRemove={
                                !tools.busy && !readOnly(table.path)
                                  ? () => {
                                      const nextTags = nodeTags.filter((item) => item !== tag);
                                      setNodeTags(nextTags);
                                      enqueueWorkspaceNodeMetaUpdate(
                                        { nodeID: table.id },
                                        { tags: nextTags },
                                        {
                                          onSettled: (updated, isLatest) => {
                                            if (!isLatest) return;
                                            setNodeTags(updated.tags ?? nextTags);
                                            if (queryClient) {
                                              void queryClient.invalidateQueries({ queryKey: workspaceKeys.summary() });
                                              void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
                                              void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
                                              void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
                                            }
                                          },
                                          onError: (err) => toast.error(errorMessage(err)),
                                        },
                                      );
                                    }
                                  : undefined
                              }
                            />
                          ))}
                          {!readOnly(table.path) && (
                            <NodeTagPopover
                              nodeID={table.id}
                              nodePath={table.path}
                              tags={nodeTags}
                              readOnly={tools.busy}
                              onSaved={setNodeTags}
                              trigger={
                                <button
                                  type="button"
                                  data-table-tags-trigger=""
                                  aria-label={shellText("LibraryEditTags")}
                                  disabled={tools.busy}
                                  className="inline-flex h-6 items-center gap-1 rounded-pill border border-dashed border-border px-2 text-xs text-muted-foreground transition-colors hover:border-border-subtle hover:bg-hover hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
                                >
                                  <Plus className="size-3" aria-hidden />
                                  <span>{shellText("LibraryNoTags")}</span>
                                </button>
                              }
                            />
                          )}
                        </div>
                      </div>

                      <div className="grid min-w-0 gap-1.5">
                        <Field
                          label={
                            <span className="inline-flex items-center gap-1.5">
                              <span>{wt("Primary")}</span>
                              {selectedPrimaryField && (
                                <span className="inline-flex items-center gap-1 rounded-pill bg-muted px-2 py-0.5 text-[11px] font-normal text-muted-foreground">
                                  <FieldIcon kind={selectedPrimaryField.kind} primary className="size-3" />
                                  {tableFieldTerm(selectedPrimaryField.kind)}
                                </span>
                              )}
                            </span>
                          }
                        >
                          {({ id }) => (
                            <TableSelect
                              id={id}
                              aria-label={wt("Primary")}
                              value={effectivePrimary ?? ""}
                              disabled={tools.busy}
                              searchable
                              options={[
                                { value: "", label: wt("NoPrimary") },
                                ...table.fields
                                  .filter((field) => primaryEligible(field.kind, field.config))
                                  .map((field) => ({
                                    value: field.id,
                                    label: field.name,
                                    icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                                  })),
                              ]}
                              onChange={(nextValue) => {
                                const nextPrimary = nextValue || null;
                                setPrimary(nextPrimary);
                                setDirty((prev) => ({ ...prev, primary: nextPrimary !== table.primary }));
                              }}
                            />
                          )}
                        </Field>
                        <p className="text-[11px] leading-4 text-muted-foreground">
                          {wt("TablePrimaryGuide")}
                        </p>
                      </div>

                      <div className="grid min-w-0 gap-2">
                        <span className="text-sm font-medium text-foreground">{wt("TableLocationLabel")}</span>
                        <div className="flex min-w-0 items-center justify-between gap-2 rounded-control border border-border-subtle bg-sidebar/40 px-3 py-2">
                          <div className="flex min-w-0 flex-1 items-start gap-2">
                            <Folder className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" />
                            <span
                              className="min-w-0 break-all font-mono text-xs text-foreground"
                              title={table.path}
                            >
                              {folderLocation}
                            </span>
                          </div>
                          <Button
                            type="button"
                            size="sm"
                            variant="outline"
                            disabled={tools.busy || moveBusy}
                            onClick={() => setMoveOpen((open) => !open)}
                          >
                            {shellText("Move")}
                          </Button>
                        </div>

                        {moveOpen && (
                          <div
                            data-inline-move-panel=""
                            className="grid min-w-0 gap-2.5 rounded-control border border-border-subtle bg-background p-3"
                          >
                            <TableSelect
                              aria-label={wt("TableLocationLabel")}
                              size="sm"
                              searchable
                              disabled={moveLoading || moveBusy || moveDirectories.length === 0}
                              placeholder={wt("TableMoveTargetPlaceholder")}
                              value={moveTargetPath}
                              options={moveDirectories.map((dir) => ({
                                value: dir.path ?? "/",
                                label: dir.path === "/" ? wt("TableMoveRootLabel") : (dir.path ?? "/"),
                                icon: <Folder className="size-3.5 text-muted-foreground" />,
                              }))}
                              onChange={setMoveTargetPath}
                            />
                            {moveError && (
                              <p role="alert" className="text-xs text-destructive">
                                {moveError}
                              </p>
                            )}
                            <div className="flex items-center justify-end gap-2">
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                disabled={moveBusy}
                                onClick={() => setMoveOpen(false)}
                              >
                                {wt("Cancel")}
                              </Button>
                              <Button
                                type="button"
                                size="sm"
                                disabled={moveLoading || moveBusy || !moveTargetPath}
                                onClick={() => void handleInlineMoveTable()}
                              >
                                {shellText("Move")}
                              </Button>
                            </div>
                          </div>
                        )}
                      </div>
                    </div>

                    <aside
                      data-agent-schema-preview=""
                      aria-label={wt("TableAgentSchemaPreview")}
                      className="grid min-w-0 gap-3 overflow-hidden rounded-card border border-border-subtle bg-sidebar/60 p-4 text-xs"
                    >
                      <div className="flex min-w-0 items-start justify-between gap-2">
                        <div className="grid min-w-0 gap-0.5">
                          <span className="text-xs font-semibold text-foreground">
                            {wt("TableAgentSchemaPreview")}
                          </span>
                          <span className="text-[11px] text-muted-foreground">
                            {wt("TableAgentSchemaHint")}
                          </span>
                        </div>
                        <div className="flex shrink-0 items-center gap-1 font-mono text-[10px] tabular-nums text-muted-foreground">
                          <span className="rounded-pill border border-border-subtle bg-background px-1.5 py-0.5">
                            {formatMessage(wt("AgentSchemaTokenEstimate"), { tokens: previewTokens })}
                          </span>
                          <span className="rounded-pill border border-border-subtle bg-background px-1.5 py-0.5">
                            {formatMessage(wt("AgentSchemaSizeEstimate"), { kb: previewKB })}
                          </span>
                        </div>
                      </div>

                      <div className="min-w-0 overflow-hidden rounded-control border border-border-subtle bg-background">
                        <div className="border-b border-border-subtle px-3 py-2">
                          <div className="truncate font-mono text-[11px] font-semibold text-foreground">
                            {effectiveName}
                          </div>
                          <div
                            className="mt-0.5 break-all font-mono text-[10px] leading-4 text-muted-foreground"
                            title={table.path}
                          >
                            {table.path}
                          </div>
                          {effectiveDescription.trim() && (
                            <p
                              data-agent-schema-description=""
                              className="mt-1.5 break-words whitespace-pre-wrap text-[11px] leading-4 text-muted-foreground"
                            >
                              {effectiveDescription.trim()}
                            </p>
                          )}
                        </div>
                        <pre
                          data-agent-schema-text=""
                          className="max-h-[340px] min-w-0 overflow-auto p-3 font-mono text-[11px] leading-[1.55] break-words whitespace-pre-wrap text-foreground"
                        >
                          {renderedSchemaText}
                        </pre>
                      </div>

                      {missingDescFields.length > 0 && (
                        <div
                          data-agent-missing-desc-banner=""
                          className="flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-control border border-warning/40 bg-warning-soft px-3 py-2 text-[11px]"
                        >
                          <span className="min-w-0 font-medium text-foreground">
                            {formatMessage(wt("AgentSchemaMissingDesc"), { count: missingDescFields.length })}
                          </span>
                          <button
                            type="button"
                            onClick={jumpToMissingDescriptions}
                            className="shrink-0 font-semibold text-primary hover:underline"
                          >
                            {wt("AgentSchemaFillMissing")}
                          </button>
                        </div>
                      )}

                      <div className="grid gap-1.5 border-t border-border-subtle pt-2.5 text-[11px]">
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-muted-foreground">{wt("SettingsTabFields")}</span>
                          <span className="font-mono font-medium tabular-nums text-foreground">{table.fields.length}</span>
                        </div>
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-muted-foreground">{wt("SettingsTabViews")}</span>
                          <span className="font-mono font-medium tabular-nums text-foreground">{table.views.length}</span>
                        </div>
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-muted-foreground">{wt("FullText")}</span>
                          <span className="font-mono font-medium tabular-nums text-foreground">{effectiveFullText.length}</span>
                        </div>
                      </div>
                    </aside>
                  </div>
                </div>
              )}

              {tab === "fields" && (
                <div
                  role="tabpanel"
                  id="table-settings-panel-fields"
                  aria-labelledby="table-settings-tab-fields"
                  className={cn(
                    "grid h-full min-h-0 grid-cols-1 overflow-hidden",
                    showFieldInspector && "@min-[720px]/settings-main:grid-cols-[minmax(0,1fr)_380px]",
                  )}
                >
                  <div
                    className={cn(
                      "flex min-h-0 min-w-0 flex-col overflow-hidden border-border-subtle",
                      showFieldInspector && "@min-[720px]/settings-main:border-r",
                      mobileFieldDetailOpen && showFieldInspector && "hidden @min-[720px]/settings-main:flex",
                    )}
                  >
                    <div className="flex shrink-0 flex-wrap items-center gap-2 border-b border-border-subtle px-4 py-2.5">
                      <div className="relative min-w-[160px] flex-1">
                        <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                        <Input
                          aria-label={wt("SearchFields")}
                          placeholder={wt("SearchFields")}
                          value={fieldQuery}
                          className="h-8 pl-8 text-xs"
                          onChange={(event) => setFieldQuery(event.target.value)}
                        />
                      </div>
                      <button
                        type="button"
                        data-missing-desc-filter=""
                        aria-pressed={onlyMissingDesc}
                        onClick={() => setOnlyMissingDesc((current) => !current)}
                        className={cn(
                          "inline-flex h-8 shrink-0 items-center gap-1.5 rounded-control border px-2.5 text-xs font-medium tabular-nums transition-colors",
                          onlyMissingDesc
                            ? "border-primary/50 bg-primary/10 text-primary"
                            : "border-border-subtle bg-background text-muted-foreground hover:bg-hover hover:text-foreground",
                        )}
                      >
                        <span>{formatMessage(wt("FieldsMissingDescFilter"), { count: missingDescFields.length })}</span>
                      </button>
                      <NewFieldPopover
                        table={table}
                        tools={tools}
                        keepPanel
                        trigger={
                          <Button
                            type="button"
                            size="sm"
                            variant="outline"
                            aria-label={wt("NewField")}
                            disabled={tools.busy}
                            className="h-8 shrink-0 gap-1 text-xs"
                          >
                            <Plus className="size-3.5" />
                            <span>{wt("NewField")}</span>
                          </Button>
                        }
                      />
                    </div>

                    <div className="min-h-0 flex-1 overflow-y-auto p-2">
                      <div className="grid gap-1">
                        {filteredFields.map((field) => {
                          const active = showFieldInspector && selectedField?.id === field.id;
                          const isFullText = effectiveFullText.includes(field.id);
                          const explicitTextDisplay =
                            field.kind === "text" &&
                            (field.config.display === "long" || field.config.display === "short")
                              ? field.config.display
                              : undefined;
                          return (
                            <button
                              key={field.id}
                              type="button"
                              data-field-row={field.id}
                              aria-current={active ? "true" : undefined}
                              aria-label={`${wt("EditProperty")} ${field.name}`}
                              onClick={() => {
                                setSelectedFieldID(field.id);
                                setInspectorOpen(true);
                                setMobileFieldDetailOpen(true);
                              }}
                              className={cn(
                                "grid w-full min-w-0 gap-0.5 rounded-control border px-3 py-2 text-left transition-colors",
                                active
                                  ? "sidebar-active border-primary/30 text-foreground"
                                  : "border-transparent text-foreground/90 hover:bg-hover",
                              )}
                            >
                              <div className="flex min-w-0 items-center gap-2">
                                <FieldIcon
                                  kind={field.kind}
                                  primary={field.id === table.primary}
                                  className="size-3.5 shrink-0 text-muted-foreground"
                                />
                                <span className="min-w-0 truncate text-xs font-medium text-foreground">
                                  {field.name}
                                </span>
                                {field.id === table.primary && (
                                  <span className="shrink-0 rounded-pill bg-primary/10 px-1.5 py-0.5 text-[10px] font-medium text-primary">
                                    {wt("PrimaryBadge")}
                                  </span>
                                )}
                                {explicitTextDisplay && (
                                  <span className="shrink-0 rounded-pill bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                                    {wt(
                                      explicitTextDisplay === "long"
                                        ? "TextDisplayLongBadge"
                                        : "TextDisplayShortBadge",
                                    )}
                                  </span>
                                )}
                                {isFullText && (
                                  <Search
                                    aria-label={wt("FullText")}
                                    className="size-3 shrink-0 text-muted-foreground"
                                  />
                                )}
                                <span className="ml-auto shrink-0 text-[11px] text-faint">
                                  {tableFieldTerm(field.kind)}
                                </span>
                              </div>
                              <p
                                className={cn(
                                  "min-w-0 truncate pl-5.5 text-[11px]",
                                  field.description.trim()
                                    ? "text-muted-foreground"
                                    : "text-faint italic",
                                )}
                              >
                                {field.description.trim() || wt("FieldNoDescription")}
                              </p>
                            </button>
                          );
                        })}
                        {filteredFields.length === 0 && (
                          <p className="px-2 py-8 text-center text-xs text-muted-foreground">{wt("NoMatches")}</p>
                        )}
                      </div>
                    </div>
                  </div>

                  {showFieldInspector && selectedField && (
                    <div
                      data-field-inspector=""
                      className={cn(
                        "flex min-h-0 min-w-0 flex-col overflow-hidden bg-background",
                        !mobileFieldDetailOpen && "hidden @min-[720px]/settings-main:flex",
                      )}
                    >
                      <div className="flex h-11 shrink-0 items-center justify-between gap-2 border-b border-border-subtle px-4">
                        <div className="flex min-w-0 items-center gap-2">
                          <Button
                            type="button"
                            size="icon-sm"
                            variant="ghost"
                            aria-label={wt("SettingsTabFields")}
                            className="-ml-1.5 @min-[720px]/settings-main:hidden"
                            onClick={() => setMobileFieldDetailOpen(false)}
                          >
                            <ArrowLeft className="size-3.5" />
                          </Button>
                          <FieldIcon
                            kind={selectedField.kind}
                            primary={selectedField.id === table.primary}
                            className="size-3.5 shrink-0 text-muted-foreground"
                          />
                          <span className="min-w-0 truncate text-xs font-semibold text-foreground">
                            {selectedField.name}
                          </span>
                          {selectedField.id === table.primary && (
                            <span className="shrink-0 rounded-pill bg-primary/10 px-1.5 py-0.5 text-[10px] font-medium text-primary">
                              {wt("PrimaryBadge")}
                            </span>
                          )}
                        </div>
                        <Button
                          type="button"
                          size="icon-sm"
                          variant="ghost"
                          aria-label={wt("FieldInspectorClose")}
                          onClick={() => {
                            setInspectorOpen(false);
                            setMobileFieldDetailOpen(false);
                          }}
                        >
                          <X className="size-3.5" />
                        </Button>
                      </div>

                      <div className="min-h-0 flex-1 overflow-y-auto p-4">
                        <FieldConfigForm
                          key={selectedField.id}
                          table={table}
                          view={view}
                          field={selectedField}
                          tools={tools}
                          rowsKey={rowsKey}
                          inline
                          saveQueue={saveQueue}
                          onShowUndo={showUndoControl}
                          onInlineConfirmChange={setFieldInlineConfirmOpen}
                          escapeSignal={escapeSignal}
                          onNavigateToSearchIndex={() => setTab("advanced")}
                          onDeleted={() => {
                            const nextField = table.fields.find((field) => field.id !== selectedField.id);
                            setSelectedFieldID(nextField?.id);
                            setInspectorOpen(Boolean(nextField));
                            setMobileFieldDetailOpen(false);
                          }}
                        />
                      </div>
                    </div>
                  )}
                </div>
              )}

              {tab === "views" && (
                <div
                  role="tabpanel"
                  id="table-settings-panel-views"
                  aria-labelledby="table-settings-tab-views"
                  className="grid gap-4 p-5"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div>
                      <h3 className="text-sm font-semibold text-foreground">
                        {formatMessage(wt("SettingsViewCount"), { count: table.views.length })}
                      </h3>
                      <p className="mt-0.5 text-xs text-muted-foreground">{wt("SettingsManageInToolbar")}</p>
                    </div>
                    {view && (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={tools.busy || !canSyncOrderToView}
                        onClick={() => tools.patchView({ fieldOrder: defaultFieldOrder }, view, { keepPanel: true })}
                      >
                        {wt("SyncFieldOrderToView")}
                      </Button>
                    )}
                  </div>

                  <div className="grid divide-y divide-border-subtle rounded-card border border-border-subtle">
                    {table.views.map((summary) => {
                      const summaryLayout =
                        summary.id === view?.view.id
                          ? view.view.layout
                          : summary.id === table.defaultView.view.id
                            ? table.defaultView.view.layout
                            : viewLayoutsByID[summary.id];
                      const LayoutIcon = viewLayoutIcon(summaryLayout);
                      const isRenaming = renamingViewID === summary.id;
                      const isDeleting = deletingViewID === summary.id;
                      const isCurrentView = view?.view.id === summary.id;
                      return (
                        <div key={summary.id} data-settings-view-layout={summaryLayout ?? "table"} className="grid gap-2 px-3.5 py-2.5">
                          <div className="flex items-center gap-2.5">
                            <LayoutIcon className="size-4 shrink-0 text-muted-foreground" />
                            <div className="min-w-0 flex-1">
                              {isRenaming ? (
                                <Input
                                  aria-label={`${wt("Rename")} ${summary.name}`}
                                  value={renamingViewName}
                                  autoFocus
                                  disabled={viewActionBusy}
                                  className="h-7 max-w-[260px] text-xs"
                                  onChange={(event) => setRenamingViewName(event.target.value)}
                                  onBlur={() => void handleRenameView(summary)}
                                  onKeyDown={(event) => {
                                    if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                                      event.preventDefault();
                                      void handleRenameView(summary);
                                    } else if (event.key === "Escape") {
                                      event.stopPropagation();
                                      setRenamingViewID(undefined);
                                    }
                                  }}
                                />
                              ) : (
                                <div className="flex items-center gap-1.5">
                                  <span className="truncate text-sm font-medium text-foreground">{summary.name}</span>
                                  {summary.isDefault && (
                                    <span className="rounded-pill bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                                      {wt("DashboardViewDefault")}
                                    </span>
                                  )}
                                </div>
                              )}
                            </div>
                            <Button
                              type="button"
                              size="icon-sm"
                              variant="ghost"
                              aria-label={`${wt("Rename")} ${summary.name}`}
                              disabled={tools.busy || viewActionBusy}
                              onClick={() => {
                                setDeletingViewID(undefined);
                                setRenamingViewID(summary.id);
                                setRenamingViewName(summary.name);
                              }}
                            >
                              <SquarePen className="size-3.5" />
                            </Button>
                            {isCurrentView && view && (
                              <Button
                                type="button"
                                size="icon-sm"
                                variant="ghost"
                                aria-label={`${wt("Duplicate")} ${summary.name}`}
                                disabled={tools.busy || viewActionBusy}
                                onClick={() => tools.createView(undefined, true, view)}
                              >
                                <Copy className="size-3.5" />
                              </Button>
                            )}
                            {table.views.length >= 2 && (
                              <Button
                                type="button"
                                size="icon-sm"
                                variant={isDeleting ? "secondary" : "ghost"}
                                aria-label={`${wt("Delete")} ${summary.name}`}
                                disabled={tools.busy || viewActionBusy}
                                onClick={() => setDeletingViewID(isDeleting ? undefined : summary.id)}
                              >
                                <Trash2 className="size-3.5 text-destructive" />
                              </Button>
                            )}
                          </div>

                          {isDeleting && (
                            <div className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-destructive/40 bg-destructive/5 px-3 py-2 text-xs">
                              <span className="text-destructive">{wt("DeleteView")}</span>
                              <div className="flex items-center gap-1.5">
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="outline"
                                  onClick={() => setDeletingViewID(undefined)}
                                >
                                  {wt("Cancel")}
                                </Button>
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="destructive"
                                  disabled={viewActionBusy}
                                  onClick={() => void handleInlineDeleteView(summary)}
                                >
                                  {wt("Delete")}
                                </Button>
                              </div>
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                </div>
              )}

              {tab === "advanced" && (
                <div
                  role="tabpanel"
                  id="table-settings-panel-advanced"
                  aria-labelledby="table-settings-tab-advanced"
                  className="grid gap-5 p-5"
                >
                  <fieldset className="grid gap-2 rounded-card border border-border-subtle p-4">
                    <legend className="px-1 text-sm font-medium">{wt("FullText")}</legend>
                    <div className="grid gap-1">
                      {table.fields
                        .filter((field) => field.fullTextEligible)
                        .map((field) => {
                          const checked = effectiveFullText.includes(field.id);
                          return (
                            <label
                              key={field.id}
                              className="flex items-center justify-between gap-2 rounded-control px-2 py-1.5 text-sm hover:bg-hover/50"
                            >
                              <span className="flex min-w-0 items-center gap-2 truncate">
                                <FieldIcon kind={field.kind} className="size-3.5 shrink-0 text-muted-foreground" />
                                <span className="truncate">{field.name}</span>
                              </span>
                              <Switch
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

                  <fieldset className="grid gap-3 rounded-card border border-border-subtle p-4">
                    <legend className="px-1 text-sm font-medium">{wt("Indexes")}</legend>
                    {effectiveIndexes.map((entry, index) => {
                      const edit = (patch: Partial<typeof entry>) =>
                        updateIndexes(effectiveIndexes.map((item, at) => (at === index ? { ...item, ...patch } : item)));
                      const availableFields = table.fields.filter(
                        (field) => (field.orderedIndex || field.membershipIndex) && !entry.fields.includes(field.id),
                      );
                      return (
                        <div key={index} className="grid gap-2.5 rounded-control border border-border-subtle bg-muted/20 p-3">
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
                          {entry.fields.length > 0 && (
                            <div className="flex flex-wrap gap-1.5">
                              {entry.fields.map((fid) => (
                                <span
                                  key={fid}
                                  className="inline-flex items-center gap-1 rounded-control border border-border-subtle bg-background px-2 py-0.5 text-xs"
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
                          )}
                          {availableFields.length > 0 && (
                            <TableSelect
                              aria-label={wt("Fields")}
                              size="sm"
                              value=""
                              placeholder={wt("Add")}
                              searchable
                              options={availableFields.map((field) => ({
                                value: field.id,
                                label: field.name,
                                icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                              }))}
                              onChange={(nextFieldID) => {
                                if (!nextFieldID) return;
                                edit({ fields: [...entry.fields, nextFieldID] });
                              }}
                            />
                          )}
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
                    className="grid gap-2 rounded-card border border-border-subtle bg-sidebar/50 p-4"
                  >
                    <div className="flex items-center gap-1.5 text-sm font-medium">
                      <Database className="size-4 text-muted-foreground" />
                      <span>{wt("AutoIndexes")}</span>
                    </div>
                    <p className="text-xs text-muted-foreground">{wt("AutoIndexesHint")}</p>
                    {table.autoIndexes && table.autoIndexes.length > 0 ? (
                      <div className="grid divide-y divide-border-subtle rounded-control border border-border-subtle bg-background">
                        {table.autoIndexes.map((idx) => {
                          const fld = fieldByID.get(idx.fieldID);
                          return (
                            <div key={idx.name} className="flex items-center justify-between gap-2 px-3 py-2 text-xs">
                              <div className="min-w-0">
                                <div className="font-medium text-foreground">{fld?.name ?? idx.fieldID}</div>
                                <div className="truncate font-mono text-[11px] text-muted-foreground">{idx.name}</div>
                              </div>
                              <div className="flex shrink-0 items-center gap-2">
                                <span className="rounded-pill bg-muted px-2 py-0.5 text-[11px] font-medium">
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

            {hasExplicitChanges && (
              <div
                role="region"
                aria-label={wt("SettingsUnappliedChanges")}
                className="flex shrink-0 items-center justify-between gap-3 border-t border-border-subtle bg-sidebar/80 px-5 py-2.5"
              >
                <span className="text-xs font-medium text-foreground">{wt("SettingsUnappliedChanges")}</span>
                <div className="flex items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={tools.busy || pendingQueueCount > 0}
                    onClick={discardExplicitChanges}
                  >
                    {wt("SettingsDiscardChanges")}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    disabled={tools.busy || pendingQueueCount > 0}
                    onClick={applyExplicitChanges}
                  >
                    {wt("SettingsApplyChanges")}
                  </Button>
                </div>
              </div>
            )}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}
