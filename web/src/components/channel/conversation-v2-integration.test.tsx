// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/menu";
import { jsonObject, type Channel, type Message, type Session } from "@/lib/api";
import { chatSearch } from "@/lib/chat-link";
import { events } from "@/lib/events";
import { chooseLocale } from "@/locales/locale-state";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import ChatPage from "@/pages/chat";
import { mockRequest, replyTo, unexpectedRequest } from "@/test/api-fixture";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
const channel: Channel = { id: "ch_int", morningID: "mo_int", type: "example", name: "Team IM", online: true };
const session: Session = {
  id: "room_1",
  channelID: "ch_int",
  name: "Release Sync",
  content: "Latest msg",
  lastMessageTime: "2026-12-30T10:00:00Z",
};

function makeMsg(id: string, content: string, time: string, extra: Partial<Message> = {}): Message {
  return {
    id,
    channelID: "ch_int",
    sessionID: "room_1",
    senderID: "u_alice",
    senderName: "Alice",
    type: "text",
    content,
    time,
    ...extra,
  };
}

function mountChat(initialEntry = "/chat/ch_int/room_1") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true });
  const root = createRootRoute();
  const routes = [
    ...["/chat", "/chat/$channelID", "/channels/$channelID", "/chat/$channelID/$sessionID"].map((path) =>
      createRoute({ getParentRoute: () => root, path, validateSearch: chatSearch, component: ChatPage }),
    ),
    createRoute({ getParentRoute: () => root, path: "/events", component: () => null }),
    createRoute({ getParentRoute: () => root, path: "/entities", component: () => null }),
  ];
  const history = createMemoryHistory({ initialEntries: [initialEntry] });
  const router = createRouter({ routeTree: root.addChildren(routes), history });
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return { queryClient, history };
}

