import { AlertCircle, AlertTriangle, ArrowUpRight, Bell, CheckCircle2, Info } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import type { Notice, NoticeLevel } from "@/lib/message-payload";
import { cn, mediaHref } from "@/lib/utils";
import { CardFrame } from "./card-frame";

function levelMeta(level?: NoticeLevel) {
  switch (level) {
    case "success":
      return {
        Icon: CheckCircle2,
        label: conversationText.noticeSuccess,
        badgeClass: "bg-success-soft text-success",
        iconClass: "text-success",
      };
    case "warning":
      return {
        Icon: AlertTriangle,
        label: conversationText.noticeWarning,
        badgeClass: "bg-warning-soft text-warning",
        iconClass: "text-warning",
      };
    case "error":
      return {
        Icon: AlertCircle,
        label: conversationText.noticeError,
        badgeClass: "bg-destructive text-destructive-foreground",
        iconClass: "text-destructive",
      };
    case "info":
      return {
        Icon: Info,
        label: conversationText.noticeInfo,
        badgeClass: "bg-primary-soft text-foreground",
        iconClass: "text-muted-foreground",
      };
    default:
      return {
        Icon: Bell,
        label: undefined,
        badgeClass: "",
        iconClass: "text-muted-foreground",
      };
  }
}

/** NoticeCard displays system/bot/app notifications with optional severity badge and 2-column metric fields. */
export function NoticeCard({ notice }: { notice: Notice }) {
  useLocale();
  const { Icon, label, badgeClass, iconClass } = levelMeta(notice.level);
  const iconHref = mediaHref(notice.icon);

  return (
    <CardFrame size="M">
      <div className="grid gap-2.5 p-3.5">
        {(notice.appName || label) && (
          <div className="flex items-center justify-between gap-2 text-xs">
            <span className="flex min-w-0 items-center gap-1.5 text-muted-foreground">
              {iconHref ? (
                <img src={iconHref} alt="" referrerPolicy="no-referrer" className="size-4 shrink-0 rounded-chip object-cover" />
              ) : (
                <Icon className={cn("size-3.5 shrink-0", iconClass)} aria-hidden />
              )}
              <span className="truncate font-medium text-foreground/80">{notice.appName || label}</span>
            </span>
            {label && notice.appName && (
              <span className={cn("shrink-0 rounded-chip px-1.5 py-0.5 text-[11px] font-medium", badgeClass)}>
                {label}
              </span>
            )}
          </div>
        )}

        {notice.title && (
          <div className="text-sm font-medium leading-snug text-foreground wrap-anywhere">{notice.title}</div>
        )}

        {notice.body && (
          <p className="text-xs leading-relaxed text-muted-foreground whitespace-pre-wrap wrap-anywhere">
            {notice.body}
          </p>
        )}

        {notice.fields && notice.fields.length > 0 && (
          <dl className="grid grid-cols-2 gap-x-4 gap-y-2 border-t border-border-subtle pt-2.5">
            {notice.fields.map((field, idx) => (
              <div key={`${field.label}-${idx}`} className="grid min-w-0 gap-0.5">
                <dt className="truncate text-[11px] text-muted-foreground">{field.label}</dt>
                <dd className="flex items-baseline gap-1 text-sm font-semibold text-foreground tabular wrap-anywhere">
                  <span>{field.value}</span>
                  {field.unit && <span className="text-[11px] font-normal text-muted-foreground">{field.unit}</span>}
                </dd>
              </div>
            ))}
          </dl>
        )}
      </div>

      {notice.url && (
        <a
          href={notice.url}
          target="_blank"
          rel="noreferrer noopener"
          className="flex items-center justify-between border-t border-border-subtle px-3.5 py-2 text-xs font-medium text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <span className="truncate">{notice.urlLabel || conversationText.noticeDefaultLink}</span>
          <ArrowUpRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        </a>
      )}
    </CardFrame>
  );
}
