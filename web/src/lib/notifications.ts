import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { client, unwrap, type Schemas } from "@/lib/api";
import { hasLocalAdministrator, testDesktopNotification } from "@/lib/bridge";
import { useEvents } from "@/lib/events";

export type NotificationConfigDTO = Schemas["http.NotificationConfigDTO"];
export type NotificationConfigResp = Schemas["http.NotificationConfigResp"];
export type NotificationIMTargetDTO = Schemas["http.NotificationIMTargetDTO"];
export type NotificationIMTargetInfo = Schemas["http.NotificationIMTargetInfoResp"];
export type NotificationRouteDTO = Schemas["http.NotificationRouteDTO"];
export type NotificationStateResp = Schemas["http.NotificationStateResp"];
export type NotificationHealthResp = Schemas["http.NotificationHealthResp"];
export type NotificationDeliveryResp = Schemas["http.NotificationDeliveryResp"];
export type NotificationDeliveriesResp = Schemas["http.NotificationDeliveriesResp"];
export type NotificationTestResp = Schemas["http.NotificationTestResp"];

export type NotificationChannelKind = "desktop" | "im" | "webhook";
export type NotificationSourceKey = "ops" | "attention" | "custom";

export const DEFAULT_NOTIFICATION_CONFIG: NotificationConfigDTO = {
  desktopEnabled: true,
  desktopSilent: false,
  imEnabled: false,
  imPrimary: undefined,
  imFallback: undefined,
  webhookEnabled: true,
  routes: {
    ops: { enabled: true, desktop: true, im: true, webhook: true },
    attention: { enabled: true, desktop: true, im: false, webhook: false },
    custom: { enabled: true, desktop: true, im: true, webhook: true },
  },
};

export const notificationKeys = {
  all: ["notifications"] as const,
  config: () => [...notificationKeys.all, "config"] as const,
  health: () => [...notificationKeys.all, "health"] as const,
  deliveries: () => [...notificationKeys.all, "deliveries"] as const,
};

export function notificationConfigQuery() {
  return queryOptions({
    queryKey: notificationKeys.config(),
    queryFn: async () =>
      unwrap<NotificationConfigResp>(client.GET("/api/v1/notifications/config")),
  });
}

export function notificationHealthQuery() {
  return queryOptions({
    queryKey: notificationKeys.health(),
    queryFn: async () =>
      unwrap<NotificationHealthResp>(client.GET("/api/v1/notifications/health")),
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

export async function muteNotificationState(dedupKey: string, durationHours: number): Promise<NotificationStateResp> {
  return unwrap<NotificationStateResp>(
    client.POST("/api/v1/notifications/states/mute", {
      body: { dedupKey, durationHours },
    }),
  );
}

export async function dismissNotificationState(dedupKey: string): Promise<{ deleted?: boolean }> {
  return unwrap<{ deleted?: boolean }>(
    client.POST("/api/v1/notifications/states/dismiss", {
      body: { dedupKey },
    }),
  );
}

export function useNotificationHealthEvents(enabled = true) {
  const queryClient = useQueryClient();
  useEvents(
    (event) => {
      if (event.type === "system.notification_health") {
        void queryClient.invalidateQueries({ queryKey: notificationKeys.health() });
        void queryClient.invalidateQueries({ queryKey: notificationKeys.deliveries() });
      } else if (event.type === "outbox.finished" || event.type === "system.notification" || event.type === "system.notification_desktop") {
        void queryClient.invalidateQueries({ queryKey: notificationKeys.deliveries() });
      }
    },
    () => {
      void queryClient.invalidateQueries({ queryKey: notificationKeys.health() });
    },
    enabled,
  );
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
  return `${t.channelID}/${t.sessionID}`;
}

function sameRoute(a?: NotificationRouteDTO, b?: NotificationRouteDTO): boolean {
  return (
    Boolean(a?.enabled) === Boolean(b?.enabled) &&
    Boolean(a?.desktop) === Boolean(b?.desktop) &&
    Boolean(a?.im) === Boolean(b?.im) &&
    Boolean(a?.webhook) === Boolean(b?.webhook)
  );
}

export function isSameNotificationConfig(a: NotificationConfigDTO, b: NotificationConfigDTO): boolean {
  return (
    Boolean(a.desktopEnabled) === Boolean(b.desktopEnabled) &&
    Boolean(a.desktopSilent) === Boolean(b.desktopSilent) &&
    Boolean(a.imEnabled) === Boolean(b.imEnabled) &&
    Boolean(a.webhookEnabled) === Boolean(b.webhookEnabled) &&
    normTarget(a.imPrimary) === normTarget(b.imPrimary) &&
    normTarget(a.imFallback) === normTarget(b.imFallback) &&
    sameRoute(a.routes?.ops, b.routes?.ops) &&
    sameRoute(a.routes?.attention, b.routes?.attention) &&
    sameRoute(a.routes?.custom, b.routes?.custom)
  );
}

export function cloneNotificationConfig(cfg?: NotificationConfigDTO): NotificationConfigDTO {
  const src = cfg ?? DEFAULT_NOTIFICATION_CONFIG;
  return {
    desktopEnabled: src.desktopEnabled ?? true,
    desktopSilent: src.desktopSilent ?? false,
    imEnabled: src.imEnabled ?? false,
    imPrimary: src.imPrimary ? { channelID: src.imPrimary.channelID, sessionID: src.imPrimary.sessionID } : undefined,
    imFallback: src.imFallback ? { channelID: src.imFallback.channelID, sessionID: src.imFallback.sessionID } : undefined,
    webhookEnabled: src.webhookEnabled ?? true,
    routes: {
      ops: {
        enabled: src.routes?.ops?.enabled ?? true,
        desktop: src.routes?.ops?.desktop ?? true,
        im: src.routes?.ops?.im ?? true,
        webhook: src.routes?.ops?.webhook ?? true,
      },
      attention: {
        enabled: src.routes?.attention?.enabled ?? true,
        desktop: src.routes?.attention?.desktop ?? true,
        im: src.routes?.attention?.im ?? false,
        webhook: src.routes?.attention?.webhook ?? false,
      },
      custom: {
        enabled: src.routes?.custom?.enabled ?? true,
        desktop: src.routes?.custom?.desktop ?? true,
        im: src.routes?.custom?.im ?? true,
        webhook: src.routes?.custom?.webhook ?? true,
      },
    },
  };
}
