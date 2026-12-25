import { filesText } from "@/locales/files";
import { formatMessage } from "@/locales/format-message";
import { useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { toast } from "sonner";
import type { Middleware } from "openapi-fetch";
import { ApiError, client, errorMessage, onUnauthorized, unwrap, type FileItem, type Message, type Principal } from "./api";
import { meKey } from "./auth";
import { BridgeUploadError, chooseUploadFiles, uploadFileBytes, uploadFileHandle, type WebUploadErrorCode, type WebUploadFile } from "./bridge";
import { shellText } from "@/locales/workspace";
import { LocalizedError } from "@/locales/localized-error";
import { liveCopy } from "@/locales/operations-copy";

export const filesKey = ["files"] as const;
export const maxUpload = 2 * 1024 * 1024 * 1024;
export const maxMemoryUpload = 20 * 1024 * 1024;
export type UploadSource = File | WebUploadFile;
export type FileDropHandles = { files?: WebUploadFile[]; error?: WebUploadErrorCode; x: number; y: number };
type Batch = { files: UploadSource[]; next: number; owner: Principal; inFlight?: Promise<void> };
const interrupted = new WeakMap<QueryClient, Batch[]>();

export function useFileDropHandles(handler: (detail: FileDropHandles) => void, enabled = true) {
  const current = useRef(handler);
  current.current = handler;
  useEffect(() => {
    if (!enabled) return;
    const dropped = (event: Event) => {
      const detail = (event as CustomEvent<FileDropHandles>).detail;
      if (detail) current.current(detail);
    };
    window.addEventListener("morning:file-drop-handles", dropped);
    return () => window.removeEventListener("morning:file-drop-handles", dropped);
  }, [enabled]);
}

export function uploadDropError(error: FileDropHandles["error"]) {
  return shellText(error === "folder" ? "DropFolderRefused" : error === "size" ? "DocTooLarge" : "DocUploadFailed");
}

export function browserDropFiles(transfer: DataTransfer): File[] {
  if (window.morningBridge) return [];
  if ([...transfer.items].some(item => item.kind === "file" && item.webkitGetAsEntry?.()?.isDirectory)) {
    throw new LocalizedError(() => shellText("DropFolderRefused"));
  }
  return [...transfer.files];
}

export async function chooseFiles(input: HTMLInputElement | null, accept?: string) {
  try {
    const native = chooseUploadFiles();
    if (native) return await native;
    if (input && accept !== undefined) input.accept = accept;
    input?.click();
  } catch (error) {
    toast.error(error instanceof BridgeUploadError ? liveCopy(() => uploadDropError(error.code)) : liveCopy(() => errorMessage(error)));
  }
  return [];
}

export type ComposerAttachment = {
  localID: string;
  name: string;
  size: number;
  mimeType?: string;
  previewURL?: string;
  status: "uploading" | "ready" | "error";
  progress: number;
  error?: string;
  media?: NonNullable<Message["media"]>[number];
  source?: UploadSource;
};

let attachmentSequence = 0;

function nextAttachmentID() {
  attachmentSequence += 1;
  return `att_${attachmentSequence}`;
}

export function mediaTypeForMime(mimeType?: string): "image" | "voice" | "video" | "file" {
  const normalized = (mimeType ?? "").split(";", 1)[0]?.trim().toLowerCase() ?? "";
  if (normalized.startsWith("image/")) return "image";
  if (normalized.startsWith("audio/")) return "voice";
  if (normalized.startsWith("video/")) return "video";
  return "file";
}

function isImageSource(file: UploadSource): boolean {
  if (file instanceof File && file.type.startsWith("image/")) return true;
  return /\.(png|jpe?g|gif|webp|avif|svg|bmp)$/i.test(file.name);
}

function createPreviewURL(file: UploadSource): string | undefined {
  if (!(file instanceof File) || !isImageSource(file) || typeof URL.createObjectURL !== "function") return undefined;
  try {
    return URL.createObjectURL(file);
  } catch {
    return undefined;
  }
}

function revokePreviewURL(url?: string) {
  if (url && typeof URL.revokeObjectURL === "function") {
    try {
      URL.revokeObjectURL(url);
    } catch {
      return;
    }
  }
}

export function useComposerUploadQueue(enabled: boolean, dropTarget: string) {
  const chooser = useRef<HTMLInputElement>(null);
  const controllers = useRef(new Map<string, AbortController>());
  const previewURLs = useRef(new Set<string>());
  const [items, setItems] = useState<ComposerAttachment[]>([]);

  useEffect(() => {
    const active = controllers.current;
    const urls = previewURLs.current;
    return () => {
      for (const controller of active.values()) controller.abort();
      active.clear();
      for (const url of urls) revokePreviewURL(url);
      urls.clear();
    };
  }, []);

  async function uploadEntry(localID: string, file: UploadSource) {
    const controller = new AbortController();
    controllers.current.set(localID, controller);
    try {
      const result = await uploadFile(file, controller.signal, undefined, (loaded, total) => {
        const progress = total > 0 ? Math.min(99, Math.round((loaded / total) * 100)) : 50;
        setItems(current => current.map(item => (item.localID === localID ? { ...item, progress } : item)));
      });
      if (controller.signal.aborted) return;
      const media: NonNullable<Message["media"]>[number] = {
        url: result.ref,
        name: file.name,
        mimeType: result.mimeType,
        size: result.size,
        type: mediaTypeForMime(result.mimeType || (file instanceof File ? file.type : undefined)),
      };
      setItems(current => current.map(item => (item.localID === localID ? { ...item, status: "ready", progress: 100, mimeType: result.mimeType ?? item.mimeType, size: result.size ?? item.size, media, error: undefined } : item)));
    } catch (error) {
      if (controller.signal.aborted) return;
      const message = errorMessage(error);
      setItems(current => current.map(item => (item.localID === localID ? { ...item, status: "error", error: message } : item)));
      toast.error(liveCopy(() => errorMessage(error)));
    } finally {
      controllers.current.delete(localID);
    }
  }

  async function enqueue(source: () => Promise<UploadSource[]>) {
    if (!enabled) return;
    let files: UploadSource[];
    try {
      files = await source();
    } catch (error) {
      toast.error(liveCopy(() => errorMessage(error)));
      return;
    }
    for (const file of files) {
      const localID = nextAttachmentID();
      const previewURL = createPreviewURL(file);
      if (previewURL) previewURLs.current.add(previewURL);
      const entry: ComposerAttachment = {
        localID,
        name: file.name,
        size: file.size,
        mimeType: file instanceof File ? file.type : undefined,
        previewURL,
        status: "uploading",
        progress: 0,
        source: file,
      };
      setItems(current => [...current, entry]);
      void uploadEntry(localID, file);
    }
  }

  function remove(localID: string) {
    controllers.current.get(localID)?.abort();
    controllers.current.delete(localID);
    setItems(current => {
      const target = current.find(item => item.localID === localID);
      if (target?.previewURL) {
        revokePreviewURL(target.previewURL);
        previewURLs.current.delete(target.previewURL);
      }
      return current.filter(item => item.localID !== localID);
    });
  }

  function retry(localID: string) {
    const target = items.find(item => item.localID === localID);
    if (!target?.source || target.status === "uploading") return;
    setItems(current => current.map(item => (item.localID === localID ? { ...item, status: "uploading", progress: 0, error: undefined } : item)));
    void uploadEntry(localID, target.source);
  }

  function clear() {
    for (const controller of controllers.current.values()) controller.abort();
    controllers.current.clear();
    for (const url of previewURLs.current) revokePreviewURL(url);
    previewURLs.current.clear();
    setItems([]);
  }

  function replaceMedia(media: Message["media"] = []) {
    clear();
    if (!media?.length) return;
    setItems(media.map(entry => ({
      localID: nextAttachmentID(),
      name: entry.name || entry.type || "file",
      size: entry.size ?? 0,
      mimeType: entry.mimeType,
      status: "ready",
      progress: 100,
      media: entry,
    })));
  }

  useFileDropHandles(detail => {
    if (!enabled) return;
    const target = document.elementFromPoint(detail.x, detail.y);
    if (!target?.closest(dropTarget)) return;
    if (detail.error) toast.error(liveCopy(() => uploadDropError(detail.error)));
    else if (detail.files?.length) void enqueue(async () => detail.files!);
  });

  const readyMedia = items.flatMap(item => (item.status === "ready" && item.media ? [item.media] : []));
  const attaching = items.some(item => item.status === "uploading");
  const hasError = items.some(item => item.status === "error");

  return {
    items,
    readyMedia,
    attaching,
    hasError,
    locked: () => controllers.current.size > 0,
    remove,
    retry,
    clear,
    replaceMedia,
    input: {
      ref: chooser,
      onChange(event: React.ChangeEvent<HTMLInputElement>) {
        const files = [...(event.currentTarget.files ?? [])];
        void enqueue(async () => files);
        event.currentTarget.value = "";
      },
    },
    choose: () => void enqueue(() => chooseFiles(chooser.current)),
    paste(event: React.ClipboardEvent) {
      const files = [...(event.clipboardData?.files ?? [])];
      if (!files.length) return;
      event.preventDefault();
      void enqueue(async () => files);
    },
    drop(event: React.DragEvent) {
      if (!event.dataTransfer.types.includes("Files")) return;
      event.preventDefault();
      if (!enabled) return;
      try {
        const files = browserDropFiles(event.dataTransfer);
        if (files.length) void enqueue(async () => files);
      } catch (error) {
        toast.error(liveCopy(() => errorMessage(error)));
      }
    },
  };
}

export function useComposerAttachments(enabled: boolean, setMedia: Dispatch<SetStateAction<Message["media"]>>, dropTarget: string) {
  const chooser = useRef<HTMLInputElement>(null);
  const active = useRef<AbortController | undefined>(undefined);
  const [attaching, setAttaching] = useState(false);
  useEffect(() => () => active.current?.abort(), []);

  async function attach(source: () => Promise<UploadSource[]>) {
    if (!enabled || active.current) return;
    const controller = new AbortController();
    active.current = controller;
    setAttaching(true);
    try {
      for (const file of await source()) {
        controller.signal.throwIfAborted();
        const result = await uploadFile(file, controller.signal);
        if (controller.signal.aborted) return;
        setMedia(current => [...(current ?? []), {
          url: result.ref, name: file.name, mimeType: result.mimeType, size: result.size, type: mediaTypeForMime(result.mimeType || (file instanceof File ? file.type : undefined)),
        }]);
      }
    } catch (error) {
      if (!controller.signal.aborted) toast.error(liveCopy(() => errorMessage(error)));
    } finally {
      active.current = undefined;
      if (!controller.signal.aborted) setAttaching(false);
    }
  }

  useFileDropHandles(detail => {
    if (!enabled) return;
    const target = document.elementFromPoint(detail.x, detail.y);
    if (!target?.closest(dropTarget)) return;
    if (detail.error) toast.error(liveCopy(() => uploadDropError(detail.error)));
    else if (detail.files?.length) void attach(async () => detail.files!);
  });
  return {
    attaching,
    locked: () => !!active.current,
    input: {
      ref: chooser,
      onChange(event: React.ChangeEvent<HTMLInputElement>) {
        const files = [...(event.currentTarget.files ?? [])];
        void attach(async () => files);
        event.currentTarget.value = "";
      },
    },
    choose: () => void attach(() => chooseFiles(chooser.current)),
    paste(event: React.ClipboardEvent) {
      const files = [...(event.clipboardData?.files ?? [])];
      if (!files.length) return;
      event.preventDefault();
      void attach(async () => files);
    },
    drop(event: React.DragEvent) {
      if (!event.dataTransfer.types.includes("Files")) return;
      event.preventDefault();
      if (!enabled) return;
      try {
        const files = browserDropFiles(event.dataTransfer);
        if (files.length) void attach(async () => files);
      } catch (error) {
        toast.error(liveCopy(() => errorMessage(error)));
      }
    },
  };
}

function parseUploadJSON(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

function uploadResponse<T>(response: Response): Promise<T> {
  return response.text().then(text => unwrap<T>(Promise.resolve({
    data: text,
    error: response.ok ? undefined : parseUploadJSON(text),
    response,
  }), source => JSON.parse(source)));
}

export async function uploadFile(file: UploadSource, signal: AbortSignal, middleware?: Middleware[], onProgress?: (loaded: number, total: number) => void, headers?: Record<string, string>) {
  if (file.size > maxUpload) throw new LocalizedError(() => shellText("DocTooLarge"));
  if (window.morningBridge) {
    if (!(file instanceof File)) return uploadFileHandle(file, signal, onProgress ?? (() => {}), headers).then(response => uploadResponse<FileItem>(response));
    if (file.size > maxMemoryUpload) throw new LocalizedError(() => shellText("PasteTooLarge"));
    return uploadFileBytes(file, signal, headers).then(response => uploadResponse<FileItem>(response));
  }
  if (!(file instanceof File)) return Promise.reject(new Error("The desktop bridge is unavailable"));
  const form = new FormData();
  form.append("file", file, file.name);
  return unwrap<FileItem>(client.POST("/api/v1/fileaction/upload", {
    body: { file: file.name }, bodySerializer: () => form, signal, middleware, ...(headers ? { headers } : {}),
  }));
}

export type UploadQueueState = {
  completed: number;
  total: number;
  currentName: string;
  loaded?: number;
  totalBytes?: number;
};

export function useFileUpload() {
  const queryClient = useQueryClient();
  const active = useRef(new Map<AbortController, Batch>());
  const [progress, setProgress] = useState<{ name: string; loaded: number; total: number }>();
  const [queue, setQueue] = useState<UploadQueueState>();
  const mutation = useMutation({
    mutationFn: async (batch: Batch) => {
      if (batch.files.some(file => file.size > maxUpload)) throw new LocalizedError(() => shellText("DocTooLarge"));
      const controller = new AbortController();
      const uploads = active.current;
      uploads.set(controller, batch);
      try {
        if (batch.inFlight) await batch.inFlight;
        while (uploads.has(controller) && batch.next < batch.files.length) {
          const file = batch.files[batch.next];
          setQueue({ completed: batch.next, total: batch.files.length, currentName: file.name, totalBytes: file.size || undefined });
          batch.inFlight = uploadFile(file, controller.signal, [{ onResponse: ({ response }) => {
            if (response.status === 401 && !uploads.has(controller)) throw new ApiError(401, response.statusText);
          } }], (loaded, total) => {
            setProgress({ name: file.name, loaded, total });
            setQueue({ completed: batch.next, total: batch.files.length, currentName: file.name, loaded, totalBytes: total });
          }).then(() => {
            batch.next++;
            setQueue({ completed: batch.next, total: batch.files.length, currentName: file.name });
          }, error => {
            if (!(error instanceof ApiError && error.status === 401)) throw error;
          });
          await batch.inFlight;
        }
        if (!uploads.has(controller)) return;
        setProgress(undefined);
        setQueue(undefined);
        toast.success(liveCopy(() => formatMessage(filesText.uploadedCount, { count: batch.files.length })));
        await queryClient.invalidateQueries({ queryKey: filesKey });
      } catch (error) {
        if (uploads.has(controller)) throw error;
      } finally {
        uploads.delete(controller);
        setProgress(undefined);
        setQueue(undefined);
      }
    },
    onError: error => toast.error(liveCopy(() => errorMessage(error))),
  });
  const { mutate } = mutation;
  useEffect(() => {
    const uploads = active.current;
    const unsubscribe = onUnauthorized(() => {
      if (!uploads.size) return;
      interrupted.set(queryClient, [...(interrupted.get(queryClient) ?? []), ...uploads.values()]);
      uploads.clear();
    });
    const owner = queryClient.getQueryData<Principal>(meKey);
    const batches = interrupted.get(queryClient) ?? [];
    interrupted.delete(queryClient);
    for (const batch of batches) {
      if (owner?.kind === batch.owner.kind && owner.apiKeyID === batch.owner.apiKeyID) mutate(batch);
    }
    return () => {
      unsubscribe();
      for (const controller of uploads.keys()) controller.abort();
      uploads.clear();
    };
  }, [queryClient, mutate]);
  return {
    isPending: mutation.isPending,
    progress,
    queue,
    cancel() {
      for (const controller of active.current.keys()) {
        active.current.delete(controller);
        controller.abort();
      }
      setProgress(undefined);
      setQueue(undefined);
    },
    upload(files: UploadSource[]) {
      const owner = queryClient.getQueryData<Principal>(meKey);
      if (owner && files.length) mutate({ files, next: 0, owner });
    },
  };
}
