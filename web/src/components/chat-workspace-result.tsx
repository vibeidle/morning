import { Bot, FileText, LayoutDashboard, MessageSquare, Play, Puzzle, Table2, Zap } from "lucide-react";
import { useEffect, useId, useRef, useState, type ComponentProps, type ReactNode } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import ReactMarkdown from "react-markdown";
import type { Element, Root, RootContent } from "hast";
import { useChatPluginPeek } from "@/components/chat-plugin-peek";
import { pt } from "@/locales/plugins";
import { ApiError, client, unwrap, errorMessage, type AgentEntry } from "@/lib/api";
import { useLeaveGuard } from "@/lib/leave-guard";
import {
  additionFields,
  hasOriginalPath,
  isProductCardCall,
  itemOutcome,
  originalAdditions,
  originalCall,
  originalTargets,
  originalViewRefs,
  readScript,
  recordedPatchArguments,
  recordedWrites,
  runCall,
  type CallBlock,
  type OriginalCall,
  type OriginalWrite,
} from "@/lib/chat-workspace-history";
import { runDetailQuery, runTitle } from "@/lib/runs";
import { useWorkspaceNode, workspaceKeys } from "@/lib/workspace-listing";
import { numberToken } from "@/lib/workspace-values";
import { formatDuration, formatRelative } from "@/lib/utils";
import {
  basename,
  moveWorkspaceNode,
  missingResource,
  moveTarget,
  observedNode,
  object,
  readReceipt,
  workspaceLink,
  readNode,
  type WorkspaceNode,
} from "@/lib/workspace";
import { ReceiptStatus, ProblemView, ReceiptView, WriteView, useWorkspaceWrite } from "@/components/workspace/write";
import { TableCoreGridWithWrites } from "@/components/table/grid";
import { useCellWrites } from "@/components/table/writes";
import { Button, buttonVariants } from "@/components/ui/button";
import { LoadError } from "@/components/ui/display";
import { StatusBadge, statusLabel, TechInfo } from "@/components/common";
import { LibraryTree } from "@/components/workspace/library-tree";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { wt, workspaceNoticeText, type WorkspaceCopyKey } from "@/locales/workspace";
import { LocalizedError } from "@/locales/localized-error";
import { shared } from "@/locales/shared";

function PendingWrite() {
  useLeaveGuard({ shouldBlockFn: () => true, shouldBlockReload: () => true, enableBeforeUnload: true });
  return null;
}

function ResultFile({ id, rows }: { id: string; rows: Set<string> }) {
  const router = useRouter({ warn: false });
  const node = useWorkspaceNode({ nodeID: id });
  const current = node.isFetchedAfterMount && !node.error ? node.data : undefined;
  const tableWrites = useCellWrites(id);
  const [tableViewETags, setTableViewETags] = useState<Record<string, string>>({});
  const [tableReceipt, setTableReceipt] = useState<Awaited<ReturnType<typeof tableWrites.check>>>();
  const [tableReceiptError, setTableReceiptError] = useState<{ key: WorkspaceCopyKey } | { message: string }>();
  const unknownCell = Object.entries(tableWrites.pending).find(([, item]) => item.state === "unknown");
  const [moving, setMoving] = useState<WorkspaceNode>(),
    [destination, setDestination] = useState<WorkspaceNode>(),
    [preferenceError, setPreferenceError] = useState<{ key: WorkspaceCopyKey } | { message: string }>();
  const [preparing, setPreparing] = useState(false);
  const destinationRequest = useRef(0);
  const write = useWorkspaceWrite((r) => {
    setMoving(undefined);
    if (r?.status === "committed") {
      void node.refetch();
    }
  });
  async function prepare(n: WorkspaceNode) {
    if (preparing || write.blocked) return;
    setPreparing(true);
    setPreferenceError(undefined);
    setDestination(undefined);
    write.dismiss();
    try {
      setMoving(await observedNode(n));
    } catch (e) {
      setPreferenceError({ message: errorMessage(e) });
      void node.refetch();
    } finally {
      setPreparing(false);
    }
  }
  async function chooseDestination(entry: WorkspaceNode) {
    const request = ++destinationRequest.current;
    setDestination(undefined);
    setPreferenceError(undefined);
    try {
      const parent = entry.id ? entry : await readNode({ path: entry.path });
      if (request === destinationRequest.current && parent.id && moving && moveTarget(moving, parent)) setDestination(parent);
    } catch (e) {
      if (request === destinationRequest.current) setPreferenceError({ message: errorMessage(e) });
    }
  }
  const tableMounted = current?.kind === "table";
  return (
    <div className="min-w-0 space-y-2 border-t py-2">
      {router && (preparing || write.blocked || (!tableMounted && (Object.keys(tableWrites.pending).length > 0 || !!tableWrites.deletion || !!tableWrites.duplicate))) && <PendingWrite />}
      {!current && !node.error && <p role="status">{wt("Loading")}</p>}
      {node.error && (
        <LoadError resource="files" error={node.error} onRetry={() => node.refetch()}>{[missingResource(node.error) && wt("TargetGone"), id].filter(Boolean).join(" · ")}</LoadError>
      )}
      {current && (
        <>
          <IdentityLink reference={`morning://files/${encodeURIComponent(id)}`}>
            {wt("OpenLibrary")} · <code>{current.path}</code>
          </IdentityLink>
          <RowLinks id={id} rows={rows} />
        </>
      )}
      {current?.kind === "table" ? (
      <div className="max-h-80 overflow-auto">
          <p className="text-xs text-muted-foreground">{wt("CurrentTable")}</p>
          <TableCoreGridWithWrites key={current.id} node={current} viewETags={tableViewETags} onViewETagChange={(viewID, viewETag) => setTableViewETags(pins => ({ ...pins, [viewID]: viewETag }))} preview pageSize={10} writes={tableWrites} />
        </div>
      ) : null}
      {unknownCell && <section role="alert" className="space-y-2 border-t p-2 text-sm"><p>{wt("UnknownHint")}</p><code>{unknownCell[1].requestID}</code>{tableReceiptError && <p>{workspaceNoticeText(tableReceiptError)}</p>}<Button size="sm" onClick={() => { const [rowID, fieldID] = unknownCell[0].split("\u0000"); setTableReceiptError(undefined); void tableWrites.check(rowID, fieldID).then(setTableReceipt).catch(error => setTableReceiptError({ key: missingResource(error) ? "MissingReceipt" : "WriteFailed" })); }}>{wt("CheckReceipt")}</Button></section>}
      {tableReceipt && <ReceiptView receipt={tableReceipt} />}
      {current?.kind === "document" && (
        <>
          <pre className="max-h-32 overflow-auto whitespace-pre-wrap text-xs">
            {current.content?.slice(0, 2048)}
            {(current.content?.length ?? 0) > 2048 && `\n${wt("PreviewCut")}`}
          </pre>
          <ViewLinks refs={originalViewRefs(current.content)} />
        </>
      )}
      {current && ["table", "document", "dashboard"].includes(current.kind!) && (
        <Button
          variant="outline"
          size="sm"
          disabled={preparing || write.blocked}
          onClick={() => {
            if (moving) {
              destinationRequest.current++;
              setMoving(undefined);
            } else void prepare(current);
          }}
        >
          {wt(moving ? "Cancel" : "MoveToFolder")}
        </Button>
      )}
      {moving && (
        <div className="space-y-2">
          <LibraryTree
            chooseFolder
            selected={destination}
            canChoose={(entry) => moveTarget(moving, entry)}
            onOpen={(entry) => void chooseDestination(entry)}
          />
          <code className="block break-all">
            {moving.path} → {destination && `${destination.path?.replace(/\/$/, "")}/${basename(moving.path!)}`}
          </code>
          <code className="block break-all">
            {moving.id} · {moving.etag}
          </code>
          <Button
            size="sm"
            disabled={!destination || write.blocked}
            onClick={() => {
              if (!destination) return;
              void write.begin((id) => moveWorkspaceNode(moving, destination, basename(moving.path!), id));
            }}
          >
            {wt(moving.kind === "table" ? "MoveTable" : moving.kind === "dashboard" ? "MoveDashboard" : "MoveDocument")}
          </Button>
        </div>
      )}
      <WriteView write={write} />
      {preferenceError && <p role="alert">{workspaceNoticeText(preferenceError)}</p>}
    </div>
  );
}

