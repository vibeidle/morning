import { ExternalLink, X } from "lucide-react";
import { useEffect, useRef } from "react";
import { TableCoreGrid } from "@/components/table/grid";
import { Button } from "@/components/ui/button";
import { LoadError } from "@/components/ui/display";
import { cn } from "@/lib/utils";
import { libraryName } from "@/lib/workspace";
import { useWorkspaceNode } from "@/lib/workspace-listing";
import { useLocale } from "@/locales/runtime";
import { shellText, wt } from "@/locales/workspace";

export default function TableBeside({
  id,
  split = false,
  open,
  close,
  pending,
  onPendingChange,
}: {
  id: string;
  split?: boolean;
  open: () => void;
  close: () => void;
  pending: boolean;
  onPendingChange: (unresolved: number, active: number) => void;
}) {
  useLocale();
  const node = useWorkspaceNode({ nodeID: id });
  const panel = useRef<HTMLElement>(null);

  useEffect(() => {
    panel.current?.focus({ preventScroll: true });
  }, [id]);

  const table = node.data?.kind === "table" ? node.data : undefined;

  return (
    <aside
      ref={panel}
      aria-label={shellText("QuickOpenBeside")}
      data-table-beside=""
      tabIndex={-1}
      className={cn(
        "flex flex-col border-l bg-background outline-none",
        table ? "overflow-hidden" : "overflow-auto",
        split
          ? "absolute inset-y-0 right-0 z-30 w-full max-w-(--peek-width) shadow-peek wide:static wide:z-auto wide:w-[min(560px,46%)] wide:shrink-0 wide:shadow-none"
          : "absolute inset-y-0 right-0 z-30 w-full max-w-(--peek-width) shadow-peek",
      )}
      onKeyDown={event => {
        if (!event.defaultPrevented && event.key === "Escape" && !pending) {
          event.stopPropagation();
          close();
        }
      }}
    >
      <header className="titlebar-inset-right flex h-titlebar shrink-0 items-center gap-2 border-b pl-3 [--titlebar-right-pad:0.75rem]">
        <h2 className="min-w-0 flex-1 truncate text-lg font-semibold">
          {table ? libraryName(table) : shellText("Table")}
        </h2>
        <Button variant="ghost" size="sm" disabled={pending || !table} onClick={open}>
          <ExternalLink />
          {wt("FullPage")}
        </Button>
        <Button variant="ghost" size="icon-sm" aria-label={shellText("Close")} disabled={pending} onClick={close}>
          <X />
        </Button>
      </header>

      {node.isPending ? (
        <p role="status" className="p-4">{wt("Loading")}</p>
      ) : node.error ? (
        <LoadError resource="directory" error={node.error} onRetry={() => node.refetch()} />
      ) : table ? (
        <TableCoreGrid
          key={id}
          node={table}
          fullHeight
          pageSize={100}
          onPendingChange={onPendingChange}
        />
      ) : (
        <p role="alert" className="p-4">{shellText("ThisPageDeleted")}</p>
      )}
    </aside>
  );
}
