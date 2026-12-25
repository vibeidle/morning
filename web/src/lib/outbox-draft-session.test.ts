// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { createElement, StrictMode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, type OutboxTask } from "@/lib/api";
import {
  hasSingleTargetOnlyFeatures,
  mergeCandidates,
  normalizeContentsForSave,
  OutboxDraftSessionRegistry,
  SAVE_DEBOUNCE_MS,
  useOutboxDraftSession,
  type OutboxCandidate,
  type OutboxContentItem,
  type OutboxDraftSessionCallbacks,
  type OutboxDraftTransport,
} from "@/lib/outbox-draft-session";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeTask(overrides: Partial<OutboxTask> & { id: string }): OutboxTask {
  return {
    name: overrides.name ?? `Task ${overrides.id}`,
    status: overrides.status ?? "draft",
    revision: overrides.revision ?? 1,
    targets: overrides.targets ?? [
      {
        position: 0,
        channelID: "ch_1",
        sessionID: "sess_1",
        status: "pending",
      },
    ],
    candidates: overrides.candidates ?? [
      {
        position: 0,
        authorKind: "run",
        candidateDigest: `dig_${overrides.id}_0`,
        editVersion: 1,
        contents: [{ type: "text", content: `Initial ${overrides.id}` }],
      },
    ],
    ...overrides,
  };
}

async function flushMicrotasks(turns = 4): Promise<void> {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
}

describe("OutboxDraftSession pure helpers", () => {
  it("normalizes contents, strips single-target-only metadata when requested, and merges higher editVersion overrides", () => {
    const raw: OutboxContentItem[] = [
      {
        type: "text",
        content: "  hello  ",
        replyToMessageID: "msg_1",
        mentions: [{ contactID: "u_1", name: "Alice" }],
      },
      { type: "text", content: "   " },
    ];

    expect(hasSingleTargetOnlyFeatures(raw)).toBe(true);

    const kept = normalizeContentsForSave(raw, false);
    expect(kept).toEqual([
      {
        type: "text",
        content: "hello",
        replyToMessageID: "msg_1",
        mentions: [{ contactID: "u_1", name: "Alice" }],
      },
    ]);

    const stripped = normalizeContentsForSave(raw, true);
    expect(stripped).toEqual([{ type: "text", content: "hello" }]);
    expect(hasSingleTargetOnlyFeatures(stripped)).toBe(false);

    const merged = mergeCandidates(
      [
        { position: 0, candidateDigest: "d0", editVersion: 2, contents: [{ type: "text", content: "server v2" }] },
        { position: 1, candidateDigest: "d1", editVersion: 1, contents: [{ type: "text", content: "server v1" }] },
      ],
      {
        0: { position: 0, candidateDigest: "d0_old", editVersion: 1, contents: [{ type: "text", content: "stale v1" }] },
        1: { position: 1, candidateDigest: "d1_new", editVersion: 2, contents: [{ type: "text", content: "fresh v2" }] },
      },
    );

    expect(merged.map((c) => c.candidateDigest)).toEqual(["d0", "d1_new"]);
  });
});

