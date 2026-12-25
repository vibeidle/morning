import { getLocale } from "./locale-state";

export const operationsControlsEnglish = {
  actionsFor: "Actions for {name}",
  useDefaultModel: "Use default model",
  notCurrentlyConfigured: "(not currently configured)",
  modelRouteConflict: "Conflicts with literal model ID “{id}”",
  searchIdsOrNames: "Search IDs or names",
  noMatches: "No matches",
  otherGroup: "Other",
  reasoning: "Reasoning",
  vision: "Vision",
  remove: "Remove {name}",
  add: "Add",
  invalidFormat: "Invalid format",
  theSourceReturnedAnIncompletePageCursor: "The source returned an incomplete page cursor",
  theSourceReturnedAnEmpty: "The source returned an empty page but indicated more results",
  theSourcePageCursorRepeatedOrLooped: "The source page cursor repeated or looped",
  content: "Content",
  mustBeValidJson: "{label} must be valid JSON",
  mustBeAJsonObject: "{label} must be a JSON object",
};

export const operationsControlsChinese: typeof operationsControlsEnglish = {
  actionsFor: "{name} 的操作",
  useDefaultModel: "使用默认模型",
  notCurrentlyConfigured: "（当前未添加）",
  modelRouteConflict: "与字面模型 ID「{id}」冲突，无法直接选择",
  searchIdsOrNames: "搜索 ID 或名称",
  noMatches: "没有匹配项",
  otherGroup: "其他",
  reasoning: "推理",
  vision: "视觉",
  remove: "移除 {name}",
  add: "添加",
  invalidFormat: "格式不符合要求",
  theSourceReturnedAnIncompletePageCursor: "来源返回了不完整的分页游标",
  theSourceReturnedAnEmpty: "来源在仍有下一页时返回了空页",
  theSourcePageCursorRepeatedOrLooped: "来源分页游标重复或成环",
  content: "内容",
  mustBeValidJson: "{label}必须是有效的 JSON",
  mustBeAJsonObject: "{label}必须是 JSON 对象",
};

export const operationsControlsText = new Proxy(operationsControlsEnglish, {
  get: (target, key: keyof typeof operationsControlsEnglish) => getLocale() === "zh-Hans" ? operationsControlsChinese[key] : target[key],
});
