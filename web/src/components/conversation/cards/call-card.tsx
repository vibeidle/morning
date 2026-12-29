import { Phone, PhoneMissed, Video } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { durationText, type Call, type CallStatus } from "@/lib/message-payload";
import { cn } from "@/lib/utils";
import { CardFrame } from "./card-frame";

function statusLabel(status: CallStatus): string {
  switch (status) {
    case "completed":
      return conversationText.callCompleted;
    case "missed":
      return conversationText.callMissed;
    case "declined":
      return conversationText.callDeclined;
    case "canceled":
      return conversationText.callCanceled;
    case "busy":
      return conversationText.callBusy;
    case "ongoing":
      return conversationText.callOngoing;
  }
}

/** CallCard renders a voice or video call record with status, duration, and participant count. */
export function CallCard({ call }: { call: Call }) {
  useLocale();
  const isMissed = call.status === "missed" || call.status === "declined" || call.status === "busy";
  const isOngoing = call.status === "ongoing";
  const Icon = isMissed ? PhoneMissed : call.kind === "video" ? Video : Phone;
  const title = call.kind === "video" ? conversationText.callVideo : conversationText.callVoice;
  const duration = durationText(call.durationMs);
  const details = [
    statusLabel(call.status),
    duration,
    call.participants !== undefined
      ? formatMessage(conversationText.callParticipants, { count: call.participants })
      : undefined,
  ]
    .filter(Boolean)
    .join(" · ");

  return (
    <CardFrame size="S">
      <div className="flex items-center gap-3 px-3 py-2.5">
        <span
          className={cn(
            "flex size-9 shrink-0 items-center justify-center rounded-pill",
            isMissed
              ? "bg-destructive text-destructive-foreground"
              : isOngoing
                ? "bg-success-soft text-success"
                : "bg-muted text-foreground",
          )}
        >
          <Icon className="size-4" aria-hidden />
        </span>

        <div className="grid min-w-0 flex-1 gap-0.5">
          <span className="truncate text-sm font-medium text-foreground">{title}</span>
          <span
            className={cn(
              "truncate text-xs tabular",
              isMissed ? "text-destructive" : isOngoing ? "text-success" : "text-muted-foreground",
            )}
          >
            {details}
          </span>
        </div>
      </div>
    </CardFrame>
  );
}
