import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PluginActionConfirmHost } from "@/components/plugins/plugin-action-confirm-host";
import { client, type Channel, type Principal, type Schemas } from "@/lib/api";
import { setPluginActionConfirmHandler } from "@/lib/view-bridge/confirm";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { createAppRouter } from "@/router";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = (media: string) => ({
    matches: media.includes("min-width"),
    media,
    onchange: null,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent: () => false,
  });
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

class MockPort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  peer?: MockPort;
  closed = false;
  start() {}
  close() {
    this.closed = true;
  }
  postMessage(data: unknown) {
    if (this.closed || !this.peer || this.peer.closed) return;
    this.peer.onmessage?.({ data } as MessageEvent);
  }
}

function connectFrame(iframe: HTMLIFrameElement, options?: { draftAck?: boolean | null }) {
  const port1 = new MockPort();
  const port2 = new MockPort();
  port1.peer = port2;
  port2.peer = port1;
  const messages: Array<{ id?: string; event?: string; value?: unknown; ackID?: string; error?: string; code?: string }> = [];
  let draftAck = options?.draftAck;
  port1.onmessage = (event) => {
    const msg = event.data as { id?: string; event?: string; value?: unknown; ackID?: string; error?: string; code?: string };
    messages.push(msg);
    if (msg?.event === "draft.insert" && typeof msg.ackID === "string" && draftAck !== null && draftAck !== undefined) {
      port1.postMessage({ type: "morning-plugin", id: msg.ackID, value: { inserted: draftAck } });
    }
  };
  act(() => {
    window.dispatchEvent(
      new MessageEvent("message", {
        data: { type: "morning-plugin-connect" },
        source: iframe.contentWindow,
        ports: [port2 as unknown as MessagePort],
      }),
    );
  });
  return {
    messages,
    setDraftAck(next: boolean | null | undefined) {
      draftAck = next;
    },
    async exchange(payload: Record<string, unknown>) {
      const id = String(payload.id);
      port1.postMessage(payload);
      await waitFor(() => expect(messages.some((m) => m.id === id)).toBe(true));
      return messages.find((m) => m.id === id)!;
    },
  };
}

class FakeWebSocket {
  close() {}
}

const ok = <T,>(data: T) => ({ data: { code: "ok", data }, response: new Response(null) });
const COPILOT_SHA = "a".repeat(64);
const NOTES_SHA = "b".repeat(64);
const CHANNEL_SHA = "c".repeat(64);

const builtinChannel: Channel = {
  id: "ch_builtin",
  morningID: "mo_1",
  type: "discord",
  name: "Discord Builtin",
  online: true,
};

const customChannel: Channel = {
  id: "ch_custom",
  morningID: "mo_1",
  type: "discord",
  name: "Discord Custom",
  online: true,
  uiManifest: {
    ui: {
      bridge: 1,
      document: "media://file_doc",
      sha256: CHANNEL_SHA,
      title: "Discord Custom View",
    },
  },
};

const pluginsFixture: Schemas["http.PluginResp"][] = [
  {
    name: "copilot",
    description: "AI Copilot",
    version: "1.0.0",
    enabled: true,
    builtin: false,
    documents: [],
    tools: [],
    acceptedMounts: {
      panels: [{ panelID: "assist", slot: "channel.aside", channelTypes: ["discord"] }],
      actions: [
        { actionID: "open-assist", placement: "channel.header", channelTypes: ["discord"] },
        { actionID: "open-overview", placement: "channel.header", channelTypes: ["discord"] },
      ],
    },
    ui: {
      digest: COPILOT_SHA,
      pages: [{ id: "overview", title: "Copilot Overview" }],
      panels: [
        {
          id: "assist",
          slot: "channel.aside",
          title: "Copilot",
          icon: { name: "sparkles" },
          channelTypes: ["discord"],
        },
      ],
      actions: [
        {
          id: "open-assist",
          placement: "channel.header",
          title: "Ask Copilot",
          icon: { name: "sparkles" },
          channelTypes: ["discord"],
          open: "assist",
        },
        {
          id: "open-overview",
          placement: "channel.header",
          title: "Overview Page",
          icon: { path: "M4 12h16", viewBox: "0 0 24 24", mode: "stroke" },
          channelTypes: ["discord"],
          open: "overview",
        },
      ],
    },
  },
  {
    name: "notes",
    description: "Channel Notes",
    version: "1.0.0",
    enabled: true,
    builtin: false,
    documents: [],
    tools: [],
    acceptedMounts: {
      panels: [
        { panelID: "memo", slot: "channel.aside" },
        { panelID: "slack-only", slot: "channel.aside", channelTypes: ["slack"] },
      ],
    },
    ui: {
      digest: NOTES_SHA,
      panels: [
        {
          id: "memo",
          slot: "channel.aside",
          title: "Notes",
          icon: { name: "file-text" },
        },
        {
          id: "slack-only",
          slot: "channel.aside",
          title: "Slack Panel",
          channelTypes: ["slack"],
        },
      ],
    },
  },
];

