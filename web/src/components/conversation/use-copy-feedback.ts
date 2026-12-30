import { useCallback, useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { copyTextToClipboard } from "@/lib/clipboard";
import { liveCopy } from "@/locales/operations-copy";
import { conversationText } from "@/locales/conversation";
import { shared } from "@/locales/shared";

/**
 * useCopyFeedback manages clipboard copy with automatic timer cleanup, error handling,
 * and optional toast notifications for single or keyed copy buttons.
 */
export function useCopyFeedback(options?: { toastSuccess?: boolean; durationMs?: number }) {
  const toastSuccess = options?.toastSuccess ?? false;
  const durationMs = options?.durationMs ?? 1500;
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  useEffect(() => {
    return () => {
      clearTimeout(timerRef.current);
    };
  }, []);

  const copy = useCallback(
    (text: string, key = "default") => {
      void copyTextToClipboard(text)
        .then(() => {
          clearTimeout(timerRef.current);
          setCopiedKey(key);
          if (toastSuccess) {
            toast.success(liveCopy(() => conversationText.copied));
          }
          timerRef.current = setTimeout(() => {
            setCopiedKey((curr) => (curr === key ? null : curr));
          }, durationMs);
        })
        .catch(() => {
          toast.error(liveCopy(() => shared.copyFailed));
        });
    },
    [toastSuccess, durationMs],
  );

  return {
    copied: copiedKey !== null,
    copiedKey,
    copy,
  };
}
