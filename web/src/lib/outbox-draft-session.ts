import { useCallback, useEffect, useMemo, useRef, useSyncExternalStore } from "react";
import { ApiError, client, errorMessage, unwrap, type OutboxTargetDetail, type OutboxTask, type Schemas } from "@/lib/api";

export type OutboxCandidate = Schemas["http.OutboxCandidateResp"];
export type OutboxContentItem = Schemas["http.OutboxContentItemReq"];

export type WorkingCandidate = {
  position: number;
  candidateDigest: string;
  editVersion: number;
};

export type PendingCandidateEdit = {
  contents: OutboxContentItem[];
  rationale: string;
  signature: string;
  force?: boolean;
};

export interface OutboxDraftAttachment {
  readonly id: number;
  isActive(): boolean;
  release(): void;
}

export type EditEntrySnapshot = {
  originalSelected: number | undefined;
  position: number;
  contents: OutboxContentItem[];
  rationale: string;
  signature: string;
};

export const SAVE_DEBOUNCE_MS = 800;

export interface OutboxDraftTransport {
  createCandidate(
    taskID: string,
    payload: { contents: OutboxContentItem[]; rationale?: string },
  ): Promise<OutboxCandidate>;
  updateCandidate(
    taskID: string,
    position: number,
    payload: {
      contents: OutboxContentItem[];
      rationale?: string;
      expectedCandidateDigest: string;
      expectedEditVersion: number;
    },
  ): Promise<OutboxCandidate>;
  fetchTask(taskID: string): Promise<OutboxTask | undefined>;
}

export interface OutboxDraftSessionCallbacks {
  onMutated?: () => void;
  onDetachedSaved?: () => void;
  onDetachedError?: (err: unknown) => void;
  refetchTask?: () => Promise<OutboxTask | undefined>;
}

export interface OutboxDraftSnapshot {
  taskID: string;
  selectedCandidate: number | undefined;
  excludedTargets: number[];
  candidateOverrides: Record<number, OutboxCandidate>;
  addingCandidate: boolean;
  creatingCandidate: boolean;
  savingCandidate: boolean;
  cancelingEdit: boolean;
  approving: boolean;
  workingCandidate: WorkingCandidate | null;
  workingContents: OutboxContentItem[];
  newRationale: string;
  hasSaveError: boolean;
  hasConflict: boolean;
  conflictRemote: OutboxCandidate | null;
  loadingConflictRemote: boolean;
  inlineError: string;
}

export interface DrainForApproveResult {
  candidateIndex: number | null;
  candidateDigest: string;
  excludedTargetIDs: number[];
}

export const defaultOutboxDraftTransport: OutboxDraftTransport = {
  createCandidate: (taskID, payload) =>
    unwrap<OutboxCandidate>(
      client.POST("/api/v1/outbox/{outboxID}/candidates", {
        params: { path: { outboxID: taskID } },
        body: payload,
      }),
    ),
  updateCandidate: (taskID, position, payload) =>
    unwrap<OutboxCandidate>(
      client.PUT("/api/v1/outbox/{outboxID}/candidates/{position}", {
        params: { path: { outboxID: taskID, position } },
        body: payload,
      }),
    ),
  fetchTask: (taskID) =>
    unwrap<OutboxTask>(
      client.GET("/api/v1/outbox/{outboxID}", {
        params: { path: { outboxID: taskID } },
      }),
    ),
};

export function contentItemsText(contents?: OutboxContentItem[]): string {
  return (contents ?? [])
    .filter((c) => Boolean(c.content))
    .map((c) => c.content)
    .join("\n");
}

export function cloneContentItem(item: OutboxContentItem): OutboxContentItem {
  return {
    type: item.type || "text",
    ...(item.content !== undefined ? { content: item.content } : {}),
    ...(item.media?.length ? { media: item.media.map((m) => ({ ...m })) } : {}),
    ...(item.mentions?.length ? { mentions: item.mentions.map((m) => ({ ...m })) } : {}),
    ...(item.replyToMessageID ? { replyToMessageID: item.replyToMessageID } : {}),
  };
}

export function normalizeContentsForSave(
  items: OutboxContentItem[],
  stripSingleTargetOnly: boolean,
): OutboxContentItem[] {
  return items
    .map((item) => {
      const next: OutboxContentItem = {
        type: item.type || "text",
        ...(item.content !== undefined ? { content: item.type === "text" ? item.content.trim() : item.content } : {}),
        ...(item.media?.length ? { media: item.media.map((m) => ({ ...m })) } : {}),
      };
      if (!stripSingleTargetOnly) {
        if (item.replyToMessageID) next.replyToMessageID = item.replyToMessageID;
        if (item.mentions?.length) next.mentions = item.mentions.map((m) => ({ ...m }));
      }
      return next;
    })
    .filter((item) => {
      if (item.type === "text") {
        return Boolean(item.content?.trim()) || Boolean(item.media?.length);
      }
      return true;
    });
}

