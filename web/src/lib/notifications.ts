import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { client, unwrap, type Schemas } from "@/lib/api";
import { hasLocalAdministrator, testDesktopNotification } from "@/lib/bridge";
import { useEvents } from "@/lib/events";

export type NotificationSourceFilterDTO = Schemas["http.NotificationSourceFilterDTO"];
export type DesktopNotificationConfigDTO = Schemas["http.DesktopNotificationConfigDTO"];
export type IMNotificationConfigDTO = Schemas["http.IMNotificationConfigDTO"];
export type NotificationConfigDTO = Schemas["http.NotificationConfigDTO"];
export type NotificationConfigResp = Schemas["http.NotificationConfigResp"];
export type NotificationIMTargetDTO = Schemas["http.NotificationIMTargetDTO"];
export type NotificationIMTargetInfo = Schemas["http.NotificationIMTargetInfoResp"];
export type NotificationAlertResp = Schemas["http.NotificationAlertResp"];
export type NotificationAlertsResp = Schemas["http.NotificationAlertsResp"];
export type NotificationAckAllResp = Schemas["http.NotificationAckAllResp"];
export type NotificationClearResp = Schemas["http.NotificationClearResp"];
export type NotificationDeliveryResp = Schemas["http.NotificationDeliveryResp"];
export type NotificationDeliveriesResp = Schemas["http.NotificationDeliveriesResp"];
export type NotificationTestResp = Schemas["http.NotificationTestResp"];

export type NotificationChannelKind = "desktop" | "im";
export type NotificationSourceKey = "ops" | "attention" | "custom";

export const DEFAULT_NOTIFICATION_CONFIG: NotificationConfigDTO = {
  desktop: {
    enabled: true,
    silent: false,
    sources: { ops: true, attention: true, custom: true },
  },
  im: {
    enabled: false,
    primary: undefined,
    fallback: undefined,
    sources: { ops: true, attention: false, custom: true },
  },
};

export const notificationKeys = {
  all: ["notifications"] as const,
  config: () => [...notificationKeys.all, "config"] as const,
  alerts: () => [...notificationKeys.all, "alerts"] as const,
  deliveries: () => [...notificationKeys.all, "deliveries"] as const,
};

export function notificationConfigQuery() {
  return queryOptions({
    queryKey: notificationKeys.config(),
    queryFn: async () =>
      unwrap<NotificationConfigResp>(client.GET("/api/v1/notifications/config")),
  });
}

export function notificationAlertsQuery() {
  return queryOptions({
    queryKey: notificationKeys.alerts(),
    queryFn: async () =>
      unwrap<NotificationAlertsResp>(client.GET("/api/v1/notifications/alerts")),
  });
}

export async function fetchNotificationDeliveries(beforeID?: string, limit = 50): Promise<NotificationDeliveriesResp> {
  return unwrap<NotificationDeliveriesResp>(
    client.GET("/api/v1/notifications/deliveries", {
      params: {
        query: {
          limit,
          ...(beforeID ? { beforeID } : {}),
        },
      },
    }),
  );
}

export async function updateNotificationConfig(body: NotificationConfigDTO): Promise<NotificationConfigResp> {
  return unwrap<NotificationConfigResp>(
    client.PUT("/api/v1/notifications/config", { body }),
  );
}

export async function sendNotificationTest(channel: NotificationChannelKind): Promise<NotificationTestResp> {
  return unwrap<NotificationTestResp>(
    client.POST("/api/v1/notifications/test", { body: { channel } }),
  );
}

export async function ackNotificationAlert(dedupKey: string, acknowledged: boolean): Promise<NotificationAlertResp> {
  return unwrap<NotificationAlertResp>(
    client.POST("/api/v1/notifications/alerts/ack", {
      body: { dedupKey, acknowledged },
    }),
  );
}

export async function ackAllNotificationAlerts(): Promise<NotificationAckAllResp> {
  return unwrap<NotificationAckAllResp>(
    client.POST("/api/v1/notifications/alerts/ack-all"),
  );
}

export async function clearNotificationAlert(dedupKey: string): Promise<NotificationClearResp> {
  return unwrap<NotificationClearResp>(
    client.POST("/api/v1/notifications/alerts/clear", {
      body: { dedupKey },
    }),
  );
}

