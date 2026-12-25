import { shared } from "@/locales/shared";
import { assistantText } from "@/locales/assistant";
import { translateWorkspaceError } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import { ChatWorkspaceResult, ProductCard } from "./chat-workspace-result";
import { ChatRunDetailsPeek } from "./chat-run-details-peek";
import { workspaceChinese, workspaceEnglish, wt } from "@/locales/workspace";
import { isProductCardCall, originalCall, recordedWrites, type CallBlock } from "@/lib/chat-workspace-history";
import { TurnView } from "./assistant-turn";
import tree from "@/test/fixtures/chat-result-tree.json";
import { gridNode } from "@/test/row-fixtures";

beforeEach(() => chooseLocale("zh-Hans"));

const language = vi.hoisted(() => ({ english: false }));
vi.mock("@/locales/workspace", async (original) => {
  const catalogs = await original<typeof import("@/locales/workspace")>();
  return {
    ...catalogs,
    wt: (key: keyof typeof workspaceEnglish) => (language.english ? catalogs.workspaceEnglish[key] : catalogs.wt(key)),
  };
});
vi.mock("@tanstack/react-router", async (original) => ({
  ...(await original<typeof import("@tanstack/react-router")>()),
  useNavigate: () => vi.fn(),
}));
vi.mock("@/components/table/grid", () => ({
  TableCoreGridWithWrites: () => <div role="grid" aria-label="table preview" />,
}));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  language.english = false;
});
const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
function card(block: CallBlock, status = "succeeded", size?: [number, number]) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <div style={size && { width: size[0], height: size[1], overflow: "auto" }}>
        <ChatWorkspaceResult {...block} sessionID="chat" status={status} />
      </div>
    </QueryClientProvider>,
  );
}
function nodeReads() {
  return vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/files") throw Error(path);
    const { nodeID } = (options as { params: { query: { nodeID: string } } }).params.query;
    return ok({ id: nodeID, kind: "directory", path: `/topic/moved/${nodeID}` });
  });
}

it.each([403, 404])("distinguishes an explicit receipt refusal from a protected missing record (%s)", async status => {
  const reason = status === 403 ? "Permission denied" : "Not found";
  const get = vi.spyOn(client, "GET").mockRejectedValue(new ApiError(status, reason));
  const post = vi.spyOn(client, "POST").mockRejectedValue(new Error("Unexpected write"));
  card({ name: "table.batch", outputTruncated: true, output: '{"requestID":"original","status":"committed","items":[' });
  await screen.findByText(reason);
  if (status === 403) {
    expect(screen.queryByText(shared.noReadPermission(shared.resources.receipt))).not.toBeNull();
    expect(screen.queryByText(shared.loadErrorTitle(shared.resources.receipt))).toBeNull();
    expect(screen.queryByRole("button", { name: shared.retry })).toBeNull();
  } else {
    expect(screen.queryByText(/当前身份无权/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: shared.retry }));
  }
  const read = ["/api/v1/workspace/writes/{requestID}", expect.objectContaining({ params: { path: { requestID: "original" } } })];
  expect(get.mock.calls).toEqual(status === 403 ? [read] : [read, read]);
  expect(post).not.toHaveBeenCalled();
});

it("explains forbidden call records without hiding a readable target or resending the write", async () => {
  const post = vi.spyOn(client, "POST").mockRejectedValue(new ApiError(403, "Record restricted"));
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/workspace/files") return ok({ id: "orders", kind: "directory", path: "/data/today" });
    throw Error(path);
  });
  card({ name: "table.upsert", scriptReceiptID: "logged-call", output: JSON.stringify({ requestID: "logged-write", status: "committed", items: [{ action: "update", status: "applied", nodeID: "orders", rowID: "A" }] }) });
  expect(await screen.findByText(shared.noReadPermission(shared.resources.script))).not.toBeNull();
  expect(screen.queryByRole("button", { name: /Receipt details/i })).toBeNull();
  expect(screen.queryByRole("button", { name: shared.retry })).toBeNull();
  expect(await screen.findByText("/data/today")).toBeTruthy();
  expect(post.mock.calls).toEqual([["/api/v1/call", { body: { name: "system.audit", args: { kind: "script_receipt", id: "logged-call" } } }]]);
});

it("labels a successful call and committed receipt without exposing status enums as text", () => {
  const { container } = card({ name: "table.batch", output: JSON.stringify({ requestID: "demo-write", status: "committed", committed: true, items: [{ action: "add", status: "applied", path: "/data/demo.md" }] }) });
  const visible = container.cloneNode(true) as HTMLElement;
  visible.querySelectorAll("details:not([open]) > :not(summary)").forEach(child => child.remove());
  expect(visible.textContent).not.toMatch(/\b(?:succeeded|committed)\b/);
  expect(visible.textContent).toContain(shared.statusSucceeded);
  expect(visible.textContent).toContain(shared.statusSaved);
});

