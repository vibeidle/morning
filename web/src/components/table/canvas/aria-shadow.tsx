import {
  memo,
  type ClipboardEvent,
  type CSSProperties,
  type DragEvent,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
} from "react";
import { ArrowDown, ArrowUp, MoreVertical } from "lucide-react";
import { Input } from "@/components/ui/form";
import { normalizeSchemaName } from "@/lib/workspace-fields";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo, Row, Table, View } from "@/lib/workspace-rows";
import { tableText as wt } from "@/locales/workspace";
import { displayedValue, GridCell, type CellSurfaceHandle } from "../cell-surface";
import { FieldIcon } from "../field-icon";
import type { Cell, GridState } from "../machine";
import type { PendingCell, useDefinitionWrites } from "../writes";
import { HEADER_HEIGHT, type CoordinateManager } from "./coordinate-manager";

export interface AriaShadowVirtualItem {
  key: string | number | bigint;
  index: number;
  start: number;
}

export interface CanvasAriaShadowLayerProps {
  table: Table;
  view: View;
  fields: readonly FieldInfo[];
  widths: readonly number[];
  addWidth: number;
  coordManager: CoordinateManager;
  scrollLeft: number;
  scrolledLeft?: boolean;
  viewportWidth: number;
  frozenCount: number;
  rowHeight: number;
  totalHeight: number;
  rows: readonly Row[];
  renderedItems: readonly AriaShadowVirtualItem[];
  hydrated: ReadonlyMap<string, Row>;
  refs: WorkspaceRefs;
  locale: string;
  titleID?: string;
  preview: boolean;
  skeletonPending: boolean;
  activePeekID?: string;
  visibleCell?: Cell;
  failureCell?: Cell;
  state: GridState;
  bounds?: { top: number; bottom: number; left: number; right: number };
  fullRowSelection?: boolean;
  allRowsSelected?: boolean;
  writeFocus?: Cell & { requestID?: string };
  relationDuplicates: ReadonlyMap<string, Set<string>>;
  cellSurface: CellSurfaceHandle;
  cellStatus: (rowID: string, fieldID: string) => PendingCell | undefined;
  tools: ReturnType<typeof useDefinitionWrites>;
  resizingFieldID?: string;
  columnDrag?: { id: string; before?: string; after?: string };
  setColumnDrag: (drag?: { id: string; before?: string; after?: string }) => void;
  reorderColumn: (id: string, target: string, after: boolean) => void;
  resizeColumn: (field: FieldInfo, event: PointerEvent<HTMLSpanElement>) => void;
  fitColumn: (field: FieldInfo) => void;
  onColumnHeaderClick?: (field: FieldInfo, anchor: HTMLElement) => void;
  addPropertyControl: ReactNode;
  onSelectAllRows?: () => void;
  onGutterPointerDown?: (rowIndex: number, event: PointerEvent<HTMLTableCellElement>) => void;
  openRowMenu: (rowID: string, event: MouseEvent<HTMLButtonElement>) => void;
  onKeyDown: (event: KeyboardEvent<HTMLElement>) => void;
  onCopy?: (event: ClipboardEvent<HTMLElement>) => void;
  onCut?: (event: ClipboardEvent<HTMLElement>) => void;
  onPaste: (event: ClipboardEvent<HTMLElement>) => void;
  onPointerDown: (event: PointerEvent<HTMLElement>) => void;
  onPointerOver: (event: PointerEvent<HTMLElement>) => void;
  onClick: (event: MouseEvent<HTMLElement>) => void;
  onDoubleClick: (event: MouseEvent<HTMLElement>) => void;
  onContextMenu: (event: MouseEvent<HTMLElement>) => void;
  onDragOver?: (event: DragEvent<HTMLElement>) => void;
  onDrop?: (event: DragEvent<HTMLElement>) => void;
  canvasBacked: boolean;
  searchMatchKeys?: ReadonlySet<string>;
  activeSearchMatchKey?: string;
}

export const WIDE_TABLE_COL_THRESHOLD = 20;

