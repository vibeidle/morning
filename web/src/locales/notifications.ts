import { getLocale } from "./locale-state";

export const notificationsEnglish = {
  // Page titles
  alertsPageTitle: "Alerts",
  pageTitle: "Notifications",

  // C1 Alerts page
  alertsAllNormal: "No alerts",
  alertsDisabledOne: "1 type off",
  alertsDisabledMany: "{count} types off",
  alertsLoadingAria: "Loading alerts",
  alertsLoadError: "Couldn't load alerts",
  alertsRefreshError: "Couldn't refresh · Updated {time}",

  alertView: "View",
  alertViewAria: "View \"{title}\"",
  alertClear: "Clear",
  alertClearAria: "Clear \"{title}\"",
  alertClearTipAutomation: "Alerts again after {count} more failures in a row",
  alertClearTipAutomationOne: "Alerts again after the next failure",
  alertClearTipAutomationUnknown: "Alerts again after failing the set number of times in a row",
  alertClearTipOutbox: "Alerts again if another message fails",
  alertClearTipWebhook: "Alerts again if more events are dropped",
  alertAlreadyResolved: "This alert has already been resolved",

  // C1 Alert conditions
  conditionsTitle: "Alert conditions",
  condChannelOfflineTitle: "Channel offline",
  condChannelOfflineDesc: "Offline for more than 5 minutes",
  condAutomationFailuresTitle: "Repeated rule failures",
  condThresholdAria: "Failures in a row",
  condThresholdOptionOne: "1 time",
  condThresholdOptionMany: "{count} times",
  condOutboxFailedTitle: "Failed messages",
  condWebhookDropTitle: "Dropped webhook events",
  condRepeatRemindersTitle: "Repeat reminders until viewed",
  conditionsLoadError: "Couldn't load alert conditions",
  conditionsLoadingAria: "Loading alert conditions",

  // Structured alert titles
  alertTitleChannelOffline: "Channel {name} is offline",
  alertTitleAutomationFailuresOne: "Rule {name} failed",
  alertTitleAutomationFailuresMany: "Rule {name} failed {count} times in a row",
  alertTitleOutboxFailedChannelOne: "1 message to {name} failed",
  alertTitleOutboxFailedChannelMany: "{count} messages to {name} failed",
  alertTitleOutboxFailedGlobalOne: "1 message failed",
  alertTitleOutboxFailedGlobalMany: "{count} messages failed",
  alertTitleWebhookDropOne: "Webhook {name} dropped 1 event",
  alertTitleWebhookDropMany: "Webhook {name} dropped {count} events",

  // Alert second line
  metaForMinutes: "For {minutes}m",
  metaForHours: "For {hours}h {minutes}m",
  metaForDays: "For {days}d {hours}h",
  metaLastAt: "Last at {time}",
  offlineFailedOne: "1 message failed",
  offlineFailedMany: "{count} messages failed",

  // B2 Notifications page
  desktopTitle: "Desktop app notifications",
  desktopDeniedError: "Notifications are blocked. Allow morning in system settings.",
  desktopTestSent: "Test notification sent",
  desktopTestBrowserHint: "Sent. Check the desktop app.",
  soundTitle: "Sound",

  imTitle: "IM notifications",
  imPrimaryLabel: "Send to",
  imPrimaryRequired: "Select a chat",
  imFallbackLabel: "Fallback chat",
  imFallbackDuplicate: "Select a different chat",
  imSelectPlaceholder: "Select chat",
  imFallbackPlaceholder: "None",
  imSearchPlaceholder: "Search chats",
  imNoMatchingChats: "No matching chats",
  imLoadingChats: "Loading chats…",
  imChatTypeGroup: "Group",
  imChatTypeDirect: "Direct",
  imChannelOffline: "Offline",
  imClearSelection: "Clear selection",
  imTestQueued: "Sending test notification",
  imTestSent: "Test notification sent",

  // Source checkboxes
  sourcesHeading: "Notify me about",
  sourceOpsTitle: "Alerts",
  sourceAttentionTitle: "Needs attention",
  sourceCustomTitle: "Plugins & scripts",
  consumerSwitchAria: "{consumer}: {source}",

  // Test button
  sendTest: "Send test",
  sendTestAria: "Send test: {consumer}",
  testBlockedTip: "Available after you save",
  testSkippedReason: "Test notification skipped: {reason}",
  testFailedReason: "Test notification failed: {reason}",
  testFailedUnknown: "Delivery failed",

  // Shared load/save & footer
  configLoadingAria: "Loading notification settings",
  configLoadError: "Couldn't load notification settings",
  retry: "Retry",
  unsavedChanges: "Unsaved changes",
  cancel: "Cancel",
  save: "Save",
  savedToast: "Saved",
  saveFailed: "Couldn't save: {error}",
  discardTitle: "Discard unsaved changes?",
  discardConfirm: "Discard changes",
  discardCancel: "Keep editing",

  // Delivery history
  deliveriesTitle: "Delivery history",
  loadMore: "Load more",
  loadingMore: "Loading…",
  deliveryTitleDigestOne: "1 new alert",
  deliveryTitleDigestMany: "{count} new alerts",
  deliveryTitleChannelRecovered: "Channel {name} is back online",
  deliveryTitleRuleRecovered: "Rule {name} succeeded",
  deliveryTitleWebhookRecovered: "Webhook {name} drops cleared",
  deliveryTitleAttentionOne: "1 new item needs attention",
  deliveryTitleAttentionMany: "{count} new items need attention",
  deliveryTitleTest: "Test notification",

  statusSent: "Sent",
  statusSending: "Sending",
  statusNotSent: "Not sent",
  statusFailed: "Failed",
  channelDesktop: "Desktop",
  channelIM: "IM",
  errIMTargetOffline: "The chat's channel is offline",
  errIMExpired: "Canceled after 30 minutes undelivered",
  errOutboxCanceled: "Canceled",
  errOutboxFailed: "Outbox delivery failed",
  errOutboxUnavailable: "Outbox unavailable",
  errOutboxNotFound: "Outbox task not found",
  errUnknownCode: "Delivery error ({code})",

  // B3 Primary sidebar entry
  sidebarAlertsAriaOpenOne: "1 alert, {open} new",
  sidebarAlertsAriaOpenMany: "{total} alerts, {open} new",
  sidebarAlertsAriaAllSeenOne: "1 alert",
  sidebarAlertsAriaAllSeenMany: "{total} alerts",
  sidebarManageAlerts: "Manage alerts",
};