function IdentityLink({ reference, children, className = "block break-all text-xs underline" }: { reference: string; children: ReactNode; className?: string }) {
  const router = useRouter({ warn: false });
  const href = workspaceLink(reference);
  if (!href) return null;
  return router ? (
    <Link to={href} className={className}>
      {children}
    </Link>
  ) : (
    <a href={href} className={className}>
      {children}
    </a>
  );
}

function RowLinks({ id, rows }: { id: string; rows: Set<string> }) {
  return [...rows].map((row) => (
    <IdentityLink key={row} reference={`morning://tables/${encodeURIComponent(id)}/rows/${encodeURIComponent(row)}`}>
      {wt("OriginalRow")} · {row}
    </IdentityLink>
  ));
}

function ViewLinks({ refs }: { refs: string[] }) {
  return [...new Set(refs)].map((ref) =>
    ref.startsWith("morning://plugins/") && !/\s/.test(ref) ? (
      workspaceLink(ref)?.startsWith("/plugins/") && (
        <IdentityLink key={ref} reference={ref}>
          {wt("ViewReference")} · {ref}
        </IdentityLink>
      )
    ) : (
      <ReactMarkdown
        key={ref}
        rehypePlugins={[onlyViewLinks]}
        urlTransform={(url) => url}
        components={{
          a: ({ href }) =>
            href && (
              <IdentityLink reference={href}>
                {wt("ViewReference")} · {href}
              </IdentityLink>
            ),
        }}
      >
        {ref}
      </ReactMarkdown>
    ),
  );
}

function onlyViewLinks() {
  return (tree: Root) => {
    const links = new Map<string, Element>();
    function collect(node: RootContent) {
      if (node.type !== "element") return;
      const href = node.properties.href;
      if (node.tagName === "a" && typeof href === "string" && workspaceLink(href)?.startsWith("/plugins/")) links.set(href, node);
      else node.children.forEach(collect);
    }
    tree.children.forEach(collect);
    tree.children = [...links.values()];
  };
}

function OriginalOutput({ value }: { value: unknown }) {
  if (value === undefined) return null;
  const json = JSON.stringify(value, null, 2);
  return (
    <div className="space-y-1 text-xs">
      <strong>{wt("OriginalOutput")}</strong>
      {value === null || typeof value !== "object" || numberToken(value) ? (
        <pre className="whitespace-pre-wrap break-all">{json}</pre>
      ) : (
        Object.entries(object(value)).map(([key, data]) =>
          typeof data === "string" || numberToken(data) || typeof data === "boolean" || data === null || key === "limitations" ? (
            <p key={key} className="break-all">
              <code>{key}</code>: {typeof data === "string" ? data : JSON.stringify(data)}
            </p>
          ) : null,
        )
      )}
      <TechInfo title={wt("JSON")} items={[[wt("OriginalOutput"), json]]} />
      <ViewLinks refs={originalViewRefs(value)} />
    </div>
  );
}

