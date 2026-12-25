// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PluginActionConfirmHost } from "@/components/plugins/plugin-action-confirm-host";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { setPluginActionConfirmHandler } from "./confirm";
import { httpOp } from "./ops/http";
import { computeViewCapabilities, type BridgeOpContext, type ViewTarget } from "./types";

function okEnvelope(data: unknown) {
  return {
    data: { code: "ok", data },
    response: new Response(null, { status: 200 }),
  } as never;
}

function makeCtx(
  target: ViewTarget,
  opts?: {
    slot?: "page" | "table.view" | "channel.aside";
    isAdmin?: boolean;
    canWrite?: boolean;
    allowedTableIDs?: string[];
    allowTableWrite?: boolean;
    pluginConfig?: Record<string, unknown>;
    pluginTemplates?: Record<string, string>;
    pluginPermissions?: readonly string[];
  },
): BridgeOpContext {
  const slot = opts?.slot ?? "page";
  return {
    owner: {},
    instance: {
      targetKey: target.kind === "plugin" ? `plugin::${target.name}::main::` : `channel::${target.channelID}`,
      target,
      sha: "a".repeat(64),
      reloadCount: 0,
      scheme: "light",
    },
    viewHeaders: () => ({
      "X-Morning-View": target.kind === "plugin" ? `plugin:${target.name}` : `channel:${target.channelID}`,
    }),
    live: () => ({
      visible: true,
      zone: "main",
      allowSuggestions: false,
      context: {
        slot,
        isAdmin: opts?.isAdmin ?? true,
        canWrite: opts?.canWrite ?? true,
        contextRevision: 1,
        ...(opts?.pluginConfig ? { pluginConfig: opts.pluginConfig } : {}),
        ...(opts?.pluginTemplates ? { pluginTemplates: opts.pluginTemplates } : {}),
        ...(opts?.pluginPermissions ? { pluginPermissions: opts.pluginPermissions } : {}),
        ...(target.kind === "channel" ? { channelID: target.channelID } : {}),
      },
      options: {
        ...(opts?.allowedTableIDs ? { allowedTableIDs: opts.allowedTableIDs } : {}),
        ...(opts?.allowTableWrite !== undefined ? { allowTableWrite: opts.allowTableWrite } : {}),
      },
    }),
    getLocation: () => undefined,
    navigate: vi.fn(),
    takeHostUserActivation: vi.fn(() => false),
    startUpload: vi.fn(),
    cancelUpload: vi.fn(),
    abortRequest: vi.fn(),
    setHeader: vi.fn(),
    setSubnavOpen: vi.fn(),
    setHeight: vi.fn(),
    setPublishedContext: vi.fn(),
    markReady: vi.fn(),
    appendConsoleLog: vi.fn(),
    failStartup: vi.fn(),
  } as unknown as BridgeOpContext;
}

afterEach(() => {
  cleanup();
  setPluginActionConfirmHandler(null);
  chooseLocale("zh-Hans");
  vi.restoreAllMocks();
});

