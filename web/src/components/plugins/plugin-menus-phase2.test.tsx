import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { StatusBadge } from "@/components/common";
import { MessageRow } from "@/components/conversation";
import {
  useStatelessView,
  type InvokePluginActionRequest,
  type MorningContextAction,
  type PluginViewContext,
  type ViewTarget,
} from "@/lib/plugin-session";
import { pt } from "@/locales/plugins";
import { shared } from "@/locales/shared";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
}));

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

function makePortPair() {
  const port1 = new MockPort();
  const port2 = new MockPort();
  port1.peer = port2;
  port2.peer = port1;
  return { port1, port2 };
}

const SHA_A = "a".repeat(64);

function makeQueryClient(isAdmin: boolean) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(["me"], { kind: isAdmin ? "local_admin" : "apikey", admin: isAdmin, channelPermissions: [] });
  return qc;
}

function ChannelViewHost({
  target,
  context,
  onInvokeAction,
}: {
  target: ViewTarget;
  context: PluginViewContext;
  onInvokeAction?: (invocation: InvokePluginActionRequest) => void | Promise<void>;
}) {
  const { documentUrl, status, iframe } = useStatelessView(target, {
    context,
    visible: true,
    onInvokeAction,
  });
  return (
    <div>
      <span data-testid="status">{status}</span>
      {documentUrl && <iframe ref={iframe} title="channel-view-frame" src={documentUrl} />}
    </div>
  );
}

