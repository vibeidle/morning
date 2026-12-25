import { formatBytes } from "@/lib/utils";
import { formatMessage } from "./format-message";
import { getLocale } from "./locale-state";

export type ErrorMessageParams = Readonly<Record<string, string | number>>;

export const errorsEnglish = {
  "auth.invalid_credentials": "Invalid API key.",
  "auth.key_disabled": "This API key is disabled.",
  "auth.session_expired": "Your session has expired. Sign in again.",
  "auth.admin_required": "Administrator permission is required.",
  "file.too_large": "File exceeds the {maxBytes} limit.",
  "channel.offline": "Channel is offline. Reconnect it and try again.",
  "channel.tool_not_found": "This Channel does not provide the requested tool.",
  "channel.action_required": "Manual action is required on the source account before retrying.",
  "link.paused": "The remote device has paused this connection.",
  "automation.target_missing": "The target workspace item no longer exists.",
  "storage.not_found": "Storage backend not found.",
  "view.changed": "The view changed. Reload and try again.",
  "view.digest_mismatch": "The view version no longer matches. Reload and try again.",
  "view.missing": "The requested view does not exist.",
  "plugin.denied": "The operation was denied by a plugin.",
  "plugin.view_changed": "The plugin view changed. Reload and try again.",
  "plugin.source_changed": "The plugin source changed. Reload and try again.",
  "plugin.updated": "Canceled because the plugin was updated; outcome unknown; no retry. Inspect the original receipt first.",
  "workspace.permission_denied": "You do not have permission to access this workspace item.",
  "workspace.etag_conflict": "This item was modified elsewhere. Refresh and try again.",
  "workspace.cell_conflict": "This cell was modified elsewhere. Review the latest value and try again.",
  "workspace.schema_changed": "The table schema changed. Refresh and try again.",
  "workspace.force_required": "Confirm the updated impact before applying this change.",
  "workspace.path_conflict": "An item already exists at that path.",
  "workspace.idempotency_conflict": "This request ID was already used with different parameters.",
  "workspace.key_conflict": "A duplicate key already exists.",
  "workspace.count_mismatch": "The affected item count changed. Review and confirm again.",
  "workspace.reference_in_use": "This item is still referenced elsewhere and cannot be removed.",
  "workspace.cursor_stale": "The list cursor expired. Reload the view to continue.",
  "workspace.last_view": "Cannot delete the last remaining view of a table.",
  "workspace.requires_atomic_patch": "Dependent edits require an atomic patch.",
  "workspace.context_required": "Patch insertion requires surrounding context or end-of-file.",
  "workspace.ambiguous_context": "Patch context matched multiple locations. Refresh and try again.",
  "workspace.context_not_found": "Patch context no longer matches the current document. Refresh and try again.",
  "workspace.ambiguous_match": "Multiple rows matched. Narrow the target and try again.",
  "workspace.canceled": "The workspace operation was canceled.",
  "workspace.expired_request": "This request or receipt has expired. Verify the write outcome first.",
} as const;

export type ErrorCode = keyof typeof errorsEnglish;

