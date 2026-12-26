import { client, unwrap, type AgentEntry, type Schemas } from "./api";
import { object, type Receipt } from "./workspace";
import { validShortID, validTypeID } from "./file-reference";
import { originalMemberJSON, parseOriginalJSON } from "./source-json";
import { normalizeSchemaName } from "./workspace-fields";
import { cellText, numberToken } from "./workspace-values";

type Target = Schemas["http.ExecutionTargetResp"];
type Item = Receipt["items"][number];
export type CallBlock = {
  name?: string;
  step?: string;
  callID?: string;
  arguments?: unknown;
  argumentsTruncated?: boolean;
  output?: string;
  scriptReceiptID?: string;
  targets?: Target[];
  outputTruncated?: boolean;
  outcome?: string;
  truncatedBytes?: number;
};
type PatchSource = { step: string; callID: string; name: string };
export type OutboxReceipt = { outboxID: string; status: string; holdReason?: string };
export type SavedEntityReceipt = { id: string; name: string };
export type PluginProductReceipt = {
  tool: "plugin.create" | "plugin.edit" | "plugin.fork";
  name: string;
  digest?: string;
  epoch?: string;
  title?: string;
  pageID?: string;
  pageURL?: string;
  origin?: string;
  needsConfig?: boolean;
  changedFiles?: number;
  callKey?: string;
};
export type OriginalWrite = { id: string; receipt?: Receipt; raw?: string; args: unknown; patchSource?: PatchSource };
export type OriginalCall = {
  name: string;
  status?: string;
  output?: unknown;
  scriptID?: string;
  runID?: string;
  outbox?: OutboxReceipt;
  bot?: SavedEntityReceipt;
  automation?: SavedEntityReceipt;
  plugin?: PluginProductReceipt;
  writeAttempted?: boolean;
  recoverOutput?: boolean;
  limitations?: string[];
  targets: Target[];
  writes: OriginalWrite[];
  trace: boolean;
  pathOnly?: boolean;
};
type ScriptRecord = {
  id: string;
  rootID: string;
  parentID: string;
  name: string;
  input: string;
  output: string;
  targets?: Target[];
  status: string;
  writeAttempted: boolean;
  definition: string;
};

const writeTools = new Set([
  "doc.write",
  "doc.edit",
  "doc.manage",
  "table.upsert",
  "table.delete",
  "table.create",
  "table.column",
  "table.view",
  "table.batch",
]);
// builtinDomains mirrors model.BuiltinDomains: dotted names in these domains are host catalog tools, not plugin functions.
export const builtinDomains: ReadonlySet<string> = new Set([
  "doc", "table", "inbox", "channel", "local_agent", "message", "identity", "directory", "person", "outbox", "file", "plugin",
  "bot", "automation", "run", "attention", "pending_action", "analyze", "model", "skill", "httptool", "storage", "apikey",
  "remote", "webhook", "system", "chat", "mcp",
]);
const text = (value: unknown) => (typeof value === "string" ? value : "");

function originalValue(raw?: string) {
  if (!raw) return undefined;
  try {
    return parseOriginalJSON(raw);
  } catch {
    try {
      return parseOriginalJSON(raw.split("\n", 1)[0]);
    } catch {
      return raw;
    }
  }
}
function writeFrom(value: unknown, args: unknown, raw?: string): OriginalWrite | undefined {
  const main = object(value);
  if (
    typeof main.requestID === "string" &&
    main.requestID &&
    ["committed", "partial", "failed", "in_progress", "outcome_unknown"].includes(text(main.status))
  )
    return { id: main.requestID, receipt: main as Receipt, raw, args };
  return undefined;
}
function requestOf(args: unknown) {
  return text(object(args).requestID) || (typeof args === "string" ? /^\*\*\* Request ID: ([^\r\n]+)$/m.exec(args)?.[1] : undefined);
}

function truncatedID(block: CallBlock, key: string) {
  const first = block.outputTruncated && /^\s*\{\s*"(receiptID|requestID)"\s*:\s*"([^"\\]+)"/.exec(block.output ?? "");
  return first && first[1] === key ? first[2] : undefined;
}

export function hasOriginalPath(value: unknown) {
  const values = typeof value === "string" ? [value] : [object(value).file, object(value).path, object(value).tablePath];
  return values.some((path) => typeof path === "string" && path.startsWith("/"));
}

export function originalViewRefs(value: unknown): string[] {
  if (typeof value === "string") return value.includes("morning://plugins/") ? [value] : [];
  return value && typeof value === "object" ? Object.values(value).flatMap(originalViewRefs) : [];
}

