import { useCallback, useRef, useState } from "react";
import { useQueryClient, type InfiniteData, type QueryFilters } from "@tanstack/react-query";
import { useTableTools } from "@/components/workspace/definition";
import { ApiError, client } from "@/lib/api";
import { readReceipt, requestID, type Receipt } from "@/lib/workspace";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { readTable, readView, updateRow, type Changes, type ExactChunk, type ExactDetail, type FieldInfo, type Row, type RowsPage, type RowsWindow, type Table, type Update, type View } from "@/lib/workspace-rows";
import { translateWorkspaceError } from "@/locales/errors";
import { LocalizedError } from "@/locales/localized-error";
import { tableText as wt } from "@/locales/workspace";
import { matchTablePeekQuery, matchTableSkeletonQuery, matchTableValuesQuery, tableKeys } from "./window";

export function useDefinitionWrites(
  table: Table | undefined,
  view: View | undefined,
  select: (id: string) => void = () => {},
  onCommit?: (before: Table, item: NonNullable<Receipt["items"]>[number], latest: Table) => void | Promise<void>,
  onDefinitionRefresh?: (latest: Table) => void,
) {
  const cache = useQueryClient();
  return useTableTools(table, view, false, async item => {
    if (!table || !view) return;
    const latest = await readTable(table.id);
    if (item?.action !== "deleteView" || item.viewID !== view.view.id) {
      const latestView = await readView(latest, view.view.id, undefined, false);
      cache.setQueryData(tableKeys.view(table.id, view.view.id, latestView.viewETag), latestView);
    }
    if (item) onDefinitionRefresh?.(latest);
    cache.setQueryData(tableKeys.table(table.id), latest);
    if (item) await onCommit?.(table, item, latest);
    return latest;
  }, select);
}

export type PendingCell = { requestID: string; value: string; rawValue: unknown; original: unknown; current?: unknown; currentMissing?: boolean; error?: string; code?: string; checking?: boolean; state: "writing" | "unknown" | "rejected" | "conflict" };
const key = (rowID: string, fieldID: string) => `${rowID}\u0000${fieldID}`;
type CellChange = { rowID: string; field: FieldInfo; original: unknown; value: unknown; draft: string; createOptions?: boolean };
type CellWrite = { definitionETag: string; changes: CellChange[]; rectangle?: Update[] };
type FailureProblem = { code?: string; message?: string; rowID?: string; current?: unknown; currentMissing?: string[] };
export type WriteFailureInfo = { status?: number; code?: string; message?: string };
export type DeleteTarget = { row: string; etag: string; name: string; checkedETag?: string };
type RowOperation = { requestID: string; state: "writing" | "checking" | "unknown" };
type RowDeletion = RowOperation & { targets: DeleteTarget[]; body: { rows: Pick<DeleteTarget, "row" | "etag">[] }; quarantined?: boolean };
type RowDuplicate = RowOperation & { body: { rows: Row["values"][]; ifDefinitionETag: string; position: { after: string } } };
function receiptError(receipt: Receipt, fallback: () => string) {
  const problem = receipt.error ?? receipt.items.find(item => item.error)?.error;
  return new LocalizedError(
    () => (problem?.code ? translateWorkspaceError(problem.code, problem.message || fallback()) : (problem?.message || fallback())),
    problem?.code || "workspace-receipt-error",
  );
}
function conflictDetails(problem: FailureProblem | undefined) {
  const currentMap = problem?.current && typeof problem.current === "object" && !Array.isArray(problem.current)
    ? problem.current as Record<string, unknown>
    : undefined;
  const hasFieldDetails = (!!currentMap && Object.keys(currentMap).length > 0) || (!!problem?.currentMissing && problem.currentMissing.length > 0);
  return { currentMap, hasFieldDetails };
}
function conflictFocus(changes: CellChange[], problem: FailureProblem | undefined, fallbackRowID?: string) {
  if (problem?.code !== "cell_conflict") return undefined;
  const targetRowID = problem.rowID ?? fallbackRowID;
  const batchRows = new Set(changes.map(change => change.rowID));
  const { currentMap, hasFieldDetails } = conflictDetails(problem);
  const hit = changes.find(change => {
    const rowMatches = targetRowID ? change.rowID === targetRowID : batchRows.size === 1;
    const fieldMatches = hasFieldDetails
      ? (!!currentMap && Object.hasOwn(currentMap, change.field.id)) || !!problem.currentMissing?.includes(change.field.id)
      : true;
    return rowMatches && fieldMatches;
  });
  return hit ? { rowID: hit.rowID, fieldID: hit.field.id } : undefined;
}
function applyFailure(
  current: Record<string, PendingCell>,
  id: string,
  problem: FailureProblem | undefined,
  fallbackError: string,
  fallbackRowID?: string,
) {
  const batchEntries = Object.entries(current).filter(([, cell]) => cell.requestID === id);
  const batchRows = new Set(batchEntries.map(([mapKey]) => mapKey.slice(0, mapKey.indexOf("\u0000"))));
  const targetRowID = problem?.rowID ?? fallbackRowID;
  const { currentMap, hasFieldDetails } = conflictDetails(problem);
  return Object.fromEntries(Object.entries(current).map(([mapKey, cell]) => {
    if (cell.requestID !== id) return [mapKey, cell];
    const separator = mapKey.indexOf("\u0000");
    const rowID = mapKey.slice(0, separator);
    const fieldID = mapKey.slice(separator + 1);
    const hasCurrentField = !!currentMap && Object.hasOwn(currentMap, fieldID);
    const isMissingField = !!problem?.currentMissing?.includes(fieldID);
    const rowMatches = targetRowID ? rowID === targetRowID : batchRows.size === 1;
    const fieldMatches = hasFieldDetails ? hasCurrentField || isMissingField : true;
    const isConflict = problem?.code === "cell_conflict" && rowMatches && fieldMatches;
    return [mapKey, {
      ...cell,
      checking: false,
      state: isConflict ? "conflict" as const : "rejected" as const,
      code: problem?.code,
      error: problem?.message || fallbackError,
      current: isConflict && hasCurrentField ? currentMap[fieldID] : undefined,
      currentMissing: isConflict && isMissingField,
    }];
  }));
}
function committedRow(row: Row, changes: CellChange[], committed?: { etag?: string; values?: Record<string, unknown> }) {
  const values = { ...row.values };
  for (const change of changes) {
    if (change.value === undefined) delete values[change.field.id];
    else values[change.field.id] = committed?.values && Object.hasOwn(committed.values, change.field.id) ? committed.values[change.field.id] : change.value;
  }
  return { ...row, etag: committed?.etag ?? row.etag, values };
}

