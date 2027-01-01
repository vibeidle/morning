import { createContext, useEffect, useEffectEvent, useRef, useState, type KeyboardEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronDown, ChevronRight, Ellipsis, FileText, Folder, LayoutDashboard, Link, Move, Plus, Search, SquarePen, Table2, Trash2, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Input } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger, Tip, TooltipProvider } from "@/components/ui/menu";
import { LoadError } from "@/components/ui/display";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { basename, libraryName, moveTarget, moveLibraryNode, observedNode, parentPath, readNode, libraryLink, shareableLibraryURL, type Receipt, type LibraryNode } from "@/lib/library";
import { useLibraryChildren, libraryKeys } from "@/lib/library-listing";
import { useLibraryWrite, WriteView, type LibraryWriteRegistry } from "@/components/library/write";
import { formatMessage } from "@/locales/format-message";
import { shellText, wt, libraryNoticeText, type LibraryNotice, type libraryEnglish } from "@/locales/library";
import { LocalizedError } from "@/locales/localized-error";
import { cn } from "@/lib/utils";
import { useLibraryRename } from "./library-rename";

type TreeProps = {
  selected?: Pick<LibraryNode, "id" | "path">;
  chooseFolder?: boolean;
  actions?: boolean;
  namedFolders?: boolean;
  creation?: LibraryCreation & { consume: () => boolean };
  request?: LibraryAction & { consume: () => boolean };
  renameState?: ReturnType<typeof useLibraryTreeRename>;
  onNewTableRename?: (rename: NewTableRename | undefined) => void;
  canChoose?: (entry: LibraryNode) => boolean;
  onOpen: (entry: LibraryNode) => void;
};

const kinds = ["Document", "Table", "Folder"] as const;
export type LibraryCreation = { parent: LibraryNode; kind: typeof kinds[number] };
export const CreateLibraryChild = createContext<(creation: LibraryCreation) => void>(() => {});
export type LibraryAction = { op: "move" | "delete"; node: LibraryNode };
export const RequestLibraryAction = createContext<(action: LibraryAction) => void>(() => {});
type NewTableRename = { nodeID: string; ready: boolean };
export const LibraryNewTable = createContext<NewTableRename | undefined>(undefined);

declare module "@tanstack/react-router" {
  interface HistoryState { newTableID?: string }
}

const expansionKey = "morning-library-tree-expanded";
const rowAction = "size-6 docked:[@media(hover:hover)]:group-[:not(:hover):not(:focus-within)]/row:opacity-0";
type NewChild = { kind: typeof kinds[number]; path: string; parent?: LibraryNode; number: number };
type TreeWrite = { kind: "move" | "delete"; path: string; parentPath?: string } | NewChild;
type LibraryRenameDraft = { node: LibraryNode; value: string; newTableID?: string; error?: string };

export function useLibraryTreeRename(registry?: LibraryWriteRegistry) {
  const [draft, setDraft] = useState<LibraryRenameDraft>();
  const operation = useLibraryRename(registry);
  return { draft, setDraft, operation };
}

async function readForWrite(entry: LibraryNode) {
  const node = await observedNode(entry);
  if (!node.etag) throw new Error(shellText("ReadMismatch"));
  return node;
}
type TreeAction = {
  op: "move" | "delete";
  node: LibraryNode;
  parent?: LibraryNode;
  impact?: Schemas["http.TableImpactResp"];
  references?: { label: string; tableName: string; nodeID: string }[];
  subtree?: Schemas["http.LibrarySubtreePreviewResp"];
  blocked?: boolean;
};

function useMenuHandoff() {
  const selected = useRef<() => void>(undefined);
  return {
    select: (action: () => void) => { selected.current = action; },
    close: (event: Event) => {
      const action = selected.current;
      if (!action) return;
      selected.current = undefined;
      event.preventDefault();
      action();
    },
  };
}

function NewMenu({ label, onCreate, className }: { label: string; onCreate: (kind: typeof kinds[number]) => void; className?: string }) {
  const handoff = useMenuHandoff();
  return <DropdownMenu>
    <DropdownMenuTrigger asChild><Button size="icon-sm" variant="ghost" className={className} aria-label={label} title={label}><Plus className="icon-size-compact icon-muted" /></Button></DropdownMenuTrigger>
    <DropdownMenuContent align="end" onCloseAutoFocus={handoff.close}>
      {kinds.map(kind => <DropdownMenuItem key={kind} onSelect={() => handoff.select(() => onCreate(kind))}>{shellText(kind)}</DropdownMenuItem>)}
    </DropdownMenuContent>
  </DropdownMenu>;
}

function patchWrite(id: string, section: string) {
  return unwrap<Receipt>(client.POST("/api/v1/library/files/apply-patch", {
    body: `*** Begin Patch\n*** Request ID: ${id}\n${section}\n*** End Patch\n`,
    headers: { "Content-Type": "text/plain" },
    bodySerializer: body => body,
  }));
}

function useRevealChild(list: ReturnType<typeof useLibraryChildren>, path: string, target?: string) {
  const { data, fetchNextPage, hasNextPage, isFetching, error } = list;
  const prefix = path === "/" ? "/" : `${path}/`;
  const child = target?.startsWith(prefix) ? prefix + target.slice(prefix.length).split("/")[0] : undefined;
  useEffect(() => {
    if (child && hasNextPage && !isFetching && !error && !data?.pages.some(page => page.some(entry => entry.path === child))) {
      void fetchNextPage();
    }
  }, [child, data, fetchNextPage, hasNextPage, isFetching, error]);
}

export function LibraryTree({ renameState, ...props }: TreeProps) {
  return <TooltipProvider delayDuration={300} disableHoverableContent>{renameState ? <LibraryTreeContent {...props} renameState={renameState} /> : <LocalLibraryTree {...props} />}</TooltipProvider>;
}

function LocalLibraryTree(props: Omit<TreeProps, "renameState">) {
  const renameState = useLibraryTreeRename();
  return <LibraryTreeContent {...props} renameState={renameState} />;
}

