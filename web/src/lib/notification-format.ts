import type { NotificationAlertResp, NotificationDeliveryResp } from "@/lib/notifications";
import { formatMessage } from "@/locales/format-message";
import { getLocale } from "@/locales/locale-state";
import { nt } from "@/locales/notifications";

export function formatAlertTimestamp(iso?: string, nowMs = Date.now()): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const now = new Date(nowMs);
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  const hhmm = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
  if (sameDay) return hhmm;
  if (getLocale() === "zh-Hans") {
    return `${d.getMonth() + 1}月${d.getDate()}日 ${hhmm}`;
  }
  const monthDay = d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
  return `${monthDay} ${hhmm}`;
}

export function formatDeliveryTimestamp(iso?: string, nowMs = Date.now()): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const now = new Date(nowMs);
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  const hhmmss = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
  if (sameDay) return hhmmss;
  if (getLocale() === "zh-Hans") {
    return `${d.getMonth() + 1}月${d.getDate()}日 ${hhmmss}`;
  }
  const monthDay = d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
  return `${monthDay} ${hhmmss}`;
}

export function formatDurationSince(iso?: string, nowMs = Date.now()): string {
  if (!iso) return "";
  const start = Date.parse(iso);
  if (!Number.isFinite(start)) return "";
  const mins = Math.max(1, Math.floor((nowMs - start) / 60_000));
  if (mins < 60) return formatMessage(nt("metaForMinutes"), { minutes: mins });
  const hours = Math.floor(mins / 60);
  const remMins = mins % 60;
  if (hours < 24) return formatMessage(nt("metaForHours"), { hours, minutes: remMins });
  const days = Math.floor(hours / 24);
  const remHours = hours % 24;
  return formatMessage(nt("metaForDays"), { days, hours: remHours });
}

export function formatAlertTitle(item: Pick<NotificationAlertResp, "kind" | "sourceName" | "sourceID" | "occurrenceCount" | "title">): string {
  const name = item.sourceName || item.sourceID || "";
  const count = Math.max(1, item.occurrenceCount ?? 1);
  switch (item.kind) {
    case "channel_offline":
      return formatMessage(nt("alertTitleChannelOffline"), { name });
    case "automation_failures":
      return formatMessage(nt("alertTitleAutomationFailures"), { name, count });
    case "outbox_failed":
      return count === 1
        ? nt("alertTitleOutboxFailedOne")
        : formatMessage(nt("alertTitleOutboxFailedMany"), { count });
    case "webhook_drop":
      return count === 1
        ? formatMessage(nt("alertTitleWebhookDropOne"), { name })
        : formatMessage(nt("alertTitleWebhookDropMany"), { name, count });
    default:
      return item.title || "";
  }
}

export function formatFaultDomainLabel(item: Pick<NotificationAlertResp, "faultDomain" | "sourceName" | "sourceID">): string {
  const domain = item.faultDomain || "";
  const name = item.sourceName || item.sourceID || "";
  if (domain.startsWith("channel:")) {
    return formatMessage(nt("domainChannel"), { name });
  }
  if (domain.startsWith("automation:")) {
    return formatMessage(nt("domainRule"), { name });
  }
  if (domain.startsWith("webhook:")) {
    return formatMessage(nt("domainWebhook"), { name });
  }
  return nt("domainOutboxGlobal");
}

export function formatAlertBaseFact(item: NotificationAlertResp, nowMs = Date.now()): string {
  switch (item.kind) {
    case "channel_offline":
      return formatDurationSince(item.firstTriggeredAt, nowMs);
    case "automation_failures": {
      const t = formatAlertTimestamp(item.lastOccurredAt || item.firstTriggeredAt, nowMs);
      return t ? formatMessage(nt("metaLastFailure"), { time: t }) : "";
    }
    case "outbox_failed": {
      const t = formatAlertTimestamp(item.firstTriggeredAt, nowMs);
      return t ? formatMessage(nt("metaFirst"), { time: t }) : "";
    }
    case "webhook_drop": {
      const t = formatAlertTimestamp(item.lastOccurredAt || item.firstTriggeredAt, nowMs);
      return t ? formatMessage(nt("metaLastDrop"), { time: t }) : "";
    }
    default:
      return item.summary || "";
  }
}

export function hasNewOccurrenceAfterAck(item: NotificationAlertResp): boolean {
  if (!item.acknowledgedAt || !item.lastOccurredAt) return false;
  const ackTs = Date.parse(item.acknowledgedAt);
  const occTs = Date.parse(item.lastOccurredAt);
  return Number.isFinite(ackTs) && Number.isFinite(occTs) && occTs > ackTs;
}

export function formatAlertFacts(item: NotificationAlertResp, nowMs = Date.now()): string {
  const acked = Boolean(item.acknowledgedAt);
  if (acked && hasNewOccurrenceAfterAck(item)) {
    const ackTime = formatAlertTimestamp(item.acknowledgedAt, nowMs);
    const lastTime = formatAlertTimestamp(item.lastOccurredAt, nowMs);
    return [
      formatMessage(nt("metaAcknowledged"), { time: ackTime }),
      formatMessage(nt("metaNewFailuresSince"), { time: lastTime }),
    ]
      .filter(Boolean)
      .join(" · ");
  }

  const parts: string[] = [];
  const baseFact = formatAlertBaseFact(item, nowMs);
  if (baseFact) parts.push(baseFact);

  if (acked) {
    parts.push(formatMessage(nt("metaAcknowledged"), { time: formatAlertTimestamp(item.acknowledgedAt, nowMs) }));
    parts.push(nt("metaNoMoreReminders"));
  } else if (item.lastNotifiedAt) {
    parts.push(formatMessage(nt("metaLastAlert"), { time: formatAlertTimestamp(item.lastNotifiedAt, nowMs) }));
  }
  return parts.join(" · ");
}

