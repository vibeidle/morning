import { useCallback, useContext, useMemo, useRef, useState, type ComponentProps, type RefObject } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { BookOpen, CircleAlert, Ellipsis, FilePlus, FileText, Folder, FolderKanban, FolderPlus, LayoutDashboard, Link as LinkIcon, Move, Table2, Trash2 } from "lucide-react";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { DefaultViewBypassBanner, ReplacedPageView } from "@/components/plugins/replaced-page-view";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/form";
import { EmptyState, LoadError, Spinner } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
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
import { useLocale } from "@/locales/runtime";
import { cn } from "@/lib/utils";
import {
  basename,
  libraryName,
  parentPath,
  object,
  readReceipt,
  workspaceLink,
  type WorkspaceNode,
  type Receipt,
} from "@/lib/workspace";
import {
  afterCursor,
  useWorkspaceListing,
  useWorkspacePages,
} from "@/lib/workspace-listing";
import { shellText, wt } from "@/locales/workspace";
import {
  DocumentEditor,
  type DocumentLeave,
} from "@/components/workspace/document";
import { DashboardPage } from "@/components/dashboard/dashboard-page";
import { CreateLibraryChild, LibraryNewTable, RequestLibraryAction } from "@/components/workspace/library-tree";
import { useLibraryRename } from "@/components/workspace/library-rename";
import { useRememberLibraryNode } from "@/components/workspace/quick-open";
import { TableCoreGrid } from "@/components/table/grid";
import {
  ReceiptView,
  WorkspacePending,
  useWorkspacePending,
  WriteView,
} from "@/components/workspace/write";

function useWorkspaceTitle(node?: WorkspaceNode) {
  const name = node?.path ? basename(node.path) : "";
  const sessionID = node?.kind === "directory" && node.path === `/Chat/${name}` && validTypeID(name, "session") ? name : undefined;
  const { data: session } = useChatSession(sessionID);
  if (sessionID) return session?.name?.trim() && session.name !== sessionID ? session.name : wt("AssistantSessionDirectory");
  return node?.definition?.name || (node && libraryName(node)) || shellText("ShellLibrary");
}

