import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  bridgeMismatch,
  bridgeOpenExternal,
  bridgeSaveChannelFile,
  BridgeUploadError,
  chooseUploadFiles,
  makeClientFetch,
  openAPIDocs,
  uploadFileBytes,
  uploadFileHandle,
  webFetch,
} from "./bridge";

afterEach(() => {
  delete window.morningBridge;
  delete window.mygo;
  vi.unstubAllGlobals();
});

describe("Web request adapter", () => {
  it("opens API documentation through the native bridge when available", async () => {
    const call = vi.fn(async () => undefined);
    window.mygo = { call };
    await openAPIDocs();
    expect(call).toHaveBeenCalledWith("WebBridge.OpenAPIDocs");
    delete window.mygo;
    expect(openAPIDocs()).toBeUndefined();
  });

  it("streams a single-use file handle and reports progress before its FileItem response", async () => {
    const values = [
      { progress: 7, total: 11 },
      { progress: 11, total: 11 },
      { progress: 11, total: 11, response: { status: 200, statusText: "OK", headers: { "content-type": "application/json" }, body: btoa('{"code":"ok","data":{"id":"file_1"}}') } },
    ];
    let next = 0;
    window.morningBridge = {
      version: 1, localAdministrator: true, channel: <T,>() => ({ close: vi.fn(), async *[Symbol.asyncIterator]() { while (next < values.length) yield values[next++] as T; } }),
      stream: vi.fn(), events: vi.fn(), request: vi.fn(), chooseFiles: vi.fn(),
      uploadFile: vi.fn(async () => {}), uploadBytes: vi.fn(),
    };
    const progress = vi.fn();
    const configuredBridge = window.morningBridge;
    const response = await uploadFileHandle({ handle: "opaque-random-handle", name: "sample.pdf", size: 11 }, new AbortController().signal, progress);
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ code: "ok", data: { id: "file_1" } });
    expect(progress.mock.calls).toEqual([[7, 11], [11, 11], [11, 11]]);
    expect(configuredBridge?.uploadFile).toHaveBeenCalledWith("opaque-random-handle", expect.anything());
  });

  it("cancels the upload request when the caller aborts", async () => {
    const close = vi.fn(() => rejectIterator?.(new Error("channel closed")));
    let rejectIterator: ((error: Error) => void) | undefined;
    window.morningBridge = {
      version: 1, localAdministrator: true, channel: () => ({ close, [Symbol.asyncIterator]: () => ({ next: () => new Promise<IteratorResult<never>>((_resolve, reject) => { rejectIterator = reject; }) }) }),
      stream: vi.fn(), events: vi.fn(), request: vi.fn(), chooseFiles: vi.fn(), uploadFile: vi.fn((_handle: string, _channel: unknown): Promise<void> => new Promise(() => {})),
      uploadBytes: vi.fn(),
    };
    const controller = new AbortController();
    const pending = uploadFileHandle({ handle: "opaque-random-handle", name: "sample.pdf", size: 11 }, controller.signal, vi.fn());
    controller.abort();
    await expect(pending).rejects.toThrow();
    expect(close).toHaveBeenCalled();
  });

  it("rejects oversized in-memory uploads before IPC", async () => {
    const uploadBytes = vi.fn(async () => ({ status: 200, statusText: "OK", headers: {}, body: btoa("{}") }));
    window.morningBridge = {
      version: 1, localAdministrator: true, channel: vi.fn(), stream: vi.fn(), events: vi.fn(), request: vi.fn(),
      uploadBytes, uploadFile: vi.fn(async () => {}), chooseFiles: vi.fn(),
    };
    const oversized = new File([new Uint8Array(20 * 1024 * 1024 + 1)], "paste.png", { type: "image/png" });
    await expect(uploadFileBytes(oversized, new AbortController().signal)).rejects.toThrow("too large to paste");
    expect(uploadBytes).not.toHaveBeenCalled();
  });

  it("keeps the original fetch when the bridge is absent", async () => {
    const browserFetch = vi.fn(async () => new Response("browser"));
    const adapter = makeClientFetch(browserFetch as typeof fetch);
    await expect(adapter("http://localhost/api/v1/me")).resolves.toMatchObject({ status: 200 });
    expect(browserFetch).toHaveBeenCalledWith("http://localhost/api/v1/me");
  });

  it("uses the bridge when present and reports a mismatched protocol", async () => {
    window.morningBridge = {
      version: 1, localAdministrator: true, channel: vi.fn(), stream: vi.fn(), events: vi.fn(),
      request: vi.fn(async () => ({ status: 200, statusText: "OK", headers: { "content-type": "text/plain" }, body: btoa("bridge") })),
    };
    const browserFetch = vi.fn();
    const adapter = makeClientFetch(browserFetch as typeof fetch);
    await expect(adapter("http://localhost/api/v1/me")).resolves.toMatchObject({ status: 200 });
    expect(await (await adapter("http://localhost/api/v1/me")).text()).toBe("bridge");
    expect(window.morningBridge.request).toHaveBeenCalled();
    expect(browserFetch).not.toHaveBeenCalled();
    window.morningBridge.version = 0;
    await expect(adapter("http://localhost/api/v1/me")).rejects.toThrow(bridgeMismatch);
    delete window.morningBridge;
    window.mygo = {};
    await expect(makeClientFetch(browserFetch as typeof fetch)("http://localhost/api/v1/me")).rejects.toThrow(bridgeMismatch);
  });

  it("preserves method and body when fetch receives a Request", async () => {
    const request = vi.fn(async (_method: string, _path: string, _headers: Record<string, string>, _body: string) => ({ status: 200, statusText: "OK", headers: {}, body: btoa("{}") }));
    window.morningBridge = { version: 1, localAdministrator: true, channel: vi.fn(), stream: vi.fn(), events: vi.fn(), request };
    const adapter = makeClientFetch(fetch);
    const input = new Request("http://localhost/api/v1/chat/messages", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ stream: false }),
    });

    await expect(adapter(input)).resolves.toMatchObject({ status: 200 });
    expect(request).toHaveBeenCalledTimes(1);
    expect(request.mock.calls[0][0]).toBe("POST");
    expect(request.mock.calls[0][1]).toBe("/api/v1/chat/messages");
    expect(JSON.parse(new TextDecoder().decode(Uint8Array.from(atob(request.mock.calls[0][3]), char => char.charCodeAt(0))))).toEqual({ stream: false });
  });

  it("streams Chat without IPC signal options and closes the channel on reader cancel or abort", async () => {
    const frames = [
      { status: 200, statusText: "OK", headers: { "content-type": "text/event-stream" } },
      ...[1, 2, 3, 4, 5].map((part) => ({ data: btoa(`part${part}\n`) })),
      { done: true },
    ];
    const close = vi.fn();
    const channel = vi.fn(() => ({
      close,
      [Symbol.asyncIterator]: () => (async function* () { yield* frames; })(),
    })) as unknown as NonNullable<Window["morningBridge"]>["channel"];
    const stream = vi.fn(() => new Promise<void>(() => {}));
    const controller = new AbortController();
    window.morningBridge = {
      version: 1, localAdministrator: true, channel, stream, events: vi.fn(),
      request: vi.fn(async () => ({ status: 200, statusText: "OK", headers: {}, body: "" })),
    };
    const response = await webFetch(new Request("http://localhost/api/v1/chat/messages", { method: "POST", headers: { "content-type": "application/json" }, body: '{"stream":true}', signal: controller.signal }));
    const reader = response.body!.getReader();
    const first = await reader.read();
    expect(first.done).toBe(false);
    expect(new TextDecoder().decode(first.value)).toBe("part1\n");
    await reader.cancel();
    expect(channel).toHaveBeenCalledTimes(1);
    expect(stream).toHaveBeenCalledTimes(1);
    expect(stream.mock.calls[0]).toHaveLength(4);
    expect(close).toHaveBeenCalledTimes(1);
    close.mockClear();
    controller.abort();
    expect(close).toHaveBeenCalledTimes(1);
  });

  it("keeps non-streaming Chat calls on the ordinary API bridge", async () => {
    const request = vi.fn(async () => ({ status: 200, statusText: "OK", headers: { "content-type": "application/json" }, body: btoa("{}") }));
    const stream = vi.fn();
    window.morningBridge = { version: 1, localAdministrator: true, channel: vi.fn(), stream, events: vi.fn(), request };
    await expect(webFetch("http://localhost/api/v1/chat/messages", { method: "POST", headers: { "content-type": "application/json" }, body: '{"stream":false}' })).resolves.toMatchObject({ status: 200 });
    expect(request).toHaveBeenCalledTimes(1);
    expect(stream).not.toHaveBeenCalled();
  });

  it("maps structured chooseFiles responses to files or coded BridgeUploadError", async () => {
    const file = { handle: "opaque-handle", name: "report.pdf", size: 12 };
    window.morningBridge = {
      version: 1, localAdministrator: true, channel: vi.fn(), stream: vi.fn(), events: vi.fn(), request: vi.fn(),
      chooseFiles: vi.fn(async () => ({ files: [file] })),
    };
    await expect(chooseUploadFiles()).resolves.toEqual([file]);

    for (const code of ["size", "folder", "file", "app_moved"] as const) {
      window.morningBridge.chooseFiles = vi.fn(async () => ({ error: code }));
      await expect(chooseUploadFiles()).rejects.toSatisfy(
        (error: unknown) => error instanceof BridgeUploadError && error.code === code,
      );
    }

    const signal = new AbortController().signal;
    const chooseFiles = vi.fn(async () => ({ files: [file] }));
    window.morningBridge.chooseFiles = chooseFiles;
    await expect(chooseUploadFiles(signal)).resolves.toEqual([file]);
    expect(chooseFiles).toHaveBeenCalledWith(signal);
  });

  it("forwards saveChannelFile and openExternal through morningBridge and returns undefined only when absent", async () => {
    expect(bridgeSaveChannelFile("ch_1", "media://f1", "", "a.mp4", "")).toBeUndefined();
    expect(bridgeOpenExternal("https://example.com")).toBeUndefined();

    const saveChannelFile = vi.fn(async () => ({ name: "a.mp4", path: "/tmp/Downloads/a.mp4" }));
    const openExternal = vi.fn(async () => {});
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: vi.fn(),
      stream: vi.fn(),
      events: vi.fn(),
      request: vi.fn(),
    };
    expect(bridgeSaveChannelFile("ch_1", "media://f1", "", "a.mp4", "")).toBeUndefined();
    expect(bridgeOpenExternal("https://example.com")).toBeUndefined();

    window.morningBridge.saveChannelFile = saveChannelFile;
    window.morningBridge.openExternal = openExternal;
    const signal = new AbortController().signal;
    await expect(bridgeSaveChannelFile("ch_1", "media://f1", "sha", "a.mp4", "plugin:demo", signal)).resolves.toEqual({
      name: "a.mp4",
      path: "/tmp/Downloads/a.mp4",
    });
    expect(saveChannelFile).toHaveBeenCalledWith("ch_1", "media://f1", "sha", "a.mp4", "plugin:demo", signal);

    await expect(bridgeOpenExternal("https://example.com")).resolves.toBeUndefined();
    expect(openExternal).toHaveBeenCalledWith("https://example.com");

    saveChannelFile.mockRejectedValueOnce(new Error("io failed"));
    await expect(bridgeSaveChannelFile("ch_1", "media://f1", "", "a.mp4", "")).rejects.toThrow("io failed");
    openExternal.mockRejectedValueOnce(new Error("open failed"));
    await expect(bridgeOpenExternal("https://example.com")).rejects.toThrow("open failed");
  });

  it("executes desktop webBridgePreload from web_scheme.go and preserves exact positional arguments for saveChannelFile and openExternal", async () => {
    const schemePath = path.resolve(
      path.dirname(fileURLToPath(import.meta.url)),
      "../../../internal/desktop/web_scheme.go",
    );
    const schemeSource = fs.readFileSync(schemePath, "utf8");
    const match = schemeSource.match(/const webBridgePreload = `([\s\S]*?)`/);
    if (!match) {
      throw new Error("Could not extract webBridgePreload from internal/desktop/web_scheme.go");
    }
    const preloadScript = match[1];

    const untrustedWindow: Record<string, unknown> = { mygo: { call: vi.fn(), callWith: vi.fn() } };
    vm.runInNewContext(preloadScript, {
      location: { origin: "https://evil.example" },
      window: untrustedWindow,
    });
    expect(untrustedWindow.morningBridge).toBeUndefined();

    const callWith = vi.fn(async () => ({ name: "clip.mp4", path: "/tmp/Downloads/clip.mp4" }));
    const call = vi.fn(async () => undefined);
    const trustedWindow: Record<string, unknown> = {
      mygo: { call, callWith, channel: vi.fn() },
    };
    vm.runInNewContext(preloadScript, {
      location: { origin: "mygo://localhost" },
      window: trustedWindow,
    });

    const installed = trustedWindow.morningBridge as NonNullable<Window["morningBridge"]>;
    expect(installed).toBeDefined();
    expect(installed.version).toBe(1);
    window.morningBridge = installed;

    const signal = new AbortController().signal;
    await expect(
      bridgeSaveChannelFile("ch_pos", "media://file_pos", "sha256_digest_value", "clip.mp4", "plugin:demo", signal, "table=node_t1;write=0"),
    ).resolves.toEqual({ name: "clip.mp4", path: "/tmp/Downloads/clip.mp4" });
    expect(callWith).toHaveBeenCalledTimes(1);
    expect(callWith).toHaveBeenNthCalledWith(
      1,
      "WebBridge.SaveChannelFile",
      ["ch_pos", "media://file_pos", "sha256_digest_value", "clip.mp4", "plugin:demo", "table=node_t1;write=0"],
      { signal },
    );

    await bridgeSaveChannelFile("ch_pos", "media://file_pos", "", "plain.mp4", "");
    expect(callWith).toHaveBeenNthCalledWith(
      2,
      "WebBridge.SaveChannelFile",
      ["ch_pos", "media://file_pos", "", "plain.mp4", "", ""],
      undefined,
    );

    const uploadChan = { close: vi.fn() };
    await installed.uploadFile?.("handle_1", uploadChan, "plugin:demo", "table=node_t1;write=0");
    expect(call).toHaveBeenCalledWith("WebBridge.UploadFile", "handle_1", "plugin:demo", "table=node_t1;write=0", uploadChan);

    await installed.uploadBytes?.("a.txt", "text/plain", "YQ==", signal, "plugin:demo", "table=node_t1;write=0");
    expect(callWith).toHaveBeenNthCalledWith(
      3,
      "WebBridge.UploadBytes",
      ["a.txt", "text/plain", "YQ==", "plugin:demo", "table=node_t1;write=0"],
      { signal },
    );

    await expect(bridgeOpenExternal("https://example.com/path?a=1")).resolves.toBeUndefined();
    expect(call).toHaveBeenCalledWith("WebBridge.OpenExternal", "https://example.com/path?a=1");

    callWith.mockResolvedValueOnce({ files: [] } as never);
    await installed.chooseFiles?.(signal);
    expect(callWith).toHaveBeenNthCalledWith(4, "WebBridge.ChooseFiles", [], { signal });

    callWith.mockResolvedValueOnce({ files: [] } as never);
    await installed.chooseFiles?.();
    expect(callWith).toHaveBeenNthCalledWith(5, "WebBridge.ChooseFiles", [], undefined);
  });

  it("signals WebBridge.Ready on load and persisted pageshow restore without duplicating non-persisted loads", async () => {
    const call = vi.fn(async () => undefined);
    window.mygo = { call };
    window.morningBridge = {
      version: 1,
      localAdministrator: true,
      channel: vi.fn(),
      stream: vi.fn(),
      events: vi.fn(),
      request: vi.fn(),
    };
    const listeners: EventListener[] = [];
    const addSpy = vi.spyOn(window, "addEventListener").mockImplementation((type, listener) => {
      if (type === "pageshow" && typeof listener === "function") listeners.push(listener);
    });
    try {
      vi.resetModules();
      await import("./bridge");
      expect(call).toHaveBeenCalledTimes(1);
      expect(call).toHaveBeenCalledWith("WebBridge.Ready");
      expect(listeners).toHaveLength(1);

      const restored = new Event("pageshow");
      Object.defineProperty(restored, "persisted", { value: true });
      listeners[0](restored);
      expect(call).toHaveBeenCalledTimes(2);
      expect(call).toHaveBeenLastCalledWith("WebBridge.Ready");

      const fresh = new Event("pageshow");
      Object.defineProperty(fresh, "persisted", { value: false });
      listeners[0](fresh);
      expect(call).toHaveBeenCalledTimes(2);
    } finally {
      addSpy.mockRestore();
    }
  });
});
