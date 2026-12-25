// @vitest-environment jsdom
import { QueryClient } from "@tanstack/react-query";
import { describe, expect, it, vi } from "vitest";
import {
  applyQueuedPatches,
  clearUnconfirmedCache,
  ResourcePatchQueue,
} from "./resource-patch-queue";

type SampleConfig = {
  modelID: string;
  reasoning: string;
  fastMode: boolean;
  permissionMode?: "read_only" | "standard" | "full_access";
};

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("applyQueuedPatches", () => {
  it("merges queued patches sequentially onto base without mutating base", () => {
    const base: SampleConfig = {
      modelID: "m1",
      reasoning: "low",
      fastMode: false,
      permissionMode: "standard",
    };
    const next = applyQueuedPatches(base, [
      { patch: { reasoning: "medium" } },
      { patch: { fastMode: true } },
      { patch: { reasoning: "high" } },
    ]);
    expect(next).toEqual({
      modelID: "m1",
      reasoning: "high",
      fastMode: true,
      permissionMode: "standard",
    });
    expect(base.reasoning).toBe("low");
    expect(base.fastMode).toBe(false);
  });
});

describe("ResourcePatchQueue", () => {
  it("serializes single-flight writes on the same resource key and accumulates optimistic patches", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queryKey = ["chat", "config"] as const;
    const initial: SampleConfig = {
      modelID: "gpt-5",
      reasoning: "high",
      fastMode: false,
      permissionMode: "standard",
    };
    qc.setQueryData(queryKey, initial);

    const queue = new ResourcePatchQueue(qc);
    const first = createDeferred<SampleConfig>();
    const second = createDeferred<SampleConfig>();
    const sent: Partial<SampleConfig>[] = [];
    const settled: string[] = [];

    const p1 = queue.enqueue<SampleConfig>({
      resourceKey: "config",
      queryKey,
      patch: { reasoning: "medium" },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: async (patch) => {
        sent.push(patch);
        return first.promise;
      },
      onSettle: () => settled.push("p1"),
    });

    const p2 = queue.enqueue<SampleConfig>({
      resourceKey: "config",
      queryKey,
      patch: { fastMode: true },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: async (patch) => {
        sent.push(patch);
        return second.promise;
      },
      onSettle: () => settled.push("p2"),
    });

    expect(qc.getQueryData<SampleConfig>(queryKey)).toEqual({
      modelID: "gpt-5",
      reasoning: "medium",
      fastMode: true,
      permissionMode: "standard",
    });

    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({ reasoning: "medium" });

    first.resolve({ ...initial, reasoning: "medium" });
    await vi.waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toEqual({ fastMode: true });
    expect(qc.getQueryData<SampleConfig>(queryKey)?.fastMode).toBe(true);

    second.resolve({ ...initial, reasoning: "medium", fastMode: true });
    await Promise.all([p1, p2]);

    expect(settled).toEqual(["p1", "p2"]);
    expect(qc.getQueryData<SampleConfig>(queryKey)).toEqual({
      modelID: "gpt-5",
      reasoning: "medium",
      fastMode: true,
      permissionMode: "standard",
    });
  });

  it("rolls back only the failed 4xx patch and preserves prior confirmed writes and subsequent queued writes", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queryKey = ["chat", "session", "s1"] as const;
    const confirmed: SampleConfig = {
      modelID: "gpt-6",
      reasoning: "high",
      fastMode: false,
    };
    qc.setQueryData(queryKey, confirmed);

    const queue = new ResourcePatchQueue(qc);
    const d1 = createDeferred<SampleConfig>();
    const d2 = createDeferred<SampleConfig>();
    const d3 = createDeferred<SampleConfig>();
    const sent: Partial<SampleConfig>[] = [];
    const onError = vi.fn();
    const onSuccess = vi.fn();

    let serverState = { ...confirmed };
    const p1 = queue.enqueue<SampleConfig>({
      resourceKey: "session:s1",
      queryKey,
      patch: { reasoning: "low" },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: (patch) => {
        sent.push(patch);
        return d1.promise;
      },
      onSuccess,
      onError,
    });
    const p2 = queue.enqueue<SampleConfig>({
      resourceKey: "session:s1",
      queryKey,
      patch: { modelID: "bad/model" },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: (patch) => {
        sent.push(patch);
        return d2.promise;
      },
      onSuccess,
      onError,
    });
    const p3 = queue.enqueue<SampleConfig>({
      resourceKey: "session:s1",
      queryKey,
      patch: { fastMode: true },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: (patch) => {
        sent.push(patch);
        return d3.promise;
      },
      onSuccess,
      onError,
    });

    await vi.waitFor(() => expect(sent).toHaveLength(1));
    serverState = { ...serverState, reasoning: "low" };
    d1.resolve(serverState);

    await vi.waitFor(() => expect(sent).toHaveLength(2));
    d2.reject(new Error("400 bad model"));

    await vi.waitFor(() => expect(sent).toHaveLength(3));
    serverState = { ...serverState, fastMode: true };
    d3.resolve(serverState);

    await Promise.all([p1, p2, p3]);

    expect(onError).toHaveBeenCalledTimes(1);
    expect(onSuccess).toHaveBeenCalledTimes(2);
    expect(qc.getQueryData<SampleConfig>(queryKey)).toEqual({
      modelID: "gpt-6",
      reasoning: "low",
      fastMode: true,
    });
  });

  it("never fabricates permissionMode when baseline is unconfirmed and clears unconfirmed cache on 4xx", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queryKey = ["chat", "config"] as const;
    const queue = new ResourcePatchQueue(qc);
    const pending = createDeferred<SampleConfig>();
    const onError = vi.fn();

    const p = queue.enqueue<SampleConfig>({
      resourceKey: "config",
      queryKey,
      patch: { modelID: "openai/gpt-5" },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      isConfirmed: (existing): existing is SampleConfig => Boolean(existing?.permissionMode),
      send: () => pending.promise,
      onError,
    });

    const optimistic = qc.getQueryData<SampleConfig>(queryKey);
    expect(optimistic?.modelID).toBe("openai/gpt-5");
    expect(optimistic?.permissionMode).toBeUndefined();

    pending.reject(new Error("400 rejected"));
    await p;

    expect(onError).toHaveBeenCalledTimes(1);
    expect(qc.getQueryData<SampleConfig>(queryKey)).toBeUndefined();
  });

  it("keeps remaining queued patches without fabricating permissionMode when an unconfirmed first write fails", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queryKey = ["chat", "config"] as const;
    const queue = new ResourcePatchQueue(qc);
    const d1 = createDeferred<SampleConfig>();
    const d2 = createDeferred<SampleConfig>();
    const sent: Partial<SampleConfig>[] = [];
    const onError = vi.fn();

    const p1 = queue.enqueue<SampleConfig>({
      resourceKey: "config",
      queryKey,
      patch: { modelID: "bad/model" },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      isConfirmed: (existing): existing is SampleConfig => Boolean(existing?.permissionMode),
      send: (patch) => {
        sent.push(patch);
        return d1.promise;
      },
      onError,
    });
    const p2 = queue.enqueue<SampleConfig>({
      resourceKey: "config",
      queryKey,
      patch: { fastMode: true },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      isConfirmed: (existing): existing is SampleConfig => Boolean(existing?.permissionMode),
      send: (patch) => {
        sent.push(patch);
        return d2.promise;
      },
      onError,
    });

    await vi.waitFor(() => expect(sent).toHaveLength(1));
    d1.reject(new Error("400 bad model"));

    await vi.waitFor(() => expect(sent).toHaveLength(2));
    const afterFirstFail = qc.getQueryData<SampleConfig>(queryKey);
    expect(afterFirstFail).toEqual({ modelID: "", reasoning: "", fastMode: true });
    expect(afterFirstFail?.permissionMode).toBeUndefined();

    d2.resolve({
      modelID: "server-default",
      reasoning: "",
      fastMode: true,
      permissionMode: "read_only",
    });
    await Promise.all([p1, p2]);

    expect(onError).toHaveBeenCalledTimes(1);
    expect(qc.getQueryData<SampleConfig>(queryKey)).toEqual({
      modelID: "server-default",
      reasoning: "",
      fastMode: true,
      permissionMode: "read_only",
    });
  });

  it("runs independent resource keys concurrently without blocking each other", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queue = new ResourcePatchQueue(qc);
    const configDeferred = createDeferred<SampleConfig>();
    const sessionDeferred = createDeferred<SampleConfig>();
    const started: string[] = [];

    const pConfig = queue.enqueue<SampleConfig>({
      resourceKey: "config",
      queryKey: ["chat", "config"],
      patch: { reasoning: "low" },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: () => {
        started.push("config");
        return configDeferred.promise;
      },
    });
    const pSession = queue.enqueue<SampleConfig>({
      resourceKey: "session:s1",
      queryKey: ["chat", "session", "s1"],
      patch: { fastMode: true },
      defaultBase: { modelID: "", reasoning: "", fastMode: false },
      send: () => {
        started.push("session:s1");
        return sessionDeferred.promise;
      },
    });

    await vi.waitFor(() => expect(started).toEqual(["config", "session:s1"]));
    sessionDeferred.resolve({ modelID: "", reasoning: "", fastMode: true });
    configDeferred.resolve({ modelID: "", reasoning: "low", fastMode: false, permissionMode: "standard" });
    await Promise.all([pConfig, pSession]);
  });

  it("resets observed queries and removes unobserved queries in clearUnconfirmedCache", () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const unobservedKey = ["chat", "unobserved"] as const;
    qc.setQueryData(unobservedKey, { modelID: "temp" });
    clearUnconfirmedCache(qc, unobservedKey);
    expect(qc.getQueryData(unobservedKey)).toBeUndefined();

    const observedKey = ["chat", "observed"] as const;
    const resetSpy = vi.spyOn(qc, "resetQueries");
    const unsubscribe = qc.getQueryCache().subscribe(() => {});
    const observer = qc.getQueryCache().build(qc, { queryKey: observedKey, queryFn: async () => ({ modelID: "server" }) });
    const fakeObserver = { onQueryUpdate: () => {}, options: { queryKey: observedKey } };
    observer.addObserver(fakeObserver as never);
    qc.setQueryData(observedKey, { modelID: "temp" });

    clearUnconfirmedCache(qc, observedKey);
    expect(resetSpy).toHaveBeenCalledWith({ queryKey: observedKey, exact: true });

    observer.removeObserver(fakeObserver as never);
    unsubscribe();
  });
});