export function runCall(run: {
  id?: string;
  status?: string;
  result?: unknown;
  scriptReceiptID?: string;
  targets?: Target[];
}): OriginalCall {
  return {
    name: run.id ?? "run.list",
    runID: run.id,
    status: run.status,
    output: run.result,
    scriptID: run.scriptReceiptID,
    targets: run.targets ?? [],
    writes: [],
    trace: !["queued", "claimed", "running"].includes(run.status ?? ""),
  };
}

export function originalCall(block: CallBlock, status?: string, admitted: string[] = []): OriginalCall | undefined {
  let { name, arguments: args } = block;
  if (name === "call") {
    name = text(object(args).name);
    args = object(args).args;
  }
  if (
    !name ||
    (!block.output &&
      !block.scriptReceiptID &&
      !block.targets?.length &&
      !(status === "interrupted" && writeTools.has(name) && requestOf(args)))
  )
    return;
  const output = originalValue(block.output),
    value = object(output);
  const call: OriginalCall = {
    name,
    status,
    output,
    scriptID: block.scriptReceiptID,
    targets: block.targets ?? [],
    writes: [],
    trace: true,
    recoverOutput: block.outputTruncated || !block.output,
  };
  if (name === "run.list") {
    if (text(value.id)) return runCall(value);
    if (block.outputTruncated) call.runID = text(object(args).runID);
  } else if (name === "run.start") {
    call.runID = text(value.runID);
  } else if (name === "execute") {
    call.scriptID = text(value.receiptID) || truncatedID(block, "receiptID");
    call.output = value.output;
    if (typeof value.writeAttempted === "boolean") {
      call.writeAttempted = value.writeAttempted;
      if (value.writeAttempted === false) call.trace = false;
    }
    if (Array.isArray(value.limitations)) call.limitations = value.limitations.filter((item): item is string => typeof item === "string");
  } else if (writeTools.has(name)) {
    if (value.kind === "preview") return;
    const write = writeFrom(output, args, block.output);
    if (write) call.writes.push(write);
    else if (block.outputTruncated || status === "interrupted") {
      const id = truncatedID(block, "requestID") || requestOf(args);
      if (id) call.writes.push({ id, args });
    }
    if (block.argumentsTruncated && call.writes.length) {
      call.writes[0].args = undefined;
      if (block.step && block.callID) call.writes[0].patchSource = { step: block.step, callID: block.callID, name };
    }
  } else if (name === "outbox.send" || name === "outbox.draft") {
    const outboxID = text(value.outboxID);
    if (outboxID) {
      call.outbox = {
        outboxID,
        status: text(value.status) || (name === "outbox.draft" ? "draft" : "queued"),
        holdReason: text(value.holdReason) || undefined,
      };
      call.writeAttempted = true;
    } else if (status === "failed") {
      return;
    }
  } else if (name === "bot.save" || name === "automation.save") {
    if (status !== "succeeded" || text(object(args).op) === "delete") return;
    const id = text(value.id);
    if (!id) return;
    const label = text(value.name) || text(value.slug) || id;
    if (name === "bot.save") call.bot = { id, name: label };
    else call.automation = { id, name: label };
    call.writeAttempted = true;
    call.trace = false;
  } else if (name === "plugin.create" || name === "plugin.edit" || name === "plugin.fork") {
    const pkgName = text(value.package) || text(value.name);
    if (!pkgName) return;
    const changedFiles = typeof value.changedFiles === "number"
      ? value.changedFiles
      : Array.isArray(value.changedFiles)
        ? value.changedFiles.length
        : undefined;
    const epoch = text(value.epoch) || undefined;
    const digest = text(value.digest) || "";
    const callKey = [block.step ?? "", block.callID ?? "", name, pkgName, epoch ?? digest].join(":");
    call.plugin = {
      tool: name,
      name: pkgName,
      digest: digest || undefined,
      epoch,
      title: text(value.title) || undefined,
      pageID: text(value.pageID) || undefined,
      pageURL: text(value.pageURL) || undefined,
      origin: text(value.origin) || "local",
      needsConfig: value.needsConfig === true,
      changedFiles,
      callKey,
    };
    call.writeAttempted = true;
    call.trace = false;
  } else if (name === "analyze.summarize") {
    const runID = text(value.runID) || text(value.id);
    if (!runID) return;
    call.runID = runID;
    call.trace = false;
  } else if (name === "doc.read") {
    if (value.kind !== "table" && value.kind !== "document" && value.kind !== "dashboard") return;
    if (text(value.id)) call.targets = [{ ref: { nodeID: text(value.id), admissionPath: text(value.path) } }];
    call.pathOnly = !call.targets.length;
    call.trace = false;
    call.output = undefined;
  } else if (name === "table.aggregate" || name === "table.outputSchema") {
    if (!call.targets.length) return;
    call.trace = false;
  } else if (!block.scriptReceiptID && !call.targets.length && !(name.includes(".") && !builtinDomains.has(name.split(".", 1)[0]))) return;
  if (!call.runID && status === "succeeded" && admitted.includes(text(value.runID)) && value.summary && Object.keys(value).length === 2) call.runID = text(value.runID);
  return call;
}

