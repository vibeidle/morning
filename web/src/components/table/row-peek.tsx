import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { ArrowDown, ArrowUp, ChevronDown, ChevronRight, Copy, Link2, Maximize2, MoreHorizontal, PanelRight, Pencil, Square, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ConfirmDialog, Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { NativeSelect } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
import { RecordHeaderPluginActions } from "@/components/plugins/table-plugin-actions";
import { copyTextToClipboard } from "@/lib/clipboard";
import { readOnly, workspaceLink } from "@/lib/workspace";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import { referenceKind, rowTitle, type FieldInfo, type Row, type Table, type View } from "@/lib/workspace-rows";
import { cn, formatRelative } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import { CellSurface, displayCellValue, type CellSurfaceHandle } from "./cell-surface";
import { FieldIcon } from "./field-icon";
import { RecordDetailPluginPanels } from "./record-detail-plugin-panels";
import {
  effectiveRecordPageMode,
  resolveRecordPageLayout,
  type RecordPageConfigInput,
  type RecordPageMode,
  type ResolvedRecordPageSection,
} from "./record-page";
import { RecordPageDesigner, sectionTitleSizeClass, sectionToneClass } from "./record-page-designer";

const MODAL_FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function getModalFocusables(container: HTMLElement): HTMLElement[] {
  return Array.from(container.querySelectorAll<HTMLElement>(MODAL_FOCUSABLE_SELECTOR)).filter(
    el => !el.hasAttribute("disabled") && !el.closest('[aria-hidden="true"], [hidden], [inert]'),
  );
}

function isInsideNestedOverlay(node: EventTarget | null, modalRoot: HTMLElement | null): boolean {
  if (!(node instanceof Element)) return false;
  if (modalRoot?.contains(node)) return false;
  return !!node.closest(
    '[data-radix-popper-content-wrapper], [role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]',
  );
}

export function rowDetailsTitle(table: Table, row: Row, refs?: WorkspaceRefs) {
  return rowTitle(table, row, `${table.name} · ${formatRelative(row.meta?.createdAt) || wt("Row")}`, refs);
}

function RowAttribution({ meta, refs }: { meta: NonNullable<Row["meta"]>; refs?: WorkspaceRefs }) {
  const principal = meta.updatedBy;
  const name = principal ? refs?.principals?.[principal]?.name : undefined;
  const stamp = meta.updatedAt;
  const relative = formatRelative(stamp);
  if (!principal && !relative) return null;
  const editor = principal === "local_admin" ? wt("LocalRowEditor") : name || wt("UnknownRowEditor");
  return <p className="mt-4 px-1.5 text-xs text-faint">{formatMessage(wt("RowEditedBy"), { name: editor })}{relative && <> · <time dateTime={stamp} title={stamp}>{relative}</time></>}</p>;
}

export type RowPeekTarget = {
  rowID: string;
  row?: Row;
  fieldPath?: string;
  error: boolean;
  retry: () => void;
};

export type RowPeekNavigation = {
  rowIDs: string[];
  onClose: () => void;
  onFullPage?: () => void;
  navigate: (id: string) => void;
  canLoadNeighbors?: boolean;
  onLoadNeighbor?: (direction: "previous" | "next") => void;
};

export type RowPeekActions = {
  deleting: boolean;
  addProperty: ReactNode;
  rowOperation: ReactNode;
  deleteRow?: (row: Pick<Row, "rowID" | "etag">, name: string) => Promise<void>;
  onSaveRecordPage?: (
    next: RecordPageConfigInput | null,
    onCommitted: () => void,
    onFailed?: (message: string) => void,
  ) => void;
  savingRecordPage?: boolean;
};

export type RowPeekProps = {
  panelRef: RefObject<HTMLElement | null>;
  table: Table;
  view: View;
  surface: CellSurfaceHandle;
  target: RowPeekTarget;
  fullPage: boolean;
  navigation: RowPeekNavigation;
  actions: RowPeekActions;
  mode?: RecordPageMode;
  onModeChange?: (mode: RecordPageMode) => void;
  designerPortalContainer?: HTMLElement | null;
};

export function RecordOpenPage({
  panelRef,
  table,
  view,
  surface,
  target,
  fullPage,
  navigation,
  actions,
  mode: controlledMode,
  onModeChange,
  designerPortalContainer,
}: RowPeekProps) {
  const { rowID, row, fieldPath, error, retry } = target;
  const { rowIDs, onClose, onFullPage, navigate, canLoadNeighbors = false, onLoadNeighbor } = navigation;
  const { deleting, addProperty, rowOperation, deleteRow, onSaveRecordPage, savingRecordPage } = actions;
  const [showHidden, setShowHidden] = useState(false);
  const [about, setAbout] = useState<string>();
  const [confirm, setConfirm] = useState<{ row: Pick<Row, "rowID" | "etag">; name: string }>();
  const [copyError, setCopyError] = useState(false);
  const [localMode, setLocalMode] = useState<RecordPageMode | undefined>(undefined);
  const [collapsedSections, setCollapsedSections] = useState<Record<string, boolean>>({});
  const [designerOpen, setDesignerOpen] = useState(false);
  const customizeButtonRef = useRef<HTMLButtonElement>(null);
  const restoreCustomizeFocusRef = useRef(false);
  const matched = useRef<HTMLDivElement>(null);
  const previousFocusRef = useRef<HTMLElement | null>(null);
  const wasCenterModalRef = useRef(false);
  const hasRow = !!row;

  const configuredMode = effectiveRecordPageMode(table.recordPage, fullPage);
  useEffect(() => {
    setLocalMode(undefined);
  }, [configuredMode, fullPage]);

  const activeMode: RecordPageMode = fullPage ? "full_page" : (controlledMode ?? localMode ?? configuredMode);

  useLayoutEffect(() => {
    if (designerOpen || !restoreCustomizeFocusRef.current) return;
    restoreCustomizeFocusRef.current = false;
    customizeButtonRef.current?.focus({ preventScroll: true });
  }, [designerOpen]);

  useLayoutEffect(() => {
    if (activeMode !== "center_modal") {
      wasCenterModalRef.current = false;
      return;
    }
    if (designerOpen) return;
    const container = panelRef.current;
    if (!wasCenterModalRef.current) {
      const currentActive = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      if (currentActive && !container?.contains(currentActive)) {
        previousFocusRef.current = currentActive;
      }
      wasCenterModalRef.current = true;
    }
    if (container && !container.contains(document.activeElement)) {
      const focusables = getModalFocusables(container);
      (focusables[0] ?? container).focus({ preventScroll: true });
    }
    const handleFocusIn = (event: FocusEvent) => {
      const root = panelRef.current;
      if (!root) return;
      const eventTarget = event.target;
      if (eventTarget instanceof Node && root.contains(eventTarget)) return;
      if (isInsideNestedOverlay(eventTarget, root)) return;
      const focusables = getModalFocusables(root);
      (focusables[0] ?? root).focus({ preventScroll: true });
    };
    document.addEventListener("focusin", handleFocusIn, true);
    return () => {
      document.removeEventListener("focusin", handleFocusIn, true);
    };
  }, [activeMode, designerOpen, panelRef]);

  useEffect(() => {
    return () => {
      if (!wasCenterModalRef.current) return;
      wasCenterModalRef.current = false;
      const targetEl = previousFocusRef.current;
      previousFocusRef.current = null;
      if (targetEl && targetEl.isConnected) {
        targetEl.focus({ preventScroll: true });
        return;
      }
      surface.proxyRef.current?.focus({ preventScroll: true });
    };
  }, [surface.proxyRef]);

  function switchMode(next: RecordPageMode) {
    if (deleting) return;
    if (next === "full_page" && !fullPage && onFullPage) {
      onModeChange?.(next);
      onFullPage();
      return;
    }
    setLocalMode(next);
    onModeChange?.(next);
  }

  useLayoutEffect(() => { matched.current?.scrollIntoView?.({ block: "nearest" }); }, [fieldPath, hasRow, rowID]);

  const ordered = view.view.fieldOrder
    .map(id => table.fields.find(field => field.id === id))
    .filter((field): field is FieldInfo => !!field);
  const layout = resolveRecordPageLayout(table, ordered, undefined, view.view.hidden);
  const title = layout.titleField;
  const name = row
    ? (title && displayCellValue(title, row.values[title.id], surface.locale)) || rowDetailsTitle(table, row, surface.refs)
    : wt("Untitled");
  const titleEmpty = row
    ? !(title ? displayCellValue(title, row.values[title.id], surface.locale) : rowTitle(table, row, "", surface.refs))
    : false;

  const visibleOther = layout.otherFields.filter(field => field.id === fieldPath || !view.view.hidden.includes(field.id));
  const hiddenOther = layout.followViewHidden
    ? []
    : layout.otherFields.filter(field => field.id !== fieldPath && view.view.hidden.includes(field.id));

  const index = rowIDs.indexOf(rowID);
  const previous = index > 0 ? rowIDs[index - 1] : undefined;
  const next = index >= 0 ? rowIDs[index + 1] : undefined;
  const canStepPrevious = !!previous || (canLoadNeighbors && !!onLoadNeighbor);
  const canStepNext = !!next || (canLoadNeighbors && !!onLoadNeighbor);

  function step(direction: "previous" | "next") {
    if (deleting) return;
    const destination = direction === "previous" ? previous : next;
    if (destination) navigate(destination);
    else if (canLoadNeighbors) onLoadNeighbor?.(direction);
  }

  const inspected = table.fields.find(field => field.id === about);
  const inspectedWrite = inspected && surface.pendingWrite(rowID, inspected.id);
  const inspectedValue = inspected && (inspectedWrite ? inspectedWrite.rawValue : row?.values[inspected.id]);
  const valueIDs = inspected && (referenceKind(inspected.kind) || ["select", "multiSelect"].includes(inspected.kind))
    ? (Array.isArray(inspectedValue) ? inspectedValue : [inspectedValue]).filter(value => typeof value === "string") : [];

  const copy = (value: string) => {
    void copyTextToClipboard(value).then(() => setCopyError(false), () => setCopyError(true));
  };

  const restorePanel = (event: Event) => {
    event.preventDefault();
    panelRef.current?.focus({ preventScroll: true });
  };

  const fieldLocation = (fieldID: string) => fieldID === fieldPath ? { ref: matched, "aria-current": "location" as const } : {};
  const matchLabel = (field: FieldInfo) => field.id === fieldPath && <small className="block wrap-anywhere text-xs text-muted-foreground">{wt("Hits")}</small>;

  const property = (
    field: FieldInfo,
    options: {
      compact?: boolean;
      labelPosition?: "side" | "top";
      showFieldName?: boolean;
      showFieldIcon?: boolean;
      horizontal?: boolean;
    } = {},
  ) => {
    if (!row) return null;
    const {
      compact = false,
      labelPosition = "side",
      showFieldName = true,
      showFieldIcon = true,
      horizontal = false,
    } = options;
    const isStacked = labelPosition === "top";
    const showLabel = showFieldName || showFieldIcon;

    if (horizontal) {
      return (
        <div
          key={field.id}
          {...fieldLocation(field.id)}
          className={`min-w-0 max-w-full ${
            isStacked ? "grid gap-1" : "inline-flex items-center gap-1.5"
          } ${field.id === fieldPath ? "ring-1 ring-primary rounded-control px-1" : ""}`}
        >
          {showLabel && (
            <span className="inline-flex shrink-0 items-center gap-1 text-xs text-muted-foreground" title={field.name}>
              {showFieldIcon && <FieldIcon kind={field.kind} primary={field.id === table.primary} className="size-3.5 shrink-0" />}
              {showFieldName && <span>{field.name}</span>}
              {matchLabel(field)}
            </span>
          )}
          <div className={isStacked ? "min-w-0" : "min-w-[56px] max-w-[260px]"}>
            <CellSurface surface={surface} row={row} field={field} prose={isStacked && field.kind === "text"} />
          </div>
        </div>
      );
    }

    if (isStacked) {
      return (
        <div
          key={field.id}
          {...fieldLocation(field.id)}
          data-record-field-layout="top"
          className={`grid min-w-0 gap-1 ${field.id === fieldPath ? "border-l-2 border-primary pl-2" : ""}`}
        >
          {showLabel && (
            <div className="flex min-w-0 items-center gap-1.5 px-1.5 text-xs font-medium text-muted-foreground" title={field.name}>
              {showFieldIcon && <FieldIcon kind={field.kind} primary={field.id === table.primary} className="size-3.5 shrink-0" />}
              {showFieldName && <span className="min-w-0 wrap-anywhere">{field.name}</span>}
              {matchLabel(field)}
            </div>
          )}
          <CellSurface surface={surface} row={row} field={field} prose={field.kind === "text"} />
        </div>
      );
    }

    return (
      <div
        key={field.id}
        {...fieldLocation(field.id)}
        className={`grid min-h-[34px] ${
          showLabel
            ? compact
              ? "grid-cols-[min(120px,38%)_minmax(0,1fr)]"
              : "grid-cols-[min(160px,42%)_minmax(0,1fr)]"
            : "grid-cols-1"
        } items-start gap-2 ${field.id === fieldPath ? "border-l-2 border-primary pl-2" : ""}`}
      >
        {showLabel && (
          <div
            className="flex min-h-[34px] min-w-0 flex-nowrap items-center gap-2 px-1.5 text-base leading-[1.45] text-muted-foreground"
            title={field.name}
          >
            {showFieldIcon && <FieldIcon kind={field.kind} primary={field.id === table.primary} className="size-3.5 shrink-0" />}
            {(showFieldName || field.id === fieldPath) && (
              <span className="min-w-0">
                {showFieldName && <span className="block truncate">{field.name}</span>}
                {matchLabel(field)}
              </span>
            )}
          </div>
        )}
        <CellSurface surface={surface} row={row} field={field} />
      </div>
    );
  };

  const renderSection = (sec: ResolvedRecordPageSection) => {
    if (sec.fields.length === 0) return null;
    const hasHeading = sec.showTitle && sec.title.length > 0;
    const isCollapsed = hasHeading ? (collapsedSections[sec.id] ?? sec.collapsed) : false;
    const toneClass = sectionToneClass(sec.tone, sec.bordered);
    const frameClass = sec.bordered || sec.tone !== "none"
      ? `mt-3.5 rounded-lg ${sec.bordered ? "border border-border/80" : ""} ${toneClass} p-3.5`
      : "mt-3.5";

    return (
      <section
        key={sec.id}
        data-record-section={sec.id}
        data-direction={sec.direction}
        data-columns={sec.columns}
        data-label-position={sec.labelPosition}
        aria-label={sec.title || wt("RecordPageDefaultSection")}
        className={frameClass}
      >
        {hasHeading && (
          <button
            type="button"
            aria-expanded={!isCollapsed}
            className={`mb-2.5 flex w-full items-center gap-1.5 text-left text-foreground/85 hover:text-foreground ${sectionTitleSizeClass(sec.titleSize)}`}
            onClick={() => setCollapsedSections(prev => ({ ...prev, [sec.id]: !isCollapsed }))}
          >
            {isCollapsed ? <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" /> : <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />}
            <span className="min-w-0 flex-1 truncate">{sec.title}</span>
          </button>
        )}
        {!isCollapsed && (
          sec.direction === "horizontal" ? (
            <div
              className={
                sec.align === "stretch"
                  ? "grid grid-cols-[repeat(auto-fit,minmax(140px,1fr))] gap-3"
                  : "flex flex-wrap items-center gap-x-4 gap-y-2"
              }
            >
              {sec.fields.map(field =>
                property(field, {
                  horizontal: true,
                  labelPosition: sec.labelPosition,
                  showFieldName: sec.showFieldName,
                  showFieldIcon: sec.showFieldIcon,
                }),
              )}
            </div>
          ) : (
            <div className={sec.columns === 2 ? "grid grid-cols-1 gap-x-6 gap-y-2 sm:grid-cols-2" : "grid grid-cols-1 gap-y-2"}>
              {sec.fields.map(field =>
                property(field, {
                  compact: sec.columns === 2,
                  labelPosition: sec.labelPosition,
                  showFieldName: sec.showFieldName,
                  showFieldIcon: sec.showFieldIcon,
                }),
              )}
            </div>
          )
        )}
      </section>
    );
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (event.defaultPrevented || event.nativeEvent.isComposing || designerOpen) return;
    if (activeMode === "center_modal" && event.key === "Tab") {
      const container = panelRef.current;
      if (!container) return;
      const active = document.activeElement;
      if (active && isInsideNestedOverlay(active, container)) return;
      const focusables = getModalFocusables(container);
      if (focusables.length === 0) {
        event.preventDefault();
        container.focus({ preventScroll: true });
        return;
      }
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      if (event.shiftKey) {
        if (!active || active === first || active === container || !container.contains(active)) {
          event.preventDefault();
          last.focus();
        }
      } else if (!active || active === last || !container.contains(active)) {
        event.preventDefault();
        first.focus();
      }
      return;
    }
    if (event.key === "Escape") { event.preventDefault(); onClose(); }
    else if (event.metaKey || event.ctrlKey) {
      const direction = event.key === "ArrowUp" ? "previous" : event.key === "ArrowDown" ? "next" : undefined;
      if (direction && !deleting && (direction === "previous" ? canStepPrevious : canStepNext)) {
        event.preventDefault();
        step(direction);
      }
    }
  };

  const showBacklinks = table.recordPage?.showBacklinks !== false;
  const showPlugins = table.recordPage?.showPlugins !== false;
  const isTableReadOnly = readOnly(table.path);

  const panelContent = (
    <>
      <header className={cn("flex h-10 shrink-0 items-center gap-1 border-b border-border/50 px-2 [--titlebar-right-pad:0.5rem]", activeMode === "side_peek" && "max-sm:titlebar-inset-right")}>
        <Button size="icon-sm" variant="ghost" aria-label={wt("PreviousRow")} title={wt("PreviousRow")} disabled={!canStepPrevious || deleting} onClick={() => step("previous")}><ArrowUp /></Button>
        <Button size="icon-sm" variant="ghost" aria-label={wt("NextRow")} title={wt("NextRow")} disabled={!canStepNext || deleting} onClick={() => step("next")}><ArrowDown /></Button>
        {!fullPage && (
          <div className="ml-1 flex items-center gap-0.5" role="group" aria-label={wt("RecordPageMode")}>
            <Button
              size="icon-sm"
              variant={activeMode === "side_peek" ? "secondary" : "ghost"}
              aria-label={wt("RecordPageModeSidePeek")}
              title={wt("RecordPageModeSidePeek")}
              aria-pressed={activeMode === "side_peek"}
              disabled={deleting}
              onClick={() => switchMode("side_peek")}
            >
              <PanelRight className="size-3.5" />
            </Button>
            <Button
              size="icon-sm"
              variant={activeMode === "center_modal" ? "secondary" : "ghost"}
              aria-label={wt("RecordPageModeCenterModal")}
              title={wt("RecordPageModeCenterModal")}
              aria-pressed={activeMode === "center_modal"}
              disabled={deleting}
              onClick={() => switchMode("center_modal")}
            >
              <Square className="size-3.5" />
            </Button>
            <Button
              size="icon-sm"
              variant={activeMode === "full_page" ? "secondary" : "ghost"}
              aria-label={wt("FullPage")}
              title={wt("FullPage")}
              aria-pressed={activeMode === "full_page"}
              disabled={deleting}
              onClick={() => switchMode("full_page")}
            >
              <Maximize2 className="size-3.5" />
            </Button>
          </div>
        )}
        <div className="flex-1" />
        <RecordHeaderPluginActions
          tableID={table.id}
          viewID={view.view.id}
          rowID={rowID}
          readOnly={isTableReadOnly}
          onOpenRow={navigate}
        />
        {onSaveRecordPage && (
          <Button
            ref={customizeButtonRef}
            size="sm"
            variant="ghost"
            className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
            aria-label={wt("CustomizeRecordPage")}
            title={wt("CustomizeRecordPageHint")}
            disabled={deleting}
            onClick={() => setDesignerOpen(true)}
          >
            <Pencil className="size-3.5" aria-hidden />
            <span>{wt("CustomizeRecordPage")}</span>
          </Button>
        )}
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button size="icon-sm" variant="ghost" aria-label={wt("RowMenu")} title={wt("RowMenu")}><MoreHorizontal /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end" onCloseAutoFocus={event => { if (confirm || about) event.preventDefault(); }}>
            <DropdownMenuItem disabled={!row || !deleteRow || deleting} destructive onSelect={() => row && setConfirm({ row, name })}>{wt("DeleteRow")}</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => {
              const href = workspaceLink(`morning://tables/${encodeURIComponent(table.id)}/rows/${encodeURIComponent(rowID)}`);
              if (href) copy(new URL(href, location.origin).href);
            }}>{wt("CopyLink")}</DropdownMenuItem>
            <DropdownMenuItem disabled={!row || !table.fields.length} onSelect={() => setAbout(title?.id ?? ordered[0]?.id)}>{wt("AboutValue")}</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
        <Button size="icon-sm" variant="ghost" aria-label={wt("Close")} title={wt("Close")} disabled={deleting} onClick={onClose}><X /></Button>
      </header>
      <div className={`min-h-0 flex-1 overflow-auto px-5 pt-6 pb-20 ${activeMode === "center_modal" ? "sm:px-8" : "sm:px-12"}`}>
        {copyError && <p role="alert" className="text-sm text-destructive">{wt("CopyValueFailed")}</p>}
        {rowOperation}
        {row ? <>
          {fieldPath && !table.fields.some(field => field.id === fieldPath) && <p role="alert" className="text-sm text-destructive">{wt("MissingField")}</p>}
          {titleEmpty && <h3 className="mb-1 px-2 text-xs font-normal text-muted-foreground">{name}</h3>}
          {title && (
            <div {...fieldLocation(title.id)} className={title.id === fieldPath ? "border-l-2 border-primary pl-2" : undefined}>
              {matchLabel(title)}
              <CellSurface surface={surface} row={row} field={title} title titleSize={layout.titleSize} />
            </div>
          )}

          {layout.hasCustomLayout ? (
            <>
              {layout.sections.map(renderSection)}
              {visibleOther.length > 0 && (
                <section
                  data-record-section="other"
                  aria-label={wt("OtherFields")}
                  className="mt-5 border-t pt-3"
                >
                  <h4 className="mb-2 px-1.5 text-xs font-semibold tracking-wide text-muted-foreground">
                    {wt("OtherFields")}
                  </h4>
                  <div className="grid grid-cols-1 gap-y-1">
                    {visibleOther.map(field => property(field))}
                  </div>
                </section>
              )}
            </>
          ) : (
            visibleOther.map(field => property(field))
          )}

          {!!hiddenOther.length && <>
            <Button size="sm" variant="ghost" className="mt-2 text-muted-foreground" aria-expanded={showHidden} onClick={() => setShowHidden(!showHidden)}>
              {formatMessage(wt(hiddenOther.length === 1 ? "HiddenProperty" : "HiddenProperties"), { count: hiddenOther.length })}
            </Button>
            {showHidden && hiddenOther.map(field => property(field))}
          </>}
          <div className="mt-2">{addProperty}</div>
          {showBacklinks && (
            <section data-record-backlinks="true" aria-label={wt("Backlinks")} className="mt-5 border-t pt-3">
              <div className="flex items-center gap-1.5 px-1.5 text-xs font-medium text-muted-foreground">
                <Link2 className="size-3.5 shrink-0" />
                <span>{wt("Backlinks")}</span>
              </div>
              <p className="mt-1 px-1.5 text-xs text-faint">{wt("NoBacklinks")}</p>
            </section>
          )}
          {showPlugins && (
            <RecordDetailPluginPanels
              tableID={table.id}
              rowID={rowID}
              readOnly={isTableReadOnly}
              onOpenRow={navigate}
            />
          )}
          {row.meta && <RowAttribution meta={row.meta} refs={surface.refs} />}
        </> : error ? <div role="alert" className="flex items-center gap-2 text-sm">{wt("RowsLoadError")} <Button size="sm" variant="outline" onClick={retry}>{wt("Retry")}</Button></div> : <p role="status" className="text-sm text-muted-foreground">{wt("Loading")}</p>}
      </div>
      {inspected && row && <Dialog open onOpenChange={open => { if (!open) setAbout(undefined); }}>
        <DialogContent closeLabel={wt("Close")} onCloseAutoFocus={restorePanel}>
          <DialogHeader title={wt("AboutValue")} />
          <NativeSelect aria-label={wt("Field")} value={inspected.id} onChange={event => setAbout(event.target.value)}>
            {table.fields.map(field => <option value={field.id} key={field.id}>{field.name}</option>)}
          </NativeSelect>
          <p className="text-sm text-muted-foreground">{wt(inspectedValue === undefined ? "MissingValue" : inspectedValue === null ? "ValueIsNull" : "ValueIsSet")}</p>
          <dl className="grid gap-2 text-sm">
            {[[wt("RowID"), rowID], [wt("PropertyID"), inspected.id], ...valueIDs.map(id => [wt("ValueID"), id])].map(([label, id]) => <div key={`${label}-${id}`} className="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-2">
              <dt>{label}</dt><dd className="break-all font-mono">{id}</dd>
              <Button size="icon-sm" variant="ghost" aria-label={`${wt("Copy")} ${label}`} title={`${wt("Copy")} ${label}`} onClick={() => copy(id)}><Copy /></Button>
            </div>)}
          </dl>
          {copyError && <p role="alert" className="text-sm text-destructive">{wt("CopyValueFailed")}</p>}
          {inspected.writable && <Button size="sm" variant="outline" className="justify-self-start" disabled={deleting || !!inspectedWrite || inspectedValue === null} onClick={() => surface.setNull(row, inspected)}>{wt("SetNull")}</Button>}
        </DialogContent>
      </Dialog>}
      {confirm && deleteRow && <ConfirmDialog open onOpenChange={open => { if (!open) setConfirm(undefined); }} onCloseAutoFocus={restorePanel}
        title={formatMessage(wt("DeleteItemTitle"), { name: confirm.name })} description={`${wt("deleteRowsEffect")} ${wt("NoCascade")}`} confirmLabel={wt("DeleteSingleRow")} onConfirm={() => deleteRow(confirm.row, confirm.name)} />}
    </>
  );

  const designerElement = designerOpen && onSaveRecordPage ? (
    <RecordPageDesigner
      table={table}
      row={row}
      refs={surface.refs}
      locale={surface.locale}
      saving={savingRecordPage}
      onSave={onSaveRecordPage}
      onClose={() => {
        restoreCustomizeFocusRef.current = true;
        setDesignerOpen(false);
      }}
    />
  ) : null;

  const renderedDesigner = designerElement
    ? designerPortalContainer
      ? createPortal(designerElement, designerPortalContainer)
      : designerElement
    : null;

  if (activeMode === "center_modal") {
    if (renderedDesigner) {
      return renderedDesigner;
    }
    const modal = (
      <div
        data-record-backdrop="center_modal"
        className="fixed inset-0 z-50 flex items-center justify-center bg-black/35 p-4 sm:p-8"
        onMouseDown={event => {
          if (event.target === event.currentTarget && !deleting && !designerOpen) onClose();
        }}
      >
        <aside
          ref={panelRef}
          tabIndex={-1}
          role="dialog"
          aria-modal="true"
          aria-label={wt("Details")}
          data-record-mode="center_modal"
          className="relative z-10 flex max-h-[88vh] w-full max-w-3xl flex-col overflow-hidden rounded-xl border bg-background shadow-2xl outline-none"
          onKeyDown={handleKeyDown}
        >
          {panelContent}
        </aside>
      </div>
    );
    return typeof document !== "undefined" ? createPortal(modal, document.body) : modal;
  }

  return (
    <>
      <aside
        ref={panelRef}
        tabIndex={-1}
        role="region"
        aria-label={wt("Details")}
        data-record-mode={activeMode}
        className={
          activeMode === "full_page"
            ? "mx-auto flex min-h-0 w-full max-w-4xl flex-col outline-none"
            : "max-sm:fixed max-sm:inset-0 max-sm:z-50 max-sm:w-screen max-sm:max-w-none max-sm:border-0 sm:absolute sm:inset-y-0 sm:right-0 z-40 flex w-[min(var(--peek-width),100%)] flex-col border-l bg-background @min-[1000px]/row-peek:shadow-none @max-[1000px]/row-peek:shadow-peek outline-none"
        }
        onKeyDown={handleKeyDown}
      >
        {panelContent}
      </aside>
      {renderedDesigner}
    </>
  );
}

export const RowPeek = RecordOpenPage;
