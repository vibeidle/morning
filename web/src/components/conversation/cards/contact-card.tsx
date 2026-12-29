import { ArrowUpRight } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import { Avatar } from "@/components/ui/display";
import type { Contact, ContactKind } from "@/lib/message-payload";
import { mediaHref } from "@/lib/utils";
import { CardFrame } from "./card-frame";

function contactKindLabel(kind?: ContactKind): string | undefined {
  switch (kind) {
    case "user":
      return conversationText.contactUser;
    case "bot":
      return conversationText.contactBot;
    case "group":
      return conversationText.contactGroup;
    case "channel":
      return conversationText.contactChannel;
    case "organization":
      return conversationText.contactOrg;
    default:
      return undefined;
  }
}

/** ContactCard displays a shared user, bot, group, channel, or organization card. */
export function ContactCard({
  contact,
  onSelectContact,
}: {
  contact: Contact;
  onSelectContact?: (contact: Contact) => void;
}) {
  useLocale();
  const title = contact.name || contact.contactID || messageText.contactCard;
  const avatarHref = mediaHref(contact.avatar);
  const kindLabel = contactKindLabel(contact.kind);
  const subtitle = contact.handle || (contact.contactID && contact.contactID !== contact.name ? contact.contactID : undefined);

  return (
    <CardFrame size="S">
      <div className="flex items-start gap-3 p-3">
        {avatarHref ? (
          <img
            src={avatarHref}
            alt={title}
            referrerPolicy="no-referrer"
            className="size-10 shrink-0 rounded-full border object-cover"
          />
        ) : (
          <Avatar name={title} id={contact.contactID || title} size={40} />
        )}

        <div className="grid min-w-0 flex-1 gap-0.5">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-sm font-medium text-foreground">{title}</span>
            {kindLabel && (
              <span className="shrink-0 rounded-chip bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                {kindLabel}
              </span>
            )}
          </div>
          {subtitle && <span className="truncate text-xs text-muted-foreground">{subtitle}</span>}
          {contact.description && (
            <span className="line-clamp-2 text-xs text-muted-foreground wrap-anywhere">{contact.description}</span>
          )}
        </div>
      </div>

      <div className="flex items-center justify-between border-t border-border-subtle px-3 py-1.5 text-[11px] text-muted-foreground">
        <span>{messageText.contactCard}</span>
        {onSelectContact && contact.contactID && (
          <button
            type="button"
            onClick={() => onSelectContact(contact)}
            className="inline-flex items-center gap-1 font-medium text-foreground hover:underline outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-chip"
          >
            <span>{conversationText.viewProfile}</span>
            <ArrowUpRight className="size-3" aria-hidden />
          </button>
        )}
      </div>
    </CardFrame>
  );
}
