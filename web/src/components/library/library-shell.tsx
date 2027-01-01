import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useNavigate, useRouterState } from "@tanstack/react-router";
import { Clock, FileText, Folder, FolderOpen, HardDrive, Layers, Paperclip, Search, Table2, Upload, X } from "lucide-react";
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { RegisterSubnavToggleContext } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { CreateLibraryChild, LibraryNewTable, RequestLibraryAction, type LibraryAction, type LibraryCreation } from "@/components/library/library-tree";
import { nodeTagColorClass } from "@/components/library/node-tag-popover";
import { useLibraryWrite, LibraryPending, WriteView } from "@/components/library/write";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { channelLabel, useChannels } from "@/lib/channels";
import { isPrimaryModifier } from "@/lib/platform";
import { cn } from "@/lib/utils";
import { basename, libraryName, moveTarget, moveLibraryNode, observedNode, parentPath, readNode, requestID, type Receipt, type LibraryNode } from "@/lib/library";
import { parseLibraryTagSearch, readAllLibraryDirectories, readLibraryNodes, useDebouncedValue, useLibrarySummary, libraryKeys, type LibraryNodeMatch } from "@/lib/library-listing";
import { LIBRARY_DRAG_MIME, readDraggedLibraryNode, setDraggedLibraryNode, usePinnedFolders } from "@/lib/library-pins";
import { filesText } from "@/locales/files";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shellText, libraryNoticeText, wt, type LibraryNotice, type libraryEnglish } from "@/locales/library";
import { LocalizedError } from "@/locales/localized-error";

export const LIBRARY_SUBNAV_WIDTH = 228;
const sidebarStorageKey = "morning-library-sidebar-open";
const railFoldersOpenKey = "morning-library-rail-folders-open";
const subnavMediaQuery = "(min-width: 960px)";
const isSubnavDocked = () => typeof window !== "undefined" && (window.matchMedia?.(subnavMediaQuery).matches ?? true);

function subscribeSubnavDocked(update: () => void) {
  const media = typeof window !== "undefined" ? window.matchMedia?.(subnavMediaQuery) : undefined;
  media?.addEventListener("change", update);
  return () => media?.removeEventListener("change", update);
}

function readInitialOpen() {
  try {
    const stored = localStorage.getItem(sidebarStorageKey);
    if (stored === "false") return false;
  } catch {
    return true;
  }
  return true;
}

function writeStoredOpen(open: boolean) {
  try {
    localStorage.setItem(sidebarStorageKey, String(open));
  } catch {
    return;
  }
}

function readOpenFolders(): Set<string> {
  try {
    const raw = localStorage.getItem(railFoldersOpenKey);
    if (!raw) return new Set();
    const parsed: unknown = JSON.parse(raw);
    if (Array.isArray(parsed)) return new Set(parsed.filter((item): item is string => typeof item === "string"));
  } catch {
    return new Set();
  }
  return new Set();
}

function writeOpenFolders(open: Set<string>) {
  try {
    localStorage.setItem(railFoldersOpenKey, JSON.stringify([...open]));
  } catch {
    return;
  }
}

function patchWrite(id: string, section: string) {
  return unwrap<Receipt>(client.POST("/api/v1/library/files/apply-patch", {
    body: `*** Begin Patch\n*** Request ID: ${id}\n${section}\n*** End Patch\n`,
    headers: { "Content-Type": "text/plain" },
    bodySerializer: body => body,
  }));
}

async function readForWrite(entry: LibraryNode) {
  const node = await observedNode(entry);
  if (!node.etag) throw new Error(shellText("ReadMismatch"));
  return node;
}

export type LibraryMoveHandler = (source: LibraryNode, destinationDir: LibraryNode) => Promise<void>;
export const LibraryMoveNodeContext = createContext<LibraryMoveHandler>(async () => {});
export const LibraryLeafModeContext = createContext<(leaf: boolean) => void>(() => {});

/** useLibraryLeafMode reports whether a leaf document, table, or dashboard is currently open. */
export function useLibraryLeafMode(leaf: boolean) {
  const setLeafMode = useContext(LibraryLeafModeContext);
  useEffect(() => {
    setLeafMode(leaf);
    return () => setLeafMode(false);
  }, [leaf, setLeafMode]);
}

type ActiveDialogAction = {
  op: "move" | "delete";
  node: LibraryNode;
  parent?: LibraryNode;
  impact?: Schemas["http.TableImpactResp"];
  references?: { label: string; tableName: string; nodeID: string }[];
  subtree?: Schemas["http.LibrarySubtreePreviewResp"];
  blocked?: boolean;
};

type PendingWrite =
  | { kind: "Document" | "Table" | "Folder"; path: string; parent?: LibraryNode; number: number }
  | { kind: "move"; path: string; parentPath?: string; movedID?: string; oldParentID?: string; targetLabel?: string }
  | { kind: "delete"; path: string; parentPath?: string };

/**
 * LibraryShell renders the unified 228px Library subnav rail below the 44px PageHeader:
 * - Segment 1: Views & types (All items, Recent, Documents, Tables, Files & attachments)
 * - Segment 2: Pinned folders (12px indent + 1px vertical guide lines, folders only, HTML5 drop targets)
 * - Auto-collapses on wide screens when viewing a specific document/table/dashboard so docs reach 896px.
 */
