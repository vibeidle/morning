import { useCallback, useContext, useMemo, useRef, useState, type ComponentProps, type RefObject } from "react";
import { QueryClientContext, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowDownWideNarrow,
  AtSign,
  BookOpen,
  Check,
  ChevronDown,
  CircleAlert,
  Ellipsis,
  FilePlus,
  FileText,
  Folder,
  FolderKanban,
  FolderOpen,
  FolderPlus,
  LayoutDashboard,
  Link as LinkIcon,
  Move,
  Plus,
  SearchX,
  SquarePen,
  Star,
  Table2,
  Tag,
  Trash2,
  Upload,
  X,
} from "lucide-react";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { toast } from "sonner";
import { WorkbenchTableToolbar } from "@/components/automations/workbench-ui";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { DefaultViewBypassBanner, ReplacedPageView } from "@/components/plugins/replaced-page-view";
import { Button } from "@/components/ui/button";
import { Input, Textarea } from "@/components/ui/form";
import { EmptyState, LoadError, Spinner, Timestamp } from "@/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/menu";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
} from "@/components/ui/dialog";
import { ApiError, client, unwrap, errorMessage, type Schemas } from "@/lib/api";
import { useCachedPrincipal, useSession } from "@/lib/auth";
import { copyTextToClipboard } from "@/lib/clipboard";
import { useLeaveGuard } from "@/lib/leave-guard";
import { useChatSession } from "@/lib/chat-session";
import { validTypeID } from "@/lib/file-reference";
import { listReplacementCandidates, resolveReplacement, useServerReplacementOrder } from "@/lib/plugin-replacements";
import { pluginListQuery } from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { cn } from "@/lib/utils";
import {
  basename,
  formatWorkspaceAtReference,
  libraryName,
  moveTarget,
  parentPath,
  object,
  readReceipt,
  workspaceLink,
  type WorkspaceNode,
  type Receipt,
} from "@/lib/workspace";
import {
  afterCursor,
  readAllWorkspaceDirectories,
  updateWorkspaceNodeMeta,
  useDebouncedValue,
  useWorkspaceListing,
  useWorkspaceNodes,
  useWorkspacePages,
  workspaceKeys,
  type WorkspaceNodeMatch,
} from "@/lib/workspace-listing";
import {
  LIBRARY_DRAG_MIME,
  readDraggedLibraryNode,
  setDraggedLibraryNode,
  usePinnedFolders,
} from "@/lib/workspace-pins";
import { shellText, wt } from "@/locales/workspace";
import {
  DocumentEditor,
  type DocumentLeave,
} from "@/components/workspace/document";
import { DashboardPage } from "@/components/dashboard/dashboard-page";
import { LibraryMoveNodeContext, useLibraryLeafMode } from "@/components/workspace/library-shell";
import { CreateLibraryChild, LibraryNewTable, RequestLibraryAction } from "@/components/workspace/library-tree";
import { focusRenameInputAfterMenuClose, useLibraryRename } from "@/components/workspace/library-rename";
import { NodeTagPill, NodeTagPopover } from "@/components/workspace/node-tag-popover";
import { useRememberLibraryNode } from "@/components/workspace/quick-open";
import { TableCoreGrid } from "@/components/table/grid";
import {
  ReceiptView,
  WorkspacePending,
  useWorkspacePending,
  WriteView,
} from "@/components/workspace/write";

type LibraryListView = "all" | "recent" | "document" | "table";
type LibrarySort = "updated_desc" | "name_asc";

type LibraryRowItem = {
  id: string;
  path: string;
  kind: "directory" | "document" | "table" | "dashboard";
  name: string;
  etag?: string;
  updatedAt?: string;
  sizeBytes?: number;
  itemCount?: number;
  description?: string;
  tags?: string[];
};

function toLibraryRowFromNode(entry: WorkspaceNode): LibraryRowItem {
  return {
    id: entry.id ?? entry.path ?? "",
    path: entry.path ?? "/",
    kind: (entry.kind as LibraryRowItem["kind"]) ?? "document",
    name: libraryName(entry),
    etag: entry.etag,
    updatedAt: entry.updatedAt,
    sizeBytes: entry.sizeBytes,
    itemCount: entry.itemCount,
    description: entry.description,
    tags: entry.tags,
  };
}

function toLibraryRowFromMatch(match: WorkspaceNodeMatch): LibraryRowItem {
  return {
    id: match.nodeID,
    path: match.path,
    kind: (match.kind as LibraryRowItem["kind"]) ?? "document",
    name: match.name,
    updatedAt: match.updatedAt,
    sizeBytes: match.sizeBytes,
    itemCount: match.itemCount,
    description: match.description,
    tags: match.tags,
  };
}

function displayParentPath(fullPath: string): string {
  const parent = parentPath(fullPath);
  if (parent === "/") return "";
  return parent.slice(1).split("/").join(" / ");
}

function useWorkspaceTitle(node?: WorkspaceNode) {
  const name = node?.path ? basename(node.path) : "";
  const sessionID = node?.kind === "directory" && node.path === `/Chat/${name}` && validTypeID(name, "session") ? name : undefined;
  const { data: session } = useChatSession(sessionID);
  if (sessionID) return session?.name?.trim() && session.name !== sessionID ? session.name : wt("AssistantSessionDirectory");
  return node?.definition?.name || (node && libraryName(node)) || shellText("ShellLibrary");
}

const SEARCH_KIND_OPTIONS = [
  { id: "all", labelKey: "LibrarySearchKindAll" },
  { id: "document", labelKey: "Document" },
  { id: "table", labelKey: "LibraryTableSingular" },
  { id: "row", labelKey: "LibrarySearchKindRow" },
  { id: "plugin", labelKey: "Plugins" },
] as const;

type SearchKindFilter = (typeof SEARCH_KIND_OPTIONS)[number]["id"];

