import type { FormEvent, ReactNode } from "react";
import { PageHeader, type Action, type BreadcrumbSegment } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, type useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { cn } from "@/lib/utils";

type LeaveGuardController = ReturnType<typeof useDirtyLeaveGuard>;

/**
 * SettingsPageShell provides the full-height flex column frame for dedicated
 * settings detail, create, and edit routes under SettingsShell.
 */
export function SettingsPageShell({
  children,
  className,
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("flex min-h-0 flex-1 flex-col overflow-hidden", className)}>
      {children}
    </div>
  );
}

/**
 * SettingsPageContent renders the scrollable body constrained to --doc-width (896px)
 * with no outer card wrapper so <FormSection> blocks stack cleanly with top dividers.
 */
export function SettingsPageContent({
  children,
  className,
  bodyClassName,
}: {
  children: ReactNode;
  className?: string;
  bodyClassName?: string;
}) {
  return (
    <div className={cn("min-h-0 flex-1 overflow-y-auto overscroll-contain", className)}>
      <div
        data-settings-page-body=""
        className={cn(
          "mx-auto grid w-[calc(100%-2rem)] min-w-0 max-w-(--doc-width) grid-cols-[minmax(0,1fr)] content-start gap-6 py-6 docked:w-[calc(100%-3rem)] docked:py-7",
          bodyClassName,
        )}
      >
        {children}
      </div>
    </div>
  );
}

/**
 * SettingsEntityHeader renders the shared entity identity block at the top of
 * existing-entity settings pages: 40px icon tile, 18px semibold title (<h2>),
 * single-line status/metadata row, and optional summary description.
 */
export function SettingsEntityHeader({
  icon,
  title,
  meta,
  description,
  actions,
  className,
}: {
  icon: ReactNode;
  title: ReactNode;
  meta?: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  className?: string;
}) {
  return (
    <div data-settings-entity-header="" className={cn("flex items-start gap-3.5", className)}>
      <span
        aria-hidden="true"
        className="flex size-10 shrink-0 items-center justify-center rounded-card bg-muted text-foreground [&_svg]:size-5"
      >
        {icon}
      </span>
      <div className="grid min-w-0 flex-1 gap-1.5">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <h2 className="m-0 min-w-0 flex-1 text-lg leading-snug font-semibold wrap-anywhere text-foreground">
            {title}
          </h2>
          {actions && <div className="flex shrink-0 items-center gap-2">{actions}</div>}
        </div>
        {meta && (
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            {meta}
          </div>
        )}
        {description && (
          <p className="text-sm leading-relaxed text-muted-foreground">{description}</p>
        )}
      </div>
    </div>
  );
}

/**
 * SettingsListCard renders a single-layer rounded card list inside a <FormSection>
 * with subtle dividers and no nested card borders.
 */
export function SettingsListCard({
  children,
  className,
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={cn(
        "divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-card",
        className,
      )}
    >
      {children}
    </div>
  );
}

/**
 * SettingsListRow renders one >=52px row inside SettingsListCard: title and
 * description on the leading side, controls/status/actions on the trailing side.
 */
export function SettingsListRow({
  title,
  description,
  trailing,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  trailing?: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("flex min-h-[52px] items-center justify-between gap-3 px-3.5 py-2", className)}>
      <div className="grid min-w-0 flex-1 gap-0.5">
        <span className="text-sm font-medium text-foreground">{title}</span>
        {description && <span className="text-xs text-muted-foreground">{description}</span>}
      </div>
      {trailing && <div className="flex shrink-0 items-center gap-2">{trailing}</div>}
    </div>
  );
}

/**
 * SettingsSwitchRow renders a standard >=52px switch row inside SettingsListCard,
 * built directly on SettingsListRow.
 */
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
  return <SettingsListRow title={title} description={description} trailing={control} className={className} />;
}

/**
 * SettingsStickyFooter anchors the form action bar to the bottom edge of a
 * dedicated settings form page: secondary/destructive actions and dirty indicator
 * on the left, [Cancel] and primary submit action on the right.
 */
export function SettingsStickyFooter({
  left,
  status,
  actions,
  className,
}: {
  left?: ReactNode;
  status?: ReactNode;
  actions?: ReactNode;
  className?: string;
}) {
  return (
    <div
      data-settings-sticky-footer=""
      className={cn(
        "sticky bottom-0 z-10 shrink-0 border-t border-border-subtle bg-background/95 backdrop-blur",
        className,
      )}
    >
      <div className="mx-auto flex w-[calc(100%-2rem)] max-w-(--doc-width) flex-wrap items-center justify-between gap-3 py-3 docked:w-[calc(100%-3rem)]">
        <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs text-muted-foreground">
          {left}
          {left && status && <span aria-hidden="true">·</span>}
          {status}
        </div>
        {actions && <div className="ml-auto flex shrink-0 flex-wrap items-center gap-2">{actions}</div>}
      </div>
    </div>
  );
}

/**
 * SettingsFormShell combines a full-height <form> with a scrollable --doc-width
 * content column and a sticky bottom footer bar.
 */
