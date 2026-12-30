import { ChevronRight, Eye, Forward, MessageSquare } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import type { Message } from "@/lib/api";
import type { Post } from "@/lib/message-payload";
import { formatCompactCount } from "../cards/card-frame";

/**
 * PostFooter shows channel post statistics (views, forwards, author) and provides the entry
 * point to open either an inline ThreadDrawer (message.subsessions) or a linked comments session.
 */
export function PostFooter({
  message,
  post,
  onOpenThread,
  onOpenComments,
}: {
  message: Message;
  post?: Post;
  onOpenThread?: (message: Message) => void;
  onOpenComments?: (sessionID: string, messageID?: string) => void;
}) {
  useLocale();
  const hasStats = Boolean(post && (post.views !== undefined || post.forwards !== undefined || post.author));
  const subsessions = message.subsessions ?? [];
  const hasThread = subsessions.length > 0 && Boolean(onOpenThread);
  const hasReplyCounts = subsessions.some((s) => typeof s.replyCount === "number");
  const threadReplyCount = hasReplyCounts
    ? subsessions.reduce((sum, s) => sum + (s.replyCount ?? 0), 0)
    : subsessions.length;
  const hasComments = Boolean(post?.comments);

  if (!hasStats && !hasThread && !hasComments) return null;

  return (
    <div className="flex flex-wrap items-center gap-3 pt-1 text-xs text-muted-foreground">
      {hasStats && post && (
        <div className="flex flex-wrap items-center gap-2.5 tabular">
          {post.views !== undefined && (
            <span className="inline-flex items-center gap-1">
              <Eye className="size-3.5 shrink-0" aria-hidden />
              <span>{formatMessage(conversationText.viewsCount, { count: formatCompactCount(post.views) })}</span>
            </span>
          )}
          {post.forwards !== undefined && (
            <span className="inline-flex items-center gap-1">
              <Forward className="size-3.5 shrink-0" aria-hidden />
              <span>{formatCompactCount(post.forwards)}</span>
            </span>
          )}
          {post.author && <span>{post.author}</span>}
        </div>
      )}

      {hasThread && onOpenThread && (
        <button
          type="button"
          onClick={() => onOpenThread(message)}
          className="inline-flex items-center gap-1 rounded-pill border bg-card px-2.5 py-0.5 text-xs font-medium text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <MessageSquare className="size-3 shrink-0 text-muted-foreground" aria-hidden />
          <span>{formatMessage(conversationText.postThread, { count: threadReplyCount })}</span>
          <ChevronRight className="size-3 shrink-0 text-muted-foreground" aria-hidden />
        </button>
      )}

      {!hasThread && hasComments && post?.comments && (
        post.comments.sessionID && onOpenComments ? (
          <button
            type="button"
            onClick={() => onOpenComments(post.comments!.sessionID!, post.comments!.messageID)}
            className="inline-flex items-center gap-1 rounded-pill border bg-card px-2.5 py-0.5 text-xs font-medium text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
          >
            <MessageSquare className="size-3 shrink-0 text-muted-foreground" aria-hidden />
            <span>{formatMessage(conversationText.postComments, { count: post.comments.count })}</span>
            <ChevronRight className="size-3 shrink-0 text-muted-foreground" aria-hidden />
          </button>
        ) : (
          <span className="inline-flex items-center gap-1 rounded-pill border bg-muted/40 px-2.5 py-0.5 text-xs text-muted-foreground tabular">
            <MessageSquare className="size-3 shrink-0" aria-hidden />
            <span>{formatMessage(conversationText.postComments, { count: post.comments.count })}</span>
          </span>
        )
      )}
    </div>
  );
}
