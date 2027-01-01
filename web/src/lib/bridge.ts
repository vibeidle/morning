type BridgeFrame = { status: number; statusText: string; headers: Record<string, string>; data?: string; error?: string; done?: boolean };
type UploadFrame = { progress: number; total: number; response?: BridgeResponse };
export type BridgeResponse = { status: number; statusText: string; headers: Record<string, string>; body: string };
export type WebSaveResult = {
  name?: string;
  path?: string;
  status?: number;
  statusText?: string;
  requestID?: string;
  body?: string;
};
export type WebUploadFile = { handle: string; name: string; size: number };
export type WebUploadErrorCode = "folder" | "size" | "file" | "app_moved";
export type WebUploadSelection = { files?: WebUploadFile[]; error?: WebUploadErrorCode };

export class BridgeUploadError extends Error {
  readonly code: WebUploadErrorCode;
  constructor(code: WebUploadErrorCode) {
    super(code);
    this.name = "BridgeUploadError";
    this.code = code;
  }
}

type MorningBridge = {
  version: number;
  localAdministrator: boolean;
  request: (method: string, path: string, headers: Record<string, string>, body: string, signal?: AbortSignal) => Promise<{ status: number; statusText: string; headers: Record<string, string>; body: string }>;
  stream: (path: string, headers: Record<string, string>, body: string, channel: unknown) => Promise<void>;
  events: (channel: unknown) => Promise<void>;
  chooseFiles?: (signal?: AbortSignal) => Promise<WebUploadSelection>;
  uploadFile?: (handle: string, channel: unknown, view?: string, viewScope?: string) => Promise<void>;
  uploadBytes?: (name: string, contentType: string, body: string, signal?: AbortSignal, view?: string, viewScope?: string) => Promise<BridgeResponse>;
  saveChannelFile?: (
    channelID: string,
    ref: string,
    sha256: string,
    name: string,
    view: string,
    signal?: AbortSignal,
    viewScope?: string,
  ) => Promise<WebSaveResult>;
  openExternal?: (url: string) => Promise<void>;
  channel: <T>(onMessage?: (value: T) => void) => { close: () => void; [Symbol.asyncIterator]: () => AsyncIterator<T> };
};

declare global {
  interface Window { morningBridge?: MorningBridge; mygo?: unknown; __morningCheckLeave?: () => Promise<boolean> }
}

export function hasLocalAdministrator(): boolean {
  return window.morningBridge?.localAdministrator === true;
}

type NativeBridge = { call?: (method: string, ...args: unknown[]) => Promise<unknown> };

function nativeBridge(): NativeBridge | undefined {
  return window.mygo as NativeBridge | undefined;
}

export function browserAddress(): Promise<{ address: string; error: string }> | undefined {
  const native = nativeBridge();
  return native?.call?.("WebBridge.BrowserAddress") as Promise<{ address: string; error: string }> | undefined;
}

export function copyBrowserAddress(address: string): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.CopyBrowserAddress", address);
}

export function openBrowserAddress(address: string): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.OpenBrowserAddress", address);
}

export function openAPIDocs(): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.OpenAPIDocs");
}

export function openLogFolder(): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.OpenLogs");
}

export function desktopTheme(): Promise<string> | undefined {
  return nativeBridge()?.call?.("WebBridge.Theme") as Promise<string> | undefined;
}

export function setDesktopTheme(mode: "system" | "light" | "dark"): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.SetTheme", mode);
}

export function testDesktopNotification(title: string, body: string, silent: boolean): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.TestNotification", title, body, silent);
}

export type DesktopUpdateStatus =
  | "idle"
  | "checking"
  | "up_to_date"
  | "installing"
  | "ready_to_restart"
  | "unsupported"
  | "error";

export type DesktopUpdateState = {
  status: DesktopUpdateStatus;
  currentVersion: string;
  latestVersion?: string;
  checkedAt?: string;
  error?: string;
  supported: boolean;
  canRestart: boolean;
};

export function desktopUpdateState(): Promise<DesktopUpdateState> | undefined {
  return nativeBridge()?.call?.("WebBridge.UpdateState") as Promise<DesktopUpdateState> | undefined;
}