function HistoryReadError(props: ComponentProps<typeof LoadError>) {
  if (!(props.error instanceof ApiError && props.error.status === 403)) return <LoadError {...props} />;
  return <div className="space-y-1 text-sm">
    <p>{shared.noReadPermission(shared.resources[props.resource])}</p>
    <details className="text-xs text-muted-foreground"><summary>{shared.details}</summary><p className="whitespace-pre-wrap wrap-anywhere">{errorMessage(props.error)}</p></details>
  </div>;
}

function HistoryReceipt({
  write,
  lookup,
  reading,
  readError,
  missingNow,
}: {
  write: OriginalWrite;
  lookup: () => void;
  reading: boolean;
  readError: Error | null;
  missingNow?: boolean;
}) {
  const receipt = write.receipt;
  const source = write.patchSource;
  const input = useQuery({
    queryKey: ["agententry", source?.step],
    queryFn: () => unwrap<AgentEntry>(client.GET("/api/v1/agententries/{entryID}", { params: { path: { entryID: source!.step } } })),
    enabled: !!source && !!receipt?.items?.some((item) => item.action === "update" && item.sectionIndex !== undefined && item.status === "applied"),
    select: (entry) => source && recordedPatchArguments(entry, source),
    retry: false,
    staleTime: Infinity,
  });
  return (
    <div className="min-w-0 space-y-1 text-xs">
      <strong>{wt("OriginalReceipt")}</strong>{" "}
      {receipt && <ReceiptStatus receipt={receipt} />}
      {receipt?.status === "failed" && <p>{wt("NothingSaved")}</p>}
      {(receipt?.currentResourceMissing || missingNow) && <p>{wt("TargetGone")}</p>}
      {!receipt && !readError && <p>{wt(reading ? "Loading" : "WriteUnavailable")}</p>}
      <ProblemView problem={receipt?.error} />
      {input.error && <HistoryReadError resource="agentEntry" error={input.error} onRetry={() => input.refetch()} />}
      <ol className="space-y-1">
        {receipt?.items?.map((item, index) => {
          const outcome = itemOutcome(receipt, item, write.args ?? input.data);
          return (
            <li key={index} className="break-all">
              <span>
                {outcome && !(outcome === "FileChanged" && input.isFetching)
                  ? wt(outcome)
                  : item.status === "rolled_back"
                    ? wt("RolledBack")
                    : item.status === "not_executed"
                      ? wt("NotExecuted")
                      : statusLabel(item.status)}
              </span>{" "}
              ·{" "}
              <code>
                {item.action} {item.nodeID} {item.rowID} {item.fieldID} {item.viewID} {item.path}{" "}
                {item.count !== undefined && `× ${item.count}`} {item.rowIDs?.join(", ")}
              </code>
              {outcome && outcome !== "Deleted" && item.path && !item.nodeID && <p>{wt("NoIdentity")}</p>}
              {item.old !== undefined && <p>old: {JSON.stringify(item.old)}</p>}
              {item.oldMissing && <p>oldMissing: {JSON.stringify(item.oldMissing)}</p>}
              {item.values !== undefined && <p>values: {JSON.stringify(item.values)}</p>}
              <ProblemView problem={item.error} />
              {item.error?.validOptions && <p>{item.error.validOptions.join(", ")}</p>}
            </li>
          );
        })}
      </ol>
      <TechInfo items={[[wt("RequestID"), write.id], [wt("OriginalDetails"), write.raw ?? (receipt && JSON.stringify(receipt, null, 2))]]} />
      {readError ? <HistoryReadError resource="receipt" error={readError} onRetry={lookup} /> : <Button variant="link" size="sm" onClick={lookup}>
        {wt("CheckReceipt")}
      </Button>}
    </div>
  );
}

