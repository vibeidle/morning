import { Label as LabelPrimitive, Switch as SwitchPrimitive, Checkbox as CheckboxPrimitive } from "radix-ui";
import { Check, ChevronRight } from "lucide-react";
import { useId, type ComponentProps, type ReactNode, type Ref } from "react";
import { cn } from "@/lib/utils";

const field =
  "w-full min-w-0 rounded-control border-0 bg-background px-3 text-sm shadow-none inset-ring-1 inset-ring-input transition-shadow duration-150 outline-none placeholder:text-muted-foreground focus:inset-ring-primary focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:inset-ring-destructive aria-invalid:focus:inset-ring-destructive";

export function Input({ className, ...props }: ComponentProps<"input">) {
  return <input className={cn(field, "h-8 py-1 text-base/[1.45]", className)} {...props} />;
}

export function Textarea({ className, ...props }: ComponentProps<"textarea">) {
  return <textarea className={cn(field, "min-h-20 py-2 leading-relaxed", className)} {...props} />;
}

export function NativeSelect({ className, ...props }: ComponentProps<"select">) {
  return <select className={cn(field, "select-chevron h-8 py-1 pr-8", className)} {...props} />;
}

export function Label({ className, ...props }: ComponentProps<typeof LabelPrimitive.Root>) {
  return <LabelPrimitive.Root className={cn("text-sm font-medium leading-none select-none", className)} {...props} />;
}

export function Switch({ className, ...props }: ComponentProps<typeof SwitchPrimitive.Root>) {
  return (
    <SwitchPrimitive.Root
      className={cn(
        "peer inline-flex h-5 w-9 shrink-0 items-center rounded-full border border-transparent shadow-xs transition-colors duration-150 outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:bg-primary data-[state=unchecked]:bg-input",
        className,
      )}
      {...props}
    >
      <SwitchPrimitive.Thumb className="pointer-events-none block size-4 rounded-full shadow-sm ring-0 transition-transform duration-150 data-[state=checked]:translate-x-4 data-[state=checked]:bg-primary-foreground data-[state=unchecked]:translate-x-0.5 data-[state=unchecked]:bg-background dark:data-[state=unchecked]:bg-foreground" />
    </SwitchPrimitive.Root>
  );
}

export function Checkbox({ className, ...props }: ComponentProps<typeof CheckboxPrimitive.Root>) {
  return (
    <CheckboxPrimitive.Root
      className={cn(
        "peer size-4 shrink-0 rounded-[4px] border border-input bg-background shadow-none outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50 data-[state=checked]:border-primary data-[state=checked]:bg-primary data-[state=checked]:text-primary-foreground",
        className,
      )}
      {...props}
    >
      <CheckboxPrimitive.Indicator className="flex items-center justify-center">
        <Check className="size-3 shrink-0 stroke-[3]" />
      </CheckboxPrimitive.Indicator>
    </CheckboxPrimitive.Root>
  );
}

/**
 * Field pairs a visible label with its control, helper text and an error linked via
 * aria-describedby. The render prop receives the generated id and describedby value.
 */
export function Field({
  label,
  hint,
  error,
  required,
  className,
  children,
  fieldKey,
}: {
  label: ReactNode;
  hint?: ReactNode;
  error?: string;
  required?: boolean;
  className?: string;
  children: (props: { id: string; "aria-describedby"?: string; "aria-invalid"?: boolean }) => ReactNode;
  /** Optional field key for focus-on-error, matching the form state key. */
  fieldKey?: string;
}) {
  const id = useId();
  const hintID = hint ? `${id}-hint` : undefined;
  const errorID = error ? `${id}-error` : undefined;
  const describedBy = [hintID, errorID].filter(Boolean).join(" ") || undefined;
  return (
    <div className={cn("grid min-w-0 content-start self-start gap-1.5", className)} data-field={fieldKey}>
      <Label htmlFor={id}>
        {label}
        {required && <span className="ml-0.5 text-destructive" aria-hidden="true">*</span>}
      </Label>
      {children({ id, "aria-describedby": describedBy, "aria-invalid": error ? true : undefined })}
      {hint && !error && (
        <p id={hintID} className="text-xs text-muted-foreground">{hint}</p>
      )}
      {error && (
        <p id={errorID} role="alert" className="text-xs text-destructive">{error}</p>
      )}
    </div>
  );
}

