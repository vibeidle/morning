import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, client, errorMessage } from "@/lib/api";
import { requestID } from "@/lib/workspace";
import { cellText, rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { exactNumber, sameCell, type FieldInfo, type Row, type Table } from "@/lib/workspace-rows";
import { tableText as wt } from "@/locales/workspace";
import { dateValue } from "./date";
import type { Cell, GridState } from "./machine";
import { matchTableSkeletonQuery, tableKeys } from "./window";
import type { PendingCell, useCellWrites } from "./writes";

export type InsertDraft = {
  field: FieldInfo;
  original: unknown;
  value: unknown;
  text: string;
};

export type OptimisticInsert = {
  id: string;
  temporaryID: string;
  row: Row;
  anchor?: string;
  before: boolean;
  end?: "edit" | "peek";
  titleFieldID: string;
  body: {
    rows: Row["values"][];
    ifDefinitionETag: string;
    position?: { before: string } | { after: string };
  };
  settled?: boolean;
  failed?: string;
  failedCode?: string;
  retrying?: boolean;
  draft?: InsertDraft;
};

export type InsertGridBridge = {
  isEditingRow: (rowID: string) => boolean;
  stashLiveEdit: (rowID: string) => void;
  commitLiveEditForRetry: (rowID: string) => void;
  onReplaceRow: (from: string, to: string) => void;
  onInsertedRow: (row: Row, item: OptimisticInsert) => void;
  writeDraft: (change: { rowID: string; field: FieldInfo; original: unknown; value: unknown; draft: string }) => void | Promise<unknown>;
  onClearWriteFocus: (rowID: string) => void;
  onSetWriteFocus: (focus: Cell & { requestID?: string }) => void;
  onInsertMessage: (message: string | { code: string; message?: string }) => void;
  onInsertErrorKey: (key: "WriteFailed") => void;
};

const emptyOptimisticRows: OptimisticInsert[] = [];
const textValue = (value: unknown) => value == null ? "" : cellText(value);

export function buildInsertDraft(edit: NonNullable<GridState["editing"]>, fields: FieldInfo[]): InsertDraft | undefined {
  const field = fields.find(item => item.id === edit.cell.fieldID);
  if (!field) return undefined;
  let value: unknown = edit.value;
  if (field.kind === "number") {
    if (!edit.value.trim()) value = undefined;
    else {
      try { value = exactNumber(edit.value, field.config.format === "integer"); }
      catch { value = edit.value; }
    }
  } else if (field.kind === "date") {
    try { value = dateValue(field, edit.value, edit.time ?? "", edit.original); }
    catch { value = edit.value; }
  } else if (!edit.value) value = undefined;
  return { field, original: edit.original, value, text: edit.value };
}

export function useOptimisticInserts(tableID: string, writes: ReturnType<typeof useCellWrites>) {
  const cache = useQueryClient();
  const [state, setState] = useState<{ tableID: string; rows: OptimisticInsert[] }>(() => ({ tableID, rows: [] }));
  const optimisticRows = state.tableID === tableID ? state.rows : emptyOptimisticRows;
  const rowsRef = useRef(optimisticRows);
  rowsRef.current = optimisticRows;
  const tableIDRef = useRef(tableID);
  tableIDRef.current = tableID;
  const writesRef = useRef(writes);
  writesRef.current = writes;
  const insertions = useRef(new Map<string, Promise<string>>());
  const insertedIDs = useRef(new Map<string, string>());
  const pendingInsertDrafts = useRef(new Map<string, InsertDraft>());
  const inFlightEndInserts = useRef(0);
  const revealNewRow = useRef<string>(undefined);
  const bridgeRef = useRef<InsertGridBridge | undefined>(undefined);

  useEffect(() => {
    insertions.current.clear();
    insertedIDs.current.clear();
    pendingInsertDrafts.current.clear();
    inFlightEndInserts.current = 0;
    revealNewRow.current = undefined;
  }, [tableID]);

  const updateRows = useCallback((targetTableID: string, updater: (current: OptimisticInsert[]) => OptimisticInsert[]) => {
    setState(current => {
      if (tableIDRef.current !== targetTableID) return current;
      const base = current.tableID === targetTableID ? current.rows : emptyOptimisticRows;
      const next = updater(base);
      return next === base && current.tableID === targetTableID ? current : { tableID: targetTableID, rows: next };
    });
  }, []);

  const bindGrid = useCallback((bridge: InsertGridBridge | undefined) => {
    bridgeRef.current = bridge;
  }, []);

  const byRow = useMemo(() => new Map(optimisticRows.map(item => [item.row.rowID, item])), [optimisticRows]);
  const failedInserts = useMemo(() => optimisticRows.filter(item => !!item.failed), [optimisticRows]);
  const hasFailed = failedInserts.length > 0;
  const hasInFlight = optimisticRows.some(item => (!item.settled && !item.failed) || !!item.retrying);
  const activeCount = optimisticRows.filter(item => (!item.settled && !item.failed) || !!item.retrying).length;
  const failedCount = failedInserts.length;

  const resolveRowID = useCallback((rowID: string) => insertedIDs.current.get(rowID) ?? rowID, []);

  const pendingCell = useCallback((rowID: string, fieldID: string, titleID?: string): PendingCell | undefined => {
    const item = byRow.get(rowID);
    const targetFieldID = titleID ?? item?.titleFieldID;
    if (!item || !targetFieldID || fieldID !== targetFieldID || (!item.failed && !item.retrying)) return undefined;
    return {
      requestID: item.id,
      value: item.draft?.text ?? textValue(item.row.values[targetFieldID]),
      rawValue: item.draft ? item.draft.value : item.row.values[targetFieldID],
      original: "",
      code: item.failedCode,
      error: item.failed,
      state: item.retrying ? "writing" : "unknown",
    };
  }, [byRow]);

  const stashDraft = useCallback((edit: GridState["editing"] | undefined, fields: FieldInfo[]) => {
    if (!edit || !edit.cell.rowID.startsWith("pending-")) return;
    const temporaryID = edit.cell.rowID;
    const draft = buildInsertDraft(edit, fields);
    if (!draft) return;
    pendingInsertDrafts.current.set(temporaryID, draft);
    updateRows(tableIDRef.current, current => current.map(item => item.temporaryID === temporaryID ? {
      ...item,
      draft,
      row: {
        ...item.row,
        values: draft.value === undefined
          ? Object.fromEntries(Object.entries(item.row.values).filter(([k]) => k !== draft.field.id))
          : { ...item.row.values, [draft.field.id]: draft.value },
      },
    } : item));
  }, [updateRows]);

  const commitDraft = useCallback((temporaryID: string, draft: InsertDraft) => {
    pendingInsertDrafts.current.set(temporaryID, draft);
    updateRows(tableIDRef.current, current => current.map(item => item.temporaryID === temporaryID ? {
      ...item,
      draft,
      row: {
        ...item.row,
        values: draft.value === undefined
          ? Object.fromEntries(Object.entries(item.row.values).filter(([k]) => k !== draft.field.id))
          : { ...item.row.values, [draft.field.id]: draft.value },
      },
    } : item));
  }, [updateRows]);

  const clearDraftField = useCallback((temporaryID: string, fieldID: string) => {
    pendingInsertDrafts.current.delete(temporaryID);
    updateRows(tableIDRef.current, current => current.map(item => item.temporaryID === temporaryID ? {
      ...item,
      draft: undefined,
      row: { ...item.row, values: Object.fromEntries(Object.entries(item.row.values).filter(([k]) => k !== fieldID)) },
    } : item));
  }, [updateRows]);

  const sendInsert = useCallback((targetTableID: string, item: OptimisticInsert, waitAnchor?: Promise<string | undefined>) => {
    const { id, temporaryID, end } = item;
    if (end) inFlightEndInserts.current++;
    const pending = (async () => {
      let serverCode: string | undefined;
      let serverMessage: string | undefined;
      try {
        let body = item.body;
        if (waitAnchor) {
          const resolvedAnchor = await waitAnchor;
          if (resolvedAnchor) {
            body = { ...body, position: item.before ? { before: resolvedAnchor } : { after: resolvedAnchor } };
            updateRows(targetTableID, current => current.map(entry => entry.temporaryID === temporaryID ? { ...entry, anchor: resolvedAnchor, body } : entry));
          }
        }
        const receipt = await unwrapWorkspace<{ status: string; items?: { rowID?: string; etag?: string }[]; error?: { code?: string; message?: string } }>(client.POST("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: targetTableID } },
          headers: { "Idempotency-Key": id },
          body,
        }));
        const created = receipt.items?.[0], newID = created?.rowID;
        if (receipt.status !== "committed" || receipt.items?.length !== 1 || !newID) {
          serverCode = receipt.error?.code;
          serverMessage = receipt.error?.message;
          throw new Error(serverMessage || wt("WriteFailed"));
        }
        if (tableIDRef.current !== targetTableID) return newID;
        if (revealNewRow.current === temporaryID) revealNewRow.current = newID;
        const insertedRow: Row = { rowID: newID, etag: created.etag ?? "", values: {} };
        const bridge = bridgeRef.current;
        bridge?.onInsertedRow(insertedRow, item);
        const stillEditingThisRow = bridge?.isEditingRow(temporaryID) ?? false;
        insertedIDs.current.set(temporaryID, newID);
        bridge?.onReplaceRow(temporaryID, newID);
        const savedDraft = pendingInsertDrafts.current.get(temporaryID) ?? item.draft;
        pendingInsertDrafts.current.delete(temporaryID);
        if (!stillEditingThisRow && savedDraft && !sameCell(savedDraft.value, savedDraft.original)) {
          const change = { rowID: newID, field: savedDraft.field, original: savedDraft.original, value: savedDraft.value, draft: savedDraft.text };
          if (bridge) void bridge.writeDraft(change);
          else writesRef.current.write(item.body.ifDefinitionETag, [change], undefined, true);
        }
        bridge?.onClearWriteFocus(temporaryID);
        updateRows(targetTableID, current => end
          ? current.filter(entry => entry.temporaryID !== temporaryID)
          : current.map(entry => entry.temporaryID === temporaryID ? { ...entry, row: insertedRow, failed: undefined, failedCode: undefined, retrying: false, draft: undefined } : entry));
        await Promise.all([
          cache.invalidateQueries({
            queryKey: tableKeys.all(targetTableID),
            predicate: query => !!matchTableSkeletonQuery(query.queryKey),
          }),
          cache.invalidateQueries({ queryKey: tableKeys.statsPrefix(targetTableID) }),
          cache.invalidateQueries({ queryKey: tableKeys.boardPrefix(targetTableID) }),
          cache.invalidateQueries({ queryKey: tableKeys.timelinePrefix(targetTableID) }),
        ]);
        if (!end) {
          updateRows(targetTableID, current => current.map(entry => entry.row.rowID === newID ? { ...entry, settled: true } : entry));
        }
        return newID;
      } catch (error) {
        const failedCode = serverCode ?? (error instanceof ApiError && error.code.startsWith("workspace.") ? error.code.slice("workspace.".length) : undefined);
        const message = serverMessage || (error instanceof ApiError ? errorMessage(error) : wt("WriteFailed"));
        if (tableIDRef.current !== targetTableID) throw new Error(message);
        const bridge = bridgeRef.current;
        if (end === "peek") {
          bridge?.onInsertMessage(failedCode ? { code: failedCode, message } : message);
        } else {
          if (bridge?.isEditingRow(temporaryID)) {
            bridge.stashLiveEdit(temporaryID);
            bridge.onInsertErrorKey("WriteFailed");
          }
          updateRows(targetTableID, current => current.map(entry => entry.temporaryID === temporaryID ? { ...entry, failed: message, failedCode, retrying: false } : entry));
          bridge?.onSetWriteFocus({ rowID: temporaryID, fieldID: item.titleFieldID, requestID: id });
        }
        throw new Error(message);
      } finally {
        insertions.current.delete(temporaryID);
        if (end) inFlightEndInserts.current = Math.max(0, inFlightEndInserts.current - 1);
      }
    })();
    insertions.current.set(temporaryID, pending);
    void pending.catch(() => {});
  }, [cache, updateRows]);

  const startInsert = useCallback((params: {
    table: Table;
    titleFieldID: string;
    row?: Row;
    before?: boolean;
    end?: "edit" | "peek";
    liveEdit?: GridState["editing"];
  }): OptimisticInsert | undefined => {
    const { table, titleFieldID, row, before = false, end, liveEdit } = params;
    if (end && inFlightEndInserts.current > 0) return undefined;
    stashDraft(liveEdit, table.fields);
    const id = requestID(), temporaryID = `pending-${id}`;
    const fieldValues: Row["values"] = {};
    const resolvedRowID = row ? (insertedIDs.current.get(row.rowID) ?? row.rowID) : undefined;
    const anchorEntry = resolvedRowID?.startsWith("pending-") ? rowsRef.current.find(entry => entry.row.rowID === resolvedRowID) : undefined;
    const anchorPromise = resolvedRowID?.startsWith("pending-") ? insertions.current.get(resolvedRowID)?.catch(() => anchorEntry?.anchor) : undefined;
    const initialAnchor = resolvedRowID?.startsWith("pending-") ? anchorEntry?.anchor : resolvedRowID;
    const body: OptimisticInsert["body"] = {
      rows: [fieldValues],
      ifDefinitionETag: table.definitionETag,
      ...(initialAnchor ? { position: before ? { before: initialAnchor } : { after: initialAnchor } } : {}),
    };
    const item: OptimisticInsert = {
      id,
      temporaryID,
      row: { rowID: temporaryID, etag: "", values: fieldValues },
      anchor: end ? undefined : (resolvedRowID ?? undefined),
      before,
      end,
      titleFieldID,
      body,
    };
    if (end !== "peek") {
      if (end) revealNewRow.current = temporaryID;
      updateRows(table.id, current => [...current, item]);
    }
    sendInsert(table.id, item, anchorPromise);
    return item;
  }, [sendInsert, stashDraft, updateRows]);

  const retry = useCallback((temporaryID: string) => {
    const item = rowsRef.current.find(entry => entry.temporaryID === temporaryID);
    if (!item || !item.failed || item.retrying) return;
    const bridge = bridgeRef.current;
    if (bridge?.isEditingRow(temporaryID)) bridge.commitLiveEditForRetry(temporaryID);
    bridge?.onClearWriteFocus(temporaryID);
    updateRows(tableIDRef.current, current => current.map(entry => entry.temporaryID === temporaryID ? { ...entry, failed: undefined, failedCode: undefined, retrying: true } : entry));
    sendInsert(tableIDRef.current, { ...item, failed: undefined, failedCode: undefined, retrying: true });
  }, [sendInsert, updateRows]);

  const discard = useCallback((temporaryID: string): OptimisticInsert | undefined => {
    const item = rowsRef.current.find(entry => entry.temporaryID === temporaryID);
    pendingInsertDrafts.current.delete(temporaryID);
    updateRows(tableIDRef.current, current => current.filter(entry => entry.temporaryID !== temporaryID));
    bridgeRef.current?.onClearWriteFocus(temporaryID);
    return item;
  }, [updateRows]);

  const discardFailed = useCallback(() => {
    for (const item of rowsRef.current) {
      if (item.failed) pendingInsertDrafts.current.delete(item.temporaryID);
    }
    updateRows(tableIDRef.current, current => current.filter(item => !item.failed));
  }, [updateRows]);

  const pruneSettled = useCallback((finished: Set<string>) => {
    if (!finished.size) return;
    updateRows(tableIDRef.current, current => current.filter(item => !finished.has(item.row.rowID)));
  }, [updateRows]);

  const consumeReveal = useCallback((rows: Row[]) => {
    const id = revealNewRow.current;
    if (!id || !rows.some(row => row.rowID === id)) return false;
    revealNewRow.current = undefined;
    return true;
  }, []);

  return {
    rows: optimisticRows,
    byRow,
    failedInserts,
    hasFailed,
    hasInFlight,
    activeCount,
    failedCount,
    bindGrid,
    resolveRowID,
    pendingCell,
    stashDraft,
    commitDraft,
    clearDraftField,
    startInsert,
    retry,
    discard,
    discardFailed,
    pruneSettled,
    consumeReveal,
  };
}

export type OptimisticInsertsHandle = ReturnType<typeof useOptimisticInserts>;