export function useNotificationHealthEvents(enabled = true) {
  const queryClient = useQueryClient();
  useEvents(
    (event) => {
      if (event.type === "system.notification_health") {
        void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
        void queryClient.invalidateQueries({ queryKey: notificationKeys.deliveries() });
      } else if (
        event.type === "outbox.finished" ||
        event.type === "system.alert" ||
        event.type === "system.attention_reminder" ||
        event.type === "system.custom_notification" ||
        event.type === "system.notification_desktop"
      ) {
        void queryClient.invalidateQueries({ queryKey: notificationKeys.deliveries() });
      }
    },
    () => {
      void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
    },
    enabled,
  );
}

export function useMinuteTick(enabled = true): number {
  const [tick, setTick] = useState(() => Date.now());
  useEffect(() => {
    if (!enabled) return;
    const id = window.setInterval(() => setTick(Date.now()), 60_000);
    return () => window.clearInterval(id);
  }, [enabled]);
  return tick;
}

export function scheduleFocusNextAlertAction(
  listEl: HTMLElement | null,
  toolbarEl: HTMLElement | null,
  nextKey: string | undefined,
  actionKind: "ack" | "clear",
) {
  window.requestAnimationFrame(() => {
    if (nextKey && listEl) {
      const selector = `[data-alert-key="${CSS.escape(nextKey)}"] [data-alert-btn="${actionKind}"]`;
      const target = listEl.querySelector<HTMLButtonElement>(selector);
      if (target) {
        target.focus();
        return;
      }
    }
    const radio = toolbarEl?.querySelector<HTMLButtonElement>('[role="radio"][aria-checked="true"]');
    radio?.focus();
  });
}

export type DesktopBridgeNotificationResult = {
  status: "sent" | "denied" | "failed";
  error?: string;
};

/** Checks whether the page is running inside the native morning desktop WebView bridge. */
export function hasDesktopNotificationBridge(): boolean {
  return hasLocalAdministrator();
}

/** Sends a native desktop test notification via WebBridge.TestNotification to detect OS permission denials. */
export async function sendDesktopBridgeTest(
  title: string,
  body: string,
  silent: boolean,
): Promise<DesktopBridgeNotificationResult | null> {
  if (!hasDesktopNotificationBridge()) return null;
  const res = (await testDesktopNotification(title, body, silent)) as DesktopBridgeNotificationResult | undefined;
  return res ?? null;
}

function normTarget(t?: NotificationIMTargetDTO | null): string {
  if (!t?.channelID || !t?.sessionID) return "";
  return `${t.channelID}:${t.sessionID}`;
}

function sameSources(a?: NotificationSourceFilterDTO, b?: NotificationSourceFilterDTO): boolean {
  return (
    Boolean(a?.ops) === Boolean(b?.ops) &&
    Boolean(a?.attention) === Boolean(b?.attention) &&
    Boolean(a?.custom) === Boolean(b?.custom)
  );
}

export function isSameNotificationConfig(a: NotificationConfigDTO, b: NotificationConfigDTO): boolean {
  return (
    Boolean(a.desktop?.enabled) === Boolean(b.desktop?.enabled) &&
    Boolean(a.desktop?.silent) === Boolean(b.desktop?.silent) &&
    sameSources(a.desktop?.sources, b.desktop?.sources) &&
    Boolean(a.im?.enabled) === Boolean(b.im?.enabled) &&
    normTarget(a.im?.primary) === normTarget(b.im?.primary) &&
    normTarget(a.im?.fallback) === normTarget(b.im?.fallback) &&
    sameSources(a.im?.sources, b.im?.sources)
  );
}

export function cloneNotificationConfig(cfg?: NotificationConfigDTO): NotificationConfigDTO {
  const src = cfg ?? DEFAULT_NOTIFICATION_CONFIG;
  return {
    desktop: {
      enabled: src.desktop?.enabled ?? true,
      silent: src.desktop?.silent ?? false,
      sources: {
        ops: src.desktop?.sources?.ops ?? true,
        attention: src.desktop?.sources?.attention ?? true,
        custom: src.desktop?.sources?.custom ?? true,
      },
    },
    im: {
      enabled: src.im?.enabled ?? false,
      primary: src.im?.primary ? { channelID: src.im.primary.channelID, sessionID: src.im.primary.sessionID } : undefined,
      fallback: src.im?.fallback ? { channelID: src.im.fallback.channelID, sessionID: src.im.fallback.sessionID } : undefined,
      sources: {
        ops: src.im?.sources?.ops ?? true,
        attention: src.im?.sources?.attention ?? false,
        custom: src.im?.sources?.custom ?? true,
      },
    },
  };
}
