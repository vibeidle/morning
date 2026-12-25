import { act, cleanup, render, waitFor } from "@testing-library/react";
import { createElement, StrictMode, useRef, useSyncExternalStore } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, type ChatStreamEvent, type Message, type Schemas } from "./api";
import { useChatTurnCoordinator } from "./chat-session";
import {
  ChatTurnCoordinator,
  draftQueueKey,
  type ChatSessionSummary,
  type ChatTurnCoordinatorPorts,
  type ChatTurnDraftState,
  type ChatTurnScopeState,
  type ChatTurnTransport,
} from "./chat-turn-coordinator";
import type { StreamOutcome } from "./sse";

type StreamHandle = {
  controller: AbortController;
  contents: Schemas["http.ChatSendReq"]["contents"];
  options?: { sessionID?: string; permissionMode?: Schemas["http.ChatSendReq"]["permissionMode"] };
  emit: (event: ChatStreamEvent) => void;
  finish: (outcome?: StreamOutcome) => void;
  fail: (error: unknown) => void;
};

type Harness = {
  coordinator: ChatTurnCoordinator;
  portsRef: { current: ChatTurnCoordinatorPorts };
  scope: ChatTurnScopeState;
  draft: ChatTurnDraftState;
  sessionBotIDs: Map<string, string>;
  disabledBots: Set<string>;
  streams: StreamHandle[];
  startStreamSpy: ReturnType<typeof vi.fn<ChatTurnTransport["startStream"]>>;
  createBotSessionSpy: ReturnType<typeof vi.fn<ChatTurnTransport["createBotSession"]>>;
  sendSteerSpy: ReturnType<typeof vi.fn<ChatTurnTransport["sendSteer"]>>;
  cancelSessionSpy: ReturnType<typeof vi.fn<ChatTurnTransport["cancelSession"]>>;
  clearDraftSpy: ReturnType<typeof vi.fn>;
  restoreDraftSpy: ReturnType<typeof vi.fn>;
  scrollToLatestSpy: ReturnType<typeof vi.fn>;
  navigateToSessionSpy: ReturnType<typeof vi.fn>;
  saveMessageSpy: ReturnType<typeof vi.fn>;
  patchWorkspaceRunningSpy: ReturnType<typeof vi.fn>;
  refreshWorkspaceSpy: ReturnType<typeof vi.fn>;
  onBotSessionCreatedSpy: ReturnType<typeof vi.fn>;
  onGeneralSessionCreatedSpy: ReturnType<typeof vi.fn>;
  onStreamSettledSpy: ReturnType<typeof vi.fn>;
  invalidateBotDetailSpy: ReturnType<typeof vi.fn>;
  invalidateAfterCancelSpy: ReturnType<typeof vi.fn>;
  notifyErrorSpy: ReturnType<typeof vi.fn>;
  notifyConnectionInterruptedSpy: ReturnType<typeof vi.fn>;
  onScopeSwitchSpy: ReturnType<typeof vi.fn>;
};

