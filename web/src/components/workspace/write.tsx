import { createContext, useCallback, useContext, useEffect, useId, useRef, useState } from "react";
import { ApiError, errorMessage } from "@/lib/api";
import { readReceipt, requestID, workspaceLink, type Receipt, type Problem } from "@/lib/workspace";
import { translateWorkspaceError } from "@/locales/errors";
import { useLocale } from "@/locales/runtime";
import { wt } from "@/locales/workspace";
import { optionRange } from "@/lib/workspace-fields";
import { Button } from "@/components/ui/button";
import { StatusBadge, TechInfo } from "@/components/common";
import { shared } from "@/locales/shared";

export type WorkspaceWriteRegistry = {
  register: (id: string, blocked: boolean) => void;
  blocked: () => boolean;
};

export const WorkspacePending = createContext<WorkspaceWriteRegistry>({ register: () => {}, blocked: () => false });

export function useWorkspacePending() {
  const ids = useRef(new Set<string>());
  const [count, setCount] = useState(0);
  const register = useCallback((id: string, pending: boolean) => {
    if (pending) ids.current.add(id); else ids.current.delete(id);
    setCount(ids.current.size);
  }, []);
  return { register, blocked: () => ids.current.size > 0, count };
}

export function keyAdmissible(id: string | undefined, now = Date.now()) {
  if (!id) return false;
  const age = now - parseInt(id.replaceAll("-", "").slice(0, 12), 16);
  return age >= -5 * 60_000 && age <= 7 * 86400_000;
}

export function isReceipt(value: unknown): value is Receipt {
  return !!value && typeof value === "object" && "requestID" in value && "status" in value;
}
export function receiptProblem(r?: Receipt): Problem | undefined {
  return r?.items?.find((i) => i.status === "failed" && i.error)?.error ?? r?.error;
}
export function ProblemView({ problem }: { problem?: Problem }) {
  useLocale();
  if (!problem) return null;
  return (
    <div role="alert" className="break-words text-sm text-destructive">
      <p>{problem.code ? translateWorkspaceError(problem.code, problem.message) : problem.message}</p>
      {problem.optionsPage && <p>{optionRange(problem.optionsPage, problem.validOptions?.length ?? 0)}</p>}
      <p>
        {problem.code} {problem.operationIndex != null && `${wt("Operation")} ${problem.operationIndex + 1}`}{" "}
        {problem.fieldPath} {problem.fieldID} {problem.rowID} {problem.layer}{" "}
        {problem.actual != null &&
          problem.limit != null &&
          `${problem.actual} / ${problem.limit} ${problem.unit ?? ""}`}
      </p>
    </div>
  );
}
export function ReceiptStatus({ receipt }: { receipt: Receipt }) {
  const changed = receipt.items?.some(item => item.status === "applied" && !["check", "checkRow"].includes(item.action) && !(item.action === "deleteWhere" && item.count === 0));
  if (receipt.status === "partial") return <strong>{changed ? wt("Partial") : shared.statusPartialResult}</strong>;
  return <StatusBadge status={receipt.status === "committed" && !changed ? "succeeded" : receipt.status} />;
}
export function ReceiptView({ receipt }: { receipt: Receipt }) {
  const labels: Record<string, string> = {
    applied: wt("Applied"),
    unchanged: wt("Unchanged"),
    failed: wt("Failed"),
    rolled_back: wt("RolledBack"),
    not_executed: wt("NotExecuted"),
  };
  return (
    <section
      aria-label={wt("Receipt")}
      className="space-y-2 rounded-lg border p-3 text-sm"
      aria-live="polite"
    >
      <ReceiptStatus receipt={receipt} />
      <TechInfo items={[[wt("RequestID"), receipt.requestID]]} />
      {receipt.status === "failed" && <p>{wt("NothingSaved")}</p>}
      {receipt.currentResourceMissing && <p>{wt("MissingResource")}</p>}
      <ProblemView problem={receipt.error} />
      {(receipt.items ?? []).map((item, i) => (
        <div key={i}>
          <span>
            {wt("Operation")}{" "}
            {(item.operationIndex ?? item.sectionIndex ?? i) + 1}:{" "}
            {labels[item.status ?? ""] ?? item.status} {item.path} {item.nodeID}{" "}
            {receipt.status === "committed" && ["applied", "unchanged"].includes(item.status) && item.nodeID && item.rowID && !item.action?.toLowerCase().includes("delete")
              ? <a className="underline" href={workspaceLink(`morning://tables/${item.nodeID}/rows/${item.rowID}`)}>{item.rowID}</a>
              : item.rowID}
          </span>
          {item.values != null && <pre className="whitespace-pre-wrap break-all">{JSON.stringify(item.values, null, 2)}</pre>}
          <ProblemView problem={item.error} />
        </div>
      ))}
    </section>
  );
}

