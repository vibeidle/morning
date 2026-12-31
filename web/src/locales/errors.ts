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
  "automation.target_missing": "The target library item no longer exists.",
  "storage.not_found": "Storage backend not found.",
  "view.changed": "The view changed. Reload and try again.",
  "view.digest_mismatch": "The view version no longer matches. Reload and try again.",
  "view.missing": "The requested view does not exist.",
  "plugin.denied": "The operation was denied by a plugin.",
  "plugin.view_changed": "The plugin view changed. Reload and try again.",
  "plugin.source_changed": "The plugin source changed. Reload and try again.",
  "plugin.updated": "Canceled because the plugin was updated; outcome unknown; no retry. Inspect the original receipt first.",
  "library.permission_denied": "You do not have permission to access this library item.",
  "library.etag_conflict": "This item was modified elsewhere. Refresh and try again.",
  "library.cell_conflict": "This cell was modified elsewhere. Review the latest value and try again.",
  "library.schema_changed": "The table schema changed. Refresh and try again.",
  "library.force_required": "Confirm the updated impact before applying this change.",
  "library.path_conflict": "An item already exists at that path.",
  "library.idempotency_conflict": "This request ID was already used with different parameters.",
  "library.key_conflict": "A duplicate key already exists.",
  "library.count_mismatch": "The affected item count changed. Review and confirm again.",
  "library.reference_in_use": "This item is still referenced elsewhere and cannot be removed.",
  "library.cursor_stale": "The list cursor expired. Reload the view to continue.",
  "library.last_view": "Cannot delete the last remaining view of a table.",
  "library.requires_atomic_patch": "Dependent edits require an atomic patch.",
  "library.context_required": "Patch insertion requires surrounding context or end-of-file.",
  "library.ambiguous_context": "Patch context matched multiple locations. Refresh and try again.",
  "library.context_not_found": "Patch context no longer matches the current document. Refresh and try again.",
  "library.ambiguous_match": "Multiple rows matched. Narrow the target and try again.",
  "library.canceled": "The library operation was canceled.",
  "library.expired_request": "This request or receipt has expired. Verify the write outcome first.",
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
  "library.permission_denied": "无权访问此资料库对象。",
  "library.etag_conflict": "此对象已在别处被修改，请刷新后重试。",
  "library.cell_conflict": "此单元格已在别处被修改，请查看最新值后重试。",
  "library.schema_changed": "表格结构已变更，请刷新后重试。",
  "library.force_required": "应用此变更前需要再次确认影响范围。",
  "library.path_conflict": "该路径下已存在同名对象。",
  "library.idempotency_conflict": "该请求 ID 已被用于不同的参数。",
  "library.key_conflict": "键值冲突，已存在相同键。",
  "library.count_mismatch": "受影响的对象数量已变化，请重新确认。",
  "library.reference_in_use": "此对象仍被其他位置引用，无法删除。",
  "library.cursor_stale": "列表游标已过期，请刷新视图后继续。",
  "library.last_view": "无法删除表格的最后一个视图。",
  "library.requires_atomic_patch": "存在依赖关系的编辑需要原子补丁模式。",
  "library.context_required": "补丁插入需要提供上下文或文件末尾标记。",
  "library.ambiguous_context": "补丁上下文匹配到多处位置，请刷新后重试。",
  "library.context_not_found": "补丁上下文与当前文档不匹配，请刷新后重试。",
  "library.ambiguous_match": "匹配到多条记录，请缩小目标范围后重试。",
  "library.canceled": "资料库操作已取消。",
  "library.expired_request": "请求或回执已过期，请先核对写入结果。",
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
 * All common.*, diagnostic-bearing library.*, and unknown codes return fallbackMessage directly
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
 * translateLibraryError resolves localized copy for library short codes (e.g. "etag_conflict")
 * or full "library.*" codes, returning fallbackMessage for unknown codes.
 */
export function translateLibraryError(shortCode: string, fallbackMessage?: string): string {
  if (!shortCode) return fallbackMessage ?? "";
  const code = shortCode.startsWith("library.") ? shortCode : `library.${shortCode}`;
  return translateApiError(code, undefined, fallbackMessage);
}