export function hasSingleTargetOnlyFeatures(contents?: OutboxContentItem[]): boolean {
  return Boolean(
    contents?.some((item) => Boolean(item.replyToMessageID) || (item.mentions?.length ?? 0) > 0),
  );
}

export function contentSignature(items: OutboxContentItem[], rationale: string): string {
  return JSON.stringify({ items, rationale });
}

export function contentsEqual(a?: OutboxContentItem[], b?: OutboxContentItem[]): boolean {
  if (!a?.length && !b?.length) return true;
  if (!a || !b || a.length !== b.length) return false;
  return JSON.stringify(a) === JSON.stringify(b);
}

export function mergeCandidates(
  serverCandidates: OutboxCandidate[] | undefined,
  overrides: Record<number, OutboxCandidate>,
): OutboxCandidate[] {
  const byPos = new Map<number, OutboxCandidate>();
  for (const c of serverCandidates ?? []) {
    byPos.set(c.position ?? 0, c);
  }
  for (const [posStr, c] of Object.entries(overrides)) {
    const pos = Number(posStr);
    const existing = byPos.get(pos);
    if (!existing || (c.editVersion ?? 0) >= (existing.editVersion ?? 0)) {
      byPos.set(pos, c);
    }
  }
  return [...byPos.values()].sort((a, b) => (a.position ?? 0) - (b.position ?? 0));
}

/** OutboxDraftSession manages framework-free draft editing, serial CAS saves, conflict locks, and approve draining. */
export class OutboxDraftSession {
  readonly taskID: string;
  private readonly transport: OutboxDraftTransport;
  private readonly onEvict: () => void;
  private readonly listeners = new Set<() => void>();

  private nextAttachmentID = 1;
  private readonly activeAttachments = new Set<number>();
  private approvingAttachmentID: number | null = null;
  private refCount = 0;
  private detached = false;
  private detachScheduled = false;
  private detachGeneration = 0;
  private callbacks: OutboxDraftSessionCallbacks = {};

  private hydrated = false;
  private targets: OutboxTargetDetail[] = [];
  private isMultiTarget = false;

  private selectedCandidate: number | undefined = undefined;
  private excludedTargets: number[] = [];
  private candidateOverrides: Record<number, OutboxCandidate> = {};
  private addingCandidate = false;
  private creatingCandidate = false;
  private savingCandidate = false;
  private cancelingEdit = false;
  private approving = false;
  private working: WorkingCandidate | null = null;
  private workingContents: OutboxContentItem[] = [{ type: "text", content: "" }];
  private newRationale = "";
  private hasSaveError = false;
  private hasConflict = false;
  private conflictRemote: OutboxCandidate | null = null;
  private loadingConflictRemote = false;
  private inlineError = "";

  private inFlightCreate: Promise<OutboxCandidate> | null = null;
  private inFlightSave: Promise<OutboxCandidate | null> | null = null;
  private watchedDetachedFlush: Promise<OutboxCandidate | null> | null = null;
  private pendingEdit: PendingCandidateEdit | null = null;
  private debouncedEdit: PendingCandidateEdit | null = null;
  private debounceTimer: ReturnType<typeof setTimeout> | undefined = undefined;
  private lastSavedSignature = "";
  private lastSavedDigest = "";
  private saveError: unknown = null;
  private preEditSelected: number | undefined = undefined;
  private editEntry: EditEntrySnapshot | null = null;

  private snapshot: OutboxDraftSnapshot;

  constructor(
    taskID: string,
    transport: OutboxDraftTransport,
    onEvict: () => void,
  ) {
    this.taskID = taskID;
    this.transport = transport;
    this.onEvict = onEvict;
    this.snapshot = this.buildSnapshot();
  }

  private buildSnapshot(): OutboxDraftSnapshot {
    return {
      taskID: this.taskID,
      selectedCandidate: this.selectedCandidate,
      excludedTargets: this.excludedTargets,
      candidateOverrides: this.candidateOverrides,
      addingCandidate: this.addingCandidate,
      creatingCandidate: this.creatingCandidate,
      savingCandidate: this.savingCandidate,
      cancelingEdit: this.cancelingEdit,
      approving: this.approving,
      workingCandidate: this.working,
      workingContents: this.workingContents,
      newRationale: this.newRationale,
      hasSaveError: this.hasSaveError,
      hasConflict: this.hasConflict,
      conflictRemote: this.conflictRemote,
      loadingConflictRemote: this.loadingConflictRemote,
      inlineError: this.inlineError,
    };
  }