it.each([false, true])("renders the Chat table card in %s locale", async english => {
  language.english = english;
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/workspace/files") return ok(gridNode);
    throw Error(path);
  });
  card({
    name: "doc.read", output: JSON.stringify({ kind: "table", id: gridNode.id, path: gridNode.path }),
  });
  expect(await screen.findByText(english ? workspaceEnglish.CurrentTable : workspaceChinese.CurrentTable)).toBeTruthy();
  expect(screen.getByRole("grid", { name: "table preview" })).toBeTruthy();
});

it("preserves a partial file receipt with no applied section without claiming a save", () => {
  nodeReads();
  card({ name: "table.batch", output: JSON.stringify({
    requestID: "partial-note", status: "partial", atomicity: "file", items: [
      { sectionIndex: 0, path: "/data/note.md", nodeID: "note", action: "update", status: "unchanged" },
      { sectionIndex: 1, path: "/data/missing.md", action: "delete", status: "failed", error: { code: "not_found", message: "Target path is missing" } },
    ],
  }) }, "failed");
  expect(screen.getByText(wt("AlreadyUnchanged"))).toBeTruthy();
  expect(screen.getByRole("list").textContent).toContain(assistantText.failed);
  expect(screen.getByText(translateWorkspaceError("not_found", "Target path is missing"))).toBeTruthy();
  expect(screen.queryByText(wt("Partial"), { exact: false })).toBeNull();
  expect(screen.getByText(shared.statusPartialResult)).toBeTruthy();
  expect(screen.queryByText(wt("SavedCall"))).toBeNull();
});

it.each(["original", "only sibling", "no step"])("classifies a move beyond the truncated argument using only its recorded call: %s", async (source) => {
  const start = "*** Begin Patch\n*** Request ID: 019abcde-1234-7000-8000-000000000001\n";
  const prefix = start + "*** Add File: /data/sibling.md\n+" + "a".repeat(256 * 1024);
  const full = prefix + "\n*** Update File: /data/note.md\n*** If Match: before\n*** Move to: /data/moved.md\n*** End Patch\n";
  const name = "table.batch";
  const args = { items: [{ kind: "patch", patch: full.replace(start, "*** Begin Patch\n") }] };
  const toolCall = { name: "call", arguments: { name, args } };
  const items = [
    { action: "add", status: "applied", sectionIndex: 0, path: "/data/sibling.md", nodeID: "sibling" },
    { action: "update", status: "applied", sectionIndex: 1, path: "/data/note.md", nodeID: "note" },
  ].map((item) => ({ ...item, itemIndex: 0 }));
  const output = JSON.stringify({ requestID: "original-write", status: "committed", atomicity: "batch", committed: true, items });
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages") {
      const data = { name, callID: "original", arguments: JSON.stringify(args).slice(0, 256 * 1024 - 32), argumentsTruncated: true, output };
      return ok({ items: [{ id: "step.0", step: source === "no step" ? undefined : "step", position: 0, type: "tool", status: "succeeded", data }], pagination: {} });
    }
    if (path === "/api/v1/agententries/{entryID}" && (options as { params: { path: { entryID: string } } }).params.path.entryID === "step") {
      const part = { type: "tool_call", toolCall: { ...toolCall, id: source === "only sibling" ? "sibling" : "original" } };
      return ok({ id: "step", role: "assistant", content: [{ role: "assistant", parts: [part] }] });
    }
    if (path === "/api/v1/workspace/files") {
      const { nodeID } = (options as { params: { query: { nodeID: string } } }).params.query;
      return ok({ id: nodeID, kind: "document", path: `/topic/today/${nodeID}.md` });
    }
    throw Error(path);
  });
  const projectedCallCard = {
    blockID: "step.0",
    step: source === "no step" ? undefined : "step",
    callID: "original",
    status: "succeeded",
    name,
    arguments: JSON.stringify(args).slice(0, 256 * 1024 - 32),
    argumentsTruncated: true,
    output,
  };
  const turnRow = {
    type: "turn" as const,
    id: "reply",
    message: { id: "reply", sessionID: "chat", type: "text", status: "succeeded", content: "已整理文件。", isSelf: false, payload: { projectionVersion: 2, callCards: [projectedCallCard] } },
    turn: { changedFileCount: 0, durationMs: 1 },
    steers: [],
  };
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <TurnView row={turnRow} />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("已整理文件。")).toBeTruthy();
  expect(screen.queryByRole("region", { name: wt("ThisCall") })).toBeNull();
  expect(screen.queryByText("original-write")).toBeNull();
  expect(screen.queryByRole("button", { name: shared.executionDetails })).toBeNull();

  render(
    <QueryClientProvider client={query}>
      <ChatRunDetailsPeek
        open
        sessionID="chat"
        turns={[{ index: 1, row: turnRow, promptText: "移动文件", timeLabel: "10:00" }]}
        onClose={() => {}}
      />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("tab", { name: assistantText.tabReceipt }));
  await screen.findByText("original-write");
  expect(screen.queryByText(wt("Updated"))).toBeNull();
  if (source === "only sibling" || source === "no step") {
    expect(await screen.findByText(wt("FileChanged"))).toBeTruthy();
    expect(screen.queryByText(wt("Moved"))).toBeNull();
  } else expect(await screen.findByText(wt("Moved"))).toBeTruthy();
  expect(screen.getByText(wt("SavedCall"))).toBeTruthy();
});

