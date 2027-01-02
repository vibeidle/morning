import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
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
export type NotificationAlertConfigResp = Schemas["http.NotificationAlertConfigResp"];
export type NotificationAlertConfigReq = Schemas["http.NotificationAlertConfigReq"];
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

export const DEFAULT_ALERT_CONFIG: NotificationAlertConfigReq = {
  channelOffline: { enabled: true },
  automationFailures: { enabled: true, threshold: 3 },
  outboxFailed: { enabled: true },
  webhookDrop: { enabled: true },
  repeatReminders: true,
};

export const ALERT_THRESHOLD_PRESETS = [1, 2, 3, 5, 10] as const;

export const notificationKeys = {
  all: ["notifications"] as const,
  config: () => [...notificationKeys.all, "config"] as const,
  alertConfig: () => [...notificationKeys.all, "alertConfig"] as const,
  alerts: () => [...notificationKeys.all, "alerts"] as const,
  deliveries: () => [...notificationKeys.all, "deliveries"] as const,
};

export function notificationConfigQuery() {
  return queryOptions({
    queryKey: notificationKeys.config(),
    queryFn: async ({ signal }) =>
      unwrap<NotificationConfigResp>(client.GET("/api/v1/notifications/config", { signal })),
  });
}

export function notificationAlertConfigQuery() {
  return queryOptions({
    queryKey: notificationKeys.alertConfig(),
    queryFn: async ({ signal }) =>
      unwrap<NotificationAlertConfigResp>(
        client.GET("/api/v1/notifications/alerts/config", { signal }),
      ),
  });
}

export function notificationAlertsQuery() {
  return queryOptions({
    queryKey: notificationKeys.alerts(),
    queryFn: async () =>
      unwrap<NotificationAlertsResp>(client.GET("/api/v1/notifications/alerts")),
  });
}