export function SettingsFormShell({
  onSubmit,
  ariaLabel,
  footer,
  children,
  className,
  bodyClassName,
}: {
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  ariaLabel?: string;
  footer?: ReactNode;
  children: ReactNode;
  className?: string;
  bodyClassName?: string;
}) {
  return (
    <form
      aria-label={ariaLabel}
      noValidate
      onSubmit={onSubmit}
      className={cn("flex min-h-0 flex-1 flex-col overflow-hidden", className)}
    >
      <SettingsPageContent bodyClassName={bodyClassName}>{children}</SettingsPageContent>
      {footer}
    </form>
  );
}

/**
 * SettingsDedicatedFormPage provides the declarative site-wide dedicated-route
 * settings form skeleton: 44px PageHeader with breadcrumbs (no save action in topbar),
 * frameless 896px (--doc-width) vertical FormSection flow with grid overflow guard,
 * sticky bottom action bar, and DirtyLeaveDialog guard.
 */
export function SettingsDedicatedFormPage({
  title,
  crumbs,
  headerAction,
  headerStatus,
  footerLeft,
  footerRight,
  onSubmit,
  ariaLabel,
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
  ariaLabel?: string;
  leaveGuard?: LeaveGuardController;
  discardTitle?: string;
  discardDescription?: string;
  discardConfirmLabel?: string;
  discardCancelLabel?: string;
  className?: string;
  children: ReactNode;
}) {
  const footer =
    footerLeft || footerRight ? (
      <SettingsStickyFooter left={footerLeft} actions={footerRight} />
    ) : null;

  return (
    <SettingsPageShell>
      <PageHeader
        title={title}
        crumbs={crumbs}
        status={headerStatus}
        secondary={headerAction ? [headerAction] : undefined}
      />

      {onSubmit ? (
        <SettingsFormShell
          onSubmit={onSubmit}
          ariaLabel={ariaLabel}
          footer={footer}
          bodyClassName={className}
        >
          {children}
        </SettingsFormShell>
      ) : (
        <>
          <SettingsPageContent bodyClassName={className}>{children}</SettingsPageContent>
          {footer}
        </>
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
    </SettingsPageShell>
  );
}

/**
 * SettingsLoadErrorCard renders a compact single-row load failure card matching
 * the >=52px list row geometry with a trailing Retry button.
 */
export function SettingsLoadErrorCard({
  title,
  reason,
  retryLabel,
  onRetry,
  dataAttr,
}: {
  title: ReactNode;
  reason: ReactNode;
  retryLabel: string;
  onRetry: () => void;
  dataAttr?: Record<string, string>;
}) {
  return (
    <div
      role="alert"
      {...dataAttr}
      className="flex min-h-[52px] items-center gap-3 rounded-card border border-border-subtle bg-card px-3.5 py-2"
    >
      <div className="grid min-w-0 flex-1 gap-0.5">
        <span className="text-sm font-medium text-foreground">{title}</span>
        <span className="text-xs text-muted-foreground wrap-anywhere">{reason}</span>
      </div>
      <Button type="button" variant="outline" size="sm" onClick={onRetry}>
        {retryLabel}
      </Button>
    </div>
  );
}

/**
 * SettingsConditionalSavePage provides the shared Alerts/Notifications layout where the
 * sticky save footer sits at the end of the scrollable body (outside <form>, submitting via
 * form={formId}) and appears only while dirty, saving, or showing a save error.
 */
export function SettingsConditionalSavePage({
  title,
  formId,
  showFooter,
  isSaving,
  saveError,
  unsavedLabel,
  cancelLabel,
  saveLabel,
  onCancel,
  leaveGuard,
  discardTitle,
  discardConfirmLabel,
  discardCancelLabel,
  children,
}: {
  title: string;
  formId: string;
  showFooter: boolean;
  isSaving: boolean;
  saveError?: string;
  unsavedLabel: string;
  cancelLabel: string;
  saveLabel: string;
  onCancel: () => void;
  leaveGuard?: LeaveGuardController;
  discardTitle?: string;
  discardConfirmLabel?: string;
  discardCancelLabel?: string;
  children: ReactNode;
}) {
  return (
    <SettingsPageShell>
      <PageHeader title={title} />

      <SettingsPageContent
        className="scroll-pb-16"
        bodyClassName={cn(
          "min-h-full grid-rows-[1fr]",
          showFooter ? "pb-0 docked:pb-0" : "pb-20 docked:pb-20",
        )}
      >
        <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] content-start gap-6">
          {children}
        </div>
        {showFooter && (
          <SettingsStickyFooter
            className="-mx-4 docked:-mx-6"
            left={
              saveError ? (
                <span role="alert" className="text-destructive wrap-anywhere">
                  {saveError}
                </span>
              ) : (
                <span role="status" className="text-foreground">
                  {unsavedLabel}
                </span>
              )
            }
            actions={
              <>
                <Button
                  type="button"
                  variant="outline"
                  disabled={isSaving}
                  onClick={onCancel}
                >
                  {cancelLabel}
                </Button>
                <Button
                  type="submit"
                  form={formId}
                  loading={isSaving}
                  disabled={isSaving}
                >
                  {saveLabel}
                </Button>
              </>
            }
          />
        )}
      </SettingsPageContent>

      {leaveGuard && (
        <DirtyLeaveDialog
          open={leaveGuard.open}
          title={discardTitle}
          description=""
          confirmLabel={discardConfirmLabel}
          cancelLabel={discardCancelLabel}
          onConfirmLeave={leaveGuard.confirmLeave}
          onStay={leaveGuard.stay}
        />
      )}
    </SettingsPageShell>
  );
}
