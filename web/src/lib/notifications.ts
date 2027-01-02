import { queryOptions, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { client, unwrap, type Channel, type Schemas } from "@/lib/api";
import { hasLocalAdministrator, testDesktopNotification } from "@/lib/bridge";
import { channelKeys } from "@/lib/channels";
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

export async function ackNotificationAlert(
  dedupKey: string,
  acknowledged: boolean,
  seenOccurredAt?: string,
): Promise<NotificationAlertResp> {
  return unwrap<NotificationAlertResp>(
    client.POST("/api/v1/notifications/alerts/ack", {
      body: {
        dedupKey,
        acknowledged,
        ...(seenOccurredAt ? { seenOccurredAt } : {}),
      },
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

type SeenAlertMeta = {
  version: string;
  lastOccurredAt?: string;
};

type SeenTimerEntry = {
  version: string;
  timer: number;
};

const seenAckInFlight = new WeakMap<QueryClient, Set<string>>();

function getSeenAckInFlight(queryClient: QueryClient): Set<string> {
  let set = seenAckInFlight.get(queryClient);
  if (!set) {
    set = new Set<string>();
    seenAckInFlight.set(queryClient, set);
  }
  return set;
}

function seenVersionForAlert(item: NotificationAlertResp): string {
  return item.kind === "channel_offline" ? "offline" : (item.lastOccurredAt ?? "");
}

/**
 * useMarkAlertsSeen tracks per-alert visibility timers (1 second while active, visible,
 * and focused) keyed by dedupKey and failure version. It shares in-flight dedup state
 * across components via QueryClient, passes seenOccurredAt on each per-key ack request,
 * and silently retries on a subsequent query refresh if a prior attempt failed.
 */
export function useMarkAlertsSeen(
  items: readonly NotificationAlertResp[],
  active: boolean,
  refreshToken = 0,
) {
  const queryClient = useQueryClient();
  const timersRef = useRef<Map<string, SeenTimerEntry>>(new Map());
  const attemptedRef = useRef<Map<string, { version: string; refreshToken: number }>>(new Map());
  const latestRef = useRef<Map<string, SeenAlertMeta>>(new Map());
  const activeRef = useRef(active);
  const refreshTokenRef = useRef(refreshToken);

  const reconcileRef = useRef<() => void>(() => {});
  reconcileRef.current = () => {
    const timers = timersRef.current;
    const latest = latestRef.current;
    const attempted = attemptedRef.current;
    const inFlight = getSeenAckInFlight(queryClient);

    for (const [key, entry] of timers) {
      const cur = latest.get(key);
      if (!cur || cur.version !== entry.version) {
        window.clearTimeout(entry.timer);
        timers.delete(key);
      }
    }
    for (const key of Array.from(attempted.keys())) {
      if (!latest.has(key)) {
        attempted.delete(key);
      }
    }

    const visibleAndFocused =
      activeRef.current && document.visibilityState === "visible" && document.hasFocus();
    if (!visibleAndFocused) {
      for (const entry of timers.values()) {
        window.clearTimeout(entry.timer);
      }
      timers.clear();
      return;
    }

    const tokenNow = refreshTokenRef.current;
    for (const [key, meta] of latest) {
      if (timers.has(key)) continue;
      const inFlightKey = `${key}\u0000${meta.version}`;
      if (inFlight.has(inFlightKey)) continue;
      const prevAttempt = attempted.get(key);
      if (prevAttempt && prevAttempt.version === meta.version && prevAttempt.refreshToken === tokenNow) {
        continue;
      }
      const version = meta.version;
      const timer = window.setTimeout(() => {
        const currentTimer = timers.get(key);
        if (currentTimer?.timer === timer) {
          timers.delete(key);
        }
        if (!activeRef.current || document.visibilityState !== "visible" || !document.hasFocus()) {
          return;
        }
        const live = latestRef.current.get(key);
        if (!live || live.version !== version) {
          return;
        }
        attemptedRef.current.set(key, { version, refreshToken: refreshTokenRef.current });
        if (inFlight.has(inFlightKey)) {
          return;
        }
        inFlight.add(inFlightKey);
        void ackNotificationAlert(key, true, live.lastOccurredAt)
          .then(() => {
            void queryClient.invalidateQueries({ queryKey: notificationKeys.alerts() });
          })
          .catch(() => {})
          .finally(() => {
            inFlight.delete(inFlightKey);
          });
      }, 1000);
      timers.set(key, { version, timer });
    }
  };

  useEffect(() => {
    activeRef.current = active;
    refreshTokenRef.current = refreshToken;
    const nextMap = new Map<string, SeenAlertMeta>();
    for (const item of items) {
      const key = item.dedupKey;
      if (!key || item.acknowledgedAt || nextMap.has(key)) continue;
      nextMap.set(key, {
        version: seenVersionForAlert(item),
        lastOccurredAt: item.lastOccurredAt,
      });
    }
    latestRef.current = nextMap;
    reconcileRef.current();
  }, [active, items, queryClient, refreshToken]);

  useEffect(() => {
    const timers = timersRef.current;
    const attempted = attemptedRef.current;
    if (!active) {
      for (const entry of timers.values()) {
        window.clearTimeout(entry.timer);
      }
      timers.clear();
      attempted.clear();
      return;
    }
    const onVisibilityOrFocus = () => reconcileRef.current();
    const onBlur = () => {
      for (const entry of timers.values()) {
        window.clearTimeout(entry.timer);
      }
      timers.clear();
    };
    document.addEventListener("visibilitychange", onVisibilityOrFocus);
    window.addEventListener("focus", onVisibilityOrFocus);
    window.addEventListener("blur", onBlur);
    return () => {
      for (const entry of timers.values()) {
        window.clearTimeout(entry.timer);
      }
      timers.clear();
      attempted.clear();
      document.removeEventListener("visibilitychange", onVisibilityOrFocus);
      window.removeEventListener("focus", onVisibilityOrFocus);
      window.removeEventListener("blur", onBlur);
    };
  }, [active, queryClient]);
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

/**
 * extractNotificationChannelID extracts a channel ID from a channel-scoped
 * faultDomain ("channel:<id>") or falls back to sourceID when faultDomain is absent.
 */
export function extractNotificationChannelID(item: {
  faultDomain?: string;
  sourceID?: string;
}): string | undefined {
  const domain = item.faultDomain?.trim();
  if (domain) {
    if (!domain.startsWith("channel:")) return undefined;
    const id = domain.slice("channel:".length).trim();
    return id || undefined;
  }
  const sourceID = item.sourceID?.trim();
  return sourceID || undefined;
}

/**
 * lookupCachedChannelIcon passively looks up a channel's custom icon from
 * QueryClient's already-cached sidebar or full channel lists without issuing
 * any network request.
 */
export function lookupCachedChannelIcon(
  queryClient: QueryClient,
  item: { faultDomain?: string; sourceID?: string },
): Channel["icon"] | undefined {
  const channelID = extractNotificationChannelID(item);
  if (!channelID) return undefined;
  const lists = [
    queryClient.getQueryData<Channel[]>(channelKeys.sidebar()),
    queryClient.getQueryData<Channel[]>(channelKeys.all()),
  ];
  for (const list of lists) {
    const found = list?.find((channel) => channel.id === channelID);
    if (found?.icon !== undefined) return found.icon;
  }
  return undefined;
}