export async function fetchNotificationDeliveries(beforeID?: string, limit = 5): Promise<NotificationDeliveriesResp> {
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

export async function updateNotificationAlertConfig(
  body: NotificationAlertConfigReq,
): Promise<NotificationAlertConfigResp> {
  return unwrap<NotificationAlertConfigResp>(
    client.PUT("/api/v1/notifications/alerts/config", { body }),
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

/**
 * useMarkAlertsSeen marks rendered unseen alerts as viewed after 1 second while active,
 * visible, and focused. It calls POST /api/v1/notifications/alerts/ack per rendered
 * dedupKey (never ack-all) and suppresses errors silently.
 */
export function useMarkAlertsSeen(items: readonly NotificationAlertResp[], active: boolean) {
  const queryClient = useQueryClient();
  const inFlightRef = useRef<Set<string>>(new Set());

  const unseenKeys: string[] = [];
  const seenKeySet = new Set<string>();
  for (const item of items) {
    const key = item.dedupKey;
    if (!key || item.acknowledgedAt || seenKeySet.has(key)) continue;
    seenKeySet.add(key);
    unseenKeys.push(key);
  }
  unseenKeys.sort();
  const unseenSig = unseenKeys.join("\0");

  useEffect(() => {
    if (!active || !unseenSig) return;
    const keys = unseenSig.split("\0");
    let timer: number | null = null;
    let disposed = false;

    const isVisibleAndFocused = () =>
      document.visibilityState === "visible" && document.hasFocus();

    const clearTimer = () => {
      if (timer !== null) {
        window.clearTimeout(timer);
        timer = null;
      }
    };

    const fire = () => {
      timer = null;
      if (disposed || !isVisibleAndFocused()) return;
      const toSend = keys.filter((key) => !inFlightRef.current.has(key));
      if (toSend.length === 0) return;
      for (const key of toSend) {
        inFlightRef.current.add(key);
      }
      void Promise.allSettled(
        toSend.map((key) =>
          ackNotificationAlert(key, true).finally(() => {
            inFlightRef.current.delete(key);
          }),
        ),
      ).then((results) => {
        if (results.some((r) => r.status === "fulfilled")) {
          void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
        }
      });
    };

    const schedule = () => {
      if (disposed || !isVisibleAndFocused()) {
        clearTimer();
        return;
      }
      if (timer === null) {
        timer = window.setTimeout(fire, 1000);
      }
    };

    const onVisibilityOrFocus = () => schedule();
    const onBlur = () => clearTimer();

    document.addEventListener("visibilitychange", onVisibilityOrFocus);
    window.addEventListener("focus", onVisibilityOrFocus);
    window.addEventListener("blur", onBlur);
    schedule();

    return () => {
      disposed = true;
      clearTimer();
      document.removeEventListener("visibilitychange", onVisibilityOrFocus);
      window.removeEventListener("focus", onVisibilityOrFocus);
      window.removeEventListener("blur", onBlur);
    };
  }, [active, queryClient, unseenSig]);
}

/**
 * useRestoreFocusWhenFooterCloses moves focus to the form container when the sticky
 * footer unmounts and focus would otherwise drop to document.body.
 */
export function useRestoreFocusWhenFooterCloses(
  showFooter: boolean,
  targetRef: { current: HTMLElement | null },
) {
  const prevShowFooterRef = useRef(false);
  useEffect(() => {
    const wasVisible = prevShowFooterRef.current;
    prevShowFooterRef.current = showFooter;
    if (wasVisible && !showFooter) {
      const active = document.activeElement;
      if (!active || active === document.body) {
        targetRef.current?.focus();
      }
    }
  }, [showFooter, targetRef]);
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

export function scheduleFocusNextAlertView(
  listEl: HTMLElement | null,
  fallbackEl: HTMLElement | null,
  nextKey: string | undefined,
) {
  window.requestAnimationFrame(() => {
    if (nextKey && listEl) {
      const selector = `[data-alert-key="${CSS.escape(nextKey)}"] [data-alert-btn="view"]`;
      const target = listEl.querySelector<HTMLButtonElement>(selector);
      if (target) {
        target.focus();
        return;
      }
    }
    fallbackEl?.focus();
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

export function isSameDesktopNotificationConfig(a: NotificationConfigDTO, b: NotificationConfigDTO): boolean {
  return (
    Boolean(a.desktop?.enabled) === Boolean(b.desktop?.enabled) &&
    Boolean(a.desktop?.silent) === Boolean(b.desktop?.silent) &&
    sameSources(a.desktop?.sources, b.desktop?.sources)
  );
}

export function isSameIMNotificationConfig(a: NotificationConfigDTO, b: NotificationConfigDTO): boolean {
  return (
    Boolean(a.im?.enabled) === Boolean(b.im?.enabled) &&
    normTarget(a.im?.primary) === normTarget(b.im?.primary) &&
    normTarget(a.im?.fallback) === normTarget(b.im?.fallback) &&
    sameSources(a.im?.sources, b.im?.sources)
  );
}

export function isSameNotificationConfig(a: NotificationConfigDTO, b: NotificationConfigDTO): boolean {
  return isSameDesktopNotificationConfig(a, b) && isSameIMNotificationConfig(a, b);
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

export function cloneAlertConfig(cfg?: NotificationAlertConfigResp | NotificationAlertConfigReq): NotificationAlertConfigReq {
  const rawThreshold = cfg?.automationFailures?.threshold;
  const threshold =
    typeof rawThreshold === "number" && Number.isInteger(rawThreshold) && rawThreshold >= 1 && rawThreshold <= 20
      ? rawThreshold
      : DEFAULT_ALERT_CONFIG.automationFailures.threshold;
  return {
    channelOffline: { enabled: cfg?.channelOffline?.enabled ?? true },
    automationFailures: {
      enabled: cfg?.automationFailures?.enabled ?? true,
      threshold,
    },
    outboxFailed: { enabled: cfg?.outboxFailed?.enabled ?? true },
    webhookDrop: { enabled: cfg?.webhookDrop?.enabled ?? true },
    repeatReminders: cfg?.repeatReminders ?? true,
  };
}

export function isSameAlertConfig(a: NotificationAlertConfigReq, b: NotificationAlertConfigReq): boolean {
  return (
    a.channelOffline.enabled === b.channelOffline.enabled &&
    a.automationFailures.enabled === b.automationFailures.enabled &&
    a.automationFailures.threshold === b.automationFailures.threshold &&
    a.outboxFailed.enabled === b.outboxFailed.enabled &&
    a.webhookDrop.enabled === b.webhookDrop.enabled &&
    a.repeatReminders === b.repeatReminders
  );
}

export function countDisabledAlertTypes(cfg: NotificationAlertConfigReq): number {
  let count = 0;
  if (!cfg.channelOffline.enabled) count++;
  if (!cfg.automationFailures.enabled) count++;
  if (!cfg.outboxFailed.enabled) count++;
  if (!cfg.webhookDrop.enabled) count++;
  return count;
}

export function alertThresholdOptions(...extra: number[]): number[] {
  const set = new Set<number>(ALERT_THRESHOLD_PRESETS);
  for (const value of extra) {
    if (Number.isInteger(value) && value >= 1 && value <= 20) {
      set.add(value);
    }
  }
  return Array.from(set).sort((a, b) => a - b);
}