export function CallHistory({ call: original, sessionID }: { call: OriginalCall; sessionID?: string }) {
  const cardID = useId();
  const [additionDisclosure, setAdditionDisclosure] = useState({ open: false, opening: 0 });
  const additionsOpen = additionDisclosure.open;
  const [currentOpen, setCurrentOpen] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const compact = !!sessionID && !!original.runID;
  const run = useQuery({
    ...runDetailQuery(original.runID ?? ""),
    enabled: compact,
    retry: false,
  });
  const call = sessionID && original.runID && run.data?.id === original.runID ? runCall(run.data) : original;
  const tree = useQuery({
    queryKey: ["chat-original-script", call.scriptID],
    queryFn: () => readScript(call.scriptID!),
    enabled: !!call.scriptID,
    retry: false,
  });
  const evidence = recordedWrites(call, tree.error ? undefined : tree.data);
  const reads = useQueries({
    queries: evidence.writes.map((write) => ({
      queryKey: ["chat-original-write", write.id],
      queryFn: async () => {
        const receipt = await readReceipt(write.id);
        if (receipt.requestID !== write.id) throw new LocalizedError(() => wt("ReadMismatch"));
        return receipt;
      },
      enabled: !write.receipt,
      retry: false,
    })),
  });
  const mains = evidence.writes.map((write, index) =>
    write.receipt && ["committed", "partial", "failed"].includes(write.receipt.status)
      ? write.receipt
      : (reads[index].data ?? write.receipt),
  );
  const writes = evidence.writes.map((write, index) => ({ ...write, receipt: mains[index] }));
  const { nodes, saved, verified } = originalTargets(writes, evidence.targets);
  const additions = compact ? originalAdditions(writes, saved) : [];
  const additionNodes = additionsOpen ? [...new Set(additions.map(item => item.nodeID))] : [];
  const additionReads = useQueries({ queries: additionNodes.map(nodeID => ({
    queryKey: ["chat-addition-node", cardID, additionDisclosure.opening, nodeID],
    queryFn: ({ signal }) => readNode({ nodeID }, signal),
    retry: false,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })) });
  const writtenNodes = new Set([...saved].map(key => key.split("/")[0]));
  const candidates = compact ? [...nodes.keys()].filter(id => !writtenNodes.size || writtenNodes.has(id)) : [];
  const nodeReads = useQueries({ queries: candidates.map(nodeID => ({ queryKey: workspaceKeys.node({ nodeID }), queryFn: () => readNode({ nodeID }), retry: false, refetchOnMount: "always" as const })) });
  const tables = nodeReads.flatMap(query => query.isSuccess && query.data.kind === "table" ? [query.data] : []);
  const table = tables.length === 1 && !nodeReads.some(query => query.isPending) ? tables[0] : undefined;
  const identityUnreadable = tables.length > 0 && tree.error instanceof ApiError && tree.error.status === 404;
  const waiting = (!!call.scriptID && tree.isPending) || (compact && run.isPending);
  const history = (
      <div className="space-y-2">
        <h3 className="text-sm font-semibold">{wt("ThisCall")}</h3>
        <p className="break-all text-xs">
          {call.name} {call.status && <>{wt("OriginalStatus")}: <StatusBadge status={call.status} /></>}
        </p>
        {call.targets.map(({ ref, rowID }) => (
          <p key={`${ref.nodeID}/${rowID ?? ""}`} className="break-all text-xs">
            <code>
              {ref.admissionPath} · {ref.nodeID} {rowID}
            </code>
          </p>
        ))}
        {!call.writes.length && <OriginalOutput value={evidence.output} />}
        {call.limitations?.map((line, index) => (
          <p key={index} className="text-xs">
            {line}
          </p>
        ))}
        {waiting ? <p role="status">{wt("Loading")}</p> : evidence.unavailable && <p>{wt("WriteUnavailable")}</p>}
        {run.error && <HistoryReadError resource="run" error={run.error} onRetry={() => run.refetch()} />}
        {tree.error && !identityUnreadable && <HistoryReadError resource="script" error={tree.error} onRetry={() => tree.refetch()} />}
        {writes.map((write, index) => (
          <div key={write.id}>
            <HistoryReceipt
              write={write}
              reading={reads[index].isFetching}
              readError={reads[index].error}
              missingNow={reads[index].data?.currentResourceMissing}
              lookup={() => void reads[index].refetch()}
            />
          </div>
        ))}
        {saved.size > 0 && (
          <p className="break-all text-xs">
            <strong>{wt("SavedCall")}</strong>: {[...saved].map((id) => id.replace(/\/$/, "")).join(", ")}
          </p>
        )}
        {verified && !evidence.unavailable && <p>{wt("NoRowsSaved")}</p>}
      </div>
  );
  const current = <>
      {!waiting && !nodes.size && (call.pathOnly || (!writes.length && hasOriginalPath(evidence.output))) && <p>{wt("NoIdentity")}</p>}
      {nodes.size > 0 && <h3 className="text-sm font-semibold">{wt("CurrentTarget")}</h3>}
      {[...nodes].map(([id, rows], index) =>
        index < 5 ? (
          <ResultFile key={id} id={id} rows={rows} />
        ) : (
          <div key={id}>
            <IdentityLink reference={`morning://files/${encodeURIComponent(id)}`}>
              {wt("OpenLibrary")} · {id}
            </IdentityLink>
            <RowLinks id={id} rows={rows} />
          </div>
        ),
      )}
      {nodes.size > 5 && <p className="text-xs">{wt("PreviewLimit")}</p>}
  </>;
  if (!compact) return <section aria-label={wt("ThisCall")} className="min-w-0 space-y-3 rounded-md border p-3">{history}{current}</section>;

  const tableName = table?.definition?.name || table?.path?.split("/").at(-1)?.replace(/\.data$/, "");
  const hasCount = !!tableName && additions.length > 0 && additions.every(item => item.nodeID === table?.id);
  const source = run.data ? runTitle(run.data, run.data.config) : shared.run;
  const status = call.status;
  const summary = "w-fit cursor-pointer text-xs font-medium text-muted-foreground";
  return <section aria-label={shared.runResult} className="min-w-0 space-y-2 rounded-lg border bg-card p-3 text-sm">
    <div className="flex items-start gap-3">
      <div className="min-w-0 flex-1 wrap-anywhere">
        <h3 className="font-semibold">{hasCount ? shared.addedTo(additions.length, tableName) : statusLabel(status) || shared.runResult}</h3>
        <p className="text-xs text-muted-foreground">{[source, formatRelative(run.data?.startedAt), formatDuration(run.data?.startedAt, run.data?.finishedAt)].filter(Boolean).join(" · ")}</p>
        {hasCount && status !== "succeeded" && <StatusBadge status={status} />}
      </div>
      {table?.id && <IdentityLink className={buttonVariants({ variant: "outline", size: "sm" })} reference={`morning://files/${encodeURIComponent(table.id)}`}>{shared.openTable}</IdentityLink>}
    </div>
    {waiting ? <p role="status">{wt("Loading")}</p> : identityUnreadable ? <div><p role="status">{shared.unverifiableOriginalWrite}</p><Button size="sm" variant="link" onClick={() => tree.refetch()}>{shared.retry}</Button></div>
      : evidence.unavailable && !tree.error && <p>{wt("WriteUnavailable")}</p>}
    {run.error && <HistoryReadError resource="run" error={run.error} onRetry={() => run.refetch()} />}
    {tree.error && !identityUnreadable && <HistoryReadError resource="script" error={tree.error} onRetry={() => tree.refetch()} />}
    {additions.length > 0 && <details onToggle={event => {
      if (event.target !== event.currentTarget) return;
      const open = event.currentTarget.open;
      setAdditionDisclosure(state => ({ open, opening: state.opening + Number(open) }));
    }}>
      <summary className={summary}>{shared.additions}</summary>
      {additionsOpen && additions.map(item => {
        const query = additionReads[additionNodes.indexOf(item.nodeID)];
        const node = query?.isSuccess ? query.data : undefined;
        const { title, attributes, technical } = additionFields(item, node?.kind === "table" && node.id === item.nodeID ? node.definition : undefined);
        const name = title || shared.addedRow;
        return <div key={`${item.nodeID}/${item.rowID}`} className="space-y-1 border-t py-2">
          <div className="flex flex-wrap items-center gap-2"><h4 className="font-semibold wrap-anywhere">{name}</h4>
            <div className="ml-auto"><IdentityLink reference={`morning://tables/${encodeURIComponent(item.nodeID)}/rows/${encodeURIComponent(item.rowID)}`}>{shared.viewRow} · {name}</IdentityLink></div>
          </div>
          {attributes.map(([field, value], index) => <p key={index} className="max-h-24 overflow-auto text-xs text-muted-foreground wrap-anywhere">{field}: {value}</p>)}
          <TechInfo title={shared.rowTechnicalInfo} items={technical} />
        </div>;
      })}
    </details>}
    {!!nodes.size && <details onToggle={event => { if (event.currentTarget.open) setCurrentOpen(true); }}>
      <summary className={summary}>{shared.currentTable}</summary>{currentOpen && current}
    </details>}
    <TechInfo items={[[shared.runID, call.runID], ...writes.flatMap(write => [[wt("RequestID"), write.id], [wt("OriginalDetails"), write.raw ?? JSON.stringify(write.receipt)]] as [string, string][])]}>
      {call.runID && <a href={`/runs/${encodeURIComponent(call.runID)}`} className="text-xs underline">{shared.resources.run}</a>}
      <details onToggle={event => setHistoryOpen(event.currentTarget.open)}><summary className={summary}>{shared.executionDetails}</summary>{historyOpen && history}</details>
    </TechInfo>
  </section>;
}