const SAMPLE_ACTIONS: MorningContextAction[] = [
  {
    id: "inspect-session",
    package: "local-crm",
    placement: "session.menu",
    title: "Inspect Session",
  },
  {
    id: "save-note",
    package: "local-crm",
    placement: "message.menu",
    title: "Save Message Note",
  },
];

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Phase 2 Menus & ui.invokeAction protocol", () => {
  it("pushes context.actions synchronously for admin Channel views and enforces security checks on ui.invokeAction", async () => {
    const onInvokeAction = vi.fn();
    const target: ViewTarget = {
      kind: "channel",
      channelID: "ch_authoritative",
      sha: SHA_A,
    };
    const qc = makeQueryClient(true);
    const { findByTitle } = render(
      <QueryClientProvider client={qc}>
        <ChannelViewHost
          target={target}
          context={{
            slot: "page",
            channelID: "ch_authoritative",
            channelType: "discord",
            sessionID: "sess_9",
            isAdmin: true,
            contextRevision: 7,
            actions: SAMPLE_ACTIONS,
          }}
          onInvokeAction={onInvokeAction}
        />
      </QueryClientProvider>,
    );

    const iframe = (await findByTitle("channel-view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
    port1.onmessage = (event) =>
      replies.push(event.data as { id?: string; value?: unknown; error?: string; code?: string });

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "ready-1", op: "ready" });
    });

    await waitFor(() => expect(replies.some((r) => r.id === "ready-1")).toBe(true));
    const ready = replies.find((r) => r.id === "ready-1") as {
      value: { context: PluginViewContext; capabilities: string[] };
    };
    expect(ready.value.context.actions).toEqual(SAMPLE_ACTIONS);
    expect(ready.value.capabilities).toContain("ui.invokeAction");

    act(() => {
      port1.postMessage({
        id: "inv-ok",
        op: "ui.invokeAction",
        actionID: "save-note",
        payload: {
          package: "local-crm",
          sessionID: "sess_9",
          messageID: "msg_42",
          contextRevision: 7,
        },
      });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "inv-ok")).toBe(true));
    expect(replies.find((r) => r.id === "inv-ok")?.error).toBeUndefined();
    expect(onInvokeAction).toHaveBeenCalledWith({
      package: "local-crm",
      actionID: "save-note",
      channelID: "ch_authoritative",
      sessionID: "sess_9",
      messageID: "msg_42",
    });

    act(() => {
      port1.postMessage({
        id: "inv-stale",
        op: "ui.invokeAction",
        actionID: "save-note",
        payload: {
          package: "local-crm",
          contextRevision: 6,
        },
      });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "inv-stale")).toBe(true));
    const stale = replies.find((r) => r.id === "inv-stale");
    expect(stale?.code).toBe("stale_context");

    act(() => {
      port1.postMessage({
        id: "inv-missing",
        op: "ui.invokeAction",
        actionID: "not-registered",
        payload: {
          package: "local-crm",
          contextRevision: 7,
        },
      });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "inv-missing")).toBe(true));
    expect(replies.find((r) => r.id === "inv-missing")?.code).toBe("not_found");

    act(() => {
      port1.postMessage({
        id: "inv-forged-channel",
        op: "ui.invokeAction",
        actionID: "save-note",
        payload: {
          package: "local-crm",
          channelID: "ch_forged",
          contextRevision: 7,
        },
      });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "inv-forged-channel")).toBe(true));
    expect(replies.find((r) => r.id === "inv-forged-channel")?.error).toBeTruthy();
    expect(onInvokeAction).toHaveBeenCalledTimes(1);
  });

  it("forces context.actions to [] and rejects ui.invokeAction with permission_denied for non-administrators", async () => {
    const onInvokeAction = vi.fn();
    const target: ViewTarget = {
      kind: "channel",
      channelID: "ch_1",
      sha: SHA_A,
    };
    const qc = makeQueryClient(false);
    const { findByTitle } = render(
      <QueryClientProvider client={qc}>
        <ChannelViewHost
          target={target}
          context={{
            slot: "page",
            channelID: "ch_1",
            channelType: "discord",
            isAdmin: false,
            contextRevision: 1,
            actions: SAMPLE_ACTIONS,
          }}
          onInvokeAction={onInvokeAction}
        />
      </QueryClientProvider>,
    );

    const iframe = (await findByTitle("channel-view-frame")) as HTMLIFrameElement;
    const { port1, port2 } = makePortPair();
    const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
    port1.onmessage = (event) =>
      replies.push(event.data as { id?: string; value?: unknown; error?: string; code?: string });

    act(() => {
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: iframe.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "ready-na", op: "ready" });
    });

    await waitFor(() => expect(replies.some((r) => r.id === "ready-na")).toBe(true));
    const ready = replies.find((r) => r.id === "ready-na") as {
      value: { context: PluginViewContext; capabilities: string[] };
    };
    expect(ready.value.context.actions).toEqual([]);
    expect(ready.value.capabilities).not.toContain("ui.invokeAction");

    act(() => {
      port1.postMessage({
        id: "inv-na",
        op: "ui.invokeAction",
        actionID: "save-note",
        payload: {
          package: "local-crm",
          contextRevision: 1,
        },
      });
    });
    await waitFor(() => expect(replies.some((r) => r.id === "inv-na")).toBe(true));
    expect(replies.find((r) => r.id === "inv-na")?.code).toBe("permission_denied");
    expect(onInvokeAction).not.toHaveBeenCalled();
  });

  it("renders built-in message.menu actions on MessageItem and invokes callback with the message", async () => {
    const user = userEvent.setup();
    const onInvoke = vi.fn();
    const msg = {
      id: "msg_100",
      channelID: "ch_1",
      sessionID: "sess_1",
      type: "text",
      content: "Hello plugin menu",
      senderID: "u_1",
      senderName: "Alice",
      isSelf: false,
      time: "2026-01-01T10:00:00Z",
    };

    const { rerender } = render(
      <MessageRow
        message={msg as never}
        compact={false}
        markdown={false}
        pluginActions={[{ key: "local-crm/save-note", title: "Save Message Note", icon: { name: "sparkles" } }]}
        onInvokePluginAction={onInvoke}
      />,
    );

    await user.hover(screen.getByText("Alice"));
    const trigger = await screen.findByRole("button", { name: pt("PluginActions") });
    fireEvent.keyDown(trigger, { key: "ArrowDown" });
    const menuItem = await screen.findByRole("menuitem", { name: "Save Message Note" });
    fireEvent.click(menuItem);
    expect(onInvoke).toHaveBeenCalledWith("local-crm/save-note", msg);

    rerender(<MessageRow message={msg as never} compact={false} markdown={false} />);
    await user.hover(screen.getByText("Alice"));
    expect(screen.queryByRole("button", { name: pt("PluginActions") })).toBeNull();
  });

  it("renders denied_by_plugin status badge cleanly", () => {
    render(<StatusBadge status="denied_by_plugin" />);
    expect(screen.getByText(shared.statusDeniedByPlugin)).toBeTruthy();
  });
});
