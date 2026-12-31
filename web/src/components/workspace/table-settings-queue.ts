import { ApiError, errorMessage } from "@/lib/api";
import { requestID, type Problem, type Receipt } from "@/lib/workspace";
import { sameCell, type Table } from "@/lib/workspace-rows";

export type QueuedTableSettingOp<TValue = unknown> = {
  key: string;
  baseline: TValue;
  readServerValue: (table: Table) => TValue;
  execute: (definitionETag: string, reqID: string, latestTable?: Table) => Promise<Receipt>;
  onCommitted?: (receipt: Receipt, nextETag: string) => void;
  onConflict?: (latest: Table, message: string) => void;
  onError?: (message: string) => void;
};

type InternalQueuedOp = QueuedTableSettingOp & {
  enqueuedEpoch: number;
};

type QueueDeps = {
  getDefinitionETag: () => string;
  setDefinitionETag?: (nextETag: string) => void;
  readLatestTable: () => Promise<Table>;
  onAfterCommit?: (receipt: Receipt, nextETag: string) => Promise<Table | undefined | void> | Table | undefined | void;
  onStateChange?: (pendingCount: number) => void;
};

function receiptProblem(receipt?: Receipt): Problem | undefined {
  return receipt?.items?.find((item) => item.status === "failed" && item.error)?.error ?? receipt?.error;
}

function receiptDefinitionETag(receipt: Receipt): string | undefined {
  return receipt.items?.find((item) => item.status === "applied" && item.definitionETag)?.definitionETag;
}

function isETagConflict(err: unknown, receipt?: Receipt): boolean {
  const fromReceipt = receiptProblem(receipt)?.code;
  if (fromReceipt === "etag_conflict" || fromReceipt === "schema_changed") return true;
  if (err instanceof ApiError) {
    if (err.code === "etag_conflict" || err.code === "schema_changed") return true;
    const data = err.data as { code?: string; error?: { code?: string }; items?: Array<{ error?: { code?: string } }> } | undefined;
    const code = data?.items?.find((item) => item.error?.code)?.error?.code ?? data?.error?.code ?? data?.code;
    return code === "etag_conflict" || code === "schema_changed";
  }
  return false;
}

/**
 * TableSettingsSaveQueue enforces single-flight serial writes per table:
 * - Pending ops with the same (targetID:propKey) coalesce while preserving original baseline.
 * - Chains the latest definitionETag returned by each committed receipt.
 * - On 409 etag_conflict / schema_changed, reloads the table once and records an external
 *   conflict snapshot so EVERY queued item from before that reload validates its own pre-edit
 *   baseline against the latest server table before writing.
 * - Safe retries and undos receive the latest server Table so single-property patches merge
 *   onto current sibling config rather than replaying stale snapshots.
 */
export class TableSettingsSaveQueue {
  private queue: InternalQueuedOp[] = [];
  private inFlight = false;
  private latestETag: string;
  private latestTable?: Table;
  private externalConflictEpoch = 0;
  private lastExternalTable?: Table;
  private deps: QueueDeps;

  constructor(deps: QueueDeps) {
    this.deps = deps;
    this.latestETag = deps.getDefinitionETag();
  }

  syncETag(nextETag: string, nextTable?: Table) {
    if (!this.inFlight && nextETag) {
      if (nextTable) {
        this.latestTable = nextTable;
      } else if (nextETag !== this.latestETag) {
        this.latestTable = undefined;
      }
      this.latestETag = nextETag;
    }
  }

  get pendingCount(): number {
    return this.queue.length + (this.inFlight ? 1 : 0);
  }

  enqueue<TValue>(op: QueuedTableSettingOp<TValue>): void {
    const existingIndex = this.queue.findIndex((item) => item.key === op.key);
    if (existingIndex >= 0) {
      const existing = this.queue[existingIndex];
      this.queue[existingIndex] = {
        ...(op as QueuedTableSettingOp),
        baseline: existing.baseline,
        enqueuedEpoch: existing.enqueuedEpoch,
      };
    } else {
      this.queue.push({
        ...(op as QueuedTableSettingOp),
        enqueuedEpoch: this.externalConflictEpoch,
      });
    }
    this.deps.onStateChange?.(this.pendingCount);
    if (!this.inFlight) {
      void this.drain();
    }
  }

