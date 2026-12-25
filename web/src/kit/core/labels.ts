import { resolveKitLocale } from "./time";

const t = (zh: string, en: string): string => (/^zh\b/i.test(resolveKitLocale().trim()) ? zh : en);

/** Formats a byte count into human-readable B/KB/MB/GB units matching Morning host conventions. */
export function formatBytes(size?: number): string {
  if (size === undefined || !Number.isFinite(size) || size < 0) return "";
  const units = ["B", "KB", "MB", "GB"];
  let value = size;
  let unit = 0;
  while (value >= 1024 && unit < 3) {
    value /= 1024;
    unit += 1;
  }
  return `${value < 10 && unit > 0 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`;
}

/** Formats a positive duration in milliseconds as m:ss. */
export function formatDurationMs(ms?: number): string {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return "";
  const total = Math.round(ms / 1000);
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, "0")}`;
}

/** Localized micro-copy helpers resolved dynamically from the active Morning locale. */
export const kitLabels = {
  image: (): string => t("图片", "Image"),
  sticker: (): string => t("表情", "Sticker"),
  video: (): string => t("视频", "Video"),
  audio: (): string => t("语音", "Audio"),
  attachment: (): string => t("附件", "Attachment"),
  file: (): string => t("文件", "File"),
  retry: (): string => t("重试", "Retry"),
  close: (): string => t("关闭", "Close"),
  attachmentUnavailable: (): string => t("附件不可读取", "Attachment unavailable"),
  mediaUnavailable: (kindLabel: string): string => t(`${kindLabel}不可读取`, `${kindLabel} unavailable`),
  loadMediaFailed: (name: string): string => t(`${name}加载失败`, `Could not load ${name}`),
  viewFullImage: (name: string): string => t(`查看大图：${name}`, `View full image: ${name}`),
  playVideo: (name: string, details: string): string =>
    details ? t(`播放视频：${name}（${details}）`, `Play video: ${name} (${details})`) : t(`播放视频：${name}`, `Play video: ${name}`),
  separator: (): string => t("，", ", "),
  saveFailed: (): string => t("文件保存失败", "Could not save file"),
  attach: (): string => t("添加附件", "Attach file"),
  send: (): string => t("发送", "Send"),
  removeAttachment: (name: string): string => t(`移除附件：${name}`, `Remove attachment: ${name}`),
  uploadFailed: (): string => t("上传失败", "Upload failed"),
  inputLabel: (): string => t("输入内容", "Write text"),
};