export async function readScript(id: string): Promise<ScriptRecord[]> {
  const { output } = await unwrap<Schemas["http.CallFunctionResp"]>(
    client.POST("/api/v1/call", { body: { name: "system.audit", args: { kind: "script_receipt", id } } }),
  );
  const records: ScriptRecord[] = JSON.parse(output ?? "");
  const start = records.find((record) => record.id === id);
  if (!start) throw new Error(id);
  const children = new Map<string, ScriptRecord[]>();
  for (const record of records) {
    if (record.rootID !== start.rootID) continue;
    const group = children.get(record.parentID) ?? [];
    group.push(record);
    children.set(record.parentID, group);
  }
  const ids = new Set<string>(),
    pending = [start];
  while (pending.length) {
    const record = pending.pop()!;
    if (ids.has(record.id)) continue;
    ids.add(record.id);
    pending.push(...(children.get(record.id) ?? []));
  }
  return records.filter((record) => record.rootID === start.rootID && ids.has(record.id));
}

export function isProductCardCall(call: OriginalCall): boolean {
  if (call.runID) return true;
  if (call.outbox) return true;
  if (call.bot || call.automation || call.plugin) return true;
  if (call.writes.length > 0) return true;
  if (writeTools.has(call.name)) return call.targets.length > 0;
  if (call.name === "execute") return call.writeAttempted === true;
  return false;
}

export function recordedWrites(call: OriginalCall, records?: ScriptRecord[]) {
  const writes = new Map(call.writes.map((write) => [write.id, write]));
  const targets = [...call.targets];
  let unavailable = false;
  let sawWriteRecord = false;
  const loadedRecords = records ?? [];
  for (const record of loadedRecords) {
    targets.push(...(record.targets ?? []));
    const isWriteTool = writeTools.has(record.name) && object(originalValue(record.definition)).definitionID === record.name;
    if (record.writeAttempted) sawWriteRecord = true;
    if (!isWriteTool) continue;
    const output = originalValue(record.output),
      args = originalValue(record.input);
    if (object(output).kind === "preview") continue;
    sawWriteRecord = true;
    let write = writeFrom(output, args, record.output);
    if (!write && record.writeAttempted && !record.output && record.status !== "failed") {
      const id = requestOf(args);
      if (id) write = { id, args };
    }
    if (write) {
      const prior = writes.get(write.id)?.receipt;
      if (!prior || (write.receipt && ["in_progress", "outcome_unknown"].includes(prior.status))) writes.set(write.id, write);
    } else unavailable = true;
  }
  const rootOutput = call.recoverOutput && loadedRecords.find((record) => record.id === call.scriptID)?.output;
  const confirmedNoWrite =
    writes.size === 0 &&
    !call.outbox &&
    !unavailable &&
    ((call.name === "execute" && call.writeAttempted === false && !sawWriteRecord) ||
      (records !== undefined && loadedRecords.length > 0 && !sawWriteRecord && call.writeAttempted !== true));
  return {
    writes: [...writes.values()],
    targets,
    output: rootOutput ? originalValue(rootOutput) : call.output,
    confirmedNoWrite,
    unavailable: unavailable || (!confirmedNoWrite && !call.outbox && call.trace && !writes.size),
  };
}

export function recordedPatchArguments(entry: AgentEntry, source: PatchSource) {
  if (entry.id !== source.step || entry.role !== "assistant") return;
  for (const message of entry.content ?? []) {
    if (message.role !== "assistant") continue;
    for (const part of message.parts ?? []) {
      const call = part.toolCall;
      if (part.type !== "tool_call" || call?.id !== source.callID) continue;
      if (call.name === source.name) return call.kind === "custom" ? call.input : call.arguments;
      if (call.name === "call" && call.arguments?.name === source.name) return call.arguments.args;
    }
  }
}

