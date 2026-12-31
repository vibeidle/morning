import { lazy, memo, Suspense, useCallback, useRef, type Dispatch, type KeyboardEvent, type ReactNode, type RefObject, type TextareaHTMLAttributes } from "react";
import { AlertTriangle, Check, CircleAlert, ExternalLink, MessageSquare, PanelRightOpen, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Checkbox, Input } from "@/components/ui/form";
import { Popover, PopoverAnchor, PopoverContent } from "@/components/ui/menu";
import { copyTextToClipboard } from "@/lib/clipboard";
import type { UploadSource } from "@/lib/file-upload";
import { modKeyCap, modKeyLabel } from "@/lib/platform";
import { useAutogrowTextarea } from "@/lib/use-autogrow-textarea";
import { colors, type OptionOp } from "@/lib/workspace-fields";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import { copyCell, exactNumber, referenceKind, type FieldInfo, type Row, type Table } from "@/lib/workspace-rows";
import { cellText, numberToken } from "@/lib/workspace-values";
import { initials } from "@/lib/utils";
import { translateWorkspaceError } from "@/locales/errors";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt, workspaceLocale } from "@/locales/workspace";
import { AttachmentCellChips, AttachmentEditorBody } from "./attachment-cell";
import type { CanvasAttachmentItem } from "./canvas";
import { dateDraft, DateEditor, dateLabel } from "./date";
import { CellPopover, OptionChip, optionClasses } from "./editor-ui";
import type { Cell, GridEvent, GridState, ReferenceCaption } from "./machine";
import { OptionList } from "./option-list";
import { formatRecordLongTextForMarkdown } from "./record-page";
import { IdentityStack, MessageCount } from "./reference-summary";
import { IdentityPicker, PageLinkPicker, ReferenceChips, referenceCaptions, referenceIDs, RelationPicker, URIRefPicker } from "./references";
import type { OptimisticInsert } from "./use-optimistic-inserts";
import type { PendingCell } from "./writes";

export const rowHeight = 34;
const LazyMarkdown = lazy(() => import("@/components/markdown"));
const keyCap = "rounded-[4px] bg-background px-[5px] py-px font-sans text-[11px] font-medium text-muted-foreground shadow-[inset_0_0_0_1px_var(--input),0_1px_0_var(--input)]";
const numberFormats = new WeakMap<FieldInfo, Map<string, Intl.NumberFormat>>();
const integerFormats = new Map<string, Intl.NumberFormat>();

export const textValue = (value: unknown) => value == null ? "" : cellText(value);
export const optionKind = (field: FieldInfo) => field.writable && (field.kind === "select" || field.kind === "multiSelect");
export const canEdit = (field: FieldInfo) => field.writable && ["text", "number", "url"].includes(field.kind);
export const canClear = (field: FieldInfo) => canEdit(field) || optionKind(field) || (field.writable && (field.kind === "date" || field.kind === "checkbox" || field.kind === "attachment" || referenceKind(field.kind)));
export const auditKind = (field: FieldInfo) => ["createdAt", "updatedAt", "createdBy", "updatedBy"].includes(field.kind);

export function formatInteger(value: number, locale = workspaceLocale()) {
  let format = integerFormats.get(locale);
  if (!format) {
    format = new Intl.NumberFormat(locale);
    integerFormats.set(locale, format);
  }
  return format.format(value);
}

export function editMultiline(raw: string, next: string) {
  const visible = raw.replace(/\r\n?/g, "\n");
  if (raw === visible) return next;
  if (visible === next) return raw;
  let first = 0, suffix = 0;
  while (first < Math.min(visible.length, next.length) && visible[first] === next[first]) first++;
  while (suffix < Math.min(visible.length, next.length) - first && visible.at(-1 - suffix) === next.at(-1 - suffix)) suffix++;
  const rawIndex = (index: number) => {
    for (const match of raw.matchAll(/\r\n/g)) {
      if (match.index >= index) break;
      index++;
    }
    return index;
  };
  return raw.slice(0, rawIndex(first)) + next.slice(first, next.length - suffix) + raw.slice(rawIndex(visible.length - suffix));
}