type State = {
  phase: "idle" | "sending" | "unknown" | "checking" | "settled";
  id?: string;
  receipt?: Receipt;
  problem?: Problem;
  error?: unknown;
  errorKey?: "ReadMismatch";
  missing?: boolean;
};
export function useWorkspaceWrite(settled?: (receipt?: Receipt, problem?: Problem) => void, registry?: WorkspaceWriteRegistry) {
  const [state, setState] = useState<State>({ phase: "idle" });
  const inherited = useContext(WorkspacePending);
  const { register, blocked: globallyBlocked } = registry ?? inherited,
    componentID = useId();
  const pending = ["sending", "checking", "unknown"].includes(state.phase);
  useEffect(() => {
    register(componentID, pending);
    return () => register(componentID, false);
  }, [componentID, pending, register]);
  const current = useRef(state);
  const send = useRef<(() => Promise<Receipt>) | undefined>(undefined);
  const replayGuard = useRef<(() => boolean) | undefined>(undefined);
  const onSettled = useRef(settled);
  onSettled.current = settled;
  const publish = (next: State) => {
    current.current = next;
    register(componentID, ["sending", "checking", "unknown"].includes(next.phase));
    setState(next);
  };
  const receive = (receipt?: Receipt, error?: unknown, checking = false) => {
    const previous = current.current;
    const known = receipt ?? (error instanceof ApiError && isReceipt(error.data) ? error.data : undefined);
    if (checking && known && known.requestID !== previous.id) {
      publish({ phase: "unknown", id: previous.id, errorKey: "ReadMismatch" });
      return;
    }
    if (known && ["committed", "partial", "failed"].includes(known.status ?? "")) {
      const problem = receiptProblem(known);
      publish({ phase: "settled", id: previous.id, receipt: known, problem });
      onSettled.current?.(known, problem);
      return;
    }
    if (
      known ||
      (error instanceof ApiError &&
        ["in_progress", "outcome_unknown", "expired_request"].includes((error.data as Problem)?.code)) ||
      checking ||
      !(error instanceof ApiError) ||
      error.status >= 500
    ) {
      publish({
        phase: "unknown",
        id: previous.id,
        receipt: known,
        error,
        missing: checking && error instanceof ApiError && error.status === 404,
      });
      return;
    }
    const problem = error.data as Problem | undefined;
    publish({
      phase: "settled",
      id: previous.id,
      problem,
      error,
    });
    onSettled.current?.(undefined, problem);
  };
  const execute = async () => {
    publish({ phase: "sending", id: current.current.id });
    try {
      receive(await send.current!());
    } catch (e) {
      receive(undefined, e);
    }
  };
  const blocked = () => ["sending", "checking", "unknown"].includes(current.current.phase);
  const replayable = () => current.current.phase === "unknown" && current.current.missing &&
    keyAdmissible(current.current.id) && (replayGuard.current?.() ?? true);
  return {
    state,
    dismiss: () => {
      if (!blocked()) publish({ phase: "idle" });
    },
    blocked: blocked() || globallyBlocked(),
    begin: async (build: (id: string) => () => Promise<Receipt>, canReplay?: () => boolean) => {
      if (blocked() || globallyBlocked()) return;
      const id = requestID();
      replayGuard.current = canReplay;
      send.current = build(id);
      publish({ phase: "sending", id });
      await execute();
    },
    check: async () => {
      if (current.current.phase !== "unknown") return;
      publish({ ...current.current, phase: "checking" });
      try {
        receive(
          await readReceipt(current.current.id!),
          undefined,
          true,
        );
      } catch (e) {
        receive(undefined, e, true);
      }
    },
    replayable,
    resend: async () => {
      if (replayable()) await execute();
    },
  };
}
export function WriteView({ write, lookupOnly = false }: { write: ReturnType<typeof useWorkspaceWrite>; lookupOnly?: boolean }) {
  useLocale();
  const { state } = write;
  const resolvedError = state.errorKey ? wt(state.errorKey) : state.error !== undefined ? errorMessage(state.error) : undefined;
  if (state.phase === "idle") return null;
  if (state.phase === "sending" || state.phase === "checking")
    return <p role="status">{wt("Sending")} {lookupOnly && <code>{state.id}</code>}</p>;
  if (state.phase === "unknown")
    return (
      <section role="alert" className="space-y-2 rounded-lg border p-3">
        <StatusBadge status="outcome_unknown" />
        <p>{wt("UnknownHint")}</p>
      <TechInfo items={[[wt("RequestID"), state.id]]} />
        <p>{state.missing ? wt("MissingReceipt") : resolvedError}</p>
        <div className="flex flex-wrap gap-2">
          <Button onClick={() => void write.check()}>{wt("CheckReceipt")}</Button>
          {!lookupOnly && write.replayable() && (
            <Button variant="outline" onClick={() => void write.resend()}>
              {wt("SendAgain")}
            </Button>
          )}
        </div>
      </section>
    );
  if (state.receipt) return <ReceiptView receipt={state.receipt} />;
  return (
    <div role="alert">
      <p>
        {wt("Failed")}: {resolvedError}
      </p>
      <ProblemView problem={state.problem} />
    </div>
  );
}
