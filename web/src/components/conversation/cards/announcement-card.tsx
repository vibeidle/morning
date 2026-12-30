import { ChevronDown, ChevronUp, Megaphone } from "lucide-react";
import { useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import type { Announcement } from "@/lib/message-payload";

const COLLAPSE_THRESHOLD = 220;

/** AnnouncementCard renders a group announcement card with collapsible long text. */
export function AnnouncementCard({ announcement }: { announcement: Announcement }) {
  useLocale();
  const body = announcement.content ?? "";
  const collapsible = body.length > COLLAPSE_THRESHOLD || body.split("\n").length > 4;
  const [expanded, setExpanded] = useState(false);

  return (
    <div className="w-full max-w-[560px] overflow-hidden rounded-card border bg-card">
      <div className="flex items-center gap-2 border-b border-border-subtle bg-muted/40 px-3.5 py-2 text-xs font-medium text-foreground">
        <Megaphone className="size-3.5 shrink-0 text-warning" aria-hidden />
        <span className="truncate">{announcement.title || conversationText.announcementTitle}</span>
      </div>

      {body && (
        <div className="grid gap-2 px-3.5 py-2.5">
          <p
            className={
              collapsible && !expanded
                ? "line-clamp-4 text-sm leading-relaxed text-foreground whitespace-pre-wrap wrap-anywhere"
                : "text-sm leading-relaxed text-foreground whitespace-pre-wrap wrap-anywhere"
            }
          >
            {body}
          </p>
          {collapsible && (
            <button
              type="button"
              onClick={() => setExpanded((prev) => !prev)}
              aria-expanded={expanded}
              className="inline-flex w-fit items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-chip"
            >
              <span>{expanded ? conversationText.collapse : conversationText.expand}</span>
              {expanded ? <ChevronUp className="size-3.5" aria-hidden /> : <ChevronDown className="size-3.5" aria-hidden />}
            </button>
          )}
        </div>
      )}
    </div>
  );
}
