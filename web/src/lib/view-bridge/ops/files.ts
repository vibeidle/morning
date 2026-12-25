import { ApiError, client, errorFrom, isPlainObject } from "../../api";
import { bridgeSaveChannelFile, BridgeUploadError, chooseUploadFiles } from "../../bridge";
import { uploadDropError, type UploadSource } from "../../file-upload";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { runWithActivation } from "../activation";
import { viewIdentityHeaderValue, type BridgeOpHandler, type LoadedViewInstance, type PluginViewContext } from "../types";
import { FORBIDDEN_IDENTITY_KEYS, isBlobLike, resolveTargetChannelID, sanitizeFileName, validateObjectShape } from "../validators";

function resolveChannelAsset(rawRef: string, loaded: LoadedViewInstance): { ref: string; sha256?: string } {
  if (loaded.target.kind !== "channel") throw new Error(pt("UnsupportedOpError"));
  const assets = loaded.target.assets;
  if (assets && Object.prototype.hasOwnProperty.call(assets, rawRef) && assets[rawRef]?.ref?.startsWith("media://")) {
    return { ref: assets[rawRef].ref, sha256: assets[rawRef].sha256 };
  }
  if (!rawRef.startsWith("media://")) throw new Error(pt("InvalidFileRefError"));
  if (loaded.target.documentRef === rawRef) return { ref: rawRef, sha256: loaded.target.entrySHA256 || loaded.sha };
  if (assets) {
    for (const a of Object.values(assets)) if (a?.ref === rawRef) return { ref: rawRef, sha256: a.sha256 };
  }
  return { ref: rawRef };
}

function resolveFileTarget(rawRef: string, instance: LoadedViewInstance, rawOptions?: unknown, context?: PluginViewContext) {
  if (instance.target.kind === "channel") {
    validateObjectShape(rawOptions, { typeError: "File options must be a plain object.", allowedKeys: [], forbiddenKeys: FORBIDDEN_IDENTITY_KEYS });
    const resolved = resolveChannelAsset(rawRef, instance);
    return { channelID: instance.target.channelID, ref: resolved.ref, sha256: resolved.sha256, view: viewIdentityHeaderValue(instance.target) };
  }
  const opts = validateObjectShape(rawOptions, { typeError: "File options must be a plain object.", allowedKeys: [], allowChannelID: true });
  if (!rawRef.startsWith("media://")) throw new Error(pt("InvalidFileRefError"));
  return { channelID: resolveTargetChannelID(instance.target, opts?.channelID, context ?? { slot: "page" }), ref: rawRef, sha256: undefined, view: viewIdentityHeaderValue(instance.target) };
}

async function channelFileError(response: Response, payload: unknown): Promise<ApiError> {
  if (payload instanceof Blob) {
    try { return errorFrom(response, JSON.parse(await payload.text()) as unknown); }
    catch { return new ApiError(response.status, response.statusText || `HTTP ${response.status}`, response.headers.get("X-Reqid") ?? ""); }
  }
  return errorFrom(response, payload);
}

async function fetchChannelFile(rawRef: string, instance: LoadedViewInstance, headers: Record<string, string>, rawOptions?: unknown, context?: PluginViewContext): Promise<Blob> {
  const { channelID, ref, sha256 } = resolveFileTarget(rawRef, instance, rawOptions, context);
  const { data: blob, error, response } = await client.GET("/api/v1/views/channel/{channelID}/file", {
    params: { path: { channelID }, query: sha256 ? { ref, sha256 } : { ref } },
    headers,
    parseAs: "blob",
  });
  if (!response.ok) throw await channelFileError(response, error);
  return blob instanceof Blob ? blob : new Blob([blob ?? ""]);
}

function triggerDownload(blob: Blob, name: string): void {
  if (typeof URL.createObjectURL !== "function") throw new Error("Downloads are unavailable.");
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url; a.download = sanitizeFileName(name); a.style.display = "none";
  document.body.appendChild(a);
  try { a.click(); } finally { document.body.removeChild(a); window.setTimeout(() => URL.revokeObjectURL(url), 1000); }
}

function pickBrowserFiles(accept?: string, multiple = true): Promise<File[]> {
  return new Promise((resolve) => {
    const input = document.createElement("input");
    input.type = "file"; input.multiple = multiple; if (accept) input.accept = accept; input.style.display = "none";
    let settled = false;
    const finish = (files: File[]) => { if (!settled) { settled = true; input.remove(); resolve(files); } };
    input.addEventListener("change", () => finish(Array.from(input.files ?? [])), { once: true });
    input.addEventListener("cancel", () => finish([]), { once: true });
    document.body.appendChild(input);
    input.click();
  });
}