  private emit(): void {
    this.snapshot = this.buildSnapshot();
    if (this.detached) return;
    for (const listener of this.listeners) {
      listener();
    }
  }

  private clearDebounceTimer(): void {
    if (this.debounceTimer !== undefined) {
      globalThis.clearTimeout(this.debounceTimer);
      this.debounceTimer = undefined;
    }
  }

  private recomputeMultiTarget(): void {
    const keptCount = this.targets.filter((t) => !this.excludedTargets.includes(t.position ?? 0)).length;
    this.isMultiTarget = keptCount > 1;
  }

  private stripSingleTargetFeaturesIfNeeded(): boolean {
    if (!this.addingCandidate || !this.isMultiTarget || this.approving) return false;
    if (!hasSingleTargetOnlyFeatures(this.workingContents)) return false;
    const stripped = this.workingContents.map((item) => ({
      ...item,
      replyToMessageID: undefined,
      mentions: undefined,
    }));
    this.workingContents = stripped;
    this.enqueueCandidateEdit(stripped, this.newRationale);
    return true;
  }

  private evictIfIdle(): void {
    if (
      this.detached &&
      this.refCount === 0 &&
      !this.inFlightSave &&
      !this.inFlightCreate &&
      !this.cancelingEdit &&
      !this.pendingEdit &&
      !this.debouncedEdit
    ) {
      this.onEvict();
    }
  }

  private watchDetachedFlush(activeSave: Promise<OutboxCandidate | null>): void {
    if (this.watchedDetachedFlush === activeSave) return;
    this.watchedDetachedFlush = activeSave;
    void activeSave
      .then(
        () => {
          if (this.detached && this.refCount === 0) {
            this.callbacks.onDetachedSaved?.();
          }
        },
        (err) => {
          if (this.detached && this.refCount === 0) {
            this.callbacks.onDetachedError?.(err);
          }
        },
      )
      .finally(() => {
        if (this.watchedDetachedFlush === activeSave) {
          this.watchedDetachedFlush = null;
        }
        this.evictIfIdle();
      });
  }

  private enterDetached(): void {
    this.detached = true;
    this.clearDebounceTimer();
    const queued = this.debouncedEdit;
    this.debouncedEdit = null;
    if (
      queued &&
      !this.approving &&
      !this.hasConflict &&
      this.taskID &&
      this.working &&
      (this.inFlightSave || this.lastSavedSignature !== queued.signature)
    ) {
      this.pendingEdit = queued;
    }
    const hasPending = Boolean(
      this.pendingEdit &&
        this.working &&
        !this.approving &&
        !this.hasConflict &&
        this.taskID,
    );
    const activeSave = this.inFlightSave ?? (hasPending ? this.pumpSaveQueue() : null);
    if (activeSave) {
      this.watchDetachedFlush(activeSave);
      return;
    }
    this.evictIfIdle();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): OutboxDraftSnapshot => this.snapshot;

  isAttached(): boolean {
    return this.refCount > 0 && !this.detached;
  }

  attach(callbacks?: OutboxDraftSessionCallbacks): OutboxDraftAttachment {
    const id = this.nextAttachmentID++;
    this.activeAttachments.add(id);
    this.refCount = this.activeAttachments.size;
    this.detachGeneration += 1;
    this.detachScheduled = false;
    this.detached = false;
    if (callbacks) {
      this.callbacks = callbacks;
    }
    let released = false;
    return {
      id,
      isActive: () => !released && this.activeAttachments.has(id),
      release: () => {
        if (released) return;
        released = true;
        this.releaseAttachment(id);
      },
    };
  }

  private releaseAttachment(id: number): void {
    if (!this.activeAttachments.delete(id)) return;
    this.refCount = this.activeAttachments.size;
    if (this.approvingAttachmentID === id) {
      this.approvingAttachmentID = null;
      this.approving = false;
      this.emit();
    }
    if (this.refCount > 0 || this.detachScheduled) return;
    this.detachScheduled = true;
    const gen = ++this.detachGeneration;
    void Promise.resolve().then(() => {
      if (this.detachGeneration !== gen || this.refCount > 0) return;
      this.detachScheduled = false;
      this.enterDetached();
    });
  }

  setCallbacks(callbacks?: OutboxDraftSessionCallbacks): void {
    if (this.detached || !callbacks) return;
    this.callbacks = callbacks;
  }

  detach(): void {
    let lastID: number | undefined;
    for (const id of this.activeAttachments) {
      lastID = id;
    }
    if (lastID !== undefined) {
      this.releaseAttachment(lastID);
    }
  }