export function WorkspaceSearch({
  navigate,
  initialQuery = "",
}: {
  navigate: (path: string) => void;
  initialQuery?: string;
}) {
  useLocale();
  const queryClient = useContext(QueryClientContext);
  const principal = queryClient?.getQueryData<{ admin?: boolean } | null>(["me"]);
  const readOnlySession = principal?.admin === false;
  const visibleKindOptions = readOnlySession
    ? SEARCH_KIND_OPTIONS.filter((option) => option.id !== "plugin")
    : SEARCH_KIND_OPTIONS;
  const [text, setText] = useState(initialQuery);
  const [path, setPath] = useState("");
  const [kindFilter, setKindFilter] = useState<SearchKindFilter>("all");
  const [submitted, setSubmitted] = useState(!!initialQuery);
  const effectiveKindFilter = readOnlySession && kindFilter === "plugin" ? "all" : kindFilter;
  const kinds = effectiveKindFilter === "all" ? undefined : [effectiveKindFilter];
  const search = useWorkspacePages(
    ["workspace-search", text, path, effectiveKindFilter],
    (after, signal) =>
      unwrap<Schemas["http.WorkspaceSearchResp"]>(
        client.POST("/api/v1/workspace/search", {
          body: { query: text, path: path || undefined, kinds, after, limit: 100 },
          signal,
        }),
      ),
    afterCursor,
    { enabled: submitted, initialData: { pages: [], pageParams: [] } },
  );
  const pages = submitted ? search.data?.pages : undefined;
  const items = pages?.length ? pages.flatMap((page) => page.items) : undefined;
  const loading = submitted && search.isFetching;
  return (
    <section className="space-y-4">
      <p className="text-sm text-muted-foreground">{wt("SearchHint")}</p>
      <form
        className="flex flex-wrap gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          if (submitted) void search.refresh();
          else setSubmitted(true);
        }}
      >
        <Input
          className="min-w-40 flex-1"
          aria-label={wt("SearchText")}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            setSubmitted(false);
          }}
        />
        <Input
          className="min-w-40 flex-1"
          aria-label={wt("SearchPath")}
          placeholder={wt("SearchPath")}
          value={path}
          onChange={(e) => {
            setPath(e.target.value);
            setSubmitted(false);
          }}
        />
        <Button type="submit" disabled={!text || loading}>
          {wt("Search")}
        </Button>
      </form>
      <div role="group" aria-label={wt("Type")} className="flex flex-wrap items-center gap-1.5">
        {visibleKindOptions.map((option) => {
          const active = effectiveKindFilter === option.id;
          return (
            <button
              key={option.id}
              type="button"
              aria-pressed={active}
              onClick={() => setKindFilter(option.id)}
              className={cn(
                "inline-flex h-7 items-center rounded-control px-2.5 text-xs font-medium transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                active
                  ? "bg-primary text-primary-foreground"
                  : "bg-muted text-muted-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              {shellText(option.labelKey)}
            </button>
          );
        })}
      </div>
      {submitted && search.error && (
        <LoadError resource="search" error={search.error} disabled={loading} onRetry={() => search.isFetchNextPageError ? search.fetchNextPage() : search.refresh()} />
      )}
      {items && items.length > 0 && (
        <div className="divide-y divide-border-subtle rounded-card border border-border-subtle bg-card">
          {items.map((item) => {
            const displayPath = item.path?.replace(/\.(data|md)$/, "");
            const kindLabel = item.kind === "document" ? wt("Document") : item.kind === "table" ? shellText("LibraryTableSingular") : item.kind === "dashboard" ? wt("Dashboard") : item.kind === "row" ? wt("Row") : item.kind === "plugin" ? wt("Plugins") : item.kind;
            const Icon = item.kind === "table" || item.kind === "row" ? Table2 : item.kind === "dashboard" ? LayoutDashboard : FileText;
            return (
              <article key={item.reference} className="space-y-2 px-4 py-3 transition-colors hover:bg-hover/65">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="inline-flex size-6 shrink-0 items-center justify-center rounded-control bg-muted text-sidebar-foreground">
                    <Icon aria-hidden className="size-3.5" />
                  </span>
                  <strong className="text-[13px] font-medium text-foreground">{item.title}</strong>
                  <span className="rounded-chip bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">{kindLabel}</span>
                  {displayPath && <span className="break-all text-xs text-muted-foreground">{displayPath}</span>}
                </div>
                {item.hits.map((hit, i) => (
                  <div key={i} className="flex flex-wrap items-start justify-between gap-2 pl-8 text-sm">
                    <div className="min-w-0 flex-1 space-y-0.5">
                      {hit.field && <span className="text-xs font-medium text-muted-foreground">{hit.field}</span>}
                      <p className="text-[13px] text-foreground">{hit.snippet}</p>
                    </div>
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={!workspaceLink(item.reference)}
                      onClick={() => {
                        const href = workspaceLink(item.reference);
                        const field = hit.fieldID ?? (item.kind === "table" && hit.field === "name" ? "name" : undefined);
                        if (href) navigate(field ? href + "&" + new URLSearchParams({ field }) : href);
                      }}
                    >
                      {wt("Locate")}
                    </Button>
                  </div>
                ))}
              </article>
            );
          })}
        </div>
      )}
      {loading && <p role="status">{wt("Loading")}</p>}
      {items?.length === 0 && !search.error && !loading && (
        <EmptyState title={wt("NoMatches")} />
      )}
      {submitted && search.hasNextPage && (
        <Button disabled={loading} onClick={() => void search.fetchNextPage()}>
          {wt("More")}
        </Button>
      )}
    </section>
  );
}

function WorkspaceIndexView({
  draft,
  tablePendingCount,
  tableActiveCount,
  tablePendingChange,
  defaultViewBypassed,
  searchStr,
}: {
  draft: RefObject<DocumentLeave | undefined>;
  tablePendingCount: number;
  tableActiveCount: number;
  tablePendingChange: (unresolved: number, active: number) => void;
  defaultViewBypassed: boolean;
  searchStr: string;
}) {
  const locale = useLocale();
  const { isAdmin } = useSession();
  const navigate = useNavigate();
  const pluginCatalog = useQuery({ ...pluginListQuery(true), enabled: isAdmin });
  const hasWorkspaceReplacer = useMemo(
    () => Boolean(isAdmin && listReplacementCandidates(pluginCatalog.data, "workspace", locale, isAdmin).length > 0),
    [isAdmin, pluginCatalog.data, locale],
  );
  const { orderMap: replacementOrder, isReady: replacementReady } = useServerReplacementOrder(hasWorkspaceReplacer);
  const workspaceCandidates = isAdmin
    ? listReplacementCandidates(pluginCatalog.data, "workspace", locale, isAdmin, replacementOrder)
    : [];
  const workspaceReplacement = isAdmin
    ? resolveReplacement(pluginCatalog.data, "workspace", locale, isAdmin, replacementOrder)
    : null;

  if (workspaceCandidates.length > 0 && !replacementReady && !defaultViewBypassed) {
    return (
      <div className="flex h-full min-h-60 items-center justify-center text-muted-foreground">
        <Spinner />
      </div>
    );
  }

  if (workspaceReplacement && !defaultViewBypassed) {
    return (
      <ReplacedPageView
        candidate={workspaceReplacement}
        fallbackTitle={shellText("ShellLibrary")}
        routeHost={{ kind: "workspace" }}
        onSwitchToDefaultView={() => {
          const next = new URLSearchParams(searchStr);
          next.set("defaultView", "1");
          void navigate({ href: `/workspace?${next.toString()}` });
        }}
        onReloadCatalog={() => {
          void pluginCatalog.refetch();
        }}
      />
    );
  }

  return (
    <>
      {workspaceReplacement && defaultViewBypassed && (
        <DefaultViewBypassBanner
          pluginName={workspaceReplacement.pluginName}
          onSwitchBack={() => {
            const next = new URLSearchParams(searchStr);
            next.delete("defaultView");
            const qs = next.toString();
            void navigate({ href: qs ? `/workspace?${qs}` : "/workspace" });
          }}
        />
      )}
      <WorkspaceContent
        draft={draft}
        tablePendingCount={tablePendingCount}
        tableActiveCount={tableActiveCount}
        tablePendingChange={tablePendingChange}
      />
    </>
  );
}

export default function WorkspacePage() {
  const location = useLocation();
  const navigate = useNavigate();
  const search = new URLSearchParams(location.searchStr);
  const query = search.get("search");
  const viewParam = search.get("view");
  const isIndexRoute = !search.has("receipt") && query === null && !search.has("nodeID") && !search.has("path") && !viewParam;
  const defaultViewBypassed = search.get("defaultView") === "1";
  const pending = useWorkspacePending();
  const [tablePendingCount, setTablePendingCount] = useState(0);
  const [tableActiveCount, setTableActiveCount] = useState(0);
  const tablePendingChange = useCallback((unresolved: number, active: number) => { setTablePendingCount(unresolved); setTableActiveCount(active); }, []);
  const draft = useRef<DocumentLeave | undefined>(undefined);
  const [leave, setLeave] = useState<(block: boolean) => void>();
  const pendingLeave = useRef<((block: boolean) => void) | undefined>(
    undefined,
  );
  const finishLeave = (block: boolean) => {
    const resolve = pendingLeave.current;
    pendingLeave.current = undefined;
    resolve?.(block);
    setLeave(undefined);
  };
  const shouldBlockLeave = (action?: string) => {
    const current = draft.current;
    const ask = (resolve: (block: boolean) => void) => {
      pendingLeave.current?.(true);
      pendingLeave.current = resolve;
      setLeave(() => resolve);
    };
    if (current?.dirty && current.automatic && action !== "BACK" && action !== "RELOAD") return new Promise<boolean>(resolve => current.save(ok => { if (ok) resolve(false); else ask(resolve); }));
    if (pending.blocked() && !(current?.canDiscard && pending.count <= 1)) return true;
    if (!current?.dirty) return false;
    return new Promise<boolean>(ask);
  };
  useLeaveGuard({
    shouldBlockFn: ({ current, next, action }) => {
      if (next.pathname === current.pathname && current.pathname === "/workspace") {
        const { row: beforeRow, ...before } = object(current.search);
        const { row: afterRow, ...after } = object(next.search);
        if (beforeRow !== afterRow && Object.keys(before).length === Object.keys(after).length && Object.entries(before).every(([key, value]) => value === after[key])) return false;
      }
      return shouldBlockLeave(action);
    },
    shouldBlockReload: () => shouldBlockLeave("RELOAD"),
    enableBeforeUnload: () =>
      pending.blocked() || !!draft.current?.dirty,
  });
  return (
    <WorkspacePending.Provider value={pending}>
      {isIndexRoute ? (
        <WorkspaceIndexView
          draft={draft}
          tablePendingCount={tablePendingCount}
          tableActiveCount={tableActiveCount}
          tablePendingChange={tablePendingChange}
          defaultViewBypassed={defaultViewBypassed}
          searchStr={location.searchStr}
        />
      ) : search.has("receipt") ? (
        <WorkspaceReceiptLookup />
      ) : query === null ? (
        <WorkspaceContent
          draft={draft}
          tablePendingCount={tablePendingCount}
          tableActiveCount={tableActiveCount}
          tablePendingChange={tablePendingChange}
        />
      ) : (
        <Page>
          <PageHeader title={shellText("QuickOpenFullText")} crumbs={[{ label: shellText("ShellLibrary"), onClick: () => void navigate({ href: "/workspace" }) }]} />
          <WorkspaceSearch key={query} initialQuery={query} navigate={href => void navigate({ href })} />
        </Page>
      )}
      <Dialog
        open={!!leave}
        onOpenChange={(open) => {
          if (!open) {
            finishLeave(true);
          }
        }}
      >
        <DialogContent animated={false}>
          <DialogHeader title={draft.current?.failed ? shellText("DocLeave") : wt("Unsaved")} />
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                finishLeave(true);
              }}
            >
              {wt("KeepEditing")}
            </Button>
            <Button
              variant="outline"
              disabled={!!pending.count && !draft.current?.canDiscard}
              onClick={() => {
                draft.current?.discard?.();
                finishLeave(false);
              }}
            >
              {wt("Discard")}
            </Button>
            <Button
              disabled={!draft.current?.canSave || !!pending.count}
              onClick={() => {
                setLeave(undefined);
                draft.current?.save((ok) => finishLeave(!ok));
              }}
            >
              {wt("SaveLeave")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </WorkspacePending.Provider>
  );
}

