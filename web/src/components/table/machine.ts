import type { Kind } from "@/lib/workspace-fields";

export type Cell = { rowID: string; fieldID: string };
export type ReferenceCaption = { id: string; name: string; path?: string; kind?: string; duplicate?: boolean; unavailable?: boolean };
export type EditingState = { cell: Cell; value: string; original: unknown; selected?: string[]; time?: string; captions?: ReferenceCaption[]; creations?: string[] };
export type GridState = { cell?: Cell; anchor?: Cell; selection?: { rows: string[]; fields: string[] }; editing?: EditingState; adding?: Kind; peek?: { rowID: string; origin: Cell } };
export type OptionChoice =
  | { kind: "toggle"; option: string; multiple: boolean; caption?: ReferenceCaption }
  | { kind: "create"; name: string; multiple: boolean };
export type MoveParams = { rows: string[]; fields: string[]; rowDelta: number; fieldDelta: number; wrap?: boolean };
export type GridEvent =
  | { type: "openPeek"; cell: Cell }
  | { type: "peekRow"; rowID: string; fieldID?: string }
  | { type: "closePeek" }
  | { type: "resetView" }
  | { type: "addProperty"; kind?: Kind }
  | { type: "select"; cell: Cell; extend?: boolean; rows?: string[]; fields?: string[] }
  | { type: "selectRows"; anchorRow: number; endRow: number; rows: string[]; fields: string[] }
  | { type: "all"; rows: string[]; fields: string[] }
  | { type: "edit"; value: string; original: unknown; time?: string }
  | { type: "editOptions"; original: unknown; selected: string[]; query?: string; captions?: ReferenceCaption[] }
  | { type: "optionQuery"; value: string }
  | { type: "optionToggle"; option: string; multiple: boolean; caption?: ReferenceCaption; clearQuery?: boolean }
  | { type: "optionCreate"; name: string; multiple: boolean; clearQuery?: boolean }
  | { type: "optionRemoveAt"; index: number; clearQuery?: boolean }
  | { type: "optionRemoveLast" }
  | { type: "input"; value: string }
  | { type: "time"; value: string }
  | { type: "cancel" }
  | { type: "commit" }
  | { type: "move"; rows: string[]; fields: string[]; rowDelta: number; fieldDelta: number; wrap?: boolean; extend?: boolean }
  | { type: "composition"; value: string }
  | { type: "replaceRow"; from: string; to: string }
  | { type: "clear" };

const clamp = (index: number, size: number) => Math.max(0, Math.min(size - 1, index));

export function computeMoveTarget(state: GridState, params: MoveParams): Cell | undefined {
  const row = state.cell ? params.rows.indexOf(state.cell.rowID) : -1;
  const column = state.cell ? params.fields.indexOf(state.cell.fieldID) : -1;
  if (row < 0 || column < 0 || !params.rows.length || !params.fields.length) return state.cell;
  const position = clamp(row * params.fields.length + column + params.fieldDelta, params.rows.length * params.fields.length);
  return params.wrap
    ? { rowID: params.rows[Math.floor(position / params.fields.length)], fieldID: params.fields[position % params.fields.length] }
    : { rowID: params.rows[clamp(row + params.rowDelta, params.rows.length)], fieldID: params.fields[clamp(column + params.fieldDelta, params.fields.length)] };
}

export function resolveOptionChoice(
  editing: EditingState | undefined,
  choice: OptionChoice,
  clearQuery = true,
): { editing?: EditingState; commitDraft?: EditingState } {
  if (!editing?.selected) return {};
  if (choice.kind === "toggle") {
    const selected = editing.selected;
    const nextSelected = !choice.multiple
      ? [choice.option]
      : selected.includes(choice.option)
        ? selected.filter(option => option !== choice.option)
        : [...selected, choice.option];
    const captions = choice.caption
      ? [...(editing.captions ?? []).filter(caption => caption.id !== choice.option), choice.caption]
      : editing.captions;
    const nextEditing: EditingState = {
      ...editing,
      value: clearQuery ? "" : editing.value,
      selected: nextSelected,
      ...(captions ? { captions } : {}),
    };
    return choice.multiple ? { editing: nextEditing } : { editing: nextEditing, commitDraft: nextEditing };
  }
  const nextSelected = choice.multiple ? [...editing.selected, choice.name] : [choice.name];
  const nextEditing: EditingState = {
    ...editing,
    value: clearQuery ? "" : editing.value,
    selected: nextSelected,
    creations: [...(editing.creations ?? []), choice.name],
  };
  return choice.multiple ? { editing: nextEditing } : { editing: nextEditing, commitDraft: nextEditing };
}

function endpoints(state: GridState, rows: string[], fields: string[]) {
  if (!state.cell) return;
  const anchor = state.anchor ?? state.cell;
  const [row, start] = [rows.indexOf(state.cell.rowID), rows.indexOf(anchor.rowID)];
  const [column, left] = [fields.indexOf(state.cell.fieldID), fields.indexOf(anchor.fieldID)];
  if (Math.min(row, start, column, left) < 0) return;
  return { top: Math.min(row, start), bottom: Math.max(row, start), left: Math.min(column, left), right: Math.max(column, left) };
}

export function gridBounds(state: GridState, rows: string[], fields: string[]) {
  const bounds = endpoints(state, rows, fields);
  if (!bounds || !state.selection) return bounds;
  const { top, bottom, left, right } = bounds;
  const matches = (selected: string[], current: string[], first: number, last: number) =>
    selected.length === last - first + 1 && selected.every((id, index) => current[first + index] === id);
  if (matches(state.selection.rows, rows, top, bottom) && matches(state.selection.fields, fields, left, right)) return bounds;
}