export function WorkspaceSearch({
  navigate,
  initialQuery = "",
}: {
  navigate: (path: string) => void;
  initialQuery?: string;
}) {
  const [text, setText] = useState(initialQuery),
    [path, setPath] = useState(""),
    [submitted, setSubmitted] = useState(!!initialQuery);
  const search = useWorkspacePages(
    ["workspace-search", text, path],
    (after, signal) =>
      unwrap<Schemas["http.WorkspaceSearchResp"]>(
        client.POST("/api/v1/workspace/search", {
          body: { query: text, path: path || undefined, after, limit: 100 },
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
    <section className="space-y-3">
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
      {submitted && search.error && (
        <LoadError resource="search" error={search.error} disabled={loading} onRetry={() => search.isFetchNextPageError ? search.fetchNextPage() : search.refresh()} />
      )}
      {items?.map((item) => {
        const displayPath = item.path?.replace(/\.(data|md)$/, "");
        const kindLabel = item.kind === "document" ? wt("Document") : item.kind === "table" ? wt("Table") : item.kind === "dashboard" ? wt("Dashboard") : item.kind === "row" ? wt("Row") : item.kind === "plugin" ? wt("Plugins") : item.kind;
        return <article key={item.reference} className="space-y-2 border-b py-3">
          <div className="flex flex-wrap items-baseline gap-2">
            <strong>{item.title}</strong>
            <span className="text-xs text-muted-foreground">{kindLabel}</span>
            {displayPath && <span className="break-all text-xs text-muted-foreground">{displayPath}</span>}
          </div>
          {item.hits.map((hit, i) => (
            <div key={i} className="text-sm">
              {hit.field && <span className="font-medium text-muted-foreground">{hit.field}</span>}
              <p>{hit.snippet}</p>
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
        </article>;
      })}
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
  const isIndexRoute = !search.has("receipt") && query === null && !search.has("nodeID") && !search.has("path");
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
  const location = useLocation(),
    nav = useNavigate();
  const navigate = (href: string) => {
    void nav({ href });
  };
  const params = new URLSearchParams(location.searchStr);
  for (const key of [...params.keys()])
    if (!["nodeID", "path", "view", "viewETag", "row", "field"].includes(key)) params.delete(key);
  const nodeID = params.get("nodeID") ?? "";
  const tableRowID = params.get("row") ?? undefined;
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
  const [tableRowTitle, setTableRowTitle] = useState("");
  const node = listing.node ?? (tableActiveCount > 0 ? listing.table : undefined);
  useRememberLibraryNode(node?.path && node.path !== "/" ? node : undefined);
  const nodeTitle = useWorkspaceTitle(node);
  const tableOpen = node?.kind === "table";
  const handoff = newTable && newTable.nodeID === node?.id ? newTable : undefined;
  const rowPage = tableOpen && !!tableRowID;
  const currentRowTitle = tableRowTitle || shellText("Row");
  const documentNode = listing.document;
  const dashboardNode = listing.dashboard;
  const loadedNodes = queryClient.getQueriesData({ queryKey: ["workspace-children"] }).flatMap(([, value]) => {
    const pages = (value as { pages?: WorkspaceNode[][] } | undefined)?.pages;
    return pages?.flat() ?? [];
  });
  const folder = node?.kind === "directory" ? node : undefined;
  const empty = listing.entries?.length === 0 && !listing.isFetching && !listing.error;
  const emptyLibrary = folder?.path === "/" && empty;
  const [copyError, setCopyError] = useState(false);
  const principal = useCachedPrincipal();
  const readOnlySession = Boolean(principal && !principal.admin);
  const { rename: renameNode, write: renameWrite } = useLibraryRename();
  const folderActions = !readOnlySession && folder && <div className={emptyLibrary ? "flex flex-wrap justify-center gap-2" : "flex flex-wrap gap-2"}>
    {(["Document", "Table", "Folder"] as const).map(kind => {
      const Icon = kind === "Document" ? FilePlus : kind === "Table" ? Table2 : FolderPlus;
      return <Button key={kind} icon={<Icon className={emptyLibrary ? "size-3.5" : undefined} />} variant="outline"
        className={cn(emptyLibrary && "gap-1.5 px-3.5 text-base leading-[1.45] shadow-none border-0 bg-transparent shadow-[inset_0_0_0_1px_var(--input)] hover:bg-hover hover:shadow-[inset_0_0_0_1px_var(--input)]")}
        onClick={() => createChild({ parent: folder, kind })}>{shellText(`New${kind}`)}</Button>;
    })}
  </div>;
  const open = (entry: WorkspaceNode) => navigate("/workspace?" + new URLSearchParams(entry.id ? { nodeID: entry.id } : { path: entry.path! }));
  const back = node?.path && node.path !== "/" ? { onClick: () => navigate(parentPath(node.path!) === "/" ? "/workspace" : "/workspace?" + new URLSearchParams({ path: parentPath(node.path!) })) } : undefined;
  const segments = node?.path?.split("/").filter(Boolean) ?? [];
  const folders = segments.slice(0, -1).map((name, index) => ({ name, path: "/" + segments.slice(0, index + 1).join("/") }));
  const openFolder = (folder: typeof folders[number]) => navigate("/workspace?" + new URLSearchParams({ path: folder.path }));
  const pageCrumbs: NonNullable<ComponentProps<typeof PageHeader>["crumbs"]> = [
    { label: shellText("ShellLibrary"), onClick: () => navigate("/workspace"), icon: <BookOpen aria-hidden className="size-3.5" /> },
    ...folders.map(folder => ({ label: folder.name, onClick: () => openFolder(folder), icon: <Folder aria-hidden className="size-3.5" /> })),
    ...(rowPage ? [{ label: nodeTitle, onClick: () => openTableRow() }] : []),
  ];
  const crumb = "app-no-drag flex h-[26px] min-w-0 items-center gap-1.5 rounded-control px-1.5";
  const crumbButton = cn(crumb, "hover:bg-hover hover:text-foreground");
  const leafHeading = rowPage || (!tableOpen && !documentNode && !dashboardNode);
  const leafTitle = rowPage ? currentRowTitle : nodeTitle;
  const breadcrumb = segments.length > 0 || rowPage ? <nav aria-label={shellText("ShellBreadcrumb")} className="flex min-w-0 items-center gap-0.5 text-sm leading-[1.45] text-muted-foreground">
    <span className="flex shrink-0 items-center gap-0.5">
      <button type="button" className={crumbButton} title={shellText("ShellLibrary")} onClick={() => navigate("/workspace")}><BookOpen aria-hidden className="size-3.5 shrink-0" /><span className="truncate">{shellText("ShellLibrary")}</span></button>
      <span aria-hidden className="text-faint">/</span>
    </span>
    {folders.map((folder, index) => {
      if (folders.length > 2 && index > 0 && index < folders.length - 1) return index === 1 && <span key={folder.path} className="flex shrink-0 items-center gap-0.5">
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" className="app-no-drag" aria-label={shellText("ShellParentFolders")}><Ellipsis /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="start">{folders.slice(1, -1).map(parent => <DropdownMenuItem key={parent.path} onSelect={() => openFolder(parent)}>{parent.name}</DropdownMenuItem>)}</DropdownMenuContent>
        </DropdownMenu><span aria-hidden className="text-faint">/</span>
      </span>;
      return <span key={folder.path} className="flex min-w-0 items-center gap-0.5">
        <button type="button" className={crumbButton} title={folder.name} onClick={() => openFolder(folder)}><Folder aria-hidden className="size-3.5 shrink-0" /><span className="truncate">{folder.name}</span></button><span aria-hidden className="text-faint">/</span>
      </span>;
    })}
    {rowPage && <><button type="button" className={crumbButton} title={nodeTitle} onClick={() => openTableRow()}><span className="truncate">{nodeTitle}</span></button><span aria-hidden className="text-faint">/</span></>}
    <span aria-current="page" className={cn(crumb, "text-foreground")} title={leafTitle}>
      {node?.kind === "directory" ? <Folder aria-hidden className="size-3.5 shrink-0" /> : node?.kind === "table" ? <Table2 aria-hidden className="size-3.5 shrink-0" /> : node?.kind === "dashboard" ? <LayoutDashboard aria-hidden className="size-3.5 shrink-0" /> : <FileText aria-hidden className="size-3.5 shrink-0" />}
      {leafHeading ? <h1 className="truncate text-sm font-semibold">{leafTitle}</h1> : <span className="truncate font-medium">{leafTitle}</span>}
    </span>
  </nav> : undefined;
  const pageActions: NonNullable<ComponentProps<typeof PageHeader>["more"]> = node?.id
    ? readOnlySession
      ? [
          { label: shellText("CopyLink"), icon: LinkIcon, onClick: () => void copyTextToClipboard(`${window.location.origin}/workspace?${new URLSearchParams({ nodeID: node.id! })}`).catch(() => setCopyError(true)) },
        ]
      : [
          { label: shellText("MoveTo"), icon: Move, onClick: () => requestAction({ op: "move", node }) },
          { label: shellText("CopyLink"), icon: LinkIcon, onClick: () => void copyTextToClipboard(`${window.location.origin}/workspace?${new URLSearchParams({ nodeID: node.id! })}`).catch(() => setCopyError(true)) },
          { label: shellText("DeleteEllipsis"), icon: Trash2, destructive: true, separatorBefore: true, onClick: () => requestAction({ op: "delete", node }) },
        ]
    : [];
  const rename = !readOnlySession && node && !folder && !rowPage ? async (name: string) => (await renameNode(node, name)).error : undefined;
  const renamePhase = renameWrite.state.phase;
  const saveStatus = (body?: React.ReactNode) => <span className="text-sm text-faint" aria-live="polite">{renamePhase === "sending" || renamePhase === "checking" ? shellText("Sending") : renamePhase === "unknown" ? shellText("Failed") : body}</span>;
  return (
    <Page width={tableOpen || documentNode || dashboardNode ? "workspace" : undefined} className={tableOpen ? "h-full grid-rows-[minmax(0,1fr)] gap-0 px-0 py-0 docked:py-0" : documentNode || dashboardNode ? "gap-0 px-0 py-0 docked:py-0" : emptyLibrary ? "gap-0 py-0 docked:py-0" : undefined}>
      {!tableOpen && !documentNode && !dashboardNode && <PageHeader compact title={nodeTitle} breadcrumb={emptyLibrary ? <span className="flex items-center gap-1.5 px-1.5 text-sm"><FolderKanban aria-hidden className="size-3.5 shrink-0" /><h1 className="truncate text-sm font-semibold">{nodeTitle}</h1></span> : breadcrumb} back={back}
        more={folder?.path !== "/" ? pageActions : []} hideTitle={emptyLibrary} />}
      <div className={tableOpen ? "relative flex min-h-0 min-w-0 flex-col overflow-hidden" : "min-w-0"}>
              {listing.isFetching && !node && <p role="status">{wt("Loading")}</p>}
              {folder && (
                <>
                  {!emptyLibrary && folderActions}
                  {listing.entries?.map((entry) => (
                    <div
                      key={entry.id ?? entry.path}
                      className="flex min-w-0 items-center gap-3 border-b py-2"
                    >
                      <Button className="min-w-0 flex-1 justify-start" variant="ghost" onClick={() => open(entry)}>
                        {entry.kind === "directory" ? <Folder /> : entry.kind === "table" ? <Table2 /> : entry.kind === "dashboard" ? <LayoutDashboard /> : <FileText />}
                        <span className="truncate">{libraryName(entry)}</span>
                      </Button>
                      <span className="text-sm text-muted-foreground">{shellText(entry.kind === "directory" ? "Folder" : entry.kind === "table" ? "Table" : entry.kind === "dashboard" ? "Dashboard" : "Document")}</span>
                    </div>
                  ))}
                  {emptyLibrary ? <div className="mx-auto mt-[18vh] max-w-[460px] text-center">
                    <div className="mx-auto mb-4 grid size-12 place-items-center rounded-dialog bg-muted text-muted-foreground"><BookOpen aria-hidden className="size-5" /></div>
                    <h2 className="mb-1.5 text-lg leading-[1.45] font-semibold">{shellText("LibraryEmpty")}</h2>
                    <p className="mb-[18px] leading-[1.45] text-muted-foreground">{shellText("LibraryEmptyDescription")}</p>
                    {folderActions}
                  </div> : empty && <p className="py-4 text-sm text-muted-foreground">{shellText("ThisFolderEmpty")}</p>}
                  {listing.hasNextPage && (
                    <Button
                      disabled={listing.isFetching}
                      onClick={() => void listing.fetchNextPage()}
                    >
                      {wt("More")}
                    </Button>
                  )}
                </>
              )}
              {documentNode && (
                <DocumentEditor
                  key={documentNode.id ?? documentNode.path}
                  initial={documentNode}
                  loadedNodes={loadedNodes}
                  unavailable={!listing.node}
                  read={listing.documentRead}
                  leave={draft}
                  renderHeader={({ status, more }) => <PageHeader compact title={nodeTitle}
                    crumbs={pageCrumbs} status={saveStatus(status)} more={[...pageActions.slice(0, 2), ...(more ?? []).map((action, index) => ({ ...action, separatorBefore: index === 0 })), ...pageActions.slice(2)]}
                    onTitleRename={rename} />}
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
              {node?.kind === "table" && <>
                <PageHeader key={node.id} compact title={rowPage ? currentRowTitle : nodeTitle} crumbs={pageCrumbs} status={saveStatus(tablePendingCount ? <span className="inline-flex items-center gap-1 text-destructive"><CircleAlert aria-hidden className="size-3.5" />{shellText("Failed")}</span> : shellText(tableActiveCount ? "Sending" : "Saved"))} more={pageActions} onTitleRename={rowPage ? undefined : rename} />
                {(!handoff || handoff.ready) && <TableCoreGrid key={node.id} node={node} editNewTable={handoff?.ready} viewID={params.get("view") ?? undefined} viewETag={params.get("viewETag") ?? undefined} rowID={tableRowID} fieldPath={params.get("field") ?? undefined} onRowTitleChange={setTableRowTitle} onPendingChange={tablePendingChange} onViewChange={id => { const query = new URLSearchParams(params); query.set("view", id); query.delete("viewETag"); navigate("/workspace?" + query); }} closeRow={openTableRow} openRow={openTableRow} />}
              </>}
        {copyError && <p role="alert" className="px-4 text-sm text-destructive">{shellText("CopyPageLinkFailed")}</p>}
        {renameWrite.state.phase === "unknown" && <WriteView write={renameWrite} />}
        {listing.error instanceof ApiError && (nodeID || params.has("path")) && !listing.node && object(listing.error.data).code === "not_found" ? <EmptyState title={shellText("ThisPageDeleted")} action={<Button variant="outline" onClick={() => navigate("/workspace")}>{shellText("BackToLibrary")}</Button>} /> : listing.error && (
          <LoadError resource="directory" error={listing.error} disabled={listing.isFetching} onRetry={() => listing.isFetchNextPageError ? listing.fetchNextPage() : listing.refetch()}>
          </LoadError>
        )}
      </div>
    </Page>
  );
}