it("treats read-only execute as confirmed no-write without false WriteUnavailable, while preserving write-after-error receipts", () => {
  const readOnlyCall = originalCall({ name: "execute", output: JSON.stringify({ receiptID: "ro_1", writeAttempted: false, output: { count: 3 } }) }, "succeeded");
  expect(readOnlyCall).toBeDefined();
  expect(isProductCardCall(readOnlyCall!)).toBe(false);
  const readOnlyEvidence = recordedWrites(readOnlyCall!);
  expect(readOnlyEvidence.confirmedNoWrite).toBe(true);
  expect(readOnlyEvidence.unavailable).toBe(false);

  const writeAfterErrorCall = originalCall({ name: "execute", output: JSON.stringify({ receiptID: "wr_1", writeAttempted: true, output: null }) }, "failed");
  expect(writeAfterErrorCall).toBeDefined();
  expect(isProductCardCall(writeAfterErrorCall!)).toBe(true);
  const writeAfterErrorEvidence = recordedWrites(writeAfterErrorCall!, [
    {
      id: "wr_1",
      rootID: "wr_1",
      parentID: "wr_1",
      name: "execute",
      input: "{}",
      output: "{}",
      status: "failed",
      writeAttempted: true,
      definition: "{}",
    },
    {
      id: "wr_child",
      rootID: "wr_1",
      parentID: "wr_1",
      name: "doc.write",
      input: JSON.stringify({ path: "/notes/out.md" }),
      output: JSON.stringify({ requestID: "req_after_err", status: "committed", items: [{ action: "write", status: "applied", nodeID: "n1" }] }),
      status: "succeeded",
      writeAttempted: true,
      definition: JSON.stringify({ definitionID: "doc.write" }),
    },
  ]);
  expect(writeAfterErrorEvidence.confirmedNoWrite).toBe(false);
  expect(writeAfterErrorEvidence.writes).toHaveLength(1);
  expect(writeAfterErrorEvidence.writes[0].id).toBe("req_after_err");
});

it.each(["execute", "other.report"])("shows the original report path from %s without opening a target by path", (name) => {
  const report = { file: "/topic/presale/reports/brief.md", reused: true, limitations: [] };
  card({ name, output: JSON.stringify(name === "execute" ? { output: report } : report) });
  const result = within(screen.getByRole("region", { name: wt("ThisCall") }));
  expect(result.getByText("file").parentElement?.textContent).toBe("file: /topic/presale/reports/brief.md");
  expect(result.getByText(wt("NoIdentity"))).toBeTruthy();
  expect(result.queryByRole("link")).toBeNull();
});



it("identifies the direct call write, not an identical return value from a read", async () => {
  const get = nodeReads();
  const output = JSON.stringify({
    requestID: "customer-write",
    status: "committed",
    committed: true,
    atomicity: "batch",
    items: [
      { action: "update", status: "applied", nodeID: "customers", rowID: "X", old: { status: "opt_new" }, values: { status: "opt_won" } },
    ],
  });
  for (const name of ["table.query", "table.aggregate", "system.audit"]) {
    card({ name: "call", arguments: { name, args: {} }, output });
    expect(screen.queryByRole("region", { name: wt("ThisCall") })).toBeNull();
    cleanup();
  }
  expect(get).not.toHaveBeenCalled();
  card({
    name: "call",
    arguments: { name: "table.upsert", args: { table: "customers", updates: [{ row: "X", set: { status: "Won" } }] } },
    output,
  });
  expect(await screen.findByRole("link", { name: `${wt("OriginalRow")} · X` })).toBeTruthy();
  expect(screen.getByText('values: {"status":"opt_won"}')).toBeTruthy();
  expect(screen.getByText(wt("SavedCall"))).toBeTruthy();
});