export function checkDesktopUpdate(): Promise<DesktopUpdateState> | undefined {
  return nativeBridge()?.call?.("WebBridge.CheckUpdate") as Promise<DesktopUpdateState> | undefined;
}

export function restartDesktopToUpdate(): Promise<unknown> | undefined {
  return nativeBridge()?.call?.("WebBridge.RestartToUpdate");
}

export function showDownloadedItem(path: string): Promise<unknown> {
  const native = window.mygo as { call?: (method: string, ...args: unknown[]) => Promise<unknown> } | undefined;
  if (!native?.call) return Promise.reject(new Error("The desktop bridge is unavailable"));
  return native.call("WebBridge.ShowItemInFolder", path);
}

function notifyBridgeReady(): void {
  const readyBridge = window.mygo as { call?: (method: string) => Promise<unknown> } | undefined;
  if (window.morningBridge && readyBridge?.call) void readyBridge.call("WebBridge.Ready").catch(() => {});
}

notifyBridgeReady();
window.addEventListener("pageshow", (event) => {
  if (event.persisted) notifyBridgeReady();
});

export const bridgeMismatch = "This app window needs a newer bridge. Restart morning to update it.";

function bridge(): MorningBridge | undefined {
  const value = window.morningBridge;
  if (!value) {
    if (window.mygo) throw new Error(bridgeMismatch);
    return undefined;
  }
  if (value.version !== 1) throw new Error(bridgeMismatch);
  return value;
}

function decode(value: string): Uint8Array {
  return Uint8Array.from(atob(value), (character) => character.charCodeAt(0));
}

function encode(value: ArrayBuffer): string {
  const bytes = new Uint8Array(value);
  let binary = "";
  for (let start = 0; start < bytes.length; start += 0x8000) binary += String.fromCharCode(...bytes.subarray(start, start + 0x8000));
  return btoa(binary);
}

const responseHeaders = (values: Record<string, string>) => new Headers(values);

export function chooseUploadFiles(signal?: AbortSignal): Promise<WebUploadFile[]> | undefined {
  const native = bridge();
  if (!native?.chooseFiles) return undefined;
  const pending = signal ? native.chooseFiles(signal) : native.chooseFiles();
  return pending.then((result) => {
    if (result.error) throw new BridgeUploadError(result.error);
    return result.files ?? [];
  });
}

export function bridgeSaveChannelFile(
  channelID: string,
  ref: string,
  sha256: string,
  name: string,
  view: string,
  signal?: AbortSignal,
  viewScope?: string,
): Promise<WebSaveResult> | undefined {
  const native = bridge();
  if (!native?.saveChannelFile) return undefined;
  return viewScope !== undefined
    ? native.saveChannelFile(channelID, ref, sha256, name, view, signal, viewScope)
    : native.saveChannelFile(channelID, ref, sha256, name, view, signal);
}

export function bridgeOpenExternal(url: string): Promise<void> | undefined {
  const native = bridge();
  if (!native?.openExternal) return undefined;
  return native.openExternal(url);
}

function decodeResponse(reply: BridgeResponse): Response {
  return new Response(reply.status === 204 || reply.status === 304 ? null : decode(reply.body).buffer as ArrayBuffer, {
    status: reply.status,
    statusText: reply.statusText,
    headers: responseHeaders(reply.headers),
  });
}

export async function uploadFileHandle(
  file: WebUploadFile,
  signal: AbortSignal,
  progress: (loaded: number, total: number) => void,
  headers?: Record<string, string>,
): Promise<Response> {
  const native = bridge();
  if (!native?.uploadFile) throw new Error("The desktop bridge is unavailable");
  signal.throwIfAborted();
  const channel = native.channel<UploadFrame>();
  const abort = () => channel.close();
  signal.addEventListener("abort", abort, { once: true });
  const view = headers?.["X-Morning-View"] ?? "";
  const viewScope = headers?.["X-Morning-View-Scope"] ?? "";
  const pending = view || viewScope
    ? native.uploadFile(file.handle, channel, view, viewScope)
    : native.uploadFile(file.handle, channel);
  void pending.catch(() => channel.close());
  try {
    for await (const frame of channel) {
      progress(frame.progress, frame.total);
      if (frame.response) {
        await pending;
        signal.throwIfAborted();
        return decodeResponse(frame.response);
      }
    }
    await pending;
    signal.throwIfAborted();
    throw new Error("The bridge closed before the upload response arrived");
  } finally {
    signal.removeEventListener("abort", abort);
    channel.close();
  }
}

