import "./index";

export interface MorningDevHarnessOptions {
  context?: Partial<MorningViewContext>;
  theme?: MorningTheme;
  capabilities?: readonly MorningViewCapability[];
  initialKV?: Readonly<Record<string, string>>;
  apiGet?: (path: string, options?: MorningChannelApiGetOptions) => Promise<MorningChannelApiGetResult<unknown>> | MorningChannelApiGetResult<unknown>;
  apiPost?: (path: string, options?: MorningChannelApiPostOptions) => Promise<MorningChannelApiPostResult<unknown>> | MorningChannelApiPostResult<unknown>;
  call?: (name: string, args?: Record<string, unknown>) => Promise<unknown> | unknown;
  onSetHeader?: (header: MorningViewHeaderSpec) => void;
  onSetRoute?: (route: MorningViewRoute, options?: MorningViewRouteOptions) => void;
  onAskAssistant?: (options: MorningAskAssistantOptions) => void;
  onToast?: (payload: MorningToastPayload) => void;
  onOpenPage?: (pageID: string, options?: MorningOpenPageOptions) => void;
  onOpenMessage?: (ref: string, options?: MorningOpenMessageOptions) => void;
  onOpenEntity?: (identityURI: string) => void;
  onOpenExternal?: (url: string) => void;
  filesChoose?: (options?: MorningFileChooseOptions) => Promise<MorningViewUploadInfo[]> | MorningViewUploadInfo[];
  filesBaseUrl?: string;
}

export interface MorningDevHarnessController {
  readonly bridge: MorningViewBridge;
  setContext(patch: Partial<MorningViewContext>, bumpRevision?: boolean): MorningViewContext;
  setTheme(theme: MorningTheme): MorningTheme;
  setVisibility(visibility: MorningViewVisibility): void;
  emitEvent<T = unknown>(event: MorningViewEvent<T>): void;
  emitAction(event: MorningViewActionEvent): void;
  emitDraftInsert(text: string): boolean;
  getKVSnapshot(): Record<string, MorningKVEntry>;
  uninstall(): void;
}

const DEFAULT_CAPABILITIES: readonly MorningViewCapability[] = [
  "api.channel",
  "call",
  "events",
  "files.choose",
  "files.get",
  "files.save",
  "files.upload",
  "kv",
  "publishContext",
  "ui.askAssistant",
  "ui.copyText",
  "ui.insertDraft",
  "ui.invokeAction",
  "ui.openPage",
  "ui.setHeader",
  "ui.setRoute",
  "ui.setSubnavOpen",
  "ui.toast",
];

function applyDevThemeToDocument(theme: MorningTheme): void {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  for (const [name, raw] of Object.entries(theme)) {
    if (typeof raw !== "string") continue;
    const value = raw.trim();
    if (name === "colorScheme") {
      root.style.colorScheme = value;
      root.dataset.theme = value;
      root.classList.toggle("dark", value === "dark");
    } else {
      root.style.setProperty(`--morning-${name}`, value);
    }
  }
}

function makeConflictError(current?: MorningKVEntry): MorningBridgeError {
  const err = new Error("The key's revision does not match the expected revision.") as MorningBridgeError;
  err.status = 409;
  err.code = "common.conflict";
  if (current) err.current = { ...current };
  return err;
}

function makeNotFoundError(): MorningBridgeError {
  const err = new Error("Key not found.") as MorningBridgeError;
  err.status = 404;
  err.code = "common.not_found";
  return err;
}

