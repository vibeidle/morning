import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronRight, CircleAlert } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { ChannelIcon } from "@/components/channel-icon";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import {
  alertDestinationHref,
  formatAlertMeta,
  formatAlertTitle,
  sortAlertsStable,
} from "@/lib/notification-format";
import {
  lookupCachedChannelIcon,
  notificationAlertsQuery,
  useMarkAlertsSeen,
  useMinuteTick,
  useNotificationHealthEvents,
} from "@/lib/notifications";
import { formatMessage } from "@/locales/format-message";
import { nt } from "@/locales/notifications";
import { useLocale } from "@/locales/runtime";

/**
 * SidebarHealthIndicator renders the Calm UI operational alert entry in the
 * primary sidebar footer. When activeCount === 0, nothing is rendered in the DOM.
 * When all active alerts have been viewed, only the icon is rendered (no badge number).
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
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);

  const alertsQuery = useQuery({
    ...notificationAlertsQuery(),
    enabled: isAdmin,
    retry: false,
  });

  const activeCount = alertsQuery.data?.activeCount ?? 0;
  const unacknowledgedCount = alertsQuery.data?.unacknowledgedCount ?? 0;
  const items = useMemo(
    () => sortAlertsStable(alertsQuery.data?.items ?? []),
    [alertsQuery.data?.items],
  );
  const canShow = isAdmin && activeCount > 0;
  const popoverOpen = canShow && open;

  useEffect(() => {
    if (!canShow && open) {
      setOpen(false);
    }
  }, [canShow, open]);

  useNotificationHealthEvents(isAdmin);
  const nowMs = useMinuteTick(popoverOpen);

  useMarkAlertsSeen(
    items,
    popoverOpen && alertsQuery.isSuccess && items.length > 0,
    alertsQuery.dataUpdatedAt,
  );

  if (!canShow) {
    return null;
  }

  const ariaLabel =
    unacknowledgedCount > 0
      ? activeCount === 1
        ? formatMessage(nt("sidebarAlertsAriaOpenOne"), { open: unacknowledgedCount })
        : formatMessage(nt("sidebarAlertsAriaOpenMany"), {
            total: activeCount,
            open: unacknowledgedCount,
          })
      : activeCount === 1
        ? nt("sidebarAlertsAriaAllSeenOne")
        : formatMessage(nt("sidebarAlertsAriaAllSeenMany"), { total: activeCount });

  const goTo = (href: string) => {
    setOpen(false);
    onNavigate?.();
    void navigate({ href });
  };

  return (
    <Popover open={popoverOpen} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          data-sidebar-health-trigger=""
          aria-label={ariaLabel}
          title={ariaLabel}
          className="ml-auto inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-1.5 text-[11px] font-medium tabular text-muted-foreground transition-colors outline-none hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-[state=open]:bg-hover data-[state=open]:text-foreground"
        >
          <CircleAlert aria-hidden className="size-4 shrink-0" />
          {unacknowledgedCount > 0 && (
            <span data-health-count="" className="text-[11px] font-medium tabular">
              {unacknowledgedCount}
            </span>
          )}
        </button>
      </PopoverTrigger>
      <PopoverContent
        side="top"
        align="end"
        collisionPadding={8}
        aria-label={nt("alertsPageTitle")}
        className="w-80 max-w-[calc(100vw-2rem)] overflow-hidden p-0"
      >
        <div className="grid max-h-72 overflow-y-auto overscroll-contain p-1">
          {items.map((item) => {
            const href = alertDestinationHref(item);
            return (
              <button
                key={item.dedupKey}
                type="button"
                onClick={() => goTo(href)}
                className="flex min-h-[52px] w-full items-center gap-2 rounded-control px-2 py-1.5 text-left transition-colors outline-none hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring"
              >
                <CircleAlert
                  aria-hidden
                  className="mt-0.5 size-4 shrink-0 self-start text-destructive"
                />
                <span className="grid min-w-0 flex-1 gap-0.5">
                  <span className="flex min-w-0 items-center gap-1.5 text-sm font-medium text-foreground">
                    {item.channelType && (
                      <ChannelIcon
                        type={item.channelType}
                        icon={lookupCachedChannelIcon(queryClient, item)}
                        size={14}
                        tone="tinted"
                      />
                    )}
                    <span className="truncate">{formatAlertTitle(item)}</span>
                  </span>
                  <span className="truncate text-xs text-muted-foreground tabular">
                    {formatAlertMeta(item, nowMs)}
                  </span>
                </span>
                <ChevronRight aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
              </button>
            );
          })}
        </div>
        <div className="border-t border-border-subtle p-1">
          <button
            type="button"
            onClick={() => goTo("/admin/alerts")}
            className="flex h-8 w-full items-center rounded-control px-2 text-left text-sm text-foreground transition-colors outline-none hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring"
          >
            {nt("sidebarManageAlerts")}
          </button>
        </div>
      </PopoverContent>
    </Popover>
  );
}
