import { ArrowLeft, ChevronRight, MessagesSquare } from "lucide-react";
import { useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import { Avatar } from "@/components/ui/display";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import type { Media, Message } from "@/lib/api";
import {
  PAYLOAD_LIMITS,
  forwardRecordCount,
  payloadOf,
  type MediaHint,
} from "@/lib/message-payload";
import { withoutCoversEnriched } from "@/lib/timeline";
import { formatDateTime } from "@/lib/utils";
import {
  ConversationLightboxContext,
  useConversationLightbox,
  type LightboxMediaItem,
  type OpenLightboxOptions,
} from "../lightbox-context";
import { MediaLightbox } from "../media/media-lightbox";
import { MediaView, MessageMedia, MessageMediaHints } from "../media/media-view";
import { RichText } from "../rich-text";

export type ForwardNode = NonNullable<Message["submessages"]>[number];

type ForwardFrame = {
  title: string;
  items: readonly ForwardNode[];
};

const NO_MEDIA: Media[] = [];

/**
 * ForwardDialog displays merged forwarded messages in a navigable breadcrumb modal up to depth 8.
 * Opening a lightbox hides the dialog, saves scroll & focus, and restores them on lightbox close
 * so two modal dialogs are never mounted at once.
 */
export function ForwardDialog({
  open,
  onOpenChange,
  title,
  items,
  channelID,
  fallbackContent,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  items: readonly ForwardNode[];
  channelID?: string;
  fallbackContent?: string;
}) {
  useLocale();
  const parentLightbox = useConversationLightbox();
  const parentMedia = useContext(MessageMedia);
  const [stack, setStack] = useState<ForwardFrame[]>([{ title, items }]);
  const [suspended, setSuspended] = useState(false);
  const [localLightbox, setLocalLightbox] = useState<{
    items: LightboxMediaItem[];
    startIndex: number;
    options?: OpenLightboxOptions;
  } | null>(null);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const savedScrollTopRef = useRef(0);
  const savedFocusRef = useRef<HTMLElement | null>(null);
  const savedTriggerRef = useRef<{ itemKey: string; buttonIndex: number } | null>(null);

  useEffect(() => {
    if (open) {
      setStack([{ title, items }]);
      setSuspended(false);
    }
  }, [open, title, items]);

  useEffect(() => {
    if (!open || suspended) return;
    const savedScroll = savedScrollTopRef.current;
    const savedFocus = savedFocusRef.current;
    const savedTrigger = savedTriggerRef.current;
    if (savedScroll === 0 && !savedFocus && !savedTrigger) return;
    let raf2 = 0;
    const raf1 = requestAnimationFrame(() => {
      if (scrollRef.current && savedScroll > 0) {
        scrollRef.current.scrollTop = savedScroll;
      }
      const focusTarget = () => {
        if (savedFocus && savedFocus.isConnected) {
          savedFocus.focus();
          return;
        }
        if (savedTrigger && scrollRef.current) {
          const host = scrollRef.current.querySelector<HTMLElement>(
            `[data-fwd-item="${CSS.escape(savedTrigger.itemKey)}"]`,
          );
          const buttons = host?.querySelectorAll<HTMLButtonElement>("button");
          const btn = buttons?.[savedTrigger.buttonIndex] ?? buttons?.[0];
          if (btn) {
            btn.disabled = false;
            btn.focus();
          }
        }
      };
      focusTarget();
      raf2 = requestAnimationFrame(() => {
        focusTarget();
        savedScrollTopRef.current = 0;
        savedFocusRef.current = null;
        savedTriggerRef.current = null;
      });
    });
    return () => {
      cancelAnimationFrame(raf1);
      cancelAnimationFrame(raf2);
    };
  }, [open, suspended]);

  const handleOpenLightbox = useCallback(
    (lbItems: LightboxMediaItem[], startIndex = 0, options?: OpenLightboxOptions) => {
      savedScrollTopRef.current = scrollRef.current?.scrollTop ?? 0;
      const activeEl = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      savedFocusRef.current = activeEl;
      const itemContainer = activeEl?.closest<HTMLElement>("[data-fwd-item]");
      const itemKey = itemContainer?.getAttribute("data-fwd-item");
      if (itemContainer && itemKey && activeEl) {
        const buttons = Array.from(itemContainer.querySelectorAll("button"));
        const btnIdx = Math.max(0, buttons.indexOf(activeEl as HTMLButtonElement));
        savedTriggerRef.current = { itemKey, buttonIndex: btnIdx };
      } else {
        savedTriggerRef.current = null;
      }
      setSuspended(true);
      const restore = () => {
        options?.onClose?.();
        setSuspended(false);
      };
      if (parentLightbox) {
        parentLightbox.openLightbox(lbItems, startIndex, {
          ...options,
          onClose: restore,
        });
      } else {
        setLocalLightbox({
          items: lbItems,
          startIndex,
          options: { ...options, onClose: restore },
        });
      }
    },
    [parentLightbox],
  );

  const handleCloseLightbox = useCallback(() => {
    if (parentLightbox) {
      parentLightbox.closeLightbox();
    } else {
      setLocalLightbox((curr) => {
        curr?.options?.onClose?.();
        return null;
      });
    }
    setSuspended(false);
  }, [parentLightbox]);

  const lightboxController = useMemo(
    () => ({
      openLightbox: handleOpenLightbox,
      closeLightbox: handleCloseLightbox,
    }),
    [handleOpenLightbox, handleCloseLightbox],
  );

  const current = stack[stack.length - 1] ?? { title, items };
  const depth = stack.length;

  return (
    <>
      <Dialog
        open={open && !suspended}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !suspended) {
            onOpenChange(false);
          }
        }}
      >
        <DialogContent className="flex max-h-[82dvh] max-w-2xl flex-col gap-0 overflow-hidden p-0">
          <div className="flex items-center gap-2 border-b px-5 py-3.5 pr-12">
            {depth > 1 && (
              <button
                type="button"
                onClick={() => setStack((prev) => prev.slice(0, -1))}
                aria-label={conversationText.backLevel}
                className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <ArrowLeft className="size-4" aria-hidden />
              </button>
            )}
            <DialogHeader
              title={
                <span className="flex items-center gap-2">
                  <MessagesSquare className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                  <span className="truncate">{current.title || messageText.chatHistory}</span>
                </span>
              }
            />
          </div>

          {depth > 1 && (
            <nav
              aria-label={messageText.chatHistory}
              className="flex items-center gap-1 overflow-x-auto border-b bg-muted/30 px-5 py-1.5 text-xs text-muted-foreground"
            >
              {stack.map((frame, idx) => (
                <span key={`${frame.title}-${idx}`} className="flex shrink-0 items-center gap-1">
                  {idx > 0 && <ChevronRight className="size-3" aria-hidden />}
                  <button
                    type="button"
                    onClick={() => setStack((prev) => prev.slice(0, idx + 1))}
                    className={
                      idx === stack.length - 1
                        ? "font-medium text-foreground"
                        : "hover:text-foreground hover:underline"
                    }
                  >
                    {frame.title || messageText.chatHistory}
                  </button>
                </span>
              ))}
            </nav>
          )}

          <ConversationLightboxContext.Provider value={lightboxController}>
            <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto px-5 py-3">
              {current.items.length === 0 ? (
                <div className="py-6 text-sm text-muted-foreground">
                  {fallbackContent ? (
                    <RichText text={fallbackContent} channelID={channelID} />
                  ) : (
                    conversationText.noRecordsProvided
                  )}
                </div>
              ) : (
                <ol className="divide-y divide-border-subtle">
                  {current.items.map((item, idx) => {
                    const itemPayload = payloadOf(item.payload);
                    const hasItemEntities = Array.isArray(itemPayload.entities);
                    const rawBound = (item.media ?? NO_MEDIA).map((m, mIdx) => ({
                      messageID: item.id || `fwd-${idx}`,
                      media: m,
                      hint: itemPayload.mediaHints?.[mIdx],
                    }));
                    const itemHintsMap = new Map<string, MediaHint>();
                    for (const entry of rawBound) {
                      if (entry.media.url && entry.hint) itemHintsMap.set(entry.media.url, entry.hint);
                    }
                    const enriched = withoutCoversEnriched(rawBound).filter(
                      (entry) => hasItemEntities || !entry.media.url || !item.content?.includes(entry.media.url),
                    );
                    const nestedItems = item.submessages ?? [];
                    const isNestedForward = item.type === "forward" || nestedItems.length > 0;
                    const nestedTitle = itemPayload.forward?.title || messageText.chatHistory;
                    const nestedCount = forwardRecordCount(
                      { submessages: nestedItems, submessageCount: item.submessageCount },
                      itemPayload.forward,
                    );
                    const itemKey = `${depth}:${item.id || idx}`;

                    return (
                      <li key={item.id || idx} data-fwd-item={itemKey} className="flex gap-3 py-3">
                        <Avatar
                          name={item.senderName || item.senderID || messageText.unknownSender}
                          id={item.senderID || item.senderName}
                          size={28}
                        />
                        <div className="grid min-w-0 flex-1 gap-1.5">
                          <div className="flex items-baseline gap-2 text-xs">
                            <span className="truncate font-medium text-foreground">
                              {item.senderName || item.senderID || messageText.unknownSender}
                            </span>
                            {item.time && (
                              <time className="shrink-0 text-muted-foreground tabular">
                                {formatDateTime(item.time) || item.time}
                              </time>
                            )}
                          </div>

                          {enriched.length > 0 && (
                            <div className="grid gap-1.5">
                              {enriched.map((entry, mIdx) => (
                                <MediaView
                                  key={`${entry.media.url}-${mIdx}`}
                                  media={entry.media}
                                  hint={entry.hint}
                                  transcript={itemPayload.transcript}
                                  transcriptState={itemPayload.transcriptState}
                                />
                              ))}
                            </div>
                          )}

                          {isNestedForward ? (
                            depth < PAYLOAD_LIMITS.forwardDepth && nestedItems.length > 0 ? (
                              <button
                                type="button"
                                onClick={() =>
                                  setStack((prev) => [...prev, { title: nestedTitle, items: nestedItems }])
                                }
                                className="flex w-full max-w-[360px] items-center justify-between gap-2 rounded-card border bg-muted/40 px-3 py-2 text-left text-xs transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
                              >
                                <span className="flex min-w-0 items-center gap-2 font-medium text-foreground">
                                  <MessagesSquare className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                                  <span className="truncate">{nestedTitle}</span>
                                </span>
                                <span className="shrink-0 text-muted-foreground tabular">
                                  {nestedCount !== undefined ? nestedCount : nestedItems.length}
                                </span>
                              </button>
                            ) : (
                              <p className="text-xs text-muted-foreground">
                                {depth >= PAYLOAD_LIMITS.forwardDepth
                                  ? conversationText.forwardDepthLimit
                                  : nestedTitle}
                              </p>
                            )
                          ) : (
                            item.content && (
                              <div className="text-sm text-foreground">
                                <MessageMedia.Provider value={item.media?.length ? item.media : parentMedia}>
                                  <MessageMediaHints.Provider value={itemHintsMap}>
                                    <RichText
                                      text={item.content}
                                      entities={itemPayload.entities}
                                      channelID={channelID}
                                      mediaType={item.type}
                                    />
                                  </MessageMediaHints.Provider>
                                </MessageMedia.Provider>
                              </div>
                            )
                          )}
                        </div>
                      </li>
                    );
                  })}
                </ol>
              )}
            </div>
          </ConversationLightboxContext.Provider>
        </DialogContent>
      </Dialog>

      {!parentLightbox && localLightbox && (
        <MediaLightbox
          open
          onOpenChange={(nextOpen) => {
            if (!nextOpen) {
              localLightbox.options?.onClose?.();
              setLocalLightbox(null);
            }
          }}
          items={localLightbox.items}
          startIndex={localLightbox.startIndex}
          onJumpToMessage={localLightbox.options?.onJumpToMessage}
        />
      )}
    </>
  );
}