export function LibraryShell() {
  useLocale();
  const { user, isAdmin } = useSession();
  const canReadLibrary = isAdmin || Boolean(user?.libraryRead);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const registerSubnav = useContext(RegisterSubnavToggleContext);
  const libraryWrite = useContext(LibraryPending);
  const libraryWriteRef = useRef(libraryWrite);
  libraryWriteRef.current = libraryWrite;
  const subnavDocked = useSyncExternalStore(subscribeSubnavDocked, isSubnavDocked);
  const [browseDockedOpen, setBrowseDockedOpen] = useState(readInitialOpen);
  const [leafMode, setLeafMode] = useState(false);
  const [dockedOpen, setDockedOpen] = useState(readInitialOpen);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const drawerRef = useRef<HTMLElement>(null);
  const [tableRename, setTableRename] = useState<React.ContextType<typeof LibraryNewTable>>();
  const [openFolders, setOpenFolders] = useState<Set<string>>(readOpenFolders);
  const [dropTargetID, setDropTargetID] = useState<string>();
  const { pinnedIDs } = usePinnedFolders();

  const [action, setAction] = useState<ActiveDialogAction>();
  const [moveQuery, setMoveQuery] = useState("");
  const [errorNotice, setErrorNotice] = useState<LibraryNotice>();
  const [busy, setBusy] = useState(false);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const pendingCancelFocus = useRef(false);
  const [cancelFocusTick, setCancelFocusTick] = useState(0);
  const requestCancelFocus = () => {
    pendingCancelFocus.current = true;
    setCancelFocusTick(count => count + 1);
  };
  const actionReadSeq = useRef(0);
  const operationRef = useRef<PendingWrite | undefined>(undefined);
  const libraryPending = libraryWrite.blocked();

  const location = useRouterState({ select: state => state.location });
  const pathname = location.pathname;
  const libraryParams = new URLSearchParams(location.searchStr);
  const activeViewParam = libraryParams.get("view") ?? "";
  const activeTags = useMemo(
    () => parseLibraryTagSearch(location.searchStr, location.search),
    [location.searchStr, location.search],
  );
  const activeFileSource = pathname === "/uploads" ? (libraryParams.get("source") ?? "") : "";
  const activeFileOriginChannel = pathname === "/uploads" ? (libraryParams.get("originChannelID") ?? "") : "";
  const activeNodeID = pathname === "/library" ? (libraryParams.get("nodeID") ?? undefined) : undefined;
  const activePath = pathname === "/library" ? (libraryParams.get("path") ?? undefined) : undefined;
  const isSearchPage = pathname === "/library" && libraryParams.has("search");

  const reportLeafMode = useCallback((leaf: boolean) => {
    setLeafMode(leaf);
  }, []);

  const prevLeafMode = useRef(leafMode);
  useEffect(() => {
    if (prevLeafMode.current === leafMode) return;
    prevLeafMode.current = leafMode;
    if (!subnavDocked) return;
    if (leafMode) {
      setDockedOpen(false);
    } else {
      setDockedOpen(browseDockedOpen);
    }
  }, [leafMode, subnavDocked, browseDockedOpen]);

  useEffect(() => {
    if (pathname !== "/library") {
      setLeafMode(false);
    }
  }, [pathname]);

  const invalidateAllLibrary = useCallback((paths?: (string | undefined)[]) => {
    if (paths) {
      for (const p of new Set(paths)) {
        if (p) void queryClient.invalidateQueries({ queryKey: libraryKeys.childrenPath(p) });
      }
    } else {
      void queryClient.invalidateQueries({ queryKey: libraryKeys.childrenPrefix() });
    }
    void queryClient.invalidateQueries({ queryKey: libraryKeys.nodesPrefix() });
    void queryClient.invalidateQueries({ queryKey: libraryKeys.summary() });
    void queryClient.invalidateQueries({ queryKey: libraryKeys.nodePrefix() });
    void queryClient.invalidateQueries({ queryKey: libraryKeys.quickOpenPrefix() });
  }, [queryClient]);

  const refreshLibrary = useCallback(() => {
    if (!canReadLibrary) return;
    invalidateAllLibrary();
  }, [canReadLibrary, invalidateAllLibrary]);

  const previousPathname = useRef(pathname);
  useEffect(() => {
    if (previousPathname.current === pathname) return;
    previousPathname.current = pathname;
    refreshLibrary();
  }, [pathname, refreshLibrary]);

  useEffect(() => {
    if (!canReadLibrary) return;
    const onVisible = () => {
      if (document.visibilityState === "visible") refreshLibrary();
    };
    const onFocus = () => refreshLibrary();
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", onFocus);
    return () => {
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", onFocus);
    };
  }, [canReadLibrary, refreshLibrary]);

  const summaryQuery = useLibrarySummary(canReadLibrary);
  const channelsQuery = useChannels();

  const railDirectoriesQuery = useQuery({
    queryKey: libraryKeys.railDirectories(),
    queryFn: ({ signal }) => readAllLibraryDirectories(signal),
    enabled: canReadLibrary,
    staleTime: 10_000,
    retry: false,
  });

  const counts = useMemo((): { all?: string; document?: string; table?: string } => {
    if (!summaryQuery.data?.counts) {
      return {};
    }
    return {
      all: String(summaryQuery.data.counts.all),
      document: String(summaryQuery.data.counts.document),
      table: String(summaryQuery.data.counts.table),
    };
  }, [summaryQuery.data?.counts]);

  const summaryTags = summaryQuery.data?.tags ?? [];

  const loadedDirectories = useMemo(
    () =>
      (Array.isArray(railDirectoriesQuery.data) ? railDirectoriesQuery.data : [])
        .filter((node) => node.kind === "directory")
        .sort((a, b) => a.name.localeCompare(b.name)),
    [railDirectoriesQuery.data],
  );

  const missingPinnedIDs = useMemo(() => {
    const loadedIDs = new Set(loadedDirectories.map((dir) => dir.nodeID));
    return pinnedIDs.filter((id) => !loadedIDs.has(id));
  }, [pinnedIDs, loadedDirectories]);

  const pinnedResolveQuery = useQuery({
    queryKey: libraryKeys.pinnedFolders(missingPinnedIDs),
    queryFn: async ({ signal }): Promise<LibraryNodeMatch[]> => {
      const resolved = await Promise.all(
        missingPinnedIDs.map(async (id): Promise<LibraryNodeMatch | undefined> => {
          try {
            const node = await readNode({ nodeID: id }, signal);
            if (node.kind !== "directory" || !node.id || !node.path) return undefined;
            return {
              nodeID: node.id,
              path: node.path,
              kind: "directory",
              name: libraryName(node),
              description: node.description ?? "",
              tags: node.tags ?? [],
              updatedAt: node.updatedAt ?? "",
              itemCount: node.itemCount,
            };
          } catch {
            return undefined;
          }
        }),
      );
      return resolved.filter((item): item is LibraryNodeMatch => item !== undefined);
    },
    enabled: canReadLibrary && missingPinnedIDs.length > 0 && !railDirectoriesQuery.isLoading,
    staleTime: 10_000,
    retry: false,
  });

  const directories = useMemo(() => {
    const extra = pinnedResolveQuery.data ?? [];
    if (extra.length === 0) return loadedDirectories;
    const byID = new Map<string, LibraryNodeMatch>();
    for (const dir of loadedDirectories) byID.set(dir.nodeID, dir);
    for (const dir of extra) {
      if (!byID.has(dir.nodeID)) byID.set(dir.nodeID, dir);
    }
    return [...byID.values()].sort((a, b) => a.name.localeCompare(b.name));
  }, [loadedDirectories, pinnedResolveQuery.data]);

  const debouncedMoveQuery = useDebouncedValue(moveQuery.trim(), 150);
  const moveSearchQuery = useQuery({
    queryKey: libraryKeys.moveFolders(debouncedMoveQuery),
    queryFn: ({ signal }) =>
      readLibraryNodes({ kind: "directory", nameContains: debouncedMoveQuery, sort: "name_asc", limit: 100 }, signal),
    enabled: canReadLibrary && action?.op === "move" && debouncedMoveQuery.length > 0,
    staleTime: 5_000,
    retry: false,
  });

  const dirByID = useMemo(() => {
    const map = new Map<string, LibraryNodeMatch>();
    for (const dir of directories) map.set(dir.nodeID, dir);
    return map;
  }, [directories]);

  const dirChildrenMap = useMemo(() => {
    const map = new Map<string, LibraryNodeMatch[]>();
    for (const dir of directories) {
      const parent = dir.parentID ?? "";
      const list = map.get(parent);
      if (list) list.push(dir);
      else map.set(parent, [dir]);
    }
    return map;
  }, [directories]);

  const railRoots = useMemo(() => {
    const pinned = pinnedIDs
      .map((id) => dirByID.get(id))
      .filter((dir): dir is LibraryNodeMatch => Boolean(dir));
    if (pinned.length > 0) return pinned;
    return directories.filter((dir) => parentPath(dir.path) === "/");
  }, [pinnedIDs, dirByID, directories]);

  const visibleFolderRows = useMemo(() => {
    const rows: Array<{ dir: LibraryNodeMatch; depth: number; hasChildren: boolean; isOpen: boolean }> = [];
    const visited = new Set<string>();
    const walk = (dir: LibraryNodeMatch, depth: number) => {
      if (visited.has(dir.nodeID)) return;
      visited.add(dir.nodeID);
      const kids = dirChildrenMap.get(dir.nodeID) ?? [];
      const isOpen = openFolders.has(dir.nodeID);
      rows.push({ dir, depth, hasChildren: kids.length > 0, isOpen });
      if (isOpen) {
        for (const child of kids) walk(child, depth + 1);
      }
    };
    for (const rootDir of railRoots) walk(rootDir, 0);
    return rows;
  }, [railRoots, dirChildrenMap, openFolders]);

  const toggleFolderOpen = useCallback((id: string, forceOpen?: boolean) => {
    setOpenFolders((current) => {
      const next = new Set(current);
      if (forceOpen === true) next.add(id);
      else if (forceOpen === false) next.delete(id);
      else if (next.has(id)) next.delete(id);
      else next.add(id);
      writeOpenFolders(next);
      return next;
    });
  }, []);

  useEffect(() => {
    if (!drawerOpen || libraryPending) return;
    const wide = window.matchMedia(subnavMediaQuery);
    const dock = () => { if (wide.matches) setDrawerOpen(false); };
    wide.addEventListener("change", dock);
    return () => wide.removeEventListener("change", dock);
  }, [drawerOpen, libraryPending]);

  useEffect(() => {
    if (!drawerOpen) return;
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      if (libraryWrite.blocked()) return;
      const hasOverlay = Array.from(
        document.querySelectorAll('[data-state="open"][role="menu"], [role="alertdialog"], [role="dialog"]'),
      ).some((el) => el !== drawerRef.current);
      if (hasOverlay) return;
      setDrawerOpen(false);
    };
    window.addEventListener("keydown", onEscape);
    return () => window.removeEventListener("keydown", onEscape);
  }, [drawerOpen, libraryWrite]);

  const toggleSubnav = useCallback(() => {
    const wide = window.matchMedia(subnavMediaQuery).matches;
    if (libraryPending) return;
    if (wide) {
      setDockedOpen((current) => {
        const next = !current;
        if (!leafMode) {
          setBrowseDockedOpen(next);
          writeStoredOpen(next);
        }
        return next;
      });
    } else {
      setDrawerOpen((current) => !current);
    }
  }, [libraryPending, leafMode]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (!isPrimaryModifier(event) || !event.shiftKey || event.altKey || event.isComposing) return;
      if (event.code !== "Backslash" && event.key !== "\\" && event.key !== "|") return;
      event.preventDefault();
      toggleSubnav();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [toggleSubnav]);

  const closeDrawer = useCallback(() => {
    if (!libraryWriteRef.current.blocked()) setDrawerOpen(false);
  }, []);

  const subnavControl = useMemo(() => ({
    label: () => shellText("ShellToggleLibrary"),
    open: subnavDocked ? dockedOpen : drawerOpen,
    toggle: toggleSubnav,
    closeDrawer,
  }), [subnavDocked, dockedOpen, drawerOpen, toggleSubnav, closeDrawer]);

  useEffect(() => {
    registerSubnav(subnavControl);
    return () => registerSubnav(undefined);
  }, [registerSubnav, subnavControl]);

  const setError = (value: LibraryNotice | "") => setErrorNotice(value || undefined);
  const error = libraryNoticeText(errorNotice);
  const fail = useCallback((reason: unknown) => {
    const problem = reason && typeof reason === "object" ? ("data" in reason ? reason.data : reason) as { code?: string; message?: string } : undefined;
    setError(
      reason instanceof LocalizedError
        ? { key: reason.code as keyof typeof libraryEnglish }
        : problem?.code === "key_conflict"
          ? { key: "NameTaken" }
          : { message: problem?.message || errorMessage(reason) },
    );
  }, []);

  const tablePreview = async (node: LibraryNode) => {
    const definition = node.definition;
    if (!node.id || !definition?.definitionETag || !definition.tableETag) throw new Error(shellText("CountUnavailable"));
    const impact = await unwrap<Schemas["http.TableImpactResp"]>(client.DELETE("/api/v1/library/tables/{id}", {
      params: { path: { id: node.id }, query: { expectedPath: node.path!, ifDefinitionETag: definition.definitionETag, ifTableMatch: definition.tableETag, preview: true } },
    }));
    if (!Number.isSafeInteger(impact?.counts?.rows) || impact.counts.rows < 0 || !Array.isArray(impact.dependents) || !Array.isArray(impact.blockers)) {
      throw new Error(shellText("CountUnavailable"));
    }
    if (impact.kind !== "preview" || impact.action !== "dropTable" || impact.tableID !== node.id || impact.path !== node.path || impact.definitionETag !== definition.definitionETag || impact.tableETag !== definition.tableETag) {
      throw new Error(shellText("ReviewTableAgain"));
    }
    const references = await Promise.all([...new Set(impact.dependents.map(d => d.tableID))].map(async nodeID => {
      const source = await readNode({ nodeID });
      const names = source.definition?.fields?.filter(f => impact.dependents.some(l => l.tableID === nodeID && l.fieldID === f.id)).map(f => f.name);
      const tableName = libraryName(source);
      return { label: names?.length ? `${tableName} › ${names.join(", ")}` : tableName, tableName, nodeID };
    }));
    return { impact, references };
  };

  const observeAction = useCallback(async (op: "move" | "delete", entry: LibraryNode): Promise<ActiveDialogAction> => {
    if (op === "delete" && entry.kind === "directory") {
      if (!entry.id || !entry.path) throw new Error(shellText("CountUnavailable"));
      const subtree = await unwrap<Schemas["http.LibrarySubtreePreviewResp"]>(client.DELETE("/api/v1/library/files/subtree", {
        params: { query: { nodeID: entry.id, expectedPath: entry.path, preview: true } },
      }));
      if (subtree?.kind !== "preview" || subtree.nodeID !== entry.id || subtree.path !== entry.path || !subtree.etag || !Number.isSafeInteger(subtree.count) || subtree.count < 1 || !Array.isArray(subtree.samples) || subtree.samples.length !== Math.min(5, subtree.count - 1)) {
        throw new Error(shellText("CountUnavailable"));
      }
      return { op, node: entry, subtree };
    }
    const node = await readForWrite(entry);
    if (op === "delete" && node.kind === "table") return { op, node, ...(await tablePreview(node)) };
    return { op, node };
  }, []);

  const createRef = useRef<(parent: LibraryNode | undefined, kind: LibraryCreation["kind"], number?: number) => Promise<void>>(async () => {});

  const write = useLibraryWrite((receipt, problem) => {
    const current = operationRef.current;
    if (receipt?.status === "committed" && current) {
      operationRef.current = undefined;
      setError("");
      invalidateAllLibrary();
      if ("number" in current) {
        const expectedAction = current.kind === "Table" ? "createTable" : current.kind === "Folder" ? "mkdir" : "add";
        const created = receipt.items?.find(item => item.action === expectedAction && item.status === "applied");
        if (!created?.nodeID || (current.kind === "Table" && (!created.defaultViewID || !created.defaultViewETag))) {
          setError({ key: "CreationReceiptMissing" });
        } else {
          void readNode({ nodeID: created.nodeID }).then(async node => {
            if (current.kind === "Table") {
              setTableRename({ nodeID: node.id!, ready: true });
              await navigate({
                href: "/library?" + new URLSearchParams({ nodeID: node.id!, view: created.defaultViewID!, viewETag: created.defaultViewETag! }),
                state: { newTableID: node.id },
              });
            } else if (current.kind === "Document") {
              await navigate({ href: "/library?" + new URLSearchParams({ nodeID: node.id! }) });
            } else if (current.kind === "Folder") {
              await navigate({ href: "/library?" + new URLSearchParams({ nodeID: node.id! }) });
            }
          }).catch(fail);
        }
      }
      if (["move", "delete"].includes(current.kind)) {
        setAction(undefined);
        if (current.kind === "move" && current.targetLabel) {
          const movedID = current.movedID;
          const oldParentID = current.oldParentID;
          toast.success(
            formatMessage(shellText("LibraryMovedTo"), { target: current.targetLabel }),
            movedID && oldParentID
              ? {
                  action: {
                    label: shellText("LibraryUndo"),
                    onClick: () => {
                      void (async () => {
                        try {
                          const latest = await readNode({ nodeID: movedID });
                          const back = await readNode({ nodeID: oldParentID });
                          if (!latest.etag) return;
                          const undoReceipt = await moveLibraryNode(latest, back, basename(latest.path!), requestID())();
                          if (undoReceipt.status === "committed") invalidateAllLibrary();
                          else toast.error(undoReceipt.error?.message || shellText("WriteFailed"));
                        } catch (err) {
                          toast.error(errorMessage(err));
                        }
                      })();
                    },
                  },
                }
              : undefined,
          );
        }
        if (current.kind === "delete" && activePath === current.path) {
          const back = parentPath(current.path);
          void navigate({ href: back === "/" ? "/library" : "/library?" + new URLSearchParams({ path: back }) });
        }
      }
      write.dismiss();
    } else if (current) {
      if (problem?.code === "key_conflict" && "number" in current) {
        void createRef.current(current.parent, current.kind, current.number + 1);
        return;
      }
      if (current.kind === "delete" && action?.subtree && problem?.subtreeReference) {
        setError("");
        setAction({ ...action, subtree: { ...action.subtree, blocker: problem.subtreeReference } });
        requestCancelFocus();
        return;
      }
      fail(problem ?? new Error(shellText("WriteFailed")));
      if (action && (["not_found", "path_conflict"].includes(problem?.code ?? "") || (action.op === "move" && problem?.code === "etag_conflict"))) {
        setAction({ ...action, blocked: true });
        invalidateAllLibrary();
      }
      if (current.kind === "delete" && action && ["etag_conflict", "schema_changed", "reference_in_use"].includes(problem?.code ?? "")) {
        const attempt = ++actionReadSeq.current;
        setAction({ ...action, blocked: true });
        void observeAction("delete", action.node).then(next => {
          if (attempt !== actionReadSeq.current) return;
          setAction(next);
          setError(next.subtree?.blocker ? "" : { key: next.subtree ? "SubtreeChangedWhileConfirming" : "ChangedWhileConfirming" });
          requestCancelFocus();
        }).catch(reason => { if (attempt === actionReadSeq.current) fail(reason); });
      }
    }
  });
  useEffect(() => {
    if (!action) {
      pendingCancelFocus.current = false;
      return;
    }
    if (!pendingCancelFocus.current || busy || write.blocked) return;
    pendingCancelFocus.current = false;
    cancelRef.current?.focus();
  }, [cancelFocusTick, action, busy, write.blocked]);

  const sendWrite = useCallback((details: PendingWrite, build: (id: string) => () => Promise<Receipt>) => write.begin(id => {
    operationRef.current = details;
    return build(id);
  }), [write]);

  const create = useCallback(async (parent: LibraryNode | undefined, kind: LibraryCreation["kind"], number = 1) => {
    if (number === 1 && write.blocked) return;
    const p = parent?.path ?? "/";
    try {
      if (parent && p !== "/") {
        await observedNode(parent);
      }
      const name = shellText("Untitled") + (number > 1 ? ` ${number}` : "");
      const target = `${p === "/" ? "" : p}/${name}`;
      setError("");
      if (kind === "Table") {
        await sendWrite({ kind, path: target, parent, number }, id => () => unwrap<Receipt>(client.POST("/api/v1/library/tables", {
          body: { requestID: id, path: target, fields: [{ name: shellText("Name"), kind: "text", primary: true }] },
        })));
      } else {
        await sendWrite({ kind, path: target, parent, number }, id => () => patchWrite(id, `*** Add ${kind === "Folder" ? "Directory" : "File"}: ${target}`));
      }
    } catch (reason) {
      fail(reason);
    }
  }, [write.blocked, sendWrite, fail]);

  createRef.current = create;

  const createLibraryChild = useCallback((request: LibraryCreation) => {
    if (libraryWrite.blocked()) return;
    void create(request.parent, request.kind);
  }, [libraryWrite, create]);

  const requestAction = useCallback((request: LibraryAction) => {
    if (libraryWrite.blocked() || busy || write.blocked) return;
    const attempt = ++actionReadSeq.current;
    setBusy(true);
    setError("");
    setMoveQuery("");
    void observeAction(request.op, request.node).then(observed => {
      if (attempt !== actionReadSeq.current) return;
      setAction(observed);
    }).catch(reason => {
      if (attempt === actionReadSeq.current) toast.error(errorMessage(reason));
    }).finally(() => {
      if (attempt === actionReadSeq.current) setBusy(false);
    });
  }, [libraryWrite, busy, write.blocked, observeAction]);

  const moveNodeWithUndo = useCallback<LibraryMoveHandler>(async (source, destinationDir) => {
    if (!isAdmin || libraryWrite.blocked() || !source.path || !destinationDir.path) return;
    if (!moveTarget(source, destinationDir)) return;
    const oldParentPath = parentPath(source.path);
    const destLabel = destinationDir.path === "/" ? shellText("ShellLibrary") : libraryName(destinationDir);
    try {
      const [freshSource, freshDest, freshOldParent] = await Promise.all([
        readForWrite(source),
        destinationDir.id ? observedNode(destinationDir) : readNode({ path: destinationDir.path }),
        readNode({ path: oldParentPath }),
      ]);
      const name = basename(freshSource.path!);
      const receipt = await moveLibraryNode(freshSource, freshDest, name, requestID())();
      if (receipt.status !== "committed") {
        toast.error(receipt.error?.message || shellText("WriteFailed"));
        return;
      }
      invalidateAllLibrary();
      toast.success(formatMessage(shellText("LibraryMovedTo"), { target: destLabel }), {
        action: {
          label: shellText("LibraryUndo"),
          onClick: () => {
            void (async () => {
              try {
                const movedNode = await readNode({ nodeID: freshSource.id! });
                const backParent = await readNode({ nodeID: freshOldParent.id! });
                if (!movedNode.etag) return;
                const undoReceipt = await moveLibraryNode(movedNode, backParent, basename(movedNode.path!), requestID())();
                if (undoReceipt.status === "committed") {
                  invalidateAllLibrary();
                } else {
                  toast.error(undoReceipt.error?.message || shellText("WriteFailed"));
                }
              } catch (err) {
                toast.error(errorMessage(err));
              }
            })();
          },
        },
      });
    } catch (reason) {
      toast.error(errorMessage(reason));
    }
  }, [isAdmin, libraryWrite, invalidateAllLibrary]);

  const closeAction = () => {
    actionReadSeq.current++;
    setAction(undefined);
    setMoveQuery("");
    setError("");
    write.dismiss();
  };

  const performDialogAction = async () => {
    if (!action || busy || write.blocked || action.blocked) return;
    setBusy(true);
    setError("");
    try {
      if (action.op === "move") {
        const dest = action.parent;
        if (!dest?.path || !moveTarget(action.node, dest)) return;
        const resolvedDest = dest.id ? await observedNode(dest) : await readNode({ path: dest.path });
        const targetLabel = resolvedDest.path === "/" ? shellText("ShellLibrary") : libraryName(resolvedDest);
        const oldParentPath = parentPath(action.node.path!);
        const oldParent = await readNode({ path: oldParentPath }).catch(() => undefined);
        await sendWrite(
          {
            kind: "move",
            path: action.node.path!,
            parentPath: resolvedDest.path,
            movedID: action.node.id,
            oldParentID: oldParent?.id,
            targetLabel,
          },
          id => moveLibraryNode(action.node, resolvedDest, basename(action.node.path!), id),
        );
        return;
      }
      if (action.subtree) {
        const preview = action.subtree;
        if (preview.blocker) return;
        await sendWrite({ kind: "delete", path: preview.path }, id => () => unwrap<Receipt>(client.DELETE("/api/v1/library/files/subtree", {
          params: {
            query: { nodeID: preview.nodeID, expectedPath: preview.path, ifMatch: preview.etag },
            header: { "Idempotency-Key": id },
          },
        })));
        return;
      }
      if (action.node.kind === "table") {
        const def = action.node.definition;
        if (!action.node.id || !def?.definitionETag || !def.tableETag) return;
        await sendWrite({ kind: "delete", path: action.node.path! }, id => () => unwrap<Receipt>(client.DELETE("/api/v1/library/tables/{id}", {
          params: {
            path: { id: action.node.id! },
            query: { expectedPath: action.node.path!, ifDefinitionETag: def.definitionETag, ifTableMatch: def.tableETag },
            header: { "Idempotency-Key": id },
          },
        })));
        return;
      }
      const header = action.node.kind === "directory" ? "*** Delete Directory: " : "*** Delete File: ";
      await sendWrite({ kind: "delete", path: action.node.path! }, id => () => patchWrite(id, `${header}${action.node.path}\n*** If Match: ${action.node.etag}`));
    } catch (reason) {
      fail(reason);
    } finally {
      setBusy(false);
    }
  };

  const toggleSidebarTag = (tagName: string, isDrawer: boolean) => {
    if (libraryWrite.blocked()) return;
    const next = new URLSearchParams();
    if (pathname === "/library" && activeViewParam && activeViewParam !== "all") {
      next.set("view", activeViewParam);
    }
    const nextTags = activeTags.includes(tagName)
      ? activeTags.filter((t) => t !== tagName)
      : [...activeTags, tagName];
    for (const tag of nextTags) next.append("tag", tag);
    const qs = next.toString();
    void navigate({ href: qs ? `/library?${qs}` : "/library" });
    if (isDrawer) setDrawerOpen(false);
  };

  const connectedChannels = useMemo(
    () => (channelsQuery.data ?? []).filter((ch) => Boolean(ch.id)),
    [channelsQuery.data],
  );

  const isAllActive = pathname === "/library" && !activeNodeID && !activePath && !isSearchPage && activeTags.length === 0 && (!activeViewParam || activeViewParam === "all");
  const isRecentActive = pathname === "/library" && !activeNodeID && !activePath && !isSearchPage && activeViewParam === "recent";
  const isDocActive = pathname === "/library" && !activeNodeID && !activePath && !isSearchPage && activeViewParam === "document";
  const isTableActive = pathname === "/library" && !activeNodeID && !activePath && !isSearchPage && activeViewParam === "table";
  const isFilesActive = pathname === "/uploads";

  const viewItems = [
    { id: "all", label: shellText("LibraryAllItems"), icon: Layers, count: counts.all, active: isAllActive, href: "/library" },
    { id: "recent", label: shellText("LibraryRecent"), icon: Clock, count: undefined, active: isRecentActive, href: "/library?view=recent" },
    { id: "document", label: shellText("LibraryDocuments"), icon: FileText, count: counts.document, active: isDocActive, href: "/library?view=document" },
    { id: "table", label: shellText("LibraryTables"), icon: Table2, count: counts.table, active: isTableActive, href: "/library?view=table" },
  ] as const;

  const moveCandidates = useMemo(() => {
    if (!action || action.op !== "move") return [];
    const q = moveQuery.trim().toLowerCase();
    const candidates: Array<{ id?: string; path: string; name: string; parentDisplay: string }> = [];
    const seen = new Set<string>();
    if (moveTarget(action.node, { path: "/", kind: "directory" }) && (!q || shellText("ShellLibrary").toLowerCase().includes(q))) {
      candidates.push({ path: "/", name: shellText("ShellLibrary"), parentDisplay: "" });
      seen.add("/");
    }
    const serverDirs = debouncedMoveQuery.length > 0 && Array.isArray(moveSearchQuery.data)
      ? moveSearchQuery.data.filter((node) => node.kind === "directory")
      : [];
    const sourceDirs = serverDirs.length > 0 ? [...serverDirs, ...directories] : directories;
    for (const dir of sourceDirs) {
      if (seen.has(dir.path)) continue;
      const asNode: LibraryNode = { id: dir.nodeID, path: dir.path, kind: "directory" };
      if (!moveTarget(action.node, asNode)) continue;
      const p = parentPath(dir.path);
      const parentDisplay = p === "/" ? "" : p.slice(1).split("/").join(" / ");
      if (!q || dir.name.toLowerCase().includes(q) || dir.path.toLowerCase().includes(q)) {
        seen.add(dir.path);
        candidates.push({ id: dir.nodeID, path: dir.path, name: dir.name, parentDisplay });
      }
    }
    return candidates;
  }, [action, directories, moveQuery, debouncedMoveQuery, moveSearchQuery.data]);

  const panelContent = (isDrawer: boolean) => (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-sidebar text-sidebar-foreground">
      {isDrawer && (
        <div className="flex h-10 shrink-0 items-center justify-between border-b border-border-subtle px-3">
          <span className="text-xs font-semibold text-foreground">{shellText("ShellLibrary")}</span>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={shellText("Close")}
            onClick={closeDrawer}
          >
            <X className="size-3.5" />
          </Button>
        </div>
      )}
      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-x-hidden overflow-y-auto overscroll-contain px-2 pt-3 pb-6">
        <nav aria-label={shellText("LibraryViewsAria")} data-library-views-nav="" className="flex flex-col gap-0.5">
          {viewItems.map((item) => {
            const Icon = item.icon;
            return (
              <button
                key={item.id}
                type="button"
                aria-current={item.active ? "page" : undefined}
                onClick={() => {
                  if (libraryWrite.blocked()) return;
                  void navigate({ href: item.href });
                  if (isDrawer) setDrawerOpen(false);
                }}
                className={cn(
                  "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  item.active
                    ? "sidebar-active font-medium text-foreground"
                    : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
                )}
              >
                <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                  <Icon aria-hidden className="size-3.5 shrink-0" />
                </span>
                <span className="min-w-0 flex-1 truncate">{item.label}</span>
                {item.count !== undefined && (
                  <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
                    {item.count}
                  </span>
                )}
              </button>
            );
          })}
          {isAdmin && (
            <Link
              to="/uploads"
              onClick={() => {
                if (!libraryWrite.blocked() && isDrawer) setDrawerOpen(false);
              }}
              aria-current={isFilesActive ? "page" : undefined}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-control px-2 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                isFilesActive
                  ? "sidebar-active font-medium text-foreground"
                  : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                <Paperclip aria-hidden className="size-3.5 shrink-0" />
              </span>
              <span className="min-w-0 flex-1 truncate">{shellText("ShellFilesAttachments")}</span>
            </Link>
          )}
        </nav>

        {isFilesActive && isAdmin && (
          <section aria-label={filesText.sourceFilterTitle} data-files-source-nav="" className="flex flex-col gap-0.5">
            <div className="flex h-5 items-center justify-between px-2 pb-1 text-[11px] font-medium text-muted-foreground">
              <span>{filesText.sourceFilterTitle}</span>
            </div>
            <button
              type="button"
              aria-current={!activeFileSource && !activeFileOriginChannel ? "page" : undefined}
              onClick={() => {
                void navigate({ href: "/uploads" });
                if (isDrawer) setDrawerOpen(false);
              }}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                !activeFileSource && !activeFileOriginChannel
                  ? "sidebar-active font-medium text-foreground"
                  : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                <Layers aria-hidden className="size-3.5 shrink-0" />
              </span>
              <span className="min-w-0 flex-1 truncate">{filesText.sourceAll}</span>
            </button>
            <button
              type="button"
              aria-current={activeFileSource === "local" ? "page" : undefined}
              onClick={() => {
                void navigate({ href: "/uploads?source=local" });
                if (isDrawer) setDrawerOpen(false);
              }}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                activeFileSource === "local"
                  ? "sidebar-active font-medium text-foreground"
                  : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                <Upload aria-hidden className="size-3.5 shrink-0" />
              </span>
              <span className="min-w-0 flex-1 truncate">{filesText.sourceLocal}</span>
            </button>
            {connectedChannels.map((ch) => {
              const selected = activeFileOriginChannel === ch.id;
              return (
                <button
                  key={ch.id}
                  type="button"
                  aria-current={selected ? "page" : undefined}
                  onClick={() => {
                    void navigate({ href: `/uploads?${new URLSearchParams({ originChannelID: ch.id })}` });
                    if (isDrawer) setDrawerOpen(false);
                  }}
                  className={cn(
                    "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    selected
                      ? "sidebar-active font-medium text-foreground"
                      : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  <span className="inline-flex size-4 shrink-0 items-center justify-center">
                    <ChannelIcon type={ch.type} icon={ch.icon} size={14} tone="tinted" className="shrink-0" />
                  </span>
                  <span className="min-w-0 flex-1 truncate">{channelLabel(ch, ch.id)}</span>
                </button>
              );
            })}
            <button
              type="button"
              aria-current={activeFileSource === "unknown" ? "page" : undefined}
              onClick={() => {
                void navigate({ href: "/uploads?source=unknown" });
                if (isDrawer) setDrawerOpen(false);
              }}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                activeFileSource === "unknown"
                  ? "sidebar-active font-medium text-foreground"
                  : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
              )}
            >
              <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                <HardDrive aria-hidden className="size-3.5 shrink-0" />
              </span>
              <span className="min-w-0 flex-1 truncate">{filesText.sourceUnknown}</span>
            </button>
          </section>
        )}

        <section aria-label={shellText("LibraryPinnedFolders")} data-library-pinned-folders="" className="flex flex-col">
          <div className="flex h-5 items-center justify-between px-2 pb-1 text-[11px] font-medium text-muted-foreground">
            <span>{shellText("LibraryPinnedFolders")}</span>
          </div>
          {visibleFolderRows.length === 0 ? (
            <p className="px-2 py-1 text-xs text-faint">{shellText("LibraryTreeEmpty")}</p>
          ) : (
            <div role="list" className="flex flex-col">
              {visibleFolderRows.map(({ dir, depth, hasChildren, isOpen }) => {
                const isCurrent = pathname === "/library" && (activeNodeID === dir.nodeID || activePath === dir.path);
                const isDropOver = dropTargetID === dir.nodeID;
                const Icon = isOpen && (hasChildren || isCurrent) ? FolderOpen : Folder;
                const dirAsNode: LibraryNode = { id: dir.nodeID, path: dir.path, kind: "directory" };
                return (
                  <div
                    key={dir.nodeID}
                    role="listitem"
                    data-library-folder-row={dir.nodeID}
                    data-depth={depth}
                    onDragOver={(event) => {
                      if (!isAdmin) return;
                      const dragged = readDraggedLibraryNode(event.dataTransfer);
                      if (dragged && moveTarget({ id: dragged.id, path: dragged.path, kind: dragged.kind }, dirAsNode)) {
                        event.preventDefault();
                        event.dataTransfer.dropEffect = "move";
                        if (dropTargetID !== dir.nodeID) setDropTargetID(dir.nodeID);
                      }
                    }}
                    onDragLeave={(event) => {
                      if (!event.currentTarget.contains(event.relatedTarget as Node | null) && dropTargetID === dir.nodeID) {
                        setDropTargetID(undefined);
                      }
                    }}
                    onDrop={(event) => {
                      event.preventDefault();
                      event.stopPropagation();
                      setDropTargetID(undefined);
                      const dragged = readDraggedLibraryNode(event.dataTransfer);
                      setDraggedLibraryNode(undefined);
                      if (!dragged || !isAdmin) return;
                      void moveNodeWithUndo({ id: dragged.id, path: dragged.path, kind: dragged.kind, etag: dragged.etag }, dirAsNode);
                    }}
                    className={cn(
                      "relative flex h-7 w-full items-center rounded-control",
                      isDropOver && "bg-selected ring-1 ring-inset ring-ring",
                    )}
                  >
                    {Array.from({ length: depth }, (_, idx) => (
                      <span key={idx} aria-hidden className="library-folder-guide" />
                    ))}
                    <button
                      type="button"
                      draggable={isAdmin}
                      aria-expanded={hasChildren ? isOpen : undefined}
                      aria-current={isCurrent ? "page" : undefined}
                      title={dir.name}
                      onDragStart={(event) => {
                        if (!isAdmin) return;
                        const payload = { id: dir.nodeID, path: dir.path, kind: "directory" as const, name: dir.name };
                        setDraggedLibraryNode(payload);
                        event.dataTransfer.effectAllowed = "move";
                        event.dataTransfer.setData(LIBRARY_DRAG_MIME, JSON.stringify(payload));
                        event.dataTransfer.setData("text/plain", dir.name);
                      }}
                      onDragEnd={() => {
                        setDraggedLibraryNode(undefined);
                        setDropTargetID(undefined);
                      }}
                      onClick={() => {
                        if (libraryWrite.blocked()) return;
                        if (isCurrent) {
                          toggleFolderOpen(dir.nodeID);
                        } else {
                          toggleFolderOpen(dir.nodeID, true);
                          void navigate({ href: `/library?${new URLSearchParams({ nodeID: dir.nodeID })}` });
                          if (isDrawer) setDrawerOpen(false);
                        }
                      }}
                      className={cn(
                        "flex h-7 min-w-0 flex-1 items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        isCurrent
                          ? "sidebar-active font-medium text-foreground"
                          : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
                      )}
                    >
                      <span className="inline-flex size-4 shrink-0 items-center justify-center opacity-80">
                        <Icon aria-hidden className="size-3.5 shrink-0" />
                      </span>
                      <span className="min-w-0 flex-1 truncate">{dir.name}</span>
                    </button>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {summaryTags.length > 0 && (
          <section aria-label={shellText("LibraryTagsSection")} data-library-tags-section="" className="flex flex-col gap-0.5">
            <div className="flex h-5 items-center justify-between px-2 pb-1 text-[11px] font-medium text-muted-foreground">
              <span>{shellText("LibraryTagsSection")}</span>
            </div>
            {summaryTags.map((tag) => {
              const selected = activeTags.includes(tag.name);
              return (
                <button
                  key={tag.name}
                  type="button"
                  aria-pressed={selected}
                  onClick={() => toggleSidebarTag(tag.name, isDrawer)}
                  className={cn(
                    "flex h-7 w-full items-center gap-2 rounded-control px-2 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    selected
                      ? "sidebar-active font-medium text-foreground"
                      : "font-normal text-sidebar-foreground hover:bg-hover hover:text-foreground",
                  )}
                >
                  <span className="inline-flex size-4 shrink-0 items-center justify-center">
                    <span aria-hidden className={cn("size-2 shrink-0 rounded-full", nodeTagColorClass(tag.name))} />
                  </span>
                  <span className="min-w-0 flex-1 truncate">{tag.name}</span>
                  <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular">
                    {tag.count}
                  </span>
                </button>
              );
            })}
          </section>
        )}
      </div>
    </div>
  );

  const subtree = action?.subtree;
  const descendants = subtree ? subtree.count - 1 : 0;
  const blocker = subtree?.blocker;
  const sourceName = blocker ? libraryName({ path: blocker.sourcePath, kind: "table" }) : "";
  const references = blocker
    ? [{ nodeID: blocker.sourceNodeID, tableName: sourceName, label: `${sourceName} › ${blocker.fieldName}`, targetName: libraryName({ path: blocker.targetName, kind: blocker.targetKind }) }]
    : action?.references?.map(ref => ({ ...ref, targetName: libraryName(action.node) }));
  const deleteBlocked = !!blocker || !!action?.impact?.blockers.length;
  const documentDelete = action?.op === "delete" && (action.node.kind === "document" || action.node.kind === "dashboard");

  return (
    <CreateLibraryChild.Provider value={createLibraryChild}>
      <RequestLibraryAction.Provider value={requestAction}>
        <LibraryNewTable.Provider value={tableRename}>
          <LibraryMoveNodeContext.Provider value={moveNodeWithUndo}>
            <LibraryLeafModeContext.Provider value={reportLeafMode}>
              <div className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
                {canReadLibrary && dockedOpen && !drawerOpen && (
                  <aside
                    aria-label={shellText("ShellLibrary")}
                    data-library-subnav=""
                    className="hidden w-subnav shrink-0 flex-col overflow-hidden border-r border-border-subtle bg-sidebar text-sidebar-foreground subnav:flex"
                  >
                    {panelContent(false)}
                  </aside>
                )}
                {canReadLibrary && drawerOpen && (
                  <>
                    <div
                      aria-hidden
                      onClick={() => { if (!libraryWrite.blocked()) setDrawerOpen(false); }}
                      className="absolute inset-0 z-30 bg-scrim subnav:hidden"
                    />
                    <aside
                      ref={drawerRef}
                      role="dialog"
                      aria-modal="true"
                      aria-label={shellText("ShellLibrary")}
                      data-library-subnav-drawer=""
                      className="absolute inset-y-0 left-0 z-40 flex w-subnav max-w-[85vw] flex-col overflow-hidden border-r border-border-subtle bg-sidebar text-sidebar-foreground shadow-peek subnav:hidden"
                    >
                      {panelContent(true)}
                    </aside>
                  </>
                )}
                <div className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-auto overscroll-contain">
                  {!action && (error || write.state.phase === "unknown") && (
                    <div
                      data-library-write-status=""
                      className="shrink-0 space-y-2 border-b border-border-subtle bg-sidebar px-4 py-2.5 text-sm"
                    >
                      {error && (
                        <div className="flex items-center justify-between gap-2">
                          <p role="alert" className="text-destructive">{error}</p>
                          {write.state.phase !== "unknown" && (
                            <Button type="button" variant="ghost" size="sm" onClick={() => setError("")}>
                              {shellText("Close")}
                            </Button>
                          )}
                        </div>
                      )}
                      {write.state.phase === "unknown" && <WriteView write={write} />}
                    </div>
                  )}
                  <Outlet />
                </div>
              </div>

              {action && (
                <Dialog open onOpenChange={open => { if (!open && !busy && !write.blocked) closeAction(); }}>
                  <DialogContent
                    className={cn("max-w-md rounded-dialog wrap-anywhere", documentDelete && "top-[14dvh] max-w-[440px] translate-y-0 gap-3 border-0")}
                    overlayClassName={documentDelete ? "bg-scrim" : undefined}
                    closeLabel={documentDelete || busy || write.blocked ? false : shellText("Close")}
                    onOpenAutoFocus={event => {
                      if (action.op === "delete") {
                        event.preventDefault();
                        cancelRef.current?.focus();
                      }
                    }}
                    onCloseAutoFocus={event => event.preventDefault()}
                  >
                    <DialogHeader
                      spacious={documentDelete}
                      title={action.op === "delete"
                        ? formatMessage(
                          shellText(descendants && !deleteBlocked ? (descendants === 1 ? "DeleteSubtreeOneTitle" : "DeleteSubtreeTitle") : "DeleteItemTitle"),
                          { count: descendants, name: libraryName(action.node) },
                        )
                        : shellText("MoveTo")}
                      description={action.op === "delete" && !deleteBlocked
                        ? action.impact
                          ? formatMessage(shellText(action.impact.counts.rows === 1 ? "DeleteOneTableRowEffect" : "DeleteTableEffect"), { count: action.impact.counts.rows })
                          : shellText(descendants ? "DeleteSubtreeEffect" : action.node.kind === "directory" ? "DeleteFolderEffect" : action.node.kind === "dashboard" ? "DeleteDashboardEffect" : "DeleteDocumentEffect")
                        : undefined}
                    />
                    {documentDelete && (
                      <p className="flex items-center gap-1 text-sm leading-[1.45] text-faint">
                        <Folder aria-hidden className="icon-size-compact shrink-0" />
                        {action.node.path?.split("/").filter(Boolean).join(" / ")}
                      </p>
                    )}
                    {action.op === "move" && (
                      <div className="flex flex-col gap-2">
                        <div className="flex h-8 items-center gap-2 rounded-control border border-input bg-background px-2.5 text-muted-foreground focus-within:ring-2 focus-within:ring-ring">
                          <Search aria-hidden className="size-3.5 shrink-0" />
                          <input
                            type="search"
                            autoCapitalize="none"
                            autoCorrect="off"
                            spellCheck={false}
                            autoComplete="off"
                            aria-label={shellText("LibraryFindFolderPlaceholder")}
                            placeholder={shellText("LibraryFindFolderPlaceholder")}
                            value={moveQuery}
                            onChange={(e) => setMoveQuery(e.target.value)}
                            className="h-full min-w-0 flex-1 border-0 bg-transparent text-sm text-foreground outline-none placeholder:text-faint"
                          />
                        </div>
                        <div role="listbox" aria-label={shellText("ChooseFolder")} className="flex max-h-64 flex-col gap-0.5 overflow-y-auto rounded-control border border-border-subtle p-1">
                          {moveCandidates.length === 0 ? (
                            <p className="px-2 py-3 text-center text-xs text-muted-foreground">{wt("NoMatches")}</p>
                          ) : moveCandidates.map((cand) => {
                            const selected = action.parent?.path === cand.path;
                            return (
                              <button
                                key={cand.path}
                                type="button"
                                role="option"
                                aria-selected={selected}
                                onClick={() => setAction({ ...action, parent: { id: cand.id, path: cand.path, kind: "directory" } })}
                                className={cn(
                                  "flex h-8 shrink-0 items-center gap-2 rounded-control px-2 text-left text-sm transition-colors",
                                  selected ? "bg-selected font-medium text-foreground" : "text-foreground hover:bg-hover",
                                )}
                              >
                                <Folder aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
                                <span className="shrink-0">{cand.name}</span>
                                {cand.parentDisplay && (
                                  <span className="min-w-0 flex-1 truncate text-xs text-faint">{cand.parentDisplay}</span>
                                )}
                              </button>
                            );
                          })}
                        </div>
                      </div>
                    )}
                    {subtree && descendants > 0 && !deleteBlocked && (
                      <ul className="grid gap-1 text-sm text-muted-foreground">
                        {subtree.samples.map((sample, index) => <li key={index}>{libraryName({ path: sample.name, kind: sample.kind })}</li>)}
                        {descendants > subtree.samples.length && <li>{formatMessage(shellText("DeleteSubtreeMore"), { count: descendants - subtree.samples.length })}</li>}
                      </ul>
                    )}
                    {references?.map(reference => (
                      <div key={reference.nodeID}>
                        <p role="alert">{formatMessage(shellText("CannotDeleteLinked"), { name: reference.targetName, reference: reference.label })}</p>
                        <a
                          className="text-primary underline"
                          href={`/library?nodeID=${encodeURIComponent(reference.nodeID)}`}
                          onClick={event => {
                            event.preventDefault();
                            closeAction();
                            void navigate({ href: `/library?${new URLSearchParams({ nodeID: reference.nodeID })}` });
                          }}
                        >
                          {formatMessage(shellText("OpenItem"), { name: reference.tableName })}
                        </a>
                      </div>
                    ))}
                    {deleteBlocked && !references?.length && <p role="alert">{shellText("DeleteBlocked")}</p>}
                    {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
                    {write.state.phase === "unknown" && <WriteView write={write} />}
                    <DialogFooter className={documentDelete ? "mt-1.5" : undefined}>
                      <Button ref={cancelRef} variant="outline" disabled={busy || write.blocked} onClick={closeAction}>
                        {shellText("Cancel")}
                      </Button>
                      {!deleteBlocked && (
                        <Button
                          variant={action.op === "delete" ? "destructive" : "default"}
                          disabled={busy || write.blocked || action.blocked || (action.op === "move" && !action.parent)}
                          onClick={() => void performDialogAction()}
                        >
                          {formatMessage(
                            shellText(action.op === "move" ? "Move" : descendants ? "DeleteSubtree" : action.node.kind === "directory" ? "DeleteFolder" : action.node.kind === "table" ? "DeleteTable" : action.node.kind === "dashboard" ? "DeleteDashboard" : "DeleteDocument"),
                            { count: String(subtree?.count) },
                          )}
                        </Button>
                      )}
                    </DialogFooter>
                  </DialogContent>
                </Dialog>
              )}
            </LibraryLeafModeContext.Provider>
          </LibraryMoveNodeContext.Provider>
        </LibraryNewTable.Provider>
      </RequestLibraryAction.Provider>
    </CreateLibraryChild.Provider>
  );
}