export const filesOp: BridgeOpHandler = async (data, ctx) => {
  const action = typeof data.action === "string" ? data.action : "";
  const live = ctx.live(), headers = ctx.viewHeaders();

  if (action === "get") {
    if (typeof data.ref !== "string") throw new Error(pt("InvalidFileRefError"));
    return fetchChannelFile(data.ref, ctx.instance, headers, data.options, live.context);
  }
  if (action === "choose") {
    if (ctx.instance.target.kind === "channel" && !live.context.canWrite) throw new Error("This Channel is read-only.");
    if (data.options !== undefined && !isPlainObject(data.options)) throw new Error("File chooser options must be a plain object.");
    const opts = data.options as { accept?: unknown; multiple?: unknown } | undefined;
    const accept = typeof opts?.accept === "string" ? opts.accept : undefined;
    const multiple = typeof opts?.multiple === "boolean" ? opts.multiple : true;
    let selected: UploadSource[];
    try { const native = chooseUploadFiles(); selected = native ? await native : await pickBrowserFiles(accept, multiple); }
    catch (err) { if (err instanceof BridgeUploadError) throw new Error(uploadDropError(err.code)); throw err; }
    return (multiple ? selected : selected.slice(0, 1)).map((f) => ctx.startUpload(f, "choose", headers));
  }
  if (action === "upload") {
    if (ctx.instance.target.kind === "channel" && !live.context.canWrite) throw new Error("This Channel is read-only.");
    if (!isBlobLike(data.blob)) throw new Error("Upload requires a Blob or File.");
    const opts = validateObjectShape(data.options, { typeError: "Upload options must be a plain object.", allowedKeys: ["name"], allowChannelID: ctx.instance.target.kind === "plugin" });
    const rawName = typeof opts?.name === "string" && opts.name.trim() ? opts.name : (data.blob instanceof File && data.blob.name ? data.blob.name : "attachment");
    const name = sanitizeFileName(rawName);
    const file = data.blob instanceof File && data.blob.name === name ? data.blob : new File([data.blob], name, { type: data.blob.type || "application/octet-stream" });
    return ctx.startUpload(file, "upload", headers);
  }
  if (action === "cancel") {
    if (typeof data.uploadID !== "string" || !data.uploadID) throw new Error("Missing uploadID.");
    ctx.cancelUpload(data.uploadID);
    return {};
  }
  if (action === "save") {
    const opts = validateObjectShape(data.options, { required: true, typeError: "Save options must be a plain object.", allowChannelID: ctx.instance.target.kind === "plugin" })!;
    const rawName = typeof opts.name === "string" ? opts.name : "";
    if (!rawName.trim()) throw new Error("File name is required.");
    const hasRef = typeof opts.ref === "string" && opts.ref.length > 0, hasBlob = isBlobLike(opts.blob);
    if (hasRef === hasBlob) throw new Error("Specify exactly one of ref or blob.");
    const saveOpts = ctx.instance.target.kind === "plugin" && opts.channelID !== undefined ? { channelID: opts.channelID } : undefined;
    const target = hasRef ? resolveFileTarget(opts.ref as string, ctx.instance, saveOpts, live.context) : undefined;
    const safeName = sanitizeFileName(rawName);
    return runWithActivation(ctx, formatMessage(pt("ViewWantsSaveFile"), { name: safeName }), pt("ViewActionSave"), async () => {
      if (!target) { triggerDownload(opts.blob as Blob, rawName); return {}; }
      const native = bridgeSaveChannelFile(
        target.channelID,
        target.ref,
        target.sha256 ?? "",
        safeName,
        headers["X-Morning-View"] ?? "",
        undefined,
        headers["X-Morning-View-Scope"],
      );
      if (native) {
        const res = await native;
        if (res.status) {
          let parsed: unknown;
          if (res.body) { try { parsed = JSON.parse(res.body); } catch { parsed = undefined; } }
          const resp = new Response(res.status === 204 || res.status === 304 ? null : (res.body ?? ""), { status: res.status, statusText: res.statusText ?? "", ...(res.requestID ? { headers: { "X-Reqid": res.requestID } } : {}) });
          throw await channelFileError(resp, parsed);
        }
        return {};
      }
      triggerDownload(await fetchChannelFile(opts.ref as string, ctx.instance, headers, saveOpts, live.context), rawName);
      return {};
    });
  }
  throw new Error(pt("UnsupportedOpError"));
};