function createHarness(overrides?: {
  scope?: Partial<ChatTurnScopeState>;
  draft?: Partial<ChatTurnDraftState>;
}): Harness {
  const scope: ChatTurnScopeState = {
    sessionID: "s1",
    activeQueueKey: "s1",
    activeBotID: "",
    effectivePermissionMode: "standard",
    canWrite: true,
    isBoundBotDisabled: false,
    hasBlockingDock: false,
    awaitingTurn: false,
    sessionQueriesReady: true,
    normalSendBlocked: false,
    serverRunning: false,
    runningTurnID: undefined,
    ...overrides?.scope,
  };
  const draft: ChatTurnDraftState = {
    text: "",
    readyMedia: [],
    attachmentsCount: 0,
    attachmentsLocked: false,
    attachmentsHasError: false,
    ...overrides?.draft,
  };
  const sessionBotIDs = new Map<string, string>();
  const disabledBots = new Set<string>();
  const streams: StreamHandle[] = [];

  const startStreamSpy = vi.fn<ChatTurnTransport["startStream"]>((contents, onEvent, options) => {
    const controller = new AbortController();
    let resolveResult!: (outcome: StreamOutcome) => void;
    let rejectResult!: (err: unknown) => void;
    const result = new Promise<StreamOutcome>((resolve, reject) => {
      resolveResult = resolve;
      rejectResult = reject;
    });
    const handle: StreamHandle = {
      controller,
      contents,
      options,
      emit: (event) => {
        if (!controller.signal.aborted) onEvent(event);
      },
      finish: (outcome = { finished: true }) => resolveResult(outcome),
      fail: (error) => rejectResult(error),
    };
    controller.signal.addEventListener("abort", () => {
      rejectResult(new DOMException("Aborted", "AbortError"));
    });
    streams.push(handle);
    return { signal: controller.signal, result };
  });
  const createBotSessionSpy = vi.fn<ChatTurnTransport["createBotSession"]>(
    async (botID: string): Promise<ChatSessionSummary> => ({
      id: `bot-session-${botID}`,
      botID,
      name: "",
      content: "",
      running: false,
    }),
  );
  const sendSteerSpy = vi.fn<ChatTurnTransport["sendSteer"]>(async () => ({ ok: true }));
  const cancelSessionSpy = vi.fn<ChatTurnTransport["cancelSession"]>(async () => ({ canceled: true }));
  const clearDraftSpy = vi.fn(() => {
    draft.text = "";
    draft.readyMedia = [];
    draft.attachmentsCount = 0;
  });
  const restoreDraftSpy = vi.fn((content: string, media: NonNullable<Message["media"]>) => {
    draft.text = content;
    draft.readyMedia = media;
    draft.attachmentsCount = media.length;
  });
  const scrollToLatestSpy = vi.fn();
  const navigateToSessionSpy = vi.fn();
  const saveMessageSpy = vi.fn();
  const patchWorkspaceRunningSpy = vi.fn();
  const refreshWorkspaceSpy = vi.fn();
  const onBotSessionCreatedSpy = vi.fn();
  const onGeneralSessionCreatedSpy = vi.fn();
  const onStreamSettledSpy = vi.fn();
  const invalidateBotDetailSpy = vi.fn();
  const invalidateAfterCancelSpy = vi.fn();
  const notifyErrorSpy = vi.fn();
  const notifyConnectionInterruptedSpy = vi.fn();
  const onScopeSwitchSpy = vi.fn();

  const portsRef: { current: ChatTurnCoordinatorPorts } = {
    current: {
      transport: {
        startStream: startStreamSpy,
        createBotSession: createBotSessionSpy,
        sendSteer: sendSteerSpy,
        cancelSession: cancelSessionSpy,
      },
      reader: {
        getScope: () => ({ ...scope }),
        getDraft: () => ({ ...draft }),
        getSessionBotID: (id) => sessionBotIDs.get(id),
        isBotDisabled: (id) => disabledBots.has(id),
      },
      effects: {
        clearDraft: clearDraftSpy,
        restoreDraft: restoreDraftSpy,
        scrollToLatest: scrollToLatestSpy,
        navigateToSession: navigateToSessionSpy,
        saveMessage: saveMessageSpy,
        patchWorkspaceRunning: patchWorkspaceRunningSpy,
        refreshWorkspace: refreshWorkspaceSpy,
        onBotSessionCreated: onBotSessionCreatedSpy,
        onGeneralSessionCreated: onGeneralSessionCreatedSpy,
        onStreamSettled: onStreamSettledSpy,
        invalidateBotDetail: invalidateBotDetailSpy,
        invalidateAfterCancel: invalidateAfterCancelSpy,
        notifyError: notifyErrorSpy,
        notifyConnectionInterrupted: notifyConnectionInterruptedSpy,
        sendInterruptedText: () => "Send interrupted",
        onScopeSwitch: onScopeSwitchSpy,
      },
    },
  };

  const coordinator = new ChatTurnCoordinator(() => portsRef.current);
  return {
    coordinator,
    portsRef,
    scope,
    draft,
    sessionBotIDs,
    disabledBots,
    streams,
    startStreamSpy,
    createBotSessionSpy,
    sendSteerSpy,
    cancelSessionSpy,
    clearDraftSpy,
    restoreDraftSpy,
    scrollToLatestSpy,
    navigateToSessionSpy,
    saveMessageSpy,
    patchWorkspaceRunningSpy,
    refreshWorkspaceSpy,
    onBotSessionCreatedSpy,
    onGeneralSessionCreatedSpy,
    onStreamSettledSpy,
    invalidateBotDetailSpy,
    invalidateAfterCancelSpy,
    notifyErrorSpy,
    notifyConnectionInterruptedSpy,
    onScopeSwitchSpy,
  };
}