function LibraryTreeContent(props: TreeProps & { renameState: NonNullable<TreeProps["renameState"]> }) {
  const rootChildren = useLibraryChildren("/", undefined, true, props.actions ? 200 : 100);
  const cache = useQueryClient();
  const navigate = useNavigate();
  const [expanded, setExpanded] = useState<Set<string>>(() => {
    if (props.chooseFolder) return new Set();
    try {
      const stored = localStorage.getItem(expansionKey);
      if (stored) {
        const values: unknown = JSON.parse(stored);
        if (Array.isArray(values)) return new Set(values.filter((value): value is string => typeof value === "string"));
      }
    } catch { }
    return new Set();
  });
  const { draft: rename, setDraft: setRename, operation: renameOperation } = props.renameState;
  const [reveal, setReveal] = useState<LibraryNode>();
  const revealPath = rename?.node.path ?? props.selected?.path ?? (reveal?.id === props.selected?.id ? reveal?.path : undefined);
  useRevealChild(rootChildren, "/", revealPath);
  const revealSelected = useEffectEvent(async (id: string | undefined, path: string | undefined, signal: AbortSignal) => {
    try {
      const current = id ? await readNode({ nodeID: id }, signal) : await readNode({ path: path! }, signal);
      const segments = current.path?.split("/").filter(Boolean).slice(0, -1) ?? [];
      const folders = await Promise.all(segments.map((_, index) => readNode({ path: "/" + segments.slice(0, index + 1).join("/") }, signal)));
      if (signal.aborted) return;
      setReveal(current);
      const ids = folders.flatMap(folder => folder.id ? [folder.id] : []);
      if (ids.length) setExpansion(ids, true);
    } catch { }
  });
  const selectedID = props.selected?.id, selectedPath = props.selected?.path;
  useEffect(() => {
    if (!props.actions || !(selectedID || selectedPath)) return;
    const admission = new AbortController();
    void revealSelected(selectedID, selectedPath, admission.signal);
    return () => admission.abort();
  }, [props.actions, selectedID, selectedPath]);
  const [action, setAction] = useState<TreeAction>();
  const [errorNotice, setErrorNotice] = useState<LibraryNotice>();
  const setError = (value: LibraryNotice | "") => setErrorNotice(value || undefined);
  const error = libraryNoticeText(errorNotice);
  const editingID = rename?.node.id;
  const renameErrorID = editingID ? `library-name-error-${editingID}` : undefined;
  const [busy, setBusy] = useState(false);
  const cancel = useRef<HTMLButtonElement>(null);
  const pendingCancelFocus = useRef(false);
  const [cancelFocusTick, setCancelFocusTick] = useState(0);
  const requestCancelFocus = () => {
    pendingCancelFocus.current = true;
    setCancelFocusTick(count => count + 1);
  };
  const actionRead = useRef(0);
  const operation = useRef<TreeWrite | undefined>(undefined);
  const write = useLibraryWrite((receipt, problem) => {
    const current = operation.current;
    if (receipt?.status === "committed" && current) {
      operation.current = undefined;
      setError("");
      refresh(["parentPath" in current ? current.parentPath : undefined, parentPath(current.path)]);
      if ("number" in current) {
        const action = current.kind === "Table" ? "createTable" : current.kind === "Folder" ? "mkdir" : "add";
        const created = receipt.items?.find(item => item.action === action && item.status === "applied");
        if (!created?.nodeID || current.kind === "Table" && (!created.defaultViewID || !created.defaultViewETag)) {
          setError({ key: "CreationReceiptMissing" });
        } else void readNode({ nodeID: created.nodeID }).then(async node => {
          const newTableID = current.kind === "Table" ? node.id : undefined;
          if (newTableID) props.onNewTableRename?.({ nodeID: newTableID, ready: false });
          if (current.kind !== "Folder") await navigate({ href: "/library?" + new URLSearchParams({
            nodeID: node.id!, ...(current.kind === "Table" ? { view: created.defaultViewID!, viewETag: created.defaultViewETag! } : {}),
          }), ...(current.kind === "Table" && { state: { newTableID: node.id } }) });
          setRename({ node, value: libraryName(node), newTableID });
        }).catch(fail);
      }
      if (["move", "delete"].includes(current.kind)) setAction(undefined);
      write.dismiss();
    } else if (current) {
      if (problem?.code === "key_conflict" && "number" in current) {
        void create(current.parent, current.kind, current.number + 1);
        return;
      }
      if (current.kind === "delete" && action?.subtree && problem?.subtreeReference) {
        setError("");
        setAction({ ...action, subtree: { ...action.subtree, blocker: problem.subtreeReference } });
        requestCancelFocus();
        return;
      }
      fail(problem ?? new Error(shellText("WriteFailed")));
      if (action && (["not_found", "path_conflict"].includes(problem?.code ?? "") || action.op === "move" && problem?.code === "etag_conflict")) {
        setAction({ ...action, blocked: true });
        refresh([parentPath(action.node.path!), action.parent?.path]);
      }
      if (current.kind === "delete" && action && ["etag_conflict", "schema_changed", "reference_in_use"].includes(problem?.code ?? "")) {
        const attempt = ++actionRead.current;
        setAction({ ...action, blocked: true });
        void observeAction("delete", action.node).then(next => {
          if (attempt !== actionRead.current) return;
          setAction(next);
          setError(next.subtree?.blocker ? "" : { key: next.subtree ? "SubtreeChangedWhileConfirming" : "ChangedWhileConfirming" });
          requestCancelFocus();
        }).catch(reason => { if (attempt === actionRead.current) fail(reason); });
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
    cancel.current?.focus();
  }, [cancelFocusTick, action, busy, write.blocked]);
  const dragging = useRef<LibraryNode | undefined>(undefined);
  const expandTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const [dropTarget, setDropTarget] = useState<string>();
  const [tipNodeID, setTipNodeID] = useState<string>();
  const [filterOpen, setFilterOpen] = useState(false);
  const [filterQuery, setFilterQuery] = useState("");
  const [debouncedFilter, setDebouncedFilter] = useState("");
  const setTitleTip = (id: string, open: boolean) => setTipNodeID(current => open ? id : current === id ? undefined : current);
  useEffect(() => () => clearTimeout(expandTimer.current), []);
  const toggle = (key: string) => setExpansion([key]);
  const expand = (entry: LibraryNode | undefined) => {
    if (entry?.id) setExpansion([entry.id], true);
  };
  const setExpansion = (ids: string[], force = false) => setExpanded(current => {
    const next = new Set(current);
    for (const id of ids) if (force || !next.delete(id)) next.add(id);
    if (!props.chooseFolder) {
      try { localStorage.setItem(expansionKey, JSON.stringify([...next])); } catch { }
    }
    return next;
  });
  const refresh = (paths: (string | undefined)[]) => {
    for (const path of new Set(paths)) if (path) void cache.invalidateQueries({ queryKey: libraryKeys.childrenPath(path) });
    void cache.invalidateQueries({ queryKey: libraryKeys.nodePrefix() });
  };
  const fail = (reason: unknown) => {
    const problem = reason && typeof reason === "object" ? ("data" in reason ? reason.data : reason) as { code?: string; message?: string } : undefined;
    setError(reason instanceof LocalizedError ? { key: reason.code as keyof typeof libraryEnglish }
      : problem?.code === "key_conflict" ? { key: "NameTaken" } : { message: problem?.message || errorMessage(reason) });
  };
  const send = (details: TreeWrite, build: (id: string) => () => Promise<Receipt>) => write.begin(id => {
    operation.current = details;
    return build(id);
  });
  const tablePreview = async (node: LibraryNode) => {
    const definition = node.definition;
    if (!node.id || !definition?.definitionETag || !definition.tableETag) throw new Error(shellText("CountUnavailable"));
    const impact = await unwrap<Schemas["http.TableImpactResp"]>(client.DELETE("/api/v1/library/tables/{id}", { params: { path: { id: node.id }, query: { expectedPath: node.path!, ifDefinitionETag: definition.definitionETag, ifTableMatch: definition.tableETag, preview: true } } }));
    if (!Number.isSafeInteger(impact?.counts?.rows) || impact.counts.rows < 0 || !Array.isArray(impact.dependents) || !Array.isArray(impact.blockers)) throw new Error(shellText("CountUnavailable"));
    if (impact.kind !== "preview" || impact.action !== "dropTable" || impact.tableID !== node.id || impact.path !== node.path || impact.definitionETag !== definition.definitionETag || impact.tableETag !== definition.tableETag) throw new Error(shellText("ReviewTableAgain"));
    const references = await Promise.all([...new Set(impact.dependents.map(dependent => dependent.tableID))].map(async nodeID => {
      const source = await readNode({ nodeID });
      const names = source.definition?.fields?.filter(field => impact.dependents.some(link => link.tableID === nodeID && link.fieldID === field.id)).map(field => field.name);
      const tableName = libraryName(source);
      return { label: names?.length ? `${tableName} › ${names.join(", ")}` : tableName, tableName, nodeID };
    }));
    return { impact, references };
  };
  const observeAction = async (op: "move" | "delete", entry: LibraryNode): Promise<TreeAction> => {
    if (op === "delete" && entry.kind === "directory") {
      if (!entry.id || !entry.path) throw new Error(shellText("CountUnavailable"));
      const subtree = await unwrap<Schemas["http.LibrarySubtreePreviewResp"]>(client.DELETE("/api/v1/library/files/subtree", { params: {
        query: { nodeID: entry.id, expectedPath: entry.path, preview: true },
      } }));
      if (subtree?.kind !== "preview" || subtree.nodeID !== entry.id || subtree.path !== entry.path || !subtree.etag || !Number.isSafeInteger(subtree.count) || subtree.count < 1 || !Array.isArray(subtree.samples) || subtree.samples.length !== Math.min(5, subtree.count - 1)) {
        throw new Error(shellText("CountUnavailable"));
      }
      return { op, node: entry, subtree };
    }
    const node = await readForWrite(entry);
    if (op === "delete" && node.kind === "table") return { op, node, ...await tablePreview(node) };
    return { op, node };
  };
  const startRename = async (entry: LibraryNode) => {
    if (write.blocked || renameOperation.busy()) return;
    const attempt = ++actionRead.current;
    try {
      const node = await readForWrite(entry);
      if (attempt !== actionRead.current) return;
      setRename({ node, value: libraryName(node) });
      setError("");
    } catch (reason) { if (attempt === actionRead.current) fail(reason); }
  };
  const closeRename = (newTableID: string | undefined, commit: boolean) => {
    setRename(undefined);
    if (newTableID) props.onNewTableRename?.(commit ? { nodeID: newTableID, ready: true } : undefined);
  };
  const finishRename = async (commit: boolean) => {
    if (!rename || renameOperation.busy() || write.blocked) return;
    const { node, value, newTableID } = rename;
    if (!commit) { focusRow(node.id); closeRename(newTableID, false); setError(""); return; }
    const result = await renameOperation.rename(node, value);
    if (result.error) setRename({ ...rename, ...result });
    else closeRename(newTableID, true);
  };
  const create = async (parent: LibraryNode | undefined, kind: typeof kinds[number], number = 1) => {
    if (number === 1 && (write.blocked || renameOperation.busy())) return;
    const path = parent?.path ?? "/";
    const suffix = "";
    try {
      if (parent && path !== "/") {
        const current = await observedNode(parent);
        const ancestors = path.slice(1).split("/").slice(0, -1);
        const folders = await Promise.all(ancestors.map((_, index) => readNode({ path: "/" + ancestors.slice(0, index + 1).join("/") })));
        setExpansion([...folders, current].map(folder => folder.id!), true);
      }
      const name = shellText("Untitled") + (number > 1 ? ` ${number}` : "");
      const target = `${path === "/" ? "" : path}/${name}${suffix}`;
      setError("");
      if (kind === "Table") {
        await send({ kind, path: target, parent, number }, id => () => unwrap<Receipt>(client.POST("/api/v1/library/tables", { body: { requestID: id, path: target, fields: [{ name: shellText("Name"), kind: "text", primary: true }] } })));
      } else {
        await send({ kind, path: target, parent, number }, id => () => patchWrite(id, `*** Add ${kind === "Folder" ? "Directory" : "File"}: ${target}`));
      }
    } catch (reason) { fail(reason); }
  };
  const createRequested = useEffectEvent((creation: NonNullable<TreeProps["creation"]>) => {
    if (creation.consume()) void create(creation.parent, creation.kind);
  });
  useEffect(() => {
    if (props.creation) createRequested(props.creation);
  }, [props.creation]);
  const performAction = async () => {
    if (!action || busy || write.blocked || action.blocked) return;
    setBusy(true);
    setError("");
    try {
      if (action.op === "move") {
        const parent = action.parent;
        if (!parent?.id || !moveTarget(action.node, parent)) return;
        await send({ kind: "move", path: action.node.path!, parentPath: parent.path }, id => moveLibraryNode(action.node, parent, basename(action.node.path!), id));
        return;
      }
      if (action.subtree) {
        const preview = action.subtree;
        if (preview.blocker) return;
        await send({ kind: "delete", path: preview.path }, id => () => unwrap<Receipt>(client.DELETE("/api/v1/library/files/subtree", { params: {
          query: { nodeID: preview.nodeID, expectedPath: preview.path, ifMatch: preview.etag },
          header: { "Idempotency-Key": id },
        } })));
        return;
      }
      const node = await observedNode(action.node);
      if (node.etag !== action.node.etag || node.definition?.tableETag !== action.node.definition?.tableETag || node.definition?.definitionETag !== action.node.definition?.definitionETag) {
        setAction({ ...await observeAction(action.op, node), parent: action.parent });
        setError({ key: "ChangedWhileConfirming" });
        requestCancelFocus();
        return;
      }
      if (node.kind === "table") {
        const impact = action.impact;
        if (!impact || impact.blockers.length) return;
        await send({ kind: "delete", path: node.path! }, id => () => unwrap<Receipt>(client.DELETE("/api/v1/library/tables/{id}", { params: {
          path: { id: impact.tableID },
          query: { expectedPath: impact.path, ifDefinitionETag: impact.definitionETag, ifTableMatch: impact.tableETag },
          header: { "Idempotency-Key": id },
        } })));
      } else {
        await send({ kind: "delete", path: node.path! }, id => () => patchWrite(id, `*** Delete File: ${action.node.path}\n*** If Match: ${action.node.etag}`));
      }
    } catch (reason) { fail(reason); }
    finally { setBusy(false); }
  };
  const choose = async (entry: LibraryNode) => {
    const attempt = ++actionRead.current;
    try {
      const parent = entry.id ? entry : await readNode({ path: entry.path });
      if (attempt === actionRead.current && action && moveTarget(action.node, parent)) setAction({ ...action, parent });
    } catch (reason) { if (attempt === actionRead.current) fail(reason); }
  };
  const closeAction = (restoreFocus = true) => {
    actionRead.current++;
    if (restoreFocus) focusRow(action?.node.id);
    setAction(undefined);
    setError("");
  };
  const startAction = async (op: TreeAction["op"], node: LibraryNode) => {
    if (write.blocked) return;
    cancelFocusRestore();
    const attempt = ++actionRead.current;
    try {
      const next = await observeAction(op, node);
      if (attempt === actionRead.current) { setAction(next); setError(""); }
    } catch (reason) { if (attempt === actionRead.current) fail(reason); }
  };
  const pageAction = useEffectEvent((request: NonNullable<TreeProps["request"]>) => {
    if (request.consume()) void startAction(request.op, request.node);
  });
  useEffect(() => {
    if (props.request) pageAction(props.request);
  }, [props.request]);
  const enterDropTarget = (entry?: LibraryNode) => {
    clearTimeout(expandTimer.current);
    const eligible = entry && dragging.current && moveTarget(dragging.current, entry);
    setDropTarget(eligible ? entry.id : undefined);
    if (eligible) expandTimer.current = setTimeout(() => expand(entry), 600);
  };
  const restoreFrame = useRef<number | undefined>(undefined);
  const cancelFocusRestore = () => {
    if (restoreFrame.current === undefined) return;
    cancelAnimationFrame(restoreFrame.current);
    restoreFrame.current = undefined;
  };
  useEffect(() => cancelFocusRestore, []);
  const focusRow = (id?: string) => {
    cancelFocusRestore();
    if (!id) return;
    const origin = document.activeElement;
    restoreFrame.current = requestAnimationFrame(() => {
      restoreFrame.current = undefined;
      const active = document.activeElement;
      const moved = !!active && active !== document.body && active !== document.documentElement && active !== origin;
      if (moved) return;
      tree.current?.querySelector<HTMLElement>(`[data-library-node="${CSS.escape(id)}"]`)?.focus();
    });
  };
  const tree = useRef<HTMLUListElement>(null);
  const drop = (entry: LibraryNode) => {
    const source = dragging.current;
    dragging.current = undefined;
    enterDropTarget();
    if (!source || write.blocked || !moveTarget(source, entry)) return;
    expand(entry);
    void Promise.all([readForWrite(source), observedNode(entry)]).then(([node, parent]) =>
      send({ kind: "move", path: node.path!, parentPath: parent.path }, id => moveLibraryNode(node, parent, basename(node.path!), id)),
    ).catch(fail);
  };
  const entries = rootChildren.data?.pages.flat() ?? [];
  const normalizedFilter = filterOpen ? filterQuery.trim() : "";
  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedFilter(normalizedFilter), 120);
    return () => window.clearTimeout(timer);
  }, [normalizedFilter]);
  const titleResults = useQuery({
    queryKey: ["library-library-title-search", debouncedFilter],
    queryFn: ({ signal }) => unwrap<Schemas["http.LibraryNodeMatchResp"][]>(client.GET("/api/v1/library/nodes", {
      params: { query: { nameContains: debouncedFilter, limit: 20 } }, signal,
    })),
    enabled: !!debouncedFilter && normalizedFilter === debouncedFilter,
    retry: false,
    gcTime: 0,
  });
  const contentResults = useQuery({
    queryKey: ["library-library-content-search", debouncedFilter],
    queryFn: ({ signal }) => unwrap<Schemas["http.LibrarySearchResp"]>(client.POST("/api/v1/library/search", {
      body: { query: debouncedFilter, kinds: ["document", "row", "table", "dashboard"], limit: 100 }, signal,
    })),
    enabled: !!debouncedFilter && normalizedFilter === debouncedFilter,
    retry: false,
    gcTime: 0,
  });
  const titleMatches = titleResults.data ?? [];
  const contentMatches = contentResults.data?.items ?? [];
  const searchItems = [
    ...titleMatches.map(match => ({ key: `title:${match.path}`, title: match.name, path: match.path, kind: match.kind, href: undefined as string | undefined, snippet: undefined as string | undefined })),
    ...contentMatches.flatMap(match => {
      const href = libraryLink(match.reference);
      if (!href) return [];
      const key = `content:${match.reference}`;
      if (match.kind !== "row" && titleMatches.some(title => match.path === title.path)) return [];
      return [{ key, title: match.title, path: match.path, kind: match.kind, href, snippet: match.hits[0]?.snippet }];
    }),
  ];
  const searchLoading = normalizedFilter && (normalizedFilter !== debouncedFilter || titleResults.isFetching || contentResults.isFetching);
  const searchError = titleResults.error ?? contentResults.error;
  const branch = { ...props, revealPath, expanded, toggle, rename, renameError: rename?.error, renameSaving: renameOperation.saving, renameErrorID, setRename, startRename, finishRename, startAction, create,
    dropTarget, tipNodeID, setTitleTip, dragSource: () => dragging.current, onDragStart: (entry?: LibraryNode) => { dragging.current = entry; if (!entry) enterDropTarget(); },
    onDragEnter: enterDropTarget, onDrop: drop, fail,
  };
  const subtree = action?.subtree;
  const descendants = subtree ? subtree.count - 1 : 0;
  const blocker = subtree?.blocker;
  const sourceName = blocker ? libraryName({ path: blocker.sourcePath, kind: "table" }) : "";
  const references = blocker ? [{ nodeID: blocker.sourceNodeID, tableName: sourceName, label: `${sourceName} › ${blocker.fieldName}`, targetName: libraryName({ path: blocker.targetName, kind: blocker.targetKind }) }] : action?.references?.map(ref => ({ ...ref, targetName: libraryName(action.node) }));
  const deleteBlocked = !!blocker || !!action?.impact?.blockers.length;
  const documentDelete = action?.op === "delete" && (action.node.kind === "document" || action.node.kind === "dashboard");
  const scrollableTree = Boolean(props.actions && !props.chooseFolder);
  const treeContent = (
    <ul ref={tree} role="tree" aria-label={props.chooseFolder ? (props.namedFolders ? shellText("ChooseFolder") : wt("ChooseFolder")) : shellText("ShellLibrary")} className={cn(scrollableTree && !normalizedFilter ? "min-w-full w-max" : "min-w-0")}>
      {props.chooseFolder && (!props.canChoose || props.canChoose({ path: "/", kind: "directory" })) && <li role="treeitem" aria-label={props.namedFolders ? shellText("ShellLibrary") : "/"} aria-selected={props.selected?.path === "/"}>
        <Button variant="ghost" size="sm" onClick={() => props.onOpen({ path: "/", kind: "directory" })}><Folder />{props.namedFolders ? shellText("ShellLibrary") : "/"}</Button>
      </li>}
      {normalizedFilter ? <>
        {searchItems.map(item => <li key={item.key} role="treeitem" aria-label={item.title} className="min-w-0">
          <button type="button" className="flex min-h-(--tree-row) w-full min-w-0 items-center gap-2 rounded-control px-2 text-left text-[13px] leading-[1.45] hover:bg-hover" onClick={() => item.href ? navigate({ href: item.href }) : item.path && props.onOpen({ path: item.path, kind: item.kind as LibraryNode["kind"] })}>
            {item.kind === "directory" ? <Folder aria-hidden className="size-3.5 shrink-0 text-muted-foreground" /> : item.kind === "table" || item.kind === "row" ? <Table2 aria-hidden className="size-3.5 shrink-0 text-muted-foreground" /> : item.kind === "dashboard" ? <LayoutDashboard aria-hidden className="size-3.5 shrink-0 text-muted-foreground" /> : <FileText aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />}
            <span className="min-w-0 flex-1 truncate">{item.title}</span>
          </button>
          {item.snippet && <p className="truncate px-8 pb-1 text-xs text-muted-foreground">{item.snippet}</p>}
        </li>)}
        {searchLoading && <li role="status" className="px-2 py-1.5 text-xs text-muted-foreground">{wt("Loading")}</li>}
        {!searchLoading && searchError && <li><LoadError resource="search" error={searchError} onRetry={() => { void titleResults.refetch(); void contentResults.refetch(); }} /></li>}
        {!searchLoading && !searchError && !searchItems.length && <li className="px-2 py-1.5 text-xs text-faint">{wt("NoMatches")}</li>}
      </> : entries.filter(entry => entry.path && (!props.chooseFolder || entry.kind === "directory")).map(entry => <Branch key={entry.id ?? entry.path} entry={entry} {...branch} />)}
      {props.actions && !normalizedFilter && !rootChildren.isFetching && !rootChildren.error && !entries.length && <li className="px-2 py-1.5 text-xs text-faint">{shellText("LibraryTreeEmpty")}</li>}
      {rootChildren.error && <li><LoadError resource="directory" error={rootChildren.error} onRetry={() => rootChildren.isFetchNextPageError ? rootChildren.fetchNextPage() : rootChildren.refetch()} /></li>}
      {rootChildren.hasNextPage && <li role="none"><Button disabled={rootChildren.isFetching} onClick={() => void rootChildren.fetchNextPage()}>{shellText(props.actions ? "MoreLibraryItems" : "More")}</Button></li>}
    </ul>
  );
  return <>
    {props.actions && !props.chooseFolder && <div className="group/library flex h-[34px] shrink-0 items-center gap-0.5 border-b border-border-subtle px-2">
      {filterOpen ? (
        <div className="flex min-w-0 flex-1 items-center gap-1">
          <Search aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
          <input
            autoFocus
            type="text"
            value={filterQuery}
            aria-label={shellText("ShellFilterLibrary")}
            placeholder={shellText("ShellFilterLibrary")}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            autoComplete="off"
            onChange={event => setFilterQuery(event.target.value)}
            onKeyDown={event => { if (event.key === "Escape") { setFilterQuery(""); setFilterOpen(false); } }}
            className="h-6 min-w-0 flex-1 bg-transparent text-xs text-foreground placeholder:text-faint outline-none"
          />
          <Button size="icon-sm" variant="ghost" className="size-6 shrink-0" aria-label={shellText("ClearSearch")} title={shellText("ClearSearch")} onClick={() => { setFilterQuery(""); setFilterOpen(false); }}>
            <X className="size-3.5" />
          </Button>
        </div>
      ) : (
        <>
          <button type="button" className="h-6 min-w-0 flex-1 truncate rounded-control text-left text-xs font-semibold text-muted-foreground hover:text-foreground" onClick={() => props.onOpen({ path: "/", kind: "directory" })}>{shellText("ShellLibrary")}</button>
          <Button size="icon-sm" variant="ghost" className="size-6 text-muted-foreground hover:text-foreground" aria-label={shellText("ShellFilterLibrary")} title={shellText("ShellFilterLibrary")} onClick={() => setFilterOpen(true)}>
            <Search className="icon-size-compact" />
          </Button>
        </>
      )}
      <NewMenu className="size-6" label={shellText("New")} onCreate={kind => void create(undefined, kind)} />
    </div>}
    {scrollableTree ? (
      <div data-library-tree-scroll className="min-h-0 min-w-0 flex-1 overflow-x-auto overflow-y-auto overscroll-contain px-1.5 py-1.5">
        {treeContent}
      </div>
    ) : treeContent}
    {error && !action && !editingID && <p role="alert" className="px-2 text-sm text-destructive">{error}</p>}
    {write.state.phase === "unknown" && !action && <WriteView write={write} />}
    {renameOperation.write.state.phase === "unknown" && <WriteView write={renameOperation.write} />}
    {action && <Dialog open onOpenChange={open => { if (!open && !busy && !write.blocked) closeAction(); }}>
      <DialogContent className={cn("max-w-md rounded-dialog wrap-anywhere", documentDelete && "top-[14dvh] max-w-[440px] translate-y-0 gap-3 border-0")} overlayClassName={documentDelete ? "bg-scrim" : undefined} closeLabel={documentDelete || busy || write.blocked ? false : shellText("Close")} onOpenAutoFocus={event => { event.preventDefault(); cancel.current?.focus(); }} onCloseAutoFocus={event => event.preventDefault()}>
        <DialogHeader spacious={documentDelete} title={action.op === "delete" ? formatMessage(
          shellText(descendants && !deleteBlocked ? descendants === 1 ? "DeleteSubtreeOneTitle" : "DeleteSubtreeTitle" : "DeleteItemTitle"),
          { count: descendants, name: libraryName(action.node) },
        ) : shellText("ChooseFolder")}
          description={action.op === "delete" && !deleteBlocked
            ? action.impact ? formatMessage(shellText(action.impact.counts.rows === 1 ? "DeleteOneTableRowEffect" : "DeleteTableEffect"), { count: action.impact.counts.rows })
            : shellText(descendants ? "DeleteSubtreeEffect" : action.node.kind === "directory" ? "DeleteFolderEffect" : action.node.kind === "dashboard" ? "DeleteDashboardEffect" : "DeleteDocumentEffect")
            : undefined} />
        {documentDelete && <p className="flex items-center gap-1 text-sm leading-[1.45] text-faint"><Folder aria-hidden className="icon-size-compact shrink-0" />{action.node.path?.split("/").filter(Boolean).join(" / ")}</p>}
        {action.op === "move" && <LibraryTree chooseFolder namedFolders selected={action.parent} canChoose={entry => moveTarget(action.node, entry)} onOpen={entry => void choose(entry)} />}
        {subtree && descendants > 0 && !deleteBlocked && <ul className="grid gap-1 text-sm text-muted-foreground">
          {subtree.samples.map((sample, index) => <li key={index}>{libraryName({ path: sample.name, kind: sample.kind })}</li>)}
          {descendants > subtree.samples.length && <li>{formatMessage(shellText("DeleteSubtreeMore"), { count: descendants - subtree.samples.length })}</li>}
        </ul>}
        {references?.map(reference => <div key={reference.nodeID}>
          <p role="alert">{formatMessage(shellText("CannotDeleteLinked"), { name: reference.targetName, reference: reference.label })}</p>
          <a className="text-primary underline" href={`/library?nodeID=${encodeURIComponent(reference.nodeID)}`} onClick={event => { event.preventDefault(); closeAction(false); props.onOpen({ id: reference.nodeID, kind: "table" }); }}>{formatMessage(shellText("OpenItem"), { name: reference.tableName })}</a>
        </div>)}
        {deleteBlocked && !references?.length && <p role="alert">{shellText("DeleteBlocked")}</p>}
        {error && <p role="alert">{error}</p>}
        {write.state.phase === "unknown" && <WriteView write={write} />}
        <DialogFooter className={documentDelete ? "mt-1.5" : undefined}>
          <Button ref={cancel} variant="outline" className={documentDelete ? "border-0 bg-transparent px-3.5 text-base leading-[1.45] shadow-[inset_0_0_0_1px_var(--input)] hover:bg-hover hover:shadow-[inset_0_0_0_1px_var(--input)] focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-solid focus-visible:outline-ring" : undefined} disabled={busy || write.blocked} onClick={() => closeAction()}>{shellText("Cancel")}</Button>
          {!deleteBlocked && <Button variant={action.op === "delete" ? "destructive" : "default"} className={documentDelete ? "px-3.5 text-base leading-[1.45] shadow-none" : undefined} disabled={busy || write.blocked || action.blocked || action.op === "move" && !action.parent} onClick={() => void performAction()}>
            {formatMessage(shellText(action.op === "move" ? "Move" : descendants ? "DeleteSubtree" : action.node.kind === "directory" ? "DeleteFolder" : action.node.kind === "table" ? "DeleteTable" : action.node.kind === "dashboard" ? "DeleteDashboard" : "DeleteDocument"), { count: String(subtree?.count) })}
          </Button>}
        </DialogFooter>
      </DialogContent>
    </Dialog>}
  </>;
}

