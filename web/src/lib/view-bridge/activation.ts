import { toast } from "sonner";
import { pt } from "@/locales/plugins";
import { BridgeCodeError, type BridgeOpContext } from "./types";

interface PendingActivation {
  owner: object;
  toastID: string | number;
  cancel: () => void;
}

let pending: PendingActivation | null = null;

export function cancelPendingActivation(owner: object): void {
  if (pending?.owner !== owner) return;
  const current = pending;
  pending = null;
  toast.dismiss(current.toastID);
  current.cancel();
}

export function runWithActivation<T>(
  ctx: Pick<BridgeOpContext, "owner" | "live" | "takeHostUserActivation">,
  message: string,
  actionLabel: string,
  run: () => Promise<T>,
): Promise<T> {
  if (!ctx.live().visible) {
    return Promise.reject(new Error(pt("ViewNotVisibleError")));
  }
  if (ctx.takeHostUserActivation()) {
    return run();
  }
  return new Promise<T>((resolve, reject) => {
    let settled = false;
    let entry: PendingActivation | null = null;
    if (pending) {
      const previous = pending;
      pending = null;
      toast.dismiss(previous.toastID);
      previous.cancel();
    }

    const cancel = () => {
      if (settled) return;
      settled = true;
      if (pending === entry) {
        pending = null;
      }
      reject(new BridgeCodeError("canceled", pt("ViewActionCanceled")));
    };

    const onClick = () => {
      if (settled) return;
      settled = true;
      if (pending === entry) {
        pending = null;
      }
      void run().then(resolve, reject);
    };

    const toastID = toast(message, {
      duration: 10_000,
      action: {
        label: actionLabel,
        onClick,
      },
      onDismiss: cancel,
      onAutoClose: cancel,
    });

    if (!settled) {
      entry = { owner: ctx.owner, toastID, cancel };
      pending = entry;
    }
  });
}