  syncTask(task: OutboxTask): void {
    if (!task.id || task.id !== this.taskID) return;
    this.targets = [...(task.targets ?? [])].sort((a, b) => (a.position ?? 0) - (b.position ?? 0));
    this.recomputeMultiTarget();
    let changed = false;
    if (!this.hydrated) {
      this.hydrated = true;
      const defaultCandidate =
        task.selectedCandidate ??
        task.authorChoice ??
        (task.candidates && task.candidates.length === 1 ? (task.candidates[0]?.position ?? 0) : undefined);
      if (this.selectedCandidate !== defaultCandidate) {
        this.selectedCandidate = defaultCandidate;
        changed = true;
      }
    }
    if (this.stripSingleTargetFeaturesIfNeeded()) {
      changed = true;
    }
    if (changed) {
      this.emit();
    }
  }

  selectCandidate(position: number | undefined): void {
    if (this.selectedCandidate === position) return;
    this.selectedCandidate = position;
    this.emit();
  }

  setExcludedTargets(next: number[] | ((prev: number[]) => number[])): void {
    const resolved = typeof next === "function" ? next(this.excludedTargets) : next;
    this.excludedTargets = resolved;
    this.recomputeMultiTarget();
    this.stripSingleTargetFeaturesIfNeeded();
    this.emit();
  }

  toggleExcludedTarget(position: number): void {
    const exists = this.excludedTargets.includes(position);
    this.setExcludedTargets(
      exists ? this.excludedTargets.filter((p) => p !== position) : [...this.excludedTargets, position],
    );
  }

  setRationale(next: string): void {
    if (this.newRationale === next) return;
    this.newRationale = next;
    this.emit();
  }

  setInlineError(message: string): void {
    if (this.detached || this.inlineError === message) return;
    this.inlineError = message;
    this.emit();
  }

  private pumpSaveQueue(): Promise<OutboxCandidate | null> {
    if (this.inFlightSave) return this.inFlightSave;
    const reqTaskID = this.taskID;
    let finished = false;
    let runLoop!: Promise<OutboxCandidate | null>;
    runLoop = (async (): Promise<OutboxCandidate | null> => {
      let lastResp: OutboxCandidate | null = null;
      this.saveError = null;
      this.hasSaveError = false;
      this.savingCandidate = true;
      this.emit();
      try {
        while (this.pendingEdit && this.working) {
          const next = this.pendingEdit;
          this.pendingEdit = null;
          if (!next.force && this.lastSavedSignature && this.lastSavedSignature === next.signature) {
            continue;
          }
          const current = this.working;
          const updated = await this.transport.updateCandidate(reqTaskID, current.position, {
            contents: next.contents,
            ...(next.rationale ? { rationale: next.rationale } : {}),
            expectedCandidateDigest: current.candidateDigest,
            expectedEditVersion: current.editVersion,
          });
          const nextWorking: WorkingCandidate = {
            position: updated.position ?? current.position,
            candidateDigest: updated.candidateDigest ?? current.candidateDigest,
            editVersion: updated.editVersion ?? current.editVersion,
          };
          this.working = nextWorking;
          this.lastSavedSignature = next.signature;
          this.lastSavedDigest = nextWorking.candidateDigest;
          this.candidateOverrides = { ...this.candidateOverrides, [nextWorking.position]: updated };
          this.inlineError = "";
          this.hasSaveError = false;
          this.hasConflict = false;
          this.conflictRemote = null;
          lastResp = updated;
          this.emit();
        }
        return lastResp;
      } catch (err) {
        this.saveError = err;
        this.pendingEdit = null;
        this.hasSaveError = true;
        if (err instanceof ApiError && err.status === 409) {
          this.hasConflict = true;
        }
        this.inlineError = errorMessage(err);
        this.emit();
        throw err;
      } finally {
        finished = true;
        if (this.inFlightSave === runLoop) {
          this.inFlightSave = null;
        }
        this.savingCandidate = false;
        this.emit();
      }
    })();
    if (!finished) {
      this.inFlightSave = runLoop;
    }
    return runLoop;
  }

  private enqueueCandidateEdit(rawItems: OutboxContentItem[], rationale: string): void {
    if (this.hasConflict) {
      this.clearDebounceTimer();
      this.debouncedEdit = null;
      this.pendingEdit = null;
      return;
    }
    this.hasSaveError = false;
    if (!this.working) return;
    if (this.approving) {
      this.clearDebounceTimer();
      this.debouncedEdit = null;
      this.pendingEdit = null;
      return;
    }
    const normalized = normalizeContentsForSave(rawItems, this.isMultiTarget);
    if (normalized.length === 0) {
      this.clearDebounceTimer();
      this.debouncedEdit = null;
      this.pendingEdit = null;
      return;
    }
    const trimmedRationale = rationale.trim();
    this.debouncedEdit = {
      contents: normalized,
      rationale: trimmedRationale,
      signature: contentSignature(normalized, trimmedRationale),
    };
    this.clearDebounceTimer();
    this.debounceTimer = globalThis.setTimeout(() => {
      this.debounceTimer = undefined;
      const queued = this.debouncedEdit;
      this.debouncedEdit = null;
      if (!queued || this.approving || !this.working) return;
      this.pendingEdit = queued;
      void this.pumpSaveQueue().catch(() => {});
    }, SAVE_DEBOUNCE_MS);
  }