  enqueueUndo<TValue>(op: Omit<QueuedTableSettingOp<TValue>, "baseline"> & { expectedCurrentValue: TValue }): void {
    const { expectedCurrentValue, ...rest } = op;
    this.enqueue({
      ...rest,
      baseline: expectedCurrentValue,
      execute: async (etag, reqID) => {
        const latest = await this.deps.readLatestTable();
        if (!sameCell(rest.readServerValue(latest), expectedCurrentValue)) {
          return {
            requestID: reqID,
            status: "failed",
            error: { code: "etag_conflict", message: "Value changed before undo" },
          } as Receipt;
        }
        return rest.execute(latest.definitionETag || etag, reqID, latest);
      },
    });
  }

  private async drain(): Promise<void> {
    if (this.inFlight) return;
    this.inFlight = true;
    this.deps.onStateChange?.(this.pendingCount);
    try {
      while (this.queue.length > 0) {
        const next = this.queue.shift()!;
        this.deps.onStateChange?.(this.pendingCount);
        await this.runSingle(next);
      }
    } finally {
      this.inFlight = false;
      this.deps.onStateChange?.(this.pendingCount);
    }
  }

  private async refreshAfterCommit(receipt: Receipt, previousETag: string, nextETag: string): Promise<void> {
    const refreshed = await this.deps.onAfterCommit?.(receipt, nextETag);
    const refreshedIsStale =
      !refreshed || (nextETag !== previousETag && refreshed.definitionETag === previousETag);
    let latest: Table | undefined = refreshedIsStale ? undefined : refreshed;
    if (!latest && this.queue.length > 0) {
      try {
        latest = await this.deps.readLatestTable();
      } catch {
        latest = undefined;
      }
    }
    if (latest) {
      this.latestTable = latest;
    }
  }

  private async runSingle(op: InternalQueuedOp): Promise<void> {
    if (op.enqueuedEpoch < this.externalConflictEpoch && this.lastExternalTable) {
      const serverValue = op.readServerValue(this.lastExternalTable);
      if (!sameCell(serverValue, op.baseline)) {
        op.onConflict?.(this.latestTable ?? this.lastExternalTable, "");
        return;
      }
    }

    const currentETag = this.latestETag || this.deps.getDefinitionETag();
    const attempt = async (etag: string, latestTable?: Table): Promise<{ receipt?: Receipt; err?: unknown }> => {
      try {
        const receipt = await op.execute(etag, requestID(), latestTable);
        return { receipt };
      } catch (err) {
        return { err };
      }
    };

    const first = await attempt(currentETag, this.latestTable);
    if (first.receipt?.status === "committed") {
      const nextETag = receiptDefinitionETag(first.receipt) ?? currentETag;
      this.latestETag = nextETag;
      this.deps.setDefinitionETag?.(nextETag);
      await this.refreshAfterCommit(first.receipt, currentETag, nextETag);
      op.onCommitted?.(first.receipt, nextETag);
      return;
    }

    if (isETagConflict(first.err, first.receipt)) {
      try {
        const latest = await this.deps.readLatestTable();
        this.latestETag = latest.definitionETag;
        this.latestTable = latest;
        this.lastExternalTable = latest;
        this.externalConflictEpoch++;
        this.deps.setDefinitionETag?.(latest.definitionETag);
        const serverValue = op.readServerValue(latest);
        if (sameCell(serverValue, op.baseline)) {
          const retry = await attempt(latest.definitionETag, latest);
          if (retry.receipt?.status === "committed") {
            const nextETag = receiptDefinitionETag(retry.receipt) ?? latest.definitionETag;
            this.latestETag = nextETag;
            this.deps.setDefinitionETag?.(nextETag);
            await this.refreshAfterCommit(retry.receipt, latest.definitionETag, nextETag);
            op.onCommitted?.(retry.receipt, nextETag);
            return;
          }
          const retryProblem = receiptProblem(retry.receipt);
          op.onConflict?.(latest, retryProblem?.message || errorMessage(retry.err));
          return;
        }
        const firstProblem = receiptProblem(first.receipt);
        op.onConflict?.(latest, firstProblem?.message || errorMessage(first.err));
        return;
      } catch (reloadErr) {
        op.onError?.(errorMessage(reloadErr));
        return;
      }
    }

    const problem = receiptProblem(first.receipt);
    op.onError?.(problem?.message || errorMessage(first.err));
  }
}
