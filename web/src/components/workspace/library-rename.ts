import { useContext, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { errorMessage } from "@/lib/api";
import { basename, libraryName, moveWorkspaceNode, observedNode, parentPath, readNode, validBasename, type Problem, type Receipt, type WorkspaceNode } from "@/lib/workspace";
import { workspaceKeys } from "@/lib/workspace-listing";
import { tableKeys } from "@/components/table/window";
import { shellText } from "@/locales/workspace";
import { useWorkspaceWrite, WorkspacePending, type WorkspaceWriteRegistry } from "./write";

type RenameResult = { node: WorkspaceNode; error?: string };
type WriteResult = { receipt?: Receipt; problem?: Problem };

export function focusRenameInputAfterMenuClose(
  inputRef: { current: HTMLInputElement | null },
  pendingRef: { current: string | undefined },
  itemID: string,
) {
  const focusInput = () => {
    const input = inputRef.current;
    if (input) {
      input.focus();
      input.select();
    }
    if (pendingRef.current === itemID) {
      pendingRef.current = undefined;
    }
  };
  focusInput();
  if (document.activeElement !== inputRef.current) {
    pendingRef.current = itemID;
    requestAnimationFrame(focusInput);
  }
}

export function useLibraryRename(registry?: WorkspaceWriteRegistry) {
  const cache = useQueryClient();
  const inherited = useContext(WorkspacePending);
  const pending = registry ?? inherited;
  const settle = useRef<(result: WriteResult) => void>(undefined);
  const [saving, setSaving] = useState(false);
  const active = useRef(false);
  const write = useWorkspaceWrite((receipt, problem) => settle.current?.({ receipt, problem }), pending);
  const commit = async (build: (id: string) => () => Promise<Receipt>) => {
    if (pending.blocked()) throw new Error(shellText("WriteFailed"));
    const { receipt, problem } = await new Promise<WriteResult>(resolve => {
      settle.current = resolve;
      void write.begin(build);
    });
    settle.current = undefined;
    write.dismiss();
    if (receipt?.status !== "committed") {
      const err = new Error(problem?.code === "key_conflict" ? shellText("NameTaken") : problem?.message || shellText("WriteFailed"));
      throw Object.assign(err, { code: problem?.code });
    }
    return receipt;
  };

  const rename = async (node: WorkspaceNode, value: string): Promise<RenameResult> => {
    if (!node.id || !node.path || active.current || write.blocked) return { node, error: shellText("WriteFailed") };
    const input = value.trim();
    const label = libraryName({ kind: node.kind, path: input });
    if (!validBasename(input) || !validBasename(label)) return { node, error: shellText("InvalidName") };
    const filename = label;
    const move = basename(node.path) !== filename;
    if (!move) return { node };

    active.current = true;
    setSaving(true);
    let admitted = node;
    let refresh = false;
    try {
      const current = await observedNode(node);
      if (!current.etag) throw new Error(shellText("ReadMismatch"));
      if (node.etag && move && current.etag !== node.etag) {
        refresh = true;
        return { node: current, error: shellText("ChangedWhileConfirming") };
      }
      admitted = current;
      if (move) {
        const directory = parentPath(node.path);
        const parent = await readNode({ path: directory });
        refresh = true;
        const receipt = await commit(id => moveWorkspaceNode(current, parent, filename, id));
        if (node.kind === "table") {
          const item = receipt.items?.find(item => item.action === "move" && item.status === "applied" && item.nodeID === node.id && item.path === current.path);
          if (!item?.etag) throw new Error(shellText("ReadMismatch"));
          admitted = { ...current, id: item.nodeID, path: `${directory === "/" ? "" : directory}/${filename}`, etag: item.etag };
        }
      }
      return { node: admitted };
    } catch (reason) {
      const code = reason && typeof reason === "object" && "code" in reason ? String((reason as { code?: unknown }).code) : "";
      if (move && (code === "etag_conflict" || code === "path_conflict")) {
        try {
          const latest = await readNode({ nodeID: node.id });
          if (latest.id === node.id && latest.kind === node.kind && latest.path && latest.etag && parentPath(latest.path) === parentPath(node.path)) {
            admitted = latest;
          }
        } catch { }
      }
      return { node: admitted, error: errorMessage(reason) };
    } finally {
      if (refresh) await Promise.all([
        cache.invalidateQueries({ queryKey: workspaceKeys.nodePrefix() }),
        cache.invalidateQueries({ queryKey: workspaceKeys.nodesPrefix() }),
        cache.invalidateQueries({ queryKey: workspaceKeys.childrenPath(parentPath(node.path)) }),
        ...(node.kind === "table" ? [cache.invalidateQueries({ queryKey: tableKeys.table(node.id), exact: true })] : []),
      ]);
      active.current = false;
      setSaving(false);
    }
  };
  return { rename, saving, busy: () => active.current, write };
}
