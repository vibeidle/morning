import { afterEach, describe, expect, it, vi } from "vitest";
import {
  createMorningClient,
  isMorningBridgeError,
  isMorningUnauthorizedError,
  MorningClientError,
  morningClient,
} from "../../../internal/base/pluginview/morning-client";

function createMockBridge() {
  const eventListeners = new Set<(event: MorningViewEvent) => void>();
  const draftListeners = new Set<(text: string) => boolean | void>();
  const context: MorningViewContext = { slot: "page", channelID: "ch_1", contextRevision: 3 };
  const theme: MorningTheme = { colorScheme: "dark" };
  const bridge: MorningViewBridge = {
    has: vi.fn((cap: string) => cap === "ui.toast"),
    call: vi.fn(async () => ({ ok: true })) as unknown as MorningViewBridge["call"],
    openMessage: vi.fn(async () => {}),
    openEntity: vi.fn(async () => {}),
    openPage: vi.fn(async () => {}),
    openExternal: vi.fn(async () => {}),
    api: {
      get: vi.fn(async () => ({ data: { items: [] } })) as unknown as MorningViewAPI["get"],
      post: vi.fn(async () => ({ data: { id: "m1" } })) as unknown as MorningViewAPI["post"],
    },
    files: {
      url: vi.fn((ref: string) => `https://host.test/files/${ref}`),
      get: vi.fn(async () => new Blob(["ok"])),
      choose: vi.fn(async () => []),
      upload: vi.fn(async () => ({ uploadID: "u1", name: "a.txt", size: 2 })),
      cancel: vi.fn(async () => {}),
      onUpload: vi.fn(() => () => {}),
      save: vi.fn(async () => {}),
    },
    ui: {
      setHeader: vi.fn(async () => {}),
      onAction: vi.fn(() => () => {}),
      setRoute: vi.fn(async () => {}),
      setSubnavOpen: vi.fn(async () => {}),
      setHeight: vi.fn(async () => {}),
      toast: vi.fn(async () => {}),
      copyText: vi.fn(async () => {}),
      insertDraft: vi.fn(async () => {}),
      invokeAction: vi.fn(async () => {}),
      openPage: vi.fn(async () => {}),
      askAssistant: vi.fn(async () => {}),
      onDraftInsert: vi.fn((fn: (text: string) => boolean | void) => {
        draftListeners.add(fn);
        return () => draftListeners.delete(fn);
      }),
    },
    kv: {
      get: vi.fn(async (key?: string) =>
        key === undefined
          ? ({ items: [{ key: "k", value: "v", revision: 1 }] } as MorningKVList)
          : ({ key, value: "v", revision: 1 } as MorningKVEntry),
      ) as MorningViewKV["get"],
      list: vi.fn(async () => ({ items: [{ key: "k", value: "v", revision: 1 }] })),
      set: vi.fn(async (key: string, value: string) => ({ key, value, revision: 2 })),
      patch: vi.fn(async () => ({ items: [{ key: "k", ok: true, version: 2 }] })),
      delete: vi.fn(async () => {}),
    },
    table: {
      getSchema: vi.fn(async () => ({})) as unknown as MorningViewTable["getSchema"],
      queryWindow: vi.fn(async () => ({ items: [] })) as unknown as MorningViewTable["queryWindow"],
      queryStats: vi.fn(async () => ({ items: [] })) as unknown as MorningViewTable["queryStats"],
      mutateRows: vi.fn(async () => ({ status: "committed" })) as unknown as MorningViewTable["mutateRows"],
      openRecord: vi.fn(async () => {}),
    },
    publishContext: vi.fn(async () => {}),
    onDraftInsert: vi.fn((fn: (text: string) => boolean | void) => {
      draftListeners.add(fn);
      return () => draftListeners.delete(fn);
    }),
    onEvent: vi.fn(<T = unknown>(fn: (event: MorningViewEvent<T>) => void) => {
      const wrapped = fn as (event: MorningViewEvent) => void;
      eventListeners.add(wrapped);
      return () => eventListeners.delete(wrapped);
    }),
    get theme() {
      return theme;
    },
    onTheme: vi.fn(() => () => {}),
    get context() {
      return context;
    },
    onContext: vi.fn(() => () => {}),
    get visibility(): MorningViewVisibility {
      return "visible";
    },
    onVisibility: vi.fn(() => () => {}),
  };
  return {
    bridge,
    emitEvent: (event: MorningViewEvent) => eventListeners.forEach((fn) => fn(event)),
    emitDraft: (text: string) => Array.from(draftListeners).map((fn) => fn(text)),
  };
}

afterEach(() => {
  delete (window as { morning?: MorningViewBridge }).morning;
});

describe("embedded morning-client", () => {
  it("reports unavailable and throws 503 MorningClientError outside a view host", () => {
    const client = createMorningClient(() => undefined);
    expect(client.available).toBe(false);
    expect(client.context).toEqual({ slot: "page", contextRevision: 0 });
    expect(client.has("ui.toast")).toBe(false);
    expect(client.onContext(() => {})).toBeTypeOf("function");

    let caught: unknown;
    try {
      client.files.url("file_test");
    } catch (err) {
      caught = err;
    }
    expect(caught).toBeInstanceOf(MorningClientError);
    expect(isMorningBridgeError(caught)).toBe(true);
    expect((caught as MorningClientError).status).toBe(503);
    expect((caught as MorningClientError).code).toBe("bridge_unavailable");
  });

  it("delegates bridge calls, toast helpers, kv overloads, draft ack, and resync routing", async () => {
    const { bridge, emitEvent, emitDraft } = createMockBridge();
    Object.defineProperty(window, "morning", { value: bridge, configurable: true });

    expect(morningClient.available).toBe(true);
    expect(morningClient.context.channelID).toBe("ch_1");
    expect(morningClient.theme.colorScheme).toBe("dark");
    expect(morningClient.has("ui.toast")).toBe(true);
    expect(morningClient.files.url("file_abc")).toBe("https://host.test/files/file_abc");

    await morningClient.toast.success("Saved");
    expect(bridge.ui.toast).toHaveBeenCalledWith({ kind: "success", message: "Saved" });

    const single = await morningClient.kv.get("prefs");
    expect(single.key).toBe("prefs");
    const list = await morningClient.kv.get();
    expect(list.items).toHaveLength(1);

    const unsubDraft = morningClient.onDraftInsert((text) => text.length > 0);
    expect(emitDraft("hello")).toEqual([true]);
    expect(emitDraft("")).toEqual([false]);
    unsubDraft();

    const received: MorningViewEvent[] = [];
    const resyncs: MorningViewEvent[] = [];
    const unsubEvents = morningClient.onEvents({
      onEvent: (event) => received.push(event),
      onResync: (event) => resyncs.push(event),
    });
    emitEvent({ type: "morning.resync", data: { reason: "reconnect" } });
    emitEvent({ type: "message.created", data: { id: "m1" } });
    expect(resyncs).toHaveLength(1);
    expect(received).toHaveLength(1);
    unsubEvents();
  });

  it("classifies 401 and not_authorized bridge errors accurately", () => {
    expect(isMorningUnauthorizedError(new MorningClientError("auth", { status: 401 }))).toBe(true);
    expect(isMorningUnauthorizedError({ code: "license.not_authorized" })).toBe(true);
    expect(isMorningUnauthorizedError({ data: { errorCode: "channel.not_authorized" } })).toBe(true);
    expect(isMorningUnauthorizedError(new MorningClientError("conflict", { status: 409, code: "conflict" }))).toBe(false);
    expect(isMorningUnauthorizedError(null)).toBe(false);
  });
});
