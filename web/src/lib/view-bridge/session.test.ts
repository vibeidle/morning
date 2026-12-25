import type { ExternalToast } from "sonner";
import { afterEach, describe, expect, it, vi } from "vitest";
import { errorsChinese } from "@/locales/errors";
import { client } from "../api";
import * as fileUpload from "../file-upload";
import { ViewBridgeSession, type ViewSessionState } from "./session";
import { buildViewDocumentUrl, type LoadedViewInstance, type PluginViewContext, type ViewUploadFrame } from "./types";

interface CapturedToast {
  id: string | number;
  passedID: string | number | undefined;
  message: unknown;
  options: ExternalToast | undefined;
}

const toastHarness = vi.hoisted(() => {
  let seq = 0;
  const calls: CapturedToast[] = [];
  const toastFn = Object.assign(
    vi.fn((message: unknown, options?: ExternalToast) => {
      const id = options?.id ?? ++seq;
      calls.push({ id, passedID: options?.id, message, options });
      return id;
    }),
    {
      info: vi.fn(),
      success: vi.fn(),
      error: vi.fn(),
      dismiss: vi.fn(),
    },
  );
  return {
    calls,
    toastFn,
    reset() {
      seq = 0;
      calls.length = 0;
      toastFn.mockClear();
      toastFn.info.mockClear();
      toastFn.success.mockClear();
      toastFn.error.mockClear();
      toastFn.dismiss.mockClear();
    },
  };
});

vi.mock("sonner", () => ({ toast: toastHarness.toastFn }));

function stubUserActivation(isActive: boolean) {
  Object.defineProperty(navigator, "userActivation", {
    configurable: true,
    value: { isActive, hasBeenActive: isActive },
  });
}

function clickToastAction(captured: CapturedToast) {
  const action = captured.options?.action as { label: string; onClick: (event: unknown) => void } | undefined;
  if (!action?.onClick) throw new Error("Toast has no action onClick");
  action.onClick({});
}

function dismissToast(captured: CapturedToast) {
  captured.options?.onDismiss?.({ id: captured.id } as never);
}

function autoCloseToast(captured: CapturedToast) {
  captured.options?.onAutoClose?.({ id: captured.id } as never);
}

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