type BranchProps = TreeProps & {
  depth?: number;
  revealPath?: string;
  entry: LibraryNode;
  expanded: Set<string>;
  toggle: (id: string) => void;
  rename?: LibraryRenameDraft;
  renameError?: string;
  renameSaving?: boolean;
  renameErrorID?: string;
  setRename: (state?: LibraryRenameDraft) => void;
  startRename: (entry: LibraryNode) => void;
  finishRename: (commit: boolean) => void;
  startAction: (op: TreeAction["op"], entry: LibraryNode) => void;
  create: (parent: LibraryNode | undefined, kind: typeof kinds[number]) => void;
  dropTarget?: string;
  tipNodeID?: string;
  setTitleTip: (id: string, open: boolean) => void;
  dragSource: () => LibraryNode | undefined;
  onDragStart: (entry?: LibraryNode) => void;
  onDragEnter: (entry?: LibraryNode) => void;
  onDrop: (entry: LibraryNode) => void;
  fail: (reason: unknown) => void;
};

function draggingAllowed(props: BranchProps, target: LibraryNode) {
  const source = props.dragSource();
  return !!source && !!props.actions && !props.chooseFolder && moveTarget(source, target);
}

function Branch(props: BranchProps) {
  const { entry, expanded, toggle, chooseFolder, selected } = props;
  const [menuOpen, setMenuOpen] = useState(false);
  const labelRef = useRef<HTMLSpanElement>(null);
  const handoff = useMenuHandoff();
  const path = entry.path!, key = entry.id ?? path, folder = entry.kind === "directory", open = folder && expanded.has(key);
  const eligible = !chooseFolder || folder && (!props.canChoose || props.canChoose(entry));
  const active = selected?.id ? selected.id === entry.id : selected?.path === path;
  const row = useRef<HTMLLIElement>(null);
  useEffect(() => {
    if (active && !chooseFolder) row.current?.scrollIntoView?.({ block: "nearest" });
  }, [active, chooseFolder]);
  const target = !!entry.id && props.dropTarget === entry.id;
  const editing = props.rename && props.rename.node.id === entry.id;
  const label = libraryName(entry);
  const accessibleName = chooseFolder && !props.namedFolders ? path : label;
  const horizontalScroll = Boolean(props.actions && !chooseFolder);
  const isTruncated = () => {
    const el = labelRef.current;
    if (!el) return false;
    if (el.scrollWidth > el.clientWidth) return true;
    const scroller = el.closest<HTMLElement>("[data-library-tree-scroll]");
    return Boolean(scroller && scroller.clientWidth > 0 && el.getBoundingClientRect().right > scroller.getBoundingClientRect().right);
  };
  const showTitleTip = props.tipNodeID === key && !editing && !menuOpen;
  const keys = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key === "Escape") { props.setTitleTip(key, false); return; }
    if (event.target !== event.currentTarget && !(event.target instanceof HTMLElement && event.target.hasAttribute("data-library-open") && event.target.closest('[role="treeitem"]') === event.currentTarget)) return;
    const current = event.currentTarget;
    const rows = Array.from(current.closest('[role="tree"]')!.querySelectorAll<HTMLElement>('[role="treeitem"]'));
    if (event.key === "Enter" || event.key === " ") { if (eligible) props.onOpen(entry); }
    else if (event.key === "F2" && props.actions && !chooseFolder) { event.preventDefault(); props.startRename(entry); }
    else if ((event.key === "Delete" || event.key === "Backspace") && props.actions && !chooseFolder) { event.preventDefault(); props.startAction("delete", entry); }
    else if (event.key === "F10" && event.shiftKey && props.actions && !chooseFolder) { event.preventDefault(); setMenuOpen(true); }
    else if (event.key === "ArrowRight" && folder) { if (!open) toggle(key); else current.querySelector<HTMLElement>('[role="group"] [role="treeitem"]')?.focus(); }
    else if (event.key === "ArrowLeft") { if (open) toggle(key); else current.parentElement?.closest<HTMLElement>('[role="treeitem"]')?.focus(); }
    else if (event.key === "ArrowDown" || event.key === "ArrowUp") rows[rows.indexOf(current) + (event.key === "ArrowDown" ? 1 : -1)]?.focus();
    else return;
    event.stopPropagation(); event.preventDefault();
  };
  const Icon = folder ? Folder : entry.kind === "table" ? Table2 : entry.kind === "dashboard" ? LayoutDashboard : FileText;
  return <li ref={row} role="treeitem" aria-label={accessibleName} aria-expanded={folder ? open : undefined} aria-selected={active} data-library-node={entry.id} tabIndex={0} draggable={props.actions && !chooseFolder && !props.rename}
    onFocus={event => { if (event.target === event.currentTarget && isTruncated()) props.setTitleTip(key, true); }}
    onBlur={event => { if (!event.currentTarget.contains(event.relatedTarget as Node | null)) props.setTitleTip(key, false); }}
    onDragStart={event => { if (!props.actions || chooseFolder) return; event.stopPropagation(); props.setTitleTip(key, false); event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData("application/x-morning-library", path); props.onDragStart(entry); }}
    onDragEnd={event => { event.stopPropagation(); props.onDragStart(); }}
    onDragOver={event => {
      event.stopPropagation();
      if (draggingAllowed(props, entry)) {
        event.preventDefault();
        if (event.dataTransfer) event.dataTransfer.dropEffect = "move";
      } else if (props.dragSource() && event.dataTransfer) event.dataTransfer.dropEffect = "none";
    }}
    onDragEnter={event => { event.stopPropagation(); if (!event.currentTarget.contains(event.relatedTarget as Node | null)) props.onDragEnter(entry); }}
    onDragLeave={event => { event.stopPropagation(); if (!event.currentTarget.contains(event.relatedTarget as Node | null)) props.onDragEnter(); }}
    onDrop={event => { event.stopPropagation(); if (draggingAllowed(props, entry)) { event.preventDefault(); props.onDrop(entry); } }}
    onKeyDown={keys} onContextMenu={event => { if (props.actions && !chooseFolder && !(event.target instanceof HTMLInputElement)) { event.preventDefault(); event.stopPropagation(); props.setTitleTip(key, false); setMenuOpen(true); } }} className="rounded-control focus-visible:outline-ring">
    <div style={{ paddingInlineStart: (props.depth ?? 0) * 12 }} className={cn("group/row flex h-(--tree-row) items-center gap-1 rounded-control", horizontalScroll ? "min-w-full w-max" : "min-w-0", active ? "sidebar-active" : "hover:bg-hover", target && "bg-primary-soft ring-1 ring-inset ring-primary")}>
      {folder ? <Button type="button" size="icon-sm" variant="ghost" className="size-6 shrink-0" aria-label={`${(chooseFolder && !props.namedFolders ? wt : shellText)(open ? "Collapse" : "Expand")} ${accessibleName}`} onClick={() => toggle(key)}>{open ? <ChevronDown className="icon-size-compact icon-faint" /> : <ChevronRight className="icon-size-compact icon-faint" />}</Button> : <span className="w-6 shrink-0" />}
      {editing ? <RenameInput {...props} /> : <Tip content={label} side="top" align="start" open={showTitleTip} onOpenChange={next => props.setTitleTip(key, next && isTruncated())} className="wrap-anywhere">
        <button data-library-open type="button" title={label} className={cn("flex h-full items-center gap-1.5 rounded-control pr-1 text-left text-[13px] leading-[1.45] disabled:text-muted-foreground", horizontalScroll ? "flex-1 whitespace-nowrap" : "min-w-0 flex-1")} aria-label={accessibleName} disabled={!eligible} onClick={() => { props.setTitleTip(key, false); props.onOpen(entry); }}><Icon aria-hidden className="size-3.5 icon-muted shrink-0" /><span ref={labelRef} data-library-label title={label} className={horizontalScroll ? "whitespace-nowrap" : "truncate"}>{label}</span></button>
      </Tip>}
      {props.actions && !chooseFolder && <>
        <DropdownMenu open={menuOpen} onOpenChange={setMenuOpen}>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon-sm" className={rowAction} aria-label={`${shellText("Actions")} ${label}`} title={shellText("Actions")}><Ellipsis /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" onCloseAutoFocus={handoff.close}>
            <DropdownMenuItem onSelect={() => handoff.select(() => props.startRename(entry))}><SquarePen />{shellText("Rename")}</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => props.startAction("move", entry)}><Move />{shellText("MoveTo")}</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => void (async () => {
              await copyTextToClipboard(shareableLibraryURL({ id: entry.id, path, kind: entry.kind }));
            })().catch(() => props.fail(new LocalizedError(() => shellText("CopyPageLinkFailed"), "CopyPageLinkFailed")))}><Link />{shellText("CopyLink")}</DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem destructive onSelect={() => props.startAction("delete", entry)}><Trash2 />{shellText("DeleteEllipsis")}</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
        {folder && <NewMenu className={rowAction} label={`${shellText("New")} ${label}`} onCreate={kind => props.create(entry, kind)} />}
      </>}
    </div>
    {editing && props.renameError && <p id={props.renameErrorID} role="alert" className="ml-6 text-xs text-destructive">{props.renameError}</p>}
    {open && <BranchChildren {...props} />}
  </li>;
}

