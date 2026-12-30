import type { FormEvent, ReactNode } from "react";
import { PageHeader, type Action, type BreadcrumbSegment } from "@/components/layout/page";
import { DirtyLeaveDialog, type useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { cn } from "@/lib/utils";

type LeaveGuardController = ReturnType<typeof useDirtyLeaveGuard>;

/**
 * SettingsFormShell provides the site-wide unified dedicated-route settings form skeleton:
 * 44px PageHeader with breadcrumbs (no save action in topbar), unboxed max-w-(--doc-width)
 * vertical FormSection flow, sticky bottom action bar, and DirtyLeaveDialog guard.
 */
export function SettingsFormShell({
  title,
  crumbs,
  headerAction,
  headerStatus,
  footerLeft,
  footerRight,
  onSubmit,
  leaveGuard,
  discardTitle,
  discardDescription,
  discardConfirmLabel,
  discardCancelLabel,
  className,
  children,
}: {
  title: string;
  crumbs?: BreadcrumbSegment[];
  headerAction?: Action;
  headerStatus?: ReactNode;
  footerLeft?: ReactNode;
  footerRight?: ReactNode;
  onSubmit?: (event: FormEvent<HTMLFormElement>) => void;
  leaveGuard?: LeaveGuardController;
  discardTitle?: string;
  discardDescription?: string;
  discardConfirmLabel?: string;
  discardCancelLabel?: string;
  className?: string;
  children: ReactNode;
}) {
  const body = (
    <div className="mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) flex-1 py-6 docked:w-[calc(100%-3rem)] docked:py-7">
      <div className={cn("grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-6", className)}>
        {children}
      </div>
    </div>
  );

  const footer = (footerLeft || footerRight) && (
    <div
      data-settings-form-footer=""
      className="sticky bottom-0 z-10 mt-auto shrink-0 border-t border-border bg-background/95 backdrop-blur-xs"
    >
      <div className="mx-auto flex w-[calc(100%-2rem)] max-w-(--doc-width) flex-wrap items-center justify-between gap-3 py-3 docked:w-[calc(100%-3rem)]">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
          {footerLeft}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">{footerRight}</div>
      </div>
    </div>
  );

  return (
    <div className="flex min-h-full flex-1 flex-col">
      <PageHeader
        title={title}
        crumbs={crumbs}
        status={headerStatus}
        secondary={headerAction ? [headerAction] : undefined}
      />

      {onSubmit ? (
        <form onSubmit={onSubmit} noValidate className="flex min-h-0 flex-1 flex-col">
          {body}
          {footer}
        </form>
      ) : (
        <div className="flex min-h-0 flex-1 flex-col">
          {body}
          {footer}
        </div>
      )}

      {leaveGuard && (
        <DirtyLeaveDialog
          open={leaveGuard.open}
          title={discardTitle}
          description={discardDescription}
          confirmLabel={discardConfirmLabel}
          cancelLabel={discardCancelLabel}
          onConfirmLeave={leaveGuard.confirmLeave}
          onStay={leaveGuard.stay}
        />
      )}
    </div>
  );
}

/** EntityIdentityHeader renders the unified 40px icon + 18px title + status meta strip on edit/receipt pages. */
export function EntityIdentityHeader({
  icon,
  title,
  meta,
  className,
}: {
  icon: ReactNode;
  title: ReactNode;
  meta?: ReactNode;
  className?: string;
}) {
  return (
    <div data-entity-identity-header="" className={cn("flex min-w-0 items-start gap-3.5", className)}>
      <span
        aria-hidden
        className="inline-flex size-10 shrink-0 items-center justify-center rounded-lg bg-muted text-foreground"
      >
        {icon}
      </span>
      <div className="grid min-w-0 flex-1 gap-1.5">
        <h2 className="text-lg font-semibold leading-snug text-foreground wrap-anywhere">{title}</h2>
        {meta && (
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
            {meta}
          </div>
        )}
      </div>
    </div>
  );
}

/** SettingsListCard wraps a single-layer list of switch or info rows inside a FormSection. */
export function SettingsListCard({
  children,
  className,
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card", className)}>
      {children}
    </div>
  );
}

/** SettingsSwitchRow renders a standard >=52px switch row with label and description on the left and control on the right. */
export function SettingsSwitchRow({
  title,
  description,
  control,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  control: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("flex min-h-[52px] items-center justify-between gap-3 px-3.5 py-2.5", className)}>
      <div className="grid min-w-0 flex-1 gap-0.5">
        <span className="text-sm font-medium text-foreground">{title}</span>
        {description && <span className="text-xs text-muted-foreground">{description}</span>}
      </div>
      <div className="shrink-0">{control}</div>
    </div>
  );
}
