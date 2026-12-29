import { ArrowUpRight, Check, Copy } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { copyTextToClipboard } from "@/lib/clipboard";
import type { KeyboardButton } from "@/lib/message-payload";

/**
 * InlineKeyboard renders interactive bot/message button grids: url buttons open external links,
 * copy buttons copy text with feedback, and callback buttons stay honestly read-only.
 */
export function InlineKeyboard({ rows }: { rows: readonly (readonly KeyboardButton[])[] }) {
  useLocale();
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  if (rows.length === 0) return null;

  return (
    <div className="grid w-full max-w-[380px] gap-1.5 pt-0.5">
      {rows.map((row, rowIdx) => (
        <div
          key={rowIdx}
          style={{ gridTemplateColumns: `repeat(${row.length}, minmax(0, 1fr))` }}
          className="grid gap-1.5"
        >
          {row.map((btn, colIdx) => {
            const key = `${rowIdx}-${colIdx}`;
            if (btn.kind === "url" && btn.url) {
              return (
                <a
                  key={key}
                  href={btn.url}
                  target="_blank"
                  rel="noreferrer noopener"
                  className="inline-flex min-h-8 items-center justify-center gap-1.5 rounded-control border bg-card px-2.5 py-1.5 text-xs font-medium text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
                >
                  <span className="truncate">{btn.text}</span>
                  <ArrowUpRight className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                </a>
              );
            }
            if (btn.kind === "copy" && btn.copyText) {
              const isCopied = copiedKey === key;
              return (
                <button
                  key={key}
                  type="button"
                  onClick={() => {
                    void copyTextToClipboard(btn.copyText!).then(() => {
                      setCopiedKey(key);
                      toast.success(conversationText.copied);
                      setTimeout(() => setCopiedKey((curr) => (curr === key ? null : curr)), 1500);
                    });
                  }}
                  className="inline-flex min-h-8 items-center justify-center gap-1.5 rounded-control border bg-card px-2.5 py-1.5 text-xs font-medium text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
                >
                  <span className="truncate">{btn.text}</span>
                  {isCopied ? (
                    <Check className="size-3 shrink-0 text-success" aria-hidden />
                  ) : (
                    <Copy className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                  )}
                </button>
              );
            }
            return (
              <button
                key={key}
                type="button"
                disabled
                title={conversationText.callbackReadOnly}
                className="inline-flex min-h-8 cursor-default items-center justify-center gap-1.5 rounded-control border border-dashed bg-muted/40 px-2.5 py-1.5 text-xs font-medium text-muted-foreground"
              >
                <span className="truncate">{btn.text}</span>
              </button>
            );
          })}
        </div>
      ))}
    </div>
  );
}