function RenameInput({ entry, rename, renameError, renameErrorID, renameSaving, setRename, finishRename }: Pick<BranchProps, "entry" | "rename" | "renameError" | "renameErrorID" | "renameSaving" | "setRename" | "finishRename">) {
  const cancelled = useRef(false);
  return <Input className="h-6 min-w-0 px-1 text-[13px]" data-library-rename autoFocus aria-label={shellText("Rename")} aria-invalid={!!renameError} aria-describedby={renameError ? renameErrorID : undefined} readOnly={renameSaving} value={rename?.value ?? ""} onFocus={event => event.currentTarget.select()} onChange={event => setRename({ ...rename, node: rename?.node ?? entry, value: event.target.value, error: undefined })} onBlur={() => {
    if (cancelled.current) { cancelled.current = false; return; }
    if (!renameError) void finishRename(true);
  }} onKeyDown={event => {
    if (event.nativeEvent.isComposing || renameSaving) return;
    if (event.key === "Enter") { event.preventDefault(); void finishRename(true); }
    if (event.key === "Escape") { event.preventDefault(); cancelled.current = true; finishRename(false); }
  }} />;
}

function BranchChildren(props: BranchProps) {
  const { entry, chooseFolder } = props;
  const depth = (props.depth ?? 0) + 1;
  const indent = { paddingInlineStart: depth * 12 + 28 };
  const children = useLibraryChildren(entry.path!, entry.id, true, props.actions ? 200 : 100);
  useRevealChild(children, entry.path!, props.revealPath);
  const items = children.data?.pages.flat().filter(child => !chooseFolder || child.kind === "directory");
  return <ul role="group">
    {items?.map(child => <Branch {...props} depth={depth} entry={child} key={child.id ?? child.path} />)}
    {children.isPending && !items?.length && <li role="status" style={indent} className="py-1 text-sm text-muted-foreground">{wt("Loading")}</li>}
    {children.error && <li style={indent}><LoadError resource="directory" error={children.error} onRetry={() => children.isFetchNextPageError ? children.fetchNextPage() : children.refetch()} /></li>}
    {!children.isFetching && !children.error && !items?.length && <li style={indent} className="py-1 text-sm text-muted-foreground">{wt(chooseFolder && children.data?.pages.flat().length ? "NoMatches" : "Empty")}</li>}
    {children.hasNextPage && !children.error && <li style={indent}><Button size="sm" disabled={children.isFetching} onClick={() => void children.fetchNextPage()}>{shellText(props.actions ? "MoreLibraryItems" : "More")}</Button></li>}
  </ul>;
}