export function ChatWorkspaceResult({ sessionID, status, ...block }: CallBlock & { sessionID: string; status?: string }) {
  const call = originalCall(block, status);
  return call ? <CallHistory call={call} sessionID={sessionID} /> : null;
}

function isDocumentOperation(callName: string, item: { action: string; rowID?: string; sectionIndex?: number }) {
  if (callName.startsWith("doc.") || item.sectionIndex !== undefined) return true;
  if (item.rowID || item.action === "insert" || item.action === "deleteWhere" || callName.startsWith("table.")) return false;
  return item.action === "update" || item.action === "write" || item.action === "delete" || item.action === "rmdir" || item.action === "move" || item.action === "movedir";
}

function summarizeReceiptItems(callName: string, writes: OriginalWrite[], verified: boolean): string {
  if (!writes.length) return "";
  let inserted = 0;
  let rowsUpdated = 0;
  let rowsDeleted = 0;
  let docReplacements = 0;
  let docUpdated = 0;
  let filesDeleted = 0;
  let written = 0;
  let moved = 0;
  let defChanged = 0;
  let anyFailed = false;
  let anyPartial = false;
  let anyUnknown = false;

  for (const write of writes) {
    const receipt = write.receipt;
    if (!receipt) {
      anyUnknown = true;
      continue;
    }
    if (receipt.status === "failed") anyFailed = true;
    else if (receipt.status === "partial") anyPartial = true;
    else if (receipt.status === "outcome_unknown" || receipt.status === "in_progress") anyUnknown = true;
    for (const item of receipt.items ?? []) {
      if (item.status === "failed") anyPartial = true;
      const outcome = itemOutcome(receipt, item, write.args);
      const isDoc = isDocumentOperation(callName, item);
      if (outcome === "Inserted") inserted += item.count ?? 1;
      else if (outcome === "Updated") {
        if (isDoc) {
          if (typeof item.count === "number" && item.count > 0) docReplacements += item.count;
          else docUpdated += 1;
        } else {
          rowsUpdated += item.count ?? 1;
        }
      } else if (outcome === "Deleted") {
        if (isDoc) filesDeleted += 1;
        else rowsDeleted += item.count ?? 1;
      } else if (outcome === "Written") written += 1;
      else if (outcome === "Moved") moved += 1;
      else if (outcome === "DefinitionChanged") defChanged += 1;
    }
  }

  const parts: string[] = [];
  if (inserted > 0) parts.push(formatMessage(assistantText.productCardRowsAdded, { count: inserted }));
  if (rowsUpdated > 0) parts.push(formatMessage(assistantText.productCardRowsUpdated, { count: rowsUpdated }));
  if (rowsDeleted > 0) parts.push(formatMessage(assistantText.productCardRowsDeleted, { count: rowsDeleted }));
  if (docReplacements > 0) parts.push(formatMessage(assistantText.productCardDocReplacements, { count: docReplacements }));
  else if (docUpdated > 0) parts.push(assistantText.productCardDocWritten);
  if (filesDeleted > 0) {
    parts.push(
      filesDeleted === 1
        ? assistantText.productCardFileDeleted
        : formatMessage(assistantText.productCardFilesDeleted, { count: filesDeleted }),
    );
  }
  if (written > 0 && parts.length === 0) parts.push(assistantText.productCardDocWritten);
  if (moved > 0) parts.push(wt("Moved"));
  if (defChanged > 0 && parts.length === 0) parts.push(wt("DefinitionChanged"));
  if (parts.length > 0) {
    if (anyPartial) parts.push(assistantText.productCardWritePartial);
    else if (anyFailed) parts.push(assistantText.productCardWriteFailed);
    return parts.join(" · ");
  }
  if (verified) return assistantText.productCardVerified;
  if (anyFailed) return assistantText.productCardWriteFailed;
  if (anyPartial) return assistantText.productCardWritePartial;
  if (anyUnknown) return assistantText.productCardWriteUnknown;
  return "";
}

