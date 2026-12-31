import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ArrowDown, ArrowLeft, ArrowRight, ArrowUp, Check, ChevronRight, Copy, EyeOff, ListFilter, Pin, PinOff, SquarePen, X, type LucideIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Field, FormRow, Input, Switch } from "@/components/ui/form";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { ApiError, client, errorMessage, type Schemas } from "@/lib/api";
import {
  admitFieldImpact,
  committedItem,
  completeOptions,
  fieldRequest,
  firstSort,
  kinds,
  newField,
  normalizeSchemaName,
  previewField,
  primaryEligible,
  tableSettingsRequest,
  type Change,
  type Config,
  type FieldPatch,
  type Impact,
  type Kind,
  type LayoutPatch,
  type Settings,
} from "@/lib/workspace-fields";
import { readTable, type FieldInfo, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { type Problem, type Receipt } from "@/lib/workspace";
import { formatMessage } from "@/locales/format-message";
import { tableFieldTerm, tableText, wt, workspaceNoticeText, type WorkspaceNotice, type workspaceEnglish } from "@/locales/workspace";
import { LocalizedError } from "@/locales/localized-error";
import { shared } from "@/locales/shared";
import { ProblemView, useWorkspaceWrite, WriteView } from "./write";
import { LayoutEditor } from "./view-controls";
import { TableSettings } from "./table-settings";
import { TableSettingsSaveQueue } from "./table-settings-queue";
import { FieldConfigForm } from "./field-config-form";
import { CommandMenu } from "./command-menu";
import { TablePickerCombobox } from "./table-picker-combobox";
import { FieldIcon } from "@/components/table/field-icon";
import { TableSelect } from "@/components/table/table-select";

type PanelMode =
  | "Field"
  | "Name"
  | "FieldSettings"
  | "FieldType"
  | "DeleteField"
  | "DeleteOption"
  | "DeleteView"
  | "Fields"
  | "TableSettings";
type FieldEditorMode = "FieldType" | "FieldSettings" | "DeleteField" | "DeleteOption";
type FieldCommandLabel =
  | "Ascending"
  | "Descending"
  | "Filter"
  | "HideFieldMenu"
  | "FreezeUpToColumn"
  | "UnfreezeColumns"
  | "InsertLeft"
  | "InsertRight"
  | "DuplicatePropertyMenu";
type FieldOption = NonNullable<FieldInfo["config"]["options"]>[number];
type Panel = { mode: PanelMode; id?: string; tag?: string; target?: View; anchor?: HTMLElement; kind?: Kind; option?: FieldOption };
type Item = NonNullable<Receipt["items"]>[number];
type Request = Parameters<typeof unwrapWorkspace>[0];
type Position = Schemas["http.TablePositionInput"];
const viewNameRetries = 2;

type CreateViewLayout = {
  layout?: "table" | "board" | "timeline" | "calendar" | "gantt" | "plugin";
  groupByFieldID?: string;
  dateFieldID?: string;
  endDateFieldID?: string;
  coverFieldID?: string;
  calendarMode?: "month" | "week" | "day";
  ganttScale?: "day" | "week" | "month" | "quarter" | "year";
  ganttRowMode?: "all_rows" | "visible_horizon";
  pluginPackage?: string;
  pluginPanelID?: string;
};

function nextViewName(table: Table, layout: "table" | "board" | "timeline" | "calendar" | "gantt" | "plugin" = "table") {
  const used = new Set(table.views.map(view => view.name));
  const labelKey =
    layout === "board"
      ? "NewBoardDefault"
      : layout === "timeline"
        ? "NewTimelineDefault"
        : layout === "calendar"
          ? "NewCalendarDefault"
          : layout === "gantt"
            ? "NewGanttDefault"
            : "NewViewDefault";
  const label = tableText(labelKey);
  let number = layout === "table" ? 2 : 1;
  while (used.has(formatMessage(label, { n: number }))) number++;
  return formatMessage(label, { n: number });
}

export function useTableTools(
  table: Table | undefined,
  view: View | undefined,
  locked: boolean,
  refresh: (committed?: Item) => Promise<Table | undefined>,
  select: (id: string, tag?: string) => void,
) {
  const [panel, setPanel] = useState<Panel>(),
    [errorNotice, setErrorNotice] = useState<WorkspaceNotice>(),
    [waiting, wait] = useState(false);
  const fail = (value: unknown) => setErrorNotice(!value ? undefined : value instanceof LocalizedError
    ? { key: value.code as keyof typeof workspaceEnglish }
    : typeof value === "object" && value && "key" in value ? value as WorkspaceNotice
    : { message: typeof value === "string" ? value : errorMessage(value) });
  const error = workspaceNoticeText(errorNotice);
  const after = useRef<(receipt: Receipt) => Promise<void>>(undefined),
    refused = useRef<((problem: Problem) => void) | undefined>(undefined),
    conflicted = useRef<(() => void) | undefined>(undefined),
    failedRef = useRef<((message: string) => void) | undefined>(undefined),
    retryName = useRef<(() => void) | undefined>(undefined),
    retryRead = useRef<AbortController>(undefined),
    live = useRef({ table, view, locked });
  live.current = { table, view, locked };
  useEffect(() => () => retryRead.current?.abort(), [table?.id]);
  const write = useWorkspaceWrite((receipt, problem) => {
    if (receipt?.status === "committed" && after.current) {
      wait(true);
      void after
        .current(receipt)
        .catch((err) => {
          const message = errorMessage(err);
          fail(message);
          failedRef.current?.(message);
        })
        .finally(() => wait(false));
    } else if ((!receipt || receipt.status === "failed") && problem?.code === "key_conflict") {
      if (retryName.current) retryName.current();
      else failedRef.current?.(problem.message);
    } else if (problem?.code === "force_required" && refused.current) {
      refused.current(problem);
    } else if (problem?.code === "etag_conflict") {
      failedRef.current?.(problem.message);
      if (conflicted.current) conflicted.current();
      else {
        setPanel(undefined);
        void refresh();
      }
    } else if (problem) {
      failedRef.current?.(problem.message);
    }
  });
  const busy = locked || write.blocked || waiting;
  function open(mode: PanelMode, id?: string, anchor?: HTMLElement, kind?: Kind, option?: FieldOption) {
    if (busy) return;
    fail("");
    write.dismiss();
    setPanel({
      mode,
      id,
      anchor,
      kind,
      option,
      tag: table?.definitionETag,
      target: mode === "DeleteView" ? panel?.target : undefined,
    });
  }
  function confirmDeleteView(target: View) {
    if (!table || busy || table.views.length < 2) return;
    fail("");
    write.dismiss();
    setPanel({ mode: "DeleteView", tag: table.definitionETag, target });
  }
  function send(
    action: string,
    request: (requestID: string) => Request,
    follow?: (item: Item, latest: Table) => void,
    match?: (item: Item) => boolean,
    onRefused?: (problem: Problem) => void,
    onConflict?: () => void,
    repropose?: (latest: Table) => (requestID: string) => Request,
    keepPanel = false,
    onFailed?: (message: string) => void,
  ) {
    if (!table || busy) return;
    const original = table;
    fail("");
    refused.current = onRefused;
    conflicted.current = onConflict;
    failedRef.current = onFailed;
    const start = (request: (requestID: string) => Request) => write.begin(
      id => {
        after.current = async (receipt) => {
          const item = committedItem(receipt, original.id, action, id);
          if (match && !match(item)) throw new Error(wt("ReadMismatch"));
          const latest = await refresh(item);
          if (!latest || latest.id !== original.id) throw new Error(wt("SavedReadFailed"));
          if (!keepPanel) setPanel(undefined);
          follow?.(item, latest);
        };
        return () => unwrapWorkspace<Receipt>(request(id));
      },
      () =>
        !live.current.locked &&
        live.current.table?.definitionETag === original.definitionETag &&
        live.current.view?.viewETag === view?.viewETag,
    );
    let retries = viewNameRetries;
    retryName.current = repropose && (() => {
      if (retries === 0) return;
      retries--;
      const controller = new AbortController();
      retryRead.current = controller;
      wait(true);
      void readTable(original.id, controller.signal).then(latest => {
        if (!controller.signal.aborted && latest.id === original.id && !live.current.locked && live.current.table?.id === original.id && live.current.view?.view.id === view?.view.id) {
          void start(repropose(latest));
        }
      }).catch(reason => {
        if (!controller.signal.aborted) fail(errorMessage(reason));
      }).finally(() => {
        if (retryRead.current !== controller) return;
        retryRead.current = undefined;
        wait(false);
      });
    });
    return start(request);
  }
  function add(
    position?: Position,
    source?: FieldInfo,
    creation?: Schemas["http.TableFieldInput"],
    options?: { keepPanel?: boolean },
  ) {
    if (!table) return;
    if (source && !completeOptions(source)) {
      fail({ key: "PartialOptions" });
      void refresh();
      return;
    }
    const body = { ifDefinitionETag: table.definitionETag, field: newField(table, source, creation), position };
    send(
      "add",
      (requestID) =>
        client.POST("/api/v1/workspace/tables/{id}/fields", {
          ...rawResponse,
          params: { path: { id: table.id } },
          body: { ...body, requestID },
        }),
      (item, latest) => {
        if (!latest.fields.some((field) => field.id === item.fieldID))
          throw new Error(`${wt("MissingField")} ${item.fieldID}`);
        if (!creation) setPanel({ mode: "Name", id: item.fieldID, tag: latest.definitionETag });
      },
      (item) => item.status === "applied" && !!item.fieldID && !!item.definitionETag,
      undefined,
      undefined,
      undefined,
      options?.keepPanel,
    );
  }
  function patchField(
    field: FieldInfo,
    patch: FieldPatch,
    options?: { keepPanel?: boolean; onCommitted?: () => void },
  ) {
    if (!table) return;
    send(
      "configure",
      (requestID) =>
        client.PATCH("/api/v1/workspace/tables/{id}/fields/{fid}", {
          ...rawResponse,
          params: { path: { id: table.id, fid: field.id } },
          body: { ...patch, ifDefinitionETag: table.definitionETag, requestID },
        }),
      () => options?.onCommitted?.(),
      (item) => item.fieldID === field.id && !!item.definitionETag,
      undefined,
      undefined,
      undefined,
      options?.keepPanel,
    );
  }
  function settings(
    patch: Settings,
    options?: { keepPanel?: boolean; onCommitted?: () => void; onFailed?: (message: string) => void },
  ) {
    if (!table) return;
    send(
      "tableSettings",
      requestID => tableSettingsRequest(table.id, table.definitionETag, patch, requestID),
      () => options?.onCommitted?.(),
      (item) => !!item.definitionETag,
      undefined,
      undefined,
      undefined,
      options?.keepPanel,
      options?.onFailed,
    );
  }
  function patchView(patch: LayoutPatch, target = view, options?: { keepPanel?: boolean }) {
    if (!table || !target) return;
    send(
      "updateView",
      (requestID) =>
        client.PATCH("/api/v1/workspace/tables/{id}/views/{vid}", {
          ...rawResponse,
          params: { path: { id: table.id, vid: target.view.id } },
          body: { ...patch, ifViewETag: target.viewETag, requestID },
        }),
      undefined,
      (item) => item.viewID === target.view.id && !!item.viewETag,
      undefined,
      undefined,
      undefined,
      options?.keepPanel,
    );
  }
  function createView(name: string | undefined, duplicate: boolean, target = view, options?: CreateViewLayout) {
    if (!table || !target || (duplicate && target.status !== "ready")) return;
    const {
      fieldOrder,
      hidden,
      widths,
      sort,
      filter,
      layout,
      groupByFieldID,
      dateFieldID,
      endDateFieldID,
      coverFieldID,
      calendarMode,
      ganttScale,
      ganttRowMode,
      pluginPackage,
      pluginPanelID,
      rowHeight,
      frozenFieldID,
    } = target.view;
    const requestedLayout = options?.layout ?? (duplicate ? layout : undefined);
    const propose = (latest: Table) => {
      const proposed = name ?? nextViewName(latest, requestedLayout ?? "table");
      const liveFieldIDs = new Set(latest.fields.map((field) => field.id));
      const inheritedFieldOrder = [
        ...fieldOrder.filter((id) => liveFieldIDs.has(id)),
        ...latest.fields.map((field) => field.id).filter((id) => !fieldOrder.includes(id)),
      ];
      const requiredVisible = new Set(
        [
          latest.primary,
          options?.groupByFieldID,
          options?.dateFieldID,
          options?.endDateFieldID,
        ].filter((id): id is string => Boolean(id)),
      );
      const inheritedHidden = hidden.filter((id) => liveFieldIDs.has(id) && !requiredVisible.has(id));
      const extra: Partial<Schemas["http.TableCreateViewReq"]> = duplicate
        ? {
            fieldOrder: inheritedFieldOrder,
            hidden: hidden.filter((id) => liveFieldIDs.has(id)),
            widths,
            sort,
            filter,
            ...(layout && layout !== "table" ? { layout } : {}),
            ...(groupByFieldID ? { groupByFieldID } : {}),
            ...(dateFieldID ? { dateFieldID } : {}),
            ...(endDateFieldID ? { endDateFieldID } : {}),
            ...(coverFieldID ? { coverFieldID } : {}),
            ...(calendarMode ? { calendarMode } : {}),
            ...(ganttScale ? { ganttScale } : {}),
            ...(ganttRowMode ? { ganttRowMode } : {}),
            ...(pluginPackage ? { pluginPackage } : {}),
            ...(pluginPanelID ? { pluginPanelID } : {}),
            ...(rowHeight ? { rowHeight } : {}),
            ...(frozenFieldID ? { frozenFieldID } : {}),
          }
        : {
            fieldOrder: inheritedFieldOrder,
            hidden: inheritedHidden,
            ...(options?.layout ? { layout: options.layout } : {}),
            ...(options?.pluginPackage ? { pluginPackage: options.pluginPackage } : {}),
            ...(options?.pluginPanelID ? { pluginPanelID: options.pluginPanelID } : {}),
            ...(options?.groupByFieldID ? { groupByFieldID: options.groupByFieldID } : {}),
            ...(options?.dateFieldID ? { dateFieldID: options.dateFieldID } : {}),
            ...(options?.endDateFieldID ? { endDateFieldID: options.endDateFieldID } : {}),
            ...(options?.coverFieldID ? { coverFieldID: options.coverFieldID } : {}),
            ...(options?.calendarMode ? { calendarMode: options.calendarMode } : {}),
            ...(options?.ganttScale ? { ganttScale: options.ganttScale } : {}),
            ...(options?.ganttRowMode ? { ganttRowMode: options.ganttRowMode } : {}),
          };
      return (requestID: string) => client.POST("/api/v1/workspace/tables/{id}/views", {
        ...rawResponse,
        params: { path: { id: table.id } },
        body: { name: proposed, requestID, ...extra },
      });
    };
    send(
      "createView",
      propose(table),
      (item, latest) => {
        const received = latest.views.find((entry) => entry.id === item.viewID);
        if (!received) throw new Error(`${wt("MissingView")} ${item.viewID}`);
        select(received.id, received.viewETag);
      },
      (item) => item.status === "applied" && !!item.viewID && !!item.viewETag,
      undefined,
      undefined,
      name === undefined ? propose : undefined,
    );
  }
  function deleteView(target = view) {
    if (!table || !target || table.views.length < 2) return;
    const index = table.views.findIndex((entry) => entry.id === target.view.id),
      neighbors = [...table.views.slice(index + 1), ...table.views.slice(0, index).reverse()];
    send(
      "deleteView",
      (requestID) =>
        client.DELETE("/api/v1/workspace/tables/{id}/views/{vid}", {
          ...rawResponse,
          params: {
            path: { id: table.id, vid: target.view.id },
            query: { ifViewETag: target.viewETag },
            header: { "Idempotency-Key": requestID },
          },
        }),
      (item, latest) => {
        if (target.view.id !== view?.view.id) return;
        const next = target.isDefault
          ? latest.views.find(
              (entry) =>
                entry.isDefault && entry.id === item.defaultViewID && entry.viewETag === item.defaultViewETag,
            )
          : neighbors.find((entry) => latest.views.some((other) => other.id === entry.id));
        if (!next) throw new Error(wt("ReadMismatch"));
        select(next.id, target.isDefault ? item.defaultViewETag : undefined);
      },
      (item) =>
        item.status === "applied" &&
        item.viewID === target.view.id &&
        (!target.isDefault || (!!item.defaultViewID && !!item.defaultViewETag)),
    );
  }
  return {
    panel,
    busy,
    retryingName: !!retryRead.current,
    error,
    fail,
    write,
    open,
    confirmDeleteView,
    close: () => setPanel(undefined),
    add,
    settings,
    patchField,
    patchView,
    createView,
    deleteView,
    refresh,
    send,
  };
}
export type Tools = ReturnType<typeof useTableTools>;

function FieldName({ field, table, tools }: { field: FieldInfo; table: Table; tools: Tools }) {
  const [name, edit] = useState(field.name),
    ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    ref.current?.focus();
    ref.current?.select();
  }, []);
  function save() {
    const normalized = name.trim().normalize();
    const duplicate = table.fields.some((entry) => entry.id !== field.id && entry.name === normalized);
    if (!normalized || /\p{Cc}/u.test(normalized) || duplicate) {
      tools.fail(duplicate ? { message: "duplicate_field" } : { key: "InvalidName" });
      ref.current?.focus();
      return;
    }
    if (normalized === field.name) tools.close();
    else tools.patchField(field, { name: normalized });
  }
  return (
    <Input
      ref={ref}
      aria-label={`${wt("Name")} · ${field.id}`}
      className="w-full"
      value={name}
      readOnly={tools.busy}
      onChange={(event) => edit(event.target.value)}
      onKeyDown={(event) => {
        if (!event.nativeEvent.isComposing && event.key === "Enter") {
          event.preventDefault();
          save();
        } else if (event.key === "Escape") tools.close();
      }}
    />
  );
}
export function ToolDialog({
  title,
  description,
  titleClassName,
  close,
  children,
  footer,
  className,
  closeLabel,
  overlayClassName,
}: {
  title: string;
  description?: string;
  titleClassName?: string;
  close: () => void;
  children: ReactNode;
  footer?: ReactNode;
  className?: string;
  closeLabel?: false;
  overlayClassName?: string;
}) {
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) close();
      }}
    >
      <DialogContent closeLabel={closeLabel} overlayClassName={overlayClassName} className={`flex flex-col overflow-hidden ${className ?? ""}`}>
        <DialogHeader title={title} description={description} titleClassName={titleClassName} spacious={!!description && closeLabel === false} />
        <div className="grid min-h-0 gap-2 overflow-y-auto">{children}</div>
        {footer && <DialogFooter className="shrink-0">{footer}</DialogFooter>}
      </DialogContent>
    </Dialog>
  );
}
export function TableTools({
  table,
  view,
  tools,
  rowsKey,
  onFilterField,
  enableFilterField = false,
  frozenCount = 0,
  onFreezeUpTo,
  onUnfreezeAll,
  fieldPanelHandledExternally = false,
  totalCount,
}: {
  table: Table;
  view: View;
  tools: Tools;
  rowsKey: string | number;
  onFilterField?: (fieldID: string) => void;
  enableFilterField?: boolean;
  frozenCount?: number;
  onFreezeUpTo?: (fieldID: string) => void;
  onUnfreezeAll?: () => void;
  fieldPanelHandledExternally?: boolean;
  totalCount?: number;
}) {
  const panel = tools.panel,
    field = table.fields.find((item) => item.id === panel?.id),
    target = panel?.target ?? view;
  const fieldMenuRef = useRef<HTMLDivElement>(null);
  const typeButtonRef = useRef<HTMLButtonElement>(null);
  const [typeMenu, setTypeMenu] = useState<HTMLElement>();
  useEffect(() => { setTypeMenu(undefined); }, [panel]);
  const fieldCommand = (label: FieldCommandLabel, run: () => void, disabled = false, Icon?: LucideIcon) => (
    <button role="menuitem" disabled={disabled || tools.busy} title={disabled ? wt("Unsupported") : undefined}
      onClick={() => { tools.close(); run(); }}>{Icon && <Icon aria-hidden="true" className="size-3.5 text-muted-foreground" />}{tableText(label)}</button>
  );
  return (
    <>
      {view.issues.map((issue) => (
        <p role="alert" key={issue.fieldPath}>
          {wt("RepairView")} · {issue.lastName} · {issue.fieldID} · {issue.fieldPath}: {issue.reason}
        </p>
      ))}
      {tools.error && <p role="alert">{tools.error}</p>}
      {!tools.retryingName && (tools.write.state.phase === "unknown" || (!panel && tools.write.state.phase === "settled" && tools.write.state.problem)) && <WriteView write={tools.write} />}
      {panel?.mode === "Field" && field && panel.anchor && (
        <CommandMenu anchor={panel.anchor} label={field.name} close={tools.close} contentRef={fieldMenuRef} neutralFocus className="w-[264px] min-w-[264px] [&>hr]:-mx-1.5 [&>hr]:my-1.5">
          <div className="flex min-w-0 items-center gap-1.5 px-0.5 pt-0.5 pb-1.5"><span className="grid h-[30px] w-6 shrink-0 place-items-center rounded-control border border-input text-muted-foreground"><FieldIcon kind={field.kind} /></span><Input className="h-[30px] min-w-0 px-2" aria-label={tableText("PropertyName")} defaultValue={field.name} onKeyDown={event => {
            if (event.key === "Enter" && !event.nativeEvent.isComposing) event.currentTarget.blur();
            if (event.key === "Escape") tools.close();
          }} onBlur={event => {
            const name = normalizeSchemaName(event.currentTarget.value);
            if (!name || name === field.name) return;
            if (table.fields.some(entry => entry.id !== field.id && entry.name === name)) tools.fail({ key: "DuplicateProperty" });
            else tools.patchField(field, { name });
          }} /></div>
          <button role="menuitem" disabled={tools.busy} onClick={() => tools.open("FieldSettings", field.id, panel.anchor)}><SquarePen aria-hidden="true" className="size-3.5 text-muted-foreground" />{tableText("EditProperty")}</button>
          {enableFilterField && onFilterField && fieldCommand("Filter", () => onFilterField(field.id), !field.operators.length, ListFilter)}
          {fieldCommand(
            "Ascending",
            () => tools.patchView({ sort: firstSort(view, field.id, false) }),
            !field.sortable,
            ArrowUp,
          )}
          {fieldCommand(
            "Descending",
            () => tools.patchView({ sort: firstSort(view, field.id, true) }),
            !field.sortable,
            ArrowDown,
          )}
          <button role="menuitem" ref={typeButtonRef} aria-haspopup="menu" aria-expanded={!!typeMenu} disabled={tools.busy} className={typeMenu ? "bg-hover" : undefined} onClick={() => setTypeMenu(current => current ? undefined : fieldMenuRef.current ?? undefined)} onKeyDown={event => {
            if (event.key === "ArrowRight") { event.preventDefault(); setTypeMenu(fieldMenuRef.current ?? undefined); }
          }}><FieldIcon kind={field.kind} className="size-3.5 text-muted-foreground" />{tableText("Type")}<span className="ml-auto inline-flex items-center gap-1 text-sm text-faint">{tableFieldTerm(field.kind)}<ChevronRight aria-hidden="true" className="size-3.5" /></span></button>
          <hr />
          {fieldCommand("DuplicatePropertyMenu", () => tools.add({ after: field.id }, field), false, Copy)}
          {fieldCommand("InsertLeft", () => tools.add({ before: field.id }), false, ArrowLeft)}
          {fieldCommand("InsertRight", () => tools.add({ after: field.id }), false, ArrowRight)}
          <hr />
          {onFreezeUpTo && fieldCommand("FreezeUpToColumn", () => onFreezeUpTo(field.id), false, Pin)}
          {onUnfreezeAll && frozenCount > 0 && fieldCommand("UnfreezeColumns", () => onUnfreezeAll(), false, PinOff)}
          {fieldCommand("HideFieldMenu", () => tools.patchView({ hidden: [...view.view.hidden, field.id] }), table.primary === field.id, EyeOff)}
          {typeMenu && <CommandMenu anchor={typeMenu} label={tableText("Type")} side="right" neutralFocus className="w-[220px] min-w-[220px]" close={() => { setTypeMenu(undefined); typeButtonRef.current?.focus({ preventScroll: true }); }}>
            <div role="heading" aria-level={2} className="px-2 pt-1.5 pb-1 text-xs font-medium text-faint">{tableText("Type")}</div>
            {kinds.map(kind => <button key={kind} role="menuitemradio" aria-checked={kind === field.kind} onClick={() => {
              if (kind === field.kind) { setTypeMenu(undefined); typeButtonRef.current?.focus(); }
              else tools.open("FieldType", field.id, undefined, kind);
            }}><FieldIcon kind={kind} className="size-3.5 text-muted-foreground" />{tableFieldTerm(kind)}{kind === field.kind && <Check aria-hidden="true" className="ml-auto size-3.5 text-faint" />}</button>)}
          </CommandMenu>}
        </CommandMenu>
      )}
      {panel?.mode === "Name" && field && view.view.hidden.includes(field.id) && (
        <ToolDialog title={wt("Name")} close={tools.close}>
          <FieldName field={field} table={table} tools={tools} />
        </ToolDialog>
      )}
      {panel?.mode === "FieldSettings" && field && !fieldPanelHandledExternally && (
        <FieldSidePanel
          key={table.id}
          table={table}
          view={view}
          field={field}
          tools={tools}
          rowsKey={rowsKey}
          returnFocusEl={panel.anchor}
          onNavigateToSearchIndex={() => tools.open("TableSettings", "advanced")}
        />
      )}
      {panel &&
        field &&
        (panel.mode !== "FieldType" || !!panel.kind) &&
        (panel.mode === "FieldType" || panel.mode === "DeleteField" || panel.mode === "DeleteOption") && (
          <FieldEditor
            key={`${field.id}:${table.definitionETag}:${panel.mode}`}
            table={table}
            field={field}
            mode={panel.mode}
            tools={tools}
            rowsKey={rowsKey}
            targetKind={panel.kind}
            targetOption={panel.option}
          />
        )}
      {panel?.mode === "DeleteView" && (
        <DeleteViewDialog key={target.viewETag} view={target} tools={tools} />
      )}
      {panel?.mode === "Fields" && (
        <LayoutEditor
          key={`${view.viewETag}:${table.definitionETag}`}
          table={table}
          view={view}
          tools={tools}
        />
      )}
      {panel?.mode === "TableSettings" && (
        <TableSettings
          key={table.id}
          table={table}
          view={view}
          tools={tools}
          rowsKey={rowsKey}
          initialTab={panel.id}
          totalCount={totalCount}
        />
      )}
    </>
  );
}
function DeleteViewDialog({ view, tools }: { view: View; tools: Tools }) {
  return (
    <ToolDialog
      title={shared.confirmObject(wt("Delete"), view.view.name)}
      close={tools.close}
      footer={
        <>
          <Button autoFocus onClick={tools.close}>
            {wt("Cancel")}
          </Button>
          <Button
            variant="destructive"
            disabled={tools.busy}
            onClick={() => tools.deleteView(view)}
          >
            {wt("Delete")}
          </Button>
        </>
      }
    >
      <ProblemView problem={tools.write.state.problem} />
      {wt("DeleteView")}
    </ToolDialog>
  );
}
function FieldEditor({
  table,
  field,
  mode,
  tools,
  rowsKey,
  targetKind,
  targetOption,
}: {
  table: Table;
  field: FieldInfo;
  mode: FieldEditorMode;
  tools: Tools;
  rowsKey: string | number;
  targetKind?: Kind;
  targetOption?: FieldOption;
}) {
  const [kind] = useState(targetKind ?? field.kind),
    [config, setConfig] = useState<Config>(() => {
      if (targetKind) return targetKind === "number" ? { format: "plain" } : {};
      const { options: _options, ...config } = field.config;
      return config;
    }),
    [description, describe] = useState(field.description),
    [replacement, replace] = useState(""),
    [error, fail] = useState<unknown>();
  const [review, setReview] = useState<{ intent: Change; impact: Impact; generation: typeof rowsKey }>(),
    [loading, load] = useState(false),
    [retryDisabled, disableRetry] = useState(false),
    epoch = useRef(0),
    retryTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined),
    cancel = useRef<HTMLButtonElement>(null);
  useEffect(
    () => () => {
      epoch.current++;
      clearTimeout(retryTimer.current);
    },
    [],
  );
  useEffect(() => {
    epoch.current++;
    setReview(undefined);
    load(false);
    if (mode === "DeleteField" || targetOption) void preview();
    if (targetKind && targetKind !== "relation" && !needsReplacement) void preview(true);
  }, [rowsKey, mode === "DeleteField" ? replacement : undefined]);
  const destructive =
    mode === "DeleteField" ||
    !!targetOption ||
    kind !== field.kind ||
    !!config.withTime !== !!field.config.withTime ||
    !!config.multiple !== !!field.config.multiple ||
    config.table !== field.config.table;
  const needsReplacement = table.primary === field.id && (mode === "DeleteField" || !primaryEligible(kind, config));
  const replacing = needsReplacement ? replacement || undefined : undefined;
  const mixedSettings =
    mode === "FieldSettings" &&
    destructive &&
    description !== field.description;
  const intent: Change =
    mode === "DeleteField"
      ? { action: "removeField", replacementPrimary: replacing }
      : targetOption
        ? { action: "removeOption", optionOps: [{ op: "remove", id: targetOption.id }] }
        : { action: "convertField", to: { kind: kind as Kind, config }, replacementPrimary: replacing };
  const displayed = review?.generation === rowsKey ? review : undefined;
  const affectedViews = new Map<string, { name: string; needsRepair: boolean }>();
  for (const { id, name, effect } of displayed?.impact.views ?? []) {
    affectedViews.set(id, { name, needsRepair: effect === "needsRepair" || !!affectedViews.get(id)?.needsRepair });
  }
  function discard() {
    epoch.current++;
    setReview(undefined);
    load(false);
    fail("");
  }
  function updateReview(impact: Impact, reviewedIntent: Change) {
    setReview({ impact, intent: reviewedIntent, generation: rowsKey });
    disableRetry(true);
    clearTimeout(retryTimer.current);
    retryTimer.current = setTimeout(() => disableRetry(false), 1000);
    cancel.current?.focus();
  }
  function handleRefused(problem: Problem, reviewedIntent = intent) {
    try {
      const impact = admitFieldImpact(table, field, reviewedIntent, problem.impact);
      if (!impact.requiresClear) throw new Error(wt("ReadMismatch"));
      updateReview(impact, reviewedIntent);
    } catch (error) {
      fail(error);
    }
  }
  async function preview(applyLossless = false, reviewedIntent = intent, afterConflict = false) {
    const generation = ++epoch.current;
    if (!afterConflict) setReview(undefined);
    load(true);
    fail("");
    try {
      const impact = await previewField(table, field, reviewedIntent);
      if (epoch.current !== generation) return;
      if (afterConflict) updateReview(impact, reviewedIntent);
      else if (applyLossless && !impact.requiresClear && !impact.blockers.length) sendReviewed(reviewedIntent);
      else {
        setReview({ impact, intent: reviewedIntent, generation: rowsKey });
        cancel.current?.focus();
      }
    } catch (err) {
      if (epoch.current === generation) fail(err);
    } finally {
      if (epoch.current === generation) load(false);
    }
  }
  function sendReviewed(reviewedIntent: Change, impact?: Impact) {
    const flags = impact?.requiresClear ? { force: true, ifTableMatch: impact.tableETag } : undefined;
    tools.send(
      reviewedIntent.action,
      id => fieldRequest(table, field.id, reviewedIntent, id, flags),
      undefined,
      item => item.fieldID === field.id && !!item.definitionETag,
      problem => handleRefused(problem, reviewedIntent),
      flags?.ifTableMatch ? () => void preview(false, reviewedIntent, true) : undefined,
    );
  }
  function save() {
    if (tools.busy || loading || retryDisabled || mixedSettings) return;
    if (!targetOption && mode !== "DeleteField" && kind === "relation" && !config.table) {
      fail(new LocalizedError(() => wt("TargetTable"), "TargetTable"));
      return;
    }
    if (destructive) {
      if (intent.action === "convertField" && !displayed) {
        void preview(true);
        return;
      }
      if (!displayed) {
        void preview();
        return;
      }
      const { impact, intent: reviewedIntent } = displayed;
      if (impact.blockers.length) return;
      sendReviewed(reviewedIntent, impact);
      return;
    }
    const patch: FieldPatch = {};
    if (description !== field.description) patch.description = description;
    if (Object.entries(config).some(([key, value]) => value !== field.config[key as keyof Config]))
      patch.config = config;
    if (Object.keys(patch).length) tools.patchField(field, patch);
  }
  const set = (next: Config) => {
    discard();
    setConfig(next);
  };
  const deletion = mode === "DeleteField" || !!targetOption;
  const tableConflict = tools.write.state.problem?.code === "etag_conflict";
  const loss = displayed?.intent.action === "convertField" && displayed.impact.requiresClear ? displayed : undefined;
  const chosenKindNeedsInput = targetKind === "relation" || needsReplacement;
  if (targetKind && !chosenKindNeedsInput && !displayed && !error && !tools.write.state.problem)
    return <p role="status">{tableText("Loading")}</p>;
  const title = loss?.intent.action === "convertField"
    ? formatMessage(tableText("ChangeFieldType"), { name: field.name, type: tableFieldTerm(loss.intent.to.kind) })
    : mode === "DeleteField" ? formatMessage(tableText("DeleteFieldTitle"), { name: field.name })
    : targetKind ? `${tableText("Type")}: ${tableFieldTerm(targetKind)}`
    : mode === "FieldSettings" ? `${tableText("EditProperty")}: ${field.name}`
    : `${tableText(mode)} · ${field.name}`;
  const confirmLabel = loss ? formatMessage(tableText("ClearAndChange"), { n: loss.impact.counts.clearCount })
    : deletion ? tableText(!displayed ? "Loading" : targetOption ? "Delete" : "DeleteFieldConfirm")
    : tableText(!destructive ? "Save" : intent.action === "convertField" ? "Convert" : "PreviewImpact");
  return (
    <ToolDialog
      title={title}
      description={loss ? formatMessage(tableText(field.kind === "text" && kind === "number" ? "TextToNumberLoss" : "LossyChange"), {
        count: loss.impact.counts.clearCount, rows: loss.impact.counts.rows, type: tableFieldTerm(kind),
      }) : undefined}
      titleClassName={loss ? "text-[16px]" : undefined}
      close={tools.close}
      className={loss ? "top-[14vh] w-[calc(100%-2rem)] max-w-[440px] translate-y-0 gap-2 border-0" : undefined}
      closeLabel={loss ? false : undefined}
      overlayClassName={loss ? "bg-scrim" : undefined}
      footer={
        <>
          <Button ref={cancel} autoFocus variant="outline" className={loss ? "border-0 bg-transparent px-3.5 text-base shadow-[inset_0_0_0_1px_var(--input)] hover:bg-hover hover:text-foreground hover:shadow-[inset_0_0_0_1px_var(--input)] focus:outline-2 focus:outline-offset-1 focus:outline-solid focus:outline-ring focus-visible:ring-0" : undefined} onClick={tools.close}>
            {tableText("Cancel")}
          </Button>
          <Button
            className={loss ? "px-3.5 text-base" : undefined}
            variant={
              displayed && (displayed.impact.action !== "convertField" || displayed.impact.requiresClear)
                ? "destructive"
                : "default"
            }
            disabled={
              tools.busy ||
              loading || retryDisabled ||
              mixedSettings ||
              (deletion && !displayed) ||
              (tableConflict && !!error) ||
              !!displayed?.impact.blockers.length ||
              (mode === "FieldType" && !destructive)
            }
            onClick={save}
          >
            {confirmLabel}
          </Button>
        </>
      }
    >
      {loss && <LossyChangeSamples impact={loss.impact} />}
      {mode === "DeleteField" && displayed?.impact && <p>{formatMessage(tableText("DeleteFieldEffect"), { count: displayed.impact.counts.clearCount })}</p>}
      {targetOption && displayed && <p>{formatMessage(tableText("DeleteOptionRows"), { count: displayed.impact.counts.affectedRows, name: targetOption.name })}</p>}
      {affectedViews.size > 0 && <ul aria-label={tableText("Views")} className="list-disc space-y-1 pl-5 text-sm">
        {[...affectedViews].map(([id, { name, needsRepair }]) => <li key={id}>{name}{needsRepair && ` · ${tableText("RepairView")}`}</li>)}
      </ul>}
      {tableConflict && !loading && !error && <p role="status">{tableText("TableChangedReview")}</p>}
      {mixedSettings && <p role="alert">{wt("SeparateSettings")}</p>}
      {mode === "FieldSettings" && (
        <>
          <label>
            {tableText("Description")}{" "}
            <input value={description} onChange={(event) => describe(event.target.value)} />
          </label>
          {!destructive && primaryEligible(field.kind, field.config) && (
            <Button
              disabled={tools.busy}
              onClick={() => tools.settings({ primary: table.primary === field.id ? null : field.id })}
            >
              {tableText(table.primary === field.id ? "NoPrimary" : "Primary")}
            </Button>
          )}
        </>
      )}
      {(mode === "FieldSettings" || (mode === "FieldType" && kind === "relation" && !displayed)) && (
        <ConfigInputs kind={kind} config={config} set={set} currentTablePath={table.path} />
      )}
      {needsReplacement && (
        <Field label={tableText("Replacement")}>
          {({ id }) => (
            <TableSelect
              id={id}
              aria-label={tableText("Replacement")}
              value={replacement}
              options={[
                { value: "", label: tableText("NoPrimary") },
                ...table.fields
                  .filter((entry) => entry.id !== field.id && primaryEligible(entry.kind, entry.config))
                  .map((entry) => ({
                    value: entry.id,
                    label: entry.name,
                    icon: <FieldIcon kind={entry.kind} className="size-3.5" />,
                  })),
              ]}
              onChange={(nextValue) => {
                discard();
                replace(nextValue);
              }}
            />
          )}
        </Field>
      )}
      {loading && <p role="status">{tableText("Loading")}</p>}
      {!!error && (
        <div>
          {error instanceof ApiError && error.data ? (
            <ProblemView problem={error.data as Problem} />
          ) : (
            <p role="alert">{errorMessage(error)}</p>
          )}
          <Button disabled={tools.busy || loading || retryDisabled} onClick={() => tableConflict ? void preview(false, displayed?.intent, true) : deletion && !displayed ? void preview() : save()}>{tableText("Retry")}</Button>
        </div>
      )}
      {!!displayed?.impact.blockers.length && <p role="alert">{tableText("PropertyChangeBlocked")}</p>}
      <ProblemView problem={tableConflict || tools.write.state.problem?.code === "force_required" ? undefined : tools.write.state.problem} />
    </ToolDialog>
  );
}
export function FieldSidePanel({
  table,
  view,
  field,
  tools,
  rowsKey,
  returnFocusEl,
  onNavigateToSearchIndex,
  pendingSwitchField,
  onConfirmPendingSwitch,
  onCancelPendingSwitch,
  onInlineConfirmStateChange,
}: {
  table: Table;
  view?: View;
  field: FieldInfo;
  tools: Tools;
  rowsKey: string | number;
  returnFocusEl?: HTMLElement;
  onNavigateToSearchIndex?: () => void;
  pendingSwitchField?: { id: string; name: string; anchor?: HTMLElement };
  onConfirmPendingSwitch?: () => void;
  onCancelPendingSwitch?: () => void;
  onInlineConfirmStateChange?: (active: boolean) => void;
}) {
  const [pendingCount, setPendingCount] = useState(0);
  const [hasInlineConfirm, setHasInlineConfirm] = useState(false);
  const [escapeSignal, setEscapeSignal] = useState(0);
  const [undoAction, setUndoAction] = useState<(() => void) | undefined>();
  const undoTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const panelRef = useRef<HTMLElement>(null);
  const tableRef = useRef(table);
  tableRef.current = table;
  const toolsRef = useRef(tools);
  toolsRef.current = tools;
  const hasInlineConfirmRef = useRef(hasInlineConfirm);
  hasInlineConfirmRef.current = hasInlineConfirm;

  const saveQueue = useMemo(
    () =>
      new TableSettingsSaveQueue({
        getDefinitionETag: () => tableRef.current.definitionETag,
        readLatestTable: () => readTable(tableRef.current.id),
        onAfterCommit: async (receipt) => {
          const applied = receipt.items?.find((item) => item.status === "applied");
          return await toolsRef.current.refresh(applied);
        },
        onStateChange: (count) => setPendingCount(count),
      }),
    [table.id],
  );

  useEffect(() => {
    saveQueue.syncETag(table.definitionETag, table);
  }, [saveQueue, table]);

  useEffect(
    () => () => {
      if (undoTimerRef.current) clearTimeout(undoTimerRef.current);
    },
    [],
  );

  useEffect(() => {
    setHasInlineConfirm(false);
    panelRef.current?.focus({ preventScroll: true });
  }, [field.id]);

  useEffect(() => {
    onInlineConfirmStateChange?.(hasInlineConfirm);
  }, [hasInlineConfirm, onInlineConfirmStateChange]);

  useEffect(
    () => () => {
      onInlineConfirmStateChange?.(false);
    },
    [onInlineConfirmStateChange],
  );

  const closeAndRestoreFocus = useCallback(() => {
    const target = returnFocusEl;
    toolsRef.current.close();
    if (target?.isConnected) {
      target.focus({ preventScroll: true });
      requestAnimationFrame(() => {
        if (target.isConnected) target.focus({ preventScroll: true });
      });
    }
  }, [returnFocusEl]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape") return;
      if (document.querySelector('[data-radix-popper-content-wrapper], [role="dialog"], [role="alertdialog"]')) {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      if (hasInlineConfirmRef.current) {
        setEscapeSignal((n) => n + 1);
        return;
      }
      closeAndRestoreFocus();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [closeAndRestoreFocus]);

  const showUndo = useCallback((action: () => void) => {
    if (undoTimerRef.current) clearTimeout(undoTimerRef.current);
    setUndoAction(() => action);
    undoTimerRef.current = setTimeout(() => setUndoAction(undefined), 7000);
  }, []);

  return (
    <aside
      ref={panelRef}
      tabIndex={-1}
      data-field-side-panel=""
      aria-label={`${tableText("EditProperty")}: ${field.name}`}
      className="flex h-full min-h-0 w-[340px] shrink-0 flex-col border-l border-border-subtle bg-background outline-none max-sm:w-full"
    >
      <div className="flex h-11 shrink-0 items-center justify-between gap-2 border-b border-border-subtle px-4">
        <div className="flex min-w-0 items-center gap-2">
          <FieldIcon
            kind={field.kind}
            primary={field.id === table.primary}
            className="size-4 shrink-0 text-muted-foreground"
          />
          <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{field.name}</h2>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          {pendingCount > 0 && (
            <span role="status" className="text-xs text-muted-foreground">
              {wt("Sending")}
            </span>
          )}
          {undoAction && pendingCount === 0 && (
            <div
              role="status"
              data-settings-inline-undo=""
              className="inline-flex items-center gap-1 rounded-control border border-border-subtle bg-muted/60 px-1.5 py-0.5 text-[11px]"
            >
              <span className="text-muted-foreground">{wt("SettingsSavedUndo")}</span>
              <button
                type="button"
                onClick={() => {
                  const fn = undoAction;
                  setUndoAction(undefined);
                  if (undoTimerRef.current) clearTimeout(undoTimerRef.current);
                  fn();
                }}
                className="font-medium text-primary hover:underline"
              >
                {wt("SettingsUndo")}
              </button>
            </div>
          )}
          <Button
            type="button"
            size="icon-sm"
            variant="ghost"
            aria-label={wt("Close")}
            onClick={closeAndRestoreFocus}
          >
            <X className="size-4" />
          </Button>
        </div>
      </div>
      {pendingSwitchField && (
        <div
          role="alert"
          data-field-switch-guard=""
          className="shrink-0 space-y-2 border-b border-warning/35 bg-warning-soft/50 px-4 py-2.5 text-xs"
        >
          <p className="text-foreground">
            {formatMessage(wt("FieldPanelSwitchGuard"), { name: pendingSwitchField.name })}
          </p>
          <div className="flex items-center justify-end gap-1.5">
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 px-2 text-xs"
              onClick={onCancelPendingSwitch}
            >
              {wt("FieldPanelKeepConfirming")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="destructive"
              className="h-7 px-2 text-xs"
              onClick={onConfirmPendingSwitch}
            >
              {wt("FieldPanelDiscardAndSwitch")}
            </Button>
          </div>
        </div>
      )}
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
        <FieldConfigForm
          key={field.id}
          table={table}
          view={view}
          field={field}
          tools={tools}
          rowsKey={rowsKey}
          inline
          showPrimaryToggle
          saveQueue={saveQueue}
          onShowUndo={showUndo}
          onInlineConfirmChange={setHasInlineConfirm}
          escapeSignal={escapeSignal}
          onNavigateToSearchIndex={onNavigateToSearchIndex}
          onDeleted={closeAndRestoreFocus}
        />
      </div>
    </aside>
  );
}
export function LossyChangeSamples({ impact }: { impact: Impact }) {
  const count = impact.counts.clearCount;
  const clearedSamples = impact.samples.filter(
    (sample) =>
      sample.afterMissing ||
      sample.after === undefined ||
      sample.after === null ||
      Boolean(sample.reason),
  );
  const shown = clearedSamples.slice(0, 3);
  return <div className="pt-1 pb-2.5">
    {shown.length > 0 && <div className="rounded-control bg-sidebar px-2.5 py-2 text-sm leading-[1.45]">{shown.map(sample => <div key={sample.rowID} className="grid grid-cols-[minmax(0,1fr)_auto] gap-2 py-0.5"><span className="truncate">“{typeof sample.before === "string" ? sample.before : JSON.stringify(sample.before)}”</span><span className="text-faint">→ {tableText("EmptyAfterChange")}</span></div>)}
      {count > shown.length && <p className="py-0.5 text-faint">{formatMessage(tableText("MoreSamples"), { n: count - shown.length })}</p>}
    </div>}
  </div>;
}
export function ConfigInputs({
  kind,
  config,
  set,
  currentTablePath,
  disabled = false,
  autoDisplayHint,
  onFormatCommit,
  onDisplayCommit,
  onDetailBlur,
}: {
  kind: string;
  config: Config;
  set: (value: Config) => void;
  currentTablePath?: string;
  disabled?: boolean;
  autoDisplayHint?: "long" | "short";
  onFormatCommit?: (next: Config) => void;
  onDisplayCommit?: (next: Config) => void;
  onDetailBlur?: (prop: "decimals" | "currency" | "timezone", next: Config) => void;
}) {
  if (kind === "text") {
    const autoLabel = autoDisplayHint
      ? formatMessage(tableText("TextDisplayAutoCurrent"), {
          current: tableText(autoDisplayHint === "long" ? "TextDisplayLongBadge" : "TextDisplayShortBadge"),
        })
      : tableText("TextDisplayAuto");
    const currentDisplay = config.display === "long" || config.display === "short" ? config.display : "auto";
    const displayChoices: Array<{ value: "auto" | "long" | "short"; label: string; description: string }> = [
      { value: "auto", label: autoLabel, description: tableText("TextDisplayAutoDesc") },
      { value: "long", label: tableText("TextDisplayLong"), description: tableText("TextDisplayLongDesc") },
      { value: "short", label: tableText("TextDisplayShort"), description: tableText("TextDisplayShortDesc") },
    ];
    const chooseDisplay = (nextDisplay: "auto" | "long" | "short") => {
      if (disabled || nextDisplay === currentDisplay) return;
      const nextConfig: Config = { ...config, display: nextDisplay };
      set(nextConfig);
      onDisplayCommit?.(nextConfig);
    };
    return (
      <div className="grid gap-1.5">
        <span className="text-xs font-medium text-foreground">{tableText("TextDisplayMode")}</span>
        <div
          role="radiogroup"
          aria-label={tableText("TextDisplayMode")}
          className="grid gap-1.5"
        >
          {displayChoices.map((choice, index) => {
            const checked = currentDisplay === choice.value;
            return (
              <button
                key={choice.value}
                type="button"
                role="radio"
                aria-checked={checked}
                disabled={disabled}
                onClick={() => chooseDisplay(choice.value)}
                onKeyDown={(event) => {
                  if (event.key === "ArrowDown" || event.key === "ArrowRight") {
                    event.preventDefault();
                    chooseDisplay(displayChoices[(index + 1) % displayChoices.length].value);
                  } else if (event.key === "ArrowUp" || event.key === "ArrowLeft") {
                    event.preventDefault();
                    chooseDisplay(
                      displayChoices[(index - 1 + displayChoices.length) % displayChoices.length].value,
                    );
                  }
                }}
                className={`flex w-full items-start gap-2.5 rounded-control border px-3 py-2 text-left transition-colors disabled:opacity-50 ${
                  checked
                    ? "border-primary/50 bg-primary/5"
                    : "border-border-subtle bg-background hover:bg-hover/60"
                }`}
              >
                <span
                  aria-hidden="true"
                  className={`mt-0.5 grid size-4 shrink-0 place-items-center rounded-full border ${
                    checked ? "border-primary" : "border-input"
                  }`}
                >
                  {checked && <span className="size-2 rounded-full bg-primary" />}
                </span>
                <span className="min-w-0 flex-1">
                  <span className="block text-xs font-medium text-foreground">{choice.label}</span>
                  <span className="mt-0.5 block text-[11px] leading-4 text-muted-foreground">
                    {choice.description}
                  </span>
                </span>
              </button>
            );
          })}
        </div>
      </div>
    );
  }
  if (kind === "number")
    return (
      <div className="grid gap-3">
        <FormRow cols={2}>
          <Field label={tableText("Format")}>
            {({ id }) => (
              <TableSelect
                id={id}
                aria-label={tableText("Format")}
                value={config.format ?? "plain"}
                disabled={disabled}
                options={(["plain", "integer", "percent", "currency"] as const).map((format) => ({
                  value: format,
                  label: tableFieldTerm(format),
                }))}
                onChange={(nextFormat) => {
                  const nextConfig: Config = {
                    format: nextFormat,
                    decimals: nextFormat === "integer" ? 0 : config.decimals,
                    ...(nextFormat === "currency" ? { currency: config.currency || "CNY" } : {}),
                  };
                  set(nextConfig);
                  onFormatCommit?.(nextConfig);
                }}
              />
            )}
          </Field>
          <Field label={tableText("Decimals")}>
            {({ id }) => (
              <Input
                id={id}
                aria-label={tableText("Decimals")}
                type="number"
                min="0"
                step="1"
                disabled={disabled || config.format === "integer"}
                value={config.decimals ?? ""}
                onChange={(event) =>
                  set({ ...config, decimals: event.target.value ? Number(event.target.value) : undefined })
                }
                onBlur={() => onDetailBlur?.("decimals", config)}
              />
            )}
          </Field>
        </FormRow>
        {config.format === "currency" && (
          <Field label={tableText("Currency")}>
            {({ id }) => (
              <Input
                id={id}
                aria-label={tableText("Currency")}
                disabled={disabled}
                value={config.currency ?? ""}
                onChange={(event) => set({ ...config, currency: event.target.value.toUpperCase() })}
                onBlur={() => onDetailBlur?.("currency", config)}
              />
            )}
          </Field>
        )}
      </div>
    );
  if (kind === "date")
    return (
      <div className="grid gap-3">
        <div className="flex items-center justify-between gap-2 rounded-control border border-border-subtle bg-background px-3 py-2">
          <span className="text-sm font-medium text-foreground">{tableText("WithTime")}</span>
          <Switch
            aria-label={tableText("WithTime")}
            checked={!!config.withTime}
            disabled={disabled}
            onCheckedChange={(checked) =>
              set(checked ? { withTime: true, timezone: config.timezone || "UTC" } : { withTime: false })
            }
          />
        </div>
        {config.withTime && (
          <Field label={tableText("Timezone")}>
            {({ id }) => (
              <Input
                id={id}
                aria-label={tableText("Timezone")}
                disabled={disabled}
                value={config.timezone ?? "UTC"}
                onChange={(event) => set({ ...config, timezone: event.target.value })}
                onBlur={() => onDetailBlur?.("timezone", config)}
              />
            )}
          </Field>
        )}
      </div>
    );
  if (kind === "file" || kind === "relation" || kind === "identity" || kind === "message" || kind === "session")
    return (
      <div className="grid gap-3">
        <div className="flex items-center justify-between gap-2 rounded-control border border-border-subtle bg-background px-3 py-2">
          <span className="text-sm font-medium text-foreground">{tableText("Multiple")}</span>
          <Switch
            aria-label={tableText("Multiple")}
            checked={!!config.multiple}
            disabled={disabled}
            onCheckedChange={(checked) => set({ ...config, multiple: checked })}
          />
        </div>
        {kind === "relation" && (
          <RelationTarget
            id={typeof config.table === "string" ? config.table : ""}
            choose={(table) => set({ ...config, table })}
            currentTablePath={currentTablePath}
          />
        )}
      </div>
    );
  return null;
}
export function RelationTarget({
  id,
  choose,
  currentTablePath,
}: {
  id: string;
  choose: (id: string | undefined) => void;
  currentTablePath?: string;
}) {
  return (
    <div className="grid gap-1.5">
      <span className="text-sm font-medium">{tableText("RelationTargetName")}</span>
      <TablePickerCombobox
        value={id || undefined}
        currentTablePath={currentTablePath}
        onChange={(tableID) => choose(tableID)}
      />
    </div>
  );
}
