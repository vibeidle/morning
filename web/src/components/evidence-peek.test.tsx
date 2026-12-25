import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider, useEvidencePeek } from "@/components/evidence-peek";
import Markdown from "@/components/markdown";
import { ReferenceChips } from "@/components/table/references";
import { RowPeek } from "@/components/table/row-peek";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import TableBeside from "@/components/workspace/table-beside";
import { ApiError, client } from "@/lib/api";
import type { FieldInfo } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { fieldHeaders, tableFixture } from "@/test/row-fixtures";

const okJSON = (data: unknown, headers?: HeadersInit) => ({ data: { code: "ok", data }, response: new Response(null, { headers }) }) as never;
const okRaw = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

const targetURI = "morning://channels/ch_1/sessions/ses_1/messages/msg_target";

const msgField: FieldInfo = {
  id: "fld_msg",
  name: "Evidence",
  kind: "message",
  description: "",
  writable: true,
  sortable: false,
  groupable: false,
  operators: ["hasAny"],
  fullTextEligible: false,
  fullTextSelected: false,
  orderedIndex: false,
  membershipIndex: true,
  config: { multiple: true },
};

beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

it("loads target message and surrounding backup context via /context, highlights target, and intercepts ReferenceChips & Markdown clicks", async () => {
  const user = userEvent.setup();
  const contextQueries: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const q = (options as { params?: { query?: Record<string, unknown> } }).params?.query ?? {};
      contextQueries.push(q);
      const target = { id: "msg_target", channelID: "ch_1", sessionID: "ses_1", senderName: "Bob", content: "Agreed to launch Friday", time: "2026-12-08T10:15:00Z", type: "text", isSelf: false };
      return okJSON(
        {
          target,
          items: [
            { id: "msg_before", channelID: "ch_1", sessionID: "ses_1", senderName: "Alice", content: "Can we ship Friday?", time: "2026-12-08T10:14:00Z", type: "text", isSelf: false },
            target,
            { id: "msg_after", channelID: "ch_1", sessionID: "ses_1", senderName: "Alice", content: "Great, updating release notes", time: "2026-12-08T10:16:00Z", type: "text", isSelf: false },
          ],
          fromBackup: true,
        },
        { "X-Morning-Source": "backup" },
      );
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <ReferenceChips field={msgField} captions={[{ id: targetURI, name: "Product Group" }]} follow />
        <Markdown text={`See [decision quote](${targetURI})`} />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await user.click(screen.getByRole("button", { name: "Product Group" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Can we ship Friday?")).toBeTruthy();
  expect(within(peek).getByText("Agreed to launch Friday")).toBeTruthy();
  expect(within(peek).getByText("Great, updating release notes")).toBeTruthy();
  expect(within(peek).getByText(shellText("EvidencePeekBackupSource"))).toBeTruthy();
  expect(peek.querySelector('[data-evidence-target="true"]')?.textContent).toContain("Agreed to launch Friday");
  expect(contextQueries[0]).toEqual({ before: 15, after: 15 });

  await user.click(within(peek).getByRole("button", { name: shellText("EvidencePeekBack") }));
  expect(screen.queryByRole("dialog", { name: shellText("EvidencePeekTitle") })).toBeNull();

  await user.click(screen.getByRole("button", { name: "decision quote" }));
  expect(await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") })).toBeTruthy();
});

it("enforces 403 permission boundary without leaking raw text", async () => {
  const user = userEvent.setup();
  vi.spyOn(client, "GET").mockImplementation(async () => {
    throw new ApiError(403, "Forbidden: channel ch_secret is not readable", "", { rawSecret: "TOP_SECRET_TEXT" });
  });

  function Trigger() {
    const { openEvidence } = useEvidencePeek();
    return <button type="button" onClick={() => openEvidence("morning://channels/ch_secret/sessions/s1/messages/m1")}>Open secret</button>;
  }

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <Trigger />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await user.click(screen.getByRole("button", { name: "Open secret" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText(shellText("EvidencePeekPermissionDenied"))).toBeTruthy();
  expect(peek.textContent).not.toContain("TOP_SECRET_TEXT");
  expect(within(peek).queryByRole("button", { name: shellText("EvidencePeekOpenInSession") })).toBeNull();
});

it("pops ONLY EvidencePeek on Escape without closing underlying TableBeside or RowPeek", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  table.fields.push(msgField);
  table.defaultView.view.fieldOrder.push("fld_msg");

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/files") return okJSON({ id: "orders", kind: "table", path: "/Orders", etag: "t1" });
    if (path === "/api/v1/workspace/tables/{id}") return okRaw(table);
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const target = { id: "msg_target", channelID: "ch_1", sessionID: "ses_1", senderName: "Bob", content: "Stack-top message", time: "2026-12-08T10:15:00Z", type: "text", isSelf: false };
      return okJSON({ target, items: [target] });
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; rows?: string[]; fields?: string[] } }).body;
    if (body.aggregate) return okRaw({ kind: "aggregate", items: [{ total: 0 }], pagination: { has_more_before: false, has_more_after: false } });
    if (body.rows) return okRaw({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    return okRaw({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: "default", viewETag: table.defaultView.viewETag, queryRev: table.defaultView.queryRev, fields: fieldHeaders(table, body.fields ?? []), items: [], total: 0, pagination: { has_more_before: false, has_more_after: false } });
  });

  function StackHarness() {
    const [besideOpen, setBesideOpen] = useState(true);
    const [rowPeekOpen, setRowPeekOpen] = useState(true);
    const { openEvidence } = useEvidencePeek();
    const peekRef = useRef<HTMLElement>(null);
    return (
      <>
        <button type="button" onClick={() => openEvidence(targetURI)}>Open evidence</button>
        {besideOpen && (
          <TableBeside id="orders" open={() => {}} close={() => setBesideOpen(false)} pending={false} onPendingChange={() => {}} />
        )}
        {rowPeekOpen && (
          <RowPeek
            panelRef={peekRef}
            table={table}
            view={table.defaultView}
            surface={{
              pendingWrite: () => undefined,
              setNull: () => {},
            } as never}
            target={{ rowID: "r1", row: undefined, error: false, retry: () => {} }}
            fullPage={false}
            navigation={{ rowIDs: ["r1"], onClose: () => setRowPeekOpen(false), navigate: () => {} }}
            actions={{ deleting: false, addProperty: null, rowOperation: null }}
          />
        )}
      </>
    );
  }

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <StackHarness />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("complementary", { name: shellText("QuickOpenBeside") })).toBeTruthy();
  expect(screen.getByRole("region", { name: shellText("Details") })).toBeTruthy();

  await user.click(screen.getByRole("button", { name: "Open evidence" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Stack-top message")).toBeTruthy();

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("EvidencePeekTitle") })).toBeNull());

  expect(screen.getByRole("complementary", { name: shellText("QuickOpenBeside") })).toBeTruthy();
  expect(screen.getByRole("region", { name: shellText("Details") })).toBeTruthy();
});