export function webHref(value: unknown) {
  if (typeof value !== "string" || !/^https?:\/\//i.test(value)) return;
  try {
    const url = new URL(value);
    if (["http:", "https:"].includes(url.protocol) && !url.username && !url.password) return url.href;
  } catch {
    return;
  }
}

export function auditLabel(field: FieldInfo, value: unknown, refs?: WorkspaceRefs, locale = workspaceLocale()) {
  if (typeof value !== "string") return "";
  if (field.kind.endsWith("At")) return `${dateLabel(value.slice(0, 10), locale)} ${value.slice(11, 16)}`.trim();
  return refs?.principals?.[value]?.name || value;
}

export function optionValue(field: FieldInfo, value: unknown) {
  if (field.kind === "multiSelect") return Array.isArray(value) ? value as string[] : [];
  return typeof value === "string" && value ? [value] : [];
}

export function displayCellValue(field: FieldInfo, value: unknown, locale = workspaceLocale()) {
  if (value == null || value === "") return "";
  if (field.kind === "date") {
    const { day, time } = dateDraft(field, value);
    return day ? [dateLabel(day, locale), time].filter(Boolean).join(" ") : "";
  }
  if (field.kind === "number" && numberToken(value)) {
    const options: Intl.NumberFormatOptions = { maximumFractionDigits: field.config.decimals ?? 2 };
    if (field.config.format === "currency") {
      options.style = "currency";
      options.currency = field.config.currency || "CNY";
    }
    if (field.config.format === "percent") options.style = "percent";
    try {
      let byLocale = numberFormats.get(field);
      if (!byLocale) {
        byLocale = new Map();
        numberFormats.set(field, byLocale);
      }
      let format = byLocale.get(locale);
      if (!format) {
        format = new Intl.NumberFormat(locale, options);
        byLocale.set(locale, format);
      }
      return format.format(exactNumber(textValue(value), false));
    } catch {
      return textValue(value);
    }
  }
  return textValue(value);
}

export function writeIndicator(pending?: PendingCell) {
  if (pending?.state === "conflict") return "after:absolute after:right-1 after:top-1 after:size-1.5 after:rounded-full after:bg-warning";
  if (pending?.state === "writing") return "after:absolute after:right-1 after:top-1 after:size-1.5 after:animate-pulse after:rounded-full after:bg-primary";
  return pending?.state === "unknown" ? "before:absolute before:left-0 before:top-0 before:h-full before:w-0.5 before:bg-destructive" : "";
}

export function displayedValue(field: FieldInfo, original: unknown, pending?: PendingCell) {
  return pending ? (referenceKind(field.kind) || ["date", "checkbox", "url", "attachment"].includes(field.kind) || optionKind(field) ? pending.rawValue : pending.value) : original;
}

export function cellFace(
  field: FieldInfo,
  value: unknown,
  refs: WorkspaceRefs | undefined,
  duplicates: Set<string> | undefined,
  disabled: boolean,
  inPeek = false,
  toggle?: () => void,
  locale = workspaceLocale(),
  onPreviewAttachment?: (items: CanvasAttachmentItem[], index: number) => void,
  canvasBacked = false,
  rowHeight = 34,
  cellWidth = 200,
) {
  if (optionKind(field)) {
    const ids = optionValue(field, value);
    if (ids.length === 1) return <OptionChip field={field} id={ids[0]} />;
    const shown = inPeek ? ids : ids.slice(0, 2);
    return <span data-cell-value className={`flex min-w-0 items-center gap-1 ${inPeek ? "flex-wrap" : "overflow-hidden"}`}>{shown.map(id => <OptionChip key={id} field={field} id={id} />)}{ids.length > shown.length && <span className="shrink-0 text-xs text-muted-foreground">+{ids.length - shown.length}</span>}</span>;
  }
  if (field.kind === "message" && !inPeek) {
    const captions = referenceCaptions(field, referenceIDs(field, value), refs);
    if (captions.length === 0) return null;
    const allUnavailable = captions.every(cap => Boolean(cap.unavailable));
    const label = allUnavailable
      ? wt("ReferenceUnavailable")
      : captions.length === 1
        ? wt("MessageSingleShort")
        : formatMessage(wt("MessageCountShort"), { count: captions.length });
    return (
      <span
        data-cell-value
        data-message-count-cell=""
        className={`inline-flex max-w-full items-center gap-1 rounded-chip border border-border-subtle bg-muted/60 px-1.5 py-0.5 text-xs leading-4 whitespace-nowrap ${allUnavailable ? "text-faint" : "text-foreground"}`}
      >
        <MessageSquare className="size-3 shrink-0 text-muted-foreground" aria-hidden />
        <span className="truncate tabular-nums">{label}</span>
      </span>
    );
  }
  if (referenceKind(field.kind)) return <ReferenceChips field={field} captions={referenceCaptions(field, referenceIDs(field, value), refs)} refs={refs} duplicates={duplicates} follow={inPeek} />;
  if (field.kind === "attachment") {
    return (
      <AttachmentCellChips
        value={value}
        refs={refs}
        inPeek={inPeek}
        canvasBacked={canvasBacked}
        rowHeight={rowHeight}
        cellWidth={cellWidth}
        onPreview={inPeek ? onPreviewAttachment : undefined}
      />
    );
  }
  if (field.kind === "checkbox") return <Checkbox tabIndex={inPeek ? undefined : -1} aria-label={field.name} checked={value === true} disabled={disabled} onCheckedChange={toggle} className="align-middle shadow-none" />;
  if (field.kind === "url" && typeof value === "string") {
    const href = webHref(value);
    return <><span data-cell-value className="text-muted-foreground underline">{value.replace(/^https?:\/\//i, "")}</span>
      {!inPeek && href && <a data-open-url tabIndex={-1} href={href} target="_blank" rel="noopener noreferrer" aria-label={wt("Open")} className="absolute right-1 top-1 hidden items-center gap-1 rounded-control bg-background px-2 py-1 text-xs group-hover:inline-flex group-focus-within:inline-flex">{wt("Open")}<ExternalLink aria-hidden className="size-3" /></a>}
    </>;
  }
  if (auditKind(field)) {
    const audit = auditLabel(field, value, refs, locale);
    return <span data-cell-value className="text-muted-foreground">{audit && field.kind.endsWith("By") && <span aria-hidden className="mr-1 inline-flex size-5 items-center justify-center rounded-pill bg-muted text-xs">{initials(audit)}</span>}{audit}</span>;
  }
}

export type CellSurfaceHandle = {
  table: Table;
  refs: WorkspaceRefs;
  titleID?: string;
  preview: boolean;
  locale: string;
  editing?: GridState["editing"];
  activePeekID?: string;
  writeFocus?: Cell & { requestID?: string };
  writeFocused: boolean;
  hasValidation: boolean;
  validationText?: string;
  validationID: string;
  longDraft: boolean;
  setLongDraft: (value: boolean) => void;
  hasLeave: boolean;
  hasDeletion: boolean;
  inputRef: RefObject<HTMLInputElement | null>;
  textRef: RefObject<HTMLTextAreaElement | null>;
  proxyRef: RefObject<HTMLTextAreaElement | null>;
  relationDuplicates: Map<string, Set<string>>;
  optimisticByRow: Map<string, OptimisticInsert>;
  cellStatus: (rowID: string, fieldID: string) => PendingCell | undefined;
  pendingWrite: (rowID: string, fieldID: string) => PendingCell | undefined;
  setNull: (row: Row, field: FieldInfo) => void;
  dispatch: Dispatch<GridEvent>;
  setValidation: (value: { key: "CopyFailed" | "WriteFailed" } | string) => void;
  setWriteFocus: (value: (Cell & { requestID?: string }) | undefined) => void;
  handleKey: (event: KeyboardEvent<HTMLElement>, proxy?: boolean, options?: { prose?: boolean; autoSaveOnEscape?: boolean }) => void;
  setComposing?: (value: boolean) => void;
  commit: (moveTo?: "down" | "right" | "left", restoreFocus?: boolean, editOverride?: GridState["editing"]) => Promise<boolean>;
  cancelEdit: (event?: Event) => void;
  focusEditor: (event: Event) => void;
  restoreProxy: (event: Event) => void;
  selectOption: (field: FieldInfo, id: string) => void;
  createOption: (field: FieldInfo, name: string) => void;
  chooseReference: (field: FieldInfo, caption: ReferenceCaption) => void;
  toggleCheckbox: (row: Row, field: FieldInfo) => void;
  patchOptions: (field: FieldInfo, optionOps: OptionOp[]) => void | Promise<unknown>;
  openDeleteOption: (fieldID: string, option: NonNullable<FieldInfo["config"]["options"]>[number]) => void;
  reloadProperties: () => void | Promise<void>;
  showPeek: (rowID: string) => void;
  activatePeekCell: (row: Row, field: FieldInfo, trigger: HTMLElement) => void;
  retryInsert: (temporaryID: string) => void;
  discardInsert: (temporaryID: string) => void;
  checkCellWrite: (rowID: string, fieldID: string) => Promise<unknown>;
  discardCellWrite: (rowID: string, fieldID: string) => void;
  retryCellWrite: (rowID: string, fieldID: string) => Promise<unknown>;
  useCurrentCell: (rowID: string, fieldID: string) => void;
  keepMineCell: (rowID: string, fieldID: string) => void;
  uploadCellAttachments?: (row: Row, field: FieldInfo, sources: UploadSource[]) => Promise<void>;
  updateCellAttachments?: (row: Row, field: FieldInfo, nextIDs: string[]) => void;
  openAttachmentPreview?: (row: Row, field: FieldInfo, items: CanvasAttachmentItem[], index: number) => void;
};

function AutoGrowTextarea({
  externalRef,
  value,
  minHeight,
  maxHeight,
  ...rest
}: Omit<TextareaHTMLAttributes<HTMLTextAreaElement>, "value"> & {
  externalRef?: RefObject<HTMLTextAreaElement | null>;
  value: string;
  minHeight: number;
  maxHeight?: number;
}) {
  const localRef = useRef<HTMLTextAreaElement | null>(null);
  const assignRef = useCallback(
    (node: HTMLTextAreaElement | null) => {
      localRef.current = node;
      if (externalRef) externalRef.current = node;
    },
    [externalRef],
  );
  useAutogrowTextarea(localRef, value, { enabled: true, minHeight, maxHeight });
  return <textarea ref={assignRef} value={value} {...rest} />;
}

function buildCellControls(
  surface: CellSurfaceHandle,
  row: Row,
  field: FieldInfo,
  editing: GridState["editing"] | undefined,
  inPeek: boolean,
  prose = false,
) {
  const failedInsert = field.id === surface.titleID ? surface.optimisticByRow.get(row.rowID) : undefined;
  const pending = surface.cellStatus(row.rowID, field.id);
  const reference = referenceKind(field.kind);
  const value = displayedValue(field, row.values[field.id], pending);
  const optionsEditing = !!editing?.selected && optionKind(field);
  const dateEditing = editing && field.kind === "date";
  const selectedOptions = editing?.selected ?? [];
  const query = editing?.value ?? "";

  const optionPicker = optionsEditing && <CellPopover close={() => void surface.commit()} onOpenAutoFocus={surface.focusEditor} onCloseAutoFocus={surface.restoreProxy} side="bottom" sideOffset={-34} className="w-[min(300px,calc(100vw-1rem))] min-w-0 p-0">
    <OptionList field={field} selected={selectedOptions} query={query} search={next => surface.dispatch({ type: "optionQuery", value: next })} inputRef={surface.inputRef}
      selectedChips={selectedOptions.map((id, index) => <OptionChip key={id} field={field} id={id} remove={() => surface.dispatch({ type: "optionRemoveAt", index })} />)}
      choose={id => surface.selectOption(field, id)} create={name => surface.createOption(field, name)} refresh={surface.reloadProperties} multiple={field.kind === "multiSelect"} removeLast={() => surface.dispatch({ type: "optionRemoveLast" })}
      tab={backward => void surface.commit(backward ? "left" : "right")} keyDown={event => {
        if (event.key !== "Escape") return false;
        event.preventDefault();
        void surface.commit();
        return true;
      }} reorder={surface.preview ? undefined : (id, before) => void surface.patchOptions(field, [{ op: "move", id, before }])}
      optionEditor={surface.preview ? undefined : option => <div>
          <div className="px-0.5 pt-0.5 pb-1.5"><Input aria-label={`${wt("Rename")} ${option.name}`} defaultValue={option.name} className="h-[30px] px-2 py-0" onKeyDown={event => { event.stopPropagation(); if (event.key === "Enter") { const name = event.currentTarget.value.trim(); event.currentTarget.dataset.saved = name; if (name && name !== option.name) void surface.patchOptions(field, [{ op: "patch", id: option.id, name }]); event.currentTarget.blur(); } }} onBlur={event => { const name = event.currentTarget.value.trim(); if (name && name !== option.name && name !== event.currentTarget.dataset.saved) void surface.patchOptions(field, [{ op: "patch", id: option.id, name }]); }} /></div>
          <button type="button" className="flex h-[30px] w-full items-center gap-2 rounded-control px-2 text-left text-base text-destructive hover:bg-destructive/10" onClick={() => surface.openDeleteOption(field.id, option)}><Trash2 aria-hidden className="size-3.5" />{wt("DeleteOption")}</button>
          <div aria-hidden="true" className="-mx-1.5 my-1.5 h-px bg-border" />
          <p className="px-2 pt-1.5 pb-1 text-xs font-medium text-faint">{wt("OptionColors")}</p>
          <div>{colors.map((color, colorIndex) => <button key={color} type="button" aria-pressed={option.color === color} className="flex h-[30px] w-full items-center gap-2 rounded-control px-2 text-left text-base hover:bg-hover" onClick={() => void surface.patchOptions(field, [{ op: "patch", id: option.id, color }])}><span className={`size-[18px] rounded-[4px] ring-1 ring-inset ring-black/5 ${optionClasses[colorIndex]}`} />{wt(color)}{option.color === color && <Check aria-hidden className="ml-auto size-3.5 text-faint" />}</button>)}</div>
        </div>} />
  </CellPopover>;

  const datePicker = dateEditing && <CellPopover close={() => void surface.commit()} onEscapeKeyDown={surface.cancelEdit} onOpenAutoFocus={surface.focusEditor} onCloseAutoFocus={surface.restoreProxy} aria-label={field.name}>
    <DateEditor field={field} day={editing.value} time={editing.time ?? ""} invalid={surface.validationText ?? ""} inputRef={surface.inputRef} keys={event => {
      if (event.key === "Tab" && field.config.withTime && event.target === surface.inputRef.current && !event.shiftKey) return;
      surface.handleKey(event);
    }} changeDay={next => { surface.setValidation(""); surface.dispatch({ type: "input", value: next }); }} changeTime={next => { surface.setValidation(""); surface.dispatch({ type: "time", value: next }); }}
      choose={day => void surface.commit(undefined, true, { ...editing, value: day })} clear={() => void surface.commit(undefined, true, { ...editing, value: "", time: "" })} />
  </CellPopover>;

  const duplicates = surface.relationDuplicates.get(field.config.table ?? "");
  const referencePicker = reference && editing?.selected && <CellPopover close={() => void surface.commit()} onEscapeKeyDown={surface.cancelEdit} onOpenAutoFocus={field.kind !== "file" ? surface.focusEditor : undefined} onCloseAutoFocus={surface.restoreProxy} aria-label={field.kind === "file" ? wt("PageLinkProperty") : field.name}>
    {!!field.config.multiple && !!editing.selected.length && <div className="mb-2"><ReferenceChips field={field} captions={referenceCaptions(field, editing.selected, surface.refs, editing.captions)} refs={surface.refs} duplicates={duplicates}
      remove={index => { surface.dispatch({ type: "optionRemoveAt", index }); surface.inputRef.current?.focus({ preventScroll: true }); }} /></div>}
    {field.kind === "relation" ? <RelationPicker field={field} query={query} selected={selectedOptions} inputRef={surface.inputRef}
      search={next => surface.dispatch({ type: "optionQuery", value: next })} choose={caption => surface.chooseReference(field, caption)}
      removeLast={() => surface.dispatch({ type: "optionRemoveLast" })} commit={direction => void surface.commit(direction)} />
      : field.kind === "identity" ? <IdentityPicker field={field} query={query} selected={selectedOptions} inputRef={surface.inputRef}
        search={next => surface.dispatch({ type: "optionQuery", value: next })} choose={caption => surface.chooseReference(field, caption)}
        removeLast={() => surface.dispatch({ type: "optionRemoveLast" })} commit={direction => void surface.commit(direction)} />
      : field.kind === "message" || field.kind === "session" ? <URIRefPicker field={field} query={query} inputRef={surface.inputRef}
        search={next => surface.dispatch({ type: "optionQuery", value: next })} choose={caption => surface.chooseReference(field, caption)}
        removeLast={() => surface.dispatch({ type: "optionRemoveLast" })} commit={direction => void surface.commit(direction)} />
      : <PageLinkPicker selected={selectedOptions[0]} choose={caption => surface.chooseReference(field, caption)} />}
  </CellPopover>;

  const audit = auditKind(field) ? auditLabel(field, value, surface.refs, surface.locale) : undefined;
  const auditPopover = editing && audit !== undefined && <CellPopover close={surface.cancelEdit} onCloseAutoFocus={surface.restoreProxy} aria-label={field.name}>
    <div className="space-y-2 px-1">
      <p className="text-xs text-muted-foreground">{wt("SystemMaintained")}</p>
      {audit && <p className="break-words text-sm">{audit}</p>}
      <Button type="button" variant="ghost" size="sm" disabled={!audit} onClick={() => void copyTextToClipboard(copyCell(field, value)).catch(() => surface.setValidation({ key: "CopyFailed" }))}>{wt("Copy")}</Button>
    </div>
  </CellPopover>;

  const attachmentPopover = editing && field.kind === "attachment" && (
    <CellPopover close={surface.cancelEdit} onEscapeKeyDown={surface.cancelEdit} onCloseAutoFocus={surface.restoreProxy} aria-label={field.name} className="w-[min(340px,calc(100vw-1rem))] min-w-0 p-3">
      <AttachmentEditorBody
        field={field}
        value={value}
        refs={surface.refs}
        readOnly={!field.writable || surface.preview}
        onUploadSources={async (sources) => {
          await surface.uploadCellAttachments?.(row, field, sources);
        }}
        onChangeIDs={(nextIDs) => {
          surface.updateCellAttachments?.(row, field, nextIDs);
        }}
        onPreview={(items, index) => {
          surface.openAttachmentPreview?.(row, field, items, index);
        }}
        onClose={() => surface.cancelEdit()}
      />
    </CellPopover>
  );

  const writePopover = inPeek === !!surface.activePeekID && !surface.editing && pending && pending.state !== "writing" && surface.writeFocused && surface.writeFocus?.rowID === row.rowID && surface.writeFocus.fieldID === field.id && <CellPopover close={() => surface.setWriteFocus(undefined)} sideOffset={4} collisionPadding={8} onOpenAutoFocus={event => {
    event.preventDefault();
    (event.target as HTMLElement | null)?.focus({ preventScroll: true });
  }} onPointerDownOutside={event => {
    const target = event.target as HTMLElement | null;
    if (inPeek ? target?.closest(`[data-peek-value="${field.id}"]`) : target?.closest('[role="gridcell"]')?.id === `table-cell-${row.rowID}-${field.id}`) {
      event.preventDefault();
    }
  }} onFocusOutside={event => {
    if (event.target === surface.proxyRef.current) event.preventDefault();
  }} onKeyDown={event => {
    event.stopPropagation();
    if (event.key === " " && !inPeek && field.kind !== "checkbox" && event.target === event.currentTarget) {
      event.preventDefault();
      surface.setWriteFocus(undefined);
      surface.showPeek(row.rowID);
    }
  }} onCloseAutoFocus={inPeek ? surface.restoreProxy : undefined} aria-label={wt("WriteStatus")} className={`w-[min(320px,calc(100vw-1rem))] min-w-0 p-3 ${pending.state === "conflict" ? "pb-2" : ""}`}>
    {failedInsert?.failed ? <div>
      <p className="flex items-center gap-1.5 font-semibold text-destructive"><CircleAlert aria-hidden className="size-3.5" />{wt("NotSaved")}</p>
      <p className="mt-1 mb-2 text-sm text-muted-foreground">{failedInsert.failedCode ? translateWorkspaceError(failedInsert.failedCode, failedInsert.failed || wt("WriteFailed")) : (failedInsert.failed || wt("WriteFailed"))}</p>
      <div className="flex flex-wrap justify-end gap-1.5">
        <Button size="sm" variant="outline" onClick={() => surface.discardInsert(failedInsert.temporaryID)}>{wt("Discard")}</Button>
        <Button size="sm" onClick={() => surface.retryInsert(failedInsert.temporaryID)}>{wt("Retry")}</Button>
      </div>
    </div> : pending.state === "unknown" ? <div>
      <p className="flex items-center gap-1.5 font-semibold text-destructive"><CircleAlert aria-hidden className="size-3.5" />{wt("NotSaved")}</p>
      <p className="mt-1 mb-2 text-sm text-muted-foreground">{wt("UnknownCellWrite")}</p>
      <div className="flex flex-wrap justify-end gap-1.5">
        <Button size="sm" variant="ghost" onClick={() => void surface.checkCellWrite(row.rowID, field.id).catch(() => surface.setValidation({ key: "WriteFailed" }))}>{wt(surface.preview ? "CheckReceipt" : "CheckResult")}</Button>
        <Button size="sm" variant="outline" onClick={() => { surface.discardCellWrite(row.rowID, field.id); surface.setWriteFocus(undefined); }}>{wt("DiscardShort")}</Button>
        <Button size="sm" onClick={() => void surface.retryCellWrite(row.rowID, field.id)}>{wt("Retry")}</Button>
      </div>
    </div> : pending.state === "conflict" ? <div>
      <p className="flex items-center gap-1.5 font-semibold text-warning"><AlertTriangle aria-hidden className="size-3.5" />{wt("ConflictHeading")}</p>
      <p className="mt-1 text-sm text-muted-foreground">{wt("ChangedWhileEditing")}</p>
      <dl className="mt-1.5 mb-2 grid grid-cols-[90px_minmax(0,1fr)] gap-x-2.5 gap-y-1.5 text-sm leading-[1.45] wrap-anywhere whitespace-pre-wrap">
        <dt className="text-muted-foreground">{wt("OriginalCell")}</dt><dd>{textValue(pending.original) || wt("EmptyValue")}</dd>
        <dt className="text-muted-foreground">{wt("YoursCell")}</dt><dd>{pending.value || wt("EmptyValue")}</dd>
        <dt className="text-muted-foreground">{wt("CurrentCell")}</dt><dd>{textValue(pending.current) || wt("EmptyValue")}</dd>
      </dl>
      <div className="flex justify-end gap-1.5">
        <Button size="sm" variant="outline" onClick={() => { surface.useCurrentCell(row.rowID, field.id); surface.setWriteFocus(undefined); }}>{wt("UseCurrent")}</Button>
        <Button size="sm" onClick={() => surface.keepMineCell(row.rowID, field.id)}>{wt("KeepMine")}</Button>
      </div>
    </div> : <div className="space-y-2">
      <p>{pending.code ? translateWorkspaceError(pending.code, pending.error || wt("WriteFailed")) : (pending.error || wt("WriteFailed"))}</p>
      <Button size="sm" variant="outline" onClick={() => { surface.discardCellWrite(row.rowID, field.id); surface.setWriteFocus(undefined); }}>{wt("Discard")}</Button>
    </div>}
  </CellPopover>;

  const content = inPeek
    ? cellFace(
        field,
        value,
        surface.refs,
        duplicates,
        !field.writable || surface.hasDeletion,
        true,
        () => surface.toggleCheckbox(row, field),
        surface.locale,
        field.kind === "attachment"
          ? (items, index) => surface.openAttachmentPreview?.(row, field, items, index)
          : undefined,
      )
    : undefined;
  const longText = field.kind === "text" && !inPeek && (surface.longDraft || /[\r\n]/.test(editing?.value ?? ""));
  const inlineError = !inPeek && !!editing && canEdit(field) && !longText && !!surface.validationText;
  const inputProps = editing && canEdit(field) ? {
    "aria-label": field.name,
    "aria-invalid": surface.hasValidation,
    "aria-describedby": inlineError ? surface.validationID : undefined,
    value: editing.value,
    onBlur: inPeek && !surface.hasLeave ? () => void surface.commit(undefined, false) : undefined,
  } : undefined;

  const editor = inputProps && editing ? (field.kind === "text"
    ? longText ? <CellPopover close={() => void surface.commit()} onEscapeKeyDown={surface.cancelEdit} onOpenAutoFocus={surface.focusEditor} onCloseAutoFocus={surface.restoreProxy} aria-label={field.name} sideOffset={-rowHeight} alignOffset={-1} collisionPadding={8} className="w-[min(420px,calc(100vw-1rem))] min-w-0 p-0">
        <AutoGrowTextarea
          {...inputProps}
          aria-keyshortcuts="Shift+Enter Escape Enter Control+Enter Meta+Enter"
          externalRef={surface.textRef}
          minHeight={160}
          maxHeight={320}
          rows={5}
          onKeyDown={event => surface.handleKey(event)}
          onCompositionStart={() => surface.setComposing?.(true)}
          onCompositionEnd={event => {
            surface.setComposing?.(false);
            surface.dispatch({ type: "composition", value: event.currentTarget.value });
          }}
          onChange={event => { if (surface.hasValidation) surface.setValidation(""); surface.setLongDraft(true); surface.dispatch({ type: "input", value: editMultiline(editing.value, event.target.value) }); }}
          className="block field-sizing-content max-h-80 min-h-40 w-full resize-none border-0 bg-transparent px-3 py-2.5 leading-[1.55] outline-none"
        />
        <div className="flex justify-between gap-2 border-t px-2.5 py-1.5 text-xs text-faint"><span>{wt("LongTextHint")}</span><span className="shrink-0"><kbd className={keyCap}>{modKeyCap()}</kbd> <kbd className={keyCap}>↵</kbd> {wt("DoneHint")}</span></div>
      </CellPopover>
    : inPeek && prose ? (
      <div className="grid gap-1">
        <AutoGrowTextarea
          {...inputProps}
          data-prose-editor="true"
          aria-keyshortcuts="Enter Escape Control+Enter Meta+Enter"
          externalRef={surface.textRef}
          minHeight={180}
          maxHeight={480}
          rows={6}
          onKeyDown={event => surface.handleKey(event, false, { prose: true })}
          onCompositionStart={() => surface.setComposing?.(true)}
          onCompositionEnd={event => {
            surface.setComposing?.(false);
            surface.dispatch({ type: "composition", value: event.currentTarget.value });
          }}
          onChange={event => { if (surface.hasValidation) surface.setValidation(""); surface.dispatch({ type: "input", value: editMultiline(editing.value, event.target.value) }); }}
          className="block field-sizing-content min-h-[180px] max-h-[60vh] w-full resize-none border-0 bg-transparent py-1.5 text-sm leading-[1.65] outline-none"
        />
        <div className="flex items-center justify-end border-t border-border/50 pt-1 text-[11px] text-faint">
          <span>{formatMessage(wt("RecordPageBodyEditorHint"), { mod: modKeyLabel() })}</span>
        </div>
      </div>
    ) : inPeek ? (
      <AutoGrowTextarea
        {...inputProps}
        externalRef={surface.textRef}
        minHeight={32}
        maxHeight={240}
        rows={Math.max(1, Math.min(6, editing.value.split(/\r\n?|\n/).length))}
        onKeyDown={event => surface.handleKey(event, false, { autoSaveOnEscape: true })}
        onCompositionStart={() => surface.setComposing?.(true)}
        onCompositionEnd={event => {
          surface.setComposing?.(false);
          surface.dispatch({ type: "composition", value: event.currentTarget.value });
        }}
        onChange={event => { if (surface.hasValidation) surface.setValidation(""); surface.dispatch({ type: "input", value: editMultiline(editing.value, event.target.value) }); }}
        className="block field-sizing-content min-h-8 max-h-60 w-full resize-none border-0 bg-transparent p-0 leading-[1.55] outline-none"
      />
    ) : (
      <textarea
        {...inputProps}
        ref={surface.textRef}
        rows={1}
        onKeyDown={event => surface.handleKey(event)}
        onCompositionStart={() => surface.setComposing?.(true)}
        onCompositionEnd={event => {
          surface.setComposing?.(false);
          surface.dispatch({ type: "composition", value: event.currentTarget.value });
        }}
        onChange={event => { if (surface.hasValidation) surface.setValidation(""); surface.dispatch({ type: "input", value: editMultiline(editing.value, event.target.value) }); }}
        className="block h-[30px] w-full resize-none border-0 bg-background px-1.5 leading-[30px] outline-none"
      />
    )
    : <input {...inputProps} ref={surface.inputRef} onKeyDown={event => surface.handleKey(event)} onChange={event => { if (surface.hasValidation) surface.setValidation(""); surface.dispatch({ type: "input", value: event.target.value }); }} onCompositionStart={() => surface.setComposing?.(true)} onCompositionEnd={event => { surface.setComposing?.(false); surface.dispatch({ type: "composition", value: event.currentTarget.value }); }} className={`h-full w-full border-0 outline-none ${inPeek ? "bg-transparent p-0" : "bg-background px-1.5"}`} />) : undefined;

  const validationPopover = inlineError ? <Popover open>
    <PopoverAnchor asChild><span aria-hidden="true" className="pointer-events-none absolute inset-0 opacity-0" /></PopoverAnchor>
    <PopoverContent role="alert" id={surface.validationID} side="bottom" align="start" sideOffset={4} collisionPadding={8}
      onOpenAutoFocus={event => event.preventDefault()} onCloseAutoFocus={event => event.preventDefault()}
      onInteractOutside={event => event.preventDefault()} onEscapeKeyDown={event => event.preventDefault()}
      className="w-max max-w-[min(22rem,calc(100vw-1rem))] min-w-0 px-2.5 py-1.5 text-xs text-destructive">
      {surface.validationText}
    </PopoverContent>
  </Popover> : undefined;

  return { value, pending, content, invalid: inlineError, optionPopover: writePopover || optionPicker || datePicker || referencePicker || attachmentPopover || auditPopover || validationPopover, editor };
}

export const GridCell = memo(function GridCell({
  rowID,
  row,
  field,
  value,
  refs,
  duplicates,
  hydrated,
  title,
  untitled,
  selected,
  outlined,
  inRange,
  searchMatch,
  pending,
  editing,
  surface,
  locale,
  frozen = title,
  frozenLeft,
  frozenShadow = false,
  canvasBacked = false,
  rowHeight = 34,
  cellWidth = 200,
}: {
  rowID: string;
  row?: Row;
  field: FieldInfo;
  value: unknown;
  refs?: WorkspaceRefs;
  duplicates?: Set<string>;
  hydrated: boolean;
  title: boolean;
  untitled: boolean;
  selected: boolean;
  outlined: boolean;
  inRange: boolean;
  searchMatch?: "match" | "active";
  pending?: PendingCell;
  editing?: GridState["editing"];
  surface?: CellSurfaceHandle;
  locale: string;
  frozen?: boolean;
  frozenLeft?: number;
  frozenShadow?: boolean;
  canvasBacked?: boolean;
  rowHeight?: number;
  cellWidth?: number;
}) {
  const controls = surface && row ? buildCellControls(surface, row, field, editing, false) : undefined;
  const editor: ReactNode = controls?.editor;
  const optionPopover: ReactNode = controls?.optionPopover;
  const invalid = controls?.invalid;
  const content = editor ?? cellFace(field, value, refs, duplicates, !field.writable || !hydrated, false, undefined, locale, undefined, canvasBacked, rowHeight, cellWidth);
  const label = content == null && (untitled ? wt("Untitled") : displayCellValue(field, value, locale));
  const canvasGhost = canvasBacked && !editor;
  const frozenClass = frozen
    ? frozenLeft !== undefined
      ? "sticky z-[1]"
      : "sticky left-(--table-gutter-width) z-[1]"
    : "relative";
  return <td id={`table-cell-${rowID}-${field.id}`} role="gridcell" aria-selected={selected} aria-busy={pending?.state === "writing" || undefined} aria-label={`${field.name} · ${rowID}`} title={pending?.state === "conflict" ? wt("Conflict") : pending?.state === "unknown" ? wt("WriteFailed") : undefined} data-row={rowID} data-field={field.id} data-frozen={frozen ? "true" : "false"} data-search-match={searchMatch}
    aria-description={inRange ? wt("RangeSelected") : undefined}
    style={frozen && frozenLeft !== undefined ? { left: frozenLeft } : undefined}
    className={`group content-center truncate border-r border-b px-2 ${frozenClass} ${title ? "font-medium" : ""} ${frozenShadow ? "shadow-[4px_0_8px_-4px_rgba(0,0,0,0.18)] dark:shadow-[4px_0_10px_-4px_rgba(0,0,0,0.36)]" : ""} ${inRange ? "border-cell-range-line" : canvasBacked ? "border-transparent" : "border-grid-line"} ${field.kind === "number" ? "text-right tabular-nums" : ""} ${canvasBacked ? "bg-transparent" : editor ? "bg-background" : searchMatch === "active" ? "bg-warning-soft ring-2 ring-inset ring-warning" : searchMatch === "match" ? "bg-warning-soft/70" : inRange ? "bg-[linear-gradient(var(--cell-range),var(--cell-range))]" : selected ? "bg-[linear-gradient(var(--cell-selected),var(--cell-selected))]" : frozen ? "bg-background group-hover/row:bg-[linear-gradient(var(--grid-row-hover),var(--grid-row-hover))]" : "group-hover/row:bg-(--grid-row-hover)"} ${!canvasGhost && outlined && !editor ? "outline outline-2 -outline-offset-2 outline-primary" : ""} ${editor && canEdit(field) ? `${invalid ? "shadow-[inset_0_0_0_2px_var(--destructive)]" : "shadow-[inset_0_0_0_2px_var(--primary)]"} p-[2px]` : ""} ${!canvasGhost && pending?.state === "rejected" ? "ring-1 ring-inset ring-destructive" : ""} ${canvasGhost ? "" : writeIndicator(pending)} ${editor ? "" : "select-none"}`}>
    {content != null
      ? <span className={canvasGhost ? "opacity-0" : undefined}>{content}</span>
      : <span data-cell-value className={`block truncate ${canvasGhost ? "text-transparent" : ""} ${pending?.state === "unknown" ? "pr-6" : title ? "group-hover/row:mr-16" : ""}`}>{label}</span>}
    {pending?.state === "conflict" && <button type="button" data-write-status data-testid={`conflict-badge-${rowID}-${field.id}`} tabIndex={-1} aria-label={wt("ConflictHeading")} title={wt("ConflictHeading")} className={`absolute right-0 top-0 z-10 inline-flex size-5 items-center justify-center rounded-bl bg-destructive text-[10px] font-bold text-primary-foreground ${canvasGhost ? "opacity-0" : ""}`}>!</button>}
    {pending?.state === "unknown" && <button type="button" data-write-status tabIndex={-1} aria-label={wt("NotSaved")} title={wt("NotSaved")} className="absolute right-1 top-1/2 z-10 inline-flex size-6 -translate-y-1/2 items-center justify-center rounded-control text-destructive hover:bg-destructive/10 focus-visible:outline-2 focus-visible:outline-primary"><CircleAlert aria-hidden className="size-3.5" /></button>}
    {optionPopover}
    {title && !editor && pending?.state !== "unknown" && (
      <div className="absolute right-1.5 top-1/2 flex -translate-y-1/2 items-center gap-1">
        <button
          type="button"
          tabIndex={-1}
          data-open-row
          className="hidden h-[22px] items-center gap-1 rounded-control border border-border/80 bg-background px-1.5 text-[11px] font-medium text-foreground/85 shadow-xs transition-colors hover:border-primary/40 hover:text-primary group-hover/row:inline-flex"
        >
          <PanelRightOpen className="size-3" aria-hidden />
          {wt("Open")}
        </button>
      </div>
    )}
  </td>;
});

export function CellSurface({
  surface,
  row,
  field,
  title = false,
  titleSize = "default",
  prose = false,
  compact = false,
}: {
  surface: CellSurfaceHandle;
  row: Row;
  field: FieldInfo;
  title?: boolean;
  titleSize?: "default" | "large";
  prose?: boolean;
  compact?: boolean;
}) {
  const active = surface.editing?.cell.rowID === row.rowID && surface.editing.cell.fieldID === field.id;
  const isProseText = prose && field.kind === "text";
  const { pending, editor, optionPopover, content, value } = buildCellControls(surface, row, field, active ? surface.editing : undefined, true, isProseText);
  const editable = canClear(field) || auditKind(field);
  const rendered = content && field.kind !== "checkbox" && (!optionKind(field) && !referenceKind(field.kind) || value != null) ? content : displayCellValue(field, value, surface.locale);
  const refIDs = referenceKind(field.kind) ? referenceIDs(field, value) : [];
  const isSummaryIdentity = !editor && field.kind === "identity" && refIDs.length > 0;
  const isSummaryMessage = !editor && (field.kind === "message" || field.kind === "session") && refIDs.length > 0;
  const isSummaryReference = isSummaryIdentity || isSummaryMessage;
  const rowMinHeight = compact ? "min-h-7" : "min-h-8";
  const rowFixedHeight = compact ? "h-7" : "h-8";
  const valueLayout = !title && field.kind === "text" && rendered
    ? isProseText
      ? "block min-h-[72px] py-1.5 text-sm leading-[1.65]"
      : compact
        ? "block min-h-7 py-1 leading-5"
        : "block min-h-8 pt-1.5 pb-1 leading-5"
    : isProseText
      ? "block min-h-[72px] py-1.5 text-sm leading-[1.65]"
      : `flex ${rowMinHeight} items-center`;
  const followsReference =
    !isSummaryReference &&
    ((referenceKind(field.kind) && refIDs.length > 0) || (field.kind === "attachment" && Array.isArray(value) && value.length > 0));
  const href = field.kind === "url" ? webHref(value) : undefined;
  const rawProseText = isProseText && typeof value === "string" ? value : "";
  const titleClass = title
    ? titleSize === "large"
      ? "mb-4 text-[28px] leading-tight font-bold tracking-tight"
      : "mb-4 text-[24px] leading-tight font-bold tracking-tight"
    : rowMinHeight;

  return <div className={`group relative min-w-0 rounded-control ${titleClass} ${pending?.state === "rejected" ? "ring-1 ring-inset ring-destructive" : ""} ${writeIndicator(pending)} ${!editor && followsReference ? "flex items-center" : ""}`}>
    {!editor && followsReference && <div className={`${rowMinHeight} min-w-0 content-center px-1.5 py-0.5`}>{rendered}</div>}
    {editor ? (
      <div key="editor" className={`${rowMinHeight} rounded-control px-2 outline outline-2 ${active && surface.validationText ? "outline-destructive" : "outline-primary"}`}>{editor}</div>
    ) : isSummaryIdentity ? (
      <div data-peek-value={field.id} className={`flex ${rowFixedHeight} min-w-0 items-center`}>
        <IdentityStack
          field={field}
          captions={referenceCaptions(field, refIDs, surface.refs)}
          refs={surface.refs}
          variant="peek"
          compact={compact}
          maxAvatars={4}
          editable={editable || !!pending}
          onEdit={editable || pending ? (trigger) => surface.activatePeekCell(row, field, trigger) : undefined}
        />
      </div>
    ) : isSummaryMessage ? (
      <div data-peek-value={field.id} className={`flex ${rowFixedHeight} min-w-0 items-center`}>
        <MessageCount
          uris={refIDs}
          field={field}
          refs={surface.refs}
          variant="peek"
          compact={compact}
          singleField={!field.config.multiple}
          editable={editable || !!pending}
          onEdit={editable || pending ? (trigger) => surface.activatePeekCell(row, field, trigger) : undefined}
        />
      </div>
    ) : field.kind === "checkbox" && !pending ? (
      content
    ) : isProseText && rawProseText ? (
      <div
        key="prose-view"
        role={editable || pending ? "button" : undefined}
        tabIndex={editable || pending ? 0 : undefined}
        data-peek-value={field.id}
        data-prose-markdown="true"
        aria-label={surface.preview ? `${wt("Edit")} ${field.name}` : undefined}
        className={`rounded-control px-2 py-1.5 text-left transition-colors ${editable || pending ? "cursor-text hover:bg-hover/60 focus-visible:outline-2 focus-visible:outline-ring" : ""}`}
        onClick={(event) => {
          if (!editable && !pending) return;
          const target = event.target as HTMLElement | null;
          if (target?.closest("a, button")) return;
          surface.activatePeekCell(row, field, event.currentTarget);
        }}
        onKeyDown={(event) => {
          if (!editable && !pending) return;
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            surface.activatePeekCell(row, field, event.currentTarget);
          }
        }}
      >
        <Suspense fallback={<div className="whitespace-pre-wrap wrap-anywhere text-sm leading-[1.65]">{rawProseText}</div>}>
          <LazyMarkdown
            text={formatRecordLongTextForMarkdown(rawProseText)}
            variant="prose"
            refs={surface.refs}
            resolveWorkspacePaths
            className="prose-morning text-sm leading-[1.65]"
          />
        </Suspense>
      </div>
    ) : editable || pending ? (
      <button type="button" data-peek-value={field.id} className={`rounded-control px-2 text-left whitespace-pre-wrap wrap-anywhere hover:bg-hover ${valueLayout} ${followsReference ? "shrink-0 text-xs text-muted-foreground opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100" : "w-full"} ${href ? "pe-12" : ""}`} onClick={event => surface.activatePeekCell(row, field, event.currentTarget)} aria-label={surface.preview || followsReference ? `${wt("Edit")} ${field.name}` : undefined}>{followsReference ? wt("Edit") : rendered || <span className="text-muted-foreground">{wt(title ? "Untitled" : "NotSet")}</span>}</button>
    ) : (
      !followsReference && <div className={`flex ${rowMinHeight} items-center px-2 ${compact ? "py-0.5" : "py-1"} whitespace-pre-wrap break-words`}>{rendered}</div>
    )}
    {!editor && href && <a href={href} target="_blank" rel="noopener noreferrer" className="absolute right-1 top-1 rounded-control bg-background p-1 text-xs text-muted-foreground opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 hover:bg-hover">{wt("Open")}</a>}
    {optionPopover}
    {active && surface.validationText && field.kind !== "date" && <p role="alert" className="px-2 text-xs text-destructive">{surface.validationText}</p>}
  </div>;
}