function cleanTargetLabel(path?: string): string {
  if (!path) return "";
  const base = basename(path);
  return base.replace(/\.data$/i, "");
}

function productIconFor(call: OriginalCall, nodeKind?: string) {
  if (call.plugin) return Puzzle;
  if (call.bot) return Bot;
  if (call.automation || call.name.startsWith("automation.")) return Zap;
  if (nodeKind === "table" || call.name.startsWith("table.")) return Table2;
  if (nodeKind === "dashboard") return LayoutDashboard;
  if (nodeKind === "document" || call.name.startsWith("doc.")) return FileText;
  if (call.name === "channel.send" || call.name.startsWith("outbox.")) return MessageSquare;
  if (call.runID) return Play;
  return FileText;
}

/**
 * ProductCard renders a minimal, serene output card in the message stream for real write outputs
 * and Runs: linear type icon + target name + real change summary from receipt + "Open" link
 * (only when a valid open target exists). Never renders "Execution details" or raw audit boxes.
 */
export function ProductCard({ call: original, sessionID }: { call: OriginalCall; sessionID?: string }) {
  const router = useRouter({ warn: false });
  const pluginPeek = useChatPluginPeek();
  const isRun = Boolean(sessionID && original.runID);
  const run = useQuery({
    ...runDetailQuery(original.runID ?? ""),
    enabled: isRun,
    retry: false,
  });
  const call = isRun && run.data && run.data.id === original.runID ? runCall(run.data) : original;
  const cachedScript = useQuery({
    queryKey: ["chat-original-script", call.scriptID],
    queryFn: () => readScript(call.scriptID!),
    enabled: false,
    retry: false,
  });
  const effectiveEvidence = cachedScript.data ? recordedWrites(call, cachedScript.data) : undefined;
  const effectiveWrites = effectiveEvidence ? effectiveEvidence.writes : call.writes;
  const effectiveTargets = effectiveEvidence ? effectiveEvidence.targets : call.targets;
  const shouldRender = isProductCardCall(call) || Boolean(effectiveEvidence && effectiveEvidence.writes.length > 0);
  const { nodes, verified } = originalTargets(effectiveWrites, effectiveTargets);
  const primaryNodeID = [...nodes.keys()][0];
  const nodeQuery = useWorkspaceNode(primaryNodeID ? { nodeID: primaryNodeID } : {}, Boolean(primaryNodeID && shouldRender));
  const node = primaryNodeID && !nodeQuery.error ? nodeQuery.data : undefined;
  const pluginReceipt = call.plugin;
  const canOpenPluginPeek = Boolean(pluginReceipt && pluginPeek.available);
  const pluginAllowDiscard = pluginReceipt?.tool === "plugin.create";
  const pluginCreatedEpoch = pluginAllowDiscard ? pluginReceipt?.epoch : undefined;
  const autoOpenKey =
    pluginReceipt?.callKey ||
    (pluginReceipt ? `${pluginReceipt.tool}:${pluginReceipt.name}:${pluginReceipt.digest ?? pluginReceipt.epoch ?? ""}` : "");
  const scopedAutoOpenKey = `${sessionID ?? ""}:${autoOpenKey}`;
  const shouldAutoOpen = Boolean(
    shouldRender &&
      canOpenPluginPeek &&
      pluginReceipt &&
      (pluginReceipt.tool === "plugin.create" || pluginReceipt.tool === "plugin.edit") &&
      (call.status === undefined || call.status === "succeeded") &&
      (pluginReceipt.pageID || pluginReceipt.pageURL),
  );
  const autoOpenedKeyRef = useRef<string | null>(null);

  useEffect(() => {
    if (!shouldAutoOpen || !pluginReceipt || !pluginPeek.autoOpenPluginPeek) return;
    if (autoOpenedKeyRef.current === scopedAutoOpenKey) return;
    const accepted = pluginPeek.autoOpenPluginPeek(autoOpenKey, {
      pluginName: pluginReceipt.name,
      digest: pluginReceipt.digest,
      pageID: pluginReceipt.pageID,
      title: pluginReceipt.title,
      allowDiscard: pluginAllowDiscard,
      createdEpoch: pluginCreatedEpoch,
    });
    if (accepted !== false) {
      autoOpenedKeyRef.current = scopedAutoOpenKey;
    }
  }, [shouldAutoOpen, autoOpenKey, scopedAutoOpenKey, pluginReceipt, pluginAllowDiscard, pluginCreatedEpoch, pluginPeek]);

  if (!shouldRender) return null;

  const isOutbox = Boolean(call.outbox);
  const isOutboxDraft = Boolean(call.outbox && (call.outbox.status === "draft" || call.name === "outbox.draft" || call.outbox.holdReason));

  const receiptPath =
    effectiveWrites.flatMap((w) => w.receipt?.items ?? []).find((item) => item.path)?.path ||
    effectiveTargets.find((t) => t.ref?.admissionPath)?.ref.admissionPath;

  const targetName = call.plugin
    ? (call.plugin.title || call.plugin.name)
    : isOutbox
      ? (isOutboxDraft ? assistantText.productCardOutboxDraft : assistantText.productCardOutboxMessage)
      : call.bot
        ? call.bot.name
        : call.automation
          ? call.automation.name
          : (node?.kind === "table" ? node.definition?.name : undefined) ||
            cleanTargetLabel(node?.path) ||
            cleanTargetLabel(receiptPath) ||
            (isRun && run.data ? runTitle(run.data, run.data.config) : "") ||
            (isRun ? shared.assistantRun : call.name === "execute" ? assistantText.productCardScriptTarget : call.name);

  let summary = call.plugin
    ? [pt("LocalDraft"), call.plugin.needsConfig ? pt("ConfirmBindings") : ""].filter(Boolean).join(" · ")
    : isOutbox && call.outbox
      ? [statusLabel(call.outbox.status), call.outbox.holdReason].filter(Boolean).join(" · ")
      : call.bot
        ? assistantText.productCardBotSaved
        : call.automation
          ? assistantText.productCardAutomationSaved
          : summarizeReceiptItems(call.name, effectiveWrites, verified);
  if (!summary && isRun) {
    const statusText = statusLabel(call.status) || assistantText.productCardRunCompleted;
    const timing = [formatRelative(run.data?.startedAt), formatDuration(run.data?.startedAt, run.data?.finishedAt)].filter(Boolean).join(" · ");
    summary = [statusText, timing].filter(Boolean).join(" · ");
  } else if (!summary && call.name === "execute") {
    summary = call.status === "failed" ? assistantText.productCardScriptErrorAfterWrite : assistantText.productCardScriptUpdated;
  } else if (!summary && call.status && call.status !== "succeeded") {
    summary = statusLabel(call.status);
  }

  const targetRef = primaryNodeID
    ? `morning://files/${encodeURIComponent(primaryNodeID)}`
    : undefined;
  const openHref = call.plugin
    ? (call.plugin.pageURL || (call.plugin.pageID ? `/plugins/${encodeURIComponent(call.plugin.name)}/${encodeURIComponent(call.plugin.pageID)}` : `/plugins?package=${encodeURIComponent(call.plugin.name)}`))
    : isOutbox && call.outbox
      ? `/outbox/${encodeURIComponent(call.outbox.outboxID)}`
      : call.bot
        ? `/bots/${encodeURIComponent(call.bot.id)}`
        : call.automation
          ? `/automations/${encodeURIComponent(call.automation.id)}`
          : targetRef
            ? workspaceLink(targetRef)
            : call.runID
              ? `/runs/${encodeURIComponent(call.runID)}`
              : undefined;

  const Icon = productIconFor(call, node?.kind);

  return (
    <section
      aria-label={isRun ? shared.runResult : targetName}
      data-product-card=""
      className="flex items-center gap-3 rounded-[10px] border border-border bg-card py-2.5 pr-2.5 pl-3"
    >
      <span className="grid size-8 shrink-0 place-items-center rounded-[8px] bg-muted text-muted-foreground">
        <Icon className="size-4" aria-hidden />
      </span>
      <div className="min-w-0 flex-1">
        <div className="truncate text-[13px] font-medium text-foreground">{targetName}</div>
        {summary && (
          <div className="truncate text-xs text-muted-foreground tabular">{summary}</div>
        )}
      </div>
      {canOpenPluginPeek && call.plugin ? (
        <button
          type="button"
          data-open-plugin-peek={call.plugin.name}
          onClick={() =>
            pluginPeek.openPluginPeek({
              pluginName: call.plugin!.name,
              pageID: call.plugin!.pageID,
              title: call.plugin!.title,
              allowDiscard: pluginAllowDiscard,
              createdEpoch: pluginCreatedEpoch,
            })
          }
          className="inline-flex h-7 shrink-0 items-center rounded-[7px] border border-border bg-card px-3 text-xs text-foreground transition-colors hover:bg-hover"
        >
          {pt("OpenPreview")}
        </button>
      ) : openHref &&
        (router ? (
          <Link
            to={openHref}
            className="inline-flex h-7 shrink-0 items-center rounded-[7px] border border-border bg-card px-3 text-xs text-foreground transition-colors hover:bg-hover"
          >
            {assistantText.openTarget}
          </Link>
        ) : (
          <a
            href={openHref}
            className="inline-flex h-7 shrink-0 items-center rounded-[7px] border border-border bg-card px-3 text-xs text-foreground transition-colors hover:bg-hover"
          >
            {assistantText.openTarget}
          </a>
        ))}
    </section>
  );
}

