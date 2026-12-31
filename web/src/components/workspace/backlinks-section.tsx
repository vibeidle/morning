import { QueryClientContext, useInfiniteQuery } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { ChevronDown, ChevronRight, FileText, LayoutDashboard, Link2, Paperclip, Table2 } from "lucide-react";
import { useContext, useState } from "react";
import { Button } from "@/components/ui/button";
import { Timestamp } from "@/components/ui/display";
import { cn } from "@/lib/utils";
import {
  readWorkspaceBacklinks,
  workspaceKeys,
  type WorkspaceBacklinkItem,
  type WorkspaceBacklinksPage,
} from "@/lib/workspace-listing";
import { shellText as t } from "@/locales/workspace";

export type BacklinksSectionProps = {
  targetKind: "node" | "row" | "file";
  targetID?: string;
  targetRowID?: string;
  compact?: boolean;
  recordBacklinksAttr?: boolean;
  onNavigate?: (href: string) => void;
  onSelectItem?: (item: WorkspaceBacklinkItem, href: string) => void;
  className?: string;
};

/** buildBacklinkHref resolves the in-app Library route for a backlink source document, table, or table row. */
export function buildBacklinkHref(item: Pick<WorkspaceBacklinkItem, "sourceKind" | "sourceNodeID" | "sourceRowID">): string {
  const query = new URLSearchParams({ nodeID: item.sourceNodeID });
  if (item.sourceKind === "row" && item.sourceRowID) {
    query.set("row", item.sourceRowID);
  }
  return `/workspace?${query.toString()}`;
}

function referenceKindLabel(kind: WorkspaceBacklinkItem["referenceKind"]): string {
  if (kind === "relation") return t("BacklinksRefRelation");
  if (kind === "attachment") return t("BacklinksRefAttachment");
  return t("BacklinksRefLink");
}

function BacklinkSourceIcon({ kind, className }: { kind: string; className?: string }) {
  const cls = cn("size-3.5 shrink-0 text-muted-foreground", className);
  if (kind === "row" || kind === "table") return <Table2 className={cls} aria-hidden />;
  if (kind === "dashboard") return <LayoutDashboard className={cls} aria-hidden />;
  return <FileText className={cls} aria-hidden />;
}

function BacklinkRefBadge({ item }: { item: WorkspaceBacklinkItem }) {
  const label = item.sourceFieldName
    ? `${referenceKindLabel(item.referenceKind)} · ${item.sourceFieldName}`
    : referenceKindLabel(item.referenceKind);
  return (
    <span className="inline-flex max-w-[160px] items-center gap-1 rounded-pill bg-muted px-1.5 py-0.5 text-[10.5px] leading-3.5 font-medium text-muted-foreground">
      {item.referenceKind === "attachment" && <Paperclip className="size-2.5 shrink-0" aria-hidden />}
      <span className="truncate">{label}</span>
    </span>
  );
}