  private async createWorkingCandidate(payload: {
    contents: OutboxContentItem[];
    rationale?: string;
  }): Promise<OutboxCandidate> {
    this.creatingCandidate = true;
    this.emit();
    const request = this.transport.createCandidate(this.taskID, payload);
    this.inFlightCreate = request;
    try {
      const created = await request;
      if (this.detached) {
        this.callbacks.onDetachedSaved?.();
        return created;
      }
      const pos = created.position ?? 0;
      const nextWorking: WorkingCandidate = {
        position: pos,
        candidateDigest: created.candidateDigest ?? "",
        editVersion: created.editVersion ?? 1,
      };
      const items = (created.contents?.length ? created.contents : [{ type: "text", content: "" }]).map(
        cloneContentItem,
      );
      const rationale = created.rationale ?? "";
      const normalized = normalizeContentsForSave(items, this.isMultiTarget);
      const entrySig = contentSignature(normalized, rationale.trim());
      this.working = nextWorking;
      this.lastSavedSignature = entrySig;
      this.lastSavedDigest = nextWorking.candidateDigest;
      this.editEntry = {
        originalSelected: this.preEditSelected,
        position: pos,
        contents: normalized.map(cloneContentItem),
        rationale: rationale.trim(),
        signature: entrySig,
      };
      this.pendingEdit = null;
      this.debouncedEdit = null;
      this.clearDebounceTimer();
      this.saveError = null;
      this.candidateOverrides = { ...this.candidateOverrides, [pos]: created };
      this.selectedCandidate = pos;
      this.workingContents = items;
      this.newRationale = rationale;
      this.addingCandidate = true;
      this.inlineError = "";
      this.hasConflict = false;
      this.conflictRemote = null;
      this.creatingCandidate = false;
      this.emit();
      this.callbacks.onMutated?.();
      return created;
    } catch (err) {
      if (!this.detached) {
        if (err instanceof ApiError && err.status === 409) {
          this.hasConflict = true;
        }
        this.inlineError = errorMessage(err);
      }
      this.creatingCandidate = false;
      this.emit();
      throw err;
    } finally {
      if (this.inFlightCreate === request) {
        this.inFlightCreate = null;
      }
      if (this.creatingCandidate) {
        this.creatingCandidate = false;
        this.emit();
      }
      this.evictIfIdle();
    }
  }

  enterEdit(
    serverCandidates: OutboxCandidate[] | undefined,
    forceStripMultiTarget = false,
  ): Promise<OutboxCandidate | null> {
    if (this.approving || this.creatingCandidate) return Promise.resolve(null);
    this.inlineError = "";
    this.hasConflict = false;
    this.conflictRemote = null;
    this.preEditSelected = this.selectedCandidate;
    const candidates = mergeCandidates(serverCandidates, this.candidateOverrides);
    const seed =
      (this.selectedCandidate !== undefined
        ? candidates.find((c) => (c.position ?? 0) === this.selectedCandidate)
        : undefined) ?? candidates[0];
    const seedItems = seed?.contents?.length ? seed.contents.map(cloneContentItem) : [];
    const normalized = normalizeContentsForSave(seedItems, this.isMultiTarget || forceStripMultiTarget);
    if (normalized.length === 0) {
      this.working = null;
      this.editEntry = null;
      this.lastSavedSignature = "";
      this.lastSavedDigest = "";
      this.workingContents = [{ type: "text", content: "" }];
      this.newRationale = "";
      this.addingCandidate = true;
      this.emit();
      return Promise.resolve(null);
    }
    return this.createWorkingCandidate({
      contents: normalized,
      rationale: seed?.rationale?.trim() || undefined,
    }).catch(() => null);
  }