export const errorsChinese: Record<ErrorCode, string> = {
  "auth.invalid_credentials": "API 密钥无效。",
  "auth.key_disabled": "此 API 密钥已禁用。",
  "auth.session_expired": "登录会话已过期，请重新登录。",
  "auth.admin_required": "需要管理员权限。",
  "file.too_large": "文件大小超过 {maxBytes} 上限。",
  "channel.offline": "Channel 当前离线，请重新连接后再试。",
  "channel.tool_not_found": "该 Channel 未提供请求的工具。",
  "channel.action_required": "请先在源账号完成人工确认后再重试。",
  "link.paused": "对方已暂停连接。对方重新允许后会自动恢复。",
  "automation.target_missing": "目标资料库对象已不存在。",
  "storage.not_found": "未找到指定的存储后端。",
  "view.changed": "视图已变更，请刷新后重试。",
  "view.digest_mismatch": "视图版本校验不匹配，请刷新后重试。",
  "view.missing": "请求的视图不存在。",
  "plugin.denied": "此操作被插件拒绝。",
  "plugin.view_changed": "插件视图已变更，请刷新后重试。",
  "plugin.source_changed": "插件源已变更，请刷新后重试。",
  "plugin.updated": "插件更新已取消此次调用，结果未知，请勿重试，请先核查原回执。",
  "workspace.permission_denied": "无权访问此资料库对象。",
  "workspace.etag_conflict": "此对象已在别处被修改，请刷新后重试。",
  "workspace.cell_conflict": "此单元格已在别处被修改，请查看最新值后重试。",
  "workspace.schema_changed": "表格结构已变更，请刷新后重试。",
  "workspace.force_required": "应用此变更前需要再次确认影响范围。",
  "workspace.path_conflict": "该路径下已存在同名对象。",
  "workspace.idempotency_conflict": "该请求 ID 已被用于不同的参数。",
  "workspace.key_conflict": "键值冲突，已存在相同键。",
  "workspace.count_mismatch": "受影响的对象数量已变化，请重新确认。",
  "workspace.reference_in_use": "此对象仍被其他位置引用，无法删除。",
  "workspace.cursor_stale": "列表游标已过期，请刷新视图后继续。",
  "workspace.last_view": "无法删除表格的最后一个视图。",
  "workspace.requires_atomic_patch": "存在依赖关系的编辑需要原子补丁模式。",
  "workspace.context_required": "补丁插入需要提供上下文或文件末尾标记。",
  "workspace.ambiguous_context": "补丁上下文匹配到多处位置，请刷新后重试。",
  "workspace.context_not_found": "补丁上下文与当前文档不匹配，请刷新后重试。",
  "workspace.ambiguous_match": "匹配到多条记录，请缩小目标范围后重试。",
  "workspace.canceled": "资料库操作已取消。",
  "workspace.expired_request": "请求或回执已过期，请先核对写入结果。",
};

const slotPattern = /\{([A-Za-z_]\w*)\}/g;

function hasAllSlots(template: string, params?: ErrorMessageParams): boolean {
  for (const match of template.matchAll(slotPattern)) {
    const name = match[1];
    if (!params || !Object.hasOwn(params, name)) return false;
  }
  return true;
}

/**
 * translateApiError resolves localized copy for known fixed-copy domain error IDs.
 * All common.*, diagnostic-bearing workspace.*, and unknown codes return fallbackMessage directly
 * so specific server English details are never overwritten by generic copy.
 */
export function translateApiError(
  code: string,
  params?: ErrorMessageParams,
  fallbackMessage?: string,
): string {
  const fallback = fallbackMessage ?? "";
  if (!code || code.startsWith("common.") || !Object.hasOwn(errorsEnglish, code)) {
    return fallback || code;
  }
  const key = code as ErrorCode;
  const locale = getLocale();
  const template = locale === "zh-Hans" ? errorsChinese[key] : errorsEnglish[key];
  if (!hasAllSlots(template, params)) {
    return fallback || code;
  }
  if (key === "file.too_large" && typeof params?.maxBytes === "number" && Number.isFinite(params.maxBytes) && params.maxBytes >= 0) {
    return formatMessage(template, { ...params, maxBytes: formatBytes(params.maxBytes) });
  }
  return params ? formatMessage(template, params) : template;
}

/**
 * translateWorkspaceError resolves localized copy for workspace short codes (e.g. "etag_conflict")
 * or full "workspace.*" codes, returning fallbackMessage for unknown codes.
 */
export function translateWorkspaceError(shortCode: string, fallbackMessage?: string): string {
  if (!shortCode) return fallbackMessage ?? "";
  const code = shortCode.startsWith("workspace.") ? shortCode : `workspace.${shortCode}`;
  return translateApiError(code, undefined, fallbackMessage);
}
