import { on, rect } from "./dom";
import { initTriggerTracker, restoreReturnTarget, snapshotReturnTarget } from "./trigger";

const NON_MODAL_ERROR =
  "morning-kit: bindDialog requires a modal <dialog> opened via showModal(); non-modal open detected.";

const knownModalDialogs = new WeakSet<HTMLDialogElement>();

function isDialogModal(dialog: HTMLDialogElement): boolean {
  try {
    return dialog.matches(":modal");
  } catch {
    return knownModalDialogs.has(dialog);
  }
}

function isOutside(dialog: HTMLDialogElement, x: number, y: number): boolean {
  const r = rect(dialog);
  return x < r.left || x > r.right || y < r.top || y > r.bottom;
}

/** Binds modal open/close, drag-safe backdrop dismissal, focus restoration, and non-modal misuse diagnostics to a native <dialog>. */
export function bindDialog(
  dialog: HTMLDialogElement,
  options?: MorningKitDialogOptions,
): MorningKitDialogController {
  initTriggerTracker();
  const closeOnBackdrop = options?.closeOnBackdrop ?? true;
  let returnTarget: HTMLElement | null = null;
  let backdropDown = false;
  let nonModalLogged = false;
  let disposed = false;

  const checkNonModal = (): void => {
    if (!nonModalLogged && dialog.open && !isDialogModal(dialog)) {
      nonModalLogged = true;
      console.error(NON_MODAL_ERROR);
    }
  };

  const cleanups = [
    on(dialog, "pointerdown", ((e: PointerEvent) => {
      backdropDown = closeOnBackdrop && dialog.open && e.target === dialog && isOutside(dialog, e.clientX, e.clientY);
    }) as EventListener),
    on(dialog, "pointercancel", () => {
      backdropDown = false;
    }),
    on(dialog, "click", ((e: MouseEvent) => {
      const started = backdropDown;
      backdropDown = false;
      if (closeOnBackdrop && started && dialog.open && e.target === dialog && isOutside(dialog, e.clientX, e.clientY)) {
        dialog.close();
      }
    }) as EventListener),
    on(dialog, "close", () => {
      backdropDown = false;
      knownModalDialogs.delete(dialog);
      const target = returnTarget;
      returnTarget = null;
      restoreReturnTarget(target);
      options?.onClose?.();
    }),
  ];

  let observer: MutationObserver | null = null;
  if (typeof MutationObserver === "function") {
    observer = new MutationObserver(checkNonModal);
    observer.observe(dialog, { attributes: true, attributeFilter: ["open"] });
  }
  checkNonModal();

  return {
    open(trigger?: Element | null): void {
      if (disposed) return;
      if (dialog.open) {
        checkNonModal();
        return;
      }
      returnTarget = snapshotReturnTarget(trigger);
      backdropDown = false;
      knownModalDialogs.add(dialog);
      dialog.showModal();
    },
    close(returnValue?: string): void {
      if (disposed || !dialog.open) return;
      if (returnValue === undefined) dialog.close();
      else dialog.close(returnValue);
    },
    dispose(): void {
      if (disposed) return;
      disposed = true;
      backdropDown = false;
      returnTarget = null;
      for (const fn of cleanups) fn();
      observer?.disconnect();
      observer = null;
    },
  };
}
