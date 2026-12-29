import { Loader2 } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import type { Message } from "@/lib/api";
import {
  hasAnyStructuredCard,
  hasValidAnnouncementCard,
  hasValidCallCard,
  hasValidContactCard,
  hasValidForwardCard,
  hasValidLinkCard,
  hasValidLocationCard,
  hasValidNoticeCard,
  hasValidPaymentCard,
  hasValidPollCard,
  payloadOf,
  type Contact,
  type Entity,
  type MediaHint,
  type Quote,
} from "@/lib/message-payload";
import {
  bubbleLabel,
  extractMediaCaption,
  imageAlt,
  inlineQuote,
  withoutQuote,
} from "@/lib/message-text";
import { shiftEntities } from "@/lib/rich-entities";
import { enrichedMediaOf, type EnrichedMedia } from "@/lib/timeline";
import { AnnouncementCard } from "./cards/announcement-card";
import { CallCard } from "./cards/call-card";
import { ContactCard } from "./cards/contact-card";
import { ForwardCard } from "./cards/forward-card";
import { LinkCard } from "./cards/link-card";
import { LocationCard } from "./cards/location-card";
import { NoticeCard } from "./cards/notice-card";
import { PaymentCard } from "./cards/payment-card";
import { PollCard } from "./cards/poll-card";
import { ForwardOriginBar } from "./forward-origin";
import { AlbumGrid } from "./media/album-grid";
import { MediaView, MessageMedia, MessageMediaHints, kindOfMedia } from "./media/media-view";
import { ReplyQuote } from "./reply-quote";
import { RichText } from "./rich-text";
import { InlineKeyboard } from "./widgets/inline-keyboard";
import { PostFooter } from "./widgets/post-footer";
import { ReactionsBar } from "./widgets/reactions-bar";

const MEDIA_TYPES = new Set(["image", "sticker", "video", "voice", "file"]);

const typeLabels: Record<string, string> = {
  get image() {
    return messageText.image;
  },
  get sticker() {
    return messageText.sticker;
  },
  get video() {
    return messageText.video;
  },
  get voice() {
    return messageText.audio;
  },
  get file() {
    return messageText.file;
  },
  get link() {
    return messageText.links;
  },
  get location() {
    return messageText.location;
  },
  get contact() {
    return messageText.contactCard;
  },
  get forward() {
    return messageText.chatHistory;
  },
};

function FallbackPill({ text, detail }: { text: string; detail?: string }) {
  return (
    <div className="inline-flex max-w-sm justify-self-start flex-col gap-0.5 rounded-card border border-dashed bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
      <span className="font-medium text-foreground/80">[{text}]</span>
      {detail && <span>{detail}</span>}
    </div>
  );
}

/**
 * MessageBody renders the full vertical stack of a message in SPEC §3.1.4 order:
 * ForwardOrigin -> ReplyQuote -> Text -> Media/Album -> Non-redundant Caption ->
 * Structured Cards -> InlineKeyboard -> PostFooter -> ReactionsBar.
 */