function makeChatMessage(
  overrides: Partial<Schemas["http.ChatMessageResp"]> & { id: string },
): Schemas["http.ChatMessageResp"] {
  return {
    sessionID: "s1",
    type: "text",
    content: "",
    isSelf: false,
    ...overrides,
  };
}

afterEach(() => {
  cleanup();
});

describe("ChatTurnCoordinator", () => {
  it("enforces M1 editor restore matrix across initial submit failure, IME collision, permission change, steer failure, and EOF-before-sent", async () => {
    const h = createHarness();

    h.draft.text = "initial prompt";
    const p1 = h.coordinator.submit();
    expect(h.clearDraftSpy).toHaveBeenCalledTimes(1);
    expect(h.coordinator.getSnapshot().busy).toBe(true);
    h.streams[0].fail(new ApiError(500, "Server down", "req-1"));
    await p1;

    expect(h.restoreDraftSpy).toHaveBeenCalledWith("initial prompt", []);
    expect(h.coordinator.getSnapshot().queue).toHaveLength(0);
    expect(h.coordinator.getSnapshot().busy).toBe(false);

    h.restoreDraftSpy.mockClear();
    h.draft.text = "second prompt";
    const p2 = h.coordinator.submit();
    h.draft.text = "user typing IME";
    h.streams[1].fail(new ApiError(500, "Boom", "req-2"));
    await p2;

    expect(h.restoreDraftSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().queue).toEqual([
      expect.objectContaining({
        sessionID: "s1",
        content: "second prompt",
        state: "failed",
        error: "Boom",
      }),
    ]);

    h.draft.text = "";
    h.scope.effectivePermissionMode = "read_only";
    const p3 = h.coordinator.submit({
      content: "perm mismatch",
      media: [],
      permissionMode: "standard",
      targetSessionID: "s1",
    });
    h.streams[2].fail(new ApiError(500, "Failed", "req-3"));
    await p3;

    expect(h.restoreDraftSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().queue.some((q) => q.content === "perm mismatch" && q.state === "failed")).toBe(true);

    h.scope.effectivePermissionMode = "standard";
    h.draft.text = "";
    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(500, "Steer failed", "req-4"));
    await h.coordinator.steer({ content: "steer text", media: [], permissionMode: "standard" });

    expect(h.restoreDraftSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().queue.some((q) => q.content === "steer text" && q.state === "failed")).toBe(true);

    h.draft.text = "";
    const p4 = h.coordinator.submit({
      content: "eof before sent",
      media: [],
      permissionMode: "standard",
      targetSessionID: "s1",
    });
    h.streams[3].finish({ finished: false });
    await p4;

    expect(h.restoreDraftSpy).not.toHaveBeenCalled();
    expect(h.notifyConnectionInterruptedSpy).toHaveBeenCalledTimes(1);
    expect(
      h.coordinator.getSnapshot().queue.some(
        (q) => q.content === "eof before sent" && q.state === "failed" && q.error === "Send interrupted",
      ),
    ).toBe(true);
  });

  it("transitions aborted-before-sent queued item to failed even when signal.aborted is true (M3)", async () => {
    const h = createHarness();
    const queued = h.coordinator.enqueue({ sessionID: "s1", content: "queued-1", permissionMode: "standard" });
    expect(queued).toBeDefined();

    const p = h.coordinator.dequeueIfReady();
    expect(p).toBeDefined();
    expect(h.coordinator.getSnapshot().queue[0]?.state).toBe("sending");

    h.streams[0].controller.abort();
    h.coordinator.onScopeSwitch();
    await p;

    expect(h.coordinator.getSnapshot().queue).toEqual([
      expect.objectContaining({
        id: queued?.id,
        sessionID: "s1",
        content: "queued-1",
        state: "failed",
        error: "Send interrupted",
      }),
    ]);

    expect(h.coordinator.dequeueIfReady()).toBeUndefined();
    expect(h.startStreamSpy).toHaveBeenCalledTimes(1);
  });

  it("handles D-07 409 steer silent prepend ahead of older queued items with deduplication and zero probe GETs", async () => {
    const h = createHarness();
    const older = h.coordinator.enqueue({ sessionID: "s1", content: "older queued", permissionMode: "read_only" });
    const later = h.coordinator.enqueue({ sessionID: "s1", content: "promote me", permissionMode: "full_access" });
    expect(older).toBeDefined();
    expect(later).toBeDefined();

    h.scope.serverRunning = true;
    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(409, "Turn closing", "req-409-queued"));
    await h.coordinator.steerQueued(later!.id);

    expect(h.notifyErrorSpy).not.toHaveBeenCalled();
    expect(h.refreshWorkspaceSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().queue.map((item) => item.id)).toEqual([later!.id, older!.id]);
    expect(h.coordinator.getSnapshot().queue[0]).toMatchObject({
      id: later!.id,
      content: "promote me",
      permissionMode: "full_access",
      retriedOnce: true,
      state: "queued",
    });

    h.scope.serverRunning = false;
    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(409, "Turn closing", "req-409"));
    await h.coordinator.steer({ content: "urgent steer", media: [], permissionMode: "standard" });

    expect(h.notifyErrorSpy).not.toHaveBeenCalled();
    expect(h.refreshWorkspaceSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().pending).toBeUndefined();
    expect(h.coordinator.getSnapshot().queue.map((item) => item.content)).toEqual([
      "urgent steer",
      "promote me",
      "older queued",
    ]);
    expect(h.coordinator.getSnapshot().queue[0]).toMatchObject({
      sessionID: "s1",
      content: "urgent steer",
      permissionMode: "standard",
      retriedOnce: true,
      state: "queued",
    });

    h.draft.text = "";
    const retryPromise = h.coordinator.dequeueIfReady();
    expect(retryPromise).toBeDefined();
    expect(h.coordinator.getSnapshot().queue[0]?.state).toBe("sending");
    h.streams[0].fail(new ApiError(500, "Retry boom", "req-500"));
    await retryPromise;

    expect(h.notifyErrorSpy).toHaveBeenCalledWith("Retry boom");
    expect(h.restoreDraftSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().queue[0]).toMatchObject({
      content: "urgent steer",
      state: "failed",
      error: "Retry boom",
      retriedOnce: true,
    });
  });

  it("invalidates bot detail and skips silent 409 retry when origin bot is disabled, blocked by dock, or already retried (D-07)", async () => {
    const h = createHarness();
    h.sessionBotIDs.set("s1", "bot-1");
    h.disabledBots.add("bot-1");

    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(409, "Bot disabled", "req-1"));
    await h.coordinator.steer({ content: "steer disabled bot", media: [], permissionMode: "standard" });

    expect(h.invalidateBotDetailSpy).toHaveBeenCalledWith("bot-1");
    expect(h.notifyErrorSpy).toHaveBeenCalledWith("Bot disabled");
    expect(h.coordinator.getSnapshot().queue[0]).toMatchObject({
      content: "steer disabled bot",
      state: "failed",
    });

    h.disabledBots.delete("bot-1");
    h.scope.hasBlockingDock = true;
    h.notifyErrorSpy.mockClear();
    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(409, "Dock active", "req-2"));
    await h.coordinator.steer({ content: "steer blocked", media: [], permissionMode: "standard" });

    expect(h.notifyErrorSpy).toHaveBeenCalledWith("Dock active");
    expect(h.coordinator.getSnapshot().queue.find((q) => q.content === "steer blocked")?.state).toBe("failed");

    h.scope.hasBlockingDock = false;
    h.notifyErrorSpy.mockClear();
    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(409, "Already retried", "req-3"));
    await h.coordinator.steer({ content: "already retried", media: [], permissionMode: "standard", retriedOnce: true });

    expect(h.notifyErrorSpy).toHaveBeenCalledWith("Already retried");
    expect(h.coordinator.getSnapshot().queue.find((q) => q.content === "already retried")?.state).toBe("failed");
  });

  it("isolates queue buckets, preserves inline edits across switches, and honors all serial dequeue guards (M2, M5, M6)", async () => {
    const h = createHarness();
    const itemA = h.coordinator.enqueue({ sessionID: "s1", content: "draft-a", permissionMode: "read_only" });
    expect(itemA).toBeDefined();

    h.coordinator.startEditQueued(itemA!.id, "draft-a", "s1");
    h.coordinator.changeEditQueuedDraft("edited-a", "s1");
    expect(h.coordinator.dequeueIfReady()).toBeUndefined();

    h.scope.sessionID = "s2";
    h.scope.activeQueueKey = "s2";
    h.coordinator.onScopeSwitch();
    expect(h.coordinator.getSnapshot().queueEdits["s1"]).toEqual({ id: itemA!.id, draft: "edited-a" });

    h.sendSteerSpy.mockRejectedValueOnce(new ApiError(500, "Late steer s1", "req-s1"));
    await h.coordinator.steer({
      sessionID: "s1",
      content: "late-s1",
      media: [],
      permissionMode: "full_access",
    });
    expect(h.coordinator.getSnapshot().queue.filter((q) => q.sessionID === "s1")).toHaveLength(2);
    expect(h.coordinator.getSnapshot().queue.filter((q) => q.sessionID === "s2")).toHaveLength(0);

    h.scope.sessionID = "s1";
    h.scope.activeQueueKey = "s1";
    h.coordinator.editQueued(itemA!.id, "edited-a", "s1");
    expect(h.coordinator.getSnapshot().queueEdits["s1"]).toBeUndefined();

    h.scope.sessionQueriesReady = false;
    expect(h.coordinator.dequeueIfReady()).toBeUndefined();

    h.scope.sessionQueriesReady = true;
    h.scope.awaitingTurn = true;
    expect(h.coordinator.dequeueIfReady()).toBeUndefined();

    h.scope.awaitingTurn = false;
    const p = h.coordinator.dequeueIfReady();
    expect(p).toBeDefined();
    expect(h.startStreamSpy).toHaveBeenCalledWith(
      [{ type: "text", content: "edited-a", media: [] }],
      expect.any(Function),
      { sessionID: undefined, permissionMode: "read_only" },
    );

    h.streams[0].emit({
      type: "sent",
      messages: [makeChatMessage({ id: "m-1", sessionID: "s1", isSelf: true, content: "edited-a" })],
    });
    expect(h.coordinator.getSnapshot().queue.some((q) => q.id === itemA!.id)).toBe(false);
    h.streams[0].finish({ finished: true });
    await p;
  });

  it("enforces M11 cancel seq protection and all four stopping convergence paths (submit, scope switch, SSE, WS, idle)", async () => {
    const h = createHarness();
    h.scope.serverRunning = true;
    h.scope.runningTurnID = "turn-1";

    let resolveCancel1!: (value: { canceled: boolean }) => void;
    h.cancelSessionSpy.mockImplementationOnce(
      () =>
        new Promise<{ canceled: boolean }>((resolve) => {
          resolveCancel1 = resolve;
        }),
    );

    const cancel1 = h.coordinator.cancel();
    expect(h.coordinator.isStopping("s1", true, "turn-1")).toBe(true);
    expect(h.coordinator.isStopping("s1", true, "turn-2")).toBe(false);

    h.scope.runningTurnID = "turn-2";
    h.cancelSessionSpy.mockResolvedValueOnce({ canceled: true });
    await h.coordinator.cancel();
    expect(h.coordinator.isStopping("s1", true, "turn-2")).toBe(true);

    resolveCancel1({ canceled: false });
    await cancel1;
    expect(h.coordinator.isStopping("s1", true, "turn-2")).toBe(true);

    h.coordinator.reconcileStreamEvent(
      {
        type: "message",
        message: makeChatMessage({ id: "turn-2", sessionID: "s1", isSelf: false, status: "canceled", senderID: "bot" }),
      },
      { sessionID: "s1" },
    );
    expect(h.coordinator.getSnapshot().stoppingTarget).toBeUndefined();

    h.scope.runningTurnID = "turn-3";
    h.cancelSessionSpy.mockResolvedValueOnce({ canceled: true });
    await h.coordinator.cancel();
    expect(h.coordinator.isStopping("s1", true, "turn-3")).toBe(true);

    h.coordinator.reconcileWSMessage(
      "message.created",
      makeChatMessage({ id: "turn-4", sessionID: "s1", isSelf: false, status: "running", senderID: "bot" }),
    );
    expect(h.coordinator.getSnapshot().stoppingTarget).toBeUndefined();

    h.scope.runningTurnID = undefined;
    h.cancelSessionSpy.mockResolvedValueOnce({ canceled: true });
    await h.coordinator.cancel();
    expect(h.coordinator.getSnapshot().stoppingTarget?.sessionID).toBe("s1");

    h.coordinator.reconcileWSMessage(
      "message.updated",
      makeChatMessage({ id: "turn-5", sessionID: "s1", isSelf: false, status: "succeeded", senderID: "bot" }),
    );
    expect(h.coordinator.getSnapshot().stoppingTarget).toBeUndefined();

    h.cancelSessionSpy.mockResolvedValueOnce({ canceled: true });
    await h.coordinator.cancel();
    h.coordinator.reconcileIdle("s1", false);
    expect(h.coordinator.getSnapshot().stoppingTarget).toBeUndefined();

    h.cancelSessionSpy.mockResolvedValueOnce({ canceled: true });
    await h.coordinator.cancel();
    h.coordinator.onScopeSwitch();
    expect(h.coordinator.getSnapshot().stoppingTarget).toBeUndefined();

    h.cancelSessionSpy.mockResolvedValueOnce({ canceled: true });
    await h.coordinator.cancel();
    expect(h.coordinator.getSnapshot().stoppingTarget?.sessionID).toBe("s1");
    h.scope.serverRunning = false;
    const nextSubmit = h.coordinator.submit({
      content: "fresh turn",
      media: [],
      permissionMode: "standard",
      targetSessionID: "s1",
    });
    expect(h.coordinator.getSnapshot().stoppingTarget).toBeUndefined();
    h.streams[0].emit({
      type: "sent",
      messages: [makeChatMessage({ id: "u-fresh", sessionID: "s1", isSelf: true, content: "fresh turn" })],
    });
    h.streams[0].finish({ finished: true });
    await nextSubmit;
  });

  it("handles blank-page Bot session creation for same-scope adoption, switched-scope safety, and 409 invalidation", async () => {
    const h = createHarness({
      scope: {
        sessionID: undefined,
        activeQueueKey: draftQueueKey("bot-A"),
        activeBotID: "bot-A",
      },
    });

    let resolveCreate!: (session: ChatSessionSummary) => void;
    h.createBotSessionSpy.mockImplementationOnce(
      () =>
        new Promise<ChatSessionSummary>((resolve) => {
          resolveCreate = resolve;
        }),
    );

    h.draft.text = "hello bot A";
    const submitPromise = h.coordinator.submit();

    h.scope.activeBotID = "bot-B";
    h.scope.activeQueueKey = draftQueueKey("bot-B");
    h.coordinator.onScopeSwitch();

    resolveCreate({ id: "s-bot-a", botID: "bot-A", name: "", content: "", running: false });
    await submitPromise;

    expect(h.onBotSessionCreatedSpy).toHaveBeenCalledWith(
      "bot-A",
      expect.objectContaining({ id: "s-bot-a" }),
      "hello bot A",
      false,
    );
    expect(h.navigateToSessionSpy).not.toHaveBeenCalled();
    expect(h.startStreamSpy).not.toHaveBeenCalled();
    expect(h.restoreDraftSpy).not.toHaveBeenCalled();
    expect(h.coordinator.getSnapshot().queue).toEqual([
      expect.objectContaining({
        sessionID: "s-bot-a",
        content: "hello bot A",
        state: "failed",
        error: "Send interrupted",
      }),
    ]);

    h.createBotSessionSpy.mockResolvedValueOnce({
      id: "s-bot-b",
      botID: "bot-B",
      name: "",
      content: "",
      running: false,
    });
    h.draft.text = "stay on bot B";
    const stayPromise = h.coordinator.submit();
    await waitFor(() => expect(h.startStreamSpy).toHaveBeenCalledTimes(1));

    expect(h.onBotSessionCreatedSpy).toHaveBeenLastCalledWith(
      "bot-B",
      expect.objectContaining({ id: "s-bot-b" }),
      "stay on bot B",
      true,
    );
    expect(h.navigateToSessionSpy).toHaveBeenCalledWith("s-bot-b");
    expect(h.startStreamSpy).toHaveBeenLastCalledWith(
      [{ type: "text", content: "stay on bot B", media: [] }],
      expect.any(Function),
      { sessionID: "s-bot-b", permissionMode: "standard" },
    );
    h.streams[0].emit({
      type: "sent",
      messages: [makeChatMessage({ id: "u-bot-b", sessionID: "s-bot-b", isSelf: true, content: "stay on bot B" })],
    });
    h.streams[0].finish({ finished: true });
    await stayPromise;

    h.createBotSessionSpy.mockRejectedValueOnce(new ApiError(409, "Bot disabled", "req-bot-409"));
    h.draft.text = "disabled bot B";
    await h.coordinator.submit();
    expect(h.invalidateBotDetailSpy).toHaveBeenCalledWith("bot-B");
  });

  it("reads the latest startStream closure dynamically after blank-page session navigation", async () => {
    const h = createHarness({
      scope: {
        sessionID: undefined,
        activeQueueKey: draftQueueKey(),
        activeBotID: "",
      },
    });

    const staleBlankStreamCalls: Array<{ sessionID?: string }> = [];
    const sessionStreamCalls: Array<{ sessionID?: string }> = [];

    const makeStreamSpy = (log: Array<{ sessionID?: string }>, boundSessionID: string) =>
      vi.fn<ChatTurnTransport["startStream"]>((contents, onEvent, options) => {
        log.push({ sessionID: options?.sessionID ?? boundSessionID });
        return h.startStreamSpy(contents, onEvent, options);
      });

    const blankStartStream = makeStreamSpy(staleBlankStreamCalls, "");
    const sessionStartStream = makeStreamSpy(sessionStreamCalls, "s-new");

    h.portsRef.current = {
      ...h.portsRef.current,
      transport: {
        ...h.portsRef.current.transport,
        startStream: blankStartStream,
      },
    };

    h.draft.text = "first message";
    const firstSubmit = h.coordinator.submit();
    expect(staleBlankStreamCalls).toEqual([{ sessionID: "" }]);

    h.streams[0].emit({
      type: "sent",
      messages: [makeChatMessage({ id: "u-1", sessionID: "s-new", isSelf: true, content: "first message" })],
    });
    expect(h.onGeneralSessionCreatedSpy).toHaveBeenCalledWith(expect.objectContaining({ id: "s-new", running: true }));
    expect(h.navigateToSessionSpy).toHaveBeenCalledWith("s-new");

    h.scope.sessionID = "s-new";
    h.scope.activeQueueKey = "s-new";
    h.portsRef.current = {
      ...h.portsRef.current,
      transport: {
        ...h.portsRef.current.transport,
        startStream: sessionStartStream,
      },
    };

    h.coordinator.enqueue({ sessionID: "s-new", content: "queued follow-up", permissionMode: "standard" });
    h.streams[0].finish({ finished: true });
    await firstSubmit;

    const dequeuePromise = h.coordinator.dequeueIfReady();
    expect(dequeuePromise).toBeDefined();
    expect(staleBlankStreamCalls).toHaveLength(1);
    expect(sessionStartStream).toHaveBeenCalledTimes(1);
    expect(sessionStreamCalls).toEqual([{ sessionID: "s-new" }]);

    h.streams[1].emit({
      type: "sent",
      messages: [makeChatMessage({ id: "u-2", sessionID: "s-new", isSelf: true, content: "queued follow-up" })],
    });
    h.streams[1].finish({ finished: true });
    await dequeuePromise;
  });

  it("remains live across React 19 StrictMode mount, simulated unmount, and remount without freezing state", async () => {
    const h = createHarness();
    const observedCounts: number[] = [];

    function Probe() {
      const snap = useSyncExternalStore(h.coordinator.subscribe, h.coordinator.getSnapshot, h.coordinator.getSnapshot);
      observedCounts.push(snap.queue.length);
      return createElement("div", { "data-testid": "count" }, String(snap.queue.length));
    }

    const view = render(createElement(StrictMode, null, createElement(Probe)));
    expect(view.getByTestId("count").textContent).toBe("0");

    act(() => {
      h.coordinator.enqueue({ sessionID: "s1", content: "after strict remount", permissionMode: "standard" });
    });

    expect(view.getByTestId("count").textContent).toBe("1");
    expect(observedCounts.at(-1)).toBe(1);

    cleanup();

    const h2 = createHarness();
    let capturedCoordinator: ChatTurnCoordinator | undefined;

    function HookProbe({ serverRunning }: { serverRunning: boolean }) {
      const portsRef = useRef<ChatTurnCoordinatorPorts | null>(null);
      const { coordinator, snapshot } = useChatTurnCoordinator(portsRef);
      capturedCoordinator = coordinator;
      h2.scope.serverRunning = serverRunning;
      portsRef.current = h2.portsRef.current;
      return createElement(
        "div",
        { "data-testid": "hook-state" },
        `${snapshot.queue.length}:${snapshot.stoppingTarget ? "stopping" : "idle"}`,
      );
    }

    const hookView = render(createElement(StrictMode, null, createElement(HookProbe, { serverRunning: true })));
    await act(async () => {
      await capturedCoordinator!.cancel();
      capturedCoordinator!.enqueue({ sessionID: "s1", content: "auto-dequeue", permissionMode: "standard" });
    });
    expect(hookView.getByTestId("hook-state").textContent).toBe("1:stopping");
    expect(h2.startStreamSpy).not.toHaveBeenCalled();

    hookView.rerender(createElement(StrictMode, null, createElement(HookProbe, { serverRunning: false })));
    await waitFor(() => expect(h2.startStreamSpy).toHaveBeenCalledTimes(1));
    expect(capturedCoordinator!.getSnapshot().stoppingTarget).toBeUndefined();

    await act(async () => {
      h2.streams[0].emit({
        type: "sent",
        messages: [makeChatMessage({ id: "u-auto", sessionID: "s1", isSelf: true, content: "auto-dequeue" })],
      });
      h2.streams[0].finish({ finished: true });
    });
    await waitFor(() => expect(hookView.getByTestId("hook-state").textContent).toBe("0:idle"));
  });
});