  async cancelEdit(): Promise<void> {
    if (this.approving || this.cancelingEdit) return;
    this.clearDebounceTimer();
    this.debouncedEdit = null;
    this.pendingEdit = null;
    this.cancelingEdit = true;
    this.emit();
    try {
      if (this.inFlightSave) {
        try {
          await this.inFlightSave;
        } catch {
          void 0;
        }
      }
      const entry = this.editEntry;
      const working = this.working;
      if (entry && working && working.position === entry.position) {
        if (this.lastSavedSignature !== entry.signature && entry.contents.length > 0) {
          const restored = await this.transport.updateCandidate(this.taskID, working.position, {
            contents: entry.contents,
            ...(entry.rationale ? { rationale: entry.rationale } : {}),
            expectedCandidateDigest: working.candidateDigest,
            expectedEditVersion: working.editVersion,
          });
          const nextWorking: WorkingCandidate = {
            position: restored.position ?? working.position,
            candidateDigest: restored.candidateDigest ?? working.candidateDigest,
            editVersion: restored.editVersion ?? working.editVersion,
          };
          this.working = nextWorking;
          this.lastSavedSignature = entry.signature;
          this.lastSavedDigest = nextWorking.candidateDigest;
          this.candidateOverrides = { ...this.candidateOverrides, [nextWorking.position]: restored };
          if (this.detached) {
            this.callbacks.onDetachedSaved?.();
          } else {
            this.callbacks.onMutated?.();
          }
        }
        if (entry.originalSelected !== undefined && entry.originalSelected !== entry.position) {
          this.selectedCandidate = entry.originalSelected;
        }
        this.workingContents = entry.contents.map(cloneContentItem);
        this.newRationale = entry.rationale;
      }
      this.addingCandidate = false;
      this.hasSaveError = false;
      this.hasConflict = false;
      this.conflictRemote = null;
      this.saveError = null;
      this.inlineError = "";
    } catch (err) {
      this.inlineError = errorMessage(err);
    } finally {
      this.cancelingEdit = false;
      this.emit();
      this.evictIfIdle();
    }
  }

  private async drainSaveQueue(): Promise<void> {
    this.clearDebounceTimer();
    this.debouncedEdit = null;
    if (this.creatingCandidate) {
      throw new Error("Working candidate is still being created.");
    }
    if (this.addingCandidate) {
      const normalized = normalizeContentsForSave(this.workingContents, this.isMultiTarget);
      if (normalized.length === 0) {
        throw new Error("Draft content cannot be empty.");
      }
      if (!this.working) {
        throw new Error("Working candidate has not been saved yet.");
      }
      const trimmedRationale = this.newRationale.trim();
      const latestSig = contentSignature(normalized, trimmedRationale);
      if (this.lastSavedSignature !== latestSig) {
        this.pendingEdit = {
          contents: normalized,
          rationale: trimmedRationale,
          signature: latestSig,
        };
      }
    }
    if (this.pendingEdit && !this.inFlightSave && this.working) {
      await this.pumpSaveQueue();
    }
    while (this.inFlightSave) {
      await this.inFlightSave;
    }
    if (this.saveError) {
      throw this.saveError;
    }
    if (this.creatingCandidate) {
      throw new Error("Working candidate is still being created.");
    }
    if (this.addingCandidate) {
      const liveNormalized = normalizeContentsForSave(this.workingContents, this.isMultiTarget);
      const liveRationale = this.newRationale.trim();
      if (liveNormalized.length === 0) {
        throw new Error("Draft content cannot be empty.");
      }
      const liveSig = contentSignature(liveNormalized, liveRationale);
      if (
        !this.working ||
        !this.working.candidateDigest ||
        !this.lastSavedDigest ||
        this.working.candidateDigest !== this.lastSavedDigest ||
        this.lastSavedSignature !== liveSig
      ) {
        throw new Error("Latest draft changes are not saved yet.");
      }
    }
  }

  async submitEdit(): Promise<boolean> {
    if (this.approving) return false;
    const normalized = normalizeContentsForSave(this.workingContents, this.isMultiTarget);
    if (normalized.length === 0) return false;
    if (!this.working) {
      try {
        await this.createWorkingCandidate({
          contents: normalized,
          rationale: this.newRationale.trim() || undefined,
        });
        if (!this.detached) {
          this.addingCandidate = false;
          this.emit();
        }
        return true;
      } catch {
        return false;
      }
    }
    try {
      await this.drainSaveQueue();
      if (!this.detached) {
        this.addingCandidate = false;
        this.emit();
      }
      this.callbacks.onMutated?.();
      return true;
    } catch {
      return false;
    }
  }

  mutateBubble(updater: (items: OutboxContentItem[]) => OutboxContentItem[]): void {
    if (this.hasConflict && this.inFlightSave) return;
    const next = updater(this.workingContents);
    this.workingContents = next;
    this.enqueueCandidateEdit(next, this.newRationale);
    this.emit();
  }

  moveBubble(index: number, delta: -1 | 1): void {
    if (this.hasConflict && this.inFlightSave) return;
    const targetIdx = index + delta;
    if (targetIdx < 0 || targetIdx >= this.workingContents.length) return;
    this.mutateBubble((items) => {
      const copy = [...items];
      const [moved] = copy.splice(index, 1);
      copy.splice(targetIdx, 0, moved);
      return copy;
    });
  }