export function MessageBody({
  message,
  albumMessages,
  albumMedia,
  markdown,
  highlightExcerpt,
  onJumpToQuote,
  onJumpToMessage,
  onSelectContact,
  onMentionClick,
  onOpenThread,
  onOpenComments,
}: {
  message: Message;
  albumMessages?: readonly Message[];
  albumMedia?: readonly EnrichedMedia[];
  markdown?: boolean;
  highlightExcerpt?: string;
  onJumpToQuote?: (quote: Quote) => void;
  onJumpToMessage?: (messageID: string, time?: string) => void;
  onSelectContact?: (contact: Contact) => void;
  onMentionClick?: (contactID: string) => void;
  onOpenThread?: (message: Message) => void;
  onOpenComments?: (sessionID: string, messageID?: string) => void;
}) {
  useLocale();
  const payload = payloadOf(message.payload);
  const type = message.type || "text";
  const hasEntities = Array.isArray(payload.entities);
  const rawContent = message.content ?? "";

  const isTextOrMixed = type === "text" || type === "mixed";
  const isMediaType = MEDIA_TYPES.has(type);

  const parsedInline =
    (isTextOrMixed || isMediaType) && !payload.quote && !hasEntities
      ? inlineQuote(rawContent)
      : undefined;
  const quoted = payload.quote ?? parsedInline?.quote;

  let textBody = rawContent;
  let textEntities: Entity[] | undefined = payload.entities;

  if (parsedInline) {
    textBody = parsedInline.text;
    textEntities = undefined;
  } else if (quoted) {
    const stripped = withoutQuote(rawContent, quoted);
    textBody = stripped.text;
    textEntities = hasEntities ? shiftEntities(payload.entities, stripped.strippedOffset, textBody) : undefined;
  }

  const messageHintsMap = new Map<string, MediaHint>();
  if (message.media && payload.mediaHints) {
    for (let i = 0; i < message.media.length; i += 1) {
      const url = message.media[i]?.url;
      const hint = payload.mediaHints[i];
      if (url && hint) messageHintsMap.set(url, hint);
    }
  }

  const allEnriched: EnrichedMedia[] =
    albumMedia && albumMedia.length > 0
      ? [...albumMedia]
      : enrichedMediaOf(message, payload).filter((entry) => !entry.media.url || !quoted?.content?.includes(entry.media.url));

  const visualMedia: EnrichedMedia[] = [];
  const otherMedia: EnrichedMedia[] = [];
  for (const entry of allEnriched) {
    const kind = kindOfMedia(entry.media);
    if ((kind === "image" || kind === "video") && entry.hint?.presentation !== "note") {
      visualMedia.push(entry);
    } else {
      otherMedia.push(entry);
    }
  }

  const hasValidCards = hasAnyStructuredCard(message, payload);

  let mediaCaptionText = "";
  let mediaCaptionEntities: Entity[] | undefined;
  if (isMediaType && allEnriched.length > 0) {
    const captionSourceMsg =
      albumMessages && albumMessages.length > 1
        ? albumMessages.find((m) => extractMediaCaption(m.content ?? "", m.media ?? [], payloadOf(m.payload)).text.length > 0)
        : message;
    if (captionSourceMsg) {
      const capPayload = captionSourceMsg === message ? payload : payloadOf(captionSourceMsg.payload);
      const extracted = extractMediaCaption(captionSourceMsg.content ?? "", captionSourceMsg.media ?? [], capPayload);
      mediaCaptionText = extracted.text;
      mediaCaptionEntities = extracted.entities;
    }
  }

  const extraVisual =
    isTextOrMixed && !hasEntities
      ? visualMedia.filter((entry) => !entry.media.url || !textBody.includes(entry.media.url))
      : visualMedia;
  const extraOther =
    isTextOrMixed && !hasEntities
      ? otherMedia.filter((entry) => !entry.media.url || !textBody.includes(entry.media.url))
      : otherMedia;

  const hasAudioAttachment = extraOther.some((entry) => kindOfMedia(entry.media) === "audio");
  const deferTranscriptBelowCaption = Boolean(
    hasAudioAttachment && mediaCaptionText && (payload.transcript || payload.transcriptState),
  );
  const mediaFallback =
    isMediaType && allEnriched.length === 0
      ? textBody.includes("media://")
        ? (
          <RichText
            text={textBody}
            entities={textEntities}
            channelID={message.channelID}
            mediaType={type}
            markdown={markdown}
            highlightExcerpt={highlightExcerpt}
            onMentionClick={onMentionClick}
          />
        )
        : (
          <FallbackPill
            text={bubbleLabel(textBody) || imageAlt(textBody) || typeLabels[type] || messageText.media}
            detail={type === "sticker" ? conversationText.stickerUnavailable : undefined}
          />
        )
      : null;

  const cardNodes: React.ReactNode[] = [];
  if (hasValidLinkCard(payload.link)) {
    cardNodes.push(<LinkCard key="link" link={payload.link!} />);
  }
  if (hasValidLocationCard(payload.location)) {
    cardNodes.push(<LocationCard key="location" location={payload.location!} />);
  }
  if (hasValidContactCard(payload.contact)) {
    cardNodes.push(<ContactCard key="contact" contact={payload.contact!} onSelectContact={onSelectContact} />);
  }
  if (hasValidForwardCard(message, payload.forward)) {
    cardNodes.push(
      <ForwardCard
        key="forward"
        forward={payload.forward}
        items={message.submessages}
        submessageCount={message.submessageCount}
        fallbackContent={textBody}
        channelID={message.channelID}
      />,
    );
  }
  if (hasValidPollCard(payload.poll)) {
    cardNodes.push(<PollCard key="poll" poll={payload.poll!} />);
  }
  if (hasValidNoticeCard(payload.notice)) {
    cardNodes.push(<NoticeCard key="notice" notice={payload.notice!} />);
  }
  if (hasValidAnnouncementCard(payload.announcement)) {
    cardNodes.push(<AnnouncementCard key="announcement" announcement={payload.announcement!} />);
  }
  if (hasValidCallCard(payload.call)) {
    cardNodes.push(<CallCard key="call" call={payload.call!} />);
  }
  if (hasValidPaymentCard(payload.payment)) {
    cardNodes.push(<PaymentCard key="payment" payment={payload.payment!} />);
  }

  const showPrimaryText =
    (isTextOrMixed && Boolean(textBody)) ||
    (!isTextOrMixed && !isMediaType && !hasValidCards && Boolean(textBody));

  const showEmptyFallback =
    !showPrimaryText &&
    !mediaFallback &&
    extraVisual.length === 0 &&
    extraOther.length === 0 &&
    cardNodes.length === 0 &&
    !quoted;

  const selfReply = Boolean(quoted?.senderID && message.senderID && quoted.senderID === message.senderID);

  return (
    <MessageMedia.Provider value={message.media ?? []}>
      <MessageMediaHints.Provider value={messageHintsMap}>
        <div className="grid min-w-0 gap-1.5">
          {payload.forwardOrigin && <ForwardOriginBar origin={payload.forwardOrigin} />}

          {quoted && (
            <ReplyQuote
              quote={quoted}
              channelID={message.channelID}
              selfReply={selfReply}
              onJumpToQuote={onJumpToQuote}
            />
          )}

          {showPrimaryText && (
            <RichText
              text={textBody}
              entities={textEntities}
              channelID={message.channelID}
              mediaType={type}
              markdown={markdown}
              highlightExcerpt={highlightExcerpt}
              onMentionClick={onMentionClick}
            />
          )}

          {extraVisual.length > 0 && (
            <AlbumGrid
              items={extraVisual}
              messageTime={message.time}
              onJumpToMessage={onJumpToMessage}
            />
          )}

          {extraOther.map((entry, idx) => (
            <MediaView
              key={`${entry.messageID}-${entry.media.url}-${idx}`}
              media={entry.media}
              hint={entry.hint}
              transcript={kindOfMedia(entry.media) === "audio" && !deferTranscriptBelowCaption ? payload.transcript : undefined}
              transcriptState={kindOfMedia(entry.media) === "audio" && !deferTranscriptBelowCaption ? payload.transcriptState : undefined}
              messageID={entry.messageID}
              messageTime={message.time}
              onJumpToMessage={onJumpToMessage}
            />
          ))}

          {mediaFallback}

          {mediaCaptionText && (
            <RichText
              text={mediaCaptionText}
              entities={mediaCaptionEntities}
              channelID={message.channelID}
              mediaType="text"
              markdown={markdown}
              highlightExcerpt={highlightExcerpt}
              onMentionClick={onMentionClick}
            />
          )}

          {(!hasAudioAttachment || deferTranscriptBelowCaption) && payload.transcript && (
            <p className="max-w-[380px] rounded-card border border-border-subtle bg-muted/40 px-2.5 py-1.5 text-xs text-muted-foreground whitespace-pre-wrap wrap-anywhere">
              {messageText.transcript}
              {payload.transcript}
            </p>
          )}
          {deferTranscriptBelowCaption && !payload.transcript && payload.transcriptState === "pending" && (
            <p className="flex items-center gap-1.5 px-1 text-xs text-muted-foreground">
              <Loader2 className="size-3 animate-spin" aria-hidden />
              <span>{conversationText.voiceTranscriptPending}</span>
            </p>
          )}
          {deferTranscriptBelowCaption && !payload.transcript && payload.transcriptState === "failed" && (
            <p className="px-1 text-xs text-muted-foreground">{conversationText.voiceTranscriptFailed}</p>
          )}

          {cardNodes}

          {showEmptyFallback && (
            <FallbackPill
              text={
                bubbleLabel(textBody) ||
                (type === "text" ? messageText.emptyMessage : typeLabels[type] || messageText.unsupportedMessage)
              }
            />
          )}

          {payload.inlineKeyboard && payload.inlineKeyboard.length > 0 && (
            <InlineKeyboard rows={payload.inlineKeyboard} />
          )}

          <PostFooter
            message={message}
            post={payload.post}
            onOpenThread={onOpenThread}
            onOpenComments={onOpenComments}
          />

          {payload.reactions && payload.reactions.length > 0 && (
            <ReactionsBar reactions={payload.reactions} />
          )}
        </div>
      </MessageMediaHints.Provider>
    </MessageMedia.Provider>
  );
}
