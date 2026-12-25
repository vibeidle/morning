import { useCallback, useEffect, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/ui/dialog";
import { useLeaveGuard } from "@/lib/leave-guard";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

/**
 * useNotifyDirty reports a child form or editor's dirty state to an ancestor leave guard.
 */
export function useNotifyDirty(dirty: boolean, onDirtyChange?: (dirty: boolean) => void) {
  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);
}

/**
 * useDirtyLeaveGuard binds a form's dirty state to TanStack Router navigation blocking,
 * browser beforeunload, and desktop Cmd+R / View -> Reload via useLeaveGuard,
 * paired with a ConfirmDialog so users never silently lose unsaved edits.
 */
export function useDirtyLeaveGuard(dirty: boolean) {
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;
  const bypassRef = useRef(false);
  const pendingRef = useRef<((block: boolean) => void) | null>(null);
  const [open, setOpen] = useState(false);

  const ask = useCallback((): boolean | Promise<boolean> => {
    if (bypassRef.current || !dirtyRef.current) return false;
    return new Promise<boolean>((resolve) => {
      pendingRef.current?.(true);
      pendingRef.current = resolve;
      setOpen(true);
    });
  }, []);

  useLeaveGuard({
    shouldBlockFn: () => ask(),
    shouldBlockReload: () => ask(),
    enableBeforeUnload: () => !bypassRef.current && dirtyRef.current,
  });

  const allowNextNavigation = useCallback(() => {
    bypassRef.current = true;
    const fn = pendingRef.current;
    pendingRef.current = null;
    setOpen(false);
    fn?.(false);
  }, []);

  const confirmLeave = useCallback(() => {
    const fn = pendingRef.current;
    pendingRef.current = null;
    setOpen(false);
    fn?.(false);
  }, []);

  const stay = useCallback(() => {
    const fn = pendingRef.current;
    pendingRef.current = null;
    setOpen(false);
    fn?.(true);
  }, []);

  return { open, allowNextNavigation, confirmLeave, stay };
}

export function DirtyLeaveDialog({
  open,
  title,
  description,
  confirmLabel,
  cancelLabel,
  onConfirmLeave,
  onStay,
}: {
  open: boolean;
  title?: string;
  description?: string;
  confirmLabel?: string;
  cancelLabel?: string;
  onConfirmLeave: () => void;
  onStay: () => void;
}) {
  useLocale();
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(next) => {
        if (!next) onStay();
      }}
      title={title ?? shared.discardChangesTitle}
      description={description ?? shared.discardChangesDesc}
      confirmLabel={confirmLabel ?? shared.discardAndLeave}
      cancelLabel={cancelLabel}
      destructive
      onConfirm={async () => {
        onConfirmLeave();
      }}
    />
  );
}