it.each(["execute", "call", "run.list"])(
  "follows the historical %s execution, counts a replay once and never opens its deleted row",
  async (entry) => {
    const get = nodeReads(),
      id = entry === "execute" ? "root" : "method";
    const post = vi.spyOn(client, "POST").mockResolvedValue(ok({ output: JSON.stringify(tree) }));
    const block: CallBlock =
      entry === "execute"
        ? { name: entry, output: JSON.stringify({ receiptID: id, writeAttempted: true, output: 42 }) }
        : entry === "run.list"
          ? {
              name: entry,
              output: JSON.stringify({
                id: "run-one",
                status: "failed",
                result: 42,
                scriptReceiptID: id,
                targets: [{ ref: { nodeID: "orders", admissionPath: "/topic/old.data" } }],
              }),
            }
          : {
              name: entry,
              arguments: { name: "other.report", args: {} },
              output: JSON.stringify({ file: "/topic/old.md", inserted: 90, limitations: ["Original limitation"] }),
              scriptReceiptID: id,
            };
    card(block, "failed");
    if (entry === "run.list") {
      fireEvent.click(await screen.findByText(shared.techInfo));
      fireEvent.click(screen.getByText(shared.executionDetails));
      fireEvent.click(await screen.findByText(shared.currentTable));
    }
    expect(await screen.findByText(wt("SavedCall"))).toBeTruthy();
    expect(within(screen.getByRole("heading", { name: wt("ThisCall") }).parentElement!).getAllByText("one-write")).toHaveLength(1);
    expect((await screen.findByRole("link", { name: `${wt("OriginalRow")} · outside-view` })).getAttribute("href")).toBe(
      "/workspace?nodeID=orders&row=outside-view",
    );
    expect(screen.queryByRole("link", { name: /removed-row/ })).toBeNull();
    expect(screen.getByText(wt("Deleted"))).toBeTruthy();
    expect(screen.getByText('old: {"label":null}')).toBeTruthy();
    expect(screen.getByText('oldMissing: ["state"]')).toBeTruthy();
    expect(screen.getByText('values: {"state":"opt_original"}')).toBeTruthy();
    expect(screen.queryByText("impostor")).toBeNull();
    if (entry === "run.list") expect(get.mock.calls.filter(call => call[0] === "/api/v1/runs/{runID}")).toHaveLength(1);
    const nodeRequests = get.mock.calls.filter(call => call[0] === "/api/v1/workspace/files").map(call => (call[1] as { params: { query: unknown } }).params.query);
    expect(nodeRequests).toEqual(entry === "run.list" ? [{ nodeID: "orders" }, { nodeID: "orders" }] : [{ nodeID: "orders" }]);
    expect(post.mock.calls).toEqual([["/api/v1/call", { body: { name: "system.audit", args: { kind: "script_receipt", id: id } } }]]);
    if (entry === "call") expect(screen.getByText(/Original limitation/, { selector: "p" })).toBeTruthy();
    else expect(screen.getAllByText("42").length).toBeGreaterThan(0);
  },
);



it("shows the method's actual counts, limitations and formal view, not evidence from its JSON", () => {
  const get = vi.spyOn(client, "GET"),
    post = vi.spyOn(client, "POST");
  const reference = "morning://plugins/field.notes/pages/main/pool/sales(west)%252Fdetails";
  card({
    name: "other.report",
    output: JSON.stringify({
      file: "/topic/same.md",
      reference,
      status: "partial",
      items: [{ nodeID: "impostor" }],
      observations: 2,
      assertions: 3,
      issues: 0,
      limitations: ["Unread source range"],
    }),
  });
  expect(screen.getByText(wt("WriteUnavailable"))).toBeTruthy();
  expect(screen.getByText(wt("NoIdentity"))).toBeTruthy();
  expect(screen.queryByText(wt("SavedCall"))).toBeNull();
  expect(screen.queryByText(wt("NoRowsSaved"))).toBeNull();
  expect(screen.getByRole("link", { name: new RegExp(wt("ViewReference")) }).getAttribute("href")).toBe(
    "/plugins/field.notes/main?" + new URLSearchParams({ reference }).toString(),
  );
  expect(screen.getByText(/Unread source range/, { selector: "p" })).toBeTruthy();
  expect(screen.getByText("observations").parentElement?.textContent).toBe("observations: 2");
  expect(get).not.toHaveBeenCalled();
  expect(post).not.toHaveBeenCalled();
});

it.each([
  [true, 640, 480],
  [false, 1100, 800],
] as const)("keeps the original template JSON under details (English fixture %s, %d×%d)", (english, width, height) => {
  language.english = english;
  card({ name: "templates.inspect", output: '{"template":{"marker":"original-template"},"unchanged":8}' }, "succeeded", [width, height]);
  const full = screen.getByText(/original-template/).closest("details")!;
  expect(full.open).toBe(false);
  expect(screen.getByText("unchanged").parentElement?.textContent).toBe("unchanged: 8");
  fireEvent.click(screen.getByText(wt("JSON"), { selector: "summary" }));
  expect(full.open).toBe(true);
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(screen.queryByText(wt("SavedCall"))).toBeNull();
});

