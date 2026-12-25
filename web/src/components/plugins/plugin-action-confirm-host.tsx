import { useEffect, useState } from "react";
import { ConfirmDialog } from "@/components/ui/dialog";
import {
  setPluginActionConfirmHandler,
  type PluginActionConfirmRequest,
} from "@/lib/view-bridge/confirm";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { useLocale } from "@/locales/runtime";

interface PendingConfirmEntry {
  id: number;
  request: PluginActionConfirmRequest;
  resolve: (confirmed: boolean) => void;
  cleanupAbort?: () => void;
}

let nextConfirmID = 1;

/**
 * PluginActionConfirmHost renders a native host ConfirmDialog for high-impact plugin view actions
 * (sending messages via POST /messages and bulk/filter table row deletions) without ever reusing runWithActivation.
 */
export function PluginActionConfirmHost() {
  useLocale();
  const [queue, setQueue] = useState<PendingConfirmEntry[]>([]);

  useEffect(() => {
    return setPluginActionConfirmHandler((request, signal) => {
      if (signal?.aborted) return Promise.resolve(false);
      return new Promise<boolean>((resolve) => {
        const id = nextConfirmID++;
        let settled = false;
        const finish = (confirmed: boolean) => {
          if (settled) return;
          settled = true;
          resolve(confirmed);
        };
        const entry: PendingConfirmEntry = { id, request, resolve: finish };
        if (signal) {
          const onAbort = () => {
            setQueue((prev) => prev.filter((item) => item.id !== id));
            finish(false);
          };
          signal.addEventListener("abort", onAbort, { once: true });
          entry.cleanupAbort = () => signal.removeEventListener("abort", onAbort);
        }
        setQueue((prev) => [...prev, entry]);
      });
    });
  }, []);

  const current = queue[0];
  if (!current) return null;

  const settleCurrent = (confirmed: boolean) => {
    current.cleanupAbort?.();
    setQueue((prev) => prev.filter((item) => item.id !== current.id));
    current.resolve(confirmed);
  };

  const req = current.request;
  if (req.kind === "send_message") {
    return (
      <ConfirmDialog
        open
        onOpenChange={(open) => {
          if (!open) settleCurrent(false);
        }}
        title={pt("ConfirmSendMessageTitle")}
        confirmLabel={pt("ConfirmSendMessageButton")}
        destructive={false}
        onConfirm={() => {
          settleCurrent(true);
        }}
        description={
          <span className="block space-y-2">
            <span className="block">
              {formatMessage(pt("ConfirmSendMessageTarget"), {
                plugin: req.pluginName,
                channel: req.channelID,
              })}
            </span>
            {req.sessionID && (
              <span data-plugin-confirm-session="" className="block font-mono text-xs text-foreground">
                {formatMessage(pt("ConfirmSendMessageSession"), { session: req.sessionID })}
              </span>
            )}
            <span
              data-plugin-confirm-message-text=""
              className="block max-h-40 overflow-auto rounded-control border border-border-subtle bg-muted px-2.5 py-2 text-xs whitespace-pre-wrap break-words text-foreground"
            >
              {req.text || "(empty)"}
            </span>
          </span>
        }
      />
    );
  }

  return (
    <ConfirmDialog
      open
      onOpenChange={(open) => {
        if (!open) settleCurrent(false);
      }}
      title={pt("ConfirmBulkDeleteTitle")}
      confirmLabel={pt("ConfirmBulkDeleteButton")}
      destructive
      onConfirm={() => {
        settleCurrent(true);
      }}
      description={
        <span className="block space-y-2" data-plugin-confirm-delete-summary="">
          <span className="block">
            {req.rowCount !== undefined && req.rowCount > 1
              ? formatMessage(pt("ConfirmBulkDeleteCount"), {
                  plugin: req.pluginName,
                  count: req.rowCount,
                  table: req.tableID,
                })
              : formatMessage(pt("ConfirmBulkDeleteFilter"), {
                  plugin: req.pluginName,
                  table: req.tableID,
                })}
          </span>
          {req.filterSummary && (
            <span className="block max-h-32 overflow-auto rounded-control border border-border-subtle bg-muted px-2.5 py-2 font-mono text-xs break-all text-foreground">
              {formatMessage(pt("ConfirmBulkDeleteFilterLabel"), { filter: req.filterSummary })}
            </span>
          )}
        </span>
      }
    />
  );
}