function updateOutcome(item: Item, args: unknown) {
  if (item.sectionIndex === undefined) return "Updated";
  const items = object(args).items;
  const patch = item.itemIndex === undefined ? args : Array.isArray(items) && object(items[item.itemIndex]).patch;
  if (typeof patch !== "string" || !/(?:\r\n?|\n)\*\*\* End Patch(?:\r\n?|\n)?$/.test(patch)) return "FileChanged";
  const sections = patch.split(/(?=^\*\*\* (?:Add File|Update File|Delete File|Add Directory|Move Directory|Delete Directory): )/m);
  const section = sections[item.sectionIndex + 1];
  if (!section?.startsWith("*** Update File: ")) return "FileChanged";
  return /^\*\*\* Move to: /m.test(section) ? "Moved" : "Updated";
}

export function itemOutcome(receipt: Receipt, item: Item, args: unknown) {
  const known =
    (receipt.status === "committed" && receipt.committed !== false) ||
    (receipt.status === "partial" && receipt.atomicity === "file" && receipt.committed === undefined);
  if (!known || !["applied", "unchanged"].includes(item.status)) return "";
  if (["check", "checkRow"].includes(item.action)) return "VerifiedOnly";
  if (item.action === "deleteWhere" && item.count === 0) return "Deleted";
  if (item.status === "unchanged") return "AlreadyUnchanged";
  switch (item.action) {
    case "delete":
    case "deleteWhere":
    case "rmdir":
    case "dropTable":
    case "removeField":
    case "deleteView":
      return "Deleted";
    case "move":
    case "movedir":
      return "Moved";
    case "insert":
      return "Inserted";
    case "update":
      return updateOutcome(item, args);
    case "add":
      return item.fieldID ? "DefinitionChanged" : "Written";
    case "write":
    case "mkdir":
      return "Written";
    case "createTable":
    case "addField":
    case "patchField":
    case "rename":
    case "configure":
    case "convertField":
    case "tableSettings":
    case "createView":
    case "updateView":
    case "removeOption":
      return "DefinitionChanged";
    default:
      return "";
  }
}

export const missingRowIDs = (item: Item) =>
  item.action === "deleteWhere" && item.status === "applied" && (item.count ?? 0) > (item.rowIDs?.length ?? 0);

export function withRowIdentities(receipt: Receipt | undefined, details?: Item[]) {
  if (!receipt || !details) return receipt;
  return {
    ...receipt,
    items: (receipt.items ?? []).map((item) => {
      if (!missingRowIDs(item) && !(item.action === "insert" && item.status === "applied" && !item.values)) return item;
      const detail = details.find(
        (part) =>
          part.action === item.action &&
          part.status === item.status &&
          part.nodeID === item.nodeID &&
          part.rowID === item.rowID &&
          part.itemIndex === item.itemIndex &&
          part.operationIndex === item.operationIndex &&
          (missingRowIDs(item) ? part.count === item.count && part.rowIDs?.length === item.count : !!part.values),
      );
      return detail ? { ...item, ...(missingRowIDs(item) ? { rowIDs: detail.rowIDs } : { values: detail.values }) } : item;
    }),
  };
}

export function originalAdditions(writes: OriginalWrite[], saved: Set<string>) {
  const additions: { nodeID: string; rowID: string; definitionETag?: string; input: Record<string, unknown>; returned: Record<string, unknown>; returning?: string }[] = [];
  const remaining = new Set(saved);
  for (const write of writes) {
    const args = object(write.args), batch = Array.isArray(args.items) ? args.items : [];
    for (const item of write.receipt?.items ?? []) {
      const key = `${item.nodeID}/${item.rowID}`;
      if (item.action !== "insert" || !write.receipt || itemOutcome(write.receipt, item, write.args) !== "Inserted" || !item.nodeID || !item.rowID || !remaining.delete(key)) continue;
      const insert = object(item.itemIndex === undefined ? args : batch[item.itemIndex]);
      const rows = Array.isArray(insert.rows) ? insert.rows : [];
      let input: unknown = rows[item.operationIndex ?? 0];
      if (typeof input === "string") {
        try { input = parseOriginalJSON(input); } catch { input = undefined; }
      }
      let returned: unknown = item.values;
      if (typeof returned === "string") {
        try { returned = parseOriginalJSON(returned); } catch { returned = undefined; }
      }
      const fields = object(insert.returning).fields;
      const returning = Array.isArray(fields) && fields.length === 1 ? text(fields[0]) : undefined;
      additions.push({ nodeID: item.nodeID, rowID: item.rowID, definitionETag: item.definitionETag, input: object(input), returned: object(returned), returning });
    }
  }
  return additions;
}