it("retains all original rows but previews only five distinct IDs, with no replacement by path", async () => {
  const get = vi.spyOn(client, "GET").mockImplementation(async (resource, options) => {
    const { nodeID } = (options as { params: { query: { nodeID: string } } }).params.query;
    if (resource !== "/api/v1/workspace/files" || !nodeID) throw Error("Path lookup not allowed");
    if (nodeID === "node1") throw new ApiError(404, "Missing");
    return ok({ id: nodeID, path: `/topic/moved/${nodeID}`, kind: "directory" });
  });
  const nodes = [0, 0, 1, 2, 3, 4, 5];
  card({
    name: "table.upsert",
    output: JSON.stringify({
      requestID: "many",
      status: "committed",
      atomicity: "batch",
      committed: true,
      items: nodes.map((node, index) => ({
        action: "insert",
        status: "applied",
        operationIndex: index,
        nodeID: `node${node}`,
        rowID: `row${index}`,
        path: "/topic/same.data",
      })),
    }),
  });
  expect(await screen.findByText(new RegExp(wt("TargetGone")))).toBeTruthy();
  expect(screen.getByText(wt("PreviewLimit"))).toBeTruthy();
  expect(get).toHaveBeenCalledTimes(5);
  expect(screen.getAllByText(wt("Inserted"))).toHaveLength(7);
  for (const row of [0, 1, 6]) expect(screen.getByRole("link", { name: `${wt("OriginalRow")} · row${row}` })).toBeTruthy();
  expect(screen.queryByRole("link", { name: /row2/ })).toBeNull();
});



it("uses the emitted request ID of a truncated write and the admitted Run ID of a truncated run.list, never substituting one for the other", async () => {
  const get = vi.spyOn(client, "GET").mockImplementation(async (resource, options) => {
    const { path } = (options as { params: { path: Record<string, string> } }).params;
    if (resource === "/api/v1/workspace/writes/{requestID}" && path.requestID === "actual-write")
      return ok({ requestID: "actual-write", status: "committed", atomicity: "batch", items: [{ action: "check", status: "unchanged" }] });
    if (resource === "/api/v1/runs/{runID}" && path.runID === "admitted-run") return ok({ id: "admitted-run", status: "queued" });
    throw Error(resource);
  });
  const post = vi.spyOn(client, "POST");
  card({
    name: "table.batch",
    outputTruncated: true,
    output: '{"requestID":"actual-write","status":"committed","items":[',
    arguments: {},
  });
  expect(await screen.findByText(wt("VerifiedOnly"))).toBeTruthy();
  cleanup();
  card({ name: "run.list", arguments: { runID: "admitted-run" }, outputTruncated: true, output: '{"id":"admitted-run","stages":[' });
  const runCard = await screen.findByRole("region", { name: shared.runResult });
  expect(await screen.findByText(shared.statusQueued)).toBeTruthy();
  const collapsed = runCard.cloneNode(true) as HTMLElement;
  collapsed.querySelectorAll("details:not([open])").forEach(details => details.remove());
  expect(collapsed.textContent).not.toContain("admitted-run");
  fireEvent.click(screen.getByText(shared.techInfo));
  expect(await screen.findByText("admitted-run")).toBeTruthy();
  expect(screen.queryByText(wt("NoRowsSaved"))).toBeNull();
  expect(screen.queryByText(wt("WriteUnavailable"))).toBeNull();
  expect(get).toHaveBeenCalledTimes(2);
  expect(post).not.toHaveBeenCalled();
});

it("uses inline conditional-deletion identities from synchronous receipts", async () => {
  const deleted = { itemIndex: 1, operationIndex: 0, action: "deleteWhere", status: "applied", nodeID: "orders", count: 1, rowIDs: ["A"] };
  const receipt = (id: string, items: unknown[]) =>
    JSON.stringify({
      requestID: id,
      status: "committed",
      atomicity: "batch",
      committed: true,
      items,
    });
  const records = [
    tree[0],
    tree[1],
    {
      ...tree[2],
      output: receipt(
        "first",
        ["A", "B"].map((rowID) => ({ action: "insert", status: "applied", nodeID: "orders", rowID, etag: rowID + "-1" })),
      ),
    },
    { ...tree[4], output: receipt("remove", [deleted]) },
  ];
  vi.spyOn(client, "POST").mockResolvedValue(ok({ output: JSON.stringify(records) }));
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/workspace/files") return ok({ id: "orders", kind: "directory", path: "/data/today" });
    throw Error(path);
  });
  card({ name: "execute", output: '{"receiptID":"root","output":42,"writeAttempted":true}' });
  expect(await screen.findByText("/data/today")).toBeTruthy();
  expect(screen.getAllByText(wt("Inserted"))).toHaveLength(2);
  expect(await screen.findByRole("link", { name: `${wt("OriginalRow")} · B` })).toBeTruthy();
  expect(screen.queryByRole("link", { name: / · A$/ })).toBeNull();
  expect(screen.queryByText(wt("NoRowsSaved"))).toBeNull();
  expect(screen.queryByText(wt("WriteUnavailable"))).toBeNull();
});