export const notificationsChinese: typeof notificationsEnglish = {
  // Page titles
  alertsPageTitle: "告警",
  pageTitle: "通知",

  // C1 Alerts page
  alertsAllNormal: "没有告警",
  alertsDisabledOne: "已关闭 1 类",
  alertsDisabledMany: "已关闭 {count} 类",
  alertsLoadingAria: "正在加载告警",
  alertsLoadError: "无法加载告警",
  alertsRefreshError: "刷新失败 · 更新于 {time}",

  alertView: "查看",
  alertViewAria: "查看「{title}」",
  alertClear: "清除",
  alertClearAria: "清除「{title}」",
  alertClearTipAutomation: "再次连续失败 {count} 次时告警",
  alertClearTipAutomationOne: "再次失败时告警",
  alertClearTipAutomationUnknown: "再次连续失败达到设定次数时告警",
  alertClearTipOutbox: "有新的失败时再次告警",
  alertClearTipWebhook: "有新的丢弃时再次告警",
  alertAlreadyResolved: "告警已恢复",

  // C1 Alert conditions
  conditionsTitle: "告警条件",
  condChannelOfflineTitle: "通道离线",
  condChannelOfflineDesc: "离线超过 5 分钟",
  condAutomationFailuresTitle: "规则连续失败",
  condThresholdAria: "连续失败次数",
  condThresholdOptionOne: "1 次",
  condThresholdOptionMany: "{count} 次",
  condOutboxFailedTitle: "消息发送失败",
  condWebhookDropTitle: "Webhook 丢弃事件",
  condRepeatRemindersTitle: "未查看时重复提醒",
  conditionsLoadError: "无法加载告警条件",
  conditionsLoadingAria: "正在加载告警条件",

  // Structured alert titles
  alertTitleChannelOffline: "{name} 通道离线",
  alertTitleAutomationFailuresOne: "{name} 规则连续失败 1 次",
  alertTitleAutomationFailuresMany: "{name} 规则连续失败 {count} 次",
  alertTitleOutboxFailedChannelOne: "{name} 有 1 条消息发送失败",
  alertTitleOutboxFailedChannelMany: "{name} 有 {count} 条消息发送失败",
  alertTitleOutboxFailedGlobalOne: "1 条消息发送失败",
  alertTitleOutboxFailedGlobalMany: "{count} 条消息发送失败",
  alertTitleWebhookDropOne: "{name} Webhook 丢弃了 1 条事件",
  alertTitleWebhookDropMany: "{name} Webhook 丢弃了 {count} 条事件",

  // Alert second line
  metaForMinutes: "已持续 {minutes} 分",
  metaForHours: "已持续 {hours} 小时 {minutes} 分",
  metaForDays: "已持续 {days} 天 {hours} 小时",
  metaLastAt: "最近一次 {time}",
  offlineFailedOne: "1 条消息发送失败",
  offlineFailedMany: "{count} 条消息发送失败",

  // B2 Notifications page
  desktopTitle: "桌面应用通知",
  desktopDeniedError: "系统未允许 morning 发送通知，请在系统设置中开启",
  desktopTestSent: "测试通知已发送",
  desktopTestBrowserHint: "已发送，请在桌面应用中查看",
  soundTitle: "提示音",

  imTitle: "IM 通知",
  imPrimaryLabel: "发送到",
  imPrimaryRequired: "请选择会话",
  imFallbackLabel: "备用会话",
  imFallbackDuplicate: "请选择另一个会话",
  imSelectPlaceholder: "选择会话",
  imFallbackPlaceholder: "不设置",
  imSearchPlaceholder: "搜索会话",
  imNoMatchingChats: "没有匹配的会话",
  imLoadingChats: "加载会话中…",
  imChatTypeGroup: "群聊",
  imChatTypeDirect: "私聊",
  imChannelOffline: "离线",
  imClearSelection: "清除选择",
  imTestQueued: "正在发送测试通知",
  imTestSent: "测试通知已发送",

  // Source checkboxes
  sourcesHeading: "通知内容",
  sourceOpsTitle: "告警",
  sourceAttentionTitle: "待确认",
  sourceCustomTitle: "插件与脚本",
  consumerSwitchAria: "{consumer}：{source}",

  // Test button
  sendTest: "发送测试",
  sendTestAria: "发送测试：{consumer}",
  testBlockedTip: "保存后可用",
  testSkippedReason: "测试通知未发送：{reason}",
  testFailedReason: "测试通知发送失败：{reason}",
  testFailedUnknown: "发送失败",

  // Shared load/save & footer
  configLoadingAria: "正在加载通知设置",
  configLoadError: "无法加载通知设置",
  retry: "重试",
  unsavedChanges: "未保存的更改",
  cancel: "取消",
  save: "保存",
  savedToast: "已保存",
  saveFailed: "未能保存：{error}",
  discardTitle: "放弃未保存的更改？",
  discardConfirm: "放弃更改",
  discardCancel: "继续编辑",

  // Delivery history
  deliveriesTitle: "发送记录",
  loadMore: "加载更多",
  loadingMore: "加载中…",
  deliveryTitleDigestOne: "1 条新告警",
  deliveryTitleDigestMany: "{count} 条新告警",
  deliveryTitleChannelRecovered: "{name} 通道已恢复",
  deliveryTitleRuleRecovered: "{name} 规则已恢复",
  deliveryTitleWebhookRecovered: "{name} Webhook 丢弃已清除",
  deliveryTitleAttentionOne: "1 条新的待确认",
  deliveryTitleAttentionMany: "{count} 条新的待确认",
  deliveryTitleTest: "测试通知",

  statusSent: "已发送",
  statusSending: "发送中",
  statusNotSent: "未发送",
  statusFailed: "失败",
  channelDesktop: "桌面",
  channelIM: "IM",
  errIMTargetOffline: "会话所在通道离线",
  errIMExpired: "超过 30 分钟未发出，已取消",
  errOutboxCanceled: "已取消",
  errOutboxFailed: "发件箱投递失败",
  errOutboxUnavailable: "发件箱不可用",
  errOutboxNotFound: "未找到对应的发件箱任务",
  errUnknownCode: "发送异常（{code}）",

  // B3 Primary sidebar entry
  sidebarAlertsAriaOpenOne: "1 项告警，{open} 项未查看",
  sidebarAlertsAriaOpenMany: "{total} 项告警，{open} 项未查看",
  sidebarAlertsAriaAllSeenOne: "1 项告警",
  sidebarAlertsAriaAllSeenMany: "{total} 项告警",
  sidebarManageAlerts: "管理告警",
};

export function nt<K extends keyof typeof notificationsEnglish>(key: K): (typeof notificationsEnglish)[K] {
  return getLocale() === "zh-Hans" ? notificationsChinese[key] : notificationsEnglish[key];
}