function internalCellID(value: unknown) {
  return typeof value === "string" && (["node", "row", "field", "opt", "view"].some(prefix => validTypeID(value, prefix)) || validShortID(value, "key") || validShortID(value, "ent"));
}

function technicalAddition(field: string, value: unknown) {
  return validTypeID(normalizeSchemaName(field), "field") || (Array.isArray(value) ? value.some(internalCellID) : internalCellID(value));
}

export function additionFields({ definitionETag, input, returned, returning }: ReturnType<typeof originalAdditions>[number], definition?: Schemas["http.TableReadResp"]) {
  const attributes: [string, string][] = [], technical: [string, string][] = [];
  let title = "";
  const primary = definition?.primary;
  if (definition && primary) {
    const verifiedName = definitionETag && definitionETag === definition.definitionETag
      ? definition.fields.find(field => field.id === primary)?.name : undefined;
    const supplied = Object.keys(input).find(name => {
      const ref = normalizeSchemaName(name);
      return validTypeID(ref, "field") ? ref === primary : ref === verifiedName;
    });
    const value = supplied !== undefined ? input[supplied] : returned[primary];
    if (typeof value === "string" ? !/^\p{White_Space}*$/u.test(value) && !internalCellID(value) : typeof value === "boolean" || numberToken(value)) {
      title = cellText(value);
    }
  }
  for (const [name, value] of Object.entries(input)) {
    if (technicalAddition(name, value)) technical.push([name, originalMemberJSON(input, name)]);
    else attributes.push([name, cellText(value)]);
  }
  const entries = Object.entries(returned);
  for (const [id, value] of entries) {
    if (returning && entries.length === 1 && !technicalAddition(returning, value) && !Object.keys(input).some(name => normalizeSchemaName(name) === normalizeSchemaName(returning))) {
      attributes.push([returning, cellText(value)]);
    } else technical.push([id, originalMemberJSON(returned, id)]);
  }
  return { title, attributes, technical };
}

export function originalTargets(writes: OriginalWrite[], bindings: Target[]) {
  const removed = new Set<string>(),
    nodes = new Map<string, Set<string>>();
  const unresolved = new Map<string, number>(),
    witnessed = new Map<string, number>();
  const key = (id: string, row?: string) => `${id}/${row ?? ""}`;
  const items = writes.flatMap(({ receipt, args }) =>
    (receipt?.items ?? []).map((item, index, batch) => ({
      item,
      outcome: itemOutcome(receipt!, item, args),
      remaining: batch.length - index - 1,
    })),
  );
  for (const [index, { item, outcome, remaining }] of items.entries()) {
    if (outcome && outcome !== "Deleted" && item.nodeID && item.rowID) {
      const at = index + (item.etag && ["insert", "update"].includes(item.action) ? remaining : 0);
      const id = key(item.nodeID, item.rowID);
      witnessed.set(id, Math.max(at, witnessed.get(id) ?? -1));
    }
    if (outcome !== "Deleted" || !item.nodeID || item.count === 0) continue;
    if (item.action === "deleteWhere") {
      if (missingRowIDs(item)) unresolved.set(item.nodeID, index);
      for (const row of item.rowIDs ?? []) removed.add(key(item.nodeID, row));
    } else if (item.action !== "removeField" && item.action !== "deleteView") removed.add(key(item.nodeID, item.rowID));
  }
  function add(node?: string, row?: string) {
    if (
      !node ||
      removed.has(key(node)) ||
      removed.has(key(node, row)) ||
      (row && (witnessed.get(key(node, row)) ?? -1) < (unresolved.get(node) ?? -1))
    )
      return false;
    const rows = nodes.get(node) ?? new Set<string>();
    if (row) rows.add(row);
    nodes.set(node, rows);
    return true;
  }
  for (const target of bindings) add(target.ref?.nodeID, target.rowID);
  const saved = new Set<string>();
  for (const { item, outcome } of items) {
    if (!outcome || outcome === "Deleted") continue;
    if ((item.action === "insert" || item.action === "checkRow") && !item.rowID) continue;
    if (!add(item.nodeID, item.rowID)) continue;
    if (!["AlreadyUnchanged", "VerifiedOnly", "DefinitionChanged"].includes(outcome)) saved.add(key(item.nodeID!, item.rowID));
  }
  return {
    nodes,
    saved,
    verified:
      writes.length > 0 &&
      writes.every(({ receipt }) => receipt?.status === "committed" && !!receipt.items?.length) &&
      items.every(({ outcome }) => outcome === "VerifiedOnly" || outcome === "AlreadyUnchanged"),
  };
}