function renderApp({
  initialPath,
  admin = true,
  channel = builtinChannel,
  plugins = pluginsFixture,
  messages = [],
}: {
  initialPath: string;
  admin?: boolean;
  channel?: Channel;
  plugins?: Schemas["http.PluginResp"][];
  messages?: Array<Record<string, unknown>>;
}) {
  vi.stubGlobal("WebSocket", FakeWebSocket);
  const principal: Principal = {
    kind: "apikey",
    admin,
    allChannels: admin,
    allChannelsReadOnly: false,
    channelAccess: true,
    morningAccess: admin,
    workspaceRead: false,
    channelPermissions: admin ? [] : [{ channelID: channel.id, readOnly: false }],
  };
  const get = vi.spyOn(client, "GET").mockImplementation((async (endpoint: string) => {
    if (endpoint === "/api/v1/me") return ok(principal);
    if (endpoint === "/api/v1/plugins") return ok({ items: plugins });
    if (endpoint === "/api/v1/channels") return ok({ items: [channel], pagination: {} });
    if (endpoint === "/api/v1/channels/{channelID}") return ok(channel);
    if (endpoint === "/api/v1/channels/{channelID}/tools") {
      return ok({
        items: [
          { name: "session.list", readOnly: true, inputSchema: { type: "object" } },
          { name: "message.list", readOnly: true, inputSchema: { type: "object" } },
          { name: "message.send", readOnly: false, inputSchema: { type: "object" } },
        ],
      });
    }
    if (endpoint === "/api/v1/channels/{channelID}/sessions") {
      return ok({
        items: [
          { id: "ses_1", name: "Alice", content: "Hello", lastMessageTime: "2026-12-05T00:00:00Z" },
          { id: "ses_2", name: "Bob", content: "Hi", lastMessageTime: "2026-12-05T00:05:00Z" },
        ],
        pagination: {},
      });
    }
    if (endpoint === "/api/v1/channels/{channelID}/sessions/{sessionID}") {
      return ok({ id: "ses_1", name: "Alice", content: "Hello", lastMessageTime: "2026-12-05T00:00:00Z" });
    }
    if (endpoint === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages") {
      return ok({ items: messages, pagination: {} });
    }
    if (endpoint === "/api/v1/outbox") return ok({ items: [], pagination: {} });
    return ok({ items: [], pagination: {} });
  }) as never);

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const history = createMemoryHistory({ initialEntries: [initialPath] });
  const router = createAppRouter(queryClient, history);
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
      <PluginActionConfirmHost />
    </QueryClientProvider>,
  );
  return { ...view, router, get };
}

beforeEach(() => chooseLocale("en"));