export function useCellWrites(tableID: string) {
  const cache = useQueryClient();
  const [pending, setPending] = useState<Record<string, PendingCell>>({});
  const [deletion, setDeletion] = useState<RowDeletion>();
  const [duplicate, setDuplicate] = useState<RowDuplicate>();
  const writes = useRef(new Map<string, CellWrite>());
  const ownDefinitionETags = useRef(new Set<string>());
  const failureTargets = useRef(new Map<string, { rowID: string; fieldID: string }>());
  const failureDetails = useRef(new Map<string, WriteFailureInfo>());
  const rowUpdateListeners = useRef(new Set<(update: (row: Row, fields?: string[]) => Row) => void>());
  const peekRows = { queryKey: tableKeys.peekPrefix(tableID) };
  const subscribeRowUpdates = useCallback((listener: (update: (row: Row, fields?: string[]) => Row) => void) => {
    rowUpdateListeners.current.add(listener);
    return () => {
      rowUpdateListeners.current.delete(listener);
    };
  }, []);
  const acknowledgeDefinitionETag = useCallback((etag: string) => {
    ownDefinitionETags.current.add(etag);
  }, []);
  const isOwnDefinitionETag = useCallback((etag: string) => ownDefinitionETags.current.has(etag), []);
  const failureCell = useCallback((id: string) => failureTargets.current.get(id), []);
  const failureInfo = useCallback((id: string) => failureDetails.current.get(id), []);
  async function refreshOwnDefinition() {
    try {
      const latest = await readTable(tableID);
      ownDefinitionETags.current.add(latest.definitionETag);
      cache.setQueryData(tableKeys.table(tableID), latest);
    } catch {
      await cache.invalidateQueries({ queryKey: tableKeys.table(tableID) });
    }
  }
  function pruneWrite(id: string, rowID: string, fieldID: string) {
    const existing = writes.current.get(id);
    if (!existing) return;
    const remainingChanges = existing.changes.filter(change => !(change.rowID === rowID && change.field.id === fieldID));
    if (!remainingChanges.length) {
      writes.current.delete(id);
      failureTargets.current.delete(id);
      failureDetails.current.delete(id);
      return;
    }
    const rectangle = existing.rectangle?.flatMap(update => {
      if (update.row !== rowID) return [update];
      const nextSet = update.set ? Object.fromEntries(Object.entries(update.set).filter(([field]) => field !== fieldID)) : undefined;
      const nextUnset = update.unset?.filter(field => field !== fieldID);
      const nextExpect = update.expect ? Object.fromEntries(Object.entries(update.expect).filter(([field]) => field !== fieldID)) : undefined;
      const nextExpectMissing = update.expectMissing?.filter(field => field !== fieldID);
      const hasWrite = (nextSet && Object.keys(nextSet).length > 0) || (nextUnset && nextUnset.length > 0);
      if (!hasWrite) return [];
      return [{
        row: update.row,
        ...(nextSet && Object.keys(nextSet).length > 0 ? { set: nextSet } : {}),
        ...(nextUnset && nextUnset.length > 0 ? { unset: nextUnset } : {}),
        ...(nextExpect && Object.keys(nextExpect).length > 0 ? { expect: nextExpect } : {}),
        ...(nextExpectMissing && nextExpectMissing.length > 0 ? { expectMissing: nextExpectMissing } : {}),
      }];
    });
    writes.current.set(id, { ...existing, changes: remainingChanges, ...(rectangle ? { rectangle } : {}) });
  }
  function updateRows(update: (row: Row, fields?: string[]) => Row) {
    const tableQueries = { queryKey: tableKeys.all(tableID) };
    for (const [queryKey] of cache.getQueriesData<unknown>(tableQueries)) {
      const values = matchTableValuesQuery(queryKey);
      if (values) cache.setQueryData<ExactChunk>(queryKey, chunk => chunk && ({
        ...chunk, items: chunk.items.map(row => update(row, values.fields)),
      }));
      if (matchTableSkeletonQuery(queryKey)) cache.setQueryData<InfiniteData<RowsPage | RowsWindow>>(queryKey, data => data && ({
        ...data, pages: data.pages.map(page => ({ ...page, items: page.items.map(row => update(row, page.fields.map(field => field.id))) })),
      }));
    }
    cache.setQueriesData<ExactDetail>(peekRows, detail => detail && ({ ...detail, row: update(detail.row) }));
    for (const listener of rowUpdateListeners.current) listener(update);
  }
  async function applyReceipt(changes: CellChange[], receipt: Receipt) {
    const returned = new Map(receipt.items.map(item => [item.rowID, item]));
    const byRow = new Map<string, CellChange[]>();
    for (const change of changes) {
      if (!byRow.has(change.rowID)) byRow.set(change.rowID, []);
      byRow.get(change.rowID)!.push(change);
    }
    const affects: NonNullable<QueryFilters["predicate"]> = ({ queryKey }) => {
      if (matchTableValuesQuery(queryKey) || matchTableSkeletonQuery(queryKey)) return true;
      const peek = matchTablePeekQuery(queryKey);
      return !!peek && byRow.has(peek.rowID);
    };
    const affected = {
      queryKey: tableKeys.all(tableID),
      predicate: affects,
    };
    const interrupted = new Set(cache.getQueryCache().findAll({ ...affected, fetchStatus: "fetching" }));
    await cache.cancelQueries(affected);
    updateRows((row, fields) => {
      const changed = byRow.get(row.rowID);
      return changed ? committedRow(row, fields ? changed.filter(change => fields.includes(change.field.id)) : changed, returned.get(row.rowID)) : row;
    });
    await cache.refetchQueries({ ...affected, type: "active", predicate: query => affects(query) && query.state.data === undefined && (interrupted.has(query) || !!matchTablePeekQuery(query.queryKey)) });
    void cache.invalidateQueries({ queryKey: tableKeys.statsPrefix(tableID) });
    void cache.invalidateQueries({ queryKey: tableKeys.boardPrefix(tableID) });
    void cache.invalidateQueries({ queryKey: tableKeys.timelinePrefix(tableID) });
    void cache.invalidateQueries({ queryKey: tableKeys.calendarPrefix(tableID) });
    void cache.invalidateQueries({ queryKey: tableKeys.ganttPrefix(tableID) });
  }
  function settleDeletion(request: RowDeletion, receipt: Receipt) {
    if (receipt.status === "committed") {
      setDeletion(undefined);
      for (const { row } of request.body.rows) cache.removeQueries({ queryKey: tableKeys.peekRowPrefix(tableID, row) });
      void cache.invalidateQueries({ queryKey: tableKeys.statsPrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.boardPrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.timelinePrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.calendarPrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.ganttPrefix(tableID) });
      return "committed";
    }
    if (receipt.status === "failed") {
      setDeletion(undefined);
      if (receipt.error?.code === "etag_conflict" || receipt.items.some(item => item.error?.code === "etag_conflict")) return "stale";
      throw receiptError(receipt, () => wt("DeleteRowFailed"));
    }
    setDeletion(current => ({ ...request, quarantined: current?.quarantined, state: "unknown" }));
    return "unknown";
  }
  async function sendDeletion(request: RowDeletion, checking = false) {
    setDeletion({ ...request, state: checking ? "checking" : "writing" });
    let receipt: Receipt;
    try {
      receipt = checking ? await readReceipt(request.requestID) : await unwrapWorkspace<Receipt>(client.POST("/api/v1/workspace/tables/{id}/rows/delete", {
        ...rawResponse,
        params: { path: { id: tableID } },
        headers: { "Idempotency-Key": request.requestID },
        body: request.body,
      }));
    } catch (error) {
      if (checking || !(error instanceof ApiError) || error.status >= 500) {
        setDeletion(current => ({ ...request, quarantined: current?.quarantined, state: "unknown" }));
        if (checking) throw error;
        return "unknown";
      }
      setDeletion(undefined);
      if ((error.data as { code?: string } | undefined)?.code === "etag_conflict") return "stale";
      throw error;
    }
    return settleDeletion(request, receipt);
  }
  function deleteRows(targets: DeleteTarget[]) {
    if (!targets.length || targets.length > 100 || deletion || targets.some(({ row }) => Object.keys(pending).some(cell => cell.startsWith(`${row}\u0000`)))) return;
    return sendDeletion({ targets, body: { rows: targets.map(({ row, etag }) => ({ row, etag })) }, requestID: requestID(), state: "writing" });
  }
  function recoverDeletion(checking: boolean) {
    if (deletion?.state !== "unknown" || (!checking && deletion.quarantined)) return;
    return sendDeletion(deletion, checking);
  }
  const quarantineDeletion = useCallback(() => setDeletion(current => current && !current.quarantined ? { ...current, quarantined: true } : current), []);
  async function sendDuplicate(request: RowDuplicate, checking = false) {
    setDuplicate({ ...request, state: checking ? "checking" : "writing" });
    let receipt: Receipt;
    try {
      receipt = checking ? await readReceipt(request.requestID) : await unwrapWorkspace<Receipt>(client.POST("/api/v1/workspace/tables/{id}/rows", {
        ...rawResponse,
        params: { path: { id: tableID } },
        headers: { "Idempotency-Key": request.requestID },
        body: request.body,
      }));
    } catch (error) {
      if (checking || !(error instanceof ApiError) || error.status >= 500) {
        setDuplicate({ ...request, state: "unknown" });
        if (checking) throw error;
        return "unknown";
      }
      setDuplicate(undefined);
      throw error;
    }
    if (receipt.status === "committed" || receipt.status === "failed") {
      setDuplicate(undefined);
      if (receipt.status === "failed") throw receiptError(receipt, () => wt("WriteFailed"));
      void cache.invalidateQueries({ queryKey: tableKeys.statsPrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.boardPrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.timelinePrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.calendarPrefix(tableID) });
      void cache.invalidateQueries({ queryKey: tableKeys.ganttPrefix(tableID) });
      return "committed";
    }
    setDuplicate({ ...request, state: "unknown" });
    return "unknown";
  }
  function duplicateRow(body: RowDuplicate["body"]) {
    if (duplicate) return;
    return sendDuplicate({ requestID: requestID(), state: "writing", body });
  }
  function recoverDuplicate(checking: boolean) {
    if (duplicate?.state !== "unknown") return;
    return sendDuplicate(duplicate, checking);
  }
  async function send(id: string, { definitionETag, changes, rectangle }: CellWrite) {
    const updates = new Map<string, Changes>();
    const drafts: Record<string, PendingCell> = {};
    for (const change of changes) {
      const { rowID, field, original, draft } = change;
      if (!updates.has(rowID)) updates.set(rowID, {});
      updates.get(rowID)![field.id] = change;
      drafts[key(rowID, field.id)] = { requestID: id, value: draft, rawValue: change.value, original, state: "writing" };
    }
    setPending(current => ({ ...current, ...drafts }));
    function settle(state?: PendingCell["state"]) {
      setPending(current => {
        const next = { ...current };
        for (const mapKey of Object.keys(drafts)) {
          if (next[mapKey]?.requestID !== id) continue;
          if (state) next[mapKey] = { ...next[mapKey], state };
          else delete next[mapKey];
        }
        return next;
      });
    }
    try {
      const receipt = await unwrapWorkspace<Receipt>(client.PATCH("/api/v1/workspace/tables/{id}/rows", {
        ...rawResponse,
        params: { path: { id: tableID } },
        headers: { "Idempotency-Key": id },
        body: { ...(definitionETag ? { ifDefinitionETag: definitionETag } : {}), ...(changes.some(change => change.createOptions) ? { createOptions: true } : {}), updates: rectangle ?? [...updates].map(([rowID, fields]) => updateRow(rowID, fields)) },
      }));
      if (receipt.status !== "committed") {
        const failedItem = receipt.items?.find(item => item.error);
        const problem = receipt.error ?? failedItem?.error;
        const focus = conflictFocus(changes, problem, failedItem?.rowID);
        if (focus) failureTargets.current.set(id, focus);
        failureDetails.current.set(id, { code: problem?.code, message: problem?.message });
        const state = focus ? "conflict" : "rejected";
        setPending(current => applyFailure(current, id, problem, receipt.status, failedItem?.rowID));
        if (problem?.code === "schema_changed") await cache.invalidateQueries({ queryKey: tableKeys.table(tableID), exact: true });
        return state;
      }
      await applyReceipt(changes, receipt);
      if (changes.some(change => change.createOptions)) await refreshOwnDefinition();
      settle();
      writes.current.delete(id);
      failureTargets.current.delete(id);
      failureDetails.current.delete(id);
      return "committed";
    } catch (error) {
      const data = error instanceof ApiError && error.data && typeof error.data === "object" ? error.data as FailureProblem : undefined;
      if (error instanceof ApiError && error.status < 500) {
        const problem: FailureProblem | undefined = data?.code
          ? data
          : error.code.startsWith("workspace.")
            ? { ...data, code: error.code.slice("workspace.".length), message: data?.message ?? error.message }
            : data;
        const focus = conflictFocus(changes, problem);
        if (focus) failureTargets.current.set(id, focus);
        failureDetails.current.set(id, { status: error.status, code: problem?.code, message: problem?.message ?? error.message });
        const state = focus ? "conflict" : "rejected";
        setPending(current => applyFailure(current, id, problem, error.message));
        if (problem?.code === "schema_changed") await cache.invalidateQueries({ queryKey: tableKeys.table(tableID), exact: true });
        return state;
      }
      settle("unknown");
      return "unknown";
    }
  }
  function write(definitionETag: string, changes: CellChange[], replacingRequestID?: string, includeDefinitionETag = true, rectangle?: Update[]) {
    if (!changes.length) return;
    const blocked = changes.find(change => {
      const item = pending[key(change.rowID, change.field.id)];
      return ["writing", "unknown", "conflict"].includes(item?.state ?? "") && item?.requestID !== replacingRequestID;
    });
    if (blocked) return { blocked };
    for (const change of changes) {
      const existing = pending[key(change.rowID, change.field.id)];
      if (existing && existing.requestID !== replacingRequestID) pruneWrite(existing.requestID, change.rowID, change.field.id);
    }
    const id = requestID();
    const write = { definitionETag: includeDefinitionETag ? definitionETag : "", changes, rectangle };
    writes.current.set(id, write);
    return { requestID: id, completion: send(id, write) };
  }
  async function retry(rowID: string, fieldID: string) {
    const item = pending[key(rowID, fieldID)];
    const write = item && writes.current.get(item.requestID);
    if (item?.state === "unknown" && write) return send(item.requestID, write);
  }
  async function check(rowID: string, fieldID: string) {
    const item = pending[key(rowID, fieldID)];
    if (item?.state !== "unknown") return;
    setPending(current => Object.fromEntries(Object.entries(current).map(([mapKey, cell]) => [mapKey, cell.requestID === item.requestID ? { ...cell, checking: true } : cell])));
    let receipt: Receipt;
    try {
      receipt = await readReceipt(item.requestID);
    } catch (error) {
      setPending(current => Object.fromEntries(Object.entries(current).map(([mapKey, cell]) => [mapKey, cell.requestID === item.requestID ? { ...cell, checking: false } : cell])));
      throw error;
    }
    if (receipt.status === "committed") {
      const body = writes.current.get(item.requestID);
      if (body) await applyReceipt(body.changes, receipt);
      if (body?.changes.some(change => change.createOptions)) await refreshOwnDefinition();
      setPending(current => Object.fromEntries(Object.entries(current).filter(([, cell]) => cell.requestID !== item.requestID)));
      writes.current.delete(item.requestID);
      failureTargets.current.delete(item.requestID);
    } else if (receipt.status === "failed") {
      const failedItem = receipt.items?.find(entry => entry.error);
      const problem = receipt.error ?? failedItem?.error;
      const body = writes.current.get(item.requestID);
      const focus = body ? conflictFocus(body.changes, problem, failedItem?.rowID) : undefined;
      if (focus) failureTargets.current.set(item.requestID, focus);
      setPending(current => applyFailure(current, item.requestID, problem, receipt.status, failedItem?.rowID));
      if (problem?.code === "schema_changed") await cache.invalidateQueries({ queryKey: tableKeys.table(tableID), exact: true });
    } else {
      setPending(current => Object.fromEntries(Object.entries(current).map(([mapKey, cell]) => [mapKey, cell.requestID === item.requestID ? { ...cell, checking: false } : cell])));
    }
    return receipt;
  }
  function discard(rowID: string, fieldID: string) {
    const targetKey = key(rowID, fieldID);
    const item = pending[targetKey];
    if (!item) return;
    setPending(current => {
      if (!Object.hasOwn(current, targetKey)) return current;
      const next = { ...current };
      delete next[targetKey];
      return next;
    });
    pruneWrite(item.requestID, rowID, fieldID);
  }
  function discardAll() {
    setPending(current => {
      const next: Record<string, PendingCell> = {};
      for (const [mapKey, cell] of Object.entries(current)) {
        if (cell.state === "writing" || cell.checking) next[mapKey] = cell;
        else {
          writes.current.delete(cell.requestID);
          failureTargets.current.delete(cell.requestID);
        }
      }
      return next;
    });
  }
  function useCurrent(rowID: string, fieldID: string) {
    const item = pending[key(rowID, fieldID)];
    if (!item) return;
    updateRows((row, fields) => {
      if (row.rowID !== rowID || (fields && !fields.includes(fieldID))) return row;
      const values = { ...row.values };
      if (item.currentMissing) delete values[fieldID];
      else values[fieldID] = item.current;
      return { ...row, values };
    });
    discard(rowID, fieldID);
  }
  function keepMine(definitionETag: string, rowID: string, fieldID: string) {
    const item = pending[key(rowID, fieldID)];
    if (!item || item.state !== "conflict") return;
    const original = writes.current.get(item.requestID);
    const changes = (original?.changes ?? []).map(change =>
      change.rowID === rowID && change.field.id === fieldID ? { ...change, original: item.currentMissing ? undefined : item.current } : change);
    const rectangle = original?.rectangle?.map(update => {
      if (update.row !== rowID) return update;
      const expect = { ...update.expect };
      const expectMissing = (update.expectMissing ?? []).filter(id => id !== fieldID);
      if (item.currentMissing) { delete expect[fieldID]; expectMissing.push(fieldID); }
      else expect[fieldID] = item.current;
      return {
        row: update.row,
        ...(update.set ? { set: update.set } : {}),
        ...(update.unset ? { unset: update.unset } : {}),
        ...(Object.keys(expect).length > 0 ? { expect } : {}),
        ...(expectMissing.length > 0 ? { expectMissing } : {}),
      };
    });
    const result = write(definitionETag, changes, item.requestID, true, rectangle);
    if (result && "requestID" in result) {
      writes.current.delete(item.requestID);
      failureTargets.current.delete(item.requestID);
      setPending(current => Object.fromEntries(Object.entries(current).filter(([, cell]) => cell.requestID !== item.requestID)));
    }
    return result;
  }
  const get = useCallback((rowID: string, fieldID: string) => {
    const item = pending[key(rowID, fieldID)];
    return item?.code === "schema_changed" ? undefined : item;
  }, [pending]);
  return { write, get, retry, check, discard, discardAll, useCurrent, keepMine, acknowledgeDefinitionETag, isOwnDefinitionETag, failureCell, failureInfo, subscribeRowUpdates, pending, deletion, deleteRows, recoverDeletion, quarantineDeletion, duplicate, duplicateRow, recoverDuplicate, unresolvedCount: Object.values(pending).filter(item => item.state !== "writing").length + Number(deletion?.state === "unknown") + Number(duplicate?.state === "unknown") };
}
