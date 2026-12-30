import { Forward } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import type { ForwardOrigin } from "@/lib/message-payload";
import { formatDateTime } from "@/lib/utils";

/** ForwardOrigin displays the original sender/channel attribution above a single forwarded message. */
export function ForwardOriginBar({ origin }: { origin: ForwardOrigin }) {
  useLocale();
  const sender = origin.senderName || origin.senderHandle || origin.senderID || origin.sessionName;
  if (!sender) return null;

  const label =
    origin.sessionName && origin.sessionName !== sender
      ? formatMessage(conversationText.forwardedFromChannel, { name: sender, session: origin.sessionName })
      : formatMessage(conversationText.forwardedFrom, { name: sender });

  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
      <Forward className="size-3 shrink-0" aria-hidden />
      <span className="truncate font-medium text-foreground/75">{label}</span>
      {origin.senderHandle && origin.senderHandle !== sender && (
        <span className="truncate text-[11px]">{origin.senderHandle}</span>
      )}
      {origin.time && (
        <time className="shrink-0 text-[11px] tabular">{formatDateTime(origin.time) || origin.time}</time>
      )}
    </div>
  );
}
