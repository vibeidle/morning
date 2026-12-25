import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ApiError, client } from "@/lib/api";
import type { Kind, LayoutPatch } from "@/lib/workspace-fields";
import type { FieldInfo, Table, View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import type { Receipt } from "@/lib/workspace";
import { clampColWidth, clampFrozen, type RowDensity } from "./canvas";

interface StoredViewPresentation {
  density?: RowDensity;
  frozenCount?: number;
}

const VALID_DENSITIES: ReadonlySet<RowDensity> = new Set(["short", "medium", "tall", "extraTall"]);

const DEFAULT_FIELD_WIDTH: Record<Kind, number> = {
  text: 280,
  select: 150,
  multiSelect: 200,
  number: 150,
  date: 130,
  checkbox: 90,
  url: 210,
  relation: 150,
  file: 190,
  attachment: 200,
  identity: 180,
  message: 220,
  session: 200,
  createdAt: 150,
  updatedAt: 150,
  createdBy: 150,
  updatedBy: 150,
};

export function fieldDefaultWidth(field: FieldInfo, titleID?: string): number {
  if (field.id === titleID) return 260;
  if (field.kind === "date" && field.config.withTime) return 180;
  return DEFAULT_FIELD_WIDTH[field.kind as Kind] ?? 160;
}

function storageKey(tableID: string, viewID: string): string {
  return `morning:table-presentation:${tableID}:${viewID}`;
}

function loadStoredPresentation(tableID: string, viewID: string): StoredViewPresentation {
  if (typeof window === "undefined") return {};
  try {
    const storage = window.localStorage;
    if (!storage) return {};
    const raw = storage.getItem(storageKey(tableID, viewID));
    if (!raw) return {};
    const parsed = JSON.parse(raw) as StoredViewPresentation;
    return parsed && typeof parsed === "object" ? parsed : {};
  } catch {
    return {};
  }
}

function saveStoredPresentation(tableID: string, viewID: string, next: StoredViewPresentation): void {
  if (typeof window === "undefined") return;
  try {
    const storage = window.localStorage;
    if (!storage) return;
    storage.setItem(storageKey(tableID, viewID), JSON.stringify(next));
  } catch {
    return;
  }
}

function resolveInitialPresentation(
  tableID: string,
  view: View,
  fields: readonly FieldInfo[],
  defaultFrozen: number,
): { density: RowDensity; frozenCount: number } {
  const stored = loadStoredPresentation(tableID, view.view.id);
  const backendHeight = view.view.rowHeight as RowDensity | undefined;
  const density: RowDensity =
    backendHeight && VALID_DENSITIES.has(backendHeight)
      ? backendHeight
      : stored.density && VALID_DENSITIES.has(stored.density)
        ? stored.density
        : "short";

  let frozenCount: number;
  if (view.view.frozenFieldID) {
    const idx = fields.findIndex((field) => field.id === view.view.frozenFieldID);
    frozenCount = idx >= 0 ? clampFrozen(idx + 1, fields.length) : clampFrozen(defaultFrozen, fields.length);
  } else if (typeof stored.frozenCount === "number") {
    frozenCount = clampFrozen(stored.frozenCount, fields.length);
  } else {
    frozenCount = clampFrozen(defaultFrozen, fields.length);
  }

  return { density, frozenCount };
}

function extractETagConflict(err: unknown): { isConflict: boolean; currentETag?: string } {
  if (err instanceof ApiError) {
    const data = err.data as { code?: string; currentETag?: string } | undefined;
    if (err.status === 409 || data?.code === "etag_conflict") {
      return {
        isConflict: true,
        currentETag: typeof data?.currentETag === "string" && data.currentETag ? data.currentETag : undefined,
      };
    }
    return { isConflict: false };
  }
  if (err && typeof err === "object") {
    const record = err as { status?: number; code?: string; currentETag?: string; data?: { code?: string; currentETag?: string } };
    if (record.status === 409 || record.code === "etag_conflict" || record.data?.code === "etag_conflict") {
      const currentETag = record.currentETag ?? record.data?.currentETag;
      return {
        isConflict: true,
        currentETag: typeof currentETag === "string" && currentETag ? currentETag : undefined,
      };
    }
  }
  return { isConflict: false };
}

export type ViewPresentationPatch = Pick<
  LayoutPatch,
  "rowHeight" | "frozenFieldID" | "coverFieldID" | "calendarMode" | "ganttScale" | "ganttRowMode"
>;

export type ViewPresentationSyncEvent = {
  viewETag: string;
  view?: View;
  patch?: ViewPresentationPatch;
};

export interface ViewSessionHandle {
  tableID: string;
  viewID: string;
  queryRev: string;
  uiRev: number;
  density: RowDensity;
  setDensity: (density: RowDensity) => void;
  frozenCount: number;
  frozenFieldID?: string;
  setFrozenCount: (count: number) => void;
  freezeUpTo: (fieldID: string) => void;
  unfreezeAll: () => void;
  widthDraft: Record<string, number>;
  setWidthDraft: React.Dispatch<React.SetStateAction<Record<string, number>>>;
  widths: number[];
  persistViewPresentation: (patch: ViewPresentationPatch) => void;
  persistConflict: boolean;
  resetTransients: () => void;
}

/**
 * ViewSession decouples data query identity (`queryRev`) from UI presentation state (`uiRev`).
 * Changing column widths, row height density, frozen column count, or footer summary selections
 * only increments `uiRev` (and persists presentation fields to the view in the background without
 * touching `queryRev`), issuing zero row data requests. On HTTP 409 / `etag_conflict`, it fetches
 * the latest server view once, updates `viewETagRef` and cache, and retries at most once.
 */
export function useViewSession(
  table: Table,
  view: View,
  fields: readonly FieldInfo[],
  titleID?: string,
  options?: {
    persist?: boolean;
    onViewETagUpdate?: (viewETag: string) => void;
    onViewSync?: (event: ViewPresentationSyncEvent) => void | Promise<void>;
  },
): ViewSessionHandle {
  const tableID = table.id;
  const viewID = view.view.id;
  const persistEnabled = options?.persist ?? false;
  const defaultFrozen = titleID ? 1 : 0;

  const viewETagRef = useRef(view.viewETag);
  const persistQueueRef = useRef<Promise<void>>(Promise.resolve());
  const sessionEpochRef = useRef(0);
  const abortedEpochRef = useRef(-1);
  const fieldsRef = useRef(fields);
  fieldsRef.current = fields;
  const onViewETagUpdateRef = useRef(options?.onViewETagUpdate);
  onViewETagUpdateRef.current = options?.onViewETagUpdate;
  const onViewSyncRef = useRef(options?.onViewSync);
  onViewSyncRef.current = options?.onViewSync;

  const [persistConflict, setPersistConflict] = useState(false);

  useEffect(() => {
    viewETagRef.current = view.viewETag;
    abortedEpochRef.current = -1;
  }, [view.viewETag, viewID]);

  useEffect(() => {
    sessionEpochRef.current++;
    abortedEpochRef.current = -1;
    setPersistConflict(false);
  }, [tableID, viewID]);

  const applySyncedView = useCallback(
    (latestView: View) => {
      const next = resolveInitialPresentation(tableID, latestView, fieldsRef.current, defaultFrozen);
      saveStoredPresentation(tableID, viewID, {
        density: next.density,
        frozenCount: next.frozenCount,
      });
      setPresentation((current) => ({
        ...current,
        density: next.density,
        frozenCount: next.frozenCount,
        uiRev: current.uiRev + 1,
      }));
    },
    [defaultFrozen, tableID, viewID],
  );

  const persistPresentation = useCallback(
    (patch: ViewPresentationPatch) => {
      if (!persistEnabled || !viewETagRef.current) return;
      const epoch = sessionEpochRef.current;
      if (abortedEpochRef.current === epoch) {
        abortedEpochRef.current = -1;
      }

      const sendPatch = async (etag: string): Promise<Receipt> => {
        const receipt = await unwrapWorkspace<Receipt>(
          client.PATCH("/api/v1/workspace/tables/{id}/views/{vid}", {
            ...rawResponse,
            params: { path: { id: tableID, vid: viewID } },
            body: { ifViewETag: etag, ...patch },
          }),
        );
        if (receipt?.status === "failed" && receipt.error?.code === "etag_conflict") {
          throw new ApiError(409, receipt.error.message ?? "etag_conflict", receipt.requestID ?? "", receipt.error);
        }
        return receipt;
      };

      const recordSuccess = async (receipt: Receipt, fallbackETag: string, fetchedView?: View) => {
        const nextETag = receipt?.items?.[0]?.viewETag;
        const resolvedETag = typeof nextETag === "string" && nextETag ? nextETag : fallbackETag;
        viewETagRef.current = resolvedETag;
        setPersistConflict(false);
        onViewETagUpdateRef.current?.(resolvedETag);
        await onViewSyncRef.current?.({ viewETag: resolvedETag, view: fetchedView, patch });
      };

      persistQueueRef.current = persistQueueRef.current
        .then(async () => {
          if (sessionEpochRef.current !== epoch || abortedEpochRef.current === epoch) return;
          const ifViewETag = viewETagRef.current;
          if (!ifViewETag) return;
          try {
            const receipt = await sendPatch(ifViewETag);
            if (sessionEpochRef.current !== epoch) return;
            await recordSuccess(receipt, ifViewETag);
          } catch (err) {
            if (sessionEpochRef.current !== epoch) return;
            const conflict = extractETagConflict(err);
            if (!conflict.isConflict) return;

            let latestView: View | undefined;
            try {
              latestView = await unwrapWorkspace<View>(
                client.GET("/api/v1/workspace/tables/{id}/views/{vid}", {
                  ...rawResponse,
                  params: { path: { id: tableID, vid: viewID } },
                }),
              );
            } catch {
              latestView = undefined;
            }
            if (sessionEpochRef.current !== epoch) return;

            const freshETag = latestView?.viewETag || conflict.currentETag;
            if (!freshETag) {
              abortedEpochRef.current = epoch;
              setPersistConflict(true);
              return;
            }
            viewETagRef.current = freshETag;
            onViewETagUpdateRef.current?.(freshETag);
            await onViewSyncRef.current?.({ viewETag: freshETag, view: latestView });

            try {
              const retried = await sendPatch(freshETag);
              if (sessionEpochRef.current !== epoch) return;
              await recordSuccess(retried, freshETag, latestView);
            } catch {
              if (sessionEpochRef.current !== epoch) return;
              abortedEpochRef.current = epoch;
              setPersistConflict(true);
              if (latestView) applySyncedView(latestView);
            }
          }
        })
        .catch(() => undefined);
    },
    [applySyncedView, persistEnabled, tableID, viewID],
  );

  const [presentation, setPresentation] = useState<{
    key: string;
    density: RowDensity;
    frozenCount: number;
    uiRev: number;
  }>(() => {
    const initial = resolveInitialPresentation(tableID, view, fields, defaultFrozen);
    return {
      key: `${tableID}:${viewID}`,
      ...initial,
      uiRev: 1,
    };
  });

  const [widthDraft, setWidthDraftState] = useState<Record<string, number>>({});

  const sessionKey = `${tableID}:${viewID}`;
  useEffect(() => {
    if (presentation.key === sessionKey) return;
    const initial = resolveInitialPresentation(tableID, view, fields, defaultFrozen);
    setPresentation({
      key: sessionKey,
      ...initial,
      uiRev: 1,
    });
    setWidthDraftState({});
  }, [defaultFrozen, fields, presentation.key, sessionKey, tableID, view]);

  const setDensity = useCallback(
    (density: RowDensity) => {
      if (!VALID_DENSITIES.has(density)) return;
      setPresentation((current) => {
        if (current.density === density) return current;
        const next = { ...current, density, uiRev: current.uiRev + 1 };
        saveStoredPresentation(tableID, viewID, {
          density: next.density,
          frozenCount: next.frozenCount,
        });
        return next;
      });
      persistPresentation({ rowHeight: density });
    },
    [persistPresentation, tableID, viewID],
  );

  const setFrozenCount = useCallback(
    (count: number) => {
      const clamped = clampFrozen(count, fields.length);
      const frozenFieldID = clamped > 0 ? (fields[clamped - 1]?.id ?? "") : "";
      setPresentation((current) => {
        if (current.frozenCount === clamped) return current;
        const next = { ...current, frozenCount: clamped, uiRev: current.uiRev + 1 };
        saveStoredPresentation(tableID, viewID, {
          density: next.density,
          frozenCount: next.frozenCount,
        });
        return next;
      });
      persistPresentation({ frozenFieldID });
    },
    [fields, persistPresentation, tableID, viewID],
  );

  const freezeUpTo = useCallback(
    (fieldID: string) => {
      const index = fields.findIndex((field) => field.id === fieldID);
      if (index < 0) return;
      setFrozenCount(index + 1);
    },
    [fields, setFrozenCount],
  );

  const unfreezeAll = useCallback(() => {
    setFrozenCount(0);
  }, [setFrozenCount]);

  const setWidthDraft: React.Dispatch<React.SetStateAction<Record<string, number>>> = useCallback((action) => {
    setWidthDraftState(action);
    setPresentation((current) => ({ ...current, uiRev: current.uiRev + 1 }));
  }, []);

  const persistViewPresentation = useCallback(
    (patch: ViewPresentationPatch) => {
      setPresentation((current) => ({ ...current, uiRev: current.uiRev + 1 }));
      persistPresentation(patch);
    },
    [persistPresentation],
  );

  const resetTransients = useCallback(() => {
    setWidthDraftState({});
  }, []);

  const effectiveFrozen = clampFrozen(presentation.frozenCount, fields.length);
  const frozenFieldID = effectiveFrozen > 0 ? fields[effectiveFrozen - 1]?.id : undefined;

  const widths = useMemo(
    () =>
      fields.map((field) =>
        clampColWidth(widthDraft[field.id] ?? view.view.widths?.[field.id] ?? fieldDefaultWidth(field, titleID)),
      ),
    [fields, titleID, view.view.widths, widthDraft],
  );

  return {
    tableID,
    viewID,
    queryRev: view.queryRev,
    uiRev: presentation.uiRev,
    density: presentation.density,
    setDensity,
    frozenCount: effectiveFrozen,
    frozenFieldID,
    setFrozenCount,
    freezeUpTo,
    unfreezeAll,
    widthDraft,
    setWidthDraft,
    widths,
    persistViewPresentation,
    persistConflict,
    resetTransients,
  };
}