describe("M3 Plugin host native confirmation & URL normalization", () => {
  const pluginTarget: ViewTarget = { kind: "plugin", name: "crm-app", entryID: "main", sha: "a".repeat(64) };
  const channelTarget: ViewTarget = { kind: "channel", channelID: "ch_1", sha: "a".repeat(64) };

  it("requires native host confirmation for plugin POST /messages with SendReq contents[] (cancel => 0 POST, confirm => 1 POST)", async () => {
    chooseLocale("en");
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okEnvelope({ id: "msg_1" }));
    render(<PluginActionConfirmHost />);

    const ctx = makeCtx(pluginTarget);
    const canceledPromise = httpOp(
      {
        kind: "api.post",
        path: "/messages",
        options: {
          channelID: "ch_1",
          body: {
            sessionID: "sess_group_1",
            contents: [{ type: "text", content: "Hello team!" }],
          },
        },
      },
      ctx,
    );

    await waitFor(() => expect(screen.getByText("Confirm sending message")).toBeTruthy());
    expect(screen.getByText(/ch_1/)).toBeTruthy();
    expect(screen.getByText(/sess_group_1/)).toBeTruthy();
    expect(screen.getByText("Hello team!")).toBeTruthy();
    expect(postSpy).toHaveBeenCalledTimes(0);

    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    await expect(canceledPromise).rejects.toMatchObject({ code: "canceled" });
    expect(postSpy).toHaveBeenCalledTimes(0);

    const confirmedPromise = httpOp(
      {
        kind: "api.post",
        path: "/messages",
        options: {
          channelID: "ch_1",
          body: {
            sessionID: "sess_group_1",
            contents: [{ type: "text", content: "Approved text" }],
          },
        },
      },
      ctx,
    );

    await waitFor(() => expect(screen.getByText("Approved text")).toBeTruthy());
    expect(postSpy).toHaveBeenCalledTimes(0);
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await expect(confirmedPromise).resolves.toEqual({ data: { id: "msg_1" } });
    expect(postSpy).toHaveBeenCalledTimes(1);
  });

  it("renders multi-item contents[], media-only items, mentions, and raw JSON fallback for unrecognized payloads", async () => {
    chooseLocale("en");
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okEnvelope({ id: "msg_2" }));
    render(<PluginActionConfirmHost />);
    const ctx = makeCtx(pluginTarget);

    const multiPromise = httpOp(
      {
        kind: "api.post",
        path: "/messages",
        options: {
          channelID: "ch_1",
          body: {
            sessionID: "sess_multi",
            contents: [
              { type: "text", content: "First update", mentions: [{ contactID: "c_1", name: "Alice" }] },
              {
                type: "image",
                content: "Quarterly chart",
                media: [{ type: "image", name: "q4.png", url: "media://file_1" }],
              },
            ],
          },
        },
      },
      ctx,
    );

    await waitFor(() => {
      const box = document.querySelector("[data-plugin-confirm-message-text]");
      expect(box?.textContent).toContain("1. First update mentions: @Alice");
      expect(box?.textContent).toContain("2. [image] Quarterly chart [media: q4.png (image)]");
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await expect(multiPromise).resolves.toEqual({ data: { id: "msg_2" } });
    expect(postSpy).toHaveBeenCalledTimes(1);

    const mediaOnlyPromise = httpOp(
      {
        kind: "api.post",
        path: "/messages",
        options: {
          channelID: "ch_1",
          body: {
            sessionID: "sess_media",
            contents: [
              {
                type: "image",
                content: "",
                media: [{ type: "image", name: "snapshot.png", url: "media://file_2" }],
              },
            ],
          },
        },
      },
      ctx,
    );

    await waitFor(() => {
      const box = document.querySelector("[data-plugin-confirm-message-text]");
      expect(box?.textContent).toContain("[image] [media: snapshot.png (image)]");
      expect(box?.textContent).not.toContain("(empty)");
    });
    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    await expect(mediaOnlyPromise).rejects.toMatchObject({ code: "canceled" });
    expect(postSpy).toHaveBeenCalledTimes(1);

    const malformedPromise = httpOp(
      {
        kind: "request",
        method: "POST",
        path: "/api/v1/channels/ch_1/messages",
        body: { sessionID: "sess_raw", contents: [], customPayload: "opaque" },
      },
      ctx,
    );

    await waitFor(() => {
      const box = document.querySelector("[data-plugin-confirm-message-text]");
      expect(box?.textContent).toContain('"customPayload":"opaque"');
      expect(box?.textContent).not.toContain("(empty)");
    });
    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    await expect(malformedPromise).rejects.toMatchObject({ code: "canceled" });
    expect(postSpy).toHaveBeenCalledTimes(1);
  });

  it("also enforces confirmation when plugin uses raw request op for POST /messages and bulk rows/delete", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okEnvelope({ ok: true }));
    const confirmSpy = vi.fn().mockResolvedValueOnce(false).mockResolvedValueOnce(true).mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    setPluginActionConfirmHandler(confirmSpy);

    const ctx = makeCtx(pluginTarget);

    await expect(
      httpOp(
        {
          kind: "request",
          method: "POST",
          path: "/api/v1/channels/ch_1/messages",
          body: { sessionID: "s1", contents: [{ type: "text", content: "raw msg" }] },
        },
        ctx,
      ),
    ).rejects.toMatchObject({ code: "canceled" });
    expect(postSpy).toHaveBeenCalledTimes(0);
    expect(confirmSpy).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({ kind: "send_message", channelID: "ch_1", sessionID: "s1", text: "raw msg" }),
      undefined,
    );

    await expect(
      httpOp(
        {
          kind: "request",
          method: "POST",
          path: "/api/v1/channels/ch_1/messages",
          body: { sessionID: "s1", contents: [{ type: "text", content: "raw msg" }] },
        },
        ctx,
      ),
    ).resolves.toEqual({ ok: true });
    expect(postSpy).toHaveBeenCalledTimes(1);

    await expect(
      httpOp({ kind: "request", method: "POST", path: "/api/v1/workspace/tables/nd_1/rows/delete", body: { rowIDs: ["r1", "r2", "r3"] } }, ctx),
    ).rejects.toMatchObject({ code: "canceled" });
    expect(postSpy).toHaveBeenCalledTimes(1);

    await expect(
      httpOp({ kind: "request", method: "POST", path: "/api/v1/workspace/tables/nd_1/rows/delete", body: { filter: { status: "done" } } }, ctx),
    ).resolves.toEqual({ ok: true });
    expect(postSpy).toHaveBeenCalledTimes(2);
    expect(confirmSpy).toHaveBeenCalledTimes(4);
  });

  it("prompts for bulk (>1 row) and filter deletes in table.mutateRows, allows single-row delete without prompt, and allows page slot writes", async () => {
    chooseLocale("en");
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okEnvelope({ deleted: 3 }));
    render(<PluginActionConfirmHost />);

    const ctx = makeCtx(pluginTarget, {
      slot: "page",
      isAdmin: true,
      pluginConfig: { tasks: { table: "nd_tasks" } },
    });

    await expect(
      httpOp({ kind: "table.mutateRows", tableID: "nd_tasks", payload: { op: "delete", rowIDs: ["r1"] } }, ctx),
    ).resolves.toEqual({ deleted: 3 });
    expect(postSpy).toHaveBeenCalledTimes(1);

    const bulkCancel = httpOp(
      { kind: "table.mutateRows", tableID: "nd_tasks", payload: { op: "delete", rowIDs: ["r1", "r2", "r3"] } },
      ctx,
    );
    await waitFor(() => expect(screen.getByText("Confirm bulk row deletion")).toBeTruthy());
    expect(screen.getByText(/3 rows/)).toBeTruthy();
    expect(postSpy).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    await expect(bulkCancel).rejects.toMatchObject({ code: "canceled" });
    expect(postSpy).toHaveBeenCalledTimes(1);

    const filterConfirm = httpOp(
      { kind: "table.mutateRows", tableID: "nd_tasks", payload: { op: "delete", filter: { done: true } } },
      ctx,
    );
    await waitFor(() => expect(screen.getByText(/done/)).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "Delete rows" }));
    await expect(filterConfirm).resolves.toEqual({ deleted: 3 });
    expect(postSpy).toHaveBeenCalledTimes(2);
  });

  it("lets channel views send messages immediately without host confirmation popup", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okEnvelope({ id: "msg_ch" }));
    const confirmSpy = vi.fn(async () => false);
    setPluginActionConfirmHandler(confirmSpy);

    const ctx = makeCtx(channelTarget, { slot: "channel.aside" });
    await expect(
      httpOp(
        { kind: "api.post", path: "/messages", options: { body: { sessionID: "s1", content: "channel reply" } } },
        ctx,
      ),
    ).resolves.toEqual({ data: { id: "msg_ch" } });

    expect(confirmSpy).not.toHaveBeenCalled();
    expect(postSpy).toHaveBeenCalledTimes(1);
  });

  it("rejects percent-encoded path traversal (%2e%2e) in request op", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue(okEnvelope({}));
    const ctx = makeCtx(pluginTarget);

    for (const badPath of [
      "/api/v1/%2e%2e/secret",
      "/api/v1/%2e%2e%2flogin",
      "/api/v1/%252e%252e/admin",
      "/api/v1/channels/..%2fplugins",
      "/api/v1/channels\\..\\plugins",
    ]) {
      await expect(httpOp({ kind: "request", method: "GET", path: badPath }, ctx)).rejects.toThrow();
    }
    expect(getSpy).not.toHaveBeenCalled();
  });

  it("allows page slot with library.read to read any Library table by ID while gating writes on library.write and keeping channel views isolated (M7)", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue(okEnvelope({ id: "nd_any", name: "Tasks", fields: [] }));
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okEnvelope({ updated: 1 }));

    const readOnlyCtx = makeCtx(pluginTarget, {
      slot: "page",
      isAdmin: true,
      pluginPermissions: ["library.read"],
    });
    const readCaps = computeViewCapabilities(pluginTarget, readOnlyCtx.live().context, false);
    expect(readCaps).toContain("table.read");
    expect(readCaps).not.toContain("table.write");

    await expect(httpOp({ kind: "table.getSchema", tableID: "nd_any" }, readOnlyCtx)).resolves.toMatchObject({ id: "nd_any" });
    expect(getSpy).toHaveBeenCalledTimes(1);

    await expect(
      httpOp({ kind: "table.mutateRows", tableID: "nd_any", payload: { op: "insert", rows: [{ title: "x" }] } }, readOnlyCtx),
    ).rejects.toMatchObject({ code: "forbidden_table_write" });
    expect(postSpy).not.toHaveBeenCalled();

    const readWriteCtx = makeCtx(pluginTarget, {
      slot: "page",
      isAdmin: true,
      pluginPermissions: ["library.read", "library.write"],
    });
    const rwCaps = computeViewCapabilities(pluginTarget, readWriteCtx.live().context, false);
    expect(rwCaps).toContain("table.read");
    expect(rwCaps).toContain("table.write");
    await expect(
      httpOp({ kind: "table.mutateRows", tableID: "nd_any", payload: { op: "insert", rows: [{ title: "x" }] } }, readWriteCtx),
    ).resolves.toEqual({ updated: 1 });
    expect(postSpy).toHaveBeenCalledTimes(1);

    const chCtx = makeCtx(channelTarget, {
      slot: "page",
      isAdmin: true,
      pluginPermissions: ["library.read", "library.write"],
    });
    await expect(httpOp({ kind: "table.getSchema", tableID: "nd_any" }, chCtx)).rejects.toMatchObject({ code: "forbidden_table_scope" });
  });
});
