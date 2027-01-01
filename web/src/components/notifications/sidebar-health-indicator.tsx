import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronRight, CircleAlert } from "lucide-react";
import { useState } from "react";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import {
  notificationHealthQuery,
  useNotificationHealthEvents,
  type NotificationStateResp,
} from "@/lib/notifications";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

function isFaultMuted(item: NotificationStateResp): boolean {
  if (!item.mutedUntil) return false;
  const ts = Date.parse(item.mutedUntil);
  return Number.isFinite(ts) && ts > Date.now();
}

function formatFaultSubtitle(item: NotificationStateResp): string {
  const parts: string[] = [];
  if (item.summary) parts.push(item.summary);
  if (isFaultMuted(item)) parts.push(nt("healthMutedBadge"));
  return parts.join(" · ");
}

/**
 * SidebarHealthIndicator renders the Calm UI operational health entry in the
 * primary sidebar footer. When activeCount === 0, nothing is rendered in the DOM.
 */
export function SidebarHealthIndicator({
  isAdmin,
  onNavigate,
}: {
  isAdmin: boolean;
  onNavigate?: () => void;
}) {
  useLocale();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);

  const healthQuery = useQuery({
    ...notificationHealthQuery(),
    enabled: isAdmin,
    retry: false,
  });

  useNotificationHealthEvents(isAdmin);

  const activeCount = healthQuery.data?.activeCount ?? 0;
  const items = healthQuery.data?.items ?? [];

  if (!isAdmin || activeCount <= 0) {
    return null;
  }

  const goTo = (href: string) => {
    setOpen(false);
    onNavigate?.();
    void navigate({ href });
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          data-sidebar-health-trigger=""
          aria-label={formatMessage(nt("sidebarHealthAria"), { count: activeCount })}
          title={formatMessage(nt("sidebarHealthAria"), { count: activeCount })}
          className="ml-auto inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-1.5 text-[11px] font-medium tabular text-muted-foreground transition-colors outline-none hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-[state=open]:bg-hover data-[state=open]:text-foreground"
        >
          <CircleAlert aria-hidden className="size-4 shrink-0" />
          <span>{activeCount}</span>
        </button>
      </PopoverTrigger>
      <PopoverContent
        side="top"
        align="end"
        collisionPadding={8}
        className="w-80 max-w-[calc(100vw-2rem)] overflow-hidden p-0"
      >
        <div className="flex items-center justify-between gap-2 border-b border-border-subtle px-3.5 py-2.5">
          <span className="text-xs font-semibold text-foreground">{nt("healthTitle")}</span>
          <span className="text-xs text-muted-foreground tabular">
            {formatMessage(nt("sidebarHealthUnresolved"), { count: activeCount })}
          </span>
        </div>
        <div className="max-h-72 divide-y divide-border-subtle overflow-y-auto overscroll-contain">
          {items.map((item) => {
            const href = item.link && item.link.startsWith("/") ? item.link : "/admin/notifications";
            return (
              <button
                key={item.dedupKey}
                type="button"
                onClick={() => goTo(href)}
                className="flex min-h-[52px] w-full items-center gap-2.5 px-3.5 py-2 text-left transition-colors outline-none hover:bg-hover focus-visible:bg-hover"
              >
                <div className="grid min-w-0 flex-1 gap-0.5">
                  <span className="truncate text-[13px] font-medium text-foreground">
                    {item.title}
                  </span>
                  <span className="truncate text-xs text-muted-foreground">
                    {formatFaultSubtitle(item)}
                  </span>
                </div>
                <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
              </button>
            );
          })}
        </div>
        <div className="border-t border-border-subtle p-1.5">
          <button
            type="button"
            onClick={() => goTo("/admin/notifications")}
            className="flex h-8 w-full items-center justify-between rounded-control px-2.5 text-xs font-medium text-foreground transition-colors outline-none hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring"
          >
            <span>{nt("sidebarManageLink")}</span>
            <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
          </button>
        </div>
      </PopoverContent>
    </Popover>
  );
}