  removeBubble(index: number): void {
    if (this.hasConflict && this.inFlightSave) return;
    if (this.workingContents.length <= 1) return;
    this.mutateBubble((items) => items.filter((_, i) => i !== index));
  }

  addTextBubble(): void {
    if (this.hasConflict && this.inFlightSave) return;
    this.workingContents = [...this.workingContents, { type: "text", content: "" }];
    this.emit();
  }

  async loadConflictRemote(): Promise<void> {
    this.loadingConflictRemote = true;
    this.emit();
    try {
      const freshTask = this.callbacks.refetchTask
        ? await this.callbacks.refetchTask()
        : await this.transport.fetchTask(this.taskID);
      if (freshTask) {
        const targetPos = this.working?.position ?? this.selectedCandidate;
        const remoteCand =
          (targetPos !== undefined
            ? freshTask.candidates?.find((c) => (c.position ?? 0) === targetPos)
            : undefined) ?? freshTask.candidates?.[freshTask.candidates.length - 1];
        if (remoteCand) {
          this.conflictRemote = remoteCand;
          this.candidateOverrides = {
            ...this.candidateOverrides,
            [remoteCand.position ?? 0]: remoteCand,
          };
        } else {
          this.hasConflict = false;
          this.conflictRemote = null;
          this.inlineError = "";
        }
      }
    } finally {
      this.loadingConflictRemote = false;
      this.emit();
    }
  }

  adoptConflictRemote(): void {
    const remote = this.conflictRemote;
    if (!remote) return;
    this.clearDebounceTimer();
    this.debouncedEdit = null;
    this.pendingEdit = null;
    const pos = remote.position ?? this.working?.position ?? 0;
    const items = (remote.contents?.length ? remote.contents : [{ type: "text", content: "" }]).map(
      cloneContentItem,
    );
    const rationale = remote.rationale ?? "";
    const normalized = normalizeContentsForSave(items, this.isMultiTarget);
    const sig = contentSignature(normalized, rationale.trim());
    const nextWorking: WorkingCandidate = {
      position: pos,
      candidateDigest: remote.candidateDigest ?? "",
      editVersion: remote.editVersion ?? 1,
    };
    this.working = nextWorking;
    this.lastSavedSignature = sig;
    this.lastSavedDigest = nextWorking.candidateDigest;
    this.editEntry = {
      originalSelected: pos,
      position: pos,
      contents: normalized.map(cloneContentItem),
      rationale: rationale.trim(),
      signature: sig,
    };
    this.saveError = null;
    this.candidateOverrides = { ...this.candidateOverrides, [pos]: remote };
    this.selectedCandidate = pos;
    this.workingContents = items;
    this.newRationale = rationale;
    this.hasSaveError = false;
    this.hasConflict = false;
    this.conflictRemote = null;
    this.inlineError = "";
    this.emit();
  }

  async overwriteConflictWithLocal(): Promise<void> {
    const remote = this.conflictRemote;
    if (!remote) return;
    this.clearDebounceTimer();
    this.debouncedEdit = null;
    const normalized = normalizeContentsForSave(this.workingContents, this.isMultiTarget);
    if (normalized.length === 0) return;
    const pos = remote.position ?? this.working?.position ?? 0;
    const remoteItems = (remote.contents?.length ? remote.contents : [{ type: "text", content: "" }]).map(
      cloneContentItem,
    );
    const remoteRationale = remote.rationale ?? "";
    const remoteNormalized = normalizeContentsForSave(remoteItems, this.isMultiTarget);
    const remoteSig = contentSignature(remoteNormalized, remoteRationale.trim());
    const syncedBase: WorkingCandidate = {
      position: pos,
      candidateDigest: remote.candidateDigest ?? "",
      editVersion: remote.editVersion ?? 1,
    };
    const prevWorking = this.working;
    const prevEditEntry = this.editEntry;
    this.working = syncedBase;
    this.editEntry = {
      originalSelected: pos,
      position: pos,
      contents: remoteNormalized.map(cloneContentItem),
      rationale: remoteRationale.trim(),
      signature: remoteSig,
    };
    this.saveError = null;
    this.hasSaveError = false;
    this.inlineError = "";
    const trimmedRationale = this.newRationale.trim();
    this.pendingEdit = {
      contents: normalized,
      rationale: trimmedRationale,
      signature: contentSignature(normalized, trimmedRationale),
      force: true,
    };
    try {
      await this.pumpSaveQueue();
      this.callbacks.onMutated?.();
    } catch {
      this.working = prevWorking;
      this.editEntry = prevEditEntry;
      this.emit();
    }
  }

  beginApprove(attachmentID?: number): boolean {
    if (this.creatingCandidate || this.approving) return false;
    if (attachmentID !== undefined && !this.activeAttachments.has(attachmentID)) return false;
    this.approving = true;
    this.approvingAttachmentID = attachmentID ?? null;
    this.emit();
    return true;
  }

