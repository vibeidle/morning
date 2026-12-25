const DEFAULT_CONTEXT: MorningViewContext = Object.freeze({ slot: "page", contextRevision: 0 });
const DEFAULT_THEME: MorningTheme = Object.freeze({});
const NOOP_UNSUBSCRIBE = (): void => {};

/** Error thrown when window.morning is unavailable or a bridge call fails with structured metadata. */
export class MorningClientError extends Error implements MorningBridgeError {
  readonly status?: number;
  readonly code?: string;
  readonly data?: unknown;
  readonly current?: unknown;

  constructor(message: string, options?: { status?: number; code?: string; data?: unknown; current?: unknown }) {
    super(message);
    this.name = "MorningClientError";
    this.status = options?.status;
    this.code = options?.code;
    this.data = options?.data;
    this.current = options?.current;
  }
}

/** Returns true when value is an Error carrying Morning bridge metadata. */
export function isMorningBridgeError(value: unknown): value is MorningBridgeError {
  if (!(value instanceof Error)) return false;
  const err = value as Partial<MorningBridgeError>;
  return typeof err.status === "number" || typeof err.code === "string" || err.data !== undefined || err.current !== undefined;
}

/** Returns true when a bridge error represents an upstream Channel or Morning 401 authorization failure. */
export function isMorningUnauthorizedError(value: unknown): boolean {
  if (!value || typeof value !== "object") return false;
  const err = value as Partial<MorningBridgeError>;
  if (err.status === 401) return true;
  if (typeof err.code === "string" && err.code.includes("not_authorized")) return true;
  return (
    typeof err.data === "object" &&
    err.data !== null &&
    "errorCode" in err.data &&
    typeof (err.data as { errorCode?: unknown }).errorCode === "string" &&
    (err.data as { errorCode: string }).errorCode.includes("not_authorized")
  );
}

/** Returns window.morning when running inside a Morning sandboxed view, or undefined outside one. */
export function getMorningBridge(): MorningViewBridge | undefined {
  return typeof window === "undefined" ? undefined : (window as { morning?: MorningViewBridge }).morning;
}

/** Returns window.morning or throws a 503 MorningClientError when the view bridge is unavailable. */
export function requireMorningBridge(override?: MorningViewBridge): MorningViewBridge {
  const bridge = override ?? getMorningBridge();
  if (!bridge) {
    throw new MorningClientError("Morning view bridge is not available.", { status: 503, code: "bridge_unavailable" });
  }
  return bridge;
}

export interface MorningToastHelpers {
  show(payload: MorningToastPayload): Promise<void>;
  info(message: string): Promise<void>;
  success(message: string): Promise<void>;
  error(message: string): Promise<void>;
}

export interface MorningClient extends MorningViewBridge {
  readonly available: boolean;
  onEvents<T = unknown>(handlers: {
    onEvent: (event: MorningViewEvent<T>) => void;
    onResync?: (event: MorningViewEvent) => void;
  }): () => void;
  readonly toast: MorningToastHelpers;
}

function forwardGroup<T extends object>(
  getTarget: () => T,
  methods: readonly (keyof T)[],
  getOptTarget?: () => T | undefined,
  subs: readonly (keyof T)[] = [],
): T {
  const out = {} as Record<PropertyKey, unknown>;
  for (const m of methods) {
    out[m] = (...args: unknown[]) => (getTarget()[m] as (...a: unknown[]) => unknown)(...args);
  }
  if (getOptTarget) {
    for (const s of subs) {
      out[s] = (fn: unknown) => {
        const target = getOptTarget();
        return target ? (target[s] as (cb: unknown) => () => void)(fn) : NOOP_UNSUBSCRIBE;
      };
    }
  }
  return out as T;
}

/** Creates a zero-dependency typed client over window.morning (or an injected bridge getter for tests). */
export function createMorningClient(getBridge: () => MorningViewBridge | undefined = getMorningBridge): MorningClient {
  const resolve = (): MorningViewBridge => requireMorningBridge(getBridge());
  const api = forwardGroup(() => resolve().api, ["get", "post"]);
  const files = forwardGroup(
    () => resolve().files,
    ["url", "get", "choose", "upload", "cancel", "save"],
    () => getBridge()?.files,
    ["onUpload"],
  );
  const ui = forwardGroup(
    () => resolve().ui,
    ["setHeader", "setRoute", "setSubnavOpen", "setHeight", "toast", "copyText", "insertDraft", "invokeAction", "openPage", "askAssistant"],
    () => getBridge()?.ui,
    ["onAction", "onDraftInsert"],
  );
  const kv = forwardGroup(() => resolve().kv, ["get", "list", "set", "patch", "delete"]);
  const table = forwardGroup(() => resolve().table, ["getSchema", "queryWindow", "queryStats", "mutateRows", "openRecord"]);
  const toast: MorningToastHelpers = {
    show: (payload) => ui.toast(payload),
    info: (message) => ui.toast({ kind: "info", message }),
    success: (message) => ui.toast({ kind: "success", message }),
    error: (message) => ui.toast({ kind: "error", message }),
  };

  return {
    ...forwardGroup(
      resolve,
      ["call", "openMessage", "openEntity", "openPage", "openExternal", "publishContext"],
      getBridge,
      ["onContext", "onTheme", "onVisibility", "onEvent", "onDraftInsert"],
    ),
    get available() { return getBridge() !== undefined; },
    get context() { return getBridge()?.context ?? DEFAULT_CONTEXT; },
    get theme() { return getBridge()?.theme ?? DEFAULT_THEME; },
    get visibility() { return getBridge()?.visibility ?? "visible"; },
    has: (capability: MorningViewCapability | (string & {})) => getBridge()?.has(capability) ?? false,
    onEvents: <T = unknown>(handlers: {
      onEvent: (event: MorningViewEvent<T>) => void;
      onResync?: (event: MorningViewEvent) => void;
    }) =>
      getBridge()?.onEvent((event: MorningViewEvent<T>) => {
        if (event.type === "morning.resync") handlers.onResync?.(event);
        else handlers.onEvent(event);
      }) ?? NOOP_UNSUBSCRIBE,
    api,
    files,
    ui,
    kv,
    table,
    toast,
  } as MorningClient;
}

/** Default singleton MorningClient bound to window.morning. */
export const morningClient: MorningClient = createMorningClient();