afterEach(() => {
  for (const captured of [...toastHarness.calls]) {
    dismissToast(captured);
  }
  toastHarness.reset();
  delete window.morningBridge;
  delete (navigator as { userActivation?: unknown }).userActivation;
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("ViewBridgeSession (pure TypeScript, React-free)", () => {
  it("runs handshake, enforces FORBIDDEN_IDENTITY_KEYS, contextRevision, activation window, and allowlist without React", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: { code: "ok", data: { items: [] } },
      response: new Response(null, { status: 200 }),
    } as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: { code: "ok", data: { ok: true } },
      response: new Response(null, { status: 200 }),
    } as never);
    const openSpy = vi.spyOn(window, "open").mockReturnValue(null);

    const frame = document.createElement("iframe");
    document.body.appendChild(frame);
    const states: ViewSessionState[] = [];
    const context: PluginViewContext = {
      slot: "page",
      channelID: "ch_unit",
      sessionID: "ses_1",
      contextRevision: 5,
      canWrite: true,
    };
    const instance: LoadedViewInstance = {
      targetKey: "channel::ch_unit",
      target: { kind: "channel", channelID: "ch_unit", sha: SHA_A },
      sha: SHA_A,
      reloadCount: 0,
      scheme: "dark",
    };
    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => frame,
        getLive: () => ({ context, visible: true, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        handshakeTimeoutMs: 10_000,
      },
      (next) => states.push(next),
    );
    session.start();

    try {
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);

      const foreign = makePortPair();
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: window,
          ports: [foreign.port2 as unknown as MessagePort],
        }),
      );
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );

      const exchange = async (payload: Record<string, unknown>) => {
        const id = String(payload.id);
        port1.postMessage(payload);
        await vi.waitFor(() => {
          expect(replies.some((r) => r.id === id)).toBe(true);
        });
        return replies.find((r) => r.id === id)!;
      };

      const ready = await exchange({ id: "r1", op: "ready" });
      expect(ready.error).toBeUndefined();
      expect(states.at(-1)?.status).toBe("ready");

      const forgedIdentity = await exchange({ id: "f1", op: "api.get", path: "/sessions", channelID: "ch_evil" });
      expect(forgedIdentity.error).toBeTruthy();

      const disallowedPath = await exchange({ id: "p1", op: "api.get", path: "/../admin/secrets" });
      expect(disallowedPath.error).toBeTruthy();

      const stalePost = await exchange({
        id: "s1",
        op: "api.post",
        path: "/sync",
        options: { body: { refresh: true }, contextRevision: 4 },
      });
      expect(stalePost.code).toBe("stale_context");

      frame.tabIndex = 0;
      frame.focus();
      stubUserActivation(false);

      port1.postMessage({ id: "e1", op: "openExternal", url: "https://example.com" });
      await vi.waitFor(() => {
        expect(toastHarness.calls).toHaveLength(1);
      });
      expect(openSpy).not.toHaveBeenCalled();
      expect(replies.some((r) => r.id === "e1")).toBe(false);
      dismissToast(toastHarness.calls[0]);
      await vi.waitFor(() => {
        expect(replies.some((r) => r.id === "e1")).toBe(true);
      });
      expect(replies.find((r) => r.id === "e1")?.code).toBe("canceled");

      frame.dispatchEvent(new Event("pointerdown", { bubbles: true }));
      port1.postMessage({ id: "e1b", op: "openExternal", url: "https://example.com" });
      await vi.waitFor(() => {
        expect(toastHarness.calls).toHaveLength(2);
      });
      expect(openSpy).not.toHaveBeenCalled();
      dismissToast(toastHarness.calls[1]);
      await vi.waitFor(() => {
        expect(replies.some((r) => r.id === "e1b")).toBe(true);
      });

      stubUserActivation(true);
      const allowedExt = await exchange({ id: "e2", op: "openExternal", url: "https://example.com" });
      expect(allowedExt.error).toBeUndefined();
      expect(openSpy).toHaveBeenCalledWith("https://example.com", "_blank", "noopener,noreferrer");

      expect(getSpy).not.toHaveBeenCalled();
      expect(postSpy).not.toHaveBeenCalled();
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("attaches iframe-relative viewport point coordinates to origin:'drop' upload frames", async () => {
    vi.spyOn(fileUpload, "uploadFile").mockImplementation(async (_source, _signal, _onProgress, onByteProgress) => {
      onByteProgress?.(64, 128);
      return {
        ref: "media://file_01960000-0000-7000-8000-000000000001",
        mimeType: "image/png",
        size: 128,
      } as never;
    });

    const frame = document.createElement("iframe");
    document.body.appendChild(frame);
    vi.spyOn(frame, "getBoundingClientRect").mockReturnValue({
      left: 120,
      top: 44,
      right: 920,
      bottom: 644,
      width: 800,
      height: 600,
      x: 120,
      y: 44,
      toJSON: () => ({}),
    } as DOMRect);

    const context: PluginViewContext = {
      slot: "page",
      channelID: "ch_drop",
      contextRevision: 1,
      canWrite: true,
    };
    const instance: LoadedViewInstance = {
      targetKey: "channel::ch_drop",
      target: { kind: "channel", channelID: "ch_drop", sha: SHA_A },
      sha: SHA_A,
      reloadCount: 0,
      scheme: "light",
    };
    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => frame,
        getLive: () => ({ context, visible: true, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        handshakeTimeoutMs: 10_000,
      },
      () => {},
    );
    session.start();

    try {
      const { port1, port2 } = makePortPair();
      const events: Array<{ id?: string; event?: string; value?: unknown }> = [];
      port1.onmessage = (event) => events.push(event.data as never);

      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      port1.postMessage({ id: "r1", op: "ready" });
      await vi.waitFor(() => {
        expect(events.some((e) => e.id === "r1")).toBe(true);
      });

      session.handleFileDrop({
        x: 685,
        y: 412,
        files: [{ handle: "h1", name: "shot.png", size: 128 }],
      });

      await vi.waitFor(() => {
        const uploadFrames = events.filter((e) => e.event === "files.upload").map((e) => e.value as ViewUploadFrame);
        expect(uploadFrames.some((f) => f.status === "ready")).toBe(true);
      });

      const uploadFrames = events.filter((e) => e.event === "files.upload").map((e) => e.value as ViewUploadFrame);
      expect(uploadFrames.length).toBeGreaterThanOrEqual(2);
      for (const f of uploadFrames) {
        expect(f.origin).toBe("drop");
        expect(f.point).toEqual({ x: 565, y: 368 });
      }
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("routes openMessage uniformly by explicit peek option without plugin-name special cases", async () => {
    const frame = document.createElement("iframe");
    document.body.appendChild(frame);
    const navigate = vi.fn(async () => {});
    const openEvidence = vi.fn(() => true);
    const context: PluginViewContext = { slot: "page", contextRevision: 1 };
    const instance: LoadedViewInstance = {
      targetKey: "plugin::today::brief::",
      target: { kind: "plugin", name: "today", entryID: "brief", sha: SHA_A },
      sha: SHA_A,
      reloadCount: 0,
      scheme: "light",
    };
    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => frame,
        getLive: () => ({ context, visible: true, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate,
        openEvidence,
        handshakeTimeoutMs: 10_000,
      },
      () => {},
    );
    session.start();

    try {
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);

      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );

      const exchange = async (payload: Record<string, unknown>) => {
        const id = String(payload.id);
        port1.postMessage(payload);
        await vi.waitFor(() => {
          expect(replies.some((r) => r.id === id)).toBe(true);
        });
        return replies.find((r) => r.id === id)!;
      };

      await exchange({ id: "r1", op: "ready" });

      const msgURI = "morning://channels/ch_work/sessions/sess_1/messages/msg_42";
      const peekReply = await exchange({ id: "m1", op: "openMessage", ref: msgURI, options: { peek: true } });
      expect(peekReply.error).toBeUndefined();
      expect(openEvidence).toHaveBeenCalledWith(msgURI);
      expect(navigate).not.toHaveBeenCalled();

      const defaultReply = await exchange({ id: "m2", op: "openMessage", ref: msgURI });
      expect(defaultReply.error).toBeUndefined();
      expect(openEvidence).toHaveBeenCalledTimes(1);
      expect(navigate).toHaveBeenCalledTimes(1);

      const navReply = await exchange({ id: "m3", op: "openMessage", ref: msgURI, options: { peek: false } });
      expect(navReply.error).toBeUndefined();
      expect(navigate).toHaveBeenCalledTimes(2);
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("enforces single-use userActivation, reset only after observing false, and hidden-view rejection for openExternal and files.save", async () => {
    const openSpy = vi.spyOn(window, "open").mockReturnValue(null);
    const saveChannelFile = vi.fn(async () => ({ name: "clip.mp4", path: "/tmp/Downloads/clip.mp4" }));
    const openExternalBridge = vi.fn(async () => {});
    const createObjectURL = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:mock");
    const revokeObjectURL = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const frame = document.createElement("iframe");
    frame.tabIndex = 0;
    document.body.appendChild(frame);
    frame.focus();

    let visible = true;
    const context: PluginViewContext = { slot: "page", channelID: "ch_act", contextRevision: 1 };
    const instance: LoadedViewInstance = {
      targetKey: "channel::ch_act",
      target: { kind: "channel", channelID: "ch_act", sha: SHA_A },
      sha: SHA_A,
      reloadCount: 0,
      scheme: "light",
    };
    const session = new ViewBridgeSession(
      instance,
      {
        getIframe: () => frame,
        getLive: () => ({ context, visible, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        handshakeTimeoutMs: 10_000,
      },
      () => {},
    );
    session.start();

    try {
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string; status?: number }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      const waitReply = async (id: string) => {
        await vi.waitFor(() => {
          expect(replies.some((r) => r.id === id)).toBe(true);
        });
        return replies.find((r) => r.id === id)!;
      };
      const exchange = async (payload: Record<string, unknown>) => {
        port1.postMessage(payload);
        return waitReply(String(payload.id));
      };

      await exchange({ id: "r1", op: "ready" });

      stubUserActivation(false);
      const badJS = await exchange({ id: "bad1", op: "openExternal", url: "javascript:alert(1)" });
      expect(badJS.error).toBeTruthy();
      expect(toastHarness.calls).toHaveLength(0);

      window.morningBridge = {
        version: 1,
        localAdministrator: true,
        channel: vi.fn() as never,
        stream: vi.fn(),
        events: vi.fn(),
        request: vi.fn(),
        saveChannelFile,
        openExternal: openExternalBridge,
      };
      stubUserActivation(true);
      const ext1 = await exchange({ id: "ext1", op: "openExternal", url: "https://example.com/1" });
      expect(ext1.error).toBeUndefined();
      expect(openExternalBridge).toHaveBeenCalledTimes(1);
      expect(openExternalBridge).toHaveBeenCalledWith("https://example.com/1");
      expect(openSpy).not.toHaveBeenCalled();

      stubUserActivation(false);
      stubUserActivation(true);
      port1.postMessage({ id: "ext2", op: "openExternal", url: "https://example.com/2" });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(1));
      expect(openExternalBridge).toHaveBeenCalledTimes(1);
      clickToastAction(toastHarness.calls[0]);
      const ext2 = await waitReply("ext2");
      expect(ext2.error).toBeUndefined();
      expect(openExternalBridge).toHaveBeenCalledTimes(2);

      stubUserActivation(false);
      port1.postMessage({ id: "ext3", op: "openExternal", url: "https://example.com/3" });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(2));
      clickToastAction(toastHarness.calls[1]);
      expect((await waitReply("ext3")).error).toBeUndefined();
      expect(openExternalBridge).toHaveBeenCalledTimes(3);

      delete window.morningBridge.openExternal;
      stubUserActivation(true);
      const ext4 = await exchange({ id: "ext4", op: "openExternal", url: "https://example.com/4" });
      expect(ext4.error).toBeUndefined();
      expect(openSpy).toHaveBeenCalledTimes(1);
      expect(openSpy).toHaveBeenCalledWith("https://example.com/4", "_blank", "noopener,noreferrer");

      stubUserActivation(false);
      port1.postMessage({ id: "save-reset", op: "files.save", options: { ref: "media://f0", name: "a.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(3));
      dismissToast(toastHarness.calls[2]);
      expect((await waitReply("save-reset")).code).toBe("canceled");

      stubUserActivation(true);
      const save1 = await exchange({ id: "save1", op: "files.save", options: { ref: "media://f1", name: "clip.mp4" } });
      expect(save1.error).toBeUndefined();
      expect(saveChannelFile).toHaveBeenCalledTimes(1);

      port1.postMessage({ id: "save2", op: "files.save", options: { ref: "media://f2", name: "clip2.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(4));
      expect(saveChannelFile).toHaveBeenCalledTimes(1);
      clickToastAction(toastHarness.calls[3]);
      expect((await waitReply("save2")).error).toBeUndefined();
      expect(saveChannelFile).toHaveBeenCalledTimes(2);

      visible = false;
      stubUserActivation(true);
      const hiddenExt = await exchange({ id: "hid1", op: "openExternal", url: "https://example.com/hidden" });
      expect(hiddenExt.error).toBeTruthy();
      const hiddenSave = await exchange({ id: "hid2", op: "files.save", options: { ref: "media://f3", name: "hidden.mp4" } });
      expect(hiddenSave.error).toBeTruthy();
      expect(toastHarness.calls).toHaveLength(4);

      expect(createObjectURL).not.toHaveBeenCalled();
      expect(revokeObjectURL).not.toHaveBeenCalled();
      expect(clickSpy).not.toHaveBeenCalled();
    } finally {
      session.dispose();
      frame.remove();
    }
  });

  it("routes files.save through window.morningBridge.saveChannelFile with ApiError parity and falls back only when bridge is absent", async () => {
    const getSpy = vi.spyOn(client, "GET").mockResolvedValue({
      data: new Blob(["browser-bytes"], { type: "video/mp4" }),
      response: new Response(null, { status: 200 }),
    } as never);
    const createObjectURL = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:fallback");
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    const frame = document.createElement("iframe");
    frame.tabIndex = 0;
    document.body.appendChild(frame);
    frame.focus();

    const assetSHA = "b".repeat(64);
    const makeSession = (target: LoadedViewInstance["target"], context: PluginViewContext) => {
      const states: ViewSessionState[] = [];
      const session = new ViewBridgeSession(
        {
          targetKey: target.kind === "channel" ? `channel::${target.channelID}` : `plugin::${target.name}`,
          target,
          sha: SHA_A,
          reloadCount: 0,
          scheme: "light",
        },
        {
          getIframe: () => frame,
          getLive: () => ({ context, visible: true, zone: "main", allowSuggestions: false }),
          getLocation: () => undefined,
          navigate: vi.fn(),
          handshakeTimeoutMs: 10_000,
        },
        (s) => states.push(s),
      );
      session.start();
      const { port1, port2 } = makePortPair();
      const replies: Array<{ id?: string; value?: unknown; error?: string; code?: string; status?: number; data?: unknown; current?: unknown }> = [];
      port1.onmessage = (event) => replies.push(event.data as never);
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-plugin-connect" },
          source: frame.contentWindow,
          ports: [port2 as unknown as MessagePort],
        }),
      );
      const waitReply = async (id: string) => {
        await vi.waitFor(() => {
          expect(replies.some((r) => r.id === id)).toBe(true);
        });
        return replies.find((r) => r.id === id)!;
      };
      return { session, port1, replies, states, waitReply };
    };

    const requestSpy = vi.fn();
    const saveChannelFile = vi.fn();
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: vi.fn() as never,
      stream: vi.fn(),
      events: vi.fn(),
      request: requestSpy,
      saveChannelFile,
    };

    const ch = makeSession(
      {
        kind: "channel",
        channelID: "ch_media",
        sha: SHA_A,
        assets: { clip: { ref: "media://asset_1", sha256: assetSHA } },
      },
      { slot: "page", channelID: "ch_media", contextRevision: 1 },
    );
    try {
      ch.port1.postMessage({ id: "r1", op: "ready" });
      await ch.waitReply("r1");

      saveChannelFile.mockResolvedValueOnce({ name: "video.mp4", path: "/tmp/Downloads/video.mp4" });
      stubUserActivation(true);
      ch.port1.postMessage({ id: "s1", op: "files.save", options: { ref: "media://asset_1", name: "video.mp4" } });
      expect((await ch.waitReply("s1")).error).toBeUndefined();
      expect(saveChannelFile).toHaveBeenCalledWith("ch_media", "media://asset_1", assetSHA, "video.mp4", "channel:ch_media", undefined);
      expect(requestSpy).not.toHaveBeenCalled();
      expect(getSpy).not.toHaveBeenCalled();
      expect(createObjectURL).not.toHaveBeenCalled();

      stubUserActivation(false);
      saveChannelFile.mockResolvedValueOnce({
        status: 409,
        statusText: "Conflict",
        requestID: "req_409",
        body: JSON.stringify({ code: "common.conflict", message: "Version mismatch", data: { rev: 7 } }),
      });
      ch.port1.postMessage({ id: "s409", op: "files.save", options: { ref: "media://f409", name: "c.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(1));
      expect(ch.replies.some((r) => r.id === "s409")).toBe(false);
      clickToastAction(toastHarness.calls[0]);
      const r409 = await ch.waitReply("s409");
      expect(r409).toMatchObject({
        status: 409,
        code: "common.conflict",
        error: "Version mismatch",
        data: { rev: 7 },
        current: { rev: 7 },
      });

      saveChannelFile.mockResolvedValueOnce({
        status: 404,
        statusText: "Not Found",
        requestID: "req_404",
        body: JSON.stringify({ code: "common.not_found", message: "Missing file" }),
      });
      ch.port1.postMessage({ id: "s404", op: "files.save", options: { ref: "media://f404", name: "missing.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(2));
      clickToastAction(toastHarness.calls[1]);
      expect(await ch.waitReply("s404")).toMatchObject({ status: 404, code: "common.not_found", error: "Missing file" });

      saveChannelFile.mockResolvedValueOnce({
        status: 401,
        statusText: "Unauthorized",
        requestID: "req_401u",
        body: JSON.stringify({ code: "common.unauthenticated", message: "Upstream expired", data: { errorCode: "channel_auth_expired" } }),
      });
      ch.port1.postMessage({ id: "s401u", op: "files.save", options: { ref: "media://f401", name: "auth.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(3));
      clickToastAction(toastHarness.calls[2]);
      expect(await ch.waitReply("s401u")).toMatchObject({
        status: 401,
        code: "channel_auth_expired",
        data: { errorCode: "channel_auth_expired" },
      });
      expect(ch.states.at(-1)?.closed).toBe(false);

      saveChannelFile.mockRejectedValueOnce(new Error("disk full"));
      ch.port1.postMessage({ id: "serr", op: "files.save", options: { ref: "media://ferr", name: "err.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(4));
      clickToastAction(toastHarness.calls[3]);
      expect((await ch.waitReply("serr")).error).toContain("disk full");
      expect(getSpy).not.toHaveBeenCalled();

      ch.port1.postMessage({
        id: "sblob",
        op: "files.save",
        options: { blob: new Blob(["raw"], { type: "text/plain" }), name: "note.txt" },
      });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(5));
      clickToastAction(toastHarness.calls[4]);
      expect((await ch.waitReply("sblob")).error).toBeUndefined();
      expect(createObjectURL).toHaveBeenCalledTimes(1);
      expect(clickSpy).toHaveBeenCalledTimes(1);

      ch.port1.postMessage({ id: "sauto", op: "files.save", options: { ref: "media://fa", name: "auto.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(6));
      autoCloseToast(toastHarness.calls[5]);
      expect((await ch.waitReply("sauto")).code).toBe("canceled");

      ch.port1.postMessage({ id: "srep1", op: "files.save", options: { ref: "media://fr1", name: "first.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(7));
      const firstToastID = toastHarness.calls[6].id;
      expect(toastHarness.calls[6].passedID).toBeUndefined();

      ch.port1.postMessage({ id: "srep2", op: "files.save", options: { ref: "media://fr2", name: "second.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(8));
      expect((await ch.waitReply("srep1")).code).toBe("canceled");
      expect(toastHarness.toastFn.dismiss).toHaveBeenCalledWith(firstToastID);
      expect(toastHarness.calls[7].passedID).toBeUndefined();
      expect(toastHarness.calls[7].id).not.toBe(firstToastID);
      expect(ch.replies.some((r) => r.id === "srep2")).toBe(false);
      saveChannelFile.mockResolvedValueOnce({ name: "second.mp4", path: "/tmp/Downloads/second.mp4" });
      clickToastAction(toastHarness.calls[7]);
      expect((await ch.waitReply("srep2")).error).toBeUndefined();

      delete window.morningBridge;
      ch.port1.postMessage({ id: "sfb", op: "files.save", options: { ref: "media://ffb", name: "fb.mp4" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(9));
      expect(toastHarness.calls[8].passedID).toBeUndefined();
      expect(toastHarness.calls[8].id).not.toBe(firstToastID);
      clickToastAction(toastHarness.calls[8]);
      expect((await ch.waitReply("sfb")).error).toBeUndefined();
      expect(getSpy).toHaveBeenCalledTimes(1);
      expect(createObjectURL).toHaveBeenCalledTimes(2);
    } finally {
      ch.session.dispose();
    }

    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: vi.fn() as never,
      stream: vi.fn(),
      events: vi.fn(),
      request: requestSpy,
      saveChannelFile,
    };
    const pl = makeSession(
      { kind: "plugin", name: "local.sample", entryID: "main", sha: SHA_A },
      { slot: "page", channelID: "ch_ctx", contextRevision: 1 },
    );
    try {
      pl.port1.postMessage({ id: "pr1", op: "ready" });
      await pl.waitReply("pr1");
      saveChannelFile.mockResolvedValueOnce({ name: "doc.pdf", path: "/tmp/Downloads/doc.pdf" });
      stubUserActivation(true);
      pl.port1.postMessage({ id: "ps1", op: "files.save", options: { ref: "media://pf1", name: "doc.pdf", channelID: "ch_override" } });
      expect((await pl.waitReply("ps1")).error).toBeUndefined();
      expect(saveChannelFile).toHaveBeenLastCalledWith("ch_override", "media://pf1", "", "doc.pdf", "plugin:local.sample", undefined);

      stubUserActivation(false);
      saveChannelFile.mockResolvedValueOnce({
        status: 401,
        statusText: "Unauthorized",
        requestID: "req_401m",
        body: JSON.stringify({ code: "auth.session_expired", message: "Session expired" }),
      });
      pl.port1.postMessage({ id: "ps401", op: "files.save", options: { ref: "media://pf2", name: "doc2.pdf" } });
      await vi.waitFor(() => expect(toastHarness.calls).toHaveLength(10));
      clickToastAction(toastHarness.calls[9]);
      expect(await pl.waitReply("ps401")).toMatchObject({ status: 401, code: "auth.session_expired", error: errorsChinese["auth.session_expired"] });
      expect(pl.states.at(-1)?.closed).toBe(true);
    } finally {
      pl.session.dispose();
      frame.remove();
    }
  });

  it("triggers onInlineFallback at most once for matching iframe source and builds inlineKit URL", () => {
    const frame = document.createElement("iframe");
    const otherFrame = document.createElement("iframe");
    document.body.appendChild(frame);
    document.body.appendChild(otherFrame);
    const onInlineFallback = vi.fn();
    const target: LoadedViewInstance["target"] = { kind: "channel", channelID: "ch_fb", sha: SHA_A };
    const session = new ViewBridgeSession(
      { targetKey: "channel::ch_fb", target, sha: SHA_A, reloadCount: 0, scheme: "dark" },
      {
        getIframe: () => frame,
        getLive: () => ({ context: { slot: "page", channelID: "ch_fb" }, visible: true, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        onInlineFallback,
        handshakeTimeoutMs: 10_000,
      },
      vi.fn(),
    );
    const alreadyInline = vi.fn();
    const inlineSession = new ViewBridgeSession(
      { targetKey: "channel::ch_fb", target, sha: SHA_A, reloadCount: 1, scheme: "dark", inlineKit: true },
      {
        getIframe: () => otherFrame,
        getLive: () => ({ context: { slot: "page", channelID: "ch_fb" }, visible: true, zone: "main", allowSuggestions: false }),
        getLocation: () => undefined,
        navigate: vi.fn(),
        onInlineFallback: alreadyInline,
        handshakeTimeoutMs: 10_000,
      },
      vi.fn(),
    );
    try {
      session.start();
      inlineSession.start();

      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-view-inline-fallback" },
          source: otherFrame.contentWindow,
        }),
      );
      expect(onInlineFallback).not.toHaveBeenCalled();
      expect(alreadyInline).not.toHaveBeenCalled();

      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-view-inline-fallback" },
          source: frame.contentWindow,
        }),
      );
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { type: "morning-view-inline-fallback" },
          source: frame.contentWindow,
        }),
      );
      expect(onInlineFallback).toHaveBeenCalledTimes(1);
      expect(buildViewDocumentUrl(target, SHA_A, "dark")).toBe(`/api/v1/views/channel/ch_fb/${SHA_A}?scheme=dark`);
      expect(buildViewDocumentUrl(target, SHA_A, "dark", true)).toBe(`/api/v1/views/channel/ch_fb/${SHA_A}?scheme=dark&inlineKit=1`);
      expect(
        buildViewDocumentUrl({ kind: "plugin", name: "demo", entryID: "main", sha: SHA_A }, SHA_A, "light", true),
      ).toBe(`/api/v1/views/plugin/demo/main/${SHA_A}?scheme=light&inlineKit=1`);
    } finally {
      session.dispose();
      inlineSession.dispose();
      frame.remove();
      otherFrame.remove();
    }
  });
});