function WorkspaceReceiptLookup() {
  const nav = useNavigate();
  const receiptRead = useRef(0);
  const [receiptID, setReceiptID] = useState("");
  const [receipt, setReceipt] = useState<Receipt>();
  const [error, setError] = useState("");
  return <Page>
    <PageHeader title={wt("ReceiptLookup")} crumbs={[{ label: shellText("ShellLibrary"), onClick: () => void nav({ href: "/workspace" }) }]} />
    <section className="space-y-3">
      <form className="flex gap-2" onSubmit={async event => {
        event.preventDefault();
        const attempt = ++receiptRead.current;
        setReceipt(undefined);
        setError("");
        try {
          const found = await readReceipt(receiptID);
          if (receiptRead.current === attempt) setReceipt(found);
        } catch (reason) {
          if (receiptRead.current === attempt) setError(errorMessage(reason));
        }
      }}>
        <Input className="min-w-0 flex-1" aria-label={wt("ReceiptLookup")} value={receiptID} onChange={event => {
          receiptRead.current++;
          setReceipt(undefined);
          setReceiptID(event.target.value);
        }} />
        <Button type="submit">{wt("Open")}</Button>
      </form>
      {receipt && <ReceiptView key={receipt.requestID} receipt={receipt} />}
      {error && <p role="alert" className="text-destructive">{error}</p>}
    </section>
  </Page>;
}