it("supports bidirectional earlier/newer edge loading and surfaces edge errors cleanly", async () => {
  const user = userEvent.setup();
  const listQueries: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const target = {
        id: "msg_mid",
        channelID: "ch_1",
        sessionID: "ses_1",
        subsessionID: "thread_42",
        senderName: "Bob",
        content: "Thread target message",
        time: "2026-12-08T10:15:00Z",
        type: "text",
        isSelf: false,
      };
      return okJSON({
        target,
        items: [
          { id: "msg_b1", channelID: "ch_1", sessionID: "ses_1", subsessionID: "thread_42", senderName: "Alice", content: "Before neighbor", time: "2026-12-08T10:14:00Z", type: "text", isSelf: false },
          target,
          { id: "msg_a1", channelID: "ch_1", sessionID: "ses_1", subsessionID: "thread_42", senderName: "Cara", content: "Later neighbor", time: "2026-12-08T10:16:00Z", type: "text", isSelf: false },
        ],
        beforeCursor: "cur_b1",
        afterCursor: "cur_a1",
        fromBackup: false,
      });
    }
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages") {
      const q = (options as { params?: { query?: Record<string, unknown> } }).params?.query ?? {};
      listQueries.push(q);
      if (q.before === "cur_b1") {
        return okJSON({
          items: [{ id: "msg_b0", channelID: "ch_1", sessionID: "ses_1", subsessionID: "thread_42", senderName: "Alice", content: "Even earlier message", time: "2026-12-08T10:13:00Z", type: "text", isSelf: false }],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      if (q.after === "cur_a1") {
        throw new ApiError(502, "Edge pagination failed", "");
      }
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  function Trigger() {
    const { openEvidence } = useEvidencePeek();
    return (
      <button
        type="button"
        onClick={() => openEvidence("morning://channels/ch_1/sessions/ses_1/messages/msg_mid")}
      >
        Open thread evidence
      </button>
    );
  }

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <Trigger />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await user.click(screen.getByRole("button", { name: "Open thread evidence" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Thread target message")).toBeTruthy();

  await user.click(within(peek).getByRole("button", { name: shellText("EvidencePeekEarlier") }));
  expect(await within(peek).findByText("Even earlier message")).toBeTruthy();

  await user.click(within(peek).getByRole("button", { name: shellText("EvidencePeekNewer") }));
  expect(await within(peek).findByRole("alert")).toBeTruthy();

  const afterQuery = listQueries.find(q => q.after === "cur_a1");
  expect(afterQuery).toBeDefined();
  expect(afterQuery?.subsessionID).toBe("thread_42");
});

it("lets an open Radix Dialog handle Escape before closing EvidencePeek", async () => {
  const user = userEvent.setup();
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const target = { id: "msg_target", channelID: "ch_1", sessionID: "ses_1", senderName: "Bob", content: "Peek behind modal", time: "2026-12-08T10:15:00Z", type: "text", isSelf: false };
      return okJSON({ target, items: [target] });
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  function ModalOverPeek() {
    const [dialogOpen, setDialogOpen] = useState(false);
    const { openEvidence } = useEvidencePeek();
    return (
      <>
        <button type="button" onClick={() => openEvidence(targetURI)}>Open peek</button>
        <button type="button" onClick={() => setDialogOpen(true)}>Open modal</button>
        <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
          <DialogContent>
            <DialogHeader title="Top Modal" />
            <p>Modal body</p>
          </DialogContent>
        </Dialog>
      </>
    );
  }

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <ModalOverPeek />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await user.click(screen.getByRole("button", { name: "Open peek" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Peek behind modal")).toBeTruthy();

  await user.click(screen.getByRole("button", { name: "Open modal" }));
  expect(await screen.findByRole("dialog", { name: "Top Modal" })).toBeTruthy();

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Top Modal" })).toBeNull());
  expect(screen.getByRole("dialog", { name: shellText("EvidencePeekTitle") })).toBeTruthy();

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: shellText("EvidencePeekTitle") })).toBeNull());
});

it("loads anchorless plural session URI recent messages with pagination and enforces 403 strictly", async () => {
  const user = userEvent.setup();
  const seenQueries: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    const params = (options as { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }).params;
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages") {
      if (params?.path?.channelID === "ch_forbidden") {
        throw new ApiError(403, "Forbidden", "", { secret: "DO_NOT_LEAK" });
      }
      const q = params?.query ?? {};
      seenQueries.push(q);
      if (q.before === "cur_prev") {
        return okJSON({
          items: [
            { id: "m_0", channelID: "ch_1", sessionID: "ses_recent", senderName: "Alice", content: "Older message from page 2", time: "2026-12-08T09:00:00Z", type: "text", isSelf: false },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      return okJSON(
        {
          items: [
            { id: "m_1", channelID: "ch_1", sessionID: "ses_recent", senderName: "Alice", content: "Recent message 1", time: "2026-12-08T10:00:00Z", type: "text", isSelf: false },
            { id: "m_2", channelID: "ch_1", sessionID: "ses_recent", senderName: "Bob", content: "Recent message 2", time: "2026-12-08T10:05:00Z", type: "text", isSelf: false },
          ],
          pagination: { has_more_before: true, before_cursor: "cur_prev", has_more_after: false },
        },
        { "X-Morning-Source": "backup" },
      );
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  function SessionTrigger() {
    const { openEvidence } = useEvidencePeek();
    return (
      <>
        <button type="button" onClick={() => openEvidence("morning://channels/ch_1/sessions/ses_recent")}>
          Open recent session
        </button>
        <button type="button" onClick={() => openEvidence("morning://channels/ch_forbidden/sessions/ses_secret")}>
          Open forbidden session
        </button>
      </>
    );
  }

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <SessionTrigger />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await user.click(screen.getByRole("button", { name: "Open recent session" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("Recent message 1")).toBeTruthy();
  expect(within(peek).getByText("Recent message 2")).toBeTruthy();
  expect(peek.querySelector('[data-evidence-target="true"]')).toBeNull();
  expect(seenQueries[0]).toEqual({ before: "END", limit: 30 });

  await user.click(within(peek).getByRole("button", { name: shellText("EvidencePeekEarlier") }));
  expect(await within(peek).findByText("Older message from page 2")).toBeTruthy();
  expect(seenQueries[1]).toEqual({ before: "cur_prev", limit: 15, source: "backup" });

  await user.click(screen.getByRole("button", { name: "Open forbidden session" }));
  expect(await within(peek).findByText(shellText("EvidencePeekPermissionDenied"))).toBeTruthy();
  expect(peek.textContent).not.toContain("DO_NOT_LEAK");
});

it("M10: discards late anchorless pagination responses and errors after switching to another session URI", async () => {
  const user = userEvent.setup();
  let resolveSlowA!: (v: unknown) => void;
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    const params = (options as { params?: { path?: Record<string, string>; query?: Record<string, unknown> } }).params;
    if (path !== "/api/v1/channels/{channelID}/sessions/{sessionID}/messages") {
      throw new Error(`Unexpected GET ${path}`);
    }
    const sid = params?.path?.sessionID;
    const q = params?.query ?? {};
    if (sid === "ses_a" && q.before === "cur_a_old") {
      return await new Promise<unknown>((resolve) => {
        resolveSlowA = resolve;
      }) as never;
    }
    if (sid === "ses_a") {
      return okJSON(
        {
          items: [
            { id: "ma_1", channelID: "ch_1", sessionID: "ses_a", senderName: "Alice", content: "内容A", time: "2026-12-08T10:00:00Z", type: "text", isSelf: false },
          ],
          pagination: { has_more_before: true, before_cursor: "cur_a_old", has_more_after: false },
        },
        { "X-Morning-Source": "backup" },
      );
    }
    return okJSON({
      items: [
        { id: "mb_1", channelID: "ch_1", sessionID: "ses_b", senderName: "Bob", content: "内容B", time: "2026-12-08T11:00:00Z", type: "text", isSelf: false },
      ],
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  function SwitchTrigger() {
    const { openEvidence } = useEvidencePeek();
    return (
      <>
        <button type="button" onClick={() => openEvidence("morning://channels/ch_1/sessions/ses_a")}>Open A</button>
        <button type="button" onClick={() => openEvidence("morning://channels/ch_1/sessions/ses_b")}>Open B</button>
      </>
    );
  }

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <SwitchTrigger />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await user.click(screen.getByRole("button", { name: "Open A" }));
  const peek = await screen.findByRole("dialog", { name: shellText("EvidencePeekTitle") });
  expect(await within(peek).findByText("内容A")).toBeTruthy();

  await user.click(within(peek).getByRole("button", { name: shellText("EvidencePeekEarlier") }));
  await waitFor(() => expect(resolveSlowA).toBeTypeOf("function"));

  await user.click(screen.getByRole("button", { name: "Open B" }));
  expect(await within(peek).findByText("内容B")).toBeTruthy();

  resolveSlowA(
    okJSON({
      items: [
        { id: "ma_old", channelID: "ch_1", sessionID: "ses_a", senderName: "Alice", content: "内容old", time: "2026-12-08T08:00:00Z", type: "text", isSelf: false },
      ],
      pagination: { has_more_before: true, before_cursor: "cur_a_older", has_more_after: false },
    }),
  );

  await new Promise((r) => setTimeout(r, 30));
  expect(within(peek).getByText("内容B")).toBeTruthy();
  expect(within(peek).queryByText("内容old")).toBeNull();
  expect(within(peek).queryByRole("button", { name: shellText("EvidencePeekEarlier") })).toBeNull();
});