/**
 * Memoized viewport-scoped ARIA semantic shadow layer overlaying the Canvas 2D surface.
 * Preserves the full semantic HTML table/grid contract (role=grid, columnheader, row, gridcell,
 * #table-cell-{rowID}-{fieldID}, checkboxes, [Open], evidence jump, and conflict badges)
 * while staying bounded to viewport rows (and viewport columns on wide >20-col tables).
 */
export const CanvasAriaShadowLayer = memo(function CanvasAriaShadowLayer({
  table,
  view,
  fields,
  widths,
  addWidth,
  coordManager,
  scrollLeft,
  scrolledLeft,
  viewportWidth,
  frozenCount,
  rowHeight,
  totalHeight,
  rows,
  renderedItems,
  hydrated,
  refs,
  locale,
  titleID,
  preview,
  skeletonPending,
  activePeekID,
  visibleCell,
  failureCell,
  state,
  bounds,
  fullRowSelection = false,
  allRowsSelected = false,
  writeFocus,
  relationDuplicates,
  cellSurface,
  cellStatus,
  tools,
  resizingFieldID,
  columnDrag,
  setColumnDrag,
  reorderColumn,
  resizeColumn,
  fitColumn,
  onColumnHeaderClick,
  addPropertyControl,
  onSelectAllRows,
  onGutterPointerDown,
  openRowMenu,
  onKeyDown,
  onCopy,
  onCut,
  onPaste,
  onPointerDown,
  onPointerOver,
  onClick,
  onDoubleClick,
  onContextMenu,
  onDragOver,
  onDrop,
  canvasBacked,
  searchMatchKeys,
  activeSearchMatchKey,
}: CanvasAriaShadowLayerProps) {
  const hasFrozenShadow = scrolledLeft ?? scrollLeft > 0;
  const gutterWidth = coordManager.getGutterWidth();
  const useWideColWindow = fields.length > WIDE_TABLE_COL_THRESHOLD;
  const colRange = useWideColWindow
    ? coordManager.getVisibleColRange(scrollLeft, viewportWidth, 1)
    : null;
  const visibleColIndices = colRange
    ? [...colRange.frozen, ...colRange.scrollable]
    : fields.map((_, index) => index);
  const visibleColSet = useWideColWindow ? new Set(visibleColIndices) : null;

  const columnsStyle = {
    gridTemplateColumns: `var(--table-gutter-width) ${[...widths, addWidth].map((width) => `${width}px`).join(" ")}`,
  };
  const minWidth = `calc(${widths.reduce((sum, width) => sum + width, addWidth)}px + var(--table-gutter-width))`;
  const activeDescendantID = visibleCell ? `table-cell-${visibleCell.rowID}-${visibleCell.fieldID}` : undefined;

  return (
    <table
      role="grid"
      aria-label={table.name}
      aria-rowcount={rows.length + 1}
      aria-colcount={fields.length}
      aria-activedescendant={activeDescendantID}
      data-canvas-backed={canvasBacked ? "true" : "false"}
      style={{ minWidth, "--table-gutter-width": `${gutterWidth}px` } as CSSProperties}
      className="relative z-[1] grid w-full text-base"
      onKeyDown={onKeyDown}
      onCopy={onCopy}
      onCut={onCut}
      onPaste={onPaste}
      onPointerDown={onPointerDown}
      onPointerOver={onPointerOver}
      onClick={onClick}
      onDoubleClick={onDoubleClick}
      onContextMenu={onContextMenu}
      onDragOver={onDragOver}
      onDrop={onDrop}
    >
      <thead className="sticky top-0 z-10 bg-background">
        <tr style={{ ...columnsStyle, height: HEADER_HEIGHT }} className="grid">
          <th
            scope="col"
            className="sticky left-0 z-20 flex items-center justify-center whitespace-nowrap border-r border-b border-grid-line bg-background"
          >
            {onSelectAllRows ? (
              <button
                type="button"
                aria-label={wt("SelectAllRows")}
                title={wt("SelectAllRows")}
                disabled={rows.length === 0 || fields.length === 0}
                onClick={onSelectAllRows}
                className={`flex size-full items-center justify-center font-mono text-[11px] transition-colors hover:bg-hover disabled:opacity-40 ${
                  allRowsSelected ? "bg-primary/10 font-medium text-primary" : "text-muted-foreground/60"
                }`}
              >
                #
              </button>
            ) : (
              <span aria-hidden="true" className="select-none font-mono text-[11px] text-muted-foreground/50">
                #
              </span>
            )}
          </th>
          {fields.map((field, colIndex) => {
            const sortIndex = view.view.sort.findIndex((item) => item.field === field.id);
            const isFrozen = colIndex < frozenCount;
            const isLastFrozen = isFrozen && colIndex === frozenCount - 1;
            const frozenLeft = isFrozen ? coordManager.getColStickyLeft(colIndex) : undefined;
            return (
              <th
                key={field.id}
                data-field={field.id}
                data-frozen={isFrozen ? "true" : "false"}
                scope="col"
                aria-colindex={colIndex + 1}
                aria-sort={sortIndex < 0 ? undefined : view.view.sort[sortIndex].desc ? "descending" : "ascending"}
                aria-description={sortIndex < 0 ? undefined : `${wt("SortPriority")} ${sortIndex + 1}`}
                style={isFrozen ? { left: frozenLeft } : undefined}
                onDragOver={(event) => {
                  if (!columnDrag || field.id === table.primary) return;
                  event.preventDefault();
                  const after =
                    event.clientX >
                    event.currentTarget.getBoundingClientRect().left +
                      event.currentTarget.getBoundingClientRect().width / 2;
                  setColumnDrag({
                    ...columnDrag,
                    before: after ? undefined : field.id,
                    after: after ? field.id : undefined,
                  });
                }}
                onDrop={(event) => {
                  event.preventDefault();
                  if (columnDrag && columnDrag.id !== field.id)
                    reorderColumn(columnDrag.id, field.id, !!columnDrag.after);
                  setColumnDrag(undefined);
                }}
                className={`content-center truncate whitespace-nowrap border-r border-b border-grid-line text-left text-sm font-medium text-muted-foreground ${
                  isFrozen ? "sticky z-20 bg-background" : "relative"
                } ${isLastFrozen && hasFrozenShadow ? "shadow-[4px_0_8px_-4px_rgba(0,0,0,0.18)] dark:shadow-[4px_0_10px_-4px_rgba(0,0,0,0.36)]" : ""}`}
              >
                {(columnDrag?.before === field.id || columnDrag?.after === field.id) && (
                  <span
                    aria-hidden="true"
                    className={`absolute inset-y-0 z-20 w-0.5 bg-primary ${columnDrag.after ? "right-0" : "left-0"}`}
                  />
                )}
                {preview ? (
                  <span className="flex items-center gap-1.5 px-2">
                    <FieldIcon kind={field.kind} primary={field.id === titleID} />
                    <span className="truncate">{field.name}</span>
                  </span>
                ) : tools.panel?.mode === "Name" && tools.panel.id === field.id ? (
                  <Input
                    aria-label={`${wt("Name")} · ${field.name}`}
                    defaultValue={field.name}
                    autoFocus
                    onKeyDown={(event) => {
                      event.stopPropagation();
                      if (event.key === "Enter" && !event.nativeEvent.isComposing) event.currentTarget.blur();
                      if (event.key === "Escape") tools.close();
                    }}
                    onBlur={(event) => {
                      const name = normalizeSchemaName(event.currentTarget.value);
                      if (name && name !== field.name) tools.patchField(field, { name });
                      else tools.close();
                    }}
                  />
                ) : (
                  <button
                    type="button"
                    draggable={field.id !== table.primary}
                    onDragStart={(event) => {
                      if (field.id === table.primary) return;
                      event.dataTransfer.setData("text/plain", field.id);
                      event.dataTransfer.effectAllowed = "move";
                      setColumnDrag({ id: field.id });
                    }}
                    onDragEnd={() => setColumnDrag(undefined)}
                    className="flex h-full w-full items-center gap-1.5 px-2 text-left hover:bg-hover"
                    aria-label={`${field.name} · ${wt("FieldSettings")}`}
                    aria-haspopup="menu"
                    aria-expanded={tools.panel?.id === field.id && !!tools.panel.anchor}
                    disabled={tools.busy}
                    onClick={(event) => {
                      if (!columnDrag) {
                        if (onColumnHeaderClick) onColumnHeaderClick(field, event.currentTarget);
                        else tools.open("Field", field.id, event.currentTarget);
                      }
                    }}
                    onContextMenu={(event) => {
                      event.preventDefault();
                      tools.open("Field", field.id, event.currentTarget);
                    }}
                    onKeyDown={(event) => {
                      if (event.key === "F10" && event.shiftKey) {
                        event.preventDefault();
                        tools.open("Field", field.id, event.currentTarget);
                      }
                    }}
                  >
                    <FieldIcon kind={field.kind} primary={field.id === titleID} className="size-3.5 shrink-0 text-faint" />
                    <span className="truncate">{field.name}</span>
                    {sortIndex >= 0 &&
                      (view.view.sort[sortIndex].desc ? (
                        <ArrowDown aria-hidden="true" className="size-3.5 shrink-0 text-primary" />
                      ) : (
                        <ArrowUp aria-hidden="true" className="size-3.5 shrink-0 text-primary" />
                      ))}
                  </button>
                )}
                {!preview && (
                  <span
                    role="separator"
                    aria-label={wt("ResizeColumn")}
                    className={`absolute right-0 top-0 z-10 h-full w-1.5 cursor-col-resize ${
                      resizingFieldID === field.id ? "bg-primary" : "hover:bg-primary"
                    }`}
                    onPointerDown={(event) => resizeColumn(field, event)}
                    onDoubleClick={() => fitColumn(field)}
                  />
                )}
              </th>
            );
          })}
          {!preview && (
            <th scope="col" className="content-center whitespace-nowrap border-b border-grid-line px-1 text-left">
              {addPropertyControl}
            </th>
          )}
        </tr>
      </thead>
      <tbody
        className="block"
        style={{
          paddingTop: rows.length && renderedItems.length ? renderedItems[0].start : 0,
          paddingBottom:
            rows.length && renderedItems.length
              ? Math.max(0, Math.max(totalHeight, rowHeight) - (renderedItems.at(-1)!.start + rowHeight))
              : Math.max(totalHeight, 0),
        }}
      >
        {rows.length === 0 && !skeletonPending && (
          <tr className="sr-only">
            <td role="presentation" aria-hidden="true" />
            {fields.map((field) => (
              <td
                key={field.id}
                role="gridcell"
                aria-label={field.name}
                tabIndex={field.id === titleID ? 0 : undefined}
              />
            ))}
          </tr>
        )}
        {renderedItems.map((item) => {
          const row = rows[item.index];
          if (!row) {
            return (
              <tr key={String(item.key)} style={{ ...columnsStyle, height: rowHeight }} className="grid">
                <td className="col-start-2 content-center border-b border-[color:var(--grid-line,var(--border))] px-2">
                  <span className="block h-3 w-2/3 animate-pulse rounded bg-muted" />
                </td>
              </tr>
            );
          }
          const values = hydrated.get(row.rowID);
          const visible = values ?? row;
          const isRowSelected =
            fullRowSelection &&
            !!bounds &&
            item.index >= bounds.top &&
            item.index <= bounds.bottom;
          return (
            <tr
              key={row.rowID}
              aria-rowindex={item.index + 2}
              data-row-id={row.rowID}
              style={{ ...columnsStyle, height: rowHeight }}
              className="group/row relative grid"
            >
              <td
                role="presentation"
                data-row-gutter=""
                data-row-index={item.index}
                data-row-selected={isRowSelected ? "true" : "false"}
                style={{ width: gutterWidth }}
                onPointerDown={event => onGutterPointerDown?.(item.index, event)}
                className={`sticky left-0 z-[2] flex cursor-pointer select-none justify-center border-r border-b ${
                  rowHeight > 34 ? "items-start pt-[8px]" : "items-center"
                } ${
                  canvasBacked
                    ? "border-transparent bg-transparent"
                    : isRowSelected
                      ? "border-grid-line bg-primary/10"
                      : "border-grid-line bg-background"
                }`}
              >
                {!canvasBacked && (
                  <span
                    data-row-number={item.index + 1}
                    aria-hidden="true"
                    className={`pointer-events-none absolute inset-x-0 flex justify-center select-none font-mono text-[11.5px] tabular-nums ${
                      rowHeight > 34 ? "top-[9px]" : "inset-y-0 items-center"
                    } ${values ? "group-hover/row:pr-4" : ""} ${
                      isRowSelected ? "font-medium text-primary" : "text-muted-foreground/60"
                    }`}
                  >
                    {item.index + 1}
                  </span>
                )}
                {values && (
                  <div
                    className={`absolute right-0.5 z-[1] flex items-center justify-center text-faint group-hover/row:opacity-100 focus-within:opacity-100 [@media(hover:hover)]:opacity-0 ${
                      rowHeight > 34 ? "top-[8px]" : "inset-y-0"
                    }`}
                  >
                    <button
                      type="button"
                      data-row-menu-trigger=""
                      aria-label={`${wt("RowMenu")} ${row.rowID}`}
                      aria-haspopup="menu"
                      disabled={!!state.editing}
                      onPointerDown={event => event.stopPropagation()}
                      onClick={(event) => openRowMenu(row.rowID, event)}
                      className="inline-flex size-4 items-center justify-center rounded-control hover:bg-hover"
                    >
                      <MoreVertical aria-hidden className="size-3.5 stroke-2" strokeWidth={2} />
                    </button>
                  </div>
                )}
              </td>
              {fields.map((field, column) => {
                if (visibleColSet && !visibleColSet.has(column)) {
                  return <td key={field.id} role="presentation" aria-hidden="true" style={{ gridColumn: column + 2 }} />;
                }
                const selected = visibleCell?.rowID === row.rowID && visibleCell.fieldID === field.id;
                const inRange =
                  !failureCell &&
                  !!state.anchor &&
                  !!bounds &&
                  item.index >= bounds.top &&
                  item.index <= bounds.bottom &&
                  column >= bounds.left &&
                  column <= bounds.right;
                const outlined = inRange
                  ? state.anchor?.rowID === row.rowID && state.anchor.fieldID === field.id
                  : selected;
                const pending = cellStatus(row.rowID, field.id);
                const value = displayedValue(field, visible.values[field.id], pending);
                const editing = selected && !activePeekID ? state.editing : undefined;
                const hasActiveControls = !!(
                  editing ||
                  (writeFocus?.rowID === row.rowID && writeFocus.fieldID === field.id)
                );
                const isFrozen = column < frozenCount;
                const isLastFrozen = isFrozen && column === frozenCount - 1;
                const frozenLeft = isFrozen ? coordManager.getColStickyLeft(column) : undefined;
                const cellCoordKey = `${item.index}:${column}`;
                const searchMatch =
                  activeSearchMatchKey === cellCoordKey
                    ? "active"
                    : searchMatchKeys?.has(cellCoordKey)
                      ? "match"
                      : undefined;
                return (
                  <GridCell
                    key={field.id}
                    rowID={row.rowID}
                    row={hasActiveControls ? visible : undefined}
                    field={field}
                    title={field.id === titleID}
                    untitled={field.id === titleID && table.primary == null && !value}
                    selected={selected}
                    outlined={outlined}
                    inRange={inRange}
                    searchMatch={searchMatch}
                    pending={pending}
                    value={value}
                    refs={refs}
                    duplicates={relationDuplicates.get(field.config.table ?? "")}
                    hydrated={!!values}
                    editing={editing}
                    surface={hasActiveControls ? cellSurface : undefined}
                    locale={locale}
                    frozen={isFrozen}
                    frozenLeft={frozenLeft}
                    frozenShadow={isLastFrozen && hasFrozenShadow}
                    canvasBacked={canvasBacked}
                    rowHeight={rowHeight}
                    cellWidth={widths[column] ?? 160}
                  />
                );
              })}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
});