export function gridMachine(state: GridState, event: GridEvent): GridState {
  if (event.type === "resetView") return {};
  if (event.type === "openPeek") return { cell: event.cell, peek: { rowID: event.cell.rowID, origin: event.cell } };
  if (event.type === "peekRow") {
    if (!state.peek) return state;
    const origin = { rowID: event.rowID, fieldID: event.fieldID ?? state.peek.origin.fieldID };
    return { cell: origin, peek: { rowID: event.rowID, origin } };
  }
  if (event.type === "closePeek") return { cell: state.peek?.origin ?? state.cell };
  const next = cellMachine(state, event);
  return state.peek && next.peek !== state.peek ? { ...next, peek: state.peek } : next;
}

function cellMachine(state: GridState, event: Exclude<GridEvent, { type: "openPeek" | "peekRow" | "closePeek" | "resetView" }>): GridState {
  if (event.type === "addProperty") return { ...state, adding: event.kind };
  if (event.type === "select") {
    const next: GridState = { cell: event.cell, ...(event.extend ? { anchor: state.anchor ?? state.cell } : {}) };
    if (event.extend && event.rows && event.fields) {
      const bounds = endpoints(next, event.rows, event.fields);
      if (bounds) next.selection = { rows: event.rows.slice(bounds.top, bounds.bottom + 1), fields: event.fields.slice(bounds.left, bounds.right + 1) };
    }
    return next;
  }
  if (event.type === "selectRows") {
    if (!event.rows.length || !event.fields.length) return state;
    const start = clamp(event.anchorRow, event.rows.length);
    const end = clamp(event.endRow, event.rows.length);
    const top = Math.min(start, end);
    const bottom = Math.max(start, end);
    return {
      anchor: { rowID: event.rows[start], fieldID: event.fields[0] },
      cell: { rowID: event.rows[end], fieldID: event.fields.at(-1)! },
      selection: { rows: event.rows.slice(top, bottom + 1), fields: event.fields },
    };
  }
  if (event.type === "all") {
    if (!event.rows.length || !event.fields.length) return state;
    return { anchor: { rowID: event.rows[0], fieldID: event.fields[0] }, cell: { rowID: event.rows.at(-1)!, fieldID: event.fields.at(-1)! }, selection: { rows: event.rows, fields: event.fields } };
  }
  if (event.type === "edit") {
    if (!state.cell) return state;
    return { cell: state.cell, editing: { cell: state.cell, value: event.value, original: event.original, ...(event.time !== undefined && { time: event.time }) } };
  }
  if (event.type === "editOptions") {
    if (!state.cell) return state;
    return { cell: state.cell, editing: { cell: state.cell, value: event.query ?? "", original: event.original, selected: event.selected, ...(event.captions && { captions: event.captions }) } };
  }
  if (event.type === "optionQuery")
    return state.editing?.selected ? { ...state, editing: { ...state.editing, value: event.value } } : state;
  if (event.type === "optionToggle") {
    const { editing } = resolveOptionChoice(state.editing, { kind: "toggle", option: event.option, multiple: event.multiple, caption: event.caption }, !!event.clearQuery);
    return editing ? { ...state, editing } : state;
  }
  if (event.type === "optionCreate") {
    const { editing } = resolveOptionChoice(state.editing, { kind: "create", name: event.name, multiple: event.multiple }, !!event.clearQuery);
    return editing ? { ...state, editing } : state;
  }
  if (event.type === "optionRemoveLast")
    return state.editing?.selected?.length ? { ...state, editing: { ...state.editing, selected: state.editing.selected.slice(0, -1) } } : state;
  if (event.type === "optionRemoveAt")
    return state.editing?.selected
      ? { ...state, editing: { ...state.editing, value: event.clearQuery ? "" : state.editing.value, selected: state.editing.selected.filter((_, index) => index !== event.index) } }
      : state;
  if (event.type === "input" || event.type === "composition")
    return state.editing ? { ...state, editing: { ...state.editing, value: event.value } } : state;
  if (event.type === "time")
    return state.editing ? { ...state, editing: { ...state.editing, time: event.value } } : state;
  if (event.type === "replaceRow") {
    const cell = state.cell?.rowID === event.from ? { ...state.cell, rowID: event.to } : state.cell;
    const anchor = state.anchor?.rowID === event.from ? { ...state.anchor, rowID: event.to } : state.anchor;
    const editing = state.editing?.cell.rowID === event.from
      ? { ...state.editing, cell: { ...state.editing.cell, rowID: event.to } }
      : state.editing;
    const selection = state.selection && { ...state.selection, rows: state.selection.rows.map(id => id === event.from ? event.to : id) };
    return { cell, anchor, selection, editing };
  }
  if (event.type === "cancel") return { cell: state.editing?.cell ?? state.cell };
  if (event.type === "clear") return {};
  if (event.type === "commit") return { cell: state.editing?.cell ?? state.cell };
  if (event.type === "move") {
    const row = state.cell ? event.rows.indexOf(state.cell.rowID) : -1;
    const column = state.cell ? event.fields.indexOf(state.cell.fieldID) : -1;
    if (row < 0 || column < 0 || !event.rows.length || !event.fields.length) return state;
    const next = computeMoveTarget(state, event);
    if (!next) return state;
    return gridMachine(state, { type: "select", cell: next, extend: event.extend, rows: event.rows, fields: event.fields });
  }
  return state;
}
