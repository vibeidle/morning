import { useEffect, useMemo } from "react";
import { Calendar, Clock } from "lucide-react";
import { Button } from "@/components/ui/button";
import { errorMessage, type Schemas } from "@/lib/api";
import { formatDateTime } from "@/lib/utils";
import { afterCursor, useWorkspacePages } from "@/lib/workspace-listing";
import { mergeWorkspaceRefs, type WorkspaceRefs } from "@/lib/workspace-refs";
import { face, readRows, rowSummary, rowTitle, type FieldInfo, type Row, type Table, type View } from "@/lib/workspace-rows";
import { tableText as wt } from "@/locales/workspace";
import { OptionChip } from "./editor-ui";
import { resolveTimelineBodyField } from "./record-page";
import { referenceCaptions, ReferenceChips, referenceIDs } from "./references";
import { tableKeys, useSyncTableOptionsRev } from "./window";

type TableFilter = Schemas["http.TableFilterInput"];

function resolveTimelineDateField(table: Table, view: View): FieldInfo | undefined {
  if (view.view.dateFieldID) {
    const explicit = table.fields.find(
      field => field.id === view.view.dateFieldID && ["date", "createdAt", "updatedAt"].includes(field.kind),
    );
    if (explicit) return explicit;
  }
  return (
    table.fields.find(field => field.kind === "updatedAt")
    ?? table.fields.find(field => field.kind === "createdAt")
    ?? table.fields.find(field => field.kind === "date")
  );
}

function rowTimestampLabel(row: Row, dateField: FieldInfo | undefined, refs: WorkspaceRefs): string {
  if (dateField) {
    const value = row.values[dateField.id];
    if (value != null && value !== "") {
      if (typeof value === "string") {
        return dateField.kind === "date" && !dateField.config.withTime ? value : formatDateTime(value) || value;
      }
      return face(dateField, value, refs);
    }
  }
  if (row.meta?.updatedAt) return formatDateTime(row.meta.updatedAt) || row.meta.updatedAt;
  if (row.meta?.createdAt) return formatDateTime(row.meta.createdAt) || row.meta.createdAt;
  return wt("NotSet");
}

/**
 * TimelineView renders a reverse-chronological stream sorted by the view's dateFieldID
 * (or updatedAt fallback), showing timestamp header, title, summary text, identity chips,
 * and clickable message evidence chips opening EvidencePeek.
 */