describe("OutboxDraftSession state machine & registry", () => {
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("serializes single-flight debounced CAS saves A1(d1,v1) -> A2(d2,v2) and flushes on unmount with detached callbacks", async () => {
    vi.useFakeTimers();
    const put1 = createDeferred<OutboxCandidate>();
    const put2 = createDeferred<OutboxCandidate>();
    const putCalls: Array<{ taskID: string; position: number; text: string; digest: string; version: number }> = [];

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn((taskID, position, payload) => {
        const text = payload.contents[0]?.content ?? "";
        putCalls.push({
          taskID,
          position,
          text,
          digest: payload.expectedCandidateDigest,
          version: payload.expectedEditVersion,
        });
        return putCalls.length === 1 ? put1.promise : put2.promise;
      }),
      fetchTask: vi.fn(async () => undefined),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const onDetachedSaved = vi.fn();
    const onDetachedError = vi.fn();
    const taskA = makeTask({ id: "ob_a" });

    const session = registry.attach("ob_a", { onDetachedSaved, onDetachedError });
    session.syncTask(taskA);

    const listener = vi.fn();
    const unsub = session.subscribe(listener);

    await session.enterEdit(taskA.candidates);
    expect(session.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d1",
      editVersion: 1,
    });

    session.mutateBubble(() => [{ type: "text", content: "A1" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    expect(putCalls).toEqual([{ taskID: "ob_a", position: 1, text: "A1", digest: "d1", version: 1 }]);

    session.mutateBubble(() => [{ type: "text", content: "A2" }]);
    listener.mockClear();
    unsub();
    registry.detach("ob_a");
    await flushMicrotasks();

    expect(registry.peek("ob_a")).toBe(session);
    expect(putCalls).toHaveLength(1);

    put1.resolve({
      position: 1,
      authorKind: "principal",
      candidateDigest: "d2",
      editVersion: 2,
      contents: [{ type: "text", content: "A1" }],
    });
    await flushMicrotasks();

    expect(putCalls).toHaveLength(2);
    expect(putCalls[1]).toEqual({ taskID: "ob_a", position: 1, text: "A2", digest: "d2", version: 2 });
    expect(listener).not.toHaveBeenCalled();

    put2.resolve({
      position: 1,
      authorKind: "principal",
      candidateDigest: "d3",
      editVersion: 3,
      contents: [{ type: "text", content: "A2" }],
    });
    await flushMicrotasks();

    expect(onDetachedSaved).toHaveBeenCalledTimes(1);
    expect(onDetachedError).not.toHaveBeenCalled();
    expect(registry.peek("ob_a")).toBeUndefined();
  });

  it("invokes onDetachedError when unmount flush fails and keeps late detached POST from mutating state", async () => {
    vi.useFakeTimers();
    const createDeferredA = createDeferred<OutboxCandidate>();
    const onDetachedSavedA = vi.fn();
    const onDetachedErrorB = vi.fn();

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn((taskID, payload) => {
        if (taskID === "ob_late") return createDeferredA.promise;
        return Promise.resolve({
          position: 1,
          authorKind: "principal",
          candidateDigest: "db1",
          editVersion: 1,
          contents: payload.contents,
        });
      }),
      updateCandidate: vi.fn(async () => {
        throw new ApiError(503, "flush failed");
      }),
      fetchTask: vi.fn(async () => undefined),
    };

    const registry = new OutboxDraftSessionRegistry(transport);

    const taskLate = makeTask({ id: "ob_late" });
    const lateSession = registry.attach("ob_late", { onDetachedSaved: onDetachedSavedA });
    lateSession.syncTask(taskLate);
    void lateSession.enterEdit(taskLate.candidates);
    registry.detach("ob_late");
    await flushMicrotasks();

    createDeferredA.resolve({
      position: 1,
      authorKind: "principal",
      candidateDigest: "d_late",
      editVersion: 1,
      contents: [{ type: "text", content: "late content" }],
    });
    await flushMicrotasks();

    expect(lateSession.getSnapshot().addingCandidate).toBe(false);
    expect(lateSession.getSnapshot().workingCandidate).toBeNull();
    expect(onDetachedSavedA).toHaveBeenCalledTimes(1);
    expect(registry.peek("ob_late")).toBeUndefined();

    const taskErr = makeTask({ id: "ob_err" });
    const errSession = registry.attach("ob_err", { onDetachedError: onDetachedErrorB });
    errSession.syncTask(taskErr);
    await errSession.enterEdit(taskErr.candidates);
    errSession.mutateBubble(() => [{ type: "text", content: "unsaved edit" }]);
    registry.detach("ob_err");
    await flushMicrotasks();

    expect(onDetachedErrorB).toHaveBeenCalledTimes(1);
    expect(registry.peek("ob_err")).toBeUndefined();
  });

  it("rolls back server working candidate and restores originalSelected on cancelEdit", async () => {
    vi.useFakeTimers();
    const put1 = createDeferred<OutboxCandidate>();
    const putCalls: Array<{ text: string; digest: string; version: number }> = [];

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn((_taskID, _position, payload) => {
        const text = payload.contents[0]?.content ?? "";
        putCalls.push({
          text,
          digest: payload.expectedCandidateDigest,
          version: payload.expectedEditVersion,
        });
        if (putCalls.length === 1) return put1.promise;
        return Promise.resolve({
          position: 1,
          authorKind: "principal",
          candidateDigest: "d3_restored",
          editVersion: 3,
          contents: payload.contents,
        });
      }),
      fetchTask: vi.fn(async () => undefined),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const task = makeTask({
      id: "ob_cancel",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "Original 0" }] },
      ],
    });
    const session = registry.attach("ob_cancel");
    session.syncTask(task);
    await session.enterEdit(task.candidates);
    expect(session.getSnapshot().selectedCandidate).toBe(1);

    session.mutateBubble(() => [{ type: "text", content: "Modified 1" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    expect(putCalls).toHaveLength(1);

    const cancelPromise = session.cancelEdit();
    expect(session.getSnapshot().cancelingEdit).toBe(true);

    put1.resolve({
      position: 1,
      authorKind: "principal",
      candidateDigest: "d2",
      editVersion: 2,
      contents: [{ type: "text", content: "Modified 1" }],
    });
    await cancelPromise;

    expect(putCalls).toEqual([
      { text: "Modified 1", digest: "d1", version: 1 },
      { text: "Original 0", digest: "d2", version: 2 },
    ]);
    expect(session.getSnapshot().addingCandidate).toBe(false);
    expect(session.getSnapshot().selectedCandidate).toBe(0);
    expect(session.getSnapshot().workingContents).toEqual([{ type: "text", content: "Original 0" }]);
    expect(session.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d3_restored",
      editVersion: 3,
    });
  });

  it("enforces 409 conflict lock, blocks bubble mutations during overwrite PUT, rolls back on 503, and unlocks on adopt/overwrite success", async () => {
    vi.useFakeTimers();
    const overwrite503 = createDeferred<OutboxCandidate>();
    let putCount = 0;

    const remoteCandidate: OutboxCandidate = {
      position: 1,
      authorKind: "principal",
      candidateDigest: "d_remote_v2",
      editVersion: 2,
      contents: [{ type: "text", content: "Remote v2" }],
    };

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d_v1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn((_taskID, _position, payload) => {
        putCount += 1;
        if (putCount === 1) {
          return Promise.reject(new ApiError(409, "conflict"));
        }
        if (putCount === 2) {
          return overwrite503.promise;
        }
        return Promise.resolve({
          position: 1,
          authorKind: "principal",
          candidateDigest: "d_v3",
          editVersion: 3,
          contents: payload.contents,
        });
      }),
      fetchTask: vi.fn(async () =>
        makeTask({
          id: "ob_409",
          candidates: [
            { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "Seed" }] },
            remoteCandidate,
          ],
        }),
      ),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const task = makeTask({ id: "ob_409" });
    const session = registry.attach("ob_409");
    session.syncTask(task);
    await session.enterEdit(task.candidates);

    session.mutateBubble(() => [{ type: "text", content: "Local 1" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    await flushMicrotasks();

    expect(session.getSnapshot().hasConflict).toBe(true);
    expect(putCount).toBe(1);

    session.mutateBubble(() => [{ type: "text", content: "Local 2 while conflicted" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS * 2);
    expect(putCount).toBe(1);
    expect(session.getSnapshot().workingContents).toEqual([{ type: "text", content: "Local 2 while conflicted" }]);

    await session.loadConflictRemote();
    expect(session.getSnapshot().conflictRemote).toEqual(remoteCandidate);

    const overwritePromise = session.overwriteConflictWithLocal();
    expect(putCount).toBe(2);
    expect(session.getSnapshot().hasConflict).toBe(true);
    expect(session.getSnapshot().savingCandidate).toBe(true);

    session.mutateBubble(() => [{ type: "text", content: "Blocked mutation" }]);
    session.addTextBubble();
    expect(session.getSnapshot().workingContents).toEqual([{ type: "text", content: "Local 2 while conflicted" }]);

    overwrite503.reject(new ApiError(503, "Service temporarily unavailable"));
    await overwritePromise;

    expect(session.getSnapshot().hasConflict).toBe(true);
    expect(session.getSnapshot().conflictRemote).toEqual(remoteCandidate);
    expect(session.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d_v1",
      editVersion: 1,
    });
    expect(session.getSnapshot().inlineError).toBe("Service temporarily unavailable");
    expect(session.getSnapshot().workingContents).toEqual([{ type: "text", content: "Local 2 while conflicted" }]);

    await session.overwriteConflictWithLocal();
    expect(putCount).toBe(3);
    expect(session.getSnapshot().hasConflict).toBe(false);
    expect(session.getSnapshot().conflictRemote).toBeNull();
    expect(session.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d_v3",
      editVersion: 3,
    });
  });

  it("verifies drainForApprove digest integrity, rejects creatingCandidate, and strips single-target features when switching to multi-target", async () => {
    vi.useFakeTimers();
    const createBarrier = createDeferred<OutboxCandidate>();
    const putCalls: Array<OutboxContentItem[]> = [];

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn((_taskID, payload) => {
        if (payload.contents[0]?.content === "Hold create") {
          return createBarrier.promise;
        }
        return Promise.resolve({
          position: 1,
          authorKind: "principal",
          candidateDigest: "d_m15_v1",
          editVersion: 1,
          contents: payload.contents,
        });
      }),
      updateCandidate: vi.fn(async (_taskID, _position, payload) => {
        putCalls.push(payload.contents);
        return {
          position: 1,
          authorKind: "principal",
          candidateDigest: `d_m15_v${putCalls.length + 1}`,
          editVersion: putCalls.length + 1,
          contents: payload.contents,
        };
      }),
      fetchTask: vi.fn(async () => undefined),
    };

    const registry = new OutboxDraftSessionRegistry(transport);

    const creatingTask = makeTask({
      id: "ob_creating",
      candidates: [{ position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "Hold create" }] }],
    });
    const creatingSession = registry.attach("ob_creating");
    creatingSession.syncTask(creatingTask);
    void creatingSession.enterEdit(creatingTask.candidates);
    await expect(creatingSession.drainForApprove(creatingTask.candidates)).rejects.toThrow(
      "Working candidate is still being created.",
    );
    createBarrier.resolve({
      position: 1,
      authorKind: "principal",
      candidateDigest: "d_done",
      editVersion: 1,
      contents: [{ type: "text", content: "Hold create" }],
    });
    await flushMicrotasks();

    const multiTask = makeTask({
      id: "ob_multi",
      targets: [
        { position: 0, channelID: "ch_1", sessionID: "s1", status: "pending" },
        { position: 1, channelID: "ch_1", sessionID: "s2", status: "pending" },
      ],
      candidates: [
        {
          position: 0,
          authorKind: "run",
          candidateDigest: "d_orig",
          editVersion: 1,
          contents: [
            {
              type: "text",
              content: "Hello team",
              replyToMessageID: "msg_origin",
              mentions: [{ contactID: "u1", name: "Bob" }],
            },
          ],
        },
      ],
    });

    const session = registry.attach("ob_multi");
    session.syncTask(multiTask);
    session.toggleExcludedTarget(1);
    await session.enterEdit(multiTask.candidates);
    expect(session.getSnapshot().workingContents[0]?.replyToMessageID).toBe("msg_origin");
    expect(session.getSnapshot().workingContents[0]?.mentions).toHaveLength(1);

    session.toggleExcludedTarget(1);
    expect(session.getSnapshot().workingContents[0]?.replyToMessageID).toBeUndefined();
    expect(session.getSnapshot().workingContents[0]?.mentions).toBeUndefined();

    const prepared = await session.drainForApprove(multiTask.candidates);
    expect(putCalls).toHaveLength(1);
    expect(putCalls[0]).toEqual([{ type: "text", content: "Hello team" }]);
    expect(prepared).toEqual({
      candidateIndex: 1,
      candidateDigest: "d_m15_v2",
      excludedTargetIDs: [],
    });
  });

  it("re-attaches seamlessly on fast A -> B -> A transition while A flush is still in flight without self-409", async () => {
    vi.useFakeTimers();
    const putA1 = createDeferred<OutboxCandidate>();
    const putCalls: Array<{ text: string; digest: string; version: number }> = [];

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn((_taskID, _position, payload) => {
        const text = payload.contents[0]?.content ?? "";
        putCalls.push({
          text,
          digest: payload.expectedCandidateDigest,
          version: payload.expectedEditVersion,
        });
        if (text === "A1") return putA1.promise;
        return Promise.resolve({
          position: 1,
          authorKind: "principal",
          candidateDigest: `d_${putCalls.length + 1}`,
          editVersion: putCalls.length + 1,
          contents: payload.contents,
        });
      }),
      fetchTask: vi.fn(async () => undefined),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const onDetachedSaved = vi.fn();
    const taskA = makeTask({ id: "ob_reenter" });

    const session1 = registry.attach("ob_reenter", { onDetachedSaved });
    session1.syncTask(taskA);
    await session1.enterEdit(taskA.candidates);
    session1.mutateBubble(() => [{ type: "text", content: "A1" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    session1.mutateBubble(() => [{ type: "text", content: "A2" }]);

    registry.detach("ob_reenter");
    await flushMicrotasks();

    const session2 = registry.attach("ob_reenter", { onDetachedSaved });
    expect(session2).toBe(session1);
    session2.syncTask(taskA);
    expect(session2.getSnapshot().addingCandidate).toBe(true);
    expect(session2.getSnapshot().workingContents).toEqual([{ type: "text", content: "A2" }]);

    putA1.resolve({
      position: 1,
      authorKind: "principal",
      candidateDigest: "d2",
      editVersion: 2,
      contents: [{ type: "text", content: "A1" }],
    });
    await flushMicrotasks();

    expect(putCalls).toEqual([
      { text: "A1", digest: "d1", version: 1 },
      { text: "A2", digest: "d2", version: 2 },
    ]);
    expect(onDetachedSaved).not.toHaveBeenCalled();

    session2.mutateBubble(() => [{ type: "text", content: "A3" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    await flushMicrotasks();

    expect(putCalls[2]).toEqual({ text: "A3", digest: "d_3", version: 3 });
  });

  it("React 19 StrictMode: stays live across mount->unmount->remount, reflects input in UI, and flushes exactly 1 PUT on real unmount", async () => {
    vi.useFakeTimers();
    const putCalls: Array<{ taskID: string; text: string; digest: string; version: number }> = [];
    const onDetachedSaved = vi.fn();

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d_sm_1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn(async (taskID, _position, payload) => {
        const text = payload.contents[0]?.content ?? "";
        putCalls.push({
          taskID,
          text,
          digest: payload.expectedCandidateDigest,
          version: payload.expectedEditVersion,
        });
        return {
          position: 1,
          authorKind: "principal",
          candidateDigest: "d_sm_2",
          editVersion: 2,
          contents: payload.contents,
        };
      }),
      fetchTask: vi.fn(async () => undefined),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const task = makeTask({
      id: "ob_strict",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "Initial Strict" }] },
      ],
    });
    const callbacks: OutboxDraftSessionCallbacks = { onDetachedSaved };

    function StrictHarness() {
      const { session, snapshot } = useOutboxDraftSession("ob_strict", callbacks, registry);
      return createElement(
        "div",
        null,
        createElement(
          "button",
          {
            type: "button",
            onClick: () => {
              session.syncTask(task);
              void session.enterEdit(task.candidates);
            },
          },
          "Enter Edit",
        ),
        snapshot.addingCandidate
          ? createElement("textarea", {
              "aria-label": "Draft Text",
              value: snapshot.workingContents[0]?.content ?? "",
              onChange: (e: { target: { value: string } }) => {
                const value = e.target.value;
                session.mutateBubble(() => [{ type: "text", content: value }]);
              },
            })
          : null,
        createElement("span", { "data-testid": "live-preview" }, snapshot.workingContents[0]?.content ?? ""),
      );
    }

    const view = render(createElement(StrictMode, null, createElement(StrictHarness)));

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Enter Edit" }));
      await flushMicrotasks();
    });

    const textarea = screen.getByLabelText("Draft Text") as HTMLTextAreaElement;
    expect(textarea.value).toBe("Initial Strict");

    act(() => {
      fireEvent.change(textarea, { target: { value: "StrictMode live edit" } });
    });

    expect(textarea.value).toBe("StrictMode live edit");
    expect(screen.getByTestId("live-preview").textContent).toBe("StrictMode live edit");
    expect(putCalls).toHaveLength(0);

    await act(async () => {
      view.unmount();
      await flushMicrotasks();
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
      await flushMicrotasks();
    });

    expect(putCalls).toEqual([
      { taskID: "ob_strict", text: "StrictMode live edit", digest: "d_sm_1", version: 1 },
    ]);
    expect(onDetachedSaved).toHaveBeenCalledTimes(1);
    expect(registry.peek("ob_strict")).toBeUndefined();
  });

  it("adopts remote conflict version and supports empty-seed edit creation on submitEdit", async () => {
    vi.useFakeTimers();
    const putCalls: Array<{ text: string; digest: string; version: number }> = [];
    const remoteCandidate: OutboxCandidate = {
      position: 1,
      authorKind: "principal",
      candidateDigest: "d_remote_v4",
      editVersion: 4,
      contents: [{ type: "text", content: "Remote v4 text" }],
    };

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d_v1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn(async (_taskID, _position, payload) => {
        const text = payload.contents[0]?.content ?? "";
        putCalls.push({
          text,
          digest: payload.expectedCandidateDigest,
          version: payload.expectedEditVersion,
        });
        if (putCalls.length === 1) {
          throw new ApiError(409, "conflict");
        }
        return {
          position: 1,
          authorKind: "principal",
          candidateDigest: "d_remote_v5",
          editVersion: 5,
          contents: payload.contents,
        };
      }),
      fetchTask: vi.fn(async () =>
        makeTask({
          id: "ob_adopt",
          candidates: [remoteCandidate],
        }),
      ),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const task = makeTask({ id: "ob_adopt" });
    const session = registry.attach("ob_adopt");
    session.syncTask(task);
    await session.enterEdit(task.candidates);
    session.mutateBubble(() => [{ type: "text", content: "Stale local" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    await flushMicrotasks();

    expect(session.getSnapshot().hasConflict).toBe(true);
    await session.loadConflictRemote();
    session.adoptConflictRemote();

    expect(session.getSnapshot().hasConflict).toBe(false);
    expect(session.getSnapshot().conflictRemote).toBeNull();
    expect(session.getSnapshot().workingContents).toEqual([{ type: "text", content: "Remote v4 text" }]);

    session.mutateBubble(() => [{ type: "text", content: "After adopt" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    await flushMicrotasks();
    expect(putCalls[1]).toEqual({ text: "After adopt", digest: "d_remote_v4", version: 4 });

    const emptyTask = makeTask({ id: "ob_empty", candidates: [] });
    const emptySession = registry.attach("ob_empty");
    emptySession.syncTask(emptyTask);
    await emptySession.enterEdit(emptyTask.candidates);
    expect(emptySession.getSnapshot().addingCandidate).toBe(true);
    expect(emptySession.getSnapshot().workingCandidate).toBeNull();

    emptySession.mutateBubble(() => [{ type: "text", content: "Brand new draft" }]);
    const saved = await emptySession.submitEdit();
    expect(saved).toBe(true);
    expect(emptySession.getSnapshot().addingCandidate).toBe(false);
    expect(emptySession.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d_v1",
      editVersion: 1,
    });
  });

  it("sends explicit overwrite PUT with d2/v2 even when local text matches remote text, preserves lock on 503, and unlocks on retry", async () => {
    vi.useFakeTimers();
    const overwrite503 = createDeferred<OutboxCandidate>();
    const putCalls: Array<{ text: string; digest: string; version: number }> = [];

    const remoteSameText: OutboxCandidate = {
      position: 1,
      authorKind: "principal",
      candidateDigest: "d2",
      editVersion: 2,
      contents: [{ type: "text", content: "A1" }],
    };

    const transport: OutboxDraftTransport = {
      createCandidate: vi.fn(async (_taskID, payload) => ({
        position: 1,
        authorKind: "principal",
        candidateDigest: "d1",
        editVersion: 1,
        contents: payload.contents,
      })),
      updateCandidate: vi.fn((_taskID, _position, payload) => {
        const text = payload.contents[0]?.content ?? "";
        putCalls.push({
          text,
          digest: payload.expectedCandidateDigest,
          version: payload.expectedEditVersion,
        });
        if (putCalls.length === 1) {
          return Promise.reject(new ApiError(409, "conflict"));
        }
        if (putCalls.length === 2) {
          return overwrite503.promise;
        }
        return Promise.resolve({
          position: 1,
          authorKind: "principal",
          candidateDigest: "d3",
          editVersion: 3,
          contents: payload.contents,
        });
      }),
      fetchTask: vi.fn(async () =>
        makeTask({
          id: "ob_m2_same",
          candidates: [
            { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "A0" }] },
            remoteSameText,
          ],
        }),
      ),
    };

    const registry = new OutboxDraftSessionRegistry(transport);
    const task = makeTask({
      id: "ob_m2_same",
      candidates: [
        { position: 0, authorKind: "run", candidateDigest: "d0", editVersion: 1, contents: [{ type: "text", content: "A0" }] },
      ],
    });
    const session = registry.attach("ob_m2_same");
    session.syncTask(task);
    await session.enterEdit(task.candidates);

    session.mutateBubble(() => [{ type: "text", content: "A1" }]);
    const saved = await session.submitEdit();
    expect(saved).toBe(false);
    expect(session.getSnapshot().hasConflict).toBe(true);
    expect(putCalls).toEqual([{ text: "A1", digest: "d1", version: 1 }]);

    await session.loadConflictRemote();
    expect(session.getSnapshot().conflictRemote).toEqual(remoteSameText);

    const overwriteFailPromise = session.overwriteConflictWithLocal();
    expect(putCalls).toEqual([
      { text: "A1", digest: "d1", version: 1 },
      { text: "A1", digest: "d2", version: 2 },
    ]);
    expect(session.getSnapshot().hasConflict).toBe(true);
    expect(session.getSnapshot().savingCandidate).toBe(true);

    overwrite503.reject(new ApiError(503, "Service temporarily unavailable"));
    await overwriteFailPromise;

    expect(session.getSnapshot().hasConflict).toBe(true);
    expect(session.getSnapshot().conflictRemote).toEqual(remoteSameText);
    expect(session.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d1",
      editVersion: 1,
    });
    expect(session.getSnapshot().workingContents).toEqual([{ type: "text", content: "A1" }]);

    await session.overwriteConflictWithLocal();
    expect(putCalls).toEqual([
      { text: "A1", digest: "d1", version: 1 },
      { text: "A1", digest: "d2", version: 2 },
      { text: "A1", digest: "d2", version: 2 },
    ]);
    expect(session.getSnapshot().hasConflict).toBe(false);
    expect(session.getSnapshot().conflictRemote).toBeNull();
    expect(session.getSnapshot().workingCandidate).toEqual({
      position: 1,
      candidateDigest: "d3",
      editVersion: 3,
    });

    session.mutateBubble(() => [{ type: "text", content: "A1" }]);
    await vi.advanceTimersByTimeAsync(SAVE_DEBOUNCE_MS);
    await flushMicrotasks();
    expect(putCalls).toHaveLength(3);
  });
});
