import { Activity, Check, CheckSquare, Copy, CornerUpLeft, MoreHorizontal } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { eventsText } from "@/locales/events";
import { pt } from "@/locales/plugins";
import { PluginIcon } from "@/components/plugins/plugin-icon";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
import type { Message, Schemas } from "@/lib/api";
import { useCopyFeedback } from "./use-copy-feedback";

export interface MessageMenuActionItem {
  key: string;
  title: string;
  icon?: Schemas["http.PluginIconResp"];
}

/**
 * MessageToolbar renders the floating hover/focus action bar at the top-right of a message row.
 * Preserves plugin message.menu actions and View Events alongside Reply, Copy, and Select.
 */
export function MessageToolbar({
  message,
  replyMessage,
  copyContent,
  menuOpen,
  onMenuOpenChange,
  onReply,
  onSelectMode,
  onViewEvents,
  pluginActions,
  onInvokePluginAction,
}: {
  message: Message;
  replyMessage?: Message;
  copyContent?: string;
  menuOpen: boolean;
  onMenuOpenChange: (open: boolean) => void;
  onReply?: (message: Message) => void;
  onSelectMode?: (message: Message) => void;
  onViewEvents?: (message: Message) => void;
  pluginActions?: readonly MessageMenuActionItem[];
  onInvokePluginAction?: (actionKey: string, message: Message) => void;
}) {
  useLocale();
  const { copied, copy } = useCopyFeedback({ toastSuccess: true });
  const hasPluginActions = Boolean(pluginActions && pluginActions.length > 0 && onInvokePluginAction);
  const canViewEvents = Boolean(onViewEvents && message.id);
  const hasMoreMenu = hasPluginActions || canViewEvents;
  const textToCopy = copyContent ?? message.content ?? "";

  if (!onReply && !textToCopy && !onSelectMode && !hasMoreMenu) return null;

  return (
    <div className="flex shrink-0 items-center gap-0.5 rounded-control border bg-popover p-0.5 shadow-sm">
      {onReply && (
        <button
          type="button"
          aria-label={chatText.reply}
          title={chatText.reply}
          onClick={() => onReply(replyMessage ?? message)}
          className="inline-flex size-7 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <CornerUpLeft className="size-3.5" aria-hidden />
        </button>
      )}

      {textToCopy && (
        <button
          type="button"
          aria-label={chatText.copyText}
          title={copied ? conversationText.copied : chatText.copyText}
          onClick={() => copy(textToCopy)}
          className="inline-flex size-7 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          {copied ? <Check className="size-3.5 text-success" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
        </button>
      )}

      {onSelectMode && (
        <button
          type="button"
          aria-label={conversationText.selectMessages}
          title={conversationText.selectMessages}
          onClick={() => onSelectMode(message)}
          className="inline-flex size-7 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <CheckSquare className="size-3.5" aria-hidden />
        </button>
      )}

      {hasMoreMenu && (
        <DropdownMenu open={menuOpen} onOpenChange={onMenuOpenChange}>
          <DropdownMenuTrigger asChild>
            <button
              type="button"
              aria-label={hasPluginActions ? pt("PluginActions") : conversationText.moreActions}
              title={hasPluginActions ? pt("PluginActions") : conversationText.moreActions}
              className="inline-flex size-7 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
            >
              <MoreHorizontal className="size-3.5" aria-hidden />
            </button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {hasPluginActions &&
              pluginActions &&
              onInvokePluginAction &&
              pluginActions.map((item) => (
                <DropdownMenuItem key={item.key} onSelect={() => onInvokePluginAction(item.key, message)}>
                  <PluginIcon icon={item.icon} className="size-3.5 shrink-0" />
                  <span>{item.title}</span>
                </DropdownMenuItem>
              ))}
            {canViewEvents && onViewEvents && (
              <DropdownMenuItem onSelect={() => onViewEvents(message)}>
                <Activity className="size-3.5 shrink-0" aria-hidden />
                <span>{eventsText.viewEvents}</span>
              </DropdownMenuItem>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  );
}
