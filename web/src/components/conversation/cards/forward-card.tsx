import { ChevronRight, MessagesSquare } from "lucide-react";
import { useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import { forwardRecordCount, type Forward } from "@/lib/message-payload";
import { messageSummaryText } from "@/lib/message-text";
import { CardFrame } from "./card-frame";
import { ForwardDialog, type ForwardNode } from "./forward-dialog";

const PREVIEW_LINES = 4;

/**
 * ForwardCard shows a compact preview of merged forwarded chat records and opens ForwardDialog
 * on click for full nested browsing.
 */
export function ForwardCard({
  forward,
  items,
  submessageCount,
  fallbackContent,
  channelID,
}: {
  forward?: Forward;
  items?: readonly ForwardNode[];
  submessageCount?: number;
  fallbackContent?: string;
  channelID?: string;
}) {
  useLocale();
  const [open, setOpen] = useState(false);
  const list = items ?? [];
  const title = forward?.title || messageText.chatHistory;
  const totalCount = forwardRecordCount(
    { submessages: list as unknown as NonNullable<ForwardNode["submessages"]>, submessageCount },
    forward,
  );
  const preview = list.slice(0, PREVIEW_LINES);
  const canOpen = list.length > 0 || Boolean(fallbackContent);

  const footerLabel =
    totalCount !== undefined && totalCount > 0
      ? formatMessage(conversationText.forwardedCount, { count: totalCount })
      : messageText.chatHistory;

  return (
    <>
      <CardFrame size="M">
        <button
          type="button"
          disabled={!canOpen}
          onClick={() => setOpen(true)}
          aria-label={conversationText.openForwardDialog}
          className="block w-full text-left transition-colors hover:bg-hover disabled:cursor-default disabled:hover:bg-transparent focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <div className="grid gap-1.5 p-3">
            <div className="flex items-center gap-1.5 text-sm font-medium text-foreground">
              <MessagesSquare className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
              <span className="truncate">{title}</span>
            </div>

            {preview.length > 0 ? (
              <ul className="grid gap-0.5 border-l-2 border-border pl-2.5 text-xs text-muted-foreground">
                {preview.map((item, idx) => {
                  const summary = messageSummaryText(item) || `[${messageText.message}]`;
                  return (
                    <li key={item.id || idx} className="truncate">
                      {item.senderName && (
                        <span className="font-medium text-foreground/75">{item.senderName}: </span>
                      )}
                      <span>{summary}</span>
                    </li>
                  );
                })}
              </ul>
            ) : (
              <p className="line-clamp-3 text-xs text-muted-foreground wrap-anywhere">
                {fallbackContent || conversationText.noRecordsProvided}
              </p>
            )}
          </div>

          <div className="flex items-center justify-between border-t border-border-subtle px-3 py-1.5 text-[11px] text-muted-foreground">
            <span className="tabular">{footerLabel}</span>
            {canOpen && <ChevronRight className="size-3.5 shrink-0" aria-hidden />}
          </div>
        </button>
      </CardFrame>

      {open && (
        <ForwardDialog
          open={open}
          onOpenChange={setOpen}
          title={title}
          items={list}
          channelID={channelID}
          fallbackContent={fallbackContent}
        />
      )}
    </>
  );
}
