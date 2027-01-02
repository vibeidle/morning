import { AlertDialog as AlertPrimitive, Dialog as DialogPrimitive } from "radix-ui";
import { X } from "lucide-react";
import { useState, type ComponentProps, type ReactNode } from "react";
import { errorMessage } from "@/lib/api";
import { cn } from "@/lib/utils";
import { shared } from "@/locales/shared";
import { Button } from "./button";

export const Dialog = DialogPrimitive.Root;
export const DialogTitle = DialogPrimitive.Title;
export const DialogDescription = DialogPrimitive.Description;

const overlay = "fixed inset-0 z-50 bg-scrim data-[state=open]:animate-in data-[state=open]:fade-in-0 data-[state=closed]:animate-out data-[state=closed]:fade-out-0";
const panel =
  "fixed top-[50%] left-[50%] z-50 grid max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] translate-x-[-50%] translate-y-[-50%] gap-4 overflow-y-auto rounded-xl border bg-popover p-5 text-popover-foreground shadow-dialog duration-200 data-[state=open]:animate-in data-[state=open]:fade-in-0 data-[state=open]:zoom-in-[0.97] data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=closed]:zoom-out-[0.97] data-[state=closed]:duration-150";

export function DialogContent({ className, children, wide, closeLabel = shared.dialogClose, overlayClassName, animated = true, ...props }: ComponentProps<typeof DialogPrimitive.Content> & { wide?: boolean; closeLabel?: string | false; overlayClassName?: string; animated?: boolean }) {
  return (
    <DialogPrimitive.Portal>
      <DialogPrimitive.Overlay className={cn(overlay, !animated && "data-[state=closed]:!animate-none", overlayClassName)} />
      <DialogPrimitive.Content className={cn(panel, wide ? "max-w-3xl has-[>form]:max-w-readable" : "max-w-lg", !animated && "data-[state=closed]:!animate-none", className)} {...props}>
        {children}
        {closeLabel && <DialogPrimitive.Close className="absolute top-4 right-4 rounded-sm p-1 text-muted-foreground opacity-80 transition-opacity hover:opacity-100 focus-visible:ring-2 focus-visible:ring-ring outline-none" aria-label={closeLabel}>
          <X className="size-4" />
        </DialogPrimitive.Close>}
      </DialogPrimitive.Content>
    </DialogPrimitive.Portal>
  );
}

export function DialogHeader({ title, description, spacious = false, titleClassName }: { title: ReactNode; description?: ReactNode; spacious?: boolean; titleClassName?: string }) {
  return (
    <div className={cn("grid", spacious ? "gap-2" : "gap-1 pr-6")}>
      <DialogPrimitive.Title className={cn("font-semibold", spacious ? "text-doc leading-[1.45]" : "text-base", titleClassName)}>{title}</DialogPrimitive.Title>
      {description ? (
        <DialogPrimitive.Description className={cn("text-muted-foreground", spacious ? "text-base leading-[1.45]" : "text-sm")}>{description}</DialogPrimitive.Description>
      ) : (
        <DialogPrimitive.Description className="sr-only">{title}</DialogPrimitive.Description>
      )}
    </div>
  );
}

export function DialogFooter({ className, ...props }: ComponentProps<"div">) {
  return <div className={cn("flex flex-col-reverse gap-2 sm:flex-row sm:justify-end", className)} {...props} />;
}

/**
 * ConfirmDialog uses Radix's Cancel autofocus. The action stays pending
 * until the promise settles so the dialog cannot be double-submitted.
 */
export function ConfirmDialog({
  trigger,
  title,
  description,
  confirmLabel,
  cancelLabel,
  destructive = true,
  onConfirm,
  open: controlledOpen,
  onOpenChange,
  onCloseAutoFocus,
}: {
  trigger?: ReactNode;
  title: ReactNode;
  description?: ReactNode;
  confirmLabel: string;
  cancelLabel?: string;
  destructive?: boolean;
  onConfirm: () => Promise<unknown> | void;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  onCloseAutoFocus?: ComponentProps<typeof AlertPrimitive.Content>["onCloseAutoFocus"];
}) {
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const changeOpen = onOpenChange ?? setOpen;
  return (
    <AlertPrimitive.Root open={controlledOpen ?? open} onOpenChange={next => {
      if (pending) return;
      setError("");
      changeOpen(next);
    }}>
      {trigger && <AlertPrimitive.Trigger asChild>{trigger}</AlertPrimitive.Trigger>}
      <AlertPrimitive.Portal>
        <AlertPrimitive.Overlay className={overlay} />
        <AlertPrimitive.Content
          className={cn(panel, "max-w-md")}
          {...(description === "" ? { "aria-describedby": undefined } : {})}
          onCloseAutoFocus={onCloseAutoFocus}
        >
          <div className="grid gap-1.5">
            <AlertPrimitive.Title className="text-base font-semibold wrap-anywhere">{title}</AlertPrimitive.Title>
            {description !== "" && (
              <AlertPrimitive.Description className="text-sm text-muted-foreground">{description ?? shared.deleteCannotUndo}</AlertPrimitive.Description>
            )}
          </div>
          {error && <p role="alert" className="text-sm text-destructive whitespace-pre-wrap wrap-anywhere">{error}</p>}
          <DialogFooter>
            <AlertPrimitive.Cancel asChild>
              <Button variant="outline" disabled={pending}>{cancelLabel ?? shared.cancel}</Button>
            </AlertPrimitive.Cancel>
            <Button
              variant={destructive ? "destructive" : "default"}
              disabled={pending}
              onClick={async () => {
                setPending(true);
                setError("");
                try {
                  await onConfirm();
                  changeOpen(false);
                } catch (reason) {
                  setError(errorMessage(reason));
                } finally {
                  setPending(false);
                }
              }}
            >
              {pending ? shared.processing : confirmLabel}
            </Button>
          </DialogFooter>
        </AlertPrimitive.Content>
      </AlertPrimitive.Portal>
    </AlertPrimitive.Root>
  );
}