/** Creates a standalone mock window.morning bridge and controller for local Vite HMR and unit tests. */
export function createMockMorningBridge(options: MorningDevHarnessOptions = {}): MorningDevHarnessController {
  const caps = new Set<string>(options.capabilities ?? DEFAULT_CAPABILITIES);
  let theme: MorningTheme = Object.freeze({ colorScheme: "light", ...(options.theme ?? {}) });
  let viewContext: MorningViewContext = Object.freeze({
    slot: "page",
    locale: "en",
    canWrite: true,
    isAdmin: true,
    contextRevision: 0,
    ...(options.context ?? {}),
  } as MorningViewContext);
  let visibility: MorningViewVisibility = "visible";

  const themeSubs = new Set<(t: MorningTheme) => void>();
  const ctxSubs = new Set<(c: MorningViewContext) => void>();
  const visSubs = new Set<(v: MorningViewVisibility) => void>();
  const eventSubs = new Set<(e: MorningViewEvent<unknown>) => void>();
  const actionSubs = new Set<(e: MorningViewActionEvent) => void>();
  const draftSubs = new Set<(t: string) => boolean | void>();
  const uploadSubs = new Set<(f: MorningViewUploadFrame) => void>();

  const kvStore = new Map<string, MorningKVEntry>();
  if (options.initialKV) {
    const now = new Date().toISOString();
    for (const [key, value] of Object.entries(options.initialKV)) {
      kvStore.set(key, { key, value, revision: 1, updatedAt: now });
    }
  }

  const emitEvent = <T = unknown>(event: MorningViewEvent<T>): void => {
    const frame: MorningViewEvent<T> = { time: new Date().toISOString(), ...event };
    for (const fn of eventSubs) {
      try { fn(frame as MorningViewEvent<unknown>); } catch {}
    }
  };

  const kv: MorningViewKV = Object.freeze({
    get(key?: string): Promise<MorningKVEntry | MorningKVList> {
      if (key === undefined) {
        return kv.list();
      }
      const found = kvStore.get(key);
      if (!found) return Promise.reject(makeNotFoundError());
      return Promise.resolve({ ...found });
    },
    list(listOpts?: MorningKVListOptions): Promise<MorningKVList> {
      const prefix = listOpts?.prefix ?? "";
      const cursor = listOpts?.cursor ?? "";
      const limit = listOpts?.limit && listOpts.limit > 0 ? Math.min(1000, Math.floor(listOpts.limit)) : 1000;
      const sorted = Array.from(kvStore.values())
        .filter((entry) => (!prefix || entry.key.startsWith(prefix)) && (!cursor || entry.key > cursor))
        .sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
      const truncated = sorted.length > limit;
      const items = sorted.slice(0, limit).map((e) => ({ ...e }));
      const nextCursor = truncated && items.length > 0 ? items[items.length - 1].key : undefined;
      return Promise.resolve({ items, truncated, ...(nextCursor ? { nextCursor } : {}) });
    },
    set(key: string, value: string, expectedRevision = 0): Promise<MorningKVEntry> {
      const existing = kvStore.get(key);
      if ((expectedRevision === 0 && existing) || (expectedRevision > 0 && (!existing || existing.revision !== expectedRevision))) {
        return Promise.reject(makeConflictError(existing));
      }
      const next: MorningKVEntry = { key, value, revision: expectedRevision + 1, updatedAt: new Date().toISOString() };
      kvStore.set(key, next);
      emitEvent({ type: "morning.kv.changed", data: { key, keys: [key], revision: next.revision } });
      return Promise.resolve({ ...next });
    },
    patch(ops: readonly MorningKVPatchOp[]): Promise<MorningKVPatchResult> {
      if (!Array.isArray(ops) || ops.length === 0 || ops.length > 200) {
        return Promise.reject(new Error("ops must contain between 1 and 200 operations."));
      }
      const now = new Date().toISOString();
      const items: MorningKVPatchItemResult[] = [];
      const changedKeys: string[] = [];
      for (const op of ops) {
        const kind = op.op ?? "set";
        const expected = op.expectedRevision ?? 0;
        const existing = kvStore.get(op.key);
        if (kind === "delete") {
          if (!existing) {
            items.push({ key: op.key, ok: false, error: "Key not found." });
            continue;
          }
          if (expected > 0 && existing.revision !== expected) {
            items.push({ key: op.key, ok: false, conflict: true, current: { ...existing }, error: "The key's revision does not match the expected revision." });
            continue;
          }
          kvStore.delete(op.key);
          if (!changedKeys.includes(op.key)) changedKeys.push(op.key);
          items.push({ key: op.key, ok: true, version: existing.revision });
        } else {
          if ((expected === 0 && existing) || (expected > 0 && (!existing || existing.revision !== expected))) {
            items.push({
              key: op.key,
              ok: false,
              conflict: true,
              ...(existing ? { current: { ...existing } } : {}),
              error: "The key's revision does not match the expected revision.",
            });
            continue;
          }
          const next: MorningKVEntry = { key: op.key, value: op.value ?? "", revision: expected + 1, updatedAt: now };
          kvStore.set(op.key, next);
          if (!changedKeys.includes(op.key)) changedKeys.push(op.key);
          items.push({ key: op.key, ok: true, version: next.revision });
        }
      }
      if (changedKeys.length > 0) {
        emitEvent({ type: "morning.kv.changed", data: { keys: changedKeys } });
      }
      return Promise.resolve({ items });
    },
    delete(key: string, expectedRevision?: number): Promise<void> {
      const existing = kvStore.get(key);
      if (!existing) return Promise.reject(makeNotFoundError());
      if (expectedRevision && expectedRevision > 0 && existing.revision !== expectedRevision) {
        return Promise.reject(makeConflictError(existing));
      }
      kvStore.delete(key);
      emitEvent({ type: "morning.kv.changed", data: { key, keys: [key], revision: existing.revision, deleted: true } });
      return Promise.resolve();
    },
  } as MorningViewKV);

  const filesBase = options.filesBaseUrl ?? "/files/";
  const files: MorningViewFiles = Object.freeze({
    url(ref: string): string {
      const clean = ref.startsWith("media://") ? ref.slice(8) : ref;
      return `${filesBase.replace(/\/+$/, "")}/${clean.replace(/^\/+/, "")}`;
    },
    async get(): Promise<Blob> {
      return new Blob();
    },
    async choose(opts?: MorningFileChooseOptions): Promise<MorningViewUploadInfo[]> {
      if (options.filesChoose) return await options.filesChoose(opts);
      return [];
    },
    async upload(blob: Blob, opts?: MorningFileUploadOptions): Promise<MorningViewUploadInfo> {
      const info: MorningViewUploadInfo = { uploadID: `dev_up_${Date.now()}`, name: opts?.name ?? "file", size: blob.size, mimeType: blob.type || undefined };
      const frame: MorningViewUploadFrame = { ...info, origin: "upload", status: "ready", loaded: blob.size, total: blob.size, file: { ref: `media://file_01960000000070008000000000000001`, name: info.name, size: blob.size, mimeType: info.mimeType } };
      for (const fn of uploadSubs) { try { fn(frame); } catch {} }
      return info;
    },
    async cancel(): Promise<void> {},
    onUpload(fn: (frame: MorningViewUploadFrame) => void): () => void {
      uploadSubs.add(fn);
      return () => { uploadSubs.delete(fn); };
    },
    async save(): Promise<void> {},
  });

  const ui: MorningViewUI = Object.freeze({
    async setHeader(header: MorningViewHeaderSpec): Promise<void> { options.onSetHeader?.(header); },
    onAction(fn: (event: MorningViewActionEvent) => void): () => void {
      actionSubs.add(fn);
      return () => { actionSubs.delete(fn); };
    },
    async setRoute(route: MorningViewRoute = {}, opts?: MorningViewRouteOptions): Promise<void> { options.onSetRoute?.(route, opts); },
    async setSubnavOpen(): Promise<void> {},
    async setHeight(): Promise<void> {},
    async toast(payload: MorningToastPayload): Promise<void> { options.onToast?.(payload); },
    async copyText(): Promise<void> {},
    async insertDraft(): Promise<void> {},
    async invokeAction(): Promise<void> {},
    async openPage(pageID: string, opts?: MorningOpenPageOptions): Promise<void> { options.onOpenPage?.(pageID, opts); },
    async askAssistant(opts: MorningAskAssistantOptions): Promise<void> { options.onAskAssistant?.(opts); },
    onDraftInsert(fn: (text: string) => boolean | void): () => void {
      draftSubs.add(fn);
      return () => { draftSubs.delete(fn); };
    },
  });

  const bridge: MorningViewBridge = Object.freeze({
    has(cap: string): boolean { return caps.has(cap); },
    async call<T = unknown>(name: string, args?: Record<string, unknown>): Promise<T> {
      if (options.call) return (await options.call(name, args)) as T;
      return {} as T;
    },
    async openMessage(ref: string, opts?: MorningOpenMessageOptions): Promise<void> { options.onOpenMessage?.(ref, opts); },
    async openEntity(identityURI: string): Promise<void> { options.onOpenEntity?.(identityURI); },
    async openPage(pageID: string, opts?: MorningOpenPageOptions): Promise<void> { await ui.openPage(pageID, opts); },
    async openExternal(url: string): Promise<void> { options.onOpenExternal?.(url); },
    api: Object.freeze({
      async get<T = unknown>(path: string, opts?: MorningChannelApiGetOptions): Promise<MorningChannelApiGetResult<T>> {
        if (options.apiGet) return (await options.apiGet(path, opts)) as MorningChannelApiGetResult<T>;
        return { data: {} as T };
      },
      async post<T = unknown>(path: string, opts?: MorningChannelApiPostOptions): Promise<MorningChannelApiPostResult<T>> {
        if (options.apiPost) return (await options.apiPost(path, opts)) as MorningChannelApiPostResult<T>;
        return { data: {} as T };
      },
    }),
    files,
    ui,
    kv,
    table: Object.freeze({
      async getSchema<T = unknown>(): Promise<T> { return {} as T; },
      async queryWindow<T = unknown>(): Promise<T> { return { rows: [] } as T; },
      async queryStats<T = unknown>(): Promise<T> { return { groups: [] } as T; },
      async mutateRows<T = unknown>(): Promise<T> { return {} as T; },
      async openRecord(): Promise<void> {},
    }),
    async publishContext(): Promise<void> {},
    onDraftInsert(fn: (text: string) => boolean | void): () => void { return ui.onDraftInsert(fn); },
    onEvent<T = unknown>(fn: (event: MorningViewEvent<T>) => void): () => void {
      const wrapped = fn as (event: MorningViewEvent<unknown>) => void;
      eventSubs.add(wrapped);
      return () => { eventSubs.delete(wrapped); };
    },
    get theme(): MorningTheme { return theme; },
    onTheme(fn: (t: MorningTheme) => void): () => void {
      themeSubs.add(fn);
      fn(theme);
      return () => { themeSubs.delete(fn); };
    },
    get context(): MorningViewContext { return viewContext; },
    onContext(fn: (c: MorningViewContext) => void): () => void {
      ctxSubs.add(fn);
      fn(viewContext);
      return () => { ctxSubs.delete(fn); };
    },
    get visibility(): MorningViewVisibility { return visibility; },
    onVisibility(fn: (v: MorningViewVisibility) => void): () => void {
      visSubs.add(fn);
      fn(visibility);
      return () => { visSubs.delete(fn); };
    },
  });

  const controller: MorningDevHarnessController = {
    bridge,
    setContext(patch: Partial<MorningViewContext>, bumpRevision = true): MorningViewContext {
      const prevRev = typeof viewContext.contextRevision === "number" ? viewContext.contextRevision : 0;
      const nextRev = patch.contextRevision ?? (bumpRevision ? prevRev + 1 : prevRev);
      viewContext = Object.freeze({ ...viewContext, ...patch, contextRevision: nextRev } as MorningViewContext);
      for (const fn of ctxSubs) { try { fn(viewContext); } catch {} }
      return viewContext;
    },
    setTheme(next: MorningTheme): MorningTheme {
      theme = Object.freeze({ ...theme, ...next });
      applyDevThemeToDocument(theme);
      for (const fn of themeSubs) { try { fn(theme); } catch {} }
      return theme;
    },
    setVisibility(next: MorningViewVisibility): void {
      visibility = next;
      for (const fn of visSubs) { try { fn(visibility); } catch {} }
    },
    emitEvent,
    emitAction(event: MorningViewActionEvent): void {
      for (const fn of actionSubs) { try { fn(event); } catch {} }
    },
    emitDraftInsert(text: string): boolean {
      let handled = false;
      for (const fn of draftSubs) {
        try {
          if (fn(text) !== false) handled = true;
        } catch {}
      }
      return handled;
    },
    getKVSnapshot(): Record<string, MorningKVEntry> {
      const out: Record<string, MorningKVEntry> = {};
      for (const [k, v] of kvStore) out[k] = { ...v };
      return out;
    },
    uninstall(): void {
      themeSubs.clear();
      ctxSubs.clear();
      visSubs.clear();
      eventSubs.clear();
      actionSubs.clear();
      draftSubs.clear();
      uploadSubs.clear();
    },
  };

  return controller;
}

/** Installs the standalone morning-kit + mock window.morning host harness onto window for local Vite HMR or unit tests. */
export function installMorningDevHarness(options: MorningDevHarnessOptions = {}): MorningDevHarnessController {
  const controller = createMockMorningBridge(options);
  applyDevThemeToDocument(controller.bridge.theme);
  if (typeof window !== "undefined") {
    const prevDescriptor = Object.getOwnPropertyDescriptor(window, "morning");
    Object.defineProperty(window, "morning", {
      value: controller.bridge,
      configurable: true,
      writable: true,
      enumerable: true,
    });
    const baseUninstall = controller.uninstall;
    return {
      ...controller,
      uninstall(): void {
        baseUninstall();
        if (prevDescriptor) {
          Object.defineProperty(window, "morning", prevDescriptor);
        } else {
          delete (window as unknown as { morning?: MorningViewBridge }).morning;
        }
      },
    };
  }
  return controller;
}