afterEach(() => {
  cleanup();
  setPluginActionConfirmHandler(null);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("ChannelWorkspace plugin augmentation (channel.aside + deprecated channel.header + insertDraft)", () => {
  it("hides channel.aside and channel.header completely for non-admin principals", async () => {
    const { get } = renderApp({ initialPath: "/chat/ch_builtin/ses_1", admin: false });
    await screen.findByLabelText("Message content");
    expect(screen.queryByRole("button", { name: "Ask Copilot" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Overview Page" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Toggle plugin panel" })).toBeNull();
    expect(document.querySelector("[data-channel-aside='true']")).toBeNull();
    expect(get).not.toHaveBeenCalledWith("/api/v1/plugins", expect.anything());
  });

  it("does not render deprecated channel.header buttons while keeping channel.aside toggle, Tab Strip, and insertDraft to built-in ChatPage composer", async () => {
    renderApp({ initialPath: "/chat/ch_builtin/ses_1", admin: true, channel: builtinChannel });
    const composer = (await screen.findByLabelText("Message content")) as HTMLTextAreaElement;

    const asideToggle = await screen.findByRole("button", { name: "Toggle plugin panel" });
    expect(screen.queryByRole("button", { name: "Ask Copilot" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Overview Page" })).toBeNull();

    fireEvent.click(asideToggle);

    const aside = await waitFor(() => {
      const el = document.querySelector("[data-channel-aside='true']");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });

    const tablist = within(aside).getByRole("tablist");
    expect(within(tablist).getByRole("tab", { name: "Copilot" })).toBeTruthy();
    expect(within(tablist).getByRole("tab", { name: "Notes" })).toBeTruthy();
    expect(within(tablist).queryByRole("tab", { name: "Slack Panel" })).toBeNull();

    const asideFrame = (await screen.findByTitle("Copilot plugin view")) as HTMLIFrameElement;
    expect(asideFrame.getAttribute("src")).toBe(`/api/v1/views/plugin/copilot/assist/${COPILOT_SHA}?scheme=light`);

    const conn = connectFrame(asideFrame);
    const readyReply = await conn.exchange({ id: "r1", op: "ready" });
    const readyCtx = (readyReply.value as { context: { slot: string; channelID: string; sessionID: string; contextRevision: number } }).context;
    expect(readyCtx.slot).toBe("channel.aside");
    expect(readyCtx.channelID).toBe("ch_builtin");
    expect(readyCtx.sessionID).toBe("ses_1");

    const draftReply = await conn.exchange({
      id: "d1",
      op: "ui.insertDraft",
      text: "Suggested reply from Copilot",
      options: { channelID: "ch_builtin", sessionID: "ses_1", contextRevision: readyCtx.contextRevision },
    });
    expect(draftReply.error).toBeUndefined();
    await waitFor(() => expect(composer.value).toBe("Suggested reply from Copilot"));

    const staleReply = await conn.exchange({
      id: "d2",
      op: "ui.insertDraft",
      text: "Stale text",
      options: { channelID: "ch_builtin", sessionID: "ses_1", contextRevision: readyCtx.contextRevision + 99 },
    });
    expect(staleReply.code).toBe("stale_context");
    expect(composer.value).toBe("Suggested reply from Copilot");
  });

  it("routes channel.aside insertDraft to active main custom Channel View's onDraftInsert simultaneously", async () => {
    renderApp({ initialPath: "/channels/ch_custom?session=ses_1", admin: true, channel: customChannel });

    const channelFrame = (await screen.findByTitle(
      formatMessage(channelsText.customViewTitle, { name: "Discord Custom View" }),
    )) as HTMLIFrameElement;
    expect(channelFrame.getAttribute("src")).toBe(`/api/v1/views/channel/ch_custom/${CHANNEL_SHA}?scheme=light`);
    const channelConn = connectFrame(channelFrame, { draftAck: true });
    await channelConn.exchange({ id: "cr1", op: "ready" });

    expect(screen.queryByRole("button", { name: "Ask Copilot" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Overview Page" })).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "Toggle plugin panel" }));
    const asideFrame = (await screen.findByTitle("Copilot plugin view")) as HTMLIFrameElement;
    const asideConn = connectFrame(asideFrame);
    const asideReady = await asideConn.exchange({ id: "ar1", op: "ready" });
    const rev = (asideReady.value as { context: { contextRevision: number } }).context.contextRevision;

    expect(channelFrame.closest("[data-plugin-active='true']")).not.toBeNull();
    expect(asideFrame.closest("[data-plugin-active='true']")).not.toBeNull();

    const draftReply = await asideConn.exchange({
      id: "ad1",
      op: "ui.insertDraft",
      text: "Hello custom channel",
      options: { channelID: "ch_custom", sessionID: "ses_1", contextRevision: rev },
    });
    expect(draftReply.error).toBeUndefined();
    await waitFor(() => {
      expect(channelConn.messages).toContainEqual(
        expect.objectContaining({
          type: "morning-plugin",
          event: "draft.insert",
          value: "Hello custom channel",
          ackID: expect.any(String),
        }),
      );
    });
  });

  it("rejects aside ui.insertDraft with view_not_ready when ready main custom Channel View has no accepting onDraftInsert subscriber", async () => {
    renderApp({ initialPath: "/channels/ch_custom?session=ses_1", admin: true, channel: customChannel });

    const channelFrame = (await screen.findByTitle(
      formatMessage(channelsText.customViewTitle, { name: "Discord Custom View" }),
    )) as HTMLIFrameElement;
    const channelConn = connectFrame(channelFrame, { draftAck: false });
    await channelConn.exchange({ id: "cr-no-sub", op: "ready" });

    fireEvent.click(await screen.findByRole("button", { name: "Toggle plugin panel" }));
    const asideFrame = (await screen.findByTitle("Copilot plugin view")) as HTMLIFrameElement;
    const asideConn = connectFrame(asideFrame);
    const asideReady = await asideConn.exchange({ id: "ar-no-sub", op: "ready" });
    const rev = (asideReady.value as { context: { contextRevision: number } }).context.contextRevision;

    const rejectedReply = await asideConn.exchange({
      id: "ad-no-sub",
      op: "ui.insertDraft",
      text: "Dropped without subscriber",
      options: { channelID: "ch_custom", sessionID: "ses_1", contextRevision: rev },
    });
    expect(rejectedReply.code).toBe("view_not_ready");
    expect(rejectedReply.error).toBeTruthy();

    channelConn.setDraftAck(true);
    const acceptedReply = await asideConn.exchange({
      id: "ad-with-sub",
      op: "ui.insertDraft",
      text: "Accepted with subscriber",
      options: { channelID: "ch_custom", sessionID: "ses_1", contextRevision: rev },
    });
    expect(acceptedReply.error).toBeUndefined();
  });

  it("rejects aside ui.insertDraft with view_not_ready before main custom Channel View is ready, then delivers once ready", async () => {
    renderApp({ initialPath: "/channels/ch_custom?session=ses_1", admin: true, channel: customChannel });

    const channelFrame = (await screen.findByTitle(
      formatMessage(channelsText.customViewTitle, { name: "Discord Custom View" }),
    )) as HTMLIFrameElement;
    const channelConn = connectFrame(channelFrame, { draftAck: true });

    fireEvent.click(await screen.findByRole("button", { name: "Toggle plugin panel" }));
    const asideFrame = (await screen.findByTitle("Copilot plugin view")) as HTMLIFrameElement;
    const asideConn = connectFrame(asideFrame);
    const asideReady = await asideConn.exchange({ id: "ar-cold", op: "ready" });
    const rev = (asideReady.value as { context: { contextRevision: number } }).context.contextRevision;

    const coldReply = await asideConn.exchange({
      id: "ad-cold",
      op: "ui.insertDraft",
      text: "Draft while main is cold",
      options: { channelID: "ch_custom", sessionID: "ses_1", contextRevision: rev },
    });
    expect(coldReply.code).toBe("view_not_ready");
    expect(coldReply.error).toBeTruthy();
    expect(channelConn.messages.filter((m) => m.event === "draft.insert")).toHaveLength(0);

    await channelConn.exchange({ id: "cr-ready", op: "ready" });

    const warmReply = await asideConn.exchange({
      id: "ad-warm",
      op: "ui.insertDraft",
      text: "Draft once main is ready",
      options: { channelID: "ch_custom", sessionID: "ses_1", contextRevision: rev },
    });
    expect(warmReply.error).toBeUndefined();
    await waitFor(() => {
      const delivered = channelConn.messages.filter((m) => m.event === "draft.insert");
      expect(delivered).toHaveLength(1);
      expect(delivered[0]).toEqual(
        expect.objectContaining({
          type: "morning-plugin",
          event: "draft.insert",
          value: "Draft once main is ready",
          ackID: expect.any(String),
        }),
      );
    });
  });

  it("omits plugin header controls completely when plugins only declare deprecated channel.header actions and no channel.aside panels", async () => {
    const headerOnlyPlugins: Schemas["http.PluginResp"][] = [
      {
        name: "legacy-header-only",
        title: "Legacy Header",
        description: "Only declares channel.header",
        version: "1.0.0",
        enabled: true,
        builtin: false,
        documents: [],
        tools: [],
        acceptedMounts: {
          actions: [{ actionID: "open-overview", placement: "channel.header", channelTypes: ["discord"] }],
        },
        ui: {
          digest: COPILOT_SHA,
          pages: [{ id: "overview", title: "Overview" }],
          actions: [
            { id: "open-overview", placement: "channel.header", title: "Manage Legacy", open: "overview", channelTypes: ["discord"] },
          ],
        },
      },
    ];
    renderApp({ initialPath: "/chat/ch_builtin/ses_1", admin: true, channel: builtinChannel, plugins: headerOnlyPlugins });
    await screen.findByLabelText("Message content");
    expect(screen.queryByRole("button", { name: "Manage Legacy" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Toggle plugin panel" })).toBeNull();
  });

  it("pushes updated session context smoothly to channel.aside on session switch, exposes aside settings link, confirms direct send, and saves outbox drafts", async () => {
    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/messages") return ok({ id: "msg_sent_1" });
      if (path === "/api/v1/outbox") {
        return ok({
          id: "ob_draft_1",
          status: "draft",
          requested: "draft",
          targets: [{ channelID: "ch_builtin", sessionID: "ses_2" }],
          candidates: [{ position: 0, contents: [{ type: "text", content: "Saved to outbox" }] }],
        });
      }
      return ok({});
    }) as never);
    const toastSpy = vi.spyOn(toast, "success");

    const { router } = renderApp({ initialPath: "/chat/ch_builtin/ses_1", admin: true, channel: builtinChannel });
    await screen.findByLabelText("Message content");

    fireEvent.click(await screen.findByRole("button", { name: "Toggle plugin panel" }));
    const aside = await waitFor(() => {
      const el = document.querySelector("[data-channel-aside='true']");
      expect(el).not.toBeNull();
      return el as HTMLElement;
    });
    const asideFrame = (await screen.findByTitle("Copilot plugin view")) as HTMLIFrameElement;
    const conn = connectFrame(asideFrame);
    const readyReply = await conn.exchange({ id: "r-switch", op: "ready" });
    const rev1 = (readyReply.value as { context: { contextRevision: number; sessionID: string } }).context.contextRevision;

    await router.navigate({ to: "/chat/$channelID/$sessionID", params: { channelID: "ch_builtin", sessionID: "ses_2" } });

    await waitFor(() => {
      expect(conn.messages).toContainEqual(
        expect.objectContaining({
          type: "morning-plugin",
          event: "context",
          value: expect.objectContaining({ channelID: "ch_builtin", sessionID: "ses_2", contextRevision: rev1 + 1 }),
        }),
      );
    });

    const draftReply = await conn.exchange({
      id: "d-ses2",
      op: "ui.insertDraft",
      text: "Follow up on ses_2",
      options: { channelID: "ch_builtin", sessionID: "ses_2", contextRevision: rev1 + 1 },
    });
    expect(draftReply.error).toBeUndefined();
    expect(toastSpy).toHaveBeenCalledWith("Inserted into composer");

    const sendPromise = conn.exchange({
      id: "s-ses2",
      op: "api.post",
      path: "/messages",
      options: {
        channelID: "ch_builtin",
        contextRevision: rev1 + 1,
        body: { sessionID: "ses_2", contents: [{ type: "text", content: "Direct send reply" }] },
      },
    });
    const confirmDialog = await screen.findByRole("alertdialog", { name: "Confirm sending message" });
    expect(confirmDialog.textContent).toContain("Direct send reply");
    fireEvent.click(within(confirmDialog).getByRole("button", { name: "Send message" }));
    const sendReply = await sendPromise;
    expect(sendReply.error).toBeUndefined();
    expect(postSpy).toHaveBeenCalledWith(
      "/api/v1/channels/{channelID}/messages",
      expect.objectContaining({ params: { path: { channelID: "ch_builtin" } } }),
    );

    const outboxReply = await conn.exchange({
      id: "ob-ses2",
      op: "http",
      kind: "request",
      method: "POST",
      path: "/api/v1/outbox",
      body: {
        name: "Reply draft",
        requested: "draft",
        targets: [{ channelID: "ch_builtin", sessionID: "ses_2" }],
        candidates: [{ contents: [{ type: "text", content: "Saved to outbox" }] }],
      },
    });
    expect(outboxReply.error).toBeUndefined();
    expect(outboxReply.value).toEqual(
      expect.objectContaining({
        id: "ob_draft_1",
        status: "draft",
      }),
    );
    expect(postSpy).toHaveBeenCalledWith(
      "/api/v1/outbox",
      expect.objectContaining({
        body: {
          name: "Reply draft",
          requested: "draft",
          targets: [{ channelID: "ch_builtin", sessionID: "ses_2" }],
          candidates: [{ contents: [{ type: "text", content: "Saved to outbox" }] }],
        },
      }),
    );

    const settingsBtn = within(aside).getByRole("button", { name: "Plugin settings" });
    fireEvent.click(settingsBtn);
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/settings/plugins/installed/copilot");
      expect((router.state.location.search as { tab?: string }).tab).toBe("settings");
    });
  });

  it("filters channel message.menu actions by accepted mounts, channelTypes, and mounted target panel", async () => {
    const slackChannel: Channel = { ...builtinChannel, id: "ch_slack", type: "slack", name: "Slack" };
    const sampleMsg = {
      id: "m_1",
      sessionID: "ses_1",
      channelID: "ch_builtin",
      senderID: "u_alice",
      senderName: "Alice",
      content: "Can we ship 300 units?",
      time: "2026-12-05T00:01:00Z",
      isSelf: false,
    };
    const pkgsWithMessageActions: Schemas["http.PluginResp"][] = [
      {
        name: "discord-reply-helper",
        title: "Reply Helper",
        description: "Reply helper",
        version: "1.0.0",
        enabled: true,
        builtin: false,
        documents: [],
        tools: [],
        acceptedMounts: {
          panels: [{ panelID: "assistant", slot: "channel.aside", channelTypes: ["discord"] }],
          actions: [
            { actionID: "draft-reply", placement: "message.menu", channelTypes: ["discord"] },
            { actionID: "unmounted-panel-action", placement: "message.menu", channelTypes: ["discord"] },
          ],
        },
        ui: {
          digest: COPILOT_SHA,
          panels: [
            { id: "assistant", slot: "channel.aside", title: "Reply Helper", channelTypes: ["discord"] },
            { id: "unmounted-panel", slot: "channel.aside", title: "Unmounted", channelTypes: ["discord"] },
          ],
          actions: [
            { id: "draft-reply", placement: "message.menu", title: "Generate reply", open: "assistant", channelTypes: ["discord"] },
            { id: "unmounted-panel-action", placement: "message.menu", title: "Broken panel action", open: "unmounted-panel", channelTypes: ["discord"] },
            { id: "unaccepted-action", placement: "message.menu", title: "Unaccepted action", open: "assistant", channelTypes: ["discord"] },
          ],
        },
      },
    ];

    renderApp({ initialPath: "/chat/ch_slack/ses_1", admin: true, channel: slackChannel, plugins: pkgsWithMessageActions, messages: [{ ...sampleMsg, channelID: "ch_slack" }] });
    await screen.findByText("Can we ship 300 units?");
    expect(screen.queryByRole("button", { name: "Toggle plugin panel" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Plugin actions" })).toBeNull();

    cleanup();
    vi.restoreAllMocks();
    renderApp({ initialPath: "/chat/ch_builtin/ses_1", admin: true, channel: builtinChannel, plugins: pkgsWithMessageActions, messages: [sampleMsg] });
    const msgText = await screen.findByText("Can we ship 300 units?");
    const msgGroup = msgText.closest(".group") as HTMLElement;
    fireEvent.mouseEnter(msgGroup);
    const msgActionsBtn = await screen.findByRole("button", { name: "Plugin actions" });
    fireEvent.pointerDown(msgActionsBtn, { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(await screen.findByRole("menuitem", { name: "Generate reply" })).toBeTruthy();
    expect(screen.queryByRole("menuitem", { name: "Broken panel action" })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Unaccepted action" })).toBeNull();
  });
});