it("keeps a known row update without a receipt details fetch, and distinguishes a known rejected option", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/workspace/files") return ok({ id: "orders", kind: "directory", path: "/data/orders" });
    throw new ApiError(404, "expired");
  });
  card({
    name: "table.upsert",
    output: JSON.stringify({
      requestID: "old-edit",
      status: "committed",
      atomicity: "batch",
      committed: true,
      items: [{ action: "update", status: "applied", nodeID: "orders", rowID: "X" }],
    }),
  });
  expect(screen.queryByRole("button", { name: /Receipt details/i })).toBeNull();
  expect(screen.getByText(wt("SavedCall"))).toBeTruthy();
  expect(screen.queryByText(wt("WriteUnavailable"))).toBeNull();
  cleanup();
  card({
    name: "table.upsert",
    output: JSON.stringify({
      requestID: "bad",
      status: "failed",
      atomicity: "batch",
      committed: false,
      items: [
        {
          action: "update",
          status: "failed",
          error: { code: "unknown_option", message: "Unknown option Completed", validOptions: ["New", "Negotiating", "Won", "Lost"] },
        },
      ],
    }),
  });
  expect(screen.getByText("New, Negotiating, Won, Lost")).toBeTruthy();
  expect(screen.getByText(wt("NothingSaved"))).toBeTruthy();
});

it("shows only changed file sections and distinguishes moved, unchanged, zero deleted and unknown writes", async () => {
  nodeReads();
  const ids = ["A", "B", "C"],
    patch =
      "*** Begin Patch\n*** Request ID: 019abcde-1234-7000-8000-000000000001\n*** Update File: /data/a.md\n*** If Match: old\n*** Move to: /data/b.md\n*** Add File: /data/c.md\n+foo\n*** Delete File: /data/missing.md\n*** If Match: missing\n*** End Patch\n";
  card(
    {
      name: "table.batch",
      arguments: patch,
      output: JSON.stringify({
        requestID: "patch",
        atomicity: "file",
        status: "partial",
        items: ids.map((nodeID, index) => ({
          sectionIndex: index,
          action: ["update", "add", "delete"][index],
          status: index === 2 ? "failed" : "applied",
          nodeID,
        })),
      }),
    },
    "failed",
  );
  expect(screen.getByText(wt("Moved"))).toBeTruthy();
  expect(screen.getByText(wt("Written"))).toBeTruthy();
  expect(screen.getByText(wt("SavedCall")).parentElement?.textContent).not.toContain("C");
  cleanup();
  card({
    name: "table.batch",
    output: JSON.stringify({
      requestID: "none",
      atomicity: "batch",
      status: "committed",
      committed: true,
      items: [
        { action: "insert", status: "unchanged", nodeID: "A", rowID: "existing" },
        { action: "deleteWhere", status: "unchanged", nodeID: "A", count: 0 },
      ],
    }),
  });
  expect(screen.getByText(wt("AlreadyUnchanged"))).toBeTruthy();
  expect(screen.getByText(/× 0/)).toBeTruthy();
  expect(screen.queryByText(wt("SavedCall"))).toBeNull();
  cleanup();
  card({ name: "table.upsert", output: '{"requestID":"uncertain","atomicity":"batch","status":"outcome_unknown","items":[]}' });
  expect(screen.getByRole("button", { name: wt("CheckReceipt") })).toBeTruthy();
  expect(screen.queryByText(wt("SavedCall"))).toBeNull();
  expect(screen.queryByText(wt("NoRowsSaved"))).toBeNull();
});