function BacklinksQueryContent({
  targetKind,
  targetID,
  targetRowID,
  compact = false,
  recordBacklinksAttr = false,
  onNavigate,
  onSelectItem,
  className,
}: Required<Pick<BacklinksSectionProps, "targetKind" | "targetID">> &
  Omit<BacklinksSectionProps, "targetKind" | "targetID">) {
  const router = useRouter({ warn: false });
  const [expanded, setExpanded] = useState(true);
  const enabled = Boolean(targetID && (targetKind !== "row" || targetRowID));

  const query = useInfiniteQuery<WorkspaceBacklinksPage>({
    queryKey: workspaceKeys.backlinks(targetKind, targetID, targetRowID),
    queryFn: ({ pageParam, signal }) =>
      readWorkspaceBacklinks(
        {
          targetKind,
          targetID,
          targetRowID,
          limit: compact ? 20 : 50,
          after: typeof pageParam === "string" ? pageParam : undefined,
        },
        signal,
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (lastPage) => (lastPage.hasMore && lastPage.nextAfter ? lastPage.nextAfter : undefined),
    enabled,
    staleTime: 10_000,
    retry: false,
  });

  const items = query.data?.pages.flatMap((page) => (Array.isArray(page?.items) ? page.items : [])) ?? [];
  const total = query.data?.pages[0]?.total ?? items.length;

  const openBacklink = (item: WorkspaceBacklinkItem) => {
    const href = buildBacklinkHref(item);
    if (onSelectItem) {
      onSelectItem(item, href);
      return;
    }
    if (onNavigate) {
      onNavigate(href);
      return;
    }
    if (router) {
      void router.navigate({ href });
      return;
    }
    window.location.assign(href);
  };

  return (
    <section
      data-backlinks-section=""
      data-record-backlinks={recordBacklinksAttr ? "true" : undefined}
      aria-label={t("Backlinks")}
      className={cn(
        "border-t border-border-subtle",
        compact ? "pt-3" : "mt-8 pt-4",
        className,
      )}
    >
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
        className="flex w-full items-center gap-1.5 rounded-control px-1.5 py-1 text-left text-xs font-medium text-muted-foreground transition-colors hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
      >
        {expanded ? <ChevronDown className="size-3.5 shrink-0" aria-hidden /> : <ChevronRight className="size-3.5 shrink-0" aria-hidden />}
        <Link2 className="size-3.5 shrink-0" aria-hidden />
        <span>{t("Backlinks")}</span>
        <span className="font-mono text-[11px] tabular text-faint">· {total}</span>
      </button>

      {expanded && (
        <div className={cn("mt-2", compact ? "space-y-1.5" : "space-y-2")}>
          {query.isPending ? (
            <p className="px-1.5 text-xs text-muted-foreground">
              {t("Loading")}
            </p>
          ) : query.isError ? (
            <div data-backlinks-error="true" className="flex items-center justify-between gap-2 rounded-control border border-border-subtle bg-sidebar/40 px-2.5 py-2 text-xs text-muted-foreground">
              <span>{t("BacklinksLoadError")}</span>
              <Button size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={() => void query.refetch()}>
                {t("Retry")}
              </Button>
            </div>
          ) : items.length === 0 ? (
            <p className="px-1.5 text-xs text-faint">{t("NoBacklinks")}</p>
          ) : (
            <>
              <ul className={cn("grid", compact ? "gap-1.5" : "gap-2")}>
                {items.map((item) => {
                  const itemKey = `${item.sourceKind}:${item.sourceNodeID}:${item.sourceRowID ?? ""}`;
                  const heading =
                    item.sourceKind === "row"
                      ? `${item.sourceRowTitle || item.sourceRowID} · ${item.sourceTitle}`
                      : item.sourceTitle;
                  return (
                    <li key={itemKey}>
                      <button
                        type="button"
                        data-backlink-item={itemKey}
                        onClick={() => openBacklink(item)}
                        className={cn(
                          "group flex w-full flex-col gap-1 rounded-card border border-border-subtle/80 bg-card/60 text-left transition-colors hover:border-border hover:bg-hover/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                          compact ? "px-2.5 py-2" : "px-3 py-2.5",
                        )}
                      >
                        <div className="flex min-w-0 items-center justify-between gap-2">
                          <span className="flex min-w-0 items-center gap-1.5">
                            <BacklinkSourceIcon kind={item.sourceKind} />
                            <span className="truncate text-xs font-medium text-foreground group-hover:underline" title={heading}>
                              {heading}
                            </span>
                          </span>
                          <span className="flex shrink-0 items-center gap-1.5">
                            <BacklinkRefBadge item={item} />
                            {item.updatedAt && (
                              <span className="text-[11px] whitespace-nowrap text-faint tabular">
                                <Timestamp value={item.updatedAt} />
                              </span>
                            )}
                          </span>
                        </div>
                        {item.excerpt && (
                          <p className="line-clamp-2 text-xs leading-[1.45] text-muted-foreground break-words">
                            {item.excerpt}
                          </p>
                        )}
                      </button>
                    </li>
                  );
                })}
              </ul>
              {query.hasNextPage && (
                <div className="pt-1">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="h-7 px-2.5 text-xs"
                    disabled={query.isFetchingNextPage}
                    onClick={() => void query.fetchNextPage()}
                  >
                    {t("More")}
                  </Button>
                </div>
              )}
            </>
          )}
        </div>
      )}
    </section>
  );
}

/** BacklinksSection displays Library-internal incoming references for a document, table, row, or managed file. */
export function BacklinksSection(props: BacklinksSectionProps) {
  const queryClient = useContext(QueryClientContext);
  if (!props.targetID || (props.targetKind === "row" && !props.targetRowID)) {
    return null;
  }
  if (!queryClient) {
    return (
      <section
        data-backlinks-section=""
        data-record-backlinks={props.recordBacklinksAttr ? "true" : undefined}
        aria-label={t("Backlinks")}
        className={cn(
          "border-t border-border-subtle",
          props.compact ? "pt-3" : "mt-8 pt-4",
          props.className,
        )}
      >
        <div className="flex items-center gap-1.5 px-1.5 text-xs font-medium text-muted-foreground">
          <Link2 className="size-3.5 shrink-0" aria-hidden />
          <span>{t("Backlinks")}</span>
        </div>
        <p className="mt-1 px-1.5 text-xs text-faint">{t("NoBacklinks")}</p>
      </section>
    );
  }
  return <BacklinksQueryContent {...props} targetID={props.targetID} />;
}
