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
});