beforeEach(() => {
  chooseLocale("en");
  vi.spyOn(events, "subscribe").mockImplementation(() => () => undefined);
  vi.spyOn(events, "onResync").mockImplementation(() => () => undefined);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Conversation v2 integration", () => {
  it("preserves search state and open inspector across off-window search hit stepping", async () => {
    const latestMsg = makeMsg("m_latest", "Latest message", "2026-12-30T10:00:00Z");
    const hit1 = makeMsg("m_hit1", "Target keyword alpha", "2026-12-20T10:00:00Z");
    const hit2 = makeMsg("m_hit2", "Target keyword beta", "2026-12-15T10:00:00Z");

    replyTo("POST", "/api/v1/channels/ch_int/call", {
      result: { items: [hit1, hit2] },
    });

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({
          online: true,
          items: [
            { name: "session.list", readOnly: true },
            { name: "message.send", readOnly: false },
            {
              name: "message.search",
              readOnly: true,
              inputSchema: jsonObject({
                type: "object",
                properties: { query: { type: "string" }, sessionID: { type: "string" } },
                required: ["query"],
              }),
            },
          ],
        });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [session], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(session);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages/m_hit1") return ok(hit1);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages/m_hit2") return ok(hit2);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        const rangeHint = `${query.start ?? ""}${query.end ?? ""}${query.before ?? ""}${query.after ?? ""}`;
        if (rangeHint.includes("2026-12-20")) return ok({ items: [hit1], pagination: {} });
        if (rangeHint.includes("2026-12-15")) return ok({ items: [hit2], pagination: {} });
        return ok({ items: [latestMsg], pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient, history } = mountChat();
    try {
      await screen.findByText("Latest message");

      fireEvent.click(screen.getByRole("button", { name: chatText.sessionDetails }));
      expect(screen.getByRole("dialog", { name: chatText.sessionDetails })).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: chatText.findInConversation }));
      const searchBox = screen.getByRole("searchbox", { name: chatText.searchMessages });
      fireEvent.change(searchBox, { target: { value: "keyword" } });
      fireEvent.submit(searchBox.closest("form")!);

      await screen.findByText("1 / 2");
      fireEvent.click(screen.getByRole("button", { name: conversationText.searchNextHit }));

      await waitFor(() => expect(history.location.search).toContain("message=m_hit2"));
      expect(screen.getByText("2 / 2")).toBeTruthy();
      expect(screen.getByRole("dialog", { name: chatText.sessionDetails })).toBeTruthy();
    } finally {
      queryClient.clear();
    }
  });

  it("jumps to an off-window quoted message, preserves composer draft, and restores previous spot via return stack", async () => {
    const quotedOld = makeMsg("m_old", "Original specification", "2026-12-01T10:00:00Z");
    const replyMsg = makeMsg("m_latest", "See quoted spec", "2026-12-30T10:00:00Z", {
      payload: {
        quote: {
          messageID: "m_old",
          senderName: "Alice",
          time: "2026-12-01T10:00:00Z",
          content: "Original specification",
        },
      },
    });

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({
          online: true,
          items: [
            { name: "session.list", readOnly: true },
            { name: "message.send", readOnly: false },
          ],
        });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [session], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(session);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages/m_old") return ok(quotedOld);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages/m_latest") return ok(replyMsg);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        const rangeHint = `${query.start ?? ""}${query.end ?? ""}${query.before ?? ""}${query.after ?? ""}`;
        if (rangeHint.includes("2026-12-01")) {
          return ok({ items: [quotedOld], pagination: {} });
        }
        return ok({ items: [replyMsg], pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient, history } = mountChat();
    try {
      await screen.findByText("See quoted spec");

      const composer = screen.getByRole("textbox", { name: chatText.messageContent });
      fireEvent.change(composer, { target: { value: "Unsent reply draft" } });

      fireEvent.click(screen.getByRole("button", { name: conversationText.jumpToMessage }));
      await waitFor(() => expect(history.location.search).toContain("message=m_old"));
      await screen.findByText("Original specification");

      expect((screen.getByRole("textbox", { name: chatText.messageContent }) as HTMLTextAreaElement).value).toBe("Unsent reply draft");

      fireEvent.click(screen.getByRole("button", { name: conversationText.returnToSpot }));
      await waitFor(() => expect(history.location.search).toBe(""));
      await screen.findByText("See quoted spec");
      expect((screen.getByRole("textbox", { name: chatText.messageContent }) as HTMLTextAreaElement).value).toBe("Unsent reply draft");
    } finally {
      queryClient.clear();
    }
  });

  it("post-filters inspector Files tab when channel ignores type and stops after 3 consecutive empty pages", async () => {
    const latestMsg = makeMsg("m_1", "Hello", "2026-12-30T10:00:00Z");
    let fileRequests = 0;

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [session], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(session);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        if (query.type === "file") {
          fileRequests += 1;
          return ok({
            items: [makeMsg(`txt_${fileRequests}`, "plain text only", `2026-12-2${9 - fileRequests}T10:00:00Z`)],
            pagination: { has_more_before: true, before_cursor: `cur_${fileRequests}` },
          });
        }
        return ok({ items: [latestMsg], pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient } = mountChat();
    try {
      await screen.findByText("Hello");
      fireEvent.click(screen.getByRole("button", { name: chatText.sessionDetails }));
      const inspector = screen.getByRole("dialog", { name: chatText.sessionDetails });

      fireEvent.click(within(inspector).getByRole("tab", { name: conversationText.inspectorFiles }));

      await waitFor(() => {
        expect(within(inspector).getByRole("button", { name: conversationText.inspectorContinueSearching })).toBeTruthy();
      });
      expect(fileRequests).toBe(3);
      expect(within(inspector).queryByText("plain text only")).toBeNull();
    } finally {
      queryClient.clear();
    }
  });

  it("excludes recalled media/files from inspector and includes type=file image/video/pdf attachments in Files tab", async () => {
    const latestMsg = makeMsg("m_1", "Latest", "2026-12-30T10:00:00Z");
    const visibleImg = makeMsg("m_img_ok", "", "2026-12-30T09:50:00Z", {
      type: "image",
      media: [{ url: "media://file_01jqrt5cy4e008000000000010/visible.png", type: "image", mimeType: "image/png", name: "visible.png" }],
    });
    const recalledImg = makeMsg("m_img_rec", "", "2026-12-30T09:49:00Z", {
      type: "image",
      media: [{ url: "media://file_01jqrt5cy4e008000000000011/secret.png", type: "image", mimeType: "image/png", name: "secret.png" }],
      payload: { meta: { recalled: true } },
    });
    const filePng = makeMsg("m_file_png", "", "2026-12-30T09:45:00Z", {
      type: "file",
      media: [{ url: "media://file_01jqrt5cy4e008000000000012/original.png", type: "file", mimeType: "image/png", name: "original.png" }],
    });
    const fileMp4 = makeMsg("m_file_mp4", "", "2026-12-30T09:44:00Z", {
      type: "file",
      media: [{ url: "media://file_01jqrt5cy4e008000000000013/demo.mp4", type: "file", mimeType: "video/mp4", name: "demo.mp4" }],
    });
    const filePdf = makeMsg("m_file_pdf", "", "2026-12-30T09:43:00Z", {
      type: "file",
      media: [{ url: "media://file_01jqrt5cy4e008000000000014/report.pdf", type: "file", mimeType: "application/pdf", name: "report.pdf" }],
    });
    const fileRecalled = makeMsg("m_file_rec", "", "2026-12-30T09:42:00Z", {
      type: "file",
      media: [{ url: "media://file_01jqrt5cy4e008000000000015/recalled.pdf", type: "file", mimeType: "application/pdf", name: "recalled.pdf" }],
      payload: { meta: { recalled: true } },
    });

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [session], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(session);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        if (query.type === "image") return ok({ items: [visibleImg, recalledImg], pagination: {} });
        if (query.type === "video") return ok({ items: [], pagination: {} });
        if (query.type === "file") return ok({ items: [filePng, fileMp4, filePdf, fileRecalled], pagination: {} });
        return ok({ items: [latestMsg], pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient } = mountChat();
    try {
      await screen.findByText("Latest");
      fireEvent.click(screen.getByRole("button", { name: chatText.sessionDetails }));
      const inspector = screen.getByRole("dialog", { name: chatText.sessionDetails });

      fireEvent.click(within(inspector).getByRole("tab", { name: conversationText.inspectorMedia }));
      await within(inspector).findByRole("button", { name: "visible.png" });
      expect(within(inspector).queryByRole("button", { name: "secret.png" })).toBeNull();

      fireEvent.click(within(inspector).getByRole("tab", { name: conversationText.inspectorFiles }));
      await within(inspector).findByText("original.png");
      expect(within(inspector).getByText("demo.mp4")).toBeTruthy();
      expect(within(inspector).getByText("report.pdf")).toBeTruthy();
      expect(within(inspector).queryByText("recalled.pdf")).toBeNull();
    } finally {
      queryClient.clear();
    }
  });

  it("cycles across 4 off-window pinned messages without resetting index on URL jump", async () => {
    const pins = [
      { messageID: "p1", senderName: "Alice", time: "2026-12-01T10:00:00Z", content: "Pin One" },
      { messageID: "p2", senderName: "Alice", time: "2026-12-02T10:00:00Z", content: "Pin Two" },
      { messageID: "p3", senderName: "Alice", time: "2026-12-03T10:00:00Z", content: "Pin Three" },
      { messageID: "p4", senderName: "Alice", time: "2026-12-04T10:00:00Z", content: "Pin Four" },
    ];
    const pinSession: Session = { ...session, payload: { pinnedMessages: pins } };
    const latestMsg = makeMsg("m_latest", "Latest message", "2026-12-30T10:00:00Z");
    const byID: Record<string, Message> = {
      p1: makeMsg("p1", "Pin One", "2026-12-01T10:00:00Z"),
      p2: makeMsg("p2", "Pin Two", "2026-12-02T10:00:00Z"),
      p3: makeMsg("p3", "Pin Three", "2026-12-03T10:00:00Z"),
      p4: makeMsg("p4", "Pin Four", "2026-12-04T10:00:00Z"),
    };

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [pinSession], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(pinSession);
      for (const id of Object.keys(byID)) {
        if (path === `/api/v1/channels/ch_int/sessions/room_1/messages/${id}`) return ok(byID[id]);
      }
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        const rangeHint = `${query.start ?? ""}${query.end ?? ""}${query.before ?? ""}${query.after ?? ""}`;
        for (const pin of pins) {
          if (rangeHint.includes(pin.time.slice(0, 10))) return ok({ items: [byID[pin.messageID]], pagination: {} });
        }
        return ok({ items: [latestMsg], pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient, history } = mountChat();
    try {
      await screen.findByText("Latest message");
      expect(screen.getByText("Pinned 1/4")).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: conversationText.nextPinned }));
      await waitFor(() => expect(history.location.search).toContain("message=p2"));
      expect(screen.getByText("Pinned 2/4")).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: conversationText.nextPinned }));
      await waitFor(() => expect(history.location.search).toContain("message=p3"));
      expect(screen.getByText("Pinned 3/4")).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: conversationText.nextPinned }));
      await waitFor(() => expect(history.location.search).toContain("message=p4"));
      expect(screen.getByText("Pinned 4/4")).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: conversationText.nextPinned }));
      await waitFor(() => expect(history.location.search).toContain("message=p1"));
      expect(screen.getByText("Pinned 1/4")).toBeTruthy();
    } finally {
      queryClient.clear();
    }
  });

  it("defers unreadCount divider until reaching the latest window when opening from an old-message link", async () => {
    const unreadSession: Session = { ...session, payload: { unreadCount: 2 } };
    const oldMsgs = [
      makeMsg("o2", "Old two", "2026-12-01T09:59:00Z"),
      makeMsg("o3", "Old three", "2026-12-01T10:00:00Z"),
      makeMsg("o4", "Old four", "2026-12-01T10:01:00Z"),
    ];
    const latestMsgs = [
      makeMsg("l1", "Latest one", "2026-12-30T09:58:00Z"),
      makeMsg("l2", "Latest two", "2026-12-30T09:59:00Z"),
      makeMsg("l3", "Latest three", "2026-12-30T10:00:00Z"),
    ];

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [unreadSession], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(unreadSession);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages/o3") return ok(oldMsgs[1]);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        const rangeHint = `${query.start ?? ""}${query.end ?? ""}${query.before ?? ""}${query.after ?? ""}`;
        if (rangeHint.includes("2026-12-01")) {
          return ok({
            items: oldMsgs,
            pagination: { has_more_after: true, after_cursor: "after_o4" },
          });
        }
        return ok({ items: latestMsgs, pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient } = mountChat("/chat/ch_int/room_1?message=o3&at=2026-12-01T10:00:00Z");
    try {
      await screen.findByText("Old three");
      expect(screen.queryByText(conversationText.unreadDivider)).toBeNull();

      fireEvent.click(screen.getAllByRole("button", { name: chatText.backToLatestMessage })[0]);
      await screen.findByText("Latest two");
      await screen.findByText(conversationText.unreadDivider);

      const divider = screen.getByText(conversationText.unreadDivider);
      const l2El = screen.getByText("Latest two");
      const l1El = screen.getByText("Latest one");
      expect(Boolean(l1El.compareDocumentPosition(divider) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
      expect(Boolean(divider.compareDocumentPosition(l2El) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    } finally {
      queryClient.clear();
    }
  });

  it("orders equal-timestamp thread replies across pages by server byte order (R01 before r01)", async () => {
    const rootMsg = makeMsg("m_root", "Thread root", "2026-12-30T10:00:00Z", {
      subsessions: [{ id: "thread_1", replyCount: 41 }],
    });
    const sameTime = "2026-12-30T10:05:00Z";
    const newerPage = Array.from({ length: 40 }, (_, i) => {
      const id = `r${String(i + 1).padStart(2, "0")}`;
      return makeMsg(id, `Reply ${id}`, sameTime, { sessionID: "thread_1" });
    });
    const olderPage = [makeMsg("R01", "Reply R01", sameTime, { sessionID: "thread_1" })];

    mockRequest("GET", (path, query) => {
      if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
      if (path === "/api/v1/channels/ch_int/tools") {
        return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
      }
      if (path === "/api/v1/channels/ch_int/sessions") return ok({ items: [session], pagination: {} });
      if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
      if (path === "/api/v1/channels/ch_int/sessions/room_1") return ok(session);
      if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
        if (query.subsessionID === "thread_1") {
          if (query.before === "cur_older") {
            return ok({ items: olderPage, pagination: {} });
          }
          return ok({
            items: newerPage,
            pagination: { has_more_before: true, before_cursor: "cur_older" },
          });
        }
        return ok({ items: [rootMsg], pagination: {} });
      }
      return unexpectedRequest("GET", path);
    });

    const { queryClient } = mountChat();
    try {
      await screen.findByText("Thread root");
      fireEvent.click(screen.getByRole("button", { name: /41/ }));
      const drawer = await screen.findByRole("region", { name: conversationText.threadTitle });
      await within(drawer).findByText("Reply r01");

      fireEvent.click(within(drawer).getByRole("button", { name: conversationText.inspectorLoadMore }));
      await within(drawer).findByText("Reply R01");

      const rUpper = within(drawer).getByText("Reply R01");
      const rLower = within(drawer).getByText("Reply r01");
      expect(Boolean(rUpper.compareDocumentPosition(rLower) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    } finally {
      queryClient.clear();
    }
  });

  it("waits for refetch before freezing unread divider when returning A -> B -> A (unreadCount and lastReadMessageID)", async () => {
    const runCase = async (mode: "unreadCount" | "lastReadMessageID") => {
      let visitA = 0;
      const roomB: Session = {
        id: "room_b",
        channelID: "ch_int",
        name: "Other Room",
        content: "B msg",
        lastMessageTime: "2026-12-30T10:00:00Z",
      };
      const aV1Msgs = [
        makeMsg("a1", "Alpha one", "2026-12-30T09:50:00Z"),
        makeMsg("a2", "Alpha two", "2026-12-30T09:51:00Z"),
        makeMsg("a3", "Alpha three", "2026-12-30T09:52:00Z"),
      ];
      const aV2Msgs = [
        ...aV1Msgs,
        makeMsg("n1", "Fresh one", "2026-12-30T10:05:00Z"),
        makeMsg("n2", "Fresh two", "2026-12-30T10:06:00Z"),
      ];
      const aSessionV1: Session = {
        ...session,
        payload: mode === "unreadCount" ? { unreadCount: 2 } : { lastReadMessageID: "a1", unreadCount: 2 },
      };
      const aSessionV2: Session = {
        ...session,
        payload: mode === "unreadCount" ? { unreadCount: 2 } : { lastReadMessageID: "a3", unreadCount: 2 },
      };
      let releaseRefetch!: () => void;
      const waitRefetch = new Promise<void>((resolve) => {
        releaseRefetch = resolve;
      });

      mockRequest("GET", async (path) => {
        if (path === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
        if (path === "/api/v1/channels/ch_int/tools") {
          return ok({ online: true, items: [{ name: "session.list", readOnly: true }] });
        }
        if (path === "/api/v1/channels/ch_int/sessions") {
          return ok({ items: [visitA >= 2 ? aSessionV2 : aSessionV1, roomB], pagination: {} });
        }
        if (path === "/api/v1/channels/ch_int/contacts/u_alice") return ok({ id: "u_alice", name: "Alice" });
        if (path === "/api/v1/channels/ch_int/sessions/room_1") {
          if (visitA >= 2) {
            await waitRefetch;
            return ok(aSessionV2);
          }
          return ok(aSessionV1);
        }
        if (path === "/api/v1/channels/ch_int/sessions/room_b") return ok(roomB);
        if (path === "/api/v1/channels/ch_int/sessions/room_1/messages") {
          if (visitA >= 2) {
            await waitRefetch;
            return ok({ items: aV2Msgs, pagination: {} });
          }
          return ok({ items: aV1Msgs, pagination: {} });
        }
        if (path === "/api/v1/channels/ch_int/sessions/room_b/messages") {
          return ok({ items: [makeMsg("b1", "Beta msg", "2026-12-30T10:00:00Z", { sessionID: "room_b" })], pagination: {} });
        }
        return unexpectedRequest("GET", path);
      });

      visitA = 1;
      const { queryClient } = mountChat("/chat/ch_int/room_1");
      try {
        await screen.findByText("Alpha three");
        const firstDivider = await screen.findByText(conversationText.unreadDivider);
        const a2First = screen.getByText("Alpha two");
        expect(Boolean(firstDivider.compareDocumentPosition(a2First) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

        fireEvent.click(screen.getByRole("link", { name: /Other Room/ }));
        await screen.findByText("Beta msg");

        visitA = 2;
        await queryClient.invalidateQueries({ queryKey: ["session", "ch_int", "room_1"], refetchType: "none" });
        await queryClient.invalidateQueries({ queryKey: ["messages", "ch_int", "room_1"], refetchType: "none" });

        fireEvent.click(screen.getByRole("link", { name: /Release Sync/ }));
        await screen.findByText("Alpha three");
        expect(screen.queryByText(conversationText.unreadDivider)).toBeNull();

        releaseRefetch();
        await screen.findByText("Fresh one");
        const secondDivider = await screen.findByText(conversationText.unreadDivider);
        const a3El = screen.getByText("Alpha three");
        const n1El = screen.getByText("Fresh one");
        expect(Boolean(a3El.compareDocumentPosition(secondDivider) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
        expect(Boolean(secondDivider.compareDocumentPosition(n1El) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
      } finally {
        queryClient.clear();
        cleanup();
        vi.restoreAllMocks();
        vi.spyOn(events, "subscribe").mockImplementation(() => () => undefined);
        vi.spyOn(events, "onResync").mockImplementation(() => () => undefined);
      }
    };

    await runCase("unreadCount");
    await runCase("lastReadMessageID");
  });
});