export function TimelineView({
  table,
  view,
  filter,
  onOpenRow,
  onTotalCountChange,
  onRowIDsChange,
}: {
  table: Table;
  view: View;
  filter?: TableFilter;
  onOpenRow: (rowID: string) => void;
  onTotalCountChange?: (count: number | undefined) => void;
  onRowIDsChange?: (rowIDs: string[]) => void;
}) {
  const dateField = useMemo(() => resolveTimelineDateField(table, view), [table, view]);

  const visible = useMemo(() => {
    const hidden = new Set(view.view.hidden);
    return view.view.fieldOrder
      .filter(id => !hidden.has(id))
      .map(id => table.fields.find(field => field.id === id))
      .filter((field): field is FieldInfo => Boolean(field));
  }, [table.fields, view.view.fieldOrder, view.view.hidden]);

  const summaryField = useMemo(
    () => resolveTimelineBodyField(table, visible),
    [table, visible],
  );
  const identityFields = useMemo(
    () => visible.filter(field => field.kind === "identity"),
    [visible],
  );
  const messageFields = useMemo(
    () => table.fields.filter(field => field.kind === "message"),
    [table.fields],
  );
  const selectFields = useMemo(
    () => visible.filter(field => field.kind === "select" || field.kind === "multiSelect"),
    [visible],
  );

  const queryFieldIDs = useMemo(() => {
    const ids = new Set<string>();
    if (table.primary) ids.add(table.primary);
    if (dateField) ids.add(dateField.id);
    if (summaryField) ids.add(summaryField.id);
    for (const field of identityFields) ids.add(field.id);
    for (const field of messageFields) ids.add(field.id);
    for (const field of selectFields) ids.add(field.id);
    return [...ids];
  }, [table.primary, dateField, summaryField, identityFields, messageFields, selectFields]);

  const sort = useMemo(() => {
    if (dateField?.sortable) return [{ field: dateField.id, desc: true }];
    return view.view.sort.length ? view.view.sort : undefined;
  }, [dateField, view.view.sort]);

  const query = useWorkspacePages(
    tableKeys.timeline(
      table.id,
      view.queryRev,
      dateField?.id ?? "__updatedAt__",
      JSON.stringify(filter ?? null),
      JSON.stringify(sort ?? null),
      table.definitionETag,
    ),
    (after, signal) =>
      readRows(
        table,
        undefined,
        {
          ...(filter ? { filter } : {}),
          ...(sort ? { sort } : {}),
          fields: queryFieldIDs,
          includeMeta: true,
          limit: 50,
          after,
        },
        signal,
      ),
    afterCursor,
    { gcTime: undefined, refetchOnWindowFocus: false },
  );
  useSyncTableOptionsRev(table, query.data?.pages);

  const rows = useMemo(() => query.data?.pages.flatMap(page => page.items) ?? [], [query.data]);
  const refs = useMemo(() => mergeWorkspaceRefs(...(query.data?.pages.map(page => page.refs) ?? [])), [query.data]);
  const timelineRowIDs = useMemo(() => rows.map(row => row.rowID), [rows]);
  useEffect(() => {
    onRowIDsChange?.(timelineRowIDs);
  }, [onRowIDsChange, timelineRowIDs]);

  const timelineTotalCount = query.data ? (query.data.pages[0]?.total ?? rows.length) : undefined;
  useEffect(() => {
    onTotalCountChange?.(timelineTotalCount);
  }, [onTotalCountChange, timelineTotalCount]);

  return (
    <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
      <div className="mx-auto max-w-(--doc-width) space-y-3">
        {query.isPending ? (
          <p role="status" className="text-sm text-muted-foreground">{wt("Loading")}</p>
        ) : query.error ? (
          <div role="alert" className="flex items-center gap-2 rounded-card border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive">
            <span className="min-w-0 flex-1">{errorMessage(query.error)}</span>
            <Button type="button" size="sm" variant="outline" onClick={() => void query.refresh()}>{wt("Retry")}</Button>
          </div>
        ) : rows.length === 0 ? (
          <p className="py-8 text-center text-sm text-muted-foreground">
            {filter ? wt("NoRowsMatchFilter") : wt("EmptyTable")}
          </p>
        ) : (
          <ol className="relative space-y-3 border-l border-border pl-5">
            {rows.map(row => {
              const title = rowTitle(table, row, wt("Untitled"), refs);
              const stamp = rowTimestampLabel(row, dateField, refs);
              const summaryRaw = summaryField ? row.values[summaryField.id] : undefined;
              const summary = typeof summaryRaw === "string" && summaryRaw.trim() ? rowSummary(summaryRaw) : undefined;
              return (
                <li key={row.rowID} data-timeline-item={row.rowID} className="relative">
                  <span aria-hidden className="absolute top-3 -left-[25px] size-2.5 rounded-full border-2 border-primary bg-background" />
                  <article className="rounded-card border bg-card p-3 transition-colors hover:border-primary/40">
                    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                      <span className="inline-flex items-center gap-1 tabular">
                        {dateField?.kind === "date" ? <Calendar className="size-3.5" aria-hidden /> : <Clock className="size-3.5" aria-hidden />}
                        <span>{stamp}</span>
                      </span>
                      <div className="flex flex-wrap items-center gap-1">
                        {selectFields.map(field => {
                          const value = row.values[field.id];
                          if (field.kind === "select" && typeof value === "string") {
                            return <OptionChip key={field.id} field={field} id={value} />;
                          }
                          if (field.kind === "multiSelect" && Array.isArray(value)) {
                            return value
                              .filter((id): id is string => typeof id === "string")
                              .slice(0, 3)
                              .map(id => <OptionChip key={`${field.id}-${id}`} field={field} id={id} />);
                          }
                          return null;
                        })}
                      </div>
                    </div>

                    <button
                      type="button"
                      onClick={() => onOpenRow(row.rowID)}
                      className="mt-1.5 block w-full text-left text-base font-medium text-foreground hover:text-primary focus-visible:underline"
                    >
                      {title}
                    </button>

                    {summary && <p className="mt-1 text-sm text-muted-foreground">{summary}</p>}

                    {(identityFields.length > 0 || messageFields.length > 0) && (
                      <div className="mt-2.5 flex flex-wrap items-center gap-2" onClick={event => event.stopPropagation()}>
                        {identityFields.map(field => {
                          const ids = referenceIDs(field, row.values[field.id]);
                          if (!ids.length) return null;
                          const captions = referenceCaptions(field, ids, refs);
                          return <ReferenceChips key={field.id} field={field} captions={captions} refs={refs} follow />;
                        })}
                        {messageFields.map(field => {
                          const ids = referenceIDs(field, row.values[field.id]);
                          if (!ids.length) return null;
                          const captions = referenceCaptions(field, ids, refs);
                          return <ReferenceChips key={field.id} field={field} captions={captions} refs={refs} follow />;
                        })}
                      </div>
                    )}
                  </article>
                </li>
              );
            })}
          </ol>
        )}

        {query.hasNextPage && (
          <div className="flex justify-center pt-1">
            <Button type="button" size="sm" variant="outline" disabled={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
              {wt("LoadMoreCards")}
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