/**
 * FormRow arranges paired form fields in a container-query-driven multi-column grid with
 * top alignment (items-start) so helper text on one column never pushes an adjacent input down.
 */
export function FormRow({
  cols = 2,
  className,
  children,
}: {
  cols?: 1 | 2 | 3;
  className?: string;
  children: ReactNode;
}) {
  const gridClass =
    cols === 1
      ? "grid items-start gap-4"
      : cols === 3
        ? "grid items-start gap-4 @[640px]:grid-cols-3"
        : "grid items-start gap-4 @[496px]:grid-cols-2";
  return (
    <div className="@container min-w-0">
      <div className={cn(gridClass, className)}>{children}</div>
    </div>
  );
}

/**
 * FormSection groups related fields with an optional heading, short description,
 * trailing action, and consistent vertical rhythm.
 */
export function FormSection({
  title,
  description,
  action,
  divided = true,
  className,
  headingRef,
  headingTabIndex,
  children,
}: {
  title?: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
  divided?: boolean;
  className?: string;
  headingRef?: Ref<HTMLHeadingElement>;
  headingTabIndex?: number;
  children: ReactNode;
}) {
  return (
    <section
      className={cn(
        "grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-4",
        divided && "border-t border-border-subtle pt-5 first:border-t-0 first:pt-0",
        className,
      )}
    >
      {(title || description || action) && (
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="grid min-w-0 gap-1">
            {title && (
              <h3
                ref={headingRef}
                tabIndex={headingTabIndex}
                className="text-sm font-semibold text-foreground outline-none"
              >
                {title}
              </h3>
            )}
            {description && <p className="text-xs text-muted-foreground">{description}</p>}
          </div>
          {action && <div className="shrink-0">{action}</div>}
        </div>
      )}
      {children}
    </section>
  );
}

/**
 * FormAdvancedSection folds low-frequency settings into a native <details> block while
 * surfacing a concise live summary of effective values in the header.
 */
export function FormAdvancedSection({
  title,
  summary,
  open,
  defaultOpen = false,
  onOpenChange,
  className,
  children,
}: {
  title: ReactNode;
  summary?: ReactNode;
  open?: boolean;
  defaultOpen?: boolean;
  onOpenChange?: (open: boolean) => void;
  className?: string;
  children: ReactNode;
}) {
  const openProp = open !== undefined ? open : defaultOpen ? true : undefined;
  return (
    <details
      open={openProp}
      onToggle={onOpenChange ? (e) => onOpenChange(e.currentTarget.open) : undefined}
      className={cn(
        "group min-w-0 rounded-card border border-border-subtle bg-card/70 px-4 py-3",
        className,
      )}
    >
      <summary className="flex cursor-pointer list-none items-center justify-between gap-2 text-xs font-medium text-foreground select-none [&::-webkit-details-marker]:hidden">
        <span className="inline-flex min-w-0 items-center gap-1.5">
          <ChevronRight
            aria-hidden
            className="size-3.5 shrink-0 text-muted-foreground transition-transform duration-150 group-open:rotate-90"
          />
          <span className="shrink-0">{title}</span>
        </span>
        {summary && (
          <span className="min-w-0 truncate text-[11px] font-normal text-muted-foreground">
            {summary}
          </span>
        )}
      </summary>
      <div className="mt-4 grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-4 border-t border-border-subtle pt-4">
        {children}
      </div>
    </details>
  );
}