it("renders accurate ProductCards for outbox, doc.edit, doc.manage, partial table, scalar/error execute, ignores read-only plugins, and reactively updates audited plugin and Run cards (M5)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { path?: { runID?: string }; query?: { nodeID?: string } } }) => {
    if (path === "/api/v1/workspace/files") {
      const nodeID = opts?.params?.query?.nodeID;
      if (nodeID === "node_doc") return ok({ id: "node_doc", kind: "document", path: "/notes/foo.md" });
      if (nodeID === "node_ret") return ok({ id: "node_ret", kind: "table", path: "/retention", definition: { name: "Retention" } });
      if (nodeID === "node_run_tbl") return ok({ id: "node_run_tbl", kind: "table", path: "/book.data", definition: { name: "Book" } });
      return ok({ id: nodeID ?? "node_x", kind: "table", path: "/orders.data", definition: { name: "Orders" } });
    }
    if (path === "/api/v1/runs/{runID}") {
      return ok({
        id: "run_cache_test",
        status: "succeeded",
        scriptReceiptID: "scr_run_cache",
        targets: [{ ref: { nodeID: "node_run_tbl", admissionPath: "/book.data" } }],
      });
    }
    throw Error(`Unexpected GET ${path}`);
  }) as never);
  const postSpy = vi.spyOn(client, "POST");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const turnRow = {
    type: "turn" as const,
    id: "m_cards",
    message: {
      id: "m_cards",
      sessionID: "chat_cards",
      type: "text",
      status: "succeeded",
      content: "已完成全部操作。",
      isSelf: false,
      payload: {
        projectionVersion: 2,
        callCards: [
          {
            blockID: "b_outbox",
            status: "succeeded",
            name: "outbox.draft",
            output: JSON.stringify({ outboxID: "obx_42", status: "draft", holdReason: "needs approval" }),
          },
          {
            blockID: "b_doc_edit",
            status: "succeeded",
            name: "doc.edit",
            output: JSON.stringify({
              requestID: "req_edit",
              status: "committed",
              items: [{ action: "update", status: "applied", nodeID: "node_doc", path: "/notes/foo.md", count: 3 }],
            }),
          },
          {
            blockID: "b_doc_del",
            status: "succeeded",
            name: "doc.manage",
            output: JSON.stringify({
              requestID: "req_del",
              status: "committed",
              items: [{ action: "delete", status: "applied", nodeID: "node_old", path: "/notes/old.md" }],
            }),
          },
          {
            blockID: "b_partial",
            status: "succeeded",
            name: "table.upsert",
            output: JSON.stringify({
              requestID: "req_part",
              atomicity: "file",
              status: "partial",
              items: [
                { action: "insert", status: "applied", nodeID: "node_ord", rowID: "r1" },
                { action: "insert", status: "failed", nodeID: "node_ord", rowID: "r2" },
              ],
            }),
          },
          {
            blockID: "b_ro_plugin",
            status: "succeeded",
            name: "book.inspect",
            scriptReceiptID: "scr_ro_plugin",
            targets: [{ ref: { nodeID: "node_run_tbl", admissionPath: "/book.data" } }],
            output: JSON.stringify({ requestID: "fake_id", status: "committed", items: [] }),
          },
          {
            blockID: "b_write_plugin",
            status: "succeeded",
            name: "retention.scan",
            scriptReceiptID: "scr_ret",
            targets: [{ ref: { nodeID: "node_ret", admissionPath: "/retention" } }],
            output: JSON.stringify({ requestID: "req_ret", status: "committed", items: [] }),
          },
          {
            blockID: "b_denied",
            status: "failed",
            name: "doc.write",
            output: "Tool failed: permission denied",
          },
          {
            blockID: "b_exec_scalar",
            status: "succeeded",
            name: "execute",
            output: JSON.stringify({ receiptID: "scr_scalar", writeAttempted: true, output: 42 }),
          },
          {
            blockID: "b_exec_err_after_write",
            status: "failed",
            name: "execute",
            output: JSON.stringify({ receiptID: "scr_err", writeAttempted: true, output: "throw after write" }),
          },
        ],
      },
    },
    turn: { durationMs: 2000, changedFileCount: 2 },
    steers: [],
  };

  render(
    <QueryClientProvider client={query}>
      <TurnView row={turnRow} last />
      <ProductCard call={{ name: "run.list", runID: "run_cache_test", status: "succeeded", targets: [], writes: [], trace: true }} sessionID="chat_cards" />
    </QueryClientProvider>,
  );

  await screen.findByText("已完成全部操作。");
  expect(postSpy).not.toHaveBeenCalled();

  const outboxCard = screen.getByRole("region", { name: assistantText.productCardOutboxDraft });
  expect(outboxCard.textContent).toContain("needs approval");
  expect(within(outboxCard).getByRole("link", { name: assistantText.openTarget }).getAttribute("href")).toBe("/outbox/obx_42");

  const docEditCard = screen.getByRole("region", { name: "foo.md" });
  expect(docEditCard.textContent).toContain("替换 3 处");
  expect(docEditCard.textContent).not.toContain("更新 3 行");
  expect(within(docEditCard).getByRole("link", { name: assistantText.openTarget }).getAttribute("href")).toBe("/workspace?nodeID=node_doc");

  const docDelCard = screen.getByRole("region", { name: "old.md" });
  expect(docDelCard.textContent).toContain(assistantText.productCardFileDeleted);
  expect(docDelCard.textContent).not.toContain("删除 1 行");

  const partialCard = await screen.findByRole("region", { name: "Orders" });
  expect(partialCard.textContent).toContain("新增 1 行");
  expect(partialCard.textContent).toContain(assistantText.productCardWritePartial);

  const scriptCards = screen.getAllByRole("region", { name: assistantText.productCardScriptTarget });
  expect(scriptCards).toHaveLength(2);
  expect(scriptCards.some((el) => el.textContent?.includes(assistantText.productCardScriptUpdated))).toBe(true);
  expect(scriptCards.some((el) => el.textContent?.includes("脚本已写入"))).toBe(false);
  expect(scriptCards.some((el) => el.textContent?.includes(assistantText.productCardScriptErrorAfterWrite))).toBe(true);
  expect(scriptCards.some((el) => el.textContent?.includes(assistantText.productCardWriteFailed))).toBe(false);

  await act(async () => {
    query.setQueryData(["chat-original-script", "scr_scalar"], [
      { id: "scr_scalar", rootID: "scr_scalar", parentID: "scr_scalar", name: "execute", input: "{}", output: "42", status: "succeeded", writeAttempted: true, definition: "{}" },
      {
        id: "child_chk",
        rootID: "scr_scalar",
        parentID: "scr_scalar",
        name: "table.batch",
        input: "{}",
        output: JSON.stringify({
          requestID: "req_chk",
          status: "committed",
          items: [{ action: "check", status: "unchanged", nodeID: "node_chk_tbl" }],
        }),
        status: "succeeded",
        writeAttempted: true,
        definition: JSON.stringify({ definitionID: "table.batch" }),
      },
    ]);
  });
  expect(await screen.findByText(assistantText.productCardVerified)).toBeTruthy();

  expect(screen.queryByRole("region", { name: "Retention" })).toBeNull();
  expect(screen.queryByRole("region", { name: "Book" })).toBeNull();
  expect(screen.queryByText("doc.write")).toBeNull();

  const runCard = await screen.findByRole("region", { name: shared.runResult });
  expect(runCard.textContent).toContain("Book");
  expect(runCard.textContent).not.toContain("新增 2 行");

  await act(async () => {
    query.setQueryData(["chat-original-script", "scr_run_cache"], [
      { id: "scr_run_cache", rootID: "scr_run_cache", parentID: "scr_run_cache", name: "book.sync", input: "{}", output: "{}", status: "succeeded", writeAttempted: false, definition: "{}" },
      {
        id: "child_ins",
        rootID: "scr_run_cache",
        parentID: "scr_run_cache",
        name: "table.upsert",
        input: "{}",
        output: JSON.stringify({
          requestID: "req_run_ins",
          status: "committed",
          items: [
            { action: "insert", status: "applied", nodeID: "node_run_tbl", rowID: "r_1" },
            { action: "insert", status: "applied", nodeID: "node_run_tbl", rowID: "r_2" },
          ],
        }),
        status: "succeeded",
        writeAttempted: true,
        definition: JSON.stringify({ definitionID: "table.upsert" }),
      },
    ]);
    query.setQueryData(["chat-original-script", "scr_ret"], [
      { id: "scr_ret", rootID: "scr_ret", parentID: "scr_ret", name: "retention.scan", input: "{}", output: "{}", status: "succeeded", writeAttempted: false, definition: "{}" },
      {
        id: "child_ret",
        rootID: "scr_ret",
        parentID: "scr_ret",
        name: "table.upsert",
        input: "{}",
        output: JSON.stringify({
          requestID: "req_ret_real",
          status: "committed",
          items: [{ action: "insert", status: "applied", nodeID: "node_ret", rowID: "r_ret" }],
        }),
        status: "succeeded",
        writeAttempted: true,
        definition: JSON.stringify({ definitionID: "table.upsert" }),
      },
    ]);
  });

  await waitFor(() => expect(runCard.textContent).toContain("新增 2 行"));
  const auditedPluginCard = await screen.findByRole("region", { name: "Retention" });
  expect(auditedPluginCard.textContent).toContain("新增 1 行");
  expect(postSpy).not.toHaveBeenCalled();
});