function WorkspaceContent({
  draft,
  tablePendingCount,
  tableActiveCount,
  tablePendingChange,
}: {
  draft: RefObject<DocumentLeave | undefined>;
  tablePendingCount: number;
  tableActiveCount: number;
  tablePendingChange: (unresolved: number, active: number) => void;
}) {
  useLocale();
  const location = useLocation();
  const nav = useNavigate();
  const navigate = (href: string) => {
    void nav({ href });
  };
  const params = new URLSearchParams(location.searchStr);
  for (const key of [...params.keys()]) {
    if (!["nodeID", "path", "view", "viewETag", "row", "field", "tag"].includes(key)) params.delete(key);
  }
  const nodeID = params.get("nodeID") ?? "";
  const pathParam = params.get("path") ?? "";
  const rawView = params.get("view") ?? "";
  const tableRowID = params.get("row") ?? undefined;
  const selectedTags = useMemo(
    () => [...new Set(new URLSearchParams(location.searchStr).getAll("tag").map((item) => item.trim()).filter(Boolean))],
    [location.searchStr],
  );
  const toggleTagFilter = (tagName: string) => {
    const query = new URLSearchParams(location.searchStr);
    const current = query.getAll("tag").map((item) => item.trim()).filter(Boolean);
    query.delete("tag");
    const next = current.includes(tagName)
      ? current.filter((item) => item !== tagName)
      : [...current, tagName];
    for (const item of next) query.append("tag", item);
    const search = query.toString();
    navigate(search ? `/workspace?${search}` : "/workspace");
  };
  const clearTagFilters = () => {
    const query = new URLSearchParams(location.searchStr);
    query.delete("tag");
    const search = query.toString();
    navigate(search ? `/workspace?${search}` : "/workspace");
  };
  const openTableRow = (rowID?: string) => {
    const query = new URLSearchParams(params);
    if (rowID) query.set("row", rowID);
    else query.delete("row");
    if (rowID !== tableRowID) query.delete("field");
    navigate("/workspace?" + query);
  };

  const listing = useWorkspaceListing(params);
  const queryClient = useQueryClient();
  const createChild = useContext(CreateLibraryChild);
  const newTable = useContext(LibraryNewTable);
  const requestAction = useContext(RequestLibraryAction);
  const moveNodeWithUndo = useContext(LibraryMoveNodeContext);
  const { isPinned, togglePin } = usePinnedFolders();

  const [tableRowTitle, setTableRowTitle] = useState("");
  const [searchFilter, setSearchFilter] = useState("");
  const [sortOrder, setSortOrder] = useState<LibrarySort>("updated_desc");
  const [dropTargetPath, setDropTargetPath] = useState<string>();
  const [inlineRename, setInlineRename] = useState<{ item: LibraryRowItem; value: string; error?: string }>();
  const [openMenuID, setOpenMenuID] = useState<string>();
  const [openTagPopoverID, setOpenTagPopoverID] = useState<string>();
  const [summaryDialog, setSummaryDialog] = useState<{ item: LibraryRowItem; value: string; saving: boolean; error?: string }>();
  const [copyError, setCopyError] = useState(false);
  const renameInputRef = useRef<HTMLInputElement>(null);
  const pendingRenameFocusRef = useRef<string | undefined>(undefined);

  const node = listing.node ?? (tableActiveCount > 0 ? listing.table : undefined);
  useRememberLibraryNode(node?.path && node.path !== "/" ? node : undefined);
  const nodeTitle = useWorkspaceTitle(node);
  const tableOpen = node?.kind === "table";
  const handoff = newTable && newTable.nodeID === node?.id ? newTable : undefined;
  const rowPage = tableOpen && !!tableRowID;
  const currentRowTitle = tableRowTitle || shellText("Row");
  const documentNode = listing.document;
  const dashboardNode = listing.dashboard;
  const isLeafView = Boolean(documentNode || tableOpen || dashboardNode);
  useLibraryLeafMode(isLeafView);

  const loadedNodes = queryClient.getQueriesData({ queryKey: ["workspace-children"] }).flatMap(([, value]) => {
    const pages = (value as { pages?: WorkspaceNode[][] } | undefined)?.pages;
    return pages?.flat() ?? [];
  });

  const folder = node?.kind === "directory" ? node : undefined;
  const isRootList = !nodeID && !pathParam;
  const listView: LibraryListView =
    isRootList && (rawView === "recent" || rawView === "document" || rawView === "table")
      ? rawView
      : "all";
  const isFlatBrowse = isRootList && Boolean(folder);
  const effectiveSort: LibrarySort = listView === "recent" ? "updated_desc" : sortOrder;

  const nodesKind = listView === "document" ? "document" : listView === "table" ? "table" : undefined;
  const trimmedSearch = searchFilter.trim();
  const debouncedSearch = useDebouncedValue(trimmedSearch, 150);
  const rootDirectoriesQuery = useQuery({
    queryKey: workspaceKeys.railDirectories(),
    queryFn: ({ signal }) => readAllWorkspaceDirectories(signal),
    enabled: isFlatBrowse && listView === "all",
    staleTime: 10_000,
    retry: false,
  });
  const flatNodesQuery = useWorkspaceNodes(
    { kind: nodesKind, sort: effectiveSort, tags: selectedTags.length > 0 ? selectedTags : undefined },
    isFlatBrowse,
    100,
  );
  const flatSearchQuery = useWorkspaceNodes(
    { kind: nodesKind, nameContains: debouncedSearch, sort: effectiveSort, tags: selectedTags.length > 0 ? selectedTags : undefined },
    isFlatBrowse && debouncedSearch.length > 0,
    100,
  );
  const folderSearchQuery = useWorkspaceNodes(
    { nameContains: debouncedSearch, sort: effectiveSort, tags: selectedTags.length > 0 ? selectedTags : undefined },
    Boolean(!isRootList && folder && (debouncedSearch.length > 0 || selectedTags.length > 0)),
    100,
  );

  const locationKey = `${nodeID}|${pathParam}|${listView}`;
  const [trackedLocationKey, setTrackedLocationKey] = useState(locationKey);
  if (trackedLocationKey !== locationKey) {
    setTrackedLocationKey(locationKey);
    setSearchFilter("");
    setInlineRename(undefined);
  }

  const principal = useCachedPrincipal();
  const readOnlySession = principal?.admin === false;
  const { rename: renameNode, write: renameWrite, busy: renameBusy, saving: renameSaving } = useLibraryRename();

  const rawRows = useMemo<LibraryRowItem[]>(() => {
    if (!folder) return [];
    const mergeUnique = (lists: LibraryRowItem[][]): LibraryRowItem[] => {
      const merged: LibraryRowItem[] = [];
      const seen = new Set<string>();
      for (const list of lists) {
        for (const item of list) {
          const key = item.id || item.path;
          if (seen.has(key)) continue;
          seen.add(key);
          merged.push(item);
        }
      }
      return merged;
    };
    if (isFlatBrowse) {
      const flatItems = flatNodesQuery.data?.pages.flat().filter((item): item is WorkspaceNodeMatch => Boolean(item && item.nodeID)) ?? [];
      const mapped = flatItems.map(toLibraryRowFromMatch);
      let baseRows: LibraryRowItem[];
      if (listView === "all" && selectedTags.length === 0) {
        const rootEntries = listing.entries ?? [];
        const allDirs = Array.isArray(rootDirectoriesQuery.data)
          ? rootDirectoriesQuery.data
              .filter((item): item is WorkspaceNodeMatch => Boolean(item && item.nodeID && item.kind === "directory" && parentPath(item.path) === "/"))
              .map(toLibraryRowFromMatch)
          : [];
        const listingDirs = rootEntries
          .filter(entry => entry.kind === "directory")
          .map(toLibraryRowFromNode);
        const flatTopDirs = mapped.filter(item => item.kind === "directory" && parentPath(item.path) === "/");
        const leaves = mapped.length > 0
          ? mapped.filter(item => item.kind === "document" || item.kind === "table")
          : rootEntries.filter(entry => entry.kind !== "directory").map(toLibraryRowFromNode);
        baseRows = mergeUnique([allDirs, listingDirs, flatTopDirs, leaves]);
      } else if (listView === "recent") {
        baseRows = mapped.filter(item => item.kind === "document" || item.kind === "table");
      } else {
        baseRows = mapped;
      }
      if (debouncedSearch.length > 0) {
        const serverSearchItems = (flatSearchQuery.data?.pages.flat() ?? [])
          .filter((item): item is WorkspaceNodeMatch => Boolean(item && item.nodeID))
          .map(toLibraryRowFromMatch)
          .filter(item => listView !== "recent" || item.kind === "document" || item.kind === "table");
        return mergeUnique([baseRows, serverSearchItems]);
      }
      return baseRows;
    }
    const directRows = (listing.entries ?? []).map(toLibraryRowFromNode);
    if (debouncedSearch.length > 0 || selectedTags.length > 0) {
      const serverMatches = (folderSearchQuery.data?.pages.flat() ?? [])
        .filter((item): item is WorkspaceNodeMatch => Boolean(item && item.nodeID && parentPath(item.path) === folder.path))
        .map(toLibraryRowFromMatch);
      if (serverMatches.length > 0) {
        return mergeUnique([directRows, serverMatches]);
      }
    }
    return directRows;
  }, [folder, isFlatBrowse, rootDirectoriesQuery.data, flatNodesQuery.data, flatSearchQuery.data, folderSearchQuery.data, debouncedSearch, listView, listing.entries, selectedTags]);

  const visibleRows = useMemo(() => {
    const q = trimmedSearch.toLowerCase();
    const filtered = rawRows.filter((item) => {
      if (selectedTags.length > 0) {
        const itemTags = item.tags ?? [];
        if (!selectedTags.every((tag) => itemTags.includes(tag))) return false;
      }
      if (q) {
        const desc = (item.description ?? "").toLowerCase();
        if (
          !item.name.toLowerCase().includes(q) &&
          !item.path.toLowerCase().includes(q) &&
          !desc.includes(q)
        ) {
          return false;
        }
      }
      return true;
    });
    const compare = (a: LibraryRowItem, b: LibraryRowItem) => {
      if (effectiveSort === "name_asc") {
        return a.name.localeCompare(b.name);
      }
      const ta = a.updatedAt ? Date.parse(a.updatedAt) : 0;
      const tb = b.updatedAt ? Date.parse(b.updatedAt) : 0;
      if (tb !== ta) return tb - ta;
      return a.name.localeCompare(b.name);
    };
    return [...filtered].sort((a, b) => {
      const aDir = a.kind === "directory" ? 0 : 1;
      const bDir = b.kind === "directory" ? 0 : 1;
      if (aDir !== bDir) return aDir - bDir;
      return compare(a, b);
    });
  }, [rawRows, trimmedSearch, selectedTags, effectiveSort]);

  const listIsFetching = isFlatBrowse
    ? (listing.isFetching || flatNodesQuery.isFetching || (listView === "all" && rootDirectoriesQuery.isFetching) || (debouncedSearch.length > 0 && flatSearchQuery.isFetching))
    : (listing.isFetching || (debouncedSearch.length > 0 && folderSearchQuery.isFetching));
  const listHasNextPage = isFlatBrowse
    ? (debouncedSearch.length > 0 && (flatSearchQuery.data?.pages.flat().length ?? 0) > 0
        ? flatSearchQuery.hasNextPage
        : (flatNodesQuery.data?.pages.flat().length ?? 0) > 0
          ? flatNodesQuery.hasNextPage
          : listing.hasNextPage)
    : (!isFlatBrowse && debouncedSearch.length > 0 && (folderSearchQuery.data?.pages.flat().length ?? 0) > 0
        ? folderSearchQuery.hasNextPage
        : listing.hasNextPage);
  const fetchNextListPage = () => {
    if (isFlatBrowse && debouncedSearch.length > 0 && (flatSearchQuery.data?.pages.flat().length ?? 0) > 0) {
      void flatSearchQuery.fetchNextPage();
    } else if (isFlatBrowse && (flatNodesQuery.data?.pages.flat().length ?? 0) > 0) {
      void flatNodesQuery.fetchNextPage();
    } else if (!isFlatBrowse && debouncedSearch.length > 0 && (folderSearchQuery.data?.pages.flat().length ?? 0) > 0) {
      void folderSearchQuery.fetchNextPage();
    } else {
      void listing.fetchNextPage();
    }
  };

  const hasFilterActive = trimmedSearch.length > 0 || selectedTags.length > 0;
  const emptyUnfiltered = Boolean(folder) && rawRows.length === 0 && !hasFilterActive && !listIsFetching && !listing.error;
  const emptyLibrary = isRootList && listView === "all" && emptyUnfiltered;
  const emptyFolder = !isRootList && emptyUnfiltered;
  const emptyFiltered = Boolean(folder) && visibleRows.length === 0 && hasFilterActive && !listIsFetching && !listing.error;

  const emptyCreateActions = !readOnlySession && folder && (
    <div className="flex flex-wrap justify-center gap-2">
      {(["Document", "Table", "Folder"] as const).map(kind => {
        const Icon = kind === "Document" ? FilePlus : kind === "Table" ? Table2 : FolderPlus;
        return (
          <Button
            key={kind}
            icon={<Icon className="size-3.5" />}
            variant="outline"
            onClick={() => createChild({ parent: folder, kind })}
          >
            {shellText(`New${kind}`)}
          </Button>
        );
      })}
    </div>
  );

  const openItem = (item: Pick<LibraryRowItem, "id" | "path">) => {
    navigate("/workspace?" + new URLSearchParams(item.id ? { nodeID: item.id } : { path: item.path }));
  };

  const back = node?.path && node.path !== "/"
    ? { onClick: () => navigate(parentPath(node.path!) === "/" ? "/workspace" : "/workspace?" + new URLSearchParams({ path: parentPath(node.path!) })) }
    : undefined;

  const segments = node?.path?.split("/").filter(Boolean) ?? [];
  const folders = segments.slice(0, -1).map((name, index) => ({ name, path: "/" + segments.slice(0, index + 1).join("/") }));
  const openFolder = (target: { path: string }) => navigate("/workspace?" + new URLSearchParams({ path: target.path }));

  const viewHeaderLabel =
    listView === "recent" ? shellText("LibraryRecent")
      : listView === "document" ? shellText("LibraryDocuments")
        : listView === "table" ? shellText("LibraryTables")
          : undefined;

  const pageCrumbs: NonNullable<ComponentProps<typeof PageHeader>["crumbs"]> = [
    { label: shellText("ShellLibrary"), onClick: () => navigate("/workspace"), icon: <BookOpen aria-hidden className="size-3.5" /> },
    ...folders.map(f => ({ label: f.name, onClick: () => openFolder(f), icon: <Folder aria-hidden className="size-3.5" /> })),
    ...(rowPage ? [{ label: nodeTitle, onClick: () => openTableRow() }] : []),
  ];

  const handleDropOnPath = (destPath: string, event: React.DragEvent) => {
    event.preventDefault();
    event.stopPropagation();
    setDropTargetPath(undefined);
    const dragged = readDraggedLibraryNode(event.dataTransfer);
    setDraggedLibraryNode(undefined);
    if (!dragged || readOnlySession) return;
    void moveNodeWithUndo(
      { id: dragged.id, path: dragged.path, kind: dragged.kind, etag: dragged.etag },
      { path: destPath, kind: "directory" },
    );
  };

  const canDropOnPath = (destPath: string, dataTransfer: DataTransfer | null) => {
    if (readOnlySession) return false;
    const dragged = readDraggedLibraryNode(dataTransfer);
    return Boolean(dragged && moveTarget({ id: dragged.id, path: dragged.path, kind: dragged.kind }, { path: destPath, kind: "directory" }));
  };

  const crumb = "app-no-drag flex h-[26px] min-w-0 items-center gap-1.5 rounded-control px-1.5";
  const crumbButton = cn(crumb, "hover:bg-hover hover:text-foreground");
  const leafHeading = rowPage || (!tableOpen && !documentNode && !dashboardNode);
  const leafTitle = rowPage ? currentRowTitle : (viewHeaderLabel ?? nodeTitle);

  const breadcrumb = segments.length > 0 || rowPage || viewHeaderLabel ? (
    <nav aria-label={shellText("ShellBreadcrumb")} className="flex min-w-0 items-center gap-0.5 text-sm leading-[1.45] text-muted-foreground">
      <span className="flex shrink-0 items-center gap-0.5">
        <button
          type="button"
          className={cn(crumbButton, dropTargetPath === "/" && "bg-selected ring-1 ring-inset ring-ring")}
          title={shellText("ShellLibrary")}
          onClick={() => navigate("/workspace")}
          onDragOver={(e) => {
            if (canDropOnPath("/", e.dataTransfer)) {
              e.preventDefault();
              e.dataTransfer.dropEffect = "move";
              if (dropTargetPath !== "/") setDropTargetPath("/");
            }
          }}
          onDragLeave={() => { if (dropTargetPath === "/") setDropTargetPath(undefined); }}
          onDrop={(e) => handleDropOnPath("/", e)}
        >
          <BookOpen aria-hidden className="size-3.5 shrink-0" />
          <span className="truncate">{shellText("ShellLibrary")}</span>
        </button>
        <span aria-hidden className="text-faint">/</span>
      </span>
      {folders.map((f, index) => {
        if (folders.length > 2 && index > 0 && index < folders.length - 1) {
          return index === 1 && (
            <span key={f.path} className="flex shrink-0 items-center gap-0.5">
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button variant="ghost" size="icon-sm" className="app-no-drag" aria-label={shellText("ShellParentFolders")}>
                    <Ellipsis />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="start">
                  {folders.slice(1, -1).map(parent => (
                    <DropdownMenuItem key={parent.path} onSelect={() => openFolder(parent)}>
                      {parent.name}
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuContent>
              </DropdownMenu>
              <span aria-hidden className="text-faint">/</span>
            </span>
          );
        }
        return (
          <span key={f.path} className="flex min-w-0 items-center gap-0.5">
            <button
              type="button"
              className={cn(crumbButton, dropTargetPath === f.path && "bg-selected ring-1 ring-inset ring-ring")}
              title={f.name}
              onClick={() => openFolder(f)}
              onDragOver={(e) => {
                if (canDropOnPath(f.path, e.dataTransfer)) {
                  e.preventDefault();
                  e.dataTransfer.dropEffect = "move";
                  if (dropTargetPath !== f.path) setDropTargetPath(f.path);
                }
              }}
              onDragLeave={() => { if (dropTargetPath === f.path) setDropTargetPath(undefined); }}
              onDrop={(e) => handleDropOnPath(f.path, e)}
            >
              <Folder aria-hidden className="size-3.5 shrink-0" />
              <span className="truncate">{f.name}</span>
            </button>
            <span aria-hidden className="text-faint">/</span>
          </span>
        );
      })}
      {rowPage && (
        <>
          <button type="button" className={crumbButton} title={nodeTitle} onClick={() => openTableRow()}>
            <span className="truncate">{nodeTitle}</span>
          </button>
          <span aria-hidden className="text-faint">/</span>
        </>
      )}
      <span aria-current="page" className={cn(crumb, "text-foreground")} title={leafTitle}>
        {!viewHeaderLabel && (
          node?.kind === "directory" ? <Folder aria-hidden className="size-3.5 shrink-0" />
            : node?.kind === "table" ? <Table2 aria-hidden className="size-3.5 shrink-0" />
              : node?.kind === "dashboard" ? <LayoutDashboard aria-hidden className="size-3.5 shrink-0" />
                : <FileText aria-hidden className="size-3.5 shrink-0" />
        )}
        {leafHeading ? <h1 className="truncate text-sm font-semibold">{leafTitle}</h1> : <span className="truncate font-medium">{leafTitle}</span>}
      </span>
    </nav>
  ) : undefined;

  const copyNodeLink = (target: { id?: string; path?: string }) => {
    const query = new URLSearchParams(target.id ? { nodeID: target.id } : { path: target.path ?? "/" });
    void copyTextToClipboard(`${window.location.origin}/workspace?${query}`)
      .then(() => toast.success(shellText("LibraryLinkCopied")))
      .catch(() => setCopyError(true));
  };

  const copyNodeAtRef = (target: { name: string; path: string }) => {
    void copyTextToClipboard(formatWorkspaceAtReference(target))
      .then(() => toast.success(shellText("LibraryAtRefCopied")))
      .catch(() => setCopyError(true));
  };

  const pageActions: NonNullable<ComponentProps<typeof PageHeader>["more"]> = node?.id
    ? readOnlySession
      ? [
          { label: shellText("CopyLink"), icon: LinkIcon, onClick: () => copyNodeLink(node) },
          ...(node.path ? [{ label: shellText("LibraryCopyAtRef"), icon: AtSign, onClick: () => copyNodeAtRef({ name: nodeTitle, path: node.path! }) }] : []),
        ]
      : [
          { label: shellText("MoveTo"), icon: Move, onClick: () => requestAction({ op: "move", node }) },
          { label: shellText("CopyLink"), icon: LinkIcon, onClick: () => copyNodeLink(node) },
          ...(node.path ? [{ label: shellText("LibraryCopyAtRef"), icon: AtSign, onClick: () => copyNodeAtRef({ name: nodeTitle, path: node.path! }) }] : []),
          { label: shellText("DeleteEllipsis"), icon: Trash2, destructive: true, separatorBefore: true, onClick: () => requestAction({ op: "delete", node }) },
        ]
    : [];

  const rename = !readOnlySession && node && !folder && !rowPage ? async (name: string) => (await renameNode(node, name)).error : undefined;
  const renamePhase = renameWrite.state.phase;
  const saveStatus = (body?: React.ReactNode) => (
    <span className="text-sm text-faint" aria-live="polite">
      {renamePhase === "sending" || renamePhase === "checking" ? shellText("Sending") : renamePhase === "unknown" ? shellText("Failed") : body}
    </span>
  );

  const commitInlineRename = async (commit: boolean) => {
    if (!inlineRename || renameBusy()) return;
    const { item, value } = inlineRename;
    if (!commit) {
      setInlineRename(undefined);
      return;
    }
    const targetNode: WorkspaceNode = { id: item.id, path: item.path, kind: item.kind, etag: item.etag };
    const result = await renameNode(targetNode, value);
    if (result.error) {
      setInlineRename({ item, value, error: result.error });
    } else {
      setInlineRename(undefined);
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
    }
  };

  const saveSummaryDialog = async () => {
    if (!summaryDialog || summaryDialog.saving) return;
    setSummaryDialog({ ...summaryDialog, saving: true, error: undefined });
    try {
      await updateWorkspaceNodeMeta({
        ...(summaryDialog.item.id ? { nodeID: summaryDialog.item.id } : { path: summaryDialog.item.path }),
        description: summaryDialog.value,
      });
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() });
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
      void queryClient.invalidateQueries({ queryKey: workspaceKeys.summary() });
      setSummaryDialog(undefined);
    } catch (err) {
      setSummaryDialog((prev) => (prev ? { ...prev, saving: false, error: errorMessage(err) } : undefined));
    }
  };

  const countForSummary = useMemo(() => {
    if (!isFlatBrowse) return visibleRows.length;
    if (listView === "all" && !hasFilterActive) {
      return visibleRows.filter(r => r.kind !== "directory").length || visibleRows.length;
    }
    return visibleRows.length;
  }, [isFlatBrowse, listView, hasFilterActive, visibleRows]);

  const showTwoLineTable = Boolean(folder && !emptyLibrary && !emptyFolder && (visibleRows.length > 0 || hasFilterActive));

  return (
    <Page
      width={tableOpen || documentNode || dashboardNode ? "workspace" : "workspace"}
      className={
        tableOpen
          ? "h-full grid-rows-[minmax(0,1fr)] gap-0 px-0 py-0 docked:py-0"
          : documentNode || dashboardNode
            ? "h-full grid-rows-[minmax(0,1fr)] gap-0 px-0 py-0 docked:py-0"
            : "h-full grid-rows-[minmax(0,1fr)] gap-0 px-0 py-0 docked:py-0"
      }
    >
      {!tableOpen && !documentNode && !dashboardNode && (
        <PageHeader
          compact
          title={leafTitle}
          breadcrumb={
            emptyLibrary
              ? (
                <span className="flex items-center gap-1.5 px-1.5 text-sm">
                  <FolderKanban aria-hidden className="size-3.5 shrink-0" />
                  <h1 className="truncate text-sm font-semibold">{shellText("ShellLibrary")}</h1>
                </span>
              )
              : breadcrumb
          }
          back={back}
          more={folder && folder.path !== "/" ? pageActions : []}
          hideTitle={emptyLibrary}
        />
      )}
      <div className={tableOpen ? "relative flex min-h-0 min-w-0 flex-col overflow-hidden" : documentNode || dashboardNode ? "relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden" : "flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden"}>
        {listing.isFetching && !node && <p role="status" className="px-6 py-4 text-sm text-muted-foreground">{wt("Loading")}</p>}

        {folder && (
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
            {!emptyLibrary && (
              <WorkbenchTableToolbar
                searchValue={searchFilter}
                onSearchChange={setSearchFilter}
                searchPlaceholder={isRootList ? shellText("LibrarySearchPlaceholder") : shellText("LibrarySearchInFolderPlaceholder")}
                summary={formatMessage(shellText("LibraryItemsCount"), { count: countForSummary })}
                action={
                  <div className="flex shrink-0 items-center gap-2">
                    {listView !== "recent" && (
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button variant="ghost" size="sm" className="h-8 gap-1.5 px-2.5 text-muted-foreground hover:text-foreground">
                            <ArrowDownWideNarrow aria-hidden className="size-3.5 shrink-0" />
                            <span className="hidden sm:inline">
                              {sortOrder === "name_asc" ? shellText("LibrarySortName") : shellText("LibrarySortRecent")}
                            </span>
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end" className="w-40">
                          <DropdownMenuItem onSelect={() => setSortOrder("updated_desc")}>
                            <span className="flex-1">{shellText("LibrarySortRecent")}</span>
                            {sortOrder === "updated_desc" && <Check aria-hidden className="size-3.5" />}
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => setSortOrder("name_asc")}>
                            <span className="flex-1">{shellText("LibrarySortName")}</span>
                            {sortOrder === "name_asc" && <Check aria-hidden className="size-3.5" />}
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    )}
                    {!readOnlySession && (
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button size="sm" className="h-8 gap-1.5 px-3">
                            <Plus aria-hidden className="size-3.5 shrink-0" />
                            <span>{shellText("New")}</span>
                            <ChevronDown aria-hidden className="size-3 shrink-0 opacity-75" />
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end" className="w-48">
                          <DropdownMenuItem onSelect={() => createChild({ parent: folder, kind: "Document" })}>
                            <FileText aria-hidden className="size-4 text-muted-foreground" />
                            <span>{shellText("Document")}</span>
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => createChild({ parent: folder, kind: "Table" })}>
                            <Table2 aria-hidden className="size-4 text-muted-foreground" />
                            <span>{shellText("LibraryTableSingular")}</span>
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => createChild({ parent: folder, kind: "Folder" })}>
                            <Folder aria-hidden className="size-4 text-muted-foreground" />
                            <span>{shellText("Folder")}</span>
                          </DropdownMenuItem>
                          <DropdownMenuSeparator />
                          <DropdownMenuItem onSelect={() => navigate("/uploads")}>
                            <Upload aria-hidden className="size-4 text-muted-foreground" />
                            <span>{shellText("LibraryUploadFile")}</span>
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    )}
                  </div>
                }
              />
            )}

            {selectedTags.length > 0 && (
              <div
                data-library-active-tags=""
                className="flex shrink-0 flex-wrap items-center gap-1.5 border-b border-border-subtle bg-sidebar/50 px-4 py-1.5 text-xs"
              >
                <span className="text-muted-foreground">{shellText("LibraryTagColumn")}:</span>
                {selectedTags.map((tagName) => (
                  <NodeTagPill
                    key={tagName}
                    tag={tagName}
                    onRemove={() => toggleTagFilter(tagName)}
                  />
                ))}
                <button
                  type="button"
                  onClick={clearTagFilters}
                  className="ml-1 inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                  <span>{shellText("LibraryClearTags")}</span>
                </button>
              </div>
            )}

            <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
              {listIsFetching && visibleRows.length === 0 && !listing.error && (
                <p role="status" className="px-6 py-4 text-sm text-muted-foreground">{wt("Loading")}</p>
              )}

              {showTwoLineTable && !emptyFiltered && (
                <table className="w-full table-fixed border-separate border-spacing-0" aria-label={shellText("ShellLibrary")}>
                  <thead>
                    <tr className="h-8 bg-sidebar/95">
                      <th scope="col" className="sticky top-0 z-10 h-8 border-b border-border-subtle bg-sidebar/95 pr-2 pl-4 text-left text-[11px] font-medium whitespace-nowrap text-muted-foreground backdrop-blur-xs">
                        {shellText("Name")}
                      </th>
                      <th scope="col" className="sticky top-0 z-10 hidden h-8 w-[200px] border-b border-border-subtle bg-sidebar/95 px-2 text-left text-[11px] font-medium whitespace-nowrap text-muted-foreground backdrop-blur-xs md:table-cell">
                        {shellText("LibraryTagColumn")}
                      </th>
                      <th scope="col" className="sticky top-0 z-10 hidden h-8 w-[112px] border-b border-border-subtle bg-sidebar/95 px-2 text-left text-[11px] font-medium whitespace-nowrap text-muted-foreground backdrop-blur-xs sm:table-cell">
                        {shellText("Type")}
                      </th>
                      <th scope="col" className="sticky top-0 z-10 h-8 w-[104px] border-b border-border-subtle bg-sidebar/95 pr-4 pl-2 text-right text-[11px] font-medium whitespace-nowrap text-muted-foreground backdrop-blur-xs">
                        {shellText("LibraryUpdatedColumn")}
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {visibleRows.map((item) => {
                      const isDir = item.kind === "directory";
                      const Icon = isDir ? Folder : item.kind === "table" ? Table2 : item.kind === "dashboard" ? LayoutDashboard : FileText;
                      const parentSubtitle = isFlatBrowse ? displayParentPath(item.path) : "";
                      const summarySubtitle = (item.description ?? "").replace(/\s+/g, " ").trim();
                      const rowSubtitle = [parentSubtitle, summarySubtitle].filter(Boolean).join(" · ");
                      const rowTags = item.tags ?? [];
                      const isRenaming = inlineRename?.item.id === item.id;
                      const isDropOver = isDir && dropTargetPath === item.path;
                      const pinned = isDir && isPinned(item.id);
                      const menuOpen = openMenuID === item.id;
                      const typeLabel = isDir
                        ? shellText("Folder")
                        : item.kind === "table"
                          ? shellText("LibraryTableSingular")
                          : item.kind === "dashboard"
                            ? shellText("Dashboard")
                            : shellText("Document");
                      const countSuffix = isDir && item.itemCount !== undefined
                        ? formatMessage(shellText("LibraryItemsCount"), { count: item.itemCount })
                        : item.kind === "table" && item.itemCount !== undefined
                          ? formatMessage(shellText("LibraryRowsShort"), { count: item.itemCount })
                          : "";
                      return (
                        <tr
                          key={item.id || item.path}
                          draggable={!readOnlySession && !isRenaming}
                          data-library-list-row={item.id}
                          onDragStart={(e) => {
                            if (readOnlySession || isRenaming) return;
                            const payload = { id: item.id, path: item.path, kind: item.kind, name: item.name, etag: item.etag };
                            setDraggedLibraryNode(payload);
                            e.dataTransfer.effectAllowed = "move";
                            e.dataTransfer.setData(LIBRARY_DRAG_MIME, JSON.stringify(payload));
                            e.dataTransfer.setData("text/plain", item.name);
                          }}
                          onDragEnd={() => {
                            setDraggedLibraryNode(undefined);
                            setDropTargetPath(undefined);
                          }}
                          onDragOver={(e) => {
                            if (!isDir) return;
                            if (canDropOnPath(item.path, e.dataTransfer)) {
                              e.preventDefault();
                              e.dataTransfer.dropEffect = "move";
                              if (dropTargetPath !== item.path) setDropTargetPath(item.path);
                            }
                          }}
                          onDragLeave={(e) => {
                            if (isDir && !e.currentTarget.contains(e.relatedTarget as Node | null) && dropTargetPath === item.path) {
                              setDropTargetPath(undefined);
                            }
                          }}
                          onDrop={(e) => {
                            if (!isDir) return;
                            handleDropOnPath(item.path, e);
                          }}
                          className={cn(
                            "group/row h-[56px] transition-colors",
                            isDropOver ? "bg-selected" : menuOpen ? "bg-hover/65" : "hover:bg-hover/65",
                          )}
                        >
                          <td className="min-h-[56px] border-b border-border-subtle py-2 pr-2 pl-4 align-middle">
                            <div className="flex min-w-0 items-center gap-3">
                              <span className="inline-flex size-7 shrink-0 items-center justify-center rounded-control bg-muted text-sidebar-foreground">
                                <Icon aria-hidden className="size-4 shrink-0" />
                              </span>
                              <div className="min-w-0 flex-1">
                                {isRenaming ? (
                                  <div className="flex flex-col gap-0.5">
                                    <Input
                                      ref={renameInputRef}
                                      autoFocus
                                      readOnly={renameSaving}
                                      aria-label={shellText("Name")}
                                      value={inlineRename.value}
                                      onFocus={(e) => e.currentTarget.select()}
                                      onChange={(e) => setInlineRename({ ...inlineRename, value: e.target.value, error: undefined })}
                                      onBlur={() => {
                                        if (pendingRenameFocusRef.current === item.id) return;
                                        void commitInlineRename(true);
                                      }}
                                      onKeyDown={(e) => {
                                        if (e.nativeEvent.isComposing) return;
                                        if (e.key === "Enter") {
                                          e.preventDefault();
                                          pendingRenameFocusRef.current = undefined;
                                          void commitInlineRename(true);
                                        } else if (e.key === "Escape") {
                                          e.preventDefault();
                                          pendingRenameFocusRef.current = undefined;
                                          void commitInlineRename(false);
                                        }
                                      }}
                                      className="h-7 max-w-[420px] px-2 text-[13px] font-medium"
                                    />
                                    {inlineRename.error && (
                                      <span role="alert" className="text-[11px] text-destructive">{inlineRename.error}</span>
                                    )}
                                  </div>
                                ) : (
                                  <button
                                    type="button"
                                    title={item.name}
                                    onClick={() => openItem(item)}
                                    className="line-clamp-2 block max-w-full break-words text-left text-[13px] leading-5 font-medium text-foreground underline-offset-3 hover:underline focus-visible:underline focus-visible:outline-none"
                                  >
                                    {item.name}
                                  </button>
                                )}
                                {rowSubtitle && !isRenaming && (
                                  <div title={rowSubtitle} className="truncate text-xs leading-[18px] text-muted-foreground">
                                    {rowSubtitle}
                                  </div>
                                )}
                              </div>
                            </div>
                          </td>
                          <td className="hidden h-[56px] border-b border-border-subtle px-2 align-middle md:table-cell">
                            <NodeTagPopover
                              nodeID={item.id}
                              nodePath={item.path}
                              tags={rowTags}
                              readOnly={readOnlySession}
                              open={openTagPopoverID === item.id}
                              onOpenChange={(open) => setOpenTagPopoverID(open ? item.id : undefined)}
                              trigger={
                                <button
                                  type="button"
                                  disabled={readOnlySession}
                                  aria-label={`${shellText("LibraryEditTags")} ${item.name}`}
                                  className={cn(
                                    "flex min-h-7 w-full flex-wrap items-center gap-1 rounded-control px-1.5 py-0.5 text-left transition-colors",
                                    !readOnlySession && "hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                                  )}
                                >
                                  {rowTags.slice(0, 2).map((tagName) => (
                                    <NodeTagPill key={tagName} tag={tagName} />
                                  ))}
                                  {rowTags.length > 2 && (
                                    <span className="rounded-pill bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground tabular">
                                      +{rowTags.length - 2}
                                    </span>
                                  )}
                                  {rowTags.length === 0 && !readOnlySession && (
                                    <span className="text-[11px] text-faint opacity-0 transition-opacity group-hover/row:opacity-100 group-focus-within/row:opacity-100">
                                      + {shellText("LibraryNoTags")}
                                    </span>
                                  )}
                                </button>
                              }
                            />
                          </td>
                          <td className="hidden h-[56px] border-b border-border-subtle px-2 align-middle text-xs whitespace-nowrap text-muted-foreground sm:table-cell">
                            <span>{typeLabel}</span>
                            {countSuffix && <span className="ml-1.5 text-faint tabular">{countSuffix}</span>}
                          </td>
                          <td className="h-[56px] border-b border-border-subtle pr-4 pl-2 align-middle">
                            <div className="relative flex h-7 items-center justify-end">
                              <span
                                className={cn(
                                  "text-xs whitespace-nowrap text-muted-foreground tabular transition-opacity duration-100",
                                  menuOpen
                                    ? "opacity-0"
                                    : "group-hover/row:opacity-0 group-focus-within/row:opacity-0",
                                )}
                              >
                                {item.updatedAt ? <Timestamp value={item.updatedAt} /> : "—"}
                              </span>
                              <div
                                className={cn(
                                  "absolute right-0 transition-opacity duration-100",
                                  menuOpen
                                    ? "opacity-100"
                                    : "opacity-0 group-hover/row:opacity-100 group-focus-within/row:opacity-100",
                                )}
                              >
                                <DropdownMenu open={menuOpen} onOpenChange={(open) => setOpenMenuID(open ? item.id : undefined)}>
                                  <DropdownMenuTrigger asChild>
                                    <Button
                                      variant="ghost"
                                      size="icon-sm"
                                      aria-label={`${shellText("Actions")} ${item.name}`}
                                      title={shellText("Actions")}
                                      className="size-7 text-muted-foreground hover:text-foreground"
                                    >
                                      <Ellipsis className="size-4" />
                                    </Button>
                                  </DropdownMenuTrigger>
                                  <DropdownMenuContent
                                    align="end"
                                    className="w-48"
                                    onCloseAutoFocus={(event) => {
                                      if (pendingRenameFocusRef.current !== item.id) return;
                                      event.preventDefault();
                                      focusRenameInputAfterMenuClose(renameInputRef, pendingRenameFocusRef, item.id);
                                    }}
                                  >
                                    {isDir && (
                                      <DropdownMenuItem onSelect={() => togglePin(item.id)}>
                                        <Star aria-hidden className={cn("size-4", pinned && "fill-current")} />
                                        <span>{shellText(pinned ? "LibraryUnpinFolder" : "LibraryPinFolder")}</span>
                                      </DropdownMenuItem>
                                    )}
                                    {!readOnlySession && (
                                      <>
                                        <DropdownMenuItem
                                          onSelect={() => {
                                            pendingRenameFocusRef.current = item.id;
                                            setInlineRename({ item, value: item.name });
                                          }}
                                        >
                                          <SquarePen aria-hidden className="size-4" />
                                          <span>{shellText("Rename")}</span>
                                        </DropdownMenuItem>
                                        <DropdownMenuItem onSelect={() => setOpenTagPopoverID(item.id)}>
                                          <Tag aria-hidden className="size-4" />
                                          <span>{shellText("LibraryEditTags")}</span>
                                        </DropdownMenuItem>
                                        <DropdownMenuItem
                                          onSelect={() =>
                                            setSummaryDialog({
                                              item,
                                              value: item.description ?? "",
                                              saving: false,
                                            })
                                          }
                                        >
                                          <FileText aria-hidden className="size-4" />
                                          <span>{shellText("LibraryEditSummary")}</span>
                                        </DropdownMenuItem>
                                        <DropdownMenuItem onSelect={() => requestAction({ op: "move", node: { id: item.id, path: item.path, kind: item.kind, etag: item.etag } })}>
                                          <Move aria-hidden className="size-4" />
                                          <span>{shellText("MoveTo")}</span>
                                        </DropdownMenuItem>
                                      </>
                                    )}
                                    <DropdownMenuSeparator />
                                    <DropdownMenuItem onSelect={() => copyNodeLink({ id: item.id, path: item.path })}>
                                      <LinkIcon aria-hidden className="size-4" />
                                      <span>{shellText("CopyLink")}</span>
                                    </DropdownMenuItem>
                                    <DropdownMenuItem onSelect={() => copyNodeAtRef({ name: item.name, path: item.path })}>
                                      <AtSign aria-hidden className="size-4" />
                                      <span>{shellText("LibraryCopyAtRef")}</span>
                                    </DropdownMenuItem>
                                    {!readOnlySession && (
                                      <>
                                        <DropdownMenuSeparator />
                                        <DropdownMenuItem
                                          destructive
                                          onSelect={() => requestAction({ op: "delete", node: { id: item.id, path: item.path, kind: item.kind, etag: item.etag } })}
                                        >
                                          <Trash2 aria-hidden className="size-4" />
                                          <span>{shellText("DeleteEllipsis")}</span>
                                        </DropdownMenuItem>
                                      </>
                                    )}
                                  </DropdownMenuContent>
                                </DropdownMenu>
                              </div>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              )}

              {emptyLibrary && (
                <div className="mx-auto mt-[18vh] max-w-[460px] px-6 text-center">
                  <div className="mx-auto mb-4 grid size-12 place-items-center rounded-dialog bg-muted text-muted-foreground">
                    <BookOpen aria-hidden className="size-5" />
                  </div>
                  <h2 className="mb-1.5 text-lg leading-[1.45] font-semibold">{shellText("LibraryEmpty")}</h2>
                  <p className="mb-[18px] leading-[1.45] text-muted-foreground">{shellText("LibraryEmptyDescription")}</p>
                  {emptyCreateActions}
                </div>
              )}

              {emptyFolder && (
                <div className="mx-auto mt-[14vh] max-w-[420px] space-y-3 px-6 text-center">
                  <div className="mx-auto grid size-10 place-items-center rounded-pill bg-muted text-muted-foreground">
                    <FolderOpen aria-hidden className="size-5" />
                  </div>
                  <p className="text-sm text-muted-foreground">{shellText("ThisFolderEmpty")}</p>
                  {emptyCreateActions}
                </div>
              )}

              {emptyFiltered && (
                <div className="mx-auto mt-[12vh] flex max-w-[420px] flex-col items-center gap-2 px-6 text-center">
                  <span className="inline-flex size-10 items-center justify-center rounded-pill bg-muted text-muted-foreground">
                    <SearchX aria-hidden className="size-5" />
                  </span>
                  <p className="text-sm font-medium text-foreground">{shellText("LibraryEmptyFilter")}</p>
                  <p className="text-xs text-muted-foreground">{shellText("LibraryEmptyFilterHint")}</p>
                  <Button
                    variant="outline"
                    size="sm"
                    className="mt-2"
                    onClick={() => {
                      setSearchFilter("");
                      if (selectedTags.length > 0) clearTagFilters();
                    }}
                  >
                    {shellText("LibraryClearFilters")}
                  </Button>
                </div>
              )}

              {listHasNextPage && (
                <div className="flex flex-wrap items-center gap-3 px-4 py-4">
                  <Button variant="outline" size="sm" disabled={listIsFetching} onClick={fetchNextListPage}>
                    {wt("More")}
                  </Button>
                  {!isFlatBrowse && !hasFilterActive && effectiveSort === "updated_desc" && (
                    <span className="text-xs text-muted-foreground">{shellText("LibraryFolderSortMoreHint")}</span>
                  )}
                </div>
              )}
            </div>
          </div>
        )}

        {documentNode && (
          <DocumentEditor
            key={documentNode.id ?? documentNode.path}
            initial={documentNode}
            loadedNodes={loadedNodes}
            readOnly={readOnlySession}
            unavailable={!listing.node}
            read={listing.documentRead}
            leave={draft}
            onTitleRename={rename}
            renderHeader={({ status, more }) => (
              <PageHeader
                compact
                title={nodeTitle}
                crumbs={pageCrumbs}
                status={saveStatus(status)}
                more={[
                  ...pageActions.slice(0, 3),
                  ...(more ?? []).map((action, index) => ({ ...action, separatorBefore: index === 0 })),
                  ...pageActions.slice(3),
                ]}
                onTitleRename={rename}
              />
            )}
            navigate={navigate}
          />
        )}

        {dashboardNode && (
          <DashboardPage
            key={dashboardNode.id ?? dashboardNode.path}
            node={dashboardNode}
            crumbs={pageCrumbs}
            pageActions={pageActions}
            onTitleRename={rename}
            navigate={navigate}
          />
        )}

        {node?.kind === "table" && (
          <>
            <PageHeader
              key={node.id}
              compact
              title={rowPage ? currentRowTitle : nodeTitle}
              crumbs={pageCrumbs}
              status={saveStatus(
                tablePendingCount
                  ? <span className="inline-flex items-center gap-1 text-destructive"><CircleAlert aria-hidden className="size-3.5" />{shellText("Failed")}</span>
                  : shellText(tableActiveCount ? "Sending" : "Saved"),
              )}
              more={pageActions}
              onTitleRename={rowPage ? undefined : rename}
            />
            {(!handoff || handoff.ready) && (
              <TableCoreGrid
                key={node.id}
                node={node}
                editNewTable={handoff?.ready}
                viewID={params.get("view") ?? undefined}
                viewETag={params.get("viewETag") ?? undefined}
                rowID={tableRowID}
                fieldPath={params.get("field") ?? undefined}
                onRowTitleChange={setTableRowTitle}
                onPendingChange={tablePendingChange}
                onViewChange={id => {
                  const query = new URLSearchParams(params);
                  query.set("view", id);
                  query.delete("viewETag");
                  navigate("/workspace?" + query);
                }}
                closeRow={openTableRow}
                openRow={openTableRow}
              />
            )}
          </>
        )}

        {copyError && <p role="alert" className="px-4 text-sm text-destructive">{shellText("CopyPageLinkFailed")}</p>}
        {summaryDialog && (
          <Dialog
            open
            onOpenChange={(open) => {
              if (!open && !summaryDialog.saving) setSummaryDialog(undefined);
            }}
          >
            <DialogContent closeLabel={wt("Close")} className="max-w-md">
              <DialogHeader title={shellText("LibraryEditSummary")} description={summaryDialog.item.name} />
              <div className="grid gap-2">
                <Textarea
                  autoFocus
                  rows={4}
                  aria-label={shellText("LibrarySummaryLabel")}
                  placeholder={shellText("LibrarySummaryPlaceholder")}
                  value={summaryDialog.value}
                  disabled={summaryDialog.saving}
                  onChange={(e) => setSummaryDialog({ ...summaryDialog, value: e.target.value, error: undefined })}
                />
                {summaryDialog.error && (
                  <p role="alert" className="text-xs text-destructive">
                    {summaryDialog.error}
                  </p>
                )}
              </div>
              <DialogFooter>
                <Button variant="outline" disabled={summaryDialog.saving} onClick={() => setSummaryDialog(undefined)}>
                  {wt("Cancel")}
                </Button>
                <Button disabled={summaryDialog.saving} onClick={() => void saveSummaryDialog()}>
                  {summaryDialog.saving && <Spinner className="size-3.5" />}
                  {wt("Save")}
                </Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>
        )}
        {renameWrite.state.phase === "unknown" && <WriteView write={renameWrite} />}
        {listing.error instanceof ApiError && (nodeID || params.has("path")) && !listing.node && object(listing.error.data).code === "not_found" ? (
          <EmptyState
            title={shellText("ThisPageDeleted")}
            action={<Button variant="outline" onClick={() => navigate("/workspace")}>{shellText("BackToLibrary")}</Button>}
          />
        ) : listing.error && (
          <LoadError
            resource="directory"
            error={listing.error}
            disabled={listing.isFetching}
            onRetry={() => listing.isFetchNextPageError ? listing.fetchNextPage() : listing.refetch()}
          />
        )}
      </div>
    </Page>
  );
}