export async function uploadFileBytes(file: File, signal: AbortSignal, headers?: Record<string, string>): Promise<Response> {
  const native = bridge();
  if (!native?.uploadBytes) throw new Error("The desktop bridge is unavailable");
  if (file.size > 20 * 1024 * 1024) throw new Error("This item is too large to paste. Attach it as a file instead.");
  signal.throwIfAborted();
  const body = encode(await file.arrayBuffer());
  signal.throwIfAborted();
  const view = headers?.["X-Morning-View"] ?? "";
  const viewScope = headers?.["X-Morning-View-Scope"] ?? "";
  const contentType = file.type || "application/octet-stream";
  const reply = view || viewScope
    ? await native.uploadBytes(file.name, contentType, body, signal, view, viewScope)
    : await native.uploadBytes(file.name, contentType, body, signal);
  return decodeResponse(reply);
}

function streamsChat(request: Request, body: string): boolean {
  if (request.method !== "POST" || new URL(request.url).pathname !== "/api/v1/chat/messages") return false;
  try {
    return JSON.parse(new TextDecoder().decode(decode(body))).stream === true;
  } catch {
    return false;
  }
}

async function bridgeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const native = bridge();
  if (!native) throw new Error("The bridge is unavailable");
  const request = input instanceof Request
    ? new Request(input, init)
    : new Request(new URL(typeof input === "string" ? input : input.href, window.location.href), init);
  const url = new URL(request.url);
  const path = url.pathname + url.search;
  const requestBody = request.method === "GET" || request.method === "HEAD" ? "" : encode(await request.arrayBuffer());
  if (streamsChat(request, requestBody)) {
    request.signal.throwIfAborted();
    const channel = native.channel<BridgeFrame>();
    const abort = () => { channel.close(); };
    request.signal.addEventListener("abort", abort, { once: true });
    const iterator = channel[Symbol.asyncIterator]();
    const pending = native.stream(path, Object.fromEntries(request.headers), requestBody, channel);
    void pending.catch(() => { if (!request.signal.aborted) channel.close(); });
    const first = await iterator.next();
    if (first.done) throw new Error("The bridge closed before the chat response arrived");
    const initial = first.value;
    let nextFrame: BridgeFrame | undefined = initial;
    const stream = new ReadableStream<Uint8Array>({
      async pull(target) {
        for (;;) {
          const next = nextFrame ? { done: false as const, value: nextFrame } : await iterator.next();
          nextFrame = undefined;
          if (next.done) { target.close(); return; }
          const frame = next.value;
          if (frame.error) { target.error(new Error(frame.error)); return; }
          if (frame.data) { target.enqueue(decode(frame.data)); return; }
          if (frame.done) { target.close(); return; }
        }
      },
      cancel() { abort(); },
    });
    void pending.then(
      () => request.signal.removeEventListener("abort", abort),
      () => request.signal.removeEventListener("abort", abort),
    );
    return new Response(stream, { status: initial.status, statusText: initial.statusText, headers: responseHeaders(initial.headers) });
  }
  const response = await native.request(request.method, path, Object.fromEntries(request.headers), requestBody, request.signal);
  return new Response(response.status === 204 || response.status === 304 ? null : decode(response.body).buffer as ArrayBuffer, {
    status: response.status,
    statusText: response.statusText,
    headers: responseHeaders(response.headers),
  });
}

export function webFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  return window.morningBridge || window.mygo ? bridgeFetch(input, init) : fetch(input, init);
}

export function makeClientFetch(browserFetch: typeof fetch): typeof fetch {
  return window.morningBridge || window.mygo ? bridgeFetch : browserFetch;
}

export function bridgeEvents(onMessage: (value: string) => void): (() => void) | undefined {
  const native = bridge();
  if (!native) return undefined;
  const channel = native.channel<string>(onMessage);
  void native.events(channel).catch(() => {});
  return () => channel.close();
}