it("renders clean ProductCards for saved Bot and Automation while ignoring delete ops", () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const botCall = originalCall({
    name: "bot.save",
    arguments: { op: "create" },
    output: JSON.stringify({ id: "bot_01test", name: "Support Bot", slug: "support-bot" }),
  }, "succeeded");
  const autoCall = originalCall({
    name: "automation.save",
    arguments: { op: "create" },
    output: JSON.stringify({ id: "task_01test", name: "Auto Reply" }),
  }, "succeeded");
  const deletedBot = originalCall({
    name: "bot.save",
    arguments: { op: "delete" },
    output: JSON.stringify({ id: "bot_01deleted", name: "Deleted Bot" }),
  }, "succeeded");
  const analyzeCall = originalCall({
    name: "analyze.summarize",
    output: JSON.stringify({ id: "run_01analyze", runID: "run_01analyze", status: "queued" }),
  }, "succeeded");

  expect(botCall?.bot).toEqual({ id: "bot_01test", name: "Support Bot" });
  expect(autoCall?.automation).toEqual({ id: "task_01test", name: "Auto Reply" });
  expect(deletedBot).toBeUndefined();
  expect(analyzeCall?.runID).toBe("run_01analyze");

  render(
    <QueryClientProvider client={query}>
      {botCall && <ProductCard call={botCall} sessionID="s1" />}
      {autoCall && <ProductCard call={autoCall} sessionID="s1" />}
    </QueryClientProvider>,
  );

  const botRegion = screen.getByRole("region", { name: "Support Bot" });
  expect(within(botRegion).getByRole("link", { name: "打开" }).getAttribute("href")).toBe("/bots/bot_01test");
  expect(botRegion.textContent).toContain("已保存 Bot");

  const autoRegion = screen.getByRole("region", { name: "Auto Reply" });
  expect(within(autoRegion).getByRole("link", { name: "打开" }).getAttribute("href")).toBe("/automations/task_01test");
  expect(autoRegion.textContent).toContain("已保存自动化");
});