export function formatAlertPopoverSubtitle(item: NotificationAlertResp, nowMs = Date.now()): string {
  const parts: string[] = [];
  if (item.acknowledgedAt) {
    parts.push(formatMessage(nt("metaAcknowledged"), { time: formatAlertTimestamp(item.acknowledgedAt, nowMs) }));
  } else {
    const baseFact = formatAlertBaseFact(item, nowMs);
    if (baseFact) parts.push(baseFact);
  }
  const sup = item.suppressedCount ?? 0;
  if (sup > 0) {
    parts.push(
      sup === 1
        ? nt("suppressedShortOne")
        : formatMessage(nt("suppressedShortMany"), { count: sup }),
    );
  }
  return parts.join(" · ");
}

export function formatSuppressedOutboxText(count: number): string {
  return count === 1
    ? nt("suppressedOutboxOne")
    : formatMessage(nt("suppressedOutboxMany"), { count });
}

export function actionLabelForAlert(kind?: string): string {
  switch (kind) {
    case "channel_offline":
      return nt("actionViewChannel");
    case "automation_failures":
      return nt("actionViewRule");
    case "outbox_failed":
      return nt("actionViewOutbox");
    case "webhook_drop":
      return nt("actionViewWebhook");
    default:
      return nt("actionViewDetails");
  }
}

export function clearTipForAlert(kind?: string, automationThreshold?: number): string {
  switch (kind) {
    case "automation_failures": {
      if (
        typeof automationThreshold !== "number" ||
        !Number.isFinite(automationThreshold) ||
        automationThreshold < 1
      ) {
        return nt("alertClearTipAutomationUnknown");
      }
      const count = Math.trunc(automationThreshold);
      return count === 1
        ? nt("alertClearTipAutomationOne")
        : formatMessage(nt("alertClearTipAutomation"), { count });
    }
    case "outbox_failed":
      return nt("alertClearTipOutbox");
    case "webhook_drop":
      return nt("alertClearTipWebhook");
    default:
      return "";
  }
}

export function alertDestinationHref(item: Pick<NotificationAlertResp, "kind" | "sourceID" | "link">): string {
  if (item.link && item.link.startsWith("/")) return item.link;
  switch (item.kind) {
    case "channel_offline":
      return item.sourceID ? `/channels/${item.sourceID}/info` : "/channels";
    case "automation_failures":
      return item.sourceID ? `/automations/${item.sourceID}` : "/automations";
    case "outbox_failed":
      return item.sourceID ? `/outbox?status=failed&channelID=${item.sourceID}` : "/outbox?status=failed";
    case "webhook_drop":
      return item.sourceID ? `/webhooks/${item.sourceID}` : "/webhooks";
    default:
      return "/admin/alerts";
  }
}

export function formatDeliveryTitle(item: NotificationDeliveryResp): string {
  if (item.category === "test") {
    return nt("deliveryTitleTest");
  }
  if (item.category === "attention") {
    const count = Math.max(1, item.itemCount ?? 1);
    return count === 1
      ? nt("deliveryTitleAttentionOne")
      : formatMessage(nt("deliveryTitleAttentionMany"), { count });
  }
  if (item.category === "ops") {
    if (item.alertEventType === "digest") {
      return formatMessage(nt("deliveryTitleDigest"), { count: Math.max(1, item.itemCount ?? 1) });
    }
    const name = item.sourceName || "";
    if (item.alertEventType === "resolved") {
      switch (item.kind) {
        case "channel_offline":
          return formatMessage(nt("deliveryTitleChannelRecovered"), { name });
        case "automation_failures":
          return formatMessage(nt("deliveryTitleRuleRecovered"), { name });
        case "webhook_drop":
          return formatMessage(nt("deliveryTitleWebhookRecovered"), { name });
        default:
          return item.title || "";
      }
    }
    if (
      item.kind === "channel_offline" ||
      item.kind === "automation_failures" ||
      item.kind === "outbox_failed" ||
      item.kind === "webhook_drop"
    ) {
      return formatAlertTitle({
        kind: item.kind,
        sourceName: name,
        sourceID: "",
        occurrenceCount: Math.max(1, item.itemCount ?? 1),
        title: item.title,
      });
    }
  }
  return item.title || "";
}

export function humanizeDeliveryError(code?: string): string {
  if (!code) return "";
  switch (code) {
    case "im_target_offline":
      return nt("errIMTargetOffline");
    case "im_expired":
      return nt("errIMExpired");
    case "outbox_canceled":
      return nt("errOutboxCanceled");
    case "outbox_failed":
      return nt("errOutboxFailed");
    case "outbox_unavailable":
      return nt("errOutboxUnavailable");
    case "outbox_not_found":
      return nt("errOutboxNotFound");
    default:
      if (/^[a-z0-9_]+$/.test(code)) {
        return formatMessage(nt("errUnknownCode"), { code });
      }
      return code;
  }
}
