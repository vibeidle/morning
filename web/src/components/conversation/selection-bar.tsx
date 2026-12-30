import { Copy, FileCode2, X } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { Button } from "@/components/ui/button";

/**
 * SelectionBar replaces the composer while multi-select mode is active, offering
 * selected count, copy as plain text, copy as Markdown, and cancel.
 */
export function SelectionBar({
  count,
  onCopyText,
  onCopyMarkdown,
  onCancel,
}: {
  count: number;
  onCopyText: () => void;
  onCopyMarkdown: () => void;
  onCancel: () => void;
}) {
  useLocale();
  const disabled = count === 0;

  return (
    <div className="flex flex-wrap items-center justify-between gap-3 border-t bg-background px-4 py-3 docked:px-6">
      <div className="flex min-w-0 items-center gap-2.5 text-sm">
        <button
          type="button"
          onClick={onCancel}
          aria-label={conversationText.cancel}
          title={conversationText.cancel}
          className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <X className="size-4" aria-hidden />
        </button>
        <span className="font-medium text-foreground tabular">
          {formatMessage(conversationText.selectedCount, { count })}
        </span>
        <span className="hidden text-xs text-muted-foreground sm:inline">
          {conversationText.selectHint}
        </span>
      </div>

      <div className="flex shrink-0 items-center gap-2">
        <Button variant="outline" size="sm" disabled={disabled} onClick={onCopyMarkdown}>
          <FileCode2 className="size-3.5" aria-hidden />
          <span>{conversationText.copyMarkdown}</span>
        </Button>
        <Button size="sm" disabled={disabled} onClick={onCopyText}>
          <Copy className="size-3.5" aria-hidden />
          <span>{conversationText.copyText}</span>
        </Button>
      </div>
    </div>
  );
}
