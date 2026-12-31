import { useCallback, useSyncExternalStore } from "react";

export const PINNED_FOLDERS_STORAGE_KEY = "morning-library-pinned-folders";
export const LIBRARY_DRAG_MIME = "application/x-morning-library-node";

const PIN_EVENT = "morning:library-pins-changed";

let cachedRaw: string | null | undefined;
let cachedParsed: string[] = [];

export function readPinnedFolders(): string[] {
  try {
    const raw = localStorage.getItem(PINNED_FOLDERS_STORAGE_KEY);
    if (raw === cachedRaw) return cachedParsed;
    cachedRaw = raw;
    if (!raw) {
      cachedParsed = [];
      return cachedParsed;
    }
    const parsed: unknown = JSON.parse(raw);
    cachedParsed = Array.isArray(parsed)
      ? parsed.filter((item): item is string => typeof item === "string" && item.length > 0)
      : [];
    return cachedParsed;
  } catch {
    return [];
  }
}

export function writePinnedFolders(ids: string[]) {
  const unique = [...new Set(ids.filter(Boolean))];
  const raw = JSON.stringify(unique);
  cachedRaw = raw;
  cachedParsed = unique;
  try {
    localStorage.setItem(PINNED_FOLDERS_STORAGE_KEY, raw);
  } catch {
    return;
  }
  if (typeof window !== "undefined") {
    window.dispatchEvent(new Event(PIN_EVENT));
  }
}

function subscribePinnedFolders(callback: () => void) {
  if (typeof window === "undefined") return () => {};
  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === PINNED_FOLDERS_STORAGE_KEY) {
      cachedRaw = undefined;
      callback();
    }
  };
  window.addEventListener(PIN_EVENT, callback);
  window.addEventListener("storage", onStorage);
  return () => {
    window.removeEventListener(PIN_EVENT, callback);
    window.removeEventListener("storage", onStorage);
  };
}

export function usePinnedFolders() {
  const pinnedIDs = useSyncExternalStore(subscribePinnedFolders, readPinnedFolders, () => []);
  const isPinned = useCallback((id: string) => pinnedIDs.includes(id), [pinnedIDs]);
  const togglePin = useCallback((id: string) => {
    const current = readPinnedFolders();
    const next = current.includes(id) ? current.filter((item) => item !== id) : [...current, id];
    writePinnedFolders(next);
  }, []);
  return { pinnedIDs, isPinned, togglePin };
}

export type DraggedLibraryNode = {
  id: string;
  path: string;
  kind: "directory" | "document" | "table" | "dashboard";
  name: string;
  etag?: string;
};

let activeDraggedNode: DraggedLibraryNode | undefined;

export function setDraggedLibraryNode(node: DraggedLibraryNode | undefined) {
  activeDraggedNode = node;
}

export function getDraggedLibraryNode(): DraggedLibraryNode | undefined {
  return activeDraggedNode;
}

export function readDraggedLibraryNode(dataTransfer: DataTransfer | null): DraggedLibraryNode | undefined {
  if (activeDraggedNode) return activeDraggedNode;
  if (!dataTransfer) return undefined;
  try {
    const raw = dataTransfer.getData(LIBRARY_DRAG_MIME);
    if (!raw) return undefined;
    const parsed = JSON.parse(raw) as Partial<DraggedLibraryNode>;
    if (parsed && typeof parsed.id === "string" && typeof parsed.path === "string" && typeof parsed.kind === "string") {
      return parsed as DraggedLibraryNode;
    }
  } catch {
    return undefined;
  }
  return undefined;
}