  async drainForApprove(serverCandidates?: OutboxCandidate[]): Promise<DrainForApproveResult> {
    if (this.creatingCandidate) {
      throw new Error("Working candidate is still being created.");
    }
    await this.drainSaveQueue();
    const candidates = mergeCandidates(serverCandidates, this.candidateOverrides);
    const candidateIndex = this.selectedCandidate ?? null;
    const candidateDigest =
      candidateIndex !== null && this.working?.position === candidateIndex
        ? this.working.candidateDigest
        : (candidates.find((c) => (c.position ?? 0) === candidateIndex)?.candidateDigest ?? "");
    if (this.addingCandidate) {
      if (
        !this.working ||
        candidateIndex !== this.working.position ||
        !candidateDigest ||
        candidateDigest !== this.lastSavedDigest
      ) {
        throw new Error("Latest draft changes are not saved yet.");
      }
    }
    return {
      candidateIndex,
      candidateDigest,
      excludedTargetIDs: [...this.excludedTargets],
    };
  }

  finishApproveSuccess(attachmentID?: number): void {
    if (this.detached) return;
    if (attachmentID !== undefined && !this.activeAttachments.has(attachmentID)) return;
    this.inlineError = "";
    this.hasConflict = false;
    this.addingCandidate = false;
    this.emit();
  }

  finishApproveError(err: unknown, attachmentID?: number): void {
    if (this.detached) return;
    if (attachmentID !== undefined && !this.activeAttachments.has(attachmentID)) return;
    if (err instanceof ApiError && err.status === 409) {
      this.hasConflict = true;
    }
    this.inlineError = errorMessage(err);
    this.emit();
  }

  endApprove(attachmentID?: number): void {
    if (attachmentID !== undefined && this.approvingAttachmentID !== attachmentID) return;
    this.approving = false;
    this.approvingAttachmentID = null;
    this.emit();
  }
}

/** OutboxDraftSessionRegistry indexes draft sessions by taskID with StrictMode-safe reference counting. */
export class OutboxDraftSessionRegistry {
  private readonly sessions = new Map<string, OutboxDraftSession>();
  private readonly transport: OutboxDraftTransport;

  constructor(transport?: OutboxDraftTransport) {
    this.transport = transport ?? defaultOutboxDraftTransport;
  }

  getOrCreate(taskID: string): OutboxDraftSession {
    let session = this.sessions.get(taskID);
    if (!session) {
      session = new OutboxDraftSession(taskID, this.transport, () => {
        if (this.sessions.get(taskID) === session) {
          this.sessions.delete(taskID);
        }
      });
      if (taskID) {
        this.sessions.set(taskID, session);
      }
    }
    return session;
  }

  attach(taskID: string, callbacks?: OutboxDraftSessionCallbacks): OutboxDraftSession {
    const session = this.getOrCreate(taskID);
    session.attach(callbacks);
    return session;
  }

  attachSession(session: OutboxDraftSession, callbacks?: OutboxDraftSessionCallbacks): OutboxDraftAttachment {
    if (session.taskID && !this.sessions.has(session.taskID)) {
      this.sessions.set(session.taskID, session);
    }
    return session.attach(callbacks);
  }

  detach(taskID: string): void {
    this.sessions.get(taskID)?.detach();
  }

  peek(taskID: string): OutboxDraftSession | undefined {
    return this.sessions.get(taskID);
  }
}

export const outboxDraftRegistry = new OutboxDraftSessionRegistry();

export function useOutboxDraftSession(
  taskID: string,
  callbacks?: OutboxDraftSessionCallbacks,
  registry: OutboxDraftSessionRegistry = outboxDraftRegistry,
): {
  session: OutboxDraftSession;
  snapshot: OutboxDraftSnapshot;
  getAttachment: () => OutboxDraftAttachment | null;
} {
  const session = useMemo(() => registry.getOrCreate(taskID), [registry, taskID]);
  const snapshot = useSyncExternalStore(session.subscribe, session.getSnapshot, session.getSnapshot);
  const attachmentRef = useRef<OutboxDraftAttachment | null>(null);
  const getAttachment = useCallback(() => attachmentRef.current, []);

  useEffect(() => {
    if (!taskID) {
      attachmentRef.current = null;
      return;
    }
    const handle = registry.attachSession(session, callbacks);
    attachmentRef.current = handle;
    return () => {
      if (attachmentRef.current === handle) {
        attachmentRef.current = null;
      }
      handle.release();
    };
  }, [registry, session, taskID]);

  useEffect(() => {
    if (!taskID) return;
    session.setCallbacks(callbacks);
  }, [session, taskID, callbacks]);

  return { session, snapshot, getAttachment };
}
