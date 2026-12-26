import { useQueryClient } from "@tanstack/react-query";
import { AlertTriangle } from "lucide-react";
import { AlertDialog as AlertPrimitive } from "radix-ui";
import { useEffect, useState } from "react";
import { Button } from "@/components/ui/button";
import { DialogFooter } from "@/components/ui/dialog";
import { Badge } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type MCPBindingReference,
  type MCPServer,
  type MCPServerDeleteConflict,
} from "@/lib/api";
import { automationKeys } from "@/lib/automations";
import { botKeys } from "@/lib/bots";
import { extractMCPDeleteConflict, mcpKeys } from "@/lib/mcp";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

function referenceScopeSummary(ref: MCPBindingReference): string {
  if (ref.allTools) return mcpText.detailRefAllTools;
  const count = ref.tools?.length ?? 0;
  return formatMessage(mcpText.detailRefSelectedTools, { count });
}

export interface DeleteMCPServerDialogProps {
  server: Pick<MCPServer, "id" | "name"> | null;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onDeleted: (serverID: string) => void;
}

/**
 * DeleteMCPServerDialog provides single-layer delete confirmation that transitions in-place
 * to a 409 reference conflict summary with force-unbind deletion (never opens a second modal).
 */
export function DeleteMCPServerDialog({
  server,
  open,
  onOpenChange,
  onDeleted,
}: DeleteMCPServerDialogProps) {
  useLocale();
  const queryClient = useQueryClient();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState<MCPServerDeleteConflict | null>(null);

  useEffect(() => {
    if (!open) {
      setPending(false);
      setError("");
      setConflict(null);
    }
  }, [open, server?.id]);

  if (!server) return null;

  const executeDelete = async (force: boolean) => {
    setPending(true);
    setError("");
    try {
      await unwrap(
        client.DELETE("/api/v1/mcp-servers/{id}", {
          params: {
            path: { id: server.id },
            query: force ? { force: true } : undefined,
          },
        }),
      );
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      void queryClient.invalidateQueries({ queryKey: automationKeys.all() });
      void queryClient.invalidateQueries({ queryKey: ["automation"] });
      onOpenChange(false);
      onDeleted(server.id);
    } catch (err) {
      if (!force) {
        const parsedConflict = extractMCPDeleteConflict(err);
        if (parsedConflict) {
          setConflict(parsedConflict);
          return;
        }
      }
      setError(errorMessage(err));
    } finally {
      setPending(false);
    }
  };

  const botRefs: MCPBindingReference[] =
    conflict && conflict.bots.length > 0
      ? conflict.bots
      : (conflict?.botIDs ?? []).map((id) => ({ id, name: id }));
  const automationRefs: MCPBindingReference[] =
    conflict && conflict.automations.length > 0
      ? conflict.automations
      : (conflict?.automationIDs ?? []).map((id) => ({ id, name: id }));

  return (
    <AlertPrimitive.Root
      open={open}
      onOpenChange={(next) => {
        if (pending) return;
        onOpenChange(next);
      }}
    >
      <AlertPrimitive.Portal>
        <AlertPrimitive.Overlay className="fixed inset-0 z-50 bg-scrim data-[state=open]:animate-in data-[state=open]:fade-in-0 data-[state=closed]:animate-out data-[state=closed]:fade-out-0" />
        <AlertPrimitive.Content className="fixed top-[50%] left-[50%] z-50 grid max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] max-w-lg translate-x-[-50%] translate-y-[-50%] gap-4 overflow-y-auto rounded-xl border bg-popover p-5 text-popover-foreground shadow-dialog duration-200 data-[state=open]:animate-in data-[state=open]:fade-in-0 data-[state=open]:zoom-in-[0.97] data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=closed]:zoom-out-[0.97] data-[state=closed]:duration-150">
          <div className="grid gap-1.5">
            <AlertPrimitive.Title className="flex items-center gap-2 text-base font-semibold wrap-anywhere">
              {conflict && <AlertTriangle className="size-4 shrink-0 text-warning" aria-hidden />}
              <span>
                {conflict
                  ? formatMessage(mcpText.deleteConflictTitle, { name: server.name })
                  : formatMessage(mcpText.deleteTitle, { name: server.name })}
              </span>
            </AlertPrimitive.Title>
            <AlertPrimitive.Description className="text-sm text-muted-foreground">
              {conflict ? mcpText.deleteConflictDesc : mcpText.deleteDesc}
            </AlertPrimitive.Description>
          </div>

          {conflict && (
            <div className="grid gap-3 rounded-card border border-border-subtle bg-muted/30 p-3 text-xs">
              {botRefs.length > 0 && (
                <div className="grid gap-1.5">
                  <span className="font-semibold text-foreground">{mcpText.detailRefBots}</span>
                  <ul className="grid gap-1">
                    {botRefs.map((ref) => (
                      <li key={ref.id} className="flex items-center justify-between gap-2">
                        <span className="min-w-0 truncate font-medium text-foreground">{ref.name}</span>
                        <Badge tone="neutral">{referenceScopeSummary(ref)}</Badge>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {automationRefs.length > 0 && (
                <div className="grid gap-1.5">
                  <span className="font-semibold text-foreground">{mcpText.detailRefAutomations}</span>
                  <ul className="grid gap-1">
                    {automationRefs.map((ref) => (
                      <li key={ref.id} className="flex items-center justify-between gap-2">
                        <span className="min-w-0 truncate font-medium text-foreground">{ref.name}</span>
                        <Badge tone="neutral">{referenceScopeSummary(ref)}</Badge>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </div>
          )}

          {error && (
            <p role="alert" className="text-sm text-destructive whitespace-pre-wrap wrap-anywhere">
              {error}
            </p>
          )}

          <DialogFooter>
            <AlertPrimitive.Cancel asChild>
              <Button variant="outline" disabled={pending}>
                {mcpText.deleteCancelButton}
              </Button>
            </AlertPrimitive.Cancel>
            {conflict ? (
              <Button
                variant="destructive"
                loading={pending}
                onClick={() => void executeDelete(true)}
              >
                {mcpText.deleteForceConfirmButton}
              </Button>
            ) : (
              <Button
                variant="destructive"
                loading={pending}
                onClick={() => void executeDelete(false)}
              >
                {mcpText.deleteConfirmButton}
              </Button>
            )}
          </DialogFooter>
        </AlertPrimitive.Content>
      </AlertPrimitive.Portal>
    </AlertPrimitive.Root>
  );
}