/**
 * CallAuditSection loads script audit trees and write receipts strictly on demand (mounted only
 * inside the Execution Details Side Peek "Write receipt" tab). Distinguishes confirmed no-write
 * from missing/unreadable evidence ("Status unknown").
 */
export function CallAuditSection({ call: original }: { call: OriginalCall }) {
  const router = useRouter({ warn: false });
  const run = useQuery({
    ...runDetailQuery(original.runID ?? ""),
    enabled: Boolean(original.runID),
    retry: false,
  });
  const call = original.runID && run.data?.id === original.runID ? runCall(run.data) : original;
  const tree = useQuery({
    queryKey: ["chat-original-script", call.scriptID],
    queryFn: () => readScript(call.scriptID!),
    enabled: Boolean(call.scriptID),
    retry: false,
  });
  const evidence = recordedWrites(call, tree.error ? undefined : tree.data);
  const reads = useQueries({
    queries: evidence.writes.map((write) => ({
      queryKey: ["chat-original-write", write.id],
      queryFn: async () => {
        const receipt = await readReceipt(write.id);
        if (receipt.requestID !== write.id) throw new LocalizedError(() => wt("ReadMismatch"));
        return receipt;
      },
      enabled: !write.receipt,
      retry: false,
    })),
  });
  const mains = evidence.writes.map((write, index) =>
    write.receipt && ["committed", "partial", "failed"].includes(write.receipt.status)
      ? write.receipt
      : (reads[index].data ?? write.receipt),
  );
  const writes = evidence.writes.map((write, index) => ({ ...write, receipt: mains[index] }));
  const { saved, verified } = originalTargets(writes, evidence.targets);
  const waiting = (Boolean(call.scriptID) && tree.isPending) || (Boolean(original.runID) && run.isPending);
  const outboxHref = call.outbox ? `/outbox/${encodeURIComponent(call.outbox.outboxID)}` : undefined;

  return (
    <div className="space-y-2 border-t border-border-subtle py-3 first:border-t-0 first:pt-1">
      <div className="flex items-center justify-between gap-2 text-xs">
        <span className="font-mono font-medium text-foreground">{call.name}</span>
        {call.status && <StatusBadge status={call.status} />}
      </div>
      {waiting && (
        <p role="status" className="text-xs text-muted-foreground">
          {wt("Loading")}
        </p>
      )}
      {run.error && <HistoryReadError resource="run" error={run.error} onRetry={() => run.refetch()} />}
      {tree.error && <HistoryReadError resource="script" error={tree.error} onRetry={() => tree.refetch()} />}
      {call.outbox && (
        <div className="space-y-1 rounded-md border border-border-subtle bg-background/60 px-2.5 py-2 text-xs">
          <div className="flex items-center justify-between gap-2">
            <span className="font-medium text-foreground">
              {call.outbox.status === "draft" || call.name === "outbox.draft" || call.outbox.holdReason
                ? assistantText.productCardOutboxDraft
                : assistantText.productCardOutboxMessage}
            </span>
            <StatusBadge status={call.outbox.status} />
          </div>
          {call.outbox.holdReason && <p className="text-muted-foreground">{call.outbox.holdReason}</p>}
          <div className="flex items-center justify-between gap-2 pt-0.5 text-[11px] text-faint">
            <span className="truncate font-mono">{call.outbox.outboxID}</span>
            {outboxHref &&
              (router ? (
                <Link to={outboxHref} className="shrink-0 text-foreground underline underline-offset-2">
                  {assistantText.openTarget}
                </Link>
              ) : (
                <a href={outboxHref} className="shrink-0 text-foreground underline underline-offset-2">
                  {assistantText.openTarget}
                </a>
              ))}
          </div>
        </div>
      )}
      {writes.map((write, index) => (
        <HistoryReceipt
          key={write.id}
          write={write}
          reading={reads[index].isFetching}
          readError={reads[index].error}
          missingNow={reads[index].data?.currentResourceMissing}
          lookup={() => void reads[index].refetch()}
        />
      ))}
      {saved.size > 0 && (
        <p className="break-all text-xs text-muted-foreground">
          <span className="font-medium text-foreground">{wt("SavedCall")}</span>:{" "}
          {[...saved].map((id) => id.replace(/\/$/, "")).join(", ")}
        </p>
      )}
      {verified && !evidence.unavailable && (
        <p className="text-xs text-muted-foreground">{wt("NoRowsSaved")}</p>
      )}
    </div>
  );
}

