import { useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useNavigate, useRouterState } from "@tanstack/react-router";
import { Paperclip } from "lucide-react";
import { useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { RegisterSubnavToggleContext } from "@/components/layout/page";
import { CreateLibraryChild, LibraryNewTable, LibraryTree, RequestLibraryAction, useLibraryTreeRename, type LibraryAction, type LibraryCreation } from "@/components/workspace/library-tree";
import { WorkspacePending } from "@/components/workspace/write";
import { useSession } from "@/lib/auth";
import { isPrimaryModifier } from "@/lib/platform";
import { cn } from "@/lib/utils";
import type { WorkspaceNode } from "@/lib/workspace";
import { workspaceKeys } from "@/lib/workspace-listing";
import { shellText } from "@/locales/workspace";

const sidebarStorageKey = "morning-library-sidebar-open";
const subnavWidthStorageKey = "morning-library-sidebar-width";
export const DEFAULT_SUBNAV_WIDTH = 260;
export const MIN_SUBNAV_WIDTH = 200;
export const MAX_SUBNAV_WIDTH = 480;
const subnavMediaQuery = "(min-width: 960px)";
const isSubnavDocked = () => typeof window !== "undefined" && (window.matchMedia?.(subnavMediaQuery).matches ?? true);

function clampSubnavWidth(value: number): number {
  if (!Number.isFinite(value)) return DEFAULT_SUBNAV_WIDTH;
  return Math.min(MAX_SUBNAV_WIDTH, Math.max(MIN_SUBNAV_WIDTH, Math.round(value)));
}

function readInitialWidth(): number {
  try {
    const stored = localStorage.getItem(subnavWidthStorageKey);
    if (stored) {
      const parsed = Number.parseInt(stored, 10);
      if (Number.isFinite(parsed)) return clampSubnavWidth(parsed);
    }
  } catch {
    return DEFAULT_SUBNAV_WIDTH;
  }
  return DEFAULT_SUBNAV_WIDTH;
}

function writeStoredWidth(width: number) {
  try {
    localStorage.setItem(subnavWidthStorageKey, String(clampSubnavWidth(width)));
  } catch {
    return;
  }
}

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

/** LibraryShell mounts the second-level Library tree directly below the 44px PageHeader for /workspace and /uploads. */
export function LibraryShell() {
  const { user, isAdmin } = useSession();
  const canReadWorkspace = isAdmin || Boolean(user?.workspaceRead);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const registerSubnav = useContext(RegisterSubnavToggleContext);
  const libraryWrite = useContext(WorkspacePending);
  const libraryWriteRef = useRef(libraryWrite);
  libraryWriteRef.current = libraryWrite;
  const libraryRename = useLibraryTreeRename(libraryWrite);
  const subnavDocked = useSyncExternalStore(subscribeSubnavDocked, isSubnavDocked);
  const [dockedOpen, setDockedOpen] = useState(readInitialOpen);
  const [subnavWidth, setSubnavWidth] = useState(readInitialWidth);
  const [resizing, setResizing] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const drawerRef = useRef<HTMLElement>(null);
  const [creation, setCreation] = useState<LibraryCreation & { consume: () => boolean }>();
  const [action, setAction] = useState<LibraryAction & { consume: () => boolean }>();
  const [tableRename, setTableRename] = useState<React.ContextType<typeof LibraryNewTable>>();
  const renameSaving = libraryRename.operation.saving;
  const libraryPending = libraryWrite.blocked();

  const location = useRouterState({ select: state => state.location });
  const pathname = location.pathname;
  const workspaceParams = new URLSearchParams(location.searchStr);
  const selected = pathname === "/workspace" ? {
    id: workspaceParams.get("nodeID") ?? undefined,
    path: workspaceParams.get("path") ?? undefined,
  } : undefined;

  const refreshLibrary = useCallback(() => {
    if (!canReadWorkspace) return;
    void queryClient.invalidateQueries({ queryKey: workspaceKeys.childrenPrefix() });
    void queryClient.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() });
    void queryClient.invalidateQueries({ queryKey: workspaceKeys.quickOpenPrefix() });
  }, [canReadWorkspace, queryClient]);

  const previousPathname = useRef(pathname);
  useEffect(() => {
    if (previousPathname.current === pathname) return;
    previousPathname.current = pathname;
    refreshLibrary();
  }, [pathname, refreshLibrary]);

  useEffect(() => {
    if (!canReadWorkspace) return;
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
  }, [canReadWorkspace, refreshLibrary]);

  useEffect(() => {
    if (!drawerOpen || libraryPending) return;
    const wide = window.matchMedia(subnavMediaQuery);
    const dock = () => { if (wide.matches) setDrawerOpen(false); };
    wide.addEventListener("change", dock);
    return () => wide.removeEventListener("change", dock);
  }, [drawerOpen, libraryPending]);

  useEffect(() => {
    if (!drawerOpen) return;
    const frame = requestAnimationFrame(() => {
      const renameInput = drawerRef.current?.querySelector<HTMLElement>("[data-library-rename]");
      if (renameInput && document.activeElement !== renameInput) renameInput.focus();
    });
    return () => cancelAnimationFrame(frame);
  }, [drawerOpen, creation, action]);

  useEffect(() => {
    if (!drawerOpen) return;
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      if (libraryWrite.blocked()) return;
      if (event.target instanceof HTMLElement && event.target.closest("[data-library-rename], input[type='search']")) return;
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
    const open = drawerOpen || (wide && dockedOpen);
    if (libraryPending && (!renameSaving || open)) return;
    if (wide) {
      setDockedOpen(current => {
        const next = !current;
        writeStoredOpen(next);
        return next;
      });
    } else {
      setDrawerOpen(current => !current);
    }
  }, [dockedOpen, drawerOpen, libraryPending, renameSaving]);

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

  const openWorkspaceNode = async (entry: WorkspaceNode) => {
    if (libraryWrite.blocked()) return;
    const query = new URLSearchParams();
    if (entry.id) query.set("nodeID", entry.id);
    else if (entry.path && entry.path !== "/") query.set("path", entry.path);
    await navigate({ href: query.size ? "/workspace?" + query : "/workspace" });
    setDrawerOpen(false);
  };

  const revealTree = () => {
    if (window.matchMedia(subnavMediaQuery).matches) {
      setDockedOpen(true);
      writeStoredOpen(true);
    } else {
      setDrawerOpen(true);
    }
  };

  const createLibraryChild = useCallback((request: LibraryCreation) => {
    if (libraryWrite.blocked()) return;
    revealTree();
    let consumed = false;
    setCreation({
      ...request,
      consume: () => {
        if (consumed) return false;
        consumed = true;
        setCreation(undefined);
        return true;
      },
    });
  }, [libraryWrite]);

  const requestAction = useCallback((request: LibraryAction) => {
    if (libraryWrite.blocked()) return;
    revealTree();
    let consumed = false;
    setAction({
      ...request,
      consume: () => {
        if (consumed) return false;
        consumed = true;
        setAction(undefined);
        return true;
      },
    });
  }, [libraryWrite]);

  const stopResizeRef = useRef<(() => void) | undefined>(undefined);

  useEffect(() => () => {
    stopResizeRef.current?.();
  }, []);

  const startResize = useCallback((event: React.MouseEvent<HTMLDivElement>) => {
    event.preventDefault();
    stopResizeRef.current?.();
    const startX = event.clientX;
    const startWidth = subnavWidth;
    let latestWidth = startWidth;
    let active = true;
    setResizing(true);
    const prevUserSelect = document.body.style.userSelect;
    const prevCursor = document.body.style.cursor;
    document.body.style.userSelect = "none";
    document.body.style.cursor = "col-resize";

    const onMove = (moveEvent: MouseEvent) => {
      if (!active) return;
      latestWidth = clampSubnavWidth(startWidth + (moveEvent.clientX - startX));
      setSubnavWidth(latestWidth);
    };
    const cleanupResize = (persist: boolean) => {
      if (!active) return;
      active = false;
      window.removeEventListener("mousemove", onMove);
      window.removeEventListener("mouseup", onFinish);
      window.removeEventListener("blur", onFinish);
      document.body.style.userSelect = prevUserSelect;
      document.body.style.cursor = prevCursor;
      if (stopResizeRef.current === abortResize) {
        stopResizeRef.current = undefined;
      }
      if (persist) {
        setResizing(false);
        writeStoredWidth(latestWidth);
      }
    };
    const onFinish = () => cleanupResize(true);
    const abortResize = () => cleanupResize(false);
    stopResizeRef.current = abortResize;
    window.addEventListener("mousemove", onMove);
    window.addEventListener("mouseup", onFinish);
    window.addEventListener("blur", onFinish);
  }, [subnavWidth]);

  const resetWidth = useCallback(() => {
    setSubnavWidth(DEFAULT_SUBNAV_WIDTH);
    writeStoredWidth(DEFAULT_SUBNAV_WIDTH);
  }, []);

  const onResizeKeyDown = useCallback((event: React.KeyboardEvent<HTMLDivElement>) => {
    let next: number | undefined;
    if (event.key === "ArrowLeft") next = clampSubnavWidth(subnavWidth - 16);
    else if (event.key === "ArrowRight") next = clampSubnavWidth(subnavWidth + 16);
    else if (event.key === "Home") next = MIN_SUBNAV_WIDTH;
    else if (event.key === "End") next = MAX_SUBNAV_WIDTH;
    else if (event.key === "Enter" || event.key === "0") next = DEFAULT_SUBNAV_WIDTH;
    if (next === undefined) return;
    event.preventDefault();
    setSubnavWidth(next);
    writeStoredWidth(next);
  }, [subnavWidth]);

  const filesActive = pathname === "/uploads";
  const panelContent = (onNavigate?: () => void) => (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-sidebar text-sidebar-foreground">
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        <LibraryTree
          actions={isAdmin}
          creation={isAdmin ? creation : undefined}
          request={isAdmin ? action : undefined}
          selected={selected}
          renameState={libraryRename}
          onNewTableRename={rename => {
            setTableRename(rename);
            if (rename?.ready) setDrawerOpen(false);
          }}
          onOpen={entry => void openWorkspaceNode(entry)}
        />
      </div>
      {isAdmin && (
        <div className="shrink-0 border-t border-border-subtle p-1.5">
          <Link
            to="/uploads"
            onClick={() => {
              if (!libraryWrite.blocked()) onNavigate?.();
            }}
            aria-current={filesActive ? "page" : undefined}
            className={cn(
              "flex min-h-(--tree-row) items-center gap-2 rounded-control px-2 text-sm text-muted-foreground transition-colors",
              filesActive ? "sidebar-active" : "hover:bg-hover hover:text-foreground",
            )}
          >
            <Paperclip aria-hidden className="size-4 shrink-0" />
            <span className="min-w-0 truncate">{shellText("ShellFilesAttachments")}</span>
          </Link>
        </div>
      )}
    </div>
  );

  return (
    <CreateLibraryChild.Provider value={createLibraryChild}>
      <RequestLibraryAction.Provider value={requestAction}>
        <LibraryNewTable.Provider value={tableRename}>
          <div className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
            {canReadWorkspace && dockedOpen && !drawerOpen && (
              <aside
                aria-label={shellText("ShellLibrary")}
                style={{ width: `${subnavWidth}px` }}
                className="relative hidden shrink-0 flex-col border-r bg-sidebar subnav:flex"
              >
                {panelContent()}
                <div
                  role="separator"
                  aria-orientation="vertical"
                  aria-label={shellText("ShellLibrary")}
                  aria-valuemin={MIN_SUBNAV_WIDTH}
                  aria-valuemax={MAX_SUBNAV_WIDTH}
                  aria-valuenow={subnavWidth}
                  tabIndex={0}
                  data-subnav-resize-handle
                  onMouseDown={startResize}
                  onDoubleClick={resetWidth}
                  onKeyDown={onResizeKeyDown}
                  className={cn(
                    "absolute inset-y-0 -right-1 z-20 w-2 cursor-col-resize select-none transition-colors after:absolute after:inset-y-0 after:left-1/2 after:w-0.5 after:-translate-x-1/2 after:transition-colors hover:after:bg-primary/40 focus-visible:outline-none focus-visible:after:bg-primary",
                    resizing && "after:bg-primary",
                  )}
                />
              </aside>
            )}
            {canReadWorkspace && drawerOpen && (
              <>
                <div
                  aria-hidden
                  onClick={() => { if (!libraryWrite.blocked()) setDrawerOpen(false); }}
                  className="absolute inset-0 z-30 bg-scrim subnav:hidden"
                />
                <aside
                  ref={drawerRef}
                  role="dialog"
                  aria-label={shellText("ShellLibrary")}
                  className="absolute inset-y-0 left-0 z-40 flex w-subnav max-w-[85%] flex-col border-r bg-sidebar text-sidebar-foreground shadow-peek subnav:hidden"
                >
                  {panelContent(() => setDrawerOpen(false))}
                </aside>
              </>
            )}
            <div className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-auto overscroll-contain">
              <Outlet />
            </div>
          </div>
        </LibraryNewTable.Provider>
      </RequestLibraryAction.Provider>
    </CreateLibraryChild.Provider>
  );
}
