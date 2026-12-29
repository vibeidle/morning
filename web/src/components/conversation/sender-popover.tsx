import { Check, Copy, Filter, Users } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import { SourceAvatar } from "@/components/source-avatar";
import { Avatar } from "@/components/ui/display";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { copyTextToClipboard } from "@/lib/clipboard";
import type { Sender } from "@/lib/message-payload";
import { mediaHref } from "@/lib/utils";

/**
 * SenderPopover displays sender identity details on avatar/name click with quick actions
 * to copy ID, filter the conversation to this sender, or jump to People & Groups.
 */
export function SenderPopover({
  channelID,
  senderID,
  senderName,
  sender,
  avatars,
  extraTitle,
  extraHandle,
  onFilterBySender,
  onViewInDirectory,
  children,
}: {
  channelID?: string;
  senderID?: string;
  senderName?: string;
  sender?: Sender;
  avatars?: boolean;
  extraTitle?: string;
  extraHandle?: string;
  onFilterBySender?: (senderID: string, senderName: string) => void;
  onViewInDirectory?: (senderID: string) => void;
  children: ReactNode;
}) {
  useLocale();
  const [open, setOpen] = useState(false);
  const [copied, setCopied] = useState(false);

  if (!senderID) return <>{children}</>;

  const displayName = senderName || senderID || messageText.unknownSender;
  const handle = sender?.handle || extraHandle;
  const title = sender?.title || extraTitle;
  const roleLabel =
    sender?.role === "owner"
      ? conversationText.roleOwner
      : sender?.role === "admin"
        ? conversationText.roleAdmin
        : undefined;
  const customAvatarHref = mediaHref(sender?.avatar);

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>{children}</PopoverTrigger>
      <PopoverContent align="start" className="w-68 p-3">
        <div className="flex items-start gap-3">
          {customAvatarHref ? (
            <img
              src={customAvatarHref}
              alt={displayName}
              referrerPolicy="no-referrer"
              className="size-11 shrink-0 rounded-full border object-cover"
            />
          ) : avatars && channelID ? (
            <SourceAvatar
              channelID={channelID}
              contactID={senderID}
              name={displayName}
              id={senderID}
              size={44}
            />
          ) : (
            <Avatar name={displayName} id={senderID} size={44} />
          )}

          <div className="grid min-w-0 flex-1 gap-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="truncate text-sm font-semibold text-foreground">{displayName}</span>
              {sender?.bot && (
                <span className="rounded-chip bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                  {conversationText.bot}
                </span>
              )}
              {(roleLabel || title) && (
                <span className="rounded-chip bg-primary-soft px-1.5 py-0.5 text-[10px] font-medium text-foreground">
                  {title || roleLabel}
                </span>
              )}
            </div>
            {handle && <span className="truncate text-xs text-muted-foreground">{handle}</span>}
            <button
              type="button"
              onClick={() => {
                void copyTextToClipboard(senderID).then(() => {
                  setCopied(true);
                  setTimeout(() => setCopied(false), 1500);
                });
              }}
              className="mt-0.5 inline-flex w-fit max-w-full items-center gap-1 rounded-chip text-[11px] text-muted-foreground hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
              title={conversationText.copyId}
            >
              <span className="truncate font-mono">{senderID}</span>
              {copied ? (
                <Check className="size-3 shrink-0 text-success" aria-hidden />
              ) : (
                <Copy className="size-3 shrink-0" aria-hidden />
              )}
            </button>
          </div>
        </div>

        {(onFilterBySender || onViewInDirectory) && (
          <div className="mt-3 grid gap-1 border-t border-border-subtle pt-2">
            {onFilterBySender && (
              <button
                type="button"
                onClick={() => {
                  setOpen(false);
                  onFilterBySender(senderID, displayName);
                }}
                className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <Filter className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                <span>{conversationText.onlyTheirMessages}</span>
              </button>
            )}
            {onViewInDirectory && (
              <button
                type="button"
                onClick={() => {
                  setOpen(false);
                  onViewInDirectory(senderID);
                }}
                className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left text-xs text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <Users className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                <span>{conversationText.viewInPeople}</span>
              </button>
            )}
          </div>
        )}
      </PopoverContent>
    </Popover>
  );
}