/**
 * TurnReceiptsPanel evaluates write receipts at the whole-turn level so mixed read/write turns
 * never print misleading per-call "No writes in this turn" banners.
 */
export function TurnReceiptsPanel({
  calls,
  hasIncompletePages,
  changedFileCount,
  hasUnknownSideEffectTools,
}: {
  calls: readonly OriginalCall[];
  hasIncompletePages: boolean;
  changedFileCount: number;
  hasUnknownSideEffectTools: boolean;
}) {
  const runs = useQueries({
    queries: calls.map((original) => ({
      ...runDetailQuery(original.runID ?? ""),
      enabled: Boolean(original.runID),
      retry: false,
    })),
  });
  const resolvedCalls = calls.map((original, index) => {
    const runData = runs[index]?.data;
    return original.runID && runData && runData.id === original.runID ? runCall(runData) : original;
  });
  const trees = useQueries({
    queries: resolvedCalls.map((call) => ({
      queryKey: ["chat-original-script", call.scriptID],
      queryFn: () => readScript(call.scriptID!),
      enabled: Boolean(call.scriptID) && call.writeAttempted !== false,
      retry: false,
    })),
  });

  const waiting = resolvedCalls.some(
    (call, index) =>
      (Boolean(calls[index].runID) && runs[index].isPending) ||
      (Boolean(call.scriptID) && call.writeAttempted !== false && trees[index].isPending),
  );

  const visibleCalls: OriginalCall[] = [];
  let hasAnyWrites = false;
  let hasUnknown = hasIncompletePages || hasUnknownSideEffectTools;

  resolvedCalls.forEach((call, index) => {
    const runErr = runs[index]?.error;
    const treeErr = trees[index]?.error;
    const treeData = treeErr ? undefined : trees[index]?.data;
    const evidence = recordedWrites(call, treeData);
    const hasWrite = evidence.writes.length > 0 || Boolean(call.outbox);
    if (hasWrite) {
      hasAnyWrites = true;
      visibleCalls.push(calls[index]);
    } else if (runErr || treeErr) {
      hasUnknown = true;
      visibleCalls.push(calls[index]);
    } else if (!evidence.confirmedNoWrite) {
      hasUnknown = true;
    }
  });

  if (changedFileCount > 0 && !hasAnyWrites) {
    hasUnknown = true;
  }

  return (
    <div>
      {waiting && (
        <p role="status" className="py-2 text-xs text-muted-foreground">
          {wt("Loading")}
        </p>
      )}
      {visibleCalls.map((call, index) => (
        <CallAuditSection key={`${call.name}-${call.outbox?.outboxID ?? call.scriptID ?? call.runID ?? index}`} call={call} />
      ))}
      {!waiting && hasUnknown && (
        <p className="pt-2 text-[13px] text-muted-foreground">{assistantText.writeStatusUnknown}</p>
      )}
      {!waiting && !hasUnknown && !hasAnyWrites && (
        <p className="pt-2 text-[13px] text-faint">{assistantText.noWritesInTurn}</p>
      )}
    </div>
  );
}
