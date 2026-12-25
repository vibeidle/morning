export type PluginActionConfirmRequest =
  | {
      kind: "send_message";
      pluginName: string;
      channelID: string;
      sessionID?: string;
      text: string;
    }
  | {
      kind: "bulk_delete_rows";
      pluginName: string;
      tableID: string;
      rowCount?: number;
      filterSummary?: string;
    };

export type PluginActionConfirmHandler = (
  request: PluginActionConfirmRequest,
  signal?: AbortSignal,
) => Promise<boolean>;

let activeHandler: PluginActionConfirmHandler | null = null;

/** Registers the native host confirmation handler (mounted by PluginActionConfirmHost or tests). */
export function setPluginActionConfirmHandler(handler: PluginActionConfirmHandler | null): () => void {
  activeHandler = handler;
  return () => {
    if (activeHandler === handler) {
      activeHandler = null;
    }
  };
}

/**
 * Requests explicit native host UI confirmation for high-impact plugin actions
 * (sending messages or bulk-deleting table rows). Fails closed when no host handler is mounted
 * and never reuses runWithActivation.
 */
export async function requestPluginActionConfirm(
  request: PluginActionConfirmRequest,
  signal?: AbortSignal,
): Promise<boolean> {
  if (signal?.aborted) return false;
  const handler = activeHandler;
  if (!handler) return false;
  return handler(request, signal);
}
